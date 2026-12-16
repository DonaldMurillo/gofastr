//go:build !windows && !linux

package procstat

// Of is not implemented on this OS.
func Of(int) (Sample, error) { return Sample{}, ErrUnsupported }

// Self is not implemented on this OS.
func Self() (Sample, error) { return Sample{}, ErrUnsupported }

// LimitMemory is not implemented on this OS.
func LimitMemory(int, uint64) (Limit, error) { return nil, ErrUnsupported }

// CPUModel is unknown on this OS.
func CPUModel() string { return "unknown" }

// TotalMemory is unknown on this OS.
func TotalMemory() uint64 { return 0 }

// System is not implemented on this OS.
func System() (Host, error) { return Host{}, ErrUnsupported }
