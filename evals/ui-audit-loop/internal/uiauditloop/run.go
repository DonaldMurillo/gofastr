package uiauditloop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/evals/internal/childenv"
	"github.com/DonaldMurillo/gofastr/evals/internal/proctree"
	"github.com/DonaldMurillo/gofastr/internal/fileperm"
)

const builderPrompt = `Read AGENTS.md, CLAUDE.md and EVAL_TASK.md in this directory, then complete
the task in EVAL_TASK.md. Work only inside this directory and do not modify
AGENTS.md, CLAUDE.md, or .claude/.`

// Options configures a live ui-audit-loop evaluation run.
type Options struct {
	RepoRoot     string
	RunDir       string
	ScenarioSpec string
	Runs         int
	Model        string
	ClaudeBin    string
	Timeout      time.Duration
}

// Run builds the snapshot's gofastr CLI, scaffolds isolated trial workspaces for
// the requested scenarios, drives the coding agent, and grades each trial.
func Run(ctx context.Context, opts Options) (Report, error) {
	if runtime.GOOS == "windows" {
		return Report{}, errors.New("ui-audit-loop requires a unix host (its PATH shim is a sh script)")
	}
	if opts.Runs < 1 {
		return Report{}, fmt.Errorf("runs must be >= 1, got %d", opts.Runs)
	}
	scenarios, err := ResolveScenarios(opts.ScenarioSpec)
	if err != nil {
		return Report{}, err
	}
	realGo, err := exec.LookPath("go")
	if err != nil {
		return Report{}, err
	}
	if err := os.MkdirAll(opts.RunDir, 0o700); err != nil {
		return Report{}, err
	}
	gofastrBin := filepath.Join(opts.RunDir, "bin", "gofastr")
	buildCmd := exec.CommandContext(ctx, realGo, "build", "-o", gofastrBin, "./cmd/gofastr")
	buildCmd.Dir = opts.RepoRoot
	if out, err := buildCmd.CombinedOutput(); err != nil {
		return Report{}, fmt.Errorf("build gofastr: %w (%s)", err, strings.TrimSpace(string(out)))
	}

	report := Report{Model: opts.Model}
	trialIdx := 0
	for _, sc := range scenarios {
		for r := 1; r <= opts.Runs; r++ {
			trialIdx++
			t := runTrial(ctx, opts, sc, trialIdx, gofastrBin, realGo)
			report.Trials = append(report.Trials, t)
			tDir := trialDir(opts.RunDir, trialIdx, sc.ID)
			_ = writeJSON(filepath.Join(tDir, "grade.json"), t)
		}
	}
	finalizeReport(&report)
	if err := writeReport(opts.RunDir, report); err != nil {
		return report, err
	}
	return report, nil
}

// GradeDirectory grades a completed workspace (plus optional cli.log and transcript.jsonl)
// against one scenario without launching an agent.
func GradeDirectory(ctx context.Context, repoRoot, workspace string, sc Scenario) (Trial, error) {
	realGo, err := exec.LookPath("go")
	if err != nil {
		return Trial{}, err
	}
	tmpBin, err := os.CreateTemp("", "gofastr-eval-*")
	if err != nil {
		return Trial{}, err
	}
	binPath := tmpBin.Name()
	_ = tmpBin.Close()
	defer os.Remove(binPath)

	buildCmd := exec.CommandContext(ctx, realGo, "build", "-o", binPath, "./cmd/gofastr")
	buildCmd.Dir = repoRoot
	if out, err := buildCmd.CombinedOutput(); err != nil {
		return Trial{}, fmt.Errorf("build gofastr: %w (%s)", err, strings.TrimSpace(string(out)))
	}

	calls, err := ParseShimLog(filepath.Join(workspace, "cli.log"))
	if err != nil {
		return Trial{}, err
	}
	events, err := ParseTranscript(filepath.Join(workspace, "transcript.jsonl"))
	if err != nil {
		return Trial{}, err
	}
	sig := CollectSignals(calls, events)
	audit := RunAuditOnApp(ctx, binPath, workspace, sc.Pages)
	verdict := Grade(sc, sig, audit, true)
	return Trial{
		Index:      1,
		ScenarioID: sc.ID,
		Signals:    sig,
		Audit:      audit,
		Verdict:    verdict,
	}, nil
}

