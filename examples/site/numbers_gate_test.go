package main

// Gate for the home page's "Numbers you can check" strip. The measured
// values (runtime size, doc count, contract rule count) are computed from the
// same embedded sources the site serves, so they can't drift; this file
// sanity-checks them and pins the 0 npm packages claim.

import (
	"bytes"
	"compress/gzip"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
)

func TestNumbersStripRendersMeasuredValues(t *testing.T) {
	t.Parallel()
	section := string(numbersSection())

	gz := measuredRuntimeGz()
	if !strings.Contains(section, gz) {
		t.Errorf("strip does not render the measured runtime size %q", gz)
	}
	kb, err := strconv.ParseFloat(strings.TrimSuffix(gz, " KB"), 64)
	if err != nil {
		t.Fatalf("measured runtime size %q is not a KB value: %v", gz, err)
	}
	// A sanity band, not the budget: core-ui/runtime/budget_test.go
	// holds the kernel to its byte line (coreGoalGZ). This only proves
	// the strip measured the kernel and not a whole bundle or nothing.
	// The band was raised 14 → 20 KB on 2026-09-26 (spike/layout-parts,
	// parallel part requests replacing the stream reader): the kernel
	// budget lines moved with measured numbers, and the band follows
	// the measured artifact, not the other way round.
	if kb < 5 || kb > 20 {
		t.Errorf("measured runtime gzip = %.1f KB — outside the plausible 5–20 KB band; the kernel budget lives in core-ui/runtime/budget_test.go", kb)
	}

	count := embeddedDocCount()
	if !strings.Contains(section, count) {
		t.Errorf("strip does not render the embedded doc count %q", count)
	}
	if n, err := strconv.Atoi(count); err != nil || n < 50 {
		t.Errorf("embedded doc count %q — want a number ≥ 50", count)
	}
}

func TestNumbersStripContractRuleCount(t *testing.T) {
	t.Parallel()
	section := string(numbersSection())
	got := strconv.Itoa(len(contracts.AllRules()))
	if !strings.Contains(section, got) {
		t.Errorf("strip does not render the live contract rule count %q", got)
	}
	if len(contracts.AllRules()) < 50 {
		t.Errorf("contract rule count = %d — expected at least 50 rules", len(contracts.AllRules()))
	}
}

func skipZeroNpmDir(root, path, name string) bool {
	switch name {
	case ".git", "dist", "node_modules":
		return true
	}
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	switch filepath.ToSlash(rel) {
	case ".claude/worktrees",
		"worktrees",
		"benchmarks/compare/apps/nextjs",
		"benchmarks/compare/full-ui/apps/htmx",
		"benchmarks/compare/full-ui/apps/nextjs",
		"benchmarks/compare/full-ui/apps/astro",
		"benchmarks/compare/db-ssr/apps/nextjs",
		"benchmarks/compare/db-ssr/apps/astro",
		"benchmarks/compare/harness/browser":
		return true
	}
	return false
}

//gofastr:test-reads package.json
func TestNumbersStripZeroNpmPackages(t *testing.T) {
	t.Parallel()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if skipZeroNpmDir(root, path, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Name() == "package.json" {
			found = append(found, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(found) > 0 {
		t.Fatalf("the home page claims 0 npm packages, but the repo contains: %v", found)
	}
	for _, tc := range []struct {
		rel  string
		want bool
	}{
		{".claude/worktrees", true},
		{"worktrees", true},
		{".claude/skills", false},
		{"examples/site", false},
	} {
		p := filepath.Join(root, filepath.FromSlash(tc.rel))
		if got := skipZeroNpmDir(root, p, filepath.Base(p)); got != tc.want {
			t.Errorf("skipZeroNpmDir(%q) = %v; want %v", tc.rel, got, tc.want)
		}
	}
}

// The site and the size gate must measure the same way, or the page
// publishes a friendlier number than the one CI enforces.
//
// They diverged once: budget_test.go moved to DefaultCompression when the
// gate was corrected to the level browsers actually receive, while this page
// stayed on BestCompression and kept publishing the smaller figure. Comparing
// the rendered string against a fresh DefaultCompression measurement pins the
// two together, so the next level change has to move both.
func TestStripMeasuresAtTheGatesLevel(t *testing.T) {
	t.Parallel()
	src, err := runtime.RuntimeJS()
	if err != nil {
		t.Fatalf("RuntimeJS: %v", err)
	}
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, gzip.DefaultCompression)
	if err != nil {
		t.Fatalf("gzip writer: %v", err)
	}
	if _, err := zw.Write([]byte(src)); err != nil {
		t.Fatalf("gzip write: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}

	// Compare BYTES, not the rendered string: 12287 (BestCompression) and
	// 12317 (DefaultCompression) both render as "12.0 KB", so a string
	// comparison here would pass at either level and gate nothing.
	if got := runtimeGzBytes(); got != buf.Len() {
		t.Errorf("the strip measures %d gzip bytes but DefaultCompression is %d — "+
			"the page and core-ui/runtime's budget gate are measuring at different levels",
			got, buf.Len())
	}
}
