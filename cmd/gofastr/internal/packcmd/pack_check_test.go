package packcmd

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appgen"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	clipkg "github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/codegen"
	"github.com/DonaldMurillo/gofastr/core/settings"
	"github.com/DonaldMurillo/gofastr/framework"
)

func packCheckFixture() appspec.AppSpec {
	return appspec.AppSpec{
		App: appspec.AppSpecApp{Name: "Notes", Module: "example.com/notes", DBDriver: "sqlite", DBURL: "file:notes.db"},
		Entities: []framework.EntityDeclaration{{
			Name: "notes",
			Fields: []framework.FieldDeclaration{
				{Name: "title", Type: "string", Required: true},
				{Name: "body", Type: "text"},
			},
		}},
	}
}

// packAndCheck packs dir and runs the check over it.
func packAndCheck(t *testing.T, dir string) packCheck {
	t.Helper()
	bp, err := packAppSpec(dir)
	if err != nil {
		t.Fatalf("packAppSpec: %v", err)
	}
	c, err := checkPack(dir, bp)
	if err != nil {
		t.Fatalf("checkPack: %v", err)
	}
	return c
}

// An app nobody touched packs to a spec that generates it again byte for
// byte, so the check has nothing to report.
func TestPackCheckSilentOnUntouchedApp(t *testing.T) {
	dir := materializeAppSpec(t, packCheckFixture())
	c := packAndCheck(t, dir)
	if len(c.HandWritten) != 0 || len(c.Unrecovered) != 0 {
		t.Fatalf("untouched app reported: %+v", c)
	}
	files, _ := packCheckFiles(mustOpenRoot(t, dir))
	if n := len(files); n < 3 {
		t.Fatalf("check covered %d files; the fixture should give it several", n)
	}
}

