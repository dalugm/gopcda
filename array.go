package opcda

import (
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/oiweiwei/go-msrpc/msrpc/dcom/oaut"
)

const (
	maxArrayDimensions = 32
	maxArrayElements   = 1 << 20
)

// ArrayBound describes one SAFEARRAY dimension. Count is the number of elements.
type ArrayBound struct {
	Lower int32  `json:"lower"`
	Count uint32 `json:"count"`
}

// Array preserves SAFEARRAY element types and bounds. Bounds are in wire order:
// rightmost (fastest-changing) dimension first. Values are flat in that order.
// A nil Bounds and nil Values pair represents a null SAFEARRAY.
// VTVariant arrays require a Variant for each element. Other arrays carry
// the Go payloads for ElementType directly.
type Array struct {
	ElementType VariantType  `json:"elementType"`
	Bounds      []ArrayBound `json:"bounds"`
	Values      []any        `json:"values"`
}

func arrayLayout(vt VariantType) (tag, width uint32, features uint16, err error) {
	switch vt {
	case VTI1, VTUI1:
		return uint32(oaut.SafeArrayTypeI1), 1, uint16(oaut.AdvFeatureFlagHaveVarType), nil
	case VTI2, VTUI2, VTBool:
		return uint32(oaut.SafeArrayTypeI2), 2, uint16(oaut.AdvFeatureFlagHaveVarType), nil
	case VTI4, VTUI4, VTR4, VTError, VTInt, VTUint:
		return uint32(oaut.SafeArrayTypeI4), 4, uint16(oaut.AdvFeatureFlagHaveVarType), nil
	case VTI8, VTUI8, VTR8, VTCY, VTDate:
		return uint32(oaut.SafeArrayTypeI8), 8, uint16(oaut.AdvFeatureFlagHaveVarType), nil
	case VTBSTR:
		flags := oaut.AdvFeatureFlagString | oaut.AdvFeatureFlagHaveVarType
		return uint32(oaut.SafeArrayTypeString), 4, uint16(flags), nil
	case VTVariant:
		flags := oaut.AdvFeatureFlagVariant | oaut.AdvFeatureFlagHaveVarType
		return uint32(oaut.SafeArrayTypeVariant), 16, uint16(flags), nil
	default:
		return 0, 0, 0, fmt.Errorf(
			"unsupported SAFEARRAY element type 0x%04x (use VARIANT elements for DECIMAL)",
			uint16(vt),
		)
	}
}

func arrayCount(bounds []ArrayBound) (int, error) {
	if len(bounds) == 0 || len(bounds) > maxArrayDimensions {
		return 0, fmt.Errorf("SAFEARRAY requires 1..%d dimensions", maxArrayDimensions)
	}
	empty := false
	for _, b := range bounds {
		if b.Count == 0 {
			empty = true
			continue
		}
		if int64(b.Lower)+int64(b.Count)-1 > math.MaxInt32 {
			return 0, errors.New("SAFEARRAY upper bound overflows int32")
		}
	}
	if empty {
		return 0, nil
	}
	count := uint64(1)
	for _, b := range bounds {
		count *= uint64(b.Count)
		if count > maxArrayElements {
			return 0, fmt.Errorf("SAFEARRAY exceeds %d elements", maxArrayElements)
		}
	}
	return int(count), nil
}

