package opcda

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"testing"

	"github.com/oiweiwei/go-msrpc/dcerpc"
	"github.com/oiweiwei/go-msrpc/midl/uuid"
	"github.com/oiweiwei/go-msrpc/msrpc/dcom"
	rem "github.com/oiweiwei/go-msrpc/msrpc/dcom/iremunknown/v0"
	"github.com/oiweiwei/go-msrpc/msrpc/dcom/oaut"
	"github.com/oiweiwei/go-msrpc/ndr"
	props "github.com/oiweiwei/go-opcda/opc/opcda/iopcitemproperties/v0"
)

// Inject only interface binding; exercise the real operation and deferred cleanup.
type objectCleanupConnection struct {
	*dcomConn
	bind func(context.Context, *uuid.UUID) (dcerpc.Conn, error)
}

func (c *objectCleanupConnection) readItem(ctx context.Context, id string) (*ReadResult, error) {
	return c.readItemWithBind(ctx, id, c.bind)
}

func (c *objectCleanupConnection) browseItemIDs(
	ctx context.Context,
	filter string,
) ([]string, error) {
	return c.browseItemIDsWithBind(ctx, filter, c.bind)
}

func (c *objectCleanupConnection) itemProperties(
	ctx context.Context,
	id string,
) ([]ItemProperty, error) {
	return c.itemPropertiesWithBind(ctx, id, c.bind)
}

type objectCleanupState struct {
	failure         string
	cleanupErr      error
	readErr         error
	emptyProperties bool
	browseRequest   []byte
	browsePointer   *dcom.InterfacePointer
	reference       *dcom.InterfacePointer
	closed          map[string]bool
	released        bool
	removed         bool
}

type objectCleanupRPC struct {
	dcerpc.Conn
	state *objectCleanupState
	role  string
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
			return operationResponse(op, &rem.RemoteQueryInterfaceResponse{
				IIDsCount: 1,
				QueryInterfaceResults: []*dcom.RemoteQueryInterfaceResult{{
					Std: &dcom.StdObjectReference{
						OXID: 1, IPID: &dcom.IPID{Data1: 12}, PublicReferencesCount: 1,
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
	case *browseIDsResponse:
		data, err := ndr.Marshal(local.req)
		if err != nil {
			return err
		}
		c.state.browseRequest = data
		*response = browseIDsResponse{pointer: c.state.browsePointer, hresult: 1}
	case *addGroupResp:
		*response = addGroupResp{ServerHandle: 3, GroupIface: c.state.reference}
	case *addOneResponse:
		*response = addOneResponse{handle: 1, hasResult: true, hasError: true}
	case *readOneResponse:
		if c.state.readErr != nil {
			return c.state.readErr
		}
		wire := readFixture()
		binary.LittleEndian.PutUint64(wire[20:], 116444736010000000)
		binary.LittleEndian.PutUint16(wire[28:], 0x18)
		return ndr.Unmarshal(wire, response)
	case *hresultResponse:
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
			available.DataTypes = []uint16{VTBSTR, VTBSTR}
		}
		return operationResponse(op, available)
	case *propertyValuesResponse:
		if c.state.readErr != nil {
			return c.state.readErr
		}
		value, err := writeVariant("Pump speed")
		if err != nil {
			return err
		}
		return operationResponse(op, &props.GetItemPropertiesResponse{
			That: &dcom.ORPCThat{}, Count: 2, Return: 1,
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
		failure: failure, cleanupErr: errors.New("cleanup failed"),
		reference: groupSetupReference(t, 0x1000), closed: make(map[string]bool),
	}
	conn := &objectCleanupConnection{
		dcomConn: &dcomConn{
			rpcCtx: t.Context(), serverOXID: 1, remoteUnknown: &dcom.IPID{Data1: 9},
			serverConn: &objectCleanupRPC{state: state, role: "server"},
		},
		bind: func(_ context.Context, iid *uuid.UUID) (dcerpc.Conn, error) {
			var role string
			switch {
			case iid.Equals(browseIID):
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
			copy(pointer.Data[8:], enumStringIID.EncodeBinary())
			state.browsePointer = pointer
		}
		ids, err := server.BrowseItemIDsFiltered(t.Context(), tt.filter)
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
			result, err := server.ReadItem(t.Context(), "Pump.Value")
			if !errors.Is(err, state.cleanupErr) {
				t.Fatalf("lost cleanup error: %v", err)
			}
			if result == nil || result.ItemID != "Pump.Value" || result.Value != float32(12.5) ||
				result.Quality != 0x18 || result.SourceTimestampMs != 1000 || result.Error != nil {
				t.Fatalf("lost read result: %+v", result)
			}
			if !state.released || !state.removed || !state.closed["remote"] ||
				!state.closed["item"] || !state.closed["sync"] {
				t.Fatalf("incomplete cleanup: %+v", state)
			}
		})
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
			if len(result) != 2 || result[0].ID != 101 || result[0].Value != "Pump speed" ||
				result[0].Name != "Item Description" || result[0].DataType != VTBSTR || result[0].Error != nil {
				t.Fatalf("lost property result: %+v", result)
			}
			hr, ok := errors.AsType[*HRESULTError](result[1].Error)
			if !ok || hr.ItemID != "Pump.Value" || hr.Code != 0xc0040203 || result[1].Value != nil {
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
