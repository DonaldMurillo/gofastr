package main

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func findCoverageBash(t *testing.T) string {
	t.Helper()
	if runtime.GOOS != "windows" {
		bash, err := exec.LookPath("bash")
		if err != nil {
			t.Skip("bash not on PATH")
		}
		return bash
	}
	if bash := findWindowsBash(); bash != "" {
		return bash
	}
	t.Skip("native Windows bash not found")
	return ""
}

func findWindowsBash() string {
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if base := strings.ToLower(filepath.Base(filepath.Clean(dir))); base == "system32" || base == "windowsapps" {
			continue
		}
		if c := filepath.Join(dir, "bash.exe"); isRegularFile(c) {
			return c
		}
	}
	if git, err := exec.LookPath("git.exe"); err == nil {
		for _, rel := range []string{filepath.Join("..", "bin", "bash.exe"), filepath.Join("..", "..", "bin", "bash.exe")} {
			if c := filepath.Join(filepath.Dir(git), rel); isRegularFile(c) {
				return c
			}
		}
	}
	return ""
}

func isRegularFile(path string) bool { info, err := os.Stat(path); return err == nil && !info.IsDir() }

//gofastr:test-reads scripts/red-tests.sh
func TestRedScriptRunsAllWhenAffectedFails(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("runs go test in a temp module")
	}
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not on PATH")
	}
	dir := t.TempDir()
	writeFixture(t, filepath.Join(dir, "go.mod"), "module redprobe\n\ngo 1.22\n")
	if err := os.MkdirAll(filepath.Join(dir, "probe"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, filepath.Join(dir, "probe", "probe_red_test.go"), "//go:build red\n\npackage probe\n\nimport \"testing\"\n\nfunc TestRedProbeOpen(t *testing.T) { t.Fatal(\"finding still open\") }\n")
	src, err := os.ReadFile(filepath.Join("..", "..", "scripts", "red-tests.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, filepath.Join(dir, "scripts", "red-tests.sh"), string(src))
	cmd := exec.Command("bash", "scripts/red-tests.sh")
	cmd.Dir = dir
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GOFASTR_TEST_ALL=") && !strings.HasPrefix(kv, "RED_OUT=") && !strings.HasPrefix(kv, "GOWORK=") && !strings.HasPrefix(kv, "GOFLAGS=") {
			env = append(env, kv)
		}
	}
	cmd.Env = append(env, "GOWORK=off", "GOFLAGS=")
	out, err := cmd.CombinedOutput()
	got := string(out)
	if err != nil || strings.Contains(got, "nothing to run") || !strings.Contains(got, "1 open finding(s)") || !strings.Contains(got, "TestRedProbeOpen") {
		t.Fatalf("red-tests.sh (%v):\n%s", err, got)
	}
}

