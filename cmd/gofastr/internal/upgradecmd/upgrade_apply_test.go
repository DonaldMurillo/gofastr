package upgradecmd

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/project"
	"github.com/DonaldMurillo/gofastr/internal/upgrade"
	"github.com/DonaldMurillo/gofastr/internal/upgrade/scan"
)

// #669 (Upgrade engine): --apply used to run `go get` on a downgrade
// anyway, and a report that still held breaking hits exited 0.

// stubRegistry replaces the embedded registry for one test: the release
// range v0.85.0→v0.86.0 holds exactly the given notes.
func stubRegistry(t *testing.T, notes ...*upgrade.Note) {
	t.Helper()
	old := loadRegistry
	loadRegistry = func() (*upgrade.Registry, error) {
		return &upgrade.Registry{
			Through:  "v0.86.0",
			Releases: []upgrade.Release{{Version: "v0.86.0", Title: "T", Notes: notes}},
		}, nil
	}
	t.Cleanup(func() { loadRegistry = old })
}

// downgradedApp is an app pinned NEWER than the target: --apply would
// run `go get ...@v0.85.0`.
func downgradedApp(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	clitest.WriteFileAll(t, dir+"/go.mod", "module app\n\ngo 1.27\n\nrequire "+project.GofastrModule+" v0.86.0\n")
	return dir
}

// --apply on a downgrade is refused unless --allow-downgrade says so:
// the report still prints, but no step runs and the exit is non-zero.
func TestUpgradeApplyRefusesDowngrade(t *testing.T) {
	stubRegistry(t)
	stubScan(t, func(string, []*upgrade.Note, upgrade.MarkerSinks) (*scan.Result, error) {
		return &scan.Result{TypeChecked: true}, nil
	})
	ran := false
	stubRunStep(t, func() error { ran = true; return nil })

	dir := downgradedApp(t)
	var out string
	code := -1
	out = clitest.CovT_capStdout(t, func() {
		code = clitest.CovT_capExit(t, func() { RunUpgrade([]string{dir, "--to", "v0.85.0", "--apply"}) })
	})
	if code != 2 {
		t.Fatalf("exit = %d, want 2 for an unallowed downgrade under --apply", code)
	}
	if ran {
		t.Error("a refused downgrade ran a step anyway")
	}
	if !strings.Contains(out, "--allow-downgrade") || !strings.Contains(out, "Downgrade refused") {
		t.Fatalf("refusal must name the flag:\n%s", out)
	}
}

// --allow-downgrade runs the steps.
func TestUpgradeApplyAllowDowngradeRunsSteps(t *testing.T) {
	stubRegistry(t)
	stubScan(t, func(string, []*upgrade.Note, upgrade.MarkerSinks) (*scan.Result, error) {
		return &scan.Result{TypeChecked: true}, nil
	})
	ran := 0
	stubRunStep(t, func() error { ran++; return nil })

	dir := downgradedApp(t)
	var out string
	code := -1
	out = clitest.CovT_capStdout(t, func() {
		code = clitest.CovT_capExit(t, func() { RunUpgrade([]string{dir, "--to", "v0.85.0", "--apply", "--allow-downgrade"}) })
	})
	// -1 is the capture helper's "no osExit": the CLI's success.
	if code != -1 {
		t.Fatalf("exit = %d, want success (out captured:\n%s)", code, out)
	}
	if !strings.Contains(out, "Upgraded") {
		t.Fatalf("allowed downgrade did not report completion:\n%s", out)
	}
}

// A report whose breaking notes still have hits exits 1, plan and apply
// alike: a script must not read unfinished migration work as success.
func TestUpgradeExitsNonZeroOnRemainingBreakingHits(t *testing.T) {
	note := &upgrade.Note{
		Change: "removed X", Breaking: true,
		Guidance: "Port to Y.",
		Find:     upgrade.Find{Uses: []upgrade.Symbol{{Pkg: "p", Name: "X"}}},
	}
	stubRegistry(t, note)
	stubScan(t, func(root string, notes []*upgrade.Note, sinks upgrade.MarkerSinks) (*scan.Result, error) {
		return &scan.Result{
			TypeChecked: true,
			Hits:        map[*upgrade.Note][]scan.Hit{note: {{File: "a.go", Line: 3, Why: "p.X"}}},
		}, nil
	})
	dir := downgradedApp(t)
	var out string
	code := -1
	out = clitest.CovT_capStdout(t, func() {
		code = clitest.CovT_capExit(t, func() { RunUpgrade([]string{dir, "--from", "v0.85.0", "--to", "v0.86.0"}) })
	})
	if code != 1 {
		t.Fatalf("exit = %d, want 1 with breaking hits outstanding (out:\n%s)", code, out)
	}
	if !strings.Contains(out, "breaking-change edit hits remain") {
		t.Fatalf("the non-zero exit must say why:\n%s", out)
	}
}

