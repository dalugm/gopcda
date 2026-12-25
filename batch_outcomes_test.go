package opcda

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oiweiwei/go-msrpc/dcerpc"
	"github.com/oiweiwei/go-msrpc/ndr"
)

type outcomeBatchConn struct {
	*batchConn
	afterInvoke func(dcerpc.Operation, int32) error
}

func (c *outcomeBatchConn) Invoke(
	ctx context.Context,
	op dcerpc.Operation,
	opts ...dcerpc.CallOption,
) error {
	if err := c.batchConn.Invoke(ctx, op, opts...); err != nil {
		return err
	}
	return c.afterInvoke(op, c.calls.Load())
}

func TestGroupItemFailuresWithoutValues(t *testing.T) {
	for _, tt := range []struct {
		name      string
		firstCode uint32
	}{
		{"all rejected", 0xc0040007},
		{"missing successful result", 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// ORPCTHAT, null results, two HRESULTs, S_FALSE.
			reply := make([]byte, 32)
			binary.LittleEndian.PutUint32(reply[12:], 0x20000)
			binary.LittleEndian.PutUint32(reply[16:], 2)
			binary.LittleEndian.PutUint32(reply[20:], tt.firstCode)
			binary.LittleEndian.PutUint32(reply[24:], 0xc0040006)
			binary.LittleEndian.PutUint32(reply[28:], 1)
			c, g, wire := testPersistent()
			group := &Group{server: &Server{ctx: t.Context(), conn: c}, id: 1}
			conn := &outcomeBatchConn{
				batchConn: wire,
				afterInvoke: func(op dcerpc.Operation, _ int32) error {
					return ndr.Unmarshal(reply, op.(*opcOp).resp)
				},
			}
			g.itemConn, g.syncConn = conn, conn
			check := func(op, id string, code uint32, err error) {
				t.Helper()
				hr, ok := errors.AsType[*HRESULTError](err)
				if !ok || hr.Operation != op || hr.ItemID != id || hr.Code != code {
					t.Fatalf("%s %q: expected HRESULT %#x, got %v", op, id, code, err)
				}
			}
			items, err := group.AddItems(t.Context(), []string{"A", "B", "B"})
			if (err != nil) != (tt.firstCode == 0) || len(items) != 3 || len(g.items) != 0 {
				t.Fatalf("AddItems got %v, %v, registered %v", items, err, g.items)
			}
			if tt.firstCode != 0 {
				check("AddItems", "A", tt.firstCode, items[0].Error)
			} else if items[0].Error == nil {
				t.Fatal("accepted registration without a handle")
			}
			for _, item := range items[1:] {
				check("AddItems", "B", 0xc0040006, item.Error)
			}
			g.items["A"] = registeredItem{handle: 1}
			g.items["B"] = registeredItem{handle: 2}
			rows, err := group.ReadItems(t.Context(), []string{"A", "local", "B"}, SourceCache)
			if (err != nil) != (tt.firstCode == 0) || len(rows) != 3 {
				t.Fatalf("ReadItems got %+v, %v", rows, err)
			}
			if rows[0].ItemID != "A" || rows[1].ItemID != "local" || rows[2].ItemID != "B" {
				t.Fatalf("unexpected read order: %+v", rows)
			}
			if tt.firstCode != 0 {
				check("Read", "A", tt.firstCode, rows[0].Error)
			}
			if !errors.Is(rows[1].Error, ErrItemNotRegistered) {
				t.Fatalf("lost local rejection: %+v", rows)
			}
			check("Read", "B", 0xc0040006, rows[2].Error)
			for _, row := range rows {
				if row.Error == nil || row.Variant != (Variant{}) {
					t.Fatalf("fabricated a read result: %+v", row)
				}
			}
		})
	}
}

func TestBatchRejectsIncompleteItemErrors(t *testing.T) {
	for _, codes := range [][]int32{nil, {-1}, {-1, -1, -1}} {
		if err := checkBatchResults("Read", 2, 0, codes, sFalse); err == nil {
			t.Fatalf("accepted incomplete item status array: %v", codes)
		}
	}
	if err := checkBatchResults("Read", 2, 1, []int32{-1, -1}, sFalse); err == nil {
		t.Fatal("accepted a short non-null value array")
	}
	if err := checkBatchResults("Read", 2, 0, []int32{-1, -1}, 0); err == nil {
		t.Fatal("accepted S_OK without values")
	}
}

