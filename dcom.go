package opcda

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf16"

	"github.com/oiweiwei/go-msrpc/dcerpc"
	"github.com/oiweiwei/go-msrpc/midl/uuid"
	"github.com/oiweiwei/go-msrpc/msrpc/dcetypes"
	dcom "github.com/oiweiwei/go-msrpc/msrpc/dcom"
	iact "github.com/oiweiwei/go-msrpc/msrpc/dcom/iactivation/v0"
	oaut "github.com/oiweiwei/go-msrpc/msrpc/dcom/oaut"
	dtyp "github.com/oiweiwei/go-msrpc/msrpc/dtyp"
	"github.com/oiweiwei/go-msrpc/ssp"
	"github.com/oiweiwei/go-msrpc/ssp/credential"
	"github.com/oiweiwei/go-msrpc/ssp/gssapi"
	"github.com/oiweiwei/go-opcda/opc/opcda/iopcgroupstatemgt/v0"
	"github.com/oiweiwei/go-opcda/opc/opcda/iopcitemmgt/v0"
	"github.com/oiweiwei/go-opcda/opc/opcda/iopcserver/v0"
	"github.com/oiweiwei/go-opcda/opc/opcda/iopcsyncio/v0"
)

type dcomConn struct {
	rpcCtx          context.Context
	rpcCancel       context.CancelFunc
	browseGate      chan struct{}  // serializes use of this OPC server object's browse position
	browsePosition  browsePosition // guarded by browseGate
	groupsMu        sync.Mutex
	groupOps        sync.WaitGroup
	pendingRemovals map[int]bool
	nextGroupID     int
	groups          map[int]*persistentGroup
	closed          bool
	pingMu          sync.Mutex
	pinger          *objectPinger
	pingHealth      atomic.Pointer[objectPinger]
	serverOID       uint64
	serverFlags     uint32
	serverRefs      uint32
	objectPort      string
	serverOXID      uint64
	remoteUnknown   *dcom.IPID
	cfg             ServerConfig
	serverConn      dcerpc.Conn
	serverIPID      *dcom.IPID
}

func dialDCOM(ctx context.Context, cfg ServerConfig) (_ connection, retErr error) {
	var err error
	cfg, err = resolveServerConfig(ctx, cfg, ResolveProgID)
	if err != nil {
		return nil, err
	}
	conn, err := activateDCOM(ctx, cfg, iopcServerIID)
	if err != nil {
		return nil, err
	}
	if err := conn.startKeepalive(ctx, conn.bindObjectExporter); err != nil {
		cleanup, cancel := cleanupContext()
		defer cancel()
		return nil, errors.Join(fmt.Errorf("server keepalive: %w", err), conn.closeContext(cleanup))
	}
	return conn, nil
}

func activateDCOM(
	ctx context.Context,
	cfg ServerConfig,
	iid *dcom.IID,
) (*dcomConn, error) {
	return activateWithDial(ctx, cfg, iid, dcerpc.Dial)
}

