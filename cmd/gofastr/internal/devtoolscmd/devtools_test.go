package devtoolscmd

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

func run(t *testing.T, args ...string) (code int, output string) {
	t.Helper()
	output = clitest.CovT_capOutput(t, func() {
		code = clitest.CovT_capExit(t, func() { RunDevtools(args) })
	})
	return code, output
}

func names(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func TestDevtoolsWritesTheExtension(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "new", "ext")
	for _, round := range []string{"first run", "rewrite in place"} {
		code, out := run(t, dir)
		if code != -1 || !strings.Contains(out, dir) || !strings.Contains(out, "chrome://extensions") {
			t.Fatalf("%s: exit %d, output:\n%s", round, code, out)
		}
		want := []string{"devtools.html", "devtools.js", "icon-128.png", "icon-16.png", "icon-32.png", "icon-48.png", "manifest.json", "page.js", "panel.html", "panel.js"}
		if got := names(t, dir); !slices.Equal(got, want) {
			t.Fatalf("%s: files = %v, want %v", round, got, want)
		}
		if err := os.WriteFile(filepath.Join(dir, "panel.js"), []byte("old"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	code, _ := run(t, dir)
	body, err := os.ReadFile(filepath.Join(dir, "panel.js"))
	if err != nil || code != -1 || string(body) == "old" {
		t.Errorf("a rerun left the old panel.js: exit %d, %v", code, err)
	}
}

func TestDevtoolsDefaultDirectory(t *testing.T) {
	data, home := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for _, tc := range []struct{ name, xdg, want string }{
		{"XDG_DATA_HOME", data, filepath.Join(data, "gofastr", "devtools")},
		{"unset", "", filepath.Join(home, ".local", "share", "gofastr", "devtools")},
		{"relative XDG_DATA_HOME", "data", filepath.Join(home, ".local", "share", "gofastr", "devtools")},
	} {
		t.Setenv("XDG_DATA_HOME", tc.xdg)
		if code, out := run(t); code != -1 || !slices.Contains(names(t, tc.want), "manifest.json") {
			t.Errorf("%s: exit %d, nothing in %s; output:\n%s", tc.name, code, tc.want, out)
		}
	}
}

func TestDevtoolsRefusesAnotherDirectory(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"a project":         {"main.go": "package main"},
		"another extension": {"manifest.json": `{"name":"Other"}`},
		"a broken manifest": {"manifest.json": `{`},
	} {
		dir := t.TempDir()
		for file, body := range files {
			if err := os.WriteFile(filepath.Join(dir, file), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		before := names(t, dir)
		code, out := run(t, dir)
		if code != 1 || !strings.Contains(out, "not empty") || !slices.Equal(names(t, dir), before) {
			t.Errorf("%s: exit %d, files %v, output:\n%s", name, code, names(t, dir), out)
		}
	}
}

func TestDevtoolsFinishesAnInterruptedRun(t *testing.T) {
	files, err := extensionFiles("v1.2.3")
	if err != nil {
		t.Fatal(err)
	}
	for _, left := range []string{files[0].name, "." + files[0].name + ".tmp-0123456789abcdef"} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, left), files[0].body, 0o644); err != nil {
			t.Fatal(err)
		}
		code, out := run(t, dir)
		got := slices.DeleteFunc(names(t, dir), func(name string) bool { return strings.Contains(name, ".tmp-") })
		if code != -1 || len(got) != len(files) {
			t.Errorf("after a run that left %s: exit %d, files %v, output:\n%s", left, code, got, out)
		}
	}
}

func TestDevtoolsTakesAFolderTheFinderOpened(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".DS_Store"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if code, out := run(t, dir); code != -1 {
		t.Errorf("exit %d, output:\n%s", code, out)
	}
}

func TestDevtoolsUsage(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		why  string
		args []string
	}{
		{"--dir", []string{"--dir"}},
		{"--dir", []string{"--dir=" + dir}},
		{"one directory", []string{dir, "second"}},
		{"is empty", []string{""}},
		{"-x", []string{"-x"}},
		{"--zip needs a value", []string{"--zip"}},
		{"--zip needs a value", []string{"--version=v1.2.3"}},
		{dir, []string{"--zip=a.zip", dir}},
		{dir, []string{dir, "--zip=a.zip"}},
	} {
		if code, out := run(t, tc.args...); code != 2 || !strings.Contains(out, tc.why) || !strings.Contains(out, "Usage: gofastr devtools") {
			t.Errorf("%q: exit %d, output:\n%s", tc.args, code, out)
		}
	}
	if code, out := run(t, dir, "--help"); code != -1 || !strings.Contains(out, "$XDG_DATA_HOME/gofastr/devtools") {
		t.Errorf("--help: exit %d, output:\n%s", code, out)
	}
	if got := names(t, dir); len(got) != 0 {
		t.Errorf("a usage error or --help wrote %v", got)
	}
}