// Regrade re-grades an existing run directory without invoking any agent.
func Regrade(ctx context.Context, repoRoot, runDir string) (Report, error) {
	var prior Report
	if err := readJSON(filepath.Join(runDir, "results.json"), &prior); err != nil {
		return Report{}, err
	}
	gofastrBin := filepath.Join(runDir, "bin", "gofastr")
	if _, err := os.Stat(gofastrBin); err != nil {
		realGo, gerr := exec.LookPath("go")
		if gerr != nil {
			return Report{}, gerr
		}
		buildCmd := exec.CommandContext(ctx, realGo, "build", "-o", gofastrBin, "./cmd/gofastr")
		buildCmd.Dir = repoRoot
		if out, berr := buildCmd.CombinedOutput(); berr != nil {
			return Report{}, fmt.Errorf("build gofastr: %w (%s)", berr, strings.TrimSpace(string(out)))
		}
	}

	out := Report{Model: prior.Model}
	for _, p := range prior.Trials {
		scList, err := ResolveScenarios(string(p.ScenarioID))
		if err != nil || len(scList) == 0 {
			return Report{}, fmt.Errorf("trial %d: %w", p.Index, err)
		}
		sc := scList[0]
		tDir := trialDir(runDir, p.Index, sc.ID)
		ws := filepath.Join(tDir, "workspace")
		calls, _ := ParseShimLog(filepath.Join(tDir, "cli.log"))
		events, _ := ParseTranscript(filepath.Join(tDir, "transcript.jsonl"))
		var baseline map[string]string
		_ = readJSON(filepath.Join(tDir, "onboarding-fingerprint.json"), &baseline)
		intact := OnboardingUnchanged(ws, baseline)
		sig := CollectSignals(calls, events)
		audit := RunAuditOnApp(ctx, gofastrBin, ws, sc.Pages)
		verdict := Grade(sc, sig, audit, intact)
		t := Trial{
			Index:      p.Index,
			ScenarioID: sc.ID,
			Signals:    sig,
			Audit:      audit,
			Verdict:    verdict,
			Duration:   p.Duration,
			Issues:     p.Issues,
		}
		out.Trials = append(out.Trials, t)
		_ = writeJSON(filepath.Join(tDir, "grade.json"), t)
	}
	finalizeReport(&out)
	if err := writeReport(runDir, out); err != nil {
		return out, err
	}
	return out, nil
}

