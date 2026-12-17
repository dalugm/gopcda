package opcda

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestServerConfigFormatting(t *testing.T) {
	cfg := ServerConfig{Host: "target", Username: "user", Password: "private-fixture"}
	for _, v := range []any{cfg, &cfg} {
		for _, format := range []string{"%s", "%v", "%+v"} {
			if got := fmt.Sprintf(format, v); got != "user@target" {
				t.Errorf("%s for %T = %q", format, v, got)
			}
		}
		const want = `opcda.ServerConfig{Host: "target", Username: "user"}`
		if got := fmt.Sprintf("%#v", v); got != want {
			t.Errorf("%%#v for %T = %q, want %q", v, got, want)
		}
	}
}

func TestEmbeddedServerConfigJSON(t *testing.T) {
	type settings struct {
		ServerConfig
		Site    string
		Enabled bool
	}
	cfg := settings{
		ServerConfig: ServerConfig{Host: "target", Password: "private-fixture"},
		Site:         "A",
		Enabled:      true,
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "private-fixture") ||
		strings.Contains(string(data), "Password") {
		t.Fatal("password included in JSON")
	}
	var got settings
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	want := cfg
	want.Password = ""
	if got != want {
		t.Errorf(
			"unexpected JSON round trip: host=%q site=%q enabled=%t",
			got.Host,
			got.Site,
			got.Enabled,
		)
	}
}

func TestServerConfigIgnoresJSONPassword(t *testing.T) {
	const input = `{"Host":"target","Password":"from-json"}`
	cfg := ServerConfig{Password: "from-caller"}
	if err := json.Unmarshal([]byte(input), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Host != "target" || cfg.Password != "from-caller" {
		t.Fatal("expected JSON to update the host and preserve the caller's password")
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
