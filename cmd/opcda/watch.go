package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"time"

	opcda "github.com/dalugm/gopcda"
)

const (
	defaultWatchInterval = time.Second
	defaultWatchCycles   = 20
)

type watchOptions struct {
	interval time.Duration
	cycles   int
	summary  bool
}

func (w *watchOptions) flags(f *flag.FlagSet) {
	f.DurationVar(&w.interval, "interval", defaultWatchInterval, "time between reads")
	f.IntVar(&w.cycles, "cycles", defaultWatchCycles, "number of reads")
	f.BoolVar(&w.summary, "summary", false, "only report timing and quality totals")
}

func (w watchOptions) validate() error {
	if w.interval < time.Millisecond || w.interval > time.Hour || w.interval%time.Millisecond != 0 {
		return errors.New("watch interval must be whole milliseconds between 1ms and 1h")
	}
	if w.cycles < 1 {
		return errors.New("watch cycles must be positive")
	}
	return nil
}

func (cmd *command) runWatch(
	ctx context.Context,
	srv server,
	out, diagnostics io.Writer,
) (retErr error) {
	opts := cmd.watch
	group, err := srv.AddGroup(ctx, "", opts.interval, 0)
	if err != nil {
		return err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cancel()
		retErr = errors.Join(retErr, group.Remove(cleanup))
	}()
	items, err := group.AddItems(ctx, cmd.readIDs)
	if err != nil {
		return err
	}
	for _, item := range items {
		if item.Error != nil {
			return fmt.Errorf("AddItems %s: %w", item.ItemID, item.Error)
		}
	}
	revised := group.RevisedUpdateRate()
	summary := watchSummary{
		Items:       len(items),
		RequestedMS: opts.interval.Milliseconds(),
		RevisedMS:   revised.Milliseconds(),
		Cache:       cmd.readSource == opcda.SourceCache,
	}
	_, _ = fmt.Fprintf(diagnostics,
		"Watching items=%d cycles=%d requested=%s revised=%s cache=%t\n",
		summary.Items, opts.cycles, opts.interval, revised, summary.Cache)

	return cmd.watchCycles(ctx, group, json.NewEncoder(out), &summary)
}

func (cmd *command) watchCycles(
	ctx context.Context,
	group commandGroup,
	encoder *json.Encoder,
	summary *watchSummary,
) error {
	opts := cmd.watch
	ticker := time.NewTicker(opts.interval)
	defer ticker.Stop()
	var durations []time.Duration
	var firstFailure error
	for i := range opts.cycles {
		if i > 0 {
			select {
			case <-ctx.Done():
				return errors.Join(firstFailure, ctx.Err())
			case <-ticker.C:
			}
		}
		start := time.Now()
		values, readErr := group.ReadItems(ctx, cmd.readIDs, cmd.readSource)
		elapsed := time.Since(start)
		if readErr == nil && len(values) != len(cmd.readIDs) {
			readErr = fmt.Errorf("read count %d, expected %d", len(values), len(cmd.readIDs))
		}
		if opts.summary {
			if readErr != nil {
				return readErr
			}
			durations = append(durations, elapsed)
			summary.recordSamples(values)
			continue
		}
		// Preserve completed batches even when a later RPC in this cycle failed.
		if len(values) != 0 {
			rows, itemErr := formatReadBatch(values)
			if itemErr != nil && firstFailure == nil {
				firstFailure = fmt.Errorf("cycle %d: %w", i+1, itemErr)
			}
			var line any = rows
			if len(cmd.readIDs) == 1 {
				line = rows[0]
			}
			if err := encoder.Encode(line); err != nil {
				return errors.Join(firstFailure, readErr, err)
			}
		}
		if readErr != nil {
			return errors.Join(firstFailure, readErr)
		}
	}
	if !opts.summary {
		return firstFailure
	}
	summary.summarizeDurations(durations, opts.interval)
	return encoder.Encode(summary)
}

type watchSummary struct {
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

func (s *watchSummary) recordSamples(values []opcda.ReadResult) {
	for _, v := range values {
		if v.Error != nil {
			s.Failed++
			if s.FirstError == "" {
				s.FirstError = v.ItemID + ": " + v.Error.Error()
			}
			continue
		}
		switch v.Quality & opcda.QualityMask {
		case opcda.QualityGood:
			s.Good++
		case opcda.QualityBad:
			s.Bad++
		case opcda.QualityUncertain:
			s.Uncertain++
		default:
			s.Reserved++
		}
	}
}

func (s *watchSummary) summarizeDurations(durations []time.Duration, interval time.Duration) {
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
