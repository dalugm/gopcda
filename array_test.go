package opcda

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/oiweiwei/go-msrpc/msrpc/dcom/oaut"
	"github.com/oiweiwei/go-msrpc/ndr"
)

func BenchmarkReadFloat32Array512(b *testing.B) {
	a := Array{ElementType: VTR4, Bounds: []ArrayBound{{Count: 512}}, Values: make([]any, 512)}
	for i := range a.Values {
		a.Values[i] = float32(i)
	}
	wire, err := writeArray(a, 0)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		got, err := readArray(wire, VTR4, 0)
		if err != nil || len(got.Values) != len(a.Values) {
			b.Fatalf("read %d elements: %v", len(got.Values), err)
		}
	}
}

func TestArrayRoundTrip(t *testing.T) {
	for _, a := range []Array{
		{ElementType: VTI4, Bounds: []ArrayBound{{Count: 1025}, {Count: 1024}, {Count: 0}}, Values: []any{}},
		{ElementType: VTI4, Bounds: []ArrayBound{{Count: 0}, {Count: 1025}, {Count: 1024}}, Values: []any{}},
		{ElementType: VTR4, Bounds: []ArrayBound{{Lower: -2, Count: 2}}, Values: []any{float32(1.25), float32(-2.5)}},
		{ElementType: VTCY, Bounds: []ArrayBound{{Count: 2}}, Values: []any{Currency(math.MinInt64), Currency(math.MaxInt64)}},
		{ElementType: VTDate, Bounds: []ArrayBound{{Count: 2}}, Values: []any{
			time.Date(1899, 12, 29, 6, 0, 0, 0, time.UTC),
			time.Date(2026, 9, 10, 9, 30, 0, 123000000, time.UTC),
		}},
		{ElementType: 5, Bounds: []ArrayBound{{Lower: -2, Count: 2}, {Lower: 1, Count: 2}}, Values: []any{float64(1), float64(2), float64(3), float64(4)}},
		{ElementType: 8, Bounds: []ArrayBound{{Count: 3}}, Values: []any{"", "a\x00b", "\u6d41\u91cf"}},
		{ElementType: 21, Bounds: []ArrayBound{{Count: 2}}, Values: []any{uint64(0), uint64(0xffffffffffffffff)}},
		{ElementType: 12, Bounds: []ArrayBound{{Count: 2}}, Values: []any{Variant{Type: 14, Value: Decimal{Lo: 12345, Scale: 2}}, Variant{Type: 8, Value: "\u6d41\u91cf"}}},
	} {
		got := valueRoundTrip(t, Variant{Type: VTArray | a.ElementType, Value: a})
		if got.Type != VTArray|a.ElementType || !reflect.DeepEqual(got.Value, a) {
			t.Fatalf("got=%#v want=%#v", got, a)
		}
	}
}

// Independent NDR32 fixtures. Both use the SF_I4 union arm, but the VARTYPE
// determines whether the two DWORDs are integers or IEEE 754 floats.
const (
	int32ArrayWire   = "0a0000000000000003200000000000000020000001000000020000000100000001008000040000000000030003000000020000000300000002000000feffffff020000000100000002000000"
	float32ArrayWire = "0a0000000000000004200000000000000020000001000000020000000100000001008000040000000000040003000000020000000300000002000000feffffff020000000000a03f000020c0"
)

func TestArrayWireFixture(t *testing.T) {
	t.Run("VT_I4", func(t *testing.T) {
		checkArrayFixture(t, int32ArrayWire, VTI4, []any{int32(1), int32(2)})
	})
	t.Run("VT_R4", func(t *testing.T) {
		checkArrayFixture(t, float32ArrayWire, VTR4, []any{float32(1.25), float32(-2.5)})
	})
}