//gofastr:test-reads scripts/coverage-floors.sh
func TestCoverageReportsMissingAndContinues(t *testing.T) {
	t.Parallel()
	bash := findCoverageBash(t)
	source, err := os.ReadFile(filepath.Join("..", "..", "scripts", "coverage-floors.sh"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "scripts"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, filepath.Join(dir, "scripts", "coverage-floors.sh"), string(source))
	body := "#!/bin/bash\nif [[ \"$*\" == *'./battery/admin/'* || \"$*\" == *'./battery/cache/'* ]]; then echo '? package [no test files]'; exit 0; fi\nfor arg in \"$@\"; do case \"$arg\" in -coverprofile=*) printf 'mode: set\\nexample/file.go:1.1,2.2 1 1\\n' > \"${arg#-coverprofile=}\";; esac; done\necho 'ok package coverage: 100.0% of statements'\n"
	if err := os.WriteFile(filepath.Join(dir, "go"), []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	command := exec.Command(bash, "scripts/coverage-floors.sh")
	command.Dir = dir
	command.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"), "GOFASTR_TEST_ALL=1", "COVERPROFILE=")
	output, err := command.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("exit=%v out=%s", err, output)
	}
	for _, pkg := range []string{"./battery/admin/", "./battery/cache/"} {
		if !strings.Contains(string(output), "FAIL  "+pkg+" — could not compute a coverage percentage") {
			t.Errorf("missing diagnostic for %s", pkg)
		}
	}
	if !strings.Contains(string(output), "ok    ./battery/auth/") || !strings.Contains(string(output), "ok    ./battery/log/") {
		t.Errorf("stopped early: %s", output)
	}
}

const fakeGH = `#!/usr/bin/env bash
if [ "$1 $2" = "api graphql" ]; then
  [ -z "$GQL_FAIL" ] || exit 1
else
  case "$*" in
    *ccr/review_threads*) [ -z "$REST_FAIL" ] || exit 1; PAGE1="$REST"; PAGE2="$REST2"; rest=1 ;;
    *) exit 0 ;;
  esac
fi
jqexpr="" paginate=0 query=""
while [ $# -gt 0 ]; do
  case "$1" in
    --jq) jqexpr="$2"; shift 2 ;;
    --paginate) paginate=1; shift ;;
    -f) case "$2" in query=*) query="${2#query=}" ;; esac; shift 2 ;;
    *) shift ;;
  esac
done
emit() { if [ -n "$jqexpr" ]; then printf '%s' "$1" | jq -r "$jqexpr"; else printf '%s\n' "$1"; fi; }
emit "$PAGE1"
if [ "$paginate" = 1 ] && { [ -n "$rest" ] || { [[ "$query" == *'$endCursor: String'* ]] && [[ "$query" == *pageInfo* ]]; }; }; then
  emit "$PAGE2"
fi
`

func threadsPage(next bool, threads ...string) string {
	more := "false"
	if next {
		more = "true"
	}
	return `{"data":{"repository":{"pullRequest":{"reviewThreads":{"pageInfo":{"hasNextPage":` + more + `,"endCursor":"c1"},"nodes":[` + strings.Join(threads, ",") + `]}}}}}`
}

func reviewThread(resolved bool, body string) string {
	r := "false"
	if resolved {
		r = "true"
	}
	return `{"isResolved":` + r + `,"comments":{"nodes":[{"path":"a.go","line":3,"body":` + body + `,"author":{"login":"bot"}}]}}`
}

func runReviewGate(t *testing.T, page1, page2 string, env ...string) (string, error) {
	t.Helper()
	for _, tool := range []string{"bash", "jq"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " not on PATH")
		}
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(fakeGH), 0o700); err != nil {
		t.Fatal(err)
	}
	script, err := filepath.Abs(filepath.Join("..", "..", "scripts", "pr-review-findings.sh"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", script, "7", "--gate")
	cmd.Env = append(append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "PAGE1="+page1, "PAGE2="+page2), env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

//gofastr:test-reads scripts/pr-review-findings.sh
func TestReviewGateReadsEveryThreadPage(t *testing.T) {
	t.Parallel()
	out, err := runReviewGate(t, threadsPage(true, reviewThread(true, `"fixed"`)), threadsPage(false, reviewThread(false, `"line one\n  ! line two"`)))
	if err == nil || !strings.Contains(out, "1 unresolved") || !strings.Contains(out, "GATE: 1 unresolved") {
		t.Fatalf("gate (%v):\n%s", err, out)
	}
}

//gofastr:test-reads scripts/pr-review-findings.sh
func TestReviewGatePassesWhenAllResolved(t *testing.T) {
	t.Parallel()
	out, err := runReviewGate(t, threadsPage(true, reviewThread(true, `"a"`)), threadsPage(false, reviewThread(true, `"b"`)))
	if err != nil || !strings.Contains(out, "0 unresolved") || !strings.Contains(out, "GATE: all review threads resolved.") {
		t.Fatalf("gate (%v):\n%s", err, out)
	}
}

//gofastr:test-reads scripts/pr-review-findings.sh
func TestReviewGateFallsBackToREST(t *testing.T) {
	t.Parallel()
	open := `[{"comment_ids":[1,2],"line":7,"path":"a.go","resolved":false},{"comment_ids":[3],"line":null,"path":"b.go","resolved":true}]`
	resolved := `[{"comment_ids":[3],"line":null,"path":"b.go","resolved":true}]`
	if out, err := runReviewGate(t, "", "", "GQL_FAIL=1", "REST="+open); err == nil || !strings.Contains(out, "GATE: 1 unresolved") || !strings.Contains(out, "a.go:7") {
		t.Fatalf("REST open (%v):\n%s", err, out)
	}
	if out, err := runReviewGate(t, "", "", "GQL_FAIL=1", "REST="+resolved); err != nil || !strings.Contains(out, "GATE: all review threads resolved.") {
		t.Fatalf("REST resolved (%v):\n%s", err, out)
	}
	if out, err := runReviewGate(t, "", "", "GQL_FAIL=1", "REST="+resolved, "REST2="+open); err == nil || !strings.Contains(out, "GATE: 1 unresolved") {
		t.Fatalf("REST page 2 (%v):\n%s", err, out)
	}
}

//gofastr:test-reads scripts/pr-review-findings.sh
func TestReviewGateFailsWhenNoRouteAnswers(t *testing.T) {
	t.Parallel()
	if out, err := runReviewGate(t, "", "", "GQL_FAIL=1", "REST_FAIL=1"); err == nil || strings.Contains(out, "GATE: all review threads resolved.") {
		t.Fatalf("gate passed (%v):\n%s", err, out)
	}
}

const fakeStackGH = `#!/usr/bin/env bash
args="$*"
echo "$args" >> "$CALLS"
case "$args" in *"--input -"*) cat > "$STDIN" ;; esac
case "$args" in *merge-async/*) BODY="$POLL" ;; esac
jqexpr=""
while [ $# -gt 0 ]; do
  case "$1" in --jq) jqexpr="$2"; shift 2 ;; *) shift ;; esac
done
if [ -n "$jqexpr" ]; then printf '%s' "$BODY" | jq -r "$jqexpr"; else printf '%s\n' "$BODY"; fi
case "$args" in *"-X PUT"*merge-async*) exit "${PUT_EXIT:-0}" ;; esac
`

func runStackScriptEnv(t *testing.T, body string, env []string, args ...string) (out string, code int, called bool, calls, stdinText string) {
	t.Helper()
	for _, tool := range []string{"bash", "jq"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " not on PATH")
		}
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(fakeStackGH), 0o700); err != nil {
		t.Fatal(err)
	}
	callsPath, stdinPath := filepath.Join(bin, "calls"), filepath.Join(bin, "stdin")
	script, err := filepath.Abs(filepath.Join("..", "..", "scripts", "stack.sh"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", append([]string{script}, args...)...)
	cmd.Env = append(append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "BODY="+body, "CALLS="+callsPath, "STDIN="+stdinPath), env...)
	raw, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	logged, statErr := os.ReadFile(callsPath)
	sent, _ := os.ReadFile(stdinPath)
	return string(raw), code, statErr == nil, string(logged), string(sent)
}

//gofastr:test-reads scripts/stack.sh
func TestStackScriptRefusesBadArguments(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{}, {"bogus"}, {"create"}, {"create", "1"}, {"view"}, {"view", "1", "2"}, {"merge"}, {"merge", "1", "merge", "extra"}, {"add"}, {"add", "5"}, {"unstack"}, {"unstack", "5", "6"}} {
		if out, code, called, _, _ := runStackScriptEnv(t, "[]", nil, args...); code != 2 || called || !strings.Contains(out, "stack.sh create") {
			t.Errorf("stack.sh %v: exit %d called=%v", args, code, called)
		}
	}
}

