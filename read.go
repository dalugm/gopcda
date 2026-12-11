package opcda

import (
	"context"
	"errors"
	"fmt"

	"github.com/oiweiwei/go-msrpc/dcerpc"
	"github.com/oiweiwei/go-msrpc/midl/uuid"
	"github.com/oiweiwei/go-msrpc/msrpc/dcom"
	itemmgt "github.com/oiweiwei/go-opcda/opc/opcda/iopcitemmgt/v0"
	serverbinding "github.com/oiweiwei/go-opcda/opc/opcda/iopcserver/v0"
	syncio "github.com/oiweiwei/go-opcda/opc/opcda/iopcsyncio/v0"
)

// ReadItem reads one full ItemID from the device using OPC DA 2 synchronous IO.
// It creates a temporary group and removes it before returning. Bad/uncertain
// quality is returned unchanged: callers must check QualityIsGood(result.Quality).
// Standard scalar, Array and BYREF Variant values are supported; unsupported
// VARIANT types return an error. No point values are written.
// If the read succeeds but cleanup fails, the result is returned with the error.
// A non-nil result retains the observed value, quality and timestamp.
func (s *Server) ReadItem(ctx context.Context, itemID string) (*ReadResult, error) {
	if err := validateItemID(itemID); err != nil {
		return nil, err
	}
	ctx, done := s.operationContext(ctx)
	defer done()
	if err := s.operationError(ctx); err != nil {
		return nil, err
	}
	value, err := serverCall(ctx, s, func(c connection) (*ReadResult, error) {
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
	bind func(context.Context, *uuid.UUID) (dcerpc.Conn, error),
) (*ReadResult, error) {
	var value *ReadResult
	err := c.withSingleItem(
		ctx,
		id,
		bind,
		func(conn dcerpc.Conn, ipid *dcom.IPID, item *addOneResponse) error {
			response := &readOneResponse{}
			if err := conn.Invoke(
				ctx,
				&opcOp{
					rpcMethod: &syncio.ReadRequest{},
					req:       &readOneRequest{handle: item.handle},
					resp:      response,
				},
				dcom.WithIPID(ipid),
			); err != nil {
				return fmt.Errorf("IOPCSyncIO.Read: %w", err)
			}
			var err error
			value, err = response.result(id)
			return err
		},
	)
	return value, err
}

func (c *dcomConn) withSingleItem(
	ctx context.Context,
	id string,
	bind func(context.Context, *uuid.UUID) (dcerpc.Conn, error),
	action func(dcerpc.Conn, *dcom.IPID, *addOneResponse) error,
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
	group := &addGroupResp{}
	req := &addGroupReq{
		Name:          "",
		Active:        0,
		ReqUpdateRate: 1000,
		ClientHandle:  1,
		RIID:          iopcItemMgtIID,
	}
	if err := c.invokeServer(ctx, &serverbinding.AddGroupRequest{}, req, group); err != nil {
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
		removed := &hresultResponse{}
		removeErr := c.invokeServer(
			cleanup,
			&serverbinding.RemoveGroupRequest{},
			&removeReadGroupRequest{handle: uint32(group.ServerHandle)},
			removed,
		)
		if removeErr == nil && removed.hresult != 0 {
			removeErr = hresultError("RemoveGroup", "", removed.hresult)
		}
		if removeErr != nil {
			removeErr = fmt.Errorf("remove temporary item group: %w", removeErr)
		}
		if err := errors.Join(releaseErr, removeErr); err != nil {
			retErr = errors.Join(retErr, err)
		}
	}()
	itemRef, err := decodeStandardReference(group.GroupIface, iopcItemMgtIID.GUID().UUID())
	if err != nil {
		return fmt.Errorf("AddGroup interface: %w", err)
	}
	if itemRef.OXID != c.serverOXID {
		return errors.New("group uses a different object exporter")
	}
	refs = append(refs, remoteReference(itemRef))
	itemConn, err := bind(ctx, iopcItemMgtIID.GUID().UUID())
	if err != nil {
		return fmt.Errorf("bind IOPCItemMgt: %w", err)
	}
	defer func() { retErr = errors.Join(retErr, closeRPC(itemConn)) }()
	added := &addOneResponse{}
	if err := itemConn.Invoke(
		ctx,
		&opcOp{
			rpcMethod: &itemmgt.AddItemsRequest{},
			req:       &addOneRequest{id: id},
			resp:      added,
		},
		dcom.WithIPID(itemRef.IPID),
	); err != nil {
		return fmt.Errorf("AddItems: %w", err)
	}
	if err := added.check(); err != nil {
		return err
	}
	syncRefs, err := c.queryInterfaces(ctx, remote, itemRef.IPID, iopcSyncIOIID)
	refs = append(refs, syncRefs...)
	if err != nil {
		return fmt.Errorf("QueryInterface IOPCSyncIO: %w", err)
	}
	syncConn, err := bind(ctx, iopcSyncIOIID.GUID().UUID())
	if err != nil {
		return fmt.Errorf("bind IOPCSyncIO: %w", err)
	}
	defer func() { retErr = errors.Join(retErr, closeRPC(syncConn)) }()
	return action(syncConn, syncRefs[0].IPID, added)
}
