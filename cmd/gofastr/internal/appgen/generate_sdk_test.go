package appgen

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/sdk"
	"github.com/DonaldMurillo/gofastr/framework/sdkdocs"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"golang.org/x/net/html"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

// sdkFixtureDecls covers the shapes the SDK emitters must handle: a plain
// entity with an enum and a HIDDEN field (which must never surface in any
// generated file, since the SDKs are downloadable), and a search + soft-delete
// entity with a custom table name.
func sdkFixtureDecls() []framework.EntityDeclaration {
	return []framework.EntityDeclaration{
		{
			Name:  "posts",
			Table: "posts",
			Fields: []framework.FieldDeclaration{
				{Name: "title", Type: "string", Required: true},
				{Name: "views", Type: "int"},
				{Name: "published", Type: "bool"},
				{Name: "status", Type: "enum", Values: []string{"draft", "live"}},
				{Name: "secret_note", Type: "string", Hidden: true},
			},
		},
		{Pagination: &framework.PaginationDeclaration{}, Exposure: &framework.ExposureDeclaration{}, Name: "documents",
			Table: "doc_files", Scope: &framework.ScopeDeclaration{SoftDelete: true}, SearchFields: []string{"title"},
			Fields: []framework.FieldDeclaration{
				{Name: "title", Type: "string", Required: true},
				{Name: "body", Type: "text"},
			},
		},
	}
}

func sdkFixtureSpec(t *testing.T) sdkSpec {
	t.Helper()
	opts := SdkOptions{name: "myapp", sdkVersion: "1.2.3", baseURL: "https://api.example.com"}
	spec, err := buildSDKSpec(sdkFixtureDecls(), &opts)
	mustNoErr(t, err, "buildSDKSpec")
	return spec
}

func renderedSDK(t *testing.T) map[string]string {
	t.Helper()
	files, err := renderSDKFiles(sdkFixtureSpec(t), []string{"go", "js"}, true)
	mustNoErr(t, err, "renderSDKFiles")
	out := map[string]string{}
	for _, f := range files {
		out[f.Name] = f.Content
	}
	return out
}

func TestRenderSDKFiles_Layout(t *testing.T) {
	got := renderedSDK(t)
	for _, want := range []string{
		"go/client.go", "go/repositories.go", "go/local/repositories.go", "go/go.mod", "go/README.md",
		"js/client.js", "js/client.d.ts", "js/README.md",
		"dist/" + sdk.GoArtifact, "dist/" + sdk.JSArtifact,
		"dist/" + sdk.JSTypesArtifact, "dist/" + sdk.ManifestFile,
	} {
		if _, ok := got[want]; !ok {
			t.Errorf("missing generated file %s (have %d files)", want, len(got))
		}
	}
}

// The manifest describes the dist/ bytes the app serves: sdkdocs sends
// each artifact's SHA256 as its ETag and shows its size.
func TestSDKManifestMatchesDistFiles(t *testing.T) {
	got := renderedSDK(t)
	var m sdk.Manifest
	mustNoErr(t, json.Unmarshal([]byte(got["dist/"+sdk.ManifestFile]), &m))
	if len(m.Artifacts) != 3 {
		t.Fatalf("manifest lists %d artifacts, want 3", len(m.Artifacts))
	}
	for key, a := range m.Artifacts {
		data, ok := got["dist/"+a.File]
		if !ok {
			t.Fatalf("%s: no dist/%s", key, a.File)
		}
		if sum := fmt.Sprintf("%x", sha256.Sum256([]byte(data))); sum != a.SHA256 || int64(len(data)) != a.Bytes {
			t.Errorf("%s: manifest says %s (%d bytes), dist/%s is %s (%d bytes)", key, a.SHA256, a.Bytes, a.File, sum, len(data))
		}
	}
	assertContains(t, got["dist/"+sdk.JSArtifact], "gofastr:generated generator=sdk")
}

func extractGoArchiveDir(t *testing.T, data []byte) (*zip.Reader, string) {
	t.Helper()
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	mustNoErr(t, err)
	for _, f := range archive.File {
		if prefix, ok := strings.CutSuffix(f.Name, "/go.mod"); ok {
			return archive, prefix
		}
	}
	t.Fatal("Go SDK module missing from archive")
	return nil, ""
}

