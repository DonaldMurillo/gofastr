//gofastr:test-reads internal/wasmhost/vendor/sqlite3.wasm
//gofastr:test-reads /THIRD_PARTY_NOTICES.md

package wasmhost

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestSQLiteWasmGzipParity(t *testing.T) {
	want, err := os.ReadFile("vendor/sqlite3.wasm")
	if err != nil {
		t.Fatalf("read vendor/sqlite3.wasm: %v", err)
	}
	got := sqliteWasmBytes()
	if !bytes.Equal(got, want) {
		t.Fatalf("vendor/sqlite3.wasm.gz differs from vendor/sqlite3.wasm (got %d B, want %d B); run `go generate ./internal/wasmhost`", len(got), len(want))
	}
}

var testApp = App{Name: "My_Shop", Wasm: []byte("the app"), WasmExec: []byte("globalThis.Go = class {};")}

// TestFilesSayWhatWroteThem has the text by which a build knows its own files.
func TestFilesSayWhatWroteThem(t *testing.T) {
	browser, err := Browser(testApp, nil)
	worker, workerErr := Cloudflare(testApp)
	if err != nil || workerErr != nil {
		t.Fatal(err, workerErr)
	}
	for name, data := range map[string][]byte{
		"index.html": browser["index.html"], "404.html": browser["404.html"], "sw.js": browser["sw.js"], "worker.mjs": worker["worker.mjs"],
	} {
		if !bytes.Contains(data, []byte(Mark)) {
			t.Errorf("%s does not say what wrote it", name)
		}
	}
}

func TestBrowserFiles(t *testing.T) {
	files, err := Browser(testApp, map[string]string{"GREETING": "</script>"})
	if err != nil {
		t.Fatal(err)
	}
	names := slices.Sorted(maps.Keys(files))
	if len(names) != 5 || !regexp.MustCompile(`^404\.html app-[0-9a-f]{12}\.wasmz index\.html sqlite-[0-9a-f]{12}\.wasmz sw\.js$`).MatchString(strings.Join(names, " ")) {
		t.Fatalf("a browser build is %q", names)
	}
	zr, err := gzip.NewReader(bytes.NewReader(files[names[1]]))
	if err != nil {
		t.Fatal(err)
	}
	if app, err := io.ReadAll(zr); err != nil || string(app) != "the app" {
		t.Errorf("%s holds %q, %v", names[1], app, err)
	}
	m := regexp.MustCompile(`(?m)^const gofastrBuild = (.*);$`).FindSubmatch(files["sw.js"])
	if m == nil {
		t.Fatal("sw.js names no build")
	}
	var build struct {
		ID, App, SQLite string
		Env             map[string]string
	}
	if err := json.Unmarshal(m[1], &build); err != nil {
		t.Fatal(err)
	}
	if build.App != names[1] || build.SQLite != names[3] || build.ID == "" || build.Env["GREETING"] != "</script>" {
		t.Errorf("sw.js names %+v, the files are %q", build, names)
	}
	again, err := Browser(testApp, map[string]string{"GREETING": "</script>"})
	if err != nil || !maps.EqualFunc(files, again, bytes.Equal) {
		t.Errorf("the same app built twice differs, %v", err)
	}
	changed := testApp
	changed.Wasm = []byte("another")
	if other, err := Browser(changed, nil); err != nil || other[names[1]] != nil {
		t.Errorf("another app has the name of the first, %v", err)
	}
}

func TestCloudflareFiles(t *testing.T) {
	files, err := Cloudflare(testApp)
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		Name, Main string
		Rules      []struct {
			Type        string
			Globs       []string
			Fallthrough *bool
		}
		Durable struct {
			Bindings []struct {
				Name  string
				Class string `json:"class_name"`
			}
		} `json:"durable_objects"`
		Migrations []struct {
			Classes []string `json:"new_sqlite_classes"`
		}
	}
	if err := json.Unmarshal(files["wrangler.jsonc"], &config); err != nil {
		t.Fatal(err)
	}
	worker := string(files[config.Main])
	bindings := config.Durable.Bindings
	if config.Name != "my-shop" || len(bindings) != 1 || config.Migrations[0].Classes[0] != bindings[0].Class ||
		!strings.Contains(worker, "export class "+bindings[0].Class+" extends DurableObject") ||
		!strings.Contains(worker, "env."+bindings[0].Name+".get(") {
		t.Errorf("wrangler.jsonc does not match the Worker: %+v", config)
	}
	// wrangler warns on every deploy about a rule that leaves fallthrough out.
	if r := config.Rules; len(r) != 1 || r[0].Type != "CompiledWasm" || !slices.Equal(r[0].Globs, []string{"*.wasm"}) || r[0].Fallthrough == nil || *r[0].Fallthrough {
		t.Errorf("wrangler.jsonc has the module rules %+v, want one for *.wasm with fallthrough false", r)
	}
	for _, m := range regexp.MustCompile(`from "\./([^"]+)"`).FindAllStringSubmatch(worker, -1) {
		if files[m[1]] == nil {
			t.Errorf("the Worker imports %s, which the build does not write", m[1])
		}
	}
}

func TestWorkerNameIsOneCloudflareTakes(t *testing.T) {
	for name, want := range map[string]string{
		"shop": "shop", "My_Shop.v2": "my-shop-v2", "-x-": "x", "ünï": "n", "!!": "gofastr-app",
		strings.Repeat("a", 62) + "--b": strings.Repeat("a", 62),
	} {
		if got := workerName(name); got != want {
			t.Errorf("workerName(%q) = %q, want %q", name, got, want)
		}
	}
}

// TestSQLiteIsTheOneTheNoticesName keeps vendor/sqlite3.wasm the file SQLite's
// npm package ships.
func TestSQLiteIsTheOneTheNoticesName(t *testing.T) {
	notices, err := os.ReadFile("../../THIRD_PARTY_NOTICES.md")
	if err != nil {
		t.Fatal(err)
	}
	line := fmt.Sprintf("- `sqlite3.wasm` SHA-256: `%x`\n", sha256.Sum256([]byte(asset("vendor/sqlite3.wasm"))))
	if !strings.Contains(string(notices), line) {
		t.Errorf("THIRD_PARTY_NOTICES.md has no line %s", line)
	}
}

func TestCloudflareSQLiteWasmSliceIsolation(t *testing.T) {
	first, err := Cloudflare(testApp)
	if err != nil {
		t.Fatal(err)
	}
	orig := slices.Clone(first["sqlite3.wasm"])
	if len(orig) == 0 {
		t.Fatal("sqlite3.wasm is empty")
	}
	first["sqlite3.wasm"][0] ^= 0xff

	second, err := Cloudflare(testApp)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(second["sqlite3.wasm"], orig) {
		t.Fatal("mutating Cloudflare sqlite3.wasm corrupted subsequent calls")
	}
}