// The gate is the BREAKING notes: a run whose only hits sit on
// non-breaking notes exits 0.
func TestUpgradeExitsZeroWithoutBreakingHits(t *testing.T) {
	note := &upgrade.Note{
		Change:   "Y added",
		Guidance: "Optional.",
		Find:     upgrade.Find{Uses: []upgrade.Symbol{{Pkg: "p", Name: "X"}}},
	}
	stubRegistry(t, note)
	stubScan(t, func(root string, notes []*upgrade.Note, sinks upgrade.MarkerSinks) (*scan.Result, error) {
		return &scan.Result{
			TypeChecked: true,
			Hits:        map[*upgrade.Note][]scan.Hit{note: {{File: "a.go", Line: 3, Why: "p.X"}}},
		}, nil
	})
	dir := downgradedApp(t)
	code := clitest.CovT_capExit(t, func() {
		_ = clitest.CovT_capStdout(t, func() { RunUpgrade([]string{dir, "--from", "v0.85.0", "--to", "v0.86.0"}) })
	})
	if code != -1 {
		t.Fatalf("exit = %d, want no exit (0 for the CLI) with no breaking hit", code)
	}
}

// A hits: review note's hit may already be right (v0.97's well-known
// note names every framework.NewApp call), so it never clears: counting
// it made a finished port exit 1 on every run. Only edit hits count —
// a review note's hit read from a compile error is one, as the report
// files it.
func TestUpgradeReviewHitsLeaveExitZero(t *testing.T) {
	note := &upgrade.Note{
		Change: "default flipped", Breaking: true, Review: true,
		Guidance: "Check the call.",
		Find:     upgrade.Find{Uses: []upgrade.Symbol{{Pkg: "p", Name: "X"}}},
	}
	stubRegistry(t, note)
	hits := []scan.Hit{{File: "a.go", Line: 3, Why: "p.X"}}
	stubScan(t, func(root string, notes []*upgrade.Note, sinks upgrade.MarkerSinks) (*scan.Result, error) {
		return &scan.Result{TypeChecked: true, Hits: map[*upgrade.Note][]scan.Hit{note: hits}}, nil
	})
	dir := downgradedApp(t)
	run := func() int {
		return clitest.CovT_capExit(t, func() {
			_ = clitest.CovT_capStdout(t, func() { RunUpgrade([]string{dir, "--from", "v0.85.0", "--to", "v0.86.0"}) })
		})
	}
	if code := run(); code != -1 {
		t.Fatalf("exit = %d, want no exit with only review hits", code)
	}
	hits = []scan.Hit{{File: "a.go", Line: 3, Why: "p.X", Err: "undefined: p.X"}}
	if code := run(); code != 1 {
		t.Fatalf("exit = %d, want 1 for a review note's compile-error hit", code)
	}
}

// stubRunStep replaces the step runner for one test; fn replaces the
// whole exec (no command runs).
func stubRunStep(t *testing.T, fn func() error) {
	t.Helper()
	old := runStep
	runStep = func(name string, args []string, dir string) error {
		return fn()
	}
	t.Cleanup(func() { runStep = old })
}

func TestUpgradeDowngradeFromPastTheRegistryWarns(t *testing.T) {
	stubRegistry(t)
	stubScan(t, func(string, []*upgrade.Note, upgrade.MarkerSinks) (*scan.Result, error) {
		return &scan.Result{TypeChecked: true}, nil
	})
	dir := t.TempDir()
	clitest.WriteFileAll(t, dir+"/go.mod", "module app\n\ngo 1.27\n\nrequire "+project.GofastrModule+" v0.90.0\n")
	out := clitest.CovT_capStdout(t, func() {
		clitest.CovT_capExit(t, func() { RunUpgrade([]string{dir, "--to", "v0.85.0"}) })
	})
	if !strings.Contains(out, "registry is complete through v0.86.0") {
		t.Fatalf("a range reaching past the registry must say so:\n%s", out)
	}
}

