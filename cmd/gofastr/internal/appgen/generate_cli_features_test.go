package appgen

import (
	"bytes"
	"encoding/json"
	"fmt"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/codegen"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode"
)

func cliGateOptions() CliOptions {
	opts := defaultCLIOptions()
	opts.FromOpenAPI = "spec.json"
	return opts
}

func TestCLIEntryYAMLQuotesStar(t *testing.T) {
	t.Parallel()
	got, err := cliEntryYAML(CliOptions{OutDir: "cmd/shop", ApiPrefix: "api", verbs: "posts=*;documents=list"}, "shop")
	mustNoErr(t, err)
	assertContains(t, got, `posts: ["*"]`, "documents: [list]")
}

func TestSettingsCLIFromOpenAPI(t *testing.T) {
	dir := oaTempModule(t)
	clitest.WriteSettings(t, dir, "codegen:\n  generators:\n    - name: cli\n      config:\n        binary: oapp\n        from_openapi: openapi.json\n")
	out := clitest.CovT_capStdout(t, func() { GenerateProject(nil) })
	if !clitest.FileExists(dir, "cmd/oapp/operations.gen.go") {
		t.Fatalf("from_openapi entry did not build the CLI:\n%s", out)
	}
}

func TestCLIEntryYAMLRoundTrips(t *testing.T) {
	t.Parallel()
	for name, opts := range map[string]CliOptions{
		"bool binary":    {Binary: "true", OutDir: "cmd/true", ApiPrefix: "api"},
		"number binary":  {Binary: "7", OutDir: "cmd/7", ApiPrefix: "1.5"},
		"empty prefix":   {Binary: "shop", OutDir: "cmd/shop", ApiPrefix: ""},
		"repeated verbs": {Binary: "shop", OutDir: "cmd/shop", ApiPrefix: "api", verbs: "posts=list;posts=get;documents=*"},
		"global verbs":   {Binary: "shop", OutDir: "cmd/shop", ApiPrefix: "api", verbs: "list,get", only: []string{"posts"}},
		"openapi prefix": {Binary: "oapp", OutDir: "cmd/oapp", FromOpenAPI: "openapi.json", ApiPrefix: "v9", apiPrefixSet: true},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			entry, err := cliEntryYAML(opts, opts.Binary)
			mustNoErr(t, err)
			clitest.WriteSettings(t, dir, entry)
			discovery, err := codegen.DiscoverConfig(dir)
			mustNoErr(t, err)
			got, err := decodeCLIEntry(0, discovery.Config.Codegen.Generators[0])
			if err != nil {
				t.Fatalf("%v\n%s", err, entry)
			}
			wantGlobal, wantPer, _ := parseVerbSelection(opts.verbs)
			gotGlobal, gotPer, _ := parseVerbSelection(got.verbs)
			if got.Binary != opts.Binary || got.OutDir != opts.OutDir || got.ApiPrefix != opts.ApiPrefix ||
				!slices.Equal(got.only, opts.only) || !slices.Equal(gotGlobal, wantGlobal) || !maps.EqualFunc(gotPer, wantPer, slices.Equal) {
				t.Fatalf("read back %+v from:\n%s", got, entry)
			}
		})
	}
}

func TestOpenAPIFlagSkipsEntrySelection(t *testing.T) {
	dir := oaTempModule(t)
	clitest.WriteSettings(t, dir, "codegen:\n  generators:\n    - name: cli\n      config:\n        binary: oapp\n        api_prefix: v1\n        only: [posts]\n")
	var code int
	out := clitest.CovT_capStdout(t, func() {
		code = clitest.CovT_capExit(t, func() { RunGenerateCLI([]string{"--from-openapi=openapi.json"}) })
	})
	if code != -1 || !clitest.FileExists(dir, "cmd/oapp/operations.gen.go") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
}

func TestCLIEntryYAMLRefusesNonUTF8(t *testing.T) {
	t.Parallel()
	for name, opts := range map[string]CliOptions{
		"output": {Binary: "shop", OutDir: "cmd/\xffshop", ApiPrefix: "api"},
		"binary": {Binary: "sh\xffop", OutDir: "cmd/shop", ApiPrefix: "api"},
		"prefix": {Binary: "shop", OutDir: "cmd/shop", ApiPrefix: "a\xffpi"},
		"verbs":  {Binary: "shop", OutDir: "cmd/shop", ApiPrefix: "api", verbs: "po\xffsts=list"},
		"only":   {Binary: "shop", OutDir: "cmd/shop", ApiPrefix: "api", only: []string{"po\xffsts"}},
	} {
		t.Run(name, func(t *testing.T) {
			if entry, err := cliEntryYAML(opts, opts.Binary); err == nil {
				t.Fatalf("non-UTF8 printed as entry:\n%s", entry)
			}
		})
	}
}

