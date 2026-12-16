//go:build linux

package procstat

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

// Of samples the process with this pid from /proc.
func Of(pid int) (Sample, error) { return read(strconv.Itoa(pid)) }

// Self samples the calling process.
func Self() (Sample, error) { return read("self") }

// clockTicks is USER_HZ, 100 on every Linux architecture Go supports.
const clockTicks = 100

func read(pid string) (Sample, error) {
	stat, err := os.ReadFile("/proc/" + pid + "/stat")
	if err != nil {
		return Sample{}, fmt.Errorf("procstat: %w", err)
	}
	s := string(stat)
	end := strings.LastIndexByte(s, ')')
	if end < 0 || end+2 >= len(s) {
		return Sample{}, fmt.Errorf("procstat: malformed stat")
	}
	fields := strings.Fields(s[end+2:])
	if len(fields) < 13 {
		return Sample{}, fmt.Errorf("procstat: short stat")
	}
	utime, _ := strconv.ParseUint(fields[11], 10, 64)
	stime, _ := strconv.ParseUint(fields[12], 10, 64)
	out := Sample{CPUSeconds: float64(utime+stime) / clockTicks}
	status, err := os.ReadFile("/proc/" + pid + "/status")
	if err != nil {
		return Sample{}, fmt.Errorf("procstat: %w", err)
	}
	for line := range strings.SplitSeq(string(status), "\n") {
		name, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		f := strings.Fields(value)
		if len(f) == 0 {
			continue
		}
		kb, _ := strconv.ParseUint(f[0], 10, 64)
		switch name {
		case "VmRSS":
			out.RSS = kb << 10
		case "VmHWM":
			out.PeakRSS = kb << 10
		case "RssAnon":
			out.Private = kb << 10
		}
	}
	return out, nil
}

// LimitMemory is not implemented on Linux: a hard cap there belongs to a
// cgroup (systemd-run -p MemoryMax=1G, or docker --memory=1g), which the
// caller can wrap the whole run in. The harness records the cap as not
// enforced rather than faking one with RLIMIT_AS, which counts address
// space the Go runtime reserves but never commits.
func LimitMemory(int, uint64) (Limit, error) { return nil, ErrUnsupported }

// CPUModel names the host processor.
func CPUModel() string {
	b, err := os.ReadFile("/proc/cpuinfo")
	if err != nil {
		return "unknown"
	}
	for line := range strings.SplitSeq(string(b), "\n") {
		if name, value, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(name) == "model name" {
			return strings.TrimSpace(value)
		}
	}
	return "unknown"
}

// TotalMemory is the host's physical memory in bytes.
func TotalMemory() uint64 {
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0
	}
	for line := range strings.SplitSeq(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "MemTotal:"); ok {
			f := strings.Fields(v)
			if len(f) > 0 {
				kb, _ := strconv.ParseUint(f[0], 10, 64)
				return kb << 10
			}
		}
	}
	return 0
}

// System reads the machine's CPU time from the first line of /proc/stat;
// idle and iowait count as idle.
func System() (Host, error) {
	b, err := os.ReadFile("/proc/stat")
	if err != nil {
		return Host{}, fmt.Errorf("procstat: %w", err)
	}
	line, _, _ := strings.Cut(string(b), "\n")
	f := strings.Fields(line)
	if len(f) < 6 || f[0] != "cpu" {
		return Host{}, fmt.Errorf("procstat: malformed /proc/stat")
	}
	var total, idle float64
	for i, v := range f[1:] {
		n, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return Host{}, fmt.Errorf("procstat: /proc/stat: %w", err)
		}
		// guest and guest_nice (fields 9 and 10) are already in user.
		if i < 8 {
			total += n
		}
		if i == 3 || i == 4 {
			idle += n
		}
	}
	return Host{BusySeconds: (total - idle) / clockTicks, TotalSeconds: total / clockTicks}, nil
}
