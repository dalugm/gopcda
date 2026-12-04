package opcda

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/oiweiwei/go-msrpc/dcerpc"
	exporter "github.com/oiweiwei/go-msrpc/msrpc/dcom/iobjectexporter/v0"
	"github.com/oiweiwei/go-msrpc/ssp"
	"github.com/oiweiwei/go-msrpc/ssp/credential"
	"github.com/oiweiwei/go-msrpc/ssp/gssapi"
)

// SORF_NOPING in a DCOM STDOBJREF exempts the object from pinging.
const sorfNoPing = 0x1000

type objectPinger struct {
	gate      chan struct{}
	errMu     sync.RWMutex
	conn      dcerpc.Conn
	client    exporter.ObjectExporterClient
	set       uint64
	sequence  uint16
	objects   map[uint64]int
	err       error
	cancel    context.CancelFunc
	rpcCancel context.CancelFunc
	done      chan struct{}
}

func newObjectPinger() *objectPinger {
	p := &objectPinger{gate: make(chan struct{}, 1), objects: make(map[uint64]int)}
	p.gate <- struct{}{}
	return p
}

func (p *objectPinger) acquire(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-p.gate:
	}
	if err := ctx.Err(); err != nil {
		p.release()
		return err
	}
	return nil
}

func (p *objectPinger) release() { p.gate <- struct{}{} }

// startKeepalive runs once before publishing the session. Even when the server
// itself has SORF_NOPING, groups may require pinging on this exporter later.
func (c *dcomConn) startKeepalive(
	ctx context.Context,
	bind func(context.Context) (dcerpc.Conn, error),
) (retErr error) {
	conn, cancel, err := bindCleanupTransport(ctx, c.rpcCtx, bind)
	if err != nil {
		return err
	}
	p := newObjectPinger()
	p.rpcCancel, p.conn = cancel, conn
	defer func() {
		if retErr != nil {
			cleanup, done := cleanupContext()
			defer done()
			retErr = errors.Join(retErr, p.close(cleanup))
		}
	}()
	p.client, err = exporter.NewObjectExporterClient(ctx, conn, dcerpc.WithNoBind(conn))
	if err != nil {
		return err
	}
	if c.serverFlags&sorfNoPing == 0 {
		if err := p.add(ctx, c.serverOID); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	loop, loopCancel := context.WithCancel(context.Background())
	p.cancel = loopCancel
	p.done = make(chan struct{})
	c.pinger = p
	c.pingHealth.Store(p)
	go p.run(loop)
	return nil
}

func (c *dcomConn) bindObjectExporter(ctx context.Context) (dcerpc.Conn, error) {
	auth := gssapi.NewSecurityContext(
		ctx,
		gssapi.WithCredential(
			credential.NewFromPassword(c.cfg.Domain+"\\"+c.cfg.Username, c.cfg.Password),
		),
		gssapi.WithMechanismFactory(ssp.NTLM),
	)
	conn, err := dcerpc.Dial(auth, c.cfg.Host,
		transportOptions(c.cfg,
			dcerpc.WithEndpoint("ncacn_ip_tcp:[135]"), dcerpc.WithMechanism(ssp.NTLM),
		)...,
	)
	if err != nil {
		return nil, err
	}
	client, err := exporter.NewObjectExporterClient(auth, conn,
		dcerpc.WithSeal(), dcerpc.WithTargetName(c.cfg.Host),
	)
	if err != nil {
		return nil, errors.Join(err, closeRPC(conn))
	}
	return client.Conn(), nil
}

func (c *dcomConn) retainObject(ctx context.Context, oid uint64, flags uint32) error {
	if flags&sorfNoPing != 0 {
		return nil
	}
	c.pingMu.Lock()
	p := c.pinger
	c.pingMu.Unlock()
	if p == nil {
		return errors.New("DCOM keepalive is not initialized")
	}
	return p.add(ctx, oid)
}

func (p *objectPinger) change(ctx context.Context, add, del []uint64) error {
	// Cancellation before dispatch does not make the remote ping set uncertain.
	if err := ctx.Err(); err != nil {
		return err
	}
	p.sequence++
	r, err := p.client.ComplexPing(
		ctx,
		&exporter.ComplexPingRequest{
			SetID:              p.set,
			SequenceNum:        p.sequence,
			AddToSetCount:      uint16(len(add)),
			DeleteFromSetCount: uint16(len(del)),
			AddToSet:           add,
			DeleteFromSet:      del,
		},
	)
	if err != nil {
		err = fmt.Errorf("DCOM ComplexPing: %w", err)
		p.setError(err)
		return err
	}
	p.set = r.SetID
	return nil
}

func (p *objectPinger) add(ctx context.Context, oid uint64) error {
	if err := p.acquire(ctx); err != nil {
		return err
	}
	defer p.release()
	if oid == 0 {
		return errors.New("missing OID for keepalive")
	}
	if err := p.healthError(); err != nil {
		return err
	}
	if p.objects[oid] == 0 {
		if err := p.change(ctx, []uint64{oid}, nil); err != nil {
			return err
		}
	}
	p.objects[oid]++
	return nil
}

func (c *dcomConn) releaseObject(ctx context.Context, oid uint64) error {
	c.pingMu.Lock()
	p := c.pinger
	c.pingMu.Unlock()
	if p == nil {
		return nil
	}
	if err := p.acquire(ctx); err != nil {
		return err
	}
	defer p.release()
	if p.objects[oid] > 1 {
		p.objects[oid]--
		return nil
	}
	if p.objects[oid] == 0 {
		return nil
	}
	if err := p.change(ctx, nil, []uint64{oid}); err != nil {
		return err
	}
	delete(p.objects, oid)
	return nil
}

func (p *objectPinger) run(ctx context.Context) {
	defer close(p.done)
	ticker := time.NewTicker(60 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			call, cancel := context.WithTimeout(ctx, 10*time.Second)
			if err := p.acquire(call); err != nil {
				cancel()
				continue
			}
			if p.set != 0 {
				_, err := p.client.SimplePing(call, &exporter.SimplePingRequest{SetID: p.set})
				if err != nil && ctx.Err() == nil {
					p.setError(fmt.Errorf("DCOM keepalive failed; reconnect: %w", err))
				}
			}
			p.release()
			cancel()
		}
	}
}
func (p *objectPinger) setError(err error) { p.errMu.Lock(); p.err = err; p.errMu.Unlock() }

func (p *objectPinger) healthError() error { p.errMu.RLock(); defer p.errMu.RUnlock(); return p.err }

func (c *dcomConn) keepaliveError() error {
	p := c.pingHealth.Load()
	if p == nil {
		return nil
	}
	return p.healthError()
}

func (c *dcomConn) stopKeepalive(ctx context.Context) error {
	c.pingMu.Lock()
	p := c.pinger
	c.pinger = nil
	c.pingHealth.Store(nil)
	c.pingMu.Unlock()
	if p == nil {
		return nil
	}
	return p.close(ctx)
}

func (p *objectPinger) close(ctx context.Context) error {
	if p.cancel != nil {
		p.cancel()
	}
	if p.rpcCancel != nil {
		defer p.rpcCancel()
	}
	if p.done != nil {
		<-p.done
	}
	if err := p.acquire(ctx); err != nil {
		return errors.Join(err, p.conn.Close(ctx))
	}
	defer p.release()
	ids := make([]uint64, 0, len(p.objects))
	for oid := range p.objects {
		ids = append(ids, oid)
	}
	var err error
	if len(ids) > 0 {
		err = p.change(ctx, nil, ids)
	}
	return errors.Join(err, p.conn.Close(ctx))
}