func TestCLIEntityMatchesFoldsASCIIOnly(t *testing.T) {
	t.Parallel()
	decl := framework.EntityDeclaration{Name: "Kiosk", Table: "kiosk_items"}
	for _, name := range []string{"KIOSK", "Kiosk_Items", " kiosk-items "} {
		if !cliEntityMatches(decl, name) {
			t.Errorf("%q no longer selects the entity", name)
		}
	}
	for _, name := range []string{"Kiosk", "Kiosk_items", "Kiosk-items"} {
		if cliEntityMatches(decl, name) {
			t.Errorf("%q selected the kiosk entity", name)
		}
	}
}

func runOpenAPICLI(t *testing.T, extra ...string) (int, string) {
	t.Helper()
	code := -1
	out := clitest.CovT_capOutput(t, func() {
		code = clitest.CovT_capExit(t, func() {
			RunGenerateCLI(append([]string{"--from-openapi=openapi.json", "--binary=oapp"}, extra...))
		})
	})
	return code, out
}

func TestCLIModeSwitchRefusesStaleCustom(t *testing.T) {
	dir := oaTempModule(t)
	if code, out := runOpenAPICLI(t); code != -1 {
		t.Fatalf("first run exit %d:\n%s", code, out)
	}
	custom := filepath.Join(dir, "cmd", "oapp", "custom.go")
	data := mustReadFile(t, custom)
	stale := strings.Replace(data, `"example.com/oapp/cmd/oapp/internal/client"`, `"example.com/oapp/entities/client"`, 1)
	if stale == data {
		t.Fatalf("custom.go does not import the OpenAPI client:\n%s", data)
	}
	stale += "\n// my command\n"
	mustWriteFile(t, custom, stale)
	code, out := runOpenAPICLI(t)
	if code != 1 {
		t.Fatalf("want exit 1, got %d:\n%s", code, out)
	}
	assertContains(t, out, "custom.go", "--force")
	if mustReadFile(t, custom) != stale {
		t.Fatal("the refusal touched custom.go")
	}
	if code, out := runOpenAPICLI(t, "--force"); code != -1 {
		t.Fatalf("--force exit %d:\n%s", code, out)
	}
	if mustReadFile(t, custom+".bak") != stale {
		t.Fatalf("custom.go.bak does not hold the old custom.go")
	}
	assertContains(t, mustReadFile(t, custom), `"example.com/oapp/cmd/oapp/internal/client"`)
}

func TestCLIModeSwitchKeepsOldBackup(t *testing.T) {
	dir := oaTempModule(t)
	if code, out := runOpenAPICLI(t); code != -1 {
		t.Fatalf("first run exit %d:\n%s", code, out)
	}
	cliDir := filepath.Join(dir, "cmd", "oapp")
	stale := "package main\n\nimport client \"example.com/oapp/entities/client\"\n\nfunc customCommands() []command { return nil }\n\nfunc configureClient(c *client.Client) {}\n"
	mustWriteFile(t, filepath.Join(cliDir, "custom.go"), stale)
	mustWriteFile(t, filepath.Join(cliDir, "custom.go.bak"), "earlier backup")
	code, out := runOpenAPICLI(t, "--force")
	if code != 1 {
		t.Fatalf("want exit 1, got %d:\n%s", code, out)
	}
	assertContains(t, out, "custom.go.bak")
	if mustReadFile(t, filepath.Join(cliDir, "custom.go.bak")) != "earlier backup" {
		t.Fatal("--force overwrote an earlier custom.go.bak")
	}
}

func TestCLIRefusedFileSetLeavesCustomInPlace(t *testing.T) {
	dir := oaTempModule(t)
	opts := defaultCLIOptions()
	opts.Binary, opts.OutDir, opts.force = "oapp", filepath.Join("cmd", "oapp"), true
	spec, err := buildCLISpec([]framework.EntityDeclaration{sdkDecl("post", "blog"), sdkDecl("news", "Blog")}, opts, "example.com/oapp/entities/client")
	mustNoErr(t, err)
	custom := filepath.Join(dir, opts.OutDir, "custom.go")
	mustNoErr(t, os.MkdirAll(filepath.Dir(custom), 0o755))
	mustWriteFile(t, custom, "package main\n\nimport client \"example.com/oapp/cmd/oapp/internal/client\"\n\nfunc configureClient(c *client.Client) {}\n")
	out := clitest.CovT_capOutput(t, func() {
		clitest.CovT_capExit(t, func() { emitCLIFiles(opts, spec) })
	})
	assertContains(t, out, "generated file collision")
	assertContains(t, mustReadFile(t, custom), "configureClient")
}

