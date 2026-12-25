package opcda

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/oiweiwei/go-msrpc/dcerpc"
	"github.com/oiweiwei/go-msrpc/midl/uuid"
	"github.com/oiweiwei/go-msrpc/msrpc/dcom"
	rem "github.com/oiweiwei/go-msrpc/msrpc/dcom/iremunknown/v0"
	"github.com/oiweiwei/go-msrpc/msrpc/erref/hresult"
	"github.com/oiweiwei/go-msrpc/ndr"
)

func capabilityResponse(codes ...uint32) *rem.RemoteQueryInterfaceResponse {
	response := &rem.RemoteQueryInterfaceResponse{IIDsCount: uint16(len(codes))}
	for i, code := range codes {
		result := &dcom.RemoteQueryInterfaceResult{HResult: int32(code)}
		if code == 0 {
			result.Std = &dcom.StdObjectReference{
				OXID: 1, IPID: &dcom.IPID{Data1: uint32(10 + i)}, PublicReferencesCount: 1,
			}
		} else {
			response.Return = sFalse
		}
		response.QueryInterfaceResults = append(response.QueryInterfaceResults, result)
	}
	return response
}

type capabilityRPC struct {
	*objectCleanupRPC
	queries  int
	request  rem.RemoteQueryInterfaceRequest
	released []uint32
}

func (c *capabilityRPC) Invoke(
	ctx context.Context,
	op dcerpc.Operation,
	opts ...dcerpc.CallOption,
) error {
	if ipid, ok := dcom.HasIPID(opts); !ok || ipid.Data1 != 9 {
		return errors.New("expected IRemUnknown IPID")
	}
	wire, err := ndr.Marshal(ndr.MarshalNDRFunc(op.MarshalNDRRequest))
	if err != nil {
		return err
	}
	switch op.OpName() {
	case "/IRemUnknown/v0/RemQueryInterface":
		c.queries++
		if err := ndr.Unmarshal(wire, &c.request); err != nil {
			return err
		}
		switch c.state.failure {
		case "timeout":
			return context.DeadlineExceeded
		case "truncated":
			data, err := ndr.Marshal(c.state.queryResponse)
			if err != nil {
				return err
			}
			return ndr.Unmarshal(data[:len(data)-8], ndr.UnmarshalNDRFunc(op.UnmarshalNDRResponse))
		}
	case "/IRemUnknown/v0/RemRelease":
		var release rem.RemoteReleaseRequest
		if err := ndr.Unmarshal(wire, &release); err != nil {
			return err
		}
		for _, ref := range release.InterfaceReferences {
			if ref.PublicReferencesCount != 1 {
				return errors.New("unexpected public reference count")
			}
			c.released = append(c.released, ref.IPID.Data1)
		}
	default:
		return errors.New("unexpected method during probe")
	}
	return c.objectCleanupRPC.Invoke(ctx, op, opts...)
}

func newCapabilityServer(
	t *testing.T,
	response *rem.RemoteQueryInterfaceResponse,
) (*Server, *capabilityRPC) {
	t.Helper()
	s, state := newObjectCleanupServer(t, "")
	state.queryResponse = response
	wire := &capabilityRPC{objectCleanupRPC: &objectCleanupRPC{state: state, role: "remote"}}
	s.conn.(*objectCleanupConnection).bind = func(_ context.Context, iid *uuid.UUID) (dcerpc.Conn, error) {
		if !iid.Equals(rem.RemoteUnknownSyntaxV0_0.IfUUID) {
			return nil, errors.New("expected only IRemUnknown binding")
		}
		return wire, nil
	}
	return s, wire
}

