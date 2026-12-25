package opcda

import (
	"testing"

	"github.com/oiweiwei/go-msrpc/msrpc/dcom/oaut"
)

func TestVariantType(t *testing.T) {
	for _, tt := range []struct {
		vt    VariantType
		name  string
		array bool
		byRef bool
	}{
		{VTEmpty, "VT_EMPTY", false, false},
		{VTNull, "VT_NULL", false, false},
		{VTI4, "VT_I4", false, false},
		{VTInt, "VT_INT", false, false},
		{VTUnknown, "VT_UNKNOWN", false, false},
		{VTArray, "VT_ARRAY", true, false},
		{VTByRef, "VT_BYREF", false, true},
		{VTArray | VTBool, "VT_ARRAY | VT_BOOL", true, false},
		{VTByRef | VTI4, "VT_BYREF | VT_I4", false, true},
		{VTByRef | VTArray | VTR8, "VT_BYREF | VT_ARRAY | VT_R8", true, true},
		{0x000f, "unknown(0x000F)", false, false},
		{0xffff, "VT_BYREF | VT_ARRAY | unknown(0x9FFF)", true, true},
	} {
		if got := tt.vt.String(); got != tt.name {
			t.Errorf("0x%04x.String() = %q, want %q", uint16(tt.vt), got, tt.name)
		}
		if tt.vt.IsArray() != tt.array || tt.vt.IsByRef() != tt.byRef {
			t.Errorf(
				"%s: IsArray() = %t, IsByRef() = %t",
				tt.name,
				tt.vt.IsArray(),
				tt.vt.IsByRef(),
			)
		}
	}
}

func TestVARTYPEConstantsMatchBindings(t *testing.T) {
	for _, tt := range []struct {
		local    VariantType
		upstream oaut.VarEnum
	}{
		{VTEmpty, oaut.VarEmpty},
		{VTNull, oaut.VarNull},
		{VTI1, oaut.VarEnumI1},
		{VTUI1, oaut.VarEnumUI1},
		{VTI2, oaut.VarEnumI2},
		{VTUI2, oaut.VarEnumUI2},
		{VTI4, oaut.VarEnumI4},
		{VTUI4, oaut.VarEnumUI4},
		{VTI8, oaut.VarEnumI8},
		{VTUI8, oaut.VarEnumUI8},
		{VTR4, oaut.VarEnumR4},
		{VTR8, oaut.VarEnumR8},
		{VTCY, oaut.VarCurrency},
		{VTDate, oaut.VarEnumDate},
		{VTBSTR, oaut.VarEnumString},
		{VTDispatch, oaut.VarEnumDispatch},
		{VTError, oaut.VarEnumError},
		{VTBool, oaut.VarEnumBool},
		{VTVariant, oaut.VarEnumVariant},
		{VTUnknown, oaut.VarEnumUnknown},
		{VTDecimal, oaut.VarEnumDecimal},
		{VTInt, oaut.VarEnumInt},
		{VTUint, oaut.VarEnumUint},
		{VTRecord, oaut.VarEnumRecord},
		{VTArray, oaut.VarEnumArray},
		{VTByRef, oaut.VarEnumByref},
	} {
		if tt.local != VariantType(tt.upstream) {
			t.Fatalf("local 0x%04x differs from upstream %v", uint16(tt.local), tt.upstream)
		}
	}
	const reference = VTR8 | VTArray | VTByRef
	if reference != 0x6005 {
		t.Fatalf("array reference tag = 0x%04x", uint16(reference))
	}
}
