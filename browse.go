package opcda

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/oiweiwei/go-msrpc/dcerpc"
	"github.com/oiweiwei/go-msrpc/midl/uuid"
	"github.com/oiweiwei/go-msrpc/msrpc/dcom"
	rem "github.com/oiweiwei/go-msrpc/msrpc/dcom/iremunknown/v0"
	ienumstring "github.com/oiweiwei/go-msrpc/msrpc/dcom/urlmon/ienumstring/v0"
	opcdabinding "github.com/oiweiwei/go-opcda/opc/opcda"
	iopcbrowse "github.com/oiweiwei/go-opcda/opc/opcda/iopcbrowseserveraddressspace/v0"
)

var (
	browseIID     = iopcbrowse.BrowseServerAddressSpaceSyntaxUUID
	enumStringIID = ienumstring.EnumStringSyntaxUUID
)

// BrowseItemIDs returns sorted, unique, full ItemIDs using OPC DA 2 flat
// browsing (OPC_FLAT). It does not create groups or read/write point values.
// Servers without DA2 flat browsing return an error; no partial list is returned.
// ctx controls the operation; disconnecting the Server also cancels it.
func (s *Server) BrowseItemIDs(ctx context.Context) ([]string, error) {
	return s.BrowseItemIDsFiltered(ctx, "")
}

// BrowseItemIDsFiltered performs the same DA2 flat browse as BrowseItemIDs
// with a server-specific filter. An empty filter requests all items.
func (s *Server) BrowseItemIDsFiltered(ctx context.Context, filter string) ([]string, error) {
	ctx, done := s.operationContext(ctx)
	defer done()
	if err := s.operationError(ctx); err != nil {
		return nil, err
	}
	if !utf8.ValidString(filter) || strings.ContainsRune(filter, 0) {
		return nil, errors.New("opcda: browse filter must be valid UTF-8 without NUL")
	}
	ids, err := s.conn.browseItemIDs(ctx, filter)
	if err != nil {
		return nil, fmt.Errorf("opcda: browse ItemIDs: %w", err)
	}
	return ids, nil
}

func collectItemIDs(
	ctx context.Context,
	next func(context.Context) (*enumNextResponse, error),
) ([]string, error) {
	seen := make(map[string]struct{})
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		batch, err := next(ctx)
		if err != nil {
			return nil, err
		}
		if batch == nil {
			return nil, errors.New("IEnumString: missing response")
		}
		if batch.hresult != 0 && batch.hresult != 1 {
			return nil, hresultError("IEnumString", "", batch.hresult)
		}
		if batch.fetched != uint32(len(batch.values)) {
			return nil, errors.New("IEnumString: inconsistent fetched count")
		}
		for _, id := range batch.values {
			if id == "" {
				return nil, errors.New("IEnumString: empty ItemID")
			}
			seen[id] = struct{}{}
		}
		// S_FALSE still carries the final partial batch.
		if batch.hresult == 1 {
			break
		}
		if batch.fetched == 0 {
			return nil, errors.New("IEnumString: enumeration made no progress")
		}
	}
	ids := make([]string, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids, nil
}

func (c *dcomConn) browseItemIDs(ctx context.Context, filter string) ([]string, error) {
	return c.browseItemIDsWithBind(ctx, filter, c.bindObjectInterface)
}

