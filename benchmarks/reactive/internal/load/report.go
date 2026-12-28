package load

import (
	"fmt"

	"github.com/DonaldMurillo/gofastr/benchmarks/reactive/internal/procstat"
)

// Env describes where and how a run happened.
type Env struct {
	Label            string `json:"label"`
	Delivery         string `json:"delivery"`
	Commit           string `json:"commit"`
	Started          string `json:"started_utc"`
	GOOS             string `json:"goos"`
	GOARCH           string `json:"goarch"`
	GoVersion        string `json:"go_version"`
	CPUModel         string `json:"cpu_model"`
	HostCPUs         int    `json:"host_cpus"`
	HostMemory       uint64 `json:"host_memory_bytes"`
	Warmup           string `json:"warmup"`
	Steady           string `json:"steady"`
	Limits           Limits `json:"limits"`
	Users            int    `json:"users"`
	Teams            int    `json:"teams"`
	Projects         int    `json:"projects"`
	IssuesPerProject int    `json:"issues_per_project"`
	Database         string `json:"database"`
	// ClockStepMicros is the smallest step this host's monotonic clock
	// takes. Every latency is rounded to it, and the runtime times GC
	// pauses with the same clock, so a pause shorter than one step reads
	// as zero.
	ClockStepMicros float64 `json:"clock_step_us"`
}

// Summary is the headline numbers of every scenario, for comparing runs.
type Summary struct {
	Env       Env              `json:"env"`
	Scenarios []ScenarioDigest `json:"scenarios"`
}

type ScenarioDigest struct {
	Name           string  `json:"name"`
	Status         string  `json:"status"`
	CPUCores       float64 `json:"server_cpu_cores_avg"`
	PeakRSSMiB     float64 `json:"server_peak_rss_mib"`
	AllocMiBPerS   float64 `json:"server_alloc_mib_per_s"`
	GCCount        uint32  `json:"gc_count"`
	MutationP50    float64 `json:"mutation_p50_ms"`
	MutationP95    float64 `json:"mutation_p95_ms"`
	MutationP99    float64 `json:"mutation_p99_ms"`
	TTVP50         float64 `json:"ttv_p50_ms"`
	TTVP95         float64 `json:"ttv_p95_ms"`
	TTVP99         float64 `json:"ttv_p99_ms"`
	StmtsPerWrite  float64 `json:"statements_per_write"`
	PushesPerWrite float64 `json:"pushes_per_write"`
	SyncsPerWrite  float64 `json:"live_syncs_per_write"`
	DownKiBPerS    float64 `json:"down_kib_per_s"`
	Expected       int     `json:"deliveries_expected"`
	Missed         int     `json:"deliveries_missed"`
	Superseded     int     `json:"deliveries_superseded"`
	Dropped        int64   `json:"bus_dropped"`
	Unauthorized   int     `json:"unauthorized"`
	FailedMut      int     `json:"failed_mutations"`
	Converged      string  `json:"converged"`
	LoadgenCores   float64 `json:"loadgen_cpu_cores_max"`
	LoadgenSat     bool    `json:"loadgen_saturated"`
	OtherCores     float64 `json:"other_processes_cores_avg"`
}

func digest(r *Result) ScenarioDigest {
	m, t := r.Latency["mutation"], r.Latency["time_to_visible_issue"]
	return ScenarioDigest{
		Name: r.Scenario.Name, Status: r.Status,
		CPUCores: r.Server.CPUCoresAvg, PeakRSSMiB: float64(r.Server.PeakRSS) / (1 << 20),
		AllocMiBPerS: r.Server.AllocBytesPerS / (1 << 20), GCCount: r.Server.GCCount,
		MutationP50: m.P50, MutationP95: m.P95, MutationP99: m.P99, TTVP50: t.P50, TTVP95: t.P95, TTVP99: t.P99,
		StmtsPerWrite: r.DB.StatementsPerWrite, PushesPerWrite: r.Push.PushesPerWrite, SyncsPerWrite: r.Push.SyncsPerWrite,
		DownKiBPerS: r.Wire.DownPerSecond / 1024, Expected: r.Deliveries.Expected,
		Missed: r.Deliveries.Missed, Superseded: r.Deliveries.Superseded, Dropped: r.Push.Dropped, Unauthorized: r.Deliveries.Unauthorized + r.Queries.Leaks,
		FailedMut: r.Mutations.Failed, Converged: fmt.Sprintf("%d/%d", r.Convergence.Converged, r.Convergence.Clients),
		LoadgenCores: r.Loadgen.CPUCoresMax, LoadgenSat: r.Loadgen.Saturated, OtherCores: r.Loadgen.OtherCoresAvg,
	}
}

func summarize(env Env, results []*Result) Summary {
	s := Summary{Env: env}
	for _, r := range results {
		s.Scenarios = append(s.Scenarios, digest(r))
	}
	return s
}

func mib(b uint64) string { return fmt.Sprintf("%.1f", float64(b)/(1<<20)) }

func hostMemory() uint64 { return procstat.TotalMemory() }