// vendoredApp writes a module that vendors its dependencies: a go
// command run in it defaults to -mod=vendor.
func vendoredApp(t *testing.T, version string) string {
	t.Helper()
	dir := t.TempDir()
	clitest.WriteFileAll(t, filepath.Join(dir, "go.mod"), "module app\n\ngo 1.22\n\nrequire "+project.GofastrModule+" "+version+"\n")
	clitest.WriteFileAll(t, filepath.Join(dir, "vendor", "modules.txt"), "# "+project.GofastrModule+" "+version+"\n## explicit\n")
	return dir
}

// go get leaves vendor/ behind go.mod, and go build then refuses the
// mismatch, so a vendored app's plan re-vendors between tidy and build.
func TestUpgradePlanRevendorsVendoredApp(t *testing.T) {
	stubScan(t, func(string, []*upgrade.Note, upgrade.MarkerSinks) (*scan.Result, error) {
		return &scan.Result{TypeChecked: true}, nil
	})
	dir := vendoredApp(t, "v0.85.0")
	out := clitest.CovT_capStdout(t, func() { RunUpgrade([]string{dir, "--to", "v0.86.0"}) })
	tidy := strings.Index(out, "2. go mod tidy")
	vendor := strings.Index(out, "3. go mod vendor")
	build := strings.Index(out, "4. go build ")
	if tidy < 0 || vendor < tidy || build < vendor {
		t.Fatalf("a vendored app's plan must run go mod vendor after tidy and before build:\n%s", out)
	}
	if !strings.Contains(out, "6. go install") {
		t.Fatalf("the manual steps must number on from the plan:\n%s", out)
	}
	plain := applySteps(bumpedApp(t), "v0.86.0")
	for _, s := range plain {
		if strings.Join(s, " ") == "go mod vendor" {
			t.Fatalf("an app with no vendor/modules.txt must not vendor: %v", plain)
		}
	}
}

func TestUpgradeBuildStepLeavesNoBinary(t *testing.T) {
	dir := t.TempDir()
	clitest.WriteFileAll(t, filepath.Join(dir, "go.mod"), "module example.test/shop\n\ngo 1.24\n")
	mainFile := filepath.Join(dir, "main.go")
	clitest.WriteFileAll(t, mainFile, "package main\n\nfunc main() {}\n")
	build := func() error {
		t.Helper()
		for _, s := range applySteps(dir, "v0.86.0") {
			if s[1] == "build" {
				return runStep(s[0], s[1:], dir)
			}
		}
		t.Fatal("the upgrade steps have no go build")
		return nil
	}
	if err := build(); err != nil {
		t.Fatalf("build an app with one program: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != "go.mod" && e.Name() != "main.go" {
			t.Errorf("the build step left %s in the app", e.Name())
		}
	}
	clitest.WriteFileAll(t, mainFile, "package main\n\nfunc main() { notDefined() }\n")
	if err := build(); err == nil {
		t.Error("the build step passed an app that does not compile")
	}
}

// The newest release is resolved from inside a vendored module (the go
// command refuses -versions under -mod=vendor) and a prerelease newer
// than it is not picked, the way go get …@latest picks.
func TestResolveLatestVersionVendoredAndPrerelease(t *testing.T) {
	proxy := t.TempDir()
	at := filepath.Join(proxy, "github.com", "!donald!murillo", "gofastr", "@v")
	clitest.WriteFileAll(t, filepath.Join(at, "list"), "v0.95.0\nv0.96.0\nv0.97.0-rc.1\n")
	// The go command reads the required release's go.mod, and the newest
	// release's for retractions.
	for _, v := range []string{"v0.95.0", "v0.96.0"} {
		clitest.WriteFileAll(t, filepath.Join(at, v+".info"), `{"Version":"`+v+`","Time":"2026-10-30T00:00:00Z"}`)
		clitest.WriteFileAll(t, filepath.Join(at, v+".mod"), "module "+project.GofastrModule+"\n")
	}
	proxyPath := filepath.ToSlash(proxy)
	if !strings.HasPrefix(proxyPath, "/") {
		proxyPath = "/" + proxyPath
	}
	t.Setenv("GOPROXY", "file://"+proxyPath)
	t.Setenv("GOSUMDB", "off")
	// The fake v0.96.0 must never reach the shared module cache.
	t.Setenv("GOMODCACHE", t.TempDir())
	t.Setenv("GOFLAGS", "-modcacherw")
	t.Setenv("GOWORK", "off")
	t.Setenv("GOPRIVATE", "")
	t.Setenv("GONOPROXY", "")
	t.Setenv("GOTOOLCHAIN", "local")
	clitest.CovT_chdir(t, vendoredApp(t, "v0.95.0"))
	got, err := resolveLatestVersion()
	if err != nil {
		t.Fatalf("resolve the newest release in a vendored module: %v", err)
	}
	if got != "v0.96.0" {
		t.Fatalf("latest = %s, want v0.96.0 (the newest release, not the rc)", got)
	}
}