func TestBatchReadFailurePreservesObservedResults(t *testing.T) {
	for _, failure := range []string{"transport", "missing arrays", "call HRESULT"} {
		t.Run(failure, func(t *testing.T) {
			c, g, wire := testPersistent()
			g.syncConn = &outcomeBatchConn{
				batchConn: wire,
				afterInvoke: func(op dcerpc.Operation, call int32) error {
					response := op.(*opcOp).resp.(*batchReadResponse)
					if call == 1 {
						response.errors[7] = -1
						response.states[8].Quality = 0x44
						return nil
					}
					switch failure {
					case "transport":
						return io.ErrUnexpectedEOF
					case "missing arrays":
						response.states = nil
					case "call HRESULT":
						response.hresult = -1
					}
					return nil
				},
			}
			ids := []string{"missing before"}
			wantIDs := []string{"missing before"}
			const count = 2*DefaultBatchSize + 1
			for i := range count {
				id := fmt.Sprintf("tag%04d", count-1-i)
				g.items[id] = registeredItem{handle: uint32(i + 1), rights: 3}
				ids = append(ids, id)
				if i < DefaultBatchSize {
					wantIDs = append(wantIDs, id)
				}
				if i+1 == DefaultBatchSize/2 || i+1 == DefaultBatchSize ||
					i+1 == 3*DefaultBatchSize/2 {
					missing := fmt.Sprintf("missing after %d", i)
					ids = append(ids, missing)
					wantIDs = append(wantIDs, missing)
				}
			}
			ids = append(ids, "missing after", "", "missing before")
			wantIDs = append(wantIDs, "missing after", "", "missing before")

			result, err := c.readItems(t.Context(), 1, ids, true)
			if err == nil {
				t.Fatal("expected second-batch failure")
			}
			switch failure {
			case "transport":
				if !errors.Is(err, io.ErrUnexpectedEOF) {
					t.Fatalf("lost transport cause: %v", err)
				}
			case "missing arrays":
				if !strings.Contains(err.Error(), "missing result arrays") {
					t.Fatalf("lost decode failure: %v", err)
				}
			case "call HRESULT":
				var hr *HRESULTError
				if !errors.As(err, &hr) || hr.Code != 0xffffffff {
					t.Fatalf("lost call HRESULT: %v", err)
				}
			}
			if len(result) != len(wantIDs) {
				t.Fatalf("got %d results, want %d observed results", len(result), len(wantIDs))
			}
			for i, wantID := range wantIDs {
				got := result[i]
				if got.ItemID != wantID {
					t.Fatalf("result %d ItemID = %q, want %q", i, got.ItemID, wantID)
				}
				if _, registered := g.items[wantID]; !registered {
					if !errors.Is(got.Error, ErrItemNotRegistered) {
						t.Fatalf("%s lost registration failure: %v", wantID, got.Error)
					}
					continue
				}
				handle := g.items[wantID].handle
				if handle == 8 {
					var hr *HRESULTError
					if !errors.As(got.Error, &hr) || hr.Code != 0xffffffff || hr.ItemID != wantID {
						t.Fatalf("%s lost item HRESULT: %v", wantID, got.Error)
					}
					continue
				}
				quality := Quality(0xc0)
				if handle == 9 {
					quality = 0x44
				}
				if got.Error != nil ||
					got.Variant != (Variant{Type: VTR4, Value: float32(handle)}) ||
					got.Quality != quality ||
					got.SourceTimestamp != time.Date(1601, 1, 1, 0, 0, 0, 0, time.UTC) {
					t.Fatalf("%s lost observed data: %+v", wantID, got)
				}
			}
			if wire.calls.Load() != 2 {
				t.Fatalf("sent %d RPCs, want 2 without retry or later batches", wire.calls.Load())
			}
		})
	}
}

