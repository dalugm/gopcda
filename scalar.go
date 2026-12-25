package opcda

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"
	"unicode/utf8"

	"github.com/dalugm/gopcda/internal/automation"
	"github.com/oiweiwei/go-msrpc/msrpc/dcom/oaut"
	"github.com/oiweiwei/go-msrpc/ndr"
)

// Depth counts enclosing wire VARIANTs. A scalar or typed array occupies one level.
const maxVariantLevels = 32

var errVariantNesting = fmt.Errorf("VARIANT nesting exceeds %d", maxVariantLevels)

func writeVariant(value Variant) (*oaut.Variant, error) {
	return writeVariantDepth(value, 0)
}

func writeVariantDepth(value Variant, depth int) (*oaut.Variant, error) {
	if depth >= maxVariantLevels {
		return nil, errVariantNesting
	}
	v := &oaut.Variant{Size: 3, VT: uint16(value.Type), VarUnion: &oaut.Variant_VarUnion{}}
	base := value.Type &^ VTByRef
	switch {
	case base.IsArray():
		a, ok := value.Value.(Array)
		if !ok || a.ElementType != base&^VTArray {
			return nil, fmt.Errorf(
				"%s requires an Array with element type %s",
				value.Type,
				base&^VTArray,
			)
		}
		array, err := writeArray(a, depth)
		if err != nil {
			return nil, err
		}
		v.VarUnion.Value = &oaut.Variant_VarUnion_SafeArray{SafeArray: array}
	case value.Type == VTByRef|VTVariant:
		nested, ok := value.Value.(Variant)
		if !ok {
			return nil, errors.New("VT_VARIANT|VT_BYREF requires Variant")
		}
		inner, err := writeVariantDepth(nested, depth+1)
		if err != nil {
			return nil, err
		}
		v.VarUnion.Value = &oaut.Variant_VarUnion_VariantPtr{VariantPtr: inner}
	case base == VTEmpty || base == VTNull:
		if value.Type.IsByRef() || value.Value != nil {
			return nil, errors.New("EMPTY/NULL require nil and cannot be BYREF")
		}
	default:
		if err := setScalar(v, base, value.Value); err != nil {
			return nil, err
		}
	}
	// Measure only the final layout, including any BYREF pointer.
	if value.Type.IsArray() || value.Type.IsByRef() {
		wire, err := ndr.Marshal(ndr.MarshalNDRFunc(func(ctx context.Context, w ndr.Writer) error {
			return marshalWriteVariant(ctx, w, v)
		}))
		if err != nil {
			return nil, err
		}
		v.Size = uint32((len(wire) + 7) / 8)
	}
	return v, nil
}

var errNonFinite = errors.New("write value must be finite")

func finite(x float64) bool { return !math.IsNaN(x) && !math.IsInf(x, 0) }

func automationBool(x bool) int16 {
	if x {
		return -1
	}
	return 0
}

func writeBSTR(x string) (*oaut.String, error) {
	if !utf8.ValidString(x) {
		return nil, errors.New("write string must be valid UTF-8")
	}
	if uint64(len(x)) > math.MaxUint32/2 {
		return nil, errors.New("write string is too large")
	}
	return &oaut.String{Data: x, Size: uint32(ndr.UTF16Len(x)), IsEmpty: x == ""}, nil
}

func setScalar(v *oaut.Variant, base VariantType, value any) error {
	var kind VariantType
	switch x := value.(type) {
	case bool:
		kind = VTBool
		v.VarUnion.Value = &oaut.Variant_VarUnion_Bool{Bool: automationBool(x)}
	case int8:
		kind = VTI1
		v.VarUnion.Value = &oaut.Variant_VarUnion_Char{Char: uint8(x)}
	case uint8:
		kind = VTUI1
		v.VarUnion.Value = &oaut.Variant_VarUnion_Byte{Byte: x}
	case int16:
		kind = VTI2
		v.VarUnion.Value = &oaut.Variant_VarUnion_Short{Short: x}
	case uint16:
		kind = VTUI2
		v.VarUnion.Value = &oaut.Variant_VarUnion_Ushort{Ushort: x}
	case int32:
		if base == VTInt {
			v.VarUnion.Value = &oaut.Variant_VarUnion_Int{Int: x}
			return nil
		}
		kind = VTI4
		v.VarUnion.Value = &oaut.Variant_VarUnion_Long{Long: x}
	case uint32:
		if base == VTUint {
			v.VarUnion.Value = &oaut.Variant_VarUnion_Uint{Uint: x}
			return nil
		}
		kind = VTUI4
		v.VarUnion.Value = &oaut.Variant_VarUnion_Ulong{Ulong: x}
	case int64:
		v.Size = 4
		kind = VTI8
		v.VarUnion.Value = &oaut.Variant_VarUnion_LongLongValue{LongLongValue: x}
	case uint64:
		v.Size = 4
		kind = VTUI8
		v.VarUnion.Value = &oaut.Variant_VarUnion_UlongLong{UlongLong: x}
	case float32:
		if !finite(float64(x)) {
			return errNonFinite
		}
		kind = VTR4
		v.VarUnion.Value = &oaut.Variant_VarUnion_Float{Float: x}
	case float64:
		if !finite(x) {
			return errNonFinite
		}
		v.Size = 4
		kind = VTR8
		v.VarUnion.Value = &oaut.Variant_VarUnion_Double{Double: x}
	case string:
		str, err := writeBSTR(x)
		if err != nil {
			return err
		}
		kind = VTBSTR
		v.VarUnion.Value = &oaut.Variant_VarUnion_BSTR{BSTR: str}
		v.Size = uint32((36 + 2*uint64(str.Size) + 7) / 8)
	case Currency:
		kind = VTCY
		v.Size = 4
		v.VarUnion.Value = &oaut.Variant_VarUnion_Currency{
			Currency: &oaut.Currency{Int64: int64(x)},
		}
	case Decimal:
		if x.Scale > automation.MaxDecimalScale {
			return errDecimalScale
		}
		var sign uint8
		if x.Negative {
			sign = decimalNegativeSign
		}
		kind = VTDecimal
		v.Size = 5
		v.VarUnion.Value = &oaut.Variant_VarUnion_Decimal{
			Decimal: &oaut.Decimal{Hi32: x.Hi, Lo64: x.Lo, Scale: x.Scale, Sign: sign},
		}
	case ErrorCode:
		kind = VTError
		v.VarUnion.Value = &oaut.Variant_VarUnion_HResult{HResult: int32(x)}
	case time.Time:
		date, err := dateAutomation(x)
		if err != nil {
			return err
		}
		kind = VTDate
		v.Size = 4
		v.VarUnion.Value = &oaut.Variant_VarUnion_Date{Date: date}
	default:
		return fmt.Errorf("unsupported write type %T for %s", value, base)
	}
	if kind != base {
		return fmt.Errorf("value type %s does not match %s", kind, base)
	}
	return nil
}

