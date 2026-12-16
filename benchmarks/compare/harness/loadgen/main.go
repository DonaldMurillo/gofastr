package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type BenchStats struct {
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

type WorkloadResult struct {
	Name              string  `json:"name"`
	Method            string  `json:"method"`
	Path              string  `json:"path"`
	Requests          int64   `json:"requests"`
	Errors            int64   `json:"errors"`
	DurationSec       float64 `json:"duration_sec"`
	RPS               float64 `json:"rps"`
	P50Ms             float64 `json:"p50_ms"`
	P95Ms             float64 `json:"p95_ms"`
	P99Ms             float64 `json:"p99_ms"`
	AvgWireBytes      float64 `json:"avg_wire_bytes"`
	CPUUserMsPer1kReq float64 `json:"cpu_user_ms_per_1k_req"`
	CPUSysMsPer1kReq  float64 `json:"cpu_sys_ms_per_1k_req"`
	AllocBytesPerReq  float64 `json:"alloc_bytes_per_req"`
	MallocsPerReq     float64 `json:"mallocs_per_req"`
	DeltaGC           uint32  `json:"delta_gc"`
	EndRSSBytes       uint64  `json:"end_rss_bytes"`
	EndHWMBytes       uint64  `json:"end_hwm_bytes"`
	EndHeapBytes      uint64  `json:"end_heap_bytes"`
	FirstError        string  `json:"first_error,omitempty"`
}

type LoadReport struct {
	Stack       string           `json:"stack"`
	BaseURL     string           `json:"base_url"`
	Concurrency int              `json:"concurrency"`
	DurationSec float64          `json:"duration_sec"`
	WarmupSec   float64          `json:"warmup_sec"`
	ReadyMs     int64            `json:"ready_ms"`
	IdleStats   BenchStats       `json:"idle_stats"`
	FinalStats  BenchStats       `json:"final_stats"`
	Workloads   []WorkloadResult `json:"workloads"`
}

type workloadSpec struct {
	name  string
	meth  string
	path  string
	build func(seq uint64) (*http.Request, error)
}

func buildGetSpec(name, base, path string) workloadSpec {
	return workloadSpec{
		name: name,
		meth: "GET",
		path: path,
		build: func(_ uint64) (*http.Request, error) {
			req, err := http.NewRequest("GET", base+path, nil)
			if err != nil {
				return nil, err
			}
			req.Header.Set("Accept-Encoding", "gzip")
			return req, nil
		},
	}
}

func buildSettingsRequest(base, stack string) (*http.Request, error) {
	if stack == "htmx" {
		form := url.Values{
			"workspace_name": {"PulseBench Load"},
			"region":         {"eu-west"},
			"alerts_email":   {"ops@pulsebench.example"},
		}.Encode()
		req, err := http.NewRequest("POST", base+"/api/settings", strings.NewReader(form))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Accept-Encoding", "gzip")
		return req, nil
	}
	body := []byte(`{"workspace_name":"PulseBench Load","region":"eu-west","alerts_email":"ops@pulsebench.example"}`)
	req, err := http.NewRequest("POST", base+"/api/settings", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept-Encoding", "gzip")
	return req, nil
}

func buildWorkloadSpecs(base, stack, suite string) []workloadSpec {
	if suite == "dbssr" {
		return buildDBSSRWorkloadSpecs(base)
	}
	return []workloadSpec{
		buildGetSpec("ssr_overview", base, "/"),
		buildGetSpec("ssr_catalog_filter", base, "/catalog?q=alpha&page=2"),
		buildGetSpec("ssr_item_detail", base, "/items/42"),
		{
			name: "interactive_favorite",
			meth: "POST",
			path: "/api/items/{id}/favorite",
			build: func(seq uint64) (*http.Request, error) {
				id := (seq % 200) + 1
				req, err := http.NewRequest("POST", fmt.Sprintf("%s/api/items/%d/favorite", base, id), nil)
				if err != nil {
					return nil, err
				}
				req.Header.Set("Accept-Encoding", "gzip")
				return req, nil
			},
		},
		{
			name:  "interactive_settings",
			meth:  "POST",
			path:  "/api/settings",
			build: func(_ uint64) (*http.Request, error) { return buildSettingsRequest(base, stack) },
		},
	}
}

func buildDBSSRWorkloadSpecs(base string) []workloadSpec {
	return []workloadSpec{
		buildGetSpec("ssr_home", base, "/"),
		buildGetSpec("ssr_catalog_db", base, "/articles?q=replication&category=databases&page=2"),
		buildGetSpec("ssr_article_md", base, "/articles/42"),
		{
			name: "db_comment_write",
			meth: "POST",
			path: "/api/articles/42/comments",
			build: func(seq uint64) (*http.Request, error) {
				payload := fmt.Sprintf(`{"author_name":"LoadTester-%d","body":"Verified WAL throughput on run %d with indexed lookups."}`, seq%100, seq)
				req, err := http.NewRequest("POST", base+"/api/articles/42/comments", strings.NewReader(payload))
				if err != nil {
					return nil, err
				}
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Accept-Encoding", "gzip")
				return req, nil
			},
		},
	}
}

func summarizeWorkload(sp workloadSpec, stats phaseStats, before, after BenchStats) WorkloadResult {
	wr := WorkloadResult{
		Name:         sp.name,
		Method:       sp.meth,
		Path:         sp.path,
		Requests:     stats.requests,
		Errors:       stats.errors,
		DurationSec:  stats.elapsed.Seconds(),
		RPS:          float64(stats.requests) / stats.elapsed.Seconds(),
		P50Ms:        percentileMs(stats.latenciesNs, 0.50),
		P95Ms:        percentileMs(stats.latenciesNs, 0.95),
		P99Ms:        percentileMs(stats.latenciesNs, 0.99),
		EndRSSBytes:  after.RSSBytes,
		EndHWMBytes:  after.HWMBytes,
		EndHeapBytes: after.HeapAllocBytes,
		FirstError:   stats.firstErr,
	}
	if stats.requests == 0 {
		return wr
	}
	wr.AvgWireBytes = float64(stats.wireBytes) / float64(stats.requests)
	if after.CPUUserMs >= before.CPUUserMs {
		wr.CPUUserMsPer1kReq = float64(after.CPUUserMs-before.CPUUserMs) * 1000.0 / float64(stats.requests)
	}
	if after.CPUSysMs >= before.CPUSysMs {
		wr.CPUSysMsPer1kReq = float64(after.CPUSysMs-before.CPUSysMs) * 1000.0 / float64(stats.requests)
	}
	if after.TotalAllocBytes >= before.TotalAllocBytes && after.Mallocs > 0 {
		wr.AllocBytesPerReq = float64(after.TotalAllocBytes-before.TotalAllocBytes) / float64(stats.requests)
		wr.MallocsPerReq = float64(after.Mallocs-before.Mallocs) / float64(stats.requests)
	}
	if after.NumGC >= before.NumGC {
		wr.DeltaGC = after.NumGC - before.NumGC
	}
	return wr
}

func main() {
	var (
		baseURL     = flag.String("base", "http://127.0.0.1:18080", "target server base URL")
		stack       = flag.String("stack", "gofastr", "stack label (gofastr|htmx|nextjs|astro)")
		suite       = flag.String("suite", "fullui", "workload suite (fullui|dbssr)")
		concurrency = flag.Int("concurrency", 16, "concurrent HTTP workers")
		duration    = flag.Duration("duration", 10*time.Second, "measured duration per workload")
		warmup      = flag.Duration("warmup", 2*time.Second, "warmup duration per workload")
		outPath     = flag.String("out", "", "path to write JSON report")
	)
	flag.Parse()

	base := strings.TrimRight(*baseURL, "/")
	readyMs := waitReady(base+"/healthz", 30*time.Second)

	client := newHTTPClient(*concurrency)
	resetServer(client, base)
	time.Sleep(250 * time.Millisecond)
	idle := fetchStats(client, base)

	specs := buildWorkloadSpecs(base, *stack, *suite)
	results := make([]WorkloadResult, 0, len(specs))
	for _, sp := range specs {
		resetServer(client, base)
		runPhase(client, *concurrency, *warmup, sp.build, false)
		before := fetchStats(client, base)
		stats := runPhase(client, *concurrency, *duration, sp.build, true)
		after := fetchStats(client, base)

		wr := summarizeWorkload(sp, stats, before, after)
		results = append(results, wr)
		printWorkloadLine(*stack, wr)
	}

	writeReport(LoadReport{
		Stack:       *stack,
		BaseURL:     base,
		Concurrency: *concurrency,
		DurationSec: duration.Seconds(),
		WarmupSec:   warmup.Seconds(),
		ReadyMs:     readyMs,
		IdleStats:   idle,
		FinalStats:  fetchStats(client, base),
		Workloads:   results,
	}, *outPath)
}

func printWorkloadLine(stack string, wr WorkloadResult) {
	fmt.Printf("[%s] %-22s rps=%8.1f  p50=%5.2fms  p99=%6.2fms  wire=%6.0fB  rss=%.1fMiB  err=%d",
		stack, wr.Name, wr.RPS, wr.P50Ms, wr.P99Ms, wr.AvgWireBytes, float64(wr.EndRSSBytes)/(1024*1024), wr.Errors)
	if wr.FirstError != "" {
		fmt.Printf("  (%s)", wr.FirstError)
	}
	fmt.Println()
}

func writeReport(report LoadReport, outPath string) {
	encoded, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		fatalf("marshal report: %v", err)
	}
	if outPath != "" {
		if err := os.WriteFile(outPath, encoded, 0o644); err != nil {
			fatalf("write %s: %v", outPath, err)
		}
		return
	}
	fmt.Println(string(encoded))
}

type phaseStats struct {
	requests    int64
	errors      int64
	wireBytes   int64
	elapsed     time.Duration
	latenciesNs []int64
	firstErr    string
}

func execSingleRequest(client *http.Client, build func(uint64) (*http.Request, error), seq uint64) (int64, int64, string) {
	req, err := build(seq)
	if err != nil {
		return 0, 0, err.Error()
	}
	t0 := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return 0, 0, err.Error()
	}
	n, readErr := io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	lat := time.Since(t0).Nanoseconds()
	if readErr != nil {
		return 0, 0, readErr.Error()
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return 0, 0, fmt.Sprintf("HTTP %d", resp.StatusCode)
	}
	return n, lat, ""
}