func writeArray(a Array, depth int) (*oaut.SafeArray, error) {
	tag, width, features, err := arrayLayout(a.ElementType)
	if err != nil {
		return nil, err
	}
	if a.Bounds == nil && a.Values == nil {
		return nil, nil
	}
	count, err := arrayCount(a.Bounds)
	if err != nil {
		return nil, err
	}
	if count != len(a.Values) {
		return nil, fmt.Errorf("SAFEARRAY has %d values, bounds require %d", len(a.Values), count)
	}
	result := &oaut.SafeArray{
		DimsCount:      uint16(len(a.Bounds)),
		Features:       features,
		ElementsLength: width,
		LocksCount:     uint32(a.ElementType) << 16,
		ArrayStructs:   &oaut.SafeArrayUnion{SafeArrayType: tag},
	}
	result.Bound = make([]*oaut.SafeArrayBound, len(a.Bounds))
	for i, b := range a.Bounds {
		result.Bound[i] = &oaut.SafeArrayBound{ElementsCount: b.Count, LowerBound: b.Lower}
	}
	size := uint32(count)
	switch tag {
	case uint32(oaut.SafeArrayTypeI1):
		data := &oaut.ByteSizedArray{Size: size}
		if a.ElementType == VTI1 {
			data.Data, err = encodeArrayElements(a.Values, arrayBits[int8, byte])
		} else {
			data.Data, err = encodeArrayElements(a.Values, arrayBits[uint8, byte])
		}
		result.ArrayStructs.Value = &oaut.SafeArrayUnion_Byte{Byte: data}
	case uint32(oaut.SafeArrayTypeI2):
		data := &oaut.WordSizedArray{Size: size}
		switch a.ElementType {
		case VTI2:
			data.Data, err = encodeArrayElements(a.Values, arrayBits[int16, uint16])
		case VTUI2:
			data.Data, err = encodeArrayElements(a.Values, arrayBits[uint16, uint16])
		case VTBool:
			data.Data, err = encodeArrayElements(
				a.Values,
				func(x bool) (uint16, error) { return uint16(automationBool(x)), nil },
			)
		}
		result.ArrayStructs.Value = &oaut.SafeArrayUnion_Word{Word: data}
	case uint32(oaut.SafeArrayTypeI4):
		data := &oaut.DwordSizedArray{Size: size}
		switch a.ElementType {
		case VTI4, VTInt:
			data.Data, err = encodeArrayElements(a.Values, arrayBits[int32, uint32])
		case VTUI4, VTUint:
			data.Data, err = encodeArrayElements(a.Values, arrayBits[uint32, uint32])
		case VTError:
			data.Data, err = encodeArrayElements(a.Values, arrayBits[ErrorCode, uint32])
		case VTR4:
			data.Data, err = encodeArrayElements(a.Values, func(x float32) (uint32, error) {
				if !finite(float64(x)) {
					return 0, errNonFinite
				}
				return math.Float32bits(x), nil
			})
		}
		result.ArrayStructs.Value = &oaut.SafeArrayUnion_Long{Long: data}
	case uint32(oaut.SafeArrayTypeI8):
		data := &oaut.HyperSizedArray{Size: size}
		switch a.ElementType {
		case VTI8:
			data.Data, err = encodeArrayElements(a.Values, arrayBits[int64, int64])
		case VTUI8:
			data.Data, err = encodeArrayElements(a.Values, arrayBits[uint64, int64])
		case VTCY:
			data.Data, err = encodeArrayElements(a.Values, arrayBits[Currency, int64])
		case VTR8:
			data.Data, err = encodeArrayElements(a.Values, func(x float64) (int64, error) {
				if !finite(x) {
					return 0, errNonFinite
				}
				return int64(math.Float64bits(x)), nil
			})
		case VTDate:
			data.Data, err = encodeArrayElements(a.Values, func(x time.Time) (int64, error) {
				n, err := dateAutomation(x)
				return int64(math.Float64bits(n)), err
			})
		}
		result.ArrayStructs.Value = &oaut.SafeArrayUnion_Hyper{Hyper: data}
	case uint32(oaut.SafeArrayTypeString):
		data := &oaut.SafeArrayString{Size: size}
		data.String, err = encodeArrayElements(a.Values, writeBSTR)
		result.ArrayStructs.Value = &oaut.SafeArrayUnion_String{String: data}
	case uint32(oaut.SafeArrayTypeVariant):
		data := &oaut.SafeArrayVariant{Size: size}
		data.Variant, err = encodeArrayElements(a.Values, func(x Variant) (*oaut.Variant, error) {
			return writeVariantDepth(x, depth+1)
		})
		result.ArrayStructs.Value = &oaut.SafeArrayUnion_Variant{Variant: data}
	}
	if err != nil {
		return nil, err
	}
	return result, nil
}

type arrayInteger interface {
	~int8 | ~uint8 | ~int16 | ~uint16 | ~int32 | ~uint32 | ~int64 | ~uint64
}

// SAFEARRAYs share wire storage between signed and unsigned types of the same width.
func arrayBits[T arrayInteger, W byte | uint16 | uint32 | int64](x T) (W, error) {
	return W(x), nil
}

// Check the declared element type before converting directly to the wire slice.
func encodeArrayElements[T, W any](values []any, encode func(T) (W, error)) ([]W, error) {
	data := make([]W, len(values))
	for i, raw := range values {
		value, ok := raw.(T)
		if !ok {
			return nil, fmt.Errorf("SAFEARRAY element %d: expected %T, got %T", i, value, raw)
		}
		element, err := encode(value)
		if err != nil {
			return nil, fmt.Errorf("SAFEARRAY element %d: %w", i, err)
		}
		data[i] = element
	}
	return data, nil
}

