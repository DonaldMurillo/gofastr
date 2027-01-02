package authui_test

import (
	"context"
	"encoding/json"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"crypto/sha256"
	"encoding/base64"
	"sync"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/battery/auth/authui"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	"github.com/chromedp/chromedp"
)

func TestAgentDeviceToMCP(t *testing.T) {
	send := newAgentBrowser(t)
	if w := send("/auth/agent/activate", "", false, ""); w.Code != 303 || !strings.HasPrefix(w.Header().Get("Location"), "/login?next=") {
		t.Fatalf("login %d %s", w.Code, w.Body.String())
	}
	if w := send("/mcp", "{}", false, ""); w.Code != 401 || w.Header().Get("WWW-Authenticate") == "" {
		t.Fatalf("challenge %d", w.Code)
	}
	tok := connectDevice(t, send)
	var w *httptest.ResponseRecorder
	if w = send("/api/notes", "", false, tok); w.Code != 401 {
		t.Fatalf("direct API %d", w.Code)
	}
	w = send("/mcp", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"notes_list","arguments":{}}}`, false, tok)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "mine") || strings.Contains(w.Body.String(), "theirs") {
		t.Fatalf("MCP list %d %.500s", w.Code, w.Body.String())
	}
}

type agentBrowser func(path, body string, browser bool, token string) *httptest.ResponseRecorder

func newAgentBrowser(t *testing.T) agentBrowser {
	t.Helper()
	db := sqltest.OpenMemory(t)
	store := auth.NewEntityUserStore(db, "agent_users")
	mgr := auth.New(auth.AuthConfig{DevMode: true, UserStore: store})
	tokens, err := auth.NewSQLAPITokenStore(db)
	if err != nil {
		t.Fatal(err)
	}
	const origin = "https://app.example"
	p := &auth.AgentPlugin{DB: db, Key: []byte(strings.Repeat("a", 32)), Resource: origin + "/mcp", LoginPath: "/login",
		Clients: map[string]auth.AgentClient{"cli": {Name: "CLI & Co", Scopes: []string{"notes:read"}, Device: true}},
		Render:  authui.AgentPages(uihost.New(app.NewApp("agentui")))}
	mgr.Use(auth.NewTokensPlugin(tokens)).Use(p)
	if err = mgr.Init(nil); err != nil {
		t.Fatal(err)
	}
	u, err := store.CreateUser(t.Context(), "me@example.com", "hash", nil)
	if err != nil {
		t.Fatal(err)
	}
	sess, _, err := mgr.MintSession(t.Context(), u.GetID(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("CREATE TABLE notes (id TEXT PRIMARY KEY, title TEXT NOT NULL, user_id TEXT)"); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("INSERT INTO notes VALUES ('1','mine',$1),('2','theirs','unrelated')", u.GetID()); err != nil {
		t.Fatal(err)
	}
	opts := append(p.Discovery(), framework.WithDB(db), framework.WithAPIPrefix("/api"), framework.WithoutDefaultMiddleware())
	fw := framework.NewApp(opts...)
	fw.Use(auth.SessionMiddleware(mgr), p.Protect("notes:read"), auth.CSRF(p.CSRFOption()), auth.RequireAPIScopes("/api"))
	mgr.RegisterRoutes(fw.Router())
	yes := true
	fw.Entity("notes", entity.EntityConfig{Table: "notes", Scope: &entity.ScopeConfig{OwnerField: "user_id"}, Fields: []schema.Field{{Name: "title", Type: schema.String}, {Name: "user_id", Type: schema.String}}, Exposure: &entity.ExposureConfig{CRUD: &yes, MCP: true}}.WithTimestamps(false))
	fw.Router().Post("/mcp", fw.MCP.ServeSSE("/mcp"))
	if link := string(authui.ConnectAgent(t.Context(), mgr)); !strings.Contains(link, "/auth/agent/activate") {
		t.Fatal(link)
	}
	return agentRequests(origin, mgr.Config().SessionCookie, sess.Token, fw.Router())
}

func agentRequests(origin, cookie, session string, routes http.Handler) agentBrowser {
	var csrf *http.Cookie
	return func(path, body string, browser bool, token string) *httptest.ResponseRecorder {
		r := agentRequest(origin+path, body, token)
		if browser {
			r.AddCookie(&http.Cookie{Name: cookie, Value: session})
			if csrf != nil {
				r.AddCookie(csrf)
			}
		}
		w := httptest.NewRecorder()
		routes.ServeHTTP(w, r)
		for _, c := range w.Result().Cookies() {
			if strings.HasSuffix(c.Name, auth.CSRFCookieName) {
				csrf = c
			}
		}
		return w
	}
}

func agentRequest(target, body, token string) *http.Request {
	method := "GET"
	if body != "" {
		method = "POST"
	}
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	if strings.HasPrefix(body, "{") {
		r.Header.Set("Content-Type", "application/json")
	} else {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	return r
}

func connectDevice(t *testing.T, send agentBrowser) string {
	t.Helper()
	w := send("/auth/agent/device", "client_id=cli&scope=notes%3Aread", false, "")
	var codes map[string]any
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &codes) != nil {
		t.Fatalf("device %d %s", w.Code, w.Body.String())
	}
	approveDevice(t, send, codes["user_code"].(string))
	form := url.Values{"client_id": {"cli"}, "device_code": {codes["device_code"].(string)}, "grant_type": {"urn:ietf:params:oauth:grant-type:device_code"}}
	w = send("/auth/agent/token", form.Encode(), false, "")
	var result map[string]any
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil {
		t.Fatalf("exchange %d %.300s", w.Code, w.Body.String())
	}
	return result["access_token"].(string)
}

func approveDevice(t *testing.T, send agentBrowser, userCode string) {
	t.Helper()
	field := func(w *httptest.ResponseRecorder, name string) string {
		t.Helper()
		m := regexp.MustCompile(`name="` + name + `"[^>]*value="([^"]+)"`).FindStringSubmatch(w.Body.String())
		if w.Code != 200 || m == nil {
			t.Fatalf("missing %q status %d: %.450s", name, w.Code, w.Body.String())
		}
		return html.UnescapeString(m[1])
	}
	w := send("/auth/agent/activate", "", true, "")
	if !strings.Contains(w.Body.String(), `name="user_code"`) {
		t.Fatalf("device code form %d %.350s", w.Code, w.Body.String())
	}
	form := url.Values{"_csrf": {field(w, "_csrf")}, "user_code": {userCode}}
	w = send("/auth/agent/activate", form.Encode(), true, "")
	for _, want := range []string{"me@example.com", "notes:read", "CLI &amp; Co", `value="deny"`, `value="allow"`, userCode} {
		if !strings.Contains(w.Body.String(), want) {
			t.Fatalf("missing %s, status %d: %.300s", want, w.Code, w.Body.String())
		}
	}
	form = url.Values{"_csrf": {field(w, "_csrf")}, "ticket": {field(w, "ticket")}, "decision": {"allow"}}
	if w = send("/auth/agent/decision", form.Encode(), true, ""); w.Code != 200 || !strings.Contains(w.Body.String(), "Access granted") {
		t.Fatalf("decision %d %.300s", w.Code, w.Body.String())
	}
}

