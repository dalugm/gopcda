package opcda

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"
)

// DefaultNetworkTimeout is the default timeout for TCP dialing and individual
// RPC network interactions. Operation contexts may impose a shorter deadline.
const DefaultNetworkTimeout = 10 * time.Second

// DefaultBatchSize is the default maximum number of items in one group RPC.
const DefaultBatchSize = 512

// DefaultBrowsePageSize is the default number of names requested per IEnumString.Next call.
const DefaultBrowsePageSize = 128

// ServerConfig holds connection parameters for an OPC DA server.
type ServerConfig struct {
	Host     string // server hostname or IP
	Domain   string // Windows domain. An explicit value takes precedence over the domain in Username.
	Username string // Username, DOMAIN\user or user@domain.
	Password string
	CLSID    string // COM CLSID (e.g. "{F8582CF2-88FB-11D0-B850-00C0F0104305}")
	ProgID   string // Resolved through remote OPCEnum when CLSID is empty.
	// NetworkTimeout limits TCP dialing and individual RPC network interactions,
	// not the complete operation. Zero uses DefaultNetworkTimeout; negative values
	// are invalid. Setup/call contexts and internal cleanup/keepalive deadlines
	// remain independent and may expire sooner.
	NetworkTimeout time.Duration
	// AutoReconnect restores a previously connected session and its persistent
	// groups after a disconnect. Recovery starts after the old session closes
	// and waits five seconds between failed attempts. Connect returns initial
	// setup errors directly. In-flight operations, including writes, are never replayed.
	AutoReconnect bool
	// BatchSize limits items per RPC for group registration, reads, writes
	// and removal, including registration after reconnection. Zero uses
	// DefaultBatchSize. Positive values must fit the OPC DA uint32 item count.
	// Groups may contain more items. Browsing uses a separate page size.
	BatchSize int
	// BrowsePageSize sets how many names to request per page during flat
	// and hierarchical browsing. Zero uses DefaultBrowsePageSize. Positive
	// values must fit in a uint32. This does not limit the total results.
	BrowsePageSize int
}

func (c ServerConfig) String() string {
	return fmt.Sprintf("%s@%s", c.Username, c.Host)
}

func (c ServerConfig) validateNetworkTimeout() error {
	if c.NetworkTimeout < 0 {
		return errors.New("opcda: network timeout must not be negative")
	}
	return nil
}

func (c ServerConfig) validateSessionLimits() error {
	if err := c.validateNetworkTimeout(); err != nil {
		return err
	}
	if err := validateRequestSize("batch size", c.BatchSize); err != nil {
		return err
	}
	return validateRequestSize("browse page size", c.BrowsePageSize)
}

func validateRequestSize(name string, size int) error {
	if size < 0 || uint64(size) > math.MaxUint32 {
		return fmt.Errorf("opcda: invalid %s %d: expected zero or a positive uint32", name, size)
	}
	return nil
}

func resolveServerConfig(
	ctx context.Context,
	cfg ServerConfig,
	resolve func(context.Context, ServerConfig, string) (string, error),
) (ServerConfig, error) {
	if cfg.CLSID != "" {
		return cfg, nil
	}
	if cfg.ProgID == "" {
		return cfg, errors.New("dcom: CLSID or ProgID is required")
	}
	id, err := resolve(ctx, cfg, cfg.ProgID)
	if err != nil {
		return cfg, err
	}
	cfg.CLSID = id
	return cfg, nil
}
