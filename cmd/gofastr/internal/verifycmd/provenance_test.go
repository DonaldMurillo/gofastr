package verifycmd

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/codegen"
)

func TestScanProvenanceNormalizesRoot(t *testing.T) {
	root := t.TempDir()
	stamped, err := codegen.Stamp("app.go", "package app\n", codegen.Marker{Generator: "app", Kind: codegen.KindScaffold, Version: "v0.92.0"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, ".app"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, directory := range []string{root, filepath.Join(root, ".app")} {
		if err := os.WriteFile(filepath.Join(directory, "app.go"), []byte(stamped), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(root)
	for _, spelling := range []string{".", "./", ".app/"} {
		entries, err := ScanProvenance(spelling)
		if err != nil || len(entries) != 1 || entries[0].Path != "app.go" || entries[0].Edited {
			t.Errorf("root=%q entries=%v err=%v", spelling, entries, err)
		}
	}
}

func TestReportProvenance(t *testing.T) {
	dir := t.TempDir()
	write := func(rel, content string, m codegen.Marker) {
		t.Helper()
		stamped, err := codegen.Stamp(rel, content, m)
		if err != nil {
			t.Fatal(err)
		}
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(stamped), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("app.go", "package main\n", codegen.Marker{Generator: "app", Kind: codegen.KindScaffold, Version: "v0.92.0"})
	write("ui/a_style.gen.go", "package ui\n", codegen.Marker{Generator: "styles", Kind: codegen.KindDerived})
	write("testdata/skip.go", "package skip\n", codegen.Marker{Generator: "app", Kind: codegen.KindScaffold})
	for _, rel := range []string{"app.go", "ui/a_style.gen.go"} {
		f, err := os.OpenFile(filepath.Join(dir, rel), os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString("// edit\n"); err != nil {
			t.Fatal(err)
		}
		f.Close()
	}
	var notes, warns []string
	reportProvenance(dir,
		func(f string, a ...any) { notes = append(notes, strings.TrimSpace(fmt.Sprintf(f, a...))) },
		func(f string, a ...any) { warns = append(warns, strings.TrimSpace(fmt.Sprintf(f, a...))) })
	if len(notes) != 1 || notes[0] != "Generated files: derived styles: 1, scaffold app v0.92.0: 1; 1 scaffold file(s) edited since, which is expected: they are yours" {
		t.Fatalf("notes = %q", notes)
	}
	if len(warns) != 1 || !strings.HasPrefix(warns[0], "ui/a_style.gen.go was edited since `gofastr generate styles`") {
		t.Fatalf("warns = %q", warns)
	}
}

// A marked file over provenanceMaxBytes is left out of the scan; one at the limit is read.
func TestScanProvenanceSkipsFilesOverTheSizeLimit(t *testing.T) {
	root := t.TempDir()
	m := codegen.Marker{Generator: "app", Kind: codegen.KindDerived, Version: "v0.92.0"}
	for name, size := range map[string]int{"at.go": provenanceMaxBytes, "over.go": provenanceMaxBytes + 1} {
		stamped, err := codegen.Stamp(name, "package app\n", m)
		if err != nil {
			t.Fatal(err)
		}
		pad := size - len(stamped)
		if pad < 1 {
			t.Fatalf("premise: the stamped file is already %d bytes", len(stamped))
		}
		body := stamped + "//" + strings.Repeat("x", pad-3) + "\n"
		if len(body) != size {
			t.Fatalf("premise: %s is %d bytes, want %d", name, len(body), size)
		}
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	found, err := ScanProvenance(root)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range found {
		got = append(got, e.Path)
	}
	if len(got) != 1 || got[0] != "at.go" {
		t.Errorf("scanned %v, want only at.go: a file over %d bytes is skipped", got, provenanceMaxBytes)
	}
}