func TestBatchWritePreflightReturnsNotAttempted(t *testing.T) {
	for _, failure := range []string{"missing group", "closed group", "canceled", "keepalive"} {
		t.Run(failure, func(t *testing.T) {
			c, g, wire := testPersistent()
			ctx := t.Context()
			cause := ErrGroupClosed
			switch failure {
			case "missing group":
				delete(c.groups, 1)
			case "closed group":
				g.closed = true
			case "canceled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
				cause = context.Canceled
			case "keepalive":
				cause = io.ErrUnexpectedEOF
				pinger := &objectPinger{err: cause}
				c.pinger.Store(pinger)
			}
			values := []WriteRequest{
				{ItemID: "A", Variant: Variant{Type: VTR4, Value: float32(1)}},
				{ItemID: "B", Variant: Variant{Type: VTBool, Value: true}},
			}
			result, err := c.writeItems(ctx, 1, values)
			if !errors.Is(err, cause) {
				t.Fatalf("call error = %v, want cause %v", err, cause)
			}
			if len(result) != len(values) {
				t.Fatalf("got %d results, want %d", len(result), len(values))
			}
			for i, req := range values {
				if result[i].ItemID != req.ItemID ||
					!errors.Is(result[i].Error, ErrWriteNotAttempted) ||
					!errors.Is(result[i].Error, cause) {
					t.Fatalf(
						"%s: got %v, want not attempted and cause %v",
						req.ItemID,
						result[i],
						cause,
					)
				}
			}
			if wire.calls.Load() != 0 {
				t.Fatal("preflight failure attempted a write RPC")
			}
		})
	}
}

func TestBatchWriteLocalFailuresAreNotAttempted(t *testing.T) {
	c, g, wire := testPersistent()
	g.items["nonfinite"] = registeredItem{handle: 2, rights: 3}
	g.items["unsupported"] = registeredItem{handle: 3, rights: 3}
	g.items["invalid string"] = registeredItem{handle: 4, rights: 3}
	g.items["valid"] = registeredItem{handle: 5, rights: 3}
	requests := []WriteRequest{
		{ItemID: "missing", Variant: Variant{Type: VTBool, Value: true}},
		{ItemID: "nonfinite", Variant: Variant{Type: VTR8, Value: math.Inf(1)}},
		{ItemID: "unsupported", Variant: Variant{Type: VTI4, Value: struct{}{}}},
		{ItemID: "invalid string", Variant: Variant{Type: VTBSTR, Value: "\xff"}},
		{ItemID: "valid", Variant: Variant{Type: VTR4, Value: float32(2)}},
	}
	result, err := c.writeItems(t.Context(), 1, requests)
	if err != nil || len(result) != len(requests) {
		t.Fatalf("write results = %v, error = %v", result, err)
	}
	for i, cause := range []string{
		"item is not registered", "must be finite", "unsupported write type", "valid UTF-8",
	} {
		itemErr := result[i].Error
		if result[i].ItemID != requests[i].ItemID || !errors.Is(itemErr, ErrWriteNotAttempted) ||
			!strings.Contains(itemErr.Error(), cause) {
			t.Errorf(
				"%s error = %v, want not attempted and cause %q",
				requests[i].ItemID,
				result[i],
				cause,
			)
		}
	}
	if !errors.Is(result[0].Error, ErrItemNotRegistered) {
		t.Errorf("lost registration cause: %v", result[0])
	}
	if result[4].ItemID != "valid" || result[4].Error != nil {
		t.Fatalf("unexpected write outcomes: %v", result)
	}
	if wire.calls.Load() != 1 || len(wire.lastWrite) != 1 || wire.lastWrite[0] != 5 {
		t.Fatal("locally rejected items reached the write RPC")
	}
}

