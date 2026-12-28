package appgen

import (
	"bytes"
	"encoding/json"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	coreoa "github.com/DonaldMurillo/gofastr/core/openapi"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/openapi"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

const oaFixture = `{
  "openapi": "3.0.3",
  "info": {"title": "barc", "version": "1.0.0"},
  "servers": [{"url": "https://barc.example.com"}],
  "components": {
    "securitySchemes": {"bearer": {"type": "http", "scheme": "bearer"}},
    "schemas": {
      "GenerateRequest": {
        "type": "object",
        "required": ["text"],
        "properties": {
          "text": {"type": "string"},
          "scale": {"type": "integer"},
          "transparent": {"type": "boolean"}
        }
      }
    }
  },
  "paths": {
    "/api/spec/{symbology}": {
      "get": {
        "operationId": "getSpec",
        "summary": "describe one symbology",
        "parameters": [
          {"name": "symbology", "in": "path", "required": true, "schema": {"type": "string"}},
          {"name": "verbose", "in": "query", "schema": {"type": "boolean"}},
          {"name": "tag", "in": "query", "schema": {"type": "array", "items": {"type": "string"}}}
        ]
      }
    },
    "/api/generate": {
      "post": {
        "operationId": "generateCode",
        "parameters": [
          {"name": "dry", "in": "query", "schema": {"type": "boolean"}}
        ],
        "requestBody": {
          "content": {"application/json": {"schema": {"$ref": "#/components/schemas/GenerateRequest"}}}
        }
      }
    },
    "/api/decode": {
      "post": {
        "operationId": "decodeImage",
        "requestBody": {
          "content": {"application/octet-stream": {"schema": {"type": "string", "format": "binary"}}}
        }
      }
    }
  }
}`

func oaSpecFromFixture(t *testing.T, doc string) cliSpec {
	t.Helper()
	var m map[string]any
	mustNoErr(t, json.Unmarshal([]byte(doc), &m))
	spec, err := BuildOpenAPICLISpec(m, CliOptions{Binary: "oapp", FromOpenAPI: "openapi.json"}, "example.com/oapp/cmd/oapp/internal/client")
	mustNoErr(t, err)
	return spec
}

func assertOAFixtureOps(t *testing.T, ops []cliOp) {
	t.Helper()
	if len(ops) != 3 {
		t.Fatalf("3 ops expected, got %d", len(ops))
	}
	if ops[0].Command != "decode-image" || ops[1].Command != "generate-code" || ops[2].Command != "get-spec" {
		t.Fatalf("commands wrong: %s %s %s", ops[0].Command, ops[1].Command, ops[2].Command)
	}
	if len(ops[2].PathParams) != 1 || ops[2].PathParams[0].Flag != "symbology" {
		t.Errorf("path param missing: %+v", ops[2].PathParams)
	}
	if len(ops[2].QueryParams) != 2 || ops[2].QueryParams[0].GoType != "bool" || !ops[2].QueryParams[1].Repeated {
		t.Errorf("query params wrong: %+v", ops[2].QueryParams)
	}
	if ops[1].BodyKind != "json" || len(ops[1].BodyFields) != 3 {
		t.Fatalf("json body with 3 fields expected: %+v", ops[1])
	}
	if !ops[1].BodyFields[1].Required || ops[1].BodyFields[1].Wire != "text" {
		t.Errorf("required text field expected: %+v", ops[1].BodyFields)
	}
	if ops[0].BodyKind != "binary" {
		t.Errorf("binary body expected: %+v", ops[0])
	}
}

func TestOpenAPICLI_SpecModel(t *testing.T) {
	spec := oaSpecFromFixture(t, oaFixture)
	if !spec.SelfClient || spec.DefaultURL != "https://barc.example.com" {
		t.Fatalf("self-client + servers[0] expected: %+v", spec)
	}
	if spec.TokenHeader != "Authorization" || spec.TokenPrefix != "Bearer " {
		t.Errorf("bearer scheme expected: %q %q", spec.TokenHeader, spec.TokenPrefix)
	}
	assertOAFixtureOps(t, spec.Ops)
}

// oaBuildErr decodes a JSON OpenAPI document and hands it to
// BuildOpenAPICLISpec, failing the test when the fixture itself does not
// decode.
func oaBuildErr(t *testing.T, doc string) error {
	t.Helper()
	var m map[string]any
	mustNoErr(t, json.Unmarshal([]byte(doc), &m), "fixture does not decode")
	_, err := BuildOpenAPICLISpec(m, CliOptions{Binary: "x"}, "c")
	return err
}

func TestOpenAPICLI_MissingOperationIDFails(t *testing.T) {
	t.Parallel()
	err := oaBuildErr(t, `{"openapi":"3.0.3","paths":{"/x":{"get":{"summary":"no id"}}}}`)
	if err == nil || !strings.Contains(err.Error(), "operationId") {
		t.Fatalf("missing operationId must fail, got %v", err)
	}
}

func TestOpenAPICLI_DuplicateCommandFails(t *testing.T) {
	t.Parallel()
	err := oaBuildErr(t, `{"openapi":"3.0.3","paths":{
  "/a":{"get":{"operationId":"doThing"}},
  "/b":{"get":{"operationId":"do_thing"}}}}`)
	if err == nil || !strings.Contains(err.Error(), "already used") {
		t.Fatalf("colliding commands must fail, got %v", err)
	}
}

// list_1 and list1 are two commands (list-1, list1) but one Go name,
// List1: both would emit func runOpList1 and the CLI would not compile.
func TestOpenAPICLI_DuplicateGoNameFails(t *testing.T) {
	t.Parallel()
	doc := `{"openapi":"3.0.3","paths":{
	  "/a":{"get":{"operationId":"list_1"}},
	  "/b":{"get":{"operationId":"list1"}}}}`
	var m map[string]any
	_ = json.Unmarshal([]byte(doc), &m)
	_, err := BuildOpenAPICLISpec(m, CliOptions{Binary: "x"}, "c")
	if err == nil || !strings.Contains(err.Error(), `"list_1"`) || !strings.Contains(err.Error(), `"list1"`) {
		t.Fatalf("operationIds folding to one Go name must fail naming both, got %v", err)
	}
}

func TestOpenAPICLI_ReservedFlagFails(t *testing.T) {
	t.Parallel()
	err := oaBuildErr(t, `{"openapi":"3.0.3","paths":{"/a":{"get":{"operationId":"listA",
  "parameters":[{"name":"token","in":"query","schema":{"type":"string"}}]}}}}`)
	if err == nil || !strings.Contains(err.Error(), "reserves") {
		t.Fatalf("reserved flag must fail, got %v", err)
	}
}

func TestOpenAPICLI_CommonQueryNamesAllowed(t *testing.T) {
	t.Parallel()
	// "limit"/"page"/"sort" are entity-CLI reserved words but ordinary
	// OpenAPI parameter names; the spec's names ARE the wire contract.
	doc := `{"openapi":"3.0.3","paths":{"/a":{"get":{"operationId":"listA",
	  "parameters":[
	    {"name":"limit","in":"query","schema":{"type":"integer"}},
	    {"name":"page","in":"query","schema":{"type":"integer"}},
	    {"name":"sort","in":"query","schema":{"type":"string"}}]}}}}`
	var m map[string]any
	_ = json.Unmarshal([]byte(doc), &m)
	spec, err := BuildOpenAPICLISpec(m, CliOptions{Binary: "x"}, "c")
	if err != nil || len(spec.Ops[0].QueryParams) != 3 {
		t.Fatalf("common query names must generate: %v %+v", err, spec.Ops)
	}
}

func TestOpenAPICLI_BadIdentifierFails(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"pets/list", "2fa", "___", "ver 🐱 sion"} {
		doc := `{"openapi":"3.0.3","paths":{"/a":{"get":{"operationId":` + string(mustJSON(id)) + `}}}}`
		var m map[string]any
		_ = json.Unmarshal([]byte(doc), &m)
		if _, err := BuildOpenAPICLISpec(m, CliOptions{Binary: "x"}, "c"); err == nil {
			t.Errorf("operationId %q must fail generation", id)
		}
	}
}

