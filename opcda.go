// Package opcda implements a high-level OPC DA (Data Access) client using
// go-opcda bindings and go-msrpc for cross-platform, pure-Go DCOM transport.
//
// Connect creates a server session. Reuse a Group for periodic batch reads and
// on-demand writes. The cmd tools are optional and are not used by the library.
package opcda

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

func validateItemID(id string) error {
	if id == "" || strings.ContainsRune(id, 0) || !utf8.ValidString(id) {
		return errors.New("opcda: ItemID must be nonempty valid UTF-8 without NUL")
	}
	return nil
}

// Quality bits (OPC DA quality specification).
const (
	QualityMask      = 0xC0
	QualityBad       = 0x00
	QualityUncertain = 0x40
	QualityGood      = 0xC0

	QualityBadConfigError    = 0x04
	QualityBadNotConnected   = 0x08
	QualityBadDeviceFailure  = 0x0C
	QualityBadLastValue      = 0x14
	QualityBadCommFailure    = 0x18
	QualityBadOutOfService   = 0x1C
	QualityGoodLocalOverride = 0xD8
)

// QualityIsGood reports whether the quality class is Good.
func QualityIsGood(q int16) bool { return q&QualityMask == QualityGood }

// QualityIsBad reports whether the quality class is Bad.
func QualityIsBad(q int16) bool { return q&QualityMask == QualityBad }

// QualityIsUncertain reports whether the quality class is Uncertain.
func QualityIsUncertain(q int16) bool { return q&QualityMask == QualityUncertain }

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
	ItemID            string
	Value             any // Standard scalars, time.Time, Currency, Decimal, ErrorCode, Array, Variant, or nil.
	Quality           int16
	SourceTimestampMs int64 // Server timestamp in Unix milliseconds; not proof of fresh device sampling.
	Error             error `json:"-"` // Per-item failure; inspect before using the value, quality or timestamp.
}
