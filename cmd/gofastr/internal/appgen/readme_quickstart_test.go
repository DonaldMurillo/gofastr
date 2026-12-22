package appgen

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

// The executable quickstart: write the tutorial's app spec, run the
// generate pipeline in-process, build the generated app against the
// working tree, boot it, and assert the three claims the tutorial's own
// curl block makes: the entity API answers, the screen renders, and the
// MCP tools are listed.
//
//gofastr:test-reads framework/docs/content/tutorial-app-spec.md
func TestReadmeQuickstartAppSpecRuns(t *testing.T) {
	clitest.VariantBuild(t, "framework/docs/content/tutorial-app-spec.md")
	baseURL, output := runTutorialApp(t, generateTutorialApp(t))
	// App spec apps mount entity JSON under /api by default (app.api_prefix),
	// leaving bare paths free for HTML screens.
	clitest.WaitForHTTP(t, baseURL+"/api/notes", output)
	resp, err := http.Get(baseURL + "/api/notes")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/notes = %d, want 200 (public: true)\n%s", resp.StatusCode, output.String())
	}

	// The server-rendered screen from the app spec's `screens:` half.
	screenResp, err := http.Get(baseURL + "/")
	if err != nil {
		t.Fatal(err)
	}
	screenBody, _ := io.ReadAll(screenResp.Body)
	screenResp.Body.Close()
	if screenResp.StatusCode != http.StatusOK || !strings.Contains(string(screenBody), "My Notes") {
		t.Fatalf("GET / = %d — want 200 with the generated screen (tutorial curls `grep \"My Notes\"`)\n%s", screenResp.StatusCode, output.String())
	}

	// The MCP tools the tutorial's third curl lists.
	listReq := `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`
	mcpResp, err := http.Post(baseURL+"/mcp", "application/json", strings.NewReader(listReq))
	if err != nil {
		t.Fatalf("POST /mcp tools/list: %v\n%s", err, output.String())
	}
	mcpBody, _ := io.ReadAll(mcpResp.Body)
	mcpResp.Body.Close()
	if !strings.Contains(string(mcpBody), "notes_list") {
		t.Fatalf("POST /mcp tools/list missing notes_list (got: %s)\n%s", mcpBody, output.String())
	}
}

// generateTutorialApp writes the app the tutorial's step 1 generates into a
// fresh module and returns its directory.
func generateTutorialApp(t *testing.T) (dir string) {
	t.Helper()
	yamlBlock, _, initBlock := clitest.ReadmeQuickstartBlocks(t)
	repoRoot := clitest.RepoRootDir(t)
	dir = t.TempDir()

	module := clitest.QuickstartModule(t, initBlock)
	goVersion, err := clitest.RepoGoVersion(repoRoot)
	if err != nil {
		t.Fatalf("repoGoVersion: %v", err)
	}
	goMod := "module " + module + "\n\ngo " + goVersion + "\n\nrequire github.com/DonaldMurillo/gofastr v0.0.0\n\nreplace github.com/DonaldMurillo/gofastr => " + repoRoot + "\n"
	clitest.WriteTestFile(t, filepath.Join(dir, "go.mod"), goMod)
	if err := clitest.CopyGoSum(repoRoot, dir); err != nil {
		t.Fatalf("copy go.sum: %v", err)
	}
	clitest.WriteTestFile(t, filepath.Join(dir, "gofastr.yml"), yamlBlock)

	bp, err := appspec.LoadAppSpec(filepath.Join(dir, "gofastr.yml"))
	if err != nil {
		t.Fatalf("README app spec failed to load: %v", err)
	}
	files, err := RenderAppSpecFiles(bp)
	if err != nil {
		t.Fatalf("README app spec failed to generate: %v", err)
	}
	for _, file := range files {
		full := filepath.Join(dir, file.Name)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		clitest.WriteTestFile(t, full, file.Content)
	}
	return dir
}

// runTutorialApp builds and starts the app in dir until the test ends.
func runTutorialApp(t *testing.T, dir string) (baseURL string, output *clitest.SyncBuffer) {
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
	cmd.Env = append(os.Environ(),
		"PORT="+addr,
		"DATABASE_URL=file:"+filepath.Join(dir, "readme-quickstart.db"),
	)
	// syncBuffer: os/exec copies the child's output from its own goroutines
	// until Wait returns, so reading a plain bytes.Buffer while the app runs
	// races the copier.
	output = &clitest.SyncBuffer{}
	cmd.Stdout = output
	cmd.Stderr = output
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatalf("start README quickstart app: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		_ = cmd.Wait()
	})
	return "http://" + addr, output
}

// TestTutorialOwnedStepsRun applies the tutorial's steps 2 and 3 to the
// generated files as written and checks what each step says the app then does.
//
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
	var created struct {
		Data struct{ ID, UserID string }
	}
	err := json.Unmarshal([]byte(body), &created)
	note := created.Data
	if err != nil || note.ID == "" || note.UserID == "" {
		t.Fatalf("the created note has no id or no stamped owner: %s (%v)", body, err)
	}
	resp, body = c.call(grace, http.MethodGet, "/api/notes/"+note.ID, "")
	c.want("another user's note", resp, body, http.StatusNotFound)
	resp, body = c.call(grace, http.MethodGet, "/api/notes", "")
	c.want("another user's list", resp, body, http.StatusOK)
	if strings.Contains(body, "Private note") {
		t.Fatalf("a second user's list holds the first user's note: %s", body)
	}
	resp, body = c.call(ada, http.MethodDelete, "/api/notes/"+note.ID, "")
	c.want("delete without notes:delete", resp, body, http.StatusForbidden)
}

// applyTutorialOwnedSteps makes the edits steps 2 and 3 tell the reader to make.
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
			t.Fatalf("entities/notes.go has no app.Entity call to replace:\n%s", src)
		}
		return src[:from] + entity + src[to+len("\n\t})"):]
	})
	editTestFile(t, filepath.Join(dir, "app.go"), func(src string) string {
		src = replaceOnce(t, src, "import (\n", "import (\n\t\"github.com/DonaldMurillo/gofastr/framework/access\"\n")
		const session = "fwApp.Use(auth.SessionMiddleware(authMgr))\n"
		return replaceOnce(t, src, session, session+policy+"\n")
	})
	clitest.WriteTestFile(t, filepath.Join(dir, "screen_about.go"), screen)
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
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	clitest.WriteTestFile(t, path, edit(string(src)))
}

func replaceOnce(t *testing.T, src, old, repl string) string {
	t.Helper()
	if n := strings.Count(src, old); n != 1 {
		t.Fatalf("generated file holds %q %d times, want once", old, n)
	}
	return strings.Replace(src, old, repl, 1)
}

// app-spec.md's endpoints example generates: its handler names a file the
// generator does not own.
//
//gofastr:test-reads framework/docs/content/app-spec.md
func TestAppSpecDocEndpointExampleRenders(t *testing.T) {
	doc, err := os.ReadFile(filepath.Join(clitest.RepoRootDir(t), "framework/docs/content/app-spec.md"))
	if err != nil {
		t.Fatal(err)
	}
	endpoints, err := clitest.FencedBlock(string(doc), "yaml", "name: publish_digest")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "gofastr.yml")
	clitest.WriteTestFile(t, path, "app:\n  name: Digests\n  module: example.com/digests\nentities:\n  - name: digests\n    crud: true\n    mcp: true\n    fields:\n      - name: title\n        type: string\n"+endpoints+"\n")
	bp, err := appspec.LoadAppSpec(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RenderAppSpecFiles(bp); err != nil {
		t.Fatal(err)
	}
}
