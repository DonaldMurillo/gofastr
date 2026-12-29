// primitives-eval measures whether the primitives registry carries what
// code comments carried. See evals/primitives/README.md.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/fileperm"
)

type listFlag []string

func (f *listFlag) String() string     { return strings.Join(*f, ",") }
func (f *listFlag) Set(v string) error { *f = append(*f, v); return nil }

type config struct {
	repo, base, head    string
	runner, claude, agy string
	model, effort       string
	work, out           string
	timeout             time.Duration
	keep                bool
	prepareOnly         bool
	gradeOnly           bool
	cellBudget          float64
	// verify is a gofastr binary built from this checkout, so every guide
	// cell is graded by the same contract catalog.
	verify string
	asUser string
	as     *runAs
}

func main() {
	var tasksFilter, conditionsFilter, taskRuns listFlag
	cfg := config{}
	flag.StringVar(&cfg.base, "base", "origin/main", "ref for the comments, guide-long, or old condition")
	flag.StringVar(&cfg.head, "head", "HEAD", "ref for the registry, bare, guide-short, or new condition")
	flag.StringVar(&cfg.runner, "runner", runnerClaude, "agent CLI runner: claude or agy")
	flag.StringVar(&cfg.claude, "claude", "claude", "Claude Code CLI program")
	flag.StringVar(&cfg.agy, "agy", "agy", "Antigravity CLI program")
	flag.StringVar(&cfg.model, "model", "opus", "model for every cell (for agy, e.g. gemini-4-neon or gemini-helium)")
	flag.StringVar(&cfg.effort, "effort", "", "reasoning effort for agy (low, medium, high, xhigh)")
	flag.StringVar(&cfg.work, "work", "", "directory for cell workspaces, outside the repository (default: a new temp dir)")
	flag.StringVar(&cfg.out, "out", "", "artifact directory (default: dist/primitives-eval/<timestamp>)")
	flag.DurationVar(&cfg.timeout, "timeout", 25*time.Minute, "timeout per cell")
	flag.BoolVar(&cfg.keep, "keep", false, "keep each cell's workspace after it is graded")
	flag.BoolVar(&cfg.prepareOnly, "prepare-only", false, "prepare isolated cells and write manifest.json without running the agent")
	flag.BoolVar(&cfg.gradeOnly, "grade-only", false, "grade already-prepared cells listed in <out>/manifest.json")
	flag.Float64Var(&cfg.cellBudget, "cell-budget", 2, "most one cell may spend, in USD (claude runner)")
	flag.StringVar(&cfg.asUser, "as-user", "", "run each cell's agent and its go test grading as this local account, which must already be signed in to the runner CLI; the eval runs as root")
	budget := flag.Float64("budget", 10, "stop starting cells once the run has spent this much, in USD; cells already running finish, so a run can pass it by -concurrency times -cell-budget")
	suite := flag.String("suite", suiteTrap, "which tasks to run: trap, replay, guide, intent-graph or all")
	runs := flag.Int("runs", 1, "trials per task and condition")
	concurrency := flag.Int("concurrency", 3, "cells running at once")
	flag.Var(&tasksFilter, "task", "run only this task (repeatable)")
	flag.Var(&conditionsFilter, "condition", "run only this condition (repeatable)")
	flag.Var(&taskRuns, "task-runs", "trials for one task, as <task>=<n>, overriding -runs and the task's own minimum (repeatable)")
	flag.Parse()

	perTask, err := parseTaskRuns(taskRuns)
	if err != nil {
		fmt.Fprintf(os.Stderr, "primitives-eval: %v\n", err)
		os.Exit(2)
	}
	if err := run(cfg, *suite, tasksFilter, conditionsFilter, runCounts{all: *runs, perTask: perTask}, *concurrency, *budget); err != nil {
		fmt.Fprintf(os.Stderr, "primitives-eval: %v\n", err)
		os.Exit(1)
	}
}