func readArray(a *oaut.SafeArray, vt VariantType, depth int) (Array, error) {
	result := Array{ElementType: vt}
	tag, width, features, err := arrayLayout(vt)
	if err != nil {
		return result, err
	}
	if a == nil {
		return result, nil
	}
	if a.ArrayStructs == nil || a.ArrayStructs.SafeArrayType != tag || a.ElementsLength != width ||
		int(a.DimsCount) != len(a.Bound) || len(a.Bound) > maxArrayDimensions {
		return result, errors.New("inconsistent SAFEARRAY header")
	}
	if a.Features&uint16(oaut.AdvFeatureFlagHaveVarType) != 0 &&
		VariantType(a.LocksCount>>16) != vt {
		return result, errors.New("SAFEARRAY element type disagrees with VARIANT")
	}
	typeFeatures := uint16(
		oaut.AdvFeatureFlagString | oaut.AdvFeatureFlagUnknown | oaut.AdvFeatureFlagDispatch | oaut.AdvFeatureFlagVariant,
	)
	if a.Features&typeFeatures != features&typeFeatures {
		return result, errors.New("inconsistent SAFEARRAY features")
	}
	result.Bounds = make([]ArrayBound, len(a.Bound))
	for i, b := range a.Bound {
		if b == nil {
			return result, errors.New("missing SAFEARRAY bound")
		}
		result.Bounds[i] = ArrayBound{Lower: b.LowerBound, Count: b.ElementsCount}
	}
	count, err := arrayCount(result.Bounds)
	if err != nil {
		return result, err
	}
	result.Values, err = readArrayValues(a.ArrayStructs, count, vt, depth)
	return result, err
}

func readArrayValues(
	data *oaut.SafeArrayUnion,
	count int,
	vt VariantType,
	depth int,
) ([]any, error) {
	switch p := data.GetValue().(type) {
	case *oaut.ByteSizedArray:
		if p == nil {
			break
		}
		return decodeArrayElements(count, p.Size, p.Data, func(n byte) (any, error) {
			if vt == VTI1 {
				return int8(n), nil
			}
			return n, nil
		})
	case *oaut.WordSizedArray:
		if p == nil {
			break
		}
		return decodeArrayElements(count, p.Size, p.Data, func(n uint16) (any, error) {
			switch vt {
			case VTI2:
				return int16(n), nil
			case VTBool:
				return n != 0, nil
			default:
				return n, nil
			}
		})
	case *oaut.DwordSizedArray:
		if p == nil {
			break
		}
		return decodeArrayElements(count, p.Size, p.Data, func(n uint32) (any, error) {
			switch vt {
			case VTI4, VTInt:
				return int32(n), nil
			case VTR4:
				return math.Float32frombits(n), nil
			case VTError:
				return ErrorCode(n), nil
			default:
				return n, nil
			}
		})
	case *oaut.HyperSizedArray:
		if p == nil {
			break
		}
		return decodeArrayElements(count, p.Size, p.Data, func(n int64) (any, error) {
			switch vt {
			case VTUI8:
				return uint64(n), nil
			case VTR8:
				return math.Float64frombits(uint64(n)), nil
			case VTCY:
				return Currency(n), nil
			case VTDate:
				return automationDate(math.Float64frombits(uint64(n)))
			default:
				return n, nil
			}
		})
	case *oaut.SafeArrayString:
		if p == nil {
			break
		}
		return decodeArrayElements(count, p.Size, p.String, func(s *oaut.String) (any, error) {
			if s == nil {
				return "", nil
			}
			return s.Data, nil
		})
	case *oaut.SafeArrayVariant:
		if p == nil {
			break
		}
		return decodeArrayElements(count, p.Size, p.Variant, func(v *oaut.Variant) (any, error) {
			return readVariant(v, depth+1)
		})
	default:
		return nil, errors.New("invalid SAFEARRAY payload")
	}
	return nil, errors.New("missing SAFEARRAY data")
}

// Validate both counts before allocating the output or descending into nested values.
func decodeArrayElements[T any](
	count int,
	size uint32,
	data []T,
	decode func(T) (any, error),
) ([]any, error) {
	if int(size) != count || len(data) != count {
		return nil, errors.New("SAFEARRAY payload does not match bounds")
	}
	values := make([]any, count)
	for i, raw := range data {
		value, err := decode(raw)
		if err != nil {
			return nil, fmt.Errorf("SAFEARRAY element %d: %w", i, err)
		}
		values[i] = value
	}
	return values, nil
}
