package generatecmd

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appgen"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/file"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

//gofastr:test-reads internal/analyzers/ cmd/vettool/

const cliWireFixtureYAML = `app:
  name: myapp
entities:
  - name: widgets
    crud: true
    fields:
      - name: title
        type: string
`

const cliValuesFixtureYAML = `app:
  name: myapp
entities:
  - name: widgets
    crud: true
    fields:
      - name: title
        type: string
      - name: meta
        type: json
`

const cliMutationFixtureYAML = `app:
  name: myapp
entities:
  - name: gadgets
    crud: true
    fields:
      - name: title
        type: string
        required: true
      - name: notes
        type: text
      - name: status
        type: enum
        values: [draft, shipped]
      - name: views
        type: int
      - name: rating
        type: float
      - name: price
        type: decimal
      - name: published
        type: bool
      - name: meta
        type: json
      - name: released_on
        type: date
      - name: sku
        type: string
        read_only: true
`

const bigInt = "9007199254740993"

func TestGenerateCLI_BuildsCleanly(t *testing.T) {
	dir := cliTempModule(t)
	appgen.RunGenerateCLI([]string{"--binary=myapp"})
	for _, f := range []string{"main.gen.go", "config.gen.go", "auth.gen.go", "output.gen.go", "custom.go", "posts.gen.go", "documents.gen.go"} {
		must(os.Stat(filepath.Join(dir, "cmd", "myapp", f)))(t)
	}
	buildCLIBin(t, dir, "./cmd/myapp", "myapp-bin")
}

func TestGenerateCLI_CustomSeamSurvives(t *testing.T) {
	dir := cliTempModule(t)
	appgen.RunGenerateCLI([]string{"--binary=myapp"})
	customPath := filepath.Join(dir, "cmd", "myapp", "custom.go")
	custom := `package main

import (
	"fmt"

	client "example.com/myapp/entities/client"
)

// sentinel: owned-by-dev
func customCommands() []command {
	return []command{
		{name: "hello", summary: "custom command", run: func(args []string) int { fmt.Println("hello from custom.go"); return 0 }},
		{name: "login", summary: "replaced login", run: func(args []string) int { fmt.Println("login from custom.go"); return 0 }},
	}
}

func configureClient(c *client.Client) {}
`
	writeFile(t, customPath, custom)
	appgen.RunGenerateCLI([]string{"--binary=myapp", "--force"})
	if readFileT(t, customPath) != custom {
		t.Fatal("--force overwrote custom.go")
	}
	bin := buildCLIBin(t, dir, "./cmd/myapp", "myapp-cli")
	for _, tc := range []struct{ arg, want string }{{"hello", "hello from custom.go"}, {"login", "login from custom.go"}} {
		if out, err := exec.Command(bin, tc.arg).CombinedOutput(); err != nil || !strings.Contains(string(out), tc.want) {
			t.Fatalf("%s: %v\n%s", tc.arg, err, out)
		}
	}
}

type liveCLIRun func(args ...string) (string, int)

type liveTokenServer struct {
	*httptest.Server
	tokens                    auth.APITokenStore
	plaintext, issuedID, saID string
}

func newLiveTokenServer(t *testing.T) *liveTokenServer {
	t.Helper()
	db := sqltest.OpenMemory(t)
	app := framework.NewApp(framework.WithDB(db), framework.WithoutDefaultMiddleware(), framework.WithAPIPrefix("/api"))
	app.Entity("posts", framework.EntityConfig{
		Table: "posts",
		Fields: []schema.Field{
			{Name: "title", Type: schema.String, Required: true},
			{Name: "views", Type: schema.Int},
			{Name: "published", Type: schema.Bool},
		},
	}.WithTimestamps(false))
	noErr(t, framework.AutoMigrate(db, app.Registry))
	ctx := context.Background()
	tokens := must(auth.NewSQLAPITokenStore(db))(t)
	accounts := must(auth.NewSQLServiceAccountStore(db))(t)
	sa := auth.NewServiceAccount("cli-e2e", []string{"admin"})
	noErr(t, accounts.Create(ctx, sa))
	plaintext, issued, err := auth.IssueToken(ctx, tokens, auth.TokenSpec{Name: "e2e", OwnerKind: "service", OwnerID: sa.ID, Scopes: []string{"posts:*"}})
	noErr(t, err)
	app.Use(auth.TokenMiddleware(nil, accounts, tokens))
	srv := httptest.NewServer(app.Router())
	t.Cleanup(srv.Close)
	return &liveTokenServer{Server: srv, tokens: tokens, plaintext: plaintext, issuedID: issued.ID, saID: sa.ID}
}

func checkLiveHelp(t *testing.T, run liveCLIRun) {
	t.Helper()
	for _, tc := range []struct {
		args []string
		code int
		want string
	}{
		{[]string{"--help"}, 0, "posts list"},
		{[]string{"posts"}, 0, "posts watch"},
		{[]string{"posts", "list", "--help"}, 0, "-views-gt"},
		{[]string{"login", "--help"}, 0, "with-token"},
		{[]string{"posts", "frobnicate"}, 2, "posts list"},
	} {
		if out, code := run(tc.args...); code != tc.code || !strings.Contains(out, tc.want) {
			t.Fatalf("%v exited %d (want %d): %s", tc.args, code, tc.code, out)
		}
	}
}

