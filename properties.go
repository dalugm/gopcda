package opcda

import (
	"context"
	"fmt"

	"github.com/oiweiwei/go-msrpc/dcerpc"
	"github.com/oiweiwei/go-msrpc/midl/uuid"
	"github.com/oiweiwei/go-msrpc/msrpc/dcom"
	props "github.com/oiweiwei/go-opcda/opc/opcda/iopcitemproperties/v0"
)

// PropertyItemDescription is the optional OPC DA item description property.
const PropertyItemDescription uint32 = 101

// ItemProperty holds one advertised property and its independently read value.
// Name describes the property (for example "Item Description"), not the item.
// DataType is the server-advertised VARIANT type. Error preserves property-level
// HRESULTs or unsupported value types; Value must not be used when Error is set.
type ItemProperty struct {
	ID       uint32
	Name     string
	DataType uint16
	Value    any
	Error    error `json:"-"`
}

// ItemProperties queries the properties advertised for a full ItemID, then reads
// their values. It creates no group and does not change periodic acquisition.
// Missing properties are absent from the slice; an empty description is a
// successful string value. Unsupported value types have per-property errors.
// Interface, transport and malformed-response failures are returned separately.
// If the query succeeds but cleanup fails, the results are returned with the error.
// A non-nil slice, even if empty, means the query completed; inspect each Error
// before using that property's Value.
func (s *Server) ItemProperties(ctx context.Context, id string) ([]ItemProperty, error) {
	if err := validateItemID(id); err != nil {
		return nil, err
	}
	ctx, done := s.operationContext(ctx)
	defer done()
	if err := s.operationError(ctx); err != nil {
		return nil, err
	}
	result, err := serverCall(ctx, s, func(c connection) ([]ItemProperty, error) {
		return c.itemProperties(ctx, id)
	})
	if err != nil {
		return result, fmt.Errorf("opcda: properties %q: %w", id, err)
	}
	return result, nil
}

func (c *dcomConn) itemProperties(ctx context.Context, id string) ([]ItemProperty, error) {
	return c.itemPropertiesWithBind(ctx, id, c.bindObjectInterface)
}

func (c *dcomConn) itemPropertiesWithBind(
	ctx context.Context,
	id string,
	bind func(context.Context, *uuid.UUID) (dcerpc.Conn, error),
) ([]ItemProperty, error) {
	return withServerInterface(ctx, c, bind, serverInterface{
		name:           "IOPCItemProperties",
		iid:            props.ItemPropertiesIID,
		syntax:         props.ItemPropertiesSyntaxUUID,
		releaseTimeout: defaultCleanupTimeout,
	}, func(conn dcerpc.Conn, ipid *dcom.IPID, _ *[]*dcom.RemoteInterfaceReference) ([]ItemProperty, error) {
		return readProperties(ctx, conn, ipid, id)
	})
}

func readProperties(
	ctx context.Context,
	conn dcerpc.Conn,
	ipid *dcom.IPID,
	id string,
) ([]ItemProperty, error) {
	query := &props.QueryAvailablePropertiesRequest{This: orpcThis(), ItemID: id}
	available := &availablePropertiesResponse{}
	if err := conn.Invoke(
		ctx,
		&opcOp{
			rpcMethod: query,
			req:       query,
			resp:      available,
		},
		dcom.WithIPID(ipid),
	); err != nil {
		return nil, fmt.Errorf("QueryAvailableProperties: %w", err)
	}
	if available.Return < 0 {
		return nil, hresultError("QueryAvailableProperties", "", available.Return)
	}
	result := make([]ItemProperty, len(available.PropertyIDs))
	if len(result) == 0 {
		return result, nil
	}
	get := &props.GetItemPropertiesRequest{
		This:        orpcThis(),
		ItemID:      id,
		PropertyIDs: available.PropertyIDs,
	}
	values := &propertyValuesResponse{count: len(result)}
	if err := conn.Invoke(
		ctx,
		&opcOp{
			rpcMethod: get,
			req:       get,
			resp:      values,
		},
		dcom.WithIPID(ipid),
	); err != nil {
		return nil, fmt.Errorf("GetItemProperties: %w", err)
	}
	if values.Return < 0 {
		return nil, hresultError("GetItemProperties", "", values.Return)
	}
	for i, propertyID := range available.PropertyIDs {
		p := ItemProperty{
			ID:       propertyID,
			Name:     available.Descriptions[i],
			DataType: available.DataTypes[i],
		}
		if values.Errors[i] < 0 {
			p.Error = hresultError(
				fmt.Sprintf("GetItemProperties property %d", propertyID),
				id,
				values.Errors[i],
			)
		} else if values.Data[i] == nil {
			p.Error = fmt.Errorf("property %d: missing VARIANT", propertyID)
		} else {
			p.Value, p.Error = scalarValue(values.Data[i])
		}
		result[i] = p
	}
	return result, nil
}
