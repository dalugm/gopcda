package opcda

import (
	"errors"

	binding "github.com/oiweiwei/go-opcda/opc/opcda"
)

func addOneRequest(id string) *batchAddRequest {
	return &batchAddRequest{ids: []string{id}, clients: []uint32{1}}
}

func (r *batchAddResponse) singleResult(id string) (*binding.ItemResult, error) {
	if r.hresult < 0 {
		return nil, hresultError("AddItems", "", r.hresult)
	}
	if len(r.errors) != 1 {
		return nil, errors.New("AddItems: missing item HRESULT")
	}
	if r.errors[0] < 0 {
		return nil, hresultError("AddItems", id, r.errors[0])
	}
	if len(r.items) != 1 || r.items[0] == nil {
		return nil, errors.New("AddItems: missing result")
	}
	return r.items[0], nil
}

func (r *batchReadResponse) singleResult(id string) (ReadResult, error) {
	if r.hresult < 0 {
		return ReadResult{}, hresultError("Read", "", r.hresult)
	}
	if len(r.errors) != 1 {
		return ReadResult{}, errors.New("Read: missing item HRESULT")
	}
	var state *binding.ItemState
	if len(r.states) == 1 {
		state = r.states[0]
	}
	return readItemResult(id, state, r.errors[0])
}

func readItemResult(id string, state *binding.ItemState, code int32) (ReadResult, error) {
	if code < 0 {
		return ReadResult{}, hresultError("Read", id, code)
	}
	if state == nil || state.Timestamp == nil || state.DataValue == nil {
		return ReadResult{}, errors.New("Read: missing item state or VARIANT")
	}
	value, err := scalarValue(state.DataValue)
	if err != nil {
		return ReadResult{}, err
	}
	return ReadResult{
		ItemID:            id,
		Value:             value,
		Quality:           int16(state.Quality),
		SourceTimestampMs: filetimeUTC(*state.Timestamp).UnixMilli(),
	}, nil
}
