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
	updateRateMS uint32
	id           int // Session-local identity; never reused for another group.
	registration *groupRegistration
}

// AccessRights is the server-advertised access mask for an item. It preserves
// unknown bits. The server decides whether to allow each operation.
type AccessRights uint32

// The server can advertise read and write access independently.
const (
	AccessRead  AccessRights = 0x01
	AccessWrite AccessRights = 0x02
)

// CanRead reports whether the server advertises read access.
func (r AccessRights) CanRead() bool { return r&AccessRead != 0 }

// CanWrite reports whether the server advertises write access.
func (r AccessRights) CanWrite() bool { return r&AccessWrite != 0 }

// Item represents an OPC DA item within a group. Handles and metadata are valid
// only when Error is nil. Metadata reflects the successful AddItems response;
// repeated registration returns the cached metadata for the current session.
// After automatic reconnection, call AddItems to obtain the new handles.
type Item struct {
	Error         error `json:"-"` // Per-item AddItems failure.
	ItemID        string
	ClientHandle  uint32
	ServerHandle  uint32
	CanonicalType VariantType // Server-declared VARTYPE at registration.
	AccessRights  AccessRights
}

// AddItems registers items and returns a snapshot for each requested ItemID
// in input order, including duplicates and requests canceled before dispatch.
// Item.Error carries per-item failure.
// Completed batches retain their results if a later batch fails.
// For pending items, Item.Error wraps the operation error's underlying cause.
// AccessRights describes server-advertised capabilities, not an authorization
// guarantee. The server decides access on each read or write.
func (g *Group) AddItems(ctx context.Context, itemIDs []string) ([]Item, error) {
	add := func(ctx context.Context, c connection, id int) ([]Item, error) {
		items, err := c.addItems(ctx, id, itemIDs)
		if reg := g.registration; reg != nil {
			reg.remember(items)
		}
		return items, err
	}
	items, err := groupCall(ctx, g, false, add)
	if err != nil {
		if items == nil {
			items = make([]Item, len(itemIDs))
			for i, id := range itemIDs {
				items[i] = Item{ItemID: id, Error: err}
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
	return time.Duration(g.updateRateMS) * time.Millisecond
}

// ReadAll synchronously reads all registered items from source.
// Results follow registration order. Like ReadItems, it preserves observations
// from completed batches alongside a later operation error.
func (g *Group) ReadAll(ctx context.Context, source ReadSource) ([]ReadResult, error) {
	if err := source.validate(); err != nil {
		err = g.server.operationError(ctx, err)
		return nil, fmt.Errorf("opcda: read group %q: %w", g.name, err)
	}
	read := func(ctx context.Context, c connection, id int) ([]ReadResult, error) {
		if reg := g.registration; reg != nil {
			return reg.readItems(ctx, c, reg.ids, source == SourceCache)
		}
		return c.readAll(ctx, id, source == SourceCache)
	}
	results, err := groupCall(ctx, g, false, read)
	if err != nil {
		return results, fmt.Errorf("opcda: read group %q: %w", g.name, err)
	}
	return results, nil
}

// ReadItems performs a synchronous read from source on specific items.
// Empty or nil itemIDs request no items. Use ReadAll to read the entire group.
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
			return reg.readItems(ctx, c, itemIDs, source == SourceCache)
		}
		return c.readItems(ctx, id, itemIDs, source == SourceCache)
	}
	results, err := groupCall(ctx, g, false, read)
	if err != nil {
		return results, fmt.Errorf("opcda: read items from group %q: %w", g.name, err)
	}
	return results, nil
}

// WriteItems synchronously writes explicit Variants to registered items.
// It returns one result per request in input order, even on failure. An empty
// slice writes nothing. If an ItemID occurs more than once, every occurrence
// is rejected locally and other valid requests proceed. Check each result's
// Error before using its Status, even when the operation error is nil.
//
// Use errors.Is on the item error to identify ErrWriteNotAttempted for unsent
// items and ErrWriteOutcomeUnknown for unconfirmed writes. Writes are never
// automatically retried.
func (g *Group) WriteItems(
	ctx context.Context,
	requests []WriteRequest,
) ([]WriteResult, error) {
	write := func(ctx context.Context, c connection, id int) ([]WriteResult, error) {
		out, err := c.writeItems(ctx, id, requests)
		if reg := g.registration; reg != nil {
			for i := range out {
				result := &out[i]
				result.Error = reg.itemError(result.ItemID, result.Error)
			}
		}
		return out, err
	}
	results, err := groupCall(ctx, g, false, write)
	if err != nil {
		if results == nil {
			results = unattemptedWrites(requests, err)
		}
		return results, fmt.Errorf("opcda: write items to group %q: %w", g.name, err)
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