func TestOpenAPICLI_PathTemplateMismatchFails(t *testing.T) {
	t.Parallel()
	doc := `{"openapi":"3.0.3","paths":{"/lit/{id}":{"get":{"operationId":"getIt",
	  "parameters":[{"name":"other","in":"path","required":true,"schema":{"type":"string"}}]}}}}`
	var m map[string]any
	_ = json.Unmarshal([]byte(doc), &m)
	if _, err := BuildOpenAPICLISpec(m, CliOptions{Binary: "x"}, "c"); err == nil {
		t.Fatal("declared path param without a placeholder must fail")
	}
	doc2 := `{"openapi":"3.0.3","paths":{"/lit/{id}":{"get":{"operationId":"getIt"}}}}`
	_ = json.Unmarshal([]byte(doc2), &m)
	if _, err := BuildOpenAPICLISpec(m, CliOptions{Binary: "x"}, "c"); err == nil {
		t.Fatal("placeholder without a declared path param must fail")
	}
}

func TestOpenAPICLI_TypedArrayParamFails(t *testing.T) {
	t.Parallel()
	doc := `{"openapi":"3.0.3","paths":{"/a":{"get":{"operationId":"listA",
	  "parameters":[{"name":"ids","in":"query","schema":{"type":"array","items":{"type":"integer"}}}]}}}}`
	var m map[string]any
	_ = json.Unmarshal([]byte(doc), &m)
	if _, err := BuildOpenAPICLISpec(m, CliOptions{Binary: "x"}, "c"); err == nil {
		t.Fatal("array-of-integer param must fail (repeatable flags collect strings)")
	}
}

func TestOpenAPICLI_RefCycleFails(t *testing.T) {
	t.Parallel()
	err := oaBuildErr(t, `{"openapi":"3.0.3",
  "components":{"schemas":{"A":{"$ref":"#/components/schemas/B"},"B":{"$ref":"#/components/schemas/A"}}},
  "paths":{"/a":{"post":{"operationId":"mk",
    "requestBody":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/A"}}}}}}}}`)
	if err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("$ref cycle must fail loudly, got %v", err)
	}
}

func TestOpenAPICLI_AllOfSelfRefFails(t *testing.T) {
	t.Parallel()
	err := oaBuildErr(t, `{"openapi":"3.0.3",
  "components":{"schemas":{"A":{"allOf":[{"$ref":"#/components/schemas/A"}]}}},
  "paths":{"/a":{"post":{"operationId":"mk",
    "requestBody":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/A"}}}}}}}}`)
	if err == nil || !strings.Contains(err.Error(), "$ref cycle") {
		t.Fatalf("allOf self-reference must fail with the $ref cycle error, got %v", err)
	}
}

func TestOpenAPICLI_AllOfDiamondResolves(t *testing.T) {
	t.Parallel()
	doc := `{"openapi":"3.0.3",
	  "components":{"schemas":{
	    "Base":{"type":"object","properties":{"id":{"type":"string"}}},
	    "L":{"allOf":[{"$ref":"#/components/schemas/Base"},{"type":"object","properties":{"left":{"type":"string"}}}]},
	    "R":{"allOf":[{"$ref":"#/components/schemas/Base"},{"type":"object","properties":{"right":{"type":"string"}}}]},
	    "D":{"allOf":[{"$ref":"#/components/schemas/L"},{"$ref":"#/components/schemas/R"}]}}},
	  "paths":{"/a":{"post":{"operationId":"mk",
	    "requestBody":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/D"}}}}}}}}`
	opts := CliOptions{Binary: "x"}
	original, err := BuildOpenAPICLISpec(mustDecodeDoc(t, doc), opts, "c")
	mustNoErr(t, err, "a shared allOf base is not a cycle")
	doc = strings.Replace(doc, `"D":{"allOf"`, `"D":{"additionalProperties":true,"allOf"`, 1)
	open, err := BuildOpenAPICLISpec(mustDecodeDoc(t, doc), opts, "c")
	mustNoErr(t, err)
	if renderCLIOpsFile(open) != renderCLIOpsFile(original) || renderCLISelfClient(open) != renderCLISelfClient(original) {
		t.Fatal("additional properties changed the generated CLI")
	}
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// A requestBody whose required or content has the wrong type is refused
// like every other malformed value, not read as absent: a string "true"
// made the body optional, a string content made the operation bodyless.
func TestOpenAPICLI_MistypedBodyFails(t *testing.T) {
	t.Parallel()
	for _, body := range []string{
		`{"required":"true","content":{"application/json":{"schema":{"type":"object"}}}}`,
		`{"required":true,"content":"application/json"}`,
	} {
		doc := `{"openapi":"3.0.3","paths":{"/a":{"post":{"operationId":"mk","requestBody":` + body + `}}}}`
		var m map[string]any
		mustNoErr(t, json.Unmarshal([]byte(doc), &m))
		if _, err := BuildOpenAPICLISpec(m, CliOptions{Binary: "x"}, "c"); err == nil || !strings.Contains(err.Error(), "requestBody") {
			t.Errorf("requestBody %s: got %v, want a requestBody error", body, err)
		}
	}
}

func TestOpenAPICLI_ExternalRefFails(t *testing.T) {
	t.Parallel()
	err := oaBuildErr(t, `{"openapi":"3.0.3","paths":{"/a":{"post":{"operationId":"mk",
  "requestBody":{"content":{"application/json":{"schema":{"$ref":"other.json#/X"}}}}}}}}`)
	if err == nil || !strings.Contains(err.Error(), "external $ref") {
		t.Fatalf("external ref must fail, got %v", err)
	}
}

func TestOpenAPICLI_YAMLDocumentParses(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "spec.yaml")
	if err := os.WriteFile(path, []byte(`openapi: 3.0.3
paths:
  /ping:
    get:
      operationId: ping
`), 0o644); err != nil {
		t.Fatal(err)
	}
	doc, err := loadOpenAPIDoc(path)
	mustNoErr(t, err)
	spec, err := BuildOpenAPICLISpec(doc, CliOptions{Binary: "x"}, "c")
	if err != nil || len(spec.Ops) != 1 || spec.Ops[0].Command != "ping" {
		t.Fatalf("yaml spec should yield the ping op: %v %+v", err, spec.Ops)
	}
}

// oaTempModule writes a bare module (the generated tree is stdlib-only)
// plus the fixture spec, and chdirs into it.
func oaTempModule(t *testing.T) string {
	t.Helper()
	repoRoot, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	mustNoErr(t, err)
	goVersion, err := clitest.RepoGoVersion(repoRoot)
	mustNoErr(t, err, "repoGoVersion")
	dir := t.TempDir()
	goMod := "module example.com/oapp\n\ngo " + goVersion + "\n"
	mustNoErr(t, os.WriteFile(filepath.Join(dir, "go.mod"), []byte(goMod), 0o644))
	mustNoErr(t, os.WriteFile(filepath.Join(dir, "openapi.json"), []byte(oaFixture), 0o644))
	oldWD, err := os.Getwd()
	mustNoErr(t, err)
	t.Cleanup(func() { os.Chdir(oldWD) })
	mustNoErr(t, os.Chdir(dir))
	return dir
}

func TestOpenAPICLI_BuildsCleanly(t *testing.T) {
	dir := oaTempModule(t)
	RunGenerateCLI([]string{"--from-openapi=openapi.json", "--binary=oapp"})
	for _, f := range []string{"main.gen.go", "config.gen.go", "auth.gen.go", "output.gen.go", "custom.go", "operations.gen.go", "internal/client/client.gen.go"} {
		assertPathExists(t, filepath.Join(dir, "cmd", "oapp", f))
	}
	cmd := exec.Command("go", "build", "-o", clitest.TestExecutablePath(filepath.Join(dir, "oapp-bin")), "./cmd/oapp")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generated CLI did not build: %v\n%s", err, out)
	}
}

type oaSeenRequest struct {
	method, path, query, auth, body, contentType string
}

