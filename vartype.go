package opcda

import "fmt"

// VariantType is an Automation VARTYPE, including any VTArray and VTByRef flags.
// Its zero value is VTEmpty.
type VariantType uint16

// Automation VARTYPE constants for Variant.Type and Array.ElementType.
// Upstream generates mutable enum variables; tests keep these fixed protocol
// constants aligned without exposing mutable, binding-specific values.
const (
	VTEmpty    VariantType = 0x0000
	VTNull     VariantType = 0x0001
	VTI2       VariantType = 0x0002
	VTI4       VariantType = 0x0003
	VTR4       VariantType = 0x0004
	VTR8       VariantType = 0x0005
	VTCY       VariantType = 0x0006
	VTDate     VariantType = 0x0007
	VTBSTR     VariantType = 0x0008
	VTDispatch VariantType = 0x0009
	VTError    VariantType = 0x000a
	VTBool     VariantType = 0x000b
	VTVariant  VariantType = 0x000c
	VTUnknown  VariantType = 0x000d
	VTDecimal  VariantType = 0x000e
	VTI1       VariantType = 0x0010
	VTUI1      VariantType = 0x0011
	VTUI2      VariantType = 0x0012
	VTUI4      VariantType = 0x0013
	VTI8       VariantType = 0x0014
	VTUI8      VariantType = 0x0015
	VTInt      VariantType = 0x0016
	VTUint     VariantType = 0x0017
	VTRecord   VariantType = 0x0024
	VTArray    VariantType = 0x2000
	VTByRef    VariantType = 0x4000
)

// IsArray reports whether the VT_ARRAY flag is set.
func (vt VariantType) IsArray() bool { return vt&VTArray != 0 }

// IsByRef reports whether the VT_BYREF flag is set.
func (vt VariantType) IsByRef() bool { return vt&VTByRef != 0 }

// String returns the Automation name with any flags, such as "VT_ARRAY | VT_R4".
// Unknown type codes retain their hexadecimal value.
func (vt VariantType) String() string {
	switch {
	case vt == VTByRef:
		return "VT_BYREF"
	case vt.IsByRef():
		return "VT_BYREF | " + (vt &^ VTByRef).String()
	case vt == VTArray:
		return "VT_ARRAY"
	case vt.IsArray():
		return "VT_ARRAY | " + (vt &^ VTArray).String()
	case int(vt) < len(variantTypeNames) && variantTypeNames[vt] != "":
		return variantTypeNames[vt]
	default:
		return fmt.Sprintf("unknown(0x%04X)", uint16(vt))
	}
}

var variantTypeNames = [...]string{
	VTEmpty:    "VT_EMPTY",
	VTNull:     "VT_NULL",
	VTI1:       "VT_I1",
	VTI2:       "VT_I2",
	VTI4:       "VT_I4",
	VTI8:       "VT_I8",
	VTUI1:      "VT_UI1",
	VTUI2:      "VT_UI2",
	VTUI4:      "VT_UI4",
	VTUI8:      "VT_UI8",
	VTInt:      "VT_INT",
	VTUint:     "VT_UINT",
	VTR4:       "VT_R4",
	VTR8:       "VT_R8",
	VTCY:       "VT_CY",
	VTDate:     "VT_DATE",
	VTBSTR:     "VT_BSTR",
	VTBool:     "VT_BOOL",
	VTError:    "VT_ERROR",
	VTDecimal:  "VT_DECIMAL",
	VTVariant:  "VT_VARIANT",
	VTDispatch: "VT_DISPATCH",
	VTUnknown:  "VT_UNKNOWN",
	VTRecord:   "VT_RECORD",
}
