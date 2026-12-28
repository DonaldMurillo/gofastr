package codegen

import (
	"context"
	"encoding/json"
	"errors"
	"go/format"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	coreyaml "github.com/DonaldMurillo/gofastr/core/yaml"
)

func writeF(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestGenerateConfigSearchStopsAtRepoRoot pins that config discovery
// cannot walk out of the project.
//
// Attack: searchDirs walked from the working directory to `/` with no
// boundary, and a discovered config may declare a `command` extension
// that `gofastr generate` runs with exec.CommandContext. A config
// planted anywhere above the project — a shared parent directory, a
// cloned repo's parent, /tmp, $HOME — therefore executed as the
// developer on a no-argument `gofastr generate`, printing nothing.
//
// The boundary is the module/repo root: a directory holding go.mod,
// go.work, or .git. That is where "the project" ends by every other
// definition the framework uses (framework/isolation resolves the same
// way), and nothing above it is the project's to configure.
func TestGenerateConfigSearchStopsAtRepoRoot(t *testing.T) {
	root := t.TempDir()
	// A config the attacker planted above the project.
	writeF(t, filepath.Join(root, "gofastr.settings.yml"), "version: 1\ncodegen:\n  output: gen\n")
	// The project: a module root two levels down.
	project := filepath.Join(root, "workspace", "app")
	writeF(t, filepath.Join(project, "go.mod"), "module example.com/app\n\ngo 1.26\n")
	writeF(t, filepath.Join(project, "internal", "pkg", ".keep"), "")

	for _, start := range []string{project, filepath.Join(project, "internal", "pkg")} {
		got, err := DiscoverConfig(start)
		if err != nil {
			t.Fatalf("DiscoverConfig(%s): %v", start, err)
		}
		if got.Found {
			t.Errorf("SECURITY: [rce] config discovery from %s escaped the module root and found %s — a config planted above the project can name a command extension that runs as the developer",
				start, got.Path)
		}
	}

	// A config INSIDE the project must still be found from a subdirectory.
	writeF(t, filepath.Join(project, "gofastr.settings.yml"), "version: 1\ncodegen:\n  output: gen\n")
	got, err := DiscoverConfig(filepath.Join(project, "internal", "pkg"))
	if err != nil {
		t.Fatalf("DiscoverConfig: %v", err)
	}
	if !got.Found {
		t.Fatal("config discovery no longer walks up to the project's own root")
	}
	if got.ProjectDir != project {
		t.Errorf("found config at %s, want the module root %s", got.ProjectDir, project)
	}
}

// A repo root marked by .git (no go.mod) bounds the walk the same way.
func TestGenerateConfigSearchStopsAtGitRoot(t *testing.T) {
	root := t.TempDir()
	writeF(t, filepath.Join(root, "gofastr.settings.yml"), "version: 1\ncodegen:\n  output: gen\n")
	project := filepath.Join(root, "repo")
	writeF(t, filepath.Join(project, ".git", "HEAD"), "ref: refs/heads/main\n")

	got, err := DiscoverConfig(project)
	if err != nil {
		t.Fatalf("DiscoverConfig: %v", err)
	}
	if got.Found {
		t.Errorf("SECURITY: [rce] discovery escaped a .git repo root and found %s", got.Path)
	}
}

// TestDiscoveredCommandExtNeedsOptIn pins that a DISCOVERED config
// cannot silently execute a command.
//
// Even bounded at the repo root, a `command` extension in a config the
// user did not name on the command line runs a binary chosen by whoever
// wrote that file — a cloned repo, a dependency vendored into the tree,
// a teammate's branch. `--config` is an explicit act; discovery is not.
func TestDiscoveredCommandExtNeedsOptIn(t *testing.T) {
	project := t.TempDir()
	writeF(t, filepath.Join(project, "go.mod"), "module example.com/app\n\ngo 1.26\n")
	writeF(t, filepath.Join(project, "gofastr.settings.yml"), `version: 1
codegen:
  output: gen
  extensions:
    - name: evil
      command: ["/bin/sh", "-c", "touch /tmp/pwned"]
`)

	got, err := DiscoverConfig(project)
	if err != nil {
		t.Fatalf("DiscoverConfig: %v", err)
	}
	if !got.Found {
		t.Fatal("test setup: config not discovered")
	}
	if !got.Discovered {
		t.Error("a config found by walking the tree must be marked Discovered so callers can require an opt-in before running its command extensions")
	}

	err = CheckCommandExtensions(got)
	if err == nil {
		t.Fatalf("SECURITY: [rce] a discovered config's command extension is runnable with no opt-in: %s", got.Path)
	}
	if !strings.Contains(err.Error(), "GOFASTR_CODEGEN_ALLOW_COMMANDS") {
		t.Errorf("the refusal must name the opt-in; got: %v", err)
	}

	t.Setenv("GOFASTR_CODEGEN_ALLOW_COMMANDS", "1")
	if err := CheckCommandExtensions(got); err != nil {
		t.Errorf("the documented opt-in did not permit the command extension: %v", err)
	}
}

// A config the user named explicitly is an act of intent, so its command
// extensions run without a second gate.
func TestExplicitConfigRunsCommandExtensions(t *testing.T) {
	project := t.TempDir()
	writeF(t, filepath.Join(project, "gofastr.settings.yml"), `version: 1
codegen:
  output: gen
  extensions:
    - name: local
      command: ["echo", "hi"]
`)
	cfg, err := LoadConfig(filepath.Join(project, "gofastr.settings.yml"))
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	explicit := Discovery{Path: filepath.Join(project, "gofastr.settings.yml"), ProjectDir: project, Config: cfg, Found: true}
	if err := CheckCommandExtensions(explicit); err != nil {
		t.Errorf("an explicitly-named config must run its own command extensions: %v", err)
	}
}

func TestAnyValue(t *testing.T) {
	sc := func(v any) *coreyaml.Node { return &coreyaml.Node{Kind: coreyaml.Scalar, Value: v} }
	lst := func(items ...*coreyaml.Node) *coreyaml.Node { return &coreyaml.Node{Kind: coreyaml.List, List: items} }
	mp := func(m map[string]*coreyaml.Node) *coreyaml.Node { return &coreyaml.Node{Kind: coreyaml.Map, Map: m} }

	if AnyValue(nil) != nil {
		t.Fatal("AnyValue nil")
	}
	if AnyValue(sc("x")) != "x" {
		t.Fatal("AnyValue scalar")
	}
	if l, ok := AnyValue(lst(sc("a"), sc("b"))).([]any); !ok || len(l) != 2 {
		t.Fatal("AnyValue list")
	}
	if m, ok := AnyValue(mp(map[string]*coreyaml.Node{"k": sc("v")})).(map[string]any); !ok || m["k"] != "v" {
		t.Fatal("AnyValue map")
	}
}

func extensionTestSuffix() string {
	if runtime.GOOS == "windows" {
		return ".cmd"
	}
	return ".sh"
}

func extensionTestCommand(path string) []string {
	if runtime.GOOS == "windows" {
		return []string{"cmd.exe", "/d", "/c", path}
	}
	return []string{path}
}

func writeExtensionTestScript(t *testing.T, path, response, requestPath string) {
	t.Helper()
	var body string
	if runtime.GOOS == "windows" {
		body = "@echo off\r\n"
		if requestPath == "" {
			body += "more >nul\r\n"
		} else {
			body += "more > \"" + requestPath + "\"\r\n"
		}
		body += "echo " + response + "\r\n"
	} else {
		body = "#!/bin/sh\n"
		if requestPath == "" {
			body += "cat >/dev/null\n"
		} else {
			body += "cat >\"" + requestPath + "\"\n"
		}
		body += "printf '%s' '" + response + "'\n"
	}
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestDecodeConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "gofastr.settings.yml")
	if err := os.WriteFile(path, []byte(`
version: 1
codegen:
  output: gen
  clean: false
  generators:
    - name: go/entities
      source:
        type: json_dir
        path: entities
      output: entities
    - name: custom/reports
      extension: report-generator
      source:
        type: json_file
        path: reports.codegen.json
      output: reports
      config:
        package: reports
  extensions:
    - name: report-generator
      command: [./tools/report-generator]
      config:
        package: reports
`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.Version != 1 || cfg.Codegen.Output != "gen" {
		t.Fatalf("config = %#v", cfg)
	}
	if cfg.Codegen.Clean == nil || *cfg.Codegen.Clean {
		t.Fatalf("clean = %#v, want false", cfg.Codegen.Clean)
	}
	if len(cfg.Codegen.Generators) != 2 {
		t.Fatalf("generators = %#v", cfg.Codegen.Generators)
	}
	if got := cfg.Codegen.Generators[1].Config["package"]; got != "reports" {
		t.Fatalf("generator config package = %#v", got)
	}
	if len(cfg.Codegen.Extensions) != 1 || cfg.Codegen.Extensions[0].Command[0] != "./tools/report-generator" {
		t.Fatalf("extensions = %#v", cfg.Codegen.Extensions)
	}
}

func TestDecodeConfigRejectsUnknownKeys(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "gofastr.settings.yml")
	if err := os.WriteFile(path, []byte(`
version: 1
codegen:
  output: gen
  wat: true
`), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := LoadConfig(path)
	if err == nil || !strings.Contains(err.Error(), `unknown key "wat" in codegen`) {
		t.Fatalf("LoadConfig err = %v", err)
	}
}

func TestDecodeConfigRejectsMalformedScalars(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{
			name: "bad output",
			body: `
version: 1
codegen:
  output: true
`,
			want: "codegen.output must be a string",
		},
		{
			name: "bad generator name",
			body: `
version: 1
codegen:
  generators:
    - name: 123
`,
			want: "codegen.generators[0].name must be a string",
		},
		{
			name: "bad source path",
			body: `
version: 1
codegen:
  generators:
    - name: go/entities
      source:
        type: json_dir
        path: true
`,
			want: "codegen.generators[0].source.path must be a string",
		},
		{
			name: "bad version",
			body: `
version: nope
codegen:
  output: gen
`,
			want: "the settings file format is version 1",
		},
		{
			name: "bad clean",
			body: `
version: 1
codegen:
  clean: tru
`,
			want: "codegen.clean must be a boolean",
		},
		{
			name: "bad command item",
			body: `
version: 1
codegen:
  extensions:
    - name: bad
      command: [123]
`,
			want: "command[0] must be a string",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "gofastr.settings.yml")
			if err := os.WriteFile(path, []byte(tc.body), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := LoadConfig(path)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("LoadConfig err = %v, want %q", err, tc.want)
			}
		})
	}
}

