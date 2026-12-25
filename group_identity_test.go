package opcda

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"testing"
	"testing/synctest"

	"github.com/oiweiwei/go-msrpc/dcerpc"
	iopcserver "github.com/oiweiwei/go-opcda/opc/opcda/iopcserver/v0"
)

type groupRemovalRecorder struct {
	batchConn
	handles []uint32
	fail    bool
}

func (c *groupRemovalRecorder) Invoke(
	ctx context.Context,
	op dcerpc.Operation,
	opts ...dcerpc.CallOption,
) error {
	if req, ok := op.(*opcOp).req.(*iopcserver.RemoveGroupRequest); ok {
		c.handles = append(c.handles, req.ServerGroup)
		if c.fail {
			return io.ErrUnexpectedEOF
		}
	}
	return c.batchConn.Invoke(ctx, op, opts...)
}

func registerTestGroup(t *testing.T, s *Server, handle int) (*Group, *batchConn) {
	t.Helper()
	p := newPersistentGroup()
	p.handle = handle
	wire := &batchConn{}
	p.itemConn, p.syncConn, p.stateConn = wire, wire, wire
	p.items["A"] = registeredItem{handle: 42, client: 1, rights: 3}
	g, err := s.conn.(*dcomConn).registerGroup(p)
	if err != nil {
		t.Fatal(err)
	}
	g.server = s
	return g, wire
}

func TestRemovedGroupRejectsOperationsAfterServerHandleReuse(t *testing.T) {
	serverWire := &groupRemovalRecorder{}
	c := &dcomConn{serverConn: serverWire}
	s := &Server{ctx: t.Context(), conn: c}
	old, _ := registerTestGroup(t, s, 73)
	copyOfOld := *old
	if err := old.Remove(t.Context()); err != nil {
		t.Fatal(err)
	}
	replacement, wire := registerTestGroup(t, s, 73)
	for name, call := range map[string]func() error{
		"add":  func() error { _, err := old.AddItems(t.Context(), []string{"B"}); return err },
		"read": func() error { _, err := old.ReadAll(t.Context(), SourceCache); return err },
		"read subset": func() error {
			_, err := old.ReadItems(t.Context(), []string{"A"}, SourceDevice)
			return err
		},
		"write copied group": func() error {
			out, err := copyOfOld.WriteItems(t.Context(), []WriteRequest{{ItemID: "A", Variant: Variant{Type: VTR4, Value: float32(7)}}})
			if !errors.Is(out[0].Error, ErrWriteNotAttempted) || !errors.Is(out[0].Error, ErrGroupClosed) {
				return fmt.Errorf("removed group lost the unsent write outcome: %v", out)
			}
			return err
		},
		"set active": func() error { return old.SetActive(t.Context(), false) },
		"remove items": func() error {
			out, err := old.RemoveItems(t.Context(), []string{"A"})
			if !errors.Is(out["A"], ErrGroupClosed) {
				return fmt.Errorf("removed group lost the per-item failure: %v", out)
			}
			return err
		},
		"remove group": func() error { return old.Remove(t.Context()) },
	} {
		t.Run(name, func(t *testing.T) {
			if err := call(); !errors.Is(err, ErrGroupClosed) {
				t.Fatalf("removed group accessed its replacement: %v", err)
			}
		})
	}
	if wire.calls.Load() != 0 || !slices.Equal(serverWire.handles, []uint32{73}) {
		t.Fatalf(
			"stale group sent RPCs: calls=%d removals=%v",
			wire.calls.Load(),
			serverWire.handles,
		)
	}
	values, err := replacement.ReadAll(t.Context(), SourceCache)
	if err != nil || len(values) != 1 ||
		values[0].Variant != (Variant{Type: VTR4, Value: float32(42)}) {
		t.Fatalf("replacement group is unusable: %v %v", values, err)
	}
	if err := replacement.Remove(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(serverWire.handles, []uint32{73, 73}) {
		t.Fatalf("local group identity leaked into the wire handle: %v", serverWire.handles)
	}
}

func TestCloseDoesNotReplayStaleRemovalAgainstReusedServerHandle(t *testing.T) {
	serverWire := &groupRemovalRecorder{fail: true}
	c := &dcomConn{serverConn: serverWire}
	s := &Server{ctx: t.Context(), conn: c}
	old, _ := registerTestGroup(t, s, 73)
	if err := old.Remove(t.Context()); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal(err)
	}
	// The server removed the old group, but its response was lost. A later
	// group can therefore have that handle despite the pending local cleanup.
	serverWire.fail = false
	_, _ = registerTestGroup(t, s, 73)
	if err := c.closeContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(serverWire.handles, []uint32{73, 73}) || len(c.pendingRemovals) != 0 {
		t.Fatalf(
			"stale removal was replayed: handles=%v pending=%v",
			serverWire.handles,
			c.pendingRemovals,
		)
	}
}

func TestGroupMarkedForDeletionIsNotRemovedAgain(t *testing.T) {
	wire := &outcomeBatchConn{
		batchConn: &batchConn{},
		afterInvoke: func(op dcerpc.Operation, _ int32) error {
			op.(*opcOp).resp.(*iopcserver.RemoveGroupResponse).Return = opcSInUse
			return nil
		},
	}
	c := &dcomConn{serverConn: wire}
	s := &Server{ctx: t.Context(), conn: c}
	group, _ := registerTestGroup(t, s, 73)
	if err := group.Remove(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := c.closeContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := wire.calls.Load(); got != 1 {
		t.Fatalf("RemoveGroup calls = %d, want 1", got)
	}
}

func TestQueuedRemovalForReusedHandle(t *testing.T) {
	for _, tt := range []struct {
		name     string
		old, new error
		wantRPCs int32
	}{
		{"old failure, new success", io.ErrUnexpectedEOF, nil, 2},
		{"old success, new failure", nil, io.ErrUnexpectedEOF, 3},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				entered, resume := make(chan struct{}), make(chan struct{})
				wire := &outcomeBatchConn{
					batchConn: &batchConn{},
					afterInvoke: func(_ dcerpc.Operation, call int32) error {
						switch call {
						case 1:
							close(entered)
							<-resume
							return tt.old
						case 2:
							return tt.new
						default:
							return nil
						}
					},
				}
				c := &dcomConn{serverConn: wire}
				done := make(chan error, 1)
				go func() { done <- c.removeRemoteGroup(t.Context(), 73) }()
				<-entered
				next := make(chan error, 1)
				go func() { next <- c.removeRemoteGroup(t.Context(), 73) }()
				synctest.Wait()
				if calls := wire.calls.Load(); calls != 1 {
					t.Errorf("overlapping server calls: %d", calls)
				}
				close(resume)
				err := <-next
				if oldErr := <-done; !errors.Is(oldErr, tt.old) || !errors.Is(err, tt.new) {
					t.Fatalf("old removal = %v, new removal = %v", oldErr, err)
				}
				if err := c.closeContext(
					t.Context(),
				); err != nil ||
					wire.calls.Load() != tt.wantRPCs {
					t.Fatalf(
						"close = %v, removal calls = %d, want %d",
						err,
						wire.calls.Load(),
						tt.wantRPCs,
					)
				}
			})
		})
	}
}
