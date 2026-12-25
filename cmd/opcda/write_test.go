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
		want       opcda.Variant
	}{
		{"bool", "true", opcda.Variant{Type: opcda.VTBool, Value: true}},
		{"bool", "false", opcda.Variant{Type: opcda.VTBool, Value: false}},
		{"int8", "-128", opcda.Variant{Type: opcda.VTI1, Value: int8(-128)}},
		{"int16", "-32768", opcda.Variant{Type: opcda.VTI2, Value: int16(-32768)}},
		{"int32", "-2147483648", opcda.Variant{Type: opcda.VTI4, Value: int32(math.MinInt32)}},
		{"int32", "1", opcda.Variant{Type: opcda.VTI4, Value: int32(1)}},
		{"int64", "-9223372036854775808", opcda.Variant{Type: opcda.VTI8, Value: int64(math.MinInt64)}},
		{"uint8", "255", opcda.Variant{Type: opcda.VTUI1, Value: uint8(255)}},
		{"uint16", "65535", opcda.Variant{Type: opcda.VTUI2, Value: uint16(65535)}},
		{"uint32", "4294967295", opcda.Variant{Type: opcda.VTUI4, Value: uint32(math.MaxUint32)}},
		{"uint64", "18446744073709551615", opcda.Variant{Type: opcda.VTUI8, Value: uint64(math.MaxUint64)}},
		{"string", "", opcda.Variant{Type: opcda.VTBSTR, Value: ""}},
		{"string", " a\x00b\U0001f680 ", opcda.Variant{Type: opcda.VTBSTR, Value: " a\x00b\U0001f680 "}},
	} {
		got, err := parseWriteValue(tc.text, tc.kind)
		if err != nil || got != tc.want {
			t.Fatalf("%s: %v (%T), %v", tc.kind, got, got, err)
		}
	}
	for _, tc := range [][2]string{
		{"int8", "128"},
		{"int8", "-129"},
		{"int16", "32768"},
		{"int32", "-2147483649"},
		{"uint8", "256"},
		{"uint16", "65536"},
		{"uint32", "4294967296"},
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

func TestReadAndWriteValueFields(t *testing.T) {
	for _, tt := range []struct {
		kind, text, typeName, variantType, jsonValue string
	}{
		{"int", "42", "int32", "VT_INT", "42"},
		{"int32", "42", "int32", "VT_I4", "42"},
		{"uint", "42", "uint32", "VT_UINT", "42"},
		{"uint32", "42", "uint32", "VT_UI4", "42"},
		{"empty", "", "<nil>", "VT_EMPTY", "null"},
		{"null", "null", "<nil>", "VT_NULL", "null"},
		{"decimal", "12.50", "opcda.Decimal", "VT_DECIMAL", `"12.50"`},
	} {
		t.Run(tt.kind, func(t *testing.T) {
			v, err := parseWriteValue(tt.text, tt.kind)
			if err != nil {
				t.Fatal(err)
			}
			var read, write bytes.Buffer
			srv := &fakeServer{}
			if err := runWrite(t.Context(), srv, "A", v, &write); err != nil {
				t.Fatal(err)
			}
			if srv.writes != 1 || srv.written != v {
				t.Fatalf("writes=%d value=%#v, want %+v", srv.writes, srv.written, v)
			}
			if err := printResult(&read, &opcda.ReadResult{ItemID: "A", Variant: v}); err != nil {
				t.Fatal(err)
			}
			for _, out := range []*bytes.Buffer{&read, &write} {
				var row struct {
					Value       json.RawMessage `json:"value"`
					Type        string          `json:"type"`
					VariantType string          `json:"variantType"`
				}
				if err := json.Unmarshal(out.Bytes(), &row); err != nil {
					t.Fatal(err)
				}
				if row.Type != tt.typeName || row.VariantType != tt.variantType ||
					string(row.Value) != tt.jsonValue {
					t.Fatalf("unexpected value fields: %s", out)
				}
			}
		})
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
			if f.written != (opcda.Variant{Type: opcda.VTR4, Value: float32(12.5)}) {
				t.Fatal(f.written)
			}
		} else if f.written != (opcda.Variant{Type: opcda.VTR8, Value: float64(12.5)}) {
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
