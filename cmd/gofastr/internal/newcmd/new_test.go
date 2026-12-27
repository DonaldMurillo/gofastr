package newcmd

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/internal/componentstarter"
)

func runComponent(t *testing.T, args ...string) (int, string) {
	t.Helper()
	var code int
	output := clitest.CovT_capOutput(t, func() {
		code = clitest.CovT_capExit(t, func() { RunNew(append([]string{"component"}, args...)) })
	})
	return code, output
}

func TestNewComponent(t *testing.T) {
	t.Chdir(clitest.WriteModule(t, map[string]string{"views.go": "package views\n"}))
	if code, list := runComponent(t); code != -1 || !strings.Contains(list, "datatable") {
		t.Fatalf("list: exit %d: %s", code, list)
	}
	code, preview := runComponent(t, "datatable", "--dry-run")
	if code != -1 || !strings.HasPrefix(preview, "package views\n") || !strings.Contains(preview, "ui.DataTable(") || strings.Count(preview, "ui.TextColumn(") != 2 {
		t.Fatalf("preview: exit %d: %s", code, preview)
	}
	const target = "datatable_component.go"
	if _, err := os.Lstat(target); !os.IsNotExist(err) {
		t.Fatalf("preview wrote %s: %v", target, err)
	}
	if code, output := runComponent(t, "DataTable"); code != -1 {
		t.Fatalf("write: exit %d: %s", code, output)
	}
	if content, err := os.ReadFile(target); err != nil || string(content) != preview {
		t.Fatalf("generated file differs from preview: %v\n%s", err, content)
	}
	clitest.WriteTestFile(t, target, "package views\n")
	for _, args := range [][]string{{"datatable"}, {"datatable", "--overwrite"}, {"../datatable"}, {"unknown"}, {"datatable", "button"}} {
		if code, output := runComponent(t, args...); code < 1 {
			t.Errorf("accepted %q: %s", args, output)
		}
	}
	if content, err := os.ReadFile(target); err != nil || string(content) != "package views\n" {
		t.Fatalf("lost local edits: %v\n%s", err, content)
	}
}

func TestNewComponentRefusesDeclaredName(t *testing.T) {
	t.Chdir(clitest.WriteModule(t, map[string]string{"views.go": "package views\nfunc DataTable() {}\n"}))
	if code, output := runComponent(t, "datatable"); code != 1 || !strings.Contains(output, "DataTable") {
		t.Fatalf("name conflict: exit %d: %s", code, output)
	}
}

func TestNewComponentStartersBuild(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a module of generated components")
	}
	root := t.TempDir()
	clitest.WriteTestModule(t, root)
	if err := clitest.CopyGoSum(clitest.RepoRootDir(t), root); err != nil {
		t.Fatal(err)
	}
	code, list := runComponent(t)
	if code != -1 || list == "" {
		t.Fatalf("list: exit %d: %s", code, list)
	}
	for slug := range strings.FieldsSeq(list) {
		t.Run(slug, func(t *testing.T) {
			dir := filepath.Join(root, slug)
			clitest.WriteFileAll(t, filepath.Join(dir, "views.go"), "package views\n")
			t.Chdir(dir)
			if code, output := runComponent(t, slug); code != -1 {
				t.Fatalf("exit %d: %s", code, output)
			}
			source, ok := componentstarter.Source(slug, "views")
			if content, err := os.ReadFile(componentstarter.Filename(slug)); err != nil || !ok || string(content) != source {
				t.Fatalf("generated file differs from starter: %v", err)
			}
		})
	}
	clitest.BuildGenerated(t, root)
	t.Chdir(root)
	checkRenderedStarters(t)
}

