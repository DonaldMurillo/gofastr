package framework

import (
	"math"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/DonaldMurillo/gofastr/internal/devmode"
)

const (
	goDefaultGCPercent       = 100
	prodDefaultGCPercent     = 50
	prodCgroupMemFractionNum = 4
	prodCgroupMemFractionDen = 5
	minCgroupMemoryLimit     = 64 << 20
	maxCgroupMemoryLimit     = 1 << 48
)

var (
	prodMemOnce            sync.Once
	cgroupRoot             = "/sys/fs/cgroup"
	cgroupMembershipFile   = "/proc/self/cgroup"
	cgroupMemoryLimitFiles = []string{
		"/sys/fs/cgroup/memory.max",
		"/sys/fs/cgroup/memory/memory.limit_in_bytes",
	}
)

func applyProdMemoryPolicy() {
	if !devmode.ProductionRuntime() {
		return
	}
	prodMemOnce.Do(configureProdRuntimeMemory)
}

func configureProdRuntimeMemory() {
	if _, set := os.LookupEnv("GOGC"); !set {
		if prev := debug.SetGCPercent(prodDefaultGCPercent); prev != goDefaultGCPercent {
			debug.SetGCPercent(prev)
		}
	}
	if _, set := os.LookupEnv("GOMEMLIMIT"); !set && debug.SetMemoryLimit(-1) == math.MaxInt64 {
		if limit, ok := detectCgroupMemoryLimit(); ok {
			debug.SetMemoryLimit(limit / prodCgroupMemFractionDen * prodCgroupMemFractionNum)
		}
	}
}

func releaseBootMemory() {
	if !devmode.ProductionRuntime() {
		return
	}
	runtime.GC()
	debug.FreeOSMemory()
}

// detectCgroupMemoryLimit reads the smallest limit on this process: the
// container's own, and under systemd the unit's MemoryMax and each slice's
// above it.
func detectCgroupMemoryLimit() (int64, bool) {
	if runtime.GOOS != "linux" {
		return 0, false
	}
	membership, _ := os.ReadFile(cgroupMembershipFile)
	lowest := int64(math.MaxInt64)
	for _, path := range append(cgroupLimitPaths(string(membership), cgroupRoot), cgroupMemoryLimitFiles...) {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		if v, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64); err == nil {
			lowest = min(lowest, v)
		}
	}
	return parseCgroupMemoryLimit(strconv.FormatInt(lowest, 10))
}

// cgroupLimitPaths lists the limit files from the cgroup named in
// /proc/self/cgroup up to the root, for cgroup v2 ("0::/path") and for v1's
// memory controller ("5:memory:/path").
func cgroupLimitPaths(membership, root string) []string {
	var out []string
	for line := range strings.Lines(membership) {
		parts := strings.SplitN(strings.TrimSpace(line), ":", 3)
		if len(parts) != 3 {
			continue
		}
		base, file := root, "memory.max"
		switch {
		case parts[0] == "0" && parts[1] == "":
		case slices.Contains(strings.Split(parts[1], ","), "memory"):
			base, file = filepath.Join(root, "memory"), "memory.limit_in_bytes"
		default:
			continue
		}
		// Clean on a rooted path keeps ".." inside base.
		for dir := filepath.Clean("/" + parts[2]); dir != "/"; dir = filepath.Dir(dir) {
			out = append(out, filepath.Join(base, dir, file))
		}
	}
	return out
}

func parseCgroupMemoryLimit(raw string) (int64, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || s == "max" {
		return 0, false
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil || v < minCgroupMemoryLimit || v > maxCgroupMemoryLimit {
		return 0, false
	}
	return v, true
}
