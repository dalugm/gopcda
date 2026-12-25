package opcda

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"slices"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/oiweiwei/go-msrpc/dcerpc"
	rpcerrors "github.com/oiweiwei/go-msrpc/dcerpc/errors"
	"github.com/oiweiwei/go-msrpc/midl/uuid"
	"github.com/oiweiwei/go-msrpc/msrpc/dcom"
	rem "github.com/oiweiwei/go-msrpc/msrpc/dcom/iremunknown/v0"
	"github.com/oiweiwei/go-msrpc/msrpc/erref/hresult"
	itemmgt "github.com/oiweiwei/go-opcda/opc/opcda/iopcitemmgt/v0"
	props "github.com/oiweiwei/go-opcda/opc/opcda/iopcitemproperties/v0"
)

// Use the real registration, read and write paths with new handles for each
// physical session. Only group creation, teardown and the wire are simulated.
type recoveryTestConn struct {
	*dcomConn
	wire        *recoveryRPC
	failed      chan struct{}
	names       []string
	active      bool
	closed      bool
	groupErr    error
	rejectGroup string
	beforeAdd   func(context.Context)
	closeErr    error
	statusErr   error
}

type recoveryRPC struct {
	batchConn
	reject string
	writes int
	failAt int32
}

func (w *recoveryRPC) Invoke(
	ctx context.Context,
	op dcerpc.Operation,
	opts ...dcerpc.CallOption,
) error {
	call := op.(*opcOp)
	if _, ok := call.resp.(*batchWriteResponse); ok {
		w.writes++
	}
	if w.calls.Load()+1 == w.failAt {
		return io.EOF
	}
	if err := w.batchConn.Invoke(ctx, op, opts...); err != nil {
		return err
	}
	switch r := call.resp.(type) {
	case *batchAddResponse:
		for i, id := range call.req.(*batchAddRequest).ids {
			if id == w.reject {
				r.errors[i] = -1073479673
				r.hresult = sFalse
			}
		}
	case *batchRemoveResponse:
		r.errors = make([]int32, len(call.req.(*itemmgt.RemoveItemsRequest).Server))
	}
	return nil
}

func newRecoveryTestConn(firstID int) *recoveryTestConn {
	return &recoveryTestConn{
		dcomConn: &dcomConn{nextGroupID: firstID},
		wire:     &recoveryRPC{},
		failed:   make(chan struct{}),
	}
}
func (c *recoveryTestConn) sessionFailure() <-chan struct{} { return c.failed }
func (c *recoveryTestConn) status(context.Context) (*ServerStatus, error) {
	return &ServerStatus{}, c.statusErr
}

func (c *recoveryTestConn) closeContext(
	context.Context,
) error {
	c.closed = true
	return c.closeErr
}

func (c *recoveryTestConn) addGroup(
	_ context.Context,
	name string,
	rate int64,
	deadband float32,
) (*Group, error) {
	c.names = append(c.names, name)
	if c.groupErr != nil && (c.rejectGroup == "" || c.rejectGroup == name) {
		return nil, c.groupErr
	}
	g := newPersistentGroup()
	g.rate = uint32(rate) + uint32(c.nextGroupID)
	g.nextClientHandle = uint32(c.nextGroupID)
	g.syncConn, g.itemConn = c.wire, c.wire
	return c.registerGroup(g)
}

func (c *recoveryTestConn) addItems(ctx context.Context, id int, ids []string) ([]Item, error) {
	if c.beforeAdd != nil {
		c.beforeAdd(ctx)
	}
	return c.dcomConn.addItems(ctx, id, ids)
}

func (c *recoveryTestConn) setGroupActive(_ context.Context, id int, active bool) error {
	if _, err := c.getGroup(id); err != nil {
		return err
	}
	c.active = active
	return nil
}

func (c *recoveryTestConn) removeGroup(_ context.Context, id int) (bool, error) {
	c.groupsMu.Lock()
	defer c.groupsMu.Unlock()
	delete(c.groups, id)
	return true, nil
}

