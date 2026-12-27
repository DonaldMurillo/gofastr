package main

//gofastr:test-reads /cmd/gofastr/
//gofastr:test-reads examples/meridian/cmd/ examples/meridian/entities/ /examples/meridian/gofastr.settings.yml

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/codegen"
	"github.com/DonaldMurillo/gofastr/examples/meridian/entities/client"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/DonaldMurillo/gofastr/internal/scratchdir"
	"github.com/DonaldMurillo/gofastr/internal/testinputs"
)

const (
	scratchName = "meridian"
	realModule  = "github.com/DonaldMurillo/gofastr/examples/meridian"
)

func normalizeModule(name, s, scratchModule string) string {
	s = strings.ReplaceAll(s, scratchModule, realModule)
	if m, body, ok := codegen.ReadMarker(name, s); ok {
		if restamped, err := codegen.Stamp(name, body, m); err == nil {
			return restamped
		}
	}
	return s
}

func scratchWithAppSpec(t *testing.T) (dir, scratchModule string) {
	t.Helper()
	dir, scratchModule = scratchdir.Package(t, scratchName)
	src, err := os.ReadFile("gofastr.yml")
	if err != nil {
		t.Fatalf("read gofastr.yml: %v", err)
	}
	moduleLine := "module: " + realModule
	if !strings.Contains(string(src), moduleLine) {
		t.Fatalf("gofastr.yml no longer declares %q", moduleLine)
	}
	if err := os.WriteFile(filepath.Join(dir, "gofastr.yml"), []byte(strings.Replace(string(src), moduleLine, "module: "+scratchModule, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir, scratchModule
}

func runGenerator(t *testing.T, dir string, args ...string) {
	t.Helper()
	testinputs.Command(t, "github.com/DonaldMurillo/gofastr/cmd/gofastr")
	gen := exec.Command("go", append([]string{"run", "github.com/DonaldMurillo/gofastr/cmd/gofastr"}, args...)...)
	gen.Dir = dir
	if out, err := gen.CombinedOutput(); err != nil {
		t.Fatalf("gofastr %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

func TestAppSpecStillGenerates(t *testing.T) {
	if testing.Short() {
		t.Skip("runs generator and compiles output")
	}
	dir, _ := scratchWithAppSpec(t)
	runGenerator(t, dir, "generate", "app", "gofastr.yml")
	for _, args := range [][]string{
		{"build", "-o", filepath.Join(t.TempDir(), "meridian-from-app-spec"), "."},
		{"build", "./entities/..."},
	} {
		cmd := exec.Command("go", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go %s failed:\n%s", strings.Join(args, " "), out)
		}
	}
}

func compareGeneratedForward(t *testing.T, generated, committed, scratchModule string) int {
	t.Helper()
	checked := 0
	err := filepath.Walk(generated, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || !strings.HasSuffix(path, ".go") {
			return err
		}
		rel, _ := filepath.Rel(generated, path)
		if rel == "custom.go" {
			return nil
		}
		gotBytes, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		wantBytes, err := os.ReadFile(filepath.Join(committed, rel))
		if os.IsNotExist(err) {
			t.Errorf("generator emits %s not committed under %s", rel, committed)
			return nil
		}
		if err != nil {
			return err
		}
		checked++
		if normalizeModule(rel, string(gotBytes), scratchModule) != string(wantBytes) {
			t.Errorf("%s is stale compared to generator output", filepath.Join(committed, rel))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk generated %s: %v", generated, err)
	}
	return checked
}

func compareGeneratedReverse(t *testing.T, generated, committed string) {
	t.Helper()
	err := filepath.Walk(committed, func(committedPath string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || !strings.HasSuffix(committedPath, ".go") {
			return err
		}
		rel, _ := filepath.Rel(committed, committedPath)
		if rel != "custom.go" {
			if _, statErr := os.Stat(filepath.Join(generated, rel)); statErr != nil {
				t.Errorf("%s is committed but generator no longer emits it", committedPath)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk committed %s: %v", committed, err)
	}
}

func compareGeneratedTree(t *testing.T, generated, committed, scratchModule string) int {
	t.Helper()
	checked := compareGeneratedForward(t, generated, committed, scratchModule)
	compareGeneratedReverse(t, generated, committed)
	return checked
}

func TestGeneratedTreesMatchGenerator(t *testing.T) {
	if testing.Short() {
		t.Skip("runs generator")
	}
	dir, scratchModule := scratchWithAppSpec(t)
	runGenerator(t, dir, "generate", "app", "gofastr.yml")
	settings, err := os.ReadFile("gofastr.settings.yml")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "gofastr.settings.yml"), settings, 0o644); err != nil {
		t.Fatal(err)
	}
	runGenerator(t, dir, "generate")
	checked := compareGeneratedTree(t, filepath.Join(dir, "entities"), "entities", scratchModule) +
		compareGeneratedTree(t, filepath.Join(dir, "cmd", "meridian"), filepath.Join("cmd", "meridian"), scratchModule)
	if checked == 0 {
		t.Fatal("compared no generated files")
	}
}

func fetchStoredFile(t *testing.T, session *http.Client, base, key string) []byte {
	t.Helper()
	if key == "" {
		t.Fatal("customer came back with no logo")
	}
	resp, err := session.Get(base + filesURL + key)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s = %d: %s", key, resp.StatusCode, body)
	}
	return body
}

func runMeridianCLIUpload(t *testing.T, meridian, dir, base, token string, stdin io.Reader, args ...string) map[string]any {
	t.Helper()
	cmd := exec.Command(meridian, args...)
	cmd.Env = append(os.Environ(), "HOME="+dir, "XDG_CONFIG_HOME="+dir, "MERIDIAN_URL="+base, "MERIDIAN_TOKEN="+token)
	cmd.Stdin = stdin
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("meridian %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
	}
	var row map[string]any
	if err := json.Unmarshal(out, &row); err != nil {
		t.Fatalf("meridian output: %v\n%s", err, out)
	}
	return row
}

func checkUploadGo(t *testing.T, session *http.Client, base, token string, logo []byte) {
	t.Helper()
	c := client.NewClient(base+"/api", nil)
	c.Token = token
	ctx := context.Background()
	created, err := c.CreateCustomersWithFiles(ctx, client.CustomersInput{Name: "Go Upload", Email: "go-upload@example.com"},
		client.CustomersFiles{Logo: &client.FilePart{Name: "acme.png", Body: bytes.NewReader(logo)}})
	if err != nil || created.Name != "Go Upload" || created.Logo == nil || !bytes.Equal(fetchStoredFile(t, session, base, *created.Logo), logo) {
		t.Fatalf("create stored %+v (%v)", created, err)
	}
	other := uploadPNGColor(t, color.RGBA{B: 255, A: 255})
	patched, err := c.PatchCustomersWithFiles(ctx, created.ID, client.CustomersPatch{Company: new("Acme")},
		client.CustomersFiles{Logo: &client.FilePart{Name: "acme-blue.png", Body: bytes.NewReader(other)}})
	if err != nil || patched.Name != "Go Upload" || patched.Company == nil || *patched.Company != "Acme" || patched.Logo == nil || !bytes.Equal(fetchStoredFile(t, session, base, *patched.Logo), other) {
		t.Fatalf("patch stored %+v (%v)", patched, err)
	}
}

func checkUploadCLI(t *testing.T, session *http.Client, meridian, base, token string, logo []byte) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "acme.png")
	if err := os.WriteFile(path, logo, 0o600); err != nil {
		t.Fatal(err)
	}
	row := runMeridianCLIUpload(t, meridian, dir, base, token, nil, "customers", "create", "--name", "CLI Upload", "--email", "cli-upload@example.com", "--logo", path)
	if key, _ := row["logo"].(string); !bytes.Equal(fetchStoredFile(t, session, base, key), logo) {
		t.Fatalf("create from path stored %v", row)
	}
	id, _ := row["id"].(string)
	other := uploadPNGColor(t, color.RGBA{G: 255, A: 255})
	row = runMeridianCLIUpload(t, meridian, dir, base, token, bytes.NewReader(other), "customers", "patch", id, "--logo", "-")
	if key, _ := row["logo"].(string); row["name"] != "CLI Upload" || !bytes.Equal(fetchStoredFile(t, session, base, key), other) {
		t.Fatalf("patch from stdin stored %v", row)
	}
}

func checkUploadJS(t *testing.T, session *http.Client, base, token string, logo []byte) {
	t.Helper()
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))
	scenario := `(async () => {
  const { Client } = await import('/docs/api/sdk/client.js');
  const api = new Client({ baseURL: location.origin + '/api', token: ` + jsString(token) + ` });
  const bytes = Uint8Array.from(atob(` + jsString(base64.StdEncoding.EncodeToString(logo)) + `), (c) => c.charCodeAt(0));
  const created = await api.customers.create({ name: 'JS Upload', email: 'js-upload@example.com', logo: new File([bytes], 'acme.png', { type: 'image/png' }) });
  window.__result = { name: created.name, logo: created.logo };
})().catch((e) => { window.__result = { fatal: String((e && e.stack) || e) }; }); true`
	var result map[string]any
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/docs/api"),
		chromedp.WaitReady(chromedp.CSS("body")),
		chromedp.Evaluate[chromedp.Void](scenario),
		chromedptest.PollInto(`window.__result`, &result, chromedp.WithPollingTimeout(30*time.Second)),
	); err != nil {
		t.Fatalf("browser: %v", err)
	}
	if fatal, ok := result["fatal"]; ok {
		t.Fatalf("browser scenario failed: %v", fatal)
	}
	if key, _ := result["logo"].(string); result["name"] != "JS Upload" || !bytes.Equal(fetchStoredFile(t, session, base, key), logo) {
		t.Fatalf("create stored %v", result)
	}
}

func TestUploadRoundTrip(t *testing.T) {
	if testing.Short() {
		t.Skip("builds + boots the binary")
	}
	bin := t.TempDir()
	gofastr, meridian := filepath.Join(bin, "gofastr"), filepath.Join(bin, "meridian")
	for out, pkg := range map[string]string{gofastr: "../../cmd/gofastr", meridian: "./cmd/meridian"} {
		build := exec.Command("go", "build", "-o", out, pkg)
		build.Stderr = os.Stderr
		if err := build.Run(); err != nil {
			t.Fatalf("build %s: %v", pkg, err)
		}
	}
	base := e2eBootAppIn(t, func(dir string) {
		if err := os.CopyFS(filepath.Join(dir, "entities"), os.DirFS("entities")); err != nil {
			t.Fatal(err)
		}
		gen := exec.Command(gofastr, "generate", "sdk", "--target", "js", "--name", "meridian", "--out", "gen/sdk")
		gen.Dir = dir
		if out, err := gen.CombinedOutput(); err != nil {
			t.Fatalf("generate sdk: %v\n%s", err, out)
		}
	})
	session, token := uploadSession(t, base)
	logo := uploadPNG(t)
	t.Run("go", func(t *testing.T) { checkUploadGo(t, session, base, token, logo) })
	t.Run("cli", func(t *testing.T) { checkUploadCLI(t, session, meridian, base, token, logo) })
	t.Run("js", func(t *testing.T) { checkUploadJS(t, session, base, token, logo) })
}

func uploadSession(t *testing.T, base string) (*http.Client, string) {
	t.Helper()
	jar, _ := cookiejar.New(nil)
	session := &http.Client{Jar: jar}
	resp, err := session.PostForm(base+"/auth/login", url.Values{"email": {"admin@meridian.dev"}, "password": {os.Getenv("ADMIN_SEED_PASSWORD")}})
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	resp.Body.Close()
	code, body := e2eDo(t, session, "POST", base+"/auth/tokens", `{"name":"upload-e2e","scopes":["customers:*"]}`)
	var minted struct {
		Token string `json:"token"`
	}
	if code < 200 || code >= 300 || json.Unmarshal([]byte(body), &minted) != nil || minted.Token == "" {
		t.Fatalf("mint token = %d: %s", code, body)
	}
	return session, minted.Token
}

func uploadPNG(t *testing.T) []byte { return uploadPNGColor(t, color.RGBA{R: 255, A: 255}) }

func uploadPNGColor(t *testing.T, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	for x := range 4 {
		for y := range 4 {
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func jsString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