func startOAEchoServer(t *testing.T) (*httptest.Server, func() oaSeenRequest) {
	t.Helper()
	var mu sync.Mutex
	var lastSeen oaSeenRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		lastSeen = oaSeenRequest{
			method: r.Method, path: r.URL.Path, query: r.URL.RawQuery,
			auth: r.Header.Get("Authorization"), body: string(b), contentType: r.Header.Get("Content-Type"),
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(srv.Close)
	return srv, func() oaSeenRequest { mu.Lock(); defer mu.Unlock(); return lastSeen }
}

func checkOAGenerateCodeRoundTrip(t *testing.T, bin, url string, last func() oaSeenRequest) {
	t.Helper()
	runOACLI(t, bin, os.Environ(), "generate-code", "--url", url, "--text", "hello", "--scale", "3")
	if got := last(); got.method != "POST" || got.path != "/api/generate" || got.contentType != "application/json" {
		t.Errorf("json post wrong: %+v", got)
	}
	assertContains(t, last().body, `"text":"hello"`, `"scale":3`)
	if out, err := exec.Command(bin, "generate-code", "--url", url, "--scale", "2").CombinedOutput(); err == nil {
		t.Errorf("missing required --text must fail:\n%s", out)
	}
	runOACLI(t, bin, os.Environ(), "generate-code", "--url", url, "--json", `{"text":"raw"}`, "--dry")
	assertContains(t, last().query, "dry=true")
	assertContains(t, last().body, `"text":"raw"`)
	if out, err := exec.Command(bin, "generate-code", "--url", url, "--json", `{"text":"raw"}`, "--scale", "2").CombinedOutput(); err == nil {
		t.Errorf("--json with a body field flag must fail:\n%s", out)
	}
}

func TestOpenAPICLI_RoundTripLiveServer(t *testing.T) {
	dir := oaTempModule(t)
	RunGenerateCLI([]string{"--from-openapi=openapi.json", "--binary=oapp"})
	bin := clitest.TestExecutablePath(filepath.Join(dir, "oapp-bin"))
	build := exec.Command("go", "build", "-o", bin, "./cmd/oapp")
	build.Dir = dir
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	srv, last := startOAEchoServer(t)
	out := runOACLI(t, bin, append(os.Environ(), "OAPP_TOKEN=tok"),
		"get-spec", "--url", srv.URL, "--symbology", "qr code", "--verbose", "--tag", "a", "--tag", "b")
	if got := last(); got.method != "GET" || got.path != "/api/spec/qr code" || got.auth != "Bearer tok" {
		t.Errorf("get-spec request wrong: %+v", got)
	}
	assertContains(t, last().query, "verbose=true", "tag=a", "tag=b")
	assertContains(t, out, `"ok": true`)

	checkOAGenerateCodeRoundTrip(t, bin, srv.URL, last)
	img := filepath.Join(dir, "img.bin")
	mustNoErr(t, os.WriteFile(img, []byte{0x89, 0x50, 0x4e, 0x47}, 0o644))
	runOACLI(t, bin, os.Environ(), "decode-image", "--url", srv.URL, "--file", img)
	if got := last(); got.contentType != "application/octet-stream" || len(got.body) != 4 {
		t.Errorf("binary body wrong: ct=%q len=%d", got.contentType, len(got.body))
	}
}

func mustDecodeDoc(t *testing.T, doc string) map[string]any {
	t.Helper()
	var m map[string]any
	mustNoErr(t, json.Unmarshal([]byte(doc), &m))
	return m
}

func oaPetDoc(server string) string {
	return `{"openapi":"3.0.3","servers":[{"url":` + string(mustJSON(server)) + `}],
	  "paths":{"/pet/{petId}":{"get":{"operationId":"getPetById",
	    "parameters":[{"name":"petId","in":"path","required":true,"schema":{"type":"integer"}}]}}}}`
}

func oaStyleDoc(in, style string) string {
	return `{"openapi":"3.0.3","paths":{"/pets":{"get":{"operationId":"listPets",
	  "parameters":[{"name":"tags","in":"` + in + `"` + style + `,"schema":{"type":"array","items":{"type":"string"}}}]}}}}`
}

type oaRecorder struct {
	*httptest.Server
	mu     sync.Mutex
	paths  []string
	header []string
}

func newOARecorder(t *testing.T, header string, h http.HandlerFunc) *oaRecorder {
	rec := &oaRecorder{}
	rec.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.mu.Lock()
		rec.paths = append(rec.paths, r.URL.Path)
		rec.header = append(rec.header, r.Header.Get(header))
		rec.mu.Unlock()
		if h != nil {
			h(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":7}`))
	}))
	t.Cleanup(rec.Close)
	return rec
}

func (r *oaRecorder) seen() (paths, header []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.paths...), append([]string(nil), r.header...)
}

func buildOAPets(t *testing.T, dir, doc string, args ...string) string {
	t.Helper()
	mustWriteFile(t, filepath.Join(dir, "openapi.json"), doc)
	RunGenerateCLI(append([]string{"--from-openapi=openapi.json", "--binary=pets"}, args...))
	bin := clitest.TestExecutablePath(filepath.Join(dir, "pets-bin"))
	cmd := exec.Command("go", "build", "-o", bin, "./cmd/pets")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	return bin
}

func oaCLIEnv(t *testing.T, extra ...string) []string {
	home := t.TempDir()
	cfgDir := filepath.Join(home, ".config")
	return append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "USERPROFILE=" + home, "XDG_CONFIG_HOME=" + cfgDir, "APPDATA=" + cfgDir}, extra...)
}

func runOACLI(t *testing.T, bin string, env []string, args ...string) string {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %v\n%s", args, err, out)
	}
	return string(out)
}

func TestOpenAPIAPIKeyHeaderMustBeAToken(t *testing.T) {
	t.Parallel()
	doc := func(name string) map[string]any {
		return mustDecodeDoc(t, `{"openapi":"3.0.3",
		  "components":{"securitySchemes":{"k":{"type":"apiKey","in":"header","name":`+name+`}}},
		  "paths":{"/a":{"get":{"operationId":"getA"}}}}`)
	}
	for _, bad := range []string{`"X-Key(1)"`, `"X-Key:"`, `"X Key"`, `"Ключ"`, `"X-Key\u0000"`, `""`, `"a/b"`} {
		_, err := BuildOpenAPICLISpec(doc(bad), CliOptions{Binary: "x"}, "c")
		assertErrContains(t, err, bad, "plain header name")
	}
	for _, good := range []string{`"X-API-Key"`, `"x_api.key~1"`, `"Api-Key!#$%&'*+^|"`} {
		spec, err := BuildOpenAPICLISpec(doc(good), CliOptions{Binary: "x"}, "c")
		if err != nil {
			t.Errorf("apiKey name %s: %v", good, err)
			continue
		}
		if want := strings.Trim(good, `"`); spec.TokenHeader != want {
			t.Errorf("TokenHeader = %q, want %q", spec.TokenHeader, want)
		}
	}
}

func TestOpenAPIServerBasePath(t *testing.T) {
	for _, tc := range []struct {
		name, server, prefixFlag string
		prefixSet                bool
		wantURL, wantPrefix      string
	}{
		{name: "relative", server: "/api/v3", wantPrefix: "/api/v3"},
		{name: "relative slash", server: "/api/v3/", wantPrefix: "/api/v3"},
		{name: "absolute", server: "https://pets.example.com/api/v3", wantURL: "https://pets.example.com", wantPrefix: "/api/v3"},
		{name: "absolute bare", server: "https://pets.example.com/", wantURL: "https://pets.example.com"},
		{name: "templated", server: "https://{host}/api"},
		{name: "flag wins", server: "/api/v3", prefixFlag: "v9/", prefixSet: true, wantPrefix: "/v9"},
		{name: "flag empties", server: "https://pets.example.com/api/v3", prefixFlag: "", prefixSet: true, wantURL: "https://pets.example.com"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := CliOptions{Binary: "pets", FromOpenAPI: "openapi.json", ApiPrefix: tc.prefixFlag, apiPrefixSet: tc.prefixSet}
			spec, err := BuildOpenAPICLISpec(mustDecodeDoc(t, oaPetDoc(tc.server)), opts, "c")
			mustNoErr(t, err)
			if spec.DefaultURL != tc.wantURL || spec.APIPrefix != tc.wantPrefix {
				t.Errorf("server %q: DefaultURL %q APIPrefix %q, want %q %q", tc.server, spec.DefaultURL, spec.APIPrefix, tc.wantURL, tc.wantPrefix)
			}
		})
	}
}

