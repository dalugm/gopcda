package opcda

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/oiweiwei/go-msrpc/dcerpc"
	rpcerrors "github.com/oiweiwei/go-msrpc/dcerpc/errors"
	"github.com/oiweiwei/go-msrpc/midl/uuid"
	"github.com/oiweiwei/go-msrpc/msrpc/dcom"
	rem "github.com/oiweiwei/go-msrpc/msrpc/dcom/iremunknown/v0"
	"github.com/oiweiwei/go-msrpc/msrpc/dcom/oaut"
	"github.com/oiweiwei/go-msrpc/msrpc/dcom/urlmon"
	"github.com/oiweiwei/go-msrpc/ndr"
	binding "github.com/oiweiwei/go-opcda/opc/opcda"
	browse "github.com/oiweiwei/go-opcda/opc/opcda/iopcbrowseserveraddressspace/v0"
	props "github.com/oiweiwei/go-opcda/opc/opcda/iopcitemproperties/v0"
	iopcserver "github.com/oiweiwei/go-opcda/opc/opcda/iopcserver/v0"
)

// Inject only interface binding; exercise the real operation and deferred cleanup.
type objectCleanupConnection struct {
	*dcomConn
	bind interfaceBinder
}

func (c *objectCleanupConnection) capabilities(ctx context.Context) (ServerCapabilities, error) {
	return c.capabilitiesWithBind(ctx, c.bind)
}

func (c *objectCleanupConnection) readItem(ctx context.Context, id string) (*ReadResult, error) {
	return c.readItemWithBind(ctx, id, c.bind)
}

func (c *objectCleanupConnection) writeItem(
	ctx context.Context,
	id string,
	v *oaut.Variant,
) (*WriteResult, error) {
	return c.writeItemWithBind(ctx, id, v, c.bind)
}

func (c *objectCleanupConnection) browseItemIDs(
	ctx context.Context,
	query browseQuery,
) ([]string, error) {
	return c.browseItemIDsWithBind(ctx, query, c.bind)
}

func (c *objectCleanupConnection) itemProperties(
	ctx context.Context,
	id string,
) ([]ItemProperty, error) {
	return c.itemPropertiesWithBind(ctx, id, c.bind)
}

type objectCleanupState struct {
	hasMatches        bool
	failure           string
	cleanupErr        error
	readErr           error
	emptyProperties   bool
	queryOXID         uint64
	queryResponse     *rem.RemoteQueryInterfaceResponse
	organizationReply []byte
	browseRequest     []byte
	browsePointer     *dcom.InterfacePointer
	reference         *dcom.InterfacePointer
	closed            map[string]bool
	released          bool
	removed           bool
	writes            int
	writeStatus       int32
	writeErr          error
}

type objectCleanupRPC struct {
	dcerpc.Conn
	state *objectCleanupState
	role  string
}

func (c *objectCleanupRPC) Error(ctx context.Context, value any) error {
	return rpcerrors.New(ctx, value)
}

func (c *objectCleanupRPC) Close(ctx context.Context) error {
	c.state.closed[c.role] = true
	if c.state.failure == c.role+" close" {
		return errors.Join(ctx.Err(), c.state.cleanupErr)
	}
	return ctx.Err()
}

