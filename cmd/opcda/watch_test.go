package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	opcda "github.com/dalugm/gopcda"
)

func runTestWatch(t *testing.T, srv *batchReadServer, out io.Writer, args ...string) error {
	t.Helper()
	err := run(t.Context(), append([]string{"watch"}, args...), func(k string) string {
		return map[string]string{"OPCDA_HOST": "host", "OPCDA_CLSID": "clsid"}[k]
	}, out, io.Discard, func(context.Context, opcda.ServerConfig) (server, error) {
		return srv, nil
	}, nil)
	if !srv.closed || !srv.group.removed || srv.groups != 1 || srv.group.adds != 1 {
		t.Fatalf(
			"expected one session, group and registration with cleanup: %+v %+v",
			srv,
			srv.group,
		)
	}
	return err
}

func TestWatchDefaults(t *testing.T) {
	cmd, err := parseCommand([]string{"watch", "Pump.Speed"})
	if err != nil {
		t.Fatal(err)
	}
	if cmd.watch.interval != time.Second || cmd.watch.cycles != 20 || cmd.watch.summary ||
		cmd.readSource != opcda.SourceCache || !slices.Equal(cmd.readIDs, []string{"Pump.Speed"}) {
		t.Fatalf("unexpected watch settings: %+v", cmd)
	}
}

func TestWatchStreamsOneObjectPerCycle(t *testing.T) {
	g := &fakeReadGroup{results: []opcda.ReadResult{
		{
			ItemID:          "A",
			Variant:         opcda.Variant{Type: opcda.VTR4, Value: float32(12.5)},
			Quality:         0x18,
			SourceTimestamp: time.UnixMilli(1000).UTC(),
		},
	}}
	srv := &batchReadServer{group: g}
	var out bytes.Buffer
	err := runTestWatch(t, srv, &out, "--interval", "1ms", "--cycles", "3", "A")
	if err != nil || srv.rate != time.Millisecond || g.reads != 3 || g.source != opcda.SourceCache {
		t.Fatalf("error=%v group=%+v server=%+v", err, g, srv)
	}
	if !slices.Equal(g.added, []string{"A"}) || !slices.Equal(g.requested, g.added) {
		t.Fatalf("registered %v but read %v", g.added, g.requested)
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("got %d lines: %s", len(lines), out.String())
	}
	for _, line := range lines {
		var row readOutput
		if err := json.Unmarshal([]byte(line), &row); err != nil || row.ItemID != "A" ||
			row.Type != "float32" || row.VariantType != "VT_R4" ||
			string(row.Value) != "12.5" || row.QualityClass != "bad" || row.TimestampMS != 1000 {
			t.Fatalf("error=%v line=%s", err, line)
		}
	}
}

func TestWatchStreamsBatchWithItemErrors(t *testing.T) {
	want := &opcda.HRESULTError{Operation: "Read", ItemID: "A", Code: 0x80004005}
	g := &fakeReadGroup{results: []opcda.ReadResult{
		{ItemID: "B", Variant: opcda.Variant{Type: opcda.VTBool, Value: false}, Quality: 0xc0},
		{ItemID: "A", Error: want},
	}}
	var out bytes.Buffer
	err := runTestWatch(t, &batchReadServer{group: g}, &out,
		"--source=device", "--interval=1ms", "--cycles=2", "B", "A")
	if !errors.Is(err, want) || g.source != opcda.SourceDevice || g.reads != 2 ||
		!slices.Equal(g.requested, []string{"B", "A"}) {
		t.Fatalf("error=%v group=%+v", err, g)
	}
	if bytes.Count(out.Bytes(), []byte("\n")) != 2 {
		t.Fatalf("expected two JSON lines: %s", out.String())
	}
	for line := range strings.Lines(out.String()) {
		var rows []struct {
			ItemID string
			Value  any
			errorOutput
		}
		if err := json.Unmarshal([]byte(line), &rows); err != nil || len(rows) != 2 ||
			rows[0].ItemID != "B" || rows[0].Value != false || rows[1].ItemID != "A" ||
			rows[1].HRESULT != "0x80004005" || rows[1].Operation != "Read" {
			t.Fatalf("error=%v line=%s", err, line)
		}
	}
}

