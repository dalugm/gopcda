package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"time"

	opcda "github.com/dalugm/gopcda"
	"github.com/dalugm/gopcda/internal/automation"
)

type valueOutput struct {
	Value       json.RawMessage `json:"value"`
	Type        string          `json:"type"`
	VariantType string          `json:"variantType"`
}

func formatValue(v opcda.Variant) (valueOutput, error) {
	payload, err := json.Marshal(v.Value)
	if err != nil {
		return valueOutput{}, err
	}
	return valueOutput{
		Value:       payload,
		Type:        fmt.Sprintf("%T", v.Value),
		VariantType: v.Type.String(),
	}, nil
}

func parseAutomationValue(text, kind string) (opcda.Variant, error) {
	switch kind {
	case "date":
		value, err := time.Parse(time.RFC3339Nano, text)
		if err != nil {
			return opcda.Variant{}, err
		}
		value = value.UTC()
		if value.Year() < automation.MinDateYear || value.Year() > automation.MaxDateYear {
			return opcda.Variant{}, fmt.Errorf(
				"DATE outside years %d..%d",
				automation.MinDateYear,
				automation.MaxDateYear,
			)
		}
		return opcda.Variant{Type: opcda.VTDate, Value: value}, nil
	case "empty", "null":
		if kind == "empty" && text == "" {
			return opcda.Variant{Type: opcda.VTEmpty}, nil
		}
		if kind == "null" && text == "null" {
			return opcda.Variant{Type: opcda.VTNull}, nil
		}
		return opcda.Variant{}, fmt.Errorf(
			"%s requires %q",
			kind,
			map[string]string{"empty": "", "null": "null"}[kind],
		)
	case "error":
		base := 10
		if strings.HasPrefix(text, "0x") || strings.HasPrefix(text, "0X") {
			base = 0
		}
		value, err := strconv.ParseUint(text, base, 32)
		if err != nil {
			return opcda.Variant{}, err
		}
		return opcda.Variant{Type: opcda.VTError, Value: opcda.ErrorCode(value)}, nil
	case "currency", "decimal":
		n, scale, negative, err := parseCoefficient(text)
		if err != nil {
			return opcda.Variant{}, err
		}
		if kind == "currency" {
			if scale > automation.CurrencyScale {
				return opcda.Variant{}, fmt.Errorf(
					"currency requires at most %d fractional digits",
					automation.CurrencyScale,
				)
			}
			padding := automation.CurrencyScale - scale
			n.Mul(n, new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(padding)), nil))
			if negative {
				n.Neg(n)
			}
			if !n.IsInt64() {
				return opcda.Variant{}, errors.New("currency outside int64 range")
			}
			return opcda.Variant{Type: opcda.VTCY, Value: opcda.Currency(n.Int64())}, nil
		}
		if scale > automation.MaxDecimalScale || n.BitLen() > 96 {
			return opcda.Variant{}, fmt.Errorf(
				"decimal requires a 96-bit coefficient and scale at most %d",
				automation.MaxDecimalScale,
			)
		}
		lo := n.Uint64()
		hi := new(big.Int).Rsh(n, 64).Uint64()
		value := opcda.Decimal{Hi: uint32(hi), Lo: lo, Scale: uint8(scale), Negative: negative}
		return opcda.Variant{Type: opcda.VTDecimal, Value: value}, nil
	default:
		return opcda.Variant{}, fmt.Errorf("unsupported Automation type %q", kind)
	}
}

func parseCoefficient(text string) (*big.Int, int, bool, error) {
	negative := strings.HasPrefix(text, "-")
	digits := text
	if strings.HasPrefix(digits, "-") || strings.HasPrefix(digits, "+") {
		digits = digits[1:]
	}
	if len(digits) == 0 || len(digits) > 128 {
		return nil, 0, false, errors.New("invalid decimal value")
	}
	whole, fraction, hasDot := strings.Cut(digits, ".")
	if whole == "" || (hasDot && fraction == "") {
		return nil, 0, false, errors.New("decimal requires digits around the decimal point")
	}
	digits = whole + fraction
	for _, r := range digits {
		if r < '0' || r > '9' {
			return nil, 0, false, errors.New("decimal requires base-10 digits without an exponent")
		}
	}
	n, ok := new(big.Int).SetString(digits, 10)
	if !ok {
		return nil, 0, false, errors.New("invalid decimal coefficient")
	}
	return n, len(fraction), negative, nil
}