func checkRenderedStarters(t *testing.T) {
	t.Helper()
	for _, slug := range []string{"datatable", "button", "combobox", "selection", "globalsearch"} {
		if code, output := runComponent(t, slug); code != -1 {
			t.Fatalf("%s: exit %d: %s", slug, code, output)
		}
	}
	clitest.WriteTestFile(t, "screen_test.go", `package main

import (
	"context"
	"strings"
	"testing"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func TestScreen(t *testing.T) {
	ctx := context.Background()
	invoices := string(DataTable([]InvoiceRow{{Customer: "North & Pier", Amount: "$85.00"}}))
	selection := string(Selection(ctx, "/archive", "Archive", []ui.SelectOption{{Value: "1048", Text: "North Pier"}}))
	rows := string(GlobalSearchRows([]ui.ComboboxOption{{Label: "Invoices", Href: "/invoices"}}))
	for want, markup := range map[string]string{
		"North &amp; Pier":           invoices,
		"$85.00":                     invoices,
		"scope=\"row\"":              invoices,
		"Save":                       string(Button("Save")),
		"Juniper":                    string(Combobox("customer", "Customer", []headless.ComboboxOption{{Label: "Juniper"}})),
		"Marble":                     string(Combobox("vendor", "Vendor", []ui.ComboboxOption{{Label: "Marble"}})),
		"form=\"bulk-selection-form\"":       selection,
		"id=\"global-search-listbox-opt-0\"": rows,
		"id=\"global-search\"":               string(GlobalSearch(ctx, "/api/search", "/search")),
	} {
		if !strings.Contains(markup, want) {
			t.Errorf("missing %q in %s", want, markup)
		}
	}
}
`)
	if output, err := exec.Command("go", "test", "-mod=mod", ".").CombinedOutput(); err != nil {
		t.Fatalf("render generated starters: %v\n%s", err, output)
	}
}

func TestValidateScaffoldNameDotDot(t *testing.T) {
	// Contains ".." but no path separator → hits the dedicated branch.
	if err := validateScaffoldName("a..b"); err == nil {
		t.Fatal("expected error for embedded '..'")
	}
}

func TestRunNewDispatchesAllResources(t *testing.T) {
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)

	clitest.CovT_capStdout(t, func() { RunNew([]string{"handler", "Ping", "--method=POST", "--path=/p"}) })
	if _, err := os.Stat(filepath.Join(dir, "ping_handler.go")); err != nil {
		t.Fatalf("handler not created: %v", err)
	}

	out := clitest.CovT_capStdout(t, func() { RunNew([]string{"route", "/x", "--method=POST", "--handler=h"}) })
	if !strings.Contains(out, "app.Router().Handle") {
		t.Fatalf("route snippet missing: %s", out)
	}
}

// The usage shows --method POST, which the parser ignored: the handler
// came out GET /<name>, and a typo kept the defaults.
func TestRunNewTakesSpaceForm(t *testing.T) {
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	clitest.CovT_capStdout(t, func() { RunNew([]string{"handler", "Ping", "--method", "post", "--path", "/p"}) })
	src, err := os.ReadFile(filepath.Join(dir, "ping_handler.go"))
	if err != nil || !strings.Contains(string(src), "POST /p") {
		t.Fatalf("handler = %q, %v; want POST /p", src, err)
	}
	out := clitest.CovT_capStdout(t, func() { RunNew([]string{"route", "/x", "--method", "post", "--handler", "h"}) })
	if !strings.Contains(out, `Handle("POST", "/x", h)`) {
		t.Fatalf("route snippet: %s", out)
	}
	for _, args := range [][]string{
		{"handler", "Pong", "--methd=POST"},
		{"handler", "Pong", "--method", "--path", "/p"},
		{"route", "/x", "--handlr=h"},
	} {
		code := clitest.CovT_capExit(t, func() {
			clitest.CovT_capStdout(t, func() { RunNew(args) })
		})
		if code != 2 {
			t.Errorf("RunNew(%q) exit %d, want 2", args, code)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "pong_handler.go")); err == nil {
		t.Fatal("a refused flag still scaffolded the handler")
	}
}

func TestRunNewHelp(t *testing.T) {
	out := clitest.CovT_capStdout(t, func() { RunNew([]string{"--help"}) })
	if !strings.Contains(out, "Usage:") {
		t.Fatalf("help: %s", out)
	}
}

func TestRunNewNoArgsExits(t *testing.T) {
	code := clitest.CovT_capExit(t, func() {
		clitest.CovT_capStdout(t, func() { RunNew(nil) })
	})
	if code != 2 {
		t.Fatalf("want exit 2, got %d", code)
	}
}