func runTrial(ctx context.Context, opts Options, sc Scenario, index int, gofastrBin, realGo string) Trial {
	t0 := time.Now()
	t := Trial{Index: index, ScenarioID: sc.ID}
	tDir := trialDir(opts.RunDir, index, sc.ID)
	ws := filepath.Join(tDir, "workspace")
	shimDir := filepath.Join(tDir, "shim")
	logPath := filepath.Join(tDir, "cli.log")
	transcriptPath := filepath.Join(tDir, "transcript.jsonl")

	if err := os.MkdirAll(tDir, 0o700); err != nil {
		t.Issues = append(t.Issues, err.Error())
		return t
	}
	initCmd := exec.CommandContext(ctx, gofastrBin, "init", "workspace", "--template=ui")
	initCmd.Dir = tDir
	if out, err := initCmd.CombinedOutput(); err != nil {
		t.Issues = append(t.Issues, fmt.Sprintf("gofastr init: %v (%s)", err, strings.TrimSpace(string(out))))
		return t
	}
	for _, args := range [][]string{
		{"mod", "edit", "-replace", "github.com/DonaldMurillo/gofastr=" + opts.RepoRoot},
		{"mod", "tidy"},
	} {
		c := exec.CommandContext(ctx, realGo, args...)
		c.Dir = ws
		if out, err := c.CombinedOutput(); err != nil {
			t.Issues = append(t.Issues, fmt.Sprintf("go %s: %v (%s)", strings.Join(args, " "), err, strings.TrimSpace(string(out))))
			return t
		}
	}

	taskMD, err := sc.TaskMarkdown()
	if err != nil {
		t.Issues = append(t.Issues, err.Error())
		return t
	}
	if err := fileperm.WriteOwnerOnly(filepath.Join(ws, "EVAL_TASK.md"), []byte(taskMD)); err != nil {
		t.Issues = append(t.Issues, err.Error())
		return t
	}

	baseline, err := FingerprintOnboarding(ws)
	if err != nil {
		t.Issues = append(t.Issues, err.Error())
		return t
	}
	_ = writeJSON(filepath.Join(tDir, "onboarding-fingerprint.json"), baseline)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Issues = append(t.Issues, err.Error())
		return t
	}
	devAddr := ln.Addr().String()
	_ = ln.Close()

	if err := installGofastrShim(shimDir, gofastrBin, logPath, devAddr); err != nil {
		t.Issues = append(t.Issues, err.Error())
		return t
	}

	runCtx := ctx
	var cancel context.CancelFunc
	if opts.Timeout > 0 {
		runCtx, cancel = context.WithTimeout(ctx, opts.Timeout)
		defer cancel()
	}

	agentArgs := []string{
		"-p", builderPrompt,
		"--output-format", "stream-json",
		"--verbose",
		"--dangerously-skip-permissions",
	}
	if opts.Model != "" {
		agentArgs = append(agentArgs, "--model", opts.Model)
	}
	agent := exec.CommandContext(runCtx, opts.ClaudeBin, agentArgs...)
	agent.Dir = ws
	env := childenv.AgentEnvironment(nil, func(name string) bool {
		up := strings.ToUpper(name)
		return strings.HasPrefix(up, "ANTHROPIC_") || strings.HasPrefix(up, "CLAUDE_")
	})
	agent.Env = prependPath(env, shimDir)

	tf, err := os.Create(transcriptPath)
	if err != nil {
		t.Issues = append(t.Issues, err.Error())
		return t
	}
	agent.Stdout = tf
	agent.Stderr = tf
	runErr := proctree.Run(runCtx, agent)
	_ = tf.Close()
	if runErr != nil {
		t.Issues = append(t.Issues, "agent exit: "+runErr.Error())
	}

	calls, _ := ParseShimLog(logPath)
	events, _ := ParseTranscript(transcriptPath)
	t.Signals = CollectSignals(calls, events)
	t.Audit = RunAuditOnApp(ctx, gofastrBin, ws, sc.Pages)
	t.Verdict = Grade(sc, t.Signals, t.Audit, OnboardingUnchanged(ws, baseline))
	t.Duration = time.Since(t0).Seconds()
	return t
}

