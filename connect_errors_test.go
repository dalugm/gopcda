package opcda

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf16"

	"github.com/oiweiwei/go-msrpc/dcerpc"
	"github.com/oiweiwei/go-msrpc/msrpc/dcom"
	iact "github.com/oiweiwei/go-msrpc/msrpc/dcom/iactivation/v0"
	"github.com/oiweiwei/go-msrpc/ndr"
)

type activationFailureConn struct {
	dcerpc.Conn
	bind   func(context.Context) error
	invoke func(context.Context, dcerpc.Operation) error
	close  func(context.Context) error
}

func (c *activationFailureConn) Bind(ctx context.Context, _ ...dcerpc.Option) (dcerpc.Conn, error) {
	if err := c.bind(ctx); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *activationFailureConn) Invoke(
	ctx context.Context,
	op dcerpc.Operation,
	_ ...dcerpc.CallOption,
) error {
	return c.invoke(ctx, op)
}

func (c *activationFailureConn) Close(ctx context.Context) error { return c.close(ctx) }

func activationResponseFixture(t *testing.T) *iact.RemoteActivationResponse {
	t.Helper()
	data, err := ndr.Marshal(&dcom.ObjectReference{
		Signature: []byte(objrefSignature),
		Flags:     dcom.ObjectReferenceTypeStandard,
		IID:       iopcServerIID,
		ObjectReference: &dcom.ObjectReference_ObjectReference{
			Value: &dcom.ObjectReference_Standard{
				Standard: &dcom.ObjectReferenceStandard{
					ResolverAddr: &dcom.DualStringArray{},
					Std: &dcom.StdObjectReference{
						OXID: 1, OID: 2, IPID: &dcom.IPID{Data1: 10}, PublicReferencesCount: 1,
					},
				},
			},
		},
	}, ndr.Opaque)
	if err != nil {
		t.Fatal(err)
	}
	bindings := append([]uint16{0x07}, utf16.Encode([]rune("opc.test[49672]"))...)
	bindings = append(bindings, 0, 0)
	return &iact.RemoteActivationResponse{
		Interfaces: 1,
		ORPCThat:   &dcom.ORPCThat{},
		OXID:       1,
		OXIDBindings: &dcom.DualStringArray{
			StringArray:    bindings,
			SecurityOffset: uint16(len(bindings)),
		},
		RemoteUnknown: &dcom.IPID{Data1: 9},
		ServerVersion: &dcom.COMVersion{MajorVersion: 5, MinorVersion: 7},
		InterfaceData: []*dcom.InterfacePointer{{Data: data, DataCount: uint32(len(data))}},
		Results:       []int32{0},
	}
}