func TestOpenAPIBinaryMediaDeterministic(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ content, want string }{
		{`"image/png":{"schema":{"format":"binary"}},"application/octet-stream":{},"application/gzip":{"schema":{"format":"binary"}}`, "application/octet-stream"},
		{`"image/png":{"schema":{"format":"binary"}},"image/jpeg":{"schema":{"format":"binary"}},"image/gif":{"schema":{"format":"binary"}}`, "image/gif"},
	} {
		doc := `{"openapi":"3.0.3","paths":{"/up":{"put":{"operationId":"upload","requestBody":{"content":{` + tc.content + `}}}}}}`
		for range 20 {
			spec, err := BuildOpenAPICLISpec(mustDecodeDoc(t, doc), CliOptions{Binary: "pets", FromOpenAPI: "o"}, "c")
			mustNoErr(t, err)
			if got := spec.Ops[0].BodyContentType; got != tc.want {
				t.Fatalf("binary body content type %q, want %q", got, tc.want)
			}
		}
	}
}

func TestOpenAPIPrefixControlByteFails(t *testing.T) {
	if _, err := BuildOpenAPICLISpec(mustDecodeDoc(t, oaPetDoc("/api\n/v3")), CliOptions{Binary: "pets", FromOpenAPI: "o"}, "c"); err == nil {
		t.Fatal("a server path with a control byte must be refused")
	}
}

func TestOpenAPIBasePathOnTheWire(t *testing.T) {
	dir := oaTempModule(t)
	srv := newOARecorder(t, "", nil)
	run := func(args ...string) string {
		bin := buildOAPets(t, dir, oaPetDoc("/api/v3"), args...)
		runOACLI(t, bin, oaCLIEnv(t), "get-pet-by-id", "--url", srv.URL, "--pet-id", "7")
		paths, _ := srv.seen()
		return paths[len(paths)-1]
	}
	if got := run(); got != "/api/v3/pet/7" {
		t.Errorf("server saw %q, want /api/v3/pet/7", got)
	}
	if got := run("--api-prefix=/v9"); got != "/v9/pet/7" {
		t.Errorf("--api-prefix=/v9: server saw %q, want /v9/pet/7", got)
	}
}

func TestOpenAPIOpParamOverridesPath(t *testing.T) {
	t.Parallel()
	doc := `{"openapi":"3.0.3","paths":{"/pet/{petId}":{
	  "parameters":[{"name":"petId","in":"path","required":true,"description":"path-level id","schema":{"type":"string"}}],
	  "get":{"operationId":"getPetById","parameters":[
	    {"name":"petId","in":"path","required":true,"description":"ID of pet to return","schema":{"type":"integer"}},
	    {"name":"petId","in":"query","description":"a query twin","schema":{"type":"string"}}]}}}}`
	_, err := BuildOpenAPICLISpec(mustDecodeDoc(t, doc), CliOptions{Binary: "pets"}, "c")
	assertErrContains(t, err, "path+query collision", "already taken")
	doc = strings.Replace(doc, `,
	    {"name":"petId","in":"query","description":"a query twin","schema":{"type":"string"}}`, "", 1)
	spec, err := BuildOpenAPICLISpec(mustDecodeDoc(t, doc), CliOptions{Binary: "pets"}, "c")
	mustNoErr(t, err, "operation param overriding path-level")
	op := spec.Ops[0]
	if len(op.PathParams) != 1 || op.PathParams[0].GoType != "int" || op.PathParams[0].Description != "ID of pet to return" {
		t.Fatalf("want one int --pet-id with op description, got %+v", op.PathParams)
	}
	var sb strings.Builder
	renderCLIOpRunner(&sb, spec, op)
	assertContains(t, sb.String(), "ID of pet to return")
	assertNotContains(t, sb.String(), "path-level id")
}

func TestOpenAPIParamDescription(t *testing.T) {
	t.Parallel()
	build := func(desc string) (cliSpec, error) {
		doc := `{"openapi":"3.0.3","paths":{"/pet":{"get":{"operationId":"findPets","parameters":[
		  {"name":"tag","in":"query","description":` + string(mustJSON(desc)) + `,"schema":{"type":"string"}}]}}}}`
		return BuildOpenAPICLISpec(mustDecodeDoc(t, doc), CliOptions{Binary: "pets"}, "c")
	}
	spec, err := build("tags to\n  filter by\r\n")
	mustNoErr(t, err)
	if got := spec.Ops[0].QueryParams[0].Description; got != "tags to filter by" {
		t.Errorf("description %q, want it folded to one line", got)
	}
	if _, err := build("tags \x1b]0;pwned\x07"); err == nil {
		t.Error("a description carrying ESC/BEL must be refused")
	}
}

func TestOpenAPIBodyFieldWithoutFlagUsesJSON(t *testing.T) {
	t.Parallel()
	doc := mustDecodeDoc(t, `{"openapi":"3.0.3","paths":{"/posts/{postId}/hooks":{"post":{
	  "operationId":"createHook",
	  "parameters":[
	    {"name":"postId","in":"path","required":true,"schema":{"type":"string"}},
	    {"name":"mode","in":"query","schema":{"type":"string"}}],
	  "requestBody":{"required":true,"content":{"application/json":{"schema":{
	    "type":"object","required":["url"],
	    "properties":{
	      "url":{"type":"string"},"token":{"type":"string"},"file":{"type":"string"},
	      "json":{"type":"string"},"@type":{"type":"string"},
	      "post_id":{"type":"string"},"mode":{"type":"string"},
	      "name":{"type":"string"}}}}}}}}}}`)
	spec, err := BuildOpenAPICLISpec(doc, CliOptions{Binary: "x"}, "c")
	mustNoErr(t, err, "body property without flag must not fail")
	var flags []string
	for _, f := range spec.Ops[0].BodyFields {
		flags = append(flags, f.Flag)
	}
	if got := strings.Join(flags, ","); got != "name" {
		t.Errorf("body field flags = %q, want only name", got)
	}
	assertContains(t, renderCLIOpsFile(spec), `jsonF := fs.String("json"`)

	doc = mustDecodeDoc(t, `{"openapi":"3.0.3","paths":{"/a":{"post":{"operationId":"mk",
	  "requestBody":{"content":{"application/json":{"schema":{"type":"object",
	    "properties":{"user_id":{"type":"string"},"userId":{"type":"integer"}}}}}}}}}}`)
	spec, err = BuildOpenAPICLISpec(doc, CliOptions{Binary: "x"}, "c")
	mustNoErr(t, err, "colliding body properties must not fail")
	if f := spec.Ops[0].BodyFields; len(f) != 1 || f[0].Wire != "userId" || f[0].Flag != "user-id" {
		t.Errorf("body fields = %+v, want userId alone on --user-id", f)
	}
}

func TestOpenAPIBinaryBodySchema(t *testing.T) {
	t.Parallel()
	body := func(ct, schema string) map[string]any {
		return mustDecodeDoc(t, `{"openapi":"3.0.3",
		  "components":{"schemas":{"Upload":{"type":"string","format":"binary"}}},
		  "paths":{"/up":{"post":{"operationId":"up","requestBody":{"content":{`+
			`"`+ct+`":{"schema":`+schema+`}}}}}}}`)
	}
	spec, err := BuildOpenAPICLISpec(body("image/png", `{"$ref":"#/components/schemas/Upload"}`), CliOptions{Binary: "x"}, "c")
	mustNoErr(t, err, "$ref binary schema must generate")
	if op := spec.Ops[0]; op.BodyKind != "binary" || op.BodyContentType != "image/png" {
		t.Errorf("body = %q %q, want binary image/png", op.BodyKind, op.BodyContentType)
	}
	for _, ct := range []string{"multipart/form-data", "multipart/mixed", "application/x-www-form-urlencoded"} {
		for _, sch := range []string{`{"type":"string","format":"binary"}`, `{"$ref":"#/components/schemas/Upload"}`} {
			_, err := BuildOpenAPICLISpec(body(ct, sch), CliOptions{Binary: "x"}, "c")
			assertErrContains(t, err, ct+" "+sch, "request body offers "+ct)
		}
	}
}

