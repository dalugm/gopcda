package opcda

import (
	"context"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"
)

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

func TestInvalidRequestSizesBeforeDial(t *testing.T) {
	invalid := []int{-1}
	if strconv.IntSize == 64 {
		tooLarge := int64(math.MaxUint32) + 1
		invalid = append(invalid, int(tooLarge))
	}
	for _, size := range invalid {
		for name, cfg := range map[string]ServerConfig{
			"batch size":       {BatchSize: size},
			"browse page size": {BrowsePageSize: size},
		} {
			_, err := connect(
				t.Context(),
				cfg,
				func(context.Context, ServerConfig) (connection, error) {
					t.Fatalf("invalid %s reached connection setup", name)
					return nil, nil
				},
			)
			if err == nil || !strings.Contains(err.Error(), name) {
				t.Fatalf("%s %d: %v", name, size, err)
			}
		}
	}
}

func TestInvalidTargetRejectedBeforeDCOM(t *testing.T) {
	for _, tc := range []struct {
		cfg  ServerConfig
		want string
	}{
		{ServerConfig{Username: "user", Password: "fixture"}, "host"},
		{ServerConfig{Host: " ", AuthMode: AuthAnonymous}, "host"},
		{ServerConfig{Host: "target"}, "NTLM"},
		{ServerConfig{Host: "target", Username: "user"}, "NTLM"},
		{ServerConfig{Host: "target", Password: "fixture"}, "NTLM"},
		{ServerConfig{Host: "target", AuthMode: AuthAnonymous, Domain: "domain"}, "anonymous"},
		{ServerConfig{Host: "target", AuthMode: AuthAnonymous, Username: "user"}, "anonymous"},
		{ServerConfig{Host: "target", AuthMode: AuthAnonymous, Password: "fixture"}, "anonymous"},
		{ServerConfig{Host: "target", AuthMode: 99}, "unknown authentication mode"},
	} {
		// No class identifier can reach the network through Connect.
		_, connectErr := Connect(t.Context(), tc.cfg)
		_, discoveryErr := opcEnumConfig(t.Context(), tc.cfg)
		for _, err := range []error{connectErr, discoveryErr} {
			if err == nil || !strings.Contains(err.Error(), tc.want) ||
				strings.Contains(err.Error(), "fixture") {
				t.Fatalf("expected %q without credentials, got %v", tc.want, err)
			}
		}
	}
}

func TestServerIdentificationPrecedence(t *testing.T) {
	calls := 0
	resolve := func(_ context.Context, _ ServerConfig, name string) (string, error) {
		calls++
		if name != "Vendor.Server.1" {
			t.Fatal(name)
		}
		return opcEnumCLSID, nil
	}
	cfg, err := resolveServerConfig(
		context.Background(),
		ServerConfig{CLSID: "explicit", ProgID: "ignored"},
		resolve,
	)
	if err != nil || cfg.CLSID != "explicit" || calls != 0 {
		t.Fatalf("explicit CLSID resolved: %v %v", cfg, err)
	}
	cfg, err = resolveServerConfig(
		context.Background(),
		ServerConfig{ProgID: "Vendor.Server.1"},
		resolve,
	)
	if err != nil || cfg.CLSID != opcEnumCLSID || calls != 1 {
		t.Fatalf("ProgID not resolved: %v %v", cfg, err)
	}
	if _, err := resolveServerConfig(
		context.Background(),
		ServerConfig{},
		resolve,
	); err == nil ||
		calls != 1 {
		t.Fatal("missing identifier reached resolver")
	}
}
