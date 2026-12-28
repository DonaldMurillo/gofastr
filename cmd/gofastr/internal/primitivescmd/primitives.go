// Package primitivescmd runs the project's version of the registry checker.
package primitivescmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/internal/primitives"
)

const usage = `Usage: gofastr primitives [command]

  list [--all]            List north stars (default) or top-level primitives
  about <work>...         Find rules for the work you plan to do
  for <path>...           Show the owners, rules and related code for a file
  show <id>               Read a north star or primitive
  check [--strict] [--json]  Check changes and collect review questions
      --staged            Check exactly what Git will commit
      --base <ref>        Compare with a branch or commit
      --range <a...b>     Check a committed range
  install-hooks           Install the local pre-commit hook after cloning
  lint [--strict]         Check references, limits, north-star coverage, twins and agent guides
  gen [--check]           Write import tests or report stale files
  judge [--base <ref>] [--json]    List review questions for this change
  prove [--base <ref>] [--plan]    Test changed guards or preview the tests
  assurance [id] [--json]          Summarize how rules are verified
  plan [--json] <task>...          Build a grounded work plan before editing
  compile-rule [--json] [--primitive <id>] <english>...
                                   Lower plain English into a check or obligation snippet
  hook | stop             Read an agent event from stdin

Strict checks run by default. To opt out, set strict: false under primitives
in gofastr.settings.yml. Use --strict with lint or check to override it once.

See gofastr docs building-with-agents for the project rules and hooks.`

// JSONMode reserves stdout for reports and agent responses.
func JSONMode(args []string) bool {
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "check", "judge", "assurance", "plan", "compile-rule":
		return cli.HasFlagBeforeTerminator(args, "--json")
	}
	return primitives.IsAgentCommand(args) && !cli.HasHelpFlagBeforeTerminator(args)
}

type progressWriter struct{}

func (progressWriter) Write(data []byte) (int, error) {
	cli.Print(string(data))
	return len(data), nil
}

func RunPrimitives(args []string) {
	if cli.HasHelpFlagBeforeTerminator(args) {
		fmt.Println(usage)
		return
	}
	var out, diagnostic bytes.Buffer
	code := execute(args, os.Stdin, &out, &diagnostic)
	finish(args, &out, projectDiagnostic(diagnostic.String()), code)
}

// ReportAgentFailure answers a refused hook without running the checker.
func ReportAgentFailure(args []string, message string) bool {
	if len(args) != 1 || !primitives.IsAgentCommand(args) {
		return false
	}
	event, err := primitives.ReadHookEvent(os.Stdin)
	if err == nil {
		var out bytes.Buffer
		code := writeAgentFailure(&out, args[0], event, message)
		finish(args, &out, message+"\n", code)
	}
	return true
}

func finish(args []string, out *bytes.Buffer, message string, code int) {
	cli.Fprintf(os.Stderr, "%s", message)
	if !cli.InJSONSession() {
		cli.Print(out.String())
	} else if !primitives.IsAgentCommand(args) || out.Len() > 0 {
		if err := emitReport(out.Bytes(), message, code); err != nil {
			cli.Fail("gofastr primitives: %v", err)
			code = 1
		}
	}
	if code != 0 {
		cli.OsExit(code)
	}
}

func execute(args []string, stdin io.Reader, out, diagnostic *bytes.Buffer) int {
	var event primitives.HookEvent
	hook := primitives.IsAgentCommand(args) && len(args) == 1
	if hook {
		var raw bytes.Buffer
		var err error
		event, err = primitives.ReadHookEvent(io.TeeReader(stdin, &raw))
		if err != nil {
			return 0
		}
		stdin = &raw
	}
	var stdout io.Writer = out
	if len(args) > 0 && args[0] == "prove" {
		stdout = progressWriter{}
	}
	err := runChecker(args, stdin, stdout, diagnostic)
	if err == nil {
		return 0
	}
	code := checkerFailure(err, diagnostic)
	if !hook || out.Len() != 0 {
		return code
	}
	return writeAgentFailure(out, args[0], event, projectDiagnostic(diagnostic.String()))
}

func writeAgentFailure(out io.Writer, command string, event primitives.HookEvent, diagnostic string) int {
	if command == "hook" {
		return primitives.WriteHookOutput(out, event, "")
	}
	reason := ""
	if !event.SkipStop() {
		reason = primitives.StopBlock([]string{"Cannot run gofastr primitives stop. " + strings.TrimSpace(diagnostic)})
	}
	return primitives.WriteStopOutput(out, event, reason)
}

func checkerFailure(err error, diagnostic io.Writer) int {
	if errors.Is(err, primitives.ErrProveInterrupted) {
		return 130
	}
	if exit, ok := err.(*exec.ExitError); ok && exit.ExitCode() > 0 {
		return exit.ExitCode()
	}
	if errors.Is(err, primitives.ErrNoRegistry) {
		fmt.Fprintf(diagnostic, "%v. See gofastr docs building-with-agents.\n", err)
		return 2
	}
	fmt.Fprintln(diagnostic, err)
	if errors.Is(err, primitives.ErrCheckUsage) {
		return 2
	}
	return 1
}

func projectDiagnostic(s string) string {
	if tail, ok := strings.CutPrefix(s, "usage: primitives "); ok {
		return "Usage: gofastr primitives " + tail
	}
	if strings.Contains(s, "go: no such tool") {
		return "Declare the checker beside primitives/ with `go get -tool " + primitives.ToolPath + "`, then retry gofastr primitives.\n"
	}
	return s
}

func emitReport(out []byte, diagnostic string, code int) error {
	if json.Valid(out) || code == 0 {
		return cli.EmitRawJSON(out)
	}
	return cli.EmitJSON(map[string]string{"error": strings.TrimSpace(diagnostic)})
}
