package packcmd

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appgen"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/framework"
)

// TestMain gives the package a run-scoped temp root, which holds the
// shared generated app (packTree) and is removed after the run.
func TestMain(m *testing.M) { clitest.Main(m) }

func mustDecodeSpec(t *testing.T, yml string) appspec.AppSpec {
	t.Helper()
	bp, err := decodeAppSpecString(yml)
	if err != nil {
		t.Fatalf("decode app spec: %v", err)
	}
	return bp
}

func mustLoadSpecYAML(t *testing.T, yml string) appspec.AppSpec {
	t.Helper()
	path := filepath.Join(t.TempDir(), "gofastr.yml")
	clitest.WriteTestFile(t, path, yml)
	bp, err := appspec.LoadAppSpec(path)
	if err != nil {
		t.Fatalf("LoadAppSpec: %v", err)
	}
	return bp
}

func mustEncodeSpec(t *testing.T, bp appspec.AppSpec) string {
	t.Helper()
	yml, err := encodeAppSpecYAML(bp)
	if err != nil {
		t.Fatalf("encodeAppSpecYAML: %v", err)
	}
	return yml
}

func mustPackDir(t *testing.T, dir string) appspec.AppSpec {
	t.Helper()
	got, err := packAppSpec(dir)
	if err != nil {
		t.Fatalf("packAppSpec(%s): %v", dir, err)
	}
	return got
}

func packRoundTripYAML(t *testing.T, specYAML string) (orig, packed appspec.AppSpec, dir string) {
	t.Helper()
	orig = mustDecodeSpec(t, specYAML)
	dir = materializeAppSpec(t, orig)
	packed = mustPackDir(t, dir)
	return orig, packed, dir
}

func packRoundTripBP(t *testing.T, bp appspec.AppSpec) (packed appspec.AppSpec, dir string) {
	t.Helper()
	dir = materializeAppSpec(t, bp)
	return mustPackDir(t, dir), dir
}

func assertSpecEqual(t *testing.T, got, want appspec.AppSpec) {
	t.Helper()
	if !reflect.DeepEqual(want, got) {
		t.Errorf("spec mismatch:\n%s", clitest.FirstAppSpecDiff(want, got))
	}
}

func assertYAMLRoundTrip(t *testing.T, a appspec.AppSpec) string {
	t.Helper()
	yml := mustEncodeSpec(t, a)
	b, err := decodeAppSpecString(yml)
	if err != nil {
		t.Fatalf("re-parse serialized yaml: %v\n--- yaml ---\n%s", err, yml)
	}
	if !reflect.DeepEqual(a, b) {
		t.Errorf("round-trip mismatch.\n%s\n--- serialized yaml ---\n%s", clitest.FirstAppSpecDiff(a, b), yml)
	}
	return yml
}

func mustPackEntities(t *testing.T, bp appspec.AppSpec) []framework.EntityDeclaration {
	t.Helper()
	got, err := appgen.PackReadEntities(materializeAppSpec(t, bp))
	if err != nil {
		t.Fatalf("packReadEntities: %v", err)
	}
	return got
}

func entityPackApp(name string, entities ...framework.EntityDeclaration) appspec.AppSpec {
	slug := strings.ToLower(name)
	return appspec.AppSpec{
		App:      appspec.AppSpecApp{Name: name, Module: "example.com/" + slug, DBDriver: "sqlite", DBURL: "file:x.db"},
		Entities: entities,
	}
}

func mustNoErr(t *testing.T, err error, context ...string) {
	t.Helper()
	if err != nil {
		if len(context) > 0 {
			t.Fatalf("%s: %v", context[0], err)
		}
		t.Fatal(err)
	}
}

func mustReadFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

func mustParseExpr(t *testing.T, src string) ast.Expr {
	t.Helper()
	e, err := parser.ParseExpr(src)
	if err != nil {
		t.Fatalf("ParseExpr(%q): %v", src, err)
	}
	return e
}

func mustParseRegCall(t *testing.T, decl framework.EntityDeclaration) (string, *ast.CallExpr) {
	t.Helper()
	src, err := appgen.RenderEntityRegistration(decl)
	if err != nil {
		t.Fatalf("RenderEntityRegistration(%q): %v", decl.Name, err)
	}
	expr := mustParseExpr(t, strings.TrimSpace(src[:strings.Index(src, "\n\t_ = ")]))
	return src, expr.(*ast.CallExpr)
}