func checkLiveCRUD(t *testing.T, run liveCLIRun) string {
	t.Helper()
	out, code := run("posts", "create", "--title", "hello", "--views", "3")
	var created map[string]any
	if code != 0 || json.Unmarshal([]byte(out), &created) != nil || created["id"] == "" || created["title"] != "hello" {
		t.Fatalf("create = %d %s", code, out)
	}
	id, _ := created["id"].(string)
	if out, code = run("posts", "get", id); code != 0 || !strings.Contains(out, "hello") {
		t.Fatalf("get = %d %s", code, out)
	}
	out, code = run("posts", "patch", id, "--views", "0", "--published")
	var patched map[string]any
	if code != 0 || json.Unmarshal([]byte(out), &patched) != nil || patched["views"] != float64(0) || patched["published"] != true {
		t.Fatalf("patch = %d %s", code, out)
	}
	if out, code = run("posts", "update", id, "--json", `{"title":"edited"}`); code != 0 || !strings.Contains(out, "edited") {
		t.Fatalf("update = %d %s", code, out)
	}
	if out, code = run("posts", "list", "--title", "edited", "-o", "table"); code != 0 || !strings.Contains(out, "edited") || !strings.Contains(out, "title") {
		t.Fatalf("list = %d %s", code, out)
	}
	return id
}

func checkLiveBatch(t *testing.T, run liveCLIRun, srvURL string) {
	t.Helper()
	out, code := run("posts", "batch-create", "--json", `[{"title":"batch-row-1"},{"title":"batch-row-2"}]`)
	var batch struct {
		Committed bool `json:"committed"`
		Results   []struct {
			Data map[string]any `json:"data"`
		} `json:"results"`
	}
	if code != 0 || json.Unmarshal([]byte(out), &batch) != nil || !batch.Committed || len(batch.Results) != 2 {
		t.Fatalf("batch-create = %d %s", code, out)
	}
	bid1, _ := batch.Results[0].Data["id"].(string)
	bid2, _ := batch.Results[1].Data["id"].(string)
	if out, code = run("posts", "batch-delete", bid1, "--url", srvURL, bid2); code != 0 {
		t.Fatalf("batch-delete = %d %s", code, out)
	}
	if out, code = run("posts", "list", "-o", "table"); code != 0 || strings.Contains(out, "batch-row-") {
		t.Fatalf("batch-delete left rows: %d %s", code, out)
	}
	if out, code = run("posts", "batch-create", "--json", `[{"title":"ok"},{"views":1}]`); code != 1 || !strings.Contains(out, `"committed": false`) {
		t.Fatalf("rollback = %d %s", code, out)
	}
}

