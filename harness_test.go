package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/json"
	"io"
	"math/big"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework"
)

const testPassword = "correct-horse-battery"

// server is the whole app in production mode, reached over real HTTPS.
type server struct {
	t   *testing.T
	app *framework.App
	url string
}

func startServer(t *testing.T) *server {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("GOFASTR_DEV", "")
	t.Setenv("GOFASTR_DOTENV", "off")
	t.Setenv("DATABASE_URL", "file:"+filepath.Join(dir, "app.db"))
	t.Setenv("DATA_DIR", dir)
	if os.Getenv("SMTP_HOST") == "" { // no test reaches a real mail server
		t.Setenv("SMTP_HOST", "127.0.0.1")
		t.Setenv("SMTP_PORT", "9")
	}
	t.Setenv("JWT_SECRET", rand.Text()+rand.Text())
	t.Setenv("GOFASTR_SECRET", rand.Text()+rand.Text())
	fw, _, err := buildApp()
	if err != nil {
		t.Fatal(err)
	}
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ready, done := make(chan struct{}), make(chan error, 1)
	fw.OnReady(func(string) { close(ready) })
	go func() { done <- fw.Serve(tls.NewListener(inner, selfSigned(t))) }()
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("server stopped before it was ready: %v", err)
	case <-time.After(20 * time.Second):
		t.Fatal("server did not start")
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := fw.Shutdown(ctx); err != nil {
			t.Log("shutdown:", err)
		}
		<-done
	})
	return &server{t: t, app: fw, url: "https://" + inner.Addr().String()}
}

// value reads one column straight from the app's database.
func (s *server) value(query string, args ...any) string {
	s.t.Helper()
	db, err := sql.Open("sqlite3", os.Getenv("DATABASE_URL"))
	if err != nil {
		s.t.Fatal(err)
	}
	defer db.Close()
	var out sql.NullString
	if err := db.QueryRow(query, args...).Scan(&out); err != nil {
		s.t.Fatalf("%s: %v", query, err)
	}
	return out.String
}

// exec changes the app's database behind its back.
func (s *server) exec(query string, args ...any) {
	s.t.Helper()
	db, err := sql.Open("sqlite3", os.Getenv("DATABASE_URL"))
	if err != nil {
		s.t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(query, args...); err != nil {
		s.t.Fatal(err)
	}
}

func selfSigned(t *testing.T) *tls.Config {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "localhost"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
}

// client is one browser or agent: its own cookies, or an API token.
type client struct {
	s     *server
	http  *http.Client
	token string
}

type reply struct {
	status int
	body   []byte
	header http.Header
}

func (r reply) json() map[string]any {
	var out map[string]any
	_ = json.Unmarshal(r.body, &out)
	return out
}

func (s *server) visitor() *client {
	jar, err := cookiejar.New(nil)
	if err != nil {
		s.t.Fatal(err)
	}
	return &client{s: s, http: &http.Client{
		Jar: jar, Timeout: 15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport:     &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}, // the test's own certificate
	}}
}

