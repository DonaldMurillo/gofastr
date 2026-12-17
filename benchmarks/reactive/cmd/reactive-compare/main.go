// Command reactive-compare puts two or more reactive-load runs side by
// side: one markdown table per scenario, a column per run, and with two
// runs the second's change against the first.
//
//	go run ./benchmarks/reactive/cmd/reactive-compare -o results/COMPARE.md results/baseline results/native
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/DonaldMurillo/gofastr/benchmarks/reactive/internal/load"
	"github.com/DonaldMurillo/gofastr/internal/fileperm"
)

// run is one results directory: its summary and, when the comparison
// script wrote one, where its SUT was built from.
type run struct {
	dir    string
	sum    load.Summary
	source string
}

// metric is one row of a scenario table. num gives a number the change
// column can compare; text, when set, is shown instead and is not compared.
type metric struct {
	name string
	num  func(load.ScenarioDigest) float64
	text func(load.ScenarioDigest) string
	fmt  string
}

func f(name, format string, num func(load.ScenarioDigest) float64) metric {
	return metric{name: name, num: num, fmt: format}
}

func s(name string, text func(load.ScenarioDigest) string) metric {
	return metric{name: name, text: text}
}

var metrics = []metric{
	s("Status", func(d load.ScenarioDigest) string { return d.Status }),
	f("SUT CPU (cores)", "%.2f", func(d load.ScenarioDigest) float64 { return d.CPUCores }),
	f("SUT peak RSS (MiB)", "%.1f", func(d load.ScenarioDigest) float64 { return d.PeakRSSMiB }),
	f("Alloc (MiB/s)", "%.1f", func(d load.ScenarioDigest) float64 { return d.AllocMiBPerS }),
	f("GCs", "%.0f", func(d load.ScenarioDigest) float64 { return float64(d.GCCount) }),
	f("Mutation p50 (ms)", "%.1f", func(d load.ScenarioDigest) float64 { return d.MutationP50 }),
	f("Mutation p95 (ms)", "%.1f", func(d load.ScenarioDigest) float64 { return d.MutationP95 }),
	f("Mutation p99 (ms)", "%.1f", func(d load.ScenarioDigest) float64 { return d.MutationP99 }),
	f("Time to visible p50 (ms)", "%.1f", func(d load.ScenarioDigest) float64 { return d.TTVP50 }),
	f("Time to visible p95 (ms)", "%.1f", func(d load.ScenarioDigest) float64 { return d.TTVP95 }),
	f("Time to visible p99 (ms)", "%.1f", func(d load.ScenarioDigest) float64 { return d.TTVP99 }),
	f("Statements/write", "%.1f", func(d load.ScenarioDigest) float64 { return d.StmtsPerWrite }),
	f("Pushes/write", "%.2f", func(d load.ScenarioDigest) float64 { return d.PushesPerWrite }),
	f("Live syncs/write", "%.2f", func(d load.ScenarioDigest) float64 { return d.SyncsPerWrite }),
	f("Down (KiB/s)", "%.1f", func(d load.ScenarioDigest) float64 { return d.DownKiBPerS }),
	f("Rows expected", "%.0f", func(d load.ScenarioDigest) float64 { return float64(d.Expected) }),
	f("Rows missed", "%.0f", func(d load.ScenarioDigest) float64 { return float64(d.Missed) }),
	f("Rows delivered by a later version", "%.0f", func(d load.ScenarioDigest) float64 { return float64(d.Superseded) }),
	f("Bus drops", "%.0f", func(d load.ScenarioDigest) float64 { return float64(d.Dropped) }),
	f("Unauthorized", "%.0f", func(d load.ScenarioDigest) float64 { return float64(d.Unauthorized) }),
	f("Failed mutations", "%.0f", func(d load.ScenarioDigest) float64 { return float64(d.FailedMut) }),
	s("Converged", func(d load.ScenarioDigest) string { return d.Converged }),
	f("Load generator peak (cores)", "%.2f", func(d load.ScenarioDigest) float64 { return d.LoadgenCores }),
	f("Other processes (cores)", "%.2f", func(d load.ScenarioDigest) float64 { return d.OtherCores }),
}

func main() {
	out := flag.String("o", "", "write the markdown here instead of stdout")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: reactive-compare [-o file] <results dir> <results dir> [...]")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() < 2 {
		flag.Usage()
		os.Exit(2)
	}
	var runs []run
	for _, dir := range flag.Args() {
		r, err := read(dir)
		if err != nil {
			fmt.Fprintln(os.Stderr, "reactive-compare:", err)
			os.Exit(1)
		}
		runs = append(runs, r)
	}
	md := compare(runs)
	if *out == "" {
		fmt.Print(md)
		return
	}
	if err := fileperm.WriteOwnerOnly(*out, []byte(md)); err != nil {
		fmt.Fprintln(os.Stderr, "reactive-compare:", err)
		os.Exit(1)
	}
}

