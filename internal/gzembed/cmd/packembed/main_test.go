package main

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/gzembed"
)

func TestPackTarGZDeterministicRoundTrip(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("alpha"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sub", "b.txt"), []byte("beta"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := run("out.tar.gz", []string{"sub/*.txt", "a.txt"}); err != nil {
		t.Fatalf("run tar.gz: %v", err)
	}
	first, err := os.ReadFile("out.tar.gz")
	if err != nil {
		t.Fatal(err)
	}
	if err := run("out.tar.gz", []string{"a.txt", "sub/*.txt"}); err != nil {
		t.Fatalf("second run tar.gz: %v", err)
	}
	second, err := os.ReadFile("out.tar.gz")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, second) {
		t.Fatal("packembed tar.gz output is not deterministic across input order")
	}
	tfs := &gzembed.TarFS{Data: first}
	if got := tfs.MustString("a.txt"); got != "alpha" {
		t.Fatalf("a.txt = %q, want alpha", got)
	}
	if got := tfs.MustString("sub/b.txt"); got != "beta" {
		t.Fatalf("sub/b.txt = %q, want beta", got)
	}
}

func TestPackGzipRoundTripAndErrors(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.WriteFile(filepath.Join(dir, "one.js"), []byte("console.log(1)"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := run("one.js.gz", []string{"one.js"}); err != nil {
		t.Fatalf("run gz: %v", err)
	}
	gz, err := os.ReadFile("one.js.gz")
	if err != nil {
		t.Fatal(err)
	}
	if got := gzembed.String(gz); got != "console.log(1)" {
		t.Fatalf("gz = %q, want console.log(1)", got)
	}
	if err := run("missing.tar.gz", []string{"*.nope"}); err == nil {
		t.Fatal("expected error for unmatched pattern")
	}
	if err := run("../escape.gz", []string{"one.js"}); err == nil {
		t.Fatal("expected error for escaping output path")
	}
}

func TestCleanRelRejectsEscapesAndDot(t *testing.T) {
	bad := []string{"", ".", "./", "..", "../out.gz", "/abs.gz"}
	if runtime.GOOS == "windows" {
		bad = append(bad, `\foo`, `C:foo`, `C:\foo`)
	}
	for _, p := range bad {
		if _, err := cleanRel(p); err == nil {
			t.Errorf("cleanRel(%q) succeeded, want error", p)
		}
	}
	if got, err := cleanRel("sub/file.txt"); err != nil || got != "sub/file.txt" {
		t.Errorf("cleanRel(sub/file.txt) = %q, %v", got, err)
	}
}

func TestExpandPatternsSkipsAndRejectsDirectories(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("alpha"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := expandPatterns([]string{"*"})
	if err != nil {
		t.Fatalf("expandPatterns(*) returned error: %v", err)
	}
	if !slices.Equal(got, []string{"a.txt"}) {
		t.Fatalf("expandPatterns(*) = %v, want [a.txt]", got)
	}
	if _, err := expandPatterns([]string{"sub"}); err == nil {
		t.Fatal("expandPatterns([sub]) succeeded for directory-only pattern")
	}
}
