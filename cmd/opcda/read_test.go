package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	opcda "github.com/dalugm/gopcda"
)

func TestReadTimestampPreservesFILETIMEPrecision(t *testing.T) {
	for _, tt := range []struct {
		instant time.Time
		utc     string
		millis  int64
	}{
		{time.Unix(0, -100), "1969-12-31T23:59:59.9999999Z", -1},
		{time.Unix(0, 100), "1970-01-01T00:00:00.0000001Z", 0},
		{time.Unix(-11644473600, 0), "1601-01-01T00:00:00Z", -11644473600000},
	} {
		row, err := formatReadResult(&opcda.ReadResult{SourceTimestamp: tt.instant})
		if err != nil || row.Timestamp != tt.utc || row.TimestampMS != tt.millis {
			t.Fatalf("timestamp for %v: %+v, %v", tt.instant, row, err)
		}
	}
}

func TestReadVariantTypes(t *testing.T) {
	for _, tt := range []struct {
		value       opcda.Variant
		variantType string
		jsonValue   string
	}{
		{opcda.Variant{Type: opcda.VTI4, Value: int32(7)}, "VT_I4", "7"},
		{opcda.Variant{Type: opcda.VTInt, Value: int32(7)}, "VT_INT", "7"},
		{opcda.Variant{Type: opcda.VTEmpty}, "VT_EMPTY", "null"},
		{opcda.Variant{Type: opcda.VTNull}, "VT_NULL", "null"},
		{opcda.Variant{Type: opcda.VTByRef | opcda.VTI4, Value: int32(7)}, "VT_BYREF | VT_I4", "7"},
	} {
		row, err := formatReadResult(&opcda.ReadResult{Variant: tt.value})
		if err != nil || row.VariantType != tt.variantType || string(row.Value) != tt.jsonValue {
			t.Fatalf("%s: got %+v, error=%v", tt.variantType, row, err)
		}
	}
}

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
		if err := printResult(
			&out,
			&opcda.ReadResult{Quality: opcda.Quality(tt.quality)},
		); err != nil {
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

type batchReadServer struct {
	fakeServer
	group  *fakeReadGroup
	groups int
	rate   time.Duration
}

func (s *batchReadServer) AddGroup(
	_ context.Context,
	_ string,
	rate time.Duration,
	_ float32,
) (commandGroup, error) {
	s.groups++
	s.rate = rate
	return s.group, nil
}

type fakeReadGroup struct {
	adds, reads      int
	removed          bool
	removeErr        error
	added, requested []string
	source           opcda.ReadSource
	rejected         error
	addErr           error
	results          []opcda.ReadResult
	readErr          error
}

func (g *fakeReadGroup) AddItems(_ context.Context, ids []string) ([]opcda.Item, error) {
	g.adds++
	g.added = ids
	items := make([]opcda.Item, len(ids))
	for i, id := range ids {
		items[i] = opcda.Item{ItemID: id}
		if id == "invalid" {
			items[i].Error = g.rejected
		}
	}
	return items, g.addErr
}

func (g *fakeReadGroup) ReadItems(
	_ context.Context,
	ids []string,
	source opcda.ReadSource,
) ([]opcda.ReadResult, error) {
	g.reads++
	g.requested, g.source = ids, source
	return g.results, g.readErr
}

func (g *fakeReadGroup) Remove(context.Context) error {
	g.removed = true
	return g.removeErr
}

func (g *fakeReadGroup) RevisedUpdateRate() time.Duration { return 600 * time.Millisecond }

func TestReadCommandPreservesBatchOrderAndPartialResults(t *testing.T) {
	rejected := &opcda.HRESULTError{Operation: "AddItems", ItemID: "invalid", Code: 0xc0040007}
	g := &fakeReadGroup{
		rejected: rejected,
		results: []opcda.ReadResult{
			{ItemID: "B", Variant: opcda.Variant{Type: opcda.VTI4, Value: int32(0)}, Quality: 0xc0},
			{
				ItemID:  "B",
				Variant: opcda.Variant{Type: opcda.VTInt, Value: int32(1)},
				Quality: 0xc0,
			},
		},
		readErr: context.DeadlineExceeded,
	}
	srv := &batchReadServer{group: g}
	var out, diag bytes.Buffer
	args := []string{"read", "B", "invalid", "B", "A"}
	err := run(t.Context(), args, func(k string) string {
		return map[string]string{"OPCDA_HOST": "host", "OPCDA_CLSID": "clsid"}[k]
	}, &out, &diag, func(context.Context, opcda.ServerConfig) (server, error) { return srv, nil }, nil)
	if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, rejected) ||
		!slices.Equal(g.added, args[1:]) || !slices.Equal(g.requested, []string{"B", "B", "A"}) ||
		g.source != opcda.SourceDevice || srv.groups != 1 || !srv.closed {
		t.Fatalf("error=%v group=%+v server=%+v", err, g, srv)
	}
	if strings.Contains(err.Error(), rejected.Error()) ||
		!strings.Contains(err.Error(), "read results without a value: 2") {
		t.Fatalf("batch summary: %v", err)
	}
	var results []struct {
		ItemID       string
		Value        *int
		VariantType  string
		QualityClass string
		Error        string
		Operation    string
		HRESULT      string
	}
	if err := json.Unmarshal(out.Bytes(), &results); err != nil {
		t.Fatal(err)
	}
	if len(results) != 4 || results[0].ItemID != "B" || results[0].Value == nil ||
		*results[0].Value != 0 || results[0].QualityClass != "good" ||
		results[0].VariantType != "VT_I4" || results[2].VariantType != "VT_INT" ||
		results[1].VariantType != "" || results[3].VariantType != "" ||
		results[1].HRESULT != "0xc0040007" || results[1].Operation != "AddItems" ||
		results[3].HRESULT != "" || results[3].Operation != "" ||
		results[1].ItemID != "invalid" || results[1].Error != rejected.Error() ||
		results[2].ItemID != "B" || results[2].Value == nil || *results[2].Value != 1 ||
		results[3].ItemID != "A" || results[3].Error == "" || results[3].Value != nil {
		t.Fatalf("unexpected output: %s", out.String())
	}
}