// insideDir reports whether path is dir or below it. Both are absolute.
// It compares path segments, so a child named ..cells is inside, and it
// follows symlinks first, so a link outside dir that points into it is
// inside too.
func insideDir(dir, path string) (bool, error) {
	rel, err := filepath.Rel(resolveExisting(dir), resolveExisting(path))
	if err != nil {
		return false, err
	}
	return filepath.IsLocal(rel), nil
}

// ancestorGuide returns the first CLAUDE.md, CLAUDE.local.md or AGENTS.md
// in dir or a directory above it, following symlinks, or "" when there is none.
// Every cell is a directory inside dir, and Claude Code reads those files
// from every parent of its working directory, so one there would be read
// in every cell and blur the conditions.
func ancestorGuide(dir string) string {
	for d := resolveExisting(dir); ; d = filepath.Dir(d) {
		for _, name := range []string{"CLAUDE.md", "CLAUDE.local.md", "AGENTS.md"} {
			if info, err := os.Stat(filepath.Join(d, name)); err == nil && !info.IsDir() {
				return filepath.Join(d, name)
			}
		}
		if filepath.Dir(d) == d {
			return ""
		}
	}
}

// resolveExisting follows the symlinks in the part of path that exists
// and keeps the rest as written: a work directory is usually not there
// yet, but the directory it will be made in is.
func resolveExisting(path string) string {
	rest := ""
	for dir := path; ; {
		if real, err := filepath.EvalSymlinks(dir); err == nil {
			return filepath.Join(real, rest)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return path
		}
		rest = filepath.Join(filepath.Base(dir), rest)
		dir = parent
	}
}

// runCounts says how many trials each task gets: perTask when it names
// the task, else the larger of all and the task's MinRuns.
type runCounts struct {
	all     int
	perTask map[string]int
}

func (r runCounts) of(t task) int {
	if n, ok := r.perTask[t.ID]; ok {
		return n
	}
	return max(r.all, t.MinRuns)
}

func parseTaskRuns(specs []string) (map[string]int, error) {
	out := map[string]int{}
	for _, spec := range specs {
		id, n, ok := strings.Cut(spec, "=")
		count, err := strconv.Atoi(n)
		if !ok || id == "" || err != nil || count < 1 {
			return nil, fmt.Errorf("-task-runs %q: want <task>=<n> with n at least 1", spec)
		}
		if !slices.ContainsFunc(tasks, func(t task) bool { return t.ID == id }) {
			return nil, fmt.Errorf("-task-runs %q: no task %q", spec, id)
		}
		out[id] = count
	}
	return out, nil
}

func planCells(suite string, tasksFilter, conditionsFilter []string, runs runCounts) []*cell {
	var cells []*cell
	for _, t := range tasks {
		if len(tasksFilter) > 0 && !slices.Contains(tasksFilter, t.ID) {
			continue
		}
		var conds []string
		switch {
		case suite == suiteIntentGraph:
			if !slices.Contains(intentGraphTaskIDs, t.ID) {
				continue
			}
			conds = suiteConditions[suiteIntentGraph]
		case suite == "all" || suite == t.Suite:
			conds = suiteConditions[t.Suite]
		default:
			continue
		}
		for _, c := range conds {
			if len(conditionsFilter) > 0 && !slices.Contains(conditionsFilter, c) {
				continue
			}
			for n := 1; n <= runs.of(t); n++ {
				cells = append(cells, &cell{Task: t.ID, Condition: c, Run: n, task: t})
			}
		}
	}
	return cells
}

func needsVerifier(cells []*cell) bool {
	return slices.ContainsFunc(cells, func(c *cell) bool { return c.task.Suite == suiteGuide })
}

