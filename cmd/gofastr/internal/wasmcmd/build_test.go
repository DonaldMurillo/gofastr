package wasmcmd

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/wasmhost"
)

func compiled(t *testing.T, target, wasm string) *Compiled {
	t.Helper()
	return &Compiled{
		Options: Options{Target: target, Output: filepath.Join(t.TempDir(), "out")},
		app:     wasmhost.App{Name: "app", Wasm: []byte(wasm)},
	}
}

func mustWrite(t *testing.T, c *Compiled) (kept []string) {
	t.Helper()
	kept, err := c.Write()
	if err != nil {
		t.Fatal(err)
	}
	return kept
}

func names(t *testing.T, dir string) (out []string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func TestABrowserBuildReplacesTheLastOne(t *testing.T) {
	c := compiled(t, "browser", "one")
	mustWrite(t, c)
	first := names(t, c.Output)
	own := filepath.Join(c.Output, "robots.txt")
	if err := os.WriteFile(own, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	c.app.Wasm = []byte("two")
	mustWrite(t, c)
	second := names(t, c.Output)
	if len(second) != len(first)+1 || !slices.Contains(second, "robots.txt") || slices.Contains(second, first[1]) {
		t.Errorf("first %q, then %q", first, second)
	}
}

func TestAWorkerBuildKeepsTheProjectsConfig(t *testing.T) {
	c := compiled(t, "cloudflare", "one")
	if kept := mustWrite(t, c); len(kept) != 0 {
		t.Errorf("the first build kept %q", kept)
	}
	config := filepath.Join(c.Output, "wrangler.jsonc")
	if err := os.WriteFile(config, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	c.app.Wasm = []byte("two")
	if kept := mustWrite(t, c); !slices.Equal(kept, []string{"wrangler.jsonc"}) {
		t.Errorf("the second build kept %q", kept)
	}
	for name, want := range map[string]string{"wrangler.jsonc": "mine", "app.wasm": "two"} {
		if got, err := os.ReadFile(filepath.Join(c.Output, name)); err != nil || string(got) != want {
			t.Errorf("%s holds %q, %v", name, got, err)
		}
	}
}

// TestABuildReplacesOnlyWhatABuildWrote puts the project's files where each
// build writes, beside an earlier build and without one.
func TestABuildReplacesOnlyWhatABuildWrote(t *testing.T) {
	for _, own := range []struct{ target, name string }{
		{"browser", "index.html"}, {"browser", "404.html"}, {"browser", "sw.js"}, {"cloudflare", "worker.mjs"}, {"cloudflare", "app.wasm"},
	} {
		c := compiled(t, own.target, "one")
		if err := os.MkdirAll(c.Output, 0o700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(c.Output, own.name)
		if err := os.WriteFile(path, []byte("\x00asm mine"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, early := Preflight(c.Options)
		_, err := c.Write()
		got, readErr := os.ReadFile(path)
		if early == nil || err == nil || !strings.Contains(err.Error(), own.name) || string(got) != "\x00asm mine" {
			t.Errorf("%s holds %q, %v; Preflight: %v, Write: %v", own.name, got, readErr, early, err)
		}
		if len(names(t, c.Output)) != 1 {
			t.Errorf("a refused build wrote %q", names(t, c.Output))
		}
	}
}

func TestABuildWritesThroughNoLink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks")
	}
	c := compiled(t, "browser", "one")
	mustWrite(t, c)
	worker, outside := filepath.Join(c.Output, "sw.js"), filepath.Join(t.TempDir(), "outside")
	if err := errors.Join(os.Rename(worker, outside), os.Symlink(outside, worker)); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(outside)
	if err != nil {
		t.Fatal(err)
	}
	c.app.Wasm = []byte("two")
	mustWrite(t, c)
	after, err := os.ReadFile(outside)
	written, readErr := os.ReadFile(worker)
	if err != nil || readErr != nil || string(after) != string(before) || string(written) == string(before) {
		t.Errorf("the build wrote the file its link names: %v (%v, %v)", string(after) != string(before), err, readErr)
	}
}

func TestAWorkerOverTheLimitIsNotWritten(t *testing.T) {
	c := compiled(t, "cloudflare", strings.Repeat("x", WorkerLimit))
	if _, err := c.Write(); err == nil || !strings.Contains(err.Error(), "64.0 MiB") {
		t.Errorf("Write: %v", err)
	}
	if _, err := os.Stat(c.Output); !os.IsNotExist(err) {
		t.Errorf("it left %s: %v", c.Output, err)
	}
}

// TestPreflightKnowsWhatABuildWrites compares its names with a build's files.
func TestPreflightKnowsWhatABuildWrites(t *testing.T) {
	for _, target := range Targets {
		c := compiled(t, target, "one")
		mustWrite(t, c)
		if _, err := Preflight(c.Options); err != nil {
			t.Errorf("a second build for %s is refused: %v", target, err)
		}
		for _, name := range names(t, c.Output) {
			if name == "wrangler.jsonc" || builtName.MatchString(name) {
				continue
			}
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, name), []byte("mine"), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := Preflight(Options{Target: target, Output: dir}); err == nil {
				t.Errorf("Preflight for %s misses %s", target, name)
			}
		}
	}
}

func TestTheBrowserEnvironmentComesFromTheFile(t *testing.T) {
	c := compiled(t, "browser", "one")
	c.EnvFile = filepath.Join(t.TempDir(), "app.env")
	if err := os.WriteFile(c.EnvFile, []byte("GREETING=\"hello there\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, c)
	if sw, err := os.ReadFile(filepath.Join(c.Output, "sw.js")); err != nil || !strings.Contains(string(sw), `"GREETING":"hello there"`) {
		t.Errorf("sw.js has no GREETING, %v", err)
	}
	c.EnvFile += ".missing"
	if _, err := c.Write(); err == nil {
		t.Error("a missing env file was ignored")
	}
}
