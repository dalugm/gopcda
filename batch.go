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

func setItemErrors(dst map[string]error, ids []string, err error) {
	for _, id := range ids {
		dst[id] = err
	}
}

func (c *dcomConn) addItems(ctx context.Context, groupID int, ids []string) ([]Item, error) {
	g, err := c.acquireGroup(ctx, groupID)
	if err != nil {
		return nil, err
	}
	defer g.release()
	out := make([]Item, len(ids))
	pending := []string{}
	positions := map[string][]int{}
	for i, id := range ids {
		out[i].ItemID = id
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
	fail := func(remaining []string, err error) ([]Item, error) {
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
				rights:    AccessRights(item.AccessRights),
				canonical: VariantType(item.CanonicalDataType),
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
	item.ClientHandle = v.client
	item.ServerHandle = v.handle
	item.CanonicalType = v.canonical
	item.AccessRights = v.rights
}

func (c *dcomConn) readItems(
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

func (c *dcomConn) readAll(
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
	handles := make([]uint32, 0, len(ids))
	for i, id := range ids {
		if v, ok := g.items[id]; ok {
			handles = append(handles, v.handle)
		} else {
			out[i] = ReadResult{ItemID: id, Error: ErrItemNotRegistered}
		}
	}
	// Handles follow request order. Beyond the last decoded handle, only
	// unregistered IDs have a result to preserve on failure.
	next := 0
	partialResults := func() []ReadResult {
		partial := out[:next]
		for _, result := range out[next:] {
			if result.Error != nil {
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
		for i, code := range r.errors {
			for out[next].Error != nil {
				next++
			}
			out[next] = r.result(i, ids[next])
			next++
			if len(r.states) == 0 && code >= 0 {
				missing = true
			}
		}
		if missing {
			return partialResults(), errors.New("read: missing result arrays")
		}
	}
	return out, nil
}

func (c *dcomConn) writeItems(
	ctx context.Context,
	groupID int,
	requests []WriteRequest,
) ([]WriteResult, error) {
	g, err := c.acquireGroup(ctx, groupID)
	if err != nil {
		return unattemptedWrites(requests, err), err
	}
	defer g.release()
	// Count the entire request before dispatch so duplicates cannot cross RPCs.
	counts := make(map[string]int, len(requests))
	for _, req := range requests {
		counts[req.ItemID]++
	}
	result := make([]WriteResult, len(requests))
	positions := make([]int, 0, len(requests))
	handles := make([]uint32, 0, len(requests))
	variants := make([]*oaut.Variant, 0, len(requests))
	for i, req := range requests {
		result[i] = WriteResult{ItemID: req.ItemID, Error: ErrWriteNotAttempted}
		if counts[req.ItemID] > 1 {
			result[i].Error = fmt.Errorf(
				"%w: duplicate ItemID %q",
				ErrWriteNotAttempted,
				req.ItemID,
			)
			continue
		}
		v, ok := g.items[req.ItemID]
		if !ok {
			result[i].Error = errors.Join(ErrWriteNotAttempted, ErrItemNotRegistered)
			continue
		}
		// The Write response decides permission, even if AddItems advertised read-only access.
		variant, err := writeVariant(req.Variant)
		if err != nil {
			result[i].Error = errors.Join(ErrWriteNotAttempted, err)
			continue
		}
		positions = append(positions, i)
		handles = append(handles, v.handle)
		variants = append(variants, variant)
	}
	for start, end := range c.itemBatches(len(positions)) {
		if err := ctx.Err(); err != nil {
			notSent := errors.Join(ErrWriteNotAttempted, err)
			for _, pos := range positions[start:] {
				result[pos].Error = notSent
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
			err = unknownWrite(err)
		} else {
			err = r.check()
		}
		if err != nil {
			for _, pos := range positions[start:end] {
				result[pos].Error = err
			}
			return result, err
		}
		for i, pos := range positions[start:end] {
			result[pos] = r.result(i, requests[pos].ItemID)
		}
	}
	return result, nil
}
