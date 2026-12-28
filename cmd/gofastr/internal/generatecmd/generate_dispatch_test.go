package generatecmd

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appgen"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/codegen"
)

func TestMain(m *testing.M) { clitest.Main(m) }

func noErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func must[T any](v T, err error) func(*testing.T) T {
	return func(t *testing.T) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	noErr(t, os.WriteFile(path, []byte(body), 0o600))
}

func readFileT(t *testing.T, p string) string {
	t.Helper()
	return string(must(os.ReadFile(p))(t))
}

func capRun(t *testing.T, fn func()) (string, int) {
	t.Helper()
	var code int
	out := clitest.CovT_capOutput(t, func() { code = clitest.CovT_capExit(t, fn) })
	return out, code
}

func capGen(t *testing.T, args ...string) (string, int) {
	t.Helper()
	return capRun(t, func() { RunGenerate(args) })
}

func tempSpecDir(t *testing.T, withGoMod, go127 bool) (dir, bp, module string) {
	t.Helper()
	dir = t.TempDir()
	clitest.CovT_chdir(t, dir)
	module = appSpecModuleFromYAML(t, clitest.TestAppSpecYAML())
	if withGoMod {
		ver := "1.26"
		if go127 {
			ver = "1.27"
		}
		writeFile(t, filepath.Join(dir, "go.mod"), "module "+module+"\n\ngo "+ver+"\n")
	}
	bp = filepath.Join(dir, "bp.yml")
	writeFile(t, bp, clitest.TestAppSpecYAML())
	return dir, bp, module
}

func appSpecModuleFromYAML(t *testing.T, yaml string) string {
	t.Helper()
	for _, line := range strings.Split(yaml, "\n") {
		if _, after, found := strings.Cut(strings.TrimSpace(line), "module:"); found {
			if v := strings.TrimSpace(after); v != "" {
				return v
			}
		}
	}
	t.Fatalf("testAppSpecYAML declares no module: line")
	return ""
}

func defaultCLIOptions() appgen.CliOptions {
	return appgen.CliOptions{OutDir: "cli", Binary: "myapp", ApiPrefix: "api"}
}

func cliTempModule(t *testing.T) string {
	return cliModuleFromYAML(t, `app:
  name: myapp
entities:
  - name: posts
    crud: true
    fields:
      - name: title
        type: string
        required: true
      - name: views
        type: int
      - name: published
        type: bool
  - name: documents
    crud: true
    soft_delete: true
    search_fields: [title]
    fields:
      - name: title
        type: string
        required: true
      - name: body
        type: text
`)
}

func cliModuleFromYAML(t *testing.T, yaml string) string {
	t.Helper()
	repoRoot := must(filepath.Abs(filepath.Join("..", "..", "..", "..")))(t)
	dir := t.TempDir()
	goVersion := must(clitest.RepoGoVersion(repoRoot))(t)
	goMod := "module example.com/myapp\n\ngo " + goVersion + "\n\nrequire github.com/DonaldMurillo/gofastr v0.0.0\n\nreplace github.com/DonaldMurillo/gofastr => " + repoRoot + "\n"
	writeFile(t, filepath.Join(dir, "go.mod"), goMod)
	noErr(t, clitest.CopyGoSum(repoRoot, dir))
	writeFile(t, filepath.Join(dir, "gofastr.yml"), yaml)
	oldWD := must(os.Getwd())(t)
	t.Cleanup(func() { _ = os.Chdir(oldWD) })
	noErr(t, os.Chdir(dir))
	appgen.RunGenerateApp([]string{"gofastr.yml"})
	return dir
}

func buildCLIBin(t *testing.T, dir, pkg, binName string, extraArgs ...string) string {
	t.Helper()
	target := binName
	if !filepath.IsAbs(target) {
		target = filepath.Join(dir, target)
	}
	bin := clitest.TestExecutablePath(target)
	args := append([]string{"build"}, extraArgs...)
	args = append(args, "-o", bin, pkg)
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build CLI (%s): %v\n%s", pkg, err, out)
	}
	return bin
}