func (c *client) do(method, path, contentType string, body io.Reader) reply {
	c.s.t.Helper()
	req, err := http.NewRequestWithContext(c.s.t.Context(), method, c.s.url+path, body)
	if err != nil {
		c.s.t.Fatal(err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	for _, ck := range c.http.Jar.Cookies(req.URL) {
		if strings.HasSuffix(ck.Name, "auth_csrf") {
			req.Header.Set("X-CSRF-Token", ck.Value)
		}
	}
	resp, err := c.http.Do(req)
	if err != nil {
		c.s.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		c.s.t.Fatal(err)
	}
	return reply{resp.StatusCode, b, resp.Header}
}

func (c *client) get(path string) reply { return c.do("GET", path, "", nil) }

func (c *client) send(method, path string, body any) reply {
	c.s.t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		c.s.t.Fatal(err)
	}
	return c.do(method, path, "application/json", bytes.NewReader(b))
}

func (c *client) form(path string, fields url.Values) reply {
	return c.do("POST", path, "application/x-www-form-urlencoded", strings.NewReader(fields.Encode()))
}

// must fails the test unless the reply has the wanted status.
func (c *client) must(want int, what string, r reply) reply {
	c.s.t.Helper()
	if r.status != want {
		c.s.t.Fatalf("%s: status %d, want %d: %.400s", what, r.status, want, r.body)
	}
	return r
}

// account registers and signs in a new user.
func (s *server) account(email string) *client {
	s.t.Helper()
	c := s.visitor()
	c.get("/login")
	c.must(202, "register "+email, c.send("POST", "/auth/register", map[string]any{"email": email, "password": testPassword}))
	c.must(200, "sign in "+email, c.send("POST", "/auth/login", map[string]any{"email": email, "password": testPassword}))
	c.get("/welcome")
	return c
}

// company registers an account and gives it a new company.
func (s *server) company(name, email string) *client {
	s.t.Helper()
	c := s.account(email)
	r := c.must(303, "create company", c.form("/company", url.Values{"name": {name}}))
	if loc := r.header.Get("Location"); loc != "/jobs" {
		s.t.Fatalf("create company %s went to %s", name, loc)
	}
	return c
}

// create posts a record and returns its id.
func (c *client) create(entity string, fields map[string]any) string {
	c.s.t.Helper()
	r := c.must(201, "create "+entity, c.send("POST", "/api/"+entity, fields))
	out := r.json()
	if data, ok := out["data"].(map[string]any); ok {
		out = data
	}
	id, _ := out["id"].(string)
	if id == "" {
		c.s.t.Fatalf("create %s returned no id: %s", entity, r.body)
	}
	return id
}

// upload attaches a file to a job as the browser form does.
func (c *client) upload(job, caption, filename string, content []byte) reply {
	c.s.t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	for name, value := range map[string]string{"jobId": job, "caption": caption, "kind": "photo"} {
		if err := form.WriteField(name, value); err != nil {
			c.s.t.Fatal(err)
		}
	}
	part, err := form.CreateFormFile("file", filename)
	if err != nil {
		c.s.t.Fatal(err)
	}
	if _, err := part.Write(content); err != nil {
		c.s.t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		c.s.t.Fatal(err)
	}
	return c.do("POST", "/api/attachments", form.FormDataContentType(), &body)
}

// tool calls an MCP tool and returns the raw JSON-RPC answer.
func (c *client) tool(name string, args map[string]any) string {
	c.s.t.Helper()
	if args == nil {
		args = map[string]any{} // null is refused before any permission runs
	}
	return string(c.must(200, "mcp "+name, c.rpc("tools/call", map[string]any{"name": name, "arguments": args})).body)
}

// deniedTool calls a tool that must be refused for lack of access, not for a
// malformed call: a 403, a 404 or a tool the caller cannot see.
func (c *client) deniedTool(name string, args map[string]any) {
	c.s.t.Helper()
	got := c.tool(name, args)
	for _, refusal := range []string{"status 404", "status 403", "tool \\\"" + name + "\\\" not found"} {
		if strings.Contains(got, refusal) {
			return
		}
	}
	c.s.t.Errorf("mcp %s %v was not refused for access: %.400s", name, args, got)
}

func (c *client) rpc(method string, params any) reply {
	c.s.t.Helper()
	return c.send("POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
}

func (s *server) lacks(what, got string, secrets ...string) {
	s.t.Helper()
	for _, secret := range secrets {
		if strings.Contains(got, secret) {
			s.t.Errorf("%s leaks %q: %.400s", what, secret, got)
		}
	}
}

func (s *server) has(what, got string, wants ...string) {
	s.t.Helper()
	for _, want := range wants {
		if !strings.Contains(got, want) {
			s.t.Errorf("%s lacks %q: %.600s", what, want, got)
		}
	}
}