func TestStaleCustomClientBothModes(t *testing.T) {
	t.Parallel()
	entity := cliSpec{ClientImport: "example.com/app/entities/client"}
	openapi := cliSpec{ClientImport: "example.com/app/cmd/app/internal/client", SelfClient: true}
	for _, c := range []struct {
		name   string
		spec   cliSpec
		custom string
		want   string
	}{
		{"entity run, openapi custom", entity, "example.com/app/cmd/app/internal/client", "example.com/app/cmd/app/internal/client"},
		{"openapi run, entity custom", openapi, "example.com/app/entities/client", "example.com/app/entities/client"},
		{"entity run, entity custom", entity, "example.com/app/entities/client", ""},
		{"openapi run, openapi custom", openapi, "example.com/app/cmd/app/internal/client", ""},
		{"neither", entity, "net/http", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			mustWriteFile(t, filepath.Join(dir, "custom.go"), "package main\n\nimport x \""+c.custom+"\"\n\nvar _ = x.X\n")
			if got := staleCustomClient(dir, "cmd/app", c.spec); got != c.want {
				t.Fatalf("staleCustomClient = %q, want %q", got, c.want)
			}
		})
	}
}

func TestCLISpecRefusals(t *testing.T) {
	t.Parallel()
	badStates := framework.EntityDeclaration{Name: "orders", Fields: []framework.FieldDeclaration{{Name: "status", Type: "enum", Values: []string{"a", "b"}}},
		States: &framework.StatesConfig{Field: "status", Transitions: []framework.Transition{{Key: "go!", From: []string{"a"}, To: "b"}}}}
	for _, tc := range []struct {
		name   string
		decls  []framework.EntityDeclaration
		binary string
		want   string
	}{
		{"binary newline", []framework.EntityDeclaration{sdkDecl("posts", "posts")}, "my\napp", "control character"},
		{"binary carriage return", []framework.EntityDeclaration{sdkDecl("posts", "posts")}, "my\rapp", "control character"},
		{"binary DEL", []framework.EntityDeclaration{sdkDecl("posts", "posts")}, "my\x7fapp", "control character"},
		{"struct collision", []framework.EntityDeclaration{sdkDecl("events", "events_a"), sdkDecl("Events", "events_b")}, "myapp", "both derive the Go struct name"},
		{"states", []framework.EntityDeclaration{badStates}, "myapp", "orders"},
	} {
		opts := defaultCLIOptions()
		opts.Binary = tc.binary
		_, err := buildCLISpec(tc.decls, opts, "example.com/app/entities/client")
		assertErrContains(t, err, tc.name, tc.want)
	}
}

func collectCaseRunes(t *testing.T, fn *ast.FuncDecl) []rune {
	t.Helper()
	var got []rune
	ast.Inspect(fn, func(n ast.Node) bool {
		clause, ok := n.(*ast.CaseClause)
		if !ok {
			return true
		}
		for _, expr := range clause.List {
			lit, ok := expr.(*ast.BasicLit)
			if !ok || lit.Kind != token.INT {
				t.Fatalf("scrubTerminal case holds a non-literal %T", expr)
			}
			v, err := strconv.ParseInt(lit.Value, 0, 32)
			mustNoErr(t, err)
			got = append(got, rune(v))
		}
		return true
	})
	return got
}

func TestGeneratedCLIScrubDropsExactlyTextsafeInvisibles(t *testing.T) {
	spec, err := buildCLISpec(cliFixtureDecls(), defaultCLIOptions(), "example.com/app/entities/client")
	mustNoErr(t, err)
	file, err := parser.ParseFile(token.NewFileSet(), "output.go", renderCLIOutput(spec), 0)
	mustNoErr(t, err, "emitted output.go does not parse")
	var got []rune
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == "scrubTerminal" {
			got = append(got, collectCaseRunes(t, fn)...)
		}
	}
	var want []rune
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if textsafe.IsInvisible(r) {
			want = append(want, r)
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("scrubTerminal's case list has %d runes, textsafe.IsInvisible names %d", len(got), len(want))
	}
}

func TestCLIUploadFlagChecks(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		fields []framework.FieldDeclaration
		want   string
	}{
		"unusable":  {[]framework.FieldDeclaration{{Name: "9logo", Type: "image"}}, "does not derive a usable CLI flag"},
		"reserved":  {[]framework.FieldDeclaration{{Name: "json", Type: "file"}}, "which is reserved"},
		"duplicate": {[]framework.FieldDeclaration{{Name: "status", Type: "string"}, {Name: "status_ne", Type: "image"}}, "both derive CLI flag --status-ne"},
	} {
		decls := []framework.EntityDeclaration{{Name: "customers", Table: "customers", Fields: tc.fields}}
		_, err := buildCLISpec(decls, defaultCLIOptions(), "example.com/app/entities/client")
		assertErrContains(t, err, name, tc.want)
	}
}

func TestCLIUploadFlagsMatchClient(t *testing.T) {
	t.Parallel()
	decl := uploadDecl()
	decl.Fields = append(decl.Fields, framework.FieldDeclaration{Name: "stamp", Type: "file", AutoGenerate: "uuid"})
	spec, err := buildCLISpec([]framework.EntityDeclaration{decl}, defaultCLIOptions(), "example.com/app/entities/client")
	mustNoErr(t, err)
	var got []string
	for _, f := range spec.Entities[0].Uploads {
		got = append(got, f.Snake)
	}
	if !slices.Equal(got, []string{"logo", "contract"}) {
		t.Errorf("file flags = %v, want [logo contract]", got)
	}
}