func buildFixtureCLI(t *testing.T, yaml string) (string, []string) {
	t.Helper()
	dir := cliModuleFromYAML(t, yaml)
	appgen.RunGenerateCLI([]string{"--binary=myapp"})
	bin := buildCLIBin(t, dir, "./cmd/myapp", "myapp")
	home := t.TempDir()
	cfgRoot := filepath.Join(home, ".config")
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "USERPROFILE=" + home, "XDG_CONFIG_HOME=" + cfgRoot, "APPDATA=" + cfgRoot}
	return bin, env
}

func runCLICode(t *testing.T, bin string, env []string, args ...string) (string, int) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if exitErr, ok := err.(*exec.ExitError); ok {
		return string(out), exitErr.ExitCode()
	} else if err != nil {
		t.Fatalf("%v: %v\n%s", args, err, out)
	}
	return string(out), 0
}

func runWireCLI(t *testing.T, bin string, env []string, stdin string, args ...string) string {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Env = env
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %v\n%s", args, err, out)
	}
	return string(out)
}

type wireRecorder struct {
	*httptest.Server
	mu          sync.Mutex
	auth, query string
	hits        int
}

func newWireRecorder(t *testing.T) *wireRecorder {
	rec := &wireRecorder{}
	rec.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.mu.Lock()
		rec.auth, rec.query = r.Header.Get("Authorization"), r.URL.RawQuery
		rec.hits++
		rec.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[],"page":1,"perPage":20,"total":0,"totalPages":0}`))
	}))
	t.Cleanup(rec.Close)
	return rec
}

func (r *wireRecorder) last() (auth, query string, hits int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.auth, r.query, r.hits
}

func addPostsField(t *testing.T, dir string) {
	t.Helper()
	p := filepath.Join(dir, "entities", "posts.go")
	data := readFileT(t, p)
	const anchor = `{Name: "title", Type: schema.String, Required: true}`
	if !strings.Contains(data, anchor) {
		t.Fatalf("posts.go missing anchor:\n%s", data)
	}
	writeFile(t, p, strings.Replace(data, anchor, anchor+`, {Name: "subtitle", Type: schema.String}`, 1))
}

func legacyClient(t *testing.T, dir string) string {
	t.Helper()
	p := filepath.Join(dir, "entities", "client", "client.go")
	data := readFileT(t, p)
	stamped := must(codegen.Stamp(p, codegen.StripMarker(p, data), codegen.Marker{Generator: "app", Kind: codegen.KindScaffold, Version: "dev"}))(t) + "\n// my helper\n"
	writeFile(t, p, stamped)
	return stamped
}

func TestGeneratorHelpListsEveryGenerator(t *testing.T) {
	help := generatorHelp()
	derived := strings.Index(help, "Derived generators")
	for _, g := range appgen.Generators {
		if !strings.Contains(help, "gofastr generate "+g.Usage) {
			t.Errorf("help missing %q", g.Name)
		}
		if at := strings.Index(help, "gofastr generate "+g.Usage+"\n"); (g.Kind == appgen.ScaffoldKind) != (at < derived) {
			t.Errorf("%s listed under wrong kind", g.Name)
		}
	}
}

func TestRunGenerateTSRemovedExits(t *testing.T) {
	if _, code := capGen(t, "ts"); code != 2 {
		t.Fatalf("want 2 got %d", code)
	}
}

func TestRunGenerateUnknownResourceExits(t *testing.T) {
	if _, code := capGen(t, "frobnicate"); code != 2 {
		t.Fatalf("want 2 got %d", code)
	}
}

func TestRunGenerateAllIsNotAGenerator(t *testing.T) {
	clitest.CovT_chdir(t, t.TempDir())
	if out, code := capGen(t, "all"); code != 2 || !strings.Contains(out, "Unknown generator: all") {
		t.Fatalf("generate all: exit %d, out %q", code, out)
	}
}

func TestRunGenerateUsageErrorsExitTwo(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"project", []string{"--out", "-x"}, "write --out=<value>"},
		{"watch", []string{"--watch", "--out", "-x"}, "write --out=<value>"},
		{"app", []string{"app", "--out", "-x"}, "write --out=<value>"},
		{"app conflicting flags", []string{"app", "--add", "--force"}, "mutually exclusive"},
		{"entity", []string{"entity", "post", "--out", "-x"}, "write --out=<value>"},
		{"screen", []string{"screen", "home", "--out", "-x"}, "write --out=<value>"},
		{"package", []string{"package", "siteheader", "--out", "-x"}, "write --out=<value>"},
		{"cli", []string{"cli", "--out", "-x"}, "write --out=<value>"},
		{"sdk", []string{"sdk", "--out", "-x"}, "write --out=<value>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if out, code := capGen(t, tc.args...); code != 2 || !strings.Contains(out, tc.want) {
				t.Fatalf("exit %d, output %q; want 2 and %q", code, out, tc.want)
			}
		})
	}
}

func TestRunGenerateAppSpecDryRunJSON(t *testing.T) {
	_, bp, _ := tempSpecDir(t, false, false)
	out := clitest.CovT_capOutput(t, func() { RunGenerate([]string{"app", bp, "--dry-run", "--json"}) })
	if !strings.Contains(out, `"files"`) {
		t.Fatalf("expected JSON file list: %s", out)
	}
}

func TestProjectRelativePath(t *testing.T) {
	abs := filepath.Join(t.TempDir(), "other")
	if projectRelativePath(".", "x.json") != "x.json" ||
		projectRelativePath(filepath.Join(t.TempDir(), "project"), abs) != abs ||
		projectRelativePath("proj", "x.json") != filepath.Join("proj", "x.json") {
		t.Fatal("projectRelativePath mismatch")
	}
}

func TestGenerateScreenDispatches(t *testing.T) {
	dir := clitest.ScaffoldEmptyDir(t)
	if _, code := capGen(t, "screen", "contact"); code != -1 || !clitest.FileExists(dir, "screen_contact.go") {
		t.Fatalf("screen contact failed: exit %d", code)
	}
}

func TestGenerateScreenFromA11yErrors(t *testing.T) {
	dir := clitest.ScaffoldEmptyDir(t)
	bad := filepath.Join(dir, "bad.yml")
	writeFile(t, bad, "- button \"Save")
	for _, tc := range []struct {
		args []string
		exit int
	}{
		{[]string{"screen", "x", "--from-a11y=" + bad}, 1},
		{[]string{"screen", "x", "--from-a11y=" + filepath.Join(dir, "missing.yml")}, 1},
		{[]string{"screen", "x", "--from-a11y"}, 2},
		{[]string{"entity", "x", "--from-a11y=" + bad}, 2},
	} {
		if _, code := capGen(t, tc.args...); code != tc.exit {
			t.Errorf("%v: exit %d, want %d", tc.args, code, tc.exit)
		}
	}
	if clitest.FileExists(dir, "screen_x.go") {
		t.Error("failed snapshot wrote screen_x.go")
	}
}

func a11yRun(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	stdout = clitest.CovT_capStdout(t, func() {
		stderr = clitest.CovT_capStderr(t, func() { code = clitest.CovT_capExit(t, func() { RunGenerate(args) }) })
	})
	return code, stdout, stderr
}

func TestFromA11yJSONStaysParseable(t *testing.T) {
	dir := clitest.ScaffoldEmptyDir(t)
	bad, good := filepath.Join(dir, "bad.yml"), filepath.Join(dir, "good.yml")
	writeFile(t, bad, "- button \"Save")
	writeFile(t, good, "- heading \"Hi\" [level=1]\n- img \"Logo\"\n")
	code, out, _ := a11yRun(t, "screen", "x", "--from-a11y="+bad, "--dry-run", "--json")
	var doc struct{ Errors []any }
	if code != 1 || json.Unmarshal([]byte(out), &doc) != nil || len(doc.Errors) == 0 {
		t.Errorf("exit %d, bad JSON:\n%s", code, out)
	}
	code, out, errOut := a11yRun(t, "screen", "x", "--from-a11y="+good, "--dry-run", "--json")
	if code != -1 || !json.Valid([]byte(out)) || !strings.Contains(errOut, "warning: skipped img") {
		t.Errorf("exit %d; out=%q; err=%q", code, out, errOut)
	}
}

func TestScaffoldEntityNoLongerTombstone(t *testing.T) {
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	clitest.WriteAddGoMod(t, dir, "example.com/scaffold")
	out, code := capGen(t, "entity", "posts")
	if strings.Contains(out, "has been removed") || code != -1 || !clitest.FileExists(dir, "entities/posts.go") {
		t.Fatalf("entity posts: exit %d\n%s", code, out)
	}
}

func TestScaffoldEntityMissingNameUsage(t *testing.T) {
	clitest.CovT_chdir(t, t.TempDir())
	var ok bool
	out := clitest.CovT_capOutput(t, func() { _, _, ok = appgen.ParseScaffoldArgs([]string{}, "entity") })
	if ok || !strings.Contains(out, "name") || !strings.Contains(out, "Usage") {
		t.Fatalf("missing name: ok=%v out=%q", ok, out)
	}
	if _, code := capGen(t, "entity"); code != 2 {
		t.Fatalf("want exit 2, got %d", code)
	}
}

func TestScaffoldEntityExtraArgsUsage(t *testing.T) {
	var ok bool
	out := clitest.CovT_capOutput(t, func() { _, _, ok = appgen.ParseScaffoldArgs([]string{"a", "b"}, "entity") })
	if ok || !strings.Contains(out, "exactly one name") {
		t.Fatalf("extra args: ok=%v out=%q", ok, out)
	}
	if _, code := capGen(t, "entity", "a", "b"); code != 2 {
		t.Fatalf("want exit 2, got %d", code)
	}
}

func TestForceNamesHandEditedFiles(t *testing.T) {
	dir, bp, _ := tempSpecDir(t, false, false)
	clitest.CovT_capOutput(t, func() { RunGenerate([]string{"app", bp}) })
	edited := filepath.Join(dir, "app.go")
	writeFile(t, edited, readFileT(t, edited)+"\n// hand-written surface\n")
	out := clitest.CovT_capOutput(t, func() { RunGenerate([]string{"app", bp, "--force"}) })
	if !strings.Contains(out, "edited since they were generated") || !strings.Contains(out, "app.go") || strings.Contains(out, "stubs.go") {
		t.Errorf("--force warning wrong:\n%s", out)
	}
}

func TestForceQuietWhenNothingEdited(t *testing.T) {
	_, bp, _ := tempSpecDir(t, false, false)
	clitest.CovT_capOutput(t, func() { RunGenerate([]string{"app", bp}) })
	if out := clitest.CovT_capOutput(t, func() { RunGenerate([]string{"app", bp, "--force"}) }); strings.Contains(out, "edited since they were generated") {
		t.Errorf("--force warned on unmodified tree:\n%s", out)
	}
}

func TestForceRemovesRetiredGeneratedResourceTest(t *testing.T) {
	dir, bp, _ := tempSpecDir(t, false, false)
	retired := filepath.Join(dir, "resource_test.go")
	writeFile(t, retired, "// Code generated by gofastr. Owned: safe to edit.\npackage main\n")
	clitest.CovT_capOutput(t, func() { RunGenerate([]string{"app", bp, "--force"}) })
	if _, err := os.Stat(retired); !os.IsNotExist(err) {
		t.Fatalf("retired resource_test.go still exists: %v", err)
	}
}

func TestForceSkipsUntouchedOldTemplate(t *testing.T) {
	dir, bp, _ := tempSpecDir(t, false, false)
	clitest.CovT_capOutput(t, func() { RunGenerate([]string{"app", bp}) })
	appGo := filepath.Join(dir, "app.go")
	_, body, ok := codegen.ReadMarker("app.go", readFileT(t, appGo))
	if !ok {
		t.Fatal("app.go has no marker")
	}
	old := must(codegen.Stamp("app.go", body+"\n// what an older template wrote\n", codegen.Marker{Generator: "app", Kind: codegen.KindScaffold, Version: "v0.1.0"}))(t)
	writeFile(t, appGo, old)
	if out := clitest.CovT_capOutput(t, func() { RunGenerate([]string{"app", bp, "--force"}) }); strings.Contains(out, "edited since they were generated") {
		t.Fatalf("--force listed untouched file:\n%s", out)
	}
}

func TestGenerateWithoutGoModWarnsAndNamesTheInitCommand(t *testing.T) {
	_, bp, module := tempSpecDir(t, false, false)
	out := clitest.CovT_capOutput(t, func() { RunGenerate([]string{"app", bp}) })
	wantInit := "go mod init " + module
	if !strings.Contains(out, "go.mod") || !strings.Contains(out, wantInit) {
		t.Errorf("missing go.mod or %q:\n%s", wantInit, out)
	}
	if tidyAt, initAt := strings.Index(out, "go mod tidy"), strings.Index(out, wantInit); tidyAt >= 0 && initAt >= 0 && tidyAt < initAt {
		t.Errorf("go mod tidy before go mod init:\n%s", out)
	}
}

func TestGenerateInsideModuleDoesNotWarnAboutGoMod(t *testing.T) {
	_, bp, _ := tempSpecDir(t, true, false)
	out := clitest.CovT_capOutput(t, func() { RunGenerate([]string{"app", bp}) })
	if strings.Contains(out, "go mod init") || !strings.Contains(out, "go mod tidy") {
		t.Errorf("unexpected go.mod guidance:\n%s", out)
	}
}

func TestGeneratePinsFrameworkVersion(t *testing.T) {
	old := cli.Version
	cli.Version = "0.39.1"
	t.Cleanup(func() { cli.Version = old })
	dir, bp, _ := tempSpecDir(t, true, true)
	out := clitest.CovT_capOutput(t, func() { RunGenerate([]string{"app", bp}) })
	if mod := readFileT(t, filepath.Join(dir, "go.mod")); !strings.Contains(mod, "github.com/DonaldMurillo/gofastr v0.39.1") {
		t.Fatalf("did not pin framework release:\n%s\n%s", mod, out)
	}
}

func TestGenerateDevBuildNamesGoGet(t *testing.T) {
	old := cli.Version
	cli.Version = "dev"
	t.Cleanup(func() { cli.Version = old })
	_, bp, _ := tempSpecDir(t, true, true)
	out := clitest.CovT_capOutput(t, func() { RunGenerate([]string{"app", bp}) })
	if getAt, tidyAt := strings.Index(out, "go get github.com/DonaldMurillo/gofastr@"), strings.Index(out, "go mod tidy"); getAt < 0 || tidyAt < 0 || getAt > tidyAt {
		t.Errorf("dev CLI must name go get before go mod tidy:\n%s", out)
	}
}

func TestAppClientIsDerived(t *testing.T) {
	dir := cliTempModule(t)
	p := filepath.Join(dir, "entities", "client", "client.go")
	data := readFileT(t, p)
	if m, _, ok := codegen.ReadMarker(p, data); !ok || m.Generator != "client" || m.Kind != codegen.KindDerived || !strings.Contains(data, "DO NOT EDIT.") {
		t.Fatalf("unexpected marker/header: %+v (%v)", m, ok)
	}
}

func TestPlainGenerateRebuildsClient(t *testing.T) {
	dir := cliTempModule(t)
	addPostsField(t, dir)
	out := clitest.CovT_capOutput(t, func() { appgen.GenerateProject(nil) })
	if !strings.Contains(readFileT(t, filepath.Join(dir, "entities", "client", "client.go")), `json:"subtitle`) {
		t.Fatalf("client not rebuilt:\n%s", out)
	}
	if again := clitest.CovT_capOutput(t, func() { appgen.GenerateProject(nil) }); strings.Contains(again, "Rebuilt") {
		t.Fatalf("rewrote current client:\n%s", again)
	}
}