func TestOpenAPICLIWritesDownloadsOfAnySize(t *testing.T) {
	bin := buildOAPets(t, oaTempModule(t), `{"openapi":"3.0.3","info":{"title":"t","version":"1"},"paths":{
		"/export":{"get":{"operationId":"export","responses":{"200":{"description":"ok","content":{"text/csv":{}}}}}},
		"/render":{"post":{"operationId":"render","requestBody":{"required":true,"content":{"image/png":{"schema":{"type":"string","format":"binary"}}}},
			"responses":{"200":{"description":"ok","content":{"image/png":{}}}}}},
		"/pets":{"get":{"operationId":"listPets","responses":{"200":{"description":"ok","content":{"application/json":{}}}}}}}}`)
	big := bytes.Repeat([]byte("0123456789abcdef"), 200_000)
	list := []byte("[" + strings.Repeat("1,", 1<<20) + "1]")
	for _, tc := range []struct {
		name, args, contentType string
		answer                  []byte
		cut                     bool
		want                    string
		code                    int
		says                    string
	}{
		{name: "export", args: "export", contentType: "text/csv", answer: big, want: string(big)},
		{name: "image for an image", args: "render --file go.mod", contentType: "image/png", answer: big, want: string(big)},
		{name: "cut off", args: "export", contentType: "text/csv", answer: big, cut: true, want: string(big), code: 1, says: "unexpected EOF"},
		{name: "small JSON", args: "export", contentType: "application/json", answer: []byte(`{"id":7}`), want: "{\n  \"id\": 7\n}\n"},
		{name: "large JSON", args: "export", contentType: "application/json", answer: list, want: string(list)},
		{name: "declared JSON keeps its limit", args: "list-pets", contentType: "application/json", answer: list, code: 1, says: "exceeds"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := newOARecorder(t, "", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", tc.contentType)
				_, _ = w.Write(tc.answer)
				if tc.cut {
					_ = http.NewResponseController(w).Flush()
					panic(http.ErrAbortHandler)
				}
			})
			cmd := exec.Command(bin, append(strings.Fields(tc.args), "--url", srv.URL)...)
			var stdout, stderr strings.Builder
			cmd.Env, cmd.Stdout, cmd.Stderr = oaCLIEnv(t), &stdout, &stderr
			_ = cmd.Run()
			if got := stdout.String(); got != tc.want {
				t.Errorf("wrote %d bytes %.40q, want %d %.40q", len(got), got, len(tc.want), tc.want)
			}
			if code := cmd.ProcessState.ExitCode(); code != tc.code || !strings.Contains(stderr.String(), tc.says) {
				t.Errorf("exit %d, stderr %q, want %d and %q", code, stderr.String(), tc.code, tc.says)
			}
		})
	}
}

func TestOpenAPICLICompositeKeys(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a generated CLI; skipped under -short")
	}
	db := sqltest.OpenMemory(t)
	app := framework.NewApp(framework.WithDB(db), framework.WithoutDefaultMiddleware(), framework.WithAPIPrefix("/api"))
	app.Entity("enrollments", framework.EntityConfig{
		Exposure:   &framework.ExposureConfig{Public: true},
		PrimaryKey: []string{"student_id", "course_id"},
		Fields: []schema.Field{
			{Name: "student_id", Type: schema.String, Required: true},
			{Name: "course_id", Type: schema.String, Required: true},
			{Name: "grade", Type: schema.String},
		},
	}.WithTimestamps(false))
	mustNoErr(t, framework.AutoMigrate(db, app.Registry), "automigrate")
	all := func(*entity.Entity) bool { return true }
	served := httptest.NewRecorder()
	coreoa.PublicHandler(openapi.EntityOpenAPIWithBulk(app.Registry, "keys", "1.0.0", all, all, "/api")).
		ServeHTTP(served, httptest.NewRequest("GET", "/openapi.json", nil))
	doc := served.Body.Bytes()
	if !json.Valid(doc) {
		t.Fatalf("openapi.json = %d: %s", served.Code, doc)
	}
	srv := httptest.NewServer(app.Router())
	defer srv.Close()
	dir := oaTempModule(t)
	mustWriteFile(t, filepath.Join(dir, "openapi.json"), string(doc))
	RunGenerateCLI([]string{"--from-openapi=openapi.json", "--binary=oapp", "--force"})
	bin := clitest.TestExecutablePath(filepath.Join(dir, "oapp-bin"))
	build := exec.Command("go", "build", "-o", bin, "./cmd/oapp")
	build.Dir = dir
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	run := func(args ...string) string {
		t.Helper()
		return runOACLI(t, bin, os.Environ(), append(args, "--url", srv.URL)...)
	}
	s, c := "ann lee/1", "x@y!z"
	run("create-enrollments", "--json", `{"student_id":"ann lee/1","course_id":"x@y!z","grade":"A"}`)
	assertContains(t, run("get-enrollments", "--student-id", s, "--course-id", c), `"grade": "A"`)
	assertContains(t, run("update-enrollments", "--student-id", s, "--course-id", c, "--grade", "B"), `"grade": "B"`)
	run("delete-enrollments", "--student-id", s, "--course-id", c)
	if out, err := exec.Command(bin, "get-enrollments", "--student-id", s, "--course-id", c, "--url", srv.URL).CombinedOutput(); err == nil {
		t.Fatalf("get after delete succeeded: %s", out)
	}
}

