package opcda

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/oiweiwei/go-msrpc/msrpc/dcom/oaut"
	"github.com/oiweiwei/go-msrpc/ndr"
	syncio "github.com/oiweiwei/go-opcda/opc/opcda/iopcsyncio/v0"
)

func valueRoundTrip(t *testing.T, value Variant) Variant {
	t.Helper()
	v, err := writeVariant(value)
	if err != nil {
		t.Fatal(err)
	}
	got, err := decodeTestVariant(marshalTestVariant(t, v))
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func marshalTestVariant(t testing.TB, v *oaut.Variant) []byte {
	t.Helper()
	wire, err := ndr.Marshal(
		ndr.MarshalNDRFunc(
			func(ctx context.Context, w ndr.Writer) error { return marshalWriteVariant(ctx, w, v) },
		),
	)
	if err != nil {
		t.Fatal(err)
	}
	return wire
}

func unmarshalTestVariant(wire []byte) (*oaut.Variant, error) {
	var decoded oaut.Variant
	err := ndr.Unmarshal(
		wire,
		ndr.UnmarshalNDRFunc(
			func(ctx context.Context, r ndr.Reader) error { return unmarshalReadVariant(ctx, r, &decoded) },
		),
	)
	return &decoded, err
}

func decodeTestVariant(wire []byte) (Variant, error) {
	v, err := unmarshalTestVariant(wire)
	if err != nil {
		return Variant{}, err
	}
	return readVariant(v, 0)
}

func BenchmarkWriteVariant(b *testing.B) {
	const count = 512
	array := Array{
		ElementType: VTR4,
		Bounds:      []ArrayBound{{Count: count}},
		Values:      make([]any, count),
	}
	for i := range array.Values {
		array.Values[i] = float32(i)
	}
	for _, tc := range []struct {
		name  string
		value Variant
	}{
		{"Float32", Variant{Type: VTR4, Value: float32(1)}},
		{"Float32Array512", Variant{Type: VTArray | VTR4, Value: array}},
		{"ByRefFloat32Array512", Variant{Type: VTByRef | VTArray | VTR4, Value: array}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := writeVariant(tc.value); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestArrayAndReferenceTypeMatrix(t *testing.T) {
	for _, tt := range []struct {
		vt    VariantType
		value any
	}{
		{16, int8(-128)},
		{17, uint8(255)},
		{2, int16(-32768)},
		{18, uint16(65535)},
		{3, int32(-2147483648)},
		{19, uint32(0xffffffff)},
		{20, int64(-9223372036854775808)},
		{21, uint64(0xffffffffffffffff)},
		{4, float32(-1.25)},
		{5, float64(1.25)},
		{6, Currency(-12345)},
		{7, time.Date(1899, 12, 29, 6, 0, 0, 0, time.UTC)},
		{8, "\U0001f600\x00"},
		{10, ErrorCode(0x80004005)},
		{11, true},
		{22, int32(-7)},
		{23, uint32(7)},
	} {
		a := Array{ElementType: tt.vt, Bounds: []ArrayBound{{Count: 1}}, Values: []any{tt.value}}
		got := valueRoundTrip(t, Variant{Type: VTArray | a.ElementType, Value: a})
		if got.Type != VTArray|tt.vt || !reflect.DeepEqual(got.Value, a) {
			t.Fatalf("array %s: got=%#v want=%#v", tt.vt, got, a)
		}
		v := Variant{Type: tt.vt | 0x4000, Value: tt.value}
		if got := valueRoundTrip(t, v); !reflect.DeepEqual(got, v) {
			t.Fatalf("reference %s: got=%#v want=%#v", tt.vt, got, v)
		}
	}
	inner := Array{ElementType: 8, Bounds: []ArrayBound{{Count: 2}}, Values: []any{"", "nested"}}
	for _, a := range []Array{
		{ElementType: 3},
		{ElementType: 3, Bounds: []ArrayBound{{Count: 0}}, Values: []any{}},
		{ElementType: 12, Bounds: []ArrayBound{{Count: 3}}, Values: []any{Variant{Type: 0x2008, Value: inner}, Variant{Type: 0x4003, Value: int32(2)}, Variant{Type: 1}}},
	} {
		got := valueRoundTrip(t, Variant{Type: VTArray | a.ElementType, Value: a})
		if got.Type != VTArray|a.ElementType || !reflect.DeepEqual(got.Value, a) {
			t.Fatalf("got=%#v want=%#v", got, a)
		}
	}
}

func TestExactValueJSON(t *testing.T) {
	for _, tt := range []struct {
		value any
		want  string
	}{
		{Variant{Type: VTInt, Value: int32(7)}, `{"type":22,"value":7}`},
		{AccessRead | AccessWrite, "3"},
		{Currency(-9223372036854775808), `"-922337203685477.5808"`},
		{Decimal{Hi: 0xffffffff, Lo: 0xffffffffffffffff, Scale: 28}, `"7.9228162514264337593543950335"`},
		{Decimal{Negative: true, Scale: 2}, `"-0.00"`},
	} {
		got, err := json.Marshal(tt.value)
		if err != nil || string(got) != tt.want {
			t.Fatalf("got=%s want=%s error=%v", got, tt.want, err)
		}
	}
	if _, err := json.Marshal(Decimal{Scale: 29}); err == nil {
		t.Fatal("accepted invalid scale")
	}
}

func TestBatchWriteExtendedValues(t *testing.T) {
	values := []Variant{
		{
			Type: VTArray | VTBSTR,
			Value: Array{
				ElementType: VTBSTR,
				Bounds:      []ArrayBound{{Count: 2}},
				Values:      []any{"a\x00b", ""},
			},
		},
		{Type: VTDecimal, Value: Decimal{Lo: 12345, Scale: 2}},
		{Type: VTByRef | VTI4, Value: int32(-7)},
		{Type: VTBSTR, Value: "tail"},
	}
	request := &batchWriteRequest{}
	for i, value := range values {
		v, err := writeVariant(value)
		if err != nil {
			t.Fatal(err)
		}
		request.handles = append(request.handles, uint32(i+1))
		request.values = append(request.values, v)
	}
	wire, err := ndr.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	var decoded syncio.WriteRequest
	if err := ndr.Unmarshal(
		wire,
		ndr.UnmarshalNDRFunc(func(ctx context.Context, r ndr.Reader) error {
			return decoded.UnmarshalNDR(ctx, bindingsReader{Reader: r, count: len(values)})
		}),
	); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decoded.Server, request.handles) ||
		len(decoded.ItemValues) != len(values) {
		t.Fatal("lost write handles or values")
	}
	for i, v := range decoded.ItemValues {
		got, err := readVariant(v, 0)
		want := values[i]
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("item %d got=%#v want=%#v error=%v", i, got, want, err)
		}
	}
}
