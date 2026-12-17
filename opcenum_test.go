package opcda

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"testing"
	"time"

	"github.com/oiweiwei/go-msrpc/dcerpc"
	"github.com/oiweiwei/go-msrpc/midl/uuid"
	"github.com/oiweiwei/go-msrpc/msrpc/dcom"
	"github.com/oiweiwei/go-msrpc/msrpc/dtyp"
	"github.com/oiweiwei/go-msrpc/ndr"
	iopcserverlist "github.com/oiweiwei/go-opcda/opc/opccomn/iopcserverlist/v0"
	"github.com/oiweiwei/go-opcda/opc/sdk/comcat"
	ienumguid "github.com/oiweiwei/go-opcda/opc/sdk/comcat/ienumguid/v0"
)

func TestServerRegistrationJSONOmitsError(t *testing.T) {
	entry := ServerRegistration{CLSID: "class", Error: errors.New("lookup failed")}
	data, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	if _, ok := fields["Error"]; ok || string(fields["CLSID"]) != `"class"` {
		t.Fatalf("unexpected registration JSON: %s", data)
	}
}

func TestListServersValidation(t *testing.T) {
	for _, cfg := range []ServerConfig{{}, {Host: "host", NetworkTimeout: -time.Second}} {
		if _, err := ListServers(t.Context(), cfg); err == nil {
			t.Fatal("invalid discovery settings accepted")
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := ListServers(ctx, ServerConfig{Host: "host"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation lost: %v", err)
	}
}

type serverListRPC struct {
	dcerpc.Conn
	pointer    *dcom.InterfacePointer
	categories []uint32
	details    []uint32
}

func (c *serverListRPC) Invoke(
	_ context.Context,
	op dcerpc.Operation,
	opts ...dcerpc.CallOption,
) error {
	if id, ok := dcom.HasIPID(opts); !ok || id.Data1 != 8 {
		return errors.New("expected IOPCServerList IPID")
	}
	wire, err := ndr.Marshal(ndr.MarshalNDRFunc(op.MarshalNDRRequest))
	if err != nil {
		return err
	}
	switch op.OpNum() {
	case 3:
		// ORPCTHIS, one implemented CATID, zero required CATIDs.
		if len(wire) != 64 || binary.LittleEndian.Uint32(wire[32:]) != 1 ||
			binary.LittleEndian.Uint32(
				wire[36:],
			) != 1 || binary.LittleEndian.Uint64(wire[56:]) != 0 {
			return errors.New("invalid category request")
		}
		c.categories = append(c.categories, binary.LittleEndian.Uint32(wire[40:]))
		resp := &iopcserverlist.EnumClassesOfCategoriesResponse{}
		if len(c.categories) == 1 {
			resp.Return = sFalse
		} else {
			resp.ClassID = (*comcat.IEnumGUID)(c.pointer)
		}
		return operationResponse(op, resp)
	case 4:
		if len(wire) != 48 {
			return errors.New("invalid GetClassDetails request")
		}
		id := binary.LittleEndian.Uint32(wire[32:])
		c.details = append(c.details, id)
		resp := &iopcserverlist.GetClassDetailsResponse{}
		if id == 1 {
			resp.Return = -2147467259
		} else {
			resp.ProgrammaticID, resp.UserType = "Example.Server.1", "Example \u03a9"
		}
		return operationResponse(op, resp)
	}
	return errors.New("unexpected server list call")
}

type enumGUIDRPC struct {
	dcerpc.Conn
	pages  [][]byte
	closed bool
}

func (c *enumGUIDRPC) Invoke(
	_ context.Context,
	op dcerpc.Operation,
	opts ...dcerpc.CallOption,
) error {
	if id, ok := dcom.HasIPID(opts); !ok || id.Data1 != 10 || op.OpNum() != 3 {
		return errors.New("expected IEnumGUID.Next on the enumerator IPID")
	}
	if len(c.pages) == 0 {
		return io.EOF
	}
	wire := c.pages[0]
	c.pages = c.pages[1:]
	return ndr.Unmarshal(wire, ndr.UnmarshalNDRFunc(op.UnmarshalNDRResponse))
}

func (c *enumGUIDRPC) Close(ctx context.Context) error {
	c.closed = true
	return ctx.Err()
}

func guidPage(t *testing.T, hr int32, ids ...uint32) []byte {
	t.Helper()
	resp := &ienumguid.NextResponse{Count: 64, Return: hr, Fetched: uint32(len(ids))}
	for _, id := range ids {
		resp.Elements = append(resp.Elements, &dtyp.GUID{Data1: id, Data4: make([]byte, 8)})
	}
	wire, err := ndr.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	return wire
}

func TestListServersCategoriesAndCleanup(t *testing.T) {
	for _, mode := range []string{"success", "bind", "truncated", "release", "wrong IID"} {
		t.Run(mode, func(t *testing.T) {
			s, remote := newCapabilityServer(t, nil)
			c := s.conn.(*objectCleanupConnection)
			list := &serverListRPC{pointer: groupSetupReference(t, sorfNoPing)}
			if mode != "wrong IID" {
				copy(list.pointer.Data[8:], ienumguid.IEnumGUIDSyntaxUUID.EncodeBinary())
			}
			if mode == "release" {
				remote.state.failure = "release"
			}
			c.serverConn = list
			var enums []*enumGUIDRPC
			bind := func(ctx context.Context, iid *uuid.UUID) (dcerpc.Conn, error) {
				if !iid.Equals(ienumguid.IEnumGUIDSyntaxUUID) {
					return c.bind(ctx, iid)
				}
				if mode == "bind" {
					return nil, io.EOF
				}
				// DA 2.0 repeats class 2. Only class 2 also registers as DA 3.0.
				page := guidPage(t, sFalse, 2, 1, 2)
				if len(enums) != 0 {
					page = guidPage(t, sFalse, 2)
				}
				if mode == "truncated" {
					page = page[:len(page)-1]
				}
				enum := &enumGUIDRPC{pages: [][]byte{page}}
				enums = append(enums, enum)
				return enum, nil
			}
			got, err := c.listServers(t.Context(), bind)
			if !remote.state.closed["remote"] || remote.state.released != (mode != "wrong IID") {
				t.Fatalf("unexpected cleanup: %+v", remote.state)
			}
			for _, enum := range enums {
				if !enum.closed {
					t.Fatal("enumerator left open")
				}
			}
			if mode != "success" {
				if err == nil || got != nil ||
					(mode == "release" && !errors.Is(err, remote.state.cleanupErr)) ||
					(mode == "bind" && !errors.Is(err, io.EOF)) {
					t.Fatalf("got %v, error %v", got, err)
				}
				return
			}
			if err != nil || len(got) != 2 || !slices.Equal(list.details, []uint32{1, 2}) ||
				!slices.Equal(list.categories, []uint32{0x63d5f430, 0x63d5f432, 0xcc603642}) ||
				!slices.Equal(remote.released, []uint32{10, 10}) {
				t.Fatalf("servers=%v list=%+v refs=%v error=%v", got, list, remote.released, err)
			}
			var hr *HRESULTError
			if !errors.As(got[0].Error, &hr) || hr.Code != 0x80004005 ||
				got[0].CLSID != "00000001-0000-0000-0000-000000000000" ||
				!slices.Equal(got[0].RegisteredVersions, []string{"2.0"}) ||
				!slices.Equal(got[1].RegisteredVersions, []string{"2.0", "3.0"}) ||
				got[1].ProgID != "Example.Server.1" || got[1].Description != "Example \u03a9" {
				t.Fatalf("lost registration details: %+v", got)
			}
		})
	}
}

func TestEnumGUIDPages(t *testing.T) {
	malformed := guidPage(t, sFalse, 1)
	binary.LittleEndian.PutUint32(malformed[len(malformed)-8:], 2)
	for _, tc := range []struct {
		name  string
		pages [][]byte
		want  int
	}{
		{"empty", [][]byte{guidPage(t, sFalse)}, 0},
		{"last partial page", [][]byte{guidPage(t, 0, 1), guidPage(t, sFalse, 2)}, 2},
		{"inconsistent count", [][]byte{malformed}, -1},
		{"zero GUID", [][]byte{guidPage(t, sFalse, 0)}, -1},
		{"repeated page", [][]byte{guidPage(t, 0, 1), guidPage(t, 0, 1)}, -1},
		{"failed HRESULT", [][]byte{guidPage(t, -1)}, -1},
		{"transport failure", [][]byte{guidPage(t, 0, 1)}, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wire := &enumGUIDRPC{pages: tc.pages}
			got, err := enumerateClassIDs(
				t.Context(),
				func(context.Context, *uuid.UUID) (dcerpc.Conn, error) {
					return wire, nil
				},
				&dcom.IPID{Data1: 10},
			)
			if !wire.closed || (tc.want < 0 && (err == nil || got != nil)) ||
				(tc.want >= 0 && (err != nil || len(got) != tc.want)) {
				t.Fatalf("classes=%v err=%v closed=%t", got, err, wire.closed)
			}
		})
	}
}

type fakeProgIDConnection struct {
	lookupErr, closeErr error
	closed              bool
	cancel              context.CancelFunc
}

func (f *fakeProgIDConnection) lookupProgID(context.Context, string) (string, error) {
	if f.cancel != nil {
		f.cancel()
	}
	return opcEnumCLSID, f.lookupErr
}

func (f *fakeProgIDConnection) closeContext(ctx context.Context) error {
	f.closed = ctx.Err() == nil
	return f.closeErr
}

func TestResolveProgIDLifecycle(t *testing.T) {
	failure := errors.New("failure")
	for _, tc := range []struct{ lookupErr, closeErr error }{{}, {failure, nil}, {nil, failure}, {failure, failure}} {
		ctx, cancel := context.WithCancel(context.Background())
		f := &fakeProgIDConnection{lookupErr: tc.lookupErr, closeErr: tc.closeErr, cancel: cancel}
		id, err := resolveProgID(
			ctx,
			ServerConfig{
				Host:     "target",
				Username: "user",
				Password: "fixture",
				CLSID:    "ignored",
				ProgID:   "ignored",
			},
			"Vendor.Server.1",
			func(_ context.Context, cfg ServerConfig) (progIDConnection, error) {
				if cfg.Host != "target" || cfg.CLSID != opcEnumCLSID || cfg.ProgID != "" {
					t.Fatalf("activation config: %v", cfg)
				}
				return f, nil
			},
		)
		cancel()
		if !f.closed {
			t.Fatal("cleanup used canceled context")
		}
		if tc.lookupErr != nil || tc.closeErr != nil {
			if !errors.Is(err, failure) || id != "" {
				t.Fatalf("%q %v", id, err)
			}
		} else if err != nil || id != opcEnumCLSID {
			t.Fatalf("%q %v", id, err)
		}
	}
	for _, id := range []string{"", " ", "a\x00b", "\xff"} {
		_, err := resolveProgID(
			context.Background(),
			ServerConfig{Host: "target", Username: "user", Password: "fixture"},
			id,
			func(context.Context, ServerConfig) (progIDConnection, error) {
				t.Fatal("invalid ProgID reached network")
				return nil, nil
			},
		)
		if err == nil {
			t.Fatal("accepted invalid ProgID")
		}
	}
}