func TestConnectPreservesActivationFailureCauses(t *testing.T) {
	for _, stage := range []struct {
		name         string
		context      string
		dials        int
		epmCloses    int
		serverCloses int
	}{
		{"dial epm", "dial epm 192.0.2.1", 1, 0, 0},
		{"bind activation", "bind activation", 1, 1, 0},
		{"remote activation", "remote activation", 1, 1, 0},
		{"dial server", "dial server conn 192.0.2.1 port 49672", 2, 1, 0},
		{"bind interface", "bind activated interface", 2, 1, 1},
	} {
		for _, scenario := range []string{"deadline", "cancel", "EOF", "network timeout"} {
			t.Run(stage.name+"/"+scenario, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					setup, cancel := context.WithTimeout(t.Context(), time.Second)
					defer cancel()
					var transportCtx context.Context
					var original error
					fail := func(ctx context.Context) error {
						switch scenario {
						case "cancel":
							cancel()
							fallthrough
						case "deadline":
							<-ctx.Done()
							original = fmt.Errorf("transport: %w", ctx.Err())
						case "EOF":
							original = io.EOF
						case "network timeout":
							original = &net.OpError{
								Op:  "read",
								Net: "tcp",
								Err: os.ErrDeadlineExceeded,
							}
						}
						return original
					}
					epmCleanupErr := fmt.Errorf(
						"activation cleanup failed: %w",
						context.DeadlineExceeded,
					)
					serverCleanupErr := errors.New("object transport cleanup failed")
					epmCloses, serverCloses := 0, 0
					closeConn := func(count *int, cleanupErr error) func(context.Context) error {
						return func(ctx context.Context) error {
							*count += 1
							if ctx.Err() != nil {
								t.Fatal("cleanup reused the canceled setup context")
							}
							// A deadline reached only during cleanup must not relabel EOF.
							time.Sleep(2 * time.Second)
							return cleanupErr
						}
					}
					response := activationResponseFixture(t)
					epm := &activationFailureConn{
						bind: func(ctx context.Context) error {
							if stage.name == "bind activation" {
								return fail(ctx)
							}
							return nil
						},
						invoke: func(ctx context.Context, op dcerpc.Operation) error {
							if op.OpName() != "/IActivation/v0/RemoteActivation" {
								t.Fatalf("unexpected activation operation: %s", op.OpName())
							}
							if stage.name == "remote activation" {
								return fail(ctx)
							}
							return operationResponse(op, response)
						},
						close: closeConn(&epmCloses, epmCleanupErr),
					}
					release := &serverReleaseConn{
						releaseErr: errors.New("reference release failed"),
					}
					object := &activationFailureConn{
						bind: func(ctx context.Context) error {
							if original == nil {
								return fail(ctx)
							}
							return ctx.Err()
						},
						invoke: func(ctx context.Context, op dcerpc.Operation) error {
							return (&serverReleaseBinding{owner: release}).Invoke(ctx, op)
						},
						close: closeConn(&serverCloses, serverCleanupErr),
					}
					dials := 0
					dial := func(ctx context.Context, _ string, opts ...dcerpc.Option) (dcerpc.Conn, error) {
						settings := transportSettings(opts)
						if settings.Timeout != 37*time.Second || settings.Dialer == nil {
							t.Fatal("activation lost configured transport options")
						}
						dials++
						transportCtx = ctx
						switch dials {
						case 1:
							if stage.name == "dial epm" {
								return nil, fail(ctx)
							}
							return epm, nil
						case 2:
							if stage.name == "dial server" {
								return nil, fail(ctx)
							}
							return object, nil
						default:
							t.Fatal("activation retried unexpectedly")
							return nil, io.EOF
						}
					}
					server, err := connect(
						setup,
						ServerConfig{
							Host:           "192.0.2.1",
							CLSID:          opcEnumCLSID,
							NetworkTimeout: 37 * time.Second,
						},
						func(ctx context.Context, cfg ServerConfig) (connection, error) {
							return activateWithDial(ctx, cfg, iopcServerIID, dial)
						},
					)
					if server != nil || original == nil || transportCtx == nil ||
						transportCtx.Err() == nil ||
						dials != stage.dials ||
						epmCloses != stage.epmCloses ||
						serverCloses != stage.serverCloses {
						t.Fatalf(
							"unexpected activation or cleanup: server=%v dials=%d closes=%d/%d err=%v",
							server,
							dials,
							epmCloses,
							serverCloses,
							err,
						)
					}
					if stage.name == "bind interface" {
						refs := release.request.InterfaceReferences
						if len(release.events) != 1 || !errors.Is(err, release.releaseErr) ||
							release.deadline.IsZero() || len(refs) != 1 ||
							refs[0] == nil || refs[0].IPID == nil ||
							refs[0].IPID.Data1 != 10 || refs[0].PublicReferencesCount != 1 {
							t.Fatalf(
								"activated reference cleanup: events=%v refs=%v err=%v",
								release.events,
								refs,
								err,
							)
						}
					}
					if !errors.Is(err, original) ||
						errors.Is(err, epmCleanupErr) != (stage.epmCloses > 0) ||
						errors.Is(err, serverCleanupErr) != (stage.serverCloses > 0) {
						t.Fatalf("lost transport or cleanup cause: %v", err)
					}
					if !strings.Contains(
						err.Error(),
						"opcda: connect 192.0.2.1: dcom: "+stage.context+":",
					) {
						t.Fatalf("activation stage lost: %v", err)
					}
					wantPrimary := map[string]error{
						"deadline":        context.DeadlineExceeded,
						"cancel":          context.Canceled,
						"EOF":             io.EOF,
						"network timeout": os.ErrDeadlineExceeded,
					}[scenario]
					if !errors.Is(firstErrorLeaf(err), wantPrimary) {
						t.Fatalf("setup failure no longer precedes cleanup: %v", err)
					}
					if errors.Is(
						err,
						context.DeadlineExceeded,
					) != (scenario == "deadline" || stage.epmCloses > 0) {
						t.Fatalf("setup or cleanup deadline lost: %v", err)
					}
					if errors.Is(
						err,
						context.Canceled,
					) != (scenario == "cancel" || scenario == "deadline") {
						t.Fatalf("transport cancellation cause changed: %v", err)
					}
					if scenario == "network timeout" {
						var networkErr *net.OpError
						if !errors.As(err, &networkErr) || !errors.Is(networkErr, original) ||
							!networkErr.Timeout() {
							t.Fatalf("network timeout type lost: %v", err)
						}
					}
				})
			})
		}
	}
}

