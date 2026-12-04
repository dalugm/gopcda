package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"testing"
	"time"

	opcda "github.com/dalugm/gopcda"
)

type fakePollingGroup struct {
	results []opcda.ReadResult
	reads   int
	removed bool
	fail    error
	addErr  error
}

func (g *fakePollingGroup) AddItems(context.Context, []string) ([]*opcda.Item, error) {
	return []*opcda.Item{{ItemID: "A", Error: g.addErr}}, nil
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
	g := &fakePollingGroup{results: []opcda.ReadResult{
		{ItemID: "good", Quality: 0x00d8},
		{ItemID: "bad", Quality: 0x0018},
		{ItemID: "uncertain", Quality: 0x0144},
		{ItemID: "reserved", Quality: 0x0080},
		{ItemID: "failed", Error: errors.New("read failed")},
	}}
	var out bytes.Buffer
	var ids []string
	for _, r := range g.results {
		ids = append(ids, r.ItemID)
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
	for _, field := range []string{"goodSamples", "badQualitySamples", "uncertainQualitySamples", "reservedQualitySamples", "failedSamples"} {
		if counts[field] != float64(1) {
			t.Fatalf("%s: %s", field, out.String())
		}
	}
}
