package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	opcda "github.com/dalugm/gopcda"
)

func parseReadSource(value string) (opcda.ReadSource, error) {
	switch value {
	case "cache":
		return opcda.SourceCache, nil
	case "device":
		return opcda.SourceDevice, nil
	default:
		return 0, fmt.Errorf("invalid read source %q; use cache or device", value)
	}
}

func runRead(
	ctx context.Context,
	srv server,
	ids []string,
	source opcda.ReadSource,
	out io.Writer,
) error {
	if len(ids) == 1 && source == opcda.SourceDevice {
		result, err := srv.ReadItem(ctx, ids[0])
		if result == nil {
			return err
		}
		return errors.Join(err, printResult(out, result))
	}

	// Server.Close removes the group even if the read context expires.
	group, err := srv.AddGroup(ctx, "", time.Second, 0)
	if err != nil {
		return err
	}
	items, err := group.AddItems(ctx, ids)
	if err != nil && (len(items) == 0 || len(ids) == 1) {
		return err
	}

	results := make([]opcda.ReadResult, len(items))
	validIDs := make([]string, 0, len(items))
	positions := make([]int, 0, len(items))
	missing := errors.New("read did not return a result")
	if err != nil {
		missing = errors.New("read not attempted after registration failed")
	}
	for i, item := range items {
		results[i] = opcda.ReadResult{ItemID: item.ItemID, Error: item.Error}
		if item.Error == nil {
			validIDs = append(validIDs, item.ItemID)
			positions = append(positions, i)
			results[i].Error = missing
		}
	}
	if err == nil && len(validIDs) != 0 {
		var values []opcda.ReadResult
		values, err = group.ReadItems(ctx, validIDs, source)
		// All validIDs were registered in this group. ReadItems returns their
		// observations in order, including per-item failures and any prefix.
		for i, value := range values {
			results[positions[i]] = value
		}
	}
	if len(ids) == 1 {
		if results[0].Error != nil {
			return errors.Join(err, fmt.Errorf("%q: %w", ids[0], results[0].Error))
		}
		return errors.Join(err, printResult(out, &results[0]))
	}
	return errors.Join(err, printReadBatch(out, results))
}

type readOutput struct {
	ItemID             string          `json:"itemId"`
	Value              json.RawMessage `json:"value"`
	Type               string          `json:"type"`
	Quality            string          `json:"quality"`
	QualityClass       string          `json:"qualityClass"`
	QualityDescription string          `json:"qualityDescription"`
	Timestamp          string          `json:"timestamp"`
	TimestampMs        int64           `json:"timestampMs"`
}

func qualityClass(q int16) string {
	switch {
	case opcda.QualityIsGood(q):
		return "good"
	case opcda.QualityIsUncertain(q):
		return "uncertain"
	case opcda.QualityIsBad(q):
		return "bad"
	default:
		return "reserved"
	}
}

func formatReadResult(r *opcda.ReadResult) (readOutput, error) {
	value, err := json.Marshal(r.Value)
	if err != nil {
		return readOutput{}, err
	}
	return readOutput{
		ItemID:             r.ItemID,
		Value:              value,
		Type:               fmt.Sprintf("%T", r.Value),
		Quality:            fmt.Sprintf("0x%04X", uint16(r.Quality)),
		QualityClass:       qualityClass(r.Quality),
		QualityDescription: opcda.QualityDescription(r.Quality),
		Timestamp:          time.UnixMilli(r.SourceTimestampMs).UTC().Format(time.RFC3339Nano),
		TimestampMs:        r.SourceTimestampMs,
	}, nil
}

func printResult(out io.Writer, r *opcda.ReadResult) error {
	row, err := formatReadResult(r)
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	return encoder.Encode(row)
}

func printReadBatch(out io.Writer, results []opcda.ReadResult) error {
	rows, err := formatReadBatch(results)
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	return errors.Join(encoder.Encode(rows), err)
}

func formatReadBatch(results []opcda.ReadResult) ([]any, error) {
	rows := make([]any, 0, len(results))
	var failures batchReadError
	for i := range results {
		r := &results[i]
		err := r.Error
		if err == nil {
			// A value that JSON cannot represent must not hide healthy siblings.
			row, encodeErr := formatReadResult(r)
			if encodeErr == nil {
				rows = append(rows, row)
				continue
			}
			err = fmt.Errorf("encode value: %w", encodeErr)
		}
		rows = append(rows, struct {
			ItemID string `json:"itemId"`
			errorOutput
		}{r.ItemID, describeError(err)})
		failures = append(failures, err)
	}
	if len(failures) != 0 {
		return rows, failures
	}
	return rows, nil
}