// The consent form posts to this origin and the client's callback is on
// another. Under the default security headers (form-action 'self') Chrome
// blocks a redirect of that post, so the client must be reached another way.
func TestAgentDecisionReachesClient(t *testing.T) {
	for decision, want := range map[string]string{"allow": "code", "deny": "error"} {
		t.Run(decision, func(t *testing.T) {
			authorize, cb, calls := consentServers(t)
			ctx := chromedptest.Context(t, chromedptest.AllocatorOptions(chromedp.Flag("ignore-certificate-errors", true)))
			button := `document.querySelector('input[name=decision][value=` + decision + `]')`
			chromedptest.MustDof(t, ctx, "open the consent page",
				chromedp.Navigate(strings.Replace(authorize, "/auth/agent/authorize", "/test-sign-in", 1)),
				chromedp.Navigate(authorize),
			)
			if !submitWhenShown(ctx, button) {
				t.Fatal("the consent page never showed the " + decision + " button")
			}
			// On a blocked redirect the page stays where it is, so the wait is bounded.
			var landed string
			for deadline := time.Now().Add(8 * time.Second); landed != cb && time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
				_, _ = chromedp.Run(ctx, chromedptest.EvalInto(`location.origin + location.pathname`, &landed))
			}
			got := calls()
			if landed != cb || len(got) != 1 || got[0].Get(want) == "" || got[0].Get("state") != "s" {
				t.Fatalf("the browser landed on %s and the client was called with %v; want one call to %s with %s and state", landed, got, cb, want)
			}
		})
	}
}

