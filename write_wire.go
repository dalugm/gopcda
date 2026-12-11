package opcda

import (
	"errors"

	"github.com/oiweiwei/go-msrpc/msrpc/dcom/oaut"
)

func writeOneRequest(handle uint32, value *oaut.Variant) *batchWriteRequest {
	return &batchWriteRequest{handles: []uint32{handle}, values: []*oaut.Variant{value}}
}

func (r *batchWriteResponse) singleResult(id string) (WriteStatus, error) {
	if r.hresult < 0 {
		return 0, hresultError("Write", "", r.hresult)
	}
	if len(r.errors) != 1 {
		return 0, unknownWrite(errors.New("Write: missing item HRESULT"))
	}
	if r.errors[0] < 0 {
		return 0, hresultError("Write", id, r.errors[0])
	}
	return WriteStatus(r.errors[0]), nil
}