func readVariant(v *oaut.Variant, depth int) (Variant, error) {
	if depth >= maxVariantLevels {
		return Variant{}, errVariantNesting
	}
	if v == nil || v.VarUnion == nil {
		return Variant{}, errors.New("missing VARIANT value")
	}
	value, err := variantPayload(v, depth)
	if err != nil {
		return Variant{}, err
	}
	return Variant{Type: VariantType(v.VT), Value: value}, nil
}

func variantPayload(v *oaut.Variant, depth int) (any, error) {
	vt := VariantType(v.VT)
	if vt == VTByRef|VTVariant {
		inner, ok := v.VarUnion.GetValue().(*oaut.Variant)
		if !ok || inner == nil {
			return nil, errors.New("missing BYREF VARIANT")
		}
		return readVariant(inner, depth+1)
	}
	vt &^= VTByRef
	if vt.IsArray() {
		a, ok := v.VarUnion.GetValue().(*oaut.SafeArray)
		if !ok {
			return nil, errors.New("invalid SAFEARRAY")
		}
		return readArray(a, vt&^VTArray, depth)
	}
	switch vt {
	case VTEmpty, VTNull:
		return nil, nil
	case VTI2, VTI4, VTR4, VTR8, VTUI1, VTUI2, VTUI4, VTI8, VTUI8, VTInt, VTUint:
		return v.VarUnion.GetValue(), nil
	case VTDate:
		value, ok := v.VarUnion.GetValue().(float64)
		if !ok {
			return nil, errors.New("invalid VARIANT_DATE")
		}
		return automationDate(value)
	case VTCY:
		value, ok := v.VarUnion.GetValue().(*oaut.Currency)
		if !ok || value == nil {
			return nil, errors.New("invalid VARIANT_CY")
		}
		return Currency(value.Int64), nil
	case VTDecimal:
		value, ok := v.VarUnion.GetValue().(*oaut.Decimal)
		if !ok || value == nil || value.Scale > automation.MaxDecimalScale ||
			(value.Sign != 0 && value.Sign != decimalNegativeSign) {
			return nil, errors.New("invalid VARIANT_DECIMAL")
		}
		return Decimal{
			Hi:       value.Hi32,
			Lo:       value.Lo64,
			Scale:    value.Scale,
			Negative: value.Sign == decimalNegativeSign,
		}, nil
	case VTError:
		value, ok := v.VarUnion.GetValue().(int32)
		if !ok {
			return nil, errors.New("invalid VARIANT_ERROR")
		}
		return ErrorCode(uint32(value)), nil
	case VTBSTR:
		value, ok := v.VarUnion.GetValue().(*oaut.String)
		if !ok {
			return nil, errors.New("invalid VARIANT_BSTR")
		}
		if value == nil {
			return "", nil
		}
		return value.Data, nil
	case VTI1:
		value, ok := v.VarUnion.GetValue().(uint8)
		if !ok {
			return nil, errors.New("invalid VARIANT_I1")
		}
		return int8(value), nil
	case VTBool:
		value, ok := v.VarUnion.GetValue().(int16)
		if !ok {
			return nil, errors.New("invalid VARIANT_BOOL")
		}
		return value != 0, nil
	default:
		return nil, fmt.Errorf("unsupported VARIANT type 0x%04x", v.VT)
	}
}
