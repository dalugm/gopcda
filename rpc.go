package opcda

import (
	"context"
	"errors"
	"fmt"
	"net"

	"github.com/oiweiwei/go-msrpc/dcerpc"
	"github.com/oiweiwei/go-msrpc/midl/uuid"
	"github.com/oiweiwei/go-msrpc/msrpc/dcom"
	"github.com/oiweiwei/go-msrpc/msrpc/dtyp"
	"github.com/oiweiwei/go-msrpc/ndr"
	"github.com/oiweiwei/go-msrpc/ssp"
	"github.com/oiweiwei/go-msrpc/ssp/credential"
	"github.com/oiweiwei/go-msrpc/ssp/gssapi"
)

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

// opcOp sends generated OPC codecs over the connection and IPID already
// selected by the session. HRESULT interpretation stays in the adapters so
// successful status codes (including S_FALSE) retain their per-item results.
type opcOp struct {
	opNum       int
	interfaceID *uuid.UUID
	req         ndr.Marshaler
	resp        ndr.Unmarshaler
}

func (o *opcOp) OpNum() int     { return o.opNum }
func (o *opcOp) OpName() string { return fmt.Sprintf("/IOPC/v0/Op%d", o.opNum) }
func (o *opcOp) MarshalNDRRequest(ctx context.Context, w ndr.Writer) error {
	return o.req.MarshalNDR(ctx, w)
}
func (o *opcOp) UnmarshalNDRRequest(ctx context.Context, r ndr.Reader) error { return nil }
func (o *opcOp) MarshalNDRResponse(ctx context.Context, w ndr.Writer) error  { return nil }
func (o *opcOp) UnmarshalNDRResponse(ctx context.Context, r ndr.Reader) error {
	return o.resp.UnmarshalNDR(ctx, r)
}

func (c *dcomConn) invokeDCOM(
	ctx context.Context,
	interfaceID *dtyp.GUID,
	opNum int,
	req ndr.Marshaler,
	resp ndr.Unmarshaler,
) error {
	op := &opcOp{opNum: opNum, interfaceID: guidToUUID(interfaceID), req: req, resp: resp}
	// This connection and IPID are already bound to IOPCServer. Other
	// interfaces need their own QueryInterface result and presentation context.
	if !op.interfaceID.Equals(guidToUUID(iopcServerIID.GUID())) {
		return fmt.Errorf("dcom: interface %s is not bound", op.interfaceID)
	}
	return c.serverConn.Invoke(ctx, op, dcom.WithIPID(c.serverIPID))
}

func guidToUUID(g *dtyp.GUID) *uuid.UUID {
	if g == nil {
		return nil
	}
	return &uuid.UUID{
		TimeLow: g.Data1, TimeMid: g.Data2, TimeHiAndVersion: g.Data3,
		ClockSeqHiAndReserved: g.Data4[0], ClockSeqLow: g.Data4[1],
		Node: [6]byte{
			g.Data4[2], g.Data4[3], g.Data4[4], g.Data4[5], g.Data4[6], g.Data4[7],
		},
	}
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

// Each object interface has its own presentation context and IPID. Separate
// connections avoid changing the existing IOPCServer connection's context.
func (c *dcomConn) bindObjectInterface(ctx context.Context, iid *uuid.UUID) (dcerpc.Conn, error) {
	ctx = gssapi.NewSecurityContext(
		ctx,
		gssapi.WithCredential(
			credential.NewFromPassword(c.cfg.Domain+"\\"+c.cfg.Username, c.cfg.Password),
		),
		gssapi.WithMechanismFactory(ssp.NTLM),
	)
	raw, err := dcerpc.Dial(
		ctx,
		c.cfg.Host,
		transportOptions(c.cfg,
			dcerpc.WithEndpoint("ncacn_ip_tcp:["+c.objectPort+"]"),
			dcerpc.WithTargetName(c.cfg.Host),
			dcerpc.WithMechanism(ssp.NTLM),
		)...,
	)
	if err != nil {
		return nil, err
	}
	conn, err := raw.Bind(
		ctx,
		dcerpc.WithAbstractSyntax(&dcerpc.SyntaxID{IfUUID: iid}),
		dcerpc.WithSeal(),
		dcerpc.WithTargetName(c.cfg.Host),
	)
	if err != nil {
		return nil, errors.Join(err, closeRPC(raw))
	}
	return conn, nil
}