func TestBuildSkipsEditedLegacyClient(t *testing.T) {
	dir := cliTempModule(t)
	before := legacyClient(t, dir)
	addPostsField(t, dir)
	out := clitest.CovT_capOutput(t, func() { appgen.GenerateProject(nil) })
	if readFileT(t, filepath.Join(dir, "entities", "client", "client.go")) != before || !strings.Contains(out, "gofastr generate client --force") {
		t.Fatalf("overwrote edited client or missed warning:\n%s", out)
	}
}

func TestGenerateClientForceTakesOver(t *testing.T) {
	dir := cliTempModule(t)
	legacyClient(t, dir)
	if out, code := capRun(t, func() { appgen.RunGenerateClient(nil) }); code != 1 || !strings.Contains(out, "--force") {
		t.Fatalf("want refusal without --force, exit %d:\n%s", code, out)
	}
	clitest.CovT_capOutput(t, func() { appgen.RunGenerateClient([]string{"--force"}) })
	if m, _, ok := codegen.ReadMarker("client.go", readFileT(t, filepath.Join(dir, "entities", "client", "client.go"))); !ok || m.Generator != "client" {
		t.Fatalf("--force did not take over: %+v", m)
	}
}

func TestSettingsGenerateRebuildsClient(t *testing.T) {
	dir := cliTempModule(t)
	clitest.WriteSettings(t, dir, "codegen:\n  generators:\n    - name: cli\n      config:\n        binary: shop\n")
	addPostsField(t, dir)
	out := clitest.CovT_capOutput(t, func() { appgen.GenerateProject(nil) })
	if !strings.Contains(readFileT(t, filepath.Join(dir, "entities", "client", "client.go")), `json:"subtitle`) {
		t.Fatalf("client not rebuilt:\n%s", out)
	}
}