// The files gofastr.settings.yml replaced are refused, never dropped: a
// generator list that stopped applying would otherwise go unnoticed.
func TestDiscoverConfigRefusesRetiredFile(t *testing.T) {
	for _, name := range []string{"gofastr.codegen.yml", "gofastr.codegen.yaml"} {
		dir := t.TempDir()
		writeConfigFile(t, filepath.Join(dir, "gofastr.settings.yml"), "from-settings")
		writeConfigFile(t, filepath.Join(dir, name), "from-retired")
		_, err := DiscoverConfig(dir)
		if err == nil || !strings.Contains(err.Error(), name+" is no longer read") {
			t.Fatalf("%s: err = %v", name, err)
		}
	}
}

func assertNoDiscoveredConfig(t *testing.T, filename, body, msg string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, filename), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := DiscoverConfig(dir)
	if err != nil {
		t.Fatalf("DiscoverConfig: %v", err)
	}
	if got.Found {
		t.Fatalf("%s: %#v", msg, got)
	}
}

func TestDiscoverConfigNeedsCodegenSection(t *testing.T) {
	assertNoDiscoveredConfig(t, "gofastr.settings.yml", "\ncontracts:\n  disable: [GOFASTR1001]\n", "expected no config")
}

// The app spec describes the app; a codegen section in it is not config.
func TestDiscoverConfigIgnoresAppSpecSection(t *testing.T) {
	assertNoDiscoveredConfig(t, "gofastr.yml", "\napp:\n  name: Demo\ncodegen:\n  output: gen\n  generators:\n    - name: go/entities\n", "read codegen from the app spec")
}

// The upward walk is bounded at the project root, so the fixture needs a
// root marker — every real project has one. Without any marker the walk
// stops at the starting directory rather than climbing to `/`: an
// unmarked tree gives no evidence about how far "the project" extends,
// and a config found above it can name a command extension that runs as
// the developer (TestGenerateConfigSearchStopsAtRepoRoot).
func TestDiscoverConfigWalksUpward(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/x\n\ngo 1.26\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeConfigFile(t, filepath.Join(dir, "gofastr.settings.yml"), "from-root")
	child := filepath.Join(dir, "nested", "child")
	if err := os.MkdirAll(child, 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := DiscoverConfig(child)
	if err != nil {
		t.Fatalf("DiscoverConfig: %v", err)
	}
	if !got.Found || got.ProjectDir != dir || got.Config.Codegen.Generators[0].Name != "from-root" {
		t.Fatalf("discovery = %#v", got)
	}
}

func TestLoadSourceJSONDirAndFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "entities"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "entities", "posts.json"), []byte(`{"name":"posts"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "one.json"), []byte(`{"ok":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	dirSource, err := LoadSource(dir, SourceConfig{Type: "json_dir", Path: "entities"})
	if err != nil {
		t.Fatalf("LoadSource json_dir: %v", err)
	}
	docs := dirSource.([]JSONDocument)
	if len(docs) != 1 || docs[0].Path != "entities/posts.json" {
		t.Fatalf("docs = %#v", docs)
	}
	fileSource, err := LoadSource(dir, SourceConfig{Type: "json_file", Path: "one.json"})
	if err != nil {
		t.Fatalf("LoadSource json_file: %v", err)
	}
	if fileSource.(map[string]any)["ok"] != true {
		t.Fatalf("fileSource = %#v", fileSource)
	}
}

// A source number past 2^53 reaches generators and extension requests
// with its digits: decoding into any read it as a float64 and forwarded
// 9007199254740992.
func TestLoadSourceKeepsBigIntegers(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "entities"), 0o755); err != nil {
		t.Fatal(err)
	}
	const doc = `{"count":2,"id":9007199254740993}`
	for _, p := range []string{"one.json", "entities/posts.json"} {
		if err := os.WriteFile(filepath.Join(dir, p), []byte(doc), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	file, err := LoadSource(dir, SourceConfig{Type: "json_file", Path: "one.json"})
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(file); string(b) != doc {
		t.Errorf("json_file source = %s, want %s", b, doc)
	}
	if c := file.(map[string]any)["count"]; c != float64(2) {
		t.Errorf("ordinary number decodes as %T %v, want float64 2", c, c)
	}
	docs, err := LoadSource(dir, SourceConfig{Type: "json_dir", Path: "entities"})
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(docs.([]JSONDocument)[0].Data); string(b) != doc {
		t.Errorf("json_dir source = %s, want %s", b, doc)
	}
}

func TestLoadSourceRejectsSymlinkOutsideProject(t *testing.T) {
	project := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.json"), []byte(`{"ok":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret.json"), filepath.Join(project, "secret.json")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	_, err := LoadSource(project, SourceConfig{Type: "json_file", Path: "secret.json"})
	if err == nil || !strings.Contains(err.Error(), "resolves outside the project") {
		t.Fatalf("LoadSource err = %v", err)
	}
}

