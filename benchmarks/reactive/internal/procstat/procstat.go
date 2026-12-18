// Package procstat samples a process's CPU and memory from outside it, and
// on Windows caps a child's committed memory with a Job Object.
package procstat

import "errors"

// Sample is one reading; Private is committed private memory, 0 where unknown.
type Sample struct {
	CPUSeconds float64 `json:"cpu_seconds"`
	RSS        uint64  `json:"rss"`
	PeakRSS    uint64  `json:"peak_rss"`
	Private    uint64  `json:"private"`
}

var ErrUnsupported = errors.New("procstat: unsupported on this OS")

type Limit interface {
	Peak() (uint64, error)
	Close() error
}

// Host is whole-machine CPU time since boot; Total adds idle to Busy.
type Host struct {
	BusySeconds  float64 `json:"busy_seconds"`
	TotalSeconds float64 `json:"total_seconds"`
}
