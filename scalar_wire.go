package opcda

import (
	"context"
	"errors"
	"fmt"
	"math"
	"unicode/utf16"

	"github.com/oiweiwei/go-msrpc/msrpc/dcom/oaut"
	"github.com/oiweiwei/go-msrpc/ndr"
)

type variantDepthKey struct{}

func variantContext(ctx context.Context, vt VariantType) (context.Context, error) {
	depth, _ := ctx.Value(variantDepthKey{}).(int)
	if depth >= maxVariantLevels {
		return nil, errVariantNesting
	}
	// Fixed-width scalars have no nested values or conformant dimensions.
	switch vt {
	case VTI1, VTUI1, VTI2, VTUI2, VTI4, VTUI4, VTI8, VTUI8, VTInt, VTUint, VTR4, VTR8, VTBool:
		return ctx, nil
	}
	ctx = context.WithValue(ctx, variantDepthKey{}, depth+1)
	// A containing SAFEARRAY's conformant dimensions do not apply to its elements.
	return context.WithValue(ctx, ndr.SizeInfo, struct{}{}), nil
}

func variantTag(vt VariantType) uint32 {
	if vt.IsArray() {
		return uint32(vt & (VTArray | VTByRef))
	}
	return uint32(vt)
}

// marshalWriteVariant keeps nesting bounded across deferred array elements.
func marshalWriteVariant(ctx context.Context, w ndr.Writer, v *oaut.Variant) error {
	if v == nil {
		return errors.New("missing VARIANT")
	}
	vt := VariantType(v.VT)
	ctx, err := variantContext(ctx, vt)
	if err != nil {
		return err
	}
	if vt != VTEmpty && vt != VTNull && (v.VarUnion == nil || v.VarUnion.Value == nil) {
		return errors.New("missing VARIANT payload")
	}
	if !vt.IsByRef() {
		err = v.MarshalNDR(ctx, valueWriter{Writer: w, ctx: ctx})
	} else {
		err = marshalByRefVariant(ctx, w, v)
	}
	if err != nil {
		return err
	}
	return w.WriteDeferred()
}

// gopcda stores BYREF values in their base union arms. The outer pointer
// belongs to the wire representation, including for numeric scalars.
func marshalByRefVariant(ctx context.Context, w ndr.Writer, v *oaut.Variant) error {
	if err := w.WriteAlign(8); err != nil {
		return err
	}
	for _, value := range []any{v.Size, uint32(0), v.VT, uint16(0), uint16(0), uint16(0)} {
		if err := w.WriteData(value); err != nil {
			return err
		}
	}
	if err := w.WriteUnionAlign(8); err != nil {
		return err
	}
	vt := VariantType(v.VT)
	if err := w.WriteSwitch(variantTag(vt)); err != nil {
		return err
	}
	if err := w.WriteUnionAlign(8); err != nil {
		return err
	}
	return w.WritePointer(v, ndr.MarshalNDRFunc(func(_ context.Context, target ndr.Writer) error {
		if vt != VTByRef|VTVariant {
			return v.VarUnion.Value.MarshalNDR(ctx, valueWriter{Writer: target, ctx: ctx})
		}
		inner, ok := v.VarUnion.GetValue().(*oaut.Variant)
		if !ok || inner == nil {
			return errors.New("missing BYREF VARIANT")
		}
		return target.WritePointer(
			inner,
			ndr.MarshalNDRFunc(func(_ context.Context, dst ndr.Writer) error {
				return marshalWriteVariant(ctx, dst, inner)
			}),
		)
	}))
}