// A target with build metadata names the same release as go.mod: no
// downgrade warning.
func TestUpgradeSameReleaseWithBuildMetadata(t *testing.T) {
	dir := bumpedApp(t)
	out := clitest.CovT_capStdout(t, func() { RunUpgrade([]string{dir, "--to", "v0.86.0+build.1"}) })
	if !strings.Contains(out, "Already on the target release") || strings.Contains(out, "OLDER") {
		t.Fatalf("v0.86.0+build.1 is v0.86.0:\n%s", out)
	}
}

func TestParseUpgradeArgsForms(t *testing.T) {
	for _, args := range [][]string{{"--to", "v0.23.0"}, {"--to=v0.23.0"}} {
		opts, bad := parseUpgradeArgs(args)
		if bad != "" || opts.to != "v0.23.0" {
			t.Errorf("args %v: to=%q bad=%q", args, opts.to, bad)
		}
	}
	opts, bad := parseUpgradeArgs([]string{"./app", "--apply"})
	if bad != "" || opts.root != "./app" || !opts.apply {
		t.Errorf("got %+v bad=%q", opts, bad)
	}
	if _, bad := parseUpgradeArgs([]string{"--wat"}); bad != "--wat" {
		t.Errorf("unknown flag must be reported, got %q", bad)
	}
}

func TestParseUpgradeArgsFrom(t *testing.T) {
	for _, args := range [][]string{{"--from", "v0.85.0"}, {"--from=v0.85.0"}} {
		opts, bad := parseUpgradeArgs(args)
		if bad != "" || opts.from != "v0.85.0" {
			t.Errorf("args %v: from=%q bad=%q", args, opts.from, bad)
		}
	}
}

// bumpedApp writes an app whose go.mod already names v0.86.0: the user
// ran go get before gofastr upgrade.
func bumpedApp(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	clitest.WriteFileAll(t, filepath.Join(dir, "go.mod"), "module app\n\ngo 1.27\n\nrequire "+project.GofastrModule+" v0.86.0\n")
	return dir
}

func TestUpgradeBumpedGoModHintsFrom(t *testing.T) {
	dir := bumpedApp(t)
	out := clitest.CovT_capStdout(t, func() { RunUpgrade([]string{dir, "--to", "v0.86.0"}) })
	if !strings.Contains(out, "nothing to do") || !strings.Contains(out, "--from") {
		t.Fatalf("a bumped go.mod must point at --from:\n%s", out)
	}
}

func TestUpgradeFromOverridesGoMod(t *testing.T) {
	stubScan(t, func(string, []*upgrade.Note, upgrade.MarkerSinks) (*scan.Result, error) {
		return &scan.Result{TypeChecked: true}, nil
	})
	dir := bumpedApp(t)
	out := clitest.CovT_capStdout(t, func() { RunUpgrade([]string{dir, "--from", "v0.85.0", "--to", "v0.86.0"}) })
	if !strings.Contains(out, "Current: v0.85.0 (--from)") {
		t.Fatalf("--from must replace the go.mod version:\n%s", out)
	}
	if strings.Contains(out, "nothing to do") || !strings.Contains(out, "v0.86.0") {
		t.Fatalf("--from must report the v0.86.0 notes:\n%s", out)
	}
}

func TestUpgradeFromRejectsBadVersion(t *testing.T) {
	dir := bumpedApp(t)
	code := clitest.CovT_capExit(t, func() { RunUpgrade([]string{dir, "--from", "latest", "--to", "v0.86.0"}) })
	if code != 1 {
		t.Fatalf("exit = %d, want 1 for a non-semver --from", code)
	}
}

// stubScan replaces the engine entry for one test.
func stubScan(t *testing.T, fn func(root string, notes []*upgrade.Note, sinks upgrade.MarkerSinks) (*scan.Result, error)) {
	t.Helper()
	old := scanRun
	scanRun = fn
	t.Cleanup(func() { scanRun = old })
}

func oneRelease(notes ...*upgrade.Note) []upgrade.Release {
	return []upgrade.Release{{Version: "v0.23.0", Title: "Auth", Notes: notes}}
}

