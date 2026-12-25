package opcda

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
)

// ids preserves registration order, including items rejected on a replacement
// server. items maps each desired ItemID to its latest registration error.
type groupRegistration struct {
	gate            callGate
	name            string
	rate            int64
	deadband        float32
	active, removed bool
	id              int
	revised         atomic.Uint32
	restoredRate    uint32 // published only when the replacement session is ready
	ids             []string
	items           map[string]error
	restoreErr      error
}

// A caller may keep a Group after teardown. Drop the state needed
// only while its registrations can still be restored.
func (g *groupRegistration) discardRestoreState() {
	g.ids = nil
	g.items = nil
	g.restoreErr = nil
}

func (g *groupRegistration) restore(ctx context.Context, c connection) error {
	group, err := c.addGroup(ctx, g.name, g.rate, g.deadband)
	g.restoreErr = err
	g.id = -1
	if err == nil {
		g.id = group.id
		g.restoredRate = group.updateRateMS
		if !g.active {
			err = c.setGroupActive(ctx, g.id, false)
			g.restoreErr = err
		}
	}
	if err != nil {
		if restoreTransportFailure(err) {
			return err
		}
		return nil
	}
	if len(g.ids) == 0 {
		return nil
	}
	items, err := c.addItems(ctx, g.id, g.ids)
	if err != nil && restoreTransportFailure(err) {
		return err
	}
	// A failure before batching may return no items. Otherwise AddItems
	// already associates each error with the affected registrations.
	if err != nil {
		setItemErrors(g.items, g.ids, err)
	}
	for _, item := range items {
		g.items[item.ItemID] = item.Error
	}
	return nil
}

// A transport failure during restoration discards the candidate. A server
// rejecting one group's interfaces or registrations can still serve others.
func restoreTransportFailure(err error) bool {
	return sessionDisconnected(err) || rpcNetworkFailure(err)
}

// Acquiring the group gate before admission preserves mutation order. Recovery
// only touches registration state after every admitted call has returned.
func groupCall[T any](
	ctx context.Context,
	g *Group,
	removing bool,
	call func(context.Context, connection, int) (T, error),
) (T, error) {
	var zero T
	ctx, done, err := g.server.beginOperation(ctx)
	if err != nil {
		return zero, err
	}
	defer done()
	reg := g.registration
	if reg == nil {
		return call(ctx, g.server.conn, g.id)
	}
	if err := reg.gate.acquire(ctx); err != nil {
		return zero, err
	}
	defer reg.gate.release()
	if reg.removed {
		return zero, ErrGroupClosed
	}
	return sessionCall(ctx, g.server, func(ctx context.Context, c connection) (T, error) {
		if reg.restoreErr != nil && !removing {
			return zero, reg.restoreErr
		}
		return call(ctx, c, reg.id)
	})
}

func (g *groupRegistration) remember(items []Item) {
	for _, item := range items {
		_, exists := g.items[item.ItemID]
		if !exists {
			if item.Error != nil {
				continue
			}
			g.ids = append(g.ids, item.ItemID)
		}
		g.items[item.ItemID] = item.Error
	}
}

func (g *groupRegistration) forgetItems(results map[string]error) {
	for id, err := range results {
		if err == nil {
			delete(g.items, id)
		}
	}
	g.ids = slices.DeleteFunc(g.ids, func(id string) bool { _, ok := g.items[id]; return !ok })
}

// Keep the server's registration failure alongside the local missing-item error.
func (g *groupRegistration) itemError(id string, err error) error {
	if errors.Is(err, ErrItemNotRegistered) {
		if cause := g.items[id]; cause != nil {
			return errors.Join(err, cause)
		}
	}
	return err
}

func (g *groupRegistration) readItems(
	ctx context.Context,
	c connection,
	ids []string,
	cache bool,
) ([]ReadResult, error) {
	results, err := c.readItems(ctx, g.id, ids, cache)
	for i := range results {
		v := &results[i]
		v.Error = g.itemError(v.ItemID, v.Error)
	}
	return results, err
}
