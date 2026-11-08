package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"testing"

	opcda "github.com/dalugm/gopcda"
)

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
		ItemID      string
		Value       float32
		Quality     string
		QualityGood bool
		TimestampMs int64
	}
	if err := json.Unmarshal(out.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.ItemID != "Pump.Value" || result.Value != 12.5 || result.Quality != "0x0018" ||
		result.QualityGood || result.TimestampMs != 1000 {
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