func (c *objectCleanupRPC) Invoke(
	ctx context.Context,
	op dcerpc.Operation,
	_ ...dcerpc.CallOption,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.role == "remote" {
		switch op.OpNum() {
		case 3:
			if c.state.queryResponse != nil {
				return operationResponse(op, c.state.queryResponse)
			}
			return operationResponse(op, &rem.RemoteQueryInterfaceResponse{
				IIDsCount: 1,
				QueryInterfaceResults: []*dcom.RemoteQueryInterfaceResult{{
					Std: &dcom.StdObjectReference{
						OXID:                  c.state.queryOXID,
						IPID:                  &dcom.IPID{Data1: 12},
						PublicReferencesCount: 1,
					},
				}},
			})
		case 5:
			c.state.released = true
			if c.state.failure == "release" {
				return c.state.cleanupErr
			}
			return operationResponse(op, &rem.RemoteReleaseResponse{})
		}
	}
	local, ok := op.(*opcOp)
	if !ok {
		return errors.New("unexpected operation")
	}
	switch response := local.resp.(type) {
	case *browse.QueryOrganizationResponse:
		if c.role != "browse" || op.OpNum() != 3 {
			return errors.New("unexpected query organization operation")
		}
		return ndr.Unmarshal(c.state.organizationReply, response)
	case *browse.BrowseOPCItemIDsResponse:
		if c.state.failure == "request enumerator" {
			return context.DeadlineExceeded
		}
		data, err := ndr.Marshal(local.req)
		if err != nil {
			return err
		}
		c.state.browseRequest = data
		*response = browse.BrowseOPCItemIDsResponse{
			IEnumString: (*urlmon.EnumString)(c.state.browsePointer),
			Return:      sFalse,
		}
		if c.state.hasMatches {
			response.Return = 0
		}
	case *enumNextResponse:
		if c.state.readErr != nil {
			return c.state.readErr
		}
		response.hresult = sFalse
	case *iopcserver.AddGroupResponse:
		*response = iopcserver.AddGroupResponse{
			ServerGroup: 3,
			Unknown:     (*dcom.Unknown)(c.state.reference),
		}
	case *batchAddResponse:
		response.items = []*binding.ItemResult{{Server: 1}}
		response.errors = []int32{0}
	case *batchReadResponse:
		if c.state.readErr != nil {
			return c.state.readErr
		}
		wire := readFixture()
		binary.LittleEndian.PutUint64(wire[20:], 116444736010000000)
		binary.LittleEndian.PutUint16(wire[28:], 0x18)
		return ndr.Unmarshal(wire, response)
	case *batchWriteResponse:
		c.state.writes++
		if c.state.writeErr != nil {
			return c.state.writeErr
		}
		response.errors = []int32{c.state.writeStatus}
	case *iopcserver.RemoveGroupResponse:
		c.state.removed = true
		if c.state.failure == "remove" {
			return c.state.cleanupErr
		}
	case *availablePropertiesResponse:
		available := &props.QueryAvailablePropertiesResponse{That: &dcom.ORPCThat{}}
		if !c.state.emptyProperties {
			available.Count = 2
			available.PropertyIDs = []uint32{101, 100}
			available.Descriptions = []string{"Item Description", "EU Units"}
			available.DataTypes = []uint16{uint16(VTBSTR), uint16(VTBSTR)}
		}
		return operationResponse(op, available)
	case *propertyValuesResponse:
		if c.state.readErr != nil {
			return c.state.readErr
		}
		value, err := writeVariant(Variant{Type: VTBSTR, Value: "Pump speed"})
		if err != nil {
			return err
		}
		return operationResponse(op, &props.GetItemPropertiesResponse{
			That: &dcom.ORPCThat{}, Count: 2, Return: sFalse,
			Data: []*oaut.Variant{value, {}}, Errors: []int32{0, -1073479165},
		})
	default:
		return errors.New("unexpected OPC operation")
	}
	return nil
}

func newObjectCleanupServer(t *testing.T, failure string) (*Server, *objectCleanupState) {
	t.Helper()
	state := &objectCleanupState{
		queryOXID: 1, failure: failure, cleanupErr: errors.New("cleanup failed"),
		reference: groupSetupReference(t, sorfNoPing), closed: make(map[string]bool),
	}
	conn := &objectCleanupConnection{
		dcomConn: &dcomConn{
			rpcCtx:        t.Context(),
			serverIPID:    &dcom.IPID{Data1: 8},
			serverOXID:    1,
			remoteUnknown: &dcom.IPID{Data1: 9},
			serverConn:    &objectCleanupRPC{state: state, role: "server"},
		},
		bind: func(_ context.Context, iid *uuid.UUID) (dcerpc.Conn, error) {
			var role string
			switch {
			case iid.Equals(enumStringSyntaxUUID):
				role = "enumerator"
			case iid.Equals(browseSyntaxUUID):
				role = "browse"
			case iid.Equals(rem.RemoteUnknownSyntaxV0_0.IfUUID):
				role = "remote"
			case iid.Equals(iopcItemMgtIID.GUID().UUID()):
				role = "item"
			case iid.Equals(iopcSyncIOIID.GUID().UUID()):
				role = "sync"
			case iid.Equals(props.ItemPropertiesSyntaxUUID):
				role = "properties"
			default:
				return nil, errors.New("unexpected interface")
			}
			return &objectCleanupRPC{state: state, role: role}, nil
		},
	}
	return &Server{ctx: t.Context(), conn: conn}, state
}

