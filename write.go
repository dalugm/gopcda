package opcda

import (
	"context"
	"errors"
	"fmt"

	"github.com/oiweiwei/go-msrpc/dcerpc"
	"github.com/oiweiwei/go-msrpc/midl/uuid"
	"github.com/oiweiwei/go-msrpc/msrpc/dcom"
	"github.com/oiweiwei/go-msrpc/msrpc/dcom/oaut"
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

// ItemWriteResult holds the outcome of one group write. Status is valid when Error is nil.
type ItemWriteResult struct {
	Status WriteStatus
	Error  error `json:"-"`
}

// WriteItem synchronously writes a value to one full ItemID using a
// temporary DA2 group. See the supported type mapping in README.
// A nil error means the server acknowledged the write and cleanup succeeded;
// it does not verify the physical process value. Writes are never retried.
// Errors before the write is attempted wrap ErrWriteNotAttempted. A transport
// failure during the write wraps ErrWriteOutcomeUnknown. Cleanup failures after
// acknowledgement wrap ErrWriteAcknowledged. Server rejections retain their HRESULT.
// Use WriteItemWithStatus to distinguish clamped writes.
func (s *Server) WriteItem(ctx context.Context, id string, value any) error {
	_, err := s.WriteItemWithStatus(ctx, id, value)
	return err
}

// WriteItemWithStatus performs the same single write as WriteItem and returns
// its per-item status when err is nil or matches ErrWriteAcknowledged.
func (s *Server) WriteItemWithStatus(
	ctx context.Context,
	id string,
	value any,
) (WriteStatus, error) {
	if err := validateItemID(id); err != nil {
		return 0, errors.Join(ErrWriteNotAttempted, err)
	}
	v, err := writeVariant(value)
	if err != nil {
		return 0, errors.Join(ErrWriteNotAttempted, err)
	}
	ctx, done := s.operationContext(ctx)
	defer done()
	if err := s.operationError(ctx); err != nil {
		return 0, errors.Join(ErrWriteNotAttempted, err)
	}
	dispatched := false
	status, err := serverCall(ctx, s, func(c connection) (WriteStatus, error) {
		dispatched = true
		return c.writeItem(ctx, id, v)
	})
	if !dispatched {
		return 0, errors.Join(ErrWriteNotAttempted, err)
	}
	if err != nil {
		return status, fmt.Errorf("opcda: write %q: %w", id, err)
	}
	return status, nil
}

func (c *dcomConn) writeItem(ctx context.Context, id string, v *oaut.Variant) (WriteStatus, error) {
	return c.writeItemWithBind(ctx, id, v, c.bindObjectInterface)
}

func (c *dcomConn) writeItemWithBind(
	ctx context.Context,
	id string,
	v *oaut.Variant,
	bind func(context.Context, *uuid.UUID) (dcerpc.Conn, error),
) (WriteStatus, error) {
	setupComplete := false
	acknowledged := false
	var status WriteStatus
	err := c.withSingleItem(
		ctx,
		id,
		bind,
		func(conn dcerpc.Conn, ipid *dcom.IPID, item *addOneResponse) error {
			setupComplete = true
			var err error
			status, err = writeSingleValue(ctx, conn, ipid, id, item, v)
			acknowledged = err == nil
			return err
		},
	)
	if err != nil && !setupComplete {
		return 0, errors.Join(ErrWriteNotAttempted, err)
	}
	if err != nil && acknowledged {
		return status, fmt.Errorf("%w: %w", ErrWriteAcknowledged, err)
	}
	return status, err
}

func writeSingleValue(
	ctx context.Context,
	conn dcerpc.Conn,
	ipid *dcom.IPID,
	id string,
	item *addOneResponse,
	v *oaut.Variant,
) (WriteStatus, error) {
	if err := ctx.Err(); err != nil {
		return 0, errors.Join(ErrWriteNotAttempted, err)
	}
	// AddItems access rights are hints; the Write response decides permission.
	response := &writeOneResponse{}
	if err := conn.Invoke(
		ctx,
		&opcOp{
			rpcMethod: &syncio.WriteRequest{},
			req:       &writeOneRequest{handle: item.handle, value: v},
			resp:      response,
		},
		dcom.WithIPID(ipid),
	); err != nil {
		return 0, unknownWrite(err)
	}
	if err := response.check(id); err != nil {
		return 0, err
	}
	return WriteStatus(response.itemError), nil
}
