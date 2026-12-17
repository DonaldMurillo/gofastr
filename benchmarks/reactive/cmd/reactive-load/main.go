// Command reactive-load runs the reactive benchmark: it builds the SUT,
// starts it as a separate, resource-limited process per scenario, drives
// it with headless clients and writes JSON results and REPORT.md.
//
//	go run ./benchmarks/reactive/cmd/reactive-load -label baseline
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/benchmarks/reactive/internal/load"
)

func main() {
	label := flag.String("label", "baseline", "name of this run; results go to <out>/<label>")
	out := flag.String("out", filepath.Join("benchmarks", "reactive", "results"), "results root")
	work := flag.String("work", "", "scratch directory for databases and SUT logs (default: a temp dir)")
	delivery := flag.String("delivery", "baseline", "SUT delivery path")
	scenarios := flag.String("scenarios", "all", "comma-separated scenario names, or all")
	warmup := flag.Duration("warmup", 3*time.Second, "warmup before the measured window")
	steady := flag.Duration("steady", 30*time.Second, "measured window per scenario")
	reps := flag.Int("ops-reps", 50, "calls per operation in the ops scenario")
	procs := flag.Int("gomaxprocs", 2, "GOMAXPROCS for the SUT")
	memlimit := flag.String("gomemlimit", "128MiB", "GOMEMLIMIT for the SUT")
	capMiB := flag.Uint64("memory-cap-mib", 1024, "hard per-process memory cap for the SUT, where the OS supports one (0 = none)")
	sutBin := flag.String("sut", "", "prebuilt reactive-sut binary (default: build it)")
	profile := flag.Bool("profile", false, "save the SUT's CPU and allocation profiles for each measured window beside the results")
	windowMin := flag.Duration("live-window-min", 0, "SUT live batch window minimum (0 keeps the framework default)")
	windowMax := flag.Duration("live-window-max", 0, "SUT live batch window maximum")
	clientGap := flag.String("client-gap", "", `what-if: the live client's gap between syncs instead of the browser's 100 ms: a duration, "adaptive" (as long as the last sync took, at most 100 ms) or "flight" (20 ms, or 100 ms after a mark arrived mid-sync)`)
	flag.Parse()
	var gap time.Duration
	rule := ""
	switch *clientGap {
	case "", "adaptive", "flight":
		rule = *clientGap
	default:
		d, err := time.ParseDuration(*clientGap)
		if err != nil {
			fmt.Fprintln(os.Stderr, "reactive-load: -client-gap:", err)
			os.Exit(2)
		}
		gap = d
	}
	var sutArgs []string
	if *windowMin > 0 {
		sutArgs = append(sutArgs, "-live-window-min", windowMin.String(), "-live-window-max", windowMax.String())
	}

	selected := load.Select(strings.Split(*scenarios, ","))
	if len(selected) == 0 {
		fmt.Fprintln(os.Stderr, "reactive-load: no scenario matches", *scenarios)
		os.Exit(2)
	}
	if *work == "" {
		dir, err := os.MkdirTemp("", "reactive-bench-")
		if err != nil {
			fmt.Fprintln(os.Stderr, "reactive-load:", err)
			os.Exit(1)
		}
		*work = dir
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	err := load.Run(ctx, load.Options{
		Out: filepath.Join(*out, *label), Work: *work, Delivery: *delivery, Label: *label,
		Warmup: *warmup, Steady: *steady, OpsReps: *reps, SUTBinary: *sutBin, SUTArgs: sutArgs, Profile: *profile, ClientGap: gap, ClientRule: rule, Scenarios: selected,
		Limits: load.Limits{GOMAXPROCS: *procs, GOMEMLIMIT: *memlimit, MemoryCap: *capMiB << 20},
		Log: func(format string, args ...any) {
			fmt.Fprintf(os.Stderr, time.Now().Format("15:04:05 ")+format+"\n", args...)
		},
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "reactive-load:", err)
		os.Exit(1)
	}
	fmt.Fprintln(os.Stderr, "reactive-load: results in", filepath.Join(*out, *label), "; scratch in", *work)
}
