package opcda

import (
	"context"
	"errors"
	"io"
	"testing"
	"testing/synctest"
	"time"

	"github.com/oiweiwei/go-msrpc/dcerpc"
	exporter "github.com/oiweiwei/go-msrpc/msrpc/dcom/iobjectexporter/v0"
	"github.com/oiweiwei/go-msrpc/ndr"
)

// lifecyclePingConn exercises the generated client and records the actual RPCs.
type lifecyclePingConn struct {
	dcerpc.Conn
	lifetime          context.Context
	changes           []*exporter.ComplexPingRequest
	simpleStatus      uint32
	complexStatus     uint32
	pings             int
	closed            bool
	afterAdd          func()
	beforeSimpleReply func(context.Context)
	changeErr         error
}

func (*lifecyclePingConn) Error(
	_ context.Context,
	_ any,
) error {
	return errors.New("remote status")
}

func (c *lifecyclePingConn) Bind(context.Context, ...dcerpc.Option) (dcerpc.Conn, error) {
	return c, nil
}
func (c *lifecyclePingConn) Close(context.Context) error { c.closed = true; return nil }

func (c *lifecyclePingConn) Invoke(
	ctx context.Context,
	op dcerpc.Operation,
	_ ...dcerpc.CallOption,
) error {
	if err := errors.Join(ctx.Err(), c.lifetime.Err()); err != nil {
		return err
	}
	switch op.OpNum() {
	case 1:
		c.pings++
		if c.beforeSimpleReply != nil {
			c.beforeSimpleReply(ctx)
		}
		return operationResponse(op, &exporter.SimplePingResponse{Return: c.simpleStatus})
	case 2:
		data, err := ndr.Marshal(ndr.MarshalNDRFunc(op.MarshalNDRRequest))
		if err != nil {
			return err
		}
		r := &exporter.ComplexPingRequest{}
		if err := ndr.Unmarshal(data, r); err != nil {
			return err
		}
		c.changes = append(c.changes, r)
		if len(r.AddToSet) > 0 && c.afterAdd != nil {
			c.afterAdd()
		}
		if c.changeErr != nil {
			return c.changeErr
		}
		return operationResponse(
			op,
			&exporter.ComplexPingResponse{SetID: 123, Return: c.complexStatus},
		)
	default:
		return errors.New("unexpected exporter operation")
	}
}

func TestCloseDuringLostPingSetReply(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := &dcomConn{rpcCtx: t.Context(), serverOID: 7}
		inFlight := make(chan struct{})
		wire := &lifecyclePingConn{
			simpleStatus: orInvalidSet,
			beforeSimpleReply: func(ctx context.Context) {
				close(inFlight)
				<-ctx.Done()
			},
		}
		if err := c.startKeepalive(t.Context(), func(ctx context.Context) (dcerpc.Conn, error) {
			wire.lifetime = ctx
			return wire, nil
		}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		<-inFlight
		if err := c.closeContext(t.Context()); err != nil {
			t.Fatal(err)
		}
		if len(wire.changes) != 1 || !wire.closed {
			t.Fatalf(
				"Close sent a deletion for a lost set: changes=%v closed=%t",
				wire.changes,
				wire.closed,
			)
		}
	})
}

func operationResponse(op dcerpc.Operation, response ndr.Marshaler) error {
	data, err := ndr.Marshal(response)
	if err != nil {
		return err
	}
	return ndr.Unmarshal(data, ndr.UnmarshalNDRFunc(op.UnmarshalNDRResponse))
}

