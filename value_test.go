package opcda

import (
	"testing"
	"time"
)

func TestExtendedScalarRoundTrip(t *testing.T) {
	for _, want := range []Variant{
		{Type: VTCY, Value: Currency(-9223372036854775807)},
		{Type: VTDecimal, Value: Decimal{Hi: 0xffffffff, Lo: 0xffffffffffffffff, Scale: 28, Negative: true}},
		{Type: VTError, Value: ErrorCode(0x80004005)},
		{Type: VTDate, Value: time.Date(2026, 9, 14, 21, 37, 41, 830000000, time.UTC)},
		{Type: VTEmpty},
		{Type: VTNull},
		{Type: VTInt, Value: int32(-7)},
		{Type: VTUint, Value: uint32(0xffffffff)},
	} {
		if got := valueRoundTrip(t, want); got != want {
			t.Fatalf("got %#v, want %#v", got, want)
		}
	}
}

func TestTypedValueRejectsInvalidInputs(t *testing.T) {
	for _, v := range []Variant{
		{Type: VTDecimal, Value: Decimal{Scale: 29}},
		{Type: VTDispatch},
		{Type: VTUnknown},
		{Type: VTRecord},
		{Type: VTInt, Value: int64(1)},
		{Type: VTEmpty, Value: 1},
		{Type: VTDate, Value: time.Date(99, 1, 1, 0, 0, 0, 0, time.UTC)},
		{Type: VTByRef | VTEmpty},
		{Type: VTByRef | VTNull},
		{Type: VTByRef | VTVariant, Value: int32(1)},
		{Type: VTI4, Value: Variant{Type: VTI4, Value: int32(1)}},
		{Type: VTArray | VTR4, Value: Array{ElementType: VTI4}},
		{Type: VTByRef | VTR4, Value: float64(1)},
	} {
		if _, err := writeVariant(v); err == nil {
			t.Fatalf("accepted %#v", v)
		}
	}
}
