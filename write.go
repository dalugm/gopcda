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

// WriteItem synchronously writes a value to one full ItemID using a
// temporary DA2 group. See the supported type mapping in README.
// A nil error means the server acknowledged the write and cleanup succeeded;
// it does not verify the physical process value. Writes are never retried.
// Errors before the write is attempted wrap ErrWriteNotAttempted. A transport
// failure during the write wraps ErrWriteOutcomeUnknown. Cleanup failures after
// acknowledgement wrap ErrWriteAcknowledged. Server rejections retain their HRESULT.
func (s *Server) WriteItem(ctx context.Context, id string, value any) error {
	if err := validateItemID(id); err != nil {
		return errors.Join(ErrWriteNotAttempted, err)
	}
	v, err := writeVariant(value)
	if err != nil {
		return errors.Join(ErrWriteNotAttempted, err)
	}
	ctx, done := s.operationContext(ctx)
	defer done()
	if err := s.operationError(ctx); err != nil {
		return errors.Join(ErrWriteNotAttempted, err)
	}
	dispatched, err := serverCall(ctx, s, func(c connection) (bool, error) {
		return true, c.writeItem(ctx, id, v)
	})
	if !dispatched {
		return errors.Join(ErrWriteNotAttempted, err)
	}
	if err != nil {
		return fmt.Errorf("opcda: write %q: %w", id, err)
	}
	return nil
}

func (c *dcomConn) writeItem(ctx context.Context, id string, v *oaut.Variant) error {
	return c.writeItemWithBind(ctx, id, v, c.bindObjectInterface)
}

func (c *dcomConn) writeItemWithBind(
	ctx context.Context,
	id string,
	v *oaut.Variant,
	bind func(context.Context, *uuid.UUID) (dcerpc.Conn, error),
) error {
	setupComplete := false
	acknowledged := false
	err := c.withSingleItem(
		ctx,
		id,
		bind,
		func(conn dcerpc.Conn, ipid *dcom.IPID, item *addOneResponse) error {
			setupComplete = true
			if err := writeSingleValue(ctx, conn, ipid, id, item, v); err != nil {
				return err
			}
			acknowledged = true
			return nil
		},
	)
	if err != nil && !setupComplete {
		return errors.Join(ErrWriteNotAttempted, err)
	}
	if err != nil && acknowledged {
		return fmt.Errorf("%w: %w", ErrWriteAcknowledged, err)
	}
	return err
}

func writeSingleValue(
	ctx context.Context,
	conn dcerpc.Conn,
	ipid *dcom.IPID,
	id string,
	item *addOneResponse,
	v *oaut.Variant,
) error {
	if err := ctx.Err(); err != nil {
		return errors.Join(ErrWriteNotAttempted, err)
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
		return unknownWrite(err)
	}
	return response.check(id)
}