//gofastr:test-reads scripts/stack.sh
func TestStackScriptViewsAPRInNoStack(t *testing.T) {
	t.Parallel()
	if out, code, _, _, _ := runStackScriptEnv(t, "[]", nil, "view", "12"); code != 0 || strings.TrimSpace(out) != "#12 is in no stack" {
		t.Fatalf("unstacked: %d %s", code, out)
	}
	stack := `[{"number":5,"base":{"ref":"main"},"open":true,"pull_requests":[{"number":1,"state":"open"},{"number":2,"state":"open"}]}]`
	if out, code, _, _, _ := runStackScriptEnv(t, stack, nil, "view", "2"); code != 0 || !strings.Contains(out, "stack #5 on main, open=true") || !strings.Contains(out, "  #2 open") {
		t.Fatalf("stacked: %d %s", code, out)
	}
}

//gofastr:test-reads scripts/stack.sh
func TestStackScriptMergeResumesARunningMerge(t *testing.T) {
	t.Parallel()
	running := `{"message":"A merge request already exists","status":"pending","details":{"uuid":"u-1"}}`
	if out, code, _, _, _ := runStackScriptEnv(t, running, []string{"PUT_EXIT=1", `POLL={"status":"merged"}`}, "merge", "9"); code != 0 || !strings.Contains(out, "merge u-1: merged") {
		t.Fatalf("409 merged: %d %s", code, out)
	}
	failed := `{"status":"failed","details":{"message":"Required status check \"ci\" is failing"}}`
	if out, code, _, _, _ := runStackScriptEnv(t, running, []string{"PUT_EXIT=1", "POLL=" + failed}, "merge", "9"); code == 0 || !strings.Contains(out, "merge u-1: failed") || !strings.Contains(out, `Required status check "ci" is failing`) {
		t.Fatalf("409 failed: %d %s", code, out)
	}
	if out, code, _, _, _ := runStackScriptEnv(t, `{"status":"merged"}`, nil, "merge", "9"); code != 0 || strings.TrimSpace(out) != "merge: merged" {
		t.Fatalf("done: %d %s", code, out)
	}
	if out, code, _, _, _ := runStackScriptEnv(t, `{"message":"Not mergeable"}`, []string{"PUT_EXIT=1"}, "merge", "9"); code == 0 || !strings.Contains(out, "Not mergeable") {
		t.Fatalf("no id: %d %s", code, out)
	}
}

