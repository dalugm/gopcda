package opcda

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/oiweiwei/go-msrpc/dcerpc"
)

type activationFailureConn struct {
	dcerpc.Conn
	bind  func(context.Context) error
	close func(context.Context) error
}

func (c *activationFailureConn) Bind(ctx context.Context, _ ...dcerpc.Option) (dcerpc.Conn, error) {
	return nil, c.bind(ctx)
}

func (c *activationFailureConn) Close(ctx context.Context) error { return c.close(ctx) }

func TestConnectPreservesActivationFailureCauses(t *testing.T) {
	for _, scenario := range []string{"deadline", "cancel", "EOF", "network timeout"} {
		t.Run(scenario, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				setup, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				var transportCtx context.Context
				var original error
				cleanupErr := errors.New("activation cleanup failed")
				closed := false
				wire := &activationFailureConn{
					bind: func(ctx context.Context) error {
						transportCtx = ctx
						switch scenario {
						case "cancel":
							cancel()
							fallthrough
						case "deadline":
							<-ctx.Done()
							original = fmt.Errorf("bind: read buffer: %w", ctx.Err())
						case "EOF":
							original = io.EOF
						case "network timeout":
							original = &net.OpError{
								Op:  "read",
								Net: "tcp",
								Err: os.ErrDeadlineExceeded,
							}
						}
						return original
					},
					close: func(ctx context.Context) error {
						closed = true
						if ctx.Err() != nil {
							t.Fatal("cleanup reused the canceled setup context")
						}
						// A deadline reached only during cleanup must not relabel EOF.
						time.Sleep(2 * time.Second)
						return cleanupErr
					},
				}
				cfg := ServerConfig{Host: "192.0.2.1", CLSID: opcEnumCLSID}
				server, err := connect(
					setup,
					cfg,
					func(ctx context.Context, cfg ServerConfig) (connection, error) {
						return activateWithDial(
							ctx,
							cfg,
							iopcServerIID,
							func(context.Context, string, ...dcerpc.Option) (dcerpc.Conn, error) { return wire, nil },
						)
					},
				)
				if server != nil || !closed || transportCtx.Err() == nil ||
					!errors.Is(err, original) || !errors.Is(err, cleanupErr) {
					t.Fatalf(
						"failure lost its cause or cleanup: server=%v closed=%v err=%v",
						server,
						closed,
						err,
					)
				}
				if !strings.Contains(
					err.Error(),
					"opcda: connect 192.0.2.1: dcom: bind activation:",
				) {
					t.Fatalf("activation stage lost: %v", err)
				}
				if errors.Is(err, context.DeadlineExceeded) != (scenario == "deadline") {
					t.Fatalf("incorrect deadline classification: %v", err)
				}
				if errors.Is(
					err,
					context.Canceled,
				) != (scenario == "cancel" || scenario == "deadline") {
					t.Fatalf("transport cancellation cause changed: %v", err)
				}
				if scenario == "network timeout" {
					var networkErr net.Error
					if !errors.As(err, &networkErr) || !networkErr.Timeout() {
						t.Fatalf("network timeout type lost: %v", err)
					}
				}
			})
		})
	}
}

func TestCleanupTransportPreservesSetupDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		setup, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		_, _, err := bindCleanupTransport(
			setup,
			t.Context(),
			func(ctx context.Context) (dcerpc.Conn, error) {
				<-ctx.Done()
				return nil, fmt.Errorf("bind exporter: %w", ctx.Err())
			},
		)
		if !errors.Is(err, context.DeadlineExceeded) ||
			!strings.Contains(err.Error(), "bind exporter:") {
			t.Fatalf("setup deadline lost during transport binding: %v", err)
		}
	})
}
