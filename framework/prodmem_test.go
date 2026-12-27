package framework

import (
	"os"
	"runtime/debug"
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

func TestProdMemoryPolicyKeepsTheAppsOwnTuning(t *testing.T) {
	for _, key := range []string{"GOGC", "GOMEMLIMIT"} {
		t.Setenv(key, "")
		os.Unsetenv(key)
	}
	startPercent, startLimit := debug.SetGCPercent(goDefaultGCPercent), debug.SetMemoryLimit(-1)
	t.Cleanup(func() {
		debug.SetGCPercent(startPercent)
		debug.SetMemoryLimit(startLimit)
	})
	percent := func() int {
		p := debug.SetGCPercent(goDefaultGCPercent)
		debug.SetGCPercent(p)
		return p
	}

	configureProdRuntimeMemory()
	if got := percent(); got != prodDefaultGCPercent {
		t.Errorf("GC percent on an untuned process = %d, want %d", got, prodDefaultGCPercent)
	}

	const ownLimit = 3 << 30
	debug.SetGCPercent(200)
	debug.SetMemoryLimit(ownLimit)
	configureProdRuntimeMemory()
	if got := percent(); got != 200 {
		t.Errorf("GC percent = %d after the app set 200", got)
	}
	if got := debug.SetMemoryLimit(-1); got != ownLimit {
		t.Errorf("memory limit = %d after the app set %d", got, int64(ownLimit))
	}

	debug.SetGCPercent(goDefaultGCPercent)
	t.Setenv("GOGC", "100")
	configureProdRuntimeMemory()
	if got := percent(); got != goDefaultGCPercent {
		t.Errorf("GC percent = %d with GOGC=100 in the environment", got)
	}
}
