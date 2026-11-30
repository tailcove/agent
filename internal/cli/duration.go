package cli

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// parseDuration reads 30s, 15m, 1h, 1h30m, 2d and 1w. A duration must be
// more than zero.
func parseDuration(text string) (time.Duration, error) {
	text = strings.TrimSpace(text)

	var d time.Duration

	if unit := strings.TrimLeft(text, "0123456789"); (unit == "d" || unit == "w") && len(unit) < len(text) {
		n, err := strconv.Atoi(strings.TrimSuffix(text, unit))
		if err != nil || n > 100000 {
			return 0, fmt.Errorf("%q isn't a duration like 15m, 1h or 2d", text)
		}

		d = time.Duration(n) * 24 * time.Hour
		if unit == "w" {
			d *= 7
		}
	} else {
		parsed, err := time.ParseDuration(text)
		if err != nil {
			return 0, fmt.Errorf("%q isn't a duration like 15m, 1h or 2d", text)
		}

		d = parsed
	}

	if d <= 0 {
		return 0, fmt.Errorf("%q isn't more than zero", text)
	}

	return d, nil
}

// parseTimeArg reads a point in time: a duration ago (2h), an RFC 3339 time,
// or a date and time without a zone, which is in loc (the local zone, or UTC
// with --utc).
func parseTimeArg(text string, now time.Time, loc *time.Location) (time.Time, error) {
	text = strings.TrimSpace(text)

	if d, err := parseDuration(text); err == nil {
		return now.Add(-d), nil
	}

	if at, err := time.Parse(time.RFC3339Nano, text); err == nil {
		return at, nil
	}

	layouts := []string{
		"2006-01-02T15:04:05.999999999",
		"2006-01-02T15:04",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04",
		"2006-01-02",
	}

	for _, layout := range layouts {
		if at, err := time.ParseInLocation(layout, text, loc); err == nil {
			return at, nil
		}
	}

	return time.Time{}, fmt.Errorf("%q isn't a time like 2026-11-30T09:00, \"2026-11-30 09:00:05\" or 2h", text)
}
