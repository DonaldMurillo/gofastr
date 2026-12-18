//go:build !windows && !linux

package procstat

func Of(int) (Sample, error) { return Sample{}, ErrUnsupported }

func Self() (Sample, error) { return Sample{}, ErrUnsupported }

func LimitMemory(int, uint64) (Limit, error) { return nil, ErrUnsupported }

func CPUModel() string { return "unknown" }

func TotalMemory() uint64 { return 0 }

func System() (Host, error) { return Host{}, ErrUnsupported }
