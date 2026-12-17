package opcda

import (
	"context"
	"errors"
	"io"
	"testing"
	"testing/synctest"
	"time"

	"github.com/oiweiwei/go-msrpc/dcerpc"
	"github.com/oiweiwei/go-msrpc/msrpc/dcom"
	rem "github.com/oiweiwei/go-msrpc/msrpc/dcom/iremunknown/v0"
)

type closeTransport struct {
	dcerpc.Conn
	closes   int
	calls    int
	closeErr error
	invoke   func(context.Context) error
}

func (c *closeTransport) Close(context.Context) error {
	c.closes++
	return c.closeErr
}

func (c *closeTransport) Invoke(
	ctx context.Context,
	_ dcerpc.Operation,
	_ ...dcerpc.CallOption,
) error {
	c.calls++
	if c.invoke != nil {
		return c.invoke(ctx)
	}
	return ctx.Err()
}

type closeFixture struct {
	server     *Server
	conn       *dcomConn
	groups     []*persistentGroup
	transports []*closeTransport
	ping       *lifecyclePingConn
}

func newCloseFixture(t *testing.T) closeFixture {
	t.Helper()
	lifetime, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	serverConn := &closeTransport{}
	f := closeFixture{
		conn: &dcomConn{
			rpcCtx: lifetime, rpcCancel: cancel, serverConn: serverConn,
			serverFlags: sorfNoPing, groups: make(map[int]*persistentGroup),
		},
		transports: []*closeTransport{serverConn},
		ping:       &lifecyclePingConn{},
	}
	if err := f.conn.startKeepalive(t.Context(), func(ctx context.Context) (dcerpc.Conn, error) {
		f.ping.lifetime = ctx
		return f.ping, nil
	}); err != nil {
		t.Fatal(err)
	}
	for id := 1; id <= 2; id++ {
		g := newPersistentGroup()
		g.handle = id
		g.bindCtx, g.bindCancel = context.WithCancel(lifetime)
		_, g.remCancel = context.WithCancel(lifetime)
		wires := []*closeTransport{{}, {}, {}, {}}
		g.itemConn, g.syncConn, g.stateConn = wires[0], wires[1], wires[2]
		client, err := rem.NewRemoteUnknownClient(
			t.Context(),
			wires[3],
			dcerpc.WithNoBind(wires[3]),
		)
		if err != nil {
			t.Fatal(err)
		}
		g.remoteClient = client.IPID(t.Context(), &dcom.IPID{Data1: 99})
		g.refs = []*dcom.RemoteInterfaceReference{
			{IPID: &dcom.IPID{Data1: uint32(id)}, PublicReferencesCount: 1},
		}
		f.conn.groups[id] = g
		f.groups = append(f.groups, g)
		f.transports = append(f.transports, wires...)
	}
	server, err := connect(
		t.Context(),
		ServerConfig{},
		func(context.Context, ServerConfig) (connection, error) {
			return f.conn, nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	f.server = server
	return f
}

func (f closeFixture) checkClosed(t *testing.T) {
	t.Helper()
	for i, wire := range f.transports {
		if wire.closes != 1 {
			t.Errorf("transport %d closed %d times, want once", i, wire.closes)
		}
	}
	for _, g := range f.groups {
		if !g.closed || g.bindCtx.Err() == nil {
			t.Errorf("group %d retained an active lifetime", g.handle)
		}
		if calls := g.remoteClient.Conn().(*closeTransport).calls; calls != 1 {
			t.Errorf("group %d reference release attempted %d times, want once", g.handle, calls)
		}
	}
	if len(f.conn.groups) != 0 || f.conn.rpcCtx.Err() == nil || !f.ping.closed ||
		f.ping.lifetime.Err() == nil || f.conn.pinger != nil || f.conn.pingHealth.Load() != nil {
		t.Error("session retained groups, a transport lifetime or a pinger after teardown")
	}
}

func TestCanceledCloseCompletesLocalTeardown(t *testing.T) {
	for _, stage := range []string{"before close", "object cleanup", "group call", "remote release"} {
		t.Run(stage, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newCloseFixture(t)
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				want := context.DeadlineExceeded
				switch stage {
				case "before close":
					cancel()
					want = context.Canceled
				case "object cleanup":
					if err := f.conn.beginObjectOperation(); err != nil {
						t.Fatal(err)
					}
				case "group call":
					if err := f.groups[0].acquire(t.Context()); err != nil {
						t.Fatal(err)
					}
				case "remote release":
					for _, g := range f.groups {
						g.remoteClient.Conn().(*closeTransport).invoke = func(ctx context.Context) error {
							<-ctx.Done()
							return ctx.Err()
						}
					}
				}
				for range 2 {
					if err := f.server.CloseContext(ctx); !errors.Is(err, want) {
						t.Fatalf("Close error = %v, want %v", err, want)
					}
				}
				synctest.Wait()
				switch stage {
				case "object cleanup":
					for _, wire := range f.transports {
						if wire.closes != 0 {
							t.Error("closed a transport before object cleanup finished")
						}
					}
					f.conn.groupOps.Done()
				case "group call":
					if f.groups[0].closed || f.transports[1].closes != 0 {
						t.Error("disposed a group while its call still owned the gate")
					}
					f.groups[0].release()
				}
				synctest.Wait()
				if err := f.server.CloseContext(t.Context()); !errors.Is(err, want) {
					t.Fatalf("subsequent Close lost its original error: %v", err)
				}
				f.checkClosed(t)
			})
		})
	}
}

func TestClosePreservesGroupTransportErrors(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCloseFixture(t)
		f.transports[0].closeErr = io.ErrClosedPipe
		f.transports[1].closeErr = io.ErrUnexpectedEOF
		f.transports[4].invoke = func(context.Context) error { return io.EOF }
		for range 2 {
			if err := f.server.CloseContext(t.Context()); !errors.Is(err, io.ErrClosedPipe) ||
				!errors.Is(err, io.ErrUnexpectedEOF) || !errors.Is(err, io.EOF) {
				t.Fatalf("Close lost a cleanup error: %v", err)
			}
		}
		f.checkClosed(t)
	})
}

func TestCanceledCloseInterruptsGroupRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newCloseFixture(t)
		group := &Group{server: f.server, id: 1}
		f.groups[0].items["A"] = registeredItem{handle: 1, client: 1}
		entered := make(chan struct{})
		f.groups[0].syncConn.(*closeTransport).invoke = func(ctx context.Context) error {
			close(entered)
			<-ctx.Done()
			return ctx.Err()
		}
		readDone := make(chan error, 1)
		go func() {
			_, err := group.ReadAll(t.Context(), SourceCache)
			readDone <- err
		}()
		<-entered
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := f.server.CloseContext(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("Close error = %v", err)
		}
		if err := <-readDone; !errors.Is(err, context.Canceled) {
			t.Fatalf("in-flight ReadAll error = %v", err)
		}
		synctest.Wait()
		f.checkClosed(t)
	})
}