func TestExtensionAsksForNoPermission(t *testing.T) {
	files, err := extensionFiles("v1.2.3")
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(files[0].body, &m); files[0].name != "manifest.json" || err != nil {
		t.Fatalf("%s: %v", files[0].name, err)
	}
	allowed := []string{"manifest_version", "name", "description", "version", "version_name", "devtools_page", "icons"}
	for key := range m {
		if !slices.Contains(allowed, key) {
			t.Errorf("the manifest declares %q: the panel reads the inspected page through DevTools and needs no access of its own", key)
		}
	}
	if m["version"] != "1.2.3" || m["version_name"] != "v1.2.3" || m["manifest_version"] != 3.0 {
		t.Errorf("manifest = %v", m)
	}
}

var eventName = regexp.MustCompile(`CustomEvent\(\s*['"]([a-z-]+:[a-z-]+)['"]|['"](fui:[a-z-]+)['"]`)

//gofastr:test-reads /core-ui/**/*.js /core-ui/**/*.go /framework/**/*.js /framework/**/*.go /battery/**/*.js /battery/**/*.go
func TestRecorderKnowsEveryRuntimeEvent(t *testing.T) {
	recorder, err := scripts.ReadFile("extension/page.js")
	if err != nil {
		t.Fatal(err)
	}
	fired := map[string]string{}
	for _, tree := range []string{"core-ui", "framework", "battery"} {
		if err := addEvents(fired, filepath.Join("..", "..", "..", "..", tree)); err != nil {
			t.Fatal(err)
		}
	}
	if len(fired) < 15 {
		t.Fatalf("found only %v; the walk lost the scripts", fired)
	}
	for name, path := range fired {
		if !strings.Contains(string(recorder), "'"+name+"'") {
			t.Errorf("%s fires %s, which the Events tab does not record: add it to EVENTS in extension/page.js", path, name)
		}
	}
}

// addEvents maps each prefixed event the scripts under tree fire, those in Go strings too, to a file that fires it.
func addEvents(fired map[string]string, tree string) error {
	return filepath.WalkDir(tree, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && slices.Contains([]string{"testdata", "node_modules", "dist"}, d.Name()) {
			return fs.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".js") && !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		body, err := os.ReadFile(path)
		for _, m := range eventName.FindAllStringSubmatch(string(body), -1) {
			fired[m[1]+m[2]] = path
		}
		return err
	})
}

func TestNumericVersion(t *testing.T) {
	for in, want := range map[string]string{
		"v0.103.0": "0.103.0", "1.2.3": "1.2.3", "v1.2.3-rc.1": "1.2.3",
		"v0.0.0-20261222000000-abcdef": "0.0.0", "dev": "0.0.0", "": "0.0.0", "v1.99999.0": "0.0.0",
	} {
		if got := numericVersion(in); got != want {
			t.Errorf("numericVersion(%q) = %q, want %q", in, got, want)
		}
	}
}
