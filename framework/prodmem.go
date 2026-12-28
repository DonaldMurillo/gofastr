package framework

import (
	"math"
	"os"
	"runtime"
	"runtime/debug"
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

func detectCgroupMemoryLimit() (int64, bool) {
	if runtime.GOOS != "linux" {
		return 0, false
	}
	for _, path := range cgroupMemoryLimitFiles {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		if limit, ok := parseCgroupMemoryLimit(string(data)); ok {
			return limit, true
		}
	}
	return 0, false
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
