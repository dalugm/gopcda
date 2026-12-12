package opcda

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/oiweiwei/go-msrpc/dcerpc"
	"github.com/oiweiwei/go-msrpc/midl/uuid"
	"github.com/oiweiwei/go-msrpc/msrpc/dcom"
	rem "github.com/oiweiwei/go-msrpc/msrpc/dcom/iremunknown/v0"
)

const defaultCleanupTimeout = 10 * time.Second

func cleanupContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), defaultCleanupTimeout)
}

// beginObjectOperation reserves the session until the caller finishes remote
// cleanup and calls groupOps.Done. Admission and Close use the same lock.
func (c *dcomConn) beginObjectOperation() error {
	c.groupsMu.Lock()
	defer c.groupsMu.Unlock()
	if c.closed {
		return ErrClosed
	}
	if err := c.keepaliveError(); err != nil {
		return err
	}
	c.groupOps.Add(1)
	return nil
}

func (c *dcomConn) closeContext(ctx context.Context) error {
	c.groupsMu.Lock()
	if c.closed {
		c.groupsMu.Unlock()
		return nil
	}
	c.closed = true
	c.groupsMu.Unlock()
	// One worker owns teardown even if the caller stops waiting. Canceling the
	// transport lifetime interrupts in-flight RPCs but does not close their sockets.
	done := make(chan error, 1)
	go func() { done <- c.closeResources(ctx) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		if c.rpcCancel != nil {
			c.rpcCancel()
		}
		return ctx.Err()
	}
}

func (c *dcomConn) closeResources(ctx context.Context) error {
	if c.rpcCancel != nil {
		defer c.rpcCancel()
	}
	c.groupOps.Wait()
	var errs []error
	c.groupsMu.Lock()
	groups := c.groups
	c.groups = nil
	pending := c.pendingRemovals
	for _, g := range groups {
		// A completed removal may have lost its response and its handle may
		// already belong to a new group. Its disposal below owns that handle.
		delete(pending, g.handle)
	}
	c.groupsMu.Unlock()
	for _, req := range pending {
		errs = append(errs, c.invokeRemoveGroup(ctx, req))
	}
	for _, g := range groups {
		// Calls admitted before Close may still own the gate. Teardown must wait
		// for them even after ctx expires, then close every transport exactly once.
		_ = g.gate.acquire(context.Background())
		g.closed = true
		errs = append(errs, c.disposeGroup(ctx, g, true))
		g.release()
	}
	// All removals have finished. Close reports any final failures to the caller.
	c.groupsMu.Lock()
	c.pendingRemovals = nil
	c.groupsMu.Unlock()
	errs = append(errs, c.releaseServerReference(ctx))
	errs = append(errs, c.stopKeepalive(ctx))
	if c.serverConn != nil {
		errs = append(errs, c.serverConn.Close(ctx))
	}
	return errors.Join(ctx.Err(), errors.Join(errs...))
}

// releaseServerReference runs once during teardown, after group cleanup. A failed
// RemRelease may have reached the server and must not be replayed.
func (c *dcomConn) releaseServerReference(ctx context.Context) error {
	if c.serverRefs == 0 {
		return nil
	}
	if c.remoteUnknown == nil || c.remoteUnknown.UUID().Equals(&uuid.UUID{}) {
		return errors.New("activation omitted IRemUnknown IPID for release")
	}
	if c.serverIPID == nil || c.serverIPID.UUID().Equals(&uuid.UUID{}) || c.serverConn == nil {
		return errors.New("activation omitted server interface for release")
	}
	auth := newNTLMContext(ctx, c.cfg)
	// IRemUnknown needs its own presentation context. The caller closes the
	// shared object transport after the release.
	client, err := rem.NewRemoteUnknownClient(auth, c.serverConn,
		dcerpc.WithSeal(), dcerpc.WithTargetName(c.cfg.Host),
	)
	if err != nil {
		return fmt.Errorf("bind IRemUnknown for server reference release: %w", err)
	}
	err = releaseReferences(
		ctx,
		client.IPID(ctx, c.remoteUnknown),
		[]*dcom.RemoteInterfaceReference{
			{IPID: c.serverIPID, PublicReferencesCount: c.serverRefs},
		},
	)
	if err != nil {
		return fmt.Errorf("release activated server reference: %w", err)
	}
	return nil
}
