package opcda

import (
	"context"
	"errors"
	"fmt"

	"github.com/oiweiwei/go-msrpc/midl/uuid"
	"github.com/oiweiwei/go-msrpc/msrpc/dcom"
	"github.com/oiweiwei/go-msrpc/msrpc/dtyp"
	browse "github.com/oiweiwei/go-opcda/opc/opcda/iopcbrowseserveraddressspace/v0"
	props "github.com/oiweiwei/go-opcda/opc/opcda/iopcitemproperties/v0"
)

// ServerCapabilities reports interfaces exposed by the activated OPC server
// object. It does not establish DA conformance, group support or item permissions.
type ServerCapabilities struct {
	BrowseAddressSpace bool // IOPCBrowseServerAddressSpace (DA 1.x and 2.x)
	ItemProperties     bool // IOPCItemProperties (DA 2.x)
	DA3Browse          bool // IOPCBrowse (DA 3.0)
	DA3ItemIO          bool // IOPCItemIO (DA 3.0)
}

// Capabilities queries the server interfaces without creating a group, browsing
// or reading items. Successful results are cached until the session is replaced.
// A false field means the interface is unsupported only when err is nil.
func (s *Server) Capabilities(ctx context.Context) (ServerCapabilities, error) {
	caps, err := serverCall(
		ctx,
		s,
		func(ctx context.Context, c connection) (ServerCapabilities, error) {
			return c.capabilities(ctx)
		},
	)
	if err != nil {
		return ServerCapabilities{}, fmt.Errorf("opcda: capabilities: %w", err)
	}
	return caps, nil
}

// OPC DA 3.00, opcda.idl. Probing requires only the IIDs, not method bindings.
var (
	iopcBrowseIID = (*dcom.IID)(
		dtyp.GUIDFromUUID(uuid.MustParse("39227004-a18f-4b57-8b0a-5235670f4468")),
	)
	iopcItemIOIID = (*dcom.IID)(
		dtyp.GUIDFromUUID(uuid.MustParse("85c0b427-2893-4cbc-bd78-e5fc5146f08f")),
	)
)

func (c *dcomConn) capabilities(ctx context.Context) (ServerCapabilities, error) {
	return c.capabilitiesWithBind(ctx, c.bindObjectInterface)
}

func (c *dcomConn) capabilitiesWithBind(
	ctx context.Context,
	bind interfaceBinder,
) (ServerCapabilities, error) {
	if err := c.beginObjectOperation(); err != nil {
		return ServerCapabilities{}, err
	}
	defer c.groupOps.Done()
	if err := c.capabilityGate.acquire(ctx); err != nil {
		return ServerCapabilities{}, err
	}
	defer c.capabilityGate.release()
	if c.capabilityCache != nil {
		return *c.capabilityCache, nil
	}
	caps, err := c.probeCapabilities(ctx, bind)
	if err != nil {
		return ServerCapabilities{}, err
	}
	c.capabilityCache = &caps
	return caps, nil
}

func (c *dcomConn) probeCapabilities(
	ctx context.Context,
	bind interfaceBinder,
) (caps ServerCapabilities, retErr error) {
	remote, cancelRemote, err := c.bindRemoteUnknown(ctx, bind)
	if err != nil {
		return caps, err
	}
	defer cancelRemote()
	defer func() { retErr = errors.Join(retErr, closeRPC(remote.Conn())) }()
	refs, err := c.queryInterfaces(
		ctx,
		remote,
		c.serverIPID,
		interfaceQuery{
			iid:       browse.BrowseServerAddressSpaceIID,
			supported: &caps.BrowseAddressSpace,
		},
		interfaceQuery{iid: props.ItemPropertiesIID, supported: &caps.ItemProperties},
		interfaceQuery{iid: iopcBrowseIID, supported: &caps.DA3Browse},
		interfaceQuery{iid: iopcItemIOIID, supported: &caps.DA3ItemIO},
	)
	if err != nil {
		err = fmt.Errorf("QueryInterface: %w", err)
	}
	cleanup, cancel := cleanupContext()
	defer cancel()
	if releaseErr := releaseReferences(cleanup, remote, refs); releaseErr != nil {
		err = errors.Join(err, fmt.Errorf("release capability interfaces: %w", releaseErr))
	}
	return caps, err
}