func checkLiveWatch(t *testing.T, bin string, env []string, run liveCLIRun) {
	t.Helper()
	wctx, wcancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer wcancel()
	watch := exec.CommandContext(wctx, bin, "posts", "watch")
	watch.Env = env
	var watchStderr bytes.Buffer
	watch.Stderr = &watchStderr
	stdout := must(watch.StdoutPipe())(t)
	noErr(t, watch.Start())
	lines := make(chan string, 1)
	go func() {
		if sc := bufio.NewScanner(stdout); sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()
	eventLine := awaitWatchEvent(wctx, lines, run)
	wcancel()
	watchErr := watch.Wait()
	if !strings.Contains(eventLine, "entity.created") {
		t.Fatalf("watch produced no created event: %q (%v, stderr: %s)", eventLine, watchErr, watchStderr.String())
	}
}

func awaitWatchEvent(wctx context.Context, lines <-chan string, run liveCLIRun) string {
	for range 100 {
		run("posts", "create", "--title", "sse")
		select {
		case l := <-lines:
			return l
		case <-time.After(500 * time.Millisecond):
		case <-wctx.Done():
			return ""
		}
	}
	return ""
}

func TestGenerateCLI_RoundTripLiveServer(t *testing.T) {
	dir := cliTempModule(t)
	appgen.RunGenerateCLI([]string{"--binary=myapp"})
	bin := buildCLIBin(t, dir, "./cmd/myapp", "myapp")
	srv, home := newLiveTokenServer(t), t.TempDir()
	env := append(os.Environ(), "HOME="+home, "XDG_CONFIG_HOME="+filepath.Join(home, ".config"), "MYAPP_URL="+srv.URL, "MYAPP_TOKEN="+srv.plaintext)
	run := func(args ...string) (string, int) { return runCLICode(t, bin, env, args...) }
	checkLiveHelp(t, run)
	id := checkLiveCRUD(t, run)
	checkLiveBatch(t, run, srv.URL)
	checkLiveWatch(t, bin, env, run)
	if out, code := run("posts", "delete", id); code != 0 {
		t.Fatalf("delete = %d: %s", code, out)
	}
	runWireCLI(t, bin, env, srv.plaintext+"\n", "login", "--url", srv.URL, "--with-token")
	noTokenEnv := append(os.Environ(), "HOME="+home, "XDG_CONFIG_HOME="+filepath.Join(home, ".config"), "MYAPP_URL="+srv.URL, "MYAPP_TOKEN=")
	runWireCLI(t, bin, noTokenEnv, "", "posts", "list")
	noErr(t, srv.tokens.Revoke(context.Background(), srv.issuedID, "service", srv.saID))
	if out, code := run("posts", "list"); code != 4 {
		t.Fatalf("revoked token exited %d (want 4): %s", code, out)
	}
}

func TestCLIRefusesUnknownOutputFormat(t *testing.T) {
	bin, env := buildFixtureCLI(t, cliMutationFixtureYAML)
	rec := newWireRecorder(t)
	env = append(env, "MYAPP_URL="+rec.URL)
	if out, code := runCLICode(t, bin, env, "gadgets", "list", "-o", "tabel"); code != 2 || !strings.Contains(out, "json|table") {
		t.Errorf("list -o tabel = %d:\n%s", code, out)
	}
	if _, _, hits := rec.last(); hits != 0 {
		t.Fatal("list -o tabel sent a request")
	}
	for _, format := range []string{"json", "table"} {
		if out, code := runCLICode(t, bin, env, "gadgets", "list", "-o", format); code != 0 {
			t.Errorf("list -o %s = %d:\n%s", format, code, out)
		}
	}
	appgen.RunGenerateCLI([]string{"--binary=myapp", "--verbs=list"})
	if out, err := exec.Command("go", "build", "-o", bin, "./cmd/myapp").CombinedOutput(); err != nil {
		t.Fatalf("build list-only CLI: %v\n%s", err, out)
	}
}

func TestCLIRefusesStrayArguments(t *testing.T) {
	bin, env := buildFixtureCLI(t, cliMutationFixtureYAML)
	rec := newWireRecorder(t)
	env = append(env, "MYAPP_URL="+rec.URL)
	for _, args := range [][]string{
		{"gadgets", "patch", "rec-1", "--published", "false", "--views", "3"},
		{"gadgets", "create", "--title", "x", "extra"},
		{"gadgets", "list", "--title", "x", "stray", "-o", "table"},
		{"gadgets", "get", "rec-1", "rec-2"},
		{"gadgets", "delete", "rec-1", "rec-2"},
		{"gadgets", "batch-create", "--json", "[]", "extra"},
		{"gadgets", "watch", "extra"},
	} {
		out, code := runCLICode(t, bin, env, args...)
		if code != 2 || !strings.Contains(out, "unexpected argument") {
			t.Errorf("%v = %d:\n%s", args, code, out)
		}
		if _, _, hits := rec.last(); hits != 0 {
			t.Fatalf("%v sent a request", args)
		}
	}
	if out, _ := runCLICode(t, bin, env, "gadgets", "patch", "rec-1", "--published", "false"); !strings.Contains(out, "--flag=false") {
		t.Errorf("stray bool missing --flag=false:\n%s", out)
	}
	if out, code := runCLICode(t, bin, env, "gadgets", "batch-delete", "--url", rec.URL, "a", "b"); code == 2 {
		t.Errorf("batch-delete trailing ids refused:\n%s", out)
	}
}

func TestCLIKeyedVerbHelpExitsZero(t *testing.T) {
	dir := endpointsApp(t)
	bin := buildCLIBin(t, dir, "./cmd/shop", "shop")
	home := t.TempDir()
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "XDG_CONFIG_HOME=" + filepath.Join(home, ".config")}
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"posts", "get", "--help"}, "-url"},
		{[]string{"posts", "delete", "-h"}, "-url"},
		{[]string{"posts", "update", "--help"}, "-views int"},
		{[]string{"posts", "patch", "--help"}, "-published"},
		{[]string{"posts", "patch", "--url", "http://127.0.0.1:9", "-help"}, "-views int"},
		{[]string{"posts", "feature-post", "--help"}, "-rank int"},
	} {
		if out, code := runCLICode(t, bin, env, c.args...); code != 0 || !strings.Contains(out, c.want) {
			t.Errorf("shop %v = %d (want 0 + %q):\n%s", c.args, code, c.want, out)
		}
	}
	if _, code := runCLICode(t, bin, env, "posts", "patch", "--views", "3"); code != 2 {
		t.Errorf("patch without id exited %d, want 2", code)
	}
}

const cliOriginProbe = `package main

import "testing"

func TestStoredTokenOrigin(t *testing.T) {
	for _, c := range []struct {
		stored, call string
		same         bool
	}{
		{"https://i.test", "https://I.TEST/", true},
		{"https://i.test", "https://i.test:443", true},
		{"https://i.test", "https://İ.test", false},
		{"https://İ.test", "https://İ.test", false},
		{"https://k.test", "https://K.test", false},
		{"http://[fe80::1%25eth0]:8080", "http://[FE80::1%25eth0]:8080", true},
		{"http://[fe80::1%25eth0]:8080", "http://[fe80::1%25ETH0]:8080", false},
		{"https://i.test", "http://i.test", false},
	} {
		if got := sameOrigin(c.call, c.stored); got != c.same {
			t.Errorf("sameOrigin(%q, %q) = %v, want %v", c.call, c.stored, got, c.same)
		}
	}
}
`

