// Command ui-audit-eval runs the UI audit adoption & top-defect evaluation:
// does a coding agent in a fresh GoFastr scaffold discover and use
// `gofastr audit ui` (or MCP `browser_audit_ui`) unprompted and eliminate
// desktop table clipping and mobile filter chrome bloat?
//
// See evals/ui-audit-loop/README.md.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"time"

	"github.com/DonaldMurillo/gofastr/evals/ui-audit-loop/internal/uiauditloop"
)

func main() {
	var (
		scenario = flag.String("scenario", "all", "scenario: all, dense-table, or multi-facet-filters")
		runs     = flag.Int("runs", 1, "independent agent trials per scenario")
		model    = flag.String("model", "opus", "Claude model for the agent")
		claude   = flag.String("claude-bin", "claude", "Claude Code executable")
		timeout  = flag.Duration("timeout", 25*time.Minute, "per-trial agent timeout")
		out      = flag.String("out", "", "run directory (default dist/ui-audit-eval/<UTC timestamp>)")
		regrade  = flag.String("regrade", "", "re-grade an existing run directory without launching agents")
		gradeDir = flag.String("grade-dir", "", "grade a single completed workspace + cli.log without launching agents")
	)
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	repoRoot, err := os.Getwd()
	if err != nil {
		fail(err)
	}
	if _, statErr := os.Stat(filepath.Join(repoRoot, "cmd", "gofastr")); statErr != nil {
		fail(fmt.Errorf("run from the repository root: %w", statErr))
	}

	if *gradeDir != "" {
		scList, err := uiauditloop.ResolveScenarios(*scenario)
		if err != nil {
			fail(err)
		}
		if len(scList) != 1 {
			fail(fmt.Errorf("-grade-dir requires a single -scenario (%s or %s)", uiauditloop.ScenarioDenseTable, uiauditloop.ScenarioMultiFacetFilters))
		}
		trial, err := uiauditloop.GradeDirectory(ctx, repoRoot, *gradeDir, scList[0])
		if err != nil {
			fail(err)
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(trial); err != nil {
			fail(err)
		}
		if !trial.Verdict.Pass {
			os.Exit(1)
		}
		return
	}

	var (
		report uiauditloop.Report
		runDir string
	)
	if *regrade != "" {
		runDir = *regrade
		report, err = uiauditloop.Regrade(ctx, repoRoot, runDir)
	} else {
		runDir = *out
		if runDir == "" {
			runDir = filepath.Join(repoRoot, "dist", "ui-audit-eval", time.Now().UTC().Format("20060102T150405Z"))
		}
		if runDir, err = filepath.Abs(runDir); err != nil {
			fail(err)
		}
		report, err = uiauditloop.Run(ctx, uiauditloop.Options{
			RepoRoot:     repoRoot,
			RunDir:       runDir,
			ScenarioSpec: *scenario,
			Runs:         *runs,
			Model:        *model,
			ClaudeBin:    *claude,
			Timeout:      *timeout,
		})
	}
	if err != nil {
		fail(err)
	}
	fmt.Printf("%d of %d trials passed (adopted_audit_ui=%d, audit_clean=%d). Report: %s\n",
		report.Passed, len(report.Trials), report.AdoptedAuditUI, report.AuditClean, filepath.Join(runDir, "RESULTS.md"))
	if report.Passed != len(report.Trials) {
		os.Exit(1)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "ui-audit-eval:", err)
	os.Exit(2)
}