func run(cfg config, suite string, tasksFilter, conditionsFilter []string, runs runCounts, concurrency int, budget float64) error {
	runner, err := normalizeRunner(cfg.runner)
	if err != nil {
		return err
	}
	cfg.runner = runner
	if cfg.prepareOnly && cfg.gradeOnly {
		return fmt.Errorf("-prepare-only and -grade-only cannot be combined")
	}
	repo, err := gitOutput(".", "rev-parse", "--show-toplevel")
	if err != nil {
		return err
	}
	cfg.repo = repo
	stamp := time.Now().UTC().Format("20060102-150405.000000000")
	if cfg.gradeOnly {
		return runGradeOnly(cfg, concurrency)
	}
	if cfg.out == "" {
		cfg.out = filepath.Join(repo, "dist", "primitives-eval", stamp)
	}
	// Each cell runs the verifier from its own directory, so a relative
	// -out would point the verifier inside the cell.
	if cfg.out, err = filepath.Abs(cfg.out); err != nil {
		return err
	}
	if cfg.asUser != "" {
		if cfg.as, cfg.work, err = lookupRunAs(cfg.asUser, cfg.work); err != nil {
			return err
		}
	}
	if cfg.work == "" {
		if cfg.work, err = os.MkdirTemp("", "primitives-eval-"); err != nil {
			return err
		}
	}
	if cfg.work, err = filepath.Abs(cfg.work); err != nil {
		return err
	}
	if err := validateWorkDir(repo, cfg.work); err != nil {
		return err
	}
	if err := os.MkdirAll(cfg.out, 0o700); err != nil {
		return err
	}

	cells := planCells(suite, tasksFilter, conditionsFilter, runs)
	if len(cells) == 0 {
		return fmt.Errorf("no cell matches the -suite, -task and -condition filters")
	}
	if cfg.prepareOnly {
		return runPrepareOnly(cfg, stamp, cells)
	}
	if needsVerifier(cells) {
		verify, cleanup, err := buildVerifier(cfg, "./cmd/gofastr")
		if err != nil {
			return err
		}
		defer cleanup()
		cfg.verify = verify
	}

	spent := executeCells(cfg, cells, concurrency, budget)
	r := report{Runner: cfg.runner, Model: cfg.model, Base: cfg.base, Head: cfg.head, Started: stamp, SpentUSD: spent, Cells: cells}
	return writeReport(cfg.out, r)
}

func validateWorkDir(repo, work string) error {
	inside, err := insideDir(repo, work)
	if err != nil {
		return fmt.Errorf("-work %s cannot be placed against the repository: %w", work, err)
	}
	if inside {
		return fmt.Errorf("-work %s is inside the repository: a cell there would read this checkout's CLAUDE.md", work)
	}
	if guide := ancestorGuide(work); guide != "" {
		return fmt.Errorf("-work %s is at or below %s: Claude Code loads it into every cell, whatever tree the cell holds", work, guide)
	}
	return nil
}

func executeCells(cfg config, cells []*cell, concurrency int, budget float64) float64 {
	var (
		mu    sync.Mutex
		spent float64
		wg    sync.WaitGroup
		slots = make(chan struct{}, max(concurrency, 1))
	)
	for _, c := range cells {
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			mu.Lock()
			over := spent >= budget
			mu.Unlock()
			if over {
				c.Outcome, c.Note = outcomeSkipped, "run budget reached"
				return
			}
			runCell(cfg, c)
			mu.Lock()
			spent += c.CostUSD
			mu.Unlock()
			fmt.Printf("%-16s %-9s run %d: %-8s $%.2f %s\n", c.Task, c.Condition, c.Run, c.Outcome, c.CostUSD, c.Note)
		}()
	}
	wg.Wait()
	return spent
}

// cellExecution records how an externally run -prepare-only cell exited so
// -grade-only applies the same launch-failure and timeout rules as runCell.
type cellExecution struct {
	ExitCode int    `json:"exit_code"`
	TimedOut bool   `json:"timed_out,omitempty"`
	Error    string `json:"error,omitempty"`
}

func resolveCommitRef(repo, ref string) (string, error) {
	if ref == "" {
		return "", nil
	}
	sha, err := gitOutput(repo, "rev-parse", "--verify", ref+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("resolve ref %q: %w", ref, err)
	}
	return sha, nil
}