func TestCLIOriginRefusesUnicodeFold(t *testing.T) {
	dir := cliModuleFromYAML(t, cliWireFixtureYAML)
	appgen.RunGenerateCLI([]string{"--binary=myapp"})
	writeFile(t, filepath.Join(dir, "cmd", "myapp", "origin_test.go"), cliOriginProbe)
	cmd := exec.Command("go", "test", "-count=1", "-run", "^TestStoredTokenOrigin$", "./cmd/myapp")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestCLIUploadRefusals(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the generated CLI")
	}
	dir := cliModuleFromYAML(t, "app:\n  name: myapp\nentities:\n  - name: customers\n    crud: true\n    fields:\n      - name: name\n        type: string\n        required: true\n      - name: logo\n        type: image\n      - name: contract\n        type: file\n")
	appgen.RunGenerateCLI([]string{"--binary=myapp"})
	bin := buildCLIBin(t, dir, "./cmd/myapp", "myapp")
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { hits.Add(1); w.WriteHeader(http.StatusTeapot) }))
	defer srv.Close()
	big := filepath.Join(dir, "big.png")
	f := must(os.Create(big))(t)
	noErr(t, f.Truncate(file.MaxProcessFileSize+1))
	f.Close()
	home := t.TempDir()
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"stdin twice": {[]string{"--logo", "-", "--contract", "-"}, "both read stdin"},
		"too big":     {[]string{"--logo", big}, "over the server's limit of 32 MiB per file"},
		"missing":     {[]string{"--logo", filepath.Join(dir, "nope.png")}, "nope.png"},
	} {
		cmd := exec.Command(bin, append([]string{"customers", "create", "--name", "Acme"}, tc.args...)...)
		cmd.Env = append(os.Environ(), "HOME="+home, "XDG_CONFIG_HOME="+home, "MYAPP_URL="+srv.URL, "MYAPP_TOKEN=t")
		cmd.Stdin = strings.NewReader("PNG")
		if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), tc.want) {
			t.Errorf("%s: err=%v out=%q want=%q", name, err, out, tc.want)
		}
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("%d refused uploads reached server", n)
	}
}

func TestCLIVersionPrintsStampedValue(t *testing.T) {
	dir := endpointsApp(t)
	clitest.VariantBuild(t, "cmd/gofastr/internal/appgen/generate_cli.go", "cmd/gofastr/internal/generatecmd/generate_cli_e2e_test.go")
	for _, c := range []struct{ ldflags, want string }{
		{"", "shop dev (generated by gofastr)\n"},
		{"-X main.version=3.1.0", "shop 3.1.0 (generated by gofastr)\n"},
	} {
		bin := buildCLIBin(t, dir, "./cmd/shop", filepath.Join(t.TempDir(), "shop"), "-ldflags="+c.ldflags)
		if out, err := exec.Command(bin, "version").Output(); err != nil || string(out) != c.want {
			t.Errorf("ldflags %q: got %q (%v), want %q", c.ldflags, out, err, c.want)
		}
	}
}

var cliMutationCases = []struct {
	name string
	argv []string
}{
	{"create help", []string{"gadgets", "create", "--help"}},
	{"update help", []string{"gadgets", "update", "rec-9", "--help"}},
	{"patch help", []string{"gadgets", "patch", "rec-9", "--help"}},
	{"create all flag kinds", []string{"gadgets", "create", "--title", "hello", "--notes", "second", "--status", "draft", "--views", "3", "--rating", "4.5", "--price", "19.99", "--published", "--meta", `{"a":[1,2]}`, "--released-on", "2026-01-02"}},
	{"create explicit zeros", []string{"gadgets", "create", "--views", "0", "--rating", "0", "--published=false"}},
	{"update path-escapes id", []string{"gadgets", "update", "a/b?x", "--title", "edited"}},
	{"patch keeps explicit zero", []string{"gadgets", "patch", "rec-9", "--views", "0", "--published"}},
	{"update via --json", []string{"gadgets", "update", "rec-9", "--json", `{"title":"edited","meta":{"k":1}}`}},
	{"rejects --json plus field flags", []string{"gadgets", "create", "--title", "x", "--json", `{}`}},
	{"rejects empty create", []string{"gadgets", "create"}},
	{"rejects bad json field value", []string{"gadgets", "create", "--meta", "nope"}},
	{"update without id", []string{"gadgets", "update"}},
	{"rejects unknown flag", []string{"gadgets", "create", "--nope"}},
	{"read-only field not a mutation flag", []string{"gadgets", "create", "--sku", "S1"}},
	{"batch-delete without ids", []string{"gadgets", "batch-delete"}},
	{"batch-delete flag after id", []string{"gadgets", "batch-delete", "--url", "http://127.0.0.1:9", "rec-1", "--json"}},
}