func TestRunNewUnknownResourceExits(t *testing.T) {
	code := clitest.CovT_capExit(t, func() {
		clitest.CovT_capStdout(t, func() { RunNew([]string{"frobnicate"}) })
	})
	if code != 2 {
		t.Fatalf("want exit 2, got %d", code)
	}
}

func TestRunNewEntityRemovedExits(t *testing.T) {
	code := clitest.CovT_capExit(t, func() {
		clitest.CovT_capStdout(t, func() { RunNew([]string{"entity", "Widget"}) })
	})
	if code != 2 {
		t.Fatalf("want exit 2, got %d", code)
	}
}

func TestRunNewHandlerNoNameExits(t *testing.T) {
	code := clitest.CovT_capExit(t, func() {
		clitest.CovT_capStdout(t, func() { runNewHandler(nil, false) })
	})
	if code != 2 {
		t.Fatalf("want exit 2, got %d", code)
	}
}

func TestRunNewHandlerInvalidNameExits(t *testing.T) {
	code := clitest.CovT_capExit(t, func() {
		clitest.CovT_capStdout(t, func() { runNewHandler([]string{"a/b"}, false) })
	})
	if code != 1 {
		t.Fatalf("want exit 1, got %d", code)
	}
}

func TestRunNewRouteNoArgsExits(t *testing.T) {
	code := clitest.CovT_capExit(t, func() {
		clitest.CovT_capStdout(t, func() { runNewRoute(nil) })
	})
	if code != 2 {
		t.Fatalf("want exit 2, got %d", code)
	}
}

func TestExtractOverwriteFlag(t *testing.T) {
	ov, rest := extractOverwriteFlag([]string{"a", "-overwrite", "b"})
	if !ov || len(rest) != 2 || rest[0] != "a" || rest[1] != "b" {
		t.Fatalf("got ov=%v rest=%v", ov, rest)
	}
	ov2, rest2 := extractOverwriteFlag([]string{"x", "--overwrite"})
	if !ov2 || len(rest2) != 1 {
		t.Fatalf("got ov=%v rest=%v", ov2, rest2)
	}
	ov3, _ := extractOverwriteFlag([]string{"x"})
	if ov3 {
		t.Fatalf("expected no overwrite")
	}
}

// Pins: a CLI-supplied string interpolated into scaffolded Go source never leaves its identifier or comment slot.
// Property: a CLI-supplied string interpolated into scaffolded Go source never
// leaves its identifier or comment slot. Every sibling scaffolding surface
// enforces this — generate entity|screen (TestScaffoldNameGuardedByValidate),
// app spec hook handlers (appspec_hooks_security_test.go
// TestHookHandlerMustDeriveIdentifier), generate cli
// (TestGenerateCLI_EntityNameMustDeriveIdentifier) — and `gofastr new handler`
// is the divergent surface: validateScaffoldName checks path shape only.
// Surfaces: cmd/gofastr/internal/newcmd/new.go::scaffoldHandler L157 — rawName
// into the `func %s(...)` identifier position plus file-name/comment slots;
// method+path spliced raw into the `// %s handles %s %s.` comment.
// Finding (verified by execution): name 'x") {PWN()' is accepted and written
// at identifier position; a --path of '/x\nfunc init(){ println("PWN") }\n//'
// smuggles a top-level init() that compiled and ran in the probe.
// Fix direction: give scaffoldHandler the identifier guard the sibling
// surfaces carry (reject any name that is not a Go identifier, not just
// path-shaped names), and refuse a --path carrying newlines/control bytes
// before it reaches the comment slot (or render it inert).