// submitWhenShown submits the form of the element the script finds. The page
// may still be settling, and a script that runs as it changes fails with its
// context, so it tries until one script finds the element. That script submits
// from a timer, since the form leaves the page and would take the reply with it.
func submitWhenShown(ctx context.Context, element string) (sent bool) {
	submit := `(() => { const b = ` + element + `; if (!b) return false; setTimeout(() => b.form.requestSubmit(), 0); return true })()`
	for deadline := time.Now().Add(10 * time.Second); !sent && time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		_, _ = chromedp.Run(ctx, chromedptest.EvalInto(submit, &sent))
	}
	return sent
}

// consentServers starts an app with the default middleware, whose headers are
// what a person runs, and a client on another origin. It returns the authorize
// URL for that client, the client's callback and the calls the callback got.
// The app's /test-sign-in sets the session cookie of its one user. It is a
// route of the app, so it sets the CSRF cookie too, as a login page does:
// without one the browser's favicon request asks for a cookie of its own, and
// when that answer comes last the consent form's token no longer matches.
func consentServers(t *testing.T) (authorize, cb string, calls func() []url.Values) {
	t.Helper()
	var mu sync.Mutex
	var got []url.Values
	client := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/cb" {
			mu.Lock()
			got = append(got, r.URL.Query())
			mu.Unlock()
		}
		_, _ = w.Write([]byte("client"))
	}))
	t.Cleanup(client.Close)
	cu, _ := url.Parse(client.URL)
	cb = "https://client.localhost:" + cu.Port() + "/cb"

	var h http.Handler
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.ServeHTTP(w, r) }))
	_, port, _ := strings.Cut(srv.Listener.Addr().String(), ":")
	origin := "https://app.localhost:" + port

	db := sqltest.OpenMemory(t)
	store := auth.NewEntityUserStore(db, "agent_users")
	mgr := auth.New(auth.AuthConfig{DevMode: true, UserStore: store})
	tokens, err := auth.NewSQLAPITokenStore(db)
	if err != nil {
		t.Fatal(err)
	}
	host := uihost.New(app.NewApp("agentui"))
	p := &auth.AgentPlugin{DB: db, Key: []byte(strings.Repeat("a", 32)), Resource: origin + "/mcp", LoginPath: "/login",
		Clients: map[string]auth.AgentClient{"web": {Name: "Web", Scopes: []string{"notes:read"}, RedirectURIs: []string{cb}}},
		Render:  authui.AgentPages(host)}
	mgr.Use(auth.NewTokensPlugin(tokens)).Use(p)
	if err = mgr.Init(nil); err != nil {
		t.Fatal(err)
	}
	u, err := store.CreateUser(t.Context(), "me@example.com", "hash", nil)
	if err != nil {
		t.Fatal(err)
	}
	sess, _, err := mgr.MintSession(t.Context(), u.GetID(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	fw := framework.NewUIHostApp(host, append(p.Discovery(), framework.WithDB(db), framework.WithAPIPrefix("/api"), framework.WithMCP())...)
	fw.Use(auth.SessionMiddleware(mgr), p.Protect("notes:read"), auth.CSRF(p.CSRFOption()), auth.RequireAPIScopes("/api"))
	mgr.RegisterRoutes(fw.Router())
	fw.Router().Get("/test-sign-in", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: mgr.Config().SessionCookie, Value: sess.Token, Path: "/"})
		_, _ = w.Write([]byte("in"))
	}))
	h = fw.Router()
	srv.StartTLS()
	t.Cleanup(srv.Close)

	sum := sha256.Sum256([]byte(strings.Repeat("v", 43)))
	q := url.Values{"client_id": {"web"}, "resource": {origin + "/mcp"}, "scope": {"notes:read"}, "response_type": {"code"},
		"redirect_uri": {cb}, "state": {"s"}, "code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"}}
	return origin + "/auth/agent/authorize?" + q.Encode(), cb, func() []url.Values {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(got)
	}
}