func TestUpgradeReportRendersHits(t *testing.T) {
	note := &upgrade.Note{
		Change: "theme.Default() is now adaptive", Breaking: true,
		Guidance: "Pass Overrides.",
		Find:     upgrade.Find{Uses: []upgrade.Symbol{{Pkg: "p", Name: "N"}}},
	}
	sinks := upgrade.MarkerSinks{AttrKeys: []string{"data-cui-comp"}}
	stubScan(t, func(root string, notes []*upgrade.Note, gotSinks upgrade.MarkerSinks) (*scan.Result, error) {
		if len(notes) != 1 || notes[0] != note {
			t.Errorf("engine must receive the in-range notes, got %d", len(notes))
		}
		if len(gotSinks.AttrKeys) != 1 || gotSinks.AttrKeys[0] != "data-cui-comp" {
			t.Errorf("engine must receive the registry's marker sinks, got %+v", gotSinks)
		}
		return &scan.Result{
			TypeChecked: true,
			Hits: map[*upgrade.Note][]scan.Hit{
				// Deliberately out of order: the renderer sorts.
				note: {
					{File: "web/b.go", Line: 7, Col: 4, Why: "why-b7"},
					{File: "web/b.go", Line: 3, Col: 1, Why: "why-b"},
					{File: "theme/theme.go", Line: 5, Col: 12, Why: "p.N"},
					{File: "gofastr.yml", Line: 9, Why: "config auth"}, // no column
				},
			},
		}, nil
	})
	report, _ := upgradeReport(t.TempDir(), oneRelease(note), sinks)
	for _, want := range []string{
		"v0.23.0: Auth",
		"! BREAKING: theme.Default() is now adaptive",
		"Pass Overrides.",
		"Edit these:",
		"theme/theme.go:5:12  p.N",
		"gofastr.yml:9  config auth",
	} {
		if !strings.Contains(report, want) {
			t.Errorf("report missing %q, got:\n%s", want, report)
		}
	}
	if strings.Index(report, "theme/theme.go") > strings.Index(report, "web/b.go") ||
		strings.Index(report, "web/b.go:3:1") > strings.Index(report, "web/b.go:7:4") {
		t.Errorf("hits must print in file and line order, got:\n%s", report)
	}
	if strings.Contains(report, "Compile errors") {
		t.Errorf("no Unexplained errors were reported, got:\n%s", report)
	}
}

// The report leads with the lines that must change, then the lines to
// look at, then the notes nothing in the project touched. A hit read
// from a compile error is an edit whatever its note says: the line no
// longer builds.
func TestUpgradeReportSplitsEditFromCheck(t *testing.T) {
	edit := &upgrade.Note{Change: "symbol removed", Breaking: true, Guidance: "g-edit"}
	review := &upgrade.Note{Change: "default flipped", Breaking: true, Review: true, Guidance: "g-review"}
	quiet := &upgrade.Note{Change: "nothing here", Breaking: true, Review: true, Guidance: "g-quiet"}
	stubScan(t, func(string, []*upgrade.Note, upgrade.MarkerSinks) (*scan.Result, error) {
		return &scan.Result{TypeChecked: true, Hits: map[*upgrade.Note][]scan.Hit{
			edit:   {{File: "a.go", Line: 1, Col: 1, Why: "uses x.Gone"}},
			review: {{File: "b.go", Line: 2, Col: 1, Why: "uses x.Flipped"}, {File: "c.go", Line: 3, Col: 1, Why: "uses x.Flipped", Err: "too many arguments"}},
		}}, nil
	})
	report, _ := upgradeReport(t.TempDir(), []upgrade.Release{
		{Version: "v0.22.0", Title: "Old", Notes: []*upgrade.Note{review}},
		{Version: "v0.23.0", Title: "Auth", Notes: []*upgrade.Note{edit, quiet}},
	}, upgrade.MarkerSinks{})
	order := []string{
		"Edit these",
		"v0.22.0: Old", "default flipped", "c.go:3:1", "too many arguments",
		"v0.23.0: Auth", "symbol removed", "a.go:1:1",
		"Check these",
		"v0.22.0: Old", "default flipped", "b.go:2:1",
		"Nothing found for these",
		"v0.23.0: Auth", "nothing here", "g-quiet",
	}
	rest := report
	for _, want := range order {
		i := strings.Index(rest, want)
		if i < 0 {
			t.Fatalf("report missing %q after the previous lines, got:\n%s", want, report)
		}
		rest = rest[i+len(want):]
	}
	if strings.Count(report, "b.go:2:1") != 1 || strings.Count(report, "c.go:3:1") != 1 {
		t.Errorf("each hit prints once, got:\n%s", report)
	}
	// A note prints once per section holding its hits, and under
	// "Nothing found" only when it has none.
	for change, want := range map[string]int{"symbol removed": 1, "default flipped": 2, "nothing here": 1} {
		if got := strings.Count(report, change); got != want {
			t.Errorf("%q prints %d times, want %d, got:\n%s", change, got, want, report)
		}
	}
}