func TestServerKeepaliveWithoutGroups(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		setup, cancel := context.WithCancel(t.Context())
		defer cancel()
		c := &dcomConn{rpcCtx: t.Context(), serverOID: 7}
		wire := &lifecyclePingConn{}
		if err := c.startKeepalive(setup, func(ctx context.Context) (dcerpc.Conn, error) {
			wire.lifetime = ctx
			return wire, nil
		}); err != nil {
			t.Fatal(err)
		}
		if len(wire.changes) != 1 || len(wire.changes[0].AddToSet) != 1 ||
			wire.changes[0].AddToSet[0] != 7 {
			t.Fatalf("server was not retained before group creation: %+v", wire.changes)
		}
		cancel()
		synctest.Wait()
		for range 8 {
			time.Sleep(time.Minute)
			synctest.Wait()
		}
		if wire.pings != 8 || c.keepaliveError() != nil {
			t.Fatalf(
				"idle session stopped pinging: pings=%d health=%v",
				wire.pings,
				c.keepaliveError(),
			)
		}
		if err := c.closeContext(t.Context()); err != nil {
			t.Fatal(err)
		}
		if !wire.closed || wire.lifetime.Err() == nil || len(wire.changes) != 2 ||
			len(wire.changes[1].DeleteFromSet) != 1 || wire.changes[1].DeleteFromSet[0] != 7 {
			t.Fatalf("server ping reference or transport leaked: %+v", wire)
		}
	})
}

func TestKeepaliveStartupCancellationCleansConfirmedPingSet(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c := &dcomConn{rpcCtx: t.Context(), serverOID: 7}
	wire := &lifecyclePingConn{afterAdd: cancel}
	err := c.startKeepalive(ctx, func(ctx context.Context) (dcerpc.Conn, error) {
		wire.lifetime = ctx
		return wire, nil
	})
	if !errors.Is(err, context.Canceled) || c.pinger != nil || c.pingHealth.Load() != nil ||
		!wire.closed || wire.lifetime.Err() == nil || len(wire.changes) != 2 {
		t.Fatalf("canceled keepalive startup leaked state: err=%v wire=%+v", err, wire)
	}
	if len(wire.changes[1].DeleteFromSet) != 1 || wire.changes[1].DeleteFromSet[0] != 7 {
		t.Fatal("confirmed server registration was not removed during cleanup")
	}
}

func TestKeepaliveBindingFailureDoesNotPublishPinger(t *testing.T) {
	c := &dcomConn{rpcCtx: t.Context(), serverOID: 7}
	err := c.startKeepalive(
		t.Context(),
		func(context.Context) (dcerpc.Conn, error) { return nil, io.EOF },
	)
	if !errors.Is(err, io.EOF) || c.pinger != nil || c.pingHealth.Load() != nil {
		t.Fatal(err)
	}
}

func TestNoPingServerCanRetainGroups(t *testing.T) {
	c := &dcomConn{rpcCtx: t.Context(), serverOID: 7, serverFlags: sorfNoPing}
	wire := &lifecyclePingConn{}
	if err := c.startKeepalive(t.Context(), func(ctx context.Context) (dcerpc.Conn, error) {
		wire.lifetime = ctx
		return wire, nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(wire.changes) != 0 {
		t.Fatal("registered a SORF_NOPING server")
	}
	if err := c.retainObject(t.Context(), 8, 0); err != nil {
		t.Fatal(err)
	}
	if err := c.releaseObject(t.Context(), 8); err != nil {
		t.Fatal(err)
	}
	if err := c.stopKeepalive(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(wire.changes) != 2 || wire.changes[0].AddToSet[0] != 8 ||
		wire.changes[1].DeleteFromSet[0] != 8 {
		t.Fatal("group keepalive followed the server's NOPING flag")
	}
}

func TestRemovedGroupReleasesKeepaliveAfterCallerTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server, state := newObjectCleanupServer(t, "")
		conn := server.conn.(*objectCleanupConnection)
		conn.serverFlags = sorfNoPing
		wire := startTestKeepalive(t, conn.dcomConn)
		group := newPersistentGroup()
		group.oid, group.pinged = 8, true
		g, err := conn.registerGroup(group)
		if err != nil {
			t.Fatal(err)
		}
		g.server = server
		if err := conn.retainObject(t.Context(), group.oid, 0); err != nil {
			t.Fatal(err)
		}
		p := conn.pinger
		if err := p.acquire(t.Context()); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		err = g.Remove(ctx)
		p.release()
		conn.groupOps.Wait()
		if !errors.Is(err, context.DeadlineExceeded) || !state.removed {
			t.Fatalf("Remove = %v, remote group removed = %t", err, state.removed)
		}
		if _, err := conn.getGroup(g.id); !errors.Is(err, ErrGroupClosed) {
			t.Fatal(err)
		}
		if len(wire.changes) != 2 || p.set != 0 || p.objects[group.oid] != 0 {
			t.Fatalf(
				"changes = %d, ping set = %d, objects = %v",
				len(wire.changes),
				p.set,
				p.objects,
			)
		}
	})
}