func runMutationTranscriptCase(t *testing.T, bin string, env []string, argv []string) (stdout, stderr string, code int) {
	t.Helper()
	cmd := exec.Command(bin, argv...)
	cmd.Env = env
	var outB, errB bytes.Buffer
	cmd.Stdout, cmd.Stderr = &outB, &errB
	err := cmd.Run()
	if exitErr, ok := err.(*exec.ExitError); ok {
		code = exitErr.ExitCode()
	} else if err != nil {
		t.Fatalf("run %v: %v\nstdout: %s\nstderr: %s", argv, err, outB.String(), errB.String())
	}
	return strings.TrimRight(outB.String(), "\n"), strings.TrimRight(errB.String(), "\n"), code
}

func TestCLIMutationVerbBytesStable(t *testing.T) {
	goldenPath := must(filepath.Abs(filepath.Join("testdata", "cli_mutation_verbs.golden")))(t)
	dir := cliModuleFromYAML(t, cliMutationFixtureYAML)
	appgen.RunGenerateCLI([]string{"--binary=myapp"})
	bin := buildCLIBin(t, dir, "./cmd/myapp", "myapp")
	var mu sync.Mutex
	var request string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		request = r.Method + " " + r.RequestURI + "\n" + strings.TrimRight(string(body), "\n")
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"data":{"id":"rec-1","title":"echo"}}`)
	}))
	defer srv.Close()
	home := t.TempDir()
	env := append(os.Environ(), "HOME="+home, "XDG_CONFIG_HOME="+filepath.Join(home, ".config"), "MYAPP_URL="+srv.URL, "MYAPP_TOKEN=tok")
	var transcript strings.Builder
	for _, tc := range cliMutationCases {
		mu.Lock()
		request = ""
		mu.Unlock()
		out, errOut, code := runMutationTranscriptCase(t, bin, env, tc.argv)
		mu.Lock()
		req := request
		mu.Unlock()
		if req == "" {
			req = "(no request)"
		}
		fmt.Fprintf(&transcript, "== %s: %s (exit %d)\n-- request\n%s\n-- stdout\n%s\n-- stderr\n%s\n\n",
			tc.name, strings.Join(tc.argv, " "), code, req, out, errOut)
	}
	got := transcript.String()
	if os.Getenv("GOFASTR_UPDATE_GOLDEN") != "" {
		noErr(t, os.MkdirAll(filepath.Dir(goldenPath), 0o755))
		noErr(t, os.WriteFile(goldenPath, []byte(got), 0o644))
		return
	}
	if want := readFileT(t, goldenPath); got != want {
		t.Fatalf("mutation-verb behaviour drifted:\n--- got ---\n%s--- want ---\n%s", got, want)
	}
}

type valuesServer struct {
	*httptest.Server
	mu   sync.Mutex
	body string
}

func newValuesServer(t *testing.T) *valuesServer {
	s := &valuesServer{}
	row := `{"id":"w1","title":"\u001b[2Jforged\u009b31m\u202eflipped\u200b\u007f","meta":{"n":` + bigInt + `}}`
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.body = string(b)
		s.mu.Unlock()
		if strings.HasPrefix(r.URL.Path, "/fail") {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte("\x1b[2Jbad request"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/widgets") {
			_, _ = w.Write([]byte(`{"data":[` + row + `],"page":1,"perPage":20,"total":1,"totalPages":1,"cursor":"c\u001b[2J"}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":` + row + `}`))
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *valuesServer) last() string { s.mu.Lock(); defer s.mu.Unlock(); return s.body }

func runValuesCLI(bin string, env []string, args ...string) string {
	cmd := exec.Command(bin, args...)
	cmd.Env = env
	out, _ := cmd.CombinedOutput()
	return string(out)
}