func TestUpgradeReportCapsHitsAtTwenty(t *testing.T) {
	note := &upgrade.Note{Change: "c", Breaking: true, Guidance: "g"}
	const total = 25
	var hits []scan.Hit
	for i := range total {
		hits = append(hits, scan.Hit{File: fmt.Sprintf("f%02d.go", i+1), Line: 1, Col: 1, Why: "w"})
	}
	stubScan(t, func(root string, notes []*upgrade.Note, sinks upgrade.MarkerSinks) (*scan.Result, error) {
		return &scan.Result{TypeChecked: true, Hits: map[*upgrade.Note][]scan.Hit{note: hits}}, nil
	})
	report, _ := upgradeReport(t.TempDir(), oneRelease(note), upgrade.MarkerSinks{})
	rendered := strings.Count(report, ":1:1  w")
	if rendered != maxNoteHits {
		t.Errorf("rendered %d hit lines, want the cap of %d", rendered, maxNoteHits)
	}
	if !strings.Contains(report, "… and 5 more") {
		t.Errorf("capped hits must end with a count line, got:\n%s", report)
	}
}

func TestUpgradeReportListsUnexplained(t *testing.T) {
	note := &upgrade.Note{Change: "c", Breaking: true, Guidance: "g"}
	const total = 22
	var unexplained []scan.Hit
	for i := range total {
		unexplained = append(unexplained, scan.Hit{
			File: fmt.Sprintf("e%02d.go", i+1), Line: 2, Col: 3,
			Why: fmt.Sprintf("undefined: ui.SiteHeader%d", i+1),
		})
	}
	stubScan(t, func(root string, notes []*upgrade.Note, sinks upgrade.MarkerSinks) (*scan.Result, error) {
		return &scan.Result{TypeChecked: true, Unexplained: unexplained}, nil
	})
	report, _ := upgradeReport(t.TempDir(), oneRelease(note), upgrade.MarkerSinks{})
	if !strings.Contains(report, "Compile errors no note explains:") {
		t.Errorf("report missing the unexplained block, got:\n%s", report)
	}
	if !strings.Contains(report, "e01.go:2:3  undefined: ui.SiteHeader1") {
		t.Errorf("report missing the first unexplained error, got:\n%s", report)
	}
	rendered := strings.Count(report, "undefined: ui.SiteHeader")
	if rendered != maxNoteHits {
		t.Errorf("rendered %d unexplained errors, want the cap of %d", rendered, maxNoteHits)
	}
	if !strings.Contains(report, "… and 2 more") {
		t.Errorf("capped errors must end with a count line, got:\n%s", report)
	}
}

func TestUpgradeReportListsUnscanned(t *testing.T) {
	note := &upgrade.Note{Change: "c", Breaking: true, Guidance: "g"}
	var unscanned []string
	for i := range maxNoteHits + 3 {
		unscanned = append(unscanned, fmt.Sprintf("x%02d.go (no satisfiable build configuration)", i+1))
	}
	stubScan(t, func(root string, notes []*upgrade.Note, sinks upgrade.MarkerSinks) (*scan.Result, error) {
		return &scan.Result{TypeChecked: true, Unscanned: unscanned}, nil
	})
	report, _ := upgradeReport(t.TempDir(), oneRelease(note), upgrade.MarkerSinks{})
	head, _, _ := strings.Cut(report, "v0.23.0")
	if !strings.Contains(head, "NOTE: 23 files could not be scanned") {
		t.Errorf("the unscanned NOTE must lead the report, got:\n%s", report)
	}
	if !strings.Contains(head, "  x01.go (no satisfiable build configuration)\n") {
		t.Errorf("report missing the first unscanned file, got:\n%s", report)
	}
	if got := strings.Count(report, "(no satisfiable build configuration)"); got != maxNoteHits {
		t.Errorf("rendered %d unscanned files, want the cap of %d", got, maxNoteHits)
	}
	if !strings.Contains(head, "  … and 3 more\n") {
		t.Errorf("capped files must end with a count line, got:\n%s", report)
	}
}

