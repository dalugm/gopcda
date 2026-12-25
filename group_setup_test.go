package opcda

import (
	"context"
	"errors"
	"io"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/oiweiwei/go-msrpc/dcerpc"
	"github.com/oiweiwei/go-msrpc/midl/uuid"
	"github.com/oiweiwei/go-msrpc/msrpc/dcom"
	rem "github.com/oiweiwei/go-msrpc/msrpc/dcom/iremunknown/v0"
	"github.com/oiweiwei/go-msrpc/ndr"
	iopcserver "github.com/oiweiwei/go-opcda/opc/opcda/iopcserver/v0"
)

type groupSetupConn struct {
	dcerpc.Conn
	lifetime       context.Context
	groupReference *dcom.InterfacePointer
	removed        int
	released       []uint32
	queryResponse  *rem.RemoteQueryInterfaceResponse
	closed         bool
	closeErr       error
}

func (c *groupSetupConn) Bind(
	context.Context,
	...dcerpc.Option,
) (dcerpc.Conn, error) {
	return c, nil
}

func (c *groupSetupConn) Close(
	context.Context,
) error {
	c.closed = true
	return c.closeErr
}

func (c *groupSetupConn) Invoke(
	ctx context.Context,
	op dcerpc.Operation,
	_ ...dcerpc.CallOption,
) error {
	if err := errors.Join(ctx.Err(), c.lifetime.Err()); err != nil {
		return err
	}
	if local, ok := op.(*opcOp); ok {
		switch r := local.resp.(type) {
		case *iopcserver.AddGroupResponse:
			*r = iopcserver.AddGroupResponse{
				ServerGroup:       3,
				RevisedUpdateRate: 500,
				Unknown:           (*dcom.Unknown)(c.groupReference),
			}
		case *iopcserver.RemoveGroupResponse:
			c.removed++
		default:
			return errors.New("unexpected group setup operation")
		}
		return nil
	}
	switch op.OpNum() {
	case 3:
		if c.queryResponse != nil {
			return operationResponse(op, c.queryResponse)
		}
		return operationResponse(op, &rem.RemoteQueryInterfaceResponse{
			IIDsCount: 2,
			QueryInterfaceResults: []*dcom.RemoteQueryInterfaceResult{
				{
					Std: &dcom.StdObjectReference{
						OXID: 1, IPID: &dcom.IPID{Data1: 11},
						PublicReferencesCount: 1,
					},
				},
				{
					Std: &dcom.StdObjectReference{
						OXID: 1, IPID: &dcom.IPID{Data1: 12},
						PublicReferencesCount: 1,
					},
				},
			},
		})
	case 5:
		data, err := ndr.Marshal(ndr.MarshalNDRFunc(op.MarshalNDRRequest))
		if err != nil {
			return err
		}
		var request rem.RemoteReleaseRequest
		if err := ndr.Unmarshal(data, &request); err != nil {
			return err
		}
		for _, ref := range request.InterfaceReferences {
			c.released = append(c.released, ref.IPID.Data1)
		}
		return operationResponse(op, &rem.RemoteReleaseResponse{})
	default:
		return errors.New("unexpected remote reference operation")
	}
}

func groupSetupReference(t *testing.T, flags uint32) *dcom.InterfacePointer {
	t.Helper()
	data, err := ndr.Marshal(&dcom.ObjectReference{
		Signature: []byte(objrefSignature),
		Flags:     dcom.ObjectReferenceTypeStandard,
		IID:       iopcItemMgtIID,
		ObjectReference: &dcom.ObjectReference_ObjectReference{
			Value: &dcom.ObjectReference_Standard{
				Standard: &dcom.ObjectReferenceStandard{
					ResolverAddr: &dcom.DualStringArray{},
					Std: &dcom.StdObjectReference{
						Flags:                 flags,
						OXID:                  1,
						OID:                   2,
						IPID:                  &dcom.IPID{Data1: 10},
						PublicReferencesCount: 1,
					},
				},
			},
		},
	}, ndr.Opaque)
	if err != nil {
		t.Fatal(err)
	}
	ptr := &dcom.InterfacePointer{Data: data, DataCount: uint32(len(data))}
	if _, err := decodeStandardReference(ptr, iopcItemMgtIID.GUID().UUID()); err != nil {
		t.Fatalf("invalid group fixture: %v", err)
	}
	return ptr
}