func newStaticJSONServer(t *testing.T, body string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func cliTable(t *testing.T, bin string, env []string, body string, args ...string) []string {
	t.Helper()
	url := newStaticJSONServer(t, body)
	out, code := runCLICode(t, bin, env, append([]string{"widgets", "list", "--url", url, "-o", "table"}, args...)...)
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if code != 0 || len(lines) < 2 {
		t.Fatalf("list -o table %v exited %d:\n%s", args, code, out)
	}
	return lines
}

func TestCLIKeepsBigIntegers(t *testing.T) {
	bin, env := buildFixtureCLI(t, cliValuesFixtureYAML)
	srv := newValuesServer(t)
	runValuesCLI(bin, env, "widgets", "create", "--url", srv.URL, "--json", `{"meta":{"n":`+bigInt+`}}`)
	if got := srv.last(); !strings.Contains(got, bigInt) {
		t.Errorf("--json sent %s", got)
	}
	runValuesCLI(bin, env, "widgets", "create", "--url", srv.URL, "--meta", `{"n":`+bigInt+`}`)
	if got := srv.last(); !strings.Contains(got, bigInt) {
		t.Errorf("--meta sent %s", got)
	}
	if out := runValuesCLI(bin, env, "widgets", "get", "w1", "--url", srv.URL); !strings.Contains(out, bigInt) {
		t.Errorf("get printed %s", out)
	}
}

func TestCLINamesAnOversizedResponse(t *testing.T) {
	bin, env := buildFixtureCLI(t, cliValuesFixtureYAML)
	url := newStaticJSONServer(t, `{"data":[{"id":"w1","title":"`+strings.Repeat("y", 2<<20)+`"}]}`)
	if out, code := runCLICode(t, bin, env, "widgets", "list", "--url", url); code != 1 || !strings.Contains(out, "exceeds 1048576 bytes") {
		t.Errorf("oversized list = %d:\n%.300s", code, out)
	}
}

func TestCLIListPrintsTheServerEnvelope(t *testing.T) {
	bin, env := buildFixtureCLI(t, cliValuesFixtureYAML)
	url := newStaticJSONServer(t, `{"data":[{"id":"w1","meta":{"n":`+bigInt+`}}],"cursor":"c2","hasMore":true,"extra":{"k":1}}`)
	out := runValuesCLI(bin, env, "widgets", "list", "--url", url, "--cursor", "")
	for _, absent := range []string{`"total"`, `"page"`, `"totalPages"`, `"perPage"`} {
		if strings.Contains(out, absent) {
			t.Errorf("list printed absent %s", absent)
		}
	}
	for _, want := range []string{`"extra"`, `"cursor": "c2"`, bigInt} {
		if !strings.Contains(out, want) {
			t.Errorf("list lacks %s", want)
		}
	}
	if out := runValuesCLI(bin, env, "widgets", "list", "--url", url, "-o", "table"); !strings.Contains(out, "1 rows, next cursor: c2") {
		t.Errorf("table lost cursor line:\n%s", out)
	}
}

func TestCLITableCellsReadAsJSON(t *testing.T) {
	bin, env := buildFixtureCLI(t, cliValuesFixtureYAML)
	url := newStaticJSONServer(t, `{"data":[{"id":"w1","title":"line1\nline2\tend","meta":{"a":[1,2],"s":"<b>"}},{"id":"w2","title":"x","meta":[`+bigInt+`,true]}],"page":1,"perPage":20,"total":2,"totalPages":1}`)
	out := runValuesCLI(bin, env, "widgets", "list", "--url", url, "-o", "table")
	for _, want := range []string{`{"a":[1,2],"s":"<b>"}`, "line1 line2 end", `[` + bigInt + `,true]`} {
		if !strings.Contains(out, want) {
			t.Errorf("table lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "map[") || len(strings.Split(strings.TrimSpace(out), "\n")) != 4 {
		t.Errorf("unexpected table:\n%s", out)
	}
}

func TestCLITableFooterFollowsThePageKind(t *testing.T) {
	bin, env := buildFixtureCLI(t, cliValuesFixtureYAML)
	for name, tc := range map[string]struct{ body, want string }{
		"last cursor page":  {`{"data":[{"id":"w1","title":"x"}],"cursor":"","hasMore":false}`, "1 rows, last page"},
		"empty cursor page": {`{"data":[],"cursor":"","hasMore":false}`, "0 rows, last page"},
		"numbered page":     {`{"data":[{"id":"w1","title":"x"}],"page":2,"perPage":1,"total":2,"totalPages":2}`, "page 2/2, 2 total"},
		"empty list":        {`{"data":[],"page":1,"perPage":20,"total":0,"totalPages":0}`, "page 1/0, 0 total"},
	} {
		lines := cliTable(t, bin, env, tc.body)
		if got := lines[len(lines)-1]; got != tc.want {
			t.Errorf("%s: got %q, want %q", name, got, tc.want)
		}
	}
}

func TestCLITableShowsTheFieldsAskedFor(t *testing.T) {
	bin, env := buildFixtureCLI(t, cliValuesFixtureYAML)
	row := `{"data":[{"id":"w1","title":"x","createdAt":"2026-01-02"}],"page":1,"perPage":20,"total":1,"totalPages":1}`
	for _, tc := range []struct{ fields, body, header, cells string }{
		{"title,created_at", row, "id title created_at", "w1 x 2026-01-02"},
		{"title,createdAt,title", row, "id title createdAt", "w1 x 2026-01-02"},
		{"title", `{"data":[{"id":"w1","title":null}],"page":1,"perPage":20,"total":1,"totalPages":1}`, "id title", "w1"},
		{"title", `{"data":[],"page":1,"perPage":20,"total":0,"totalPages":0}`, "title", "page 1/0, 0 total"},
		{"", `{"data":[{"id":"w1","title":"x"}],"page":1,"perPage":20,"total":1,"totalPages":1}`, "id title meta", "w1 x"},
	} {
		lines := cliTable(t, bin, env, tc.body, "--fields", tc.fields)
		if h, c := strings.Join(strings.Fields(lines[0]), " "), strings.Join(strings.Fields(lines[1]), " "); h != tc.header || c != tc.cells {
			t.Errorf("--fields %q = (%q, %q), want (%q, %q)", tc.fields, h, c, tc.header, tc.cells)
		}
	}
}

func TestCLITableStripsControlBytes(t *testing.T) {
	bin, env := buildFixtureCLI(t, cliValuesFixtureYAML)
	srv := newValuesServer(t)
	out := runValuesCLI(bin, env, "widgets", "list", "--url", srv.URL, "-o", "table")
	if !strings.Contains(out, "forged") {
		t.Fatalf("table lost title:\n%q", out)
	}
	for _, r := range out {
		if r != '\n' && r != '\t' && textsafe.IsUnsafe(r) {
			t.Errorf("table carries %U live", r)
			break
		}
	}
	if out = runValuesCLI(bin, env, "widgets", "list", "--url", srv.URL+"/fail"); !strings.Contains(out, "bad request") || strings.Contains(out, "\x1b") {
		t.Errorf("error output = %q", out)
	}
}

func TestCLIRefusesSchemelessServerURL(t *testing.T) {
	bin, env := buildFixtureCLI(t, cliWireFixtureYAML)
	for _, bad := range []string{"127.0.0.1:8080", "app.example.com", "ftp://app.example.com", "https://"} {
		cmd := exec.Command(bin, "login", "--url", bad, "--with-token")
		cmd.Env, cmd.Stdin = env, strings.NewReader("gfsk_x\n")
		if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "http(s)") {
			t.Errorf("login --url %s: %v\n%s", bad, err, out)
		}
		if out, code := runCLICode(t, bin, append(env, "MYAPP_URL="+bad, "MYAPP_TOKEN=t"), "widgets", "list"); code != 2 || !strings.Contains(out, "http(s)") {
			t.Errorf("MYAPP_URL=%s: %d\n%s", bad, code, out)
		}
	}
	rec := newWireRecorder(t)
	runWireCLI(t, bin, env, "gfsk_x\n", "login", "--url", strings.Replace(rec.URL, "http://", "HTTP://", 1)+"/", "--with-token")
	if out := runWireCLI(t, bin, env, "", "widgets", "list"); !strings.Contains(out, `"data"`) {
		t.Errorf("list after login: %s", out)
	}
	if auth, _, _ := rec.last(); auth != "Bearer gfsk_x" {
		t.Errorf("stored token did not reach origin: %q", auth)
	}
}

func fixtureConfigDir(env []string) string {
	key, sub := "XDG_CONFIG_HOME=", "myapp"
	switch runtime.GOOS {
	case "darwin":
		key, sub = "HOME=", filepath.Join("Library", "Application Support", "myapp")
	case "windows":
		key, sub = "APPDATA=", "myapp"
	}
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, key); ok {
			return filepath.Join(v, sub)
		}
	}
	return ""
}

func TestCLILoginReplacesCorruptConfig(t *testing.T) {
	bin, env := buildFixtureCLI(t, cliWireFixtureYAML)
	cfgDir := fixtureConfigDir(env)
	cfgPath := filepath.Join(cfgDir, "config.json")
	corrupt := func() {
		t.Helper()
		noErr(t, os.MkdirAll(cfgDir, 0o700))
		writeFile(t, cfgPath, `{"url":"http://a.test","token":"gfsk_old"`)
	}
	rec := newWireRecorder(t)
	corrupt()
	runWireCLI(t, bin, env, "gfsk_new\n", "login", "--url", rec.URL, "--with-token")
	runWireCLI(t, bin, env, "", "widgets", "list")
	if auth, _, _ := rec.last(); auth != "Bearer gfsk_new" {
		t.Errorf("got %q", auth)
	}
	corrupt()
	cmd := exec.Command(bin, "login", "--with-token")
	cmd.Env, cmd.Stdin = env, strings.NewReader("gfsk_new\n")
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "corrupt") {
		t.Errorf("login without --url: %v\n%s", err, out)
	}
	corrupt()
	runWireCLI(t, bin, env, "", "logout")
	if strings.Contains(readFileT(t, cfgPath), "gfsk_old") {
		t.Error("logout left token in config")
	}
}