func servedSDKDocsText(t *testing.T, spec sdkSpec, dist fstest.MapFS) string {
	t.Helper()
	fwApp := framework.NewApp(framework.WithoutDefaultMiddleware())
	for _, decl := range spec.Decls {
		cfg, err := decl.Config()
		mustNoErr(t, err)
		fwApp.Entity(decl.Name, cfg)
	}
	coreApp := app.NewApp("My App")
	uihost.New(coreApp).Mount(fwApp.Router())
	if err := sdkdocs.Mount(coreApp, fwApp.Router(), sdkdocs.Config{
		Registry: fwApp.Registry, Artifacts: dist, IncludeGated: true,
	}); err != nil {
		t.Fatal(err)
	}
	res := httptest.NewRecorder()
	fwApp.Router().ServeHTTP(res, httptest.NewRequest(http.MethodGet, "https://localhost/docs/api", nil))
	if res.Code != http.StatusOK {
		t.Fatalf("SDK docs overview status = %d", res.Code)
	}
	var served strings.Builder
	tokens := html.NewTokenizer(res.Body)
	for kind := tokens.Next(); kind != html.ErrorToken; kind = tokens.Next() {
		if kind == html.TextToken {
			served.Write(tokens.Text())
		}
	}
	if tokens.Err() != io.EOF {
		t.Fatal(tokens.Err())
	}
	return served.String()
}

func TestSDKGoArchiveAndInstallGuidesShareDirectory(t *testing.T) {
	opts := SdkOptions{name: "My App", module: "local/my-app-sdk", sdkVersion: "1.2.3"}
	spec, err := buildSDKSpec(sdkFixtureDecls(), &opts)
	mustNoErr(t, err)
	files, err := renderSDKFiles(spec, []string{"go"}, true)
	mustNoErr(t, err)
	dist := fstest.MapFS{}
	for _, f := range files {
		if name, ok := strings.CutPrefix(f.Name, "dist/"); ok {
			dist[name] = &fstest.MapFile{Data: []byte(f.Content)}
		}
	}
	archive, dir := extractGoArchiveDir(t, dist[sdk.GoArtifact].Data)
	manifest, err := sdk.ReadManifest(dist)
	mustNoErr(t, err)
	if got := manifest.Artifacts["go"].Directory; got != dir {
		t.Errorf("manifest directory = %q, archive directory = %q", got, dir)
	}
	want := "go mod edit -replace local/my-app-sdk=./" + dir + "\n"
	readme, err := archive.Open(dir + "/README.md")
	mustNoErr(t, err)
	defer readme.Close()
	var guide bytes.Buffer
	if _, err := guide.ReadFrom(readme); err != nil {
		t.Fatal(err)
	}
	assertContains(t, guide.String(), want)
	assertContains(t, servedSDKDocsText(t, spec, dist), want)
}

func TestSDKNeverEmitsHiddenFields(t *testing.T) {
	for name, content := range renderedSDK(t) {
		if strings.HasSuffix(name, ".zip") {
			continue // binary; its inputs are the go/ files checked here
		}
		assertNotContains(t, content, "secret_note", "secretNote", "SecretNote")
	}
}

func TestSDKGoModule(t *testing.T) {
	got := renderedSDK(t)
	if want := "module local/myapp-sdk"; !strings.Contains(got["go/go.mod"], want) {
		t.Errorf("go.mod missing %q:\n%s", want, got["go/go.mod"])
	}
	for _, want := range []string{
		"Code generated by gofastr", "DO NOT EDIT",
		"package client",
		"func (c *Client) ListPosts(",
		"func (c *Client) WatchDocuments(",
		`"/doc_files"`,
	} {
		assertContains(t, got["go/client.go"], want)
	}
	assertContains(t, got["go/README.md"], "https://api.example.com", "snake_case")
}

