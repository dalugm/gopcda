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
	items, err := groupCall(ctx, g, false, func(c connection, id int) ([]*Item, error) {
		items, err := c.addItems(ctx, id, itemIDs)
		if reg := g.registration; reg != nil {
			reg.remember(items)
		}
		return items, err
	})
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
	if g.registration != nil {
		return time.Duration(g.registration.revised.Load()) * time.Millisecond
	}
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
	results, err := groupCall(ctx, g, false, func(c connection, id int) ([]ReadResult, error) {
		if reg := g.registration; reg != nil {
			return reg.read(ctx, c, reg.ids, source == SourceCache)
		}
		return c.readGroup(ctx, id, source == SourceCache)
	})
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
	results, err := groupCall(ctx, g, false, func(c connection, id int) ([]ReadResult, error) {
		if reg := g.registration; reg != nil {
			return reg.read(ctx, c, itemIDs, source == SourceCache)
		}
		return c.read(ctx, id, itemIDs, source == SourceCache)
	})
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
	ctx, done := g.server.operationContext(ctx)
	defer done()
	if err := g.server.operationError(ctx); err != nil {
		results := unattemptedWrites(values, err)
		return results, fmt.Errorf("opcda: write to group %q: %w", g.name, err)
	}
	results, err := groupCall(
		ctx,
		g,
		false,
		func(c connection, id int) (map[string]ItemWriteResult, error) {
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
		},
	)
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
	ctx, done := g.server.operationContext(ctx)
	defer done()
	if err := g.server.operationError(ctx); err != nil {
		return fmt.Errorf("opcda: set group %q active=%v: %w", g.name, active, err)
	}
	_, err := groupCall(ctx, g, false, func(c connection, id int) (struct{}, error) {
		err := c.setGroupActive(ctx, id, active)
		if err == nil && g.registration != nil {
			g.registration.active = active
		}
		return struct{}{}, err
	})
	if err != nil {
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
	_, err := groupCall(ctx, g, true, func(c connection, id int) (struct{}, error) {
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
	})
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
	ctx, done := g.server.operationContext(ctx)
	defer done()
	if err := g.server.operationError(ctx); err != nil {
		results := removalErrors(itemIDs, err)
		return results, fmt.Errorf("opcda: remove items from group %q: %w", g.name, err)
	}
	results, err := groupCall(ctx, g, false, func(c connection, id int) (map[string]error, error) {
		out, err := c.removeItems(ctx, id, itemIDs)
		if reg := g.registration; reg != nil {
			reg.forgetItems(out)
		}
		return out, err
	})
	if err != nil {
		if results == nil {
			results = removalErrors(itemIDs, err)
		}
		return results, fmt.Errorf("opcda: remove items from group %q: %w", g.name, err)
	}
	return results, nil
}
