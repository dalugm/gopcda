package opcda

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/oiweiwei/go-msrpc/dcerpc"
	"github.com/oiweiwei/go-msrpc/msrpc/dcom"
	binding "github.com/oiweiwei/go-opcda/opc/opcda"
	itemmgt "github.com/oiweiwei/go-opcda/opc/opcda/iopcitemmgt/v0"
	serverbinding "github.com/oiweiwei/go-opcda/opc/opcda/iopcserver/v0"
	syncio "github.com/oiweiwei/go-opcda/opc/opcda/iopcsyncio/v0"
)

// ReadSource selects the source of a synchronous group read.
// Its zero value is invalid; choose SourceCache or SourceDevice explicitly.
type ReadSource uint32

const (
	// SourceCache reads the OPC server's cache.
	SourceCache ReadSource = 1
	// SourceDevice requests a read from the device.
	SourceDevice ReadSource = 2
)

func (s ReadSource) validate() error {
	if s != SourceCache && s != SourceDevice {
		return fmt.Errorf("opcda: invalid read source %d", s)
	}
	return nil
}

// ReadResult holds the result of a single item read.
type ReadResult struct {
	ItemID          string  // The full OPC DA item identifier supplied by the caller.
	Variant         Variant // The returned VARTYPE may differ from Item.CanonicalType.
	Quality         Quality
	SourceTimestamp time.Time // Server-supplied UTC time, including the original FILETIME precision.
	Error           error     `json:"-"` // Check before using the value, quality or timestamp.
}

// ReadItem reads one full ItemID from the device using OPC DA 2 synchronous IO.
// It creates a temporary group and removes it before returning. Bad/uncertain
// quality is returned unchanged. Check result.Quality.IsGood() before using the value.
// Standard scalar, Array and BYREF Variant values are supported; unsupported
// VARIANT types return an error. No point values are written.
// If the read succeeds but cleanup fails, the result is returned with the error.
// A non-nil result retains the observed value, quality and timestamp.
func (s *Server) ReadItem(ctx context.Context, itemID string) (*ReadResult, error) {
	if err := validateItemID(itemID); err != nil {
		return nil, s.operationError(ctx, err)
	}
	value, err := serverCall(ctx, s, func(ctx context.Context, c connection) (*ReadResult, error) {
		return c.readItem(ctx, itemID)
	})
	if err != nil {
		return value, fmt.Errorf("opcda: read %q: %w", itemID, err)
	}
	return value, nil
}

func (c *dcomConn) readItem(ctx context.Context, id string) (*ReadResult, error) {
	return c.readItemWithBind(ctx, id, c.bindObjectInterface)
}

func (c *dcomConn) readItemWithBind(
	ctx context.Context,
	id string,
	bind interfaceBinder,
) (*ReadResult, error) {
	var value *ReadResult
	err := c.withSingleItem(
		ctx,
		id,
		bind,
		func(conn dcerpc.Conn, ipid *dcom.IPID, item *binding.ItemResult) error {
			response := &batchReadResponse{count: 1}
			if err := conn.Invoke(
				ctx,
				newOPCOp(readRequest([]uint32{item.Server}, false), response),
				dcom.WithIPID(ipid),
			); err != nil {
				return fmt.Errorf("IOPCSyncIO.Read: %w", err)
			}
			result, err := response.singleResult(id)
			if err != nil {
				return err
			}
			value = &result
			return nil
		},
	)
	return value, err
}

func (c *dcomConn) withSingleItem(
	ctx context.Context,
	id string,
	bind interfaceBinder,
	action func(dcerpc.Conn, *dcom.IPID, *binding.ItemResult) error,
) (retErr error) {
	if err := c.beginObjectOperation(); err != nil {
		return err
	}
	defer c.groupOps.Done()
	if err := ctx.Err(); err != nil {
		return err
	}
	remote, cancelRemote, err := c.bindRemoteUnknown(ctx, bind)
	if err != nil {
		return err
	}
	defer cancelRemote()
	defer func() { retErr = errors.Join(retErr, closeRPC(remote.Conn())) }()
	group := &serverbinding.AddGroupResponse{}
	if err := c.invokeServer(ctx, temporaryGroupRequest(), group); err != nil {
		return fmt.Errorf("AddGroup: %w", err)
	}
	if group.Return < 0 {
		return hresultError("AddGroup", "", group.Return)
	}
	var refs []*dcom.RemoteInterfaceReference
	defer func() {
		cleanup, cancel := cleanupContext()
		defer cancel()
		releaseErr := releaseReferences(cleanup, remote, refs)
		if releaseErr != nil {
			releaseErr = fmt.Errorf("release item interfaces: %w", releaseErr)
		}
		removeErr := c.removeRemoteGroup(cleanup, int(group.ServerGroup))
		if removeErr != nil {
			removeErr = fmt.Errorf("remove temporary item group: %w", removeErr)
		}
		if err := errors.Join(releaseErr, removeErr); err != nil {
			retErr = errors.Join(retErr, err)
		}
	}()
	itemRef, err := decodeStandardReference(
		group.Unknown.InterfacePointer(),
		itemmgt.ItemManagementSyntaxUUID,
	)
	if err != nil {
		return fmt.Errorf("AddGroup interface: %w", err)
	}
	if itemRef.OXID != c.serverOXID {
		return errors.New("group uses a different object exporter")
	}
	refs = append(refs, remoteReference(itemRef))
	itemConn, err := bind(ctx, itemmgt.ItemManagementSyntaxUUID)
	if err != nil {
		return fmt.Errorf("bind IOPCItemMgt: %w", err)
	}
	defer func() { retErr = errors.Join(retErr, closeRPC(itemConn)) }()
	added := &batchAddResponse{count: 1}
	if err := itemConn.Invoke(
		ctx,
		&opcOp{
			rpcMethod: &itemmgt.AddItemsRequest{},
			req:       addOneRequest(id),
			resp:      added,
		},
		dcom.WithIPID(itemRef.IPID),
	); err != nil {
		return fmt.Errorf("AddItems: %w", err)
	}
	item, err := added.singleResult(id)
	if err != nil {
		return err
	}
	syncRefs, err := c.queryInterfaces(
		ctx,
		remote,
		itemRef.IPID,
		interfaceQuery{iid: iopcSyncIOIID},
	)
	refs = append(refs, syncRefs...)
	if err != nil {
		return fmt.Errorf("QueryInterface IOPCSyncIO: %w", err)
	}
	syncConn, err := bind(ctx, syncio.SyncIOSyntaxUUID)
	if err != nil {
		return fmt.Errorf("bind IOPCSyncIO: %w", err)
	}
	defer func() { retErr = errors.Join(retErr, closeRPC(syncConn)) }()
	return action(syncConn, syncRefs[0].IPID, item)
}
