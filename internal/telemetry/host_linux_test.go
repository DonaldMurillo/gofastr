package telemetry

import (
	"testing"
	"time"
)

func TestFirstReadingMeasuresSinceTheSamplerWasMade(t *testing.T) {
	h := NewHostSampler(t.TempDir())
	time.Sleep(150 * time.Millisecond)
	assert(t, h.Read(time.Now()).CPU >= 0, "first reading has no CPU share")
}

func TestProcFilesAreReadAsTheKernelWritesThem(t *testing.T) {
	const stat = "cpu  215180 3833 58180 285662 81552 0 5153 3208 900 0\ncpu0 54423 619 14617 71255 20412 0 1841 776 0 0\n"
	busy, total, ok := parseProcStat([]byte(stat))
	assert(t, ok && busy == 215180+3833+58180+5153+3208 && total == busy+285662+81552, "proc stat: %d %d %v", busy, total, ok)
	for name, bad := range map[string]string{
		"empty": "", "other": "intr 1 2 3 4 5\n", "too few": "cpu 1 2 3\n",
		"not numbers": "cpu a b c d e\n", "per-core": "cpu0 1 2 3 4 5\n", "all zero": "cpu 0 0 0 0 0\n",
	} {
		_, _, ok := parseProcStat([]byte(bad))
		expect(t, !ok, "parseProcStat read %s", name)
	}
	const meminfo = "MemTotal:       16472076 kB\nMemFree:          200000 kB\nMemAvailable:   15779728 kB\nSwapTotal:             0 kB\n"
	used, mTotal := parseMeminfo([]byte(meminfo))
	assert(t, mTotal == 16472076<<10 && used == (16472076-15779728)<<10, "meminfo: %d/%d", used, mTotal)
	for name, bad := range map[string]string{
		"empty": "", "no avail": "MemTotal: 100 kB\n", "no total": "MemAvailable: 100 kB\n",
		"suffix": "XMemTotal: 100 kB\nXMemAvailable: 50 kB\n", "bad num": "MemTotal: lots kB\nMemAvailable: 1 kB\n",
	} {
		u, tot := parseMeminfo([]byte(bad))
		expect(t, u == 0 && tot == 0, "parseMeminfo read %s as %d/%d", name, u, tot)
	}
	u, tot := parseMeminfo([]byte("MemTotal: 100 kB\nMemAvailable: 900 kB\n"))
	assert(t, u == 0 && tot == 100<<10, "avail past total: %d/%d", u, tot)
	assert(t, parseStatm([]byte("715 408 380 5 0 125 0\n"), 4096) == 408*4096, "statm")
	for _, bad := range []string{"", "715", "715 x", "715 -3"} {
		expect(t, parseStatm([]byte(bad), 4096) == 0, "parseStatm(%q)", bad)
	}
	h := NewHostSampler(t.TempDir())
	time.Sleep(40 * time.Millisecond)
	r := h.Read(time.Now())
	assert(t, r.CPU >= 0 && r.CPU <= 1 && r.MemTotal > 0 && r.MemUsed > 0 && r.MemUsed <= r.MemTotal &&
		r.DiskTotal > 0 && r.DiskUsed <= r.DiskTotal && r.RSSBytes > 0 && r.HeapBytes > 0 && r.Goroutines >= 1, "machine: %+v", r)
}