func TestClientOnlyGenerateJSON(t *testing.T) {
	dir := cliTempModule(t)
	addPostsField(t, dir)
	out := clitest.CovT_capOutput(t, func() { appgen.GenerateProject([]string{"--json"}) })
	if s := strings.TrimSpace(out); (!strings.HasPrefix(s, "{") && !strings.HasPrefix(s, "[")) || !strings.Contains(out, "entities/client/client.go") {
		t.Fatalf("bad JSON:\n%s", out)
	}
}

func TestForceClientJSONIsClean(t *testing.T) {
	dir := cliTempModule(t)
	legacyClient(t, dir)
	out := clitest.CovT_capOutput(t, func() { appgen.RunGenerateClient([]string{"--force", "--json"}) })
	if s := strings.TrimSpace(out); !strings.HasPrefix(s, "{") && !strings.HasPrefix(s, "[") {
		t.Fatalf("stdout not just JSON:\n%s", out)
	}
}

func TestGenerateCLIProvenance(t *testing.T) {
	dir := cliTempModule(t)
	clitest.CovT_capOutput(t, func() { appgen.RunGenerateCLI([]string{"--binary=myapp"}) })
	mainGo := filepath.Join(dir, "cmd", "myapp", "main.gen.go")
	data := readFileT(t, mainGo)
	if m, _, ok := codegen.ReadMarker(mainGo, data); !ok || m.Kind != codegen.KindDerived || m.Generator != "cli" {
		t.Fatalf("marker = %+v (%v)", m, ok)
	}
	writeFile(t, mainGo, data+"\n// hand edit\n")
	out, code := capRun(t, func() { appgen.RunGenerateCLI([]string{"--binary=myapp"}) })
	if code > 0 || !strings.Contains(out, filepath.Join("cmd", "myapp", "main.gen.go")+" was edited since `gofastr generate cli` wrote it") || strings.Contains(out, "auth.gen.go was edited") || strings.Contains(readFileT(t, mainGo), "hand edit") {
		t.Fatalf("provenance mismatch (exit %d):\n%s", code, out)
	}
}