func TestSDKJSTypedSurface(t *testing.T) {
	got := renderedSDK(t)
	js, dts := got["js/client.js"], got["js/client.d.ts"]
	for _, want := range []string{
		"export class Client", "export class ApiError",
		// Bracket, not dot: `this.<name> = …` is a JS statement position, and the
		// name comes from a developer entity declaration that no syntax gate
		// checks (there is no JS parser in the Go stdlib). See
		// TestClientJSQuotesEmittedNames. `client.posts` still resolves. Only
		// the emitted assignment form changed.
		"this[\"posts\"] = new Resource(this, \"posts\", [",
		"this[\"docFiles\"] = new Resource(this, \"doc_files\", [",
		"export const postsFields",
		"watch(onEvent, opts)",
		"_batch",
	} {
		assertContains(t, js, want)
	}
	for _, want := range []string{
		"export interface Posts {",
		"export interface PostsInput {",
		"  title: string;",                  // required → non-optional in Input
		"  views?: number | string | null;", // optional camelCase; an int past 2^53 arrives as a string; a stored null reads back
		`"draft" | "live"`,                  // enum literal union
		"export type PostsPatch = Partial<PostsInput>;",
		"readonly posts: Resource<Posts, PostsInput, PostsPatch>;",
		"readonly docFiles: Resource<Documents, DocumentsInput, DocumentsPatch>;",
		"ListResponse<T>",
	} {
		assertContains(t, dts, want)
	}
}

// Every resource property assigned in client.js must be declared in
// client.d.ts: the twin-walk guarantee.
func TestSDKJSDeclarationsInSync(t *testing.T) {
	got := renderedSDK(t)
	js, dts := got["js/client.js"], got["js/client.d.ts"]
	for _, line := range strings.Split(js, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "this.") || !strings.Contains(line, "new Resource(") {
			continue
		}
		prop := strings.TrimPrefix(line[:strings.Index(line, " =")], "this.")
		assertContains(t, dts, "readonly "+prop+": Resource<")
	}
	for _, constLine := range []string{"postsFields", "docFilesFields"} {
		assertContains(t, js, "export const "+constLine)
		assertContains(t, dts, "export declare const "+constLine)
	}
}

func TestSDKManifest(t *testing.T) {
	got := renderedSDK(t)
	m, err := sdk.ReadManifest(fstest.MapFS{
		sdk.ManifestFile: {Data: []byte(got["dist/"+sdk.ManifestFile])},
	})
	mustNoErr(t, err, "manifest")
	if m.App != "myapp" || m.SDKVersion != "1.2.3" {
		t.Fatalf("manifest stamping wrong: %+v", m)
	}
	if len(m.Entities) != 2 || m.Entities[0] != "documents" || m.Entities[1] != "posts" {
		t.Fatalf("manifest entities: %+v", m.Entities)
	}
	for _, key := range []string{"go", "js", "js-types"} {
		if _, ok := m.Artifacts[key]; !ok {
			t.Errorf("manifest missing artifact %q", key)
		}
	}
	wantHash, err := SdkSchemaHash(sdkFixtureDecls())
	mustNoErr(t, err)
	if m.SchemaHash != wantHash {
		t.Fatalf("manifest hash %s != live hash %s", m.SchemaHash, wantHash)
	}
	if int64(len(got["dist/"+sdk.JSArtifact])) != m.Artifacts["js"].Bytes {
		t.Error("manifest byte count disagrees with the artifact")
	}
}

// Two generations of an unchanged schema write the same manifest bytes
// (D-18): it carries no generation time unless --stamp-time asks for one,
// so a rerun of `gofastr generate` leaves gen/dist/manifest.json alone.
func TestSDKManifestDeterministicUnlessStamped(t *testing.T) {
	a := renderedSDK(t)["dist/"+sdk.ManifestFile]
	time.Sleep(1100 * time.Millisecond)
	b := renderedSDK(t)["dist/"+sdk.ManifestFile]
	if a != b {
		t.Fatalf("two generations wrote different manifests:\n%s\n%s", a, b)
	}
	assertNotContains(t, a, "generatedAt")
	opts, err := parseSDKOptions([]string{"--stamp-time", "--name=myapp"})
	mustNoErr(t, err)
	spec, err := buildSDKSpec(sdkFixtureDecls(), &opts)
	mustNoErr(t, err)
	files, err := renderSDKFiles(spec, []string{"js"}, true)
	mustNoErr(t, err)
	for _, f := range files {
		if f.Name != "dist/"+sdk.ManifestFile {
			continue
		}
		var m sdk.Manifest
		mustNoErr(t, json.Unmarshal([]byte(f.Content), &m))
		if m.GeneratedAt.IsZero() {
			t.Fatalf("--stamp-time wrote no generatedAt:\n%s", f.Content)
		}
		return
	}
	t.Fatal("no manifest rendered")
}