func checkArrayFixture(t *testing.T, fixture string, vt VariantType, values []any) {
	t.Helper()
	wire, err := hex.DecodeString(fixture)
	if err != nil {
		t.Fatal(err)
	}
	got, err := decodeTestVariant(wire)
	want := Array{
		ElementType: vt,
		Bounds:      []ArrayBound{{Lower: -2, Count: 2}},
		Values:      values,
	}
	if err != nil || got.Type != VTArray|vt || !reflect.DeepEqual(got.Value, want) {
		t.Fatalf("got=%#v err=%v", got, err)
	}
	local, err := writeVariant(got)
	if err != nil {
		t.Fatal(err)
	}
	localWire := marshalTestVariant(t, local)
	if len(localWire) != len(wire) {
		t.Fatalf("encoded %s array length = %d, want %d", vt, len(localWire), len(wire))
	}
	// NDR unique pointers use arbitrary nonzero presence markers for the
	// outer pointer, SAFEARRAY and data. Compare every other byte exactly.
	for _, offset := range []int{20, 24, 52} {
		if binary.LittleEndian.Uint32(localWire[offset:]) == 0 {
			t.Fatalf("missing pointer at offset %d", offset)
		}
		copy(localWire[offset:offset+4], wire[offset:offset+4])
	}
	if !bytes.Equal(localWire, wire) {
		t.Fatalf("encoded %s array = %x, want %x", vt, localWire, wire)
	}
	// The upstream codec must read our wire contract and produce
	// a typed-array response that the local validation layer can consume.
	var upstream oaut.Variant
	if err := ndr.Unmarshal(wire, &upstream); err != nil {
		t.Fatal(err)
	}
	encoded, err := ndr.Marshal(&upstream)
	if err != nil {
		t.Fatal(err)
	}
	got, err = decodeTestVariant(encoded)
	if err != nil || got.Type != VTArray|vt || !reflect.DeepEqual(got.Value, want) {
		t.Fatalf("upstream array lost values or bounds: got=%#v err=%v", got, err)
	}
	for _, mutation := range []struct {
		offset int
		value  uint32
	}{{16, 5}, {28, 0}, {40, 5 << 16}, {48, 3}, {64, 0}, {64, 0xffffffff}} {
		invalid := append([]byte(nil), wire...)
		binary.LittleEndian.PutUint32(invalid[mutation.offset:], mutation.value)
		if _, err := decodeTestVariant(invalid); err == nil {
			t.Fatalf("accepted malformed array at offset %d", mutation.offset)
		}
	}
	for end := range wire {
		if _, err := unmarshalTestVariant(wire[:end]); err == nil {
			t.Fatalf("accepted truncation at %d", end)
		}
	}
}

func TestArrayRepeatedPointerMarkers(t *testing.T) {
	// The two NDR32 [unique] pointers after the element count are presence
	// markers. Identical nonzero markers still have separate deferred values.
	for _, tc := range []struct {
		name   string
		vt     VariantType
		values []any
	}{
		{"BSTR", VTBSTR, []any{"a", "b"}},
		{"VARIANT", VTVariant, []any{
			Variant{Type: VTI4, Value: int32(1)},
			Variant{Type: VTI4, Value: int32(2)},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := Array{ElementType: tc.vt, Bounds: []ArrayBound{{Count: 2}}, Values: tc.values}
			v, err := writeVariant(Variant{Type: VTArray | want.ElementType, Value: want})
			if err != nil {
				t.Fatal(err)
			}
			wire := marshalTestVariant(t, v)
			for _, marker := range []uint32{0x72657355, 1} { // "User" and 1
				binary.LittleEndian.PutUint32(wire[68:], marker)
				binary.LittleEndian.PutUint32(wire[72:], marker)
				got, err := decodeTestVariant(wire)
				if err != nil || got.Type != VTArray|tc.vt || !reflect.DeepEqual(got.Value, want) {
					t.Fatalf("marker %#x: got %#v, want %#v, err=%v", marker, got, want, err)
				}
				if _, err := decodeTestVariant(wire[:len(wire)-1]); err == nil {
					t.Fatalf("marker %#x: accepted a truncated array", marker)
				}
			}
		})
	}
}

func TestInvalidArraysRejected(t *testing.T) {
	for _, a := range []Array{
		{ElementType: 14, Bounds: []ArrayBound{{Count: 1}}, Values: []any{Decimal{}}},
		{ElementType: 5, Bounds: []ArrayBound{{Count: 2}}, Values: []any{1.0}},
		{ElementType: 3, Bounds: []ArrayBound{{Count: 1}}, Values: []any{int64(1)}},
		{ElementType: 3, Bounds: []ArrayBound{{Count: 0xffffffff}}},
		{ElementType: 3, Bounds: []ArrayBound{{Count: 2, Lower: 0x7fffffff}}},
	} {
		if _, err := writeVariant(Variant{Type: VTArray | a.ElementType, Value: a}); err == nil {
			t.Fatalf("accepted %#v", a)
		}
	}
}

