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
	if c.rpcCancel != nil {
		defer c.rpcCancel()
	}
	c.groupsMu.Lock()
	if c.closed {
		c.groupsMu.Unlock()
		return nil
	}
	c.closed = true
	c.groupsMu.Unlock()
	done := make(chan struct{})
	go func() { c.groupOps.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
		// Creation observes rpcCancel. Finish local teardown once it unwinds.
		go func() {
			<-done
			cleanup, cancel := cleanupContext()
			defer cancel()
			_ = c.stopKeepalive(cleanup)
			if c.serverConn != nil {
				_ = c.serverConn.Close(cleanup)
			}
		}()
		return ctx.Err()
	}
	var errs []error
	c.groupsMu.Lock()
	ids := make([]int, 0, len(c.groups))
	activeHandles := make(map[int]bool, len(c.groups))
	for id, g := range c.groups {
		ids = append(ids, id)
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
	for _, id := range ids {
		errs = append(errs, c.removeGroupInternal(ctx, id))
	}
	errs = append(errs, c.releaseServerReference(ctx))
	errs = append(errs, c.stopKeepalive(ctx))
	if c.serverConn != nil {
		errs = append(errs, c.serverConn.Close(ctx))
	}
	return errors.Join(errs...)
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
