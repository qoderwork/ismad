package config

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Duration is a time.Duration that accepts human-friendly YAML strings such as
// "30s", "5m", "1h" and "7d". Plain integers are interpreted as seconds.
type Duration time.Duration

func (d Duration) String() string { return time.Duration(d).String() }

// DurationOf converts a time.Duration to a Duration.
func DurationOf(v time.Duration) Duration { return Duration(v) }

// UnmarshalYAML implements yaml.Unmarshaler.
func (d *Duration) UnmarshalYAML(value *yaml.Node) error {
	var raw string
	if err := value.Decode(&raw); err != nil {
		return fmt.Errorf("duration must be a string or number: %w", err)
	}
	v, err := parseDuration(strings.TrimSpace(raw))
	if err != nil {
		return err
	}
	*d = Duration(v)
	return nil
}

// MarshalYAML implements yaml.Marshaler.
func (d Duration) MarshalYAML() (interface{}, error) {
	return time.Duration(d).String(), nil
}

func parseDuration(s string) (time.Duration, error) {
	if s == "" {
		return 0, fmt.Errorf("empty duration")
	}
	// Prefer Go's canonical parser first: it handles compound forms like
	// "168h0m0s" and "1m30s", which MarshalYAML produces via Duration.String().
	if v, err := time.ParseDuration(s); err == nil && v >= 0 {
		return v, nil
	}
	if v, err := strconv.ParseInt(s, 10, 64); err == nil {
		return time.Duration(v) * time.Second, nil
	}

	unit := time.Second
	num := s
	switch {
	case strings.HasSuffix(s, "ms"):
		unit, num = time.Millisecond, strings.TrimSuffix(s, "ms")
	case strings.HasSuffix(s, "d"):
		unit, num = 24*time.Hour, strings.TrimSuffix(s, "d")
	case strings.HasSuffix(s, "h"):
		unit, num = time.Hour, strings.TrimSuffix(s, "h")
	case strings.HasSuffix(s, "m"):
		unit, num = time.Minute, strings.TrimSuffix(s, "m")
	case strings.HasSuffix(s, "s"):
		unit, num = time.Second, strings.TrimSuffix(s, "s")
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(num), 64)
	if err != nil {
		return 0, fmt.Errorf("invalid duration %q", s)
	}
	if v < 0 {
		return 0, fmt.Errorf("negative duration %q", s)
	}
	return time.Duration(v * float64(unit)), nil
}

// ByteSize is a byte count that accepts suffixes KB, MB, GB (binary multiples,
// matching the legacy shell script which used 1GB = 1024*1024*1024).
type ByteSize int64

func (b ByteSize) String() string {
	v := int64(b)
	switch {
	case v >= 1<<30:
		return fmt.Sprintf("%dGB", v/(1<<30))
	case v >= 1<<20:
		return fmt.Sprintf("%dMB", v/(1<<20))
	case v >= 1<<10:
		return fmt.Sprintf("%dKB", v/(1<<10))
	default:
		return fmt.Sprintf("%dB", v)
	}
}

// UnmarshalYAML implements yaml.Unmarshaler.
func (b *ByteSize) UnmarshalYAML(value *yaml.Node) error {
	var raw string
	if err := value.Decode(&raw); err != nil {
		return fmt.Errorf("byte size must be a string or number: %w", err)
	}
	v, err := parseByteSize(strings.TrimSpace(raw))
	if err != nil {
		return err
	}
	*b = ByteSize(v)
	return nil
}

func parseByteSize(s string) (int64, error) {
	if s == "" {
		return 0, fmt.Errorf("empty byte size")
	}
	mult := int64(1)
	num := s
	switch {
	case strings.HasSuffix(strings.ToUpper(s), "GB"):
		mult, num = 1<<30, s[:len(s)-2]
	case strings.HasSuffix(strings.ToUpper(s), "MB"):
		mult, num = 1<<20, s[:len(s)-2]
	case strings.HasSuffix(strings.ToUpper(s), "KB"):
		mult, num = 1<<10, s[:len(s)-2]
	}
	v, err := strconv.ParseInt(strings.TrimSpace(num), 10, 64)
	if err != nil || v < 0 {
		return 0, fmt.Errorf("invalid byte size %q", s)
	}
	if v > (1<<63-1)/mult {
		return 0, fmt.Errorf("byte size overflow %q", s)
	}
	return v * mult, nil
}