func buildWatchTestCLIBinary(t *testing.T) string {
	t.Helper()
	opts := defaultCLIOptions()
	opts.only = []string{"posts"}
	opts.verbs = "watch,get,list"
	spec := cliFixtureSpec(t, opts)
	dir := t.TempDir()
	mustWriteFile(t, filepath.Join(dir, "go.mod"), "module example.com/app\n\ngo 1.21\n")
	clitest.WriteFileAll(t, filepath.Join(dir, "entities/client/client.go"), renderClient(bodyCapFixtureDecls()))
	for _, file := range RenderCLIFiles(spec) {
		clitest.WriteFileAll(t, filepath.Join(dir, "cmd/myapp", file.Name), file.Content)
	}
	bin := clitest.TestExecutablePath(filepath.Join(dir, spec.Binary))
	build := exec.Command("go", "build", "-o", bin, "./cmd/myapp")
	build.Dir = dir
	build.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOTOOLCHAIN=local")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build generated CLI: %v\n%s", err, out)
	}
	return bin
}

func checkCLIVerbControls(t *testing.T, bin string, env []string, verb, payload, controls string) {
	t.Helper()
	path := "/api/posts"
	record, err := json.Marshal(map[string]string{"title": payload})
	mustNoErr(t, err)
	args := []string{"posts", verb}
	wantJSON := string(record)
	response := `{"data":` + wantJSON + `}`
	if verb == "get" {
		path += "/1"
		args = append(args, "1")
	} else {
		response = `{"data":[` + wantJSON + `]}`
		wantJSON = response
		args = append(args, "-o", "json")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, response)
	}))
	defer srv.Close()
	cmd := exec.Command(bin, append(args, "--url", srv.URL)...)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("generated %s: %v (%s)", verb, err, out)
	}
	if strings.ContainsAny(string(out), controls) {
		t.Errorf("%s stdout contains raw DEL or C1: %q", verb, out)
	}
	var got, want any
	mustNoErr(t, json.Unmarshal(out, &got))
	mustNoErr(t, json.Unmarshal([]byte(wantJSON), &want))
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s decoded output = %q, want %q", verb, got, want)
	}
}

func checkCLIWatchCase(t *testing.T, bin string, env []string, event, fields, wantData, controls string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/posts/_events" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: " + event + "\n" + fields + "\n"))
	}))
	defer srv.Close()
	cmd := exec.Command(bin, "posts", "watch", "--url", srv.URL)
	cmd.Env = env
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("generated watch: %v (%s)", err, stderr.Bytes())
	}
	line, end, found := strings.Cut(string(out), "\n")
	if !found || end != "" || !json.Valid([]byte(line)) {
		t.Fatalf("watch stdout = %q, want exactly one valid JSON line", out)
	}
	if strings.ContainsAny(line, controls) {
		t.Errorf("watch stdout contains raw DEL or C1: %q", line)
	}
	var got struct {
		Event string          `json:"event"`
		Data  json.RawMessage `json:"data"`
	}
	mustNoErr(t, json.Unmarshal([]byte(line), &got))
	if got.Event != event || string(got.Data) != wantData {
		t.Errorf("watch stdout = %s, want event %q with data %s", line, event, wantData)
	}
}

func TestGeneratedCLIWatchPrintsJSONLines(t *testing.T) {
	bin := buildWatchTestCLIBinary(t)
	env := oaCLIEnv(t)
	var controls, escaped strings.Builder
	for r := rune(0x7f); r <= 0x9f; r++ {
		controls.WriteRune(r)
		fmt.Fprintf(&escaped, "\\u%04x", r)
	}
	payload := " ~" + controls.String() + "\u00a0 "
	wantPayload := `" ~` + escaped.String() + "\u00a0 \""
	for _, verb := range []string{"get", "list"} {
		t.Run(verb+"-json-terminal-controls", func(t *testing.T) {
			checkCLIVerbControls(t, bin, env, verb, payload, controls.String())
		})
	}
	for _, tc := range []struct{ name, event, fields, wantData string }{
		{"multiline", "updated", "data: {\ndata:   \"id\": 9007199254740993\ndata: }\n", `{"id":9007199254740993}`},
		{"empty", "empty", "data:\n", `""`},
		{"text", "notice", "data: first \"line\"\ndata: second\n", `"first \"line\"\nsecond"`},
		{"event-name", "custom\x01event", "data: null\n", "null"},
		{"terminal-controls-json", controls.String(), "data: \"" + payload + "\"\n", wantPayload},
		{"terminal-controls-text", controls.String(), "data: " + payload + "\n", wantPayload},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkCLIWatchCase(t, bin, env, tc.event, tc.fields, tc.wantData, controls.String())
		})
	}
}

