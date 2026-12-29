package appgen

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/codegen"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/entityui"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"go/build"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

//gofastr:test-reads examples/meridian/
func TestPack_ReadEntities(t *testing.T) {
	t.Parallel()
	a, err := appspec.DecodeAppSpecFile(clitest.MeridianYML())
	mustNoErr(t, err, "parse")
	got, err := PackReadEntities(clitest.MeridianDir())
	mustNoErr(t, err, "packReadEntities")
	if !reflect.DeepEqual(a.Entities, got) {
		t.Errorf("entities mismatch:\n%s", clitest.FirstAppSpecDiff(a.Entities, got))
	}
}

func TestPackReadRelations_UnsupportedOnDeleteFails(t *testing.T) {
	t.Parallel()
	src := `package entities

import (
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

func registerPosts(app *framework.App) {
	app.Entity("posts", entity.EntityConfig{
		Table: "posts",
		Relations: []entity.Relation{
			{Type: entity.RelManyToOne, Name: "author", Entity: "users", OnDelete: entity.OnDeleteAction("InvalidAction")},
		},
	})
}
`
	dir := t.TempDir()
	mustWriteFile(t, filepath.Join(dir, "entities", "posts.go"), src)
	_, err := PackReadEntities(dir)
	assertErrContains(t, err, "unsupported OnDelete", "unsupported OnDelete action")
}

func TestCodegenReadsPastAnUnreadableExposure(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	src := `package entities

const readPerm = "ledger:read"

func registerLedger(app *framework.App) {
	app.Entity("ledger", framework.EntityConfig{
		Fields:   []schema.Field{{Name: "title", Type: schema.String}},
		Exposure: &framework.ExposureConfig{Access: &framework.AccessConfig{Read: readPerm}},
	})
}
`
	mustWriteFile(t, filepath.Join(dir, "entities", "ledger.go"), src)
	if _, err := PackReadEntities(dir); err == nil {
		t.Error("PackReadEntities read an Access permission held in a constant; want a refusal")
	}
	decls, err := readEntitiesForCodegen(dir)
	if err != nil || len(decls) != 1 || len(decls[0].Fields) != 1 {
		t.Fatalf("readEntitiesForCodegen = %+v, %v; want ledger with its field", decls, err)
	}
}

func TestPackRefusesScopeItCannotRead(t *testing.T) {
	const before, after = `package entities

const (
	flagConst = true
	textConst = "team_id"
)

var (
	flagVar = true
	textVar = "team_id"
)

func registerLedger(app *framework.App) {
	app.Entity("ledger", framework.EntityConfig{
		Fields: []schema.Field{{Name: "title", Type: schema.String}},
		Scope: &framework.ScopeConfig{
			`, `,
		},
	})
}
`
	flags, texts := []string{"flagConst", "flagVar", "!flagVar", "enabled()", "nil"}, []string{"textConst", "textVar", `"team" + "_id"`, "column()", "nil"}
	for _, tc := range []struct {
		setting string
		values  []string
	}{
		{"MultiTenant", flags}, {"TenantField", texts}, {"SoftDelete", flags}, {"OwnerField", texts}, {"CrossOwnerRead", texts},
	} {
		for _, value := range tc.values {
			dir := t.TempDir()
			mustWriteFile(t, filepath.Join(dir, "entities", "ledger.go"), before+tc.setting+": "+value+after)
			at := fmt.Sprintf("entities/ledger.go:17:%d", 6+len(tc.setting))
			decls, err := PackReadEntities(dir)
			if err == nil {
				t.Errorf("Scope{%s: %s} packed as %+v; want a refusal", tc.setting, value, decls[0].Scope)
				continue
			}
			assertErrContains(t, err, tc.setting+": "+value, at, `entity "ledger"`, "Scope."+tc.setting)
			if decls, err := readEntitiesForCodegen(dir); err != nil || len(decls) != 1 || len(decls[0].Fields) != 1 {
				t.Errorf("Scope{%s: %s}: readEntitiesForCodegen = %+v, %v; want ledger with its field", tc.setting, value, decls, err)
			}
		}
	}
}

