package main

import (
	"fmt"

	opcda "github.com/dalugm/gopcda"
)

func variantTypeName(vt uint16) string {
	base := vt &^ (opcda.VTArray | opcda.VTByRef)
	var name string
	switch base {
	case opcda.VTEmpty:
		name = "VT_EMPTY (empty)"
	case opcda.VTNull:
		name = "VT_NULL (null)"
	case opcda.VTI1:
		name = "VT_I1 (int8)"
	case opcda.VTI2:
		name = "VT_I2 (int16)"
	case opcda.VTI4:
		name = "VT_I4 (int32)"
	case opcda.VTI8:
		name = "VT_I8 (int64)"
	case opcda.VTUI1:
		name = "VT_UI1 (uint8)"
	case opcda.VTUI2:
		name = "VT_UI2 (uint16)"
	case opcda.VTUI4:
		name = "VT_UI4 (uint32)"
	case opcda.VTUI8:
		name = "VT_UI8 (uint64)"
	case opcda.VTInt:
		name = "VT_INT (int32)"
	case opcda.VTUint:
		name = "VT_UINT (uint32)"
	case opcda.VTR4:
		name = "VT_R4 (float32)"
	case opcda.VTR8:
		name = "VT_R8 (float64)"
	case opcda.VTCY:
		name = "VT_CY (currency)"
	case opcda.VTDate:
		name = "VT_DATE (date/time)"
	case opcda.VTBSTR:
		name = "VT_BSTR (string)"
	case opcda.VTBool:
		name = "VT_BOOL (bool)"
	case opcda.VTError:
		name = "VT_ERROR (error code)"
	case opcda.VTDecimal:
		name = "VT_DECIMAL (decimal)"
	case opcda.VTVariant:
		name = "VT_VARIANT (variant)"
	case opcda.VTDispatch:
		name = "VT_DISPATCH (IDispatch interface)"
	case opcda.VTUnknown:
		name = "VT_UNKNOWN (IUnknown interface)"
	case opcda.VTRecord:
		name = "VT_RECORD (record)"
	default:
		name = fmt.Sprintf("unknown(0x%04X)", base)
	}
	if vt&opcda.VTArray != 0 {
		name = "VT_ARRAY | " + name
	}
	if vt&opcda.VTByRef != 0 {
		name = "VT_BYREF | " + name
	}
	return name
}
