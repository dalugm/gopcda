package opcda

import (
	"context"
	"errors"
	"fmt"

	"github.com/oiweiwei/go-msrpc/msrpc/dcom/oaut"
	"github.com/oiweiwei/go-msrpc/ndr"
	binding "github.com/oiweiwei/go-opcda/opc/opcda"
	statemgt "github.com/oiweiwei/go-opcda/opc/opcda/iopcgroupstatemgt/v0"
	itemmgt "github.com/oiweiwei/go-opcda/opc/opcda/iopcitemmgt/v0"
	syncio "github.com/oiweiwei/go-opcda/opc/opcda/iopcsyncio/v0"
)

type batchAddRequest struct {
	ids     []string
	clients []uint32
}

func (r *batchAddRequest) MarshalNDR(ctx context.Context, w ndr.Writer) error {
	if len(r.ids) != len(r.clients) {
		return errors.New("AddItems: mismatched item and client counts")
	}
	items := make([]*binding.ItemDefinition, len(r.ids))
	for i, id := range r.ids {
		// A terminator requests a non-null empty access path from the generator.
		items[i] = &binding.ItemDefinition{
			AccessPath: ndr.ZeroString,
			ItemID:     id,
			Active:     true,
			Client:     r.clients[i],
		}
	}
	return (&itemmgt.AddItemsRequest{This: orpcThis(), ItemArray: items}).MarshalNDR(ctx, w)
}

type batchAddResponse struct {
	count   int
	items   []*binding.ItemResult
	errors  []int32
	hresult int32
}

func (r *batchAddResponse) UnmarshalNDR(ctx context.Context, w ndr.Reader) error {
	*r = batchAddResponse{count: r.count}
	response := &itemmgt.AddItemsResponse{}
	if err := response.UnmarshalNDR(ctx, bindingsReader{Reader: w, count: r.count}); err != nil {
		return err
	}
	for _, item := range response.AddResults {
		if item == nil {
			return errors.New("AddItems: null result")
		}
		if item.Blob != nil && uint64(len(item.Blob)) != uint64(item.BlobSize) {
			return errors.New("invalid item blob length")
		}
	}
	r.items, r.errors, r.hresult = response.AddResults, response.Errors, response.Return
	return nil
}

func readRequest(handles []uint32, cache bool) *syncio.ReadRequest {
	source := binding.DataSourceDevice
	if cache {
		source = binding.DataSourceCache
	}
	return &syncio.ReadRequest{This: orpcThis(), Source: source, Server: handles}
}

type batchReadResponse struct {
	count   int
	states  []*binding.ItemState
	errors  []int32
	hresult int32
}

func (r *batchReadResponse) UnmarshalNDR(ctx context.Context, w ndr.Reader) error {
	*r = batchReadResponse{count: r.count}
	response := &syncio.ReadResponse{}
	if err := response.UnmarshalNDR(ctx, bindingsReader{Reader: w, count: r.count}); err != nil {
		return err
	}
	for _, state := range response.ItemValues {
		if state == nil || state.Timestamp == nil {
			return errors.New("read: missing item state or timestamp")
		}
	}
	r.states, r.errors, r.hresult = response.ItemValues, response.Errors, response.Return
	return nil
}

// S_FALSE can omit the value array when every item failed. A complete
// HRESULT array still identifies each rejection. The caller must reject
// any successful entry that lacks its corresponding handle or value.
func checkBatchResults(op string, count, values int, codes []int32, hr int32) error {
	if hr < 0 {
		return hresultError(op, "", hr)
	}
	if len(codes) == count && (values == count || hr == sFalse && values == 0) {
		return nil
	}
	return fmt.Errorf("%s: missing result arrays", op)
}

func (r *batchReadResponse) check() error {
	return checkBatchResults("Read", r.count, len(r.states), r.errors, r.hresult)
}

func (r *batchReadResponse) result(i int, id string) ReadResult {
	var state *binding.ItemState
	if len(r.states) > 0 {
		state = r.states[i]
	}
	value, err := readItemResult(id, state, r.errors[i])
	if err != nil {
		return ReadResult{ItemID: id, Error: err}
	}
	return value
}

type batchWriteRequest struct {
	handles []uint32
	values  []*oaut.Variant
}

func (r *batchWriteRequest) MarshalNDR(ctx context.Context, w ndr.Writer) error {
	if len(r.handles) != len(r.values) {
		return errors.New("write: mismatched handle and value counts")
	}
	return (&syncio.WriteRequest{This: orpcThis(), Server: r.handles, ItemValues: r.values}).MarshalNDR(
		ctx,
		bindingsWriter{w},
	)
}

type batchWriteResponse struct {
	count   int
	errors  []int32
	hresult int32
}

func (r *batchWriteResponse) UnmarshalNDR(ctx context.Context, w ndr.Reader) error {
	*r = batchWriteResponse{count: r.count}
	response := &syncio.WriteResponse{}
	if err := response.UnmarshalNDR(ctx, bindingsReader{Reader: w, count: r.count}); err != nil {
		return err
	}
	r.errors, r.hresult = response.Errors, response.Return
	return nil
}

func (r *batchWriteResponse) check() error {
	if r.hresult < 0 {
		return hresultError("Write", "", r.hresult)
	}
	if r.count == 0 || len(r.errors) != r.count {
		return unknownWrite(errors.New("write: missing item results"))
	}
	return nil
}

func (r *batchWriteResponse) result(i int, id string) WriteResult {
	code := r.errors[i]
	if code < 0 {
		return WriteResult{ItemID: id, Error: hresultError("Write", id, code)}
	}
	return WriteResult{ItemID: id, Status: WriteStatus(code)}
}

// SetActive changes only the active flag. Explicit false must have a non-null pointer.
func setStateRequest(active bool) *statemgt.SetStateRequest {
	return &statemgt.SetStateRequest{
		This:     orpcThis(),
		Active:   active,
		NullMask: statemgt.SetStateNullMaskRequestAll.Unset(statemgt.SetStateNullMaskActive),
	}
}