func TestReadCacheCommandKeepsSingleItemObject(t *testing.T) {
	g := &fakeReadGroup{
		results: []opcda.ReadResult{
			{ItemID: "A", Variant: opcda.Variant{Type: opcda.VTBool, Value: false}, Quality: 0xc0},
		},
	}
	srv := &batchReadServer{group: g}
	var out, diag bytes.Buffer
	err := run(t.Context(), []string{"read", "--source=cache", "A"}, func(k string) string {
		return map[string]string{"OPCDA_HOST": "host", "OPCDA_CLSID": "clsid"}[k]
	}, &out, &diag, func(context.Context, opcda.ServerConfig) (server, error) { return srv, nil }, nil)
	var result map[string]any
	if err != nil || json.Unmarshal(out.Bytes(), &result) != nil ||
		g.source != opcda.SourceCache || result["itemId"] != "A" || result["value"] != false {
		t.Fatalf("read error=%v source=%d output=%s", err, g.source, out.String())
	}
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
			ItemID:          "Pump.Value",
			Variant:         opcda.Variant{Type: opcda.VTR4, Value: float32(12.5)},
			Quality:         0x18,
			SourceTimestamp: time.UnixMilli(1000).UTC(),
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
		TimestampMS        int64
	}
	if err := json.Unmarshal(out.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.ItemID != "Pump.Value" || result.Value != 12.5 || result.Quality != "0x0018" ||
		result.QualityClass != "bad" || result.QualityDescription != "Bad (communication failure)" ||
		result.TimestampMS != 1000 {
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
				result: &opcda.ReadResult{
					ItemID:  "Pump.Value",
					Variant: opcda.Variant{Type: opcda.VTI4, Value: int32(1)},
				},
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

func TestBatchReadKeepsRegistrationFailuresOnCallError(t *testing.T) {
	rejected := &opcda.HRESULTError{Operation: "AddItems", Code: 0xc0040007}
	group := &fakeReadGroup{addErr: io.EOF, rejected: rejected}
	var out bytes.Buffer
	err := runRead(
		t.Context(),
		&batchReadServer{group: group},
		[]string{"invalid", "registered"},
		opcda.SourceDevice,
		&out,
	)
	var rows []struct {
		ItemID string
		errorOutput
	}
	if decodeErr := json.Unmarshal(out.Bytes(), &rows); decodeErr != nil {
		t.Fatal(decodeErr)
	}
	if !errors.Is(err, io.EOF) || !errors.Is(err, rejected) || group.requested != nil ||
		len(rows) != 2 ||
		rows[0].HRESULT != "0xc0040007" ||
		rows[1].Error != "read not attempted after registration failed" ||
		rows[1].HRESULT != "" {
		t.Fatalf("rows=%+v, error=%v", rows, err)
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
