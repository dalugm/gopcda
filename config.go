package opcda

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

// DefaultNetworkTimeout is the default timeout for TCP dialing and individual
// RPC network interactions. Operation contexts may impose a shorter deadline.
const DefaultNetworkTimeout = 10 * time.Second

// DefaultBatchSize is the default maximum number of items in one group RPC.
const DefaultBatchSize = 512

// DefaultBrowsePageSize is the default number of names requested per IEnumString.Next call.
const DefaultBrowsePageSize = 128

// AuthMode selects how to authenticate DCOM calls, including OPCEnum calls.
type AuthMode uint8

const (
	// AuthNTLM uses a Windows username and password with RPC packet privacy.
	AuthNTLM AuthMode = iota
	// AuthAnonymous explicitly requests unauthenticated RPC without packet
	// signing or encryption. Only use it on a trusted, isolated network.
	AuthAnonymous
)

// ServerConfig holds connection parameters for an OPC DA server.
type ServerConfig struct {
	Host     string   // Required server hostname or IP address.
	AuthMode AuthMode // Defaults to AuthNTLM. Authentication never falls back to AuthAnonymous.
	Domain   string   // Optional NTLM domain. Overrides the domain in Username.
	Username string   // Required for AuthNTLM. Accepts username, DOMAIN\user or user@domain.
	Password string   `json:"-"` // Set directly for AuthNTLM. JSON encoding and decoding ignore this field.
	CLSID    string   // COM CLSID (e.g. "{F8582CF2-88FB-11D0-B850-00C0F0104305}")
	ProgID   string   // Resolved through remote OPCEnum when CLSID is empty.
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

func (c ServerConfig) validateTarget() error {
	if strings.TrimSpace(c.Host) == "" {
		return errors.New("opcda: host is required")
	}
	switch c.AuthMode {
	case AuthNTLM:
		if strings.TrimSpace(c.Username) == "" || c.Password == "" {
			return errors.New("opcda: NTLM requires a username and password")
		}
	case AuthAnonymous:
		if c.Username != "" || c.Password != "" || c.Domain != "" {
			return errors.New(
				"opcda: anonymous access cannot be combined with a username, password or domain",
			)
		}
	default:
		return fmt.Errorf("opcda: unknown authentication mode %d", c.AuthMode)
	}
	return nil
}

// String returns the target as username@host or just the host.
func (c ServerConfig) String() string {
	if c.Username == "" {
		return c.Host
	}
	return fmt.Sprintf("%s@%s", c.Username, c.Host)
}

// GoString keeps the password out of %#v diagnostics.
func (c ServerConfig) GoString() string {
	return fmt.Sprintf("opcda.ServerConfig{Host: %q, Username: %q}", c.Host, c.Username)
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