func mustWriteFile(t *testing.T, path, content string) {
	t.Helper()
	mustNoErr(t, os.MkdirAll(filepath.Dir(path), 0o755))
	mustNoErr(t, os.WriteFile(path, []byte(content), 0o600))
}

func assertContains(t *testing.T, haystack string, needles ...string) {
	t.Helper()
	for _, needle := range needles {
		clitest.AssertContains(t, haystack, needle)
	}
}

func assertNotContains(t *testing.T, haystack string, needles ...string) {
	t.Helper()
	for _, needle := range needles {
		if strings.Contains(haystack, needle) {
			t.Fatalf("unexpected %q in:\n%s", needle, haystack)
		}
	}
}

func expectExit(t *testing.T, fn func()) int {
	t.Helper()
	orig := cli.OsExit
	code := -1
	cli.OsExit = func(c int) { code = c }
	defer func() { cli.OsExit = orig }()
	fn()
	return code
}

func fileByName(files []appgen.GeneratedFile, name string) string {
	for _, f := range files {
		if f.Name == name {
			return f.Content
		}
	}
	return ""
}

func sortedNames(files []appgen.GeneratedFile) []string {
	names := make([]string, len(files))
	for i, f := range files {
		names[i] = f.Name
	}
	slices.Sort(names)
	return names
}

func writeGeneratedFiles(dir string, files []appgen.GeneratedFile) error {
	for _, file := range files {
		full := filepath.Join(dir, file.Name)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			return err
		}
		perm := file.Mode
		if perm == 0 {
			perm = 0o600
		}
		if err := os.WriteFile(full, []byte(file.Content), perm); err != nil {
			return err
		}
	}
	return nil
}

// generateBaseProject writes baseYml as an app spec, generates the full base
// project from it, and returns the temp dir + app spec path.
func generateBaseProject(t *testing.T, baseYml string) (dir, bp string) {
	t.Helper()
	dir, bp = clitest.AddSetup(t, baseYml)
	clitest.CovT_capStdout(t, func() { appgen.GenerateFromAppSpec(appgen.GenerateOptions{Spec: bp}) })
	return dir, bp
}

// loadBPWithEntity writes an app spec and loads it, returning the error for inspection.
func loadBPWithEntity(t *testing.T, entityYAML string) (appspec.AppSpec, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "gofastr.yml")
	bp := "app:\n  name: testapp\nentities:\n" + entityYAML
	if err := os.WriteFile(path, []byte(bp), 0o644); err != nil {
		t.Fatal(err)
	}
	return appspec.LoadAppSpec(path)
}

// packTreeModule is the shared app's Go module path.
const packTreeModule = "example.com/packtree"

const packTreeYAML = `app:
  name: PackTree
  module: ` + packTreeModule + `
  db:
    driver: sqlite
    url: file:gofastr.db
entities:
  - name: posts
    fields:
      - name: title
        type: string
        required: true
` + displayStatesEntities + seedRefKeyEntities + `screens:
  - name: about
    route: /about
    title: About
` + controlBlocksBody + `  - name: invoices
    route: /invoices
    body:
      - kind: entity_list
        entity: invoices
        fields: [number, status]
        create: true
  - name: home
    route: /
    body:
      - kind: entity_list
        entity: products
        fields: [name]
seed:
  - entity: invoices
    rows:
      - number: INV-0001
        status: draft
      - number: INV-0002
        status: paid
        paid_on: "2026-01-15"
  - entity: currencies
    rows:
      - currency_code: EUR
        label: Euro
  - entity: products
    rows:
      - name: Lamp
        currency: "@currencies.label=Euro"
`

var packTreeBin = clitest.TestExecutablePath("_packtree-app")

func packTree(t *testing.T) (dir, bin string) {
	t.Helper()
	repoRoot := clitest.RepoRootDir(t)
	dir = clitest.SharedTree(t, "packtree", func(dir string) error {
		return generatePackTree(repoRoot, dir)
	})
	return dir, filepath.Join(dir, packTreeBin)
}