func TestGenerateSDKWarnsEditedOutput(t *testing.T) {
	dir := cliTempModule(t)
	clitest.CovT_capOutput(t, func() { appgen.RunGenerateSDK(nil) })
	var clientGo string
	_ = filepath.WalkDir(filepath.Join(dir, "gen", "sdk"), func(p string, d os.DirEntry, err error) error {
		if err == nil && clientGo == "" && !d.IsDir() && strings.HasSuffix(p, ".go") {
			clientGo = p
		}
		return err
	})
	if clientGo == "" {
		t.Fatal("sdk wrote no Go file")
	}
	data := readFileT(t, clientGo)
	if edited, ok := codegen.Edited(clientGo, data); !ok || edited {
		t.Fatalf("fresh sdk file: edited=%v marked=%v", edited, ok)
	}
	writeFile(t, clientGo, data+"\n// hand edit\n")
	out := clitest.CovT_capOutput(t, func() { appgen.RunGenerateSDK(nil) })
	rel, _ := filepath.Rel(dir, clientGo)
	if !strings.Contains(out, rel+" was edited since `gofastr generate sdk` wrote it") {
		t.Fatalf("no edit warning for %s:\n%s", rel, out)
	}
	if again := clitest.CovT_capOutput(t, func() { appgen.RunGenerateSDK(nil) }); strings.Contains(again, "was edited since") {
		t.Fatalf("warned again after rebuild:\n%s", again)
	}
}
