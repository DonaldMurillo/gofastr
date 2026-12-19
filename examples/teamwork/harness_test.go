package main

import (
	"context"
	"database/sql"
	"fmt"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/crud"
)

// booted is one running Teamwork on a fresh database.
type booted struct {
	app   *framework.App
	base  string
	users map[string]string // demo key -> user id
}

// boot builds and serves the app on a loopback port with a fresh SQLite
// file, and waits until the seed has run. Tests run one at a time: the
// app is a process-wide value (theApp).
func boot(t *testing.T) *booted {
	t.Helper()
	dir := t.TempDir()
	db, err := sql.Open("sqlite3", "file:"+filepath.ToSlash(filepath.Join(dir, "teamwork.db")))
	if err != nil {
		t.Fatal(err)
	}
	app, err := build(config{DB: db, CSRFKeyPath: filepath.Join(dir, "csrf.key")})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ready := make(chan struct{})
	app.OnReady(func(string) { close(ready) })
	served := make(chan error, 1)
	go func() { served <- app.Serve(ln) }()
	select {
	case <-ready:
	case err := <-served:
		t.Fatalf("serve: %v", err)
	case <-time.After(60 * time.Second):
		t.Fatal("app did not become ready")
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = app.Shutdown(ctx)
		<-served
		_ = db.Close()
	})
	b := &booted{app: app, base: "http://" + ln.Addr().String(), users: map[string]string{}}
	for _, u := range demoUsers {
		row, err := app.MustCrudHandler("users").ListAll(context.Background(), crud.ListOptions{Filters: eq("email", u.Email)})
		if err != nil || len(row) != 1 {
			t.Fatalf("seeded user %s: %v (%d rows)", u.Email, err, len(row))
		}
		b.users[u.Key] = str(row[0]["id"])
	}
	return b
}

// as is a context signed in as the demo person key, the way the session
// middleware leaves it.
func (b *booted) as(key string) context.Context {
	return handler.SetUser(context.Background(), &auth.BasicUser{ID: b.users[key], Roles: []string{"user"}})
}

// projectByKey finds a project by its key with the trusted handle.
func (b *booted) projectByKey(t *testing.T, key string) string {
	t.Helper()
	rows, err := b.app.MustCrudHandler("projects").ListAll(context.Background(), crud.ListOptions{Filters: eq("key", key)})
	if err != nil || len(rows) != 1 {
		t.Fatalf("project %s: %v", key, err)
	}
	return str(rows[0]["id"])
}

// issueByKey finds an issue by its display key ("API-3") with the trusted
// handle, for tests that need an id the viewer may not be able to read.
func (b *booted) issueByKey(t *testing.T, key string) issue {
	t.Helper()
	pkey, n, _ := strings.Cut(key, "-")
	rows, err := b.app.MustCrudHandler("issues").ListAll(context.Background(), crud.ListOptions{
		Filters: append(eq("project_id", b.projectByKey(t, pkey)), eq("number", n)...),
	})
	if err != nil || len(rows) != 1 {
		t.Fatalf("issue %s: %v", key, err)
	}
	return toIssue(rows[0])
}

// client is an HTTP client signed in through the picker's own form post.
func (b *booted) client(t *testing.T, key string) *http.Client {
	t.Helper()
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	token := b.formToken(t, c, "/sign-in")
	var email string
	for _, u := range demoUsers {
		if u.Key == key {
			email = u.Email
		}
	}
	res, err := c.PostForm(b.base+"/auth/login", url.Values{"_csrf": {token}, "email": {email}, "password": {demoPassword}})
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusSeeOther {
		t.Fatalf("sign in as %s: %d", key, res.StatusCode)
	}
	return c
}

var csrfField = regexp.MustCompile(`name="_csrf"[^>]*value="([^"]+)"|value="([^"]+)"[^>]*name="_csrf"|name="csrf-token" content="([^"]+)"`)

// formToken loads path and returns a CSRF token from its forms or meta.
func (b *booted) formToken(t *testing.T, c *http.Client, path string) string {
	t.Helper()
	body := b.get(t, c, path, http.StatusOK)
	m := csrfField.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no CSRF token on %s", path)
	}
	return m[1] + m[2] + m[3]
}

// get fetches path and checks its status.
func (b *booted) get(t *testing.T, c *http.Client, path string, want int) string {
	t.Helper()
	res, err := c.Get(b.base + path)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var sb strings.Builder
	buf := make([]byte, 32<<10)
	for {
		n, err := res.Body.Read(buf)
		sb.Write(buf[:n])
		if err != nil {
			break
		}
	}
	if res.StatusCode != want {
		t.Fatalf("GET %s: status %d, want %d", path, res.StatusCode, want)
	}
	return sb.String()
}

func key(p string, n int) string { return fmt.Sprintf("%s-%d", p, n) }