// declaration-derived string: can it break out of the literal or identifier
// it lands in?
//
// Two input paths with different trust boundaries:
//
//   - --from-openapi (the real boundary: the spec can be a URL). Every
//     spec-derived string lands via %q or behind an identifier-grammar
//     check (oaValidIdent/oaValidFlag). Proven here, not assumed.
//   - entity mode (reads the app's own entities/ via packReadEntities).
//     Names land in identifier position (ent.Struct via toCamelCase, which
//     passes quotes through) and tables land RAW inside "/%s/" Go string
//     literals. The app spec path into entities/ is guarded upstream
//     (validateAppSpec: isGoIdentifier + query.SafeIdent + the
//     parse-backstop), but `generate cli` reads hand-written entity files
//     too, so the boundary has to hold HERE as well, mirroring the same
//     guards validateAppSpec applies.

// TestGenerateCLI_HostileTableCannotBreakOutOfPathLiterals: a table
// containing a Go string-literal delimiter must be refused, not emitted.
// Before the guard, `table: x"); pwn(); ("` rendered as
//
//	g.client.Do(g.ctx, http.MethodGet, "/x"); pwn(); ("/"+url.PathEscape(id), ...)
//
// — the payload at expression position in generated, syntactically valid Go.
func TestGenerateCLI_HostileTableCannotBreakOutOfPathLiterals(t *testing.T) {
	t.Parallel()
	for _, table := range []string{
		`x"); pwn(); ("`,
		`x\` + "\n" + `y`,
		"x\"y",
	} {
		decls := []framework.EntityDeclaration{{
			Name:  "events",
			Table: table,
			Fields: []framework.FieldDeclaration{
				{Name: "title", Type: "string"},
			},
		}}
		_, err := buildCLISpec(decls, defaultCLIOptions(), "example.com/app/entities/client")
		if err == nil {
			t.Errorf("table %q: buildCLISpec accepted a table that breaks the emitted Go string literal", table)
			continue
		}
		assertContains(t, err.Error(), "table")
	}
}

// TestGenerateCLI_EntityNameMustDeriveIdentifier: ent.Struct lands in
// identifier position (run%sList, %sCommands). toCamelCase splits only on
// _/-/space, so a name with a quote or paren carries it straight into the
// identifier — refused here, exactly as validateAppSpec refuses it for
// `gofastr generate`.
func TestGenerateCLI_EntityNameMustDeriveIdentifier(t *testing.T) {
	t.Parallel()
	for _, name := range []string{`po"sts`, "po sts()", "2fa_tokens", "日本"} {
		decls := []framework.EntityDeclaration{{
			Name: name,
			Fields: []framework.FieldDeclaration{
				{Name: "title", Type: "string"},
			},
		}}
		_, err := buildCLISpec(decls, defaultCLIOptions(), "example.com/app/entities/client")
		if err == nil {
			t.Errorf("name %q: buildCLISpec accepted a name that does not derive a Go identifier", name)
		}
	}
}

// The main.gen.go header used to echo the selection flags into a comment,
// where a newline in --api-prefix landed at statement position. The echo
// is gone (the settings entry records the selection), so no flag value
// reaches a comment: the prefix appears only as a quoted constant.
func TestCLIHeaderEchoesNoFlags(t *testing.T) {
	t.Parallel()
	spec := cliSpec{Binary: "myapp", EnvPrefix: "MYAPP", APIPrefix: "/api\nx()"}
	main := renderCLIMain(spec)
	fset := token.NewFileSet()
	if _, err := parser.ParseFile(fset, "main.go", main, parser.ParseComments); err != nil {
		t.Fatalf("a hostile prefix broke main.gen.go: %v", err)
	}
	assertNotContains(t, main, "generate cli --")
}

// buildCLISpec refuses a --api-prefix carrying control characters: it is
// joined into every request URL, where a control byte is never a path.
func TestCLIAPIPrefixControlCharsRefused(t *testing.T) {
	t.Parallel()
	for _, prefix := range []string{"api\nx()", "api\rv1", "api\x7fv1"} {
		opts := defaultCLIOptions()
		opts.ApiPrefix = prefix
		if _, err := buildCLISpec(cliFixtureDecls(), opts, "example.com/app/entities/client"); err == nil {
			t.Errorf("buildCLISpec accepted the --api-prefix %q", prefix)
		}
		opts.apiPrefixSet = true
		doc := decodeJSONMap(t, `{"openapi":"3.0.3","paths":{"/pets":{"get":{"operationId":"listPets","responses":{"200":{"description":"ok"}}}}}}`)
		if _, err := BuildOpenAPICLISpec(doc, opts, "example.com/app/internal/client"); err == nil {
			t.Errorf("BuildOpenAPICLISpec accepted the --api-prefix %q", prefix)
		}
	}
}