func TestBatchWriteUsesServerOutcomeDespiteAccessRightsHint(t *testing.T) {
	for _, test := range []struct {
		name      string
		hresult   int32
		transport error
	}{
		{name: "accepted"},
		{name: "server rejects bad rights", hresult: -1073479674},
		{name: "transport failure", transport: io.ErrUnexpectedEOF},
	} {
		t.Run(test.name, func(t *testing.T) {
			c, g, wire := testPersistent()
			conn := &outcomeBatchConn{
				batchConn: wire,
				afterInvoke: func(op dcerpc.Operation, _ int32) error {
					switch response := op.(*opcOp).resp.(type) {
					case *batchAddResponse:
						response.items[0].AccessRights = uint32(AccessRead)
					case *batchWriteResponse:
						if test.transport != nil {
							return test.transport
						}
						response.errors[0] = test.hresult
						if test.hresult < 0 {
							response.hresult = sFalse
						}
					}
					return nil
				},
			}
			g.itemConn, g.syncConn = conn, conn
			items, err := c.addItems(t.Context(), 1, []string{"A"})
			if err != nil || len(items) != 1 || items[0].Error != nil {
				t.Fatalf("registering item: %v, %v", items, err)
			}
			if items[0].AccessRights != AccessRead {
				t.Fatalf("lost server access rights hint: %+v", items[0])
			}
			before := wire.calls.Load()
			result, err := c.writeItems(
				t.Context(),
				1,
				[]WriteRequest{{ItemID: "A", Variant: Variant{Type: VTR4, Value: float32(1)}}},
			)
			if len(result) != 1 || result[0].ItemID != "A" {
				t.Fatalf("missing write outcome: %v", result)
			}
			itemErr := result[0].Error
			switch {
			case test.transport != nil:
				if !errors.Is(err, test.transport) || !errors.Is(err, ErrWriteOutcomeUnknown) ||
					!errors.Is(
						itemErr,
						test.transport,
					) || !errors.Is(itemErr, ErrWriteOutcomeUnknown) {
					t.Errorf("lost uncertain write outcome: %v, %v", itemErr, err)
				}
			case test.hresult < 0:
				var hr *HRESULTError
				if err != nil || !errors.As(itemErr, &hr) || hr.Code != 0xc0040006 ||
					hr.ItemID != "A" || hr.Operation != "Write" {
					t.Errorf("lost server bad-rights HRESULT: %v, %v", itemErr, err)
				}
			case err != nil || itemErr != nil:
				t.Errorf("server-accepted write failed: %v, %v", itemErr, err)
			}
			if errors.Is(itemErr, ErrWriteNotAttempted) {
				t.Errorf("explicit write was rejected by stale access rights: %v", itemErr)
			}
			if wire.calls.Load() != before+1 || len(wire.lastWrite) != 1 || wire.lastWrite[0] != 1 {
				t.Errorf("explicit write must send exactly one RPC: calls = %d, handles = %v",
					wire.calls.Load()-before, wire.lastWrite)
			}
		})
	}
}

func TestBatchReadGroupUsesCurrentRegistrationOrder(t *testing.T) {
	g, _, wire := removalTestGroup(t)
	checkOrder := func(want ...string) {
		t.Helper()
		result, err := g.ReadAll(t.Context(), SourceCache)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, item := range result {
			got = append(got, item.ItemID)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("read order = %v, want %v", got, want)
		}
	}
	if _, err := g.AddItems(t.Context(), []string{"beta", "gamma", "alpha"}); err != nil {
		t.Fatal(err)
	}
	checkOrder("beta", "gamma", "alpha")
	wire.remove = func(r *batchRemoveResponse) { r.hresult, r.errors[1] = 1, -1 }
	out, err := g.RemoveItems(t.Context(), []string{"gamma", "beta"})
	if err != nil || out["gamma"] != nil || out["beta"] == nil {
		t.Fatalf("partial removal = %v, %v", out, err)
	}
	checkOrder("beta", "alpha")
	if _, err := g.AddItems(
		t.Context(),
		[]string{"delta", "missing", "beta", "gamma"},
	); err != nil {
		t.Fatal(err)
	}
	checkOrder("beta", "alpha", "delta", "gamma")
	checkOrder("beta", "alpha", "delta", "gamma")
	calls := wire.calls.Load()
	result, err := g.ReadItems(t.Context(), nil, SourceCache)
	if err != nil || len(result) != 0 || wire.calls.Load() != calls {
		t.Fatalf("empty explicit selection read registered items: %+v, %v", result, err)
	}
}

