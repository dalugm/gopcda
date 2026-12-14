package opcda

import (
	"fmt"
	"math"
	"time"

	"github.com/dalugm/gopcda/internal/automation"
)

const automationDay = 24 * time.Hour

var automationEpoch = time.Date(1899, time.December, 30, 0, 0, 0, 0, time.UTC)

// automationDate converts an OLE Automation DATE with millisecond precision.
// DATE has no timezone. UTC is the representation convention; do not infer the
// server timezone from the client's local timezone. Negative dates use the
// absolute fractional part as time of day, not a signed duration from the epoch.
// https://learn.microsoft.com/en-us/cpp/atl-mfc-shared/date-type
func automationDate(value float64) (time.Time, error) {
	// Exclusive day bounds allow fractional times on the first and last valid dates.
	const minDay, maxDay = -657435, 2958466
	if math.IsNaN(value) || value <= minDay || value >= maxDay {
		return time.Time{}, fmt.Errorf("invalid VARIANT_DATE value %v", value)
	}
	days, fraction := math.Modf(value)
	date := automationEpoch.AddDate(0, 0, int(days))
	millis := math.Round(math.Abs(fraction) * float64(automationDay/time.Millisecond))
	date = date.Add(time.Duration(millis) * time.Millisecond)
	if date.Year() < automation.MinDateYear || date.Year() > automation.MaxDateYear {
		return time.Time{}, fmt.Errorf(
			"VARIANT_DATE outside years %d..%d",
			automation.MinDateYear,
			automation.MaxDateYear,
		)
	}
	return date, nil
}

func dateAutomation(value time.Time) (float64, error) {
	value = value.UTC().Round(time.Millisecond)
	if value.Year() < automation.MinDateYear || value.Year() > automation.MaxDateYear {
		return 0, fmt.Errorf(
			"DATE outside years %d..%d",
			automation.MinDateYear,
			automation.MaxDateYear,
		)
	}
	midnight := time.Date(value.Year(), value.Month(), value.Day(), 0, 0, 0, 0, time.UTC)
	days := (midnight.Unix() - automationEpoch.Unix()) / int64(automationDay/time.Second)
	fraction := float64(value.Sub(midnight)) / float64(automationDay)
	if days < 0 {
		return float64(days) - fraction, nil
	}
	return float64(days) + fraction, nil
}