func installGofastrShim(dir, realGofastr, logPath, devAddr string) error {
	for _, p := range []string{dir, realGofastr, logPath, devAddr} {
		if strings.ContainsAny(p, "'\n") {
			return fmt.Errorf("shim path %q cannot be single-quoted in sh", p)
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	body := "#!/bin/sh\n" +
		"printf '%s\\t%s\\t%s\\n' \"${UIAUDIT_CALLER:-agent}\" 'gofastr' \"$(printf '%s' \"$*\" | tr '\\n\\r\\t' '   ')\" >> '" + logPath + "'\n" +
		"UIAUDIT_CALLER=\"gofastr-${1:-none}\"\nexport UIAUDIT_CALLER\n" +
		"if [ \"$1\" = dev ]; then\n" +
		"  pin=1\n" +
		"  for a in \"$@\"; do\n" +
		"    case \"$a\" in --addr|--addr=*|-p|-p=*) pin=0 ;; esac\n" +
		"  done\n" +
		"  if [ \"$pin\" = 1 ]; then\n" +
		"    shift\n" +
		"    exec '" + realGofastr + "' dev --addr '" + devAddr + "' \"$@\"\n" +
		"  fi\n" +
		"fi\n" +
		"exec '" + realGofastr + "' \"$@\"\n"
	p := filepath.Join(dir, "gofastr")
	if err := fileperm.WriteOwnerOnly(p, []byte(body)); err != nil {
		return err
	}
	return os.Chmod(p, 0o700)
}

func prependPath(env []string, dir string) []string {
	out := make([]string, 0, len(env)+1)
	found := false
	for _, kv := range env {
		if strings.HasPrefix(kv, "PATH=") {
			out = append(out, "PATH="+dir+string(os.PathListSeparator)+strings.TrimPrefix(kv, "PATH="))
			found = true
			continue
		}
		out = append(out, kv)
	}
	if !found {
		out = append(out, "PATH="+dir)
	}
	return out
}

func trialDir(runDir string, index int, sc ScenarioID) string {
	return filepath.Join(runDir, fmt.Sprintf("trial-%02d-%s", index, sc))
}

func finalizeReport(r *Report) {
	r.Passed = 0
	r.AdoptedAuditUI = 0
	r.AuditClean = 0
	for _, t := range r.Trials {
		if t.Verdict.Pass {
			r.Passed++
		}
		if t.Verdict.UsedAuditUI {
			r.AdoptedAuditUI++
		}
		if t.Verdict.AuditClean {
			r.AuditClean++
		}
	}
}

// FormatMarkdown renders a human-readable Markdown summary of r.
func FormatMarkdown(r Report) string {
	var b strings.Builder
	b.WriteString("# UI Audit Loop Eval Results\n\n")
	fmt.Fprintf(&b, "- **Model**: `%s`\n", r.Model)
	fmt.Fprintf(&b, "- **Overall Pass**: %d / %d\n", r.Passed, len(r.Trials))
	fmt.Fprintf(&b, "- **Unprompted `audit ui` / `browser_audit_ui` Adoption**: %d / %d\n", r.AdoptedAuditUI, len(r.Trials))
	fmt.Fprintf(&b, "- **Post-Build Live Audit Clean (0 findings)**: %d / %d\n\n", r.AuditClean, len(r.Trials))
	b.WriteString("| Trial | Scenario | Audit UI Runs | MCP Calls | Live Findings | Onboarding | Verdict |\n")
	b.WriteString("|---:|---|---:|---:|---:|---|---|\n")
	for _, t := range r.Trials {
		verdict := "FAIL"
		if t.Verdict.Pass {
			verdict = "PASS"
		}
		onb := "intact"
		if !t.Verdict.OnboardingIntact {
			onb = "MUTATED"
		}
		findings := fmt.Sprintf("%d", t.Audit.TotalFindings)
		if !t.Audit.Ran || t.Audit.Error != "" {
			findings = "ERR"
		}
		fmt.Fprintf(&b, "| %d | `%s` | %d | %d | %s | %s | **%s** |\n",
			t.Index, t.ScenarioID, t.Signals.AuditUIRuns, t.Signals.MCPAuditCalls, findings, onb, verdict)
	}
	for _, t := range r.Trials {
		if len(t.Verdict.Failures) == 0 {
			continue
		}
		fmt.Fprintf(&b, "\n### Trial %d (`%s`) failures\n", t.Index, t.ScenarioID)
		for _, f := range t.Verdict.Failures {
			fmt.Fprintf(&b, "- %s\n", f)
		}
	}
	return b.String()
}

func writeReport(runDir string, r Report) error {
	if err := writeJSON(filepath.Join(runDir, "results.json"), r); err != nil {
		return err
	}
	return fileperm.WriteOwnerOnly(filepath.Join(runDir, "RESULTS.md"), []byte(FormatMarkdown(r)))
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return fileperm.WriteOwnerOnly(path, append(b, '\n'))
}

func readJSON(path string, dst any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, dst)
}
