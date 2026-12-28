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
	"github.com/DonaldMurillo/gofastr/internal/fileperm/filepermtest"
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
	c, err := checkPack(dir, mustPackDir(t, dir))
	mustNoErr(t, err, "checkPack")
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
	if files, _ := packCheckFiles(mustOpenRoot(t, dir)); len(files) < 3 {
		t.Fatalf("check covered %d files; the fixture should give it several", len(files))
	}
}

func TestPackCheckClassifiesFiles(t *testing.T) {
	dir := materializeAppSpec(t, packCheckFixture())
	write := func(rel, content string) { mustWriteFile(t, filepath.Join(dir, filepath.FromSlash(rel)), content) }
	read := func(rel string) string { return mustReadFile(t, filepath.Join(dir, filepath.FromSlash(rel))) }
	stamp := func(rel, body string, m codegen.Marker) string {
		out, err := codegen.Stamp(rel, body, m)
		mustNoErr(t, err)
		return out
	}
	appDev := codegen.Marker{Generator: "app", Kind: codegen.KindScaffold, Version: "dev"}

	// Hand-written: no marker, not generated.
	write("helpers.go", "package main\n\nfunc helper() {}\n")
	// Tests and files outside the layout are not part of the spec.
	write("helpers_test.go", "package main\n")
	write("internal/x.go", "package internal\n")
	// Edited: the marker stays, the body changes.
	write("entities/notes.go", read("entities/notes.go")+"\n// hand edit\n")
	// Untouched, yet not reproduced: a body change restamped so its sum matches.
	_, mainBody, _ := codegen.ReadMarker("main.go", read("main.go"))
	write("main.go", stamp("main.go", mainBody+"\n// not in the spec\n", appDev))
	// Unmarked and different: the marker stripped, the body changed.
	_, appBody, _ := codegen.ReadMarker("app.go", read("app.go"))
	write("app.go", appBody+"\n// hand edit\n")
	// Unmarked and the same: an app from before markers.
	_, extBody, _ := codegen.ReadMarker("extensions.go", read("extensions.go"))
	write("extensions.go", extBody)
	// Marked by the app generator, but the spec no longer generates it, and edited since.
	write("ghost.go", stamp("ghost.go", "package main\n", appDev)+"\n// hand edit\n")
	// Untouched since an older release wrote it: the template may have changed.
	_, regBody, _ := codegen.ReadMarker("screens_register.go", read("screens_register.go"))
	write("screens_register.go", stamp("screens_register.go", regBody+"\n// older template\n", codegen.Marker{Generator: "app", Kind: codegen.KindScaffold, Version: "v0.1.0"}))
	// Another generator's output is not the app generator's to recover.
	write("theme_style.gen.go", stamp("theme_style.gen.go", "package main\n", codegen.Marker{Generator: "styles", Kind: codegen.KindDerived}))

	c := packAndCheck(t, dir)
	if strings.Join(c.HandWritten, ",") != "helpers.go" {
		t.Errorf("hand-written = %v, want [helpers.go]", c.HandWritten)
	}
	assertUnrecoveredNotes(t, c.Unrecovered, map[string]string{
		"app.go":              "has no gofastr marker and differs",
		"entities/notes.go":   "edited since it was generated, and differs from what the packed spec generates",
		"ghost.go":            "the packed spec no longer produces it; edited since it was generated",
		"main.go":             "untouched since it was generated, yet the packed spec generates it differently",
		"screens_register.go": "untouched since gofastr v0.1.0 generated it",
	})
}

