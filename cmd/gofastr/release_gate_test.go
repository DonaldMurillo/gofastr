package main

import (
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

//gofastr:test-reads /.github/workflows/
func workflowSource(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

//gofastr:test-reads scripts/release-required-checks.txt
func manifestSource(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "scripts", "release-required-checks.txt"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// v0.61.0 was published from a commit whose blocking CI check had FAILED:
// release.yml's only gate was a changelog section existing. This pins the
// closed hole: the release gate consults check runs on the tag's commit SHA,
// and those come from the main-push CI run (a release tag points at a merge
// commit on main), so ci.yml must run on main pushes, and must NOT also
// trigger on v* tags, which re-ran the identical pipeline on the same SHA
// (v0.62.0 ran twice, concurrently). A tag on a commit with no CI run finds
// zero check runs and the gate times out red, so dropping the tag trigger
// keeps the gate fail-closed.
func TestMainPushCICoversReleaseTags(t *testing.T) {
	t.Parallel()
	ci := workflowSource(t, "ci.yml")
	if !strings.Contains(ci, "branches: [main]") {
		t.Fatal("ci.yml does not run on main pushes — the merge commit a release tag points at gets no check runs and the release gate has nothing to consult")
	}
	if strings.Contains(workflowTriggers(t, ci), "tags:") {
		t.Fatal("ci.yml triggers on tag pushes — that duplicates the main-push run on the same SHA; the release gate already consults those checks")
	}
}

// workflowTriggers returns the workflow's top-level `on:` block: from the
// `on:` line to the next unindented key. A `tags:` elsewhere in the file (a
// matrix shard's build-tag key, a comment) is not a trigger, so the tag-push
// check reads only this block.
func workflowTriggers(t *testing.T, src string) string {
	t.Helper()
	start := strings.Index(src, "\non:")
	if start < 0 {
		t.Fatal("ci.yml has no top-level on: block")
	}
	rest := src[start+1:]
	end := regexp.MustCompile(`(?m)^[a-z]`).FindStringIndex(rest[3:])
	if end == nil {
		return rest
	}
	return rest[:3+end[0]]
}

// The required-check manifest (scripts/release-required-checks.txt) is the
// gate's source of truth. It must enumerate EXACTLY the blocking check names
// ci.yml produces, no more, no less. PR #193 renamed CI jobs and orphaned
// branch-protection contexts; this test makes the sibling failure (a rename
// that desyncs the manifest) break the BUILD instead of silently making the
// gate wait an hour and fail at release time.
func TestReleaseManifestMatchesCI(t *testing.T) {
	t.Parallel()
	manifest := manifestSource(t)
	want := manifestNames(manifest)

	got := ciBlockingCheckNames(t)

	if len(got) == 0 {
		t.Fatal("found no '(blocking)' job names in ci.yml — the parser or ci.yml changed shape")
	}
	if len(want) == 0 {
		t.Fatal("manifest has no check names — release-required-checks.txt is empty or all comments")
	}
	if !sameSet(got, want) {
		t.Fatalf("manifest does not match ci.yml blocking checks.\n  ci.yml produces (%d): %v\n  manifest has   (%d): %v\n"+
			"A CI job rename must update scripts/release-required-checks.txt in the same commit.",
			len(got), got, len(want), want)
	}
}

// ciBlockingCheckNames expands ci.yml job names the way GitHub renders check
// runs: a job with a `${{ matrix.suite }}` name and an `include` matrix yields
// one check run per suite.
func ciBlockingCheckNames(t *testing.T) []string {
	t.Helper()
	var wf struct {
		Jobs map[string]struct {
			Name     string `yaml:"name"`
			Strategy *struct {
				Matrix *struct {
					Include []map[string]string `yaml:"include"`
				} `yaml:"matrix"`
			} `yaml:"strategy"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal([]byte(workflowSource(t, "ci.yml")), &wf); err != nil {
		t.Fatalf("parse ci.yml: %v", err)
	}
	var out []string
	for _, job := range wf.Jobs {
		if !strings.Contains(job.Name, "(blocking)") {
			continue
		}
		switch {
		case job.Strategy != nil && job.Strategy.Matrix != nil && len(job.Strategy.Matrix.Include) > 0:
			for _, m := range job.Strategy.Matrix.Include {
				if suite, ok := m["suite"]; ok && strings.Contains(job.Name, "${{ matrix.suite }}") {
					out = append(out, strings.ReplaceAll(job.Name, "${{ matrix.suite }}", suite))
				} else {
					out = append(out, job.Name)
				}
			}
		default:
			out = append(out, job.Name)
		}
	}
	sort.Strings(out)
	return out
}

func manifestNames(manifest string) []string {
	var out []string
	for _, line := range strings.Split(manifest, "\n") {
		s := strings.TrimSpace(line)
		if s == "" || strings.HasPrefix(s, "#") {
			continue
		}
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// The gate lives in a script so it is locally testable; this assertion keeps
// the workflow and the script from drifting apart: release.yml MUST invoke
// scripts/release-gate.sh with the manifest, or the (well-tested) script is
// orphaned and an untested inline gate ships instead.
func TestReleaseWorkflowInvokesGate(t *testing.T) {
	t.Parallel()
	rel := workflowSource(t, "release.yml")
	for _, want := range []string{
		"scripts/release-gate.sh",     // invokes the extracted, tested gate
		"release-required-checks.txt", // ...with the required-check manifest
	} {
		if !strings.Contains(rel, want) {
			t.Fatalf("release.yml missing %q — the workflow does not invoke scripts/release-gate.sh, so the tested gate logic is orphaned", want)
		}
	}
	// The pre-extraction gate inlined check-run polling directly in the YAML.
	// If its signature string reappears, the gate was re-inlined instead of
	// delegated to the (tested) script. Fail so the logic stays in one place.
	if strings.Contains(rel, "blocking checks failed") {
		t.Fatal("release.yml re-inlines the blocking-check gate — delegate to scripts/release-gate.sh; only the script has test coverage for it")
	}
}

// releaseCommands returns the commands of one release.yml step, a continued
// line joined to the one it continues, without comments.
func releaseCommands(t *testing.T, step string) []string {
	t.Helper()
	var wf struct {
		Jobs map[string]struct {
			Steps []struct {
				Name string `yaml:"name"`
				If   string `yaml:"if"`
				Run  string `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal([]byte(workflowSource(t, "release.yml")), &wf); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, s := range wf.Jobs["ensure-release"].Steps {
		if s.Name != step || s.If != "" {
			continue
		}
		for line := range strings.Lines(strings.ReplaceAll(s.Run, "\\\n", "")) {
			if line = strings.Join(strings.Fields(line), " "); line != "" && line[0] != '#' {
				out = append(out, line)
			}
		}
	}
	return out
}

// devtools.md sends people to the asset by its name.
//
//gofastr:test-reads /framework/docs/content/devtools.md
func TestReleaseAttachesTheExtension(t *testing.T) {
	t.Parallel()
	const asset = "gofastr-devtools.zip"
	build := `go run ./cmd/gofastr devtools --zip=/tmp/` + asset + ` --version="$TAG"`
	if got := releaseCommands(t, "Build the DevTools extension"); !slices.Contains(got, build) {
		t.Errorf("release.yml does not run %s; the step runs %q", build, got)
	}
	attached := slices.ContainsFunc(releaseCommands(t, "Create release from CHANGELOG"), func(c string) bool {
		words := strings.Fields(c)
		return strings.HasPrefix(c, "gh release create ") && slices.Contains(words, "/tmp/"+asset) && slices.Contains(words, "/tmp/"+asset+".sha256")
	})
	if !attached {
		t.Errorf("release.yml does not attach %s and its checksum to the release", asset)
	}
	doc, err := os.ReadFile("../../framework/docs/content/devtools.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(doc), "/releases/latest/download/"+asset) {
		t.Errorf("devtools.md does not link %s", asset)
	}
}

// TestReleaseGate exercises the extracted gate (scripts/release-gate.sh)
// against a stubbed `gh` and `git`, covering every hole the audit found.
// The script is the contract; release.yml only invokes it.
func TestReleaseGate(t *testing.T) {
	const sha = "0123456789abcdef0123456789abcdef01234567"
	other := "fedcba9876543210fedcba9876543210fedcba98"

	mk := func(names ...string) []stubRun {
		var rs []stubRun
		for i, n := range names {
			rs = append(rs, stubRun{ID: i + 1, Name: n, Status: "completed", Conclusion: "success"})
		}
		return rs
	}
	A, B, C, D, E := "Check A (blocking)", "Check B (blocking)", "Check C (blocking)", "Check D (blocking)", "Check E (blocking)"

	cases := []gateCase{
		{
			name:     "all green passes",
			manifest: []string{A, B, C},
			runs:     mk(A, B, C),
			onMain:   true,
			wantPass: true,
			wantSubs: []string{"all 3 required checks green"},
		},
		{
			// The policy check fires when SECURITY_MD is supplied: the
			// declared supported line must name the minor being released.
			name:       "current SECURITY.md passes",
			manifest:   []string{A},
			runs:       mk(A),
			onMain:     true,
			securityMD: "## Supported versions\n\nOnly `0.99.x` receives security fixes.\n",
			wantPass:   true,
			wantSubs:   []string{"all 1 required checks green"},
		},
		{
			name:       "stale SECURITY.md fails",
			manifest:   []string{A},
			runs:       mk(A),
			onMain:     true,
			securityMD: "## Supported versions\n\nOnly `0.63.x` receives security fixes.\n",
			wantSubs:   []string{"does not name 0.99.x"},
		},
		{
			// A mention of the minor OUTSIDE the Supported versions section
			// must not satisfy the gate while the declaration stays stale.
			name:     "minor named outside the section fails",
			manifest: []string{A},
			runs:     mk(A),
			onMain:   true,
			securityMD: "## Audit trail\n\n0.99.x fixed a header bug.\n\n" +
				"## Supported versions\n\nOnly `0.63.x` receives security fixes.\n",
			wantSubs: []string{"does not name 0.99.x"},
		},
		{
			// Newest run wins: a red re-run of an already-green check
			// must block, or a release ships on a stale success.
			name:     "red rerun of a green check fails",
			manifest: []string{A, B},
			runs: []stubRun{
				{ID: 1, Name: A, Status: "completed", Conclusion: "success"},
				{ID: 2, Name: A, Status: "completed", Conclusion: "failure"},
				{ID: 3, Name: B, Status: "completed", Conclusion: "success"},
			},
			onMain:   true,
			wantSubs: []string{"not green", A, "failure"},
		},
		{
			// The mirror: a green re-run of a red check must unblock.
			name:     "green rerun of a red check passes",
			manifest: []string{A, B},
			runs: []stubRun{
				{ID: 1, Name: A, Status: "completed", Conclusion: "failure"},
				{ID: 2, Name: A, Status: "completed", Conclusion: "success"},
				{ID: 3, Name: B, Status: "completed", Conclusion: "success"},
			},
			onMain:   true,
			wantPass: true,
			wantSubs: []string{"all 2 required checks green"},
		},
		{
			name:     "one failed check fails",
			manifest: []string{A, B, C},
			runs: []stubRun{
				{ID: 1, Name: A, Status: "completed", Conclusion: "success"},
				{ID: 2, Name: B, Status: "completed", Conclusion: "failure"},
				{ID: 3, Name: C, Status: "completed", Conclusion: "success"},
			},
			onMain:   true,
			wantSubs: []string{"not green", B, "failure"},
		},
		{
			name:     "one missing check fails at timeout",
			manifest: []string{A, B, C},
			runs:     mk(A, C),
			onMain:   true,
			wantSubs: []string{"missing", B},
		},
		{
			name:     "a cancelled check fails",
			manifest: []string{A, B, C},
			runs: []stubRun{
				{ID: 1, Name: A, Status: "completed", Conclusion: "success"},
				{ID: 2, Name: B, Status: "completed", Conclusion: "success"},
				{ID: 3, Name: C, Status: "completed", Conclusion: "cancelled"},
			},
			onMain:   true,
			wantSubs: []string{"not green", C, "cancelled"},
		},
		{
			name:     "only 3 of 5 present fails",
			manifest: []string{A, B, C, D, E},
			runs:     mk(A, B, C),
			onMain:   true,
			wantSubs: []string{"missing"},
		},
		{
			name:     "tag sha not on main fails",
			manifest: []string{A, B, C},
			runs:     mk(A, B, C),
			onMain:   false,
			wantSubs: []string{"not an ancestor"},
		},
		{
			name:     "tag sha on main but behind head fails",
			manifest: []string{A, B, C},
			runs:     mk(A, B, C),
			onMain:   true,
			mainHead: other,
			wantSubs: []string{"behind"},
		},
		{
			name:     "green unmerged-pr sha fails",
			manifest: []string{A, B, C},
			runs:     mk(A, B, C),
			onMain:   false, // the PR commit never landed on main
			wantSubs: []string{"not an ancestor"},
		},
		{
			name:          "pre-existing release fails",
			manifest:      []string{A, B, C},
			runs:          mk(A, B, C),
			releaseExists: true,
			onMain:        true,
			wantSubs:      []string{"already exists"},
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			mainHead := tc.mainHead
			if mainHead == "" {
				mainHead = sha
			}
			pass, out := runGate(t, sha, mainHead, tc)
			if pass != tc.wantPass {
				t.Fatalf("gate passed=%v, want %v\n--- output ---\n%s", pass, tc.wantPass, out)
			}
			for _, sub := range tc.wantSubs {
				if !strings.Contains(out, sub) {
					t.Errorf("output missing %q\n--- output ---\n%s", sub, out)
				}
			}
		})
	}
}

type stubRun struct {
	ID         int    `json:"id"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion,omitempty"`
}

type gateCase struct {
	name          string
	manifest      []string
	runs          []stubRun
	releaseExists bool
	onMain        bool
	mainHead      string
	securityMD    string // written to a fixture and passed as SECURITY_MD when non-empty
	wantPass      bool
	wantSubs      []string
}

const stubGH = `#!/bin/sh
case "$1" in
  api)
    # Real gh applies --jq to the response; the gate relies on that to
    # stream one row per run. Mirror it with the jq the gate passes.
    filter=""
    for a in "$@"; do
      case "$prev" in --jq) filter="$a" ;; esac
      prev="$a"
    done
    if [ -n "$filter" ]; then
      jq -r "$filter" "$STUB_CHECK_RUNS"
    else
      cat "$STUB_CHECK_RUNS"
    fi
    ;;
  release)
    if [ "$STUB_RELEASE_EXISTS" = "1" ]; then
      printf '{"tagName":"x"}\n'
      exit 0
    fi
    exit 1
    ;;
  *)
    exit 2
    ;;
esac
`

const stubGit = `#!/bin/sh
if [ "$1" = "merge-base" ]; then
  if [ "$STUB_ON_MAIN" = "1" ]; then exit 0; fi
  exit 1
fi
if [ "$1" = "rev-parse" ]; then
  printf '%s\n' "$STUB_MAIN_HEAD"
  exit 0
fi
exit 2
`

func requireReleaseGateTools(t *testing.T) {
	t.Helper()
	for _, tool := range []string{"bash", "jq"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not on PATH", tool)
		}
	}
}

func runGate(t *testing.T, sha, mainHead string, tc gateCase) (bool, string) {
	t.Helper()
	requireReleaseGateTools(t)
	dir := t.TempDir()

	checkRuns := filepath.Join(dir, "check_runs.json")
	body, err := json.Marshal(struct {
		Total int       `json:"total_count"`
		Runs  []stubRun `json:"check_runs"`
	}{Total: len(tc.runs), Runs: tc.runs})
	if err != nil {
		t.Fatal(err)
	}
	writeFixture(t, checkRuns, string(body))

	manifest := filepath.Join(dir, "manifest.txt")
	writeFixture(t, manifest, strings.Join(tc.manifest, "\n")+"\n")

	gh := filepath.Join(dir, "gh")
	writeFixture(t, gh, stubGH)
	git := filepath.Join(dir, "git")
	writeFixture(t, git, stubGit)
	for _, p := range []string{gh, git} {
		if err := os.Chmod(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	onMain := "0"
	if tc.onMain {
		onMain = "1"
	}
	releaseExists := "0"
	if tc.releaseExists {
		releaseExists = "1"
	}

	script := filepath.ToSlash(filepath.Join("..", "..", "scripts", "release-gate.sh"))
	cmd := exec.Command("bash", script, "v0.99.0", "owner/repo", sha, manifest)
	cmd.Env = append(os.Environ(),
		"GH_BIN="+gh,
		"GIT_BIN="+git,
		"MAIN_REF=origin/main",
		"GATE_TIMEOUT=1",
		"POLL_INTERVAL=1",
		"STUB_CHECK_RUNS="+checkRuns,
		"STUB_RELEASE_EXISTS="+releaseExists,
		"STUB_MAIN_HEAD="+mainHead,
		"STUB_ON_MAIN="+onMain,
	)
	// Always set SECURITY_MD so an ambient value in the runner's
	// environment cannot leak into non-fixture cases. Empty falls through
	// to the script's default, which does not exist at this cwd, so the
	// policy check stays out of cases that do not opt in.
	securityPath := ""
	if tc.securityMD != "" {
		securityPath = filepath.Join(dir, "SECURITY.md")
		writeFixture(t, securityPath, tc.securityMD)
	}
	cmd.Env = append(cmd.Env, "SECURITY_MD="+securityPath)
	out, err := cmd.CombinedOutput()
	if err != nil && cmd.ProcessState.ExitCode() != 1 {
		t.Fatalf("unexpected exit (not 0/1): %v\n--- output ---\n%s", err, out)
	}
	return err == nil, string(out)
}

func writeFixture(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// GitHub parses ${…} expressions file-wide, including inside what looks like
// a shell comment in a run: block. An EMPTY expression is invalid syntax and
// fails the whole workflow at startup with no jobs, which is exactly how a
// comment explaining expression injection took the release workflow down.
// Every expression in a workflow must have a body.
func TestWorkflowsHaveNoEmptyExpressions(t *testing.T) {
	t.Parallel()
	dir := filepath.Join("..", "..", ".github", "workflows")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read workflows dir: %v", err)
	}
	empty := regexp.MustCompile(`\$\{\{\s*\}\}`)
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".yml") {
			continue
		}
		body, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", e.Name(), err)
		}
		for i, line := range strings.Split(string(body), "\n") {
			if empty.MatchString(line) {
				t.Errorf("%s:%d has an empty GitHub expression — the workflow will fail at startup: %s",
					e.Name(), i+1, strings.TrimSpace(line))
			}
		}
	}
}

type ciStep struct {
	Name string            `yaml:"name"`
	ID   string            `yaml:"id"`
	If   string            `yaml:"if"`
	Uses string            `yaml:"uses"`
	Run  string            `yaml:"run"`
	With map[string]string `yaml:"with"`
	Env  map[string]string `yaml:"env"`
}

type ciJob struct {
	Needs any      `yaml:"needs"`
	If    string   `yaml:"if"`
	Steps []ciStep `yaml:"steps"`
}

func ciJobs(t *testing.T) map[string]ciJob {
	t.Helper()
	var wf struct {
		Jobs map[string]ciJob `yaml:"jobs"`
	}
	if err := yaml.Unmarshal([]byte(workflowSource(t, "ci.yml")), &wf); err != nil {
		t.Fatal(err)
	}
	return wf.Jobs
}

// actions/cache without a suffix restores, then saves in a post step.
func (s ciStep) restoresCache() bool {
	return strings.Contains(s.Uses, "actions/cache/restore@") || strings.Contains(s.Uses, "actions/cache@")
}

func (s ciStep) savesCache() bool {
	return strings.Contains(s.Uses, "actions/cache/save@") || strings.Contains(s.Uses, "actions/cache@")
}

func checkGoCacheStep(t *testing.T, step ciStep, at, prefix, family string, afterSetup bool) {
	t.Helper()
	for _, key := range strings.Split(step.With["restore-keys"], "\n") {
		key = strings.TrimSpace(key)
		if key != "" && !strings.HasPrefix(key, prefix) {
			t.Errorf("%s restores %s from %q, another family's entry", at, family, key)
		}
	}
	if step.savesCache() && !strings.Contains(step.If, "github.ref == 'refs/heads/main'") {
		t.Errorf("%s saves outside main; pull request entries evict main's from the 10 GB cache", at)
	}
	if step.restoresCache() && afterSetup {
		t.Errorf("%s restores after Set up Go; tar fails on the toolchain setup-go already downloaded", at)
	}
	if family == "mod" {
		checkModCacheStep(t, step, at, prefix)
		return
	}
	if strings.Contains(step.With["path"], "~/go/pkg/mod") {
		t.Errorf("%s bundles ~/go/pkg/mod inside go-build-%s-; modules belong in the shared go-mod- cache", at, family)
	}
	if family == "test" && !strings.Contains(step.With["path"], "~/.cache/gofastr-coverage") {
		t.Errorf("%s leaves out the coverage manifests; replayed packages write none", at)
	}
}

func checkModCacheStep(t *testing.T, step ciStep, at, prefix string) {
	t.Helper()
	if !strings.HasPrefix(step.With["key"], prefix) {
		t.Errorf("%s uses key %q; want %s<hash>, whose entries hold every module", at, step.With["key"], prefix)
	}
	if strings.TrimSpace(step.With["path"]) != "~/go/pkg/mod" {
		t.Errorf("%s caches %q under go-mod-; want ~/go/pkg/mod only", at, step.With["path"])
	}
}

// The Go cache's path list is part of its cache version, so a restore step
// whose list drifts from the saving step's never hits, and nothing fails:
// the job just runs cold. Modules live in one shared immutable go-mod-
// cache keyed on go.sum; each go-build-<family>- entry (test, prep, lint,
// race, upgrade) holds its own build cache without duplicating ~/go/pkg/mod,
// and every step on a given family lists the exact same paths. Restores run
// before Set up Go, and saves run only on main. An entry is never overwritten,
// so a change to what fills go-mod- needs a new goModCachePrefix: entries saved
// under go-mod-<os>- came from `go mod download` alone and lack testify.
const goModCachePrefix = "go-mod-tidy-${{ runner.os }}-"

var goBuildCacheKeyRE = regexp.MustCompile(`^go-build-([a-z]+)-\$\{\{ runner\.os \}\}-`)

func goCacheFamily(key string) (fam, prefix string, ok bool) {
	if m := goBuildCacheKeyRE.FindStringSubmatch(key); m != nil {
		return m[1], "go-build-" + m[1] + "-", true
	}
	if strings.HasPrefix(key, "go-mod-") {
		return "mod", goModCachePrefix, true
	}
	return "", "", false
}

func TestGoCachePathsMatch(t *testing.T) {
	jobs := ciJobs(t)
	pathsByFamily := map[string]map[string]string{}
	saves, restores := map[string]int{}, map[string]int{}
	for job, spec := range jobs {
		checkJobGoCacheSteps(t, job, spec.Steps, pathsByFamily, saves, restores)
		checkModCacheFilled(t, job, spec.Steps)
	}
	for fam, paths := range pathsByFamily {
		if len(paths) != 1 {
			t.Errorf("go-%s cache paths differ between jobs: %v", fam, paths)
		}
	}
	checkGoCacheCounts(t, restores, saves)
}

func checkJobGoCacheSteps(t *testing.T, job string, steps []ciStep, pathsByFamily map[string]map[string]string, saves, restores map[string]int) {
	t.Helper()
	setupGo := false
	for _, step := range steps {
		setupGo = setupGo || strings.Contains(step.Uses, "actions/setup-go@")
		fam, prefix, ok := goCacheFamily(step.With["key"])
		if !ok {
			continue
		}
		at := job + ": " + step.Name
		checkGoCacheStep(t, step, at, prefix, fam, setupGo)
		if pathsByFamily[fam] == nil {
			pathsByFamily[fam] = map[string]string{}
		}
		pathsByFamily[fam][strings.TrimSpace(step.With["path"])] = at
		if step.savesCache() {
			saves[fam]++
		}
		if step.restoresCache() {
			restores[fam]++
		}
	}
}

// The offline tests run `go mod tidy` with GOPROXY=off, which reads modules
// that `go mod download` never fetches. The two jobs that run those tests, and
// every job that saves the module cache, fetch them on a miss.
func checkModCacheFilled(t *testing.T, job string, steps []ciStep) {
	t.Helper()
	filled := false
	for _, step := range steps {
		if strings.Contains(step.Run, "go mod tidy -diff") && strings.Contains(step.If, "steps.go-mod-cache.outputs.cache-hit != 'true'") {
			filled = true
		}
		if step.savesCache() && strings.HasPrefix(step.With["key"], "go-mod-") && !filled {
			t.Errorf("%s: %s saves a module cache that `go mod tidy -diff` did not fill", job, step.Name)
		}
	}
	if (job == "test-shards" || job == "test-reads-audit") && !filled {
		t.Errorf("%s does not run `go mod tidy -diff` on a module cache miss; its offline tests miss testify", job)
	}
}

func checkGoCacheCounts(t *testing.T, restores, saves map[string]int) {
	t.Helper()
	if restores["mod"] == 0 || saves["mod"] == 0 {
		t.Errorf("want shared go-mod- cache restores and main save(s), found %d restores and %d saves", restores["mod"], saves["mod"])
	}
	for _, fam := range []string{"test", "prep", "lint", "race", "upgrade"} {
		if restores[fam] == 0 || saves[fam] != 1 {
			t.Errorf("want go-build-%s- cache restores and exactly one save, found %d restores and %d saves", fam, restores[fam], saves[fam])
		}
	}
	for fam := range saves {
		if restores[fam] == 0 {
			t.Errorf("go-%s- is saved but never restored", fam)
		}
	}
}

// A prefix hit reports cache-hit=false even though the archive was restored.
// A second restore would overwrite it and can fail on read-only modules.
func TestBrowserAndPrepCacheFallback(t *testing.T) {
	jobs := ciJobs(t)
	const active = "steps.scope.outputs.run == 'true'"
	const fallback = "steps.prep-cache.outputs.cache-matched-key == ''"
	checkCacheFallback(t, jobs["test-prep"], "", fallback)
	checkCacheFallback(t, jobs["browser-e2e"], active, active+" && "+fallback)
	for _, step := range jobs["browser-e2e"].Steps {
		if step.savesCache() {
			t.Error("only test-prep may save the shared cache")
		}
	}
}

func checkCacheFallback(t *testing.T, job ciJob, primary, fallback string) {
	t.Helper()
	var restores []ciStep
	for _, step := range job.Steps {
		if step.restoresCache() && strings.HasPrefix(step.With["key"], "go-build-") {
			restores = append(restores, step)
		}
	}
	if len(restores) != 2 || restores[0].ID != "prep-cache" {
		t.Fatal("expected prep-cache followed by the test cache")
	}
	for i, condition := range []string{primary, fallback} {
		step := restores[i]
		prefix := []string{"go-build-prep-", "go-build-test-"}[i] + "${{ runner.os }}-"
		if step.If != condition || step.With["key"] != prefix+"${{ github.sha }}" || strings.TrimSpace(step.With["restore-keys"]) != prefix {
			t.Errorf("%s: want %s under %q, got %v under %q", step.Name, prefix, condition, step.With, step.If)
		}
	}
}

// A job that saves a go-build-<family>- entry ages the cache right after
// restoring it and prunes it right before the save, under the save's own
// condition (scripts/go-cache-prune.sh). Without the pair the entry keeps
// every object of the last five days and pushes other entries out of the
// 10 GB cap. Aging is the first step after the restore: an entry a go
// command read before it would be aged afterwards and pruned though the run
// used it.
func TestGoCacheIsPrunedBeforeSave(t *testing.T) {
	jobs := ciJobs(t)
	saving := 0
	for job, spec := range jobs {
		restore, save := -1, -1
		for i, step := range spec.Steps {
			if !strings.HasPrefix(step.With["key"], "go-build-") {
				continue
			}
			if step.restoresCache() {
				restore = i
			}
			if step.savesCache() {
				save = i
			}
		}
		if save >= 0 {
			saving++
			checkGoCachePruning(t, job, spec.Steps, restore, save)
		}
	}
	if saving != 5 {
		t.Errorf("found %d jobs saving a Go build cache, want 5 (test, prep, lint, race, upgrade); the parser or ci.yml changed shape", saving)
	}
}

func checkGoCachePruning(t *testing.T, job string, steps []ciStep, restore, save int) {
	t.Helper()
	const script = "scripts/go-cache-prune.sh"
	if restore < 0 || restore+1 >= len(steps) || save == 0 {
		t.Errorf("%s saves a Go cache it does not restore in a step of its own", job)
		return
	}
	age, prune := steps[restore+1], steps[save-1]
	if strings.TrimSpace(age.Run) != script+" age" {
		t.Errorf("%s: the step after the cache restore runs %q, want %q", job, age.Run, script+" age")
	}
	if !strings.Contains(age.If, "github.ref == 'refs/heads/main'") {
		t.Errorf("%s: the age step runs outside main, where nothing is saved", job)
	}
	if strings.TrimSpace(prune.Run) != script+" prune" {
		t.Errorf("%s: the step before the cache save runs %q, want %q", job, prune.Run, script+" prune")
	}
	if prune.If != steps[save].If {
		t.Errorf("%s: the prune step runs if %q, the save if %q; they must match", job, prune.If, steps[save].If)
	}
}

// CI's lint job and `make analyze` vet every affected package once, as
// the machine's own OS, and then only the packages whose Go files differ
// on windows and darwin (cmd/affected -files-differ-from). What a narrowed
// pass skips is what the full pass read, so the full pass comes first and
// unfiltered, and the narrowed ones compare against its environment as go
// reports it, cgo included: against a hand-written one, a file the full
// pass did not build (a `!cgo` file, say) could count as read and be
// vetted by no pass.
//
//gofastr:test-reads /Makefile
func TestNarrowedVetPassesCompareWithTheFullPass(t *testing.T) {
	// passes checks one script's vet lines against the reference its
	// narrowed passes must name, and returns the full pass's line.
	passes := func(where string, lines []string, ref string) int {
		t.Helper()
		full, narrowed := -1, 0
		for i, line := range lines {
			line = strings.TrimSpace(line)
			switch {
			case !strings.Contains(line, "go vet -vettool="):
			case strings.Contains(line, "-files-differ-from"):
				narrowed++
				if full < 0 || !strings.Contains(line, `-files-differ-from "`+ref+`"`) {
					t.Errorf("%s: a narrowed vet pass must follow the full pass and compare with %s:\n%s", where, ref, line)
				}
			case strings.Contains(line, "GOOS="):
				t.Errorf("%s: an unfiltered vet pass under another GOOS; narrow it with -files-differ-from \"%s\":\n%s", where, ref, line)
			default:
				if full >= 0 {
					t.Errorf("%s: a second full vet pass:\n%s", where, line)
				}
				full = i
			}
		}
		if full < 0 {
			t.Errorf("%s: no full vet pass; a narrowed pass skips what the full one read", where)
		}
		if narrowed == 0 {
			t.Errorf("%s: no vet pass uses -files-differ-from; windows and darwin files are vetted by no pass, or by a full one each", where)
		}
		return full
	}
	const env = `GOOS=$(go env GOOS) GOARCH=$(go env GOARCH) CGO_ENABLED=$(go env CGO_ENABLED)`

	var wf struct {
		Jobs map[string]struct {
			Steps []struct {
				Name string `yaml:"name"`
				Run  string `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal([]byte(workflowSource(t, "ci.yml")), &wf); err != nil {
		t.Fatal(err)
	}
	var script []string
	for _, step := range wf.Jobs["lint"].Steps {
		if step.Name == "Vet (repo analyzers)" {
			script = strings.Split(step.Run, "\n")
		}
	}
	if script == nil {
		t.Fatal("the lint job has no \"Vet (repo analyzers)\" step; the parser or ci.yml changed shape")
	}
	full := passes("ci.yml", script, "$first")
	firstAt := slices.IndexFunc(script, func(l string) bool { return strings.TrimSpace(l) == `first="`+env+`"` })
	if firstAt < full || full < 0 {
		t.Errorf("ci.yml: want the line first=\"%s\" after the full vet pass (line %d), found it at %d", env, full, firstAt)
	}

	mk, err := os.ReadFile(filepath.Join("..", "..", "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	_, recipe, ok := strings.Cut(string(mk), "\nanalyze:")
	if !ok {
		t.Fatal("the Makefile has no analyze target")
	}
	recipe, _, _ = strings.Cut(recipe, "\n\n")
	passes("make analyze", strings.Split(recipe, "\n"), "$(ANALYZE_HOST)")
	// $(shell ...) runs in make's own environment, the one the full pass
	// gets, not under a recipe line's GOOS.
	host := "\nANALYZE_HOST = " + strings.NewReplacer("$(go env ", "$(shell go env ").Replace(env) + "\n"
	if !strings.Contains(string(mk), host) {
		t.Errorf("the Makefile does not define the full pass's environment from go env; want the line%s", host)
	}
}

// Each browser-e2e row decides whether its suite runs by matching its
// matrix.pkg with grep -E against the import paths e2e-scope lists, where
// cmd/affected -match used Go's regexp. The two read literals, `.`, `|`,
// groups, `?`, `*`, `+` and the `^`/`$` anchors alike over one import path
// per line; escapes, classes, bounded repeats and Go's (?flags) groups they
// do not, and a row would then skip a suite its change reaches. A pattern
// is held to the shared part, and must also compile in Go.
func TestBrowserE2EPatternsArePortable(t *testing.T) {
	t.Parallel()
	var wf struct {
		Jobs map[string]struct {
			Strategy struct {
				Matrix struct {
					Include []map[string]string `yaml:"include"`
				} `yaml:"matrix"`
			} `yaml:"strategy"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal([]byte(workflowSource(t, "ci.yml")), &wf); err != nil {
		t.Fatal(err)
	}
	rows := wf.Jobs["browser-e2e"].Strategy.Matrix.Include
	if len(rows) == 0 {
		t.Fatal("browser-e2e has no matrix rows; the parser or ci.yml changed shape")
	}
	portable := regexp.MustCompile(`^[A-Za-z0-9_/.|()?*+^$-]+$`)
	for _, row := range rows {
		pkg := row["pkg"]
		if pkg == "" {
			t.Errorf("row %q has no pkg pattern", row["suite"])
			continue
		}
		if !portable.MatchString(pkg) || strings.Contains(pkg, "(?") {
			t.Errorf("row %q: pkg %q uses syntax grep -E and Go's regexp read differently; keep to literals, . | ( ) ? * + ^ $", row["suite"], pkg)
		}
		if _, err := regexp.Compile(pkg); err != nil {
			t.Errorf("row %q: pkg %q: %v", row["suite"], pkg, err)
		}
	}
}

func TestChromeDependencyCheck(t *testing.T) {
	bash := findCoverageBash(t)
	steps := ciJobs(t)["test-shards"].Steps
	i := slices.IndexFunc(steps, func(s ciStep) bool { return s.ID == "chrome_deps" })
	if i < 0 || i+1 >= len(steps) || steps[i+1].With["install-dependencies"] != "${{ steps.chrome_deps.outputs.install != 'false' }}" {
		t.Fatal("Chrome setup must install dependencies unless the probe explicitly skips them")
	}
	for _, tc := range []struct {
		query string
		want  string
	}{
		{`printf 'installed\n%.0s' "${@:3}"`, "install=false"},
		{`printf 'installed\n%.0s' "${@:4}"`, ""},
		{`printf 'installed\n%.0s' "${@:3}"; return 1`, ""},
	} {
		cmd := exec.Command(bash, "-e", "-c", "dpkg-query() { "+tc.query+"; }\n"+steps[i].Run)
		cmd.Env = append(os.Environ(), "GITHUB_OUTPUT=/dev/stdout")
		if out, err := cmd.CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != tc.want {
			t.Errorf("probe with %q: got %q, %v, want %q", tc.query, out, err, tc.want)
		}
	}
}

// Every setup-chrome step installs one fixed Chrome. A moving version
// (latest, the default, or a release channel) installs a new build under a
// new directory that lands on PATH, and Go's test cache keys each result on
// the variables a test read: a snapshot bump re-ran 175 of 403 packages on
// a main run that changed three files (2026-11-16). One value across the
// steps, so the browser suites test the Chrome the cached results saw.
func TestChromeIsPinned(t *testing.T) {
	entries, err := os.ReadDir(filepath.Join("..", "..", ".github", "workflows"))
	if err != nil {
		t.Fatal(err)
	}
	fixed := regexp.MustCompile(`^([0-9]+|[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+)$`)
	versions := map[string][]string{}
	steps := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".yml") {
			continue
		}
		var wf struct {
			Jobs map[string]struct {
				Steps []struct {
					Name string            `yaml:"name"`
					Uses string            `yaml:"uses"`
					With map[string]string `yaml:"with"`
				} `yaml:"steps"`
			} `yaml:"jobs"`
		}
		if err := yaml.Unmarshal([]byte(workflowSource(t, e.Name())), &wf); err != nil {
			t.Fatalf("parse %s: %v", e.Name(), err)
		}
		for _, job := range slices.Sorted(maps.Keys(wf.Jobs)) {
			for _, step := range wf.Jobs[job].Steps {
				if !strings.HasPrefix(step.Uses, "browser-actions/setup-chrome@") {
					continue
				}
				steps++
				at := e.Name() + ": " + job + ": " + step.Name
				v := step.With["chrome-version"]
				if !fixed.MatchString(v) {
					t.Errorf("%s installs chrome-version %q; pin a snapshot number or a four-part version, since a moving one changes PATH and empties the test cache", at, v)
				}
				versions[v] = append(versions[v], at)
			}
		}
	}
	if steps == 0 {
		t.Fatal("found no setup-chrome step; the parser or the workflows changed shape")
	}
	if len(versions) > 1 {
		t.Errorf("setup-chrome steps install different versions; bump them together: %v", versions)
	}
}

// A tag can be moved to other code after review; a commit SHA cannot. One
// SHA per action across the workflows, so a bump reaches every use.
func TestActionsArePinnedBySHA(t *testing.T) {
	entries, err := os.ReadDir(filepath.Join("..", "..", ".github", "workflows"))
	if err != nil {
		t.Fatal(err)
	}
	pinned := regexp.MustCompile(`^([^@\s]+)@([0-9a-f]{40})$`)
	version := regexp.MustCompile(`^#\s*v[0-9]`)
	shas := map[string]map[string][]string{}
	external := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".yml") {
			continue
		}
		var doc yaml.Node
		if err := yaml.Unmarshal([]byte(workflowSource(t, e.Name())), &doc); err != nil {
			t.Fatalf("parse %s: %v", e.Name(), err)
		}
		// Every mapping key named uses, at any depth: step-level actions and
		// job-level reusable workflows. A uses: inside a run script is a
		// scalar's text, not a key, so it is not read.
		var walk func(n *yaml.Node)
		walk = func(n *yaml.Node) {
			if n.Kind == yaml.MappingNode {
				for i := 0; i+1 < len(n.Content); i += 2 {
					k, v := n.Content[i], n.Content[i+1]
					if k.Value != "uses" {
						continue
					}
					at := e.Name() + ":" + strconv.Itoa(v.Line)
					if v.Kind != yaml.ScalarNode {
						t.Errorf("%s: uses is not a single value", at)
						continue
					}
					if strings.HasPrefix(v.Value, "./") {
						continue
					}
					external++
					p := pinned.FindStringSubmatch(v.Value)
					if p == nil {
						t.Errorf("%s uses %s; pin it by full commit SHA", at, v.Value)
						continue
					}
					if !version.MatchString(strings.TrimSpace(v.LineComment)) {
						t.Errorf("%s pins %s with no `# vN` comment naming its release", at, v.Value)
					}
					if shas[p[1]] == nil {
						shas[p[1]] = map[string][]string{}
					}
					shas[p[1]][p[2]] = append(shas[p[1]][p[2]], at)
				}
			}
			for _, c := range n.Content {
				walk(c)
			}
		}
		walk(&doc)
	}
	if external == 0 {
		t.Fatal("found no external uses: line; the parser or the workflows changed shape")
	}
	for _, action := range slices.Sorted(maps.Keys(shas)) {
		if len(shas[action]) > 1 {
			t.Errorf("%s is pinned at %d SHAs; bump every use together: %v", action, len(shas[action]), shas[action])
		}
	}
}

//gofastr:test-reads scripts/required-checks-live.sh
func TestLiveRequiredChecksMatchTheList(t *testing.T) {
	t.Parallel()
	requireReleaseGateTools(t)
	for name, tc := range map[string]struct {
		live, token, api string
		pass             bool
		want             []string
	}{
		"the same names":         {live: "lint (blocking)\nsandbox · linux (blocking)\n", pass: true, want: []string{"requires the 2 checks"}},
		"one GitHub lacks":       {live: "lint (blocking)\n", want: []string{"does not require: sandbox · linux (blocking)"}},
		"one the list lacks":     {live: "lint (blocking)\nsandbox · linux (blocking)\nold (blocking)\n", want: []string{"not in the list: old (blocking)"}},
		"main requires nothing":  {want: []string{"does not require: lint (blocking)", "does not require: sandbox · linux (blocking)"}},
		"gh has no login":        {token: "exit 1", pass: true, want: []string{"skipped"}},
		"GitHub does not answer": {api: "echo 'HTTP 502' >&2; exit 1", want: []string{"could not read"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			writeFixture(t, filepath.Join(dir, "list.txt"), "# a comment\n\nlint (blocking)\n  sandbox · linux (blocking)\n")
			writeFixture(t, filepath.Join(dir, "live.txt"), tc.live)
			gh := filepath.Join(dir, "gh")
			writeFixture(t, gh, "#!/bin/bash\ncase \"$1 $2\" in\n\"auth token\") "+orTrue(tc.token)+" ;;\n"+
				"\"api repos/o/r/branches/main\") "+orTrue(tc.api)+"; cat '"+dir+"/live.txt' ;;\n*) echo \"unexpected gh $*\" >&2; exit 9 ;;\nesac\n")
			if err := os.Chmod(gh, 0o755); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("bash", filepath.Join("..", "..", "scripts", "required-checks-live.sh"), "o/r", filepath.Join(dir, "list.txt"))
			cmd.Env = append(os.Environ(), "GH_BIN="+gh)
			out, err := cmd.CombinedOutput()
			if (err == nil) != tc.pass {
				t.Errorf("err = %v, want pass %v\n%s", err, tc.pass, out)
			}
			for _, want := range tc.want {
				if !strings.Contains(string(out), want) {
					t.Errorf("output lacks %q:\n%s", want, out)
				}
			}
		})
	}
}

func orTrue(cmd string) string {
	if cmd == "" {
		return "true"
	}
	return cmd
}
