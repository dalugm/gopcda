package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"strings"
	"testing"
	"time"

	opcda "github.com/dalugm/gopcda"
)

type fakeServer struct {
	browses     int
	written     any
	writes      int
	writeStatus opcda.WriteStatus
	closed      bool
	id          string
	filter      string
	mode        string
	parent      string
	err         error
	closeErr    error
}

func (f *fakeServer) GetServerStatus(context.Context) (*opcda.ServerStatus, error) {
	return &opcda.ServerStatus{VendorInfo: "SUPCON"}, f.err
}

func (f *fakeServer) Capabilities(context.Context) (opcda.ServerCapabilities, error) {
	return opcda.ServerCapabilities{BrowseAddressSpace: true, ItemIO: true}, f.err
}

func (f *fakeServer) QueryOrganization(context.Context) (opcda.NamespaceOrganization, error) {
	return opcda.NamespaceHierarchical, f.err
}

func (f *fakeServer) BrowseItemIDsFiltered(_ context.Context, filter string) ([]string, error) {
	f.browses++
	f.filter = filter
	return []string{"A", "B"}, f.err
}

func (f *fakeServer) BrowseBranches(_ context.Context, parent, filter string) ([]string, error) {
	f.mode, f.parent, f.filter = "branches", parent, filter
	return []string{"Zone#1"}, f.err
}

func (f *fakeServer) BrowseLeaves(_ context.Context, parent, filter string) ([]string, error) {
	f.mode, f.parent, f.filter = "leaves", parent, filter
	return []string{"Tag[42]"}, f.err
}

func (f *fakeServer) ReadItem(_ context.Context, id string) (*opcda.ReadResult, error) {
	f.id = id
	if f.err != nil {
		return nil, f.err
	}
	return &opcda.ReadResult{
		ItemID:            id,
		Value:             float32(12.5),
		Quality:           0x18,
		SourceTimestampMs: 1000,
	}, nil
}

func TestCommands(t *testing.T) {
	for _, args := range [][]string{{"status"}, {"browse"}, {"browse", "--organization"}, {"browse", "--filter", "Pump.*"}, {"read", "13HAD10CT_AVE.VALUE"}} {
		var out, diag bytes.Buffer
		f := &fakeServer{}
		err := run(
			context.Background(),
			args,
			func(k string) string { return map[string]string{"OPCDA_HOST": "host", "OPCDA_CLSID": "clsid"}[k] },
			&out,
			&diag,
			func(ctx context.Context, cfg opcda.ServerConfig) (server, error) {
				if _, ok := ctx.Deadline(); !ok {
					t.Fatal("missing timeout")
				}
				return f, nil
			},
			nil,
		)
		if err != nil || !f.closed {
			t.Fatalf("%v closed=%v", err, f.closed)
		}
		switch args[0] {
		case "status":
			if !strings.Contains(out.String(), "SUPCON") {
				t.Fatal(out.String())
			}
		case "browse":
			if len(args) == 2 {
				if out.String() != "hierarchical\n" || f.browses != 0 {
					t.Fatalf("output = %q, flat browse calls = %d", out.String(), f.browses)
				}
				break
			}
			wantFilter := ""
			if len(args) == 3 {
				wantFilter = args[2]
			}
			if f.filter != wantFilter || out.String() != "A\nB\n" ||
				!strings.Contains(diag.String(), "2 unique") {
				t.Fatal(out.String(), diag.String())
			}
		case "read":
			var value map[string]any
			if err := json.Unmarshal(out.Bytes(), &value); err != nil {
				t.Fatal(err)
			}
			if f.id != args[1] || value["value"] != 12.5 || value["qualityClass"] != "bad" ||
				value["qualityDescription"] != "Bad (communication failure)" ||
				value["quality"] != "0x0018" ||
				value["timestamp"] != "1970-01-01T00:00:01Z" {
				t.Fatal(value)
			}
		}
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
		var got map[string]bool
		want := map[string]bool{
			"IOPCBrowseServerAddressSpace": true, "IOPCItemProperties": false,
			"IOPCBrowse": false, "IOPCItemIO": true,
		}
		if err := json.Unmarshal(out.Bytes(), &got); err != nil || !maps.Equal(got, want) {
			t.Fatalf("capabilities = %s, err = %v", out.String(), err)
		}
	}
}

