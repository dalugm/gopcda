package main

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	opcda "github.com/dalugm/gopcda"
)

func TestProgIDConnectionConfiguration(t *testing.T) {
	err := run(context.Background(), []string{"status"}, func(k string) string {
		return map[string]string{"OPCDA_HOST": "target", "OPCDA_PROGID": "Vendor.Server.1", "OPCDA_USERNAME": "operator", "OPCDA_PASSWORD": "test-password"}[k]
	}, io.Discard, io.Discard, func(_ context.Context, cfg opcda.ServerConfig) (server, error) {
		if cfg.ProgID != "Vendor.Server.1" || cfg.CLSID != "" || cfg.Username != "operator" ||
			cfg.Password != "test-password" {
			t.Fatalf("incorrect config: %v", cfg)
		}
		return &fakeServer{}, nil
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
}

func TestNetworkTimeoutConfiguration(t *testing.T) {
	for _, tt := range []struct {
		value string
		want  time.Duration
	}{
		{"", opcda.DefaultNetworkTimeout},
		{"30s", 30 * time.Second},
	} {
		for _, command := range []string{"status", "resolve"} {
			cfg, timeout, err := loadConfig(command, func(k string) string {
				return map[string]string{
					"OPCDA_HOST": "host", "OPCDA_CLSID": "clsid", "OPCDA_NETWORK_TIMEOUT": tt.value,
				}[k]
			})
			if err != nil || timeout != 180*time.Second || cfg.NetworkTimeout != tt.want {
				t.Fatalf(
					"%s: command=%s network=%s error=%v",
					command,
					timeout,
					cfg.NetworkTimeout,
					err,
				)
			}
		}
	}
	for _, value := range []string{"0", "0s", "-1s", "bad"} {
		err := run(t.Context(), []string{"status"}, func(k string) string {
			return map[string]string{
				"OPCDA_HOST": "host", "OPCDA_CLSID": "clsid", "OPCDA_NETWORK_TIMEOUT": value,
			}[k]
		}, io.Discard, io.Discard, func(context.Context, opcda.ServerConfig) (server, error) {
			t.Fatal("invalid timeout reached connection setup")
			return nil, nil
		}, nil)
		if err == nil || !strings.Contains(err.Error(), "OPCDA_NETWORK_TIMEOUT") {
			t.Fatalf("invalid network timeout %q not rejected: %v", value, err)
		}
	}
}