func TestPersistentGroupSetupCancellationReleasesReferences(t *testing.T) {
	for _, deadline := range []bool{false, true} {
		name := "cancel"
		if deadline {
			name = "deadline"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				setup, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				server := &groupSetupConn{
					lifetime:       t.Context(),
					groupReference: groupSetupReference(t, sorfNoPing),
				}
				c := &dcomConn{
					rpcCtx:        t.Context(),
					serverConn:    server,
					serverOXID:    1,
					remoteUnknown: &dcom.IPID{Data1: 9},
				}
				var remote *groupSetupConn
				_, err := c.openPersistentGroup(
					setup,
					"test",
					500,
					0,
					func(ctx context.Context, iid *uuid.UUID) (dcerpc.Conn, error) {
						if iid.Equals(iopcGroupStateMgtIID.GUID().UUID()) {
							if !deadline {
								cancel()
							}
							<-ctx.Done()
							return nil, ctx.Err()
						}
						conn := &groupSetupConn{lifetime: ctx}
						if iid.Equals(rem.RemoteUnknownSyntaxV0_0.IfUUID) {
							remote = conn
						}
						return conn, nil
					},
				)
				if !errors.Is(err, context.Canceled) ||
					errors.Is(err, context.DeadlineExceeded) != deadline {
					t.Fatal(err)
				}
				wantPrimary := context.Canceled
				if deadline {
					wantPrimary = context.DeadlineExceeded
				}
				if !errors.Is(firstErrorLeaf(err), wantPrimary) {
					t.Fatalf("setup cancellation lost its precedence: %v", err)
				}
				if remote == nil || len(remote.released) != 3 || !remote.closed ||
					remote.lifetime.Err() == nil ||
					server.removed != 1 {
					t.Fatalf(
						"cancellation skipped reference cleanup: remote=%+v removed=%d err=%v",
						remote,
						server.removed,
						err,
					)
				}
			})
		})
	}
}

func TestPersistentGroupSetupErrorPrecedesCleanupTimeout(t *testing.T) {
	server := &groupSetupConn{
		lifetime: t.Context(), groupReference: groupSetupReference(t, sorfNoPing),
	}
	c := &dcomConn{
		rpcCtx: t.Context(), serverConn: server, serverOXID: 1,
		remoteUnknown: &dcom.IPID{Data1: 9},
	}
	_, err := c.openPersistentGroup(t.Context(), "test", 500, 0,
		func(ctx context.Context, iid *uuid.UUID) (dcerpc.Conn, error) {
			if iid.Equals(iopcGroupStateMgtIID.GUID().UUID()) {
				return nil, io.EOF
			}
			return &groupSetupConn{lifetime: ctx, closeErr: context.DeadlineExceeded}, nil
		},
	)
	if !errors.Is(firstErrorLeaf(err), io.EOF) || !errors.Is(err, context.DeadlineExceeded) ||
		server.removed != 1 {
		t.Fatalf("setup and cleanup causes lost their ordering: %v", err)
	}
}

func TestPersistentGroupTransportsSurviveSetupContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		setup, cancel := context.WithCancel(t.Context())
		defer cancel()
		server := &groupSetupConn{
			lifetime:       t.Context(),
			groupReference: groupSetupReference(t, sorfNoPing),
		}
		c := &dcomConn{
			rpcCtx:        t.Context(),
			serverConn:    server,
			serverOXID:    1,
			remoteUnknown: &dcom.IPID{Data1: 9},
		}
		var conns []*groupSetupConn
		g, err := c.openPersistentGroup(
			setup,
			"test",
			500,
			0,
			func(ctx context.Context, _ *uuid.UUID) (dcerpc.Conn, error) {
				conn := &groupSetupConn{lifetime: ctx}
				conns = append(conns, conn)
				return conn, nil
			},
		)
		if err != nil {
			t.Fatal(err)
		}
		cancel()
		synctest.Wait()
		for _, conn := range conns {
			if conn.lifetime.Err() != nil {
				t.Fatal("setup cancellation killed an established group transport")
			}
		}
		if err := c.disposeGroup(t.Context(), g, true); err != nil {
			t.Fatal(err)
		}
		for _, conn := range conns {
			if !conn.closed || conn.lifetime.Err() == nil {
				t.Fatal("group transport outlived cleanup")
			}
		}
	})
}