func TestKeepaliveFailureRejectsServerOperations(t *testing.T) {
	c := &dcomConn{}
	c.pingHealth.Store(&objectPinger{err: io.EOF})
	s := &Server{ctx: t.Context(), conn: c}
	for name, call := range map[string]func() error{
		"status":     func() error { _, err := s.Status(t.Context()); return err },
		"read":       func() error { _, err := s.ReadItem(t.Context(), "A"); return err },
		"write":      func() error { _, err := s.WriteItem(t.Context(), "A", float32(1)); return err },
		"browse":     func() error { _, err := s.BrowseItemIDs(t.Context(), ""); return err },
		"properties": func() error { _, err := s.ItemProperties(t.Context(), "A"); return err },
		"group":      func() error { _, err := s.AddGroup(t.Context(), "test", time.Second, 0); return err },
	} {
		t.Run(name, func(t *testing.T) {
			// No transport is installed: a call past the health check would panic.
			if err := call(); !errors.Is(err, io.EOF) {
				t.Fatalf("lost keepalive failure: %v", err)
			}
		})
	}
}

func TestGroupRemovalAfterKeepaliveFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		wire := &groupRemovalRecorder{}
		c := &dcomConn{serverConn: wire}
		s := &Server{ctx: t.Context(), conn: c}
		g, groupWire := registerTestGroup(t, s, 73)
		c.pingHealth.Store(&objectPinger{err: io.EOF})
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, err := g.ReadAll(ctx, SourceCache); !errors.Is(err, io.EOF) {
			t.Fatalf("read lost the keepalive failure: %v", err)
		}
		if err := g.Remove(ctx); err != nil {
			t.Fatalf("failed read blocked group removal: %v", err)
		}
		if groupWire.calls.Load() != 0 || len(wire.handles) != 1 || wire.handles[0] != 73 {
			t.Fatalf("group calls = %d, removals = %v", groupWire.calls.Load(), wire.handles)
		}
	})
}

func TestLostPingSetStopsOnlyObsoleteRPCs(t *testing.T) {
	for _, method := range []string{"simple", "complex", "other failure"} {
		t.Run(method, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := &dcomConn{rpcCtx: t.Context(), serverOID: 7}
				wire := &lifecyclePingConn{simpleStatus: orInvalidSet}
				if method == "other failure" {
					wire.simpleStatus = 5
				}
				if err := c.startKeepalive(
					t.Context(),
					func(ctx context.Context) (dcerpc.Conn, error) { wire.lifetime = ctx; return wire, nil },
				); err != nil {
					t.Fatal(err)
				}
				switch method {
				case "complex":
					wire.complexStatus = orInvalidSet
					if err := c.retainObject(t.Context(), 8, 0); err == nil {
						t.Fatal("expected failed registration")
					}
				default:
					time.Sleep(time.Minute)
					synctest.Wait()
				}
				if c.keepaliveError() == nil {
					t.Fatal("lost health error")
				}
				before := len(wire.changes)
				if err := c.releaseObject(t.Context(), 7); err != nil {
					t.Fatal(err)
				}
				if err := c.closeContext(t.Context()); err != nil {
					t.Fatal(err)
				}
				want := before
				if method == "other failure" {
					want++
				}
				if len(wire.changes) != want || !wire.closed {
					t.Fatalf("changes=%d want=%d closed=%v", len(wire.changes), want, wire.closed)
				}
			})
		})
	}
}
