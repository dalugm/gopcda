package main

import (
	"bytes"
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

	opcda "github.com/dalugm/gopcda"
)

type timeoutServer struct {
	fakeServer
	status func(context.Context) error
	close  func(context.Context) error
}

func (s *timeoutServer) GetServerStatus(ctx context.Context) (*opcda.ServerStatus, error) {
	if s.status != nil {
		return nil, s.status(ctx)
	}
	return s.fakeServer.GetServerStatus(ctx)
}

func (s *timeoutServer) Close(ctx context.Context) error {
	s.closed = true
	if s.close != nil {
		return s.close(ctx)
	}
	return nil
}

func TestCommandTimeoutDiagnosticsPreservePhaseAndCause(t *testing.T) {
	for _, tt := range []struct {
		name, phase, state, elapsed string
	}{
		{"RPC deadline", "status", "active", "30s"},
		{"network error", "connect", "active", "30s"},
		{"resolve deadline", "resolve", "active", "30s"},
		{"command deadline", "status", "deadline_exceeded", "3m0s"},
		{"cleanup deadline", "close", "deadline_exceeded", "10s"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var original error
				fail := func(ctx context.Context) error {
					if tt.state == "deadline_exceeded" {
						<-ctx.Done()
						original = fmt.Errorf("call: %w", ctx.Err())
					} else {
						time.Sleep(30 * time.Second)
						original = fmt.Errorf("RPC: %w", context.DeadlineExceeded)
						if tt.name == "network error" {
							original = &net.OpError{
								Op:  "read",
								Net: "tcp",
								Err: os.ErrDeadlineExceeded,
							}
						}
					}
					return original
				}
				srv := &timeoutServer{}
				switch tt.phase {
				case "status":
					srv.status = fail
				case "close":
					srv.close = fail
				}
				args := []string{"status"}
				if tt.phase == "resolve" {
					args = []string{"resolve", "Example.Server"}
				}
				var out, diag bytes.Buffer
				err := run(t.Context(), args, func(k string) string {
					return map[string]string{
						"OPCDA_HOST": "host", "OPCDA_CLSID": "clsid", "OPCDA_NETWORK_TIMEOUT": "30s",
					}[k]
				}, &out, &diag, func(ctx context.Context, cfg opcda.ServerConfig) (server, error) {
					if cfg.NetworkTimeout != 30*time.Second {
						t.Fatal("network timeout did not reach connector")
					}
					if tt.phase == "connect" {
						return nil, fail(ctx)
					}
					return srv, nil
				}, func(ctx context.Context, _ opcda.ServerConfig, _ string) (string, error) {
					return "", fail(ctx)
				})
				if original == nil || !errors.Is(err, original) {
					t.Fatalf("lost original error: %v", err)
				}
				if tt.name == "network error" {
					var networkErr *net.OpError
					if !errors.As(err, &networkErr) || !networkErr.Timeout() {
						t.Fatalf("lost network timeout: %v", err)
					}
				}
				want := fmt.Sprintf(
					"Timeout: phase=%s elapsed=%s context=%s command_timeout=3m0s network_timeout=30s\n",
					tt.phase,
					tt.elapsed,
					tt.state,
				)
				if !strings.Contains(diag.String(), want) ||
					strings.Count(diag.String(), "Timeout:") != 1 {
					t.Fatalf("incorrect timeout diagnosis: %s", diag.String())
				}
				if tt.phase == "close" {
					if !strings.Contains(out.String(), "SUPCON") {
						t.Fatal("cleanup hid completed result")
					}
				} else if out.Len() != 0 {
					t.Fatalf("timeout printed a result: %s", out.String())
				}
				if srv.closed != (tt.phase == "status" || tt.phase == "close") {
					t.Fatalf("unexpected cleanup: closed=%v", srv.closed)
				}
			})
		})
	}
}

func TestTimeoutDiagnosticsDoNotRelabelCancellationOrEOF(t *testing.T) {
	for _, err := range []error{nil, context.Canceled, io.EOF} {
		var out bytes.Buffer
		reportTimeout(t.Context(), &out, err, "connect", time.Second, 3*time.Minute, 10*time.Second)
		if out.Len() != 0 {
			t.Fatalf("classified %v as a timeout: %s", err, out.String())
		}
	}
}
