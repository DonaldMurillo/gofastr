package framework

import (
	"math"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"testing"
)

func TestParseCgroupMemoryLimit(t *testing.T) {
	cases := []struct {
		raw  string
		want int64
		ok   bool
	}{
		{"max\n", 0, false},
		{"", 0, false},
		{"not-a-number", 0, false},
		{"1048576\n", 0, false},
		{"9223372036854771712\n", 0, false},
		{"536870912\n", 536870912, true},
		{" 1073741824 ", 1073741824, true},
	}
	for _, tc := range cases {
		got, ok := parseCgroupMemoryLimit(tc.raw)
		if ok != tc.ok || got != tc.want {
			t.Errorf("parseCgroupMemoryLimit(%q) = (%d, %v), want (%d, %v)", tc.raw, got, ok, tc.want, tc.ok)
		}
	}
}

func untunedProcess(t *testing.T) {
	t.Helper()
	for _, key := range []string{"GOGC", "GOMEMLIMIT"} {
		t.Setenv(key, "")
		os.Unsetenv(key)
	}
	percent, limit := debug.SetGCPercent(goDefaultGCPercent), debug.SetMemoryLimit(math.MaxInt64)
	t.Cleanup(func() {
		debug.SetGCPercent(percent)
		debug.SetMemoryLimit(limit)
	})
}

func gcPercent() int {
	p := debug.SetGCPercent(goDefaultGCPercent)
	debug.SetGCPercent(p)
	return p
}

func TestProdMemoryPolicyCollectsAt50Percent(t *testing.T) {
	untunedProcess(t)
	configureProdRuntimeMemory()
	if got := gcPercent(); got != 50 {
		t.Errorf("GC percent on an untuned process = %d, deploy.md says 50", got)
	}
}

func TestProdMemoryLimitIs80PercentOfAContainerOf64MiBOrMore(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("cgroups are Linux only")
	}
	files := cgroupMemoryLimitFiles
	t.Cleanup(func() { cgroupMemoryLimitFiles = files })
	for _, tc := range []struct {
		container string
		want      int64
	}{
		{"1000000000\n", 800_000_000},
		{"67108864\n", 53_687_088},
		{"67108863\n", math.MaxInt64},
		{"max\n", math.MaxInt64},
	} {
		t.Run(strings.TrimSpace(tc.container), func(t *testing.T) {
			untunedProcess(t)
			file := filepath.Join(t.TempDir(), "memory.max")
			if err := os.WriteFile(file, []byte(tc.container), 0o600); err != nil {
				t.Fatal(err)
			}
			cgroupMemoryLimitFiles = []string{file}
			configureProdRuntimeMemory()
			if got := debug.SetMemoryLimit(-1); got != tc.want {
				t.Errorf("memory limit = %d in a container of %s, want %d", got, tc.container, tc.want)
			}
		})
	}
}

func TestProdMemoryPolicyKeepsTheAppsOwnTuning(t *testing.T) {
	untunedProcess(t)
	const ownLimit = 3 << 30
	debug.SetGCPercent(200)
	debug.SetMemoryLimit(ownLimit)
	configureProdRuntimeMemory()
	if got := gcPercent(); got != 200 {
		t.Errorf("GC percent = %d after the app set 200", got)
	}
	if got := debug.SetMemoryLimit(-1); got != ownLimit {
		t.Errorf("memory limit = %d after the app set %d", got, int64(ownLimit))
	}

	debug.SetGCPercent(goDefaultGCPercent)
	t.Setenv("GOGC", "100")
	configureProdRuntimeMemory()
	if got := gcPercent(); got != goDefaultGCPercent {
		t.Errorf("GC percent = %d with GOGC=100 in the environment", got)
	}
}