func TestCLITokenOnlyToItsOrigin(t *testing.T) {
	bin, env := buildFixtureCLI(t, cliWireFixtureYAML)
	prod, other := newWireRecorder(t), newWireRecorder(t)
	runWireCLI(t, bin, env, "tok-prod\n", "login", "--url", prod.URL, "--with-token")
	if out := runWireCLI(t, bin, env, "", "widgets", "list", "--url", other.URL); !strings.Contains(out, "not sending the stored token") {
		t.Errorf("no withheld-token note:\n%s", out)
	}
	if auth, _, hits := other.last(); hits != 1 || auth != "" {
		t.Errorf("other origin got %q (hits %d)", auth, hits)
	}
	runWireCLI(t, bin, append(env, "MYAPP_URL="+other.URL), "", "widgets", "list")
	if auth, _, _ := other.last(); auth != "" {
		t.Errorf("$MYAPP_URL sent %q", auth)
	}
	runWireCLI(t, bin, env, "", "widgets", "list", "--url", prod.URL+"/")
	if auth, _, _ := prod.last(); auth != "Bearer tok-prod" {
		t.Errorf("same origin got %q", auth)
	}
	runWireCLI(t, bin, env, "", "widgets", "list")
	if auth, _, _ := prod.last(); auth != "Bearer tok-prod" {
		t.Errorf("stored URL got %q", auth)
	}
	runWireCLI(t, bin, append(env, "MYAPP_TOKEN=tok-env"), "", "widgets", "list", "--url", other.URL)
	if auth, _, _ := other.last(); auth != "Bearer tok-env" {
		t.Errorf("$MYAPP_TOKEN got %q", auth)
	}
}