//gofastr:test-reads scripts/stack.sh
func TestStackScriptAddsPRsToAStack(t *testing.T) {
	t.Parallel()
	stack := `{"number":5,"base":{"ref":"main"},"pull_requests":[{"number":1},{"number":2},{"number":3},{"number":4}]}`
	out, code, _, calls, stdinText := runStackScriptEnv(t, stack, nil, "add", "5", "3", "4")
	if code != 0 || strings.TrimSpace(out) != "stack #5 on main: #1 -> #2 -> #3 -> #4" || !strings.Contains(calls, "-X POST repos/DonaldMurillo/gofastr/stacks/5/add") {
		t.Fatalf("add: %d %s\n%s", code, out, calls)
	}
	var sent struct {
		PullRequests []int `json:"pull_requests"`
	}
	if err := json.Unmarshal([]byte(stdinText), &sent); err != nil || !slices.Equal(sent.PullRequests, []int{3, 4}) {
		t.Fatalf("sent %q (%v)", stdinText, err)
	}
}

//gofastr:test-reads scripts/stack.sh
func TestStackScriptUnstacks(t *testing.T) {
	t.Parallel()
	if out, code, _, calls, _ := runStackScriptEnv(t, "", nil, "unstack", "5"); code != 0 || strings.TrimSpace(out) != "stack #5 dissolved" || !strings.Contains(calls, "-X POST repos/DonaldMurillo/gofastr/stacks/5/unstack") {
		t.Fatalf("unstack: %d %s\n%s", code, out, calls)
	}
	if out, code, _, _, _ := runStackScriptEnv(t, `{"number":5,"pull_requests":[{"number":1}]}`, nil, "unstack", "5"); code != 0 || strings.TrimSpace(out) != "stack #5 kept: #1" {
		t.Fatalf("unstack kept: %d %s", code, out)
	}
}
