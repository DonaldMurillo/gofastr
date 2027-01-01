package main

import (
	"encoding/json"
	"errors"
	"fmt"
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

const coverageModule = "example.com/m"

const coverageFakeGo = `#!/bin/bash
[ "$1" = list ] && { echo ` + coverageModule + `; exit 0; }
for arg in "$@"; do case "$arg" in -coverprofile=*) printf 'mode: set\n` + coverageModule + `/g/main.go:1.1,2.2 91 1\n` + coverageModule + `/g/main.go:3.1,4.2 9 0\n' > "${arg#-coverprofile=}";; esac; done
case "$*" in
*none*) echo '? package [no test files]' ;;
*broken*) echo '--- FAIL: TestBroken'; exit 1 ;;
*) echo 'ok package coverage: 91.0% of statements' ;;
esac
`

const coverageTable = `# a comment the rebaseline keeps
./a/ 90.0
./b/ 90.0
./c/ 90.0
./f/ 50.0
./g/ 59.0 match:/proc
./g/ 90.0 nomatch:/proc
`

func coverRows(file string, covered, total int) string {
	return fmt.Sprintf("%[1]s/%[2]s:1.1,2.2 %[3]d 1\n%[1]s/%[2]s:3.1,4.2 %[4]d 0\n", coverageModule, file, covered, total-covered)
}

func coverageProfile() string {
	return "mode: set\n" + coverRows("a/a.go", 899, 1000) + coverRows("b/b.go", 919, 1000) +
		coverRows("c/c.go", 920, 1000) + coverRows("d/d.go", 799, 1000) + coverRows("e/e.go", 800, 1000) +
		coverRows("examples/x/x.go", 0, 10) + coverRows("g/proc.go", 60, 100) + coverRows("g/main.go", 91, 100)
}

// runCoverageGate runs the real gate in a repository holding table, one
// directory per name in dirs, the profile as cover.out and a scope of ./b
// and ./e as scope.txt, with a go that answers `list -m` and `test`.
func runCoverageGate(t *testing.T, table, dirs string, env []string, args ...string) (out string, code int, after string) {
	t.Helper()
	bash := findCoverageBash(t)
	source, err := os.ReadFile(filepath.Join("..", "..", "scripts", "coverage-floors.sh"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, d := range strings.Fields(dirs + " scripts") {
		if err := os.MkdirAll(filepath.Join(dir, filepath.FromSlash(d)), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	tablePath := filepath.Join(dir, "scripts", "coverage-floors.txt")
	writeFixture(t, filepath.Join(dir, "scripts", "coverage-floors.sh"), string(source))
	writeFixture(t, tablePath, table)
	writeFixture(t, filepath.Join(dir, "cover.out"), coverageProfile())
	writeFixture(t, filepath.Join(dir, "scope.txt"), "./b\n./e\n")
	if err := os.WriteFile(filepath.Join(dir, "go"), []byte(coverageFakeGo), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bash, append([]string{"scripts/coverage-floors.sh"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH")), env...)
	output, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatalf("%v: %s", err, output)
	}
	written, err := os.ReadFile(tablePath)
	if err != nil {
		t.Fatal(err)
	}
	return string(output), cmd.ProcessState.ExitCode(), string(written)
}

type coverageRun struct {
	table string
	env   []string
	args  []string
	code  int
	want  []string
	not   []string
	after string
}

func (tc coverageRun) check(t *testing.T, dirs string) {
	t.Helper()
	out, code, after := runCoverageGate(t, tc.table, dirs, tc.env, tc.args...)
	if code != tc.code || after != tc.after {
		t.Errorf("exit %d, want %d; table:\n%s\nwant:\n%s\noutput:\n%s", code, tc.code, after, tc.after, out)
	}
	for _, want := range tc.want {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	for _, not := range tc.not {
		if strings.Contains(out, not) {
			t.Errorf("output holds %q:\n%s", not, out)
		}
	}
}

//gofastr:test-reads scripts/coverage-floors.sh
func TestCoverageGate(t *testing.T) {
	t.Parallel()
	const dirs = "a b c d e f g examples/x none broken z"
	profile := []string{"GOFASTR_TEST_ALL=1", "COVERPROFILE=cover.out"}
	for name, tc := range map[string]coverageRun{
		"a merged profile": {
			table: coverageTable + "./gone/ 50.0\n", env: profile, code: 1, after: coverageTable + "./gone/ 50.0\n",
			want: []string{
				"FAIL  ./a/ — coverage 89.9% is below floor 90.0%",
				"ok    ./b/ — 91.9% (floor 90.0%)",
				"FAIL  ./c/ — floor 90.0% is stale: coverage is 92.0%, raise the floor to 91.5",
				"FAIL  ./f/ — affected, but no statements",
				"ok    ./g/ [match:/proc] — 60.0% (floor 59.0%)",
				"ok    ./g/ [nomatch:/proc] — 91.0% (floor 90.0%)",
				"FAIL  ./gone/ — the package is gone",
				"FAIL  ./d/ — no row, and coverage 79.9% is below the default floor 80.0%",
				"ok    ./e/ — 80.0% (no row: default floor 80.0%)",
			},
			not: []string{"examples/x"},
		},
		"a rebaseline raises, adds and drops, and lowers nothing": {
			table: strings.Replace(coverageTable, "./g/ 59.0", "./g/ 59.8", 1) + "./gone/ 50.0\n",
			env:   profile, args: []string{"--rebaseline"}, code: 1,
			want: []string{"FAIL  ./a/", "FAIL  ./f/", "FAIL  ./d/", "3 raised, 1 added, 1 dropped"},
			after: "# a comment the rebaseline keeps\n./a/ 90.0\n./b/ 91.4\n./c/ 91.5\n./e/ 79.5\n./f/ 50.0\n" +
				"./g/ 59.8 match:/proc\n./g/ 90.5 nomatch:/proc\n",
		},
		"a prepared scope": {
			table: coverageTable, env: []string{"GOFASTR_TEST_ALL=0", "COVERPROFILE=cover.out"},
			args: []string{"--affected-file", "scope.txt"}, after: coverageTable,
			want: []string{"ok    ./b/", "ok    ./e/", "5 unaffected floor(s) skipped"}, not: []string{"./a/", "./c/", "./d/", "FAIL"},
		},
		"a scope file that is missing": {
			table: coverageTable, env: []string{"GOFASTR_TEST_ALL=0", "COVERPROFILE=cover.out"},
			args: []string{"--affected-file", "affected.txt"}, code: 1, after: coverageTable,
			want: []string{"affected.txt"}, not: []string{"floors hold"},
		},
		"no profile": {
			table: "./a/ 90.0\n./none/ 90.0\n./broken/ 90.0\n./g/ 90.0 nomatch:/proc\n./z/ 89.1\n",
			env:   []string{"GOFASTR_TEST_ALL=1", "COVERPROFILE="}, code: 1,
			after: "./a/ 90.0\n./none/ 90.0\n./broken/ 90.0\n./g/ 90.0 nomatch:/proc\n./z/ 89.1\n",
			want: []string{
				"ok    ./a/ — 91.0% (floor 90.0%)",
				"FAIL  ./none/ — could not compute a coverage percentage",
				"FAIL  ./broken/ — tests failed",
				"ok    ./g/ [nomatch:/proc] — 91.0% (floor 90.0%)",
				"ok    ./z/ — 91.0% (floor 89.1%)",
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tc.check(t, dirs)
		})
	}
}

const fakeGH = `#!/usr/bin/env bash
if [ "$1 $2" = "api graphql" ]; then
  [ -z "$GQL_FAIL" ] || exit 1
else
  case "$*" in
    *ccr/review_threads*) [ -z "$REST_FAIL" ] || exit 1; PAGE1="$REST"; PAGE2="$REST2"; rest=1 ;;
    */pulls/*/reviews*) PAGE1="${REVIEWS:-[]}"; PAGE2="" ;;
    */issues/*/comments*) PAGE1="${ISSUE_COMMENTS:-[]}"; PAGE2="" ;;
    */pulls/*/comments*) PAGE1="${LINE_COMMENTS:-[]}"; PAGE2="" ;;
    */pulls/*) PAGE1="${PR_JSON:-{}}"; PAGE2="" ;;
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
if [ "$paginate" = 1 ] && [ -n "$PAGE2" ] && { [ -n "$rest" ] || { [[ "$query" == *'$endCursor: String'* ]] && [[ "$query" == *pageInfo* ]]; }; }; then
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

func runReviewGateScript(t *testing.T, scriptPath, page1, page2 string, args []string, env ...string) (string, error) {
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
	script, err := filepath.Abs(scriptPath)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", append([]string{script}, args...)...)
	cmd.Env = append(append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "PAGE1="+page1, "PAGE2="+page2), env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func runReviewGate(t *testing.T, page1, page2 string, env ...string) (string, error) {
	t.Helper()
	return runReviewGateScript(t, filepath.Join("..", "..", "scripts", "pr-review-findings.sh"), page1, page2, []string{"7", "--gate"}, env...)
}

const (
	reviewHeadPR       = `PR_JSON={"head":{"sha":"abc1234567"},"user":{"login":"pr-author"}}`
	reviewHeadApproved = `REVIEWS=[{"user":{"login":"reviewer","type":"User"},"state":"APPROVED","commit_id":"abc1234567","body":"lgtm"}]`
)

//gofastr:test-reads scripts/pr-review-findings.sh
func TestReviewGateReadsEveryThreadPage(t *testing.T) {
	t.Parallel()
	out, err := runReviewGate(t, threadsPage(true, reviewThread(true, `"fixed"`)), threadsPage(false, reviewThread(false, `"line one\n  ! line two"`)), reviewHeadPR, reviewHeadApproved)
	if err == nil || !strings.Contains(out, "1 unresolved") || !strings.Contains(out, "GATE: 1 unresolved") {
		t.Fatalf("gate (%v):\n%s", err, out)
	}
}

//gofastr:test-reads scripts/pr-review-findings.sh
func TestReviewGatePassesWhenAllResolved(t *testing.T) {
	t.Parallel()
	out, err := runReviewGate(t, threadsPage(true, reviewThread(true, `"a"`)), threadsPage(false, reviewThread(true, `"b"`)), reviewHeadPR, reviewHeadApproved)
	if err != nil || !strings.Contains(out, "0 unresolved") || !strings.Contains(out, "GATE: all review threads resolved.") {
		t.Fatalf("gate (%v):\n%s", err, out)
	}
}

//gofastr:test-reads scripts/pr-review-findings.sh
func TestReviewGateFallsBackToREST(t *testing.T) {
	t.Parallel()
	open := `[{"comment_ids":[1,2],"line":7,"path":"a.go","resolved":false},{"comment_ids":[3],"line":null,"path":"b.go","resolved":true}]`
	resolved := `[{"comment_ids":[3],"line":null,"path":"b.go","resolved":true}]`
	if out, err := runReviewGate(t, "", "", reviewHeadPR, reviewHeadApproved, "GQL_FAIL=1", "REST="+open); err == nil || !strings.Contains(out, "GATE: 1 unresolved") || !strings.Contains(out, "a.go:7") {
		t.Fatalf("REST open (%v):\n%s", err, out)
	}
	if out, err := runReviewGate(t, "", "", reviewHeadPR, reviewHeadApproved, "GQL_FAIL=1", "REST="+resolved); err != nil || !strings.Contains(out, "GATE: all review threads resolved.") {
		t.Fatalf("REST resolved (%v):\n%s", err, out)
	}
	if out, err := runReviewGate(t, "", "", reviewHeadPR, reviewHeadApproved, "GQL_FAIL=1", "REST="+resolved, "REST2="+open); err == nil || !strings.Contains(out, "GATE: 1 unresolved") {
		t.Fatalf("REST page 2 (%v):\n%s", err, out)
	}
}

//gofastr:test-reads scripts/pr-review-findings.sh
func TestReviewGateFailsWhenNoRouteAnswers(t *testing.T) {
	t.Parallel()
	if out, err := runReviewGate(t, "", "", reviewHeadPR, reviewHeadApproved, "GQL_FAIL=1", "REST_FAIL=1"); err == nil || strings.Contains(out, "GATE: all review threads resolved.") {
		t.Fatalf("gate passed (%v):\n%s", err, out)
	}
}

type reviewGateCase struct {
	name     string
	args     []string
	env      []string
	wantFail bool
	wantSub  string
}

func runReviewGateCases(t *testing.T, script, resolved string, cases []reviewGateCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			args := tc.args
			if len(args) == 0 {
				args = []string{"7", "--gate"}
			}
			out, err := runReviewGateScript(t, script, resolved, "", args, tc.env...)
			if (err != nil) != tc.wantFail || !strings.Contains(out, tc.wantSub) {
				t.Fatalf("err=%v (wantFail=%v), want %q in:\n%s", err, tc.wantFail, tc.wantSub, out)
			}
		})
	}
}

//gofastr:test-reads scripts/pr-review-findings.sh
func TestReviewGateCatchesChangesRequestedMustFixAndZeroCoverage(t *testing.T) {
	t.Parallel()
	resolved := threadsPage(false, reviewThread(true, `"ok"`))
	const (
		okGate      = "GATE: all review threads resolved."
		quotaNotice = `{"user":{"login":"chatgpt-codex-connector[bot]","type":"Bot"},"created_at":"2026-01-01T00:00:00Z","body":"You have reached your Codex usage limits"}`
		defHeadPR   = `PR_JSON={"head":{"sha":"def7890123"},"user":{"login":"pr-author"}}`
	)
	cases := []reviewGateCase{
		{
			name:     "active CHANGES_REQUESTED blocks even after COMMENTED",
			env:      []string{reviewHeadPR, `REVIEWS=[{"user":{"login":"alice"},"state":"CHANGES_REQUESTED","commit_id":"abc1234567","body":"fix bug"},{"user":{"login":"alice"},"state":"COMMENTED","commit_id":"abc1234567","body":"following up"}]`},
			wantFail: true,
			wantSub:  "active CHANGES_REQUESTED",
		},
		{
			name:    "subsequent APPROVED clears CHANGES_REQUESTED",
			env:     []string{defHeadPR, `REVIEWS=[{"user":{"login":"alice"},"state":"CHANGES_REQUESTED","commit_id":"abc1234567","body":"fix bug"},{"user":{"login":"alice"},"state":"APPROVED","commit_id":"def7890123","body":"lgtm"}]`},
			wantSub: okGate,
		},
		{
			name:     "bot must-fix summary blocks even after human spoof",
			env:      []string{reviewHeadPR, `ISSUE_COMMENTS=[{"user":{"login":"gofastr-agent-review[bot]","type":"Bot"},"created_at":"2026-01-01T00:00:00Z","body":"<!-- gofastr-agent-review summary -->\nChanges requested on abc1234567\n### Must be fixed\n- broken auth"},{"user":{"login":"attacker","type":"User"},"created_at":"2026-01-01T00:01:00Z","body":"<!-- gofastr-agent-review summary -->\nApproved"}]`},
			wantFail: true,
			wantSub:  "unaddressed must-fix",
		},
		{
			name:     "stale bot must-fix summary on older commit still blocks despite other reviewer approval",
			env:      []string{defHeadPR, `REVIEWS=[{"user":{"login":"alice"},"state":"APPROVED","commit_id":"def7890123","body":"lgtm"}]`, `ISSUE_COMMENTS=[{"user":{"login":"gofastr-agent-review[bot]","type":"Bot"},"created_at":"2026-01-01T00:00:00Z","body":"<!-- gofastr-agent-review summary -->\nChanges requested on abc1234567\n### Must be fixed\n- broken auth"}]`},
			wantFail: true,
			wantSub:  "unaddressed must-fix",
		},
		{
			name:    "allow-unreviewed lifts stale bot must-fix on older commit",
			args:    []string{"7", "--gate", "--allow-unreviewed"},
			env:     []string{defHeadPR, `ISSUE_COMMENTS=[{"user":{"login":"gofastr-agent-review[bot]","type":"Bot"},"created_at":"2026-01-01T00:00:00Z","body":"<!-- gofastr-agent-review summary -->\nChanges requested on abc1234567\n### Must be fixed\n- broken auth"}]`},
			wantSub: okGate,
		},
		{
			name:     "allow-unreviewed does not lift current-head bot must-fix",
			args:     []string{"7", "--gate", "--allow-unreviewed"},
			env:      []string{reviewHeadPR, `ISSUE_COMMENTS=[{"user":{"login":"gofastr-agent-review[bot]","type":"Bot"},"created_at":"2026-01-01T00:00:00Z","body":"<!-- gofastr-agent-review summary -->\nChanges requested on abc1234567\n### Must be fixed\n- broken auth"}]`},
			wantFail: true,
			wantSub:  "unaddressed must-fix",
		},
		{
			name:    "non-bot spoofed must-fix summary ignored",
			env:     []string{reviewHeadPR, reviewHeadApproved, `ISSUE_COMMENTS=[{"user":{"login":"attacker","type":"User"},"created_at":"2026-01-01T00:00:00Z","body":"<!-- gofastr-agent-review summary -->\nChanges requested on abc1234567\n### Must be fixed\n- fake"}]`},
			wantSub: okGate,
		},
		{
			name:     "bot usage-limit skip with zero substantive reviews blocks",
			env:      []string{reviewHeadPR, `ISSUE_COMMENTS=[` + quotaNotice + `]`},
			wantFail: true,
			wantSub:  "usage/size limits",
		},
		{
			name:    "bot agent-review summary on current head counts as coverage even when mentioning rate limit",
			env:     []string{reviewHeadPR, `ISSUE_COMMENTS=[` + quotaNotice + `,{"user":{"login":"gofastr-agent-review[bot]","type":"Bot"},"created_at":"2026-01-01T00:01:00Z","body":"<!-- gofastr-agent-review summary -->\n### Risk: low\nAdds per-IP rate limit middleware.\n<sub>Review 1, of commit abc1234567: Approved</sub>"}]`},
			wantSub: okGate,
		},
		{
			name:    "empty-body COMMENTED review with current-head inline comment counts as coverage",
			env:     []string{reviewHeadPR, `REVIEWS=[{"user":{"login":"gofastr-agent-review[bot]","type":"Bot"},"state":"COMMENTED","commit_id":"abc1234567","body":""}]`, `LINE_COMMENTS=[{"user":{"login":"gofastr-agent-review[bot]","type":"Bot"},"commit_id":"abc1234567","original_commit_id":"abc1234567","path":"a.go","line":3,"body":"checked"}]`, `ISSUE_COMMENTS=[` + quotaNotice + `]`},
			wantSub: okGate,
		},
		{
			name:    "human review on current head mentioning rate limit is not a bot skip notice",
			env:     []string{reviewHeadPR, `REVIEWS=[{"user":{"login":"alice","type":"User"},"state":"COMMENTED","commit_id":"abc1234567","body":"Checked rate limit handling."}]`, `ISSUE_COMMENTS=[{"user":{"login":"alice","type":"User"},"created_at":"2026-01-01T00:00:00Z","body":"Does this rate limit middleware handle bursts?"}]`},
			wantSub: okGate,
		},
		{
			name:     "human spoofed summary does not satisfy coverage beside bot skip notice",
			env:      []string{reviewHeadPR, `ISSUE_COMMENTS=[` + quotaNotice + `,{"user":{"login":"attacker","type":"User"},"created_at":"2026-01-01T00:01:00Z","body":"<!-- gofastr-agent-review summary -->\nApproved abc1234567"}]`},
			wantFail: true,
			wantSub:  "usage/size limits",
		},
		{
			name:    "bot COMMENTED review on current head about rate limit exceeded HTTP 429 counts as coverage",
			env:     []string{reviewHeadPR, `REVIEWS=[{"user":{"login":"reviewer[bot]","type":"Bot"},"state":"COMMENTED","commit_id":"abc1234567","body":"Verified a client that exceeded the rate limit receives HTTP 429; the rate limit exceeded response is handled correctly in this review."}]`, `ISSUE_COMMENTS=[` + quotaNotice + `]`},
			wantSub: okGate,
		},
		{
			name:    "human COMMENTED review on current head mentioning rate limit exceeded counts as coverage",
			env:     []string{reviewHeadPR, `REVIEWS=[{"user":{"login":"alice","type":"User"},"state":"COMMENTED","commit_id":"abc1234567","body":"Verified rate limit exceeded 429 handling."}]`, `ISSUE_COMMENTS=[` + quotaNotice + `]`},
			wantSub: okGate,
		},
		{
			name:     "failed agent-review notice without completed summary does not satisfy coverage",
			env:      []string{reviewHeadPR, `ISSUE_COMMENTS=[` + quotaNotice + `,{"user":{"login":"gofastr-agent-review[bot]","type":"Bot"},"created_at":"2026-01-01T00:01:00Z","body":"<!-- gofastr-agent-review summary -->\n> The latest review of abc1234567 did not finish: [the run](https://example.com)."}]`},
			wantFail: true,
			wantSub:  "usage/size limits",
		},
		{
			name:     "bot review-body skip notice alone triggers zero-coverage block",
			env:      []string{reviewHeadPR, `REVIEWS=[{"user":{"login":"coderabbitai[bot]","type":"Bot"},"state":"COMMENTED","commit_id":"abc1234567","body":"Review skipped: usage limit reached"}]`},
			wantFail: true,
			wantSub:  "usage/size limits",
		},
		{
			name:     "stale review on older commit does not satisfy current head coverage",
			env:      []string{defHeadPR, `REVIEWS=[{"user":{"login":"alice","type":"User"},"state":"APPROVED","commit_id":"abc1234567","body":"lgtm"}]`},
			wantFail: true,
			wantSub:  "0 substantive reviews cover current head def7890",
		},
		{
			name:     "stale line comment with moved commit_id does not satisfy current head coverage",
			env:      []string{defHeadPR, `LINE_COMMENTS=[{"user":{"login":"alice","type":"User"},"commit_id":"def7890123","original_commit_id":"abc1234567","path":"a.go","line":3,"body":"old note"}]`},
			wantFail: true,
			wantSub:  "0 substantive reviews cover current head def7890",
		},
		{
			name:     "stale bot summary on older commit does not satisfy current head coverage",
			env:      []string{defHeadPR, `ISSUE_COMMENTS=[{"user":{"login":"gofastr-agent-review[bot]","type":"Bot"},"created_at":"2026-01-01T00:01:00Z","body":"<!-- gofastr-agent-review summary -->\n### Risk: low\n<sub>Review 1, of commit abc1234567: Approved</sub>"}]`},
			wantFail: true,
			wantSub:  "0 substantive reviews cover current head def7890",
		},
		{
			name:     "unreviewed head without bot skip notice blocks",
			env:      []string{reviewHeadPR},
			wantFail: true,
			wantSub:  "0 substantive reviews cover current head abc1234",
		},
		{
			name:     "PR author self-review does not satisfy coverage",
			env:      []string{reviewHeadPR, `REVIEWS=[{"user":{"login":"pr-author","type":"User"},"state":"COMMENTED","commit_id":"abc1234567","body":"self check"}]`, `LINE_COMMENTS=[{"user":{"login":"pr-author","type":"User"},"commit_id":"abc1234567","original_commit_id":"abc1234567","path":"a.go","line":3,"body":"self reply"}]`},
			wantFail: true,
			wantSub:  "0 substantive reviews cover current head abc1234",
		},
		{
			name:     "missing head SHA fails closed even when author is present",
			env:      []string{`PR_JSON={"user":{"login":"pr-author"}}`},
			wantFail: true,
			wantSub:  "could not determine pull request head SHA",
		},
		{
			name:    "allow-unreviewed bypasses zero-coverage check",
			args:    []string{"7", "--gate", "--allow-unreviewed"},
			env:     []string{reviewHeadPR},
			wantSub: okGate,
		},
		{
			name:    "agent-review summary mentioning skip text still counts as coverage",
			env:     []string{reviewHeadPR, `ISSUE_COMMENTS=[{"user":{"login":"gofastr-agent-review[bot]","type":"Bot"},"created_at":"2026-01-01T00:01:00Z","body":"<!-- gofastr-agent-review summary -->\n### Risk: low\nChecked handling of review skipped and usage limit reached phrases.\n<sub>Review 1, of commit abc1234567: Approved</sub>"}]`},
			wantSub: okGate,
		},
	}
	runReviewGateCases(t, filepath.Join("..", "..", "scripts", "pr-review-findings.sh"), resolved, cases)
}

//gofastr:test-reads cmd/gofastr/internal/initcmd/scaffold/pr-review-findings.sh.tmpl
func TestScaffoldReviewGateEnforcesCurrentHeadCoverage(t *testing.T) {
	t.Parallel()
	resolved := threadsPage(false, reviewThread(true, `"ok"`))
	tmpl := filepath.Join("..", "..", "cmd", "gofastr", "internal", "initcmd", "scaffold", "pr-review-findings.sh.tmpl")
	const okScaffold = "GATE: all review threads, review bodies, and coverage checks passed."
	cases := []reviewGateCase{
		{
			name:    "reviewed current head passes",
			env:     []string{"REPO=owner/repo", reviewHeadPR, reviewHeadApproved},
			wantSub: okScaffold,
		},
		{
			name:    "agent-review summary mentioning skip text passes",
			env:     []string{"REPO=owner/repo", reviewHeadPR, `ISSUE_COMMENTS=[{"user":{"login":"gofastr-agent-review[bot]","type":"Bot"},"created_at":"2026-01-01T00:01:00Z","body":"<!-- gofastr-agent-review summary -->\n### Risk: low\nChecked handling of review skipped and usage limit reached phrases.\n<sub>Review 1, of commit abc1234567: Approved</sub>"}]`},
			wantSub: okScaffold,
		},
		{
			name:     "unreviewed head blocks",
			env:      []string{"REPO=owner/repo", reviewHeadPR},
			wantFail: true,
			wantSub:  "0 substantive reviews cover current head abc1234",
		},
		{
			name:     "stale line comment with moved commit_id blocks",
			env:      []string{"REPO=owner/repo", `PR_JSON={"head":{"sha":"def7890123"},"user":{"login":"pr-author"}}`, `LINE_COMMENTS=[{"user":{"login":"alice","type":"User"},"commit_id":"def7890123","original_commit_id":"abc1234567","path":"a.go","line":3,"body":"old note"}]`},
			wantFail: true,
			wantSub:  "0 substantive reviews cover current head def7890",
		},
		{
			name:     "stale bot summary on older commit blocks",
			env:      []string{"REPO=owner/repo", `PR_JSON={"head":{"sha":"def7890123"},"user":{"login":"pr-author"}}`, `ISSUE_COMMENTS=[{"user":{"login":"gofastr-agent-review[bot]","type":"Bot"},"created_at":"2026-01-01T00:01:00Z","body":"<!-- gofastr-agent-review summary -->\n### Risk: low\n<sub>Review 1, of commit abc1234567: Approved</sub>"}]`},
			wantFail: true,
			wantSub:  "0 substantive reviews cover current head def7890",
		},
		{
			name:     "PR author self-review blocks",
			env:      []string{"REPO=owner/repo", reviewHeadPR, `REVIEWS=[{"user":{"login":"pr-author","type":"User"},"state":"COMMENTED","commit_id":"abc1234567","body":"self"}]`},
			wantFail: true,
			wantSub:  "0 substantive reviews cover current head abc1234",
		},
		{
			name:     "missing head SHA fails closed",
			env:      []string{"REPO=owner/repo", `PR_JSON={"user":{"login":"pr-author"}}`},
			wantFail: true,
			wantSub:  "could not determine pull request head SHA",
		},
		{
			name:     "stale bot must-fix summary still blocks despite other reviewer approval",
			env:      []string{"REPO=owner/repo", `PR_JSON={"head":{"sha":"def7890123"},"user":{"login":"pr-author"}}`, `REVIEWS=[{"user":{"login":"alice"},"state":"APPROVED","commit_id":"def7890123","body":"lgtm"}]`, `ISSUE_COMMENTS=[{"user":{"login":"gofastr-agent-review[bot]","type":"Bot"},"created_at":"2026-01-01T00:00:00Z","body":"<!-- gofastr-agent-review summary -->\nChanges requested on abc1234567\n### Must be fixed\n- broken auth"}]`},
			wantFail: true,
			wantSub:  "unaddressed must-fix",
		},
		{
			name:    "allow-unreviewed passes",
			args:    []string{"7", "--gate", "--allow-unreviewed"},
			env:     []string{"REPO=owner/repo", reviewHeadPR},
			wantSub: okScaffold,
		},
	}
	runReviewGateCases(t, tmpl, resolved, cases)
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
