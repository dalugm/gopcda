package opcda

import (
	"context"
	"encoding/binary"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/oiweiwei/go-msrpc/ndr"
	iopcserver "github.com/oiweiwei/go-opcda/opc/opcda/iopcserver/v0"
)

func readFixture() []byte {
	b := make([]byte, 80)
	put := func(i int, v uint32) { binary.LittleEndian.PutUint32(b[i:], v) }
	put(8, 0x20000)
	put(12, 1)
	put(16, 1)
	binary.LittleEndian.PutUint64(b[20:], 116444736000000000)
	binary.LittleEndian.PutUint16(b[28:], 0xc0)
	put(32, 0x20004)
	put(40, 3)
	binary.LittleEndian.PutUint16(b[48:], 4)
	put(56, 4)
	put(60, math.Float32bits(12.5))
	put(64, 0x20008)
	put(68, 1)
	return b
}

func TestReadFloatQualityAndTime(t *testing.T) {
	b := readFixture()
	r := batchReadResponse{count: 1}
	if err := ndr.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	result, err := r.singleResult("test.VALUE")
	if err != nil {
		t.Fatal(err)
	}
	if result.Variant != (Variant{Type: VTR4, Value: float32(12.5)}) || result.Quality != 0xc0 ||
		result.SourceTimestamp != time.Unix(0, 0).UTC() {
		t.Fatalf("%+v", result)
	}
	binary.LittleEndian.PutUint16(b[28:], 0xff1b)
	if err := ndr.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	result, err = r.singleResult("test.VALUE")
	if err != nil || result.Quality != 0xff1b || !result.Quality.IsBad() {
		t.Fatalf("%+v %v", result, err)
	}
	for n := range b {
		r := batchReadResponse{count: 1}
		if err := ndr.Unmarshal(b[:n], &r); err == nil {
			t.Fatalf("accepted truncation %d", n)
		}
	}
	binary.LittleEndian.PutUint32(b[72:], 0xc0040007)
	binary.LittleEndian.PutUint32(b[76:], 1)
	if err := ndr.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	if _, err := r.singleResult("missing"); err == nil {
		t.Fatal("accepted per-item failure")
	}
}

func TestReadRequestSourceAndHandles(t *testing.T) {
	for _, tt := range []struct {
		cache  bool
		source uint16
	}{
		{cache: false, source: 2},
		{cache: true, source: 1},
	} {
		b, err := ndr.Marshal(readRequest([]uint32{0x12345678}, tt.cache))
		if err != nil {
			t.Fatal(err)
		}
		if len(b) != 48 || binary.LittleEndian.Uint16(b[32:]) != tt.source ||
			binary.LittleEndian.Uint32(b[36:]) != 1 ||
			binary.LittleEndian.Uint32(b[40:]) != 1 ||
			binary.LittleEndian.Uint32(b[44:]) != 0x12345678 {
			t.Fatalf("cache=%t: %x", tt.cache, b)
		}
	}
}

func TestSingleItemFailureWithoutValues(t *testing.T) {
	// S_FALSE with a null value array can still identify a rejected item.
	wire := make([]byte, 28)
	binary.LittleEndian.PutUint32(wire[12:], 0x20000)
	binary.LittleEndian.PutUint32(wire[16:], 1)
	binary.LittleEndian.PutUint32(wire[20:], 0xc0040007)
	binary.LittleEndian.PutUint32(wire[24:], 1)
	add := batchAddResponse{count: 1}
	read := batchReadResponse{count: 1}
	if err := ndr.Unmarshal(wire, &add); err != nil {
		t.Fatal(err)
	}
	if err := ndr.Unmarshal(wire, &read); err != nil {
		t.Fatal(err)
	}
	_, addErr := add.singleResult("missing")
	_, readErr := read.singleResult("missing")
	for _, err := range []error{addErr, readErr} {
		hr, ok := errors.AsType[*HRESULTError](err)
		if !ok || hr.ItemID != "missing" || hr.Code != 0xc0040007 {
			t.Fatalf("lost item HRESULT: %v", err)
		}
	}
}

func TestReadRejectsInvalidInput(t *testing.T) {
	s := &Server{ctx: context.Background()}
	for _, id := range []string{"", "a\x00b", "Pump.\xff", "Pump.\xc0\xaf"} {
		if _, err := s.ReadItem(context.Background(), id); err == nil {
			t.Fatal("accepted invalid ID")
		}
	}
}

func TestAddGroupReferenceStringAndResponse(t *testing.T) {
	b, err := ndr.Marshal(temporaryGroupRequest())
	if err != nil {
		t.Fatal(err)
	}
	// Empty top-level ref string starts directly with max_count, offset, count.
	if binary.LittleEndian.Uint32(b[32:]) != 1 || binary.LittleEndian.Uint32(b[36:]) != 0 ||
		binary.LittleEndian.Uint32(b[40:]) != 1 {
		t.Fatalf("%x", b)
	}
	// The temporary group is inactive and leaves both optional pointers null.
	var req iopcserver.AddGroupRequest
	if err := ndr.Unmarshal(b, &req); err != nil {
		t.Fatal(err)
	}
	if req.Active || req.RequestedUpdateRate != 1000 || req.ClientGroup != 1 ||
		req.NullMask != iopcserver.AddGroupNullMaskRequestAll {
		t.Fatalf("unexpected temporary group: %+v", req)
	}
	response := make([]byte, 24)
	binary.LittleEndian.PutUint32(response[8:], 123)
	binary.LittleEndian.PutUint32(response[12:], 1000)
	binary.LittleEndian.PutUint32(response[20:], 0x80070005)
	var r iopcserver.AddGroupResponse
	if err := ndr.Unmarshal(response, &r); err != nil {
		t.Fatal(err)
	}
	if r.ServerGroup != 123 || r.Unknown != nil || uint32(r.Return) != 0x80070005 {
		t.Fatalf("%+v", r)
	}
}