func TestCodegenRefusesAnUnreadableValueItNeeds(t *testing.T) {
	for value, field := range map[string]string{
		"Max":      `Type: schema.String, Max: titleMax`,
		"WireName": `Type: schema.String, WireName: "heading"`,
		"Type":     `Type: titleType`,
	} {
		dir := t.TempDir()
		mustWriteFile(t, filepath.Join(dir, "entities", "ledger.go"), `package entities

func registerLedger(app *framework.App) {
	app.Entity("ledger", framework.EntityConfig{
		Scope:  &framework.ScopeConfig{OwnerField: ownerColumn},
		Fields: []schema.Field{{Name: "title", `+field+`}},
	})
}
`)
		_, err := readEntitiesForCodegen(dir)
		assertErrContains(t, err, field, "entities/ledger.go:6:", `entity "ledger": Fields "title": `+value)
	}
}

//gofastr:test-reads framework/docs/content/tutorial-app-spec.md
func TestReadmeQuickstartAppSpecRuns(t *testing.T) {
	clitest.VariantBuild(t, "framework/docs/content/tutorial-app-spec.md")
	baseURL, output := runTutorialApp(t, generateTutorialApp(t))
	clitest.WaitForHTTP(t, baseURL+"/api/notes", output)
	resp, err := http.Get(baseURL + "/api/notes")
	mustNoErr(t, err)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/notes = %d, want 200\n%s", resp.StatusCode, output.String())
	}
	screenResp, err := http.Get(baseURL + "/")
	mustNoErr(t, err)
	screenBody, _ := io.ReadAll(screenResp.Body)
	screenResp.Body.Close()
	if screenResp.StatusCode != http.StatusOK || !strings.Contains(string(screenBody), "My Notes") {
		t.Fatalf("GET / = %d, want 200 with My Notes\n%s", screenResp.StatusCode, output.String())
	}
	mcpResp, err := http.Post(baseURL+"/mcp", "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`))
	if err != nil {
		t.Fatalf("POST /mcp tools/list: %v\n%s", err, output.String())
	}
	mcpBody, _ := io.ReadAll(mcpResp.Body)
	mcpResp.Body.Close()
	assertContains(t, string(mcpBody), "notes_list")
}

func generateTutorialApp(t *testing.T) string {
	t.Helper()
	yamlBlock, _, initBlock := clitest.ReadmeQuickstartBlocks(t)
	dir := t.TempDir()
	repoRoot := initLocalGoMod(t, dir, clitest.QuickstartModule(t, initBlock))
	mustNoErr(t, clitest.CopyGoSum(repoRoot, dir), "copy go.sum")
	mustWriteFile(t, filepath.Join(dir, "gofastr.yml"), yamlBlock)
	bp, err := appspec.LoadAppSpec(filepath.Join(dir, "gofastr.yml"))
	mustNoErr(t, err, "README app spec failed to load")
	for _, file := range mustRenderAppSpecFiles(t, bp) {
		mustWriteFile(t, filepath.Join(dir, file.Name), file.Content)
	}
	return dir
}

func runTutorialApp(t *testing.T, dir string) (string, *clitest.SyncBuffer) {
	t.Helper()
	appBin := clitest.TestExecutablePath(filepath.Join(dir, "readme-quickstart-app"))
	buildCmd := exec.Command("go", "build", "-mod=mod", "-o", appBin, ".")
	buildCmd.Dir = dir
	if output, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("README quickstart app did not build: %v\n%s", err, output)
	}
	addr := clitest.FreeAddr(t)
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, appBin)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "PORT="+addr, "DATABASE_URL=file:"+filepath.Join(dir, "readme-quickstart.db"))
	output := &clitest.SyncBuffer{}
	cmd.Stdout, cmd.Stderr = output, output
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatalf("start README quickstart app: %v", err)
	}
	t.Cleanup(func() { cancel(); _ = cmd.Wait() })
	return "http://" + addr, output
}