func TestQueryOrganization(t *testing.T) {
	for _, tt := range []struct {
		name string
		kind binding.NamespaceType
		hr   int32
		want NamespaceOrganization
	}{
		{"flat", binding.NamespaceTypeFlat, 0, NamespaceFlat},
		{"hierarchical", binding.NamespaceTypeHierarchial, 0, NamespaceHierarchical},
		{"unknown", 7, 0, ""},
		{"HRESULT", binding.NamespaceTypeFlat, -1, ""},
		{"truncated", binding.NamespaceTypeFlat, 0, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			server, state := newObjectCleanupServer(t, "")
			conn := server.conn.(*objectCleanupConnection)
			wire, err := ndr.Marshal(
				&browse.QueryOrganizationResponse{
					That:          &dcom.ORPCThat{},
					NamespaceType: tt.kind,
					Return:        tt.hr,
				},
			)
			if err != nil {
				t.Fatal(err)
			}
			if tt.name == "truncated" {
				wire = wire[:len(wire)-1]
			}
			state.organizationReply = wire
			got, err := withBrowseInterface(
				t.Context(),
				conn.dcomConn,
				conn.bind,
				func(rpc dcerpc.Conn, ipid *dcom.IPID, _ *[]*dcom.RemoteInterfaceReference) (NamespaceOrganization, error) {
					return queryOrganization(t.Context(), rpc, ipid)
				},
			)
			if got != tt.want || (err != nil) != (tt.want == "") || !state.released ||
				!state.closed["browse"] ||
				state.browseRequest != nil {
				t.Fatalf("got %q, err=%v, state=%+v", got, err, state)
			}
		})
	}
}

func TestBrowseFilterWithoutMatchesReleasesReferences(t *testing.T) {
	for _, tt := range []struct {
		filter, wire   string
		withEnumerator bool
	}{
		{"", "030000000100000000000000010000000000000000000000", false},
		{"\u6cf5.*", "03000000040000000000000004000000f56c2e002a0000000000000000000000", true},
	} {
		server, state := newObjectCleanupServer(t, "")
		if tt.withEnumerator {
			pointer := groupSetupReference(t, 0)
			copy(pointer.Data[8:], enumStringSyntaxUUID.EncodeBinary())
			state.browsePointer = pointer
		}
		ids, err := server.BrowseFlat(t.Context(), tt.filter)
		if err != nil || len(ids) != 0 {
			t.Fatalf("empty browse (enumerator=%t): ids=%v, err=%v", tt.withEnumerator, ids, err)
		}
		// OPC_FLAT, UTF-16 filter including the terminator, and no type/access filters.
		if len(state.browseRequest) < 32 ||
			hex.EncodeToString(state.browseRequest[32:]) != tt.wire {
			t.Fatalf("unexpected browse request: %x", state.browseRequest)
		}
		if !state.released || !state.closed["remote"] || !state.closed["browse"] {
			t.Fatalf("incomplete cleanup: %+v", state)
		}
	}
}

func TestReadItemPreservesResultAfterCleanupFailure(t *testing.T) {
	for _, failure := range []string{"release", "remove", "item close", "sync close", "remote close"} {
		t.Run(failure, func(t *testing.T) {
			server, state := newObjectCleanupServer(t, failure)
			server.ctx, server.cancel = context.WithCancel(t.Context())
			result, err := server.ReadItem(t.Context(), "Pump.Value")
			if !errors.Is(err, state.cleanupErr) {
				t.Fatalf("lost cleanup error: %v", err)
			}
			want := Variant{Type: VTR4, Value: float32(12.5)}
			if result == nil || result.ItemID != "Pump.Value" || result.Variant != want ||
				result.Quality != 0x18 || result.SourceTimestamp != time.Unix(1, 0).UTC() ||
				result.Error != nil {
				t.Fatalf("lost read result: %+v", result)
			}
			if !state.released || !state.removed || !state.closed["remote"] ||
				!state.closed["item"] || !state.closed["sync"] {
				t.Fatalf("incomplete cleanup: %+v", state)
			}
			state.failure = ""
			state.removed, state.released = false, false
			if err := server.CloseContext(t.Context()); err != nil {
				t.Fatal(err)
			}
			if state.removed != (failure == "remove") || state.released {
				t.Fatalf(
					"unexpected cleanup retry: removed=%t released=%t",
					state.removed,
					state.released,
				)
			}
		})
	}
}

