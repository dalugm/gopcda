package opcda

import (
	"context"
	"fmt"
	"time"
)

// Group represents an OPC DA group.
type Group struct {
	server       *Server
	name         string
	updateRateMs uint32
	id           int // Session-local identity; never reused for another group.
}

// Access rights reported by an OPC DA server. Combine these bits to describe
// an item that supports both reading and writing.
const (
	AccessRead  uint32 = 0x01
	AccessWrite uint32 = 0x02
)

// Item represents an OPC DA item within a group. Handles and metadata are valid
// only when Error is nil. Metadata reflects the successful AddItems response;
// repeated registration returns the cached metadata without querying the server.
type Item struct {
	Error         error `json:"-"` // Per-item AddItems failure.
	ItemID        string
	ClientHandle  int
	ServerHandle  int
	CanonicalType uint16 // Server-declared VARTYPE; use the VT constants to interpret it.
	AccessRights  uint32 // Server-declared bitmask of AccessRead and AccessWrite; unknown bits are preserved.
	group         *Group
}

// AddItems adds items to this group.
// AddItems returns one entry per requested ItemID. Item.Error carries per-item
// failure; successful entries are retained even if a later RPC batch fails.
// AccessRights describes server-advertised capabilities, not an authorization
// guarantee. Read and Write responses determine whether an operation succeeds.
func (g *Group) AddItems(ctx context.Context, itemIDs []string) ([]*Item, error) {
	ctx, done := g.server.operationContext(ctx)
	defer done()
	if err := g.server.operationError(ctx); err != nil {
		return nil, fmt.Errorf("opcda: add items to group %q: %w", g.name, err)
	}
	items, err := g.server.conn.addItems(ctx, g.id, itemIDs)
	for _, it := range items {
		if it == nil || it.Error != nil {
			continue
		}
		it.group = g
	}
	if err != nil {
		return items, fmt.Errorf("opcda: add items to group %q: %w", g.name, err)
	}
	return items, nil
}

// RevisedUpdateRate returns the server-accepted sampling/cache update period.
func (g *Group) RevisedUpdateRate() time.Duration {
	return time.Duration(g.updateRateMs) * time.Millisecond
}

// Read performs a synchronous read from source on all items in the group.
// Results follow registration order. Like ReadItems, it preserves observations
// from completed batches alongside a later operation error.
func (g *Group) Read(ctx context.Context, source ReadSource) ([]ReadResult, error) {
	ctx, done := g.server.operationContext(ctx)
	defer done()
	if err := g.server.operationError(ctx); err != nil {
		return nil, fmt.Errorf("opcda: read group %q: %w", g.name, err)
	}
	if err := source.validate(); err != nil {
		return nil, fmt.Errorf("opcda: read group %q: %w", g.name, err)
	}
	results, err := g.server.conn.readGroup(ctx, g.id, source == SourceCache)
	if err != nil {
		return results, fmt.Errorf("opcda: read group %q: %w", g.name, err)
	}
	return results, nil
}

// ReadItems performs a synchronous read from source on specific items.
// If an operation fails, it returns only observed results, in request order,
// alongside the error. Registered items in uncompleted batches are omitted.
func (g *Group) ReadItems(
	ctx context.Context,
	itemIDs []string,
	source ReadSource,
) ([]ReadResult, error) {
	ctx, done := g.server.operationContext(ctx)
	defer done()
	if err := g.server.operationError(ctx); err != nil {
		return nil, fmt.Errorf("opcda: read items from group %q: %w", g.name, err)
	}
	if err := source.validate(); err != nil {
		return nil, fmt.Errorf("opcda: read items from group %q: %w", g.name, err)
	}
	results, err := g.server.conn.read(ctx, g.id, itemIDs, source == SourceCache)
	if err != nil {
		return results, fmt.Errorf("opcda: read items from group %q: %w", g.name, err)
	}
	return results, nil
}

// Write writes values to items in this group.
// The returned map contains every requested ItemID: nil means acknowledged;
// a non-nil value describes that item's failure. Always inspect the map, even
// when the overall error is nil. An overall error stops the operation but keeps
// earlier outcomes. errors.Is identifies ErrWriteNotAttempted for unsent items
// and ErrWriteOutcomeUnknown for writes whose outcome could not be confirmed.
// Writes are never automatically retried.
func (g *Group) Write(ctx context.Context, values map[string]any) (map[string]error, error) {
	ctx, done := g.server.operationContext(ctx)
	defer done()
	if err := g.server.operationError(ctx); err != nil {
		results := unattemptedWrites(values, err)
		return results, fmt.Errorf("opcda: write to group %q: %w", g.name, err)
	}
	results, err := g.server.conn.write(ctx, g.id, values)
	if err != nil {
		return results, fmt.Errorf("opcda: write to group %q: %w", g.name, err)
	}
	return results, nil
}

// SetActive activates or deactivates the group without changing its update rate
// or deadband.
func (g *Group) SetActive(ctx context.Context, active bool) error {
	ctx, done := g.server.operationContext(ctx)
	defer done()
	if err := g.server.operationError(ctx); err != nil {
		return fmt.Errorf("opcda: set group %q active=%v: %w", g.name, active, err)
	}
	if err := g.server.conn.setGroupActive(ctx, g.id, active); err != nil {
		return fmt.Errorf("opcda: set group %q active=%v: %w", g.name, active, err)
	}
	return nil
}

// Remove removes the group from the server.
func (g *Group) Remove(ctx context.Context) error {
	ctx, done := g.server.operationContext(ctx)
	defer done()
	if err := g.server.operationError(ctx); err != nil {
		return fmt.Errorf("opcda: remove group %q: %w", g.name, err)
	}
	if err := g.server.conn.removeGroup(ctx, g.id); err != nil {
		return fmt.Errorf("opcda: remove group %q: %w", g.name, err)
	}
	return nil
}

// RemoveItems unregisters items without removing the group or closing its session.
// Results contain one entry per distinct ItemID; nil means removed or already
// unregistered. Per-item failures keep their registrations. On an operation error,
// earlier successful removals remain visible, but unconfirmed registrations are
// retained: close the group/session before reuse because remote state is uncertain.
func (g *Group) RemoveItems(ctx context.Context, itemIDs []string) (map[string]error, error) {
	ctx, done := g.server.operationContext(ctx)
	defer done()
	if err := g.server.operationError(ctx); err != nil {
		results := removalErrors(itemIDs, err)
		return results, fmt.Errorf("opcda: remove items from group %q: %w", g.name, err)
	}
	results, err := g.server.conn.removeItems(ctx, g.id, itemIDs)
	if err != nil {
		return results, fmt.Errorf("opcda: remove items from group %q: %w", g.name, err)
	}
	return results, nil
}