//gofastr:test-reads framework/docs/content/tutorial-app-spec.md
func TestTutorialOwnedStepsRun(t *testing.T) {
	clitest.VariantBuild(t, "framework/docs/content/tutorial-app-spec.md")
	dir := generateTutorialApp(t)
	applyTutorialOwnedSteps(t, dir)
	baseURL, output := runTutorialApp(t, dir)
	clitest.WaitForHTTP(t, baseURL+"/about", output)
	c := tutorialClient{t, baseURL, output}
	resp, body := c.call(nil, http.MethodGet, "/about", "")
	c.want("GET /about", resp, body, http.StatusOK)
	resp, body = c.call(nil, http.MethodGet, "/api/notes", "")
	c.want("anonymous list", resp, body, http.StatusUnauthorized)
	ada, grace := c.signIn("ada@example.com"), c.signIn("grace@example.com")
	resp, body = c.call(ada, http.MethodPost, "/api/notes", `{"title":"Private note"}`)
	c.want("create a note", resp, body, http.StatusCreated)
	var created struct{ Data struct{ ID, UserID string } }
	err := json.Unmarshal([]byte(body), &created)
	note := created.Data
	if err != nil || note.ID == "" || note.UserID == "" {
		t.Fatalf("created note missing id or owner: %s (%v)", body, err)
	}
	resp, body = c.call(grace, http.MethodGet, "/api/notes/"+note.ID, "")
	c.want("another user's note", resp, body, http.StatusNotFound)
	resp, body = c.call(grace, http.MethodGet, "/api/notes", "")
	c.want("another user's list", resp, body, http.StatusOK)
	assertNotContains(t, body, "Private note")
	resp, body = c.call(ada, http.MethodDelete, "/api/notes/"+note.ID, "")
	c.want("delete without notes:delete", resp, body, http.StatusForbidden)
}

func applyTutorialOwnedSteps(t *testing.T, dir string) {
	t.Helper()
	entity := clitest.TutorialBlock(t, "## 2.", "app.Entity(")
	policy := clitest.TutorialBlock(t, "## 2.", "NewRolePolicy()")
	screen := clitest.TutorialBlock(t, "## 3.", "type AboutScreen")
	register := clitest.TutorialBlock(t, "## 3.", "site.Register(")
	editTestFile(t, filepath.Join(dir, "entities", "notes.go"), func(src string) string {
		from := strings.Index(src, "\tapp.Entity(\"notes\"")
		to := from + strings.Index(src[max(from, 0):], "\n\t})\n")
		if from < 0 || to < from {
			t.Fatalf("entities/notes.go has no app.Entity call:\n%s", src)
		}
		return src[:from] + entity + src[to+len("\n\t})"):]
	})
	editTestFile(t, filepath.Join(dir, "app.go"), func(src string) string {
		src = replaceOnce(t, src, "import (\n", "import (\n\t\"github.com/DonaldMurillo/gofastr/framework/access\"\n")
		const session = "fwApp.Use(auth.SessionMiddleware(authMgr))\n"
		return replaceOnce(t, src, session, session+policy+"\n")
	})
	mustWriteFile(t, filepath.Join(dir, "screen_about.go"), screen)
	editTestFile(t, filepath.Join(dir, "screens_register.go"), func(src string) string {
		const mount = "func mountGenerated(fwApp *framework.App, site *app.App, db *sql.DB) {\n"
		return replaceOnce(t, src, mount, mount+register+"\n")
	})
}

type tutorialClient struct {
	t       *testing.T
	baseURL string
	output  fmt.Stringer
}

