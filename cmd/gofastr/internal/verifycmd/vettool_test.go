package verifycmd

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/project"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
)

// Under `go test`, runGoVet's os.Executable is this test binary, and
// TestMain (theme_edit_e2e_test.go) hands it to the analyzer driver when
// vet starts it as a vettool, so these tests drive the real path.

// writeVetApp writes a stdlib-only app module (no cmd/vettool) whose
// main calls the http.Get sugar, a clienttimeout finding, with marker
// on the line above the call.
func writeVetApp(t *testing.T, marker string) string {
	t.Helper()
	repoRoot, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	goVersion, err := clitest.RepoGoVersion(repoRoot)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	clitest.WriteTestFile(t, filepath.Join(dir, "go.mod"), "module example.com/app\n\ngo "+goVersion+"\n")
	clitest.WriteTestFile(t, filepath.Join(dir, "main.go"), `package main

import "net/http"

func main() {
	`+marker+`
	resp, err := http.Get("http://127.0.0.1:1/")
	if err == nil {
		resp.Body.Close()
	}
}
`)
	return dir
}

func TestVerifyVetsAppsWithSuite(t *testing.T) {
	out, _, ok := runGoVet(writeVetApp(t, ""), true)
	if ok {
		t.Fatalf("go vet passed on an app calling http.Get; the suite did not run:\n%s", out)
	}
	if !strings.Contains(out, "zero-timeout HTTP client: http.Get") {
		t.Fatalf("vet failed without the clienttimeout finding:\n%s", out)
	}
}

func TestVerifyVetHonoursAllowMarker(t *testing.T) {
	out, _, ok := runGoVet(writeVetApp(t, "//gofastr:allow(clienttimeout) probes a closed local port"), true)
	if !ok {
		t.Fatalf("an allow marker with a reason should silence the finding:\n%s", out)
	}
}

// -vettool replaces vet's default passes rather than adding to them, so
// the suite runs beside plain `go vet`, as CI runs them.
func TestVerifyVetKeepsDefaultPasses(t *testing.T) {
	dir := writeVetApp(t, "//gofastr:allow(clienttimeout) probes a closed local port")
	clitest.WriteTestFile(t, filepath.Join(dir, "printf.go"), `package main

import "fmt"

func greet() { fmt.Printf("%d\n", "not a number") }
`)
	out, _, ok := runGoVet(dir, true)
	if ok || !strings.Contains(out, "Printf format %d has arg") {
		t.Fatalf("vet's printf pass did not run beside the suite (ok=%v):\n%s", ok, out)
	}
}

func TestVerifyDisablesDuplicatePassesOnlyInSuiteStage(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a POSIX shell")
	}
	dir := writeVetApp(t, "")
	toolDir := t.TempDir()
	log := filepath.Join(toolDir, "calls")
	t.Setenv("GOFASTR_TEST_VET_CALLS", log)
	t.Setenv("PATH", toolDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := os.WriteFile(filepath.Join(toolDir, "go"), []byte(`#!/bin/sh
case "$1" in
  vet) printf '%s\n' "$*" >> "$GOFASTR_TEST_VET_CALLS" ;;
  env) printf '%s\n' go1.27.5 ;;
esac
`), 0o700); err != nil {
		t.Fatal(err)
	}
	out, _, ok := runGoVet(dir, true)
	if !ok {
		t.Fatalf("vet failed: %s", out)
	}
	body, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	calls := strings.Split(strings.TrimSpace(string(body)), "\n")
	if len(calls) != 2 || calls[0] != "vet ./..." ||
		!strings.Contains(calls[1], "-vettool=") ||
		!strings.HasSuffix(calls[1], " -hostport=false -waitgroup=false ./...") {
		t.Errorf("vet commands = %q, want plain vet followed by the suite with the two duplicate passes disabled", calls)
	}
}

