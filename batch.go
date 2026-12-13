package opcda

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"iter"
	"math"
	"slices"

	"github.com/oiweiwei/go-msrpc/msrpc/dcom/oaut"
	itemmgt "github.com/oiweiwei/go-opcda/opc/opcda/iopcitemmgt/v0"
	syncio "github.com/oiweiwei/go-opcda/opc/opcda/iopcsyncio/v0"
)

// itemBatches yields matching ranges for the parallel ID, handle and value slices.
func (c *dcomConn) itemBatches(count int) iter.Seq2[int, int] {
	size := cmp.Or(c.cfg.BatchSize, DefaultBatchSize)
	return func(yield func(int, int) bool) {
		for start := 0; start < count; {
			end := start + min(size, count-start)
			if !yield(start, end) {
				return
			}
			start = end
		}
	}
}

func (c *dcomConn) addItems(ctx context.Context, groupID int, ids []string) ([]*Item, error) {
	g, err := c.acquireGroup(ctx, groupID)
	if err != nil {
		return nil, err
	}
	defer g.release()
	out := make([]*Item, len(ids))
	pending := []string{}
	positions := map[string][]int{}
	for i, id := range ids {
		out[i] = &Item{ItemID: id}
		if err := validateItemID(id); err != nil {
			out[i].Error = err
			continue
		}
		if v, ok := g.items[id]; ok {
			out[i].setRegistration(v)
			continue
		}
		if _, ok := positions[id]; !ok {
			pending = append(pending, id)
		}
		positions[id] = append(positions[id], i)
	}
	// Preserve concrete results from completed batches, including rejections.
	fail := func(remaining []string, err error) ([]*Item, error) {
		cause := fmt.Errorf("item not added: %w", err)
		for _, id := range remaining {
			for _, i := range positions[id] {
				if out[i].Error == nil {
					out[i].Error = cause
				}
			}
		}
		return out, err
	}
	for start, end := range c.itemBatches(len(pending)) {
		if err := ctx.Err(); err != nil {
			return fail(pending[start:], err)
		}
		chunk := pending[start:end]
		clients := make([]uint32, len(chunk))
		for i := range chunk {
			if g.nextClientHandle == math.MaxUint32 {
				return fail(pending[start:], errors.New("client handle range exhausted"))
			}
			g.nextClientHandle++
			clients[i] = g.nextClientHandle
		}
		r := &batchAddResponse{count: len(chunk)}
		if err := invokePersistent(
			ctx,
			g.itemConn, g.itemIPID,
			&opcOp{
				rpcMethod: &itemmgt.AddItemsRequest{},
				req:       &batchAddRequest{ids: chunk, clients: clients},
				resp:      r,
			},
		); err != nil {
			return fail(pending[start:], err)
		}
		if err := checkBatchResults(
			"AddItems",
			r.count,
			len(r.items),
			r.errors,
			r.hresult,
		); err != nil {
			return fail(pending[start:], err)
		}
		missing := false
		for i, id := range chunk {
			if r.errors[i] < 0 {
				for _, j := range positions[id] {
					out[j].Error = hresultError("AddItems", id, r.errors[i])
				}
				continue
			}
			if len(r.items) == 0 {
				missing = true
				continue
			}
			item := r.items[i]
			v := registeredItem{
				handle:    item.Server,
				client:    clients[i],
				rights:    item.AccessRights,
				canonical: item.CanonicalDataType,
			}
			g.items[id] = v
			g.orderedIDs = nil
			for _, j := range positions[id] {
				out[j].setRegistration(v)
			}
		}
		if missing {
			return fail(pending[start:], errors.New("AddItems: missing result arrays"))
		}
	}
	return out, nil
}

func (item *Item) setRegistration(v registeredItem) {
	item.ClientHandle = int(v.client)
	item.ServerHandle = int(v.handle)
	item.CanonicalType = v.canonical
	item.AccessRights = v.rights
}

func (c *dcomConn) read(
	ctx context.Context,
	groupID int,
	ids []string,
	cache bool,
) ([]ReadResult, error) {
	g, err := c.acquireGroup(ctx, groupID)
	if err != nil {
		return nil, err
	}
	defer g.release()
	return c.readLocked(ctx, g, ids, cache)
}

func (c *dcomConn) readGroup(
	ctx context.Context,
	groupID int,
	cache bool,
) ([]ReadResult, error) {
	g, err := c.acquireGroup(ctx, groupID)
	if err != nil {
		return nil, err
	}
	defer g.release()
	if g.orderedIDs == nil {
		g.orderedIDs = make([]string, 0, len(g.items))
		for id := range g.items {
			g.orderedIDs = append(g.orderedIDs, id)
		}
		slices.SortFunc(g.orderedIDs, func(a, b string) int {
			return cmp.Compare(g.items[a].client, g.items[b].client)
		})
	}
	return c.readLocked(ctx, g, g.orderedIDs, cache)
}

