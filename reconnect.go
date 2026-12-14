package opcda

import (
	"context"
	"errors"
	"io"
	"net"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/oiweiwei/go-msrpc/dcerpc"
	rpcerrors "github.com/oiweiwei/go-msrpc/dcerpc/errors"
	"github.com/oiweiwei/go-msrpc/msrpc/erref/hresult"
)

const reconnectInterval = 5 * time.Second

// A generation owns exactly one physical session. Closing lost stops admission;
// next is closed only after its replacement has restored the logical groups.
type sessionGeneration struct {
	conn       connection
	lost, next chan struct{}
	keepalive  <-chan struct{}
	calls      sync.WaitGroup
}

func newGeneration(c connection) *sessionGeneration {
	g := &sessionGeneration{conn: c, lost: make(chan struct{}), next: make(chan struct{})}
	if health, ok := c.(interface{ sessionFailure() <-chan struct{} }); ok {
		g.keepalive = health.sessionFailure()
	}
	return g
}

type sessionRecovery struct {
	ctx    context.Context
	cancel context.CancelFunc
	dial   func(context.Context) (connection, error)
	done   chan struct{}

	mu         sync.Mutex // admission and registry changes only
	current    *sessionGeneration
	groups     []*groupRegistration
	closeCtx   context.Context
	cleanupErr error // worker-owned until done closes
}

func newSessionRecovery(
	ctx context.Context,
	c connection,
	dial func(context.Context) (connection, error),
) *sessionRecovery {
	life, cancel := context.WithCancel(ctx)
	r := &sessionRecovery{
		ctx:     life,
		cancel:  cancel,
		dial:    dial,
		done:    make(chan struct{}),
		current: newGeneration(c),
	}
	go r.run()
	return r
}

func (r *sessionRecovery) admit(ctx context.Context) (*sessionGeneration, error) {
	for {
		r.mu.Lock()
		g := r.current
		if r.ctx.Err() != nil {
			r.mu.Unlock()
			return nil, ErrClosed
		}
		if err := ctx.Err(); err != nil {
			r.mu.Unlock()
			return nil, err
		}
		select {
		case <-g.lost:
		case <-g.keepalive:
		default:
			g.calls.Add(1)
			r.mu.Unlock()
			return g, nil
		}
		r.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-r.ctx.Done():
			return nil, ErrClosed
		case <-g.next:
		}
	}
}

func (r *sessionRecovery) invalidate(g *sessionGeneration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	select {
	case <-g.lost:
	default:
		close(g.lost)
	}
}

func sessionCall[T any](
	ctx context.Context,
	s *Server,
	call func(context.Context, connection) (T, error),
) (T, error) {
	r := s.recovery
	if r == nil {
		return call(ctx, s.conn)
	}
	g, err := r.admit(ctx)
	if err != nil {
		var zero T
		return zero, err
	}
	defer g.calls.Done()
	value, err := call(ctx, g.conn)
	if err != nil && shouldReconnect(ctx, err) {
		r.invalidate(g)
	}
	return value, err
}

func shouldReconnect(ctx context.Context, err error) bool {
	// Cancellation can close a temporary transport. An explicit disconnect
	// reported during independent cleanup still invalidates the session.
	if ctx.Err() != nil {
		return confirmedSessionLoss(err)
	}
	return sessionDisconnected(err)
}

// Keep the Win32 codes local. Importing erref/win32 registers a global RPC error mapper.
const (
	rpcSServerUnavailable = 1722
	orInvalidOXID         = 1910
	orInvalidOID          = 1911
	// HRESULT_FROM_WIN32(RPC_S_SERVER_UNAVAILABLE).
	hrServerUnavailable = 0x80070000 | rpcSServerUnavailable
)

var disconnectRPCStatuses = []uint32{rpcSServerUnavailable, orInvalidOXID, orInvalidOID}

func sessionDisconnected(err error) bool {
	for _, cause := range []error{
		io.EOF, io.ErrUnexpectedEOF, io.ErrClosedPipe, net.ErrClosed, syscall.EPIPE,
		syscall.ECONNRESET, syscall.ECONNABORTED, syscall.ECONNREFUSED,
		dcerpc.ErrClosed, dcerpc.ErrConnClosed, dcerpc.ErrShutdown,
	} {
		if errors.Is(err, cause) {
			return true
		}
	}
	return confirmedSessionLoss(err)
}