func connectTestSessions(t *testing.T, auto bool, sessions ...connection) *Server {
	t.Helper()
	index := 0
	s, err := connect(
		t.Context(),
		ServerConfig{AutoReconnect: auto},
		func(ctx context.Context, _ ServerConfig) (connection, error) {
			if index == len(sessions) {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			c := sessions[index]
			index++
			return c, nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s
}

func TestReconnectRestoresGroupAndReportsIndividualFailures(t *testing.T) {
	first, second := newRecoveryTestConn(10), newRecoveryTestConn(100)
	second.wire.reject = "B"
	second.active = true
	s := connectTestSessions(t, true, first, second)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	g, err := s.AddGroup(ctx, "line", 250*time.Millisecond, 2)
	if err != nil {
		t.Fatal(err)
	}
	items, err := g.AddItems(ctx, []string{"A", "B", "remove", "A", "missing"})
	if err != nil || len(items) != 5 || items[4].Error == nil {
		t.Fatal(items, err)
	}
	previous := items[0].ServerHandle
	if out, err := g.RemoveItems(ctx, []string{"remove"}); err != nil || out["remove"] != nil {
		t.Fatal(out, err)
	}
	if err := g.SetActive(ctx, false); err != nil {
		t.Fatal(err)
	}
	discard, err := s.AddGroup(ctx, "removed", time.Second, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := discard.Remove(ctx); err != nil {
		t.Fatal(err)
	}

	first.wire.fail = io.EOF
	written, err := g.WriteItems(
		ctx,
		[]WriteRequest{{ItemID: "A", Variant: Variant{Type: VTR4, Value: float32(1)}}},
	)
	if !errors.Is(err, ErrWriteOutcomeUnknown) || !errors.Is(written[0].Error, io.EOF) {
		t.Fatal(written, err)
	}
	got, err := g.ReadAll(ctx, SourceDevice)
	if err != nil || len(got) != 2 || got[0].ItemID != "A" || got[0].Error != nil ||
		got[1].ItemID != "B" {
		t.Fatal(got, err)
	}
	hr, ok := errors.AsType[*HRESULTError](got[1].Error)
	if !ok || hr.Code != 0xc0040007 || hr.ItemID != "B" {
		t.Fatal(got[1])
	}
	if !first.closed || first.wire.writes != 1 || second.wire.writes != 0 ||
		!slices.Equal(second.names, []string{"line"}) ||
		second.active ||
		g.RevisedUpdateRate() != 350*time.Millisecond {
		t.Fatal("wrong session, group state or write replay")
	}
	if _, err := discard.ReadAll(ctx, SourceCache); !errors.Is(err, ErrGroupClosed) {
		t.Fatal(err)
	}
	subset, err := g.ReadItems(ctx, []string{"B", "A", "B"}, SourceCache)
	if err != nil || len(subset) != 3 || !errors.Is(subset[0].Error, ErrItemNotRegistered) ||
		subset[1].Error != nil ||
		!errors.Is(subset[2].Error, ErrItemNotRegistered) {
		t.Fatal(subset, err)
	}
	written, err = g.WriteItems(
		ctx,
		[]WriteRequest{{ItemID: "B", Variant: Variant{Type: VTBool, Value: true}}},
	)
	if err != nil || !errors.Is(written[0].Error, ErrWriteNotAttempted) {
		t.Fatal(written, err)
	}
	if _, ok := errors.AsType[*HRESULTError](written[0].Error); !ok {
		t.Fatal(written)
	}
	second.wire.reject = ""
	items, err = g.AddItems(ctx, []string{"A", "B"})
	if err != nil || items[0].ServerHandle == previous || items[1].Error != nil {
		t.Fatal(items, err)
	}
	got, err = g.ReadAll(ctx, SourceDevice)
	if err != nil || len(got) != 2 || got[1].Error != nil {
		t.Fatal(got, err)
	}
}

func TestReconnectIntervalAfterDialAndRestoreFailures(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		first := newRecoveryTestConn(1)
		unreachable := newRecoveryTestConn(10)
		unreachable.groupErr = &net.OpError{Op: "dial", Net: "tcp", Err: syscall.EHOSTUNREACH}
		healthy := newRecoveryTestConn(20)
		start := time.Now()
		var attempts []time.Duration
		s, err := connect(t.Context(), ServerConfig{AutoReconnect: true},
			func(context.Context, ServerConfig) (connection, error) {
				attempts = append(attempts, time.Since(start))
				switch len(attempts) {
				case 1:
					return first, nil
				case 2:
					time.Sleep(2 * time.Second)
					return nil, io.EOF
				case 3:
					time.Sleep(time.Second)
					return unreachable, nil
				default:
					return healthy, nil
				}
			})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := s.Close(); err != nil {
				t.Error(err)
			}
		})
		g, err := s.AddGroup(t.Context(), "poll", time.Second, 0)
		if err != nil {
			t.Fatal(err)
		}
		close(first.failed)
		if err := g.SetActive(t.Context(), false); err != nil {
			t.Fatal(err)
		}
		want := []time.Duration{0, 0, 7 * time.Second, 13 * time.Second}
		if !slices.Equal(attempts, want) || !unreachable.closed {
			t.Fatalf(
				"dial times = %v, want %v; failed session closed = %t",
				attempts,
				want,
				unreachable.closed,
			)
		}
	})
}

