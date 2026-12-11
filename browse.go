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

// NamespaceOrganization describes how a DA2 server exposes its address space.
type NamespaceOrganization string

// DA2 namespace organizations reported by QueryOrganization.
const (
	NamespaceFlat         NamespaceOrganization = "flat"
	NamespaceHierarchical NamespaceOrganization = "hierarchical"
)

// QueryOrganization returns the DA2 namespace organization without enumerating ItemIDs.
func (s *Server) QueryOrganization(ctx context.Context) (NamespaceOrganization, error) {
	ctx, done := s.operationContext(ctx)
	defer done()
	if err := s.operationError(ctx); err != nil {
		return "", err
	}
	return serverCall(ctx, s, func(c connection) (NamespaceOrganization, error) {
		return c.queryOrganization(ctx)
	})
}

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
	return s.browse(ctx, browseQuery{kind: opcdabinding.BrowseTypeFlat, filter: filter})
}

// BrowseBranches returns the sorted, unique, fully qualified IDs of immediate
// child branches in a hierarchical namespace. An empty parent selects the root.
// Pass a returned branch ID as the parent for another call. An empty filter
// selects all child branches. Filter syntax depends on the server.
func (s *Server) BrowseBranches(ctx context.Context, parent, filter string) ([]string, error) {
	return s.browse(
		ctx,
		browseQuery{kind: opcdabinding.BrowseTypeBranch, parent: parent, filter: filter},
	)
}

// BrowseLeaves returns the sorted, unique, fully qualified ItemIDs of immediate
// leaves under parent in a hierarchical namespace. An empty parent selects
// the root. An empty filter selects all child leaves. Filter syntax depends
// on the server.
func (s *Server) BrowseLeaves(ctx context.Context, parent, filter string) ([]string, error) {
	return s.browse(
		ctx,
		browseQuery{kind: opcdabinding.BrowseTypeLeaf, parent: parent, filter: filter},
	)
}

type browseQuery struct {
	kind   opcdabinding.BrowseType
	parent string
	filter string
}

type browsePosition uint8

const (
	browseAtRoot browsePosition = iota // Initial position on a newly activated server.
	browseNeedsRootReset
	browsePositionUnknown
)

func (s *Server) browse(ctx context.Context, query browseQuery) ([]string, error) {
	ctx, done := s.operationContext(ctx)
	defer done()
	if err := s.operationError(ctx); err != nil {
		return nil, err
	}
	if !utf8.ValidString(query.filter) || strings.ContainsRune(query.filter, 0) {
		return nil, errors.New("opcda: browse filter must be valid UTF-8 without NUL")
	}
	if query.parent != "" {
		if err := validateItemID(query.parent); err != nil {
			return nil, fmt.Errorf("opcda: browse parent: %w", err)
		}
	}
	ids, err := serverCall(ctx, s, func(c connection) ([]string, error) {
		return c.browseItemIDs(ctx, query)
	})
	if err != nil {
		return nil, fmt.Errorf("opcda: browse ItemIDs: %w", err)
	}
	return ids, nil
}

