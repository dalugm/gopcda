package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"strings"
	"testing"

	opcda "github.com/dalugm/gopcda"
)

func TestScalarWriteParsing(t *testing.T) {
	for _, tc := range []struct {
		kind, text string
		want       any
	}{
		{"bool", "true", true},
		{"bool", "false", false},
		{"int8", "-128", int8(-128)},
		{"int16", "-32768", int16(-32768)},
		{"int32", "-2147483648", int32(math.MinInt32)},
		{"int32", "1", int32(1)},
		{"int64", "-9223372036854775808", int64(math.MinInt64)},
		{"uint8", "255", uint8(255)},
		{"uint16", "65535", uint16(65535)},
		{"uint32", "4294967295", uint32(math.MaxUint32)},
		{"uint64", "18446744073709551615", uint64(math.MaxUint64)},
		{"string", "", ""},
		{"string", " a\x00b\U0001f680 ", " a\x00b\U0001f680 "},
	} {
		got, err := parseWriteValue(tc.text, tc.kind)
		if err != nil || got != tc.want {
			t.Fatalf("%s: %v (%T), %v", tc.kind, got, got, err)
		}
	}
	for _, tc := range [][2]string{
		{"int8", "128"},
		{"int8", "-129"},
		{"uint8", "256"},
		{"uint64", "-1"},
		{"uint64", "18446744073709551616"},
		{"int64", "9223372036854775808"},
		{"bool", "yes"},
		{"int", "2147483648"},
		{"uint", "4294967296"},
	} {
		if _, err := parseWriteValue(tc[1], tc[0]); err == nil {
			t.Fatalf("accepted %v", tc)
		}
	}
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
			return map[string]string{"OPCDA_HOST": "host", "OPCDA_CLSID": "clsid"}[k]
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
	for _, args := range [][]string{
		{"write", "A"},
		{"write", "A", "NaN"},
		{"write", "A", "Inf"},
		{"write", "A", "1e50"},
		{"write", "A", "2147483648", "int32"},
		{"write", "A", "abc"},
	} {
		assertRejectedBeforeConfig(t, args)
	}
}

func TestWriteFailureDoesNotRetryOrPrintSuccess(t *testing.T) {
	var out, diag bytes.Buffer
	want := errors.New("write denied")
	closeErr := errors.New("session cleanup failed")
	f := &fakeServer{err: want, closeErr: closeErr}
	err := run(context.Background(), []string{"write", "A", "12.5"}, func(k string) string {
		return map[string]string{"OPCDA_HOST": "host", "OPCDA_CLSID": "clsid"}[k]
	}, &out, &diag, func(context.Context, opcda.ServerConfig) (server, error) { return f, nil }, nil)
	if !errors.Is(err, want) || !errors.Is(err, closeErr) {
		t.Fatalf("lost write or cleanup error: %v", err)
	}
	if errors.Is(err, opcda.ErrWriteAcknowledged) || f.writes != 1 || !f.closed || out.Len() != 0 {
		t.Fatalf("%+v %v %s", f, err, out.String())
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
