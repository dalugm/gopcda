package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	opcda "github.com/dalugm/gopcda"
)

func TestServersCommand(t *testing.T) {
	for _, configured := range []bool{false, true} {
		var out, diag bytes.Buffer
		env := map[string]string{
			"OPCDA_HOST":            "host",
			"OPCDA_DOMAIN":          "domain",
			"OPCDA_USERNAME":        "user",
			"OPCDA_PASSWORD":        "test-password",
			"OPCDA_TIMEOUT":         "2s",
			"OPCDA_NETWORK_TIMEOUT": "30s",
		}
		if configured {
			env["OPCDA_CLSID"], env["OPCDA_PROGID"] = "ignored", "Ignored.Server"
		}
		const id = "12345678-1234-1234-1234-123456789abc"
		err := run(
			t.Context(),
			[]string{"servers"},
			func(k string) string { return env[k] },
			&out,
			&diag,
			nil,
			func(ctx context.Context, cfg opcda.ServerConfig) ([]opcda.ServerRegistration, error) {
				deadline, ok := ctx.Deadline()
				if !ok || time.Until(deadline) > 2*time.Second {
					t.Fatal("missing configured timeout")
				}
				if cfg.Host != "host" || cfg.Domain != "domain" || cfg.Username != "user" ||
					cfg.Password != "test-password" ||
					cfg.CLSID != "" ||
					cfg.ProgID != "" ||
					cfg.NetworkTimeout != 30*time.Second {
					t.Fatal("incorrect discovery parameters")
				}
				return []opcda.ServerRegistration{
					{
						CLSID: id, ProgID: "Example.Server.1", Description: "Example",
						RegisteredVersions: []string{"1.0", "3.0"},
					},
				}, nil
			},
		)
		var rows []registrationOutput
		if err != nil || json.Unmarshal(out.Bytes(), &rows) != nil || len(rows) != 1 ||
			rows[0].CLSID != id || rows[0].ProgID != "Example.Server.1" ||
			!slices.Equal(rows[0].RegisteredVersions, []string{"1.0", "3.0"}) ||
			rows[0].Description != "Example" || !strings.Contains(diag.String(), "host") {
			t.Fatalf("err=%v out=%q diag=%q", err, out.String(), diag.String())
		}
	}
}

func TestServersValidation(t *testing.T) {
	for _, tc := range []struct {
		args          []string
		host, timeout string
	}{
		{[]string{"resolve", "Example.Server"}, "host", ""},
		{[]string{"servers", "extra"}, "host", ""},
		{[]string{"servers"}, "", ""},
		{[]string{"servers"}, "host", "bad"},
		{[]string{"status"}, "host", ""},
	} {
		err := run(
			t.Context(),
			tc.args,
			func(k string) string { return map[string]string{"OPCDA_HOST": tc.host, "OPCDA_TIMEOUT": tc.timeout}[k] },
			io.Discard,
			io.Discard,
			nil,
			func(context.Context, opcda.ServerConfig) ([]opcda.ServerRegistration, error) {
				t.Fatal("unexpected lookup")
				return nil, nil
			},
		)
		if err == nil {
			t.Fatalf("accepted invalid input: %v", tc.args)
		}
	}
}

func TestServersFailurePrintsNoResult(t *testing.T) {
	var out bytes.Buffer
	want := errors.New("lookup failed")
	err := run(
		t.Context(),
		[]string{"servers"},
		func(k string) string {
			if k == "OPCDA_HOST" {
				return "host"
			}
			return ""
		},
		&out,
		io.Discard,
		nil,
		func(context.Context, opcda.ServerConfig) ([]opcda.ServerRegistration, error) { return nil, want },
	)
	if !errors.Is(err, want) || out.Len() != 0 {
		t.Fatalf("err=%v out=%q", err, out.String())
	}
}

func TestPrintServersEmptyAndPartialResults(t *testing.T) {
	var out bytes.Buffer
	if err := printServers(&out, nil); err != nil || out.String() != "[]\n" {
		t.Fatalf("empty result: %q, %v", out.String(), err)
	}
	out.Reset()
	want := &opcda.HRESULTError{Operation: "OPCEnum GetClassDetails", Code: 0x80004005}
	err := printServers(&out, []opcda.ServerRegistration{
		{CLSID: "a", RegisteredVersions: []string{"2.0"}, Error: want},
		{CLSID: "b", RegisteredVersions: []string{"3.0"}, ProgID: "Example.Server.1"},
	})
	var rows []registrationOutput
	if !errors.Is(err, want) || json.Unmarshal(out.Bytes(), &rows) != nil || len(rows) != 2 ||
		rows[0].CLSID != "a" || rows[0].HRESULT != "0x80004005" ||
		!slices.Equal(rows[0].RegisteredVersions, []string{"2.0"}) ||
		rows[1].ProgID != "Example.Server.1" {
		t.Fatalf("partial result: %q, %v", out.String(), err)
	}
}