func TestCloseDuringReconnectInterval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		first := newRecoveryTestConn(1)
		attempts := 0
		s, err := connect(t.Context(), ServerConfig{AutoReconnect: true},
			func(context.Context, ServerConfig) (connection, error) {
				attempts++
				if attempts == 1 {
					return first, nil
				}
				return nil, io.EOF
			})
		if err != nil {
			t.Fatal(err)
		}
		close(first.failed)
		synctest.Wait()
		start := time.Now()
		if err := s.CloseContext(t.Context()); err != nil {
			t.Fatal(err)
		}
		if elapsed := time.Since(start); elapsed != 0 || attempts != 2 {
			t.Fatalf("Close took %v, dial attempts = %d", elapsed, attempts)
		}
	})
}

func TestReconnectWaitAndCloseDuringDial(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		first := newRecoveryTestConn(1)
		var attempts atomic.Int32
		redial := make(chan struct{})
		s, err := connect(
			t.Context(),
			ServerConfig{AutoReconnect: true},
			func(ctx context.Context, _ ServerConfig) (connection, error) {
				switch attempts.Add(1) {
				case 1:
					return first, nil
				case 2:
					return nil, io.EOF
				default:
					close(redial)
					<-ctx.Done()
					return nil, ctx.Err()
				}
			},
		)
		if err != nil {
			t.Fatal(err)
		}
		g, err := s.AddGroup(t.Context(), "poll", time.Second, 0)
		if err != nil {
			t.Fatal(err)
		}
		close(first.failed)
		<-redial
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		results, err := g.WriteItems(
			ctx,
			[]WriteRequest{{ItemID: "A", Variant: Variant{Type: VTBool, Value: true}}},
		)
		if !errors.Is(err, context.DeadlineExceeded) ||
			!errors.Is(results[0].Error, ErrWriteNotAttempted) {
			t.Fatal(results, err)
		}
		addCtx, stop := context.WithTimeout(t.Context(), time.Second)
		defer stop()
		items, err := g.AddItems(addCtx, []string{"A", "A"})
		if !errors.Is(err, context.DeadlineExceeded) || len(items) != 2 {
			t.Fatalf("registration while reconnecting: %+v, %v", items, err)
		}
		for _, item := range items {
			if item.ItemID != "A" ||
				!errors.Is(item.Error, context.DeadlineExceeded) {
				t.Fatalf("lost registration timeout: %+v", item)
			}
		}
		done := make(chan error, 3)
		go func() { _, err := s.Status(t.Context()); done <- err }()
		go func() { _, err := g.ReadAll(t.Context(), SourceCache); done <- err }()
		synctest.Wait()
		// The read holds the group gate until recovery or cancellation.
		go func() {
			results, err := g.WriteItems(
				t.Context(),
				[]WriteRequest{{ItemID: "A", Variant: Variant{Type: VTBool, Value: true}}},
			)
			if !errors.Is(results[0].Error, ErrWriteNotAttempted) {
				t.Errorf("queued write lost its outcome: %v", results)
			}
			done <- err
		}()
		synctest.Wait()
		if err := s.CloseContext(t.Context()); err != nil {
			t.Fatal(err)
		}
		for range 3 {
			if err := <-done; !errors.Is(err, context.Canceled) && !errors.Is(err, ErrClosed) {
				t.Fatal(err)
			}
		}
		if attempts.Load() != 3 || !first.closed || first.wire.writes != 0 {
			t.Fatal("unexpected retry or write")
		}
	})
}