func generatePackTree(repoRoot, dir string) error {
	if err := writePackTreeModule(repoRoot, dir); err != nil {
		return err
	}
	bp, err := decodeAppSpecString(packTreeYAML)
	if err != nil {
		return fmt.Errorf("parse packTreeYAML: %w", err)
	}
	files, err := appgen.RenderAppSpecFiles(bp)
	if err != nil {
		return fmt.Errorf("renderAppSpecFiles: %w", err)
	}
	if err := writeGeneratedFiles(dir, files); err != nil {
		return err
	}
	probe, err := displayStatesProbe(bp)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "displaystates_test.go"), []byte(probe), 0o600); err != nil {
		return err
	}
	return buildPackTree(dir)
}

func writePackTreeModule(repoRoot, dir string) error {
	goVersion, err := clitest.RepoGoVersion(repoRoot)
	if err != nil {
		return err
	}
	goMod := "module " + packTreeModule + "\n\ngo " + goVersion +
		"\n\nrequire github.com/DonaldMurillo/gofastr v0.0.0\n\nreplace github.com/DonaldMurillo/gofastr => " + repoRoot + "\n"
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(goMod), 0o600); err != nil {
		return err
	}
	return clitest.CopyGoSum(repoRoot, dir)
}

func buildPackTree(dir string) error {
	for _, args := range [][]string{
		{"mod", "tidy"},
		{"build", "-mod=mod", "-o", filepath.Join(dir, packTreeBin), "."},
		{"build", "-mod=mod", "./..."},
	} {
		cmd := exec.Command("go", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("go %v: %w\n%s", args, err, out)
		}
	}
	return nil
}

func packTreeEntity(bp []framework.EntityDeclaration, name string) *framework.EntityDeclaration {
	for i := range bp {
		if bp[i].Name == name {
			return &bp[i]
		}
	}
	return nil
}

func packTreeScreen(bp appspec.AppSpec, name string) *appspec.AppSpecScreen {
	for i := range bp.Screens {
		if bp.Screens[i].Name == name {
			return &bp.Screens[i]
		}
	}
	return nil
}

func displayStatesProbe(bp appspec.AppSpec) (string, error) {
	invoices := packTreeEntity(bp.Entities, "invoices")
	if invoices == nil || invoices.Display == nil || invoices.States == nil {
		return "", fmt.Errorf("packTreeYAML must declare display and states on invoices")
	}
	wantDisplay, err := json.Marshal(invoices.Display)
	if err != nil {
		return "", err
	}
	wantStates, err := json.Marshal(invoices.States)
	if err != nil {
		return "", err
	}
	return `package main

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"

	"` + packTreeModule + `/entities"
)

func TestRegisteredDisplayStatesMatchDeclaration(t *testing.T) {
	app := framework.NewApp()
	entities.RegisterAll(app)

	e, err := app.Registry.Get("invoices")
	if err != nil {
		t.Fatalf("get invoices: %v", err)
	}
	var wantDisplay entity.DisplayConfig
	if err := json.Unmarshal([]byte(` + "`" + string(wantDisplay) + "`" + `), &wantDisplay); err != nil {
		t.Fatalf("decode expected display: %v", err)
	}
	if !reflect.DeepEqual(e.Config.Display, &wantDisplay) {
		t.Fatalf("Display mismatch.\n got: %#v\nwant: %#v", e.Config.Display, &wantDisplay)
	}
	var wantStates entity.StatesConfig
	if err := json.Unmarshal([]byte(` + "`" + string(wantStates) + "`" + `), &wantStates); err != nil {
		t.Fatalf("decode expected states: %v", err)
	}
	if !reflect.DeepEqual(e.Config.States, &wantStates) {
		t.Fatalf("States mismatch.\n got: %#v\nwant: %#v", e.Config.States, &wantStates)
	}

	tag, err := app.Registry.Get("tags")
	if err != nil {
		t.Fatalf("get tags: %v", err)
	}
	if tag.Config.States == nil || !tag.Config.States.Advisory {
		t.Fatalf("tags states advisory lost: %#v", tag.Config.States)
	}
}
`, nil
}
