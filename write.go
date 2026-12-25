package opcda

import (
	"context"
	"errors"
	"fmt"

	"github.com/oiweiwei/go-msrpc/dcerpc"
	"github.com/oiweiwei/go-msrpc/msrpc/dcom"
	"github.com/oiweiwei/go-msrpc/msrpc/dcom/oaut"
	binding "github.com/oiweiwei/go-opcda/opc/opcda"
	syncio "github.com/oiweiwei/go-opcda/opc/opcda/iopcsyncio/v0"
)

// WriteStatus is the successful per-item HRESULT returned by IOPCSyncIO::Write.
type WriteStatus uint32

const (
	// WriteOK represents S_OK, an ordinary write acknowledgement.
	WriteOK WriteStatus = 0
	// WriteClamped represents OPC_S_CLAMP. The server accepted the write and limited the output.
	WriteClamped WriteStatus = 0x0004000e
)

// WriteRequest pairs a registered ItemID with the value to send in Group.WriteItems.
type WriteRequest struct {
	ItemID  string
	Variant Variant
}

// WriteResult holds the outcome of writing one item. A nil Error means the
// server acknowledged the write. Status is valid only for acknowledged writes.
type WriteResult struct {
	ItemID string
	Status WriteStatus
	Error  error `json:"-"` // Per-item failure from Group.WriteItems.
}

// WriteItem synchronously writes a value to one full ItemID using a
// temporary DA2 group. The payload must match the explicit VARTYPE.
// Pass a read result's Variant to preserve its type on write.
// A non-nil result means the server acknowledged the write. Check Status for
// WriteClamped. Acknowledgement does not verify the physical process value.
// Writes are never retried.
//
// Errors before the write is attempted wrap ErrWriteNotAttempted. A transport
// failure during the write wraps ErrWriteOutcomeUnknown. Server rejections
// retain their HRESULT. These failures return a nil result. If cleanup fails
// after acknowledgement, the result is preserved and the error wraps
// ErrWriteAcknowledged.
func (s *Server) WriteItem(
	ctx context.Context,
	itemID string,
	value Variant,
) (*WriteResult, error) {
	if err := validateItemID(itemID); err != nil {
		return nil, errors.Join(ErrWriteNotAttempted, s.operationError(ctx, err))
	}
	v, err := writeVariant(value)
	if err != nil {
		return nil, errors.Join(ErrWriteNotAttempted, s.operationError(ctx, err))
	}
	dispatched := false
	result, err := serverCall(
		ctx,
		s,
		func(ctx context.Context, c connection) (*WriteResult, error) {
			dispatched = true
			return c.writeItem(ctx, itemID, v)
		},
	)
	if !dispatched {
		return nil, errors.Join(ErrWriteNotAttempted, err)
	}
	if err != nil {
		return result, fmt.Errorf("opcda: write %q: %w", itemID, err)
	}
	return result, nil
}

func (c *dcomConn) writeItem(
	ctx context.Context,
	id string,
	v *oaut.Variant,
) (*WriteResult, error) {
	return c.writeItemWithBind(ctx, id, v, c.bindObjectInterface)
}

func (c *dcomConn) writeItemWithBind(
	ctx context.Context,
	id string,
	v *oaut.Variant,
	bind interfaceBinder,
) (*WriteResult, error) {
	setupComplete := false
	var result *WriteResult
	err := c.withSingleItem(
		ctx,
		id,
		bind,
		func(conn dcerpc.Conn, ipid *dcom.IPID, item *binding.ItemResult) error {
			setupComplete = true
			var err error
			result, err = writeSingleValue(ctx, conn, ipid, id, item, v)
			return err
		},
	)
	if err != nil && !setupComplete {
		return nil, errors.Join(ErrWriteNotAttempted, err)
	}
	if err != nil && result != nil {
		return result, fmt.Errorf("%w: %w", ErrWriteAcknowledged, err)
	}
	return result, err
}

func writeSingleValue(
	ctx context.Context,
	conn dcerpc.Conn,
	ipid *dcom.IPID,
	id string,
	item *binding.ItemResult,
	v *oaut.Variant,
) (*WriteResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, errors.Join(ErrWriteNotAttempted, err)
	}
	// AddItems access rights are hints; the Write response decides permission.
	response := &batchWriteResponse{count: 1}
	if err := conn.Invoke(
		ctx,
		&opcOp{
			rpcMethod: &syncio.WriteRequest{},
			req:       writeOneRequest(item.Server, v),
			resp:      response,
		},
		dcom.WithIPID(ipid),
	); err != nil {
		return nil, unknownWrite(err)
	}
	return response.singleResult(id)
}