func assertHostileHandlerRejected(t *testing.T, name string) {
	t.Helper()
	dir := t.TempDir()
	if err := scaffoldHandler(dir, name, "POST", "/api/x", false); err == nil {
		t.Errorf("SECURITY: [newhandler-scaffold-injection] scaffoldHandler accepted name %q: validateScaffoldName checks path shape only, so the name reaches `func %%s(...)` at identifier position in the scaffolded Go source. It must carry the isGoIdentifier guard the generate siblings (TestScaffoldNameGuardedByValidate, TestHookHandlerMustDeriveIdentifier) apply to the same slot.", name)
	}
	entries, rerr := os.ReadDir(dir)
	if rerr != nil {
		t.Fatalf("setup broken: read scaffold dir: %v", rerr)
	}
	for _, e := range entries {
		data, ferr := os.ReadFile(filepath.Join(dir, e.Name()))
		if ferr != nil {
			t.Fatalf("setup broken: read %s: %v", e.Name(), ferr)
		}
		if strings.Contains(string(data), name) {
			t.Errorf("SECURITY: [newhandler-scaffold-injection] hostile name %q was written verbatim into %s — the name must never leave its identifier slot", name, e.Name())
		}
	}
}

func TestNewHandlerRedNameIdentifier(t *testing.T) {
	for _, name := range []string{`x") {PWN()`, "2fa", "x`y"} {
		assertHostileHandlerRejected(t, name)
	}
	ctrl := t.TempDir()
	if err := scaffoldHandler(ctrl, "Ping", "POST", "/api/ping", false); err != nil {
		t.Fatalf("setup broken: scaffoldHandler(Ping) failed: %v — the guard must not over-fire on valid names", err)
	}
	data, err := os.ReadFile(filepath.Join(ctrl, "ping_handler.go"))
	if err != nil {
		t.Fatalf("setup broken: ping_handler.go not written: %v", err)
	}
	if _, err := parser.ParseFile(token.NewFileSet(), "ping_handler.go", data, 0); err != nil {
		t.Fatalf("setup broken: scaffolded ping_handler.go does not parse: %v", err)
	}
}

func TestNewHandlerRedPathCommentInert(t *testing.T) {
	// Comment-slot leg: method+path are spliced raw into
	// `// %s handles %s %s.` — a newline in --path closes the comment and
	// the rest lands at top-level declaration position.
	dir := t.TempDir()
	hostilePath := "/x\nfunc init(){ println(\"PWN\") }\n//"
	err := scaffoldHandler(dir, "Foo", "GET", hostilePath, false)

	fooPath := filepath.Join(dir, "foo_handler.go")
	data, rerr := os.ReadFile(fooPath)
	if rerr != nil {
		if err == nil {
			t.Fatalf("setup broken: scaffoldHandler reported success but foo_handler.go is unreadable: %v", rerr)
		}
		// Refused and nothing written: that is an accepted outcome.
		return
	}
	fset := token.NewFileSet()
	f, perr := parser.ParseFile(fset, "foo_handler.go", data, 0)
	if perr != nil {
		t.Errorf("SECURITY: [newhandler-scaffold-injection] --path %q broke the scaffolded file out of its comment slot: the emitted foo_handler.go does not even parse (%v) — the path must be refused or rendered inert (no newlines/control bytes past the comment marker)", hostilePath, perr)
		return
	}
	if newHandlerRedTopLevelInit(f) {
		t.Errorf("SECURITY: [newhandler-scaffold-injection] --path %q smuggled a top-level init() into foo_handler.go: scaffoldHandler splices method+path raw into the `// %%s handles %%s %%s.` comment, so a newline lets a CLI string become compiled code instead of documentation. The path must be refused at the comment slot (newlines/control bytes) or rendered inert, and the smuggled decl must never be top-level.", hostilePath)
	}
}

// newHandlerRedTopLevelInit reports whether f declares a package-level
// init function (the probe's smuggled payload shape).
func newHandlerRedTopLevelInit(f *ast.File) bool {
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok {
			continue
		}
		if fd.Recv == nil && fd.Name.Name == "init" {
			return true
		}
	}
	return false
}

