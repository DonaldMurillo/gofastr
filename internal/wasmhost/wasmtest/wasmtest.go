// Package wasmtest compiles programs for js/wasm in tests and runs JavaScript
// in Node beside them.
package wasmtest

import (
	"bytes"
	"context"
	_ "embed"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/testinputs"
	"github.com/DonaldMurillo/gofastr/internal/wasmhost"
	"golang.org/x/mod/semver"
)

// minNode is the first Node that has node:sqlite without a flag to ask for it.
const minNode = "v22.13.0"

// Node returns the path of a Node new enough for these tests. Without one it
// skips the test, or fails it where GOFASTR_REQUIRE_NODE is set, as in CI.
func Node(t testing.TB) string {
	t.Helper()
	give := t.Skipf
	if os.Getenv("GOFASTR_REQUIRE_NODE") != "" {
		give = t.Fatalf
	}
	node, err := exec.LookPath("node")
	if err != nil {
		give("no node on PATH: %v", err)
	}
	have := strings.TrimSpace(run(t, nil, node, "--version"))
	if semver.Compare(have, minNode) < 0 {
		give("node is %s, these tests need %s", have, minNode)
	}
	return node
}

// Target is the environment that has go build for WebAssembly.
var Target = []string{"GOOS=js", "GOARCH=wasm", "CGO_ENABLED=0"}

// Build compiles the main package pkg, a path from the test's directory, for
// js/wasm.
func Build(t testing.TB, pkg string) wasmhost.App {
	t.Helper()
	out := filepath.Join(t.TempDir(), "app.wasm")
	testinputs.Command(t, pkg, Target...)
	run(t, Target, "go", "build", "-trimpath", "-ldflags=-s -w", "-o", out, pkg)
	wasm, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	root := strings.TrimSpace(run(t, nil, "go", "env", "GOROOT"))
	exec, err := os.ReadFile(filepath.Join(root, "lib", "wasm", "wasm_exec.js"))
	if err != nil {
		t.Fatal(err)
	}
	return wasmhost.App{Name: filepath.Base(pkg), Wasm: wasm, WasmExec: exec}
}

// Run writes files to a new directory and runs main, one of them, in Node.
// The test fails with what it printed when it exits with an error. Node ends
// once every node:test test has, though a Go program it started never does.
func Run(t testing.TB, files map[string][]byte, main string) {
	t.Helper()
	node, dir := Node(t), t.TempDir()
	for name, data := range files {
		//gofastr:allow(worldreadable) test scripts in the test's own directory
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run(t, []string{"NODE_NO_WARNINGS=1"}, node, "--test-force-exit", filepath.Join(dir, main))
}

// StaticHost serves files the way a plain static host does: a path it has no
// file for answers 404 with 404.html.
func StaticHost(files map[string][]byte) http.Handler {
	types := map[string]string{".html": "text/html; charset=utf-8", ".js": "text/javascript"}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/")
		if name == "" {
			name = "index.html"
		}
		status := http.StatusOK
		if files[name] == nil {
			name, status = "404.html", http.StatusNotFound
		}
		if ct := types[path.Ext(name)]; ct != "" {
			w.Header().Set("Content-Type", ct)
		}
		w.WriteHeader(status)
		_, _ = w.Write(files[name])
	})
}

//go:embed workerd.mjs
var workerd []byte

// Worker runs test in Node with a's Cloudflare build. test imports the Worker
// from ./worker.mjs and a stand-in for the platform from ./workerd.mjs.
func Worker(t testing.TB, a wasmhost.App, test string) {
	t.Helper()
	files, err := wasmhost.Cloudflare(a)
	if err != nil {
		t.Fatal(err)
	}
	host := string(files["worker.mjs"])
	for from, to := range map[string]string{
		`import {DurableObject} from "cloudflare:workers";`: `import {DurableObject} from "./workerd.mjs";`,
		`import gofastrApp from "./app.wasm";`:              `import {app as gofastrApp} from "./workerd.mjs";`,
		`import gofastrSQLiteModule from "./sqlite3.wasm";`: `import {sqlite as gofastrSQLiteModule} from "./workerd.mjs";`,
	} {
		if !strings.Contains(host, from) {
			t.Fatalf("worker.mjs has no line %s", from)
		}
		host = strings.Replace(host, from, to, 1)
	}
	files["worker.mjs"], files["workerd.mjs"], files["worker.test.mjs"] = []byte(host), workerd, []byte(test)
	Run(t, files, "worker.test.mjs")
}

// run returns what the command wrote to its standard output.
func run(t testing.TB, env []string, name string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env, cmd.WaitDelay = append(os.Environ(), env...), 5*time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("%s %s: %v\n%s%s", name, strings.Join(args, " "), err, stdout.Bytes(), stderr.Bytes())
	}
	return stdout.String()
}