func TestCapabilitiesCommand(t *testing.T) {
	for _, probeErr := range []error{nil, errors.New("probe failed")} {
		f := &fakeServer{err: probeErr}
		var out bytes.Buffer
		err := run(t.Context(), []string{"capabilities"}, func(k string) string {
			return map[string]string{"OPCDA_HOST": "host", "OPCDA_CLSID": "clsid"}[k]
		}, &out, io.Discard, func(context.Context, opcda.ServerConfig) (server, error) {
			return f, nil
		}, nil)
		if !errors.Is(err, probeErr) || !f.closed {
			t.Fatalf("err = %v, closed = %v", err, f.closed)
		}
		if probeErr != nil {
			if out.Len() != 0 {
				t.Fatalf("unexpected output on error: %s", out.String())
			}
			continue
		}
		var got map[string]json.RawMessage
		if err := json.Unmarshal(out.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		for name, want := range map[string]string{
			"IOPCBrowseServerAddressSpace": "true", "IOPCItemProperties": "false",
			"IOPCBrowse": "false", "IOPCItemIO": "true",
		} {
			if string(got[name]) != want {
				t.Fatalf("%s: got %s, want %s", name, got[name], want)
			}
		}
		var grouped map[string][]string
		want := map[string][]string{
			"1.0": {"IOPCBrowseServerAddressSpace"},
			"2.0": {"IOPCBrowseServerAddressSpace"},
			"3.0": {"IOPCItemIO"},
		}
		if err := json.Unmarshal(got["availableInterfacesByVersion"], &grouped); err != nil ||
			!maps.EqualFunc(grouped, want, slices.Equal[[]string]) {
			t.Fatalf("unexpected interface groups: %s, err = %v", out.String(), err)
		}
	}
}

func TestAvailableInterfacesByVersion(t *testing.T) {
	for _, tc := range []struct {
		caps opcda.ServerCapabilities
		want map[string][]string
	}{
		{
			opcda.ServerCapabilities{BrowseAddressSpace: true, ItemProperties: true},
			map[string][]string{
				"1.0": {"IOPCBrowseServerAddressSpace"},
				"2.0": {"IOPCBrowseServerAddressSpace", "IOPCItemProperties"},
				"3.0": {},
			},
		},
		{
			opcda.ServerCapabilities{Browse: true, ItemIO: true},
			map[string][]string{"1.0": {}, "2.0": {}, "3.0": {"IOPCBrowse", "IOPCItemIO"}},
		},
		{
			opcda.ServerCapabilities{},
			map[string][]string{"1.0": {}, "2.0": {}, "3.0": {}},
		},
	} {
		var out bytes.Buffer
		if err := printCapabilities(&out, tc.caps); err != nil {
			t.Fatal(err)
		}
		var got struct {
			Available map[string][]string `json:"availableInterfacesByVersion"`
		}
		if err := json.Unmarshal(out.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		for version, names := range tc.want {
			have := got.Available[version]
			if have == nil || !slices.Equal(have, names) {
				t.Fatalf("DA %s: want %v, output %s", version, names, out.String())
			}
		}
	}
}

type blockedStatusServer struct{ fakeServer }

func (s *blockedStatusServer) GetServerStatus(
	ctx context.Context,
) (*opcda.ServerStatus, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestStatusUsesCommandDeadline(t *testing.T) {
	s := &blockedStatusServer{}
	var out, diag bytes.Buffer
	err := run(context.Background(), []string{"status"}, func(k string) string {
		return map[string]string{"OPCDA_HOST": "host", "OPCDA_CLSID": "clsid", "OPCDA_TIMEOUT": "10ms"}[k]
	}, &out, &diag, func(context.Context, opcda.ServerConfig) (server, error) { return s, nil }, nil)
	if !errors.Is(err, context.DeadlineExceeded) || !s.closed || out.Len() != 0 {
		t.Fatal(err, s.closed, out.String())
	}
}