func collectItemIDs(
	ctx context.Context,
	next func(context.Context) (*enumNextResponse, error),
) ([]string, error) {
	// Allow overlapping pages, but stop a stuck enumerator even without a deadline.
	const maxStalledPages = 3
	stalled := 0
	seen := make(map[string]struct{})
	for page := 1; ; page++ {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf(
				"before browse batch %d (%d unique ItemIDs received): %w",
				page,
				len(seen),
				err,
			)
		}
		batch, err := next(ctx)
		if err != nil {
			return nil, fmt.Errorf(
				"fetch browse batch %d (%d unique ItemIDs received): %w",
				page,
				len(seen),
				err,
			)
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
		before := len(seen)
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
		if len(seen) > before {
			stalled = 0
			continue
		}
		stalled++
		if batch.fetched == 0 || stalled >= maxStalledPages {
			return nil, fmt.Errorf(
				"IEnumString: enumeration made no progress at batch %d (%d unique ItemIDs)",
				page,
				len(seen),
			)
		}
	}
	ids := make([]string, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids, nil
}

func (c *dcomConn) browseItemIDs(ctx context.Context, query browseQuery) ([]string, error) {
	return c.browseItemIDsWithBind(ctx, query, c.bindObjectInterface)
}

func (c *dcomConn) browseItemIDsWithBind(
	ctx context.Context,
	query browseQuery,
	bind func(context.Context, *uuid.UUID) (dcerpc.Conn, error),
) ([]string, error) {
	c.groupsMu.Lock()
	if c.browseGate == nil {
		c.browseGate = make(chan struct{}, 1)
	}
	c.groupsMu.Unlock()
	select {
	case c.browseGate <- struct{}{}:
		defer func() { <-c.browseGate }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if c.browsePosition == browsePositionUnknown {
		return nil, ErrBrowsePositionUnknown
	}
	return withBrowseInterface(
		ctx,
		c,
		bind,
		func(conn dcerpc.Conn, ipid *dcom.IPID, refs *[]*dcom.RemoteInterfaceReference) ([]string, error) {
			if query.kind != opcdabinding.BrowseTypeFlat {
				org, err := queryOrganization(ctx, conn, ipid)
				if err != nil {
					return nil, err
				}
				if org != NamespaceHierarchical {
					return nil, errors.New(
						"hierarchical browse unavailable: server reports a flat namespace",
					)
				}
			}
			if query.parent != "" || c.browsePosition == browseNeedsRootReset {
				if err := c.changeBrowsePosition(ctx, conn, ipid, query.parent); err != nil {
					return nil, err
				}
			}
			names, err := c.enumerateItemIDs(ctx, query, bind, conn, ipid, refs)
			if err != nil || query.kind == opcdabinding.BrowseTypeFlat {
				return names, err
			}
			return qualifiedBrowseIDs(ctx, conn, ipid, names)
		},
	)
}

func (c *dcomConn) changeBrowsePosition(
	ctx context.Context,
	conn dcerpc.Conn,
	ipid *dcom.IPID,
	parent string,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	req := &iopcbrowse.ChangeBrowsePositionRequest{
		This: orpcThis(), BrowseDirection: opcdabinding.BrowseDirectionTo, String: parent,
	}
	resp := &iopcbrowse.ChangeBrowsePositionResponse{}
	if err := conn.Invoke(
		ctx,
		&opcOp{rpcMethod: req, req: req, resp: resp},
		dcom.WithIPID(ipid),
	); err != nil {
		// The remote move may still execute after a subsequent absolute move.
		c.browsePosition = browsePositionUnknown
		return fmt.Errorf("ChangeBrowsePosition %q: %w: %w", parent, ErrBrowsePositionUnknown, err)
	}
	c.browsePosition = browseNeedsRootReset
	if resp.Return != 0 {
		return fmt.Errorf(
			"browse parent %q: %w",
			parent,
			hresultError("ChangeBrowsePosition", "", resp.Return),
		)
	}
	if parent == "" {
		c.browsePosition = browseAtRoot
	}
	return nil
}

func qualifiedBrowseIDs(
	ctx context.Context,
	conn dcerpc.Conn,
	ipid *dcom.IPID,
	names []string,
) ([]string, error) {
	for i, name := range names {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := validateItemID(name); err != nil {
			return nil, fmt.Errorf("invalid child name from BrowseOPCItemIDs: %w", err)
		}
		req := &iopcbrowse.GetItemIDRequest{This: orpcThis(), ItemDataID: name}
		resp := &iopcbrowse.GetItemIDResponse{}
		if err := conn.Invoke(
			ctx,
			&opcOp{rpcMethod: req, req: req, resp: resp},
			dcom.WithIPID(ipid),
		); err != nil {
			return nil, fmt.Errorf("GetItemID %q: %w", name, err)
		}
		if resp.Return != 0 {
			return nil, fmt.Errorf(
				"browse child %q: %w",
				name,
				hresultError("GetItemID", "", resp.Return),
			)
		}
		if err := validateItemID(resp.ItemID); err != nil {
			return nil, fmt.Errorf("GetItemID %q: %w", name, err)
		}
		names[i] = resp.ItemID
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}

func (c *dcomConn) queryOrganization(ctx context.Context) (NamespaceOrganization, error) {
	return withBrowseInterface(
		ctx,
		c,
		c.bindObjectInterface,
		func(conn dcerpc.Conn, ipid *dcom.IPID, _ *[]*dcom.RemoteInterfaceReference) (NamespaceOrganization, error) {
			return queryOrganization(ctx, conn, ipid)
		},
	)
}

func queryOrganization(
	ctx context.Context,
	conn dcerpc.Conn,
	ipid *dcom.IPID,
) (NamespaceOrganization, error) {
	req := &iopcbrowse.QueryOrganizationRequest{This: orpcThis()}
	resp := &iopcbrowse.QueryOrganizationResponse{}
	if err := conn.Invoke(
		ctx,
		&opcOp{rpcMethod: req, req: req, resp: resp},
		dcom.WithIPID(ipid),
	); err != nil {
		return "", fmt.Errorf("QueryOrganization: %w", err)
	}
	if resp.Return != 0 {
		return "", hresultError("QueryOrganization", "", resp.Return)
	}
	switch resp.NamespaceType {
	case opcdabinding.NamespaceTypeHierarchial:
		return NamespaceHierarchical, nil
	case opcdabinding.NamespaceTypeFlat:
		return NamespaceFlat, nil
	default:
		return "", fmt.Errorf("QueryOrganization: unknown namespace type %d", resp.NamespaceType)
	}
}

func withBrowseInterface[T any](
	ctx context.Context,
	c *dcomConn,
	bind func(context.Context, *uuid.UUID) (dcerpc.Conn, error),
	run func(dcerpc.Conn, *dcom.IPID, *[]*dcom.RemoteInterfaceReference) (T, error),
) (value T, retErr error) {
	if err := c.beginObjectOperation(); err != nil {
		return value, err
	}
	defer c.groupOps.Done()
	if err := ctx.Err(); err != nil {
		return value, err
	}
	if c.remoteUnknown == nil || c.remoteUnknown.UUID().Equals(&uuid.UUID{}) {
		return value, errors.New("activation omitted IRemUnknown IPID")
	}
	remoteConn, cancelRemote, err := bindCleanupTransport(
		ctx,
		c.rpcCtx,
		func(bindCtx context.Context) (dcerpc.Conn, error) {
			return bind(bindCtx, rem.RemoteUnknownSyntaxV0_0.IfUUID)
		},
	)
	if err != nil {
		return value, fmt.Errorf("bind IRemUnknown: %w", err)
	}
	defer cancelRemote()
	defer func() { retErr = errors.Join(retErr, closeRPC(remoteConn)) }()
	remoteClient, err := rem.NewRemoteUnknownClient(ctx, remoteConn, dcerpc.WithNoBind(remoteConn))
	if err != nil {
		return value, err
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
		return value, fmt.Errorf("QueryInterface DA2 browse: %w", err)
	}
	if len(qi.QueryInterfaceResults) != 1 || qi.QueryInterfaceResults[0] == nil {
		return value, errors.New("QueryInterface DA2 browse: missing result")
	}
	result := qi.QueryInterfaceResults[0]
	if result.HResult != 0 {
		return value, hresultError("DA2 browse unavailable", "", result.HResult)
	}
	if result.Std == nil || result.Std.IPID == nil {
		return value, errors.New("DA2 browse: missing object reference")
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
			var zero T
			value = zero
			retErr = errors.Join(retErr, fmt.Errorf("release browse references: %w", err))
		}
	}()
	browseConn, err := bind(ctx, browseIID)
	if err != nil {
		return value, fmt.Errorf("bind DA2 browse: %w", err)
	}
	defer func() { retErr = errors.Join(retErr, closeRPC(browseConn)) }()
	return run(browseConn, result.Std.IPID, &refs)
}

func (c *dcomConn) enumerateItemIDs(
	ctx context.Context,
	query browseQuery,
	bind func(context.Context, *uuid.UUID) (dcerpc.Conn, error),
	browseConn dcerpc.Conn,
	ipid *dcom.IPID,
	refs *[]*dcom.RemoteInterfaceReference,
) (ids []string, retErr error) {
	request := &iopcbrowse.BrowseOPCItemIDsRequest{
		This:             orpcThis(),
		BrowseFilterType: query.kind,
		FilterCriteria:   query.filter,
	}
	browse := &browseIDsResponse{}
	if err := browseConn.Invoke(
		ctx,
		&opcOp{
			rpcMethod: request,
			req:       request,
			resp:      browse,
		},
		dcom.WithIPID(ipid),
	); err != nil {
		return nil, fmt.Errorf("request browse enumerator (BrowseOPCItemIDs): %w", err)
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
	*refs = append(
		*refs,
		&dcom.RemoteInterfaceReference{
			IPID:                  std.IPID,
			PublicReferencesCount: std.PublicReferencesCount,
		},
	)
	if browse.hresult == 1 {
		return []string{}, nil
	}
	if std.Flags&sorfNoPing == 0 {
		if err := c.retainObject(ctx, std.OID, std.Flags); err != nil {
			return nil, fmt.Errorf("retain browse enumerator: %w", err)
		}
		defer func() {
			cleanup, cancel := cleanupContext()
			defer cancel()
			retErr = errors.Join(retErr, c.releaseRetiredObject(cleanup, std.OID))
		}()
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