func TestInvalidGroupDoesNotWaitForReconnect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		first := newRecoveryTestConn(1)
		s := connectTestSessions(t, true, first)
		close(first.failed)
		synctest.Wait()
		for _, tc := range []struct {
			name     string
			deadband float32
		}{
			{"bad\x00name", 0}, {"\xff", 0}, {"poll", -1}, {"poll", 101}, {"poll", float32(math.NaN())},
		} {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			group, err := s.AddGroup(ctx, tc.name, time.Second, tc.deadband)
			if group != nil || err == nil || ctx.Err() != nil {
				t.Errorf(
					"AddGroup(%q, %v) during recovery = %v, %v",
					tc.name,
					tc.deadband,
					group,
					err,
				)
			}
			cancel()
		}
	})
}

func TestTemporaryBrowseFailureKeepsSession(t *testing.T) {
	for _, cause := range []error{io.EOF, io.ErrUnexpectedEOF, net.ErrClosed, syscall.ECONNRESET, context.DeadlineExceeded} {
		t.Run(cause.Error(), func(t *testing.T) {
			first, state := newObjectCleanupServer(t, "")
			state.hasMatches = true
			state.browsePointer = groupSetupReference(t, sorfNoPing)
			copy(state.browsePointer.Data[8:], enumStringSyntaxUUID.EncodeBinary())
			state.readErr = cause
			s := connectTestSessions(t, true, first.conn, newRecoveryTestConn(2))
			if _, err := s.BrowseFlat(t.Context(), "test"); !errors.Is(err, cause) {
				t.Fatalf("browse lost its transport error: %v", err)
			}
			next, err := s.recovery.admit(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer next.calls.Done()
			if next.conn != first.conn {
				t.Fatal("a temporary enumerator failure replaced the session")
			}
		})
	}
}

func TestReconnectOnDisconnectDuringCanceledCallCleanup(t *testing.T) {
	for _, tc := range []struct {
		name      string
		cause     error
		reconnect bool
	}{
		{"cancellation alone", nil, false},
		{"temporary transport closed", net.ErrClosed, false},
		{"server disconnected", hresultError("RemRelease", "", int32(hresult.RpcEDisconnected.Code)), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first, state := newObjectCleanupServer(t, "release")
			state.cleanupErr = tc.cause
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			conn := first.conn.(*objectCleanupConnection)
			bind := conn.bind
			conn.bind = func(ctx context.Context, iid *uuid.UUID) (dcerpc.Conn, error) {
				if iid.Equals(props.ItemPropertiesSyntaxUUID) {
					cancel()
					return nil, ctx.Err()
				}
				return bind(ctx, iid)
			}
			s := connectTestSessions(t, true, conn, newRecoveryTestConn(2))
			_, err := s.ItemProperties(ctx, "A")
			if !errors.Is(err, context.Canceled) || !state.released ||
				(tc.cause != nil && !errors.Is(err, tc.cause)) {
				t.Fatalf("canceled query lost its cause or skipped cleanup: %v", err)
			}
			next, err := s.recovery.admit(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer next.calls.Done()
			if (next.conn != conn) != tc.reconnect {
				t.Fatalf("next call used the wrong session, want reconnect=%t", tc.reconnect)
			}
		})
	}
}

func TestReconnectOnlyOnSessionLoss(t *testing.T) {
	for _, auto := range []bool{false, true} {
		first := newRecoveryTestConn(1)
		s := connectTestSessions(t, auto, first)
		for _, cause := range []error{context.Canceled, context.DeadlineExceeded, ErrItemNotRegistered, hresultError("GetStatus", "", -1)} {
			first.statusErr = cause
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			_, err := s.Status(ctx)
			cancel()
			if !errors.Is(err, cause) {
				t.Fatal(err)
			}
		}
		if !auto {
			first.statusErr = io.EOF
			if _, err := s.Status(t.Context()); !errors.Is(err, io.EOF) {
				t.Fatal(err)
			}
		}
		first.statusErr = nil
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		_, err := s.Status(ctx)
		cancel()
		if err != nil || first.closed {
			t.Fatal("healthy session replaced", err)
		}
	}
}

func TestReconnectAfterPersistentRPCNetworkTimeout(t *testing.T) {
	first, next := newRecoveryTestConn(1), newRecoveryTestConn(10)
	s := connectTestSessions(t, true, first, next)
	g, err := s.AddGroup(t.Context(), "poll", time.Second, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddItems(t.Context(), []string{"A"}); err != nil {
		t.Fatal(err)
	}
	first.wire.fail = fmt.Errorf("read buffer: %w", context.DeadlineExceeded)
	results, err := g.WriteItems(
		t.Context(),
		[]WriteRequest{{ItemID: "A", Variant: Variant{Type: VTBool, Value: true}}},
	)
	if !errors.Is(err, context.DeadlineExceeded) ||
		!errors.Is(results[0].Error, ErrWriteOutcomeUnknown) {
		t.Fatalf("write = %v, %v", results, err)
	}
	values, err := g.ReadAll(t.Context(), SourceDevice)
	if err != nil || len(values) != 1 || values[0].Error != nil || !first.closed {
		t.Fatalf("read after recovery = %v, %v", values, err)
	}
	if first.wire.writes != 1 || next.wire.writes != 0 {
		t.Fatalf("writes before/after recovery = %d/%d", first.wire.writes, next.wire.writes)
	}
}

func TestReconnectOnMissingServerObject(t *testing.T) {
	code := int32(hresult.RpcEInvalidObject.Code)
	callFailure := &rem.RemoteQueryInterfaceResponse{Return: code}
	interfaceFailure := &rem.RemoteQueryInterfaceResponse{
		IIDsCount:             1,
		QueryInterfaceResults: []*dcom.RemoteQueryInterfaceResult{{HResult: code}},
	}
	for _, tt := range []struct {
		name                       string
		response                   *rem.RemoteQueryInterfaceResponse
		auto, write, wantReconnect bool
	}{
		{name: "server object", response: callFailure, auto: true, wantReconnect: true},
		{name: "recovery disabled", response: callFailure},
		{name: "temporary group object", response: callFailure, auto: true, write: true},
		{name: "individual interface", response: interfaceFailure, auto: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			first, oldState := newObjectCleanupServer(t, "")
			next, newState := newObjectCleanupServer(t, "")
			oldState.queryResponse = tt.response
			oldState.emptyProperties = true
			s := connectTestSessions(t, tt.auto, first.conn, next.conn)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()

			var err error
			if tt.write {
				_, err = s.WriteItem(ctx, "Pump.Value", Variant{Type: VTR4, Value: float32(1)})
				if !errors.Is(err, ErrWriteNotAttempted) {
					t.Fatalf("write outcome = %v", err)
				}
			} else {
				_, err = s.ItemProperties(ctx, "Pump.Value")
			}
			hr, ok := errors.AsType[*HRESULTError](err)
			if !ok || hr.Code != uint32(code) || hr.Operation != "RemQueryInterface" {
				t.Fatalf("first call lost the query failure: %v", err)
			}
			if tt.response.Return < 0 && !errors.Is(err, hresult.RpcEInvalidObject) {
				t.Fatalf("first call lost the upstream error: %v", err)
			}
			// Keep the expired server failing. In the other cases the old session
			// can serve the next query and is identifiable by its empty property list.
			if !tt.wantReconnect {
				oldState.queryResponse = nil
			}
			properties, err := s.ItemProperties(ctx, "Pump.Value")
			if err != nil || (len(properties) > 0) != tt.wantReconnect {
				t.Fatalf(
					"second call returned %d properties, err=%v, want reconnect=%t",
					len(properties),
					err,
					tt.wantReconnect,
				)
			}
			if oldState.writes != 0 || newState.writes != 0 {
				t.Fatal("a write was sent after its setup failed")
			}
		})
	}
}

func TestReconnectFinishesAdmittedRegistrationsBeforeRestoring(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		first, second := newRecoveryTestConn(1), newRecoveryTestConn(10)
		entered, release := make(chan struct{}), make(chan struct{})
		first.beforeAdd = func(context.Context) { close(entered); <-release }
		s := connectTestSessions(t, true, first, second)
		g, err := s.AddGroup(t.Context(), "line", time.Second, 0)
		if err != nil {
			t.Fatal(err)
		}
		added := make(chan error, 1)
		go func() { _, err := g.AddItems(t.Context(), []string{"A"}); added <- err }()
		<-entered
		close(first.failed)
		synctest.Wait()
		if first.closed {
			t.Fatal("closed session during an admitted registration")
		}
		close(release)
		if err := <-added; err != nil {
			t.Fatal(err)
		}
		got, err := g.ReadAll(t.Context(), SourceCache)
		if err != nil || len(got) != 1 || got[0].ItemID != "A" || got[0].Error != nil ||
			!first.closed {
			t.Fatal(got, err)
		}
	})
}