func TestOAKebabKeepsAcronymsWhole(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"getUserByID": "get-user-by-id", "HTTPCode": "http-code", "X-Request-ID": "x-request-id",
		"listAPIKeys": "list-api-keys", "HTTPServer": "http-server", "getV2Users": "get-v2-users",
		"listPets": "list-pets", "list_pets": "list-pets", "ID": "id", "userId": "user-id", "created_at": "created-at",
	} {
		if got := oaKebab(in); got != want || !oaValidFlag(got) {
			t.Errorf("oaKebab(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestOpenAPICLI_NullableTypeList(t *testing.T) {
	t.Parallel()
	spec := oaSpecFromFixture(t, `{"openapi":"3.1.0","paths":{"/items":{"post":{"operationId":"createItem",
	  "parameters":[{"name":"limit","in":"query","schema":{"type":["integer","null"]}}],
	  "requestBody":{"content":{"application/json":{"schema":{"type":"object","properties":{
	    "count":{"type":["integer","null"]},"done":{"type":["null","boolean"]},
	    "either":{"type":["string","integer"]},"odd":{"type":[7,"null"]},
	    "tags":{"type":["array","null"],"items":{"type":"string"}}}}}}}}}}}`)
	op := spec.Ops[0]
	if len(op.QueryParams) != 1 || op.QueryParams[0].GoType != "int" {
		t.Errorf("limit: %+v", op.QueryParams)
	}
	got := map[string]string{}
	for _, f := range op.BodyFields {
		got[f.Wire] = f.GoType
	}
	if len(got) != 2 || got["count"] != "int" || got["done"] != "bool" {
		t.Errorf("body flags = %v, want count:int and done:bool", got)
	}
}

func TestOpenAPIArrayHeaderIsOneLine(t *testing.T) {
	bin := buildOAPets(t, oaTempModule(t), `{"openapi":"3.0.3","paths":{"/pets":{"get":{"operationId":"listPets",
	  "parameters":[{"name":"X-Tags","in":"header","schema":{"type":"array","items":{"type":"string"}}}]}}}}`)
	var mu sync.Mutex
	var got []string
	rec := newOARecorder(t, "X-Tags", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append([]string(nil), r.Header.Values("X-Tags")...)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	})
	runOACLI(t, bin, oaCLIEnv(t), "list-pets", "--url", rec.URL, "--x-tags", "a", "--x-tags", "b")
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(got, "|") != "a,b" {
		t.Errorf("X-Tags lines = %q, want \"a,b\"", got)
	}
}

func TestOpenAPIPathPlaceholderTwice(t *testing.T) {
	bin := buildOAPets(t, oaTempModule(t), `{"openapi":"3.0.3","paths":{"/users/{id}/files/{id}":{"get":{"operationId":"getOwnFile",
	  "parameters":[{"name":"id","in":"path","required":true,"schema":{"type":"string"}}]}}}}`)
	rec := newOARecorder(t, "Authorization", nil)
	runOACLI(t, bin, oaCLIEnv(t), "get-own-file", "--url", rec.URL, "--id", "7")
	if paths, _ := rec.seen(); len(paths) != 1 || paths[0] != "/users/7/files/7" {
		t.Errorf("paths = %q, want /users/7/files/7", paths)
	}
}

func TestOpenAPIAllOfOfAScalar(t *testing.T) {
	t.Parallel()
	doc := mustDecodeDoc(t, `{"openapi":"3.0.2","components":{"schemas":{
	  "Color":{"enum":["red","green"],"type":"string"},"Count":{"type":"integer"},
	  "Item":{"type":"object","required":["name"],"properties":{
	    "name":{"type":"string"},"color":{"allOf":[{"$ref":"#/components/schemas/Color"}],"default":"red"}}}}},
	  "paths":{"/items":{
	    "get":{"operationId":"readItems","parameters":[
	      {"name":"color","in":"query","schema":{"allOf":[{"$ref":"#/components/schemas/Color"}],"default":"red"}},
	      {"name":"n","in":"query","schema":{"allOf":[{"$ref":"#/components/schemas/Count"},{"description":"how many"}]}}]},
	    "post":{"operationId":"createItem","requestBody":{"required":true,
	      "content":{"application/json":{"schema":{"$ref":"#/components/schemas/Item"}}}}}}}}`)
	spec, err := BuildOpenAPICLISpec(doc, CliOptions{Binary: "x"}, "c")
	mustNoErr(t, err, "allOf of one scalar must generate")
	ops := map[string]cliOp{}
	for _, op := range spec.Ops {
		ops[op.Command] = op
	}
	if q := ops["read-items"].QueryParams; len(q) != 2 || q[0].GoType != "string" || q[1].GoType != "int" {
		t.Errorf("query params = %+v, want color string and n int", q)
	}
	var body []string
	for _, f := range ops["create-item"].BodyFields {
		body = append(body, f.Wire+":"+f.GoType)
	}
	if got := strings.Join(body, ","); got != "color:string,name:string" {
		t.Errorf("body fields = %s, want color:string,name:string", got)
	}
	doc = mustDecodeDoc(t, `{"openapi":"3.0.2","paths":{"/a":{"get":{"operationId":"a","parameters":[
	  {"name":"v","in":"query","schema":{"allOf":[{"type":"string"},{"type":"integer"}]}}]}}}}`)
	_, err = BuildOpenAPICLISpec(doc, CliOptions{Binary: "x"}, "c")
	assertErrContains(t, err, "conflicting allOf", "non-scalar")
}

func TestOpenAPIUnknownParamLocationFails(t *testing.T) {
	t.Parallel()
	for _, in := range []string{"querry", "body", "formData", ""} {
		doc := mustDecodeDoc(t, `{"openapi":"3.0.3","paths":{"/a":{"get":{"operationId":"a","parameters":[
		  {"name":"limit","in":"`+in+`","required":true,"schema":{"type":"integer"}}]}}}}`)
		_, err := BuildOpenAPICLISpec(doc, CliOptions{Binary: "x"}, "c")
		assertErrContains(t, err, in, `parameter "limit"`, "path, query or header")
	}
}

func TestOpenAPINonStringRefFails(t *testing.T) {
	t.Parallel()
	for _, ref := range []string{"5", "null", `["#/x"]`} {
		doc := mustDecodeDoc(t, `{"openapi":"3.0.3","paths":{"/a":{"get":{"operationId":"a","parameters":[
		  {"name":"v","in":"query","schema":{"$ref":`+ref+`}}]}}}}`)
		_, err := BuildOpenAPICLISpec(doc, CliOptions{Binary: "x"}, "c")
		assertErrContains(t, err, ref, "$ref: want a string")
	}
}

func TestOpenAPINotVersion3Fails(t *testing.T) {
	t.Parallel()
	for _, head := range []string{`"swagger":"2.0"`, `"openapi":"2.0"`, `"openapi":"4.0.0"`} {
		_, err := BuildOpenAPICLISpec(mustDecodeDoc(t, `{`+head+`,"paths":{"/a":{"get":{"operationId":"a"}}}}`), CliOptions{Binary: "x"}, "c")
		assertErrContains(t, err, head, "OpenAPI 3")
	}
	for _, head := range []string{`"openapi":"3.0.3"`, `"openapi":"3.1.0"`} {
		if _, err := BuildOpenAPICLISpec(mustDecodeDoc(t, `{`+head+`,"paths":{"/a":{"get":{"operationId":"a"}}}}`), CliOptions{Binary: "x"}, "c"); err != nil {
			t.Errorf("%s: %v", head, err)
		}
	}
}

func TestOpenAPIArrayQueryStyle(t *testing.T) {
	dir := oaTempModule(t)
	for _, tc := range []struct{ name, style, want string }{
		{"default", ``, "tags=a+b&tags=c%2Cd"},
		{"form explode", `,"style":"form","explode":true`, "tags=a+b&tags=c%2Cd"},
		{"form joined", `,"style":"form","explode":false`, "tags=a+b,c%2Cd"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := buildOAPets(t, dir, oaStyleDoc("query", tc.style))
			var mu sync.Mutex
			var raw string
			srv := newOARecorder(t, "", func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				raw = r.URL.RawQuery
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{}`))
			})
			runOACLI(t, bin, oaCLIEnv(t), "list-pets", "--url", srv.URL, "--tags", "a b", "--tags", "c,d")
			mu.Lock()
			defer mu.Unlock()
			if raw != tc.want {
				t.Errorf("query = %q, want %q", raw, tc.want)
			}
		})
	}
}

func TestOpenAPIRefusesUnsentStyle(t *testing.T) {
	for _, tc := range []struct{ in, style, want string }{
		{"query", `,"style":"spaceDelimited","explode":false`, "spaceDelimited"},
		{"query", `,"style":"pipeDelimited","explode":false`, "pipeDelimited"},
		{"query", `,"style":"deepObject"`, "deepObject"},
		{"header", `,"style":"form"`, "form"},
		{"query", `,"style":7`, "style is not a string"},
		{"query", `,"explode":"no"`, "explode is not a boolean"},
	} {
		_, err := BuildOpenAPICLISpec(mustDecodeDoc(t, oaStyleDoc(tc.in, tc.style)), CliOptions{Binary: "pets", FromOpenAPI: "openapi.json"}, "c")
		assertErrContains(t, err, tc.in+" "+tc.style, "tags", tc.want)
	}
	pathDoc := `{"openapi":"3.0.3","paths":{"/pets/{id}":{"get":{"operationId":"getPet",
	  "parameters":[{"name":"id","in":"path","required":true,"style":"label","schema":{"type":"string"}}]}}}}`
	_, err := BuildOpenAPICLISpec(mustDecodeDoc(t, pathDoc), CliOptions{Binary: "pets", FromOpenAPI: "openapi.json"}, "c")
	assertErrContains(t, err, "label path param", "id")
}

func TestOpenAPIOutputExactAndScrubbed(t *testing.T) {
	dir := oaTempModule(t)
	bin := buildOAPets(t, dir, oaStyleDoc("query", ""))
	srv := newOARecorder(t, "", func(w http.ResponseWriter, r *http.Request) {
		if len(r.URL.Query()["tags"]) > 0 {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte("\x1b[2Jbad tag"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"n":9007199254740993}`))
	})
	assertContains(t, runOACLI(t, bin, oaCLIEnv(t), "list-pets", "--url", srv.URL), "9007199254740993")
	cmd := exec.Command(bin, "list-pets", "--url", srv.URL, "--tags", "x")
	cmd.Env = oaCLIEnv(t)
	out, _ := cmd.CombinedOutput()
	assertContains(t, string(out), "bad tag")
	assertNotContains(t, string(out), "\x1b")
	doTest := `package client
import ("context"; "encoding/json"; "net/http"; "net/http/httptest"; "testing")
func TestDoKeepsDigits(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(` + "`" + `{"n":9007199254740993}` + "`" + `)) }))
	defer srv.Close()
	var got map[string]any
	if err := NewClient(srv.URL, nil).Do(context.Background(), "GET", "/", nil, &got); err != nil { t.Fatal(err) }
	if b, _ := json.Marshal(got); string(b) != ` + "`" + `{"n":9007199254740993}` + "`" + ` { t.Errorf("Do re-marshals to %s", b) }
}
`
	mustWriteFile(t, filepath.Join(dir, "cmd", "pets", "internal", "client", "do_test.go"), doTest)
	gt := exec.Command("go", "test", "./cmd/pets/internal/client/")
	gt.Dir = dir
	if out, err := gt.CombinedOutput(); err != nil {
		t.Errorf("Client.Do: %v\n%s", err, out)
	}
}