// TestGenerateCLI_OpenAPIHostileStringsStayQuoted proves the --from-openapi
// boundary: hostile PATH templates, summaries, and parameter names from a
// URL-fetched spec stay inside quoted literals, and the emitted operations.go
// still parses. Identifiers (operationIds) are grammar-checked and refused
// separately (TestOpenAPICLI_BadIdentifierFails).
func TestGenerateCLI_OpenAPIHostileStringsStayQuoted(t *testing.T) {
	t.Parallel()
	hostilePath := `/a"); pwn(); ("/{id}`
	hostileSummary := "sum`mary \" \\ \n end"
	doc := fmt.Sprintf(`{"openapi":"3.0.3","paths":{%q:{"get":{"operationId":"getThing",`+
		`"summary":%q,"parameters":[{"name":"id","in":"path","required":true,"schema":{"type":"string"}}]}}}}`,
		hostilePath, hostileSummary)
	m := decodeJSONMap(t, doc)
	spec, err := BuildOpenAPICLISpec(m, defaultCLIOptions(), "example.com/app/internal/client")
	if err != nil {
		t.Fatalf("hostile-but-valid spec refused: %v", err)
	}
	if len(spec.Ops) != 1 {
		t.Fatalf("expected 1 op, got %d", len(spec.Ops))
	}
	ops := renderCLIOpsFile(spec)
	fset := token.NewFileSet()
	if _, err := parser.ParseFile(fset, "operations.go", ops, 0); err != nil {
		t.Fatalf("hostile spec strings produced unparseable operations.go: %v\n%s", err, ops)
	}
	// The payload must never appear outside a quoted literal: strip every
	// double-quoted Go string and search the residue.
	residue := stripGoDoubleQuoted(ops)
	for _, needle := range []string{"pwn()", "sum`mary"} {
		assertNotContains(t, residue, needle)
	}
	// And the path literal must decode back to the exact hostile path.
	assertContains(t, ops, fmt.Sprintf("%q", hostilePath))
}

// --- helpers ---------------------------------------------------------------

func decodeJSONMap(t *testing.T, doc string) map[string]any {
	t.Helper()
	var m map[string]any
	mustNoErr(t, json.Unmarshal([]byte(doc), &m), "bad fixture")
	return m
}

// stripGoDoubleQuoted removes double-quoted string regions (with \" escapes)
// from Go source, leaving identifiers, keywords, and structure.
func stripGoDoubleQuoted(src string) string {
	var b strings.Builder
	inStr := false
	esc := false
	for _, r := range src {
		switch {
		case inStr && esc:
			esc = false
		case inStr && r == '\\':
			esc = true
		case inStr && r == '"':
			inStr = false
		case !inStr && r == '"':
			inStr = true
		case !inStr:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// TestGenerateCLI_FieldNameMustDeriveIdentifier: buildCLIEntity guards
// ent.Struct (isGoIdentifier) and ent.Table (literal-safe), but a FIELD
// name has landed in generated identifier positions with no guard of its
// own. Today the emitter spells field names as string literals everywhere
// (rows of the list filter table and the mutationField table), so the
// guard is prophylactic: it is the boundary that keeps a future emitter
// change from quietly reintroducing identifier sinks like
//
//	fld%s := fs.String(...)  (create/update/patch flags)
//	body[%q] = *fld%s        (mutation payload wiring)
//
// toCamelCase only splits on _/-/space, so every other byte survives into
// `fld`+name. Before the tables existed, a NoQuery writable field reached
// statement-context sinks where `x;pwn();y` rendered
//
//	fldX;pwn();y := fs.String("x;pwn();y", "", "…")
//	body["x;pwn();y"] = *fldX;pwn();y
//
// — syntactically valid Go with pwn() at statement position, which passes
// the format.Source gate emitCLIFiles relies on and ships in the operator's
// CLI. Same trust boundary as the entity/table guards above (hand-written
// entities/*.go via packReadEntities); the field is the one input the
// guard forgot.
func TestCLIFieldNameMustDeriveIdentifier(t *testing.T) {
	t.Parallel()
	for _, name := range []string{
		"x;PWN();y",  // statement-position call, parses (the NoQuery shape below)
		"x:=pwn();y", // walrus at flag decl
		`ti"tle`,     // closes the emitted identifier into expression position
		"x`y",        // backtick through identifier + struct-tag-ish help text
		"x\npwn();y", // newline: line-splitting escape
	} {
		decls := []framework.EntityDeclaration{{
			Name:  "events",
			Table: "events",
			Fields: []framework.FieldDeclaration{
				{Name: name, Type: "string", NoQuery: true},
			},
		}}
		_, err := buildCLISpec(decls, defaultCLIOptions(), "example.com/app/entities/client")
		if err == nil {
			t.Errorf("field name %q: buildCLISpec accepted a name that does not derive a Go identifier (it is emitted as generated variable names)", name)
			continue
		}
		if !strings.Contains(err.Error(), name) {
			t.Errorf("field name %q: error does not name the offending field: %v", name, err)
		}
	}
	// Control: real field names, including unicode and digits, still derive
	// identifiers and must pass.
	for _, name := range []string{"title", "created_at", "x2fa", "café"} {
		decls := []framework.EntityDeclaration{{
			Name:  "events",
			Table: "events",
			Fields: []framework.FieldDeclaration{
				{Name: name, Type: "string"},
			},
		}}
		if _, err := buildCLISpec(decls, defaultCLIOptions(), "example.com/app/entities/client"); err != nil {
			t.Errorf("clean field name %q must generate: %v", name, err)
		}
	}
}

// TestGenerateCLI_FieldPayloadBecomesStatements: the hazard the guard above
// must close. Today the emitted file PARSES with pwn() at statement
// position — the format.Source gate cannot see it — so refusal at spec
// build is the only boundary. This subtest proves the payload is live code,
// not data, until the guard exists.
func TestCLIFieldPayloadBecomesStatements(t *testing.T) {
	t.Parallel()
	decls := []framework.EntityDeclaration{{
		Name:  "events",
		Table: "events",
		Fields: []framework.FieldDeclaration{
			{Name: "x;PWN();y", Type: "string", NoQuery: true},
		},
	}}
	spec, err := buildCLISpec(decls, defaultCLIOptions(), "example.com/app/entities/client")
	if err != nil {
		t.Skipf("spec build now refuses the payload (guard landed): %v", err)
	}
	files := RenderCLIFiles(spec)
	for _, f := range files {
		if !strings.Contains(f.Content, "PWN") {
			continue
		}
		assertIRStayedData(t, "cli-field-identifier", f.Name, f.Content)
	}
}

// TestCLIFileCollisionsFailGeneration: two entities whose tables derive the
// same command form (user_posts / user-posts) would emit the same
// <command>.go twice, and a table carrying parent traversal (../evil) would
// emit a file name that escapes the output dir. Both must fail generation
// with an error naming the file, not silently overwrite or write outside
// --out. Pinned green: FileSet.Add + SafeRelativePath carry this; the pin
// keeps a future "skip the fileset, write directly" refactor from opening it.
func TestCLIFileCollisionsFailGeneration(t *testing.T) {
	t.Parallel()
	t.Run("same command form collides", func(t *testing.T) {
		decls := []framework.EntityDeclaration{
			{Name: "userPosts", Table: "user_posts", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}}},
			{Name: "userposts", Table: "user-posts", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}}},
		}
		spec, err := buildCLISpec(decls, defaultCLIOptions(), "example.com/app/entities/client")
		if err != nil {
			t.Fatalf("distinct tables must build: %v", err)
		}
		_, err = FileSetFromGeneratedFiles(RenderCLIFiles(spec), "cli")
		if err == nil {
			t.Fatal("SECURITY: [silent-overwrite] colliding command forms wrote one entity over the other with no error")
		}
		if !strings.Contains(err.Error(), "user-posts.gen.go") {
			t.Errorf("collision error must name the colliding file: %v", err)
		}
	})
	t.Run("traversal table refused", func(t *testing.T) {
		decls := []framework.EntityDeclaration{{
			Name:   "events",
			Table:  "../evil",
			Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}},
		}}
		spec, err := buildCLISpec(decls, defaultCLIOptions(), "example.com/app/entities/client")
		if err != nil {
			t.Skipf("spec build now refuses traversal tables (guard landed): %v", err)
		}
		_, err = FileSetFromGeneratedFiles(RenderCLIFiles(spec), "cli")
		if err == nil {
			t.Fatal("SECURITY: [path-escape] table with parent traversal produced a file name outside the output dir")
		}
		if !strings.Contains(err.Error(), "parent traversal") {
			t.Errorf("traversal error must say so: %v", err)
		}
	})
}

