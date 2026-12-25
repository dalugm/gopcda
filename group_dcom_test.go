package opcda

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oiweiwei/go-msrpc/dcerpc"
	"github.com/oiweiwei/go-msrpc/msrpc/dcom"
	"github.com/oiweiwei/go-msrpc/msrpc/dtyp"
	binding "github.com/oiweiwei/go-opcda/opc/opcda"
	syncio "github.com/oiweiwei/go-opcda/opc/opcda/iopcsyncio/v0"
)

type batchConn struct {
	dcerpc.Conn
	calls     atomic.Int32
	active    atomic.Int32
	overlap   atomic.Bool
	fail      error
	lastWrite []uint32
}

func (c *batchConn) Invoke(
	ctx context.Context,
	op dcerpc.Operation,
	opts ...dcerpc.CallOption,
) error {
	if c.active.Add(1) != 1 {
		c.overlap.Store(true)
	}
	defer c.active.Add(-1)
	c.calls.Add(1)
	if c.fail != nil {
		return c.fail
	}
	call := op.(*opcOp)
	switch r := call.resp.(type) {
	case *batchReadResponse:
		req := call.req.(*syncio.ReadRequest)
		r.errors = make([]int32, len(req.Server))
		r.states = make([]*binding.ItemState, len(req.Server))
		for i, h := range req.Server {
			v, _ := writeVariant(Variant{Type: VTR4, Value: float32(h)})
			r.states[i] = &binding.ItemState{
				DataValue: v,
				Quality:   0xc0,
				Timestamp: &dtyp.Filetime{},
			}
		}
	case *batchWriteResponse:
		req := call.req.(*batchWriteRequest)
		c.lastWrite = append([]uint32{}, req.handles...)
		r.errors = make([]int32, len(req.handles))
		if len(r.errors) > 1 {
			r.errors[1] = int32(-1073479674)
			r.hresult = sFalse
		}
	case *batchAddResponse:
		req := call.req.(*batchAddRequest)
		r.items = make([]*binding.ItemResult, len(req.ids))
		r.errors = make([]int32, len(req.ids))
		for i, id := range req.ids {
			r.items[i] = &binding.ItemResult{Server: req.clients[i], AccessRights: 3}
			if id == "missing" {
				r.errors[i] = -1
				r.hresult = sFalse
			}
		}
	}
	return nil
}

func testPersistent() (*dcomConn, *persistentGroup, *batchConn) {
	wire := &batchConn{}
	g := newPersistentGroup()
	g.handle = 1
	g.syncConn = wire
	g.itemConn = wire
	g.syncIPID = &dcom.IPID{}
	g.itemIPID = &dcom.IPID{}
	c := &dcomConn{nextGroupID: 1, groups: map[int]*persistentGroup{1: g}}
	return c, g, wire
}

func TestPersistentReadBatches(t *testing.T) {
	c, g, wire := testPersistent()
	ids := make([]string, 1000)
	for i := range ids {
		ids[i] = fmt.Sprintf("tag%d", i)
		g.items[ids[i]] = registeredItem{handle: uint32(i + 1), rights: 3}
	}
	for _, tt := range []struct {
		size  int
		calls int32
	}{{0, 2}, {1000, 1}} {
		c.cfg = ServerConfig{BatchSize: tt.size, BrowsePageSize: 1}
		for range 5 {
			before := wire.calls.Load()
			values, err := c.readItems(t.Context(), 1, ids, true)
			if err != nil || len(values) != len(ids) ||
				values[len(ids)-1].Variant != (Variant{Type: VTR4, Value: float32(len(ids))}) {
				t.Fatalf("values=%d err=%v", len(values), err)
			}
			if got := wire.calls.Load() - before; got != tt.calls {
				t.Fatalf("batch size %d: got %d RPCs per cycle, want %d", tt.size, got, tt.calls)
			}
		}
	}
}

