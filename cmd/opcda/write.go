package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"

	opcda "github.com/dalugm/gopcda"
)

func runWrite(ctx context.Context, srv server, id string, value any, out io.Writer) error {
	status, err := srv.WriteItemWithStatus(ctx, id, value)
	if err != nil && !errors.Is(err, opcda.ErrWriteAcknowledged) {
		return err
	}
	outputErr := json.NewEncoder(out).Encode(struct {
		ItemID       string `json:"itemId"`
		Value        any    `json:"value"`
		Type         string `json:"type"`
		Acknowledged bool   `json:"acknowledged"`
		Clamped      bool   `json:"clamped,omitempty"`
	}{id, value, fmt.Sprintf("%T", value), true, status == opcda.WriteClamped})
	if outputErr != nil {
		if err == nil {
			err = opcda.ErrWriteAcknowledged
		}
		return errors.Join(err, fmt.Errorf("output write confirmation: %w", outputErr))
	}
	return err
}

func parseWriteValue(text, kind string) (any, error) {
	switch kind {
	case "string":
		return text, nil
	case "bool":
		return strconv.ParseBool(text)
	case "date", "currency", "decimal", "error", "empty", "null", "int", "uint":
		return parseAutomationValue(text, kind)
	case "int8", "int16", "int32", "int64":
		bits, _ := strconv.Atoi(kind[3:])
		value, err := strconv.ParseInt(text, 10, bits)
		if err != nil {
			return nil, fmt.Errorf("invalid %s value %q: %w", kind, text, err)
		}
		switch bits {
		case 8:
			return int8(value), nil
		case 16:
			return int16(value), nil
		case 32:
			return int32(value), nil
		default:
			return value, nil
		}
	case "uint8", "uint16", "uint32", "uint64":
		bits, _ := strconv.Atoi(kind[4:])
		value, err := strconv.ParseUint(text, 10, bits)
		if err != nil {
			return nil, fmt.Errorf("invalid %s value %q: %w", kind, text, err)
		}
		switch bits {
		case 8:
			return uint8(value), nil
		case 16:
			return uint16(value), nil
		case 32:
			return uint32(value), nil
		default:
			return value, nil
		}
	}

	bits := 32
	switch kind {
	case "float32":
	case "float64":
		bits = 64
	default:
		return nil, fmt.Errorf(
			"unsupported write type %q (see 'opcda help write')",
			kind,
		)
	}
	value, err := strconv.ParseFloat(text, bits)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
		return nil, fmt.Errorf("invalid finite %s value %q", kind, text)
	}
	if bits == 32 {
		return float32(value), nil
	}
	return value, nil
}