type phaseRunner struct {
	client   *http.Client
	build    func(uint64) (*http.Request, error)
	stopAt   time.Time
	record   bool
	seq      atomic.Uint64
	reqs     atomic.Int64
	errs     atomic.Int64
	wire     atomic.Int64
	mu       sync.Mutex
	allLats  []int64
	firstErr string
}

func (p *phaseRunner) recordErr(msg string) {
	p.errs.Add(1)
	p.mu.Lock()
	if p.firstErr == "" {
		p.firstErr = msg
	}
	p.mu.Unlock()
}

func (p *phaseRunner) runWorker() {
	var localLats []int64
	for time.Now().Before(p.stopAt) {
		n, lat, errMsg := execSingleRequest(p.client, p.build, p.seq.Add(1))
		if errMsg != "" {
			p.recordErr(errMsg)
			continue
		}
		p.reqs.Add(1)
		p.wire.Add(n)
		if p.record {
			localLats = append(localLats, lat)
		}
	}
	if p.record && len(localLats) > 0 {
		p.mu.Lock()
		p.allLats = append(p.allLats, localLats...)
		p.mu.Unlock()
	}
}

func runPhase(client *http.Client, concurrency int, dur time.Duration, build func(uint64) (*http.Request, error), record bool) phaseStats {
	start := time.Now()
	p := &phaseRunner{
		client: client,
		build:  build,
		stopAt: start.Add(dur),
		record: record,
	}
	var wg sync.WaitGroup
	for range concurrency {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p.runWorker()
		}()
	}
	wg.Wait()
	return phaseStats{
		requests:    p.reqs.Load(),
		errors:      p.errs.Load(),
		wireBytes:   p.wire.Load(),
		elapsed:     time.Since(start),
		latenciesNs: p.allLats,
		firstErr:    p.firstErr,
	}
}

