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
	"github.com/oiweiwei/go-msrpc/ssp"
	"github.com/oiweiwei/go-msrpc/ssp/credential"
	"github.com/oiweiwei/go-msrpc/ssp/gssapi"
)

func cleanupContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 10*time.Second)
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
	activeHandles := make(map[int]bool, len(groups))
	for _, g := range groups {
		activeHandles[g.handle] = true
	}
	pending := make([]int, 0, len(c.pendingRemovals))
	for h := range c.pendingRemovals {
		// A completed removal may have lost its response and its handle may
		// already belong to a new group. Its disposal below owns that handle.
		if !activeHandles[h] {
			pending = append(pending, h)
		}
	}
	c.groupsMu.Unlock()
	for _, h := range pending {
		errs = append(errs, c.removeRemoteGroup(ctx, h))
	}
	for _, g := range groups {
		// Calls admitted before Close may still own the gate. Teardown must wait
		// for them even after ctx expires, then close every transport exactly once.
		<-g.gate
		g.closed = true
		errs = append(errs, c.disposeGroup(ctx, g, true))
		g.release()
	}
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
	auth := gssapi.NewSecurityContext(
		ctx,
		gssapi.WithCredential(
			credential.NewFromPassword(c.cfg.Domain+"\\"+c.cfg.Username, c.cfg.Password),
		),
		gssapi.WithMechanismFactory(ssp.NTLM),
	)
	// Bind IRemUnknown on the existing object transport, without sending its
	// methods on IOPCServer's presentation context. closeContext owns the shared
	// transport; closing this bound client separately would close it twice.
	client, err := rem.NewRemoteUnknownClient(auth, c.serverConn,
		dcerpc.WithSeal(), dcerpc.WithTargetName(c.cfg.Host),
	)
	if err != nil {
		return fmt.Errorf("bind IRemUnknown for server reference release: %w", err)
	}
	_, err = client.IPID(ctx, c.remoteUnknown).RemoteRelease(ctx, &rem.RemoteReleaseRequest{
		This:                     orpcThis(),
		InterfaceReferencesCount: 1,
		InterfaceReferences: []*dcom.RemoteInterfaceReference{
			{IPID: c.serverIPID, PublicReferencesCount: c.serverRefs},
		},
	})
	if err != nil {
		return fmt.Errorf("release activated server reference: %w", err)
	}
	return nil
}