func TestCapabilitiesQueryAndRelease(t *testing.T) {
	missing := hresult.ENointerface.Code
	s, wire := newCapabilityServer(t, capabilityResponse(0, missing, 0, missing))
	want := ServerCapabilities{BrowseAddressSpace: true, DA3Browse: true}
	var callers sync.WaitGroup
	for range 8 {
		callers.Go(func() {
			if got, err := s.Capabilities(t.Context()); err != nil || got != want {
				t.Errorf("capabilities = %+v, %v", got, err)
			}
		})
	}
	callers.Wait()
	req := wire.request
	if wire.queries != 1 || req.IPID.Data1 != 8 || req.ReferencesCount != 1 || req.IIDsCount != 4 {
		t.Fatalf("queries = %d, request = %+v", wire.queries, req)
	}
	var iids []string
	for _, iid := range req.IIDs {
		iids = append(iids, iid.GUID().UUID().String())
	}
	if !slices.Equal(iids, []string{
		"39c13a4f-011e-11d0-9675-0020afd8adb3",
		"39c13a72-011e-11d0-9675-0020afd8adb3",
		"39227004-a18f-4b57-8b0a-5235670f4468",
		"85c0b427-2893-4cbc-bd78-e5fc5146f08f",
	}) {
		t.Fatalf("IIDs = %v", iids)
	}
	if !slices.Equal(wire.released, []uint32{10, 12}) || !wire.state.closed["remote"] {
		t.Fatalf("released = %v, closed = %v", wire.released, wire.state.closed)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.Capabilities(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled cache lookup = %v", err)
	}
}

func TestCapabilitiesFailuresAreNotCached(t *testing.T) {
	missing := hresult.ENointerface.Code
	denied := hresult.EAccessdenied.Code
	invalid := capabilityResponse(0, 0, missing, 0)
	invalid.QueryInterfaceResults[1].Std.OXID = 2
	for _, tt := range []struct {
		name     string
		response *rem.RemoteQueryInterfaceResponse
		released []uint32
		code     uint32
	}{
		{"denied", capabilityResponse(0, denied, missing, 0), []uint32{10, 13}, denied},
		{"call failure", &rem.RemoteQueryInterfaceResponse{Return: int32(missing)}, nil, missing},
		{"wrong exporter", invalid, []uint32{10, 13}, 0},
		{"missing result", capabilityResponse(0, missing, 0), []uint32{10, 12}, 0},
		{"timeout", nil, nil, 0},
		{"truncated", capabilityResponse(0, 0, 0, 0), nil, 0},
		{"release", capabilityResponse(0, missing, missing, 0), []uint32{10, 13}, 0},
		{"remote close", capabilityResponse(0, 0, 0, 0), []uint32{10, 11, 12, 13}, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s, wire := newCapabilityServer(t, tt.response)
			wire.state.failure = tt.name
			got, err := s.Capabilities(t.Context())
			if err == nil || got != (ServerCapabilities{}) ||
				!slices.Equal(wire.released, tt.released) {
				t.Fatalf("got %+v, err = %v, released = %v", got, err, wire.released)
			}
			if tt.code != 0 {
				hr, ok := errors.AsType[*HRESULTError](err)
				if !ok || hr.Code != tt.code {
					t.Fatalf("lost HRESULT: %v", err)
				}
			}
			if tt.name == "timeout" && !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("lost timeout: %v", err)
			}
			if (tt.name == "release" || tt.name == "remote close") &&
				!errors.Is(err, wire.state.cleanupErr) {
				t.Fatalf("lost cleanup error: %v", err)
			}
			wire.state.failure = ""
			wire.state.queryResponse = capabilityResponse(missing, missing, missing, missing)
			wire.released = nil
			for range 2 {
				got, err = s.Capabilities(t.Context())
				if err != nil || got != (ServerCapabilities{}) || wire.queries != 2 ||
					len(wire.released) != 0 {
					t.Fatalf(
						"retry = %+v, %v, queries = %d, released = %v",
						got,
						err,
						wire.queries,
						wire.released,
					)
				}
			}
		})
	}
}

func TestCapabilitiesAfterReconnect(t *testing.T) {
	missing := hresult.ENointerface.Code
	first, old := newObjectCleanupServer(t, "")
	next, fresh := newObjectCleanupServer(t, "")
	old.queryResponse = capabilityResponse(0, 0, missing, missing)
	fresh.queryResponse = capabilityResponse(0, 0, 0, 0)
	s := connectTestSessions(t, true, first.conn, next.conn)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	want := ServerCapabilities{BrowseAddressSpace: true, ItemProperties: true}
	if got, err := s.Capabilities(ctx); err != nil || got != want {
		t.Fatalf("first session = %+v, %v", got, err)
	}
	old.queryResponse = &rem.RemoteQueryInterfaceResponse{
		Return: int32(hresult.RpcEInvalidObject.Code),
	}
	if _, err := s.ItemProperties(ctx, "Pump.Value"); !errors.Is(err, errServerObjectGone) {
		t.Fatalf("failed to invalidate session: %v", err)
	}
	want.DA3Browse, want.DA3ItemIO = true, true
	if got, err := s.Capabilities(ctx); err != nil || got != want {
		t.Fatalf("replacement session = %+v, %v", got, err)
	}
}