func TestSDKZipDeterministic(t *testing.T) {
	a := renderedSDK(t)["dist/"+sdk.GoArtifact]
	b := renderedSDK(t)["dist/"+sdk.GoArtifact]
	if a != b {
		t.Fatal("two generations of an unchanged schema produced different archives")
	}
	zr, err := zip.NewReader(bytes.NewReader([]byte(a)), int64(len(a)))
	mustNoErr(t, err)
	var names []string
	for _, f := range zr.File {
		names = append(names, f.Name)
	}
	want := []string{"myapp-sdk/README.md", "myapp-sdk/client.go", "myapp-sdk/go.mod", "myapp-sdk/local/repositories.go", "myapp-sdk/repositories.go"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("zip entries %v, want %v", names, want)
	}
}

func TestParseSDKOptionsRejectsUnknown(t *testing.T) {
	if _, err := parseSDKOptions([]string{"--target=rust"}); err == nil {
		t.Error("unknown target accepted")
	}
	if _, err := parseSDKOptions([]string{"--frobnicate"}); err == nil {
		t.Error("unknown flag accepted")
	}
}

func TestBuildSDKSpecRejectsUnknownEntity(t *testing.T) {
	opts := SdkOptions{name: "x", only: []string{"nope"}}
	if _, err := buildSDKSpec(sdkFixtureDecls(), &opts); err == nil {
		t.Error("typo'd --only accepted")
	}
}

func TestBuildSDKSpecSelection(t *testing.T) {
	opts := SdkOptions{name: "x", exclude: []string{"documents"}}
	spec, err := buildSDKSpec(sdkFixtureDecls(), &opts)
	mustNoErr(t, err)
	if len(spec.Entities) != 1 || spec.Entities[0].Table != "posts" {
		t.Fatalf("selection wrong: %+v", spec.Entities)
	}
}

func setupSDKAppProject(t *testing.T, specYAML, settingsYAML string) string {
	t.Helper()
	repoRoot, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	mustNoErr(t, err)
	goVersion, err := clitest.RepoGoVersion(repoRoot)
	mustNoErr(t, err, "repoGoVersion")
	dir := t.TempDir()
	mustWriteFile(t, filepath.Join(dir, "go.mod"), "module example.com/sdkapp\n\ngo "+goVersion+"\n\nrequire github.com/DonaldMurillo/gofastr v0.0.0\n\nreplace github.com/DonaldMurillo/gofastr => "+repoRoot+"\n")
	mustNoErr(t, clitest.CopyGoSum(repoRoot, dir), "copy go.sum")
	mustWriteFile(t, filepath.Join(dir, "gofastr.yml"), specYAML)
	if settingsYAML != "" {
		mustWriteFile(t, filepath.Join(dir, "gofastr.settings.yml"), settingsYAML)
	}
	t.Chdir(dir)
	return dir
}

func extractZipArchive(t *testing.T, zipPath, destRoot string) {
	t.Helper()
	raw, err := os.ReadFile(zipPath)
	mustNoErr(t, err, "zip not written")
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	mustNoErr(t, err)
	for _, f := range zr.File {
		rc, err := f.Open()
		mustNoErr(t, err)
		var buf bytes.Buffer
		_, err = buf.ReadFrom(rc)
		rc.Close()
		mustNoErr(t, err)
		clitest.WriteFileAll(t, filepath.Join(destRoot, f.Name), buf.String())
	}
}

