package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"testing"

	opcda "github.com/dalugm/gopcda"
)

func TestReadQualityOutput(t *testing.T) {
	for _, tt := range []struct {
		quality            uint16
		class, description string
	}{
		{0x00c0, "good", "Good"},
		{0xabdb, "good", "Good (local override)"},
		{0xff47, "uncertain", "Uncertain (last usable value)"},
		{0x0018, "bad", "Bad (communication failure)"},
		{0x0080, "reserved", "Reserved quality"},
	} {
		var out bytes.Buffer
		if err := printResult(&out, &opcda.ReadResult{Quality: int16(tt.quality)}); err != nil {
			t.Fatal(err)
		}
		var result map[string]any
		if err := json.Unmarshal(out.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if _, exists := result["qualityGood"]; exists {
			t.Fatal("obsolete boolean quality field remains")
		}
		if result["quality"] != fmt.Sprintf("0x%04X", tt.quality) ||
			result["qualityClass"] != tt.class || result["qualityDescription"] != tt.description {
			t.Fatalf("lost quality bits or meaning: %s", out.String())
		}
	}
}

type readResultServer struct {
	fakeServer
	result *opcda.ReadResult
}

func (s *readResultServer) ReadItem(_ context.Context, id string) (*opcda.ReadResult, error) {
	s.id = id
	return s.result, s.err
}

func TestReadCommandKeepsResultOnCleanupFailure(t *testing.T) {
	cleanupErr := errors.New("remove temporary group failed")
	f := &readResultServer{
		fakeServer: fakeServer{err: cleanupErr},
		result: &opcda.ReadResult{
			ItemID: "Pump.Value", Value: float32(12.5), Quality: 0x18, SourceTimestampMs: 1000,
		},
	}
	var out, diag bytes.Buffer
	err := run(t.Context(), []string{"read", "Pump.Value"}, func(k string) string {
		return map[string]string{"OPCDA_HOST": "host", "OPCDA_CLSID": "clsid"}[k]
	}, &out, &diag, func(context.Context, opcda.ServerConfig) (server, error) { return f, nil }, nil)
	if !errors.Is(err, cleanupErr) || !f.closed {
		t.Fatalf("error=%v closed=%v", err, f.closed)
	}
	var result struct {
		ItemID             string
		Value              float32
		Quality            string
		QualityClass       string
		QualityDescription string
		TimestampMs        int64
	}
	if err := json.Unmarshal(out.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.ItemID != "Pump.Value" || result.Value != 12.5 || result.Quality != "0x0018" ||
		result.QualityClass != "bad" || result.QualityDescription != "Bad (communication failure)" ||
		result.TimestampMs != 1000 {
		t.Fatalf("lost read result: %+v", result)
	}
}

type failingOutput struct{}

func (failingOutput) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestReadCommandsPreserveCleanupAndOutputErrors(t *testing.T) {
	cleanupErr := errors.New("release interface failed")
	for _, command := range []string{"read", "properties"} {
		t.Run(command, func(t *testing.T) {
			f := &readResultServer{
				fakeServer: fakeServer{err: cleanupErr},
				result:     &opcda.ReadResult{ItemID: "Pump.Value", Value: int32(1)},
			}
			p := &propertyServer{
				fakeServer: fakeServer{err: cleanupErr},
				properties: []opcda.ItemProperty{},
			}
			var srv server = f
			if command == "properties" {
				srv = p
			}
			err := run(t.Context(), []string{command, "Pump.Value"}, func(k string) string {
				return map[string]string{"OPCDA_HOST": "host", "OPCDA_CLSID": "clsid"}[k]
			}, failingOutput{}, io.Discard,
				func(context.Context, opcda.ServerConfig) (server, error) { return srv, nil }, nil)
			if !errors.Is(err, cleanupErr) || !errors.Is(err, io.ErrClosedPipe) {
				t.Fatalf("lost cleanup or output error: %v", err)
			}
		})
	}
}