func TestReconnectDiscardsInterruptedRestoreAndIsolatesRejectedGroups(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		first, broken, healthy := newRecoveryTestConn(
			1,
		), newRecoveryTestConn(
			10,
		), newRecoveryTestConn(
			20,
		)
		broken.wire.fail = io.ErrUnexpectedEOF
		healthy.groupErr = hresultError("AddGroup", "", -1)
		healthy.rejectGroup = "rejected"
		s := connectTestSessions(t, true, first, broken, healthy)
		retained, err := s.AddGroup(t.Context(), "retained", time.Second, 0)
		if err != nil {
			t.Fatal(err)
		}
		rejected, err := s.AddGroup(t.Context(), "rejected", time.Second, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := retained.AddItems(t.Context(), []string{"A"}); err != nil {
			t.Fatal(err)
		}
		close(first.failed)
		got, err := retained.ReadAll(t.Context(), SourceCache)
		if err != nil || len(got) != 1 || got[0].Error != nil || !broken.closed {
			t.Fatal(got, err)
		}
		if _, err := rejected.ReadAll(t.Context(), SourceCache); !errors.Is(err, healthy.groupErr) {
			t.Fatal(err)
		}
		if err := rejected.Remove(t.Context()); err != nil {
			t.Fatal(err)
		}
		if _, err := rejected.AddItems(
			t.Context(),
			[]string{"B"},
		); !errors.Is(
			err,
			ErrGroupClosed,
		) {
			t.Fatal(err)
		}
	})
}