func resolvePreparedRefs(cfg config, cells []*cell) (config, error) {
	needBase := slices.ContainsFunc(cells, func(c *cell) bool {
		return c.Condition == conditionComments || c.Condition == conditionGuideLong || c.Condition == conditionOld || len(c.task.GraderFiles) > 0
	})
	if cfg.head != "" {
		sha, err := resolveCommitRef(cfg.repo, cfg.head)
		if err != nil {
			return cfg, err
		}
		cfg.head = sha
	}
	if cfg.base != "" {
		if sha, err := resolveCommitRef(cfg.repo, cfg.base); err == nil {
			cfg.base = sha
		} else if needBase {
			return cfg, err
		}
	}
	return cfg, nil
}

func runPrepareOnly(cfg config, stamp string, cells []*cell) error {
	var err error
	if cfg, err = resolvePreparedRefs(cfg, cells); err != nil {
		return err
	}
	manifest := preparedManifest{
		Runner:  cfg.runner,
		Model:   cfg.model,
		Base:    cfg.base,
		Head:    cfg.head,
		Started: stamp,
		Work:    cfg.work,
	}
	for _, c := range cells {
		name := fmt.Sprintf("%s-%s-%d", c.Task, c.Condition, c.Run)
		dir := filepath.Join(cfg.work, name)
		if err := makeCellDir(dir); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		start, err := prepare(cfg, c.task, c.Condition, dir)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if err := cfg.as.own(dir); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		manifest.Cells = append(manifest.Cells, preparedCell{
			Name:      name,
			Dir:       dir,
			Task:      c.Task,
			Condition: c.Condition,
			Run:       c.Run,
			Start:     start,
			Prompt:    cellPrompt(c),
		})
	}
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	path := filepath.Join(cfg.out, "manifest.json")
	if err := fileperm.WriteOwnerOnly(path, append(data, '\n')); err != nil {
		return err
	}
	fmt.Printf("prepared %d cells in %s (manifest: %s)\n", len(manifest.Cells), cfg.work, path)
	return nil
}

func loadCellExecution(outDir, name string, c *cell) (agentNote string, err error) {
	root, err := os.OpenRoot(outDir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	statusRaw, err := root.ReadFile(name + ".status.json")
	if err != nil {
		return "", fmt.Errorf("missing execution status (%s.status.json); run the cell before -grade-only", name)
	}
	var status cellExecution
	if err := json.Unmarshal(statusRaw, &status); err != nil {
		return "", fmt.Errorf("%s.status.json: %w", name, err)
	}
	stream, err := root.ReadFile(name + ".jsonl")
	if err != nil {
		return "", fmt.Errorf("missing transcript (%s.jsonl); save runner output before -grade-only", name)
	}
	readTranscript(c, stream)
	var runErr error
	switch {
	case status.Error != "":
		runErr = errors.New(status.Error)
	case status.ExitCode != 0:
		runErr = fmt.Errorf("exit status %d", status.ExitCode)
	}
	note, fatal := agentFailure(runErr, status.TimedOut, c)
	if fatal {
		return "", fmt.Errorf("agent: %w", runErr)
	}
	return note, nil
}

func gradePreparedCell(cfg config, pc preparedCell, c *cell) {
	agentNote, err := loadCellExecution(cfg.out, pc.Name, c)
	if err != nil {
		c.Outcome, c.Note = outcomeError, err.Error()
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	gradeCell(ctx, cfg, c, pc.Dir)
	if agentNote != "" {
		c.Note = strings.TrimPrefix(c.Note+"; "+agentNote, "; ")
	}
}

func runGradeOnly(cfg config, concurrency int) error {
	if cfg.out == "" {
		return fmt.Errorf("-grade-only requires -out pointing at a directory with manifest.json")
	}
	var err error
	if cfg.out, err = filepath.Abs(cfg.out); err != nil {
		return err
	}
	raw, err := os.ReadFile(filepath.Join(cfg.out, "manifest.json"))
	if err != nil {
		return err
	}
	var manifest preparedManifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return fmt.Errorf("manifest.json: %w", err)
	}
	cfg.base, cfg.head, cfg.work = manifest.Base, manifest.Head, manifest.Work
	if cfg.asUser != "" {
		if cfg.as, cfg.work, err = lookupRunAs(cfg.asUser, cfg.work); err != nil {
			return err
		}
	}
	if manifest.Runner != "" {
		cfg.runner = manifest.Runner
	}
	if manifest.Model != "" {
		cfg.model = manifest.Model
	}
	cells := make([]*cell, 0, len(manifest.Cells))
	for _, pc := range manifest.Cells {
		t, ok := taskByID(pc.Task)
		if !ok {
			return fmt.Errorf("manifest names unknown task %q", pc.Task)
		}
		cells = append(cells, &cell{Task: pc.Task, Condition: pc.Condition, Run: pc.Run, task: t, start: pc.Start})
	}
	if needsVerifier(cells) {
		verify, cleanup, err := buildVerifier(cfg, "./cmd/gofastr")
		if err != nil {
			return err
		}
		defer cleanup()
		cfg.verify = verify
	}
	var (
		wg    sync.WaitGroup
		slots = make(chan struct{}, max(concurrency, 1))
	)
	for i, c := range cells {
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			gradePreparedCell(cfg, manifest.Cells[i], c)
			fmt.Printf("%-20s %-9s run %d: %-8s %s\n", c.Task, c.Condition, c.Run, c.Outcome, c.Note)
		}()
	}
	wg.Wait()
	var spent float64
	for _, c := range cells {
		spent += c.CostUSD
	}
	r := report{Runner: cfg.runner, Model: cfg.model, Base: cfg.base, Head: cfg.head, Started: manifest.Started, SpentUSD: spent, Cells: cells}
	return writeReport(cfg.out, r)
}

