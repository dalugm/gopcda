package opcda

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/oiweiwei/go-msrpc/dcerpc"
)

func transportSettings(opts []dcerpc.Option) dcerpc.Transport {
	settings := dcerpc.NewTransport()
	for _, opt := range opts {
		if apply, ok := opt.(dcerpc.ConnectOption); ok {
			apply(&settings)
		}
	}
	return settings
}

func TestTransportTimeoutAndDialCancellation(t *testing.T) {
	for _, configured := range []time.Duration{0, 30 * time.Second} {
		settings := transportSettings(transportOptions(ServerConfig{NetworkTimeout: configured}))
		want := configured
		if want == 0 {
			want = DefaultNetworkTimeout
		}
		dialer, ok := settings.Dialer.(*net.Dialer)
		if !ok || dialer.Timeout != want || settings.Timeout != want {
			t.Fatalf("network policy not applied to both dialing and RPC: %+v", settings)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		conn, err := dialer.DialContext(ctx, "tcp", "127.0.0.1:1")
		if conn != nil {
			_ = conn.Close()
			t.Fatal("canceled dial opened a connection")
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("dial ignored caller cancellation: %v", err)
		}
	}
}

func TestNegativeNetworkTimeoutNeverConnects(t *testing.T) {
	cfg := ServerConfig{NetworkTimeout: -time.Second}
	_, err := connect(t.Context(), cfg, func(context.Context, ServerConfig) (connection, error) {
		t.Fatal("invalid timeout reached connection setup")
		return nil, nil
	})
	if err == nil || !strings.Contains(err.Error(), "network timeout") {
		t.Fatalf("invalid timeout not rejected: %v", err)
	}
	_, err = resolveProgID(
		t.Context(),
		cfg,
		"Example.Server",
		func(context.Context, ServerConfig) (progIDConnection, error) {
			t.Fatal("invalid timeout reached OPCEnum setup")
			return nil, nil
		},
	)
	if err == nil || !strings.Contains(err.Error(), "network timeout") {
		t.Fatalf("invalid timeout not rejected by resolver: %v", err)
	}
}
