package stability

import (
	"errors"
	"os/exec"
	"strings"
	"testing"
)

// TestClassifyRequiresSegmentBoundary pins that a manifest rule matches
// only at a path-segment boundary. Classify accepts a rule when
// strings.HasPrefix(rel, r.prefix) is true, with no boundary check, so a
// new top-level tree whose name merely STARTS with a classified prefix —
// cmdline under cmd, frameworks under framework, corev9 under core —
// inherits that tier and the coverage gate never fires. That contradicts
// the manifest's own contract (stability.go: "a newly added top-level
// tree fails the gate until it is classified on purpose") and fails the
// gate open: the honest signal for adding a tree silently disappears
// exactly when the new tree looks most like an existing one.
func TestClassifyRequiresSegmentBoundary(t *testing.T) {
	siblings := []string{
		"cmdline",    // shares prefix with {"cmd", Provisional}
		"kiln2",      // shares prefix with {"kiln", Experimental}
		"corev9",     // shares prefix with {"core", Provisional}
		"frameworks", // shares prefix with {"framework", Provisional}
		"sqlite3",    // shares prefix with {"sqlite", Provisional}
		"batteries",  // shares prefix with {"battery", Provisional}
	}
	for _, rel := range siblings {
		if tier, ok := Classify(ModulePath + "/" + rel); ok {
			t.Errorf("Classify(%q) = %q by prefix match; a sibling-named top-level tree must stay unclassified until the manifest names it", rel, tier)
		}
	}
	// Boundary control: the same prefixes must keep classifying real
	// subtrees and their exact roots, so the fix is a boundary check, not
	// a weaker prefix table.
	for _, rel := range []string{"cmd", "cmd/gofastr", "framework/crud", "kiln", "core"} {
		if _, ok := Classify(ModulePath + "/" + rel); !ok {
			t.Errorf("Classify(%q) = false; segment-boundary paths must still match their rule", rel)
		}
	}
}

// goStderr returns what a failed go command wrote to stderr. Output()
// keeps it on the error, and a failure that says only "exit status 1"
// is a failure nobody can act on from a CI log.
func goStderr(err error) string {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return strings.TrimSpace(string(ee.Stderr))
	}
	return ""
}

// modulePackages returns every package in the module via `go list ./...`.
//
// The `go list` runs from the MODULE ROOT, not from this package's
// directory. `go test` sets the working directory to the package under
// test, so a bare `go list ./...` here would enumerate exactly one package
// — stability itself — and TestEveryPackageIsClassified would pass no
// matter how many unclassified trees the module grew.
func modulePackages(t *testing.T) []string {
	t.Helper()
	rootOut, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}").Output()
	if err != nil {
		t.Fatalf("go list -m: %v\n%s", err, goStderr(err))
	}
	root := strings.TrimSpace(string(rootOut))
	if root == "" {
		t.Fatal("go list -m returned no module directory")
	}
	cmd := exec.Command("go", "list", "./...")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list ./... in %s: %v\n%s", root, err, goStderr(err))
	}
	var pkgs []string
	for line := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			pkgs = append(pkgs, line)
		}
	}
	if len(pkgs) == 0 {
		t.Fatal("go list returned no packages")
	}
	return pkgs
}

// TestEveryPackageIsClassified fails when any package in the module has no
// tier. Adding a package under a new top-level tree therefore breaks the build
// until it is classified on purpose in manifest — the enforcement half of the
// support policy in docs/public-api.md.
func TestEveryPackageIsClassified(t *testing.T) {
	var unclassified []string
	for _, pkg := range modulePackages(t) {
		if _, ok := Classify(pkg); !ok {
			unclassified = append(unclassified, pkg)
		}
	}
	if len(unclassified) > 0 {
		t.Fatalf("packages missing a stability tier — add each to the manifest in stability.go:\n  %s",
			strings.Join(unclassified, "\n  "))
	}
}

// TestGateSeesWholeModule pins the breadth of the enumeration, not its
// contents. TestEveryPackageIsClassified was vacuous for its whole life
// because `go list ./...` inherited the package's own directory and
// returned exactly one package; the gate ran, reported green, and would
// have missed an entire unclassified top-level tree. A count assertion is
// the only thing that catches that class of regression, since a gate over
// one package looks identical to a gate over all of them.
func TestGateSeesWholeModule(t *testing.T) {
	const floor = 50 // the module had 219 packages when this was written
	if got := len(modulePackages(t)); got < floor {
		t.Fatalf("modulePackages returned %d packages, want >= %d — the enumeration is scoped too narrowly and every gate built on it is vacuous", got, floor)
	}
}

// TestNoStableBeforeV1 pins the invariant that the pre-v1 tree freezes nothing.
// When the v1 freeze begins, delete this test in the same change that marks the
// first package Stable, and record the decision in the commit message.
func TestNoStableBeforeV1(t *testing.T) {
	for _, r := range manifest {
		if r.tier == Stable {
			t.Errorf("package prefix %q is marked Stable before v1.0.0; the freeze is an explicit release act — see docs/public-api.md", r.prefix)
		}
	}
}

func TestClassifyLongestPrefixWins(t *testing.T) {
	cases := []struct {
		path string
		want Tier
	}{
		{ModulePath + "/framework/crud", Provisional},
		{ModulePath + "/framework/experimental/apiversions", Experimental},
		{ModulePath + "/kiln/journal", Experimental},
		{ModulePath + "/battery/ai/chatgpt", Experimental},
		{ModulePath + "/battery/desktop", Experimental},
		{ModulePath + "/battery/rtc", Experimental},
		{ModulePath + "/battery/service", Experimental},
		{ModulePath + "/battery/telemetry", Experimental},
		{ModulePath + "/sqlite/guard", Experimental},
		{ModulePath + "/sqlite/stdlib", Provisional},
		{ModulePath + "/battery/auth", Provisional},
		{ModulePath + "/examples/site", Excluded},
		{ModulePath + "/sqlite/stdlib", Provisional},
		{ModulePath + "/primitives", Provisional},
		{ModulePath + "/cmd/primitives/importcheck", Provisional},
		{ModulePath + "/cmd/gofastr", Provisional},
		{ModulePath, Internal},
	}
	for _, c := range cases {
		got, ok := Classify(c.path)
		if !ok {
			t.Errorf("%s: not classified", c.path)
			continue
		}
		if got != c.want {
			t.Errorf("%s: got %s, want %s", c.path, got, c.want)
		}
	}
}

func TestClassifyInternalAlwaysWins(t *testing.T) {
	for _, p := range []string{
		ModulePath + "/internal/foo",
		ModulePath + "/framework/internal/bar",
		ModulePath + "/core-ui/widget/internal",
	} {
		got, ok := Classify(p)
		if !ok || got != Internal {
			t.Errorf("%s: got (%s, %v), want (internal, true)", p, got, ok)
		}
	}
}

// goStderr is what turns "exit status 1" into a reason: both branches
// have a case, so removing either would show here rather than in a CI
// log that says nothing.
func TestGoStderrReportsWhatTheCommandWrote(t *testing.T) {
	_, err := exec.Command("sh", "-c", "echo '  it broke  ' >&2; exit 1").Output()
	if err == nil {
		t.Fatal("the command was meant to fail")
	}
	if got := goStderr(err); got != "it broke" {
		t.Fatalf("goStderr(ExitError) = %q, want the trimmed stderr", got)
	}
	if got := goStderr(errors.New("not an exit error")); got != "" {
		t.Fatalf("goStderr(plain error) = %q, want empty", got)
	}
}
