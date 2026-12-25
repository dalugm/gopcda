package opcda

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/oiweiwei/go-msrpc/dcerpc"
	"github.com/oiweiwei/go-msrpc/midl/uuid"
	"github.com/oiweiwei/go-msrpc/msrpc/dcom"
	ienumstring "github.com/oiweiwei/go-msrpc/msrpc/dcom/urlmon/ienumstring/v0"
	"github.com/oiweiwei/go-msrpc/ndr"
	binding "github.com/oiweiwei/go-opcda/opc/opcda"
	browse "github.com/oiweiwei/go-opcda/opc/opcda/iopcbrowseserveraddressspace/v0"
)

type hierarchyFixture struct {
	position              string
	moves, names, lookups []string
	queries               []browseQuery
	pageSizes             []uint32
	offset                int
	fullIDs               map[string]string
	moveErr               error
	moveHRESULT           int32
	lookupReply           []byte
	beforeLookup          func()
}

type hierarchyRPC struct {
	dcerpc.Conn
	fixture *hierarchyFixture
}

func (c *hierarchyRPC) Invoke(
	ctx context.Context,
	op dcerpc.Operation,
	opts ...dcerpc.CallOption,
) error {
	local := op.(*opcOp)
	f := c.fixture
	switch r := local.resp.(type) {
	case *browse.ChangeBrowsePositionResponse:
		var req browse.ChangeBrowsePositionRequest
		if err := roundTripBrowseRequest(local, &req); err != nil {
			return err
		}
		if req.BrowseDirection != binding.BrowseDirectionTo {
			return errors.New("expected absolute browse position")
		}
		f.moves = append(f.moves, req.String)
		if f.moveErr != nil {
			return f.moveErr
		}
		if f.moveHRESULT == 0 {
			f.position = req.String
		}
		return operationResponse(
			op,
			&browse.ChangeBrowsePositionResponse{That: &dcom.ORPCThat{}, Return: f.moveHRESULT},
		)
	case *browse.BrowseOPCItemIDsResponse:
		f.offset = 0
		var req browse.BrowseOPCItemIDsRequest
		if err := roundTripBrowseRequest(local, &req); err != nil {
			return err
		}
		f.queries = append(
			f.queries,
			browseQuery{kind: req.BrowseFilterType, parent: f.position, filter: req.FilterCriteria},
		)
	case *enumNextResponse:
		req := local.req.(*ienumstring.NextRequest)
		if req.Count == 0 || r.requested != req.Count {
			return errors.New("unexpected browse page size")
		}
		f.pageSizes = append(f.pageSizes, req.Count)
		n := min(int(req.Count), len(f.names)-f.offset)
		page := f.names[f.offset : f.offset+n]
		f.offset += n
		resp := &ienumstring.NextResponse{
			That: &dcom.ORPCThat{}, Count: req.Count, Entries: page, Fetched: uint32(n),
		}
		if resp.Fetched < req.Count {
			resp.Return = sFalse
		}
		return operationResponse(op, resp)
	case *browse.GetItemIDResponse:
		var req browse.GetItemIDRequest
		if err := roundTripBrowseRequest(local, &req); err != nil {
			return err
		}
		if f.beforeLookup != nil {
			f.beforeLookup()
		}
		f.lookups = append(f.lookups, req.ItemDataID)
		if _, ok := f.fullIDs[req.ItemDataID]; !ok && f.lookupReply != nil {
			return ndr.Unmarshal(f.lookupReply, r)
		}
		return operationResponse(
			op,
			&browse.GetItemIDResponse{That: &dcom.ORPCThat{}, ItemID: f.fullIDs[req.ItemDataID]},
		)
	}
	return c.Conn.Invoke(ctx, op, opts...)
}

func roundTripBrowseRequest(op *opcOp, req ndr.Unmarshaler) error {
	b, err := ndr.Marshal(op.req)
	if err != nil {
		return err
	}
	return ndr.Unmarshal(b, req)
}

func newHierarchyServer(
	t *testing.T,
	kind binding.NamespaceType,
) (*Server, *hierarchyFixture, *objectCleanupState) {
	t.Helper()
	srv, state := newObjectCleanupServer(t, "")
	state.hasMatches = true
	state.browsePointer = groupSetupReference(t, sorfNoPing)
	copy(state.browsePointer.Data[8:], enumStringSyntaxUUID.EncodeBinary())
	wire, err := ndr.Marshal(
		&browse.QueryOrganizationResponse{That: &dcom.ORPCThat{}, NamespaceType: kind},
	)
	if err != nil {
		t.Fatal(err)
	}
	state.organizationReply = wire
	fixture := &hierarchyFixture{}
	conn := srv.conn.(*objectCleanupConnection)
	bind := conn.bind
	conn.bind = func(ctx context.Context, iid *uuid.UUID) (dcerpc.Conn, error) {
		rpc, err := bind(ctx, iid)
		if err == nil && (iid.Equals(browseSyntaxUUID) || iid.Equals(enumStringSyntaxUUID)) {
			return &hierarchyRPC{Conn: rpc, fixture: fixture}, nil
		}
		return rpc, err
	}
	return srv, fixture, state
}

