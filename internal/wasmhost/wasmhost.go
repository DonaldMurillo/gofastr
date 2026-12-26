// Package wasmhost holds the JavaScript around an app compiled to WebAssembly,
// its file system, SQLite and request bridge, and writes the files of a browser
// or Cloudflare build from it.
package wasmhost

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/DonaldMurillo/gofastr/internal/gzembed"
)

//go:embed js/*.js js/boot.html
var assets embed.FS

//go:generate go run ../gzembed/cmd/packembed -out vendor/sqlite3.wasm.gz vendor/sqlite3.wasm

//go:embed vendor/sqlite3.wasm.gz
var sqliteWasmGZ []byte

var (
	sqliteWasmOnce sync.Once
	sqliteWasmRaw  []byte
)

func sqliteWasmBytes() []byte {
	sqliteWasmOnce.Do(func() {
		sqliteWasmRaw = gzembed.Bytes(sqliteWasmGZ)
	})
	return sqliteWasmRaw
}

func asset(name string) string {
	if name == "vendor/sqlite3.wasm" {
		return string(sqliteWasmBytes())
	}
	b, err := assets.ReadFile(name)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// App is a compiled app and the wasm_exec.js of the toolchain that built it.
type App struct {
	Name     string
	Wasm     []byte
	WasmExec []byte
}

// Mark is in every text file a build writes and tells it from the project's.
const Mark = "Written by gofastr build --target. The next build replaces this file."

// script joins the parts every host needs with the host's own.
func (a App) script(prelude, host string) []byte {
	var b bytes.Buffer
	b.WriteString(prelude)
	fmt.Fprintf(&b, "function gofastrWasmExec(globalThis) {\nconst fs = globalThis.fs;\n%s\nreturn globalThis.Go;\n}\n", a.WasmExec)
	for _, part := range []string{"disk.js", "sqlite.js", "host.js"} {
		b.WriteString(asset("js/" + part))
	}
	b.WriteString(host)
	return b.Bytes()
}

// TestHost returns a script that has the parts every host needs, the memory
// store of js/memstore.js, and test.
func TestHost(a App, test string) []byte {
	return a.script("", asset("js/memstore.js")+test)
}

// Browser returns the static files that run a in a browser, by path. The two
// WebAssembly files are named after their contents and gzipped, under a name
// no web server decompresses on its own.
//
// env becomes the app's environment. It is in the script anyone can read.
func Browser(a App, env map[string]string) (map[string][]byte, error) {
	files := map[string][]byte{}
	build := struct {
		ID     string            `json:"id"`
		App    string            `json:"app"`
		SQLite string            `json:"sqlite"`
		Env    map[string]string `json:"env"`
	}{Env: env}
	for _, w := range []struct {
		key  string
		wasm []byte
		name *string
	}{{"app", a.Wasm, &build.App}, {"sqlite", sqliteWasmBytes(), &build.SQLite}} {
		var packed bytes.Buffer
		zw, err := gzip.NewWriterLevel(&packed, gzip.BestCompression)
		if err != nil {
			return nil, err
		}
		if _, err := zw.Write(w.wasm); err != nil {
			return nil, err
		}
		if err := zw.Close(); err != nil {
			return nil, err
		}
		*w.name = fmt.Sprintf("%s-%.6x.wasmz", w.key, sha256.Sum256(w.wasm))
		files[*w.name] = packed.Bytes()
	}
	body := asset("js/cookies.js") + asset("js/browser.js")
	build.ID = fmt.Sprintf("%.6x", sha256.Sum256([]byte(build.App+build.SQLite)))
	names, err := json.Marshal(build)
	if err != nil {
		return nil, err
	}
	files["sw.js"] = a.script("// "+Mark+"\n\"use strict\";\nconst gofastrBuild = "+string(names)+";\n", body)
	page := []byte(strings.Replace(asset("js/boot.html"), "<html", "<!-- "+Mark+" -->\n<html", 1))
	maps.Copy(files, map[string][]byte{"index.html": page, "404.html": page})
	return files, nil
}

// Cloudflare returns the files of a Worker that runs a, by path. wrangler.jsonc
// is a starting point the project owns afterwards.
func Cloudflare(a App) (map[string][]byte, error) {
	config, err := json.MarshalIndent(map[string]any{
		"name":               workerName(a.Name),
		"main":               "worker.mjs",
		"compatibility_date": "2026-07-01",
		"no_bundle":          true,
		"rules":              []any{map[string]any{"type": "CompiledWasm", "globs": []string{"*.wasm"}, "fallthrough": false}},
		"durable_objects":    map[string]any{"bindings": []any{map[string]any{"name": "APP", "class_name": "GoFastrApp"}}},
		"migrations":         []any{map[string]any{"tag": "v1", "new_sqlite_classes": []string{"GoFastrApp"}}},
		"observability":      map[string]any{"enabled": true},
	}, "", "  ")
	if err != nil {
		return nil, err
	}
	imports := "// " + Mark + "\nimport {DurableObject} from \"cloudflare:workers\";\n" +
		"import gofastrApp from \"./app.wasm\";\nimport gofastrSQLiteModule from \"./sqlite3.wasm\";\n"
	return map[string][]byte{
		"app.wasm":       a.Wasm,
		"sqlite3.wasm":   slices.Clone(sqliteWasmBytes()),
		"worker.mjs":     a.script(imports, asset("js/cloudflare.js")),
		"wrangler.jsonc": append(config, '\n'),
	}, nil
}

// workerName folds name to what Cloudflare accepts: lower case letters, digits
// and dashes, at most 63 of them.
func workerName(name string) string {
	folded := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			return r
		case r >= 'A' && r <= 'Z':
			return r + 'a' - 'A'
		}
		return '-'
	}, name)
	folded = strings.Trim(folded, "-")
	if len(folded) > 63 {
		folded = strings.Trim(folded[:63], "-")
	}
	if folded == "" {
		return "gofastr-app"
	}
	return folded
}
