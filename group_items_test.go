package opcda

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"testing"
	"testing/synctest"

	"github.com/oiweiwei/go-msrpc/dcerpc"
	"github.com/oiweiwei/go-msrpc/msrpc/dcom"
	binding "github.com/oiweiwei/go-opcda/opc/opcda"
	itemmgt "github.com/oiweiwei/go-opcda/opc/opcda/iopcitemmgt/v0"
)

func TestAccessRights(t *testing.T) {
	for _, tt := range []struct {
		rights AccessRights
		read   bool
		write  bool
	}{
		{0, false, false},
		{AccessRead, true, false},
		{AccessWrite, false, true},
		{AccessRead | AccessWrite, true, true},
		{0x80000000, false, false},
		{0x80000000 | AccessRead, true, false},
	} {
		if tt.rights.CanRead() != tt.read || tt.rights.CanWrite() != tt.write {
			t.Errorf(
				"rights %#x: CanRead() = %t, CanWrite() = %t",
				tt.rights,
				tt.rights.CanRead(),
				tt.rights.CanWrite(),
			)
		}
	}
}

func TestItemAccessConstantsMatchBindings(t *testing.T) {
	if AccessRead != AccessRights(binding.Readable) ||
		AccessWrite != AccessRights(binding.Writeable) {
		t.Fatalf(
			"access constants differ from bindings: read=%#x write=%#x",
			AccessRead,
			AccessWrite,
		)
	}
}

func TestGroupAddItemsPreservesRegistrationMetadata(t *testing.T) {
	c, persistent, wire := testPersistent()
	persistent.nextClientHandle = 0x7fffffff
	g := &Group{server: &Server{ctx: t.Context(), conn: c}, id: 1}
	want := map[string]struct {
		canonical VariantType
		rights    AccessRights
	}{
		"read only":  {VTR8, AccessRead},
		"write only": {VTBool, AccessWrite},
		"array":      {VTArray | VTR4, AccessRead | AccessWrite},
		"empty":      {VTEmpty, 0},
		"unknown":    {0x7fff, AccessRead | 0x80000000},
	}
	persistent.itemConn = &outcomeBatchConn{
		batchConn: wire,
		afterInvoke: func(op dcerpc.Operation, _ int32) error {
			req := op.(*opcOp).req.(*batchAddRequest)
			response := &itemmgt.AddItemsResponse{
				That:   &dcom.ORPCThat{},
				Count:  uint32(len(req.ids)),
				Errors: make([]int32, len(req.ids)),
			}
			for i, id := range req.ids {
				metadata := want[id]
				item := &binding.ItemResult{
					Server:            req.clients[i],
					CanonicalDataType: uint16(metadata.canonical),
					AccessRights:      uint32(metadata.rights),
				}
				if id == "missing" {
					response.Return = sFalse // S_FALSE must preserve successful siblings.
					response.Errors[i] = -1073479673
					item.CanonicalDataType = uint16(VTR8)
					item.AccessRights = uint32(AccessRead | AccessWrite)
				}
				response.AddResults = append(response.AddResults, item)
			}
			return operationResponse(op, response)
		},
	}
	ids := []string{"read only", "write only", "array", "empty", "unknown", "missing", "read only"}
	items, err := g.AddItems(t.Context(), ids)
	if err != nil || len(items) != len(ids) {
		t.Fatalf("AddItems = %+v, %v", items, err)
	}
	for i, item := range items {
		if item.ItemID != ids[i] {
			t.Fatalf("item %d ID = %q, want %q", i, item.ItemID, ids[i])
		}
		if item.ItemID == "missing" {
			hr, ok := errors.AsType[*HRESULTError](item.Error)
			if !ok || hr.Code != 0xc0040007 || item.CanonicalType != 0 || item.AccessRights != 0 ||
				item.ClientHandle != 0 || item.ServerHandle != 0 {
				t.Fatalf("invalid failed-item result: %+v", item)
			}
			continue
		}
		metadata := want[item.ItemID]
		if item.Error != nil || item.CanonicalType != metadata.canonical ||
			item.AccessRights != metadata.rights {
			t.Fatalf("lost registration metadata: %+v", item)
		}
	}
	if items[0].ServerHandle != items[6].ServerHandle || wire.calls.Load() != 1 {
		t.Fatal("duplicate registration did not reuse its handle")
	}
	if items[0].ClientHandle != 0x80000000 || items[0].ServerHandle != 0x80000000 {
		t.Fatalf("lost high bit of registration handles: %+v", items[0])
	}
	// Returned metadata is a snapshot; changing it must not corrupt the cache.
	items[0].CanonicalType, items[0].AccessRights = VTEmpty, AccessWrite
	if items[6].CanonicalType != VTR8 || items[6].AccessRights != AccessRead {
		t.Fatal("modifying an entry changed a duplicate")
	}
	again, err := g.AddItems(t.Context(), ids[:5])
	if err != nil || len(again) != 5 || wire.calls.Load() != 1 {
		t.Fatalf(
			"cached registration issued RPC: items=%+v calls=%d err=%v",
			again,
			wire.calls.Load(),
			err,
		)
	}
	for _, item := range again {
		metadata := want[item.ItemID]
		if item.Error != nil || item.CanonicalType != metadata.canonical ||
			item.AccessRights != metadata.rights {
			t.Fatalf("lost cached metadata: %+v", item)
		}
	}
}