func TestBrowsePageSize(t *testing.T) {
	for _, tt := range []struct {
		size int
		want []uint32
	}{
		{0, []uint32{128}},
		{2, []uint32{2, 2}},
		{1, []uint32{1, 1, 1, 1}},
	} {
		s, f, _ := newHierarchyServer(t, binding.NamespaceTypeFlat)
		s.conn.(*objectCleanupConnection).cfg = ServerConfig{BatchSize: 9, BrowsePageSize: tt.size}
		f.names = []string{"A", "B", "C"}
		ids, err := s.BrowseFlat(t.Context(), "")
		if err != nil || !slices.Equal(ids, f.names) || !slices.Equal(f.pageSizes, tt.want) {
			t.Fatalf("size %d: ids=%v requests=%v err=%v", tt.size, ids, f.pageSizes, err)
		}
	}
}

func TestHierarchicalBrowse(t *testing.T) {
	s, f, state := newHierarchyServer(t, binding.NamespaceTypeHierarchial)
	s.conn.(*objectCleanupConnection).cfg.BrowsePageSize = 3
	f.names = []string{"Area", "Area"}
	f.fullIDs = map[string]string{"Area": "#42"}
	branches, err := s.BrowseBranches(t.Context(), "", "Area*")
	if err != nil || !slices.Equal(branches, []string{"#42"}) {
		t.Fatalf("branches=%v err=%v", branches, err)
	}
	f.names = []string{"TagB", "TagA", "TagB", "TagC"}
	f.fullIDs = map[string]string{
		"TagA": "[42]:\u03b2",
		"TagB": "[42]:\u03b1",
		"TagC": "[42]:\u03b2",
	}
	leaves, err := s.BrowseLeaves(t.Context(), branches[0], "Tag*")
	if err != nil || !slices.Equal(leaves, []string{"[42]:\u03b1", "[42]:\u03b2"}) {
		t.Fatalf("leaves=%v err=%v", leaves, err)
	}
	f.names = []string{"full.id"}
	ids, err := s.BrowseFlat(t.Context(), "full*")
	if err != nil || !slices.Equal(ids, f.names) {
		t.Fatalf("flat=%v err=%v", ids, err)
	}
	want := []browseQuery{
		{kind: binding.BrowseTypeBranch, filter: "Area*"},
		{kind: binding.BrowseTypeLeaf, parent: "#42", filter: "Tag*"},
		{kind: binding.BrowseTypeFlat, filter: "full*"},
	}
	if !slices.Equal(f.pageSizes, []uint32{3, 3, 3, 3}) ||
		!slices.Equal(f.queries, want) || !slices.Equal(f.moves, []string{"#42", ""}) ||
		!slices.Equal(f.lookups, []string{"Area", "TagA", "TagB", "TagC"}) ||
		!state.released || !state.closed["enumerator"] {
		t.Fatalf("fixture=%+v state=%+v", f, state)
	}
}

func TestHierarchicalBrowseRejectsFlatNamespace(t *testing.T) {
	s, f, state := newHierarchyServer(t, binding.NamespaceTypeFlat)
	for _, list := range []func(context.Context, string, string) ([]string, error){s.BrowseBranches, s.BrowseLeaves} {
		if ids, err := list(t.Context(), "parent", "Tag*"); err == nil || ids != nil ||
			!strings.Contains(err.Error(), "flat namespace") || !state.released {
			t.Fatalf("ids=%v err=%v released=%v", ids, err, state.released)
		}
	}
	if len(f.moves) != 0 || len(f.queries) != 0 {
		t.Fatalf("unexpected browse calls %+v", f)
	}
}