func assertUnrecoveredNotes(t *testing.T, notes []packFileNote, want map[string]string) {
	t.Helper()
	got := map[string]string{}
	for _, n := range notes {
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
	assertContains(t, got["entities/notes.go"], "(entities)")
}

// A checkout with CRLF line endings (git's core.autocrlf on Windows) or a
// UTF-8 byte order mark holds the same code: nothing to report.
func TestPackCheckIgnoresCRLFAndBOM(t *testing.T) {
	dir := materializeAppSpec(t, packCheckFixture())
	files, _ := packCheckFiles(mustOpenRoot(t, dir))
	for _, rel := range files {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		out := strings.ReplaceAll(mustReadFile(t, full), "\n", "\r\n")
		if rel == "main.go" {
			out = "\uFEFF" + out
		}
		mustWriteFile(t, full, out)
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
	ext, outside := filepath.Join(dir, "extensions.go"), filepath.Join(t.TempDir(), "extensions.go")
	mustNoErr(t, os.Rename(ext, outside))
	mustNoErr(t, os.Symlink(outside, ext))
	mustNoErr(t, os.Remove(filepath.Join(dir, "screens_register.go")))
	unreadable := os.Geteuid() != 0
	if unreadable {
		filepermtest.MakeUnreadable(t, filepath.Join(dir, "main.go"))
	}
	c := packAndCheck(t, dir)
	unread, notes := map[string]string{}, map[string]string{}
	for _, n := range c.Unread {
		unread[n.Path] = n.Note
	}
	for _, n := range c.Unrecovered {
		notes[n.Path] = n.Note
	}
	assertContains(t, unread["extensions.go"], "symlink")
	if unreadable && unread["main.go"] == "" {
		t.Errorf("main.go is unreadable and not named (all: %v)", unread)
	}
	assertContains(t, notes["screens_register.go"], "not in the app")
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
	mustWriteFile(t, filepath.Join(dir, "helpers.go"), "package main\n")
	var stderr string
	out := clitest.CovT_capStdout(t, func() {
		stderr = clitest.CovT_capStderr(t, func() { RunPack([]string{dir}) })
	})
	assertContains(t, stderr, "1 hand-written file(s) are not in the spec: helpers.go")
	assertNotContains(t, out, "hand-written")
	mustDecodeSpec(t, out)
}

// The untouched note blames pack only when this release wrote the file.
// A file another release or a dev build wrote may differ because the
// template changed, and a dev build cannot rule that out either.
func TestUntouchedNoteNamesTemplateDrift(t *testing.T) {
	old := clipkg.Version
	t.Cleanup(func() { clipkg.Version = old })
	for _, tc := range []struct{ cli, file, want, not string }{
		{"v0.92.0", "v0.92.0", "pack lost part of it", "template"},
		{"v0.92.0", "v0.91.0", "since gofastr v0.91.0 generated it; this gofastr (v0.92.0)", ""},
		{"v0.92.0", "dev", "or the template changed since", "gofastr dev"},
		{"dev", "dev", "or the template changed since", "gofastr dev"},
		{"dev", "v0.91.0", "since gofastr v0.91.0 generated it; this gofastr (dev)", ""},
	} {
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
	mustNoErr(t, err)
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
	_, err := appgen.RenderAppSpecCode(bp)
	mustNoErr(t, err)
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
	mustNoErr(t, err)
	dir := t.TempDir()
	mustNoErr(t, os.CopyFS(dir, os.DirFS(filepath.Join("..", "..", "..", "..", "internal", "testapps", "ecommerce", "app"))))
	mustWriteFile(t, filepath.Join(dir, ".env"), "ADMIN_SEED_PASSWORD="+spec.App.Admin.SeedPassword+"\n") // not-a-secret: the example spec's published placeholder
	back := mustDecodeSpec(t, mustEncodeSpec(t, mustPackDir(t, dir)))
	c, err := checkPack(dir, back)
	mustNoErr(t, err, "checkPack")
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
	mustWriteFile(t, handler, strings.Replace(mustReadFile(t, handler), "return nil, handler.Errorf(http.StatusNotImplemented", "_ = in\n\treturn nil, handler.Errorf(http.StatusConflict", 1))
	packed := mustPackDir(t, dir)
	if !slices.Equal(packed.Endpoints, bp.Endpoints) {
		t.Fatalf("packed endpoints = %+v, want %+v", packed.Endpoints, bp.Endpoints)
	}
	c, err := checkPack(dir, packed)
	mustNoErr(t, err, "checkPack")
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
	src := mustReadFile(t, main)
	const line = `fwApp.HookRegistry("notes").RegisterHook(framework.BeforeCreate, ValidateNote)`
	assertContains(t, src, line)
	mustWriteFile(t, main, strings.Replace(src, line, line+"\n\tfwApp.HookRegistry(\"notes\").RegisterHook(framework.BeforeUpdate, ValidateNote)", 1))
	packed := mustPackDir(t, dir)
	if len(packed.Hooks) != 1 || packed.Hooks[0].When != "before_create" {
		t.Fatalf("hooks = %+v, want the before_create registration alone", packed.Hooks)
	}
	mustNoErr(t, appspec.ValidateAppSpec(packed), "the packed spec does not validate")
	c, err := checkPack(dir, packed)
	mustNoErr(t, err, "checkPack")
	if !slices.ContainsFunc(c.Unrecovered, func(n packFileNote) bool { return n.Path == "main.go" }) {
		t.Errorf("unrecovered = %+v, want main.go named", c.Unrecovered)
	}
}

// A handler whose types the developer changed rebuilds endpoints.gen.go and
// the client from those types. Both are another generator's files, so the
// check leaves them out instead of comparing them with the 501 stub's.
func TestPackChecksEndpointsFromHandlers(t *testing.T) {
	bp := packCheckFixture()
	bp.Endpoints = []settings.Endpoint{{Name: "pin_note", Entity: "notes", Method: "GET", Path: "{id}/pin", Handler: "entities/notes_endpoints.go#PinNote"}}
	dir := materializeAppSpec(t, bp)
	handler := filepath.Join(dir, "entities", "notes_endpoints.go")
	src := mustReadFile(t, handler)
	const field = "\tID string `path:\"id\" json:\"-\"`\n"
	assertContains(t, src, field)
	mustWriteFile(t, handler, strings.Replace(src, field, field+"\tReason string `query:\"reason\" json:\"-\"`\n", 1))
	t.Chdir(dir)
	_, err := appgen.RefreshAppEndpoints(".", false, true)
	mustNoErr(t, err)
	_, err = appgen.RefreshAppClient(".", false, true)
	mustNoErr(t, err)
	assertContains(t, clitest.ReadFile(t, dir, "entities/client/client.go"), "Reason")
	assertContains(t, clitest.ReadFile(t, dir, "entities/endpoints.gen.go"), `"reason"`)
	if c := packAndCheck(t, dir); len(c.Unrecovered) != 0 {
		t.Errorf("unrecovered: %+v", c.Unrecovered)
	}
}

func adminSeedPackDir(t *testing.T) (dir, envPath string) {
	t.Helper()
	bp := packCheckFixture()
	bp.App.Auth.Enabled = true
	bp.App.Admin = appspec.AppSpecAdmin{SeedEmail: "admin@example.com", SeedPassword: "change-me-now-123"} // not-a-secret: test fixture
	dir = materializeAppSpec(t, bp)
	return dir, filepath.Join(dir, ".env")
}

func assertDotEnvPackError(t *testing.T, dir, wantErr string) {
	t.Helper()
	outFile := filepath.Join(t.TempDir(), "out.yml")
	var code int
	out := clitest.CovT_capOutput(t, func() {
		code = clitest.CovT_capExit(t, func() { RunPack([]string{"-o", outFile, dir}) })
	})
	if code != 1 {
		t.Fatalf("pack exited %d, want 1:\n%s", code, out)
	}
	assertContains(t, out, wantErr)
	assertNotContains(t, out, "holds no ADMIN_SEED_PASSWORD")
	if _, err := os.Stat(outFile); !os.IsNotExist(err) {
		t.Fatalf("pack wrote %s despite bad .env", outFile)
	}
}

// A checkout carries no .env, so pack cannot recover the seed password; it
// says so before the check names app.go and main.go.
func TestPackNamesMissingSeedPassword(t *testing.T) {
	dir, envPath := adminSeedPackDir(t)
	mustNoErr(t, os.Remove(envPath))
	var out string
	expectExit(t, func() {
		out = clitest.CovT_capStdout(t, func() { RunPack([]string{"-o", filepath.Join(t.TempDir(), "out.yml"), dir}) })
	})
	assertContains(t, out, "holds no ADMIN_SEED_PASSWORD")
}

func TestPackSurfacesDotEnvParseError(t *testing.T) {
	dir, envPath := adminSeedPackDir(t)
	clitest.WriteTestFile(t, envPath, "JWT_SECRET=s3cret\nADMIN_SEED_PASSWORD=pw\nBAD_LINE\n")
	assertDotEnvPackError(t, dir, "dotenv: parse "+envPath+": dotenv: line 3: missing '='")
}

func TestPackSurfacesDotEnvOpenError(t *testing.T) {
	dir, envPath := adminSeedPackDir(t)
	mustNoErr(t, os.Remove(envPath), "remove .env")
	if err := os.Symlink(".env", envPath); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	assertDotEnvPackError(t, dir, "dotenv: open "+envPath+":")
}