func (c tutorialClient) call(session *http.Cookie, method, path, body string) (*http.Response, string) {
	c.t.Helper()
	req, err := http.NewRequest(method, c.baseURL+path, strings.NewReader(body))
	if err != nil {
		c.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if session != nil {
		req.AddCookie(session)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatalf("%s %s: %v\n%s", method, path, err, c.output)
	}
	defer resp.Body.Close()
	got, _ := io.ReadAll(resp.Body)
	return resp, string(got)
}

func (c tutorialClient) want(what string, resp *http.Response, body string, code int) {
	c.t.Helper()
	if resp.StatusCode != code {
		c.t.Fatalf("%s = %d, want %d: %s\n%s", what, resp.StatusCode, code, body, c.output)
	}
}

func (c tutorialClient) signIn(email string) *http.Cookie {
	c.t.Helper()
	creds := `{"email":"` + email + `","password":"correct-horse-battery-staple"}`
	resp, body := c.call(nil, http.MethodPost, "/auth/register", creds)
	c.want("register", resp, body, http.StatusAccepted)
	resp, body = c.call(nil, http.MethodPost, "/auth/login", creds)
	c.want("login", resp, body, http.StatusOK)
	for _, cookie := range resp.Cookies() {
		if strings.Contains(cookie.Name, "session") {
			return cookie
		}
	}
	c.t.Fatalf("login set no session cookie: %v", resp.Cookies())
	return nil
}

func editTestFile(t *testing.T, path string, edit func(string) string) {
	t.Helper()
	mustWriteFile(t, path, edit(mustReadFile(t, path)))
}

func replaceOnce(t *testing.T, src, old, repl string) string {
	t.Helper()
	if n := strings.Count(src, old); n != 1 {
		t.Fatalf("generated file holds %q %d times, want once", old, n)
	}
	return strings.Replace(src, old, repl, 1)
}

//gofastr:test-reads framework/docs/content/app-spec.md
func TestAppSpecDocEndpointExampleRenders(t *testing.T) {
	doc := mustReadFile(t, filepath.Join(clitest.RepoRootDir(t), "framework/docs/content/app-spec.md"))
	endpoints, err := clitest.FencedBlock(doc, "yaml", "name: publish_digest")
	mustNoErr(t, err)
	bp := mustLoadAppSpec(t, "app:\n  name: Digests\n  module: example.com/digests\nentities:\n  - name: digests\n    crud: true\n    mcp: true\n    fields:\n      - name: title\n        type: string\n"+endpoints+"\n")
	mustRenderAppSpecFiles(t, bp)
}

func TestViewStubWiring(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{App: appspec.AppSpecApp{Name: "Demo", Module: "example.com/demo"}, Entities: []framework.EntityDeclaration{{
		Name: "posts", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}},
		Display: &entity.DisplayConfig{Views: []entity.ListView{{Key: "mine"}, {Key: "named", Where: `title = "hello"`}}},
	}}}
	mustNoErr(t, appspec.ValidateAppSpec(bp), "caller-dependent view must validate")
	files, err := RenderAppSpecCode(bp)
	mustNoErr(t, err)
	byName := filesByName(files)
	assertFileContains(t, byName, "app.go", "fwApp.EntityUI(withViewStubs(fwApp, appExtensions))")
	stub := byName["view_stubs.go"]
	assertContains(t, stub, "Filter != nil", "return nil, fmt.Errorf(", "filter is not written yet", "extensions.go")
	assertFileContains(t, byName, "view_stubs_posts_init.go", `{"posts", "mine"}`)
	assertFileNotContains(t, byName, "view_stubs_posts_init.go", `{"posts", "named"}`)

	bp.Entities[0].Display = nil
	files, err = RenderAppSpecCode(bp)
	mustNoErr(t, err)
	byName = filesByName(files)
	if byName["view_stubs.go"] != stub || !strings.Contains(byName["app.go"], "withViewStubs") {
		t.Error("base view-stub seam must be independent of the view list")
	}
}

type viewStubHost struct {
	entityui.Host
	reg entity.Registry
}

func (h viewStubHost) Registry() entity.Registry { return h.reg }

func TestViewStubFailsClosed(t *testing.T) {
	t.Parallel()
	reg := framework.NewRegistry()
	e := entity.Define("posts", entity.EntityConfig{Display: &entity.DisplayConfig{Views: []entity.ListView{{Key: "mine"}, {Key: "owned"}}}})
	mustNoErr(t, reg.Register(e))
	want := &filter.Predicate{Field: "id", Op: filter.OpEq, Value: "caller"}
	owned := entityui.Extensions{Entities: map[string]entityui.Extension{"posts": {Views: map[string]entityui.ViewFunc{
		"owned": {Filter: func(context.Context) (*filter.Predicate, error) { return want, nil }},
		"mine":  {Show: func(context.Context) bool { return false }},
	}}}}
	ext := fillViewStubs(reg, owned, [][2]string{{"posts", "mine"}, {"posts", "owned"}})
	if _, err := entityui.New(viewStubHost{reg: reg}, ext); err != nil {
		t.Fatalf("stubbed extensions refuse boot: %v", err)
	}
	got, err := ext.Entities["posts"].Views["mine"].Filter(context.Background())
	if got != nil {
		t.Fatalf("expected nil predicate, got %v", got)
	}
	assertErrContains(t, err, "stub filter", `view "mine"`, "filter is not written yet", "extensions.go")
	if got, err = ext.Entities["posts"].Views["owned"].Filter(context.Background()); got != want || err != nil {
		t.Fatalf("owned filter replaced: %v, %v", got, err)
	}
	if owned.Entities["posts"].Views["mine"].Filter != nil || ext.Entities["posts"].Views["mine"].Show == nil {
		t.Error("owned extensions mutated or Show callback lost")
	}
	fresh := fillViewStubs(reg, entityui.Extensions{}, [][2]string{{"posts", "mine"}, {"posts", "owned"}})
	if _, err := entityui.New(viewStubHost{reg: reg}, fresh); err != nil {
		t.Fatalf("fresh scaffold refuses boot: %v", err)
	}
}