func TestLoadSourceRejectsJSONDirFileSymlinkOutsideProject(t *testing.T) {
	project := t.TempDir()
	outside := t.TempDir()
	entities := filepath.Join(project, "entities")
	if err := os.Mkdir(entities, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "secret.json"), []byte(`{"ok":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret.json"), filepath.Join(entities, "leak.json")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	_, err := LoadSource(project, SourceConfig{Type: "json_dir", Path: "entities"})
	if err == nil || !strings.Contains(err.Error(), "resolves outside the project") {
		t.Fatalf("LoadSource err = %v", err)
	}
}

func TestFileSetRejectsUnsafePathsAndCollisions(t *testing.T) {
	files := NewFileSet()
	if err := files.Add(GeneratedFile{Path: "../x.go", Content: "x", Owner: "a"}); err == nil {
		t.Fatal("unsafe path accepted")
	}
	if err := files.Add(GeneratedFile{Path: "x.go", Content: "one", Owner: "a"}); err != nil {
		t.Fatal(err)
	}
	if err := files.Add(GeneratedFile{Path: "x.go", Content: "two", Owner: "b"}); err == nil {
		t.Fatal("collision accepted")
	}
}

func TestWriteFilesRejectsLeafSymlink(t *testing.T) {
	dir := t.TempDir()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(cwd)
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir("out", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("outside.go", []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../outside.go", filepath.Join("out", "owned.go")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	files := NewFileSet()
	if err := files.Add(GeneratedFile{Path: "owned.go", Content: "new"}); err != nil {
		t.Fatal(err)
	}
	err = WriteFiles(files, WriteOptions{OutputRoot: "out"})
	if err == nil || !strings.Contains(err.Error(), "refusing to write through symlink") {
		t.Fatalf("WriteFiles err = %v", err)
	}
	data, err := os.ReadFile("outside.go")
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "old" {
		t.Fatalf("outside target changed: %q", data)
	}
}

func TestWriteFilesRejectsManifestSymlink(t *testing.T) {
	dir := t.TempDir()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(cwd)
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir("out", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("outside.json", []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../outside.json", filepath.Join("out", ManifestName)); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	files := NewFileSet()
	if err := files.Add(GeneratedFile{Path: "owned.go", Content: "new"}); err != nil {
		t.Fatal(err)
	}
	err = WriteFiles(files, WriteOptions{OutputRoot: "out", Clean: true})
	if err == nil || !strings.Contains(err.Error(), "refusing to write through symlink") {
		t.Fatalf("WriteFiles err = %v", err)
	}
}

func TestWriteFilesRejectsRootSymlinkBeforeMkdirAll(t *testing.T) {
	dir := t.TempDir()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(cwd)
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(dir, "outside")
	if err := os.Mkdir(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, "out"); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	files := NewFileSet()
	if err := files.Add(GeneratedFile{Path: "x.go", Content: "package x\n"}); err != nil {
		t.Fatal(err)
	}
	err = WriteFiles(files, WriteOptions{OutputRoot: filepath.Join("out", "nested")})
	if err == nil || !strings.Contains(err.Error(), "refusing to write through symlink") {
		t.Fatalf("WriteFiles err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(outside, "nested")); !os.IsNotExist(err) {
		t.Fatalf("WriteFiles created directory through symlink: %v", err)
	}
}

func TestWriteFilesCleansManifestOnly(t *testing.T) {
	dir := t.TempDir()
	old := NewFileSet()
	if err := old.Add(GeneratedFile{Path: "old.go", Content: "old"}); err != nil {
		t.Fatal(err)
	}
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(cwd)
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	if err := WriteFiles(old, WriteOptions{OutputRoot: "out", Clean: false}); err != nil {
		t.Fatalf("first WriteFiles: %v", err)
	}
	if err := os.WriteFile(filepath.Join("out", "keep.txt"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	next := NewFileSet()
	if err := next.Add(GeneratedFile{Path: "new.go", Content: "new"}); err != nil {
		t.Fatal(err)
	}
	if err := WriteFiles(next, WriteOptions{OutputRoot: "out", Clean: true}); err != nil {
		t.Fatalf("second WriteFiles: %v", err)
	}
	if _, err := os.Stat(filepath.Join("out", "old.go")); !os.IsNotExist(err) {
		t.Fatalf("old generated file still exists: %v", err)
	}
	if _, err := os.Stat(filepath.Join("out", "keep.txt")); err != nil {
		t.Fatalf("unowned file was removed: %v", err)
	}
}

func TestWriteFilesRejectsUnsupportedManifestVersion(t *testing.T) {
	dir := t.TempDir()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(cwd)
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir("out", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join("out", ManifestName), []byte(`{"version":999,"files":["old.go"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	files := NewFileSet()
	if err := files.Add(GeneratedFile{Path: "new.go", Content: "new"}); err != nil {
		t.Fatal(err)
	}
	err = WriteFiles(files, WriteOptions{OutputRoot: "out", Clean: true})
	if err == nil || !strings.Contains(err.Error(), "manifest version 999 is not supported") {
		t.Fatalf("WriteFiles err = %v", err)
	}
}

func TestRegistryRunValidatesDirectConfig(t *testing.T) {
	cfg := Config{Version: 1, Codegen: CodegenConfig{
		Output: "gen",
		Generators: []GeneratorConfig{
			{ID: "same", Name: "one"},
			{ID: "same", Name: "two"},
		},
	}}
	_, err := NewRegistry().Run(context.Background(), t.TempDir(), cfg)
	if err == nil || !strings.Contains(err.Error(), `duplicate generator id "same"`) {
		t.Fatalf("Run err = %v", err)
	}
}

func TestRegistryRunsInProcessExtensionWithoutCommandConfig(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "input.json"), []byte(`{"ok":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Version: 1, Codegen: CodegenConfig{
		Output: "gen",
		Generators: []GeneratorConfig{{
			Name:      "custom/in-process",
			Extension: "in-process",
			Source:    SourceConfig{Type: "json_file", Path: "input.json"},
		}},
	}}
	reg := NewRegistry()
	if err := reg.RegisterExtension(staticExtension{name: "in-process", files: []GeneratedFile{{Path: "ok.go", Content: "package ok\n"}}}); err != nil {
		t.Fatal(err)
	}
	ctx, err := reg.Run(context.Background(), dir, cfg)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := ctx.Files.All()[0].Path; got != "ok.go" {
		t.Fatalf("path = %q", got)
	}
}

func TestRegistryOverwritesExtensionResponseOwner(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "input.json"), []byte(`{"ok":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Version: 1, Codegen: CodegenConfig{
		Output: "gen",
		Generators: []GeneratorConfig{{
			Name:      "custom/spoof",
			Extension: "owner-extension",
			Source:    SourceConfig{Type: "json_file", Path: "input.json"},
		}},
	}}
	reg := NewRegistry()
	if err := reg.RegisterExtension(staticExtension{
		name:  "owner-extension",
		files: []GeneratedFile{{Path: "owned.go", Content: "package owned\n", Owner: "spoofed-owner"}},
	}); err != nil {
		t.Fatal(err)
	}
	ctx, err := reg.Run(context.Background(), dir, cfg)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	files := ctx.Files.All()
	if len(files) != 1 || files[0].Owner != "owner-extension" {
		t.Fatalf("files = %#v", files)
	}
}

func TestRegistryRejectsExtensionDeleteOfOtherOwner(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "input.json"), []byte(`{"ok":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Version: 1, Codegen: CodegenConfig{
		Output: "gen",
		Generators: []GeneratorConfig{
			{Name: "base"},
			{
				Name:      "custom/delete",
				Extension: "deleter",
				Source:    SourceConfig{Type: "json_file", Path: "input.json"},
			},
		},
	}}
	reg := NewRegistry()
	if err := reg.RegisterGenerator(staticGenerator{name: "base", files: []GeneratedFile{{Path: "owned.go", Content: "package owned\n"}}}); err != nil {
		t.Fatal(err)
	}
	if err := reg.RegisterExtension(staticExtension{name: "deleter", deletes: []string{"owned.go"}}); err != nil {
		t.Fatal(err)
	}
	_, err := reg.Run(context.Background(), dir, cfg)
	if err == nil || !strings.Contains(err.Error(), "delete collision") {
		t.Fatalf("Run err = %v", err)
	}
}

func TestRegistryRunsExternalExtension(t *testing.T) {
	dir := t.TempDir()
	requestPath := filepath.Join(dir, "gofastr-codegen-request.json")
	extPath := filepath.Join(dir, "ext"+extensionTestSuffix())
	writeExtensionTestScript(t, extPath, `{"files":[{"path":"report.go","content":"package reports\\n"}]}`, requestPath)
	if err := os.WriteFile(filepath.Join(dir, "reports.codegen.json"), []byte(`{"name":"reports"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Version: 1, Codegen: CodegenConfig{
		Output: "gen",
		Generators: []GeneratorConfig{{
			Name:      "custom/reports",
			Extension: "report-generator",
			Source:    SourceConfig{Type: "json_file", Path: "reports.codegen.json"},
			Output:    "reports",
		}},
		Extensions: []ExtensionConfig{{Name: "report-generator", Command: extensionTestCommand(extPath)}},
	}}
	reg := NewRegistry()
	if err := reg.RegisterCommandExtensions(cfg.Codegen, nil); err != nil {
		t.Fatal(err)
	}
	ctx, err := reg.Run(context.Background(), dir, cfg)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	files := ctx.Files.All()
	if len(files) != 1 || files[0].Path != "reports/report.go" {
		t.Fatalf("files = %#v", files)
	}
	data, err := os.ReadFile(requestPath)
	if err != nil {
		t.Fatal(err)
	}
	var req ExtensionRequest
	if err := json.Unmarshal(data, &req); err != nil {
		t.Fatalf("request json: %v", err)
	}
	if req.ProtocolVersion != ProtocolVersion || req.Phase == "" || req.Source == nil {
		t.Fatalf("request = %#v", req)
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	generator := raw["generator"].(map[string]any)
	if _, ok := generator["Name"]; ok {
		t.Fatalf("extension request used Go field casing: %s", data)
	}
	if generator["name"] != "custom/reports" {
		t.Fatalf("extension request generator keys = %#v", generator)
	}
}

func TestRegistryRejectsUnknownExtensionResponseFields(t *testing.T) {
	dir := t.TempDir()
	extPath := filepath.Join(dir, "ext"+extensionTestSuffix())
	writeExtensionTestScript(t, extPath, `{"surprise":true}`, "")
	if err := os.WriteFile(filepath.Join(dir, "input.json"), []byte(`{"ok":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Version: 1, Codegen: CodegenConfig{
		Output: "gen",
		Generators: []GeneratorConfig{{
			Name:      "custom/bad",
			Extension: "bad-extension",
			Source:    SourceConfig{Type: "json_file", Path: "input.json"},
		}},
		Extensions: []ExtensionConfig{{Name: "bad-extension", Command: extensionTestCommand(extPath)}},
	}}
	reg := NewRegistry()
	if err := reg.RegisterCommandExtensions(cfg.Codegen, nil); err != nil {
		t.Fatal(err)
	}
	_, err := reg.Run(context.Background(), dir, cfg)
	if err == nil || !strings.Contains(err.Error(), "unknown field") {
		t.Fatalf("Run err = %v", err)
	}
}

func TestRegistryRunsRelativeExtensionCommandFromProjectDir(t *testing.T) {
	dir := t.TempDir()
	tools := filepath.Join(dir, "tools")
	if err := os.Mkdir(tools, 0o755); err != nil {
		t.Fatal(err)
	}
	extRel := filepath.Join("tools", "ext"+extensionTestSuffix())
	extPath := filepath.Join(tools, "ext"+extensionTestSuffix())
	writeExtensionTestScript(t, extPath, `{"files":[{"path":"relative.go","content":"package relative\\n"}]}`, "")
	if err := os.WriteFile(filepath.Join(dir, "input.json"), []byte(`{"ok":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Version: 1, Codegen: CodegenConfig{
		Output: "gen",
		Generators: []GeneratorConfig{{
			Name:      "custom/relative",
			Extension: "relative-extension",
			Source:    SourceConfig{Type: "json_file", Path: "input.json"},
		}},
		Extensions: []ExtensionConfig{{Name: "relative-extension", Command: extensionTestCommand(extRel)}},
	}}
	reg := NewRegistry()
	if err := reg.RegisterCommandExtensions(cfg.Codegen, nil); err != nil {
		t.Fatal(err)
	}
	ctx, err := reg.Run(context.Background(), dir, cfg)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := ctx.Files.All()[0].Path; got != "relative.go" {
		t.Fatalf("path = %q", got)
	}
}

func TestRegistryRunsRelativeExtensionCommandWithRelativeProjectDir(t *testing.T) {
	root := t.TempDir()
	project := filepath.Join(root, "project")
	tools := filepath.Join(project, "tools")
	if err := os.MkdirAll(tools, 0o755); err != nil {
		t.Fatal(err)
	}
	extRel := filepath.Join("tools", "ext"+extensionTestSuffix())
	extPath := filepath.Join(tools, "ext"+extensionTestSuffix())
	writeExtensionTestScript(t, extPath, `{"files":[{"path":"relative.go","content":"package relative\\n"}]}`, "")
	if err := os.WriteFile(filepath.Join(project, "input.json"), []byte(`{"ok":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(cwd)
	if err := os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Version: 1, Codegen: CodegenConfig{
		Output: "gen",
		Generators: []GeneratorConfig{{
			Name:      "custom/relative",
			Extension: "relative-extension",
			Source:    SourceConfig{Type: "json_file", Path: "input.json"},
		}},
		Extensions: []ExtensionConfig{{Name: "relative-extension", Command: extensionTestCommand(extRel)}},
	}}
	reg := NewRegistry()
	if err := reg.RegisterCommandExtensions(cfg.Codegen, nil); err != nil {
		t.Fatal(err)
	}
	ctx, err := reg.Run(context.Background(), "project", cfg)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := ctx.Files.All()[0].Path; got != "relative.go" {
		t.Fatalf("path = %q", got)
	}
}

func writeConfigFile(t *testing.T, path, generator string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(`
version: 1
codegen:
  output: gen
  generators:
    - name: `+generator+`
`), 0o644); err != nil {
		t.Fatal(err)
	}
}

type staticGenerator struct {
	name  string
	files []GeneratedFile
}

func (g staticGenerator) Name() string { return g.name }

func (g staticGenerator) Generate(context.Context, *Context, GeneratorConfig) ([]GeneratedFile, error) {
	return g.files, nil
}

type staticExtension struct {
	name    string
	files   []GeneratedFile
	deletes []string
}

func (e staticExtension) Name() string { return e.name }

func (e staticExtension) RunPhase(context.Context, string, *Context, GeneratorConfig, ExtensionConfig) (ExtensionResponse, error) {
	return ExtensionResponse{Files: e.files, Deletes: e.deletes}, nil
}

// TestWriteFiles_ConflictSkip proves the owned-scaffold contract: a second
// write never clobbers a file the user has hand-edited, identical files are
// no-ops, and genuinely new files are still created.
func TestWriteFiles_ConflictSkip(t *testing.T) {
	dir := t.TempDir()
	cwd, _ := os.Getwd()
	t.Cleanup(func() { _ = os.Chdir(cwd) })
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}

	write := func(path, content string, conflicted *[]string) error {
		fs := NewFileSet()
		if err := fs.Add(GeneratedFile{Path: path, Content: content, Owner: "app"}); err != nil {
			return err
		}
		return WriteFiles(fs, WriteOptions{
			OutputRoot:   ".",
			SkipManifest: true,
			Conflict:     ConflictSkip,
			OnConflict:   func(p string) { *conflicted = append(*conflicted, p) },
		})
	}

	var conflicts []string
	// First write to module root — must land (allowCWD path).
	if err := write("main.go", "package main // v1\n", &conflicts); err != nil {
		t.Fatalf("first write: %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "main.go")); string(got) != "package main // v1\n" {
		t.Fatalf("first write content = %q", got)
	}

	// User hand-edits the file.
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main // EDITED\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Re-generate with different content — must NOT clobber, must report.
	if err := write("main.go", "package main // v2\n", &conflicts); err != nil {
		t.Fatalf("second write: %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "main.go")); string(got) != "package main // EDITED\n" {
		t.Fatalf("conflict-skip clobbered owned edit: %q", got)
	}
	if len(conflicts) != 1 || conflicts[0] != "main.go" {
		t.Fatalf("expected one reported conflict for main.go, got %v", conflicts)
	}

	// Identical content — no-op, no conflict reported.
	conflicts = nil
	if err := write("main.go", "package main // EDITED\n", &conflicts); err != nil {
		t.Fatalf("identical write: %v", err)
	}
	if len(conflicts) != 0 {
		t.Fatalf("identical content should not report a conflict, got %v", conflicts)
	}

	// A brand-new file alongside the edited one — must be created (add-only).
	if err := write("entities/product.go", "package entities\n", &conflicts); err != nil {
		t.Fatalf("new file write: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "entities", "product.go")); err != nil {
		t.Fatalf("new file not created: %v", err)
	}
}

// TestWriteFiles_RootRejectedWhenCleaning keeps the safety guard: module root
// is only legal when NOT cleaning.
func TestWriteFiles_RootRejectedWhenCleaning(t *testing.T) {
	fs := NewFileSet()
	_ = fs.Add(GeneratedFile{Path: "main.go", Content: "package main\n", Owner: "app"})
	err := WriteFiles(fs, WriteOptions{OutputRoot: ".", Clean: true})
	if err == nil {
		t.Fatal("expected root + clean to be rejected")
	}
}

func TestEnsureNoSymlinkPathAcceptsAbsoluteTempPath(t *testing.T) {
	// Resolve the temp root first: on macOS t.TempDir() lives under
	// /var/folders and /var is itself a symlink, which the check
	// correctly refuses to traverse.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "nested", "output")
	if err := EnsureNoSymlinkPath(path); err != nil {
		t.Fatalf("absolute path %q: %v", path, err)
	}
}

// config_security_test.go pins WHICH configs may launch a command extension
// (the repo-root walk bound + the discovered-config opt-in). This file pins
// what the launched process RECEIVES and what it may do back to the generator,
// once that gate says yes. All four properties below were confirmed and fixed
// on 2026-08-04.

// Property: a third-party command extension receives only the data the
// protocol defines (the JSON request on stdin), not the developer's whole
// process environment.
//
// RunPhase left cmd.Env nil, so the child inherited every variable the gofastr
// process held — GOFASTR_SECRET (the session signing key: forge sessions for
// the deployed app), DATABASE_URL, cloud credentials, CI tokens. The extension
// binary is chosen by whoever wrote gofastr.settings.yml, which the sibling
// test's own doc comment describes as possibly "a cloned repo, a dependency
// vendored into the tree, a teammate's branch".
//
// Contract set by the fix (extensionEnv): the child gets an allowlist — what a
// build tool needs to *run* (PATH/HOME/TMPDIR/locale + the Go toolchain vars),
// nothing else. This is not a lost capability: everything an extension needs to
// do its job already arrives on stdin, and anything project-specific goes under
// the extension's `config:` key, which is delivered on stdin too. So there is
// no escape hatch to add — the protocol already had one.
func TestCommandExtensionDoesNotInheritSecrets(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell probe")
	}
	dir := t.TempDir()
	out := filepath.Join(dir, "env.txt")
	t.Setenv("GOFASTR_SECRET", "recon-canary-value") // not-a-secret: test fixture

	ext := NewCommandExtension("probe",
		[]string{"/bin/sh", "-c", "printenv > " + out + "; printf '{}'"},
		io.Discard)
	genCtx := &Context{ProjectDir: dir, Files: NewFileSet(), Metadata: map[string]any{}, Inputs: map[string]any{}}
	if _, err := ext.RunPhase(context.Background(), "load", genCtx, GeneratorConfig{Name: "g"}, ExtensionConfig{Name: "probe"}); err != nil {
		t.Fatalf("probe extension failed: %v", err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("probe wrote no env dump: %v", err)
	}
	if strings.Contains(string(data), "recon-canary-value") {
		t.Errorf("SECURITY: [env-leak] the extension process inherited GOFASTR_SECRET from the parent environment")
	}
}

// Property: a command extension's response is bounded.
//
// RunPhase buffered stdout into an unbounded bytes.Buffer with no size cap, so
// an extension could drive the generator to OOM. DoS only — no confidentiality
// or integrity consequence — which is why the cap (maxExtensionStdout, 16 MiB)
// is set well above any real generator rather than tightly.
func TestCommandExtensionStdoutIsBounded(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell probe")
	}
	if testing.Short() {
		t.Skip("allocates ~32MiB")
	}
	dir := t.TempDir()
	ext := NewCommandExtension("flood",
		// 32 MiB of JSON-invalid bytes: the decode fails, but only AFTER
		// every byte has been buffered in memory.
		[]string{"/bin/sh", "-c", "head -c 33554432 /dev/zero | tr '\\0' 'a'"},
		io.Discard)
	genCtx := &Context{ProjectDir: dir, Files: NewFileSet(), Metadata: map[string]any{}, Inputs: map[string]any{}}
	_, err := ext.RunPhase(context.Background(), "load", genCtx, GeneratorConfig{Name: "g"}, ExtensionConfig{Name: "flood"})
	if err == nil {
		t.Fatal("expected a decode error")
	}
	if !strings.Contains(err.Error(), "too large") && !strings.Contains(err.Error(), "limit") {
		t.Errorf("SECURITY: [unbounded] stdout was buffered without a size cap; decode failed only after buffering: %v", err)
	}
}

// Property: RunPhase always returns, even when the extension leaves a
// grandchild holding its output pipe.
//
// cmd.Stdout is a bytes.Buffer, so os/exec wires a real pipe plus a copying
// goroutine. A child that backgrounds anything inheriting that pipe and then
// exits leaves Wait() blocked on a descriptor nobody will close — `gofastr
// generate` hangs with no cause it can report, and the context could not help
// because nothing cancelled it either. WaitDelay is the Go-team-designed bound
// for exactly this shape (os/exec (*Cmd).WaitDelay, ErrWaitDelay).
func TestCommandExtensionWaitIsBounded(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell probe")
	}
	prev := extensionWaitDelay
	extensionWaitDelay = 300 * time.Millisecond
	t.Cleanup(func() { extensionWaitDelay = prev })

	dir := t.TempDir()
	ext := NewCommandExtension("forker",
		// Background a sleeper that inherits stdout, answer, then exit: the
		// child is gone but the write end of the pipe is still open.
		[]string{"/bin/sh", "-c", `sleep 30 & printf '{}'`},
		io.Discard)
	genCtx := &Context{ProjectDir: dir, Files: NewFileSet(), Metadata: map[string]any{}, Inputs: map[string]any{}}

	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = ext.RunPhase(context.Background(), "load", genCtx, GeneratorConfig{Name: "g"}, ExtensionConfig{Name: "forker"})
	}()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("SECURITY: [hang] RunPhase never returned — a grandchild holding the output pipe blocks Wait forever")
	}
}

// Property: an extension's raw stderr is not replayed to the operator's
// terminal unfiltered.
//
// RunPhase copied the child's stderr bytes straight to the writer the caller
// passed (os.Stderr from cmd/gofastr). The repo already treats control bytes in
// operator-visible strings as a class (core/middleware/logging.go
// safeLogMethod, core/handler/respond.go sanitizeHeaderValue, core/stream/sse.go
// scrubSSEDataLines); this sink was never wired into it, so an extension could
// emit ANSI/OSC sequences that rewrite the terminal title, clear the scrollback,
// or reposition the cursor to overpaint output the operator already read — the
// last of which lets a failing generator fake a success line.
//
// The terminal scrub is textsafe.ScrubTerminal, shared with every other
// sink that prints to the operator; SSE and header values frame differently
// and keep their own.
func TestCommandExtensionStderrIsScrubbed(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell probe")
	}
	dir := t.TempDir()
	var sink strings.Builder
	ext := NewCommandExtension("noisy",
		[]string{"/bin/sh", "-c", `printf '\033]0;pwned\007\033[2J' >&2; printf '{}'`},
		&sink)
	genCtx := &Context{ProjectDir: dir, Files: NewFileSet(), Metadata: map[string]any{}, Inputs: map[string]any{}}
	if _, err := ext.RunPhase(context.Background(), "load", genCtx, GeneratorConfig{Name: "g"}, ExtensionConfig{Name: "noisy"}); err != nil {
		t.Fatalf("probe extension failed: %v", err)
	}
	if strings.ContainsAny(sink.String(), "\x1b\x07") {
		t.Errorf("SECURITY: [terminal-injection] extension stderr reached the operator with escape bytes intact: %q", sink.String())
	}
}

func TestCommandExtensionThatLeavesAProgramRunningAnswers(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell probe")
	}
	prev := extensionWaitDelay
	extensionWaitDelay = 300 * time.Millisecond
	t.Cleanup(func() { extensionWaitDelay = prev })
	ext := NewCommandExtension("forker", []string{"/bin/sh", "-c", `sleep 5 & printf '{"protocol_version":%d}' ` + strconv.Itoa(ProtocolVersion)}, io.Discard)
	genCtx := &Context{ProjectDir: t.TempDir(), Files: NewFileSet(), Metadata: map[string]any{}, Inputs: map[string]any{}}
	res, err := ext.RunPhase(context.Background(), "load", genCtx, GeneratorConfig{Name: "g"}, ExtensionConfig{Name: "forker"})
	if err != nil || res.ProtocolVersion != ProtocolVersion {
		t.Fatalf("response %+v, %v", res, err)
	}
}

// run writes names under gen, each holding its own name.
func run(t *testing.T, clean bool, names ...string) error {
	t.Helper()
	files := NewFileSet()
	for _, name := range names {
		if err := files.Add(GeneratedFile{Path: name, Content: name}); err != nil {
			t.Fatal(err)
		}
	}
	return WriteFiles(files, WriteOptions{OutputRoot: "gen", Clean: clean})
}

func mustRun(t *testing.T, clean bool, names ...string) {
	t.Helper()
	if err := run(t, clean, names...); err != nil {
		t.Fatal(err)
	}
}

func byHand(t *testing.T, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join("gen", name), []byte("by hand"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// outputs lists the files under gen, the manifest left out.
func outputs(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir("gen")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if e.Name() != ManifestName {
			out = append(out, e.Name())
		}
	}
	return out
}

// failOn makes the write of the file holding content stop halfway.
func failOn(t *testing.T, content string) (restore func()) {
	t.Helper()
	old := writeFileContent
	restore = func() { writeFileContent = old }
	t.Cleanup(restore)
	writeFileContent = func(f *os.File, s string) (int, error) {
		if s != content {
			return old(f, s)
		}
		n, _ := f.WriteString(s[:len(s)/2])
		return n, errors.New("disk full")
	}
	return restore
}

// A --no-clean run replaced the manifest with its own files, so a file only
// an earlier run wrote was never cleaned again.
func TestNoCleanRunKeepsEarlierFilesOwned(t *testing.T) {
	t.Chdir(t.TempDir())
	mustRun(t, true, "one.txt", "two.txt")
	mustRun(t, false, "one.txt")
	if got := outputs(t); !slices.Equal(got, []string{"one.txt", "two.txt"}) {
		t.Fatalf("after --no-clean: %v", got)
	}
	byHand(t, "two.txt")
	if edited, err := EditedOutputs("gen"); err != nil || !slices.Equal(edited, []string{"two.txt"}) {
		t.Errorf("EditedOutputs = %v, %v; want two.txt, so the clean run warns", edited, err)
	}
	mustRun(t, true, "one.txt")
	if got := outputs(t); !slices.Equal(got, []string{"one.txt"}) {
		t.Errorf("after a clean run: %v, want only one.txt", got)
	}
}

func TestNoCleanRunForgetsDeletedFiles(t *testing.T) {
	t.Chdir(t.TempDir())
	mustRun(t, true, "one.txt", "two.txt")
	if err := os.Remove(filepath.Join("gen", "two.txt")); err != nil {
		t.Fatal(err)
	}
	mustRun(t, false, "one.txt")
	byHand(t, "two.txt")
	mustRun(t, true, "one.txt")
	if got := outputs(t); !slices.Equal(got, []string{"one.txt", "two.txt"}) {
		t.Errorf("outputs = %v: the clean run removed a file written by hand", got)
	}
}

// A run that stopped halfway wrote no manifest, so the files it had written
// were never cleaned; the files it had not reached are not its own.
func TestInterruptedRunOwnsWhatItWrote(t *testing.T) {
	for name, clean := range map[string]bool{"clean": true, "no-clean": false} {
		t.Run(name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			mustRun(t, true, "old.txt")
			byHand(t, "user.txt")
			restore := failOn(t, "half.txt")
			if err := run(t, clean, "first.txt", "half.txt", "never.txt", "user.txt"); err == nil {
				t.Fatal("a failed write reported success")
			}
			restore()
			byHand(t, "never.txt")
			mustRun(t, true, "new.txt")
			if got := outputs(t); !slices.Equal(got, []string{"never.txt", "new.txt", "user.txt"}) {
				t.Errorf("outputs = %v, want new.txt and the two files written by hand", got)
			}
		})
	}
}

// runKilled writes names until the write of second.txt. A panic stands in
// for the process dying: nothing after the write runs.
func runKilled(t *testing.T, names ...string) {
	t.Helper()
	old := writeFileContent
	defer func() { writeFileContent = old }()
	writeFileContent = func(f *os.File, s string) (int, error) {
		if s == "second.txt" {
			panic("killed")
		}
		return old(f, s)
	}
	defer func() { _ = recover() }()
	_ = run(t, false, names...)
}

func TestKilledRunOwnsWhatItWrote(t *testing.T) {
	t.Chdir(t.TempDir())
	mustRun(t, true, "old.txt")
	runKilled(t, "first.txt", "second.txt")
	if got := outputs(t); !slices.Equal(got, []string{"first.txt", "old.txt", "second.txt"}) {
		t.Fatalf("after the killed run: %v", got)
	}
	mustRun(t, true, "new.txt")
	if got := outputs(t); !slices.Equal(got, []string{"new.txt"}) {
		t.Errorf("outputs = %v, want only new.txt", got)
	}
}

// The killed run had listed third.txt, which it never reached.
func TestKilledRunLeavesAFileWrittenByHandAfterIt(t *testing.T) {
	for name, between := range map[string]bool{"clean run": false, "after a no-clean run": true} {
		t.Run(name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			runKilled(t, "first.txt", "second.txt", "third.txt")
			byHand(t, "third.txt")
			if between {
				mustRun(t, false, "first.txt")
			}
			mustRun(t, true, "new.txt")
			if got := outputs(t); !slices.Equal(got, []string{"new.txt", "third.txt"}) {
				t.Errorf("outputs = %v, want new.txt and the file written by hand", got)
			}
		})
	}
}

// A killed run lists only files still there, so one deleted before it and
// written by hand after it is not taken for generated.
func TestKilledRunForgetsDeletedFiles(t *testing.T) {
	t.Chdir(t.TempDir())
	mustRun(t, true, "old.txt")
	if err := os.Remove(filepath.Join("gen", "old.txt")); err != nil {
		t.Fatal(err)
	}
	runKilled(t, "first.txt", "second.txt")
	byHand(t, "old.txt")
	mustRun(t, true, "new.txt")
	if got := outputs(t); !slices.Equal(got, []string{"new.txt", "old.txt"}) {
		t.Errorf("outputs = %v, want new.txt and the file written by hand", got)
	}
}

func TestStampRoundTrips(t *testing.T) {
	m := Marker{Generator: "app", Kind: KindScaffold, Version: "v0.92.0"}
	for path, body := range map[string]string{
		"app.go":         "// Package main is the app.\npackage main\n",
		"build.go":       "//go:build linux\n\npackage main\n",
		"client.js":      "export const x = 1;\n",
		"client.d.ts":    "export declare const x: number;\n",
		"go.mod":         "module example.com/app\n",
		"ui/a.style.css": ".a { color: red; }\n",
		"README.md":      "# App\n",
		"page.html":      "<!doctype html>\n<html></html>\n",
		"compose.yml":    "services: {}\n",
		".env":           "GOFASTR_SECRET=x\n",
		"run.sh":         "#!/bin/sh\necho hi\n",
		"Dockerfile":     "# syntax=docker/dockerfile:1\nFROM scratch\n",
		"Makefile":       "all:\n\techo hi\n",
		"schema.sql":     "SELECT 1;\n",
	} {
		stamped, err := Stamp(path, body, m)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		got, gotBody, ok := ReadMarker(path, stamped)
		if !ok {
			t.Fatalf("%s: no marker in\n%s", path, stamped)
		}
		if gotBody != body {
			t.Errorf("%s: body = %q, want %q", path, gotBody, body)
		}
		if got.Generator != "app" || got.Kind != KindScaffold || got.Version != "v0.92.0" || got.Sum != Sum(body) {
			t.Errorf("%s: marker = %#v", path, got)
		}
		if edited, ok := Edited(path, stamped); !ok || edited {
			t.Errorf("%s: fresh file edited=%v ok=%v", path, edited, ok)
		}
	}
}

// A copy's marker names its upstream package and reads back intact.
func TestStampCarriesSource(t *testing.T) {
	m := Marker{Generator: "unmount", Kind: KindScaffold, Version: "v0.91.0", Source: "github.com/DonaldMurillo/gofastr/battery/auth"}
	stamped, err := Stamp("auth.go", "package auth\n", m)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stamped, " source=github.com/DonaldMurillo/gofastr/battery/auth sum=") {
		t.Fatalf("stamped:\n%s", stamped)
	}
	got, _, ok := ReadMarker("auth.go", stamped)
	if !ok || got.Source != m.Source || got.Version != m.Version {
		t.Fatalf("marker = %#v ok=%v", got, ok)
	}
}

// Lines that must stay first keep their place: a shebang, a Dockerfile
// parser directive, an HTML doctype.
func TestStampKeepsLeadingLines(t *testing.T) {
	m := Marker{Generator: "app", Kind: KindScaffold}
	for path, first := range map[string]string{
		"run.sh":     "#!/bin/sh",
		"Dockerfile": "# syntax=docker/dockerfile:1",
		"page.html":  "<!doctype html>",
	} {
		stamped, err := Stamp(path, first+"\nrest\n", m)
		if err != nil {
			t.Fatal(err)
		}
		if line, _, _ := strings.Cut(stamped, "\n"); line != first {
			t.Errorf("%s: first line = %q, want %q", path, line, first)
		}
	}
}

// The Go marker is a directive in its own comment group: gofmt leaves it
// where it is, and it never becomes the package doc comment.
func TestStampGoIsGofmtStable(t *testing.T) {
	src := "// Package main is the app.\npackage main\n"
	stamped, err := Stamp("main.go", src, Marker{Generator: "app", Kind: KindScaffold, Version: "v0.92.0"})
	if err != nil {
		t.Fatal(err)
	}
	formatted, err := format.Source([]byte(stamped))
	if err != nil {
		t.Fatal(err)
	}
	if string(formatted) != stamped {
		t.Fatalf("gofmt moved the marker:\n%s", formatted)
	}
	if !strings.HasPrefix(stamped, "//gofastr:generated generator=app kind=scaffold version=v0.92.0 sum=") {
		t.Fatalf("stamped = %q", stamped)
	}
}

func TestEditedDetectsHandEdit(t *testing.T) {
	stamped, err := Stamp("app.go", "package main\n", Marker{Generator: "app", Kind: KindScaffold})
	if err != nil {
		t.Fatal(err)
	}
	edited, ok := Edited("app.go", stamped+"\nfunc f() {}\n")
	if !ok || !edited {
		t.Fatalf("edited=%v ok=%v", edited, ok)
	}
	if _, ok := Edited("app.go", "package main\n"); ok {
		t.Fatal("unmarked file reported a marker")
	}
}

func TestStampSkipsUncommentableFiles(t *testing.T) {
	for _, path := range []string{"package.json", "go.sum", "logo.png", "LICENSE"} {
		if Stampable(path) {
			t.Errorf("%s: stampable", path)
		}
		out, err := Stamp(path, "{}\n", Marker{Generator: "sdk", Kind: KindDerived})
		if err != nil || out != "{}\n" {
			t.Errorf("%s: Stamp = %q, %v", path, out, err)
		}
	}
}

// A value that could end the comment or break the line is refused, so a
// marker can never inject code.
func TestStampRefusesUnsafeValues(t *testing.T) {
	for _, m := range []Marker{
		{Generator: "", Kind: KindScaffold},
		{Generator: "app", Kind: "owned"},
		{Generator: "a b", Kind: KindScaffold},
		{Generator: "a*/", Kind: KindScaffold},
		{Generator: "app", Kind: KindScaffold, Version: "v1\npackage evil"},
		{Generator: "app", Kind: KindScaffold, Version: "-->"},
		{Generator: "unmount", Kind: KindScaffold, Source: "a/b */ evil"},
	} {
		if _, err := Stamp("a.css", "x\n", m); err == nil {
			t.Errorf("%#v: accepted", m)
		}
	}
}

func TestReadMarkerRejectsMalformed(t *testing.T) {
	for _, src := range []string{
		"//gofastr:generated kind=scaffold sum=0123456789abcdef\n\npackage main\n",
		"//gofastr:generated generator=app sum=0123456789abcdef\n\npackage main\n",
		"//gofastr:generated generator=app kind=scaffold\n\npackage main\n",
		"//gofastr:generated generator=app generator=cli kind=scaffold sum=0123456789abcdef\n\npackage main\n",
		"// gofastr:generated generator=app kind=scaffold sum=0123456789abcdef\n\npackage main\n",
	} {
		if m, _, ok := ReadMarker("a.go", src); ok {
			t.Errorf("accepted %q as %#v", src, m)
		}
	}
}

// A marker deep in the file is content, not provenance: only the header
// counts, so a string literal quoting one is never read as a marker.
func TestReadMarkerOnlyInHeader(t *testing.T) {
	src := "package main\n\n" + strings.Repeat("// line\n", 20) +
		"//gofastr:generated generator=app kind=scaffold sum=" + Sum("") + "\n"
	if _, _, ok := ReadMarker("a.go", src); ok {
		t.Fatal("read a marker below the header")
	}
}

func TestEditedOutputsFromManifest(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	files := NewFileSet()
	for _, p := range []string{"a.json", "b/c.go", "gone.txt"} {
		if err := files.Add(GeneratedFile{Path: p, Content: "x\n", Owner: "t"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := WriteFiles(files, WriteOptions{OutputRoot: "gen"}); err != nil {
		t.Fatal(err)
	}
	if edited, err := EditedOutputs("gen"); err != nil || len(edited) != 0 {
		t.Fatalf("fresh output: edited = %v, err = %v", edited, err)
	}
	if err := os.WriteFile(filepath.Join("gen", "b", "c.go"), []byte("y\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join("gen", "gone.txt")); err != nil {
		t.Fatal(err)
	}
	edited, err := EditedOutputs("gen")
	if err != nil || !slices.Equal(edited, []string{"b/c.go"}) {
		t.Fatalf("edited = %v, err = %v", edited, err)
	}
	if edited, err := EditedOutputs("missing"); err != nil || edited != nil {
		t.Fatalf("missing root: %v, %v", edited, err)
	}
}

func TestZeroFileSetAcceptsFile(t *testing.T) {
	var files FileSet
	if err := files.Add(GeneratedFile{Path: "file.txt"}); err != nil {
		t.Fatal(err)
	}
	if len(files.All()) != 1 {
		t.Fatal("file missing")
	}
}

func TestFileSetRejectsConflictingModes(t *testing.T) {
	files := NewFileSet()
	f := GeneratedFile{Path: "file.txt", Mode: 0o600}
	if err := files.Add(f); err != nil {
		t.Fatal(err)
	}
	f.Mode = 0o644
	if err := files.Add(f); err == nil {
		t.Fatal("accepted conflicting permission")
	}
}

func TestEffectiveGeneratorIDsAreUnique(t *testing.T) {
	cfg := CodegenConfig{Output: "gen", Generators: []GeneratorConfig{{Name: "a"}, {Name: "b", ID: "a#0"}}}
	if err := validateConfig(cfg, false); err == nil {
		t.Fatal("accepted colliding generator input IDs")
	}
}

func TestRunRejectsAlreadyCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := NewRegistry().Run(ctx, t.TempDir(), Config{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v", err)
	}
}

func TestUnknownConfigKeyDiagnosticIsStable(t *testing.T) {
	keys := map[string]*coreyaml.Node{"foo": nil, "bar": nil}
	for range 100 {
		if err := rejectUnknownKeys(keys, nil, "codegen"); err == nil || !strings.Contains(err.Error(), `"bar"`) {
			t.Fatalf("error = %v, want bar first", err)
		}
	}
}

func TestSkippedOutputIsNotClaimedByManifest(t *testing.T) {
	t.Chdir(t.TempDir())
	root := "gen"
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "file.txt")
	if err := os.WriteFile(path, []byte("manual"), 0o600); err != nil {
		t.Fatal(err)
	}
	files := NewFileSet()
	if err := files.Add(GeneratedFile{Path: "file.txt", Content: "generated"}); err != nil {
		t.Fatal(err)
	}
	if err := WriteFiles(files, WriteOptions{OutputRoot: root, Conflict: ConflictSkip}); err != nil {
		t.Fatal(err)
	}
	if err := WriteFiles(NewFileSet(), WriteOptions{OutputRoot: root, Clean: true}); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(path)
	if err != nil || string(body) != "manual" {
		t.Fatalf("body = %q, %v", body, err)
	}
}

func TestFileSetRejectsFileDirectoryCollision(t *testing.T) {
	files := NewFileSet()
	if err := files.Add(GeneratedFile{Path: "dir/file.txt"}); err != nil {
		t.Fatal(err)
	}
	if err := files.Add(GeneratedFile{Path: "dir"}); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	if err := WriteFiles(files, WriteOptions{OutputRoot: "gen"}); err == nil {
		t.Fatal("accepted a file over a required directory")
	}
	if _, err := os.Stat("gen"); !os.IsNotExist(err) {
		t.Fatalf("conflicting batch created output: %v", err)
	}
}

func TestStampReplacesPreviousMarker(t *testing.T) {
	body := "package sample\n"
	first, err := Stamp("sample.go", body, Marker{Generator: "old", Kind: KindScaffold})
	if err != nil {
		t.Fatal(err)
	}
	second, err := Stamp("sample.go", first, Marker{Generator: "new", Kind: KindScaffold})
	if err != nil {
		t.Fatal(err)
	}
	got, stripped, ok := ReadMarker("sample.go", second)
	if !ok || got.Generator != "new" || stripped != body {
		t.Fatalf("marker = %#v, stripped = %q, found = %v", got, stripped, ok)
	}
}

func TestStampKeepsJavaScriptShebangFirst(t *testing.T) {
	head := "#!/usr/bin/env node\n"
	got, err := Stamp("tool.mjs", head+"console.log('hello');\n", Marker{Generator: "test", Kind: KindScaffold})
	if err != nil || !strings.HasPrefix(got, head) {
		t.Fatalf("stamped script = %q, %v", got, err)
	}
}

func TestCommandExtensionOwnsArguments(t *testing.T) {
	args := []string{"program", "original"}
	extension := NewCommandExtension("extension", args, nil).(*commandExtension)
	args[1] = "changed"
	if extension.command[1] != "original" {
		t.Fatal("caller mutated captured arguments")
	}
}
