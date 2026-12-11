package opcda

import (
	"context"
	"errors"
	"fmt"
	"math"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/dalugm/gopcda/internal/automation"
	"github.com/oiweiwei/go-msrpc/msrpc/dcom/oaut"
	"github.com/oiweiwei/go-msrpc/ndr"
)

// Depth counts enclosing wire VARIANTs. A scalar or typed array occupies one level.
const maxVariantLevels = 32

var errVariantNesting = fmt.Errorf("VARIANT nesting exceeds %d", maxVariantLevels)

func writeVariant(value any) (*oaut.Variant, error) {
	return writeVariantDepth(value, 0)
}

func writeVariantDepth(value any, depth int) (*oaut.Variant, error) {
	if depth >= maxVariantLevels {
		return nil, errVariantNesting
	}
	v := &oaut.Variant{Size: 3, VarUnion: &oaut.Variant_VarUnion{}}
	switch x := value.(type) {
	case bool:
		var b int16
		if x {
			b = -1
		}
		v.VT = VTBool
		v.VarUnion.Value = &oaut.Variant_VarUnion_Bool{Bool: b}
	case int8:
		v.VT = VTI1
		v.VarUnion.Value = &oaut.Variant_VarUnion_Char{Char: uint8(x)}
	case uint8:
		v.VT = VTUI1
		v.VarUnion.Value = &oaut.Variant_VarUnion_Byte{Byte: x}
	case int16:
		v.VT = VTI2
		v.VarUnion.Value = &oaut.Variant_VarUnion_Short{Short: x}
	case uint16:
		v.VT = VTUI2
		v.VarUnion.Value = &oaut.Variant_VarUnion_Ushort{Ushort: x}
	case int32:
		v.VT = VTI4
		v.VarUnion.Value = &oaut.Variant_VarUnion_Long{Long: x}
	case uint32:
		v.VT = VTUI4
		v.VarUnion.Value = &oaut.Variant_VarUnion_Ulong{Ulong: x}
	case int64:
		v.Size = 4
		v.VT = VTI8
		v.VarUnion.Value = &oaut.Variant_VarUnion_LongLongValue{LongLongValue: x}
	case uint64:
		v.Size = 4
		v.VT = VTUI8
		v.VarUnion.Value = &oaut.Variant_VarUnion_UlongLong{UlongLong: x}
	case float32:
		if math.IsNaN(float64(x)) || math.IsInf(float64(x), 0) {
			return nil, errors.New("write value must be finite")
		}
		v.VT = VTR4
		v.VarUnion.Value = &oaut.Variant_VarUnion_Float{Float: x}
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return nil, errors.New("write value must be finite")
		}
		v.Size = 4
		v.VT = VTR8
		v.VarUnion.Value = &oaut.Variant_VarUnion_Double{Double: x}
	case string:
		if !utf8.ValidString(x) {
			return nil, errors.New("write string must be valid UTF-8")
		}
		if uint64(len(x)) > math.MaxUint32/2 {
			return nil, errors.New("write string is too large")
		}
		v.VT = VTBSTR
		v.VarUnion.Value = &oaut.Variant_VarUnion_BSTR{
			BSTR: &oaut.String{
				Data:    x,
				Size:    uint32(len(utf16.Encode([]rune(x)))),
				IsEmpty: x == "",
			},
		}
		v.Size = uint32((36 + 2*len(utf16.Encode([]rune(x))) + 7) / 8)
	default:
		var err error
		v, err = writeExtendedValue(value, depth)
		if err != nil {
			return nil, err
		}
		if v.VT&(VTArray|VTByRef) != 0 {
			wire, err := ndr.Marshal(
				ndr.MarshalNDRFunc(
					func(ctx context.Context, w ndr.Writer) error { return marshalWriteVariant(ctx, w, v) },
				),
			)
			if err != nil {
				return nil, err
			}
			v.Size = uint32((len(wire) + 7) / 8)
		}
	}
	return v, nil
}

func scalarValue(v *oaut.Variant) (any, error) {
	return scalarValueDepth(v, 0)
}

func scalarValueDepth(v *oaut.Variant, depth int) (any, error) {
	if depth >= maxVariantLevels {
		return nil, errVariantNesting
	}
	if v == nil || v.VarUnion == nil {
		return nil, errors.New("missing VARIANT value")
	}
	if v.VT&VTByRef != 0 {
		base := *v
		base.VT &^= VTByRef
		if base.VT == VTVariant {
			inner, ok := v.VarUnion.GetValue().(*oaut.Variant)
			if !ok || inner == nil {
				return nil, errors.New("missing BYREF VARIANT")
			}
			value, err := scalarValueDepth(inner, depth+1)
			if inner.VT&VTByRef == 0 {
				value = Variant{Type: inner.VT, Value: value}
			}
			return Variant{Type: v.VT, Value: value}, err
		}
		value, err := scalarValueDepth(&base, depth)
		return Variant{Type: v.VT, Value: value}, err
	}
	if v.VT&VTArray != 0 {
		a, ok := v.VarUnion.GetValue().(*oaut.SafeArray)
		if !ok {
			return nil, errors.New("invalid SAFEARRAY")
		}
		return readArray(a, v.VT&^VTArray, depth)
	}
	switch v.VT {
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
