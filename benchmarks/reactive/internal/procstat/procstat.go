// Package procstat samples a process's CPU time and memory from outside it,
// and on Windows caps a child's committed memory with a Job Object. The load
// generator samples the SUT and itself with the same code, so server and
// client saturation are measured the same way.
package procstat

import "errors"

// Sample is one reading. CPUSeconds is user plus kernel time since the
// process started. RSS is the resident set (Windows working set); PeakRSS
// its high-water mark since start (Windows PeakWorkingSetSize, Linux
// VmHWM). Private is committed private memory (Windows PrivateUsage,
// Linux RssAnon); 0 where unknown.
type Sample struct {
	CPUSeconds float64 `json:"cpu_seconds"`
	RSS        uint64  `json:"rss"`
	PeakRSS    uint64  `json:"peak_rss"`
	Private    uint64  `json:"private"`
}

// ErrUnsupported is returned where this OS has no implementation.
var ErrUnsupported = errors.New("procstat: unsupported on this OS")

// Limit is an enforced memory cap on one child process.
type Limit interface {
	// Peak is the most memory the process committed while capped.
	Peak() (uint64, error)
	Close() error
}

// Host is the whole machine's CPU time across every core since boot: Busy
// is time spent running anything, Total adds idle time.
type Host struct {
	BusySeconds  float64 `json:"busy_seconds"`
	TotalSeconds float64 `json:"total_seconds"`
}