func binaryBodySpec(ct string) map[string]any {
	return map[string]any{
		"openapi": "3.1.0",
		"paths": map[string]any{
			"/upload": map[string]any{
				"post": map[string]any{
					"operationId": "upload",
					"requestBody": map[string]any{
						"content": map[string]any{
							ct: map[string]any{"schema": map[string]any{"type": "string", "format": "binary"}},
						},
					},
				},
			},
		},
	}
}

func TestOpenAPICLI_BinaryContentTypeControlBytesRefused(t *testing.T) {
	for _, ct := range []string{"image/png\x1b]0;pwned\x07", "application/x\u009b2J", "application/octet-stream\r ", "application/x;\n", "not a media type"} {
		if _, err := BuildOpenAPICLISpec(binaryBodySpec(ct), defaultCLIOptions(), "example.com/app/internal/client"); err == nil {
			t.Errorf("content type %q: accepted", ct)
		}
	}
	spec, err := BuildOpenAPICLISpec(binaryBodySpec("image/png"), defaultCLIOptions(), "example.com/app/internal/client")
	mustNoErr(t, err, "plain binary content type refused")
	if spec.Ops[0].BodyKind != "binary" || spec.Ops[0].BodyContentType != "image/png" {
		t.Fatalf("op = %+v, want binary image/png", spec.Ops[0])
	}
}

func TestOpenAPICLI_RefusalOutputIsData(t *testing.T) {
	raw, err := json.Marshal(map[string]any{
		"openapi": "3.1.0",
		"paths": map[string]any{"/things": map[string]any{"get": map[string]any{
			"operationId": "listThings",
			"parameters":  []any{map[string]any{"name": "a\x1b]0;pwned\x07b", "in": "query", "schema": map[string]any{"type": "string"}}},
		}}},
	})
	mustNoErr(t, err)
	dir := t.TempDir()
	mustWriteFile(t, filepath.Join(dir, "go.mod"), "module example.com/app\n\ngo 1.27\n")
	specPath := filepath.Join(dir, "spec.json")
	mustWriteFile(t, specPath, string(raw))
	clitest.CovT_chdir(t, dir)
	for _, asJSON := range []bool{true, false} {
		opts := defaultCLIOptions()
		opts.FromOpenAPI, opts.dryRun, opts.json = specPath, asJSON, asJSON
		out, _ := expectExit(t, 1, func() { runGenerateCLIFromOpenAPI(opts) })
		if strings.ContainsAny(out, "\x1b\x07") {
			t.Errorf("json=%v: output carries raw control bytes: %q", asJSON, out)
		}
		if asJSON {
			var doc struct {
				Errors []struct {
					Message string `json:"message"`
				} `json:"errors"`
			}
			if err := json.Unmarshal([]byte(out), &doc); err != nil {
				t.Errorf("--dry-run --json invalid JSON (%v): %q", err, out)
			} else if len(doc.Errors) != 1 || !strings.Contains(doc.Errors[0].Message, "pwned") {
				t.Errorf("--dry-run --json errors = %+v, want one refusal", doc.Errors)
			}
		}
	}
}

const unflaggedDoc = `{"openapi":"3.0.3",
  "components":{"schemas":{"Stamp":{"type":"object","readOnly":true}}},"paths":{
  "/pets":{"post":{"operationId":"createPet","requestBody":{"required":true,"content":{"application/json":{"schema":{
      "type":"object","required":["name","id","owner","stamp"],
      "properties":{"name":{"type":"string"},"id":{"type":"string","readOnly":true},"owner":{"type":"object","readOnly":true},"stamp":{"$ref":"#/components/schemas/Stamp"}}}}}}}},
  "/hooks":{
    "post":{"operationId":"createHook","requestBody":{"required":true,"content":{"application/json":{"schema":{
      "type":"object","required":["url","events","name"],
      "properties":{"name":{"type":"string"},"url":{"type":"string"},"events":{"type":"array","items":{"type":"string"}},"token":{"type":"string"}}}}}}},
    "patch":{"operationId":"patchHook","requestBody":{"content":{"application/json":{"schema":{
      "type":"object","properties":{"name":{"type":"string"},"url":{"type":"string"}}}}}}}},
  "/orgs/{org}":{"put":{"operationId":"putOrg","parameters":[
      {"name":"org","in":"path","required":true,"schema":{"type":"string"}},
      {"name":"mode","in":"query","schema":{"type":"string"}}],
    "requestBody":{"content":{"application/json":{"schema":{
      "type":"object","required":["org","mode"],"properties":{"org":{"type":"string"},"mode":{"type":"string"},"name":{"type":"string"}}}}}}}}}}`

func TestSECURITY_CLIBodyFieldIsNotTheServer(t *testing.T) {
	bin := buildOAPets(t, oaTempModule(t), unflaggedDoc)
	var mu sync.Mutex
	var sent []string
	take := func() string {
		mu.Lock()
		defer mu.Unlock()
		got := strings.Join(sent, "\n")
		sent = nil
		return got
	}
	answer := func(who string) *oaRecorder {
		return newOARecorder(t, "Authorization", func(_ http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			mu.Lock()
			defer mu.Unlock()
			sent = append(sent, strings.TrimSpace(who+" "+r.Method+" "+string(body)))
		})
	}
	home, other := answer("home"), answer("other")
	for _, tc := range []struct{ name, args, says, want string }{
		{"url for the body", "create-hook --name a --url OTHER/hook", "--url", ""},
		{"url for an optional body field", "patch-hook --name a --url OTHER/hook", "--url", ""},
		{"url alone", "patch-hook --url OTHER/hook", "--url", ""},
		{"required fields without a flag", "create-hook --name a", `"events", "url"`, ""},
		{"a required field named like a parameter", "put-org --org o --name a", `"mode"`, ""},
		{"the whole body as JSON", `create-hook --json {"name":"a","url":"u","events":["e"]}`, "", `home POST {"name":"a","url":"u","events":["e"]}`},
		{"JSON to a named server", `create-hook --url OTHER --json {"name":"a"}`, "", `other POST {"name":"a"}`},
		{"an optional field left out", "patch-hook --name a", "", `home PATCH {"name":"a"}`},
		{"no body at all", "put-org --org o", "", "home PUT"},
		{"required in answers only", "create-pet --name rex", "", `home POST {"name":"rex"}`},
		{"help", "create-hook --help", `"events", "token", "url"`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command(bin, strings.Fields(strings.ReplaceAll(tc.args, "OTHER", other.URL))...)
			cmd.Env = oaCLIEnv(t, "PETS_TOKEN=secret", "PETS_URL="+home.URL)
			out, err := cmd.CombinedOutput()
			if got := take(); got != tc.want {
				t.Errorf("sent %q, want %q\n%s", got, tc.want, out)
			}
			if refused := err != nil; refused != (tc.want == "" && tc.name != "help") || !strings.Contains(string(out), tc.says) {
				t.Errorf("ended with %v, want %s:\n%s", err, tc.says, out)
			}
		})
	}
}

