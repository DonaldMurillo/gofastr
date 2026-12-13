package appgen

// ownedJoinProbe joins the generated app's e2e package; TestUnionApp
// writes it into the union app, whose enrollments join students and
// courses and belong to the user who created them, keyed on the owner
// and the two foreign keys. Two users sign up; the first enrolls a
// student whose code holds a "/" and reads the record in Spanish at one
// segment per key column, the second cannot see it at all, and enrolls
// the same student in the same course as a row of their own: a key that
// left the owner out answered them 409 for a row they cannot see.
const ownedJoinProbe = `package main

import (
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"
)

func TestOwnedJoinRecord(t *testing.T) {
	t.Setenv("ADMIN_SEED_PASSWORD", "roster-pw-123")
	dir := t.TempDir()
	bin := filepath.Join(dir, "app")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	addr := e2eFreeAddr(t)
	srv := exec.Command(bin)
	srv.Dir = dir
	srv.Env = append(os.Environ(), "PORT="+addr, "DATABASE_URL=file:"+filepath.Join(dir, "e2e.db"))
	e2eCaptureServerLog(t, srv, dir)
	if err := srv.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { _ = srv.Process.Kill(); _, _ = srv.Process.Wait() })
	base := "http://" + addr
	e2eWaitReady(t, base)
	t.Run("LoginPreservesDestination", func(t *testing.T) {
		checkLoginDestination(t, base)
	})
	user := func(email string) *http.Client {
		jar, _ := cookiejar.New(nil)
		c := &http.Client{Jar: jar, Timeout: 10 * time.Second}
		creds := url.Values{"email": {email}, "password": {"roster-pw-123"}}
		if _, err := c.PostForm(base+"/account/register", creds); err != nil {
			t.Fatalf("register %s: %v", email, err)
		}
		if _, err := c.PostForm(base+"/account/login", creds); err != nil {
			t.Fatalf("login %s: %v", email, err)
		}
		return c
	}
	ann, bob := user("ann@example.com"), user("bob@example.com")
	var created string
	for _, c := range [][2]string{
		{"/api/students", ` + "`" + `{"code": "ann/lee", "name": "Ann Lee"}` + "`" + `},
		{"/api/courses", ` + "`" + `{"code": "c 1", "title": "Chemistry"}` + "`" + `},
		{"/api/enrollments", ` + "`" + `{"student_id": "ann/lee", "course_id": "c 1", "grade": "B-probe"}` + "`" + `},
	} {
		code, out := e2eDo(t, ann, "POST", base+c[0], c[1])
		if code != http.StatusCreated {
			t.Fatalf("POST %s = %d: %s", c[0], code, out)
		}
		created = out
	}
	// The key's first column is the owner, which the server stamps.
	var env struct{ Data map[string]any ` + "`" + `json:"data"` + "`" + ` }
	if err := json.Unmarshal([]byte(created), &env); err != nil {
		t.Fatalf("decode the created enrollment: %v: %s", err, created)
	}
	owner, _ := env.Data["userId"].(string)
	if owner == "" {
		t.Fatalf("the created enrollment carries no userId: %s", created)
	}
	record := "/enrollments/" + url.PathEscape(owner) + "/ann%2Flee/c%201"
	code, page := e2eDo(t, ann, "GET", base+"/es"+record, "")
	if code != http.StatusOK {
		t.Fatalf("GET /es%s = %d", record, code)
	}
	for _, want := range []string{` + "`" + `lang="es"` + "`" + `, "Ficha de matrícula", "B-probe"} {
		if !strings.Contains(page, want) {
			t.Errorf("the Spanish record page lacks %q", want)
		}
	}
	if code, out := e2eDo(t, ann, "GET", base+"/api"+record+"?include=student,course", ""); code != http.StatusOK ||
		!strings.Contains(out, "Ann Lee") || !strings.Contains(out, "Chemistry") {
		t.Errorf("GET the record with its parents = %d: %s", code, out)
	}
	if code, _ := e2eDo(t, bob, "GET", base+"/api"+record, ""); code != http.StatusNotFound {
		t.Errorf("another user reads the record: %d, want 404", code)
	}
	if _, out := e2eDo(t, bob, "GET", base+"/api/enrollments", ""); strings.Contains(out, "B-probe") {
		t.Errorf("another user lists the record: %s", out)
	}
	if code, out := e2eDo(t, bob, "POST", base+"/api/enrollments", ` + "`" + `{"student_id": "ann/lee", "course_id": "c 1", "grade": "C-bob"}` + "`" + `); code != http.StatusCreated {
		t.Errorf("another user enrolls the same pair = %d, want 201: %s", code, out)
	}
	// The record screen answers 404 with its not-found state for a row
	// the reader cannot see.
	if code, out := e2eDo(t, bob, "GET", base+"/es"+record, ""); code != http.StatusNotFound || strings.Contains(out, "B-probe") || !strings.Contains(out, ` + "`" + `aria-label="Not found"` + "`" + `) {
		i := strings.Index(out, "<main")
		t.Errorf("another user opens the record page: %d, want 404: %.1500s", code, out[max(i, 0):])
	}
	// The app's auth mounts at base_path /account. The Sign out form the
	// page renders posts to its logout route and ends the session. The
	// page is Spanish, so the action carries /es, which the router strips.
	form := page[max(strings.Index(page, ` + "`" + `data-cui-comp="ui-sign-out"` + "`" + `), 0):]
	at := strings.Index(form, ` + "`" + `action="` + "`" + `)
	if !strings.Contains(page, ` + "`" + `data-cui-comp="ui-sign-out"` + "`" + `) || at < 0 {
		t.Fatal("the record page renders no Sign out form")
	}
	action := form[at+len(` + "`" + `action="` + "`" + `):]
	action = action[:strings.IndexByte(action, '"')]
	if action != "/es/account/logout" {
		t.Errorf("Sign out posts to %q, want /es/account/logout", action)
	}
	if code, _ := e2eDo(t, ann, "GET", base+"/account/me", ""); code != http.StatusOK {
		t.Fatalf("GET /account/me signed in = %d, want 200", code)
	}
	if _, err := ann.PostForm(base+action, url.Values{"next": {"/"}}); err != nil {
		t.Fatalf("sign out: %v", err)
	}
	if code, _ := e2eDo(t, ann, "GET", base+"/account/me", ""); code != http.StatusUnauthorized {
		t.Errorf("GET /account/me after Sign out = %d, want 401", code)
	}
}

func checkLoginDestination(t *testing.T, base string) {
	t.Helper()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar, Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	readNext := func(path string) string {
		t.Helper()
		code, body := e2eDo(t, client, http.MethodGet, base+path, "")
		if code != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200", path, code)
		}
		page, err := html.Parse(strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		for node := range page.Descendants() {
			if node.Type != html.ElementNode || node.Data != "input" {
				continue
			}
			attrs := make(map[string]string, len(node.Attr))
			for _, attr := range node.Attr {
				attrs[attr.Key] = attr.Val
			}
			if attrs["type"] == "hidden" && attrs["name"] == "next" {
				return attrs["value"]
			}
		}
		t.Fatalf("GET %s has no hidden next input", path)
		return ""
	}
	if got := readNext("/login"); got != "/app" {
		t.Errorf("direct login form next = %q, want /app", got)
	}
	if got := readNext("/login?next=not-a-path"); got != "/app" {
		t.Errorf("login form next for rejected destination = %q, want /app", got)
	}

	const target = "/app/invoices"
	resp, err := client.Get(base + target)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	loginPath := resp.Header.Get("Location")
	if want := "/login?next=" + url.QueryEscape(target); resp.StatusCode != http.StatusSeeOther || loginPath != want {
		t.Fatalf("GET %s = %d Location %q, want 303 to %s", target, resp.StatusCode, loginPath, want)
	}

	next := readNext(loginPath)
	referer := base + loginPath + "&unrelated=discard"
	badForm := url.Values{"email": {"admin@example.com"}, "password": {"wrong-password"}, "next": {next}}
	req, err := http.NewRequest(http.MethodPost, base+"/account/login", strings.NewReader(badForm.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Referer", referer)
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	retry, err := resp.Location()
	if err != nil {
		t.Fatal(err)
	}
	wantQuery := url.Values{"error": {"invalid_credentials"}, "next": {target}}.Encode()
	if resp.StatusCode != http.StatusSeeOther || retry.Path != "/login" || retry.Query().Encode() != wantQuery {
		t.Fatalf("wrong password = %d Location %q, want 303 to /login?%s", resp.StatusCode, resp.Header.Get("Location"), wantQuery)
	}

	next = readNext(retry.RequestURI())
	resp, err = client.PostForm(base+"/account/login", url.Values{
		"email": {"admin@example.com"}, "password": {"roster-pw-123"}, "next": {next},
	})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got := resp.Header.Get("Location"); resp.StatusCode != http.StatusSeeOther || got != target {
		t.Fatalf("sign-in with rendered next=%q = %d Location %q, want 303 to %s", next, resp.StatusCode, got, target)
	}
	if code, _ := e2eDo(t, client, http.MethodGet, base+target, ""); code != http.StatusOK {
		t.Fatalf("signed-in GET %s = %d, want 200", target, code)
	}
}
`
