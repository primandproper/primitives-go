package config

import (
	"github.com/primandproper/primitives-go/v3/internal/duration"
)

// Duration is a span of time held by a configuration struct: a timeout, an
// interval, a TTL. Every duration field in this module's configs is one.
//
// It reads and writes a Go duration string ("10m", "1h30m", "250ms") in JSON,
// YAML, TOML and the environment alike. A bare time.Duration does not: JSON
// writes it as integer nanoseconds and refuses the string, so the same config
// meant different things in different formats, and "cacheTTL": 300 in a JSON
// file was three hundred nanoseconds. A JSON number for a Duration is now an
// error that says to write a string, and so is a number with no unit in the
// other formats (0 excepted, which needs none).
//
// It converts to and from time.Duration as any named type does —
// config.Duration(5*time.Second), time.Duration(cfg.Timeout) — and
// cfg.Timeout.Duration() is the same conversion spelled as a method.
//
// It is an alias because the type has to sit beneath the observability
// packages, which config imports and whose own configs hold durations; it is
// one type, and this is its name.
type Duration = duration.Duration
