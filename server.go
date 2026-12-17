package opcda

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Server represents a connection to an OPC DA server.
type Server struct {
	mu        sync.Mutex
	closed    bool
	closeDone chan struct{}
	closeErr  error
	conn      connection
	recovery  *sessionRecovery
	ctx       context.Context
	cancel    context.CancelFunc
}

// Connect establishes a session using ctx only for connection setup. After success,
// canceling ctx does not end the session. Always call Close to release it.
//
// When setup and cleanup both fail, joined errors put the setup failure first.
// A restored setup deadline precedes the transport cancellation that it caused.
// This ordering allows diagnostics to follow the first branch of joined errors;
// errors.Is and errors.As on the complete error still inspect all causes.
func Connect(ctx context.Context, cfg ServerConfig) (*Server, error) {
	return connect(ctx, cfg, dialDCOM)
}

func connect(
	ctx context.Context,
	cfg ServerConfig,
	dial func(context.Context, ServerConfig) (connection, error),
) (*Server, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := cfg.validateSessionLimits(); err != nil {
		return nil, err
	}
	conn, err := dial(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("opcda: connect %s: %w", cfg.Host, err)
	}
	if err := ctx.Err(); err != nil {
		cleanup, done := cleanupContext()
		defer done()
		return nil, errors.Join(err, conn.closeContext(cleanup))
	}
	ctx = context.WithoutCancel(ctx)
	lifetime, cancel := context.WithCancel(ctx)
	s := &Server{ctx: lifetime, cancel: cancel}
	if cfg.AutoReconnect {
		s.recovery = newSessionRecovery(ctx, conn, func(ctx context.Context) (connection, error) {
			return dial(ctx, cfg)
		})
	} else {
		s.conn = conn
	}
	return s, nil
}

// AddGroup creates an active, persistent DA2 group. The name must be valid UTF-8
// without NUL. The update rate must be a positive whole number of milliseconds,
// at most 4294967295ms. The deadband is a percentage between 0 and 100.
// RevisedUpdateRate reports the period accepted by the server.
// Setup and cleanup errors follow the ordering documented by Connect.
func (s *Server) AddGroup(
	ctx context.Context,
	name string,
	updateRate time.Duration,
	deadband float32,
) (*Group, error) {
	if err := validateGroup(name, updateRate, deadband); err != nil {
		return nil, s.operationError(ctx, err)
	}
	rate := updateRate.Milliseconds()
	group, err := serverCall(ctx, s, func(ctx context.Context, c connection) (*Group, error) {
		g, err := c.addGroup(ctx, name, rate, deadband)
		if err == nil && s.recovery != nil {
			g.registration = s.recovery.register(g, name, rate, deadband)
		}
		return g, err
	})
	if err != nil {
		return nil, fmt.Errorf("opcda: add group %q: %w", name, err)
	}
	group.server = s
	group.name = name
	return group, nil
}

func validateGroup(name string, updateRate time.Duration, deadband float32) error {
	if updateRate <= 0 || updateRate%time.Millisecond != 0 ||
		updateRate/time.Millisecond > math.MaxUint32 {
		return fmt.Errorf(
			"opcda: invalid group update rate %s: expected whole milliseconds in [1, 4294967295]",
			updateRate,
		)
	}
	if strings.ContainsRune(name, 0) || !utf8.ValidString(name) {
		return errors.New("opcda: group name must be valid UTF-8 without NUL")
	}
	if math.IsNaN(float64(deadband)) || deadband < 0 || deadband > 100 {
		return fmt.Errorf(
			"opcda: invalid group deadband %v: expected a percentage in [0, 100]",
			deadband,
		)
	}
	return nil
}

// Status queries the current status of the connected OPC DA server.
func (s *Server) Status(ctx context.Context) (*ServerStatus, error) {
	return serverCall(ctx, s, func(ctx context.Context, c connection) (*ServerStatus, error) {
		return c.status(ctx)
	})
}

func serverCall[T any](
	ctx context.Context,
	s *Server,
	call func(context.Context, connection) (T, error),
) (T, error) {
	ctx, done, err := s.beginOperation(ctx)
	if err != nil {
		var zero T
		return zero, err
	}
	defer done()
	return sessionCall(ctx, s, call)
}

// Bind the entire operation, including any wait for the group or session, to Close.
func (s *Server) beginOperation(ctx context.Context) (context.Context, func(), error) {
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(s.ctx, cancel)
	done := func() { stop(); cancel() }
	if err := s.operationError(ctx, nil); err != nil {
		done()
		return nil, nil, err
	}
	return ctx, done, nil
}

// Closed and canceled calls take precedence over local validation failures.
func (s *Server) operationError(ctx context.Context, validationErr error) error {
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.ctx.Err(); err != nil {
		return err
	}
	return validationErr
}

// Close releases the session using a fresh 10-second cleanup context.
// It returns cleanup errors. Use CloseContext to control the deadline.
func (s *Server) Close() error {
	ctx, cancel := cleanupContext()
	defer cancel()
	return s.CloseContext(ctx)
}

// CloseContext cancels pending operations and releases groups, server
// references, ping sets and RPC connections. Close and CloseContext share a
// single cleanup attempt. Concurrent callers can stop waiting via their own
// contexts.
//
// If the initiating context expires, local connection teardown continues
// after in-flight operations unwind. Remote cleanup may be incomplete.
// Subsequent calls return the original result without retrying.
func (s *Server) CloseContext(ctx context.Context) error {
	s.mu.Lock()
	if s.closed {
		done := s.closeDone
		s.mu.Unlock()
		// A completed cleanup has a definitive result, even if the caller's
		// context has expired since then.
		select {
		case <-done:
			return s.closeErr
		default:
		}
		select {
		case <-done:
			return s.closeErr
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	s.closed = true
	s.closeDone = make(chan struct{})
	s.mu.Unlock()
	s.cancel()
	var err error
	if s.recovery != nil {
		err = s.recovery.close(ctx)
	} else if s.conn != nil {
		err = s.conn.closeContext(ctx)
	}
	s.mu.Lock()
	s.closeErr = err
	close(s.closeDone)
	s.mu.Unlock()
	return err
}

// ServerState is the OPCSERVERSTATE code returned by IOPCServer.GetStatus.
// Unrecognized codes retain their original numeric value.
type ServerState uint16

// Server states defined by the OPC Foundation in opcda.idl.
const (
	ServerRunning   ServerState = 1
	ServerFailed    ServerState = 2
	ServerNoConfig  ServerState = 3
	ServerSuspended ServerState = 4
	ServerTest      ServerState = 5
	ServerCommFault ServerState = 6
)

// ServerStatus holds OPC DA server status information.
type ServerStatus struct {
	StartTime      time.Time
	CurrentTime    time.Time
	LastUpdateTime time.Time
	VendorInfo     string
	ProductVersion string
	State          ServerState
}