func TestGroupAddItemsPreservesMetadataBeforeBatchFailure(t *testing.T) {
	c, persistent, wire := testPersistent()
	g := &Group{server: &Server{ctx: t.Context(), conn: c}, id: 1}
	persistent.itemConn = &outcomeBatchConn{
		batchConn: wire,
		afterInvoke: func(op dcerpc.Operation, call int32) error {
			if call == 2 {
				return io.ErrUnexpectedEOF
			}
			response := op.(*opcOp).resp.(*batchAddResponse)
			for i := range response.items {
				response.items[i].CanonicalDataType = uint16(VTArray | VTR8)
				response.items[i].AccessRights = uint32(AccessRead)
			}
			return nil
		},
	}
	ids := make([]string, DefaultBatchSize+1)
	for i := range ids {
		ids[i] = fmt.Sprintf("Item%04d", i)
	}
	items, err := g.AddItems(t.Context(), ids)
	if !errors.Is(err, io.ErrUnexpectedEOF) || len(items) != len(ids) || wire.calls.Load() != 2 {
		t.Fatalf("AddItems count=%d calls=%d err=%v", len(items), wire.calls.Load(), err)
	}
	for _, item := range items[:DefaultBatchSize] {
		if item.Error != nil || item.CanonicalType != VTArray|VTR8 ||
			item.AccessRights != AccessRead {
			t.Fatalf("lost completed metadata: %+v", item)
		}
	}
	unconfirmed := items[DefaultBatchSize]
	if unconfirmed.Error == nil || unconfirmed.CanonicalType != 0 || unconfirmed.AccessRights != 0 {
		t.Fatalf("returned unconfirmed metadata: %+v", unconfirmed)
	}
}

type itemRemovalConn struct {
	*batchConn
	removeCalls int
	remove      func(*batchRemoveResponse)
	removed     []uint32
}

func (c *itemRemovalConn) Invoke(
	ctx context.Context,
	op dcerpc.Operation,
	opts ...dcerpc.CallOption,
) error {
	a := op.(*opcOp)
	r, ok := a.resp.(*batchRemoveResponse)
	if !ok {
		return c.batchConn.Invoke(ctx, op, opts...)
	}
	if a.OpNum() != 5 {
		return fmt.Errorf("RemoveItems opnum = %d, want 5", a.OpNum())
	}
	c.removeCalls++
	c.removed = append(c.removed, a.req.(*itemmgt.RemoveItemsRequest).Server...)
	if c.fail != nil {
		return c.fail
	}
	r.errors = make([]int32, r.count)
	if c.remove != nil {
		c.remove(r)
	}
	return nil
}

func removalTestGroup(t *testing.T) (*Group, *persistentGroup, *itemRemovalConn) {
	t.Helper()
	c, persistent, wire := testPersistent()
	transport := &itemRemovalConn{batchConn: wire}
	persistent.itemConn = transport
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return &Group{
		server: &Server{conn: c, ctx: ctx, cancel: cancel},
		id:     1,
	}, persistent, transport
}