func TestPackCheckClassifiesFiles(t *testing.T) {
	dir := materializeAppSpec(t, packCheckFixture())
	write := func(rel, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(rel)), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	read := func(rel string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	stamp := func(rel, body string) string {
		t.Helper()
		out, err := codegen.Stamp(rel, body, codegen.Marker{Generator: "app", Kind: codegen.KindScaffold, Version: "dev"})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}

	// Hand-written: no marker, not generated.
	write("helpers.go", "package main\n\nfunc helper() {}\n")
	// Tests and files outside the layout are not part of the spec.
	write("helpers_test.go", "package main\n")
	if err := os.MkdirAll(filepath.Join(dir, "internal"), 0o700); err != nil {
		t.Fatal(err)
	}
	write("internal/x.go", "package internal\n")
	// Edited: the marker stays, the body changes.
	write("entities/notes.go", read("entities/notes.go")+"\n// hand edit\n")
	// Untouched, yet not reproduced: a body change restamped so its sum
	// matches, the shape of a part pack does not read back.
	_, mainBody, _ := codegen.ReadMarker("main.go", read("main.go"))
	write("main.go", stamp("main.go", mainBody+"\n// not in the spec\n"))
	// Unmarked and different: the marker stripped, the body changed.
	_, appBody, _ := codegen.ReadMarker("app.go", read("app.go"))
	write("app.go", appBody+"\n// hand edit\n")
	// Unmarked and the same: an app from before markers.
	_, extBody, _ := codegen.ReadMarker("extensions.go", read("extensions.go"))
	write("extensions.go", extBody)
	// Marked by the app generator, but the spec no longer generates it,
	// and edited since.
	write("ghost.go", stamp("ghost.go", "package main\n")+"\n// hand edit\n")
	// Untouched since an older release wrote it: the template may have
	// changed, so the note does not blame pack alone.
	_, regBody, _ := codegen.ReadMarker("screens_register.go", read("screens_register.go"))
	old, err := codegen.Stamp("screens_register.go", regBody+"\n// older template\n", codegen.Marker{Generator: "app", Kind: codegen.KindScaffold, Version: "v0.1.0"})
	if err != nil {
		t.Fatal(err)
	}
	write("screens_register.go", old)
	// Another generator's output is not the app generator's to recover.
	styles, err := codegen.Stamp("theme_style.gen.go", "package main\n", codegen.Marker{Generator: "styles", Kind: codegen.KindDerived})
	if err != nil {
		t.Fatal(err)
	}
	write("theme_style.gen.go", styles)

	c := packAndCheck(t, dir)
	if strings.Join(c.HandWritten, ",") != "helpers.go" {
		t.Errorf("hand-written = %v, want [helpers.go]", c.HandWritten)
	}
	want := map[string]string{
		"app.go":              "has no gofastr marker and differs",
		"entities/notes.go":   "edited since it was generated, and differs from what the packed spec generates",
		"ghost.go":            "the packed spec no longer produces it; edited since it was generated",
		"main.go":             "untouched since it was generated, yet the packed spec generates it differently",
		"screens_register.go": "untouched since gofastr v0.1.0 generated it",
	}
	got := map[string]string{}
	for _, n := range c.Unrecovered {
		got[n.Path] = n.Note
	}
	for path, note := range want {
		if !strings.Contains(got[path], note) {
			t.Errorf("%s: note = %q, want it to say %q", path, got[path], note)
		}
	}
	if len(got) != len(want) {
		t.Errorf("unrecovered = %v, want exactly %v", got, want)
	}
	if !strings.Contains(got["entities/notes.go"], "(entities)") {
		t.Errorf("entities/notes.go note names no spec section: %q", got["entities/notes.go"])
	}
}

// A checkout with CRLF line endings (git's core.autocrlf on Windows) or a
// UTF-8 byte order mark holds the same code: nothing to report.
func TestPackCheckIgnoresCRLFAndBOM(t *testing.T) {
	dir := materializeAppSpec(t, packCheckFixture())
	root := mustOpenRoot(t, dir)
	files, _ := packCheckFiles(root)
	for _, rel := range files {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		data, err := os.ReadFile(full)
		if err != nil {
			t.Fatal(err)
		}
		out := strings.ReplaceAll(string(data), "\n", "\r\n")
		if rel == "main.go" {
			out = "\uFEFF" + out
		}
		if err := os.WriteFile(full, []byte(out), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	c := packAndCheck(t, dir)
	if len(c.HandWritten) != 0 || len(c.Unrecovered) != 0 || len(c.Unread) != 0 {
		t.Fatalf("CRLF app reported: %+v", c)
	}
}

// Files the check cannot read, a symlink among them, are files pack left
// out too: the check names them. A generated file the app no longer has
// is named as well.
func TestPackCheckNamesUnreadAndMissing(t *testing.T) {
	dir := materializeAppSpec(t, packCheckFixture())
	ext := filepath.Join(dir, "extensions.go")
	outside := filepath.Join(t.TempDir(), "extensions.go")
	if err := os.Rename(ext, outside); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, ext); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "screens_register.go")); err != nil {
		t.Fatal(err)
	}
	unreadable := os.Geteuid() != 0
	if unreadable {
		if err := os.Chmod(filepath.Join(dir, "main.go"), 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(filepath.Join(dir, "main.go"), 0o600) })
	}
	bp, err := packAppSpec(dir)
	if err != nil {
		t.Fatalf("packAppSpec: %v", err)
	}
	c, err := checkPack(dir, bp)
	if err != nil {
		t.Fatalf("checkPack: %v", err)
	}
	unread := map[string]string{}
	for _, n := range c.Unread {
		unread[n.Path] = n.Note
	}
	if !strings.Contains(unread["extensions.go"], "symlink") {
		t.Errorf("extensions.go: unread note = %q, want it named as a symlink (all: %v)", unread["extensions.go"], unread)
	}
	if unreadable && unread["main.go"] == "" {
		t.Errorf("main.go is unreadable and not named (all: %v)", unread)
	}
	notes := map[string]string{}
	for _, n := range c.Unrecovered {
		notes[n.Path] = n.Note
	}
	if !strings.Contains(notes["screens_register.go"], "not in the app") {
		t.Errorf("screens_register.go: note = %q, want the deletion named", notes["screens_register.go"])
	}
	for _, rel := range []string{"extensions.go", "main.go"} {
		if notes[rel] != "" {
			t.Errorf("%s is reported missing as well as unread: %q", rel, notes[rel])
		}
	}
}