func TestWriteItemReturnsOnlyAcknowledgedResults(t *testing.T) {
	for _, tt := range []struct {
		name   string
		status int32
		err    error
	}{
		{name: "accepted"},
		{name: "clamped", status: int32(WriteClamped)},
		{name: "rejected", status: -1073479674}, // OPC_E_BADRIGHTS
		{name: "response lost", err: io.ErrUnexpectedEOF},
	} {
		t.Run(tt.name, func(t *testing.T) {
			server, state := newObjectCleanupServer(t, "")
			state.writeStatus, state.writeErr = tt.status, tt.err
			result, err := server.WriteItem(
				t.Context(),
				"Pump.Value",
				Variant{Type: VTR4, Value: float32(1)},
			)
			if state.writes != 1 || !state.removed || !state.released {
				t.Fatalf(
					"writes=%d removed=%t released=%t",
					state.writes,
					state.removed,
					state.released,
				)
			}
			switch {
			case tt.err != nil:
				if result != nil || !errors.Is(err, ErrWriteOutcomeUnknown) ||
					!errors.Is(err, tt.err) {
					t.Fatalf("unconfirmed write returned %+v, %v", result, err)
				}
			case tt.status < 0:
				hr, ok := errors.AsType[*HRESULTError](err)
				if result != nil || !ok || hr.ItemID != "Pump.Value" ||
					hr.Code != uint32(tt.status) {
					t.Fatalf("rejected write returned %+v, %v", result, err)
				}
			case err != nil || result == nil || result.Error != nil || result.Status != WriteStatus(tt.status):
				t.Fatalf("acknowledged write returned %+v, %v", result, err)
			}
		})
	}
}

func TestCloseReportsFailedRemovalAfterAcknowledgedWrite(t *testing.T) {
	server, state := newObjectCleanupServer(t, "remove")
	server.ctx, server.cancel = context.WithCancel(t.Context())
	state.writeStatus = int32(WriteClamped)
	result, err := server.WriteItem(
		t.Context(),
		"Pump.Value",
		Variant{Type: VTR4, Value: float32(1)},
	)
	if result == nil || result.Error != nil || result.Status != WriteClamped ||
		!errors.Is(err, ErrWriteAcknowledged) ||
		!errors.Is(err, state.cleanupErr) {
		t.Fatalf("write result=%+v error=%v", result, err)
	}
	for _, wantRemoval := range []bool{true, false} {
		state.removed, state.released = false, false
		if err := server.CloseContext(t.Context()); !errors.Is(err, state.cleanupErr) {
			t.Fatalf("close error = %v, want %v", err, state.cleanupErr)
		}
		if state.removed != wantRemoval || state.released || state.writes != 1 {
			t.Fatalf(
				"removed=%t released=%t writes=%d",
				state.removed,
				state.released,
				state.writes,
			)
		}
	}
}

func TestBrowseDiscardsResultsOnReferenceReleaseFailure(t *testing.T) {
	server, state := newObjectCleanupServer(t, "release")
	conn := server.conn.(*objectCleanupConnection)
	result, err := conn.browseItemIDs(t.Context(), browseQuery{kind: binding.BrowseTypeFlat})
	if result != nil || !errors.Is(err, state.cleanupErr) {
		t.Fatalf("browse returned %v, error=%v", result, err)
	}
	if !state.released || !state.closed["browse"] || !state.closed["remote"] {
		t.Fatalf("incomplete cleanup: %+v", state)
	}
}

