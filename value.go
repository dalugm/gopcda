package opcda

import (
	"encoding/json"
	"fmt"
	"math/big"
	"strings"

	"github.com/dalugm/gopcda/internal/automation"
)

// Currency is an exact VT_CY value in units of 1/10000. JSON uses a decimal
// string so JavaScript consumers do not lose integer precision.
type Currency int64

func (v Currency) String() string {
	return fixedDecimal(big.NewInt(int64(v)), automation.CurrencyScale)
}

// MarshalJSON emits an exact decimal string.
func (v Currency) MarshalJSON() ([]byte, error) { return json.Marshal(v.String()) }

// Decimal preserves the sign, 96-bit unsigned coefficient and decimal scale of
// VT_DECIMAL. Scale must be at most 28. JSON uses an exact decimal string.
type Decimal struct {
	Hi       uint32
	Lo       uint64
	Scale    uint8
	Negative bool
}

const decimalNegativeSign = 0x80

var errDecimalScale = fmt.Errorf("DECIMAL scale exceeds %d", automation.MaxDecimalScale)

func (v Decimal) String() string {
	n := new(big.Int).SetUint64(uint64(v.Hi))
	n.Lsh(n, 64)
	n.Add(n, new(big.Int).SetUint64(v.Lo))
	if v.Negative && n.Sign() == 0 {
		return "-" + fixedDecimal(n, int(v.Scale))
	}
	if v.Negative {
		n.Neg(n)
	}
	return fixedDecimal(n, int(v.Scale))
}

// MarshalJSON emits an exact decimal string, rejecting invalid scales.
func (v Decimal) MarshalJSON() ([]byte, error) {
	if v.Scale > automation.MaxDecimalScale {
		return nil, errDecimalScale
	}
	return json.Marshal(v.String())
}

func fixedDecimal(n *big.Int, scale int) string {
	negative := n.Sign() < 0
	digits := new(big.Int).Abs(n).String()
	if scale > 0 {
		if len(digits) <= scale {
			digits = strings.Repeat("0", scale+1-len(digits)) + digits
		}
		digits = digits[:len(digits)-scale] + "." + digits[len(digits)-scale:]
	}
	if negative {
		return "-" + digits
	}
	return digits
}

// ErrorCode is a VT_ERROR data value, not an RPC or per-item operation failure.
type ErrorCode uint32

// Variant pairs an Automation VARTYPE with its decoded Go value. Use it
// directly in WriteItem or as WriteRequest.Variant in WriteItems.
// VTEmpty and VTNull both carry nil. VTInt and VTUint carry int32 and uint32.
// VTArray values carry an Array. VTByRef preserves a snapshot of the target,
// with a nested Variant only for VTByRef | VTVariant.
type Variant struct {
	Type  VariantType `json:"type"`
	Value any         `json:"value"`
}