func TestBrowseRejectsEnumerationAfterUnconfirmedMove(t *testing.T) {
	s, f, _ := newHierarchyServer(t, binding.NamespaceTypeHierarchial)
	f.moveErr = context.DeadlineExceeded
	ids, err := s.BrowseLeaves(t.Context(), "A", "")
	if ids != nil || !errors.Is(err, f.moveErr) || !errors.Is(err, ErrBrowsePositionUnknown) {
		t.Fatalf("ids=%v err=%v", ids, err)
	}

	// The server still has the first move pending when the client asks for B.
	conn := s.conn.(*objectCleanupConnection)
	bind := conn.bind
	conn.bind = func(context.Context, *uuid.UUID) (dcerpc.Conn, error) {
		t.Fatal("bound an interface to enumerate with an unresolved move")
		return nil, nil
	}
	ids, err = s.BrowseLeaves(t.Context(), "B", "")
	if ids != nil || !errors.Is(err, ErrBrowsePositionUnknown) || errors.Is(err, f.moveErr) {
		t.Fatalf("second branch: ids=%v err=%v", ids, err)
	}
	f.position = "A" // The timed-out move completes late, without a reply.
	if _, err := s.BrowseBranches(t.Context(), "", ""); !errors.Is(err, ErrBrowsePositionUnknown) {
		t.Fatalf("branches at root: %v", err)
	}
	if _, err := s.BrowseFlat(t.Context(), ""); !errors.Is(err, ErrBrowsePositionUnknown) {
		t.Fatalf("flat browse: %v", err)
	}
	conn.bind = bind
	if result, err := s.ReadItem(t.Context(), "Pump.Value"); err != nil || result == nil {
		t.Fatalf("independent read: result=%v err=%v", result, err)
	}
	fresh, _, _ := newHierarchyServer(t, binding.NamespaceTypeHierarchial)
	if _, err := fresh.BrowseLeaves(t.Context(), "B", ""); err != nil {
		t.Fatalf("new session: %v", err)
	}
}

func TestBrowseCanRepositionAfterServerRejectsMove(t *testing.T) {
	s, f, _ := newHierarchyServer(t, binding.NamespaceTypeHierarchial)
	f.moveHRESULT = -1
	ids, err := s.BrowseLeaves(t.Context(), "area", "")
	hr, ok := errors.AsType[*HRESULTError](err)
	if ids != nil || !ok || hr.Code != 0xffffffff || errors.Is(err, ErrBrowsePositionUnknown) {
		t.Fatalf("rejected move: ids=%v err=%v", ids, err)
	}
	f.moveHRESULT = 0
	if _, err := s.BrowseFlat(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.moves, []string{"area", ""}) ||
		!slices.Equal(f.queries, []browseQuery{{kind: binding.BrowseTypeFlat}}) {
		t.Fatalf("unexpected browse calls %+v", f)
	}
}

func TestHierarchicalBrowseGetItemIDFailure(t *testing.T) {
	wire, err := ndr.Marshal(
		&browse.GetItemIDResponse{That: &dcom.ORPCThat{}, ItemID: "unused", Return: -1},
	)
	if err != nil {
		t.Fatal(err)
	}
	for _, response := range [][]byte{wire, wire[:len(wire)-1], nil} {
		s, f, state := newHierarchyServer(t, binding.NamespaceTypeHierarchial)
		f.names = []string{"first", "tag"}
		f.fullIDs = map[string]string{"first": "area#1"}
		f.lookupReply = response // A nil fixture reply returns an empty ItemID with S_OK.
		ids, err := s.BrowseLeaves(t.Context(), "area", "")
		if ids != nil || err == nil || !strings.Contains(err.Error(), "GetItemID") ||
			!state.released {
			t.Fatalf("ids=%v err=%v released=%v", ids, err, state.released)
		}
		if len(response) == len(wire) {
			hr, ok := errors.AsType[*HRESULTError](err)
			if !ok || hr.Code != 0xffffffff {
				t.Fatalf("missing HRESULT in %v", err)
			}
		}
		if _, err := s.BrowseFlat(t.Context(), ""); err != nil {
			t.Fatalf("flat browse after lookup failure: %v", err)
		}
	}
}

func TestHierarchicalBrowseRejectsInvalidInputBeforeBinding(t *testing.T) {
	s, _, state := newHierarchyServer(t, binding.NamespaceTypeHierarchial)
	for _, invalid := range []string{"x\x00y", "\xff"} {
		for _, args := range [][2]string{{invalid, ""}, {"", invalid}} {
			if ids, err := s.BrowseBranches(
				t.Context(),
				args[0],
				args[1],
			); err == nil || ids != nil ||
				state.released {
				t.Fatalf("args=%q ids=%v err=%v released=%v", args, ids, err, state.released)
			}
		}
	}
}

func TestHierarchicalBrowseWaitCanBeCanceled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f, _ := newHierarchyServer(t, binding.NamespaceTypeHierarchial)
		f.names = []string{"tag"}
		f.fullIDs = map[string]string{"tag": "area#1"}
		entered, release := make(chan struct{}), make(chan struct{})
		f.beforeLookup = func() { close(entered); <-release }
		active := make(chan error, 1)
		go func() {
			_, err := s.BrowseLeaves(t.Context(), "area", "")
			active <- err
		}()
		<-entered
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		waiting := make(chan error, 1)
		go func() {
			_, err := s.BrowseFlat(ctx, "")
			waiting <- err
		}()
		synctest.Wait()
		cancel()
		err := <-waiting
		close(release)
		if activeErr := <-active; activeErr != nil || !errors.Is(err, context.Canceled) ||
			!slices.Equal(f.moves, []string{"area"}) || len(f.queries) != 1 {
			t.Fatalf("active=%v waiting=%v fixture=%+v", activeErr, err, f)
		}
	})
}