func TestCLIEmptyCursorStartsKeyset(t *testing.T) {
	bin, env := buildFixtureCLI(t, cliWireFixtureYAML)
	srv := newWireRecorder(t)
	env = append(env, "MYAPP_URL="+srv.URL)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"widgets", "list", "--cursor", ""}, "cursor="},
		{[]string{"widgets", "list"}, ""},
		{[]string{"widgets", "list", "--cursor", "abc"}, "cursor=abc"},
	} {
		runWireCLI(t, bin, env, "", tc.args...)
		if _, query, _ := srv.last(); query != tc.want {
			t.Errorf("%v sent %q, want %q", tc.args, query, tc.want)
		}
	}
}

func runVetOffline(t *testing.T, dir, vettool, pkg, label string) {
	t.Helper()
	vet := exec.Command("go", "vet", "-vettool="+vettool, pkg)
	vet.Dir = dir
	vet.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOPROXY=off")
	out, err := vet.CombinedOutput()
	if err == nil {
		return
	}
	text := string(out)
	for _, marker := range []string{"cannot find module", "finding module for package", "dial tcp", "module lookup disabled"} {
		if strings.Contains(text, marker) {
			t.Skipf("generated module could not be built offline: %s", text)
		}
	}
	t.Errorf("GATE: %s (%s) failed repo vettool:\n%s", label, pkg, text)
}

func cliGateOptions() appgen.CliOptions {
	opts := defaultCLIOptions()
	opts.FromOpenAPI = "spec.json"
	return opts
}

func assertHostileSummaryRejected(t *testing.T) {
	t.Helper()
	hostile := "list things\x1b]0;pwned\x07\r  EVIL"
	spec, err := appgen.BuildOpenAPICLISpec(clitest.CliGateSpecDoc(hostile), cliGateOptions(), "example.com/app/cli/internal/client")
	if err != nil {
		return
	}
	for _, f := range appgen.RenderCLIFiles(spec) {
		if strings.Contains(f.Content, "pwned") || strings.Contains(f.Content, "EVIL") {
			t.Errorf("SECURITY: [cli-summary-c0] %s carries hostile summary live", f.Name)
		}
	}
}

func TestGeneratedCLIPassesRepoVettool(t *testing.T) {
	assertHostileSummaryRejected(t)
	spec := must(appgen.BuildOpenAPICLISpec(clitest.CliGateSpecDoc("list things for the demo"), cliGateOptions(), "example.com/app/cli/internal/client"))(t)
	files := appgen.RenderCLIFiles(spec)
	selfClient := false
	for _, f := range files {
		if f.Name == "internal/client/client.gen.go" {
			selfClient = true
		}
	}
	if !selfClient {
		t.Fatal("generated CLI lost internal/client/client.gen.go")
	}
	must(appgen.FileSetFromGeneratedFiles(files, "cli"))(t)
	repoRoot := must(filepath.Abs(filepath.Join("..", "..", "..", "..")))(t)
	goVersion := must(clitest.RepoGoVersion(repoRoot))(t)
	dir := t.TempDir()
	clitest.WriteTestFile(t, filepath.Join(dir, "go.mod"),
		"module example.com/app\n\ngo "+goVersion+"\n\nrequire github.com/DonaldMurillo/gofastr v0.0.0\n\nreplace github.com/DonaldMurillo/gofastr => "+repoRoot+"\n")
	for _, f := range files {
		full := filepath.Join(dir, "cli", f.Name)
		noErr(t, os.MkdirAll(filepath.Dir(full), 0o755))
		writeFile(t, full, f.Content)
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skipf("no go toolchain: %v", err)
	}
	vettool := must(clitest.RepoVettool())(t)
	runVetOffline(t, dir, vettool, "./...", "openapi generated CLI")
	entDir := cliModuleFromYAML(t, cliMutationFixtureYAML)
	appgen.RunGenerateCLI([]string{"--binary=myapp"})
	appgen.RunGenerateCLI([]string{"--binary=mymut", "--out=cmd/mymut", "--verbs=create,update,patch"})
	for _, pkg := range []string{"./cmd/myapp", "./cmd/mymut"} {
		runVetOffline(t, entDir, vettool, pkg, "entity-path generated CLI")
	}
}
