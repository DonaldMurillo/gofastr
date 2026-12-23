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
	const imports = `import test from "node:test"; import assert from "node:assert/strict"; import {Worker} from "node:worker_threads";` + "\n"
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
		"it does not load": {main: `import "./missing.mjs";`, limit: time.Minute, want: "missing.mjs"},
		"a test never ends": {
			main: `console.log("started"); test("waits", () => new Promise(() => setInterval(() => {}, 1000)));`, limit: 5 * time.Second, want: "started",
		},
		"a worker ends first": {
			main: `test("fails", async () => {
				const code = await new Promise((done) => new Worker("process.exit(0)", {eval: true}).on("exit", done));
				assert.equal(code, 7, "the worker is not the script");
			});`, limit: time.Minute, want: "the worker is not the script",
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "main.test.mjs"), []byte(imports+c.main), 0o600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), c.limit)
			defer cancel()
			err := script(ctx, node, dir, "main.test.mjs", c.flags...)
			if c.want == "" && err != nil {
				t.Fatalf("its tests passed, but: %v", err)
			}
			if c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
				t.Fatalf("got %v, want an error with %q", err, c.want)
			}
		})
	}
}
