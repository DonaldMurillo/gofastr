package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/coverageroot"
	"github.com/DonaldMurillo/gofastr/internal/testscope"
	"github.com/DonaldMurillo/gofastr/internal/treetest"
)

// fixture is a tiny module with the import shapes the tool must read:
//
//	a            leaf, embeds assets/data.txt
//	b  → a       plus b/testdata/fixture.txt
//	c            leaf
//	d            no imports; d_test.go (package d_test) imports c
//	e            no imports; e_test.go (package e) imports b
//	f            isolated, imports nothing, imported by nothing
var fixture = map[string]string{
	"go.mod":                 "module example.com/m\n\ngo 1.22\n",
	"README.md":              "docs\n",
	"scripts/run.sh":         "echo hi\n",
	"a/a.go":                 "package a\n\nimport _ \"embed\"\n\n//go:embed assets/data.txt\nvar Data string\n\nfunc A() int { return 1 }\n",
	"a/assets/data.txt":      "payload\n",
	"b/b.go":                 "package b\n\nimport \"example.com/m/a\"\n\nfunc B() int { return a.A() + 1 }\n",
	"b/testdata/fixture.txt": "fixture\n",
	"c/c.go":                 "package c\n\nfunc C() int { return 3 }\n",
	"d/d.go":                 "package d\n\nfunc D() int { return 4 }\n",
	"d/d_test.go":            "package d_test\n\nimport (\n\t\"testing\"\n\n\t\"example.com/m/c\"\n)\n\nfunc TestD(t *testing.T) { _ = c.C() }\n",
	"e/e.go":                 "package e\n\nfunc E() int { return 5 }\n",
	"e/e_test.go":            "package e\n\nimport (\n\t\"testing\"\n\n\t\"example.com/m/b\"\n)\n\nfunc TestE(t *testing.T) { _ = b.B() }\n",
	"f/f.go":                 "package f\n\nfunc F() int { return 6 }\n",
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// newRepo writes the fixture module into a fresh git repository with one
// commit on main and returns its root. GOWORK is disabled so the repo's
// own workspace, if any, cannot leak into the fixture's go list, and the
// variables affected reads in place of flags are cleared, so the CI job's
// own selection (GOFASTR_TEST_ALL=1 on main, a base SHA on pull requests)
// does not steer a subprocess of the built binary.
func newRepo(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range fixture {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GOWORK", "off")
	t.Setenv("GOFLAGS", "")
	for _, k := range []string{"GOFASTR_TEST_ALL", "GOFASTR_AFFECTED_BASE", "GOFASTR_AFFECTED_DIFF_BASE"} {
		t.Setenv(k, "")
	}
	git(t, root, "init", "-q", "-b", "main")
	git(t, root, "add", ".")
	git(t, root, "commit", "-q", "-m", "base")
	return root
}

func compute(o options) ([]string, []string, error) {
	selected, changed, err := selectPackages(o)
	return spell(o, selected), changed, err
}

func run(t *testing.T, o options) []string {
	t.Helper()
	if o.format == "" {
		o.format = "import"
	}
	if o.stderr == nil {
		o.stderr = &bytes.Buffer{}
	}
	got, _, err := compute(o)
	if err != nil {
		t.Fatalf("compute: %v", err)
	}
	for i, p := range got {
		got[i] = strings.TrimPrefix(p, "example.com/m/")
	}
	return got
}

func want(t *testing.T, got []string, want ...string) {
	t.Helper()
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("affected = %v, want %v", got, want)
	}
}

func TestFilesMapToImportClosure(t *testing.T) {
	root := newRepo(t)
	cases := []struct {
		name  string
		files []string
		want  []string
	}{
		{"leaf package", []string{"c/c.go"}, []string{"c", "d"}},
		{"importer chain", []string{"a/a.go"}, []string{"a", "b", "e"}},
		{"test-only edit does not fan out", []string{"a/a_test.go"}, []string{"a"}},
		{"test-only edit on intermediate pkg does not fan out", []string{"b/b_test.go"}, []string{"b"}},
		{"prod and test edit together still fans out", []string{"a/a.go", "a/a_test.go"}, []string{"a", "b", "e"}},
		{"embedded asset below the package", []string{"a/assets/data.txt"}, []string{"a", "b", "e"}},
		{"testdata below the package", []string{"b/testdata/fixture.txt"}, []string{"b", "e"}},
		{"external test import", []string{"d/d_test.go"}, []string{"d"}},
		{"isolated package", []string{"f/f.go"}, []string{"f"}},
		{"file under no package", []string{"README.md", "scripts/run.sh"}, nil},
		{"several files union", []string{"c/c.go", "f/f.go"}, []string{"c", "d", "f"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			want(t, run(t, options{root: root, files: tc.files}), tc.want...)
		})
	}
}

// A test that runs one of the module's commands (go run <module>/cmd/x)
// depends on that command's source and everything it imports, with no
// import edge for go list to report.
func TestGoRunOfACommandIsATestEdge(t *testing.T) {
	root := newRepo(t)
	extra := map[string]string{
		"g/main.go":   "package main\n\nimport \"example.com/m/c\"\n\nfunc main() { _ = c.C() }\n",
		"h/h.go":      "package h\n",
		"h/h_test.go": "package h\n\nimport (\n\t\"os/exec\"\n\t\"testing\"\n)\n\nfunc TestH(t *testing.T) { _ = exec.Command(\"go\", \"run\", \"example.com/m/g\") }\n",
	}
	for name, body := range extra {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want(t, run(t, options{root: root, files: []string{"g/main.go"}}), "g", "h")
	want(t, run(t, options{root: root, files: []string{"c/c.go"}}), "c", "d", "g", "h")
	// A non-main package named in a string is not a run: e names b only
	// through its import, and a library path in a string adds nothing.
	want(t, run(t, options{root: root, files: []string{"f/f.go"}}), "f")
}

// A package that embeds a nested package's files depends on them with no
// import edge: cmd/gofastr embeds the app spec's packages/ trees, each
// its own package, and a template edit selected neither the generator
// nor the gates that go run it.
func TestEmbeddedNestedPackageSelectsTheEmbedder(t *testing.T) {
	root := newRepo(t)
	treetest.Write(t, root, map[string]string{
		"g/main.go":       "package main\n\nimport \"embed\"\n\n//go:embed all:tpl\nvar tpl embed.FS\n\nfunc main() { _ = tpl }\n",
		"g/tpl/tpl.go":    "package tpl\n",
		"g/tpl/style.css": "a{}\n",
		"h/h.go":          "package h\n",
		"h/h_test.go":     "package h\n\nimport (\n\t\"os/exec\"\n\t\"testing\"\n)\n\nfunc TestH(t *testing.T) { _ = exec.Command(\"go\", \"run\", \"example.com/m/g\") }\n",
	})
	want(t, run(t, options{root: root, files: []string{"g/tpl/style.css"}}), "g", "g/tpl", "h")
	want(t, run(t, options{root: root, files: []string{"g/tpl/tpl.go"}}), "g", "g/tpl", "h")
	// go list's EmbedFiles names only what exists; a deleted template
	// still changes what g ships.
	if err := os.Remove(filepath.Join(root, "g", "tpl", "style.css")); err != nil {
		t.Fatal(err)
	}
	want(t, run(t, options{root: root, files: []string{"g/tpl/style.css"}}), "g", "g/tpl", "h")
}

// A gate that walks the repo reads files no import edge reaches.
// internal/chromedptest's launch-allowance gate reads every _test.go, and
// a hand-booted Chrome added elsewhere never selected it (#536).
func TestDeclaredTestReadsSelectThePackage(t *testing.T) {
	root := newRepo(t)
	treetest.Write(t, root, map[string]string{
		"w/w.go": "package w\n",
		"w/w_test.go": "package w\n\n// The gate walks the repo.\n//\n//gofastr:test-reads *_test.go package.json\n" +
			"//gofastr:test-reads c/ docs/**/*.md /ROOT.md notes/*/\n\nimport \"testing\"\n\nfunc TestW(t *testing.T) {}\n",
		"x/x.go":      "package x\n",
		"x/x_test.go": "package x\n\n// Mentions //gofastr:test-reads *.go in prose only.\n\nimport \"testing\"\n\nfunc TestX(t *testing.T) {}\n",
	})
	cases := []struct {
		name  string
		files []string
		want  []string
	}{
		{"base name anywhere", []string{"d/d_test.go"}, []string{"d", "w"}},
		{"base name at the root", []string{"package.json"}, []string{"w"}},
		{"directory prefix", []string{"c/c.go"}, []string{"c", "d", "w"}},
		{"double star spans directories", []string{"docs/a/b/guide.md"}, []string{"w"}},
		{"double star spans none", []string{"docs/guide.md"}, []string{"w"}},
		{"star stays in one segment", []string{"docs/guide.txt", "f/f.go"}, []string{"f"}},
		{"prose mention declares nothing", []string{"scripts/gen.go"}, nil},
		{"leading slash anchors at the root", []string{"ROOT.md"}, []string{"w"}},
		{"anchored name is not a base name", []string{"docs/a/ROOT.txt", "notes/ROOT.md"}, nil},
		{"directory prefix with a glob", []string{"notes/2026/a.txt"}, []string{"w"}},
		{"glob prefix needs its segment", []string{"notes/a.txt"}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			want(t, run(t, options{root: root, files: tc.files}), tc.want...)
		})
	}
}

// core-ui/runtime's registry gates read the source of every package that
// imports core-ui/registry; a list of directories would miss the next one.
func TestTestReadsImportersOfAPackage(t *testing.T) {
	root := newRepo(t)
	treetest.Write(t, root, map[string]string{
		"r/r.go":      "package r\n",
		"r/r_test.go": "package r\n\n//gofastr:test-reads importers:example.com/m/a\n\nimport \"testing\"\n\nfunc TestR(t *testing.T) {}\n",
		"s/s.go":      "package s\n\nimport \"example.com/m/b\"\n\nvar S = b.B()\n",
	})
	// b imports a directly; s reaches a only through b.
	want(t, run(t, options{root: root, files: []string{"b/testdata/fixture.txt"}}), "b", "e", "r", "s")
	want(t, run(t, options{root: root, files: []string{"s/s.go"}}), "s")
	want(t, run(t, options{root: root, files: []string{"c/c.go"}}), "c", "d")

	// A nested module is outside go list ./..., so only the file's text
	// says it imports a.
	treetest.Write(t, root, map[string]string{
		"nested/go.mod": "module example.com/nested\n\ngo 1.22\n",
		"nested/n.go":   "package n\n\nimport \"example.com/m/a\"\n\nvar N = a.A()\n",
	})
	want(t, run(t, options{root: root, files: []string{"nested/n.go"}}), "r")

	// The registry gates read every .go file whatever the build; an
	// import behind a constraint still makes v's assets their input.
	treetest.Write(t, root, map[string]string{
		"v/v.go":       "package v\n",
		"v/v_never.go": "//go:build never\n\npackage v\n\nimport \"example.com/m/a\"\n\nvar V = a.A()\n",
		"v/v.js":       "x\n",
	})
	want(t, run(t, options{root: root, files: []string{"v/v.js"}}), "r", "v")
}

// The working tree no longer shows an import a deleted file, or a file
// that dropped it, had at the base; the gate's input still changed.
func TestTestReadsImportersSeesTheBase(t *testing.T) {
	root := newRepo(t)
	treetest.Write(t, root, map[string]string{
		"r/r.go":      "package r\n",
		"r/r_test.go": "package r\n\n//gofastr:test-reads importers:example.com/m/a\n\nimport \"testing\"\n\nfunc TestR(t *testing.T) {}\n",
		"q/q.go":      "package q\n\nimport \"example.com/m/a\"\n\nvar Q = a.A()\n",
		"q/keep.go":   "package q\n",
		"u/u.go":      "package u\n\nimport \"example.com/m/a\"\n\nvar U = a.A()\n",
	})
	git(t, root, "add", ".")
	git(t, root, "commit", "-q", "-m", "importers")
	git(t, root, "checkout", "-q", "-b", "feature")
	if err := os.Remove(filepath.Join(root, "q", "q.go")); err != nil {
		t.Fatal(err)
	}
	treetest.Write(t, root, map[string]string{"u/u.go": "package u\n\nvar U = 1\n"})
	want(t, run(t, options{root: root, base: "main"}), "q", "r", "u")
}

// A fixture line inside a raw string is data, not a directive.
func TestTestReadsInARawStringIsData(t *testing.T) {
	root := newRepo(t)
	treetest.Write(t, root, map[string]string{
		"w/w.go":      "package w\n",
		"w/w_test.go": "package w\n\nimport \"testing\"\n\nconst fixture = `\n//gofastr:test-reads\n//gofastr:test-reads *.md\n`\n\nfunc TestW(t *testing.T) { _ = fixture }\n",
	})
	want(t, run(t, options{root: root, files: []string{"README.md"}}))
}

// A directive that can never match reads as coverage while selecting
// nothing, so it is an error.
func TestUnmatchableTestReadsIsAnError(t *testing.T) {
	for _, tc := range []struct{ directive, want string }{
		{"//gofastr:test-reads", "names no pattern"},
		{"//gofastr:test-reads importers:", "names no import path"},
		{"//gofastr:test-reads ./README.md", "repo-relative"},
		{"//gofastr:test-reads ../x.go", "repo-relative"},
		{"//gofastr:test-reads docs/../x.go", "repo-relative"},
		{"//gofastr:test-reads /", "names no path"},
		{"//gofastr:test-reads*.md", "space before its patterns"},
	} {
		t.Run(tc.directive, func(t *testing.T) {
			root := newRepo(t)
			treetest.Write(t, root, map[string]string{
				"w/w.go":      "package w\n",
				"w/w_test.go": "package w\n\n" + tc.directive + "\n\nimport \"testing\"\n\nfunc TestW(t *testing.T) {}\n",
			})
			_, _, err := compute(options{root: root, files: []string{"f/f.go"}, format: "import", stderr: &bytes.Buffer{}})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("compute error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestModuleFilesWidenToEverything(t *testing.T) {
	root := newRepo(t)
	all := []string{"a", "b", "c", "d", "e", "f"}
	for _, f := range []string{"go.mod", "go.sum", "cmd/affected/main.go", "scripts/coverage-floors.sh", floorTable} {
		t.Run(f, func(t *testing.T) {
			var errb bytes.Buffer
			want(t, run(t, options{root: root, files: []string{f}, stderr: &errb}), all...)
			if !strings.Contains(errb.String(), "testing everything") {
				t.Fatalf("stderr should say why: %q", errb.String())
			}
		})
	}
	t.Run("caller trigger", func(t *testing.T) {
		o := options{root: root, files: []string{"scripts/run.sh"}, allIfChanged: []string{"scripts/"}}
		want(t, run(t, o), all...)
	})
	t.Run("caller trigger is a prefix, not a substring", func(t *testing.T) {
		o := options{root: root, files: []string{"b/testdata/fixture.txt"}, allIfChanged: []string{"testdata/"}}
		want(t, run(t, o), "b", "e")
	})
	t.Run("-all", func(t *testing.T) {
		want(t, run(t, options{root: root, files: []string{"README.md"}, all: true}), all...)
	})
}

func TestFloorTableRowsSelectTheirPackages(t *testing.T) {
	root := newRepo(t)
	write := func(body string) {
		t.Helper()
		table := filepath.Join(root, filepath.FromSlash(floorTable))
		if err := os.MkdirAll(filepath.Dir(table), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(table, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("# floors\n./c/ 90.0\n./f/ 90.0\n")
	want(t, run(t, options{root: root, base: "main"}), "c", "f")
	git(t, root, "add", ".")
	git(t, root, "commit", "-q", "-m", "floors")
	git(t, root, "checkout", "-q", "-b", "feature")
	for _, tc := range []struct {
		name, table string
		want        []string
	}{
		{"a raised row selects its package and not its importers", "# floors\n./c/ 91.0\n./f/ 90.0\n", []string{"c"}},
		{"a new row", "# floors\n./c/ 90.0\n./e/ 80.0\n./f/ 90.0\n", []string{"e"}},
		{"a dropped row", "# floors\n./c/ 90.0\n", []string{"f"}},
		{"a bucket row", "# floors\n./c/ 90.0\n./f/ 90.0\n./f/ 50.0 match:/x\n", []string{"f"}},
		{"a comment", "# other words\n\n./f/ 90.0\n./c/  90.0\n", nil},
		{"a row of no package", "# floors\n./c/ 90.0\n./f/ 90.0\n./gone/ 1.0\n", nil},
	} {
		write(tc.table)
		if got := run(t, options{root: root, base: "main"}); !slices.Equal(got, tc.want) {
			t.Errorf("%s: affected = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestExcludeAndDirFormat(t *testing.T) {
	root := newRepo(t)
	o := options{root: root, files: []string{"a/a.go"}, exclude: regexp.MustCompile(`/e$`)}
	want(t, run(t, o), "a", "b")

	o = options{root: root, files: []string{"c/c.go"}, format: "dir"}
	want(t, run(t, o), "./c", "./d")

	o = options{root: root, files: []string{"a/a.go"}, match: regexp.MustCompile(`/(a|e)$`)}
	want(t, run(t, o), "a", "e")
}

// The module root is a package too; -format dir spells it "." the way
// scripts/red-tests.sh does, never "./.".
func TestDirFormatSpellsRootAsDot(t *testing.T) {
	root := newRepo(t)
	if err := os.WriteFile(filepath.Join(root, "m.go"), []byte("package m\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	want(t, run(t, options{root: root, files: []string{"m.go"}, format: "dir"}), ".")
}

// The git path: modified, staged, untracked and deleted files all count,
// and the base is the merge base with main, not main's tip.
func TestGitChangeSet(t *testing.T) {
	root := newRepo(t)
	git(t, root, "checkout", "-q", "-b", "feature")

	t.Run("clean tree on the base is empty", func(t *testing.T) {
		want(t, run(t, options{root: root, base: "main"}))
	})

	write := func(rel, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, rel), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("c/c.go", "package c\n\nfunc C() int { return 30 }\n") // unstaged
	write("f/new.go", "package f\n")                             // untracked
	if err := os.Remove(filepath.Join(root, "a", "assets", "data.txt")); err != nil {
		t.Fatal(err)
	}
	git(t, root, "add", "a") // staged deletion (a's embed now fails to compile; -e keeps it listed)
	want(t, run(t, options{root: root, base: "main"}), "a", "b", "c", "d", "e", "f")

	// reset --hard, not checkout: the deletion is staged, and checkout
	// would restore the working tree from that index.
	git(t, root, "reset", "-q", "--hard")
	if err := os.Remove(filepath.Join(root, "f", "new.go")); err != nil {
		t.Fatal(err)
	}

	t.Run("merge base, not the tip of main", func(t *testing.T) {
		// A commit on main after the branch point must not count.
		git(t, root, "checkout", "-q", "main")
		write("f/f.go", "package f\n\nfunc F() int { return 60 }\n")
		git(t, root, "commit", "-q", "-am", "main moves")
		git(t, root, "checkout", "-q", "feature")
		write("d/d.go", "package d\n\nfunc D() int { return 40 }\n")
		git(t, root, "commit", "-q", "-am", "feature work")
		want(t, run(t, options{root: root, base: "main"}), "d")
		// -diff-base compares with main's tip and so sees f too.
		want(t, run(t, options{root: root, base: "main", diffBase: true}), "d", "f")
	})

	t.Run("unresolvable base tests everything", func(t *testing.T) {
		var errb bytes.Buffer
		got := run(t, options{root: root, base: "no-such-ref", stderr: &errb})
		want(t, got, "a", "b", "c", "d", "e", "f")
		if !strings.Contains(errb.String(), "testing everything") {
			t.Fatalf("stderr should explain the widening: %q", errb.String())
		}
	})
}

func TestDefaultBaseFallsBackToMain(t *testing.T) {
	root := newRepo(t)
	git(t, root, "checkout", "-q", "-b", "feature")
	if err := os.WriteFile(filepath.Join(root, "c", "c.go"), []byte("package c\n\nfunc C() int { return 7 }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// No origin/main in this repository, so the default resolves to main.
	want(t, run(t, options{root: root}), "c", "d")
}

// envValue is the last value of key in env, the one exec uses.
func envValue(env []string, key string) (string, bool) {
	val, found := "", false
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok && k == key {
			val, found = v, true
		}
	}
	return val, found
}

func TestCoverageDirIsOutsideTheModule(t *testing.T) {
	t.Setenv(coverageroot.AxeDirEnv, "")
	root := t.TempDir()
	dir, ok := envValue(commandEnv(root), coverageroot.AxeDirEnv)
	if !ok || dir == "" {
		t.Fatalf("%s not set for the wrapped command", coverageroot.AxeDirEnv)
	}
	if rel, err := filepath.Rel(root, dir); err == nil && !strings.HasPrefix(rel, "..") {
		t.Fatalf("coverage dir %q is inside the module %q", dir, root)
	}
	// The value is a test cache input: it must not move between runs.
	if again, _ := envValue(commandEnv(root), coverageroot.AxeDirEnv); again != dir {
		t.Fatalf("coverage dir moved between runs: %q then %q", dir, again)
	}
	if other, _ := envValue(commandEnv(t.TempDir()), coverageroot.AxeDirEnv); other == dir {
		t.Fatalf("two checkouts share coverage dir %q", dir)
	}
}

func TestExplicitCoverageDirWins(t *testing.T) {
	t.Setenv(coverageroot.AxeDirEnv, "/elsewhere")
	if got, _ := envValue(commandEnv(t.TempDir()), coverageroot.AxeDirEnv); got != "/elsewhere" {
		t.Fatalf("explicit %s replaced: got %q", coverageroot.AxeDirEnv, got)
	}
}

// commandEnv is only half of it: the wrapped command must see the value.
func TestWrappedCommandGetsCoverageDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("prints the variable through sh")
	}
	t.Setenv(coverageroot.AxeDirEnv, "")
	bin := buildAffected(t)
	root := newRepo(t)
	if err := os.WriteFile(filepath.Join(root, "c", "c.go"), []byte("package c\n\nfunc C() int { return 7 }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "-base", "main", "--", "sh", "-c", `printf %s "$`+coverageroot.AxeDirEnv+`"`)
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("affected -- sh: %v", err)
	}
	if want, _ := envValue(commandEnv(root), coverageroot.AxeDirEnv); string(out) != want {
		t.Fatalf("wrapped command saw %s=%q, want %q", coverageroot.AxeDirEnv, out, want)
	}
}

// A run that walked the graph names its change set; a run that tests
// everything says so instead; a change set too long for one environment
// string degrades to the full run rather than failing the exec.
func TestChangeEnvNamesWhatTheSetCameFrom(t *testing.T) {
	var stderr strings.Builder
	inherited := []string{"HOME=/h", testscope.ChangedEnv + "=stale/x.go"}
	env := changeEnv(inherited, nil, &stderr)
	if v, _ := envValue(env, "GOFASTR_TEST_ALL"); v != "1" {
		t.Errorf("full run: GOFASTR_TEST_ALL=%q, want 1", v)
	}
	if _, ok := envValue(env, testscope.ChangedEnv); ok {
		t.Errorf("full run: %s set", testscope.ChangedEnv)
	}

	env = changeEnv(nil, []string{"a/a.go", "b/b.go"}, &stderr)
	if v, _ := envValue(env, testscope.ChangedEnv); v != "a/a.go\nb/b.go" {
		t.Errorf("graph run: %s=%q, want both paths one per line", testscope.ChangedEnv, v)
	}
	if _, ok := envValue(env, "GOFASTR_TEST_ALL"); ok {
		t.Errorf("graph run: GOFASTR_TEST_ALL set")
	}
	if stderr.Len() != 0 {
		t.Errorf("unexpected note: %s", stderr.String())
	}

	// k one-byte paths join to 2k-1 bytes; a two-byte last path makes 2k,
	// exactly the cap, and a three-byte one goes one over.
	fits := slices.Repeat([]string{"a"}, maxChangedEnv/2)
	fits[len(fits)-1] = "ab"
	if v, _ := envValue(changeEnv(nil, fits, &stderr), testscope.ChangedEnv); len(v) != maxChangedEnv {
		t.Errorf("a %d-byte list was not handed over (got %d bytes)", maxChangedEnv, len(v))
	}
	over := slices.Clone(fits)
	over[len(over)-1] = "abc"
	env = changeEnv(inherited, over, &stderr)
	if _, ok := envValue(env, testscope.ChangedEnv); ok {
		t.Errorf("a %d-byte list was handed over past the cap", maxChangedEnv+1)
	}
	if v, _ := envValue(env, "GOFASTR_TEST_ALL"); v != "1" {
		t.Errorf("oversized list: GOFASTR_TEST_ALL=%q, want 1", v)
	}
	if !strings.Contains(stderr.String(), "too many") {
		t.Errorf("oversized list degraded silently; stderr: %q", stderr.String())
	}
}

func TestWrappedCommandGetsTheChangeSet(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("prints the variables through sh")
	}
	t.Setenv(testscope.ChangedEnv, "stale/x.go")
	t.Setenv("GOFASTR_TEST_ALL", "")
	bin := buildAffected(t)
	root := newRepo(t)
	show := func() string {
		t.Helper()
		cmd := exec.Command(bin, "-base", "main", "--", "sh", "-c", `printf '%s|%s' "$`+testscope.ChangedEnv+`" "$GOFASTR_TEST_ALL"`)
		cmd.Dir = root
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("affected -- sh: %v", err)
		}
		return string(out)
	}
	if err := os.WriteFile(filepath.Join(root, "c", "c.go"), []byte("package c\n\nfunc C() int { return 7 }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := show(); got != "c/c.go|" {
		t.Errorf("graph run: wrapped command saw %q, want %q", got, "c/c.go|")
	}
	// go.mod widens the run to every package: no list, the full-run flag.
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte(fixture["go.mod"]+"\n// widened\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := show(); got != "|1" {
		t.Errorf("widened run: wrapped command saw %q, want %q", got, "|1")
	}
}

func buildAffected(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "affected")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	// -buildvcs=false: a stamped build runs git in this repo and moves
	// .git's mtime (see commandEnv).
	if out, err := exec.Command("go", "build", "-buildvcs=false", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build affected: %v\n%s", err, out)
	}
	return bin
}

// A shell exports what -coverage-dir prints, so a strict gofastr dev or
// gofastr verify reads the manifests the sweep wrote.
func TestCoverageDirFlagPrintsTheWrappedValue(t *testing.T) {
	t.Setenv(coverageroot.AxeDirEnv, "")
	bin := buildAffected(t)
	root := newRepo(t)
	cmd := exec.Command(bin, "-coverage-dir")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("affected -coverage-dir: %v", err)
	}
	gitRoot := strings.TrimSpace(git(t, root, "rev-parse", "--show-toplevel"))
	want, _ := envValue(commandEnv(gitRoot), coverageroot.AxeDirEnv)
	if got := strings.TrimSpace(string(out)); got != want || want == "" {
		t.Fatalf("-coverage-dir printed %q, want the wrapped value %q", got, want)
	}
}

// Without a user cache the manifests fall back into the module, where they
// break the test cache, so the fallback has to be visible.
func TestCoverageDirWarnsWithoutAUserCache(t *testing.T) {
	t.Setenv(coverageroot.AxeDirEnv, "")
	bin := buildAffected(t)
	cmd := exec.Command(bin, "-coverage-dir")
	cmd.Dir = newRepo(t)
	cmd.Env = append(os.Environ(), "HOME=", "XDG_CACHE_HOME=", "LocalAppData=")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("affected -coverage-dir: %v\n%s", err, stderr.String())
	}
	if got := strings.TrimSpace(string(out)); got != "" {
		t.Fatalf("-coverage-dir printed %q, want the module-root fallback \"\"", got)
	}
	if !strings.Contains(stderr.String(), "no user cache directory") {
		t.Fatalf("no warning on stderr: %q", stderr.String())
	}
}

func TestCommandEnvTurnsOffVCSStamping(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"", "-buildvcs=false"},
		{"-mod=mod", "-mod=mod -buildvcs=false"},
		{"-buildvcs=true", "-buildvcs=true"},
		{"--buildvcs=auto -mod=mod", "--buildvcs=auto -mod=mod"},
	} {
		t.Setenv("GOFLAGS", tc.in)
		for _, cov := range []string{"", "/elsewhere"} {
			t.Setenv(coverageroot.AxeDirEnv, cov)
			if got, _ := envValue(commandEnv(t.TempDir()), "GOFLAGS"); got != tc.want {
				t.Errorf("GOFLAGS=%q, %s=%q: wrapped GOFLAGS=%q, want %q", tc.in, coverageroot.AxeDirEnv, cov, got, tc.want)
			}
		}
	}
}

// A stamped go build runs git, which moves .git's mtime; every test that
// lists the repo root then misses the cache. The wrapped command's builds
// must leave .git alone.
func TestWrappedBuildLeavesGitDirAlone(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("runs the build through sh")
	}
	t.Setenv(coverageroot.AxeDirEnv, "")
	bin := buildAffected(t)
	root := newRepo(t)
	if err := os.MkdirAll(filepath.Join(root, "app"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "app", "main.go"), []byte("package main\n\nfunc main() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git(t, root, "add", ".")
	git(t, root, "commit", "-q", "-m", "app")
	gitDir := filepath.Join(root, ".git")
	old := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
	moved := func() bool {
		t.Helper()
		fi, err := os.Stat(gitDir)
		if err != nil {
			t.Fatal(err)
		}
		return !fi.ModTime().Equal(old)
	}
	build := func(cmd *exec.Cmd) {
		t.Helper()
		// A fresh mtime on a tracked file gives git's status an index
		// refresh to write, which is when it takes index.lock.
		now := time.Now()
		if err := os.Chtimes(filepath.Join(root, "app", "main.go"), now, now); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(gitDir, old, old); err != nil {
			t.Fatal(err)
		}
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %v\n%s", cmd.Args, err, out)
		}
	}
	out := filepath.Join(t.TempDir(), "app")

	// Control: a stamped build does move it, so the check below can fail.
	build(exec.Command("go", "build", "-o", out, "./app"))
	if !moved() {
		t.Skip("this git leaves .git alone on a stamped build; nothing to prove")
	}
	build(exec.Command(bin, "-all", "--", "sh", "-c", `go build -o "$0" ./app`, out))
	if moved() {
		t.Fatal("a go build under affected moved .git's mtime")
	}
}

// CI's replay gate greps this line to tell an empty selection, which runs
// no test, from a second run that tested nothing.
func TestEmptySelectionSkipsTheCommand(t *testing.T) {
	bin := buildAffected(t)
	cmd := exec.Command(bin, "-base", "HEAD", "--", "echo", "ran")
	cmd.Dir = newRepo(t)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("affected: %v\n%s", err, stderr.String())
	}
	if len(out) != 0 {
		t.Fatalf("the command ran on an empty selection: %q", out)
	}
	if !strings.HasPrefix(stderr.String(), "affected: no packages affected") {
		t.Fatalf("stderr %q does not start with the line CI's replay gate greps", stderr.String())
	}
}

// A package whose last file the change deleted is in no current package's
// directory, so nothing owned the change and nothing that still imported
// the package was selected (2026-10-27 I17). d's external test imports c;
// b imports a, and e's test imports b.
func TestDeletedPackageSelectsItsImporters(t *testing.T) {
	root := newRepo(t)
	for _, f := range []string{"a/a.go", "c/c.go"} {
		if err := os.Remove(filepath.Join(root, filepath.FromSlash(f))); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name  string
		files []string
		want  []string
	}{
		{"test-only importer", []string{"c/c.go"}, []string{"d"}},
		{"build importer and its test importer", []string{"a/a.go"}, []string{"b", "e"}},
		{"beside an ordinary change", []string{"c/c.go", "f/f.go"}, []string{"d", "f"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			want(t, run(t, options{root: root, files: tc.files}), tc.want...)
		})
	}
}

// TestFilesDifferFromKeepsOSSpecificPackages lists a module as windows
// without cgo and narrows it to the packages whose Go files are not the
// ones linux with cgo builds: an added _windows.go file, a windows-only
// test file, a package with nothing but windows files, and a !cgo file
// the cgo build leaves out. A package with one file list in both stays
// out, selected by the change or not. The cgo case is why the flag names
// a whole environment: against linux without cgo, nocgo would look the
// same and its !cgo file would be read by neither pass.
func TestFilesDifferFromKeepsOSSpecificPackages(t *testing.T) {
	root := newRepo(t)
	treetest.Write(t, root, map[string]string{
		"g/g.go":              "package g\n\nfunc G() int { return 7 }\n",
		"g/g_windows.go":      "package g\n\nfunc W() int { return 8 }\n",
		"h/h.go":              "package h\n\nfunc H() int { return 9 }\n",
		"h/h_windows_test.go": "package h\n\nimport \"testing\"\n\nfunc TestH(t *testing.T) { _ = H() }\n",
		"w/w_windows.go":      "package w\n\nfunc W() int { return 10 }\n",
		"nocgo/with.go":       "//go:build cgo\n\npackage nocgo\n\nfunc N() int { return 11 }\n",
		"nocgo/without.go":    "//go:build !cgo\n\npackage nocgo\n\nfunc N() int { return 12 }\n",
	})
	t.Setenv("GOOS", "windows")
	t.Setenv("GOARCH", "amd64")
	t.Setenv("CGO_ENABLED", "0")
	linuxCgo := []string{"GOOS=linux", "CGO_ENABLED=1"}

	want(t, run(t, options{root: root, all: true, differFrom: linuxCgo}), "g", "h", "nocgo", "w")
	want(t, run(t, options{root: root, all: true, differFrom: []string{"GOOS=linux"}}), "g", "h", "w")
	want(t, run(t, options{root: root, all: true, differFrom: []string{"GOOS=windows"}}))

	want(t, run(t, options{root: root, files: []string{"c/c.go"}}), "c", "d")
	want(t, run(t, options{root: root, files: []string{"c/c.go"}, differFrom: linuxCgo}))
	want(t, run(t, options{root: root, files: []string{"g/g.go", "c/c.go"}, differFrom: linuxCgo}), "g")
}