func TestItemPropertiesPreserveResultsAfterCleanupFailure(t *testing.T) {
	for _, failure := range []string{"release", "properties close", "remote close"} {
		t.Run(failure, func(t *testing.T) {
			server, state := newObjectCleanupServer(t, failure)
			result, err := server.ItemProperties(t.Context(), "Pump.Value")
			if !errors.Is(err, state.cleanupErr) {
				t.Fatalf("lost cleanup error: %v", err)
			}
			want := Variant{Type: VTBSTR, Value: "Pump speed"}
			if len(result) != 2 || result[0].ID != 101 || result[0].Variant != want ||
				result[0].Name != "Item Description" ||
				result[0].DataType != VTBSTR ||
				result[0].Error != nil {
				t.Fatalf("lost property result: %+v", result)
			}
			hr, ok := errors.AsType[*HRESULTError](result[1].Error)
			if !ok || hr.ItemID != "Pump.Value" || hr.Code != 0xc0040203 ||
				result[1].Variant != (Variant{}) {
				t.Fatalf("lost property failure: %+v", result[1])
			}
			if !state.released || !state.closed["remote"] || !state.closed["properties"] {
				t.Fatalf("incomplete cleanup: %+v", state)
			}
		})
	}
}

func TestObjectReadFailureReturnsNoResultAndPreservesCleanupError(t *testing.T) {
	for _, operation := range []string{"read", "properties"} {
		t.Run(operation, func(t *testing.T) {
			server, state := newObjectCleanupServer(t, "release")
			state.readErr = io.ErrUnexpectedEOF
			var err error
			if operation == "read" {
				var result *ReadResult
				result, err = server.ReadItem(t.Context(), "Pump.Value")
				if result != nil {
					t.Fatalf("returned failed read: %+v", result)
				}
			} else {
				var result []ItemProperty
				result, err = server.ItemProperties(t.Context(), "Pump.Value")
				if result != nil {
					t.Fatalf("returned failed properties: %+v", result)
				}
			}
			if !errors.Is(err, state.readErr) || !errors.Is(err, state.cleanupErr) {
				t.Fatalf("lost operation or cleanup error: %v", err)
			}
		})
	}
}

func TestItemPropertiesPreserveEmptyResultAfterCleanupFailure(t *testing.T) {
	server, state := newObjectCleanupServer(t, "release")
	state.emptyProperties = true
	result, err := server.ItemProperties(t.Context(), "Pump.Value")
	if result == nil || len(result) != 0 || !errors.Is(err, state.cleanupErr) {
		t.Fatalf("lost empty property result: %+v, %v", result, err)
	}
}

func TestEnumerationObjectLifetime(t *testing.T) {
	for _, mode := range []string{"ping", "no ping", "canceled"} {
		t.Run(mode, func(t *testing.T) {
			server, state := newObjectCleanupServer(t, "")
			flags := uint32(0)
			if mode == "no ping" {
				flags = sorfNoPing
			}
			state.browsePointer = groupSetupReference(t, flags)
			copy(state.browsePointer.Data[8:], enumStringSyntaxUUID.EncodeBinary())
			state.hasMatches = true
			if mode == "canceled" {
				state.readErr = context.Canceled
			}
			wire := &pingClient{}
			p := newObjectPinger()
			p.client = wire
			server.conn.(*objectCleanupConnection).pinger.Store(p)
			_, err := server.BrowseFlat(t.Context(), "")
			if !errors.Is(err, state.readErr) || !state.released || !state.closed["enumerator"] {
				t.Fatalf("err=%v state=%+v", err, state)
			}
			if mode == "no ping" {
				if len(wire.calls) != 0 {
					t.Fatal(wire.calls)
				}
				return
			}
			if len(wire.calls) != 2 || len(wire.calls[0].AddToSet) != 1 ||
				wire.calls[0].AddToSet[0] != 2 ||
				len(wire.calls[1].DeleteFromSet) != 1 ||
				wire.calls[1].DeleteFromSet[0] != 2 {
				t.Fatal(wire.calls)
			}
		})
	}
}

func TestBrowseTimeoutRequestingEnumerator(t *testing.T) {
	server, state := newObjectCleanupServer(t, "request enumerator")
	_, err := server.BrowseFlat(t.Context(), "")
	if !errors.Is(err, context.DeadlineExceeded) ||
		!strings.Contains(err.Error(), "request browse enumerator") ||
		!state.released {
		t.Fatalf("err=%v released=%v", err, state.released)
	}
}

