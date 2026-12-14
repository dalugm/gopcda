package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	opcda "github.com/dalugm/gopcda"
)

type pollConfig struct {
	ids      []string
	interval time.Duration
	cycles   int
	source   opcda.ReadSource
}

func parsePoll(args []string) (*pollConfig, error) {
	if len(args) < 2 || len(args) > 4 {
		return nil, errors.New("usage: opcda poll ITEM_FILE INTERVAL [CYCLES] [cache|device]")
	}
	interval, err := time.ParseDuration(args[1])
	if err != nil || interval < time.Millisecond || interval > time.Hour ||
		interval%time.Millisecond != 0 {
		return nil, errors.New("poll interval must be whole milliseconds between 1ms and 1h")
	}
	cycles := 20
	if len(args) >= 3 {
		cycles, err = strconv.Atoi(args[2])
		if err != nil || cycles < 1 {
			return nil, errors.New("poll cycles must be positive")
		}
	}
	source := opcda.SourceCache
	if len(args) == 4 {
		source, err = parseReadSource(args[3])
		if err != nil {
			return nil, fmt.Errorf("poll: %w", err)
		}
	}
	data, err := os.ReadFile(args[0])
	if err != nil {
		return nil, err
	}
	ids := []string{}
	seen := map[string]bool{}
	for line := range strings.SplitSeq(string(data), "\n") {
		id := strings.TrimSpace(line)
		if id != "" && !seen[id] {
			ids = append(ids, id)
			seen[id] = true
		}
	}
	if len(ids) == 0 {
		return nil, errors.New("item file is empty")
	}
	return &pollConfig{ids: ids, interval: interval, cycles: cycles, source: source}, nil
}

type pollingGroup interface {
	AddItems(context.Context, []string) ([]*opcda.Item, error)
	Read(context.Context, opcda.ReadSource) ([]opcda.ReadResult, error)
	Remove(context.Context) error
	RevisedUpdateRate() time.Duration
}

func runPoll(
	ctx context.Context,
	cfg *pollConfig,
	group pollingGroup,
	out, diagnostics io.Writer,
) (retErr error) {
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cancel()
		retErr = errors.Join(retErr, group.Remove(cleanup))
	}()
	items, err := group.AddItems(ctx, cfg.ids)
	if err != nil {
		return err
	}
	for _, item := range items {
		if item.Error != nil {
			return fmt.Errorf("AddItems %s: %w", item.ItemID, item.Error)
		}
	}
	revised := group.RevisedUpdateRate()
	summary := pollSummary{
		Items:       len(items),
		RequestedMS: cfg.interval.Milliseconds(),
		RevisedMS:   revised.Milliseconds(),
		Cache:       cfg.source == opcda.SourceCache,
	}
	// Diagnostics are best effort; result output errors are returned to the caller.
	_, _ = fmt.Fprintf(
		diagnostics,
		"Polling %d items; requested %s, revised %s; cache=%t\n",
		summary.Items,
		cfg.interval,
		revised,
		summary.Cache,
	)
	ticker := time.NewTicker(cfg.interval)
	defer ticker.Stop()
	var durations []time.Duration
	for i := range cfg.cycles {
		if i > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-ticker.C:
			}
		}
		start := time.Now()
		values, err := group.Read(ctx, cfg.source)
		elapsed := time.Since(start)
		if err != nil {
			return err
		}
		if len(values) != len(cfg.ids) {
			return fmt.Errorf("read count %d, expected %d", len(values), len(cfg.ids))
		}
		durations = append(durations, elapsed)
		summary.recordSamples(values)
	}
	summary.summarizeDurations(durations, cfg.interval)
	return json.NewEncoder(out).Encode(summary)
}

type pollSummary struct {
	Items          int     `json:"items"`
	Cycles         int     `json:"cycles"`
	RequestedMS    int64   `json:"requestedMs"`
	RevisedMS      int64   `json:"revisedMs"`
	Cache          bool    `json:"cache"`
	MeanMS         float64 `json:"meanMs"`
	P95MS          float64 `json:"p95Ms"`
	MaxMS          float64 `json:"maxMs"`
	DeadlineMisses int     `json:"deadlineMisses"`
	Good           int     `json:"goodSamples"`
	Bad            int     `json:"badQualitySamples"`
	Uncertain      int     `json:"uncertainQualitySamples"`
	Reserved       int     `json:"reservedQualitySamples"`
	Failed         int     `json:"failedSamples"`
	FirstError     string  `json:"firstError,omitempty"`
}

func (s *pollSummary) recordSamples(values []opcda.ReadResult) {
	for _, v := range values {
		if v.Error != nil {
			s.Failed++
			if s.FirstError == "" {
				s.FirstError = v.ItemID + ": " + v.Error.Error()
			}
			continue
		}
		switch qualityClass(v.Quality) {
		case "good":
			s.Good++
		case "bad":
			s.Bad++
		case "uncertain":
			s.Uncertain++
		default:
			s.Reserved++
		}
	}
}

func (s *pollSummary) summarizeDurations(durations []time.Duration, interval time.Duration) {
	s.Cycles = len(durations)
	if s.Cycles == 0 {
		return
	}
	slices.Sort(durations)
	var sum float64
	for _, elapsed := range durations {
		sum += float64(elapsed) / float64(time.Millisecond)
		if elapsed > interval {
			s.DeadlineMisses++
		}
	}
	s.MeanMS = sum / float64(s.Cycles)
	// Nearest rank: ceil(0.95 * n) = n - floor(n / 20).
	s.P95MS = float64(durations[s.Cycles-s.Cycles/20-1]) / float64(time.Millisecond)
	s.MaxMS = float64(durations[s.Cycles-1]) / float64(time.Millisecond)
}