// The cookie fix moves the closing brace, and the waiver behind it, below
// the client it covers, so only a second vet can see what the fix broke.
func TestVerifyFixFailsWhenTheFixedTreeFailsVet(t *testing.T) {
	const cookie = `package main

import "net/http"

func remember(w http.ResponseWriter, read func(*http.Client) string) {
	http.SetCookie(w, &http.Cookie{Name: "n", Value: read(&http.Client{})}) //gofastr:allow(clienttimeout) read sets its own deadline
}
`
	write := func() string {
		dir := writeVetApp(t, "//gofastr:allow(clienttimeout) probes a closed local port")
		clitest.WriteTestFile(t, filepath.Join(dir, "cookie.go"), cookie)
		return dir
	}
	text, code := captureVerifyBoth(t, []string{"--root", write(), "--fix"})
	if code != 1 || !strings.Contains(text, "1 fix was already written to cookie.go") {
		t.Errorf("exit = %d, want 1 and the rewritten file named:\n%s", code, text)
	}

	out, code := captureVerify(t, []string{"--root", write(), "--fix", "--json"})
	var doc struct {
		Passed  bool                        `json:"passed"`
		Fixed   []contracts.FixedDiagnostic `json:"fixed"`
		Notices []string                    `json:"notices"`
		Vet     contracts.VetResult         `json:"vet"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("stdout is not one JSON document: %v\n%s", err, out)
	}
	if code != 1 || doc.Passed || doc.Vet.Passed || !strings.Contains(doc.Vet.Output, "cookie.go") {
		t.Errorf("exit = %d, document %+v; want 1 and the vet failure in cookie.go", code, doc)
	}
	if len(doc.Fixed) != 1 || !strings.Contains(strings.Join(doc.Notices, "\n"), "cookie.go") {
		t.Errorf("fixed = %+v, notices = %q; want the fix that was written", doc.Fixed, doc.Notices)
	}
}

func TestSuiteSkipsNewerToolchain(t *testing.T) {
	for _, c := range []struct {
		module, built string
		skip          bool
	}{
		{"go1.28.0", "go1.27.2", true},
		{"go1.28rc1", "go1.27.2", true},
		{"go1.27.5", "go1.27.2", false},
		{"go1.26.1", "go1.27.2", false},
		{"", "go1.27.2", false},
		{"go1.28.0", "devel +abc", false},
	} {
		if got := suiteSkipReason(c.module, c.built) != ""; got != c.skip {
			t.Errorf("module %q built %q: skip=%v, want %v", c.module, c.built, got, c.skip)
		}
	}
}

// A tree that fails plain vet stops there: the suite pass would print
// the same type errors again.
func TestVerifyVetStopsAfterPlainVet(t *testing.T) {
	dir := writeVetApp(t, "")
	clitest.WriteTestFile(t, filepath.Join(dir, "broken.go"), "package main\n\nfunc broken() { undefinedName() }\n")
	out, _, ok := runGoVet(dir, true)
	if ok {
		t.Fatal("vet passed a tree that does not type-check")
	}
	if n := strings.Count(out, "undefined: undefinedName"); n != 1 {
		t.Fatalf("type error printed %d times, want 1:\n%s", n, out)
	}
}

// Only the framework's own tree builds ./cmd/vettool. An app that has
// a directory of that name (empty here, or a tool of its own) still
// meets the suite through this binary.
func TestAppVettoolDirGetsSuite(t *testing.T) {
	dir := writeVetApp(t, "")
	if err := os.MkdirAll(filepath.Join(dir, "cmd", "vettool"), 0o700); err != nil {
		t.Fatal(err)
	}
	out, _, ok := runGoVet(dir, true)
	if ok || !strings.Contains(out, "zero-timeout HTTP client: http.Get") {
		t.Fatalf("an app with a cmd/vettool dir skipped the suite (ok=%v):\n%s", ok, out)
	}
}

// In the framework's own tree a vettool that does not build fails the
// stage: passing on plain vet alone would skip every analyzer.
func TestBrokenRepoVettoolFails(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	goVersion, err := clitest.RepoGoVersion(repoRoot)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	clitest.WriteTestFile(t, filepath.Join(dir, "go.mod"), "module "+project.GofastrModule+"\n\ngo "+goVersion+"\n")
	// Type-checks, so plain vet passes; has no main, so go build fails.
	if err := os.MkdirAll(filepath.Join(dir, "cmd", "vettool"), 0o700); err != nil {
		t.Fatal(err)
	}
	clitest.WriteTestFile(t, filepath.Join(dir, "cmd", "vettool", "tool.go"), "package main\n\nfunc helper() {}\n")
	out, _, ok := runGoVet(dir, true)
	if ok || !strings.Contains(out, "./cmd/vettool does not build") {
		t.Fatalf("a framework tree with a broken vettool passed verify (ok=%v):\n%s", ok, out)
	}
	if !strings.Contains(out, "function main is undeclared") {
		t.Fatalf("repo vettool build diagnostic was discarded:\n%s", out)
	}
}

// An agent reading --json must learn the analyzers did not run, not
// just that vet passed.
func TestVerifyJSONSaysSuiteSkipped(t *testing.T) {
	old := cliGoVersion
	cliGoVersion = func() string { return "go1.20.0" }
	t.Cleanup(func() { cliGoVersion = old })
	out, _ := captureVerify(t, []string{"--root", writeVetApp(t, ""), "--json"})
	var doc struct {
		Vet struct {
			Passed       bool   `json:"passed"`
			SuiteSkipped string `json:"suiteSkipped"`
		} `json:"vet"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &doc); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, out)
	}
	if !doc.Vet.Passed || !strings.Contains(doc.Vet.SuiteSkipped, "go1.20.0") {
		t.Fatalf("vet = %+v, want passed with the skip reason naming go1.20.0", doc.Vet)
	}
}