// Only the enumerator needs pinging on this server.
func newPingableEnumerator(t *testing.T) (*Server, *objectCleanupState, *lifecyclePingConn) {
	t.Helper()
	server, state := newObjectCleanupServer(t, "")
	state.browsePointer = groupSetupReference(t, 0)
	copy(state.browsePointer.Data[8:], enumStringSyntaxUUID.EncodeBinary())
	state.hasMatches = true
	conn := server.conn.(*objectCleanupConnection)
	conn.serverFlags = sorfNoPing
	return server, state, startTestKeepalive(t, conn.dcomConn)
}

func TestRepeatedBrowseStartsFreshPingSets(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server, _, wire := newPingableEnumerator(t)
		for range 2 {
			if _, err := server.BrowseFlat(t.Context(), ""); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Minute)
			synctest.Wait()
		}
		if wire.pings != 0 || len(wire.changes) != 4 {
			t.Fatalf("pings=%d changes=%v", wire.pings, wire.changes)
		}
		for i := 0; i < len(wire.changes); i += 2 {
			add, del := wire.changes[i], wire.changes[i+1]
			if add.SetID != 0 || add.SequenceNum != 1 || del.SetID != 123 || del.SequenceNum != 2 {
				t.Fatalf("unexpected ping set lifetime: add=%+v del=%+v", add, del)
			}
		}
	})
}

func TestBrowseCleanupSurvivesPingGateTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server, state, wire := newPingableEnumerator(t)
		conn := server.conn.(*objectCleanupConnection)
		p := conn.pinger.Load()
		bind := conn.bind
		unblock := make(chan struct{})
		conn.bind = func(ctx context.Context, iid *uuid.UUID) (dcerpc.Conn, error) {
			if iid.Equals(enumStringSyntaxUUID) {
				// Simulate another operation holding the gate past the cleanup deadline.
				if err := p.acquire(ctx); err != nil {
					return nil, err
				}
				go func() {
					<-unblock
					p.release()
				}()
			}
			return bind(ctx, iid)
		}
		_, err := server.BrowseFlat(t.Context(), "")
		changesBeforeRelease := len(wire.changes)
		close(unblock)
		if !errors.Is(err, context.DeadlineExceeded) || !state.released ||
			changesBeforeRelease != 1 {
			t.Fatalf("browse=%v released=%t changes=%d", err, state.released, changesBeforeRelease)
		}
		conn.groupOps.Wait()
		if len(wire.changes) != 2 || len(wire.changes[1].DeleteFromSet) != 1 ||
			wire.changes[1].DeleteFromSet[0] != 2 || p.set != 0 || conn.keepaliveError() != nil {
			t.Fatalf(
				"pending release: changes=%v set=%d health=%v",
				wire.changes,
				p.set,
				conn.keepaliveError(),
			)
		}
	})
}

func TestCanceledBrowseWithUnconfirmedPingRequiresReconnect(t *testing.T) {
	server, state, wire := newPingableEnumerator(t)
	call, cancel := context.WithCancel(t.Context())
	defer cancel()
	wire.afterAdd = cancel
	wire.changeErr = context.Canceled
	_, err := server.BrowseFlat(call, "")
	if !errors.Is(err, context.Canceled) || !state.released {
		t.Fatalf("browse=%v released=%t", err, state.released)
	}
	if _, err := server.Status(t.Context()); !errors.Is(err, context.Canceled) {
		t.Fatalf("unconfirmed registration did not invalidate the session: %v", err)
	}
}

func TestServerQueriesRejectForeignExporter(t *testing.T) {
	for _, op := range []string{"browse", "properties"} {
		t.Run(op, func(t *testing.T) {
			server, state := newObjectCleanupServer(t, "")
			state.queryOXID = 2
			var err error
			if op == "browse" {
				_, err = server.BrowseFlat(t.Context(), "")
			} else {
				_, err = server.ItemProperties(t.Context(), "Pump.Value")
			}
			if err == nil || state.released || !state.closed["remote"] || state.closed[op] {
				t.Fatalf("error=%v released=%t closed=%v", err, state.released, state.closed)
			}
		})
	}
}
