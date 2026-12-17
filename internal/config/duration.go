package config

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Duration is a time.Duration that can be written in TOML either as a Go
// duration string ("90s", "30m", "2h30m", "0") or as a bare number of seconds
// (90, 1800, 0).
type Duration struct {
	time.Duration
}

// UnmarshalTOML implements toml.Unmarshaler.
func (d *Duration) UnmarshalTOML(value any) error {
	switch v := value.(type) {
	case string:
		parsed, err := ParseDuration(v)
		if err != nil {
			return err
		}
		d.Duration = parsed
		return nil
	case int64:
		if v > math.MaxInt64/int64(time.Second) {
			return fmt.Errorf("duration %d seconds is too large", v)
		}
		d.Duration = time.Duration(v) * time.Second
		return nil
	case float64:
		d.Duration = time.Duration(v * float64(time.Second))
		return nil
	default:
		return fmt.Errorf("invalid duration %v: expected a string like \"30m\" or a number of seconds", value)
	}
}

// MarshalJSON renders the duration as a human readable string that
// ParseDuration accepts again ("7d", "10m0s", "0").
func (d Duration) MarshalJSON() ([]byte, error) {
	return json.Marshal(FormatDuration(d.Duration))
}

// FormatDuration renders whole days as "<n>d", zero as "0", and everything
// else like time.Duration.String.
func FormatDuration(d time.Duration) string {
	const day = 24 * time.Hour
	switch {
	case d == 0:
		return "0"
	case d%day == 0:
		return strconv.FormatInt(int64(d/day), 10) + "d"
	default:
		return d.String()
	}
}

// dayUnit matches a number followed by the "d" (day) unit, e.g. "7d", "1.5d".
// No other Go duration unit contains the letter d.
var dayUnit = regexp.MustCompile(`(\d+(?:\.\d*)?|\.\d+)d`)

// ParseDuration parses a Go duration string extended with a "d" (24h) unit,
// e.g. "7d", "1d12h", "90s", "30m". An empty string or a bare number is
// interpreted as seconds, so "0" and "1800" are both accepted.
func ParseDuration(text string) (time.Duration, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return 0, nil
	}
	if seconds, err := strconv.ParseFloat(text, 64); err == nil {
		return time.Duration(seconds * float64(time.Second)), nil
	}
	expanded := dayUnit.ReplaceAllStringFunc(text, func(match string) string {
		days, err := strconv.ParseFloat(strings.TrimSuffix(match, "d"), 64)
		if err != nil {
			return match // left for time.ParseDuration to reject
		}
		return strconv.FormatFloat(days*24, 'f', -1, 64) + "h"
	})
	parsed, err := time.ParseDuration(expanded)
	if err != nil {
		return 0, fmt.Errorf("invalid duration %q: expected e.g. \"90s\", \"30m\", \"2h\", \"7d\" or \"0\"", text)
	}
	return parsed, nil
}

// durationPtr allocates a Duration pointer helper.
func durationPtr(value time.Duration) *Duration {
	return &Duration{Duration: value}
}
