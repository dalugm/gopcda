package opcda

import (
	"errors"

	"github.com/oiweiwei/go-msrpc/midl/uuid"
	"github.com/oiweiwei/go-msrpc/msrpc/dcom"
	"github.com/oiweiwei/go-msrpc/ndr"
)

// MS-DCOM 2.2.18 specifies the OBJREF signature as 0x574f454d in little-endian order.
const objrefSignature = "MEOW"

func decodeStandardReference(
	p *dcom.InterfacePointer,
	iid *uuid.UUID,
) (*dcom.StdObjectReference, error) {
	if p == nil {
		return nil, errors.New("null interface pointer")
	}
	obj := &dcom.ObjectReference{}
	if err := ndr.Unmarshal(p.Data, obj, ndr.Opaque); err != nil {
		return nil, err
	}
	if string(obj.Signature) != objrefSignature || obj.Flags != dcom.ObjectReferenceTypeStandard ||
		obj.IID == nil ||
		!obj.IID.GUID().UUID().Equals(iid) ||
		obj.ObjectReference == nil {
		return nil, errors.New("unexpected OBJREF signature, type or IID")
	}
	ref, ok := obj.ObjectReference.GetValue().(*dcom.ObjectReferenceStandard)
	if !ok || ref == nil || ref.Std == nil || ref.Std.IPID.GUID().IsZero() {
		return nil, errors.New("missing standard IPID")
	}
	return ref.Std, nil
}
