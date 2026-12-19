package opcda

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"syscall"

	"github.com/oiweiwei/go-msrpc/dcerpc"
	"github.com/oiweiwei/go-msrpc/midl/uuid"
	"github.com/oiweiwei/go-msrpc/msrpc/dcom"
	"github.com/oiweiwei/go-msrpc/ndr"
	"github.com/oiweiwei/go-msrpc/ssp"
	"github.com/oiweiwei/go-msrpc/ssp/credential"
)

type rpcDialer func(context.Context, string, ...dcerpc.Option) (dcerpc.Conn, error)

func dialRPC(
	ctx context.Context,
	cfg ServerConfig,
	endpoint string,
	dial rpcDialer,
) (dcerpc.Conn, error) {
	return dial(ctx, cfg.Host, transportOptions(cfg, dcerpc.WithEndpoint(endpoint))...)
}

// Set the mechanism and credentials together at bind time. Each RPC binding
// gets its own security context, including bindings opened during cleanup.
func rpcBindOptions(cfg ServerConfig, opts ...dcerpc.Option) []dcerpc.Option {
	if cfg.AuthMode == AuthAnonymous {
		return append(opts, dcerpc.WithInsecure())
	}
	creds := credential.NewFromPassword(cfg.Username, cfg.Password, credential.Domain(cfg.Domain))
	return append(opts, dcerpc.WithMechanism(ssp.NTLM), dcerpc.WithCredentials(creds),
		dcerpc.WithSeal(), dcerpc.WithTargetName(cfg.Host))
}

// transportOptions applies the same network policy to activation, object and
// exporter transports. DialContext also observes cancellation during TCP setup;
// the upstream fallback uses net.DialTimeout without the caller's context.
func transportOptions(cfg ServerConfig, opts ...dcerpc.Option) []dcerpc.Option {
	timeout := cfg.NetworkTimeout
	if timeout == 0 {
		timeout = DefaultNetworkTimeout
	}
	return append(
		opts,
		dcerpc.WithTimeout(timeout),
		dcerpc.WithDialer(&net.Dialer{Timeout: timeout}),
	)
}

func orpcThis() *dcom.ORPCThis {
	return &dcom.ORPCThis{Version: &dcom.COMVersion{MajorVersion: 5, MinorVersion: 7}}
}

// opcOp sends generated OPC codecs over the connection and IPID already
// selected by the session. HRESULT interpretation stays in the adapters so
// successful status codes (including S_FALSE) retain their per-item results.
type opcOp struct {
	rpcMethod
	req  ndr.Marshaler
	resp ndr.Unmarshaler
}

type rpcMethod interface {
	OpNum() int
	OpName() string
}

type rpcRequest interface {
	rpcMethod
	ndr.Marshaler
}

func newOPCOp(req rpcRequest, resp ndr.Unmarshaler) *opcOp {
	return &opcOp{rpcMethod: req, req: req, resp: resp}
}

func (o *opcOp) MarshalNDRRequest(ctx context.Context, w ndr.Writer) error {
	return o.req.MarshalNDR(ctx, w)
}
func (o *opcOp) UnmarshalNDRRequest(ctx context.Context, r ndr.Reader) error { return nil }
func (o *opcOp) MarshalNDRResponse(ctx context.Context, w ndr.Writer) error  { return nil }
func (o *opcOp) UnmarshalNDRResponse(ctx context.Context, r ndr.Reader) error {
	return o.resp.UnmarshalNDR(ctx, r)
}

// A callGate serializes access to one resource and lets queued callers cancel.
// Its zero value is ready for use.
type callGate struct {
	once sync.Once
	busy chan struct{}
}

func (g *callGate) acquire(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	g.once.Do(func() { g.busy = make(chan struct{}, 1) })
	select {
	case g.busy <- struct{}{}:
		if err := ctx.Err(); err != nil {
			g.release()
			return err
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (g *callGate) release() { <-g.busy }

// go-msrpc shares a packet buffer across calls on one bound connection.
// Only IOPCServer calls share this gate. Group transports are independent.
func (c *dcomConn) invokeServer(
	ctx context.Context,
	req rpcRequest,
	resp ndr.Unmarshaler,
) error {
	if err := c.serverGate.acquire(ctx); err != nil {
		return err
	}
	defer c.serverGate.release()
	return invokePersistent(ctx, c.serverConn, c.serverIPID, newOPCOp(req, resp))
}

var errPersistentTransport = errors.New("persistent RPC transport failed")

// go-msrpc can retain the first I/O error on a bound transport. A later call
// may receive the same timeout even with a fresh context.
func invokePersistent(ctx context.Context, conn dcerpc.Conn, ipid *dcom.IPID, op *opcOp) error {
	err := conn.Invoke(ctx, op, dcom.WithIPID(ipid))
	if err != nil && ctx.Err() == nil && rpcNetworkFailure(err) {
		return fmt.Errorf("%w: %w", errPersistentTransport, err)
	}
	return err
}

func rpcNetworkFailure(err error) bool {
	for _, cause := range []error{
		context.Canceled, context.DeadlineExceeded,
		io.EOF, io.ErrUnexpectedEOF, io.ErrClosedPipe, net.ErrClosed, syscall.EPIPE,
		syscall.ECONNRESET, syscall.ECONNABORTED, syscall.ECONNREFUSED,
		dcerpc.ErrClosed, dcerpc.ErrConnClosed, dcerpc.ErrShutdown,
	} {
		if errors.Is(err, cause) {
			return true
		}
	}
	if _, ok := errors.AsType[*net.OpError](err); ok {
		return true
	}
	netErr, ok := errors.AsType[net.Error](err)
	return ok && netErr.Timeout()
}

// closeRPC uses a fresh, bounded context so call cancellation does not skip cleanup.
func closeRPC(conn dcerpc.Conn) error {
	ctx, cancel := cleanupContext()
	defer cancel()
	return conn.Close(ctx)
}

// bindCleanupTransport forwards operation cancellation only while binding. The
// transport then follows lifetime until cancel is called after remote cleanup.
func bindCleanupTransport(
	ctx context.Context,
	lifetime context.Context,
	bind func(context.Context) (dcerpc.Conn, error),
) (dcerpc.Conn, context.CancelFunc, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	transportCtx, cancel := context.WithCancel(lifetime)
	stopBind := context.AfterFunc(ctx, cancel)
	conn, err := bind(transportCtx)
	stopBind()
	err = setupContextError(ctx, err)
	if err == nil {
		err = errors.Join(ctx.Err(), transportCtx.Err())
	}
	if err != nil {
		if conn != nil {
			err = errors.Join(err, closeRPC(conn))
		}
		cancel()
		return nil, nil, err
	}
	return conn, cancel, nil
}

type interfaceBinder func(context.Context, *uuid.UUID) (dcerpc.Conn, error)

// Each object interface has its own presentation context and IPID. Separate
// connections avoid changing the existing IOPCServer connection's context.
func (c *dcomConn) bindObjectInterface(ctx context.Context, iid *uuid.UUID) (dcerpc.Conn, error) {
	raw, err := dialRPC(ctx, c.cfg, "ncacn_ip_tcp:["+c.objectPort+"]", dcerpc.Dial)
	if err != nil {
		return nil, err
	}
	syntax := dcerpc.WithAbstractSyntax(&dcerpc.SyntaxID{IfUUID: iid})
	conn, err := raw.Bind(ctx, rpcBindOptions(c.cfg, syntax)...)
	if err != nil {
		return nil, errors.Join(err, closeRPC(raw))
	}
	return conn, nil
}