func activateWithDial(
	ctx context.Context,
	cfg ServerConfig,
	iid *dcom.IID,
	dial func(context.Context, string, ...dcerpc.Option) (dcerpc.Conn, error),
) (_ *dcomConn, retErr error) {
	clsID, err := parseGUID(cfg.CLSID)
	if err != nil {
		return nil, fmt.Errorf("dcom: invalid CLSID: %w", err)
	}
	setupCtx := ctx
	rpcCtx, rpcCancel := context.WithCancel(context.WithoutCancel(ctx))
	stopInit := context.AfterFunc(ctx, rpcCancel)
	initialized := false
	defer func() {
		stopInit()
		if !initialized {
			rpcCancel()
		}
	}()
	ctx = rpcCtx

	creds := credential.NewFromPassword(cfg.Domain+"\\"+cfg.Username, cfg.Password)
	ctx = gssapi.NewSecurityContext(ctx,
		gssapi.WithCredential(creds),

		gssapi.WithMechanismFactory(ssp.NTLM),
	)

	epmConn, err := dial(ctx, cfg.Host,
		transportOptions(cfg,
			dcerpc.WithEndpoint("ncacn_ip_tcp:[135]"),
			dcerpc.WithSeal(),
			dcerpc.WithTargetName(cfg.Host),
		)...,
	)
	if err != nil {
		return nil, fmt.Errorf("dcom: dial epm %s: %w", cfg.Host, setupContextError(setupCtx, err))
	}

	epmClosed := false
	defer func() {
		if !epmClosed {
			retErr = errors.Join(retErr, closeRPC(epmConn))
		}
	}()

	actCli, err := iact.NewActivationClient(ctx, epmConn,
		dcerpc.WithSeal(),
		dcerpc.WithTargetName(cfg.Host),
	)
	if err != nil {
		return nil, fmt.Errorf("dcom: bind activation: %w", setupContextError(setupCtx, err))
	}

	req := &iact.RemoteActivationRequest{
		ORPCThis: &dcom.ORPCThis{
			Version: &dcom.COMVersion{MajorVersion: 5, MinorVersion: 7},
			CID:     &dcom.CID{},
		},
		ClassID:                         clsID,
		Interfaces:                      1,
		IIDs:                            []*dcom.IID{iid},
		Mode:                            0,
		RequestedProtocolSequencesCount: 1,
		RequestedProtocolSequences:      []uint16{uint16(dcetypes.ProtocolTCP)},
	}

	resp, err := actCli.RemoteActivation(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("dcom: remote activation: %w", setupContextError(setupCtx, err))
	}
	if resp.HResult != 0 {
		return nil, hresultError("RemoteActivation", "", resp.HResult)
	}
	if len(resp.Results) != 1 {
		return nil, errors.New("dcom: activation expected one interface result")
	}
	if resp.Results[0] < 0 {
		return nil, hresultError("RemoteActivation interface", "", resp.Results[0])
	}

	if len(resp.InterfaceData) != 1 || resp.InterfaceData[0] == nil {
		return nil, errors.New("dcom: activation returned no interface data")
	}
	interfaceID := iid.GUID().UUID()
	serverRef, err := decodeStandardReference(resp.InterfaceData[0], interfaceID)
	if err != nil {
		return nil, fmt.Errorf("dcom: activation reference: %w", err)
	}
	ipid := serverRef.IPID

	// Extract the OPC server's DCOM endpoint from OXID bindings.
	// The DualStringArray contains string bindings (e.g., ncacn_ip_tcp:host[port])
	// followed by security bindings, all as null-terminated UTF-16 entries.
	dcomPort, err := extractTCPPort(resp.OXIDBindings)
	if err != nil {
		return nil, fmt.Errorf("dcom: activation endpoint: %w", err)
	}
	serverConn, err := dial(ctx, cfg.Host,
		transportOptions(cfg,
			dcerpc.WithEndpoint("ncacn_ip_tcp:["+dcomPort+"]"),
			dcerpc.WithTargetName(cfg.Host),
			dcerpc.WithMechanism(ssp.NTLM),
		)...,
	)
	if err != nil {
		return nil, fmt.Errorf(
			"dcom: dial server conn %s port %s: %w",
			cfg.Host,
			dcomPort,
			setupContextError(setupCtx, err),
		)
	}

	opcSrvUUID := &dcerpc.SyntaxID{
		IfUUID:         interfaceID,
		IfVersionMajor: 0,
		IfVersionMinor: 0,
	}
	bound, err := serverConn.Bind(ctx,
		dcerpc.WithAbstractSyntax(opcSrvUUID),
		dcerpc.WithSeal(),
		dcerpc.WithTargetName(cfg.Host),
	)
	if err != nil {
		return nil, errors.Join(
			fmt.Errorf("dcom: bind activated interface: %w", setupContextError(setupCtx, err)),
			closeRPC(serverConn),
		)
	}

	conn := &dcomConn{
		rpcCtx:        rpcCtx,
		rpcCancel:     rpcCancel,
		objectPort:    dcomPort,
		serverOXID:    serverRef.OXID,
		serverOID:     serverRef.OID,
		serverFlags:   serverRef.Flags,
		serverRefs:    serverRef.PublicReferencesCount,
		remoteUnknown: resp.RemoteUnknown,
		cfg:           cfg,
		serverConn:    bound,
		serverIPID:    ipid,
	}
	stopInit()
	epmClosed = true
	if err := closeRPC(epmConn); err != nil {
		cleanup, cancel := cleanupContext()
		defer cancel()
		return nil, errors.Join(err, conn.closeContext(cleanup))
	}
	initialized = true
	return conn, nil
}

func parseGUID(s string) (*dtyp.GUID, error) {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "{") {
		if len(s) != 38 || !strings.HasSuffix(s, "}") {
			return nil, fmt.Errorf("malformed GUID %q", s)
		}
		s = s[1 : len(s)-1]
	}
	u, err := uuid.Parse(s)
	if err != nil {
		return nil, err
	}
	if u.Equals(&uuid.UUID{}) {
		return nil, errors.New("CLSID must not be zero")
	}
	return dtyp.GUIDFromUUID(u), nil
}

func extractTCPPort(bindings *dcom.DualStringArray) (string, error) {
	if bindings == nil || bindings.SecurityOffset == 0 ||
		int(bindings.SecurityOffset) > len(bindings.StringArray) {
		return "", errors.New("missing or invalid string bindings")
	}
	sa := bindings.StringArray[:bindings.SecurityOffset]
	for i := 0; i < len(sa) && sa[i] != 0; {
		tower := sa[i]
		i++
		start := i
		for i < len(sa) && sa[i] != 0 {
			i++
		}
		if i == len(sa) {
			return "", errors.New("unterminated string binding")
		}
		address := string(utf16.Decode(sa[start:i]))
		i++
		if tower != uint16(dcetypes.ProtocolTCP) {
			continue
		}
		left := strings.LastIndexByte(address, '[')
		if left < 0 || !strings.HasSuffix(address, "]") {
			continue
		}
		port := address[left+1 : len(address)-1]
		n, err := strconv.ParseUint(port, 10, 16)
		if err == nil && n > 0 {
			return strconv.FormatUint(n, 10), nil
		}
	}
	return "", errors.New("no usable TCP object endpoint in activation bindings")
}

var (
	iopcServerIID        = iopcserver.ServerIID
	iopcItemMgtIID       = iopcitemmgt.ItemManagementIID
	iopcSyncIOIID        = iopcsyncio.SyncIOIID
	iopcGroupStateMgtIID = iopcgroupstatemgt.GroupStateManagementIID
)

var (
	_ = iact.GoPackage
	_ = dcom.GoPackage
	_ = oaut.GoPackage
	_ = dtyp.GoPackage
	_ = time.Second
)
