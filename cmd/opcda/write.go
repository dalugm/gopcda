package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"

	opcda "github.com/dalugm/gopcda"
)

func runWrite(
	ctx context.Context,
	srv server,
	id string,
	value opcda.Variant,
	out io.Writer,
) error {
	result, err := srv.WriteItem(ctx, id, value)
	if result == nil {
		return err
	}
	if outputErr := printWriteConfirmation(out, id, value, result.Status); outputErr != nil {
		if err == nil {
			err = opcda.ErrWriteAcknowledged
		}
		return errors.Join(err, fmt.Errorf("output write confirmation: %w", outputErr))
	}
	return err
}

func printWriteConfirmation(
	out io.Writer,
	id string,
	v opcda.Variant,
	status opcda.WriteStatus,
) error {
	value, err := formatValue(v)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(struct {
		ItemID string `json:"itemId"`
		valueOutput
		Acknowledged bool `json:"acknowledged"`
		Clamped      bool `json:"clamped,omitempty"`
	}{
		ItemID:       id,
		valueOutput:  value,
		Acknowledged: true,
		Clamped:      status == opcda.WriteClamped,
	})
}

func parseWriteValue(text, kind string) (opcda.Variant, error) {
	switch kind {
	case "string":
		return opcda.Variant{Type: opcda.VTBSTR, Value: text}, nil
	case "bool":
		value, err := strconv.ParseBool(text)
		if err != nil {
			return opcda.Variant{}, err
		}
		return opcda.Variant{Type: opcda.VTBool, Value: value}, nil
	case "date", "currency", "decimal", "error", "empty", "null":
		return parseAutomationValue(text, kind)
	case "int8":
		return parseSigned[int8](text, opcda.VTI1)
	case "int16":
		return parseSigned[int16](text, opcda.VTI2)
	case "int32":
		return parseSigned[int32](text, opcda.VTI4)
	case "int64":
		return parseSigned[int64](text, opcda.VTI8)
	case "int":
		return parseSigned[int32](text, opcda.VTInt)
	case "uint8":
		return parseUnsigned[uint8](text, opcda.VTUI1)
	case "uint16":
		return parseUnsigned[uint16](text, opcda.VTUI2)
	case "uint32":
		return parseUnsigned[uint32](text, opcda.VTUI4)
	case "uint64":
		return parseUnsigned[uint64](text, opcda.VTUI8)
	case "uint":
		return parseUnsigned[uint32](text, opcda.VTUint)
	case "float32", "float64":
		bits := 32
		if kind == "float64" {
			bits = 64
		}
		value, err := strconv.ParseFloat(text, bits)
		if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
			return opcda.Variant{}, fmt.Errorf("invalid finite %s value %q", kind, text)
		}
		if bits == 32 {
			return opcda.Variant{Type: opcda.VTR4, Value: float32(value)}, nil
		}
		return opcda.Variant{Type: opcda.VTR8, Value: value}, nil
	default:
		return opcda.Variant{}, fmt.Errorf(
			"unsupported write type %q (see 'opcda help write')",
			kind,
		)
	}
}

func parseSigned[T int8 | int16 | int32 | int64](
	text string,
	vt opcda.VariantType,
) (opcda.Variant, error) {
	value, err := strconv.ParseInt(text, 10, 8*binary.Size(T(0)))
	if err != nil {
		return opcda.Variant{}, fmt.Errorf("invalid %T value %q: %w", T(0), text, err)
	}
	return opcda.Variant{Type: vt, Value: T(value)}, nil
}

func parseUnsigned[T uint8 | uint16 | uint32 | uint64](
	text string,
	vt opcda.VariantType,
) (opcda.Variant, error) {
	value, err := strconv.ParseUint(text, 10, 8*binary.Size(T(0)))
	if err != nil {
		return opcda.Variant{}, fmt.Errorf("invalid %T value %q: %w", T(0), text, err)
	}
	return opcda.Variant{Type: vt, Value: T(value)}, nil
}
