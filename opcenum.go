package opcda

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/oiweiwei/go-msrpc/midl/uuid"
	"github.com/oiweiwei/go-msrpc/msrpc/dcom"
	"github.com/oiweiwei/go-msrpc/msrpc/dtyp"
	iopcserverlist "github.com/oiweiwei/go-opcda/opc/opccomn/iopcserverlist/v0"
	"github.com/oiweiwei/go-opcda/opc/opcenum/opcenumlib"
	"github.com/oiweiwei/go-opcda/opc/sdk/comcat"
	ienumguid "github.com/oiweiwei/go-opcda/opc/sdk/comcat/ienumguid/v0"
)

// ServerRegistration describes one OPC DA class registered with OPCEnum.
// Error reports a failed GetClassDetails call for an otherwise valid CLSID.
type ServerRegistration struct {
	CLSID       string
	ProgID      string
	Description string
	// RegisteredVersions lists the OPCEnum DA categories in ascending order.
	// Registration alone does not establish interface support or conformance.
	RegisteredVersions []string
	Error              error `json:"-"`
}

var opcEnumCLSID = opcenumlib.OPCServerListClassID.String()

// The generated ServerListIID identifies IOPCServerList. OPCEnum resolution uses IOPCServerList2.
var opcServerList2IID = (*dcom.IID)(
	dtyp.GUIDFromUUID(uuid.MustParse("9dd0b56c-ad9e-43ee-8305-487f3188bf7a")),
)

// OPC Foundation opcda.idl defines CATID_OPCDAServer10, 20 and 30.
// Query each category separately because a single query requires all of them.
var daServerCategories = [...]struct {
	version string
	id      *comcat.CategoryID
}{
	{"1.0", daCategoryID("63d5f430-cfe4-11d1-b2c8-0060083ba1fb")},
	{"2.0", daCategoryID("63d5f432-cfe4-11d1-b2c8-0060083ba1fb")},
	{"3.0", daCategoryID("cc603642-66d7-48f1-b69a-b625e73652d7")},
}

func daCategoryID(id string) *comcat.CategoryID {
	return (*comcat.CategoryID)(dtyp.GUIDFromUUID(uuid.MustParse(id)))
}

type registeredClass struct {
	id       *dcom.ClassID
	versions []string
}

func opcEnumConfig(ctx context.Context, cfg ServerConfig) (ServerConfig, error) {
	if err := ctx.Err(); err != nil {
		return cfg, err
	}
	if err := cfg.validateNetworkTimeout(); err != nil {
		return cfg, err
	}
	if err := cfg.validateTarget(); err != nil {
		return cfg, err
	}
	cfg.CLSID, cfg.ProgID = opcEnumCLSID, ""
	return cfg, nil
}

// ListServers asks OPCEnum on cfg.Host for registered DA classes, sorted by
// CLSID. It ignores cfg.CLSID and cfg.ProgID and does not activate the listed
// servers. Check each registration's Error before using its ProgID.
func ListServers(
	ctx context.Context,
	cfg ServerConfig,
) (servers []ServerRegistration, retErr error) {
	cfg, err := opcEnumConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	// The generated GetClassDetails and IEnumGUID codecs target IOPCServerList.
	// IOPCServerList2 uses a different enumerator IID and an extra result string.
	conn, err := activateDCOM(ctx, cfg, iopcserverlist.ServerListIID)
	if err != nil {
		return nil, fmt.Errorf("activate OPCEnum to list servers: %w", err)
	}
	defer func() {
		cleanup, cancel := cleanupContext()
		defer cancel()
		retErr = errors.Join(retErr, conn.closeContext(cleanup))
	}()
	if err := conn.startKeepalive(ctx, conn.bindObjectExporter); err != nil {
		return nil, fmt.Errorf("OPCEnum keepalive: %w", err)
	}
	return conn.listServers(ctx, conn.bindObjectInterface)
}

// ResolveProgID resolves a registered ProgID on cfg.Host through OPCEnum's
// IOPCServerList2 interface. It uses cfg's credentials and ignores its CLSID and
// ProgID fields. The server must have an accessible OPCEnum installation.
func ResolveProgID(ctx context.Context, cfg ServerConfig, progID string) (string, error) {
	return resolveProgID(
		ctx,
		cfg,
		progID,
		func(ctx context.Context, cfg ServerConfig) (progIDConnection, error) {
			return activateDCOM(ctx, cfg, opcServerList2IID)
		},
	)
}

type progIDConnection interface {
	lookupProgID(context.Context, string) (string, error)
	closeContext(context.Context) error
}

func resolveProgID(
	ctx context.Context,
	cfg ServerConfig,
	progID string,
	open func(context.Context, ServerConfig) (progIDConnection, error),
) (clsid string, retErr error) {
	cfg, err := opcEnumConfig(ctx, cfg)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(progID) == "" || strings.ContainsRune(progID, 0) ||
		!utf8.ValidString(progID) {
		return "", errors.New("invalid ProgID")
	}
	conn, err := open(ctx, cfg)
	if err != nil {
		return "", fmt.Errorf("activate OPCEnum to resolve ProgID %q: %w", progID, err)
	}
	defer func() {
		cleanup, cancel := cleanupContext()
		defer cancel()
		retErr = errors.Join(retErr, conn.closeContext(cleanup))
		if retErr != nil {
			clsid = ""
		}
	}()
	return conn.lookupProgID(ctx, progID)
}

