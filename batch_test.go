package opcda

import (
	"context"
	"encoding/binary"
	"strconv"
	"testing"

	"github.com/oiweiwei/go-msrpc/dcerpc"
	"github.com/oiweiwei/go-msrpc/msrpc/dcom/oaut"
	"github.com/oiweiwei/go-msrpc/ndr"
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
		states: make([]readOneResponse, count),
		errors: make([]int32, count),
	}
	v, err := writeVariant(float32(42))
	if err != nil {
		b.Fatal(err)
	}
	for i := range count {
		handle := uint32(i + 1)
		g.items["tag"+strconv.Itoa(i)] = registeredItem{handle: handle, client: handle}
		response.states[i] = readOneResponse{variant: v, quality: 0xc0, client: handle}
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
