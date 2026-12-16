package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	opcda "github.com/dalugm/gopcda"
)

func TestAuthenticationFailureDoesNotChangeMode(t *testing.T) {
	denied := errors.New("access denied")
	for _, tc := range []struct {
		mode string
		want opcda.AuthMode
	}{
		{"ntlm", opcda.AuthNTLM},
		{"anonymous", opcda.AuthAnonymous},
	} {
		env := map[string]string{
			"OPCDA_HOST":  "host",
			"OPCDA_CLSID": "clsid",
			"OPCDA_AUTH":  tc.mode,
		}
		if tc.want == opcda.AuthNTLM {
			env["OPCDA_USERNAME"], env["OPCDA_PASSWORD"] = "operator", "fixture"
		}
		var attempts int
		var diag bytes.Buffer
		err := run(t.Context(), []string{"status"}, func(key string) string { return env[key] },
			io.Discard, &diag, func(_ context.Context, cfg opcda.ServerConfig) (server, error) {
				attempts++
				if cfg.AuthMode != tc.want {
					t.Fatalf("unexpected authentication mode %d", cfg.AuthMode)
				}
				return nil, denied
			}, nil)
		if !errors.Is(err, denied) || attempts != 1 || strings.Contains(diag.String(), "fixture") ||
			strings.Contains(diag.String(), "Anonymous RPC") != (tc.want == opcda.AuthAnonymous) {
			t.Fatalf("attempts=%d err=%v diagnostics=%q", attempts, err, diag.String())
		}
	}
}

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

func TestAuthenticationSelection(t *testing.T) {
	env := map[string]string{"OPCDA_HOST": "server.test", "OPCDA_CLSID": "clsid"}
	getenv := func(key string) string { return env[key] }
	for _, cmd := range []string{"status", "resolve"} {
		for mode, want := range map[string]opcda.AuthMode{
			"": opcda.AuthNTLM, "ntlm": opcda.AuthNTLM, "anonymous": opcda.AuthAnonymous,
		} {
			env["OPCDA_AUTH"] = mode
			cfg, _, err := loadConfig(cmd, getenv)
			if err != nil || cfg.AuthMode != want {
				t.Fatalf("%s mode %q: got %d, err=%v", cmd, mode, cfg.AuthMode, err)
			}
		}
		env["OPCDA_AUTH"] = "anonymous"
		for _, key := range []string{"OPCDA_USERNAME", "OPCDA_PASSWORD", "OPCDA_DOMAIN"} {
			env[key] = "fixture"
			_, _, err := loadConfig(cmd, getenv)
			delete(env, key)
			if err == nil || !strings.Contains(err.Error(), key) ||
				strings.Contains(err.Error(), "fixture") {
				t.Fatalf("%s accepted mixed anonymous credentials or disclosed them: %v", cmd, err)
			}
		}
		env["OPCDA_AUTH"] = "invalid"
		if _, _, err := loadConfig(
			cmd,
			getenv,
		); err == nil ||
			!strings.Contains(err.Error(), "OPCDA_AUTH") {
			t.Fatal("invalid mode accepted")
		}
	}
}

func TestRequestSizeConfiguration(t *testing.T) {
	for _, tt := range []struct {
		cmd, key string
	}{
		{"read", "OPCDA_BATCH_SIZE"},
		{"watch", "OPCDA_BATCH_SIZE"},
		{"browse", "OPCDA_BROWSE_PAGE_SIZE"},
	} {
		env := map[string]string{
			"OPCDA_HOST": "host", "OPCDA_CLSID": "clsid",
			"OPCDA_BATCH_SIZE": "ignored", "OPCDA_BROWSE_PAGE_SIZE": "ignored",
		}
		getenv := func(key string) string { return env[key] }
		for value, want := range map[string]int{"": 0, "1": 1, "256": 256, "1024": 1024} {
			env[tt.key] = value
			cfg, _, err := loadConfig(tt.cmd, getenv)
			wantBatch, wantPage := want, 0
			if tt.cmd == "browse" {
				wantBatch, wantPage = 0, want
			}
			if err != nil || cfg.BatchSize != wantBatch || cfg.BrowsePageSize != wantPage {
				t.Fatalf("%s %s=%q: batch=%d page=%d err=%v",
					tt.cmd, tt.key, value, cfg.BatchSize, cfg.BrowsePageSize, err)
			}
		}
		for _, value := range []string{"0", "-1", "4294967296", "1.5", "bad"} {
			env[tt.key] = value
			_, _, err := loadConfig(tt.cmd, getenv)
			if err == nil || !strings.Contains(err.Error(), tt.key) {
				t.Fatalf("%s accepted %s=%q: %v", tt.cmd, tt.key, value, err)
			}
		}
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