func TestCommandsRejectInvalidOptionsBeforeConnecting(t *testing.T) {
	for _, args := range [][]string{
		{"capabilities", "extra"},
		{"read", "--source", "invalid", "A"},
		{"read", "--source", "cache"},
		{"browse", "--filter"},
		{"browse", "--filter", "Pump.*", "unexpected"},
		{"browse", "--organization", "--filter", "Pump.*"},
		{"browse", "--filter=", "--organization"},
		{"browse", "--branches", "--leaves"},
		{"browse", "--organization", "--branches"},
		{"browse", "--organization", "parent"},
		{"browse", "--leaves", "parent", "extra"},
		{"browse", "--leaves", ""},
		{"browse", "--branches", "--filter", "Area*", ""},
	} {
		err := run(t.Context(), args, func(string) string { return "configured" }, &bytes.Buffer{},
			&bytes.Buffer{}, func(context.Context, opcda.ServerConfig) (server, error) {
				t.Fatalf("connected for invalid arguments: %v", args)
				return nil, nil
			}, nil)
		if err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
}

func TestBrowseOneLevel(t *testing.T) {
	for _, tt := range []struct {
		args                         []string
		mode, parent, filter, output string
	}{
		{[]string{"browse", "--branches"}, "branches", "", "", "Zone#1\n"},
		{[]string{"browse", "--leaves"}, "leaves", "", "", "Tag[42]\n"},
		{[]string{"browse", "--branches", "--filter", "Area*", "Zone#1"}, "branches", "Zone#1", "Area*", "Zone#1\n"},
		{[]string{"browse", "--leaves", "--filter", "Tag*", "Zone#1"}, "leaves", "Zone#1", "Tag*", "Tag[42]\n"},
	} {
		var out, diag bytes.Buffer
		f := &fakeServer{}
		err := run(t.Context(), tt.args, func(k string) string {
			return map[string]string{"OPCDA_HOST": "host", "OPCDA_CLSID": "clsid"}[k]
		}, &out, &diag, func(context.Context, opcda.ServerConfig) (server, error) { return f, nil }, nil)
		if err != nil || !f.closed || f.browses != 0 {
			t.Fatalf("%v: closed=%v flat calls=%d err=%v", tt.args, f.closed, f.browses, err)
		}
		if f.mode != tt.mode || f.parent != tt.parent || f.filter != tt.filter ||
			out.String() != tt.output {
			t.Fatalf("%v: server=%+v output=%q err=%v", tt.args, f, out.String(), err)
		}
	}
}

func TestHelpSkipsConfiguration(t *testing.T) {
	for _, args := range [][]string{{"--help"}, {"-h"}, {"help"}, {"read", "-h"}, {"browse", "--help"}} {
		var out, diag bytes.Buffer
		err := run(t.Context(), args, func(string) string {
			t.Fatal("read configuration for help")
			return ""
		}, &out, &diag, nil, nil)
		if err != nil || out.String() != usage+"\n" || diag.Len() != 0 {
			t.Fatalf("%v: err=%v out=%q diagnostics=%q", args, err, out.String(), diag.String())
		}
	}
}

func TestValidationBeforeConnecting(t *testing.T) {
	for _, args := range [][]string{nil, {"other"}, {"read"}, {"read", "A", "B"}, {"browse", "extra"}, {"status"}} {
		var out, diag bytes.Buffer
		err := run(
			context.Background(),
			args,
			func(string) string { return "" },
			&out,
			&diag,
			func(context.Context, opcda.ServerConfig) (server, error) {
				t.Fatal("unexpected connection")
				return nil, nil
			},
			nil,
		)
		if err == nil {
			t.Fatal("accepted invalid input")
		}
	}
}

func TestReadFailureClosesAndPrintsNoResult(t *testing.T) {
	var out, diag bytes.Buffer
	want := errors.New("unknown item")
	f := &fakeServer{err: want}
	err := run(context.Background(), []string{"read", "missing"}, func(k string) string {
		return map[string]string{"OPCDA_HOST": "host", "OPCDA_CLSID": "clsid"}[k]
	}, &out, &diag, func(context.Context, opcda.ServerConfig) (server, error) { return f, nil }, nil)

	if !errors.Is(err, want) || !f.closed || out.Len() != 0 {
		t.Fatalf("err=%v closed=%v output=%q", err, f.closed, out.String())
	}
}

func (f *fakeServer) WriteItemWithStatus(
	_ context.Context,
	id string,
	value any,
) (opcda.WriteStatus, error) {
	f.id = id
	f.written = value
	f.writes++
	return f.writeStatus, f.err
}

func TestClampedWriteConfirmation(t *testing.T) {
	cleanupErr := errors.New("temporary group cleanup failed")
	for _, writeErr := range []error{nil, errors.Join(opcda.ErrWriteAcknowledged, cleanupErr)} {
		srv := &fakeServer{writeStatus: opcda.WriteClamped, err: writeErr}
		var out bytes.Buffer
		err := run(t.Context(), []string{"write", "A", "12.5"}, func(k string) string {
			return map[string]string{"OPCDA_HOST": "host", "OPCDA_CLSID": "clsid"}[k]
		}, &out, io.Discard, func(context.Context, opcda.ServerConfig) (server, error) { return srv, nil }, nil)
		var row struct {
			Value                 float64
			Acknowledged, Clamped bool
		}
		if outputErr := json.Unmarshal(out.Bytes(), &row); outputErr != nil {
			t.Fatal(outputErr)
		}
		if !errors.Is(err, writeErr) || !row.Acknowledged || !row.Clamped || row.Value != 12.5 ||
			srv.writes != 1 || !srv.closed {
			t.Fatalf(
				"write confirmation=%+v error=%v writes=%d closed=%t",
				row,
				err,
				srv.writes,
				srv.closed,
			)
		}
	}
}

func TestFloatWriteCommand(t *testing.T) {
	for _, kind := range []string{"float32", "float64"} {
		var out, diag bytes.Buffer
		f := &fakeServer{}
		args := []string{"write", "TEST.VALUE", "12.5"}
		if kind == "float64" {
			args = append(args, kind)
		}
		err := run(context.Background(), args, func(k string) string {
			if k == "OPCDA_TIMEOUT" || k == "OPCDA_NETWORK_TIMEOUT" {
				return "180s"
			}
			return "x"
		}, &out, &diag, func(context.Context, opcda.ServerConfig) (server, error) { return f, nil }, nil)
		if err != nil || f.writes != 1 || f.id != "TEST.VALUE" || !f.closed {
			t.Fatalf("%+v %v", f, err)
		}
		if kind == "float32" {
			if f.written != float32(12.5) {
				t.Fatal(f.written)
			}
		} else if f.written != float64(12.5) {
			t.Fatal(f.written)
		}
		if !strings.Contains(out.String(), `"acknowledged":true`) {
			t.Fatal(out.String())
		}
	}
}

func TestWriteInvalidValuesNeverConnect(t *testing.T) {
	for _, args := range [][]string{{"write", "A"}, {"write", "A", "NaN"}, {"write", "A", "Inf"}, {"write", "A", "1e50"}, {"write", "A", "1", "int32"}, {"write", "A", "abc"}} {
		err := run(
			context.Background(),
			args,
			func(string) string { return "" },
			&bytes.Buffer{},
			&bytes.Buffer{},
			func(context.Context, opcda.ServerConfig) (server, error) {
				t.Fatal("connected for invalid write")
				return nil, nil
			},
			nil,
		)
		if err == nil {
			t.Fatal(args)
		}
	}
}

func TestWriteFailureDoesNotRetryOrPrintSuccess(t *testing.T) {
	var out, diag bytes.Buffer
	want := errors.New("write denied")
	closeErr := errors.New("session cleanup failed")
	f := &fakeServer{err: want, closeErr: closeErr}
	err := run(context.Background(), []string{"write", "A", "12.5"}, func(k string) string {
		if k == "OPCDA_TIMEOUT" || k == "OPCDA_NETWORK_TIMEOUT" {
			return "180s"
		}
		return "x"
	}, &out, &diag, func(context.Context, opcda.ServerConfig) (server, error) { return f, nil }, nil)
	if !errors.Is(err, want) || !errors.Is(err, closeErr) {
		t.Fatalf("lost write or cleanup error: %v", err)
	}
	if errors.Is(err, opcda.ErrWriteAcknowledged) || f.writes != 1 || !f.closed || out.Len() != 0 {
		t.Fatalf("%+v %v %s", f, err, out.String())
	}
}

func (f *fakeServer) AddGroup(
	context.Context,
	string,
	time.Duration,
	float32,
) (commandGroup, error) {
	return nil, errors.New("not expected in this test")
}

func (f *fakeServer) Close(context.Context) error { f.closed = true; return f.closeErr }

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

func TestWriteCommandPreservesAcknowledgementAfterLocalFailure(t *testing.T) {
	closeErr := errors.New("session cleanup failed")
	for _, tt := range []struct {
		name                string
		out                 io.Writer
		outputErr, closeErr error
	}{
		{"confirmation output", failingOutput{}, io.ErrClosedPipe, nil},
		{"session close", io.Discard, nil, closeErr},
		{"both", failingOutput{}, io.ErrClosedPipe, closeErr},
	} {
		t.Run(tt.name, func(t *testing.T) {
			srv := &fakeServer{closeErr: tt.closeErr}
			err := run(t.Context(), []string{"write", "A", "1"}, func(k string) string {
				return map[string]string{"OPCDA_HOST": "host", "OPCDA_CLSID": "clsid"}[k]
			}, tt.out, io.Discard, func(context.Context, opcda.ServerConfig) (server, error) { return srv, nil }, nil)
			if !errors.Is(err, opcda.ErrWriteAcknowledged) || srv.writes != 1 || !srv.closed ||
				(tt.outputErr != nil && !errors.Is(err, tt.outputErr)) || (tt.closeErr != nil && !errors.Is(err, tt.closeErr)) {
				t.Fatalf("result=%v, writes=%d, closed=%t", err, srv.writes, srv.closed)
			}
		})
	}
}