func TestWatchPreservesPartialCycleOnRPCFailure(t *testing.T) {
	g := &fakeReadGroup{
		results: []opcda.ReadResult{
			{ItemID: "A", Variant: opcda.Variant{Type: opcda.VTI4, Value: int32(1)}},
		},
		readErr: io.EOF,
	}
	var out bytes.Buffer
	err := runTestWatch(t, &batchReadServer{group: g}, &out, "A", "B")
	var rows []readOutput
	if !errors.Is(err, io.EOF) || g.reads != 1 || json.Unmarshal(out.Bytes(), &rows) != nil ||
		len(rows) != 1 || rows[0].ItemID != "A" {
		t.Fatalf("error=%v group=%+v output=%s", err, g, out.String())
	}
}

func TestWatchOutputFailureStopsAndCleansUp(t *testing.T) {
	g := &fakeReadGroup{
		results: []opcda.ReadResult{
			{ItemID: "A", Variant: opcda.Variant{Type: opcda.VTI4, Value: int32(1)}},
		},
		removeErr: errors.New("remove failed"),
	}
	err := runTestWatch(t, &batchReadServer{group: g}, failingOutput{}, "A")
	if !errors.Is(err, io.ErrClosedPipe) || !errors.Is(err, g.removeErr) || g.reads != 1 {
		t.Fatalf("error=%v group=%+v", err, g)
	}
}

func TestWatchLargeCycleCountCleansUpAfterFirstReadFailure(t *testing.T) {
	g := &fakeReadGroup{readErr: errors.New("read failed")}
	err := runTestWatch(t, &batchReadServer{group: g}, io.Discard,
		"--summary", "--cycles", strconv.Itoa(math.MaxInt), "A")
	if !errors.Is(err, g.readErr) || g.reads != 1 {
		t.Fatal(err, g)
	}
}

func TestWatchPreservesAddItemError(t *testing.T) {
	want := &opcda.HRESULTError{Operation: "AddItems", ItemID: "invalid", Code: 0x80004005}
	g := &fakeReadGroup{rejected: want}
	err := runTestWatch(t, &batchReadServer{group: g}, io.Discard, "invalid")
	if !errors.Is(err, want) || g.reads != 0 {
		t.Fatal(err, g)
	}
}

func TestWatchCountsQualityClassesAndItemErrors(t *testing.T) {
	g := &fakeReadGroup{}
	var out bytes.Buffer
	var ids []string
	for class, quality := range []opcda.Quality{0x00d8, 0x0018, 0x0144, 0x0080} {
		for i := range class + 1 {
			id := fmt.Sprintf("item-%d-%d", class, i)
			ids = append(ids, id)
			g.results = append(g.results, opcda.ReadResult{ItemID: id, Quality: quality})
		}
	}
	for i := range 5 {
		id := fmt.Sprintf("failed-%d", i)
		ids = append(ids, id)
		g.results = append(
			g.results,
			opcda.ReadResult{ItemID: id, Error: errors.New("read failed")},
		)
	}
	args := append([]string{"--summary", "--interval", "1ms", "--cycles", "2"}, ids...)
	err := runTestWatch(t, &batchReadServer{group: g}, &out, args...)
	if err != nil {
		t.Fatal(err)
	}
	var counts map[string]any
	if err := json.Unmarshal(out.Bytes(), &counts); err != nil {
		t.Fatal(err)
	}
	for field, want := range map[string]any{
		"items": float64(15), "cycles": float64(2), "cache": true,
		"requestedMs": float64(1), "revisedMs": float64(600),
		"goodSamples": float64(2), "badQualitySamples": float64(4),
		"uncertainQualitySamples": float64(6), "reservedQualitySamples": float64(8),
		"failedSamples": float64(10), "firstError": "failed-0: read failed",
	} {
		if counts[field] != want {
			t.Errorf("%s = %v, want %v", field, counts[field], want)
		}
	}
}

func TestWatchDurationSummary(t *testing.T) {
	var durations []time.Duration
	for i := 20; i > 0; i-- {
		durations = append(durations, time.Duration(i)*500*time.Microsecond)
	}
	var summary watchSummary
	summary.summarizeDurations(durations, 9*time.Millisecond)
	if summary.Cycles != 20 || summary.MeanMS != 5.25 || summary.P95MS != 9.5 ||
		summary.MaxMS != 10 || summary.DeadlineMisses != 2 {
		t.Fatalf("unexpected watch statistics: %+v", summary)
	}
}
