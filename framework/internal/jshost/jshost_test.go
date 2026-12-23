//go:build !js

package jshost

import (
	"os"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/wasmhost"
	"github.com/DonaldMurillo/gofastr/internal/wasmhost/wasmtest"
)

// TestServesAJavaScriptHost runs testdata/app in Node behind the script every
// host uses.
//
//gofastr:test-reads framework/internal/jshost/
//gofastr:test-reads internal/jspromise/
func TestServesAJavaScriptHost(t *testing.T) {
	wasmtest.Node(t)
	script, err := os.ReadFile("testdata/host.test.mjs")
	if err != nil {
		t.Fatal(err)
	}
	app := wasmtest.Build(t, "./testdata/app")
	worker, err := wasmhost.Cloudflare(app)
	if err != nil {
		t.Fatal(err)
	}
	wasmtest.Run(t, map[string][]byte{
		"app.wasm": app.Wasm, "sqlite3.wasm": worker["sqlite3.wasm"],
		"host.test.mjs": wasmhost.TestHost(app, string(script)),
	}, "host.test.mjs")
}

// TestStartRefusesTLS has a Config.TLS, which nothing would use here.
//
//gofastr:test-reads framework/internal/jshost/
//gofastr:test-reads internal/jspromise/
func TestStartRefusesTLS(t *testing.T) {
	wasmtest.Node(t)
	app := wasmtest.Build(t, "./testdata/tls")
	worker, err := wasmhost.Cloudflare(app)
	if err != nil {
		t.Fatal(err)
	}
	script := wasmhost.TestHost(app, `import test from "node:test";
import assert from "node:assert/strict";
import {readFileSync} from "node:fs";
const [app, sqliteModule] = ["app", "sqlite3"].map((name) => new WebAssembly.Module(readFileSync(import.meta.dirname + "/" + name + ".wasm")));
test("refuses Config.TLS", () => assert.rejects(gofastrBoot({host: "test", app, sqliteModule, store: gofastrMemoryStore(), env: {}, address: "app.test:443"}), /Config\.TLS/));
`)
	wasmtest.Run(t, map[string][]byte{"app.wasm": app.Wasm, "sqlite3.wasm": worker["sqlite3.wasm"], "tls.test.mjs": script}, "tls.test.mjs")
}
