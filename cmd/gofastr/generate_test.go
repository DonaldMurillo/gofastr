package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/generatecmd"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/harnesscmd"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/themecmd"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	uitheme "github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

func TestGenerateTypeScriptCommandShowsMigrationError(t *testing.T) {
	t.Parallel()
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "run", "./cmd/gofastr", "generate", "ts")
	cmd.Dir = repoRoot
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "TypeScript codegen has been removed") || !strings.Contains(string(out), "codegen.md") {
		t.Fatalf("generate ts: err=%v\n%s", err, out)
	}
}

func TestGenerateProjectDryRunJSONValidatesOutputBeforeExtensions(t *testing.T) {
	t.Parallel()
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	marker := filepath.Join(dir, "extension-ran")
	extCommand := clitest.WriteReportExtension(t, dir, marker)
	clitest.WriteTestFile(t, filepath.Join(dir, "reports.codegen.json"), `{"name":"reports"}`)
	clitest.WriteTestFile(t, filepath.Join(dir, "gofastr.settings.yml"), "version: 1\ncodegen:\n  output: generated\n  generators:\n    - name: custom/reports\n      extension: report-generator\n      source:\n        type: json_file\n        path: reports.codegen.json\n  extensions:\n    - name: report-generator\n      command: "+extCommand+"\n")
	cmd := exec.Command("go", "run", "./cmd/gofastr", "generate", "--config="+filepath.Join(dir, "gofastr.settings.yml"), "--out=..", "--dry-run", "--json")
	cmd.Dir = repoRoot
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err == nil {
		t.Fatalf("expected non-zero exit\n%s", stdout.String())
	}
	if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
		t.Fatalf("extension executed before output validation: %v", statErr)
	}
	var got struct {
		Files  []any `json:"files"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil || len(got.Files) != 0 || len(got.Errors) != 1 || !strings.Contains(got.Errors[0].Message, "would target the working directory") {
		t.Fatalf("dry-run JSON (%v): %#v\nstderr: %s", err, got, stderr.String())
	}
}

const a11ySignupSnapshot = `- main:
  - heading "Create account" [level=1]
  - paragraph: Start your free trial.
  - textbox "Email"
  - textbox "Password"
  - combobox "Country":
    - option "Canada" [selected]
    - option "Mexico"
  - radiogroup "Plan":
    - radio "Free" [checked]
    - radio "Pro"
  - spinbutton "Seats"
  - switch "Newsletter"
  - checkbox "I agree" [checked]
  - button "Sign up"
  - separator
  - heading "Recent signups" [level=2]
  - table "Recent signups":
    - row:
      - columnheader "Name"
      - columnheader "Plan"
    - row:
      - cell "Ada"
      - cell "Pro"
  - list:
    - listitem:
      - link "Terms":
        - /url: /terms
    - listitem: No card needed
  - alert: Trial ends in 14 days.
`

func TestGenerateScreenFromA11yBuilds(t *testing.T) {
	dir, _ := generateBaseProject(t, clitest.AddScreenBaseAppSpec("example.com/addtest"))
	snap := filepath.Join(dir, "signup.aria.yml")
	if err := os.WriteFile(snap, []byte(a11ySignupSnapshot), 0o600); err != nil {
		t.Fatal(err)
	}
	var out string
	if code := clitest.CovT_capExit(t, func() {
		out = clitest.CovT_capStdout(t, func() { generatecmd.RunGenerate([]string{"screen", "signup", "--from-a11y=" + snap}) })
	}); code != -1 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	src := inlinePhrases(clitest.ReadFile(t, dir, "screen_signup.go"))
	for _, want := range []string{
		`ui.PageHeader(ui.PageHeaderConfig{Title: "Create account", Subtitle: "Start your free trial."`,
		`ui.Form(ui.FormConfig{Action: "/signup"`, `SubmitLabel: "Sign up"`,
		`ui.TextField(ui.TextFieldConfig{Ctx: ctx, Name: "password", Label: "Password"`,
		`ui.Select(ui.SelectConfig{Ctx: ctx, Name: "country", Label: "Country"`,
		`ui.RadioGroup(ui.RadioGroupConfig{Ctx: ctx, Name: "plan", Legend: "Plan"`,
		`ui.NumberField(`, `ui.Switch(`, `ui.Checkbox(ui.ToggleConfig{Ctx: ctx, Name: "i_agree", Label: "I agree", Checked: true`,
		`ui.DataTableRows(ui.DataTableConfig{Caption: "Recent signups", CaptionHidden: true`,
		`ui.Link(ui.LinkConfig{Href: "/terms", Text: "Terms"`, `html.UnorderedList(`, `ui.Callout(`, `ui.Divider(`,
	} {
		if !strings.Contains(src, want) {
			t.Errorf("screen_signup.go missing %s", want)
		}
	}
	clitest.BuildGenerated(t, dir)
}

func TestMigrateGenerate_EndToEnd(t *testing.T) {
	bin, err := exec.LookPath("gofastr")
	if err != nil {
		t.Skip("gofastr binary not on PATH")
	}
	dir := t.TempDir()
	migDir := filepath.Join(dir, "migrations")
	writeSpec := func(fields string) {
		clitest.WriteTestFile(t, filepath.Join(dir, "gofastr.yml"), "app:\n  name: testapp\nentities:\n  - name: posts\n    table: posts\n    fields:\n"+fields)
	}
	gen := func(name string) string {
		cmd := exec.Command(bin, "migrate", "generate", name, "--from=gofastr.yml", "--migrations=migrations")
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("generate %s: %v\n%s", name, err, out)
		}
		return string(out)
	}
	writeSpec("      - name: title\n        type: string\n        required: true\n")
	gen("create_posts")
	body, err := os.ReadFile(filepath.Join(migDir, "0001_create_posts.sql"))
	if err != nil || !strings.Contains(string(body), "CREATE TABLE IF NOT EXISTS posts") || !strings.Contains(string(body), "-- +migrate Down") || !strings.Contains(string(body), "DROP TABLE") {
		t.Fatalf("first migration (%v):\n%s", err, body)
	}
	if _, err := os.Stat(filepath.Join(migDir, "schema.snapshot.json")); err != nil {
		t.Fatalf("snapshot missing: %v", err)
	}
	writeSpec("      - name: title\n        type: string\n        required: true\n      - name: views\n        type: int\n")
	gen("add_views")
	body2, err := os.ReadFile(filepath.Join(migDir, "0002_add_views.sql"))
	if err != nil || strings.Contains(string(body2), "CREATE TABLE") || !strings.Contains(string(body2), "ADD COLUMN views") {
		t.Fatalf("second migration (%v):\n%s", err, body2)
	}
	if out := gen("noop"); !strings.Contains(out, "up to date") {
		t.Fatalf("noop out: %s", out)
	}
	if _, err := os.Stat(filepath.Join(migDir, "0003_noop.sql")); !os.IsNotExist(err) {
		t.Fatal("noop wrote migration")
	}
	apply := exec.Command(bin, "migrate", "up", "--db-url="+filepath.Join(dir, "app.db"), "--driver=sqlite3")
	apply.Dir = dir
	if out, err := apply.CombinedOutput(); err != nil {
		t.Fatalf("migrate up: %v\n%s", err, out)
	}
}

func newTestServer(t *testing.T) *themecmd.ThemeEditServer {
	t.Helper()
	outDir := filepath.Join(t.TempDir(), "theme")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	base := uitheme.Default()
	a := app.NewApp("theme-edit-test").WithTheme(base)
	a.Register("/preview", &themecmd.GalleryPreviewScreen{}, nil)
	return &themecmd.ThemeEditServer{
		Host: uihost.New(a), Base: base, Working: base, OutPath: filepath.Join(outDir, "theme.go"),
		Hosts: []string{"127.0.0.1:0"}, Origins: []string{"http://127.0.0.1:0"}, Token: "test-token", // not-a-secret: test fixture
	}
}

func TestInjectEveryThemeStringReachesNestedFields(t *testing.T) {
	t.Parallel()
	th := uitheme.Default()
	clitest.InjectEveryThemeString(reflect.ValueOf(&th).Elem(), "SENTINEL")
	for name, got := range map[string]string{
		"Colors.Primary.Value": th.Colors.Primary.Value, "Fonts.Body.Value": th.Fonts.Body.Value,
		"Shadows.MD.Value": th.Shadows.MD.Value, "Easings.Spring.Value": th.Easings.Spring.Value,
		"Typography.Base.Value": th.Typography.Base.Value, "Code.KW.Value": th.Code.KW.Value, "Name": th.Name,
	} {
		if got != "SENTINEL" {
			t.Errorf("%s = %q", name, got)
		}
	}
}

func TestThemeHelpRoutesLocally(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"theme", "--help"}, "Usage: gofastr theme <subcommand>"},
		{[]string{"theme", "edit", "--help"}, "Usage: gofastr theme edit"},
		{[]string{"semantic", "--help"}, "semantic search for the project at cwd"},
	} {
		out := clitest.CovT_capStdout(t, func() { dispatch(tc.args) })
		if !strings.Contains(out, tc.want) || strings.Contains(out, "Start dev server with auto-restart") {
			t.Errorf("%v help mismatch:\n%s", tc.args, out)
		}
	}
	var code int
	out := clitest.CovT_capStdout(t, func() { code = clitest.CovT_capExit(t, func() { dispatch([]string{"theme", "edit", "help"}) }) })
	if code != -1 || !strings.Contains(out, "Usage: gofastr theme edit") || strings.Contains(out, "Unknown flag") {
		t.Errorf("theme edit help: exit %d:\n%s", code, out)
	}
}

func TestThemeEditTokenIsNotTheHarnessSigningKey(t *testing.T) {
	t.Setenv("GOFASTR_HARNESS_MACHINE_KEY", strings.Repeat("ab", 32))
	signingKey := hex.EncodeToString(harnesscmd.DeriveListenerSecret())
	srv := newTestServer(t)
	tok, err := themecmd.NewThemeEditToken()
	if err != nil {
		t.Fatal(err)
	}
	srv.Token = tok
	rec := httptest.NewRecorder()
	srv.ServeControlsPage(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	body := rec.Body.String()
	if !strings.Contains(body, `name="theme-edit-token"`) || !strings.Contains(body, `content="`+tok+`"`) {
		t.Fatalf("missing token meta:\n%s", clitest.Truncate(body, 400))
	}
	if tok == signingKey {
		t.Fatal("theme edit token equals harness signing key")
	}
	if tok2, err := themecmd.NewThemeEditToken(); err != nil || tok == tok2 {
		t.Fatalf("token not per-session random: %q %v", tok2, err)
	}
}

func startAppBin(t *testing.T, bin, dir, dbFile, probePath string) (string, *clitest.SyncBuffer) {
	t.Helper()
	addr := clitest.FreeAddr(t)
	cmd := exec.Command(bin)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "PORT="+addr, "DATABASE_URL=file:"+dbFile)
	var output clitest.SyncBuffer
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Start(); err != nil {
		t.Fatalf("start app: %v", err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() })
	baseURL := "http://" + addr
	clitest.WaitForHTTP(t, baseURL+probePath, &output)
	return baseURL, &output
}

func httpGetBody(t *testing.T, client *http.Client, url string) (int, string) {
	t.Helper()
	resp, err := client.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	return resp.StatusCode, string(b)
}

func TestInitScaffoldBootsSecureByDefault(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and boots a scaffolded app")
	}
	clitest.VariantBuild(t, "cmd/gofastr/internal/initcmd/")
	appDir, appBin := initScaffoldTree(t)
	entSrc, err := os.ReadFile(filepath.Join(appDir, "entities", "entities.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`app.Entity("posts"`, "entity.EntityConfig{", "[]schema.Field{", `{Name: "title"`} {
		if !strings.Contains(string(entSrc), want) {
			t.Fatalf("entities.go missing %q", want)
		}
	}
	baseURL, output := startAppBin(t, appBin, appDir, filepath.Join(t.TempDir(), "gate.db"), "/")
	checkScaffoldHomeAndAnon(t, baseURL, output)
	checkScaffoldAuthAndMCP(t, baseURL, output)
}

func checkScaffoldHomeAndAnon(t *testing.T, baseURL string, output *clitest.SyncBuffer) {
	t.Helper()
	code, homeBody := httpGetBody(t, http.DefaultClient, baseURL+"/")
	if code != http.StatusOK || !strings.Contains(homeBody, "blog") {
		t.Fatalf("GET / = %d\n%s", code, output.String())
	}
	s, e := strings.Index(homeBody, "<title>"), strings.Index(homeBody, "</title>")
	if s < 0 || e < s || homeBody[s:e+len("</title>")] != "<title>blog</title>" {
		t.Fatalf("GET / title mismatch")
	}
	for _, method := range []string{"GET", "POST"} {
		req, _ := http.NewRequest(method, baseURL+"/api/posts", strings.NewReader(`{"title":"x"}`))
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("anonymous %s /api/posts = %d, want 401", method, resp.StatusCode)
		}
	}
}

func checkScaffoldAuthAndMCP(t *testing.T, baseURL string, output *clitest.SyncBuffer) {
	t.Helper()
	checkScaffoldAuth(t, baseURL)
	checkScaffoldMCP(t, baseURL, output)
}

func checkScaffoldAuth(t *testing.T, baseURL string) {
	t.Helper()
	noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	postForm := func(path, form string) *http.Response {
		req, _ := http.NewRequest("POST", baseURL+path, strings.NewReader(form))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		resp, err := noFollow.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}
	const creds = "email=first%40example.com&password=correct-horse-9"
	reg := postForm("/auth/register", creds+"&next=%2Flogin%3Fregistered%3D1")
	if reg.StatusCode != http.StatusSeeOther || reg.Header.Get("Location") != "/login?registered=1" || len(reg.Cookies()) != 0 {
		t.Fatalf("register = %d loc=%q cookies=%d", reg.StatusCode, reg.Header.Get("Location"), len(reg.Cookies()))
	}
	if _, b := httpGetBody(t, http.DefaultClient, baseURL+"/login?registered=1"); !strings.Contains(b, "Account created. Sign in to continue.") {
		t.Fatal("missing account-created notice")
	}
	if _, b := httpGetBody(t, http.DefaultClient, baseURL+"/login?next=%2Fposts%3Fpage%3D2"); !strings.Contains(b, `name="next" type="hidden" value="/posts?page=2"`) {
		t.Fatal("missing next hidden input")
	}
	login := postForm("/auth/login", creds+"&next=%2F")
	if login.StatusCode != http.StatusSeeOther || len(login.Cookies()) == 0 {
		t.Fatalf("login = %d cookies=%d", login.StatusCode, len(login.Cookies()))
	}
	authed, _ := http.NewRequest("GET", baseURL+"/api/posts", nil)
	for _, c := range login.Cookies() {
		authed.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(authed)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("signed-in GET /api/posts = %d", resp.StatusCode)
	}
}

func checkScaffoldMCP(t *testing.T, baseURL string, output *clitest.SyncBuffer) {
	t.Helper()
	mcpCall := func(body string) (int, string) {
		req, _ := http.NewRequest("POST", baseURL+"/mcp", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		out, _ := io.ReadAll(r.Body)
		return r.StatusCode, string(out)
	}
	status, listBody := mcpCall(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if status != http.StatusOK {
		t.Fatalf("MCP tools/list = %d", status)
	}
	for _, tool := range []string{"posts_list", "posts_get", "posts_create", "posts_update", "posts_delete"} {
		if !strings.Contains(listBody, `"`+tool+`"`) {
			t.Fatalf("tools/list missing %q", tool)
		}
	}
	if _, callBody := mcpCall(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"posts_list","arguments":{}}}`); !strings.Contains(callBody, "401") || !strings.Contains(callBody, "authentication required") {
		t.Fatalf("anonymous MCP posts_list = %s", callBody)
	}
	if strings.Contains(output.String(), "No auth is wired") || !strings.Contains(output.String(), "/mcp") {
		t.Fatalf("boot banner mismatch:\n%s", output.String())
	}
}

const sidebarGateAppSpec = `app:
  name: SidebarGate
  module: local/sidebargate
  db:
    driver: sqlite
    url: file:sidebargate.db
  auth:
    enabled: true
    dev_mode: true
  theme:
    primary: "#1E293B"
    dark:
      primary: "#93C5FD"
      primary-fg: "#0F172A"

entities:
  - name: notes
    crud: true
    access:
      read:
      create: notes:write
      update: notes:write
      delete: notes:admin
    fields:
      - name: title
        type: string
        required: true

nav:
  - label: Notes
    href: /notes
  - label: Admin Console
    href: /admin-console
    role: admin

screens:
  - name: notes
    route: /notes
    title: Notes
    body:
      - type: entity_list
        entity: notes
        fields: [title]
`

func buildSidebarGateApp(t *testing.T) (work, appBin string) {
	t.Helper()
	repoRoot := clitest.RepoRootDir(t)
	work = t.TempDir()
	clitest.WriteTestFile(t, filepath.Join(work, "gofastr.yml"), sidebarGateAppSpec)
	gen := exec.Command(BuildGofastrBin(t), "generate", "app", "gofastr.yml")
	gen.Dir = work
	if out, err := gen.CombinedOutput(); err != nil {
		t.Fatalf("generate: %v\n%s", err, out)
	}
	goVersion, err := clitest.RepoGoVersion(repoRoot)
	if err != nil {
		t.Fatal(err)
	}
	clitest.WriteTestFile(t, filepath.Join(work, "go.mod"), "module local/sidebargate\n\ngo "+goVersion+"\n\nrequire github.com/DonaldMurillo/gofastr v0.0.0\n\nreplace github.com/DonaldMurillo/gofastr => "+repoRoot+"\n")
	if err := clitest.CopyGoSum(repoRoot, work); err != nil {
		t.Fatal(err)
	}
	appBin = clitest.TestExecutablePath(filepath.Join(work, "sidebargate-app"))
	appBuild := exec.Command("go", "build", "-mod=mod", "-o", appBin, ".")
	appBuild.Dir = work
	if out, err := appBuild.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	return work, appBin
}

func TestGeneratedSidebarIsResolvedPerRequest(t *testing.T) {
	if testing.Short() {
		t.Skip("generates, builds, and boots an app")
	}
	clitest.VariantBuild(t)
	work, appBin := buildSidebarGateApp(t)
	baseURL, _ := startAppBin(t, appBin, work, filepath.Join(work, "gate.db"), "/notes")
	_, html := httpGetBody(t, http.DefaultClient, baseURL+"/notes")
	if strings.Contains(html, "Sign out") || strings.Contains(html, "Admin Console") || !strings.Contains(html, "Notes") || !strings.Contains(html, `href="/login"`) || !strings.Contains(html, "Sign in") {
		t.Fatalf("anonymous sidebar mismatch:\n%s", snippetAround(html, "Notes"))
	}
	if code, loginHTML := httpGetBody(t, http.DefaultClient, baseURL+"/login"); code != http.StatusOK || !strings.Contains(loginHTML, `action="/auth/login"`) {
		t.Errorf("GET /login = %d missing form", code)
	}
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	for _, p := range []string{"/auth/register", "/auth/login"} {
		r, err := client.Post(baseURL+p, "application/json", strings.NewReader(`{"email":"gate@example.com","password":"str0ng-passphrase"}`))
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		if p == "/auth/login" && r.StatusCode != http.StatusOK {
			t.Fatalf("login = %d", r.StatusCode)
		}
	}
	if _, b := httpGetBody(t, client, baseURL+"/notes"); !strings.Contains(b, "Sign out") || strings.Contains(b, "Sign in") {
		t.Errorf("signed-in sidebar mismatch")
	}
	if _, chrome := httpGetBody(t, client, baseURL+"/core-ui/widget/ui-sidebar-drawer/chrome"); !strings.Contains(chrome, "Sign out") {
		t.Errorf("signed-in drawer chrome missing Sign out")
	}
}

func snippetAround(s, needle string) string {
	i := strings.Index(s, needle)
	if i < 0 {
		return ""
	}
	return s[max(0, i-200):cli.Min(len(s), i+200)]
}

func TestInitGeneratedProjectsBuild(t *testing.T) {
	clitest.VariantBuild(t, "cmd/gofastr/internal/initcmd/", "cmd/gofastr/internal/newcmd/", "internal/analyzers/", "cmd/vettool/")
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	bin := BuildGofastrBin(t)
	t.Run("sqlite_default", func(t *testing.T) {
		project, _ := initScaffoldTree(t)
		checkMainHandsOff(t, project)
		vetWithRepoVettool(t, project)
	})
	for _, tc := range []initBuildCase{
		{name: "no_entity", args: []string{"init", "uiapp", "--module=example.com/uiapp", "--no-entity"}},
		{name: "postgres_compile", args: []string{"init", "pgapp", "--module=example.com/pgapp", "--db=postgres"}},
		{name: "template_fullstack", args: []string{"init", "fsapp", "--module=example.com/fsapp", "--template=fullstack"}, verify: true},
		{name: "template_ui", args: []string{"init", "storyapp", "--module=example.com/storyapp", "--template=ui"}, verify: true},
		{name: "template_minimal", args: []string{"init", "minapp", "--module=example.com/minapp", "--template=minimal"}},
		{name: "template_barebones", args: []string{"init", "coreapp", "--module=example.com/coreapp", "--template=barebones"}, verify: true},
	} {
		t.Run(tc.name, func(t *testing.T) { checkInitBuildCase(t, bin, repoRoot, tc) })
	}
}

type initBuildCase struct {
	name   string
	args   []string
	verify bool
}

func checkInitBuildCase(t *testing.T, bin, repoRoot string, tc initBuildCase) {
	t.Helper()
	work := t.TempDir()
	cmd := exec.Command(bin, tc.args...)
	cmd.Dir = work
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("gofastr %v: %v\n%s", tc.args, err, out)
	}
	project := filepath.Join(work, tc.args[1])
	prepareGeneratedModule(t, repoRoot, project)
	build := exec.Command("go", "build", ".")
	build.Dir, build.Env = project, append(os.Environ(), "GOFLAGS=-mod=mod")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	if !strings.Contains(tc.name, "barebones") {
		checkMainHandsOff(t, project)
	}
	if tc.verify {
		verify := exec.Command(bin, "verify")
		verify.Dir, verify.Env = project, append(os.Environ(), "GOFLAGS=-mod=mod")
		if out, err := verify.CombinedOutput(); err != nil {
			t.Fatalf("verify %s: %v\n%s", tc.name, err, out)
		}
	}
	nh := exec.Command(bin, "new", "handler", "Hello")
	nh.Dir = project
	if out, err := nh.CombinedOutput(); err != nil {
		t.Fatalf("new handler: %v\n%s", err, out)
	}
	vetWithRepoVettool(t, project)
}

func checkMainHandsOff(t *testing.T, project string) {
	t.Helper()
	src, err := os.ReadFile(filepath.Join(project, "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	if err := clitest.MainHandsOff(src); err != nil {
		t.Fatalf("%s: %v", project, err)
	}
}

func TestInitGeneratedSQLiteMigrationsRunFromCLI(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	bin, work := BuildGofastrBin(t), t.TempDir()
	cmd := exec.Command(bin, "init", "migrateapp", "--module=example.com/migrateapp")
	cmd.Dir = work
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("init: %v\n%s", err, out)
	}
	project := filepath.Join(work, "migrateapp")
	prepareGeneratedModule(t, repoRoot, project)
	for _, sub := range []string{"up", "status"} {
		c := exec.Command(bin, "migrate", sub, "--db-url="+filepath.Join(project, "cli-migrate.db"))
		c.Dir = project
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("migrate %s: %v\n%s", sub, err, out)
		}
	}
}

func TestInitCreatesGitRepo(t *testing.T) {
	t.Parallel()
	work := t.TempDir()
	cmd := exec.Command(BuildGofastrBin(t), "init", "gitapp", "--module=example.com/gitapp")
	cmd.Dir = work
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("init: %v\n%s", err, out)
	}
	if fi, err := os.Stat(filepath.Join(work, "gitapp", ".git")); err != nil || !fi.IsDir() {
		t.Fatalf(".git missing: %v", err)
	}
}

func TestInitWritesCLAUDEmd(t *testing.T) {
	t.Parallel()
	work := t.TempDir()
	cmd := exec.Command(BuildGofastrBin(t), "init", "claudeapp", "--module=example.com/claudeapp")
	cmd.Dir = work
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("init: %v\n%s", err, out)
	}
	project := filepath.Join(work, "claudeapp")
	if data, err := os.ReadFile(filepath.Join(project, "CLAUDE.md")); err != nil || string(data) != "@AGENTS.md\n" {
		t.Fatalf("CLAUDE.md = %q (%v)", data, err)
	}
	agents, err := os.ReadFile(filepath.Join(project, "AGENTS.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"gofastr agents sync", "gofastr docs --grep", "gofastr docs <topic>"} {
		if !strings.Contains(string(agents), s) {
			t.Errorf("AGENTS.md missing %q", s)
		}
	}
}

func TestThemeInitGeneratedPackageBuildsFromCLI(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	project := t.TempDir()
	goVersion, err := clitest.RepoGoVersion(repoRoot)
	if err != nil {
		t.Fatal(err)
	}
	clitest.WriteTestFile(t, filepath.Join(project, "go.mod"), "module example.com/themeapp\n\ngo "+goVersion+"\n")
	theme := exec.Command(BuildGofastrBin(t), "theme", "init")
	theme.Dir = project
	if out, err := theme.CombinedOutput(); err != nil {
		t.Fatalf("theme init: %v\n%s", err, out)
	}
	prepareGeneratedModule(t, repoRoot, project)
	test := exec.Command("go", "test", "-mod=mod", "./theme")
	test.Dir = project
	if out, err := test.CombinedOutput(); err != nil {
		t.Fatalf("theme test: %v\n%s", err, out)
	}
}

func prepareGeneratedModule(t *testing.T, repoRoot, project string) {
	t.Helper()
	if err := setUpGeneratedModule(repoRoot, project); err != nil {
		t.Fatal(err)
	}
}

func setUpGeneratedModule(repoRoot, project string) error {
	if err := clitest.CopyGoSum(repoRoot, project); err != nil {
		return fmt.Errorf("copy go.sum: %w", err)
	}
	if err := runIn(project, nil, "go", "mod", "edit", "-require=github.com/DonaldMurillo/gofastr@v0.0.0", "-replace=github.com/DonaldMurillo/gofastr="+repoRoot); err != nil {
		return err
	}
	return runIn(project, nil, "go", "mod", "tidy")
}

func TestInitEmitsFlatOwnedLayout(t *testing.T) {
	clitest.VariantBuild(t, "cmd/gofastr/internal/initcmd/")
	project, _ := initScaffoldTree(t)
	for _, rel := range []string{"main.go", "screens.go", "entities/entities.go"} {
		if _, err := os.Stat(filepath.Join(project, rel)); err != nil {
			t.Errorf("missing %s", rel)
		}
	}
	for _, rel := range []string{"screens", "screens/home.go", "gen", "gen/.gitkeep"} {
		if _, err := os.Stat(filepath.Join(project, filepath.FromSlash(rel))); !os.IsNotExist(err) {
			t.Errorf("unexpected %s", rel)
		}
	}
	screens, err := os.ReadFile(filepath.Join(project, "screens.go"))
	if err != nil || strings.Contains(string(screens), "Code generated") || !strings.Contains(string(screens), "package main") || strings.Contains(string(screens), "package screens") {
		t.Errorf("screens.go invalid (%v)", err)
	}
	if mainSrc, err := os.ReadFile(filepath.Join(project, "main.go")); err != nil || strings.Contains(string(mainSrc), `"/screens"`) || strings.Contains(string(mainSrc), "screens.HomeScreen") {
		t.Errorf("main.go invalid (%v)", err)
	}
}