func TestGenerateSDK_E2EDownloadedZipBuilds(t *testing.T) {
	dir := setupSDKAppProject(t, "app:\n  name: sdkapp\nentities:\n  - name: posts\n    crud: true\n    public: true\n    fields:\n      - name: title\n        type: string\n        required: true\n      - name: views\n        type: int\n", "")
	RunGenerateApp([]string{"gofastr.yml"})
	RunGenerateSDK(nil)
	RunGenerateSDK(nil)
	extract := filepath.Join(dir, "extracted")
	extractZipArchive(t, filepath.Join(dir, "gen", "sdk", "dist", sdk.GoArtifact), extract)
	cmd := exec.Command("go", "build", "./...")
	cmd.Dir = filepath.Join(extract, "sdkapp-sdk")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("downloaded Go SDK does not build standalone: %v\n%s", err, out)
	}
	m, err := sdk.ReadManifest(os.DirFS(filepath.Join(dir, "gen", "sdk", "dist")))
	mustNoErr(t, err)
	if len(m.Entities) != 1 || m.Entities[0] != "posts" {
		t.Fatalf("manifest entities: %+v", m.Entities)
	}
}

func TestGenerateSDK_CodegenConfigEntry(t *testing.T) {
	dir := setupSDKAppProject(t,
		"app:\n  name: sdkapp\nentities:\n  - name: posts\n    crud: true\n    public: true\n    fields:\n      - name: title\n        type: string\n        required: true\n",
		"codegen:\n  output: gen\n  generators:\n    - name: sdk\n      output: sdk\n      config:\n        targets: [js]\n        name: configapp\n        base_url: \"https://cfg.example.com\"\n",
	)
	RunGenerateApp([]string{"gofastr.yml"})
	RunGenerateSDK(nil)
	assertContains(t, mustReadFile(t, filepath.Join(dir, "gen", "sdk", "js", "README.md")), "https://cfg.example.com", "https://cfg.example.com/api", "configapp")
	assertPathNotExists(t, filepath.Join(dir, "gen", "sdk", "go"))
	m, err := sdk.ReadManifest(os.DirFS(filepath.Join(dir, "gen", "sdk", "dist")))
	mustNoErr(t, err)
	if _, ok := m.Artifacts["go"]; ok {
		t.Error("manifest lists a go artifact that was not generated")
	}
	mustNoErr(t, os.RemoveAll(filepath.Join(dir, "gen", "sdk")))
	GenerateProject([]string{"--config=gofastr.settings.yml"})
	assertPathExists(t, filepath.Join(dir, "gen", "sdk", "js", "client.js"))
	assertContains(t, mustReadFile(t, filepath.Join(dir, "gen", "sdk", "js", "README.md")), "https://cfg.example.com/api")
	if _, err := sdk.ReadManifest(os.DirFS(filepath.Join(dir, "gen", "sdk", "dist"))); err != nil {
		t.Fatalf("registry path did not emit a valid manifest: %v", err)
	}
}

// An explicit empty selection flag clears the settings entry's list:
// --only= is "no filter", not "unset", so it selects every entity again.
func TestSDKEmptyOnlyClearsSettings(t *testing.T) {
	dir := t.TempDir()
	clitest.WriteSettings(t, dir, "codegen:\n  generators:\n    - name: sdk\n      config:\n        only: [posts]\n        exclude: [tags]\n        api_prefix: api\n")
	t.Chdir(dir)
	opts, err := parseSDKOptions([]string{"--only=", "--exclude=", "--api-prefix="})
	mustNoErr(t, err)
	mustNoErr(t, ApplySDKConfigDefaults(&opts))
	if len(opts.only) != 0 || len(opts.exclude) != 0 || opts.apiPrefix != "" {
		t.Errorf("only %q, exclude %q, api prefix %q; want the empty flags to win", opts.only, opts.exclude, opts.apiPrefix)
	}
	// Unset flags still take the entry.
	opts, _ = parseSDKOptions(nil)
	mustNoErr(t, ApplySDKConfigDefaults(&opts))
	if len(opts.only) != 1 || opts.apiPrefix != "api" {
		t.Errorf("unset flags: only %q, api prefix %q; want the entry's", opts.only, opts.apiPrefix)
	}
}