// firstErrorLeaf checks the public ordering contract without discarding the
// remaining causes from the errors exercised by these tests.
func firstErrorLeaf(err error) error {
	for err != nil {
		switch e := err.(type) { //nolint:errorlint // Inspect this node's unwrap shape to verify branch order.
		case interface{ Unwrap() []error }:
			children := e.Unwrap()
			if len(children) == 0 {
				return err
			}
			err = children[0]
		case interface{ Unwrap() error }:
			child := e.Unwrap()
			if child == nil {
				return err
			}
			err = child
		default:
			return err
		}
	}
	return nil
}

func TestCleanupTransportPreservesSetupDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		setup, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		_, _, err := bindCleanupTransport(
			setup,
			t.Context(),
			func(ctx context.Context) (dcerpc.Conn, error) {
				<-ctx.Done()
				return nil, fmt.Errorf("bind exporter: %w", ctx.Err())
			},
		)
		if !errors.Is(err, context.DeadlineExceeded) ||
			!strings.Contains(err.Error(), "bind exporter:") {
			t.Fatalf("setup deadline lost during transport binding: %v", err)
		}
	})
}

func TestActivationPreservesInterfaceRejection(t *testing.T) {
	response := activationResponseFixture(t)
	response.InterfaceData = []*dcom.InterfacePointer{nil}
	response.Results = []int32{-2147467262} // E_NOINTERFACE
	epm := &activationFailureConn{
		bind:   func(context.Context) error { return nil },
		invoke: func(_ context.Context, op dcerpc.Operation) error { return operationResponse(op, response) },
		close:  func(context.Context) error { return nil },
	}
	_, err := activateWithDial(
		t.Context(),
		ServerConfig{CLSID: opcEnumCLSID},
		iopcServerIID,
		func(context.Context, string, ...dcerpc.Option) (dcerpc.Conn, error) { return epm, nil },
	)
	hr, ok := errors.AsType[*HRESULTError](err)
	if !ok || hr.Code != 0x80004002 || hr.Operation != "RemoteActivation interface" {
		t.Fatalf("lost interface rejection: %v", err)
	}
}

func TestActivationReleasesReferenceOnEndpointCloseFailure(t *testing.T) {
	setup, cancel := context.WithCancel(t.Context())
	defer cancel()
	response := activationResponseFixture(t)
	epmErr := errors.New("endpoint mapper close failed")
	epmCloses := 0
	epm := &activationFailureConn{
		bind:   func(context.Context) error { return nil },
		invoke: func(_ context.Context, op dcerpc.Operation) error { return operationResponse(op, response) },
		close:  func(context.Context) error { epmCloses++; cancel(); return epmErr },
	}
	release := &serverReleaseConn{releaseErr: io.EOF, closeErr: io.ErrClosedPipe}
	binds, closes := 0, 0
	object := &activationFailureConn{
		bind: func(context.Context) error { binds++; return nil },
		invoke: func(ctx context.Context, op dcerpc.Operation) error {
			if ctx.Err() != nil {
				t.Fatal("cleanup context was canceled")
			}
			return (&serverReleaseBinding{owner: release}).Invoke(ctx, op)
		},
		close: func(context.Context) error { closes++; return release.closeErr },
	}
	dials := 0
	conn, err := activateWithDial(
		setup,
		ServerConfig{CLSID: opcEnumCLSID},
		iopcServerIID,
		func(context.Context, string, ...dcerpc.Option) (dcerpc.Conn, error) {
			dials++
			if dials == 1 {
				return epm, nil
			}
			return object, nil
		},
	)
	if conn != nil || !errors.Is(err, epmErr) || !errors.Is(err, io.EOF) ||
		!errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("lost failure: %v", err)
	}
	if epmCloses != 1 || closes != 1 || binds != 2 || len(release.events) != 1 ||
		release.deadline.IsZero() ||
		len(release.request.InterfaceReferences) != 1 ||
		release.request.InterfaceReferences[0].PublicReferencesCount != 1 {
		t.Fatalf(
			"unexpected cleanup: closes=%d/%d binds=%d release=%+v",
			epmCloses,
			closes,
			binds,
			release,
		)
	}
}