// With no -o the YAML is stdout, so the check's notes go to stderr and
// the captured spec still parses.
func TestPackCheckNotesGoToStderr(t *testing.T) {
	dir := materializeAppSpec(t, packCheckFixture())
	if err := os.WriteFile(filepath.Join(dir, "helpers.go"), []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stderr string
	out := clitest.CovT_capStdout(t, func() {
		stderr = clitest.CovT_capStderr(t, func() { RunPack([]string{dir}) })
	})
	if !strings.Contains(stderr, "1 hand-written file(s) are not in the spec: helpers.go") {
		t.Fatalf("stderr:\n%s", stderr)
	}
	if strings.Contains(out, "hand-written") {
		t.Fatalf("stdout carries the note:\n%s", out)
	}
	if _, err := decodeAppSpecString(out); err != nil {
		t.Fatalf("stdout does not parse: %v\n%s", err, out)
	}
}

// The untouched note blames pack only when this release wrote the file.
// A file another release or a dev build wrote may differ because the
// template changed, and a dev build cannot rule that out either.
func TestUntouchedNoteNamesTemplateDrift(t *testing.T) {
	cases := []struct {
		cli, file string
		want      string
		not       string
	}{
		{"v0.92.0", "v0.92.0", "pack lost part of it", "template"},
		{"v0.92.0", "v0.91.0", "since gofastr v0.91.0 generated it; this gofastr (v0.92.0)", ""},
		{"v0.92.0", "dev", "or the template changed since", "gofastr dev"},
		{"dev", "dev", "or the template changed since", "gofastr dev"},
		{"dev", "v0.91.0", "since gofastr v0.91.0 generated it; this gofastr (dev)", ""},
	}
	old := clipkg.Version
	t.Cleanup(func() { clipkg.Version = old })
	for _, tc := range cases {
		clipkg.Version = tc.cli
		got := untouchedNote(tc.file)
		if !strings.Contains(got, tc.want) || (tc.not != "" && strings.Contains(got, tc.not)) {
			t.Errorf("cli %s, file %s: %q; want %q and not %q", tc.cli, tc.file, got, tc.want, tc.not)
		}
	}
}

func mustOpenRoot(t *testing.T, dir string) *os.Root {
	t.Helper()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return root
}

// The code-only render never fetches webfonts: validate and pack's check
// read the render and must not reach the network.
func TestRenderAppSpecCodeFetchesNoFonts(t *testing.T) {
	stubFontFetcher(t, func(family string) ([]byte, error) {
		t.Errorf("fetched %q", family)
		return nil, nil
	})
	bp := packCheckFixture()
	bp.App.Theme = map[string]string{"font_heading": "Test Sans"}
	if _, err := appgen.RenderAppSpecCode(bp); err != nil {
		t.Fatal(err)
	}
}

// internal/testapps/ecommerce/app is generated from its gofastr.yml with hooks,
// middleware, a plugin and state moves, so pack has to read all of them
// back and write them out: the check runs on the spec decoded from the
// packed YAML, and a regression in any recovery or in the serializer shows
// up as an unrecovered file.
//
//gofastr:test-reads /internal/testapps/ecommerce/
func TestPackRecoversEcommerce(t *testing.T) {
	// The seed password lives in the app's .env, which a checkout does not
	// carry: copy the app and write the .env generate would.
	spec, err := appspec.LoadAppSpec(filepath.Join("..", "..", "..", "..", "internal", "testapps", "ecommerce", "gofastr.yml"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(filepath.Join("..", "..", "..", "..", "internal", "testapps", "ecommerce", "app"))); err != nil {
		t.Fatal(err)
	}
	env := "ADMIN_SEED_PASSWORD=" + spec.App.Admin.SeedPassword + "\n" // not-a-secret: the example spec's published placeholder
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(env), 0o600); err != nil {
		t.Fatal(err)
	}
	bp, err := packAppSpec(dir)
	if err != nil {
		t.Fatalf("packAppSpec: %v", err)
	}
	yml, err := encodeAppSpecYAML(bp)
	if err != nil {
		t.Fatalf("encodeAppSpecYAML: %v", err)
	}
	back, err := decodeAppSpecString(yml)
	if err != nil {
		t.Fatalf("packed spec does not decode: %v\n%s", err, yml)
	}
	c, err := checkPack(dir, back)
	if err != nil {
		t.Fatalf("checkPack: %v", err)
	}
	if len(c.Unrecovered) != 0 || len(c.Unread) != 0 {
		t.Fatalf("ecommerce did not pack whole:\nunrecovered: %+v\nunread: %+v", c.Unrecovered, c.Unread)
	}
}

// Pack reads an app's endpoints back from its settings file, and the
// linked handler file is the developer's: once its body is written, the
// check names it hand-written instead of unrecovered.
func TestPackReadsEndpointsBack(t *testing.T) {
	bp := packCheckFixture()
	bp.Endpoints = []settings.Endpoint{{
		Name: "pin_note", Entity: "notes", Method: "POST", Path: "{id}/pin",
		Handler: "entities/notes_endpoints.go#PinNote", Description: "Pin a note.", MCP: true,
	}}
	dir := materializeAppSpec(t, bp)
	handler := filepath.Join(dir, "entities", "notes_endpoints.go")
	src, err := os.ReadFile(handler)
	if err != nil {
		t.Fatal(err)
	}
	written := strings.Replace(string(src), "return nil, handler.Errorf(http.StatusNotImplemented", "_ = in\n\treturn nil, handler.Errorf(http.StatusConflict", 1)
	if err := os.WriteFile(handler, []byte(written), 0o600); err != nil {
		t.Fatal(err)
	}
	packed, err := packAppSpec(dir)
	if err != nil {
		t.Fatalf("packAppSpec: %v", err)
	}
	if !slices.Equal(packed.Endpoints, bp.Endpoints) {
		t.Fatalf("packed endpoints = %+v, want %+v", packed.Endpoints, bp.Endpoints)
	}
	c, err := checkPack(dir, packed)
	if err != nil {
		t.Fatalf("checkPack: %v", err)
	}
	if len(c.Unrecovered) != 0 {
		t.Errorf("unrecovered: %+v", c.Unrecovered)
	}
	if !slices.Contains(c.HandWritten, "entities/notes_endpoints.go") {
		t.Errorf("hand-written = %v, want the handler file named", c.HandWritten)
	}
}

// A handler registered on a second lifecycle by hand is one stub, and an
// app spec hook owns its stub: pack keeps the first registration and the
// check names main.go, instead of writing two hooks generate refuses.
func TestPackHookHandlerOnce(t *testing.T) {
	bp := packCheckFixture()
	bp.Hooks = []appspec.AppSpecHook{{ID: "validate_note", Entity: "notes", When: "before_create", Handler: "ValidateNote"}}
	dir := materializeAppSpec(t, bp)
	main := filepath.Join(dir, "main.go")
	src, err := os.ReadFile(main)
	if err != nil {
		t.Fatal(err)
	}
	const line = `fwApp.HookRegistry("notes").RegisterHook(framework.BeforeCreate, ValidateNote)`
	if !strings.Contains(string(src), line) {
		t.Fatalf("main.go does not register the hook as %s:\n%s", line, src)
	}
	edited := strings.Replace(string(src), line, line+"\n\tfwApp.HookRegistry(\"notes\").RegisterHook(framework.BeforeUpdate, ValidateNote)", 1)
	if err := os.WriteFile(main, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	packed, err := packAppSpec(dir)
	if err != nil {
		t.Fatalf("packAppSpec: %v", err)
	}
	if len(packed.Hooks) != 1 || packed.Hooks[0].When != "before_create" {
		t.Fatalf("hooks = %+v, want the before_create registration alone", packed.Hooks)
	}
	if err := appspec.ValidateAppSpec(packed); err != nil {
		t.Fatalf("the packed spec does not validate: %v", err)
	}
	c, err := checkPack(dir, packed)
	if err != nil {
		t.Fatalf("checkPack: %v", err)
	}
	if !slices.ContainsFunc(c.Unrecovered, func(n packFileNote) bool { return n.Path == "main.go" }) {
		t.Errorf("unrecovered = %+v, want main.go named", c.Unrecovered)
	}
}

// A handler whose types the developer changed rebuilds endpoints.gen.go and
// the client from those types. Both are another generator's files, so the
// check leaves them out instead of comparing them with the 501 stub's.
func TestPackChecksEndpointsFromHandlers(t *testing.T) {
	bp := packCheckFixture()
	bp.Endpoints = []settings.Endpoint{{
		Name: "pin_note", Entity: "notes", Method: "GET", Path: "{id}/pin",
		Handler: "entities/notes_endpoints.go#PinNote",
	}}
	dir := materializeAppSpec(t, bp)
	handler := filepath.Join(dir, "entities", "notes_endpoints.go")
	src, err := os.ReadFile(handler)
	if err != nil {
		t.Fatal(err)
	}
	const field = "\tID string `path:\"id\" json:\"-\"`\n"
	if !strings.Contains(string(src), field) {
		t.Fatalf("stub has no ID field:\n%s", src)
	}
	edited := strings.Replace(string(src), field, field+"\tReason string `query:\"reason\" json:\"-\"`\n", 1)
	if err := os.WriteFile(handler, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	if _, err := appgen.RefreshAppEndpoints(".", false, true); err != nil {
		t.Fatal(err)
	}
	if _, err := appgen.RefreshAppClient(".", false, true); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(clitest.ReadFile(t, dir, "entities/client/client.go"), "Reason") || !strings.Contains(clitest.ReadFile(t, dir, "entities/endpoints.gen.go"), `"reason"`) {
		t.Fatal("the derived files did not pick up the new input field")
	}
	packed, err := packAppSpec(dir)
	if err != nil {
		t.Fatalf("packAppSpec: %v", err)
	}
	c, err := checkPack(dir, packed)
	if err != nil {
		t.Fatalf("checkPack: %v", err)
	}
	if len(c.Unrecovered) != 0 {
		t.Errorf("unrecovered: %+v", c.Unrecovered)
	}
}

// A checkout carries no .env, so pack cannot recover the seed password; it
// says so before the check names app.go and main.go.
func TestPackNamesMissingSeedPassword(t *testing.T) {
	bp := packCheckFixture()
	bp.App.Auth.Enabled = true
	bp.App.Admin = appspec.AppSpecAdmin{SeedEmail: "admin@example.com", SeedPassword: "change-me-now-123"} // not-a-secret: test fixture
	dir := materializeAppSpec(t, bp)
	if err := os.Remove(filepath.Join(dir, ".env")); err != nil {
		t.Fatal(err)
	}
	origExit := clipkg.OsExit
	clipkg.OsExit = func(int) {}
	defer func() { clipkg.OsExit = origExit }()
	out := clitest.CovT_capStdout(t, func() { RunPack([]string{"-o", filepath.Join(t.TempDir(), "out.yml"), dir}) })
	if !strings.Contains(out, "holds no ADMIN_SEED_PASSWORD") {
		t.Fatalf("pack did not name the missing seed password:\n%s", out)
	}
}

func TestPackSurfacesDotEnvParseError(t *testing.T) {
	bp := packCheckFixture()
	bp.App.Auth.Enabled = true
	bp.App.Admin = appspec.AppSpecAdmin{SeedEmail: "admin@example.com", SeedPassword: "change-me-now-123"} // not-a-secret: test fixture
	dir := materializeAppSpec(t, bp)
	envPath := filepath.Join(dir, ".env")
	clitest.WriteTestFile(t, envPath, "JWT_SECRET=s3cret\nADMIN_SEED_PASSWORD=pw\nBAD_LINE\n")

	outFile := filepath.Join(t.TempDir(), "out.yml")
	var code int
	out := clitest.CovT_capOutput(t, func() {
		code = clitest.CovT_capExit(t, func() { RunPack([]string{"-o", outFile, dir}) })
	})
	wantErr := "dotenv: parse " + envPath + ": dotenv: line 3: missing '='"
	if code != 1 {
		t.Fatalf("pack with malformed .env exited %d, want 1:\n%s", code, out)
	}
	if !strings.Contains(out, wantErr) {
		t.Fatalf("pack output = %q, want %q", out, wantErr)
	}
	if strings.Contains(out, "holds no ADMIN_SEED_PASSWORD") {
		t.Fatalf("pack blamed missing ADMIN_SEED_PASSWORD instead of parse error:\n%s", out)
	}
	if _, err := os.Stat(outFile); !os.IsNotExist(err) {
		t.Fatalf("pack wrote %s despite malformed .env", outFile)
	}
}

func TestPackSurfacesDotEnvOpenError(t *testing.T) {
	bp := packCheckFixture()
	bp.App.Auth.Enabled = true
	bp.App.Admin = appspec.AppSpecAdmin{SeedEmail: "admin@example.com", SeedPassword: "change-me-now-123"} // not-a-secret: test fixture
	dir := materializeAppSpec(t, bp)
	envPath := filepath.Join(dir, ".env")
	if err := os.Remove(envPath); err != nil {
		t.Fatalf("remove .env: %v", err)
	}
	if err := os.Symlink(".env", envPath); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	outFile := filepath.Join(t.TempDir(), "out.yml")
	var code int
	out := clitest.CovT_capOutput(t, func() {
		code = clitest.CovT_capExit(t, func() { RunPack([]string{"-o", outFile, dir}) })
	})
	wantErr := "dotenv: open " + envPath + ":"
	if code != 1 {
		t.Fatalf("pack with unreadable .env exited %d, want 1:\n%s", code, out)
	}
	if !strings.Contains(out, wantErr) {
		t.Fatalf("pack output = %q, want %q", out, wantErr)
	}
	if strings.Contains(out, "holds no ADMIN_SEED_PASSWORD") {
		t.Fatalf("pack blamed missing ADMIN_SEED_PASSWORD instead of open error:\n%s", out)
	}
	if _, err := os.Stat(outFile); !os.IsNotExist(err) {
		t.Fatalf("pack wrote %s despite unreadable .env", outFile)
	}
}