func TestCancellationBetweenItemBatches(t *testing.T) {
	ids := make([]string, DefaultBatchSize+1)
	for i := range ids {
		ids[i] = fmt.Sprintf("item%04d", i)
	}
	last := ids[DefaultBatchSize]
	for _, operation := range []string{"add", "read", "remove"} {
		t.Run(operation, func(t *testing.T) {
			c, g, wire := testPersistent()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			rpc := &outcomeBatchConn{
				batchConn: wire,
				afterInvoke: func(op dcerpc.Operation, _ int32) error {
					if r, ok := op.(*opcOp).resp.(*batchRemoveResponse); ok {
						r.errors = make([]int32, r.count)
					}
					cancel()
					return nil
				},
			}
			g.syncConn, g.itemConn = rpc, rpc
			if operation != "add" {
				for i, id := range ids {
					g.items[id] = registeredItem{handle: uint32(i + 1)}
				}
			}
			var err error
			switch operation {
			case "add":
				var items []Item
				items, err = c.addItems(ctx, 1, append(ids, last))
				if len(g.items) != DefaultBatchSize || len(items) != len(ids)+1 ||
					items[0].Error != nil || !errors.Is(items[DefaultBatchSize].Error, context.Canceled) ||
					!errors.Is(items[DefaultBatchSize+1].Error, context.Canceled) {
					t.Errorf("unexpected registrations after cancellation: %d", len(g.items))
				}
			case "read":
				var values []ReadResult
				values, err = c.readItems(ctx, 1, append(ids, "unknown"), true)
				if len(values) != DefaultBatchSize+1 ||
					values[DefaultBatchSize-1].ItemID != ids[DefaultBatchSize-1] ||
					!errors.Is(values[DefaultBatchSize].Error, ErrItemNotRegistered) {
					t.Errorf("unexpected observations after cancellation: %d", len(values))
				}
			case "remove":
				var results map[string]error
				results, err = c.removeItems(ctx, 1, ids)
				if len(g.items) != 1 || g.items[last].handle == 0 || results[ids[0]] != nil ||
					!errors.Is(results[last], context.Canceled) {
					t.Errorf("unexpected remaining registrations: %d", len(g.items))
				}
			}
			if !errors.Is(err, context.Canceled) || wire.calls.Load() != 1 {
				t.Fatalf("error=%v calls=%d", err, wire.calls.Load())
			}
		})
	}
}

func TestBatchWriteCancellationBetweenBatches(t *testing.T) {
	c, g, wire := testPersistent()
	group := &Group{server: &Server{ctx: t.Context(), conn: c}, id: 1}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	g.syncConn = &outcomeBatchConn{
		batchConn: wire,
		afterInvoke: func(op dcerpc.Operation, _ int32) error {
			op.(*opcOp).resp.(*batchWriteResponse).errors[0] = int32(WriteClamped)
			cancel()
			return nil
		},
	}
	values := make([]WriteRequest, DefaultBatchSize+1)
	for i := 0; i <= DefaultBatchSize; i++ {
		id := fmt.Sprintf("item%04d", i)
		g.items[id] = registeredItem{handle: uint32(i + 1)}
		values[i] = WriteRequest{ItemID: id, Variant: Variant{Type: VTI4, Value: int32(1)}}
	}
	results, err := group.WriteItems(ctx, values)
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrWriteOutcomeUnknown) ||
		wire.calls.Load() != 1 ||
		len(results) != len(values) {
		t.Fatalf("error=%v calls=%d results=%d", err, wire.calls.Load(), len(results))
	}
	last := fmt.Sprintf("item%04d", DefaultBatchSize)
	for i, result := range results {
		id := values[i].ItemID
		if result.ItemID != id {
			t.Fatalf("write result %d = %q, want %q", i, result.ItemID, id)
		}
		switch id {
		case last:
			if !errors.Is(result.Error, ErrWriteNotAttempted) ||
				!errors.Is(result.Error, context.Canceled) ||
				errors.Is(result.Error, ErrWriteOutcomeUnknown) {
				t.Fatalf("%s: %v", id, result)
			}
		case "item0000":
			if result.Error != nil || result.Status != WriteClamped {
				t.Fatalf("lost clamped acknowledgement: %+v", result)
			}
		case "item0001":
			hr, ok := errors.AsType[*HRESULTError](result.Error)
			if !ok || hr.Code != 0xc0040006 {
				t.Fatalf("lost server rejection: %v", result)
			}
		default:
			if result.Error != nil || result.Status != WriteOK {
				t.Fatalf("acknowledged item %s: %v", id, result)
			}
		}
	}
}