// Pins [cli-summary-c0], found by the 2026-09-04 red-probe round; fixed
// in oaBuildOp refusing summaries that carry terminal-control bytes at
// spec build, next to the identifier grammar checks.
// Property: a spec-derived string carrying terminal-control bytes never
// reaches the operator's terminal raw through the generated CLI's help
// output — --from-openapi is "the real boundary: the spec can be a URL",
// and printUsage/groupUsage fmt.Printf the summary verbatim, so ESC/OSC/C0
// bytes in a hostile spec rewrite the help text the operator reads to
// decide what to run. Newlines and tabs stay accepted (quoted data, not
// terminal rewrites) — the sibling pin above requires that.
// Surfaces: cmd/gofastr/internal/appgen/generate_cli_openapi.go::oaBuildOp (the refusal,
// applied to both the spec summary and the method+path fallback),
// versus buildCLISpec's --api-prefix guard (the established refusal
// pattern for this sink class).
func TestCLISummaryControlBytesRefused(t *testing.T) {
	t.Parallel()
	for _, hostileSummary := range []string{
		"list things\x1b]0;pwned\x07\r  EVIL", // OSC title-set + CR line rewrite
		"sum\x1bmary",                         // bare ESC
		"line\x00nul",                         // NUL
		"del\x7fete",                          // DEL
	} {
		docObj := map[string]any{
			"openapi": "3.0.3",
			"paths": map[string]any{
				"/things": map[string]any{
					"get": map[string]any{
						"operationId": "listThings",
						"summary":     hostileSummary,
					},
				},
			},
		}
		raw, err := json.Marshal(docObj)
		if err != nil {
			t.Fatalf("marshal fixture: %v", err)
		}
		m := decodeJSONMap(t, string(raw))
		if _, err := BuildOpenAPICLISpec(m, defaultCLIOptions(), "example.com/app/internal/client"); err == nil {
			t.Errorf("summary %q: buildOpenAPICLISpec accepted terminal-control bytes that printUsage would write verbatim to the operator's terminal", hostileSummary)
		}
	}

	// False-positive guard: printable summaries — including newlines and
	// the quote/backslash/backtick soup the sibling pin keeps ACCEPTED —
	// still build and stay quoted data in operations.go.
	printable := "sum`mary \" \\ \n end"
	docObj := map[string]any{
		"openapi": "3.0.3",
		"paths": map[string]any{
			"/things": map[string]any{
				"get": map[string]any{
					"operationId": "listThings",
					"summary":     printable,
				},
			},
		},
	}
	raw, _ := json.Marshal(docObj)
	spec, err := BuildOpenAPICLISpec(decodeJSONMap(t, string(raw)), defaultCLIOptions(), "example.com/app/internal/client")
	mustNoErr(t, err, "printable summary refused")
	ops := renderCLIOpsFile(spec)
	assertContains(t, ops, fmt.Sprintf("%q", printable))
}