func TestArrayElementValidation(t *testing.T) {
	for _, tc := range []struct {
		vt        VariantType
		good, bad any
	}{
		{VTVariant, Variant{Type: VTInt, Value: int32(1)}, int32(2)},
		{VTVariant, Variant{Type: VTEmpty}, nil},
		{VTVariant, Variant{Type: VTNull}, Array{ElementType: VTR4}},
		{VTInt, int32(1), int64(1)},
		{VTUint, uint32(1), int32(1)},
		{VTError, ErrorCode(1), uint32(1)},
		{VTCY, Currency(1), int64(1)},
		{VTBool, true, int16(-1)},
		{VTR4, float32(1), float32(math.Inf(-1))},
		{VTR8, float64(1), math.NaN()},
		{VTBSTR, "", "\xff"},
		{VTDate, time.Unix(0, 0), time.Time{}},
	} {
		array := Array{
			ElementType: tc.vt,
			Bounds:      []ArrayBound{{Count: 2}},
			Values:      []any{tc.good, tc.bad},
		}
		for _, flags := range []VariantType{VTArray, VTByRef | VTArray} {
			v := Variant{Type: flags | tc.vt, Value: array}
			if _, err := writeVariant(
				v,
			); err == nil ||
				!strings.Contains(err.Error(), "SAFEARRAY element 1") {
				t.Errorf("%s with invalid %T: got %v", v.Type, tc.bad, err)
			}
		}
	}
}

func TestMixedArrayRequiresExplicitVariantsBeforeDispatch(t *testing.T) {
	c, g, wire := testPersistent()
	g.items["A"] = registeredItem{handle: 1}
	server := &Server{ctx: t.Context(), conn: c}
	group := &Group{server: server, id: 1}
	a := Array{ElementType: VTVariant, Bounds: []ArrayBound{{Count: 1}}, Values: []any{int32(42)}}
	v := Variant{Type: VTArray | VTVariant, Value: a}
	if result, err := server.WriteItem(
		t.Context(),
		"A",
		v,
	); result != nil ||
		!errors.Is(err, ErrWriteNotAttempted) {
		t.Fatalf("single write = %+v, %v", result, err)
	}
	results, err := group.WriteItems(t.Context(), []WriteRequest{{ItemID: "A", Variant: v}})
	if err != nil || len(results) != 1 || !errors.Is(results[0].Error, ErrWriteNotAttempted) ||
		wire.calls.Load() != 0 {
		t.Fatalf("group write = %+v, %v, RPCs = %d", results, err, wire.calls.Load())
	}
	a.Values = []any{
		Variant{Type: VTI4, Value: int32(42)},
		Variant{Type: VTInt, Value: int32(42)},
		Variant{Type: VTEmpty},
		Variant{Type: VTNull},
	}
	a.Bounds[0].Count = uint32(len(a.Values))
	v.Value = a
	if got := valueRoundTrip(t, v); !reflect.DeepEqual(got, v) {
		t.Fatalf("mixed array = %#v, want %#v", got, v)
	}
}

func TestReadArrayValidatesCountsBeforeNestedValues(t *testing.T) {
	a := Array{
		ElementType: VTVariant,
		Bounds:      []ArrayBound{{Count: 1}},
		Values:      []any{Variant{Type: VTEmpty}},
	}
	wire, err := writeArray(a, 0)
	if err != nil {
		t.Fatal(err)
	}
	data := wire.ArrayStructs.GetValue().(*oaut.SafeArrayVariant)
	data.Variant[0] = nil
	for _, mismatch := range []string{"size", "length"} {
		data.Size = 0
		if mismatch == "length" {
			data.Size = 1
			data.Variant = append(data.Variant, nil)
		}
		got, err := readArray(wire, VTVariant, 0)
		if err == nil || !strings.Contains(err.Error(), "payload does not match bounds") ||
			got.Values != nil {
			t.Errorf("%s mismatch: got %+v, %v", mismatch, got, err)
		}
	}
}

func TestEmptyArrayStillValidatesAllBounds(t *testing.T) {
	_, err := arrayCount([]ArrayBound{{Count: 0}, {Lower: math.MaxInt32, Count: 2}})
	if err == nil {
		t.Fatal("accepted overflowing upper bound after empty dimension")
	}
}