func TestViewStubsAdditive(t *testing.T) {
	for _, hasViews := range []bool{false, true} {
		t.Run(fmt.Sprint(hasViews), func(t *testing.T) {
			checkViewStubsAdditiveCase(t, hasViews)
		})
	}
}

func checkViewStubsAdditiveCase(t *testing.T, hasViews bool) {
	t.Helper()
	bp := appspec.AppSpec{App: appspec.AppSpecApp{Name: "Demo", Module: "example.com/demo"}, Entities: []framework.EntityDeclaration{{Name: "posts", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}}}}}
	if hasViews {
		bp.Entities[0].Display = &entity.DisplayConfig{Views: []entity.ListView{{Key: "mine"}}}
	}
	files, err := RenderAppSpecCode(bp)
	mustNoErr(t, err)
	initial := filesByName(files)
	assertFileContains(t, initial, "app.go", "fwApp.EntityUI(withViewStubs(fwApp, appExtensions))")
	if initial["view_stubs.go"] == "" {
		t.Fatal("base app must always wire the additive view-stub seam")
	}
	added := bp.Entities[0]
	added.Name = "comments"
	added.Display = &entity.DisplayConfig{Views: []entity.ListView{{Key: "assigned"}}}
	more, err := RenderAppSpecCode(appspec.AppSpec{Entities: []framework.EntityDeclaration{added}})
	mustNoErr(t, err)
	for _, f := range more {
		if _, exists := initial[f.Name]; !exists {
			initial[f.Name] = f.Content
		}
	}
	assertFileContains(t, initial, "view_stubs_comments_init.go", `{"comments", "assigned"}`)
	if hasViews {
		assertFileContains(t, initial, "view_stubs_posts_init.go", `{"posts", "mine"}`)
	}
}

func TestViewStubsAddFiles(t *testing.T) {
	for _, hasViews := range []bool{false, true} {
		t.Run(fmt.Sprint(hasViews), func(t *testing.T) {
			checkViewStubsAddFilesCase(t, hasViews)
		})
	}
}

func checkViewStubsAddFilesCase(t *testing.T, hasViews bool) {
	t.Helper()
	yml := addTestAppSpec("example.com/addtest")
	if hasViews {
		yml = strings.Replace(yml, "  - name: posts\n", "  - name: posts\n    display:\n      views:\n        - key: mine\n          label: Mine\n", 1)
	}
	dir, path := clitest.AddSetup(t, yml)
	clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: path}) })
	beforeApp, beforeBase := clitest.ReadFile(t, dir, "app.go"), clitest.ReadFile(t, dir, "view_stubs.go")
	var beforePosts string
	if hasViews {
		beforePosts = clitest.ReadFile(t, dir, "view_stubs_posts_init.go")
	}
	fragment := filepath.Join(dir, "fragment.yml")
	clitest.WriteFileAll(t, fragment, "entities:\n  - name: comments\n    fields:\n      - name: body\n        type: string\n    display:\n      views:\n        - key: assigned\n          label: Assigned\n")
	expectExit(t, -1, func() { GenerateFromAppSpec(GenerateOptions{Spec: fragment, add: true}) })
	comments := clitest.ReadFile(t, dir, "view_stubs_comments_init.go")
	assertContains(t, comments, `{"comments", "assigned"}`)
	marker, _, ok := codegen.ReadMarker("view_stubs_comments_init.go", comments)
	if !ok || marker.Kind != codegen.KindScaffold || marker.Generator != "app" {
		t.Fatalf("view registration must be app scaffold: %#v", marker)
	}
	if clitest.ReadFile(t, dir, "app.go") != beforeApp || clitest.ReadFile(t, dir, "view_stubs.go") != beforeBase || !strings.Contains(beforeApp, "EntityUI(withViewStubs(fwApp, appExtensions))") {
		t.Fatal("--add changed existing wiring or base seam")
	}
	if hasViews && clitest.ReadFile(t, dir, "view_stubs_posts_init.go") != beforePosts {
		t.Fatal("--add changed existing view registration")
	}
}

