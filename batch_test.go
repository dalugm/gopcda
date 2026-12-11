package opcda

import (
	"context"
	"encoding/binary"
	"strconv"
	"testing"

	"github.com/oiweiwei/go-msrpc/dcerpc"
	"github.com/oiweiwei/go-msrpc/msrpc/dcom/oaut"
	"github.com/oiweiwei/go-msrpc/msrpc/dtyp"
	"github.com/oiweiwei/go-msrpc/ndr"
	binding "github.com/oiweiwei/go-opcda/opc/opcda"
	syncio "github.com/oiweiwei/go-opcda/opc/opcda/iopcsyncio/v0"
)

func TestBatchReadDeferredVariants(t *testing.T) {
	// ORPC, state pointer/count, TWO inline states, then deferred R4 variants,
	// then separate HRESULT array. Interleaving each variant with its state is wrong.
	b := make([]byte, 124)
	put := func(i int, v uint32) { binary.LittleEndian.PutUint32(b[i:], v) }
	put(8, 0x20000)
	put(12, 2)
	for i := range 2 {
		off := 16 + i*20
		put(off, uint32(i+1))
		binary.LittleEndian.PutUint64(b[off+4:], 116444736000000000)
		binary.LittleEndian.PutUint16(b[off+12:], 0xc0)
		put(off+16, uint32(0x20004+i*4))
	}
	for i := range 2 {
		off := 56 + i*24
		put(off, 3)
		binary.LittleEndian.PutUint16(b[off+8:], 4)
		put(off+16, 4)
		put(off+20, 0x41480000)
	}
	put(104, 0x2000c)
	put(108, 2)
	put(116, 0xc0040007)
	put(120, 1)
	r := batchReadResponse{count: 2}
	if err := ndr.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	if err := r.check(); err != nil {
		t.Fatal(err)
	}
	first, second := r.result(0, "A"), r.result(1, "B")
	if first.Value != float32(12.5) || first.Error != nil || second.Error == nil {
		t.Fatalf("%+v %+v", first, second)
	}
	for n := range b {
		r := batchReadResponse{count: 2}
		if err := ndr.Unmarshal(b[:n], &r); err == nil {
			t.Fatalf("accepted truncation %d", n)
		}
	}
}

func TestBatchWriteArrays(t *testing.T) {
	a, _ := writeVariant(float32(1))
	b, _ := writeVariant(float64(2))
	wire, err := ndr.Marshal(
		&batchWriteRequest{handles: []uint32{7, 9}, values: []*oaut.Variant{a, b}},
	)
	if err != nil {
		t.Fatal(err)
	}
	if binary.LittleEndian.Uint32(wire[32:]) != 2 || binary.LittleEndian.Uint32(wire[36:]) != 2 ||
		binary.LittleEndian.Uint32(wire[40:]) != 7 ||
		binary.LittleEndian.Uint32(wire[44:]) != 9 ||
		binary.LittleEndian.Uint32(wire[48:]) != 2 {
		t.Fatalf("%x", wire)
	}
}

func TestGroupWaitCancellation(t *testing.T) {
	g := newPersistentGroup()
	if err := g.acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := g.acquire(ctx); err == nil {
		t.Fatal("acquired busy group after cancel")
	}
	g.release()
}

// Reuse a decoded response to isolate group polling from transport and NDR costs.
type decodedReadConn struct {
	dcerpc.Conn
	response batchReadResponse
}

func (c *decodedReadConn) Invoke(
	_ context.Context,
	op dcerpc.Operation,
	_ ...dcerpc.CallOption,
) error {
	*op.(*opcOp).resp.(*batchReadResponse) = c.response
	return nil
}

func BenchmarkReadGroup1000(b *testing.B) {
	const count = 1000
	c, g, _ := testPersistent()
	response := batchReadResponse{
		count:  count,
		states: make([]*binding.ItemState, count),
		errors: make([]int32, count),
	}
	v, err := writeVariant(float32(42))
	if err != nil {
		b.Fatal(err)
	}
	for i := range count {
		handle := uint32(i + 1)
		g.items["tag"+strconv.Itoa(i)] = registeredItem{handle: handle, client: handle}
		response.states[i] = &binding.ItemState{
			DataValue: v,
			Quality:   0xc0,
			Client:    handle,
			Timestamp: &dtyp.Filetime{},
		}
	}
	g.syncConn = &decodedReadConn{response: response}
	ctx := b.Context()
	if _, err := c.readGroup(ctx, 1, true); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		out, err := c.readGroup(ctx, 1, true)
		if err != nil || len(out) != count || out[0].Value != float32(42) {
			b.Fatalf("read %d items: %v", len(out), err)
		}
	}
}

func BenchmarkAddItemsCached1000(b *testing.B) {
	c, g, wire := testPersistent()
	ids := make([]string, 1000)
	for i := range ids {
		ids[i] = "tag" + strconv.Itoa(i)
		g.items[ids[i]] = registeredItem{handle: uint32(i + 1)}
	}
	b.ReportAllocs()
	for b.Loop() {
		items, err := c.addItems(b.Context(), 1, ids)
		if err != nil || len(items) != len(ids) || items[len(ids)-1].ServerHandle != len(ids) {
			b.Fatalf("cached registration: %d items, %v", len(items), err)
		}
	}
	if wire.calls.Load() != 0 {
		b.Fatal("registered cached items again")
	}
}

func BenchmarkMarshalAddItems1000(b *testing.B) {
	const count = 1000
	req := &batchAddRequest{ids: make([]string, count), clients: make([]uint32, count)}
	for i := range count {
		req.ids[i] = "Zone.\u03a9\U0001f680." + strconv.Itoa(i)
		req.clients[i] = uint32(i + 1)
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := ndr.Marshal(req); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDecodeRead1000(b *testing.B) {
	const count = 1000
	states := make([]*binding.ItemState, count)
	for i := range states {
		v, err := writeVariant(float32(i))
		if err != nil {
			b.Fatal(err)
		}
		states[i] = &binding.ItemState{Client: uint32(i + 1), Quality: 0xc0, DataValue: v}
	}
	wire, err := ndr.Marshal(&syncio.ReadResponse{
		Count: count, ItemValues: states, Errors: make([]int32, count),
	})
	if err != nil {
		b.Fatal(err)
	}
	out := make([]ReadResult, count)
	b.ReportAllocs()
	for b.Loop() {
		response := &batchReadResponse{count: count}
		if err := ndr.Unmarshal(wire, response); err != nil {
			b.Fatal(err)
		}
		if err := response.check(); err != nil {
			b.Fatal(err)
		}
		for i := range out {
			out[i] = response.result(i, "A")
		}
		if out[count-1].Value != float32(count-1) {
			b.Fatal(out[count-1])
		}
	}
}
