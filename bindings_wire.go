package opcda

import (
	"context"
	"errors"
	"fmt"

	"github.com/oiweiwei/go-msrpc/msrpc/dcom/oaut"
	"github.com/oiweiwei/go-msrpc/ndr"
	binding "github.com/oiweiwei/go-opcda/opc/opcda"
)

// bindingsWriter preserves gopcda's value contracts in deferred VARIANTs
// while generated OPC bindings own operation and array layouts.
// NDR strings use the upstream codec.
type bindingsWriter struct{ ndr.Writer }

func (w bindingsWriter) WritePointer(ptr ndr.Pointer, bodies ...ndr.Marshaler) error {
	if value, ok := ptr.(**oaut.Variant); ok {
		return w.Writer.WritePointer(
			ptr,
			ndr.MarshalNDRFunc(func(ctx context.Context, target ndr.Writer) error {
				return marshalWriteVariant(ctx, target, *value)
			}),
		)
	}
	wrapped := make([]ndr.Marshaler, len(bodies))
	for i, body := range bodies {
		wrapped[i] = ndr.MarshalNDRFunc(func(ctx context.Context, target ndr.Writer) error {
			return body.MarshalNDR(ctx, bindingsWriter{target})
		})
	}
	return w.Writer.WritePointer(ptr, wrapped...)
}

// The NDR32 reader resolves repeated pointer IDs by passing the first pointer
// to the new setter. Reject a mismatched alias before assigning its referent.
func pointerSetter[T any](r ndr.Reader, dst *T) func(any) {
	return func(previous any) { assignPointer(r, dst, previous) }
}

func assignPointer[T any](r ndr.Reader, dst *T, previous any) {
	src, ok := previous.(*T)
	if !ok || src == nil {
		_ = r.SetErr(fmt.Errorf("NDR pointer type mismatch: got %T, want %T", previous, dst))
		return
	}
	*dst = *src
}

type deferredVariant struct{ dst **oaut.Variant }

func (v deferredVariant) UnmarshalNDR(ctx context.Context, r ndr.Reader) error {
	*v.dst = &oaut.Variant{}
	return unmarshalReadVariant(ctx, r, *v.dst)
}

// bindingsReader preserves BSTR contents and bounds generated result arrays
// before allocation. Property enumeration has no request count. Wrap deferred
// callbacks, since the NDR runtime supplies its underlying reader to them.
type bindingsReader struct {
	ndr.Reader
	count      int
	properties bool
}

func (r bindingsReader) ReadPointer(
	ptr ndr.Pointer,
	setter func(any),
	bodies ...ndr.Unmarshaler,
) error {
	// go-opcda setters use unchecked assertions for these response fields.
	array := false
	switch p := ptr.(type) {
	case **oaut.Variant:
		return r.Reader.ReadPointer(p, pointerSetter(r.Reader, p), deferredVariant{p})
	case *string:
		setter = pointerSetter(r.Reader, p)
	case *[]byte:
		setter = pointerSetter(r.Reader, p)
	case *[]int32:
		setter, array = pointerSetter(r.Reader, p), true
	case *[]*binding.ItemState:
		setter, array = pointerSetter(r.Reader, p), !r.properties
	case *[]*binding.ItemResult:
		setter, array = pointerSetter(r.Reader, p), !r.properties
	case *[]uint32:
		setter, array = pointerSetter(r.Reader, p), r.properties
	case *[]uint16:
		setter, array = pointerSetter(r.Reader, p), r.properties
	case *[]string:
		setter, array = pointerSetter(r.Reader, p), r.properties
	case *[]*oaut.Variant:
		setter, array = pointerSetter(r.Reader, p), r.properties
	}
	wrapped := make([]ndr.Unmarshaler, len(bodies))
	for i, body := range bodies {
		wrapped[i] = ndr.UnmarshalNDRFunc(func(ctx context.Context, target ndr.Reader) error {
			reader := r
			reader.Reader = target
			if blob, ok := ptr.(*[]byte); ok && !r.properties {
				wire := &bindingBlobReader{Reader: target}
				if err := body.UnmarshalNDR(ctx, wire); err != nil {
					return err
				}
				// The generated decoder substitutes BlobSize for a zero wire
				// count. Reject that fallback rather than accepting malformed data.
				if uint64(len(*blob)) != wire.count {
					return errors.New("invalid item blob length")
				}
				return nil
			}
			if array {
				return body.UnmarshalNDR(
					ctx,
					&bindingArrayReader{bindingsReader: reader, first: true},
				)
			}
			return body.UnmarshalNDR(ctx, reader)
		})
	}
	return r.Reader.ReadPointer(ptr, setter, wrapped...)
}

type bindingArrayReader struct {
	bindingsReader
	first      bool
	variant    **oaut.Variant
	setVariant func(any)
}

func (r *bindingArrayReader) ReadPointer(
	ptr ndr.Pointer,
	setter func(any),
	bodies ...ndr.Unmarshaler,
) error {
	dst, ok := ptr.(**oaut.Variant)
	if !ok {
		return r.bindingsReader.ReadPointer(ptr, setter, bodies...)
	}
	// NDR resolves aliases during ReadPointer. Reuse one setter per array,
	// while each deferred body keeps its own destination.
	if r.setVariant == nil {
		r.setVariant = func(p any) { assignPointer(r.Reader, r.variant, p) }
	}
	r.variant = dst
	return r.Reader.ReadPointer(dst, r.setVariant, deferredVariant{dst})
}

func (r *bindingArrayReader) ReadSize(size *uint64) error {
	if err := r.Reader.ReadSize(size); err != nil {
		return err
	}
	if !r.first {
		return nil
	}
	r.first = false
	if r.properties {
		if *size > maxItemProperties || (r.count >= 0 && *size != uint64(r.count)) {
			return fmt.Errorf("invalid property array count %d", *size)
		}
	} else if r.count < 1 || *size != uint64(r.count) {
		// The actual request length bounds this allocation, even for a short final batch.
		return fmt.Errorf("batch count %d, expected %d", *size, r.count)
	}
	return nil
}

// Blob referents have a single conformant count and no nested arrays.
type bindingBlobReader struct {
	ndr.Reader
	count uint64
}

func (r *bindingBlobReader) ReadSize(size *uint64) error {
	if err := r.Reader.ReadSize(size); err != nil {
		return err
	}
	r.count = *size
	return nil
}
