package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	opcda "github.com/dalugm/gopcda"
)

func TestParsePollCommand(t *testing.T) {
	path := filepath.Join(t.TempDir(), "items.txt")
	if err := os.WriteFile(path, []byte("A\nB\nA\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		args   []string
		cycles int
		source opcda.ReadSource
	}{
		{[]string{"poll", path, "250ms"}, 20, opcda.SourceCache},
		{[]string{"poll", path, "250ms", "3"}, 3, opcda.SourceCache},
		{[]string{"poll", path, "250ms", "3", "device"}, 3, opcda.SourceDevice},
	} {
		cmd, err := parseCommand(tt.args)
		if err != nil {
			t.Fatal(err)
		}
		cfg := cmd.poll
		if cfg == nil || cfg.interval != 250*time.Millisecond || cfg.cycles != tt.cycles ||
			cfg.source != tt.source || !slices.Equal(cfg.ids, []string{"A", "B"}) {
			t.Fatalf("%v: unexpected poll settings: %+v", tt.args, cfg)
		}
	}
}

type fakePollingGroup struct {
	results []opcda.ReadResult
	reads   int
	removed bool
	fail    error
	addErr  error
}

func (g *fakePollingGroup) AddItems(_ context.Context, ids []string) ([]*opcda.Item, error) {
	items := make([]*opcda.Item, len(ids))
	for i, id := range ids {
		items[i] = &opcda.Item{ItemID: id, Error: g.addErr}
	}
	return items, nil
}

func (g *fakePollingGroup) Read(context.Context, opcda.ReadSource) ([]opcda.ReadResult, error) {
	g.reads++
	if g.results != nil {
		return g.results, g.fail
	}
	return []opcda.ReadResult{{ItemID: "A", Quality: 0xc0}}, g.fail
}
func (g *fakePollingGroup) Remove(context.Context) error     { g.removed = true; return nil }
func (g *fakePollingGroup) RevisedUpdateRate() time.Duration { return 600 * time.Millisecond }
func TestPollUsesOneGroupAndReportsRevisedRate(t *testing.T) {
	g := &fakePollingGroup{}
	var out, diag bytes.Buffer
	if err := runPoll(
		context.Background(),
		&pollConfig{
			ids:      []string{"A"},
			interval: time.Millisecond,
			cycles:   3,
			source:   opcda.SourceCache,
		},
		g,
		&out,
		&diag,
	); err != nil {
		t.Fatal(err)
	}
	var v map[string]any
	if err := json.Unmarshal(out.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if g.reads != 3 || !g.removed || v["revisedMs"] != float64(600) ||
		v["goodSamples"] != float64(3) {
		t.Fatalf("%+v %v", g, v)
	}
}

func TestPollLargeCycleCountCleansUpAfterFirstReadFailure(t *testing.T) {
	g := &fakePollingGroup{fail: errors.New("read failed")}
	err := runPoll(
		context.Background(),
		&pollConfig{ids: []string{"A"}, interval: time.Millisecond, cycles: math.MaxInt},
		g,
		&bytes.Buffer{},
		&bytes.Buffer{},
	)
	if !errors.Is(err, g.fail) || !g.removed || g.reads != 1 {
		t.Fatal(err, g)
	}
}

func TestPollPreservesAddItemError(t *testing.T) {
	want := &opcda.HRESULTError{Operation: "AddItems", ItemID: "A", Code: 0x80004005}
	g := &fakePollingGroup{addErr: want}
	err := runPoll(
		context.Background(),
		&pollConfig{ids: []string{"A"}, interval: time.Millisecond, cycles: 1},
		g,
		&bytes.Buffer{},
		&bytes.Buffer{},
	)
	var hr *opcda.HRESULTError
	if !errors.As(err, &hr) || hr != want || !g.removed || g.reads != 0 {
		t.Fatal(err, g)
	}
}

func TestPollCountsQualityClassesAndItemErrors(t *testing.T) {
	g := &fakePollingGroup{}
	var out bytes.Buffer
	var ids []string
	for class, quality := range []int16{0x00d8, 0x0018, 0x0144, 0x0080} {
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
	err := runPoll(
		t.Context(),
		&pollConfig{ids: ids, interval: time.Second, cycles: 1, source: opcda.SourceCache},
		g,
		&out,
		io.Discard,
	)
	if err != nil {
		t.Fatal(err)
	}
	var counts map[string]any
	if err := json.Unmarshal(out.Bytes(), &counts); err != nil {
		t.Fatal(err)
	}
	for field, want := range map[string]any{
		"items": float64(15), "cycles": float64(1), "cache": true,
		"requestedMs": float64(1000), "revisedMs": float64(600),
		"goodSamples": float64(1), "badQualitySamples": float64(2),
		"uncertainQualitySamples": float64(3), "reservedQualitySamples": float64(4),
		"failedSamples": float64(5), "firstError": "failed-0: read failed",
	} {
		if counts[field] != want {
			t.Errorf("%s = %v, want %v", field, counts[field], want)
		}
	}
}

func TestPollDurationSummary(t *testing.T) {
	var durations []time.Duration
	for i := 20; i > 0; i-- {
		durations = append(durations, time.Duration(i)*500*time.Microsecond)
	}
	var summary pollSummary
	summary.summarizeDurations(durations, 9*time.Millisecond)
	if summary.Cycles != 20 || summary.MeanMS != 5.25 || summary.P95MS != 9.5 ||
		summary.MaxMS != 10 || summary.DeadlineMisses != 2 {
		t.Fatalf("unexpected poll statistics: %+v", summary)
	}
}