func TestUpgradeReportPositionlessError(t *testing.T) {
	note := &upgrade.Note{Change: "c", Breaking: true, Guidance: "g"}
	stubScan(t, func(root string, notes []*upgrade.Note, sinks upgrade.MarkerSinks) (*scan.Result, error) {
		return &scan.Result{Unexplained: []scan.Hit{{Why: "go: inconsistent vendoring\n\tsee go help vendor"}}}, nil
	})
	report, _ := upgradeReport(t.TempDir(), oneRelease(note), upgrade.MarkerSinks{})
	if !strings.Contains(report, "  (no position)  go: inconsistent vendoring\n      \tsee go help vendor\n") {
		t.Errorf("positionless error must render with no position and indented continuation lines, got:\n%s", report)
	}
}

func TestUpgradeReportShowsCompileError(t *testing.T) {
	note := &upgrade.Note{Change: "c", Breaking: true, Guidance: "g"}
	stubScan(t, func(root string, notes []*upgrade.Note, sinks upgrade.MarkerSinks) (*scan.Result, error) {
		return &scan.Result{Hits: map[*upgrade.Note][]scan.Hit{note: {
			{File: "a.go", Line: 3, Col: 5, Why: "field x.Config.Public", Err: "unknown field Public in struct literal"},
			{File: "b.go", Line: 7, Col: 2, Why: "x.Config"},
		}}}, nil
	})
	report, _ := upgradeReport(t.TempDir(), oneRelease(note), upgrade.MarkerSinks{})
	if !strings.Contains(report, "a.go:3:5  field x.Config.Public\n          compile error: unknown field Public in struct literal\n") {
		t.Errorf("a hit read from a compile error must show the error under it, got:\n%s", report)
	}
	if strings.Count(report, "compile error:") != 1 {
		t.Errorf("a typed hit must not carry a compile-error line, got:\n%s", report)
	}
}

func TestUpgradeReportNotesBrokenTypeCheck(t *testing.T) {
	note := &upgrade.Note{Change: "c", Breaking: true, Guidance: "g"}
	var broken []string
	for i := range 7 {
		broken = append(broken, fmt.Sprintf("example.com/app/p%d", i+1))
	}
	stubScan(t, func(root string, notes []*upgrade.Note, sinks upgrade.MarkerSinks) (*scan.Result, error) {
		return &scan.Result{Broken: broken}, nil
	})
	report, _ := upgradeReport(t.TempDir(), oneRelease(note), upgrade.MarkerSinks{})
	if !strings.Contains(report, "did not type-check") {
		t.Errorf("report missing the not-type-checked NOTE, got:\n%s", report)
	}
	if !strings.Contains(report, "example.com/app/p5") {
		t.Errorf("NOTE must name the first five broken packages, got:\n%s", report)
	}
	if strings.Contains(report, "example.com/app/p6") || strings.Contains(report, "example.com/app/p7,") {
		t.Errorf("NOTE must cap at five packages, got:\n%s", report)
	}
	if !strings.Contains(report, "and 2 more") {
		t.Errorf("NOTE must count the packages past the cap, got:\n%s", report)
	}
	if i := strings.Index(report, "NOTE: the app did not type-check"); i > strings.Index(report, "v0.23.0") {
		t.Errorf("the NOTE must print before the notes, got:\n%s", report)
	}
}

func TestUpgradeReportScansErrorShowsNotes(t *testing.T) {
	notes := []*upgrade.Note{
		{Change: "first change", Breaking: true, Guidance: "first guidance"},
		{Change: "second change", Breaking: true, Guidance: "second guidance"},
	}
	stubScan(t, func(root string, notes []*upgrade.Note, sinks upgrade.MarkerSinks) (*scan.Result, error) {
		return nil, fmt.Errorf("no go.mod at or above %s", root)
	})
	report, _ := upgradeReport(t.TempDir(), oneRelease(notes...), upgrade.MarkerSinks{})
	for _, want := range []string{
		"NOTE: could not scan this project",
		"no go.mod at or above",
		"! BREAKING: first change",
		"first guidance",
		"! BREAKING: second change",
		"second guidance",
	} {
		if !strings.Contains(report, want) {
			t.Errorf("engine failure must not cost guidance: missing %q, got:\n%s", want, report)
		}
	}
	if strings.Contains(report, "Edit these") || strings.Contains(report, "Check these") {
		t.Errorf("a failed scan renders no hit sections, got:\n%s", report)
	}
}