func TestOpenAPICLIMixedCaseJSONResponse(t *testing.T) {
	bin := buildOAPets(t, oaTempModule(t), `{"openapi":"3.0.3","paths":{"/pets":{"get":{"operationId":"listPets"}}}}`)
	for _, tc := range []struct {
		contentType string
		wantPretty  bool
	}{
		{"Application/JSON; charset=utf-8", true},
		{"application/problem+JSON", true},
		{"application/json charset=utf-8", true},
		{"text/plain", false},
		{"", false},
	} {
		t.Run(tc.contentType, func(t *testing.T) {
			srv := newOARecorder(t, "", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", tc.contentType)
				_, _ = w.Write([]byte(`{"id":7}`))
			})
			out := runOACLI(t, bin, oaCLIEnv(t), "list-pets", "--url", srv.URL)
			if pretty := strings.Contains(out, `"id": 7`); pretty != tc.wantPretty {
				t.Errorf("pretty = %v, want %v: %s", pretty, tc.wantPretty, out)
			}
		})
	}
}

func TestOpenAPICLIRefusesRedirect(t *testing.T) {
	dir := oaTempModule(t)
	for _, tc := range []struct {
		name, security, header, value string
		target                        func(*oaRecorder) string
	}{
		{
			name: "bearer to another port", header: "Authorization", value: "Bearer tok-1",
			target: func(other *oaRecorder) string { return other.URL },
		},
		{
			name:     "apiKey to another host",
			security: `,"components":{"securitySchemes":{"key":{"type":"apiKey","in":"header","name":"X-Pets-Key"}}}`,
			header:   "X-Pets-Key", value: "tok-1",
			target: func(other *oaRecorder) string { return strings.Replace(other.URL, "127.0.0.1", "localhost", 1) },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := strings.TrimSuffix(strings.TrimSpace(oaPetDoc("/")), "}") + tc.security + "}"
			bin := buildOAPets(t, dir, doc)
			other := newOARecorder(t, tc.header, nil)
			origin := newOARecorder(t, tc.header, func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, tc.target(other)+r.URL.Path, http.StatusTemporaryRedirect)
			})
			cmd := exec.Command(bin, "get-pet-by-id", "--url", origin.URL, "--pet-id", "7")
			cmd.Env = oaCLIEnv(t, "PETS_TOKEN=tok-1")
			out, _ := cmd.CombinedOutput()
			if _, got := origin.seen(); len(got) != 1 || got[0] != tc.value {
				t.Fatalf("origin saw %s %q, want %q once:\n%s", tc.header, got, tc.value, out)
			}
			if paths, got := other.seen(); len(paths) != 0 {
				t.Errorf("CLI followed redirect, sending %s %q:\n%s", tc.header, got, out)
			}
		})
	}
}

func TestOpenAPIStoredURLWithPrefix(t *testing.T) {
	bin := buildOAPets(t, oaTempModule(t), oaPetDoc("https://pets.example/api/v3"))
	srv := newOARecorder(t, "Authorization", nil)
	env := oaCLIEnv(t)
	run := func(stdin string, args ...string) {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Env, cmd.Stdin = env, strings.NewReader(stdin)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
	}
	run("tok-1\n", "login", "--url", srv.URL+"/api/v3/", "--with-token")
	run("", "get-pet-by-id", "--pet-id", "7")
	run("", "get-pet-by-id", "--pet-id", "7", "--url", srv.URL)
	paths, auth := srv.seen()
	if strings.Join(paths, " ") != "/api/v3/pet/7 /api/v3/pet/7" {
		t.Errorf("server saw %q, want /api/v3/pet/7 twice", paths)
	}
	if len(auth) != 2 || auth[0] != "Bearer tok-1" || auth[1] != "Bearer tok-1" {
		t.Errorf("Authorization %q, want stored token on both", auth)
	}
}

func TestOpenAPIFlagTakesEntryPrefix(t *testing.T) {
	dir := oaTempModule(t)
	mustWriteFile(t, filepath.Join(dir, "openapi.json"), oaPetDoc("/api/v3"))
	clitest.WriteSettings(t, dir, "codegen:\n  generators:\n    - name: cli\n      config:\n        binary: pets\n        from_openapi: openapi.json\n        api_prefix: /v9\n")
	prefix := func(args []string) string {
		t.Helper()
		opts, err := parseCLIOptions(args)
		mustNoErr(t, err)
		if _, err := ApplyCLIConfigDefaults(&opts); err != nil {
			t.Fatal(err)
		}
		return apiMountPrefix(opts.ApiPrefix)
	}
	if fromSettings, explicit := prefix(nil), prefix([]string{"--from-openapi=openapi.json"}); fromSettings != "/v9" || explicit != "/v9" {
		t.Errorf("settings prefix %q, --from-openapi prefix %q; want /v9 for both", fromSettings, explicit)
	}
	if got := prefix([]string{"--from-openapi=other.json"}); got == "/v9" {
		t.Errorf("--from-openapi=other.json took the openapi.json entry's prefix")
	}
}

func TestOpenAPIAuthFollowsSecurity(t *testing.T) {
	bin := buildOAPets(t, oaTempModule(t), `{"openapi":"3.0.3","security":[{"B":[]}],
	  "components":{"securitySchemes":{"A":{"type":"apiKey","in":"header","name":"X-A"},"B":{"type":"apiKey","in":"header","name":"X-B"}}},
	  "paths":{"/pet/{petId}":{"get":{"operationId":"getPetById","parameters":[{"name":"petId","in":"path","required":true,"schema":{"type":"integer"}}]}},
	    "/pets":{"get":{"operationId":"listPets","security":[{"A":[]}]}}}}`)
	var mu sync.Mutex
	var b []string
	srv := newOARecorder(t, "X-A", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		b = append(b, r.Header.Get("X-B"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	})
	for _, args := range [][]string{{"get-pet-by-id", "--pet-id", "7"}, {"list-pets"}} {
		runOACLI(t, bin, oaCLIEnv(t, "PETS_TOKEN=tok-1"), append(args, "--url", srv.URL)...)
	}
	_, a := srv.seen()
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(a, ",") != ",tok-1" || strings.Join(b, ",") != "tok-1," {
		t.Errorf("X-A %q, X-B %q; want token under X-B then X-A", a, b)
	}
}

func TestOpenAPIOptionalBodyMayBeOmitted(t *testing.T) {
	bin := buildOAPets(t, oaTempModule(t), `{"openapi":"3.0.3","paths":{
	  "/notes":{"post":{"operationId":"createNote","requestBody":{"content":{"application/json":{"schema":{
	    "type":"object","required":["text"],"properties":{"text":{"type":"string"},"title":{"type":"string"}}}}}}}},
	  "/blob":{"put":{"operationId":"putBlob","requestBody":{"content":{"application/octet-stream":{"schema":{"type":"string","format":"binary"}}}}}}}}`)
	var mu sync.Mutex
	var bodies []string
	srv := newOARecorder(t, "Content-Type", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(b))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	})
	for _, op := range []string{"create-note", "put-blob"} {
		runOACLI(t, bin, oaCLIEnv(t), op, "--url", srv.URL)
	}
	cmd := exec.Command(bin, "create-note", "--title", "x", "--url", srv.URL)
	cmd.Env = oaCLIEnv(t)
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "--text is required") {
		t.Errorf("body built without required --text was sent: %v\n%s", err, out)
	}
	paths, ct := srv.seen()
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(paths, " ") != "/notes /blob" || strings.Join(bodies, "") != "" || strings.Join(ct, "") != "" {
		t.Errorf("server saw paths %q, bodies %q, content types %q", paths, bodies, ct)
	}
}