// TestCLIRouteLiteralsEscapeTable: every route the entity CLI and the
// typed client emit is fed by cliEntity.Table, which the literal gate
// only clears of quote/backslash/control bytes — path-shaping bytes
// through url.PathEscape at the emitter: the per-entity wrapper base
// paths (list/get/create/update/patch/delete/batch bindings), and the
// shared verbs.go route construction (get/delete and mutation with-id,
// list, _batch), plus the typed client
// (generate_client.go List/Get/Create/Update/Patch/Delete/Batch*/Watch
// paths).
func joinAndParseCLIFiles(t *testing.T, files []GeneratedFile) string {
	t.Helper()
	var sb strings.Builder
	for _, f := range files {
		sb.WriteString(f.Content)
		if strings.HasSuffix(f.Name, ".go") {
			if _, err := parser.ParseFile(token.NewFileSet(), f.Name, f.Content, 0); err != nil {
				t.Fatalf("%s does not parse after the escape sweep: %v\n%s", f.Name, err, f.Content)
			}
		}
	}
	return sb.String()
}

func TestCLIRouteLiteralsEscapeTable(t *testing.T) {
	const table = "a b?c#d/e"
	escaped := url.PathEscape(table)
	decls := []framework.EntityDeclaration{{
		Name: "events", Table: table,
		Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}},
	}}
	spec, err := buildCLISpec(decls, defaultCLIOptions(), "example.com/app/entities/client")
	mustNoErr(t, err, "spec build")
	cliJoined := joinAndParseCLIFiles(t, RenderCLIFiles(spec))
	assertContains(t, cliJoined,
		`"/`+escaped+`",`,
		`segs[i] = url.PathEscape(args[i])`,
		`base+"/"+tail`,
		`path += "/" + tail`,
		`base+"/_batch"`,
		`path := base`,
	)
	assertNotContains(t, cliJoined, `"/`+table+`/"`, `"/`+table+`"`)

	clientSrc := renderClient(decls)
	assertContains(t, clientSrc, `"/`+escaped+`/"`)
	assertNotContains(t, clientSrc, `"/`+table+`/"`)

	plain := []framework.EntityDeclaration{{
		Name: "events", Table: "blog-posts",
		Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}},
	}}
	plainSpec, err := buildCLISpec(plain, defaultCLIOptions(), "example.com/app/entities/client")
	mustNoErr(t, err, "plain table refused")
	plainJoined := joinAndParseCLIFiles(t, RenderCLIFiles(plainSpec))
	if !strings.Contains(plainJoined, `"/blog-posts"`) {
		t.Errorf("plain dashed table no longer emitted verbatim")
	}
}

// TestGeneratedCLIChecksConfigDecode: the emitted config.go used to
// discard json.Unmarshal's error, so a corrupt ~/.config/<cli>/config.json
// silently degraded to the zero config — every call ran unauthenticated
// against the operator's assumption. The emitted code must check the
// error and refuse. Both CLI modes share renderCLIConfig.
func TestGeneratedCLIChecksConfigDecode(t *testing.T) {
	t.Parallel()
	spec, err := buildCLISpec(cliFixtureDecls(), defaultCLIOptions(), "example.com/app/entities/client")
	mustNoErr(t, err, "buildCLISpec")
	src := renderCLIConfig(spec)
	fset := token.NewFileSet()
	if _, err := parser.ParseFile(fset, "config.go", src, parser.AllErrors); err != nil {
		t.Fatalf("emitted config.go does not parse: %v\n%s", err, src)
	}
	assertNotContains(t, src, "_ = json.Unmarshal")
	assertContains(t, src, "if err := json.Unmarshal(data, &cfg); err != nil")
	// The refusal must be reachable: stderr message naming the file and
	// a non-zero exit, with the fmt import the branch needs.
	for _, want := range []string{`"fmt"`, "config file", "os.Exit(1)"} {
		assertContains(t, src, want)
	}
}