func (c *dcomConn) browseItemIDsWithBind(
	ctx context.Context,
	filter string,
	bind func(context.Context, *uuid.UUID) (dcerpc.Conn, error),
) (ids []string, retErr error) {
	if err := c.beginObjectOperation(); err != nil {
		return nil, err
	}
	defer c.groupOps.Done()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if c.remoteUnknown == nil || c.remoteUnknown.UUID().Equals(&uuid.UUID{}) {
		return nil, errors.New("activation omitted IRemUnknown IPID")
	}
	remoteConn, cancelRemote, err := bindCleanupTransport(
		ctx,
		c.rpcCtx,
		func(bindCtx context.Context) (dcerpc.Conn, error) {
			return bind(bindCtx, rem.RemoteUnknownSyntaxV0_0.IfUUID)
		},
	)
	if err != nil {
		return nil, fmt.Errorf("bind IRemUnknown: %w", err)
	}
	defer cancelRemote()
	defer func() { retErr = errors.Join(retErr, closeRPC(remoteConn)) }()
	remoteClient, err := rem.NewRemoteUnknownClient(ctx, remoteConn, dcerpc.WithNoBind(remoteConn))
	if err != nil {
		return nil, err
	}
	remoteClient = remoteClient.IPID(ctx, c.remoteUnknown)
	qi, err := remoteClient.RemoteQueryInterface(
		ctx,
		&rem.RemoteQueryInterfaceRequest{
			This:            orpcThis(),
			IPID:            c.serverIPID.GUID(),
			ReferencesCount: 1,
			IIDsCount:       1,
			IIDs:            []*dcom.IID{iopcbrowse.BrowseServerAddressSpaceIID},
		},
	)
	if err != nil {
		return nil, fmt.Errorf("QueryInterface DA2 browse: %w", err)
	}
	if len(qi.QueryInterfaceResults) != 1 || qi.QueryInterfaceResults[0] == nil {
		return nil, errors.New("QueryInterface DA2 browse: missing result")
	}
	result := qi.QueryInterfaceResults[0]
	if result.HResult != 0 {
		return nil, hresultError("DA2 browse unavailable", "", result.HResult)
	}
	if result.Std == nil || result.Std.IPID == nil {
		return nil, errors.New("DA2 browse: missing object reference")
	}
	refs := []*dcom.RemoteInterfaceReference{
		{IPID: result.Std.IPID, PublicReferencesCount: result.Std.PublicReferencesCount},
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := remoteClient.RemoteRelease(
			cleanup,
			&rem.RemoteReleaseRequest{
				This:                     orpcThis(),
				InterfaceReferencesCount: uint16(len(refs)),
				InterfaceReferences:      refs,
			},
		)
		if err != nil {
			ids = nil
			retErr = errors.Join(retErr, fmt.Errorf("release browse references: %w", err))
		}
	}()
	browseConn, err := bind(ctx, browseIID)
	if err != nil {
		return nil, fmt.Errorf("bind DA2 browse: %w", err)
	}
	defer func() { retErr = errors.Join(retErr, closeRPC(browseConn)) }()
	request := &iopcbrowse.BrowseOPCItemIDsRequest{
		This:             orpcThis(),
		BrowseFilterType: opcdabinding.BrowseTypeFlat,
		FilterCriteria:   filter,
	}
	browse := &browseIDsResponse{}
	if err := browseConn.Invoke(
		ctx,
		&opcOp{
			rpcMethod: request,
			req:       request,
			resp:      browse,
		},
		dcom.WithIPID(result.Std.IPID),
	); err != nil {
		return nil, fmt.Errorf("BrowseOPCItemIDs: %w", err)
	}
	if browse.hresult != 0 && browse.hresult != 1 {
		return nil, hresultError("BrowseOPCItemIDs", "", browse.hresult)
	}
	// S_FALSE means no matches; some servers omit the empty enumerator.
	if browse.hresult == 1 && browse.pointer == nil {
		return []string{}, nil
	}
	std, err := decodeStandardReference(browse.pointer, enumStringIID)
	if err != nil {
		return nil, fmt.Errorf("browse enumerator: %w", err)
	}
	if std.OXID != c.serverOXID {
		return nil, fmt.Errorf(
			"enumerator belongs to another object exporter; endpoint resolution is not implemented",
		)
	}
	refs = append(
		refs,
		&dcom.RemoteInterfaceReference{
			IPID:                  std.IPID,
			PublicReferencesCount: std.PublicReferencesCount,
		},
	)
	if browse.hresult == 1 {
		return []string{}, nil
	}
	enumConn, err := bind(ctx, enumStringIID)
	if err != nil {
		return nil, fmt.Errorf("bind IEnumString: %w", err)
	}
	defer func() { retErr = errors.Join(retErr, closeRPC(enumConn)) }()
	return collectItemIDs(ctx, func(ctx context.Context) (*enumNextResponse, error) {
		const count = 500
		request := &ienumstring.NextRequest{This: orpcThis(), Count: count}
		r := &enumNextResponse{requested: count}
		err := enumConn.Invoke(
			ctx,
			&opcOp{
				rpcMethod: request,
				req:       request,
				resp:      r,
			},
			dcom.WithIPID(std.IPID),
		)
		return r, err
	})
}
