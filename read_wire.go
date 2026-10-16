package opcda

import (
	"context"
	"errors"

	"github.com/oiweiwei/go-msrpc/msrpc/dcom/oaut"
	"github.com/oiweiwei/go-msrpc/ndr"
	serverbinding "github.com/oiweiwei/go-opcda/opc/opcda/iopcserver/v0"
)

type addOneRequest struct{ id string }

func (r *addOneRequest) MarshalNDR(ctx context.Context, w ndr.Writer) error {
	return (&batchAddRequest{ids: []string{r.id}, clients: []uint32{1}}).MarshalNDR(ctx, w)
}

type addOneResponse struct {
	handle              uint32
	canonical           uint16
	rights              uint32
	itemError, hresult  int32
	hasResult, hasError bool
}

func (r *addOneResponse) UnmarshalNDR(ctx context.Context, w ndr.Reader) error {
	*r = addOneResponse{}
	response := &batchAddResponse{count: 1}
	if err := response.UnmarshalNDR(ctx, w); err != nil {
		return err
	}
	if len(response.items) == 1 {
		*r = response.items[0]
		r.hasResult = true
	}
	if len(response.errors) == 1 {
		r.itemError = response.errors[0]
		r.hasError = true
	}
	r.hresult = response.hresult
	return nil
}

func (r *addOneResponse) check() error {
	if r.hresult < 0 {
		return hresultError("AddItems", "", r.hresult)
	}
	if !r.hasError {
		return errors.New("AddItems: missing item HRESULT")
	}
	if r.itemError < 0 {
		return hresultError("AddItems", "", r.itemError)
	}
	if !r.hasResult {
		return errors.New("AddItems: missing result")
	}
	return nil
}

type readOneRequest struct{ handle uint32 }

func (r *readOneRequest) MarshalNDR(ctx context.Context, w ndr.Writer) error {
	return (&batchReadRequest{handles: []uint32{r.handle}}).MarshalNDR(ctx, w)
}

type readOneResponse struct {
	client             uint32
	timeLow, timeHigh  uint32
	quality            uint16
	variant            *oaut.Variant
	itemError, hresult int32
	hasState, hasError bool
}

func (r *readOneResponse) UnmarshalNDR(ctx context.Context, w ndr.Reader) error {
	*r = readOneResponse{}
	response := &batchReadResponse{count: 1}
	if err := response.UnmarshalNDR(ctx, w); err != nil {
		return err
	}
	if len(response.states) == 1 {
		*r = response.states[0]
		r.hasState = true
	}
	if len(response.errors) == 1 {
		r.itemError = response.errors[0]
		r.hasError = true
	}
	r.hresult = response.hresult
	return nil
}

func (r *readOneResponse) result(id string) (*ReadResult, error) {
	if r.hresult < 0 {
		return nil, hresultError("Read", "", r.hresult)
	}
	if !r.hasError {
		return nil, errors.New("Read: missing item HRESULT")
	}
	if r.itemError < 0 {
		return nil, hresultError("Read", id, r.itemError)
	}
	if !r.hasState || r.variant == nil {
		return nil, errors.New("Read: missing item state or VARIANT")
	}
	value, err := scalarValue(r.variant)
	if err != nil {
		return nil, err
	}
	ticks := uint64(r.timeLow) | uint64(r.timeHigh)<<32
	return &ReadResult{
		ItemID:            id,
		Value:             value,
		Quality:           int16(r.quality),
		SourceTimestampMs: int64(ticks/10000) - 11644473600000,
	}, nil
}

type removeReadGroupRequest struct{ handle uint32 }

func (r *removeReadGroupRequest) MarshalNDR(ctx context.Context, w ndr.Writer) error {
	return (&serverbinding.RemoveGroupRequest{This: orpcThis(), ServerGroup: r.handle}).MarshalNDR(
		ctx,
		w,
	)
}

type hresultResponse struct{ hresult int32 }

func (r *hresultResponse) UnmarshalNDR(ctx context.Context, w ndr.Reader) error {
	response := &serverbinding.RemoveGroupResponse{}
	if err := response.UnmarshalNDR(ctx, w); err != nil {
		return err
	}
	r.hresult = response.Return
	return nil
}