func TestAddOneItemRequest(t *testing.T) {
	b, err := ndr.Marshal(addOneRequest("A"))
	if err != nil {
		t.Fatal(err)
	}
	// ORPC(32), count(4), conformant count(4), OPCITEMDEF(28), deferred strings.
	if binary.LittleEndian.Uint32(b[32:]) != 1 || binary.LittleEndian.Uint32(b[36:]) != 1 ||
		binary.LittleEndian.Uint32(b[48:]) != 1 ||
		binary.LittleEndian.Uint32(b[52:]) != 1 {
		t.Fatalf("%x", b)
	}
	if binary.LittleEndian.Uint32(b[56:]) != 0 || binary.LittleEndian.Uint32(b[60:]) != 0 ||
		binary.LittleEndian.Uint16(b[64:]) != 0 {
		t.Fatalf("unexpected blob or requested type: %x", b)
	}
	if binary.LittleEndian.Uint32(b[68:]) != 1 || binary.LittleEndian.Uint32(b[84:]) != 2 ||
		binary.LittleEndian.Uint16(b[96:]) != 'A' {
		t.Fatalf("incorrect deferred strings: %x", b)
	}
}

func TestAddOneItemResultAndFailure(t *testing.T) {
	b := make([]byte, 52)
	put := func(i int, v uint32) { binary.LittleEndian.PutUint32(b[i:], v) }
	put(8, 0x20000)
	put(12, 1)
	put(16, 123)
	binary.LittleEndian.PutUint16(b[20:], 4)
	put(24, 1)
	put(36, 0x20004)
	put(40, 1)
	r := batchAddResponse{count: 1}
	if err := ndr.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	item, err := r.singleResult("A")
	if err != nil {
		t.Fatal(err)
	}
	if item.Server != 123 || item.CanonicalDataType != 4 || item.AccessRights != 1 {
		t.Fatalf("%+v", item)
	}
	for n := range b {
		r := batchAddResponse{count: 1}
		if err := ndr.Unmarshal(b[:n], &r); err == nil {
			t.Fatalf("accepted truncation %d", n)
		}
	}
	put(44, 0xc0040007)
	put(48, 1)
	if err := ndr.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	_, err = r.singleResult("A")
	if hr, ok := errors.AsType[*HRESULTError](err); !ok || hr.ItemID != "A" ||
		hr.Code != 0xc0040007 {
		t.Fatalf("wrong item error: %v", hr)
	}
	put(40, 2)
	if err := ndr.Unmarshal(b, &r); err == nil {
		t.Fatal("accepted wrong result count")
	}
}

func TestReadScalarTypes(t *testing.T) {
	for _, tt := range []struct {
		bits uint32
		want Variant
	}{
		{0xfffffffe, Variant{Type: VTI4, Value: int32(-2)}},
		{0xfffffffe, Variant{Type: VTInt, Value: int32(-2)}},
		{0xffffffff, Variant{Type: VTUI4, Value: uint32(0xffffffff)}},
		{0xffffffff, Variant{Type: VTUint, Value: uint32(0xffffffff)}},
		{0xffff, Variant{Type: VTBool, Value: true}},
		{0, Variant{Type: VTBool, Value: false}},
		{0, Variant{Type: VTEmpty}},
		{0, Variant{Type: VTNull}},
	} {
		b := readFixture()
		binary.LittleEndian.PutUint16(b[48:], uint16(tt.want.Type))
		binary.LittleEndian.PutUint32(b[56:], uint32(tt.want.Type))
		if tt.want.Type == VTEmpty || tt.want.Type == VTNull {
			// The HRESULT array follows the discriminant without a payload.
			b = append(b[:60], b[64:]...)
		} else {
			binary.LittleEndian.PutUint32(b[60:], tt.bits)
		}
		r := batchReadResponse{count: 1}
		if err := ndr.Unmarshal(b, &r); err != nil {
			t.Fatalf("type %s: %v", tt.want.Type, err)
		}
		v, err := r.singleResult("A")
		if err != nil || v.Variant != tt.want {
			t.Fatalf("single read: got %+v, want %+v, error=%v", v, tt.want, err)
		}
		row := r.result(0, "A")
		if row.Error != nil || row.Variant != tt.want {
			t.Fatalf("group read: got %+v, want %+v", row, tt.want)
		}
		if got := valueRoundTrip(t, row.Variant); got != tt.want {
			t.Fatalf("write-back: got %+v, want %+v", got, tt.want)
		}
	}
	r := batchReadResponse{count: 1, errors: []int32{0}}
	if _, err := r.singleResult("A"); err == nil {
		t.Fatal("accepted missing state")
	}
}