func TestReconnectReportsCleanupFailures(t *testing.T) {
	first, second := newRecoveryTestConn(1), newRecoveryTestConn(10)
	first.closeErr = errors.New("retired session cleanup")
	second.closeErr = errors.New("current session cleanup")
	next := first
	s, err := connect(
		t.Context(),
		ServerConfig{AutoReconnect: true},
		func(context.Context, ServerConfig) (connection, error) {
			c := next
			next = second
			return c, nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	close(first.failed)
	if _, err := s.Status(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := s.CloseContext(
		t.Context(),
	); !errors.Is(err, first.closeErr) ||
		!errors.Is(err, second.closeErr) {
		t.Fatal(err)
	}
}

func TestRecoveryReleasesRegistrationsOnTeardown(t *testing.T) {
	for _, operation := range []string{"remove group", "close server"} {
		t.Run(operation, func(t *testing.T) {
			ctx := t.Context()
			s := connectTestSessions(t, true, newRecoveryTestConn(1))
			g, err := s.AddGroup(ctx, "poll", time.Second, 0)
			if err != nil {
				t.Fatal(err)
			}
			items, err := g.AddItems(ctx, []string{"A"})
			if err != nil || len(items) != 1 || items[0].Error != nil {
				t.Fatal(items, err)
			}
			if operation == "remove group" {
				err = g.Remove(ctx)
			} else {
				err = s.CloseContext(ctx)
			}
			if err != nil {
				t.Fatal(err)
			}
			if g.registration.ids != nil || g.registration.items != nil {
				t.Fatal("group still holds its recovery registrations")
			}
		})
	}
}

func TestReconnectDoesNotRetryInitialDial(t *testing.T) {
	attempts := 0
	s, err := connect(
		t.Context(),
		ServerConfig{AutoReconnect: true},
		func(context.Context, ServerConfig) (connection, error) {
			attempts++
			return nil, io.EOF
		},
	)
	if s != nil || !errors.Is(err, io.EOF) || attempts != 1 {
		t.Fatal(s, err, attempts)
	}
}

func TestConfiguredBatchesAcrossReconnect(t *testing.T) {
	first, second := newRecoveryTestConn(1), newRecoveryTestConn(10)
	sessions := []*recoveryTestConn{first, second}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	s, err := connect(ctx, ServerConfig{AutoReconnect: true, BatchSize: 2},
		func(ctx context.Context, cfg ServerConfig) (connection, error) {
			if len(sessions) == 0 {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			conn := sessions[0]
			sessions = sessions[1:]
			conn.cfg = cfg
			return conn, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := s.CloseContext(t.Context()); err != nil {
			t.Error(err)
		}
	}()
	g, err := s.AddGroup(ctx, "line", time.Second, 0)
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{"A", "B", "C", "D", "E"}
	items, err := g.AddItems(ctx, ids)
	if err != nil || len(items) != len(ids) || first.wire.calls.Load() != 3 {
		t.Fatalf(
			"initial registration: %d items, %d calls, %v",
			len(items),
			first.wire.calls.Load(),
			err,
		)
	}
	close(first.failed)
	rows, err := g.ReadAll(ctx, SourceCache)
	if err != nil || len(rows) != len(ids) || second.wire.calls.Load() != 6 {
		t.Fatalf(
			"restore and read: %d items, %d calls, %v",
			len(rows),
			second.wire.calls.Load(),
			err,
		)
	}
	values := make([]WriteRequest, len(ids))
	for i, id := range ids {
		if rows[i].ItemID != id || rows[i].Error != nil ||
			rows[i].Variant != (Variant{Type: VTR4, Value: float32(11 + i)}) {
			t.Fatalf("restored item %d: %+v", i, rows[i])
		}
		values[i] = WriteRequest{ItemID: id, Variant: Variant{Type: VTI4, Value: int32(i)}}
	}
	writes, err := g.WriteItems(ctx, values)
	if err != nil || len(writes) != len(ids) || second.wire.calls.Load() != 9 {
		t.Fatalf("write: %v, %d calls, %v", writes, second.wire.calls.Load(), err)
	}
	// The test server rejects the second item of each write RPC.
	for i, id := range ids {
		if writes[i].ItemID != id || (writes[i].Error != nil) != (i%2 == 1) {
			t.Fatalf("misplaced write status for %q: %v", id, writes[i])
		}
	}
	removed, err := g.RemoveItems(ctx, ids)
	if err != nil || len(removed) != len(ids) || second.wire.calls.Load() != 12 {
		t.Fatalf("remove: %v, %d calls, %v", removed, second.wire.calls.Load(), err)
	}
	rows, err = g.ReadAll(ctx, SourceCache)
	if err != nil || len(rows) != 0 || second.wire.calls.Load() != 12 {
		t.Fatalf("empty group read: %v, %v", rows, err)
	}
}

func TestReconnectKeepsRegistrationErrorsInTheirOwnBatch(t *testing.T) {
	first, second := newRecoveryTestConn(1), newRecoveryTestConn(10)
	s := connectTestSessions(t, true, first, second)
	g, err := s.AddGroup(t.Context(), "poll", time.Second, 0)
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, DefaultBatchSize+1)
	for i := range ids {
		ids[i] = fmt.Sprint(i)
	}
	if _, err := g.AddItems(t.Context(), ids); err != nil {
		t.Fatal(err)
	}
	later := errors.New("second batch failed")
	second.beforeAdd = func(context.Context) {
		group := second.groups[g.registration.id]
		group.itemConn = &outcomeBatchConn{
			batchConn: &second.wire.batchConn,
			afterInvoke: func(op dcerpc.Operation, call int32) error {
				if call == 2 {
					return later
				}
				r := op.(*opcOp).resp.(*batchAddResponse)
				r.errors[0], r.hresult = -1073479673, sFalse
				return nil
			},
		}
	}
	close(first.failed)
	got, err := g.ReadItems(
		t.Context(),
		[]string{ids[0], ids[1], ids[DefaultBatchSize]},
		SourceCache,
	)
	if err != nil || len(got) != 3 {
		t.Fatal(got, err)
	}
	hr, ok := errors.AsType[*HRESULTError](got[0].Error)
	if !ok || hr.ItemID != ids[0] || errors.Is(got[0].Error, later) ||
		got[1].Error != nil || !errors.Is(got[2].Error, later) {
		t.Fatalf("unexpected restored item errors: %+v", got)
	}
}

func TestReconnectRestoresOnlyConfirmedBatchMutations(t *testing.T) {
	for _, removing := range []bool{false, true} {
		t.Run(fmt.Sprintf("remove=%t", removing), func(t *testing.T) {
			first, second := newRecoveryTestConn(1), newRecoveryTestConn(10)
			s := connectTestSessions(t, true, first, second)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			g, err := s.AddGroup(ctx, "poll", time.Second, 0)
			if err != nil {
				t.Fatal(err)
			}
			ids := make([]string, DefaultBatchSize+1)
			for i := range ids {
				ids[i] = fmt.Sprint(i)
			}
			want := ids[:DefaultBatchSize]
			if removing {
				if _, err = g.AddItems(ctx, ids); err != nil {
					t.Fatal(err)
				}
				want = ids[DefaultBatchSize:]
			}
			first.wire.failAt = first.wire.calls.Load() + 2
			if removing {
				_, err = g.RemoveItems(ctx, ids)
			} else {
				_, err = g.AddItems(ctx, ids)
			}
			if !errors.Is(err, io.EOF) {
				t.Fatal(err)
			}
			got, err := g.ReadAll(ctx, SourceCache)
			if err != nil || len(got) != len(want) {
				t.Fatalf("restored %d of %d, err=%v", len(got), len(want), err)
			}
			for i, v := range got {
				if v.ItemID != want[i] || v.Error != nil {
					t.Fatal(i, v)
				}
			}
		})
	}
}

func TestCloseCancelsGroupRestoration(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		first, second := newRecoveryTestConn(1), newRecoveryTestConn(10)
		entered := make(chan struct{})
		second.beforeAdd = func(ctx context.Context) { close(entered); <-ctx.Done() }
		s := connectTestSessions(t, true, first, second)
		g, err := s.AddGroup(t.Context(), "line", time.Second, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := g.AddItems(t.Context(), []string{"A"}); err != nil {
			t.Fatal(err)
		}
		close(first.failed)
		<-entered
		if err := s.CloseContext(t.Context()); err != nil {
			t.Fatal(err)
		}
		if !first.closed || !second.closed {
			t.Fatal("session survived Close")
		}
		if _, err := g.ReadAll(t.Context(), SourceCache); !errors.Is(err, ErrClosed) {
			t.Fatal(err)
		}
	})
}

func TestJoinedDisconnectStatuses(t *testing.T) {
	code := int32(hresult.RpcEDisconnected.Code)
	item := hresultError("Read", "Pump.Value", code)
	call := hresultError("RemRelease", "", code)
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{item, false},
		{hresultError("Read", "Pump.Value", int32(hresult.RpcEInvalidObject.Code)), false},
		{errors.Join(item, hresultError("Write", "", -1)), false},
		{errors.Join(item, call), true},
		{errors.Join(call, item), true},
		{errors.Join(&rpcerrors.Error{Value: uint32(5)}, &rpcerrors.Error{Value: uint32(1910)}), true},
	} {
		if got := sessionDisconnected(fmt.Errorf("operation: %w", tc.err)); got != tc.want {
			t.Errorf("sessionDisconnected(%v) = %t, want %t", tc.err, got, tc.want)
		}
	}
}