func TestGroupRemoveItemsUpdatesReadAndRegistration(t *testing.T) {
	g, persistent, wire := removalTestGroup(t)
	items, err := g.AddItems(context.Background(), []string{"A", "B", "C"})
	if err != nil {
		t.Fatal(err)
	}
	oldHandle := items[0].ServerHandle
	out, err := g.RemoveItems(context.Background(), []string{"A", "absent", "A"})
	if err != nil || len(out) != 2 || out["A"] != nil || out["absent"] != nil {
		t.Fatalf("RemoveItems = %v, %v", out, err)
	}
	if !slices.Equal(wire.removed, []uint32{uint32(oldHandle)}) {
		t.Fatalf("removed handles = %v", wire.removed)
	}
	if _, exists := persistent.items["A"]; exists {
		t.Fatal("removed item still registered")
	}
	read, err := g.ReadAll(context.Background(), SourceCache)
	if err != nil || len(read) != 2 || read[0].ItemID != "B" || read[1].ItemID != "C" {
		t.Fatalf("ReadAll = %+v, %v", read, err)
	}
	again, err := g.AddItems(context.Background(), []string{"A", "B"})
	if err != nil || again[0].ServerHandle == oldHandle ||
		again[1].ServerHandle != items[1].ServerHandle {
		t.Fatalf("AddItems = %+v, %v", again, err)
	}
}

func TestGroupRemoveItemsKeepsPerItemFailures(t *testing.T) {
	g, persistent, wire := removalTestGroup(t)
	if _, err := g.AddItems(context.Background(), []string{"A", "B"}); err != nil {
		t.Fatal(err)
	}
	wire.remove = func(r *batchRemoveResponse) { r.errors[1] = -1073479679; r.hresult = sFalse }
	out, err := g.RemoveItems(context.Background(), []string{"A", "B"})
	var hr *HRESULTError
	if err != nil || out["A"] != nil || !errors.As(out["B"], &hr) {
		t.Fatalf("RemoveItems = %v, %v", out, err)
	}
	if _, exists := persistent.items["A"]; exists {
		t.Fatal("successful removal retained")
	}
	if _, exists := persistent.items["B"]; !exists {
		t.Fatal("failed removal discarded")
	}
}

func TestGroupRemoveItemsPreservesCompletedBatches(t *testing.T) {
	for _, failure := range []string{"transport", "missing", "hresult"} {
		t.Run(failure, func(t *testing.T) {
			g, persistent, wire := removalTestGroup(t)
			ids := make([]string, 2*DefaultBatchSize+1)
			for i := range ids {
				ids[i] = fmt.Sprintf("P%04d", i)
				persistent.items[ids[i]] = registeredItem{
					handle: uint32(i + 1),
					client: uint32(i + 1),
					rights: 3,
				}
			}
			wire.remove = func(r *batchRemoveResponse) {
				if wire.removeCalls == 1 && failure == "transport" {
					wire.fail = io.EOF
				}
				if wire.removeCalls == 2 && failure == "missing" {
					r.errors = nil
				}
				if wire.removeCalls == 2 && failure == "hresult" {
					r.hresult = -1
				}
			}
			out, err := g.RemoveItems(context.Background(), ids)
			if err == nil || len(out) != len(ids) || wire.removeCalls != 2 {
				t.Fatalf("RemoveItems len=%d calls=%d err=%v", len(out), wire.removeCalls, err)
			}
			if failure == "transport" && !errors.Is(err, io.EOF) {
				t.Fatalf("lost cause: %v", err)
			}
			for i, id := range ids {
				_, registered := persistent.items[id]
				if i < DefaultBatchSize && (out[id] != nil || registered) {
					t.Fatalf("lost confirmed removal: %s %v", id, out[id])
				}
				if i >= DefaultBatchSize && (out[id] == nil || !registered) {
					t.Fatalf("unconfirmed removal: %s %v", id, out[id])
				}
			}
		})
	}
}

func TestGroupRemoveItemsCancellationAndEmptyRequest(t *testing.T) {
	g, _, wire := removalTestGroup(t)
	if _, err := g.AddItems(context.Background(), []string{"A"}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	out, err := g.RemoveItems(ctx, []string{"A"})
	if !errors.Is(err, context.Canceled) || !errors.Is(out["A"], context.Canceled) ||
		wire.removeCalls != 0 {
		t.Fatalf("RemoveItems = %v, %v", out, err)
	}
	if out, err := g.RemoveItems(
		context.Background(),
		nil,
	); err != nil || len(out) != 0 ||
		wire.removeCalls != 0 {
		t.Fatalf("empty removal = %v, %v", out, err)
	}
}

func TestGroupRemoveItemsCancelsWhileWaiting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g, persistent, wire := removalTestGroup(t)
		if err := persistent.acquire(context.Background()); err != nil {
			t.Fatal(err)
		}
		defer persistent.release()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		go func() { _, err := g.RemoveItems(ctx, []string{"A"}); done <- err }()
		synctest.Wait()
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("RemoveItems error = %v", err)
		}
		if wire.removeCalls != 0 {
			t.Fatal("canceled removal issued RPC")
		}
	})
}