func confirmedSessionLoss(err error) bool {
	for _, cause := range []error{
		errPersistentTransport, errServerObjectGone,
		rpcerrors.NCAObjectNotFound, rpcerrors.WrongBootTime, hresult.RpcEDisconnected,
		hresult.RpcEServerDied, hresult.RpcEServerDiedDne, hresult.CoEObjnotconnected,
	} {
		if errors.Is(err, cause) {
			return true
		}
	}
	// Respect status mappers registered by the embedding application.
	for _, code := range disconnectRPCStatuses {
		if errors.Is(err, rpcerrors.New(context.Background(), code)) {
			return true
		}
	}
	return hasDisconnectStatus(err)
}

// A failed operation and its cleanup can each contribute a status to the
// same error. An item-level HRESULT describes that item only.
func hasDisconnectStatus(err error) bool {
	switch e := err.(type) { //nolint:errorlint // Visit each node so the first HRESULT cannot hide a sibling disconnect.
	case *HRESULTError:
		if e.ItemID == "" {
			switch e.Code {
			case hresult.RpcEDisconnected.Code, hresult.RpcEServerDied.Code,
				hresult.RpcEServerDiedDne.Code, hresult.CoEObjnotconnected.Code,
				hrServerUnavailable:
				return true
			}
		}
	case *rpcerrors.Error:
		code, ok := e.Value.(uint32)
		return ok && slices.Contains(disconnectRPCStatuses, code)
	case interface{ Unwrap() []error }:
		return slices.ContainsFunc(e.Unwrap(), hasDisconnectStatus)
	case interface{ Unwrap() error }:
		return hasDisconnectStatus(e.Unwrap())
	}
	return false
}

func (r *sessionRecovery) run() {
	defer func() {
		r.mu.Lock()
		for _, reg := range r.groups {
			reg.discardRestoreState()
		}
		r.current, r.groups, r.dial = nil, nil, nil
		r.mu.Unlock()
		close(r.done)
	}()
	g := r.current
	for {
		select {
		case <-r.ctx.Done():
		case <-g.keepalive:
		case <-g.lost:
		}
		r.invalidate(g)
		g.calls.Wait()
		r.dispose(g.conn)
		if r.ctx.Err() != nil {
			return
		}

		replacement := r.reconnect()
		if replacement == nil {
			return
		}
		r.mu.Lock()
		for _, reg := range r.groups {
			if reg.restoreErr == nil {
				reg.revised.Store(reg.restoredRate)
			}
		}
		r.current = replacement
		close(g.next)
		g = r.current
		r.mu.Unlock()
	}
}

func (r *sessionRecovery) reconnect() *sessionGeneration {
	for r.ctx.Err() == nil {
		c, err := r.dial(r.ctx)
		if err == nil {
			candidate := newGeneration(c)
			if err := r.restore(c); err == nil {
				select {
				case <-r.ctx.Done():
				case <-candidate.keepalive:
				default:
					return candidate
				}
			}
			r.dispose(c)
		}
		select {
		case <-r.ctx.Done():
			return nil
		case <-time.After(reconnectInterval):
		}
	}
	return nil
}

// The worker exclusively owns the registry between draining the old generation
// and publishing the new one. No registry lock is needed across restore RPCs.
func (r *sessionRecovery) restore(c connection) error {
	for _, group := range r.groups {
		if err := r.ctx.Err(); err != nil {
			return err
		}
		if err := group.restore(r.ctx, c); err != nil {
			return err
		}
	}
	return nil
}

func (r *sessionRecovery) dispose(c connection) {
	r.mu.Lock()
	ctx := r.closeCtx
	r.mu.Unlock()
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = cleanupContext()
		defer cancel()
	}
	if err := c.closeContext(ctx); err != nil {
		// Bound retained errors across a long outage, but also report a
		// failure from the final Close alongside an earlier cleanup error.
		if r.cleanupErr == nil || r.ctx.Err() != nil {
			r.cleanupErr = errors.Join(r.cleanupErr, err)
		}
	}
}

func (r *sessionRecovery) close(ctx context.Context) error {
	r.mu.Lock()
	r.closeCtx = ctx
	r.cancel()
	r.mu.Unlock()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-r.done:
		return r.cleanupErr
	}
}

func (r *sessionRecovery) register(
	g *Group,
	name string,
	rate int64,
	deadband float32,
) *groupRegistration {
	reg := &groupRegistration{
		name:     name,
		rate:     rate,
		deadband: deadband,
		active:   true,
		id:       g.id,
		items:    make(map[string]error),
	}
	reg.revised.Store(g.updateRateMs)
	r.mu.Lock()
	r.groups = append(r.groups, reg)
	r.mu.Unlock()
	return reg
}

func (r *sessionRecovery) forget(reg *groupRegistration) {
	r.mu.Lock()
	r.groups = slices.DeleteFunc(r.groups, func(g *groupRegistration) bool { return g == reg })
	r.mu.Unlock()
	reg.removed = true
	reg.discardRestoreState()
}