func percentileMs(ns []int64, p float64) float64 {
	if len(ns) == 0 {
		return 0
	}
	cp := make([]int64, len(ns))
	copy(cp, ns)
	sort.Slice(cp, func(i, j int) bool { return cp[i] < cp[j] })
	idx := int(float64(len(cp)-1) * p)
	return float64(cp[idx]) / 1e6
}

func newHTTPClient(concurrency int) *http.Client {
	return &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			DisableCompression:  true, // preserve raw gzip wire byte count
			MaxIdleConns:        concurrency * 2,
			MaxIdleConnsPerHost: concurrency * 2,
			IdleConnTimeout:     30 * time.Second,
		},
	}
}

func waitReady(url string, timeout time.Duration) int64 {
	start := time.Now()
	deadline := start.Add(timeout)
	c := &http.Client{Timeout: 2 * time.Second}
	for time.Now().Before(deadline) {
		resp, err := c.Get(url)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return time.Since(start).Milliseconds()
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	fatalf("server at %s did not become ready within %s", url, timeout)
	return 0
}

func resetServer(client *http.Client, base string) {
	req, err := http.NewRequest("POST", base+"/__bench/reset", nil)
	if err != nil {
		fatalf("build reset request: %v", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		fatalf("POST %s/__bench/reset failed: %v", base, err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		fatalf("POST %s/__bench/reset returned HTTP %d", base, resp.StatusCode)
	}
}

func fetchStats(client *http.Client, base string) BenchStats {
	resp, err := client.Get(base + "/__bench/stats")
	if err != nil {
		fatalf("GET %s/__bench/stats failed: %v", base, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, resp.Body)
		fatalf("GET %s/__bench/stats returned HTTP %d", base, resp.StatusCode)
	}
	var s BenchStats
	if err := json.NewDecoder(resp.Body).Decode(&s); err != nil {
		fatalf("decode %s/__bench/stats: %v", base, err)
	}
	return s
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "loadgen: "+format+"\n", args...)
	os.Exit(1)
}