func TestGroupReadWriteSerialization(t *testing.T) {
	c, g, wire := testPersistent()
	g.items["A"] = registeredItem{handle: 1, rights: 3}
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Go(func() {
			if i%2 == 0 {
				if _, err := c.readItems(context.Background(), 1, []string{"A"}, true); err != nil {
					t.Error(err)
				}
			} else {
				if _, err := c.writeItems(
					context.Background(),
					1,
					[]WriteRequest{{ItemID: "A", Variant: Variant{Type: VTR4, Value: float32(1)}}},
				); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	if wire.overlap.Load() || wire.calls.Load() != 40 {
		t.Fatal("group calls overlapped or were lost")
	}
}

func TestBatchAddPartialAndDuplicate(t *testing.T) {
	c, g, wire := testPersistent()
	out, err := c.addItems(context.Background(), 1, []string{"A", "missing", "A", ""})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 4 || out[0].Error != nil || out[1].Error == nil ||
		out[2].ServerHandle != out[0].ServerHandle ||
		out[3].Error == nil {
		t.Fatalf("%+v", out)
	}
	out[0].ServerHandle = 999 // exported metadata must not mutate transport handles.
	again, err := c.addItems(context.Background(), 1, []string{"A"})
	if err != nil || again[0].ServerHandle != g.items["A"].handle || wire.calls.Load() != 1 {
		t.Fatal("duplicate re-added or internal handle changed")
	}
}

func TestBatchAddRejectsInvalidUTF8WithoutChangingItemIdentity(t *testing.T) {
	c, persistent, wire := testPersistent()
	g := &Group{server: &Server{ctx: t.Context(), conn: c}, id: 1}
	ids := []string{"Pump.\xff", "Pump.\ufffd", "Pump.\U0001f600"}
	items, err := g.AddItems(t.Context(), ids)
	if err != nil || len(items) != 3 {
		t.Fatalf("items=%v err=%v", items, err)
	}
	if items[0].Error == nil || items[1].Error != nil || items[2].Error != nil {
		t.Fatalf("invalid UTF-8 accepted or valid Unicode rejected: %+v", items)
	}
	if _, registered := persistent.items[ids[0]]; registered || len(persistent.items) != 2 ||
		wire.calls.Load() != 1 {
		t.Fatal("invalid ItemID reached registration")
	}
	for i := range items {
		if items[i].ItemID != ids[i] {
			t.Fatal("ItemID was rewritten")
		}
	}
	outcomes, err := g.WriteItems(
		t.Context(),
		[]WriteRequest{{ItemID: ids[0], Variant: Variant{Type: VTR4, Value: float32(1)}}},
	)
	if err != nil || !errors.Is(outcomes[0].Error, ErrWriteNotAttempted) ||
		wire.calls.Load() != 1 {
		t.Fatalf(
			"write to invalid ItemID reached a different registered point: %v %v",
			outcomes,
			err,
		)
	}
}

func TestWriteItemsTargetsOnlySuppliedIDs(t *testing.T) {
	c, g, wire := testPersistent()
	group := &Group{server: &Server{ctx: t.Context(), conn: c}, id: 1}
	g.items["A"] = registeredItem{handle: 1}
	g.items["B"] = registeredItem{handle: 2}
	for _, values := range [][]WriteRequest{nil, {}} {
		results, err := group.WriteItems(t.Context(), values)
		if err != nil || len(results) != 0 || wire.calls.Load() != 0 {
			t.Fatalf("empty write returned %v, %v with %d calls", results, err, wire.calls.Load())
		}
	}

	results, err := group.WriteItems(
		t.Context(),
		[]WriteRequest{{ItemID: "B", Variant: Variant{Type: VTR4, Value: float32(1)}}},
	)
	if err != nil || len(results) != 1 || results[0].ItemID != "B" || results[0].Error != nil ||
		results[0].Status != WriteOK {
		t.Fatalf("unexpected results: %v, %v", results, err)
	}
	if wire.calls.Load() != 1 || len(wire.lastWrite) != 1 || wire.lastWrite[0] != 2 {
		t.Fatalf("write calls=%d handles=%v", wire.calls.Load(), wire.lastWrite)
	}
}

func TestWriteItemsPreservesOrderAndRejectsDuplicatesAcrossBatches(t *testing.T) {
	c, g, wire := testPersistent()
	c.cfg.BatchSize = 1
	group := &Group{server: &Server{ctx: t.Context(), conn: c}, id: 1}
	g.items["A"] = registeredItem{handle: 1}
	g.items["B"] = registeredItem{handle: 2}
	g.items["C"] = registeredItem{handle: 3}
	g.items["D"] = registeredItem{handle: 4}
	requests := []WriteRequest{
		{ItemID: "B", Variant: Variant{Type: VTBool, Value: false}},
		{ItemID: "C", Variant: Variant{Type: VTInt, Value: int32(7)}},
		{ItemID: "D", Variant: Variant{Type: VTR4, Value: float64(1)}},
		{ItemID: "A", Variant: Variant{Type: VTI4, Value: int32(7)}},
		{ItemID: "B", Variant: Variant{Type: VTBool, Value: true}},
	}
	wantWrites := []WriteRequest{requests[1], requests[3]}
	g.syncConn = &outcomeBatchConn{
		batchConn: wire,
		afterInvoke: func(op dcerpc.Operation, call int32) error {
			req := op.(*opcOp).req.(*batchWriteRequest)
			if call > 2 || len(req.handles) != 1 || len(req.values) != 1 {
				t.Fatalf("unexpected write %d: %+v", call, req)
			}
			want := wantWrites[call-1]
			if req.handles[0] != g.items[want.ItemID].handle ||
				req.values[0].VT != uint16(want.Variant.Type) {
				t.Fatalf("write %d: got %+v, want %+v", call, req, want)
			}
			return nil
		},
	}
	results, err := group.WriteItems(t.Context(), requests)
	if err != nil || len(results) != len(requests) || wire.calls.Load() != 2 {
		t.Fatalf("WriteItems = %v, %v, calls = %d", results, err, wire.calls.Load())
	}
	for i, result := range results {
		if result.ItemID != requests[i].ItemID {
			t.Fatalf("result %d = %q, want %q", i, result.ItemID, requests[i].ItemID)
		}
		switch result.ItemID {
		case "B", "D":
			if !errors.Is(result.Error, ErrWriteNotAttempted) {
				t.Errorf("expected local rejection at %d, got %+v", i, result)
			}
		default:
			if result.Error != nil || result.Status != WriteOK {
				t.Errorf("expected acknowledgement at %d, got %+v", i, result)
			}
		}
	}
}

func TestBatchWritePartialAndNoRetry(t *testing.T) {
	c, g, wire := testPersistent()
	group := &Group{server: &Server{ctx: t.Context(), conn: c}, id: 1}
	g.syncConn = &outcomeBatchConn{
		batchConn: wire,
		afterInvoke: func(op dcerpc.Operation, _ int32) error {
			op.(*opcOp).resp.(*batchWriteResponse).errors[0] = int32(WriteClamped)
			return nil
		},
	}
	g.items["A"] = registeredItem{handle: 1, rights: 3}
	g.items["B"] = registeredItem{handle: 2, rights: 3}
	g.items["C"] = registeredItem{handle: 3, rights: 1}
	result, err := group.WriteItems(
		context.Background(),
		[]WriteRequest{
			{ItemID: "A", Variant: Variant{Type: VTR4, Value: float32(1)}},
			{ItemID: "B", Variant: Variant{Type: VTR8, Value: float64(2)}},
			{ItemID: "C", Variant: Variant{Type: VTR4, Value: float32(1)}},
			{ItemID: "missing", Variant: Variant{Type: VTR4, Value: float32(1)}},
		},
	)
	if err != nil || len(result) != 4 {
		t.Fatalf("unexpected group write: %v, %v", result, err)
	}
	if result[0].Error != nil || result[0].Status != WriteClamped ||
		result[2].Error != nil || result[2].Status != WriteOK {
		t.Fatalf("lost acknowledgements: %v", result)
	}
	if result[1].Error == nil ||
		!errors.Is(result[3].Error, ErrItemNotRegistered) {
		t.Fatalf("lost item errors: %v", result)
	}
	if len(wire.lastWrite) != 3 || wire.lastWrite[0] != 1 || wire.lastWrite[1] != 2 ||
		wire.lastWrite[2] != 3 {
		t.Fatal("write ordering or filtering incorrect")
	}
	wire.fail = errors.New("transport timeout")
	before := wire.calls.Load()
	result, err = group.WriteItems(
		context.Background(),
		[]WriteRequest{{ItemID: "A", Variant: Variant{Type: VTR4, Value: float32(1)}}},
	)
	if !errors.Is(err, wire.fail) || !errors.Is(result[0].Error, ErrWriteOutcomeUnknown) ||
		wire.calls.Load() != before+1 {
		t.Fatal("lost failure or retried write")
	}
}

func TestRemovedGroupAndCancelledRead(t *testing.T) {
	c, g, wire := testPersistent()
	g.closed = true
	if _, err := c.readItems(context.Background(), 1, []string{"A"}, true); err == nil {
		t.Fatal("read closed group")
	}
	g.closed = false
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.readItems(ctx, 1, []string{"A"}, true); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if wire.calls.Load() != 0 {
		t.Fatal("sent canceled read")
	}
}

type groupLifecycleConn struct {
	connection
	started chan struct{}
	closed  bool
}

func (c *groupLifecycleConn) addGroup(
	ctx context.Context,
	_ string,
	_ int64,
	_ float32,
) (*Group, error) {
	close(c.started)
	<-ctx.Done()
	return nil, ctx.Err()
}
func (c *groupLifecycleConn) closeContext(context.Context) error { c.closed = true; return nil }
func TestCloseCancelsGroupCreation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	c := &groupLifecycleConn{started: make(chan struct{})}
	s := &Server{ctx: ctx, cancel: cancel, conn: c}
	done := make(chan error, 1)
	go func() { _, err := s.AddGroup(context.Background(), "test", 500*time.Millisecond, 0); done <- err }()
	<-c.started
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if !c.closed {
		t.Fatal("transport was not closed")
	}
}

func (c *batchConn) Close(context.Context) error { return nil }

func TestFailedRemovalRetainedForClose(t *testing.T) {
	c, g, wire := testPersistent()
	c.serverConn = wire
	c.serverIPID = &dcom.IPID{}
	wire.fail = context.DeadlineExceeded
	if removed, err := c.removeGroup(context.Background(), 1); !removed || err == nil {
		t.Fatal("expected retired handle with a remote cleanup failure")
	}
	if c.pendingRemovals[g.handle] == nil {
		t.Fatal("lost pending server removal")
	}
	wire.fail = nil
	before := wire.calls.Load()
	if err := c.closeContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	if wire.calls.Load() != before+1 {
		t.Fatal("Close did not retry server removal")
	}
}

type removalConn struct {
	dcerpc.Conn
	entered         chan struct{}
	resume          chan struct{}
	transportClosed chan struct{}
}

func (c *removalConn) Invoke(
	ctx context.Context,
	op dcerpc.Operation,
	opts ...dcerpc.CallOption,
) error {
	close(c.entered)
	<-c.resume
	return nil
}
func (c *removalConn) Close(context.Context) error { close(c.transportClosed); return nil }
func TestCloseWaitsForInFlightRemoval(t *testing.T) {
	wire := &removalConn{
		entered:         make(chan struct{}),
		resume:          make(chan struct{}),
		transportClosed: make(chan struct{}),
	}
	g := newPersistentGroup()
	g.handle = 1
	c := &dcomConn{
		groups:     map[int]*persistentGroup{1: g},
		serverConn: wire,
		serverIPID: &dcom.IPID{},
	}
	removed := make(chan error, 1)
	go func() {
		_, err := c.removeGroup(context.Background(), 1)
		removed <- err
	}()
	<-wire.entered
	closed := make(chan error, 1)
	go func() { closed <- c.closeContext(context.Background()) }()
	select {
	case <-wire.transportClosed:
		close(wire.resume)
		t.Fatal("transport closed while removal still in flight")
	case <-time.After(50 * time.Millisecond):
	}
	close(wire.resume)
	if err := <-removed; err != nil {
		t.Fatal(err)
	}
	if err := <-closed; err != nil {
		t.Fatal(err)
	}
}
