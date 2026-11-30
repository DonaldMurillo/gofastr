package scan

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/upgrade"
)

// Broken names each package once, its test variant folded in, sorted.
func TestBrokenListsEachPackageOnceSorted(t *testing.T) {
	app := map[string]string{"main.go": plainMain()}
	for _, p := range []string{"f", "c", "a", "e", "b", "d"} {
		app[p+"/"+p+".go"] = "package " + p + "\n\nvar _ = missing\n"
		app[p+"/"+p+"_test.go"] = "package " + p + "\n\nimport \"testing\"\n\nfunc TestX(t *testing.T) {}\n"
	}
	res := mustRun(t, newWorkspace(t, defaultKit, app), &upgrade.Note{Find: upgrade.Find{Uses: []upgrade.Symbol{siteHeaderSym}}})
	var want []string
	for _, p := range []string{"a", "b", "c", "d", "e", "f"} {
		want = append(want, "example.com/app/"+p)
	}
	if !slices.Equal(res.Broken, want) {
		t.Fatalf("Broken = %v, want %v", res.Broken, want)
	}
}

// Unexplained is sorted although the type checker reports package-level
// errors before function bodies.
func TestUnexplainedIsSorted(t *testing.T) {
	app := map[string]string{
		"main.go": "package main\n\nfunc main() { _ = missingInBody }\n\nvar _ = missingAtTop\n",
		"z.go":    "package main\n\nvar _ = missingInZ\n",
	}
	res := mustRun(t, newWorkspace(t, defaultKit, app), &upgrade.Note{Find: upgrade.Find{Uses: []upgrade.Symbol{siteHeaderSym}}})
	got := hitStrs(res.Unexplained)
	want := []string{
		"main.go:3:19 undefined: missingInBody",
		"main.go:5:9 undefined: missingAtTop",
		"z.go:3:9 undefined: missingInZ",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("Unexplained = %q, want %q", got, want)
	}
}

// Unscanned is sorted whatever order the matchers met its files in.
func TestUnscannedIsSorted(t *testing.T) {
	root := newWorkspace(t, defaultKit, map[string]string{
		"main.go":  plainMain(),
		"z/go.mod": "module\n",
	})
	file, err := os.OpenFile(filepath.Join(root, "a.css"), os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(8<<20 + 1); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	n := &upgrade.Note{Find: upgrade.Find{
		CSS:   upgrade.CSSMatch{Classes: []string{"retired"}},
		GoMod: &upgrade.GoModMatch{GoBelow: "1.27"},
	}}
	res := mustRun(t, root, n)
	if len(res.Unscanned) < 2 || !slices.IsSorted(res.Unscanned) || !strings.HasPrefix(res.Unscanned[0], "a.css (") {
		t.Fatalf("Unscanned = %q, want a.css then z/go.mod", res.Unscanned)
	}
}

// Two identical hits on one position are one.
func TestHitsDedupeByPositionAndMatch(t *testing.T) {
	e := &engine{hits: map[*upgrade.Note][]Hit{}, broken: map[string]bool{}}
	n := &upgrade.Note{}
	e.add(n, Hit{File: "a.go", Line: 2, Col: 1, Why: "x", Err: "second"})
	e.add(n, Hit{File: "a.go", Line: 1, Col: 1, Why: "x"})
	e.add(n, Hit{File: "a.go", Line: 2, Col: 1, Why: "x", Err: "first"})
	got := e.result().Hits[n]
	if len(got) != 2 || got[0].Line != 1 || got[1].Err != "first" {
		t.Fatalf("hits = %+v, want line 1 then one line-2 hit carrying the first error", got)
	}
}

// The non-Go walk skips vendored, generated and build-output trees.
func TestFileWalkSkipsBuildTrees(t *testing.T) {
	css := ".ui-button {\n\tcolor: red;\n}\n"
	files := map[string]string{"static/app.css": css}
	for _, dir := range []string{"vendor", "node_modules", "dist", "bin", "build", "tmp", "testdata"} {
		files[dir+"/app.css"] = css
	}
	n := &upgrade.Note{Find: upgrade.Find{
		CSS:  upgrade.CSSMatch{Classes: []string{"ui-button"}},
		Text: []upgrade.TextMatch{{Glob: "**/*.txt", Match: regexp.MustCompile("x")}},
	}}
	res := mustRun(t, cssWorkspace(t, files), n)
	wantHits(t, res, n, hitAt(css, "ui-button {", "static/app.css", "css .ui-button"))
}
