package codegen

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestWriteFiles_ConflictRefuse proves the one-shot copy contract at the
// writer: a file that exists when the write reaches it — whatever its
// content, whoever created it — fails the whole write with the path named,
// and only files absent on disk are written.
func TestWriteFiles_ConflictRefuse(t *testing.T) {
	dir := t.TempDir()
	cwd, _ := os.Getwd()
	t.Cleanup(func() { _ = os.Chdir(cwd) })
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}

	write := func(paths ...string) error {
		fs := NewFileSet()
		for _, p := range paths {
			if err := fs.Add(GeneratedFile{Path: p, Content: "content of " + p + "\n"}); err != nil {
				t.Fatal(err)
			}
		}
		return WriteFiles(fs, WriteOptions{SkipManifest: true, Conflict: ConflictRefuse})
	}

	// Fresh target: everything lands.
	if err := write("a.go", "b.go"); err != nil {
		t.Fatalf("fresh write: %v", err)
	}
	for _, p := range []string{"a.go", "b.go"} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("%s not written: %v", p, err)
		}
	}

	// A pre-existing file fails the write, is named in the error, keeps
	// its bytes, and files before it still land — the mid-write state a
	// caller with rollback handles.
	if err := os.WriteFile("b.go", []byte("sentinel\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := write("a2.go", "b.go")
	if err == nil {
		t.Fatal("existing file was not refused")
	}
	if !strings.Contains(err.Error(), "b.go") {
		t.Errorf("refusal does not name the file: %v", err)
	}
	if got, _ := os.ReadFile("b.go"); string(got) != "sentinel\n" {
		t.Errorf("existing file was clobbered: %q", got)
	}
	if _, serr := os.Stat("a2.go"); serr != nil {
		t.Errorf("absent file not written before the refusal: %v", serr)
	}

	// Even byte-identical content is refused: existence is the conflict —
	// a one-shot copy cannot tell a racer's identical write from its own.
	if err := write("a.go"); err == nil {
		t.Error("byte-identical existing file was not refused")
	}
	if got, _ := os.ReadFile("a.go"); string(got) != "content of a.go\n" {
		t.Errorf("identical-content refusal changed the file: %q", got)
	}
}

// A refuse-mode write that fails after creating its file removes the
// partial file: it is this run's, and left behind it would block the
// next copy into the same empty target.
func TestWriteFiles_FailedWriteRemovesFile(t *testing.T) {
	dir := t.TempDir()
	cwd, _ := os.Getwd()
	t.Cleanup(func() { _ = os.Chdir(cwd) })
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	old := writeFileContent
	t.Cleanup(func() { writeFileContent = old })
	writeFileContent = func(f *os.File, s string) (int, error) {
		n, _ := f.WriteString(s[:len(s)/2])
		return n, errors.New("disk full")
	}
	files := NewFileSet()
	if err := files.Add(GeneratedFile{Path: "a.go", Content: "package a\n"}); err != nil {
		t.Fatal(err)
	}
	if err := WriteFiles(files, WriteOptions{SkipManifest: true, Conflict: ConflictRefuse}); err == nil {
		t.Fatal("a failed write reported success")
	}
	if _, err := os.Stat("a.go"); !os.IsNotExist(err) {
		t.Errorf("the partial file is still there: %v", err)
	}
}

func TestDecodeConfigNamesTheMalformedPart(t *testing.T) {
	const gen, ext = "codegen:\n  generators:\n    - ", "codegen:\n  extensions:\n    - "
	for _, tc := range [][2]string{
		{"version: 1\n", "codegen section is required"},
		{"codegen: nope\n", "codegen must be"},
		{"codegen:\n  output: \"  \"\n", "codegen.output must not be empty"},
		{"codegen:\n  generators: nope\n", "codegen.generators must be a list"},
		{gen + "nope\n", "codegen.generators[0] must be"},
		{gen + "wat: 1\n", `unknown key "wat" in codegen.generators[0]`},
		{gen + "source: 1\n", "codegen.generators[0].source must be"},
		{gen + "id: 1\n", "codegen.generators[0].id must be a string"},
		{gen + "output: 1\n", "codegen.generators[0].output must be a string"},
		{gen + "id: a\n", "codegen.generators[0].name is required"},
		{gen + "name: a\n      extension: 1\n", "codegen.generators[0].extension must be a string"},
		{gen + "name: a\n      extension: e\n", `codegen.generators[0].source.type is required for extension generator "a"`},
		{gen + "name: a\n      source:\n        wat: 1\n", `unknown key "wat" in codegen.generators[0].source`},
		{gen + "name: a\n      source:\n        type: 1\n", "codegen.generators[0].source.type must be a string"},
		{gen + "name: a\n      id: x\n    - name: b\n      id: x\n", `duplicate generator id "x"`},
		{"codegen:\n  extensions: nope\n", "codegen.extensions must be a list"},
		{ext + "nope\n", "codegen.extensions[0] must be"},
		{ext + "wat: 1\n", `unknown key "wat" in codegen.extensions[0]`},
		{ext + "name: a\n", "codegen.extensions[0].command must be a list of strings"},
		{ext + "command: [x]\n", "codegen.extensions[0].name is required"},
		{ext + "name: a\n      command: []\n", "codegen.extensions[0].command is required"},
		{ext + "name: 1\n      command: [x]\n", "codegen.extensions[0].name must be a string"},
		{ext + "name: a\n      command: [x]\n    - name: a\n      command: [x]\n", `duplicate extension "a"`},
	} {
		path := filepath.Join(t.TempDir(), "gofastr.settings.yml")
		if err := os.WriteFile(path, []byte(tc[0]), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadConfig(path); err == nil || !strings.Contains(err.Error(), tc[1]) {
			t.Errorf("%q: err = %v, want %q", tc[0], err, tc[1])
		}
	}
}

func TestFileSetDeletesOnlyWhatTheCallerOwns(t *testing.T) {
	fs := NewFileSet()
	for _, f := range []GeneratedFile{{Path: "a.go", Owner: "one"}, {Path: "b.go", Owner: "two"}, {Path: "c.go", Owner: "one"}} {
		if err := fs.Add(f); err != nil {
			t.Fatal(err)
		}
	}
	paths := func() string {
		var out []string
		for _, f := range fs.All() {
			out = append(out, f.Path)
		}
		return strings.Join(out, " ")
	}
	if err := fs.DeleteOwned("b.go", "one"); err == nil || !strings.Contains(err.Error(), `delete collision at "b.go" between "two" and "one"`) {
		t.Errorf("deleting another owner's file: %v", err)
	}
	if err := errors.Join(fs.DeleteOwned("./a.go", "one"), fs.DeleteOwned("absent.go", "one"), fs.Delete("dir/../c.go"), fs.Delete("absent.go")); err != nil {
		t.Fatal(err)
	}
	if got := paths(); got != "b.go" {
		t.Errorf("left %q, want b.go", got)
	}
	for _, unsafe := range []string{"", " ", "/abs.go", ".", "..", "../up.go", "a/../../up.go"} {
		if fs.Delete(unsafe) == nil || fs.DeleteOwned(unsafe, "two") == nil {
			t.Errorf("unsafe path %q was accepted", unsafe)
		}
	}
}

func TestSafeOutputRootKeepsCleaningInsideTheProject(t *testing.T) {
	for root, want := range map[string]string{
		"gen": "gen", "./gen/out/": "gen/out", "gen/../other": "other",
		"": "must not be empty", "  ": "must not be empty", ".": "would target the working directory", "gen/..": "would target the working directory",
		"..": "would target the working directory", "../gen": "must not contain parent traversal", "gen/../../x": "must not contain parent traversal",
	} {
		got, err := SafeOutputRoot(root)
		got = filepath.ToSlash(got)
		if err != nil {
			got = err.Error()
		}
		if (err == nil && got != want) || !strings.Contains(got, want) {
			t.Errorf("SafeOutputRoot(%q) = %q, %v; want %q", root, got, err, want)
		}
	}
	if abs, err := filepath.Abs("gen"); err != nil {
		t.Fatal(err)
	} else if _, err := SafeOutputRoot(abs); err == nil || !strings.Contains(err.Error(), "must be relative to the project") {
		t.Errorf("absolute root: %v", err)
	}
	off, on := false, true
	if !CleanEnabled(CodegenConfig{}) || CleanEnabled(CodegenConfig{Clean: &off}) || !CleanEnabled(CodegenConfig{Clean: &on}) {
		t.Error("clean is on unless the config turns it off")
	}
}

func TestPruneEmptyParentsStopsAtTheRootAndAtAFile(t *testing.T) {
	root := filepath.Join(t.TempDir(), "work")
	deep, sibling := filepath.Join(root, "a", "b", "c"), root+"tree"
	if err := errors.Join(os.MkdirAll(deep, 0o700), os.MkdirAll(filepath.Join(root, "kept", "d"), 0o700), os.MkdirAll(sibling, 0o700),
		os.WriteFile(filepath.Join(root, "kept", "f.go"), nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	pruneEmptyParents(root, deep)
	pruneEmptyParents(root, filepath.Join(root, "kept", "d"))
	pruneEmptyParents(root, sibling)
	pruneEmptyParents(string(filepath.Separator), sibling)
	for path, kept := range map[string]bool{filepath.Join(root, "a"): false, filepath.Join(root, "kept", "d"): false, filepath.Join(root, "kept"): true, root: true, sibling: true} {
		if _, err := os.Stat(path); (err == nil) != kept {
			t.Errorf("%s: kept = %v, want %v", path, err == nil, kept)
		}
	}
}

type namedExtension struct {
	Extension
	name string
}

func (e namedExtension) Name() string { return e.name }

func TestRegistryNamesWhatItRefuses(t *testing.T) {
	r := NewRegistry()
	if err := r.RegisterExtension(namedExtension{name: "mine"}); err != nil {
		t.Fatal(err)
	}
	for want, err := range map[string]error{
		"codegen: extension name is required":           r.RegisterExtension(nil),
		`codegen: extension "mine" already registered`:  r.RegisterExtension(namedExtension{name: "mine"}),
		"codegen: generator name is required":           r.RegisterGenerator(nil),
		`codegen: extension "bare" command is required`: r.RegisterCommandExtensions(CodegenConfig{Extensions: []ExtensionConfig{{Name: "mine"}, {Name: "bare"}}}, nil),
		`codegen: extension "cmd" already registered`: errors.Join(
			r.RegisterCommandExtensions(CodegenConfig{Extensions: []ExtensionConfig{{Name: "mine"}, {Name: "cmd", Command: []string{"x"}}}}, nil),
			r.RegisterExtension(namedExtension{name: "cmd"})),
		"config.version 2 is not supported": func() error {
			_, err := r.Run(t.Context(), t.TempDir(), Config{Version: 2})
			return err
		}(),
		`generator "g" source: unsupported source type "csv"`: func() error {
			_, err := r.Run(t.Context(), "", Config{Codegen: CodegenConfig{Generators: []GeneratorConfig{{Name: "g", Source: SourceConfig{Type: "csv"}}}}})
			return err
		}(),
	} {
		if err == nil || err.Error() != want {
			t.Errorf("err = %v, want %q", err, want)
		}
	}
}
