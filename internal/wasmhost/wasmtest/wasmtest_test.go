package wasmtest

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestScriptEndsWhenItsTestsDo(t *testing.T) {
	node := Node(t)
	const imports = `import test from "node:test"; import assert from "node:assert/strict"; import {Worker} from "node:worker_threads"; import {fork} from "node:child_process";` + "\n"
	for name, c := range map[string]struct {
		main  string
		flags []string
		limit time.Duration
		want  string
	}{
		"a thread still compiles": {
			main: `test("passes", () => {
				const hot = (n) => { let sum = 0; for (let i = 0; i < n; i++) sum += i % 7; return sum; };
				for (let i = 0; i < 3000; i++) hot(2000);
			});`,
			flags: []string{"--concurrent-recompilation-delay=600000"}, limit: 30 * time.Second,
		},
		"a test fails":     {main: `test("fails", () => assert.equal(1, 2, "one is not two"));`, limit: time.Minute, want: "one is not two"},
		"it exits early":   {main: `test("ends", () => process.exit(3));`, limit: time.Minute, want: "exit status"},
		"it has no tests":  {main: `console.log("nothing here");`, limit: time.Minute, want: "nothing here"},
		"it does not load": {main: `import "./missing.mjs";`, limit: time.Minute, want: "missing.mjs"},
		"it waits, then adds a test that fails": {
			main:  `test("passes", () => {}); await new Promise((done) => setTimeout(done, 300)); test("fails", () => assert.fail());`,
			limit: time.Minute, want: "top level",
		},
		"it is the main module":        {main: `test("fails", () => assert.equal(import.meta.main, false, "not a mere import"));`, limit: time.Minute, want: "not a mere import"},
		"it ends before its tests run": {main: `test("fails", () => assert.fail()); process.exit(0);`, limit: time.Minute, want: "top level"},
		"a test never ends": {
			main: `console.log("started"); test("waits", () => new Promise(() => setInterval(() => {}, 1000)));`, limit: 5 * time.Second, want: "started",
		},
		"a child process ends first": {
			main: `if (process.argv[2]) process.exit(3);
			console.log("started");
			test("waits", async () => {
				console.log("the child gave", await new Promise((done) => fork(import.meta.filename, ["child"]).on("exit", done)));
				await new Promise(() => setInterval(() => {}, 1000));
			});`, limit: 5 * time.Second, want: "the child gave 3",
		},
		"a worker ends first": {
			main: `test("fails", async () => {
				const code = await new Promise((done) => new Worker("process.exit(0)", {eval: true}).on("exit", done));
				assert.equal(code, 7, "the worker is not the script");
			});`, limit: time.Minute, want: "the worker is not the script",
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := scriptDir(t, imports+c.main)
			ctx, cancel := context.WithTimeout(t.Context(), c.limit)
			defer cancel()
			err := script(ctx, node, dir, "main.test.mjs", c.flags...)
			if c.want == "" && (err != nil || ctx.Err() != nil) {
				t.Fatalf("its tests passed, but: %v, %v", err, ctx.Err())
			}
			if c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
				t.Fatalf("got %v, want an error with %q", err, c.want)
			}
			if own, _ := os.ReadFile(filepath.Join(dir, "exit.cjs")); string(own) != "its own" {
				t.Fatalf("the script's own exit.cjs is now %q", own)
			}
		})
	}
}

// scriptDir returns a new directory with script in it, and files of its own
// under the names the runner gives its hook and exit code.
func scriptDir(t *testing.T, script string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range map[string]string{"main.test.mjs": script, "exit-code": "0", "exit.cjs": "its own"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}