// With no path to itself the CLI cannot be the vettool, and a verify
// that skipped the analyzer pass for that reason must not pass.
func TestVerifyFailsWithoutSelfPath(t *testing.T) {
	old := osExecutable
	osExecutable = func() (string, error) { return "", errors.New("no /proc") }
	t.Cleanup(func() { osExecutable = old })
	out, _ := captureVerify(t, []string{"--root", writeVetApp(t, ""), "--json"})
	var doc struct {
		Vet struct {
			Passed bool `json:"passed"`
		} `json:"vet"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &doc); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, out)
	}
	if doc.Vet.Passed {
		t.Fatalf("vet passed with the analyzer pass unable to start:\n%s", out)
	}
}

// Vet-shaped arguments alone do not hand the process to the analyzer
// driver: GOFASTR_VETTOOL must be 1 as well.
func TestVettoolHandoffNeedsTheEnv(t *testing.T) {
	origArgs := os.Args
	t.Cleanup(func() { os.Args = origArgs })
	for _, env := range []string{"", "0", "true"} {
		t.Setenv(vettoolEnv, env)
		os.Args = []string{"gofastr", "-V=full"}
		RunAsVettoolIfMarked()
	}
}

// An analyzer that looks for the framework's packages finds them in an app,
// whose module path is its own, and an allow marker there silences it.
func TestVerifyReportsRouteReadsInAnAppsLayout(t *testing.T) {
	repoRoot := clitest.RepoRootDir(t)
	goVersion, err := clitest.RepoGoVersion(repoRoot)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	clitest.WriteTestFile(t, filepath.Join(dir, "go.mod"), "module example.com/app\n\ngo "+goVersion+
		"\n\nrequire "+project.GofastrModule+" v0.0.0\n\nreplace "+project.GofastrModule+" => "+repoRoot+"\n")
	if err := clitest.CopyGoSum(repoRoot, dir); err != nil {
		t.Fatal(err)
	}
	clitest.WriteTestFile(t, filepath.Join(dir, "layout.go"), `package shell

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/render"
)

var _ = app.NewLayout("shell", app.LayoutSpec{}, func(ctx context.Context, l *app.LayoutTree) render.HTML {
	if m, ok := app.MatchFromContext(ctx); ok {
		_ = m.Path()
	}
	_, _ = app.MatchFromContext(ctx) //gofastr:allow(layoutfunc) for the log only
	return l.Primary()
})
`)
	t.Setenv("GOFLAGS", "-mod=mod")
	out, _, ok := runGoVet(dir, true)
	if ok || strings.Count(out, "layout build reads route state outside a RouteArea") != 2 {
		t.Fatalf("verify did not report both route reads in the layout build (ok=%v):\n%s", ok, out)
	}
}