func checkLeafLinkRefusal(t *testing.T, dangling bool) {
	t.Helper()
	base := t.TempDir()
	proj, target := filepath.Join(base, "proj"), filepath.Join(base, "victim")
	if err := os.Mkdir(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	if !dangling {
		if err := os.WriteFile(target, []byte("precious\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(target, filepath.Join(proj, "foo_handler.go")); err != nil {
		t.Fatal(err)
	}
	if err := scaffoldHandler(proj, "Foo", "GET", "/foo", !dangling); err == nil {
		t.Errorf("dangling=%v: scaffoldHandler wrote through a link out of the project", dangling)
	}
	got, err := os.ReadFile(target)
	switch {
	case dangling && err == nil:
		t.Errorf("scaffoldHandler created %s through a dangling link", target)
	case !dangling && string(got) != "precious\n":
		t.Errorf("-overwrite replaced %s through the link: %q", target, got)
	}
}

func TestNewHandlerRefusesALeafLinkOutOfTheProject(t *testing.T) {
	for _, dangling := range []bool{true, false} {
		checkLeafLinkRefusal(t, dangling)
	}
}

// ----- (a) Golden tests -----

func TestNewHandlerGolden(t *testing.T) {
	dir := t.TempDir()
	if err := scaffoldHandler(dir, "Ping", "POST", "/api/ping", false); err != nil {
		t.Fatalf("scaffoldHandler: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "ping_handler.go"))
	if err != nil {
		t.Fatalf("read generated: %v", err)
	}
	want := `// Ping handler: scaffolded by gofastr new handler.
package main

import (
	"net/http"
)

// Ping handles POST /api/ping.
func Ping(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	w.Write([]byte("{\"ok\": true}"))
}
`
	if string(got) != want {
		t.Fatalf("handler golden mismatch.\nwant:\n%s\n\ngot:\n%s", want, got)
	}
}

func TestNewRouteGolden(t *testing.T) {
	// Route generation prints a snippet; assert the snippet text.
	got := routeSnippet("GET", "/items", "ItemHandler")
	want := `app.Router().Handle("GET", "/items", ItemHandler)`
	if got != want {
		t.Fatalf("route snippet mismatch.\nwant: %s\ngot:  %s", want, got)
	}
}

// ----- (b) Idempotency -----

func TestNewHandlerIdempotent(t *testing.T) {
	dir := t.TempDir()
	if err := scaffoldHandler(dir, "Ping", "GET", "/p", false); err != nil {
		t.Fatalf("first scaffoldHandler: %v", err)
	}
	first, _ := os.ReadFile(filepath.Join(dir, "ping_handler.go"))

	err := scaffoldHandler(dir, "Ping", "POST", "/other", false)
	if err == nil {
		t.Fatal("expected error on duplicate handler, got nil")
	}
	if !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("expected 'already exists', got: %v", err)
	}
	second, _ := os.ReadFile(filepath.Join(dir, "ping_handler.go"))
	if !bytes.Equal(first, second) {
		t.Fatal("handler file was clobbered")
	}
}

// ----- (c) -overwrite -----

func TestNewHandlerOverwrite(t *testing.T) {
	dir := t.TempDir()
	scaffoldHandler(dir, "Ping", "GET", "/old", false)
	first, _ := os.ReadFile(filepath.Join(dir, "ping_handler.go"))
	if err := scaffoldHandler(dir, "Ping", "POST", "/new", true); err != nil {
		t.Fatalf("overwrite: %v", err)
	}
	second, _ := os.ReadFile(filepath.Join(dir, "ping_handler.go"))
	if bytes.Equal(first, second) {
		t.Fatal("overwrite did not change handler")
	}
	if !strings.Contains(string(second), "POST /new") {
		t.Fatalf("overwrite did not reflect new method/path: %s", second)
	}
}

func TestNewRouteValidatesPattern(t *testing.T) {
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	for _, path := range []string{"/{wx", "", "/{}/", "/{id}/{id}", "/{rest...}/more", "/a/../b", "POST /x", "/a b", "users", "example.com/x", "/a\tb", "/a\u00a0b"} {
		t.Run(path, func(t *testing.T) {
			code, out := runRoute(t, path)
			if code != 1 || !strings.Contains(out, "invalid route") || strings.Contains(out, "app.Router()") {
				t.Errorf("path %q: exit = %d, want 1 and an invalid route error without a snippet:\n%s", path, code, out)
			}
		})
	}
	for _, path := range []string{"/users/{id}", "/", "/files/{rest...}", "/{$}"} {
		code, out := runRoute(t, path)
		if code != -1 || !strings.Contains(out, routeSnippet("GET", path, "handler")) {
			t.Errorf("path %q: exit = %d, want success and a snippet:\n%s", path, code, out)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("new route wrote files: %v", entries)
	}
}

// runRoute runs `gofastr new route` and returns its exit code and output.
func runRoute(t *testing.T, args ...string) (int, string) {
	t.Helper()
	var code int
	out := clitest.CovT_capOutput(t, func() {
		code = clitest.CovT_capExit(t, func() { runNewRoute(args) })
	})
	return code, out
}

func TestNewRouteRefusesMalformedPattern(t *testing.T) {
	for _, path := range []string{"things", "example.com/things/{rest...}", "/things/{id}/{id}", "/things/{rest...}/child"} {
		code, out := runRoute(t, path)
		if code != 1 || !strings.Contains(out, "invalid route") || strings.Contains(out, "app.Router()") {
			t.Errorf("new route %q exited %d, want a route refusal without a snippet:\n%s", path, code, out)
		}
	}
	if code, out := runRoute(t, "/things/{rest...}"); code != -1 || !strings.Contains(out, "app.Router()") {
		t.Errorf("valid wildcard pattern exited %d:\n%s", code, out)
	}
}

func TestNewRouteRefusesImportedHandler(t *testing.T) {
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	if code, out := runRoute(t, "/x", "--handler", "http"); code != -1 {
		t.Fatalf("empty directory: exit %d: %s", code, out)
	}
	writeGo(t, dir, "main.go", "package main\nimport \"net/http\"\n")
	code, out := runRoute(t, "/x", "--handler", "http")
	if code != 1 || !strings.Contains(out, `conflicts with the import of "net/http" in main.go`) || strings.Contains(out, "app.Router()") {
		t.Errorf("import collision: exit %d: %s", code, out)
	}
	if code, out := runRoute(t, "/x", "--handler", "http.List"); code != -1 {
		t.Errorf("selector: exit %d: %s", code, out)
	}
}

// The handler lands at an expression slot of the printed Go line and the
// method in its route pattern, so both are checked before printing.
func TestNewRouteRefusesBadHandler(t *testing.T) {
	for _, h := range []string{"list-things", "a b", "func", "main", "_", "h.", ".List", "a..b", "h.func", "x)"} {
		code, out := runRoute(t, "/things", "--handler", h)
		if code != 1 {
			t.Errorf("--handler %q exit = %d, want 1:\n%s", h, code, out)
		}
		if strings.Contains(out, "app.Router()") {
			t.Errorf("--handler %q printed a snippet:\n%s", h, out)
		}
	}
	// ı uppercases to I and ſ to S: the method is checked before the
	// fold, or "gıt" would pass as GIT.
	for _, m := range []string{"GET\n", "G ET", "GE(T", "GET/", "\x7f", "gıt", "poſt"} {
		if code, out := runRoute(t, "/things", "--method", m); code != 1 {
			t.Errorf("--method %q exit = %d, want 1:\n%s", m, code, out)
		}
	}
	for _, c := range []struct{ handler, method, want string }{
		{"ItemHandler", "GET", `app.Router().Handle("GET", "/things", ItemHandler)`},
		{"h.List", "post", `app.Router().Handle("POST", "/things", h.List)`},
		{"handlers.Things", "delete", `app.Router().Handle("DELETE", "/things", handlers.Things)`},
		// An extension method is a valid token the router serves.
		{"h.Propfind", "PROPFIND", `app.Router().Handle("PROPFIND", "/things", h.Propfind)`},
		// A Go identifier may hold any Unicode letter.
		{"h.Listaño", "GET", `app.Router().Handle("GET", "/things", h.Listaño)`},
		{"größe", "GET", `app.Router().Handle("GET", "/things", größe)`},
	} {
		code, out := runRoute(t, "/things", "--handler", c.handler, "--method", c.method)
		// -1: the command returned without calling exit.
		// Router.Handle takes an http.Handler: the hint names the
		// conversion a plain func such as new handler's needs.
		hint := "pass http.HandlerFunc(" + c.handler + ")"
		if code != -1 || !strings.Contains(out, c.want) || !strings.Contains(out, hint) {
			t.Errorf("--handler %q --method %q: exit %d, want %s in:\n%s", c.handler, c.method, code, c.want, out)
		}
	}
}

// new handler takes the same methods: any HTTP token, PROPFIND included.
func TestNewHandlerRefusesUnknownMethod(t *testing.T) {
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	code := clitest.CovT_capExit(t, func() {
		clitest.CovT_capStdout(t, func() { runNewHandler([]string{"Things", "--method", "G ET"}, false) })
	})
	if code != 1 {
		t.Fatalf("--method \"G ET\" exit = %d, want 1", code)
	}
	code = clitest.CovT_capExit(t, func() {
		clitest.CovT_capStdout(t, func() { runNewHandler([]string{"Dav", "--method", "PROPFIND"}, false) })
	})
	if code != -1 {
		t.Fatalf("--method PROPFIND exit = %d, want success", code)
	}
}

// Property: `gofastr new handler` writes <name>_handler.go inside the
// directory it scaffolds into. The directory itself was resolved
// (EvalSymlinks) but the file was not: a cloned repo carrying
// widget_handler.go -> ~/.bashrc had `new handler Widget --overwrite`
// replace the user's shell profile, and a dangling one read as "no file
// yet" and was created wherever it pointed. A link that stays in the
// project is still written through.
func mustSymlinkOrSkip(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
}

func TestNewHandlerStaysInsideTheProject(t *testing.T) {
	const precious = "precious user content\n"
	t.Run("linked out, --overwrite", func(t *testing.T) {
		dir := t.TempDir()
		victim := filepath.Join(t.TempDir(), "victim")
		if err := os.WriteFile(victim, []byte(precious), 0o644); err != nil {
			t.Fatal(err)
		}
		mustSymlinkOrSkip(t, victim, filepath.Join(dir, "widget_handler.go"))
		_ = scaffoldHandler(dir, "Widget", "GET", "/widget", true)
		if got, _ := os.ReadFile(victim); string(got) != precious {
			t.Errorf("SECURITY: [newhandler-symlink-escape] new handler --overwrite rewrote a file outside the project: %.60q", got)
		}
	})
	t.Run("dangling out", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(t.TempDir(), "created")
		mustSymlinkOrSkip(t, target, filepath.Join(dir, "widget_handler.go"))
		_ = scaffoldHandler(dir, "Widget", "GET", "/widget", false)
		if _, err := os.Lstat(target); err == nil {
			t.Error("SECURITY: [newhandler-symlink-escape] new handler created a file outside the project through a dangling link")
		}
	})
	t.Run("in-project link is followed", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "handlers"), 0o755); err != nil {
			t.Fatal(err)
		}
		real := filepath.Join(dir, "handlers", "widget.go")
		if err := os.WriteFile(real, []byte("package main\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		mustSymlinkOrSkip(t, filepath.Join("handlers", "widget.go"), filepath.Join(dir, "widget_handler.go"))
		if err := scaffoldHandler(dir, "Widget", "GET", "/widget", true); err != nil {
			t.Fatalf("new handler --overwrite through an in-project link: %v", err)
		}
		if got, _ := os.ReadFile(real); string(got) == "package main\n" {
			t.Error("the in-project link target was not rewritten")
		}
	})
}

func TestNewRejectsTraversalNames(t *testing.T) {
	bad := []string{
		"../../evil",
		"../evil",
		"/abs/path",
		`win\path`,
		"a/b",
		"..",
		".",
		"",
		"foo/../bar",
	}
	for _, n := range bad {
		if err := validateScaffoldName(n); err == nil {
			t.Errorf("validateScaffoldName(%q) = nil, want error", n)
		}
	}
}

func TestNewAcceptsValidNames(t *testing.T) {
	good := []string{"User", "Post", "OrderItem", "user_profile", "x"}
	for _, n := range good {
		if err := validateScaffoldName(n); err != nil {
			t.Errorf("validateScaffoldName(%q) = %v, want nil", n, err)
		}
	}
}