func (c *dcomConn) lookupProgID(ctx context.Context, progID string) (string, error) {
	req := &progIDRequest{}
	req.This = orpcThis()
	req.ProgrammaticID = progID
	resp := &iopcserverlist.ClassIDFromProgrammaticIDResponse{}
	op := newOPCOp(req, resp)
	if err := c.serverConn.Invoke(ctx, op, dcom.WithIPID(c.serverIPID)); err != nil {
		return "", fmt.Errorf("OPCEnum CLSIDFromProgID %q: %w", progID, err)
	}
	return resolvedCLSID(progID, resp)
}

func (c *dcomConn) listServers(
	ctx context.Context,
	bind interfaceBinder,
) ([]ServerRegistration, error) {
	classes, err := c.registeredClasses(ctx, bind)
	if err != nil {
		return nil, err
	}
	servers := make([]ServerRegistration, 0, len(classes))
	for _, clsid := range slices.Sorted(maps.Keys(classes)) {
		class := classes[clsid]
		req := &iopcserverlist.GetClassDetailsRequest{This: orpcThis(), ClassID: class.id}
		resp := &iopcserverlist.GetClassDetailsResponse{}
		if err := c.invokeServer(ctx, req, resp); err != nil {
			return nil, fmt.Errorf("OPCEnum GetClassDetails %s: %w", clsid, err)
		}
		entry := ServerRegistration{CLSID: clsid, RegisteredVersions: class.versions}
		if resp.Return < 0 {
			entry.Error = hresultError("OPCEnum GetClassDetails", "", resp.Return)
		} else {
			entry.ProgID, entry.Description = resp.ProgrammaticID, resp.UserType
		}
		servers = append(servers, entry)
	}
	return servers, nil
}

func (c *dcomConn) registeredClasses(
	ctx context.Context,
	bind interfaceBinder,
) (_ map[string]registeredClass, retErr error) {
	remote, cancelRemote, err := c.bindRemoteUnknown(ctx, bind)
	if err != nil {
		return nil, err
	}
	defer cancelRemote()
	var refs []*dcom.RemoteInterfaceReference
	defer func() {
		cleanup, cancel := cleanupContext()
		defer cancel()
		retErr = errors.Join(
			retErr,
			releaseReferences(cleanup, remote, refs),
			closeRPC(remote.Conn()),
		)
	}()
	classes := make(map[string]registeredClass)
	for _, category := range daServerCategories {
		req := &iopcserverlist.EnumClassesOfCategoriesRequest{
			This: orpcThis(), ImplementedCount: 1,
			CategoryIDsImplemented: []*comcat.CategoryID{category.id},
		}
		resp := &iopcserverlist.EnumClassesOfCategoriesResponse{}
		if err := c.invokeServer(ctx, req, resp); err != nil {
			return nil, fmt.Errorf("OPCEnum EnumClassesOfCategories: %w", err)
		}
		if resp.Return != 0 && resp.Return != sFalse {
			return nil, hresultError("OPCEnum EnumClassesOfCategories", "", resp.Return)
		}
		if resp.Return == sFalse && resp.ClassID == nil {
			continue
		}
		ref, err := decodeStandardReference(
			resp.ClassID.InterfacePointer(),
			ienumguid.IEnumGUIDSyntaxUUID,
		)
		if err != nil {
			return nil, fmt.Errorf("OPCEnum IEnumGUID: %w", err)
		}
		if ref.OXID != c.serverOXID || ref.PublicReferencesCount == 0 {
			return nil, errors.New("OPCEnum IEnumGUID: invalid exporter or reference count")
		}
		refs = append(refs, remoteReference(ref))
		if resp.Return == sFalse {
			continue
		}
		// This short-lived session drains its entire ping set at close.
		if err := c.retainObject(ctx, ref.OID, ref.Flags); err != nil {
			return nil, fmt.Errorf("retain OPCEnum enumerator: %w", err)
		}
		ids, err := enumerateClassIDs(ctx, bind, ref.IPID)
		if err != nil {
			return nil, err
		}
		// enumerateClassIDs already deduplicates within each category.
		for clsid, id := range ids {
			class := classes[clsid]
			class.id = id
			class.versions = append(class.versions, category.version)
			classes[clsid] = class
		}
	}
	return classes, nil
}

func enumerateClassIDs(
	ctx context.Context,
	bind interfaceBinder,
	ipid *dcom.IPID,
) (_ map[string]*dcom.ClassID, retErr error) {
	conn, err := bind(ctx, ienumguid.IEnumGUIDSyntaxUUID)
	if err != nil {
		return nil, fmt.Errorf("bind IEnumGUID: %w", err)
	}
	defer func() { retErr = errors.Join(retErr, closeRPC(conn)) }()
	classes := make(map[string]*dcom.ClassID)
	const pageSize = 64
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		req := &ienumguid.NextRequest{This: orpcThis(), Count: pageSize}
		resp := req.MakeResponse()
		if err := conn.Invoke(ctx, newOPCOp(req, resp), dcom.WithIPID(ipid)); err != nil {
			return nil, fmt.Errorf("IEnumGUID.Next: %w", err)
		}
		if resp.Return != 0 && resp.Return != sFalse {
			return nil, hresultError("IEnumGUID.Next", "", resp.Return)
		}
		if resp.Fetched > pageSize || int(resp.Fetched) != len(resp.Elements) {
			return nil, errors.New("IEnumGUID.Next: inconsistent fetched count")
		}
		before := len(classes)
		for _, id := range resp.Elements {
			key := id.String()
			if key == "" || id.IsZero() {
				return nil, errors.New("IEnumGUID.Next: invalid CLSID")
			}
			classes[key] = (*dcom.ClassID)(id)
		}
		if resp.Return == sFalse {
			return classes, nil
		}
		if len(classes) == before {
			return nil, errors.New("IEnumGUID.Next: enumeration made no progress")
		}
	}
}
