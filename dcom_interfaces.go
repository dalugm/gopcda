package opcda

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/oiweiwei/go-msrpc/dcerpc"
	"github.com/oiweiwei/go-msrpc/midl/uuid"
	"github.com/oiweiwei/go-msrpc/msrpc/dcom"
	rem "github.com/oiweiwei/go-msrpc/msrpc/dcom/iremunknown/v0"
	"github.com/oiweiwei/go-msrpc/msrpc/erref/hresult"
)

var errServerObjectGone = errors.New("activated OPC server object is no longer available")

// serverInterface describes a short-lived interface on the activated server.
// The operation may acquire additional references, such as a browse enumerator.
type serverInterface struct {
	name                  string
	iid                   *dcom.IID
	syntax                *uuid.UUID
	releaseTimeout        time.Duration
	discardOnReleaseError bool
}

func withServerInterface[T any](
	ctx context.Context,
	c *dcomConn,
	bind func(context.Context, *uuid.UUID) (dcerpc.Conn, error),
	iface serverInterface,
	run func(dcerpc.Conn, *dcom.IPID, *[]*dcom.RemoteInterfaceReference) (T, error),
) (value T, retErr error) {
	if err := c.beginObjectOperation(); err != nil {
		return value, err
	}
	defer c.groupOps.Done()
	if err := ctx.Err(); err != nil {
		return value, err
	}
	remote, cancelRemote, err := c.bindRemoteUnknown(ctx, bind)
	if err != nil {
		return value, err
	}
	defer cancelRemote()
	defer func() { retErr = errors.Join(retErr, closeRPC(remote.Conn())) }()
	refs, queryErr := c.queryInterfaces(ctx, remote, c.serverIPID, iface.iid)
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), iface.releaseTimeout)
		defer cancel()
		if err := releaseReferences(cleanup, remote, refs); err != nil {
			if iface.discardOnReleaseError {
				var zero T
				value = zero
			}
			retErr = errors.Join(retErr, fmt.Errorf("release %s: %w", iface.name, err))
		}
	}()
	if queryErr != nil {
		return value, fmt.Errorf("QueryInterface %s: %w", iface.name, queryErr)
	}
	conn, err := bind(ctx, iface.syntax)
	if err != nil {
		return value, fmt.Errorf("bind %s: %w", iface.name, err)
	}
	defer func() { retErr = errors.Join(retErr, closeRPC(conn)) }()
	return run(conn, refs[0].IPID, &refs)
}

// Keep IRemUnknown usable for releasing references after an operation is canceled.
func (c *dcomConn) bindRemoteUnknown(
	ctx context.Context,
	bind func(context.Context, *uuid.UUID) (dcerpc.Conn, error),
) (rem.RemoteUnknownClient, context.CancelFunc, error) {
	if c.remoteUnknown == nil || c.remoteUnknown.UUID().Equals(&uuid.UUID{}) {
		return nil, nil, errors.New("activation omitted IRemUnknown IPID")
	}
	conn, cancel, err := bindCleanupTransport(
		ctx,
		c.rpcCtx,
		func(bindCtx context.Context) (dcerpc.Conn, error) {
			return bind(bindCtx, rem.RemoteUnknownSyntaxV0_0.IfUUID)
		},
	)
	if err != nil {
		return nil, nil, fmt.Errorf("bind IRemUnknown: %w", err)
	}
	client, err := rem.NewRemoteUnknownClient(ctx, conn, dcerpc.WithNoBind(conn))
	if err != nil {
		defer cancel()
		return nil, nil, errors.Join(err, closeRPC(conn))
	}
	return client.IPID(ctx, c.remoteUnknown), cancel, nil
}

// queryInterfaces returns acquired references in IID order on success. On
// partial failure the caller must still release every reference returned.
func (c *dcomConn) queryInterfaces(
	ctx context.Context,
	remote rem.RemoteUnknownClient,
	object *dcom.IPID,
	iids ...*dcom.IID,
) ([]*dcom.RemoteInterfaceReference, error) {
	if object == nil || object.UUID().Equals(&uuid.UUID{}) {
		return nil, errors.New("missing source interface IPID")
	}
	response, err := remote.RemoteQueryInterface(ctx, &rem.RemoteQueryInterfaceRequest{
		This:            orpcThis(),
		IPID:            object.GUID(),
		ReferencesCount: 1,
		IIDsCount:       uint16(len(iids)),
		IIDs:            iids,
	})
	if response != nil && response.Return < 0 {
		err = errors.Join(hresultError("RemQueryInterface", "", response.Return), err)
		// MS-DCOM 3.1.1.5.6.1.1 reports a missing source IPID at call level.
		// Losing the activated server object invalidates the session.
		if uint32(response.Return) == hresult.RpcEInvalidObject.Code &&
			object.GUID().Equal(c.serverIPID.GUID()) {
			err = errors.Join(err, errServerObjectGone)
		}
		return nil, err
	}
	if err != nil {
		return nil, err
	}
	if response == nil {
		return nil, errors.New("missing QueryInterface response")
	}
	results := response.QueryInterfaceResults
	if len(results) != len(iids) {
		err = fmt.Errorf("QueryInterface returned %d results for %d IIDs", len(results), len(iids))
	}
	var refs []*dcom.RemoteInterfaceReference
	for i, result := range results[:min(len(results), len(iids))] {
		ref, refErr := c.queryReference(result)
		if refErr != nil {
			err = errors.Join(err, fmt.Errorf("interface %s: %w", iids[i].GUID().UUID(), refErr))
			continue
		}
		refs = append(refs, ref)
	}
	return refs, err
}

func (c *dcomConn) queryReference(
	result *dcom.RemoteQueryInterfaceResult,
) (*dcom.RemoteInterfaceReference, error) {
	if result == nil {
		return nil, errors.New("missing QueryInterface result")
	}
	if result.HResult != 0 {
		return nil, hresultError("RemQueryInterface", "", result.HResult)
	}
	ref := result.Std
	if ref == nil || ref.IPID == nil || ref.IPID.UUID().Equals(&uuid.UUID{}) {
		return nil, errors.New("missing interface IPID")
	}
	if ref.OXID != c.serverOXID {
		return nil, errors.New("interface belongs to a different object exporter")
	}
	if ref.PublicReferencesCount == 0 {
		return nil, errors.New("interface has no public reference")
	}
	return remoteReference(ref), nil
}

func remoteReference(ref *dcom.StdObjectReference) *dcom.RemoteInterfaceReference {
	return &dcom.RemoteInterfaceReference{
		IPID:                  ref.IPID,
		PublicReferencesCount: ref.PublicReferencesCount,
	}
}

func releaseReferences(
	ctx context.Context,
	remote rem.RemoteUnknownClient,
	refs []*dcom.RemoteInterfaceReference,
) error {
	if len(refs) == 0 {
		return nil
	}
	response, err := remote.RemoteRelease(ctx, &rem.RemoteReleaseRequest{
		This:                     orpcThis(),
		InterfaceReferencesCount: uint16(len(refs)),
		InterfaceReferences:      refs,
	})
	if response != nil && response.Return < 0 {
		return errors.Join(hresultError("RemRelease", "", response.Return), err)
	}
	return err
}