func unmarshalReadVariant(ctx context.Context, r ndr.Reader, v *oaut.Variant) error {
	*v = oaut.Variant{VarUnion: &oaut.Variant_VarUnion{}}
	if err := r.ReadAlign(8); err != nil {
		return err
	}
	var reserved uint32
	var reserved16 uint16
	for _, field := range []any{&v.Size, &reserved, &v.VT, &reserved16, &reserved16, &reserved16} {
		if err := r.ReadData(field); err != nil {
			return err
		}
	}
	if err := r.ReadUnionAlign(8); err != nil {
		return err
	}
	var tag uint32
	if err := r.ReadSwitch(&tag); err != nil {
		return err
	}
	vt := VariantType(v.VT)
	if tag != variantTag(vt) {
		return fmt.Errorf("VARIANT type 0x%04x disagrees with union tag 0x%x", v.VT, tag)
	}
	if err := r.ReadUnionAlign(8); err != nil {
		return err
	}
	ctx, err := variantContext(ctx, vt)
	if err != nil {
		return err
	}
	// Consume known COM payloads so unsupported values fail per item, after the
	// response's HRESULT array is available. This does not expose or invoke them.
	switch vt {
	case VTDispatch:
		v.VarUnion.Value = &oaut.Variant_VarUnion_IDispatch{}
	case VTUnknown:
		v.VarUnion.Value = &oaut.Variant_VarUnion_IUnknown{}
	case VTRecord, VTRecord | VTByRef:
		v.VarUnion.Value = &oaut.Variant_VarUnion_Brecord{}
	case VTDispatch | VTByRef:
		v.VarUnion.Value = &oaut.Variant_VarUnion_IDispatchPtr{}
	case VTUnknown | VTByRef:
		v.VarUnion.Value = &oaut.Variant_VarUnion_IUnknownPtr{}
	}
	if v.VarUnion.Value != nil {
		if err := v.VarUnion.Value.UnmarshalNDR(ctx, valueReader{Reader: r, ctx: ctx}); err != nil {
			return err
		}
		return r.ReadDeferred()
	}
	base := vt &^ VTByRef
	body := ndr.UnmarshalNDRFunc(func(ctx context.Context, r ndr.Reader) error {
		switch base {
		case VTEmpty, VTNull:
			if vt.IsByRef() {
				return errors.New("EMPTY/NULL cannot be BYREF")
			}
			return nil
		case VTI2:
			v.VarUnion.Value = &oaut.Variant_VarUnion_Short{}
		case VTI4:
			v.VarUnion.Value = &oaut.Variant_VarUnion_Long{}
		case VTR4:
			v.VarUnion.Value = &oaut.Variant_VarUnion_Float{}
		case VTR8:
			v.VarUnion.Value = &oaut.Variant_VarUnion_Double{}
		case VTCY:
			v.VarUnion.Value = &oaut.Variant_VarUnion_Currency{}
		case VTDate:
			v.VarUnion.Value = &oaut.Variant_VarUnion_Date{}
		case VTBSTR:
			value := &oaut.Variant_VarUnion_BSTR{}
			v.VarUnion.Value = value
			return readBSTRPointer(r, &value.BSTR)
		case VTError:
			v.VarUnion.Value = &oaut.Variant_VarUnion_HResult{}
		case VTBool:
			v.VarUnion.Value = &oaut.Variant_VarUnion_Bool{}
		case VTVariant:
			if !vt.IsByRef() {
				return errors.New("VT_VARIANT requires BYREF")
			}
			value := &oaut.Variant_VarUnion_VariantPtr{}
			v.VarUnion.Value = value
			return r.ReadPointer(
				&value.VariantPtr,
				nil,
				ndr.UnmarshalNDRFunc(func(_ context.Context, r ndr.Reader) error {
					value.VariantPtr = &oaut.Variant{}
					return unmarshalReadVariant(ctx, r, value.VariantPtr)
				}),
			)
		case VTDecimal:
			v.VarUnion.Value = &oaut.Variant_VarUnion_Decimal{}
		case VTI1:
			v.VarUnion.Value = &oaut.Variant_VarUnion_Char{}
		case VTUI1:
			v.VarUnion.Value = &oaut.Variant_VarUnion_Byte{}
		case VTUI2:
			v.VarUnion.Value = &oaut.Variant_VarUnion_Ushort{}
		case VTUI4:
			v.VarUnion.Value = &oaut.Variant_VarUnion_Ulong{}
		case VTI8:
			v.VarUnion.Value = &oaut.Variant_VarUnion_LongLongValue{}
		case VTUI8:
			v.VarUnion.Value = &oaut.Variant_VarUnion_UlongLong{}
		case VTInt:
			v.VarUnion.Value = &oaut.Variant_VarUnion_Int{}
		case VTUint:
			v.VarUnion.Value = &oaut.Variant_VarUnion_Uint{}
		default:
			if !base.IsArray() {
				return fmt.Errorf("unsupported VARIANT type 0x%04x", v.VT)
			}
			elementType := base &^ VTArray
			if elementType != VTEmpty && elementType != VTDispatch && elementType != VTUnknown &&
				elementType != VTRecord {
				if _, _, _, err := arrayLayout(elementType); err != nil {
					return err
				}
			}
			v.VarUnion.Value = &oaut.Variant_VarUnion_SafeArray{}
		}
		return v.VarUnion.Value.UnmarshalNDR(ctx, valueReader{Reader: r, ctx: ctx})
	})
	if vt.IsByRef() {
		var present *byte
		err = r.ReadPointer(
			&present,
			nil,
			ndr.UnmarshalNDRFunc(
				func(_ context.Context, r ndr.Reader) error { present = new(byte); return body.UnmarshalNDR(ctx, r) },
			),
		)
		if err == nil {
			err = r.ReadDeferred()
		}
		if err == nil && present == nil {
			return errors.New("null BYREF pointer")
		}
	} else {
		err = body.UnmarshalNDR(ctx, r)
	}
	if err != nil {
		return err
	}
	return r.ReadDeferred()
}

func readBSTRPointer(r ndr.Reader, value **oaut.String) error {
	return r.ReadPointer(
		value,
		nil,
		ndr.UnmarshalNDRFunc(func(_ context.Context, r ndr.Reader) error {
			var count uint64
			var bytes, size uint32
			if err := r.ReadSize(&count); err != nil {
				return err
			}
			if err := r.ReadData(&bytes); err != nil {
				return err
			}
			if err := r.ReadData(&size); err != nil {
				return err
			}
			if count != uint64(size) || count > uint64(r.Len()/2) ||
				(bytes != size*2 && (bytes != math.MaxUint32 || size != 0)) ||
				uint64(size)*2 > math.MaxUint32 {
				return errors.New("invalid BSTR length")
			}
			units := make([]uint16, int(count))
			for i := range units {
				if err := r.ReadData(&units[i]); err != nil {
					return err
				}
			}
			*value = &oaut.String{
				Data:       string(utf16.Decode(units)),
				Size:       size,
				BytesCount: bytes,
				IsEmpty:    size == 0 && bytes == 0,
			}
			return nil
		}),
	)
}
