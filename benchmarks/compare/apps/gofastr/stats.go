package main

import (
	"encoding/json"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"
)

type benchStats struct {
	Stack           string `json:"stack"`
	RSSBytes        uint64 `json:"rss_bytes"`
	HWMBytes        uint64 `json:"hwm_bytes"`
	CPUUserMs       uint64 `json:"cpu_user_ms"`
	CPUSysMs        uint64 `json:"cpu_sys_ms"`
	HeapAllocBytes  uint64 `json:"heap_alloc_bytes"`
	HeapInuseBytes  uint64 `json:"heap_inuse_bytes"`
	TotalAllocBytes uint64 `json:"total_alloc_bytes"`
	Mallocs         uint64 `json:"mallocs"`
	NumGC           uint32 `json:"num_gc"`
	Goroutines      int    `json:"goroutines"`
	UptimeMs        int64  `json:"uptime_ms"`
}

var processStart = time.Now()

func handleBenchStats(stack string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		rss, hwm := readProcMemory()
		userMs, sysMs := readProcCPU()

		out := benchStats{
			Stack:           stack,
			RSSBytes:        rss,
			HWMBytes:        hwm,
			CPUUserMs:       userMs,
			CPUSysMs:        sysMs,
			HeapAllocBytes:  ms.HeapAlloc,
			HeapInuseBytes:  ms.HeapInuse,
			TotalAllocBytes: ms.TotalAlloc,
			Mallocs:         ms.Mallocs,
			NumGC:           ms.NumGC,
			Goroutines:      runtime.NumGoroutine(),
			UptimeMs:        time.Since(processStart).Milliseconds(),
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(out)
	}
}

func readProcMemory() (rssBytes, hwmBytes uint64) {
	raw, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0, 0
	}
	for line := range strings.SplitSeq(string(raw), "\n") {
		switch {
		case strings.HasPrefix(line, "VmRSS:"):
			rssBytes = parseProcKB(line)
		case strings.HasPrefix(line, "VmHWM:"):
			hwmBytes = parseProcKB(line)
		}
	}
	return rssBytes, hwmBytes
}

func parseProcKB(line string) uint64 {
	fields := strings.Fields(line)
	if len(fields) < 2 {
		return 0
	}
	kb, err := strconv.ParseUint(fields[1], 10, 64)
	if err != nil {
		return 0
	}
	return kb * 1024
}

func readProcCPU() (userMs, sysMs uint64) {
	raw, err := os.ReadFile("/proc/self/stat")
	if err != nil {
		return 0, 0
	}
	s := string(raw)
	closeParen := strings.LastIndexByte(s, ')')
	if closeParen < 0 || closeParen+2 >= len(s) {
		return 0, 0
	}
	fields := strings.Fields(s[closeParen+2:])
	// After ") ", field[11] is utime (stat field 14), field[12] is stime (stat field 15) in clock ticks (100 Hz on Linux).
	if len(fields) < 13 {
		return 0, 0
	}
	utime, _ := strconv.ParseUint(fields[11], 10, 64)
	stime, _ := strconv.ParseUint(fields[12], 10, 64)
	const clkTck = 100
	return (utime * 1000) / clkTck, (stime * 1000) / clkTck
}
