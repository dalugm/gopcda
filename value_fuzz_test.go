package opcda

import (
	"encoding/hex"
	"reflect"
	"testing"
	"time"
)

// FuzzVariantNDR exercises deferred pointers as well as the conversion from
// wire VARIANTs to Go values. A rejected input is a normal decode outcome.
func FuzzVariantNDR(f *testing.F) {
	f.Add([]byte{})
	for _, fixture := range []string{int32ArrayWire, float32ArrayWire} {
		wire, err := hex.DecodeString(fixture)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(wire)
		f.Add(wire[:len(wire)-1])
	}

	nested := Variant{Type: VTI4, Value: int32(-1)}
	for range maxVariantLevels - 1 {
		nested = Variant{Type: VTByRef | VTVariant, Value: nested}
	}
	for _, seed := range []any{
		Variant{Type: VTEmpty},
		int32(1), float64(-2.5), Currency(-12345),
		time.Unix(0, 0).UTC(),
		Decimal{Lo: 12345, Scale: 2},
		"", "a\x00\U0001f600\x00", nested,
		Array{ElementType: VTR4},
		Array{ElementType: VTBSTR, Bounds: []ArrayBound{{Count: 2}}, Values: []any{"", "x\x00"}},
		Array{
			ElementType: VTVariant,
			Bounds:      []ArrayBound{{Lower: -1, Count: 2}, {Count: 1}},
			Values: []any{
				Variant{Type: VTByRef | VTI4, Value: int32(2)},
				Variant{Type: VTBSTR, Value: "nested"},
			},
		},
	} {
		v, err := writeVariant(seed)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(marshalTestVariant(f, v))
	}

	f.Fuzz(func(t *testing.T, wire []byte) {
		value, err := decodeTestVariant(wire)
		if err != nil {
			return
		}
		// Some readable values, such as non-finite floats, cannot be written.
		// For writable values compare semantics, since NDR pointer IDs can vary.
		v, err := writeVariant(value)
		if err != nil {
			return
		}
		got, err := decodeTestVariant(marshalTestVariant(t, v))
		if err != nil || !reflect.DeepEqual(got, value) {
			t.Fatalf("VARIANT round trip got %#v, want %#v, err=%v", got, value, err)
		}
	})
}
