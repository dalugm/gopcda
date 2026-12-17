package opcda

import "github.com/oiweiwei/go-msrpc/msrpc/dcom/oaut"

func writeOneRequest(handle uint32, value *oaut.Variant) *batchWriteRequest {
	return &batchWriteRequest{handles: []uint32{handle}, values: []*oaut.Variant{value}}
}

func (r *batchWriteResponse) singleResult(id string) (*WriteResult, error) {
	if err := r.check(1); err != nil {
		return nil, err
	}
	result := r.result(0, id)
	if result.Error != nil {
		return nil, result.Error
	}
	return &result, nil
}
