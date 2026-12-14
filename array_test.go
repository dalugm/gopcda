package opcda

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/oiweiwei/go-msrpc/msrpc/dcom/oaut"
	"github.com/oiweiwei/go-msrpc/ndr"
)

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
		if got := valueRoundTrip(t, a); !reflect.DeepEqual(got, a) {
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

func checkArrayFixture(t *testing.T, fixture string, vt uint16, values []any) {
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
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got=%#v err=%v", got, err)
	}
	// The released upstream codec must read our wire contract and produce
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
	if err != nil || !reflect.DeepEqual(got, want) {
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
		vt     uint16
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
			v, err := writeVariant(want)
			if err != nil {
				t.Fatal(err)
			}
			wire := marshalTestVariant(t, v)
			for _, marker := range []uint32{0x72657355, 1} { // "User" and 1
				binary.LittleEndian.PutUint32(wire[68:], marker)
				binary.LittleEndian.PutUint32(wire[72:], marker)
				got, err := decodeTestVariant(wire)
				// Older NDR readers alias repeated numeric markers. Only that
				// specific error is safe until both elements can be decoded.
				if marker == 1 && errors.Is(err, errAliasedArrayElement) {
					continue
				}
				if err != nil || !reflect.DeepEqual(got, want) {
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
		if _, err := writeVariant(a); err == nil {
			t.Fatalf("accepted %#v", a)
		}
	}
}

func TestEmptyArrayStillValidatesAllBounds(t *testing.T) {
	_, err := arrayCount([]ArrayBound{{Count: 0}, {Lower: math.MaxInt32, Count: 2}})
	if err == nil {
		t.Fatal("accepted overflowing upper bound after empty dimension")
	}
}