func TestGenerateNavWarns(t *testing.T) {
	_, path := clitest.AddSetup(t, addTestAppSpec("example.com/addtest")+"nav:\n  - label: Owned\n    href: /owned\n")
	out := clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: path}) })
	assertContains(t, out, "nav[0].href", "strict boot refuses")
}

func TestEntityViewStubFilesAreBuilt(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{App: appspec.AppSpecApp{Name: "Demo", Module: "example.com/demo"}}
	for _, name := range []string{"test", "js", "arm", "screen"} {
		bp.Entities = append(bp.Entities, framework.EntityDeclaration{Name: name, Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}}, Display: &entity.DisplayConfig{Views: []entity.ListView{{Key: "mine"}}}})
	}
	files, err := RenderAppSpecCode(bp)
	mustNoErr(t, err)
	dir := t.TempDir()
	var names []string
	for _, f := range files {
		if strings.Contains(f.Content, "generatedViewStubs = append") {
			mustWriteFile(t, filepath.Join(dir, f.Name), f.Content)
			names = append(names, f.Name)
		}
	}
	pkg, err := build.Default.ImportDir(dir, 0)
	mustNoErr(t, err)
	if len(names) != 4 {
		t.Fatalf("got %d registrations, want 4", len(names))
	}
	for _, ent := range []string{"test", "js", "arm", "screen"} {
		name := "view_stubs_" + ent + "_init.go"
		if !slices.Contains(pkg.GoFiles, name) {
			t.Errorf("%s excluded from normal build: GoFiles=%v", name, pkg.GoFiles)
		}
	}
}

func TestViewStubsIgnoreStaleRegistrations(t *testing.T) {
	for _, change := range []string{"entity_removed", "view_renamed", "view_has_where", "display_removed"} {
		t.Run(change, func(t *testing.T) {
			checkStaleViewStubCase(t, change)
		})
	}
}

func checkStaleViewStubCase(t *testing.T, change string) {
	t.Helper()
	reg := framework.NewRegistry()
	display := &entity.DisplayConfig{Views: []entity.ListView{{Key: "mine"}}}
	stale := [2]string{"posts", "old"}
	switch change {
	case "entity_removed":
		stale[0] = "removed"
	case "view_has_where":
		display.Views = append(display.Views, entity.ListView{Key: "old", Where: `id = "one"`})
	case "display_removed":
		stale[0] = "no_display"
		mustNoErr(t, reg.Register(entity.Define("no_display", entity.EntityConfig{})))
	}
	mustNoErr(t, reg.Register(entity.Define("posts", entity.EntityConfig{Display: display})))
	ext := fillViewStubs(reg, entityui.Extensions{}, [][2]string{stale, {"posts", "mine"}})
	if _, err := entityui.New(viewStubHost{reg: reg}, ext); err != nil {
		t.Errorf("stale registration refused EntityUI boot: %v", err)
	}
	if _, exists := ext.Entities[stale[0]].Views[stale[1]]; exists {
		t.Errorf("stale %q/%q received a filter", stale[0], stale[1])
	}
	live := ext.Entities["posts"].Views["mine"].Filter
	if live == nil {
		t.Fatal("remaining where-less view lost its default filter")
	}
	pred, err := live(context.Background())
	if pred != nil {
		t.Fatalf("expected nil predicate, got %v", pred)
	}
	assertErrContains(t, err, "live filter", "filter is not written yet")
}

func TestViewStubFilenameDoesNotCollideWithScreen(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{App: appspec.AppSpecApp{Name: "Demo", Module: "example.com/demo"},
		Entities: []framework.EntityDeclaration{{Name: "screen", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}}, Display: &entity.DisplayConfig{Views: []entity.ListView{{Key: "mine"}}}}},
		Screens:  []appspec.AppSpecScreen{{Name: "view_stubs", Route: "/guide", Title: "generatedViewStubs = append"}}}
	files, err := RenderAppSpecCode(bp)
	mustNoErr(t, err)
	seen := map[string]bool{}
	for _, file := range files {
		if seen[file.Name] {
			t.Errorf("generator emits duplicate filename %s", file.Name)
		}
		seen[file.Name] = true
	}
	for _, name := range []string{"screen_view_stubs.go", "view_stubs_screen_init.go"} {
		if !seen[name] {
			t.Errorf("missing distinct file %s", name)
		}
	}
}