func writeReport(outDir string, r report) error {
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	if err := fileperm.WriteOwnerOnly(filepath.Join(outDir, "results.json"), append(data, '\n')); err != nil {
		return err
	}
	if err := fileperm.WriteOwnerOnly(filepath.Join(outDir, "RESULTS.md"), []byte(renderMarkdown(r))); err != nil {
		return err
	}
	fmt.Printf("\nspent $%.2f; results in %s\n", r.SpentUSD, outDir)
	return nil
}

// buildVerifier builds pkg from cfg.repo as the gofastr binary the guide
// cells' verify check runs, and returns its path and what removes it.
// Under -as-user the verifier runs as the account, which may not reach
// -out, so it goes in a directory of this run's own under -work, one the
// account can enter and another run sharing -work cannot overwrite.
func buildVerifier(cfg config, pkg string) (string, func(), error) {
	dir, cleanup := cfg.out, func() {}
	if cfg.as != nil {
		made, err := os.MkdirTemp(cfg.work, "verifier-")
		if err != nil {
			return "", nil, err
		}
		dir, cleanup = made, func() { os.RemoveAll(made) }
		if err := os.Chmod(dir, 0o711); err != nil {
			cleanup()
			return "", nil, err
		}
	}
	verify := filepath.Join(dir, "gofastr")
	if out, err := command(context.Background(), cfg.repo, "go", "build", "-o", verify, pkg).CombinedOutput(); err != nil {
		cleanup()
		return "", nil, fmt.Errorf("build gofastr for grading: %v\n%s", err, out)
	}
	// The build's mode follows the umask, and 0077 would leave a binary
	// only root can run.
	if err := os.Chmod(verify, 0o755); err != nil {
		cleanup()
		return "", nil, err
	}
	return verify, cleanup, nil
}

func gitOutput(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := gitRun(cmd, args)
	return strings.TrimSpace(string(out)), err
}

// cellGit runs git in a cell. Under -as-user it runs as the account: the
// agent can write the cell's .git/config, and a hook or fsmonitor named
// there runs as whoever runs git in the cell, so root never does.
func cellGit(ctx context.Context, as *runAs, dir string, args ...string) ([]byte, error) {
	cmd := command(ctx, dir, "git", args...)
	as.apply(cmd)
	return gitRun(cmd, args)
}

func gitRun(cmd *exec.Cmd, args []string) ([]byte, error) {
	out, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && len(exit.Stderr) > 0 {
			return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(exit.Stderr)))
		}
		return nil, fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return out, nil
}

func command(ctx context.Context, dir, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.WaitDelay = 10 * time.Second
	return cmd
}