// readLocked requires the caller to hold the group gate through the last RPC.
func (c *dcomConn) readLocked(
	ctx context.Context,
	g *persistentGroup,
	ids []string,
	cache bool,
) ([]ReadResult, error) {
	out := make([]ReadResult, len(ids))
	observed := make([]bool, len(ids))
	positions := make([]int, 0, len(ids))
	handles := make([]uint32, 0, len(ids))
	for i, id := range ids {
		if v, ok := g.items[id]; ok {
			positions = append(positions, i)
			handles = append(handles, v.handle)
		} else {
			out[i] = ReadResult{ItemID: id, Error: ErrItemNotRegistered}
			observed[i] = true
		}
	}
	partialResults := func() []ReadResult {
		partial := out[:0]
		for i, result := range out {
			if observed[i] {
				partial = append(partial, result)
			}
		}
		return partial
	}
	for start, end := range c.itemBatches(len(handles)) {
		if err := ctx.Err(); err != nil {
			return partialResults(), err
		}
		r := &batchReadResponse{count: end - start}
		if err := invokePersistent(
			ctx,
			g.syncConn, g.syncIPID,
			newOPCOp(readRequest(handles[start:end], cache), r),
		); err != nil {
			return partialResults(), err
		}
		if err := r.check(); err != nil {
			return partialResults(), err
		}
		missing := false
		for i, pos := range positions[start:end] {
			out[pos] = r.result(i, ids[pos])
			observed[pos] = true
			if len(r.states) == 0 && r.errors[i] >= 0 {
				missing = true
			}
		}
		if missing {
			return partialResults(), errors.New("Read: missing result arrays")
		}
	}
	return out, nil
}

func (c *dcomConn) write(
	ctx context.Context,
	groupID int,
	values map[string]any,
) (map[string]ItemWriteResult, error) {
	g, err := c.acquireGroup(ctx, groupID)
	if err != nil {
		return unattemptedWrites(values, err), err
	}
	defer g.release()
	ids := make([]string, 0, len(values))
	for id := range values {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	result := make(map[string]ItemWriteResult, len(values))
	known := []string{}
	handles := []uint32{}
	variants := []*oaut.Variant{}
	for _, id := range ids {
		v, ok := g.items[id]
		if !ok {
			result[id] = ItemWriteResult{
				Error: errors.Join(ErrWriteNotAttempted, ErrItemNotRegistered),
			}
			continue
		}
		// AddItems access rights are hints; the Write response decides permission.
		variant, err := writeVariant(values[id])
		if err != nil {
			result[id] = ItemWriteResult{Error: errors.Join(ErrWriteNotAttempted, err)}
			continue
		}
		known = append(known, id)
		handles = append(handles, v.handle)
		variants = append(variants, variant)
		result[id] = ItemWriteResult{Error: ErrWriteNotAttempted}
	}
	for start, end := range c.itemBatches(len(known)) {
		if err := ctx.Err(); err != nil {
			notSent := errors.Join(ErrWriteNotAttempted, err)
			for _, id := range known[start:] {
				result[id] = ItemWriteResult{Error: notSent}
			}
			return result, err
		}
		r := &batchWriteResponse{count: end - start}
		err := invokePersistent(
			ctx,
			g.syncConn, g.syncIPID,
			&opcOp{
				rpcMethod: &syncio.WriteRequest{},
				req: &batchWriteRequest{
					handles: handles[start:end],
					values:  variants[start:end],
				},
				resp: r,
			},
		)
		if err != nil {
			for _, id := range known[start:end] {
				result[id] = ItemWriteResult{Error: unknownWrite(err)}
			}
			return result, unknownWrite(err)
		}
		if r.hresult < 0 {
			err = hresultError("Write", "", r.hresult)
			for _, id := range known[start:end] {
				result[id] = ItemWriteResult{Error: err}
			}
			return result, err
		}
		if len(r.errors) != end-start {
			err = unknownWrite(errors.New("Write: missing item results"))
			for _, id := range known[start:end] {
				result[id] = ItemWriteResult{Error: err}
			}
			return result, err
		}
		for i, id := range known[start:end] {
			if r.errors[i] < 0 {
				result[id] = ItemWriteResult{Error: hresultError("Write", id, r.errors[i])}
			} else {
				result[id] = ItemWriteResult{Status: WriteStatus(r.errors[i])}
			}
		}
	}
	return result, nil
}
