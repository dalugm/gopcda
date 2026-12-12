package opcda

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Group represents an OPC DA group.
type Group struct {
	server       *Server
	name         string
	updateRateMs uint32
	id           int // Session-local identity; never reused for another group.
	registration *groupRegistration
}

// Access rights reported by an OPC DA server. Combine these bits to describe
// an item that supports both reading and writing.
const (
	AccessRead  uint32 = 0x01
	AccessWrite uint32 = 0x02
)

// Item represents an OPC DA item within a group. Handles and metadata are valid
// only when Error is nil. Metadata reflects the successful AddItems response;
// repeated registration returns the cached metadata for the current session.
// After automatic reconnection, call AddItems to obtain the new handles.
type Item struct {
	Error         error `json:"-"` // Per-item AddItems failure.
	ItemID        string
	ClientHandle  int
	ServerHandle  int
	CanonicalType uint16 // Server-declared VARTYPE; use the VT constants to interpret it.
	AccessRights  uint32 // Server-declared bitmask of AccessRead and AccessWrite; unknown bits are preserved.
}

// AddItems adds items to this group.
// AddItems returns one entry per requested ItemID in order, including duplicates
// and requests canceled before dispatch. Item.Error carries per-item failure.
// Completed batches retain their results if a later batch fails.
// For pending items, Item.Error wraps the operation error's underlying cause.
// AccessRights describes server-advertised capabilities, not an authorization
// guarantee. Read and Write responses determine whether an operation succeeds.
func (g *Group) AddItems(ctx context.Context, itemIDs []string) ([]*Item, error) {
	add := func(ctx context.Context, c connection, id int) ([]*Item, error) {
		items, err := c.addItems(ctx, id, itemIDs)
		if reg := g.registration; reg != nil {
			reg.remember(items)
		}
		return items, err
	}
	items, err := groupCall(ctx, g, false, add)
	if err != nil {
		if items == nil {
			items = make([]*Item, len(itemIDs))
			for i, id := range itemIDs {
				items[i] = &Item{ItemID: id, Error: err}
			}
		}
		return items, fmt.Errorf("opcda: add items to group %q: %w", g.name, err)
	}
	return items, nil
}

// RevisedUpdateRate returns the server-accepted sampling/cache update period.
func (g *Group) RevisedUpdateRate() time.Duration {
	if g.registration != nil {
		return time.Duration(g.registration.revised.Load()) * time.Millisecond
	}
	return time.Duration(g.updateRateMs) * time.Millisecond
}

// Read performs a synchronous read from source on all items in the group.
// Results follow registration order. Like ReadItems, it preserves observations
// from completed batches alongside a later operation error.
func (g *Group) Read(ctx context.Context, source ReadSource) ([]ReadResult, error) {
	if err := source.validate(); err != nil {
		err = g.server.operationError(ctx, err)
		return nil, fmt.Errorf("opcda: read group %q: %w", g.name, err)
	}
	read := func(ctx context.Context, c connection, id int) ([]ReadResult, error) {
		if reg := g.registration; reg != nil {
			return reg.read(ctx, c, reg.ids, source == SourceCache)
		}
		return c.readGroup(ctx, id, source == SourceCache)
	}
	results, err := groupCall(ctx, g, false, read)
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
	if err := source.validate(); err != nil {
		err = g.server.operationError(ctx, err)
		return nil, fmt.Errorf("opcda: read items from group %q: %w", g.name, err)
	}
	read := func(ctx context.Context, c connection, id int) ([]ReadResult, error) {
		if reg := g.registration; reg != nil {
			return reg.read(ctx, c, itemIDs, source == SourceCache)
		}
		return c.read(ctx, id, itemIDs, source == SourceCache)
	}
	results, err := groupCall(ctx, g, false, read)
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
// Use WriteWithResults to inspect the server's per-item success codes.
func (g *Group) Write(ctx context.Context, values map[string]any) (map[string]error, error) {
	results, err := g.WriteWithResults(ctx, values)
	out := make(map[string]error, len(results))
	for id, result := range results {
		out[id] = result.Error
	}
	return out, err
}

// WriteWithResults performs the same write as Write and retains the per-item
// success status, including WriteClamped. Completed batches keep their results
// even if a later batch fails.
func (g *Group) WriteWithResults(
	ctx context.Context,
	values map[string]any,
) (map[string]ItemWriteResult, error) {
	write := func(ctx context.Context, c connection, id int) (map[string]ItemWriteResult, error) {
		out, err := c.write(ctx, id, values)
		if reg := g.registration; reg != nil {
			for id, outcome := range out {
				if cause := reg.items[id]; cause != nil &&
					errors.Is(outcome.Error, ErrItemNotRegistered) {
					outcome.Error = errors.Join(outcome.Error, cause)
					out[id] = outcome
				}
			}
		}
		return out, err
	}
	results, err := groupCall(ctx, g, false, write)
	if err != nil {
		if results == nil {
			results = unattemptedWrites(values, err)
		}
		return results, fmt.Errorf("opcda: write to group %q: %w", g.name, err)
	}
	return results, nil
}

// SetActive activates or deactivates the group without changing its update rate
// or deadband.
func (g *Group) SetActive(ctx context.Context, active bool) error {
	setActive := func(ctx context.Context, c connection, id int) (struct{}, error) {
		err := c.setGroupActive(ctx, id, active)
		if err == nil && g.registration != nil {
			g.registration.active = active
		}
		return struct{}{}, err
	}
	_, err := groupCall(ctx, g, false, setActive)
	if err != nil {
		return fmt.Errorf("opcda: set group %q active=%v: %w", g.name, active, err)
	}
	return nil
}

// Remove removes the group from the server.
func (g *Group) Remove(ctx context.Context) error {
	remove := func(ctx context.Context, c connection, id int) (struct{}, error) {
		if err := ctx.Err(); err != nil {
			return struct{}{}, err
		}
		var err error
		removed := true
		if id >= 0 {
			removed, err = c.removeGroup(ctx, id)
		}
		if reg := g.registration; reg != nil && removed {
			g.server.recovery.forget(reg)
		}
		return struct{}{}, err
	}
	_, err := groupCall(ctx, g, true, remove)
	if err != nil {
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
	remove := func(ctx context.Context, c connection, id int) (map[string]error, error) {
		out, err := c.removeItems(ctx, id, itemIDs)
		if reg := g.registration; reg != nil {
			reg.forgetItems(out)
		}
		return out, err
	}
	results, err := groupCall(ctx, g, false, remove)
	if err != nil {
		if results == nil {
			results = removalErrors(itemIDs, err)
		}
		return results, fmt.Errorf("opcda: remove items from group %q: %w", g.name, err)
	}
	return results, nil
}