func TestUpgradeReportEmptyRangeSkipsScan(t *testing.T) {
	stubScan(t, func(root string, notes []*upgrade.Note, sinks upgrade.MarkerSinks) (*scan.Result, error) {
		t.Error("no notes in range: the engine must not run")
		return nil, nil
	})
	report, _ := upgradeReport(t.TempDir(), nil, upgrade.MarkerSinks{})
	want := "No migration notes between these versions: the mechanical steps below are all there is.\n"
	if report != want {
		t.Errorf("got:\n%s\nwant:\n%s", report, want)
	}
}

// A go.mod version is project data: one carrying terminal escapes is
// refused, never printed raw.
func TestUpgradeRefusesEscapeInGoModVersion(t *testing.T) {
	dir := t.TempDir()
	clitest.WriteFileAll(t, filepath.Join(dir, "go.mod"), "module app\n\ngo 1.27\n\nrequire "+project.GofastrModule+" v0.80.0\x1b]0;PWNED\a\x1b[2J\n")
	var code int
	out := clitest.CovT_capStdout(t, func() {
		code = clitest.CovT_capExit(t, func() { RunUpgrade([]string{dir, "--to", "v0.86.0"}) })
	})
	if strings.ContainsRune(out, 0x1b) || strings.ContainsRune(out, '\a') {
		t.Errorf("the go.mod version reached the terminal raw:\n%q", out)
	}
	if code != 1 {
		t.Errorf("exit = %d, want 1 for a go.mod version that is not vX.Y.Z", code)
	}
}

// Hit text comes from the project (gofastr.yml keys, file names,
// compile errors): control and bidi runes never reach the terminal.
func TestUpgradeReportScrubsHitText(t *testing.T) {
	note := &upgrade.Note{Change: "c", Breaking: true, Guidance: "g"}
	stubScan(t, func(string, []*upgrade.Note, upgrade.MarkerSinks) (*scan.Result, error) {
		return &scan.Result{
			Hits: map[*upgrade.Note][]scan.Hit{note: {
				{File: "gofastr.yml", Line: 2, Why: "config auth\u202Eevil\u009B2J", Err: "bad\x1b[2Jthing"},
			}},
			Unexplained: []scan.Hit{{File: "x\u009B.go", Line: 1, Why: "err\x1b]0;T\a"}},
			Unscanned:   []string{"y\u202E.go"},
			Broken:      []string{"pkg\x1b[2J"},
		}, nil
	})
	report, _ := upgradeReport(t.TempDir(), oneRelease(note), upgrade.MarkerSinks{})
	for _, r := range []rune{0x1b, '\a', 0x202E, 0x9B} {
		if strings.ContainsRune(report, r) {
			t.Errorf("report carries raw %U:\n%q", r, report)
		}
	}
	if !strings.Contains(report, "gofastr.yml:2  config authevil2J") {
		t.Errorf("scrubbed hit text missing, got:\n%s", report)
	}
}

// TestUpgradeValueFlagRefusesNextFlag: `--to --apply` took "--apply" as
// the target version and dropped the apply.
func TestUpgradeValueFlagRefusesNextFlag(t *testing.T) {
	for _, args := range [][]string{{"--to", "--apply"}, {"--from", "--to=v1.0.0"}, {"--to"}} {
		opts, _ := parseUpgradeArgs(args)
		if opts.missingValue != args[0] {
			t.Errorf("%q: missingValue = %q, want %q", args, opts.missingValue, args[0])
		}
	}
}

// An empty --to or --from fell back to the default target or version.
func TestUpgradeEmptyValueRefused(t *testing.T) {
	for _, args := range [][]string{{"--to", ""}, {"--to="}, {"--from", ""}, {"--from="}} {
		opts, bad := parseUpgradeArgs(args)
		want := args[0]
		if i := strings.IndexByte(want, '='); i >= 0 {
			want = want[:i]
		}
		if bad != "" || opts.missingValue != want {
			t.Errorf("%q: missingValue = %q, bad = %q, want missing %q", args, opts.missingValue, bad, want)
		}
	}
}

// The first argument error is the one reported: `--to --bogus` named
// --bogus and hid the missing version.
func TestUpgradeFirstArgErrorWins(t *testing.T) {
	if opts, bad := parseUpgradeArgs([]string{"--to", "--bogus"}); bad != "" || opts.missingValue != "--to" {
		t.Errorf("--to --bogus: missing = %q, bad = %q, want missing --to", opts.missingValue, bad)
	}
	if opts, bad := parseUpgradeArgs([]string{"--bogus", "--to"}); bad != "--bogus" || opts.missingValue != "" {
		t.Errorf("--bogus --to: missing = %q, bad = %q, want bad --bogus", opts.missingValue, bad)
	}
}
