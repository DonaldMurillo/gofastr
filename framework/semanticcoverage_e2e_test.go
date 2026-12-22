package framework

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"

	uiapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
	_ "github.com/DonaldMurillo/gofastr/framework/contracts/analyzers"
	"github.com/DonaldMurillo/gofastr/framework/semcov"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

// The producer (RecordSemanticCoverage → semcov → the manifest file) and
// the consumer (the testing analyzers) are tested separately everywhere
// else, and the analyzer suite reads a hand-written manifest string. That
// leaves the seam between them untested: if the written shape drifted
// from the parsed shape, both suites would still pass while the feature
// reported every route untested.
//
// This drives the whole loop: exercise some of the routes, flush the
// manifest the real code writes, and let the real analyzer read it.
func TestSemanticCoverageLoopFromRecordingToRule(t *testing.T) {
	// Recording starts from the manifest this names, else the checkout's,
	// where an earlier run may have covered what this test leaves out.
	dir := t.TempDir()
	t.Setenv("GOFASTR_SEMANTIC_COVERAGE_DIR", dir)
	const source = `package main

import (
	"net/http"

	uiapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/framework"
)

func build() *framework.App {
	app := framework.NewApp()
	app.Router().Get("/covered", http.HandlerFunc(nil))
	app.Router().Get("/never-tested", http.HandlerFunc(nil))
	uiapp.NewScreen("/reports/{id}", nil)
	uiapp.NewScreen("/files/{path...}", nil)
	uiapp.NewScreen("/teams/:id", nil)
	uiapp.NewScreen("/untested/{id}", nil)
	return app
}
`
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/app\n\ngo 1.26\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}

	// Record against a real app with the same routes, exercising all but
	// the ones named for it. A screen's pattern takes either spelling.
	site := uiapp.NewApp("loop")
	for _, pattern := range []string{"/reports/{id}", "/files/{path...}", "/teams/:id", "/untested/{id}"} {
		site.RegisterScreen(uiapp.NewScreen(pattern, covScreen{}), nil)
	}
	app := NewUIHostApp(uihost.New(site))
	app.Router().Get("/covered", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	app.Router().Get("/never-tested", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))

	semcov.Reset()
	t.Cleanup(semcov.Reset)
	t.Cleanup(clearCoverageObservers)
	app.installSemanticCoverage(func() {})

	for _, path := range []string{"/covered", "/reports/7", "/files/a/b", "/teams/7"} {
		rec := httptest.NewRecorder()
		app.Router().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s returned %d", path, rec.Code)
		}
	}
	if err := semcov.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}

	manifest := filepath.Join(dir, ".gofastr", "semantic-coverage.json")
	if _, err := os.Stat(manifest); err != nil {
		t.Fatalf("the manifest the analyzers read was not written: %v", err)
	}

	pass, err := contracts.NewPass(dir, contracts.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	report, err := contracts.Run(pass, contracts.RunOptions{Analyzers: []string{"testing"}})
	if err != nil {
		t.Fatal(err)
	}

	var untested []string
	sawNoManifest := false
	for _, d := range report.Diagnostics {
		switch d.RuleID {
		case contracts.RuleRouteNotExercised:
			untested = append(untested, d.Message)
		case contracts.RuleNoCoverageManifest:
			sawNoManifest = true
		}
	}
	if sawNoManifest {
		t.Error("a manifest was written but the analyzer reported none — producer and consumer disagree on the path")
	}
	slices.Sort(untested)
	if want := []string{
		"no recorded test request reached GET /never-tested",
		"no recorded test request reached GET /untested/{id}",
	}; !slices.Equal(untested, want) {
		t.Errorf("reported untested:\n got %q\nwant %q", untested, want)
	}
}