func TestGroupCancellationBeforeRetentionPreservesSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		setup, cancel := context.WithCancel(t.Context())
		defer cancel()
		server := &groupSetupConn{lifetime: t.Context(), groupReference: groupSetupReference(t, 0)}
		c := &dcomConn{
			rpcCtx: t.Context(), serverConn: server, serverOXID: 1, serverOID: 7,
			remoteUnknown: &dcom.IPID{Data1: 9},
		}
		pingWire := startTestKeepalive(t, c)
		var remote *groupSetupConn
		_, err := c.openPersistentGroup(setup, "test", 500, 0,
			func(ctx context.Context, iid *uuid.UUID) (dcerpc.Conn, error) {
				conn := &groupSetupConn{lifetime: ctx}
				if iid.Equals(rem.RemoteUnknownSyntaxV0_0.IfUUID) {
					remote = conn
				}
				if iid.Equals(iopcGroupStateMgtIID.GUID().UUID()) {
					cancel()
				}
				return conn, nil
			},
		)
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if remote == nil || len(remote.released) != 3 || server.removed != 1 {
			t.Fatalf(
				"group cancellation skipped cleanup: remote=%+v removed=%d",
				remote,
				server.removed,
			)
		}
		if c.keepaliveError() != nil || len(pingWire.changes) != 1 {
			t.Fatalf("group setup cancellation changed session keepalive: %v", c.keepaliveError())
		}
		existing, _ := registerTestGroup(t, &Server{ctx: t.Context(), conn: c}, 73)
		values, err := existing.ReadAll(t.Context(), SourceCache)
		if err != nil || len(values) != 1 ||
			values[0].Variant != (Variant{Type: VTR4, Value: float32(42)}) {
			t.Fatalf("group setup cancellation affected another group: %v %v", values, err)
		}
		if err := existing.Remove(t.Context()); err != nil {
			t.Fatal(err)
		}
	})
}

func TestGroupSetupReleasesOnlyAcquiredLocalInterfaces(t *testing.T) {
	good := &dcom.RemoteQueryInterfaceResult{Std: &dcom.StdObjectReference{
		OXID: 1, IPID: &dcom.IPID{Data1: 21}, PublicReferencesCount: 1,
	}}
	foreign := &dcom.RemoteQueryInterfaceResult{Std: &dcom.StdObjectReference{
		OXID: 2, IPID: &dcom.IPID{Data1: 22}, PublicReferencesCount: 1,
	}}
	failed := &dcom.RemoteQueryInterfaceResult{HResult: -2147467262}
	for _, tt := range []struct {
		name    string
		results []*dcom.RemoteQueryInterfaceResult
	}{
		{"foreign first", []*dcom.RemoteQueryInterfaceResult{foreign, good}},
		{"failed last", []*dcom.RemoteQueryInterfaceResult{good, failed}},
		{"zero IPID", []*dcom.RemoteQueryInterfaceResult{good, {Std: &dcom.StdObjectReference{OXID: 1, IPID: &dcom.IPID{}, PublicReferencesCount: 1}}}},
		{"zero public references", []*dcom.RemoteQueryInterfaceResult{good, {Std: &dcom.StdObjectReference{OXID: 1, IPID: &dcom.IPID{Data1: 23}}}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			server := &groupSetupConn{
				lifetime:       t.Context(),
				groupReference: groupSetupReference(t, sorfNoPing),
			}
			c := &dcomConn{
				rpcCtx:        t.Context(),
				serverConn:    server,
				serverOXID:    1,
				remoteUnknown: &dcom.IPID{Data1: 9},
			}
			remote := &groupSetupConn{
				lifetime: t.Context(),
				queryResponse: &rem.RemoteQueryInterfaceResponse{
					IIDsCount:             2,
					QueryInterfaceResults: tt.results,
				},
			}
			_, err := c.openPersistentGroup(
				t.Context(),
				"test",
				500,
				0,
				func(_ context.Context, iid *uuid.UUID) (dcerpc.Conn, error) {
					if !iid.Equals(rem.RemoteUnknownSyntaxV0_0.IfUUID) {
						t.Fatalf("group bound an interface after an incomplete query")
					}
					return remote, nil
				},
			)
			if err == nil || !slices.Equal(remote.released, []uint32{10, 21}) ||
				server.removed != 1 ||
				!remote.closed {
				t.Fatalf(
					"error=%v released=%v removed=%d closed=%t",
					err,
					remote.released,
					server.removed,
					remote.closed,
				)
			}
			if tt.results[1] == failed {
				if hr, ok := errors.AsType[*HRESULTError](
					err,
				); !ok ||
					hr.Code != uint32(failed.HResult) {
					t.Fatalf("lost interface HRESULT: %v", err)
				}
			}
		})
	}
}