func read(dir string) (run, error) {
	r := run{dir: dir}
	b, err := os.ReadFile(filepath.Join(dir, "summary.json"))
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal(b, &r.sum); err != nil {
		return r, fmt.Errorf("%s: %w", dir, err)
	}
	if src, err := os.ReadFile(filepath.Join(dir, "sut-source.txt")); err == nil {
		r.source = strings.TrimSpace(string(src))
	}
	return r, nil
}

func compare(runs []run) string {
	var b strings.Builder
	labels := make([]string, len(runs))
	for i, r := range runs {
		labels[i] = r.sum.Env.Label
	}
	fmt.Fprintf(&b, "# Reactive benchmark: %s\n\n", strings.Join(labels, " vs "))
	header(&b, runs, "Run")
	envRow(&b, runs, "Delivery", func(r run) string { return r.sum.Env.Delivery })
	envRow(&b, runs, "SUT built from", func(r run) string { return or(r.source, "the load generator's commit") })
	envRow(&b, runs, "Load generator commit", func(r run) string { return r.sum.Env.Commit })
	envRow(&b, runs, "Started (UTC)", func(r run) string { return r.sum.Env.Started })
	envRow(&b, runs, "Warmup / steady", func(r run) string { return r.sum.Env.Warmup + " / " + r.sum.Env.Steady })
	envRow(&b, runs, "Host", func(r run) string {
		return fmt.Sprintf("%s, %d CPUs, %s", r.sum.Env.CPUModel, r.sum.Env.HostCPUs, r.sum.Env.GoVersion)
	})
	envRow(&b, runs, "SUT limits", func(r run) string {
		return fmt.Sprintf("GOMAXPROCS %d, GOMEMLIMIT %s", r.sum.Env.Limits.GOMAXPROCS, r.sum.Env.Limits.GOMEMLIMIT)
	})
	b.WriteString("\nRows delivered by a later version count as delivered, timed when that version arrived. Every path coalesces: the baseline's mailbox keeps the newest frame per island and a live sync reads the newest row.\n")
	for _, name := range scenarios(runs) {
		fmt.Fprintf(&b, "\n## %s\n\n", name)
		header(&b, runs, "Metric")
		for _, m := range metrics {
			metricRow(&b, runs, name, m)
		}
	}
	return b.String()
}

func header(b *strings.Builder, runs []run, first string) {
	b.WriteString("| " + first)
	for _, r := range runs {
		b.WriteString(" | " + r.sum.Env.Label)
	}
	if len(runs) == 2 {
		b.WriteString(" | Change")
	}
	b.WriteString(" |\n|---")
	for range runs {
		b.WriteString("|---:")
	}
	if len(runs) == 2 {
		b.WriteString("|---:")
	}
	b.WriteString("|\n")
}

func envRow(b *strings.Builder, runs []run, name string, val func(run) string) {
	b.WriteString("| " + name)
	for _, r := range runs {
		b.WriteString(" | " + val(r))
	}
	if len(runs) == 2 {
		b.WriteString(" | ")
	}
	b.WriteString(" |\n")
}

func metricRow(b *strings.Builder, runs []run, scenario string, m metric) {
	b.WriteString("| " + m.name)
	var vals []float64
	for _, r := range runs {
		d, ok := find(r, scenario)
		switch {
		case !ok:
			b.WriteString(" | n/a")
		case m.text != nil:
			b.WriteString(" | " + m.text(d))
		default:
			v := m.num(d)
			vals = append(vals, v)
			fmt.Fprintf(b, " | "+m.fmt, v)
		}
	}
	if len(runs) == 2 {
		b.WriteString(" | " + change(vals))
	}
	b.WriteString(" |\n")
}

// change is the second value against the first: a ratio when both are
// positive, otherwise blank.
func change(vals []float64) string {
	if len(vals) != 2 || vals[0] <= 0 || vals[1] < 0 {
		return ""
	}
	return fmt.Sprintf("%.2fx", vals[1]/vals[0])
}

func find(r run, name string) (load.ScenarioDigest, bool) {
	for _, d := range r.sum.Scenarios {
		if d.Name == name {
			return d, true
		}
	}
	return load.ScenarioDigest{}, false
}

// scenarios lists every scenario any run has, in the order they first
// appear.
func scenarios(runs []run) []string {
	var out []string
	seen := map[string]bool{}
	for _, r := range runs {
		for _, d := range r.sum.Scenarios {
			if !seen[d.Name] {
				seen[d.Name] = true
				out = append(out, d.Name)
			}
		}
	}
	return out
}

func or(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
