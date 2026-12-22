// Package telemetry stores an app's logs and traces as JSON-lines files,
// one per kind per UTC day, and answers queries by reading those files.
package telemetry

import (
	"errors"
	"math"
	"time"
)

const (
	DefaultRetention      = 14 * 24 * time.Hour
	DefaultMaxDiskBytes   = 5 << 30
	DefaultSampleRate     = 0.05
	DefaultSlowThreshold  = 500 * time.Millisecond
	DefaultMaxMemoryBytes = 32 << 20
)

// Config holds the store's settings. A zero field means its default.
type Config struct {
	// Dir is the directory holding the log and trace files.
	Dir string
	// Retention is how long a day's files are kept.
	Retention time.Duration
	// MaxDiskBytes caps the rotatable day files' total size; the oldest
	// days go first. Fixed auxiliary state files (keys, bloom, triage)
	// are excluded so small caps never disable writes.
	MaxDiskBytes int64
	// SampleRate is the share of ordinary traces kept, from 0 to 1. Error
	// and slow traces are always kept.
	SampleRate float64
	// KeepNoOrdinary keeps only error and slow traces.
	KeepNoOrdinary bool
	// SlowThreshold is the duration at which a trace counts as slow.
	SlowThreshold time.Duration
	// MaxMemoryBytes caps the collector's buffer of unfinished traces.
	MaxMemoryBytes int64
}

// Resolve returns c with defaults filled in, or an error naming the
// first setting out of range.
func (c Config) Resolve() (Config, error) {
	switch {
	case c.Dir == "":
		return c, errors.New("telemetry: Dir is required")
	case c.Retention < 0:
		return c, errors.New("telemetry: Retention is negative")
	case c.MaxDiskBytes < 0:
		return c, errors.New("telemetry: MaxDiskBytes is negative")
	case math.IsNaN(c.SampleRate) || c.SampleRate < 0 || c.SampleRate > 1:
		return c, errors.New("telemetry: SampleRate must be between 0 and 1")
	case c.SlowThreshold < 0:
		return c, errors.New("telemetry: SlowThreshold is negative")
	case c.MaxMemoryBytes < 0:
		return c, errors.New("telemetry: MaxMemoryBytes is negative")
	}
	if c.Retention == 0 {
		c.Retention = DefaultRetention
	}
	if c.MaxDiskBytes == 0 {
		c.MaxDiskBytes = DefaultMaxDiskBytes
	}
	if c.SampleRate == 0 {
		c.SampleRate = DefaultSampleRate
	}
	if c.KeepNoOrdinary {
		c.SampleRate = 0
	}
	if c.SlowThreshold == 0 {
		c.SlowThreshold = DefaultSlowThreshold
	}
	if c.MaxMemoryBytes == 0 {
		c.MaxMemoryBytes = DefaultMaxMemoryBytes
	}
	return c, nil
}
