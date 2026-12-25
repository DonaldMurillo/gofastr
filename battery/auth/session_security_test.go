package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

// ─── cross-site arrival hop security ────────────────────────────────────────

type hopRig struct {
	h      http.Handler
	cookie string
	runs   map[string]int
}

func newHopRig(t *testing.T) *hopRig {
	t.Helper()
	r := newAuthRig(t, rigCore())
	u := r.seedUser("ada@example.com", "a-long-password-1")
	sess, _ := r.mintSession(u.GetID())
	g := &hopRig{cookie: sess.Token, runs: map[string]int{}}
	page := func(name string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			g.runs[name]++
			_, _ = io.WriteString(w, name+" page")
		})
	}
	mux := http.NewServeMux()
	mux.Handle("/public", page("public"))
	mux.Handle("/login", page("login"))
	mux.Handle("/app/", RequireSession(WithRedirectOnFail("/login"))(page("app")))
	mux.Handle("/data/", RequireSession()(page("data")))
	mux.HandleFunc("/moved", func(w http.ResponseWriter, req *http.Request) {
		g.runs["moved"]++
		http.Redirect(w, req, "/public", http.StatusFound)
	})
	mux.HandleFunc("/own-guard", func(w http.ResponseWriter, req *http.Request) {
		if GetCurrentUser(req.Context()) == nil {
			handler.NoteSessionRefusal(req.Context())
			http.Redirect(w, req, "/login?next=%2Fown-guard", http.StatusFound)
			return
		}
		_, _ = io.WriteString(w, "own page")
	})
	g.h = SessionMiddleware(r.mgr, WithSessionLogger(nil))(mux)
	return g
}

func navigation(site string) http.Header {
	return http.Header{
		"Sec-Fetch-Site": {site}, "Sec-Fetch-Mode": {"navigate"}, "Sec-Fetch-Dest": {"document"},
		"Accept": {"text/html"},
	}
}

func (g *hopRig) do(method, target string, h http.Header, cookie string) *httptest.ResponseRecorder {
	opts := []reqOption{func(r *http.Request) {
		for k, v := range h {
			r.Header[k] = v
		}
	}}
	if cookie != "" {
		opts = append(opts, withCookie(&http.Cookie{Name: "session_id", Value: cookie}))
	}
	return serveReq(g.h, method, target, nil, opts...)
}

func wantHop(t *testing.T, w *httptest.ResponseRecorder, target string) {
	t.Helper()
	if w.Code != http.StatusOK || w.Header().Get("Refresh") != "0;url="+target {
		t.Fatalf("got %d Refresh %q, want hop to %q", w.Code, w.Header().Get("Refresh"), target)
	}
}

func TestCrossSiteArrivalAtGuardedPageHops(t *testing.T) {
	g := newHopRig(t)
	for _, target := range []string{
		"/app/orders?status=open&q=two%20words&next=https%3A%2F%2Fevil.example%2F",
		"/data/report.json?page=2",
		"/own-guard",
	} {
		w := g.do(http.MethodGet, target, navigation("cross-site"), "")
		wantHop(t, w, target)
		if w.Header().Get("Location") != "" || w.Header().Get("Cache-Control") != "no-store" || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") {
			t.Errorf("GET %s: bad hop headers %v", target, w.Header())
		}
		if !strings.Contains(w.Body.String(), "Opening the page") || strings.Contains(w.Body.String(), "login_required") {
			t.Errorf("GET %s: unexpected hop body %q", target, w.Body.String())
		}
	}
	if w := g.do(http.MethodHead, "/app/orders", navigation("cross-site"), ""); w.Header().Get("Refresh") != "0;url=/app/orders" {
		t.Errorf("HEAD hop Refresh = %q", w.Header().Get("Refresh"))
	}
	if g.runs["app"]+g.runs["data"] != 0 {
		t.Fatalf("SECURITY: a hop ran a guarded page: %v", g.runs)
	}
}

func TestCrossSiteArrivalHopDoesNotLoop(t *testing.T) {
	g := newHopRig(t)
	if w := g.do(http.MethodGet, "/app/orders?status=open", navigation("same-origin"), g.cookie); w.Code != http.StatusOK || w.Body.String() != "app page" {
		t.Fatalf("reload with session = %d %q", w.Code, w.Body.String())
	}
	if w := g.do(http.MethodGet, "/app/orders?status=open", navigation("same-origin"), ""); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login" || w.Header().Get("Refresh") != "" {
		t.Fatalf("signed-out reload = %d Location=%q Refresh=%q", w.Code, w.Header().Get("Location"), w.Header().Get("Refresh"))
	}
	if w := g.do(http.MethodGet, "/data/report.json", navigation("same-origin"), ""); w.Code != http.StatusUnauthorized || w.Header().Get("Refresh") != "" {
		t.Fatalf("signed-out 401 reload = %d Refresh=%q", w.Code, w.Header().Get("Refresh"))
	}
}

func TestCrossSiteArrivalAtPublicPageIsServedDirectly(t *testing.T) {
	g := newHopRig(t)
	if w := g.do(http.MethodGet, "/public?x=1", navigation("cross-site"), ""); w.Code != http.StatusOK || w.Body.String() != "public page" || w.Header().Get("Refresh") != "" {
		t.Fatalf("public page = %d %q Refresh=%q", w.Code, w.Body.String(), w.Header().Get("Refresh"))
	}
	if w := g.do(http.MethodGet, "/moved", navigation("cross-site"), ""); w.Code != http.StatusFound || w.Header().Get("Location") != "/public" || w.Header().Get("Refresh") != "" {
		t.Fatalf("non-refusal redirect = %d Location=%q Refresh=%q", w.Code, w.Header().Get("Location"), w.Header().Get("Refresh"))
	}
	if g.runs["public"] != 1 || g.runs["moved"] != 1 {
		t.Fatalf("runs = %v, want each once", g.runs)
	}
}

func TestHopUsesTheSharedCrossSitePredicate(t *testing.T) {
	g := newHopRig(t)
	wantHop(t, g.do(http.MethodGet, "/app/orders", navigation("same-site"), ""), "/app/orders")
	if w := g.do(http.MethodGet, "/app/orders", navigation("same-origin"), ""); w.Code != http.StatusSeeOther || w.Header().Get("Refresh") != "" {
		t.Fatalf("same-origin reload = %d Refresh=%q, want 303", w.Code, w.Header().Get("Refresh"))
	}
}

func TestVisitSentOnByAServiceWorkerHops(t *testing.T) {
	g := newHopRig(t)
	h := navigation("cross-site")
	h.Set("Sec-Fetch-Dest", "empty")
	wantHop(t, g.do(http.MethodGet, "/app/orders", h, ""), "/app/orders")
}

func fetchMetaHeader(site, mode, dest string, more ...string) http.Header {
	h := http.Header{"Accept": {"text/html"}}
	for k, v := range map[string]string{"Sec-Fetch-Site": site, "Sec-Fetch-Mode": mode, "Sec-Fetch-Dest": dest} {
		if v != "" {
			h.Set(k, v)
		}
	}
	for i := 0; i+1 < len(more); i += 2 {
		h.Set(more[i], more[i+1])
	}
	return h
}

func assertNoHopRefusals(t *testing.T, g *hopRig, name, method, cookie string, h http.Header) {
	t.Helper()
	for target, want := range map[string]int{"/app/orders": http.StatusSeeOther, "/data/report.json": http.StatusUnauthorized, "/own-guard": http.StatusFound} {
		if w := g.do(method, target, h, cookie); w.Code != want || w.Header().Get("Refresh") != "" {
			t.Errorf("%s: %s %s = %d Refresh=%q, want %d and no hop", name, method, target, w.Code, w.Header().Get("Refresh"), want)
		}
	}
}

func TestOnlyCookielessCrossSiteNavigationsHop(t *testing.T) {
	g := newHopRig(t)
	for _, c := range []struct {
		name, method, cookie string
		h                    http.Header
	}{
		{"fetch", http.MethodGet, "", fetchMetaHeader("cross-site", "cors", "empty")},
		{"same-origin fetch", http.MethodGet, "", fetchMetaHeader("same-origin", "cors", "empty", "X-Requested-With", "gofastr")},
		{"event stream", http.MethodGet, "", fetchMetaHeader("cross-site", "cors", "empty", "Accept", "text/event-stream, text/html")},
		{"frame", http.MethodGet, "", fetchMetaHeader("cross-site", "navigate", "iframe")},
		{"image", http.MethodGet, "", fetchMetaHeader("cross-site", "no-cors", "image")},
		{"prefetch with no mode", http.MethodGet, "", fetchMetaHeader("cross-site", "", "document")},
		{"typed address", http.MethodGet, "", fetchMetaHeader("none", "navigate", "document")},
		{"same-origin navigation", http.MethodGet, "", fetchMetaHeader("same-origin", "navigate", "document")},
		{"no Fetch Metadata", http.MethodGet, "", fetchMetaHeader("", "", "")},
		{"form post", http.MethodPost, "", fetchMetaHeader("cross-site", "navigate", "document")},
		{"put", http.MethodPut, "", fetchMetaHeader("cross-site", "navigate", "document")},
		{"dead cookie", http.MethodGet, "not-a-session", fetchMetaHeader("cross-site", "navigate", "document")},
	} {
		assertNoHopRefusals(t, g, c.name, c.method, c.cookie, c.h)
	}
	if w := g.do(http.MethodGet, "/app/orders", navigation("cross-site"), g.cookie); w.Code != http.StatusOK || w.Body.String() != "app page" {
		t.Errorf("cross-site navigation with live cookie = %d %q", w.Code, w.Body.String())
	}
}

func checkHopOrigin(t *testing.T, path, rawQuery string, w *httptest.ResponseRecorder) {
	t.Helper()
	refresh := w.Header().Get("Refresh")
	if refresh == "" {
		wantCode(t, w, http.StatusUnauthorized)
		return
	}
	target := strings.TrimPrefix(refresh, "0;url=")
	u, err := url.Parse(target)
	if err != nil || u.Host != "" || u.Scheme != "" || !strings.HasPrefix(target, "/") || strings.HasPrefix(target, "//") || strings.HasPrefix(target, "/\\") {
		t.Errorf("SECURITY: path %q hops off-origin to %q", path, target)
	}
	if u != nil && u.RawQuery != rawQuery {
		t.Errorf("path %q: hop query = %q, want %q", path, u.RawQuery, rawQuery)
	}
}

func TestCrossSiteArrivalHopIsNoOpenRedirect(t *testing.T) {
	g := newHopRig(t)
	guard := SessionMiddleware(newAuthRig(t, rigCore()).mgr, WithSessionLogger(nil))(RequireSession()(http.NotFoundHandler()))
	for _, path := range []string{"//evil.example/x", "//evil.example", "/\\evil.example/x", "/data/x"} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.URL = &url.URL{Path: path, RawQuery: "next=//evil.example&u=https://evil.example/"}
		req.Header = navigation("cross-site")
		w := httptest.NewRecorder()
		guard.ServeHTTP(w, req)
		checkHopOrigin(t, path, req.URL.RawQuery, w)
	}
	w := g.do(http.MethodGet, "/app/x?next=https://evil.example/&r=//evil.example", navigation("cross-site"), "")
	if got := w.Header().Get("Refresh"); got != "0;url=/app/x?next=https://evil.example/&r=//evil.example" {
		t.Errorf("Refresh = %q", got)
	}
}

func TestCrossSiteArrivalHopReplacesTheRefusal(t *testing.T) {
	refuse := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Content-Length", "9")
		w.Header().Set("WWW-Authenticate", "Bearer")
		http.SetCookie(w, &http.Cookie{Name: "flash", Value: "1"})
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, "refused!!")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	})
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Header = navigation("cross-site")
	w := httptest.NewRecorder()
	SessionMiddleware(newAuthRig(t, rigCore()).mgr, WithSessionLogger(nil))(refuse).ServeHTTP(w, req)
	wantHop(t, w, "/x")
	if strings.Contains(w.Body.String(), "refused") || !strings.Contains(w.Header().Get("Set-Cookie"), "flash=1") {
		t.Fatalf("unexpected hop replacement: body=%q cookie=%q", w.Body.String(), w.Header().Get("Set-Cookie"))
	}
	for _, k := range []string{"Content-Encoding", "Content-Length", "WWW-Authenticate"} {
		if v := w.Header().Get(k); v != "" {
			t.Errorf("hop kept refusal header %s: %q", k, v)
		}
	}
}

// ─── session indexes, reaper, TTL, cookie fanout ────────────────────────────

func explainQueryPlan(t *testing.T, db *sql.DB, q string) string {
	t.Helper()
	rows := mustOK(db.Query(q))(t)
	defer rows.Close()
	var plan strings.Builder
	for rows.Next() {
		var id, parent, notused int
		var detail string
		mustNoErr(t, rows.Scan(&id, &parent, &notused, &detail))
		plan.WriteString(detail)
	}
	mustNoErr(t, rows.Err())
	return plan.String()
}

func TestSessionTableIndexedUnderDocumentedWiring(t *testing.T) {
	db := sqltest.OpenMemory(t)
	app := framework.NewApp(framework.WithDB(db), framework.WithoutDefaultMiddleware())
	app.Entity("users", UserEntityConfig())
	app.Entity("sessions", SessionEntityConfig())
	mustNoErr(t, framework.AutoMigrate(db, app.Registry))
	mustNoErr(t, NewEntitySessionStore(db, "sessions").EnsureSchema(context.Background()))
	for _, q := range []string{
		`EXPLAIN QUERY PLAN SELECT 1 FROM sessions WHERE token = 'x'`,
		`EXPLAIN QUERY PLAN SELECT 1 FROM sessions WHERE user_id = 'x'`,
	} {
		if plan := explainQueryPlan(t, db, q); !strings.Contains(plan, "INDEX") {
			t.Errorf("%s: plan %q, want an index", q, plan)
		}
	}
	if _, err := db.Exec(`INSERT INTO sessions (id, token, user_id, created_at, expires_at) VALUES ('a','dup','u',CURRENT_TIMESTAMP,CURRENT_TIMESTAMP), ('b','dup','u',CURRENT_TIMESTAMP,CURRENT_TIMESTAMP)`); err == nil {
		t.Error("two sessions share a token")
	}
}

func TestSessionTableHasOneTokenIndex(t *testing.T) {
	for _, sc := range []struct {
		name string
		prep func(*sql.DB) error
	}{
		{"ensure-only", func(*sql.DB) error { return nil }},
		{"automigrate", func(db *sql.DB) error {
			app := framework.NewApp(framework.WithDB(db), framework.WithoutDefaultMiddleware())
			app.Entity("sessions", SessionEntityConfig())
			return framework.AutoMigrate(db, app.Registry)
		}},
	} {
		db := sqltest.OpenMemory(t)
		mustNoErr(t, sc.prep(db))
		mustNoErr(t, NewEntitySessionStore(db, "sessions").EnsureSchema(context.Background()))
		var n int
		mustNoErr(t, db.QueryRow(`SELECT COUNT(*) FROM pragma_index_list('sessions') l JOIN pragma_index_info(l.name) i WHERE l."unique" = 1 AND i.name = 'token'`).Scan(&n))
		if n != 1 {
			t.Errorf("%s: %d unique indexes on token, want 1", sc.name, n)
		}
	}
}

func TestMemorySessionStoreCreateSweepsExpiredSessions(t *testing.T) {
	store := NewMemorySessionStore()
	store.sessions["abandoned"] = &Session{Token: "abandoned", ExpiresAt: time.Now().Add(-time.Hour)} // not-a-secret: fixture session token
	_ = mustOK(store.Create(context.Background(), "fresh-user", time.Hour))(t)
	store.mu.RLock()
	count, stale := len(store.sessions), store.sessions["abandoned"] != nil
	store.mu.RUnlock()
	if stale || count != 1 {
		t.Fatalf("memory store retained expired sessions: stale=%v count=%d", stale, count)
	}
}

func TestEntitySessionStoreCreateSweepsExpiredSessions(t *testing.T) {
	db := sqltest.OpenMemory(t)
	store := NewEntitySessionStore(db, "sessions")
	mustNoErr(t, store.EnsureSchema(context.Background()))
	insertExpiredSession(t, store, "abandoned-user")
	_ = mustOK(store.Create(context.Background(), "fresh-user", time.Hour))(t)
	var count int
	mustNoErr(t, db.QueryRow("SELECT COUNT(*) FROM sessions WHERE expires_at < $1", time.Now().UTC()).Scan(&count))
	if count != 0 {
		t.Fatalf("SQL session store retained %d expired rows", count)
	}
}

func TestSessionNegativeTTLFailsClosed(t *testing.T) {
	ctx := context.Background()
	ent := NewEntitySessionStore(sqltest.OpenMemory(t), "sessions_negttl")
	mustNoErr(t, ent.EnsureSchema(ctx))
	for name, st := range map[string]SessionStore{"memory": NewMemorySessionStore(), "entity": ent} {
		if s, err := st.Create(ctx, "u-neg", -time.Hour); err == nil {
			if _, gerr := st.Get(ctx, s.Token); gerr == nil {
				t.Errorf("SECURITY: [session-ttl] %s.Create(ttl=-1h) minted a LIVE session", name)
			}
		}
	}
}

func joinSessionCookies(n int, val func(int) string) string {
	var b strings.Builder
	for i := range n {
		if i > 0 {
			b.WriteString("; ")
		}
		fmt.Fprintf(&b, "session_id=%s", val(i))
	}
	return b.String()
}

func TestSessionCookieFanoutBounded(t *testing.T) {
	for _, tc := range []struct {
		name string
		val  func(int) string
		want int64
	}{
		{"identical", func(int) string { return "x" }, 1},
		{"distinct", func(i int) string { return fmt.Sprintf("x%d", i) }, 8},
	} {
		var gets atomic.Int64
		store := newHookSessionStore()
		store.onGet = func(ctx context.Context, tok string) (*Session, error) {
			gets.Add(1)
			return store.MemorySessionStore.Get(ctx, tok)
		}
		h := SessionMiddleware(newAuthRig(t, rigSessionStore(store)).mgr, WithSessionLogger(nil))(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		serveReq(h, http.MethodGet, "/", nil, withReqHeader("Cookie", joinSessionCookies(2999, tc.val)))
		if got := gets.Load(); got > tc.want {
			t.Errorf("%s: drove %d lookups, want <= %d", tc.name, got, tc.want)
		}
	}
}

func TestSessionCookieCandidatesKeepOrder(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Cookie", "other=1; session_id=a; session_id=a; session_id=b; session_id=")
	if got := sessionCookieCandidates(req, "session_id"); strings.Join(got, ",") != "a,b" {
		t.Errorf("candidates = %v, want [a b]", got)
	}
}

// ─── SameSite=Strict mint invariant ─────────────────────────────────────────

func TestMagicLinkRedCookieStrict(t *testing.T) {
	r, plugin := magicLinkCSRFRouter(t)
	tok := mustOK(createPurposeToken(context.Background(), plugin.tokenStore, purposeMagicLink, "alice@example.com", time.Hour))(t)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, magicConfirmReq(tok))
	if mintedSession(rec) == "" || !strings.Contains(rec.Header().Get("Set-Cookie"), "SameSite=Strict") {
		t.Fatalf("SECURITY: [session-cookie-samesite-mint] magic-link Set-Cookie = %q (status %d)", rec.Header().Get("Set-Cookie"), rec.Code)
	}
}

func TestOauthCallbackRedCookieStrict(t *testing.T) {
	prov := &hookOAuthProvider{name: "mock", token: &OAuth2Token{AccessToken: "tok"}, info: &OAuth2UserInfo{ID: "u-1", Email: "alice@example.com"}}
	r := newAuthRig(t, rigProd(),
		rigConfig(func(c *AuthConfig) { c.SessionCookie = "session_id" }),
		rigPlugins(NewOAuth2Plugin(OAuth2Config{Providers: map[string]OAuth2Provider{"mock": prov}, StateSecret: "test-secret-key-state"})),
	)
	w := r.get("/auth/oauth/mock")
	loc := mustOK(url.Parse(w.Header().Get("Location")))(t)
	cw := r.get("/auth/oauth/mock/callback?state="+url.QueryEscape(loc.Query().Get("state"))+"&code=abc",
		withReqHeader("Sec-Fetch-Site", "same-origin"), withCookies(w.Result().Cookies()...))
	wantCode(t, cw, http.StatusFound)
	var sessHdr string
	for _, h := range cw.Header().Values("Set-Cookie") {
		if strings.HasPrefix(h, "session_id=") {
			sessHdr = h
		}
	}
	if mintedSession(cw) == "" || !strings.Contains(sessHdr, "SameSite=Strict") {
		t.Errorf("SECURITY: [session-cookie-samesite-mint] OAuth callback minted %q, want SameSite=Strict", sessHdr)
	}
}

func isHTTPCookieLit(n ast.Node) (*ast.CompositeLit, bool) {
	lit, ok := n.(*ast.CompositeLit)
	if !ok {
		return nil, false
	}
	sel, ok := lit.Type.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Cookie" {
		return nil, false
	}
	id, ok := sel.X.(*ast.Ident)
	return lit, ok && id.Name == "http"
}

func namesSessionCookie(lit *ast.CompositeLit) bool {
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if key, ok := kv.Key.(*ast.Ident); !ok || key.Name != "Name" {
			continue
		}
		found := false
		ast.Inspect(kv.Value, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "SessionCookie" {
				found = true
			}
			return !found
		})
		if found {
			return true
		}
	}
	return false
}

func scanFileCookieLiterals(t *testing.T, fset *token.FileSet, name string) int {
	t.Helper()
	file := mustOK(parser.ParseFile(fset, name, nil, 0))(t)
	checked := 0
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name == "mintSessionCookie" {
			continue
		}
		ast.Inspect(fn, func(n ast.Node) bool {
			if lit, ok := isHTTPCookieLit(n); ok {
				checked++
				if namesSessionCookie(lit) {
					t.Errorf("SECURITY: [session-cookie-samesite-mint] %s:%d constructs session http.Cookie outside mintSessionCookie", name, fset.Position(lit.Pos()).Line)
				}
			}
			return true
		})
	}
	return checked
}

func TestSessionCookieSingleMintSite(t *testing.T) {
	entries := mustOK(os.ReadDir("."))(t)
	fset, checked := token.NewFileSet(), 0
	for _, e := range entries {
		if name := e.Name(); !e.IsDir() && strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") {
			checked += scanFileCookieLiterals(t, fset, name)
		}
	}
	if checked == 0 {
		t.Fatal("no http.Cookie literals found in non-test sources")
	}
}

func TestProductionSessionCookieIssueAndClear(t *testing.T) {
	var cfg AuthConfig
	cfg.defaults()
	expiry := time.Now().UTC().Truncate(time.Second).Add(cfg.SessionTTL)
	for _, tok := range []string{"issued", ""} {
		rec := httptest.NewRecorder()
		mintSessionCookie(rec, cfg, tok, expiry)
		cookies := rec.Result().Cookies()
		if len(cookies) != 1 {
			t.Fatalf("got %d cookies, want 1", len(cookies))
		}
		c := cookies[0]
		if c.Name != "__Host-session" || c.Path != "/" || c.Domain != "" || !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode {
			t.Errorf("unexpected production cookie attributes: %v", c)
		}
		if tok == "" {
			if c.Value != "" || c.MaxAge >= 0 || !c.Expires.Equal(time.Unix(0, 0)) {
				t.Errorf("logout did not clear cookie: %v", c)
			}
		} else if c.Value != tok || !c.Expires.Equal(expiry) || c.MaxAge != 0 {
			t.Errorf("unexpected session lifetime: %v", c)
		}
	}
}

// ─── principal binding, soft-delete, assurance, delegated callers ───────────

type multiPluginRig struct {
	db          *sql.DB
	mgr         *AuthManager
	users       *EntityUserStore
	twofaStore  *MemoryTwoFAStore
	pkStore     *MemoryPasskeyStore
	r           *router.Router
	withMW      http.Handler
	user        User
	origHash    string
	totpSecret  string
	credID      []byte
	fullSess    *Session
	pendingSess *Session
}

func newMultiPluginSessionRig(t *testing.T, email, usersDDL string, extra ...AuthPlugin) *multiPluginRig {
	t.Helper()
	ctx := context.Background()
	db := sqltest.OpenMemory(t)
	if usersDDL != "" {
		_ = mustOK(db.Exec(usersDDL))(t)
	}
	users, sessions := NewEntityUserStore(db, "users"), NewEntitySessionStore(db, "sessions")
	twofaStore, pkStore := NewMemoryTwoFAStore(), NewMemoryPasskeyStore()
	rl := &RateLimiterConfig{MaxAttempts: 1000, Window: time.Minute, BlockDuration: time.Minute}
	plugins := []AuthPlugin{
		NewCorePlugin().WithTwoFactorURL("/login/2fa"),
		NewTwoFAPlugin(TwoFAConfig{Store: twofaStore, RateLimit: rl}),
		NewPasskeyPlugin(PasskeyConfig{Store: pkStore, NoAddedNotice: true, RPID: "example.com", Origins: []string{"https://example.com"}, TwoFactorURL: "/login/2fa"}),
		NewOAuth2Plugin(OAuth2Config{
			Providers:   map[string]OAuth2Provider{"mock": &hookOAuthProvider{name: "mock", info: &OAuth2UserInfo{ID: "p-1", Email: email, EmailVerified: true}}},
			StateSecret: "test-state-secret-0123456789", TwoFactorURL: "/login/2fa",
		}),
	}
	rig := newAuthRig(t, rigProd(),
		rigConfig(func(c *AuthConfig) {
			c.JWTSecret, c.SessionCookie, c.SessionTTL = "multi-plugin-secret-0123456789abcdef", "session_id", time.Hour
			c.UserStore, c.SessionStore = users, sessions
		}),
		rigPlugins(append(plugins, extra...)...),
	)
	u := rig.seedUser(email, "supersecret123")
	_, origHash, err := users.FindByEmail(ctx, email)
	mustNoErr(t, err)
	secret, credID := GenerateSecret(), []byte("cred-1")
	mustNoErr(t, twofaStore.SetTwoFA(ctx, u.GetID(), &TwoFAState{Enabled: true, Verified: true, Secret: secret}))
	mustNoErr(t, pkStore.AddPasskey(ctx, PasskeyCredential{ID: credID, UserID: u.GetID(), Name: "Original Key", CreatedAt: time.Now().Add(-time.Hour)}, 10))
	fullSess, _ := rig.mintSession(u.GetID())
	mustNoErr(t, sessions.MarkTwoFactorVerified(ctx, fullSess.Token))
	pendingSess, _, err := rig.mgr.MintSession(ctx, u.GetID(), time.Hour)
	mustNoErr(t, err)
	return &multiPluginRig{
		db: db, mgr: rig.mgr, users: users, twofaStore: twofaStore, pkStore: pkStore,
		r: rig.router, withMW: SessionMiddleware(rig.mgr, WithSessionLogger(nil))(rig.router),
		user: u, origHash: origHash, totpSecret: secret, credID: credID, fullSess: fullSess, pendingSess: pendingSess,
	}
}

func assertUserStoreOpsNotFound(t *testing.T, users *EntityUserStore, uid, tag string) {
	t.Helper()
	ctx := context.Background()
	for name, err := range map[string]error{
		"SetPassword":       users.SetPassword(ctx, uid, "h1"),
		"HasPassword":       func() error { _, e := users.HasPassword(ctx, uid); return e }(),
		"IsEmailVerified":   func() error { _, e := users.IsEmailVerified(ctx, uid); return e }(),
		"MarkEmailVerified": users.MarkEmailVerified(ctx, uid),
		"ClearPassword":     users.ClearPassword(ctx, uid),
	} {
		if !errors.Is(err, ErrUserNotFound) {
			t.Errorf("SECURITY: [%s] %s = %v, want ErrUserNotFound", tag, name, err)
		}
	}
}

func TestSoftDeletedUserFailsSessionRoutes(t *testing.T) {
	ctx := context.Background()
	resetTokens := NewMemoryMagicLinkTokenStore()
	ddl := `CREATE TABLE users (id TEXT PRIMARY KEY, email TEXT UNIQUE NOT NULL, password_hash TEXT NOT NULL DEFAULT '', roles TEXT NOT NULL DEFAULT '[]', password_set INTEGER NOT NULL DEFAULT 0, deleted_at DATETIME)`
	rig := newMultiPluginSessionRig(t, "trashed@example.com", ddl,
		NewAccountsPlugin(),
		NewPasswordResetPlugin(PasswordResetConfig{BaseURL: "https://example.com", TokenStore: resetTokens, DevMode: true}),
		NewEmailVerificationPlugin(EmailVerificationConfig{BaseURL: "https://example.com", TokenStore: NewMemoryMagicLinkTokenStore(), DevMode: true}),
	)
	_ = rig.users.LinkOAuth(ctx, rig.user.GetID(), "google", "g-1")
	_ = rig.users.LinkOAuth(ctx, rig.user.GetID(), "github", "gh-1")
	resetTok := mustOK(createPurposeToken(ctx, resetTokens, purposeReset, rig.user.GetID(), time.Hour))(t)
	wantCode(t, serveReq(rig.withMW, http.MethodGet, "/auth/accounts", nil, withCookie(&http.Cookie{Name: "session_id", Value: rig.fullSess.Token})), http.StatusOK)

	_ = mustOK(rig.db.Exec(`UPDATE users SET deleted_at = ? WHERE id = ?`, time.Now().UTC(), rig.user.GetID()))(t)
	assertSoftDeletedRoutesRefused(t, rig)
	assertSoftDeletedChallengeAndResetRefused(t, rig, resetTok)
	assertUnstorablePasswordStoreRefused(t, rig.db, rig.users)

	if snap, err := rig.mgr.snapshotCredential(ctx, rig.user.GetID()); err != nil || !snap.moved(ctx, rig.mgr) {
		t.Errorf("SECURITY: [softdelete-snapshot] snapshotCredential err=%v moved=%v", err, err == nil && snap.moved(ctx, rig.mgr))
	}
}

func assertSoftDeletedRoutesRefused(t *testing.T, rig *multiPluginRig) {
	t.Helper()
	renameBody := `{"id":"` + b64url.EncodeToString(rig.credID) + `","name":"Moved"}`
	sessCookie := withCookie(&http.Cookie{Name: "session_id", Value: rig.fullSess.Token})
	for _, tc := range []struct {
		name, method, path, body string
		h                        http.Handler
	}{
		{"mw accounts", http.MethodGet, "/auth/accounts", "", rig.withMW},
		{"mw unlink", http.MethodDelete, "/auth/unlink/google", "", rig.withMW},
		{"direct accounts", http.MethodGet, "/auth/accounts", "", rig.r},
		{"direct unlink", http.MethodDelete, "/auth/unlink/google", "", rig.r},
		{"mw 2fa enroll", http.MethodPost, "/auth/2fa/enroll", "", rig.withMW},
		{"direct 2fa enroll", http.MethodPost, "/auth/2fa/enroll", "", rig.r},
		{"direct 2fa disable", http.MethodPost, "/auth/2fa/disable", "", rig.r},
		{"direct 2fa backup-codes", http.MethodPost, "/auth/2fa/backup-codes", "", rig.r},
		{"mw passkey list", http.MethodGet, "/auth/passkey/list", "", rig.withMW},
		{"direct passkey list", http.MethodGet, "/auth/passkey/list", "", rig.r},
		{"direct passkey rename", http.MethodPost, "/auth/passkey/rename", renameBody, rig.r},
		{"direct oauth link", http.MethodGet, "/auth/oauth/mock/link", "", rig.r},
		{"direct send-verification", http.MethodPost, "/auth/send-verification", "", rig.r},
	} {
		opts := []reqOption{sessCookie}
		if tc.body != "" {
			opts = append(opts, withContentType("application/json"))
		}
		if w := serveReq(tc.h, tc.method, tc.path, strings.NewReader(tc.body), opts...); w.Code != http.StatusUnauthorized {
			t.Errorf("SECURITY: [softdelete-session] %s admitted soft-deleted user: %d", tc.name, w.Code)
		}
	}
}

func assertSoftDeletedChallengeAndResetRefused(t *testing.T, rig *multiPluginRig, resetTok string) {
	t.Helper()
	w := serveJSON(rig.withMW, http.MethodPost, "/auth/2fa/challenge", map[string]string{"code": totpNow(rig.totpSecret)},
		withCookie(&http.Cookie{Name: "session_id", Value: rig.pendingSess.Token}))
	if w.Code != http.StatusUnauthorized || mintedSession(w) != "" {
		t.Errorf("SECURITY: [softdelete-2fa-challenge] status=%d cookie=%q", w.Code, mintedSession(w))
	}
	uid := rig.user.GetID()
	if ok, err := rig.users.SwapPassword(context.Background(), uid, rig.origHash, "new-hash"); err != nil || ok {
		t.Errorf("SECURITY: [softdelete-store] SwapPassword = (%v, %v)", ok, err)
	}
	wantCode(t, serveJSON(rig.r, http.MethodPost, "/auth/reset-password", map[string]string{"token": resetTok, "password": "brandnewpassword123"}), http.StatusNotFound)
	assertUserStoreOpsNotFound(t, rig.users, uid, "softdelete-store")
}

func assertUnstorablePasswordStoreRefused(t *testing.T, db *sql.DB, users *EntityUserStore) {
	t.Helper()
	const badID = "id\x00tail"
	_ = mustOK(db.Exec(`INSERT INTO users (id, email, password_hash, password_set, email_verified) VALUES (?, 'bad@example.com', 'h0', 1, 1)`, badID))(t)
	if ok, err := users.SwapPassword(context.Background(), badID, "h0", "h1"); ok || !errors.Is(err, ErrUserNotFound) {
		t.Errorf("SECURITY: [unstorable-store] SwapPassword = (%v, %v)", ok, err)
	}
	assertUserStoreOpsNotFound(t, users, badID, "unstorable-store")
}

func TestMeAndLogoutBoundToPrincipal(t *testing.T) {
	ctx := context.Background()
	g := newTwoFASplitRig(t)
	_, tokens, _ := newTokenTestDB(t)
	_, attackerJWT, _ := g.login("attacker")
	victimSess, _, _ := g.login("victim")
	attackerSess, _, _ := g.login("attacker")

	jwtWrapped := RequireAuth(g.mgr.JWT())(g.r)
	if w := serveReq(jwtWrapped, http.MethodGet, "/auth/me", nil, withBearer(attackerJWT), withReqHeader("Cookie", "session_id="+victimSess)); w.Code == http.StatusOK {
		t.Errorf("SECURITY: [me-principal] GET /auth/me answered 200 under attacker JWT")
	}
	serveReq(jwtWrapped, http.MethodPost, "/auth/logout", nil, withBearer(attackerJWT), withReqHeader("Cookie", "session_id="+victimSess))
	mustNoErr(t, func() error { _, e := g.mgr.SessionStore().Get(ctx, victimSess); return e }())

	serveReq(SessionMiddleware(g.mgr)(g.r), http.MethodPost, "/auth/logout", nil, withReqHeader("Cookie", "session_id="+attackerSess+"; session_id="+victimSess))
	if _, err := g.mgr.SessionStore().Get(ctx, victimSess); err != nil {
		t.Errorf("SECURITY: [logout-principal] attacker logout revoked victim session")
	}
	if _, err := g.mgr.SessionStore().Get(ctx, attackerSess); err == nil {
		t.Errorf("attacker's own session was not revoked on logout")
	}

	victimTok, _, err := IssueToken(ctx, tokens, TokenSpec{Name: "narrow", OwnerKind: OwnerKindUser, OwnerID: g.victim.GetID(), Scopes: []string{"posts:read"}})
	mustNoErr(t, err)
	freshVictim, _, _ := g.login("victim")
	tokWrapped := SessionMiddleware(g.mgr)(TokenMiddleware(g.mgr.UserStore(), nil, tokens)(g.r))
	assertDelegatedBlockedOnMeLogout(t, g, tokWrapped, freshVictim, "api-token", withBearer(victimTok))
	assertDelegatedBlockedOnMeLogout(t, g, g.r, freshVictim, "embed", withCtx(func(context.Context) context.Context { return handler.SetUser(grantCtx(t), g.victim) }))
}

func assertDelegatedBlockedOnMeLogout(t *testing.T, g *twofaSplitRig, h http.Handler, victimSess, label string, caller reqOption) {
	t.Helper()
	for _, tc := range []struct{ method, path string }{{http.MethodGet, "/auth/me"}, {http.MethodPost, "/auth/logout"}} {
		wantCode(t, serveReq(h, tc.method, tc.path, nil, withReqHeader("Cookie", "session_id="+victimSess), caller), http.StatusUnauthorized)
	}
	if _, err := g.mgr.SessionStore().Get(context.Background(), victimSess); err != nil {
		t.Errorf("SECURITY: [delegated-session-route] refused %s logout revoked victim session", label)
	}
}

func TestRequireAuthClearsSessionAssurance(t *testing.T) {
	manager, twofa, sessions, user := newInProcessAssuranceRig(t)
	mustNoErr(t, twofa.store.SetTwoFA(t.Context(), user.GetID(), &TwoFAState{Enabled: true}))
	sess := mustOK(sessions.Create(t.Context(), user.GetID(), time.Hour))(t)
	mustNoErr(t, sessions.MarkTwoFactorVerified(t.Context(), sess.Token))
	jwtTok := mustOK(manager.JWT().GenerateToken(user))(t)

	inProc := inProcessAssuranceApp(manager, twofa).InProcessHandler()
	wantCode(t, serveReq(inProc, http.MethodGet, "/protected", nil, withCtx(func(context.Context) context.Context { return inProcessOuterContext(t, manager, sess.Token) })), http.StatusNoContent)

	var captured context.Context
	chain := SessionMiddleware(manager)(RequireAuth(manager.JWT())(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { captured = r.Context() })))
	w := serveReq(chain, http.MethodGet, "/api", nil, withCookie(&http.Cookie{Name: manager.Config().SessionCookie, Value: sess.Token}), withBearer(jwtTok))
	if captured == nil {
		t.Fatalf("chain did not reach handler (code=%d)", w.Code)
	}
	mustNoErr(t, sessions.Delete(t.Context(), sess.Token))
	refreshed, ok := handler.RecheckPrincipal(captured)
	if !ok {
		t.Fatal("JWT RecheckPrincipal unexpectedly failed")
	}
	if rec := serveReq(inProc, http.MethodGet, "/protected", nil, withCtx(func(context.Context) context.Context { return refreshed })); rec.Code == http.StatusNoContent {
		t.Errorf("SECURITY: [jwt-assurance-leak] RequireAuth retained outer 2FA assurance (%d)", rec.Code)
	}
}

func assertDelegatedRouteRefused(t *testing.T, h http.Handler, label, method, path, body, cookie string, opt reqOption) {
	t.Helper()
	opts := []reqOption{withReqHeader("Sec-Fetch-Site", "same-origin"), withCookie(&http.Cookie{Name: "session_id", Value: cookie}), opt}
	if body != "" {
		opts = append(opts, withContentType("application/json"))
	}
	if w := serveReq(h, method, path, strings.NewReader(body), opts...); w.Code != http.StatusUnauthorized {
		t.Errorf("SECURITY: [delegated-route] %s on %s %s answered %d, want 401", label, method, path, w.Code)
	}
}

func assertDelegatedStateIntact(t *testing.T, rig *multiPluginRig, mailer *recordingMailer) {
	t.Helper()
	ctx := context.Background()
	if st, _ := rig.twofaStore.GetTwoFA(ctx, rig.user.GetID()); st == nil || !st.Enabled {
		t.Errorf("SECURITY: [delegated-route] delegated caller disabled 2FA")
	}
	if cred, _ := rig.pkStore.GetPasskey(ctx, rig.credID); cred.Name != "Original Key" {
		t.Errorf("SECURITY: [delegated-route] delegated caller renamed passkey to %q", cred.Name)
	}
	if mailer.count() != 0 {
		t.Errorf("SECURITY: [delegated-route] delegated caller sent verification email")
	}
	if verified, _ := rig.users.IsEmailVerified(ctx, rig.user.GetID()); verified {
		t.Errorf("SECURITY: [delegated-route] delegated caller marked email verified")
	}
}

func TestDelegatedCallersRefusedOnAuth(t *testing.T) {
	ctx := context.Background()
	_, tokens, _ := newTokenTestDB(t)
	verifyTokens, mailer := NewMemoryMagicLinkTokenStore(), &recordingMailer{}
	rl := &RateLimiterConfig{MaxAttempts: 1000, Window: time.Minute, BlockDuration: time.Minute}
	verify := NewEmailVerificationPlugin(EmailVerificationConfig{
		BaseURL: "https://example.com", EmailSender: mailer, TokenStore: verifyTokens, RateLimit: rl, VerifyRateLimit: rl,
	})
	rig := newMultiPluginSessionRig(t, "alice@example.com", "", verify)
	rawTok := mustOK(createPurposeToken(ctx, verifyTokens, purposeVerify, rig.user.GetID(), time.Hour))(t)
	plainTok, _, err := IssueToken(ctx, tokens, TokenSpec{Name: "read-only", OwnerKind: OwnerKindUser, OwnerID: rig.user.GetID(), Scopes: []string{"posts:read"}})
	mustNoErr(t, err)
	callers := []struct {
		name string
		h    http.Handler
		opt  reqOption
	}{
		{"api-token", SessionMiddleware(rig.mgr)(TokenMiddleware(rig.users, nil, tokens)(rig.r)), withBearer(plainTok)},
		{"embed", rig.r, withCtx(func(context.Context) context.Context { return handler.SetUser(grantCtx(t), rig.user) })},
	}
	routes := []struct{ name, method, path, body, cookie string }{
		{"2fa disable", http.MethodPost, "/auth/2fa/disable", "", rig.fullSess.Token},
		{"2fa backup-codes", http.MethodPost, "/auth/2fa/backup-codes", "", rig.fullSess.Token},
		{"2fa challenge", http.MethodPost, "/auth/2fa/challenge", `{"code":"` + totpNow(rig.totpSecret) + `"}`, rig.pendingSess.Token},
		{"passkey list", http.MethodGet, "/auth/passkey/list", "", rig.fullSess.Token},
		{"passkey rename", http.MethodPost, "/auth/passkey/rename", `{"id":"` + b64url.EncodeToString(rig.credID) + `","name":"Pwned"}`, rig.fullSess.Token},
		{"oauth link", http.MethodGet, "/auth/oauth/mock/link", "", rig.fullSess.Token},
		{"send-verification", http.MethodPost, "/auth/send-verification", "", rig.fullSess.Token},
		{"verify-email", http.MethodGet, "/auth/verify-email?token=" + verify.linkToken(rawTok, "alice@example.com"), "", rig.fullSess.Token}, // not-a-secret: the rig's own signed link
	}
	for _, caller := range callers {
		for _, tc := range routes {
			assertDelegatedRouteRefused(t, caller.h, caller.name, tc.method, tc.path, tc.body, tc.cookie, caller.opt)
		}
	}
	assertDelegatedStateIntact(t, rig, mailer)
}

// ─── SSE event stream revocation ────────────────────────────────────────────

type revocationStreamRecorder struct {
	*httptest.ResponseRecorder
	flushed     chan struct{}
	onSubscribe func()
}

func (r *revocationStreamRecorder) Flush() {
	r.ResponseRecorder.Flush()
	if f := r.onSubscribe; f != nil {
		r.onSubscribe = nil
		f()
	}
	r.flushed <- struct{}{}
}

type eventCredSetup func(t *testing.T, r *authRig, db *sql.DB, u User, req *http.Request) (func(http.Handler) http.Handler, func())

func setupSessionEventCred(t *testing.T, r *authRig, _ *sql.DB, u User, req *http.Request) (func(http.Handler) http.Handler, func()) {
	sess, c := r.mintSession(u.GetID())
	req.AddCookie(c)
	return SessionMiddleware(r.mgr), func() { mustNoErr(t, r.sessions.Delete(context.Background(), sess.Token)) }
}

func setupTokenEventCred(t *testing.T, r *authRig, db *sql.DB, u User, req *http.Request) (func(http.Handler) http.Handler, func()) {
	tokens := mustOK(NewSQLAPITokenStore(db))(t)
	tok, rec, err := IssueToken(context.Background(), tokens, TokenSpec{Name: "t", OwnerKind: OwnerKindUser, OwnerID: u.GetID(), Scopes: []string{"docs:read"}})
	mustNoErr(t, err)
	req.Header.Set("Authorization", "Bearer "+tok)
	return TokenMiddleware(r.users, nil, tokens), func() { mustNoErr(t, tokens.Revoke(context.Background(), rec.ID, OwnerKindUser, u.GetID())) }
}

func setupJWTEventCred(t *testing.T, r *authRig, _ *sql.DB, u User, req *http.Request) (func(http.Handler) http.Handler, func()) {
	req.Header.Set("Authorization", "Bearer "+mustOK(r.mgr.JWT().GenerateToken(u))(t))
	return RequireAuth(r.mgr.JWT()), func() {
		r.users.mu.Lock()
		delete(r.users.byID, u.GetID())
		delete(r.users.users, u.GetEmail())
		r.users.mu.Unlock()
	}
}

type eventRevocationCase struct {
	name, revokeName string
	setupCred        eventCredSetup
	entityMod        func(*entity.EntityConfig)
	wrapStream       func(http.Handler) (http.Handler, context.Context)
	dropRole         func(drop func()) func()
}

func runEventStreamRevocationCase(t *testing.T, c eventRevocationCase) {
	t.Helper()
	r := newAuthRig(t, rigCore())
	user := r.seedUser("reader@example.com", "password123")
	db := sqltest.OpenMemory(t)
	_ = mustOK(db.Exec(`CREATE TABLE docs (id TEXT PRIMARY KEY, body TEXT)`))(t)
	cfg := entity.EntityConfig{Fields: []schema.Field{{Name: "body", Type: schema.String}}}
	if c.entityMod != nil {
		c.entityMod(&cfg)
	}
	ch := crud.NewCrudHandler(entity.Define("docs", cfg.WithTimestamps(false)), db).WithJSONCase(crud.CaseSnake).WithEventStreamReauth(time.Second)
	ch.Events = event.NewEventBus()

	var mu sync.Mutex
	assigned := map[string][]string{user.GetID(): {"reader"}}
	rolesFn := func(ctx context.Context) []string {
		u := GetCurrentUser(ctx)
		if u == nil {
			return nil
		}
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), assigned[u.GetID()]...)
	}
	policy := access.NewRolePolicy()
	mustNoErr(t, policy.Grant("reader", "docs:read"))
	req := httptest.NewRequest(http.MethodGet, "/docs/_events", nil)
	authn, revoke := c.setupCred(t, r, db, user, req)
	if c.dropRole != nil {
		revoke = c.dropRole(func() {
			mu.Lock()
			assigned[user.GetID()] = nil
			mu.Unlock()
		})
	}
	streamH, emitCtx := access.Middleware(policy, rolesFn)(ch.EventStream()), context.Background()
	if c.wrapStream != nil {
		streamH, emitCtx = c.wrapStream(streamH)
	}
	assertStreamClosesOnRevoke(t, authn(streamH), req, ch, emitCtx, revoke, c.revokeName)
}

func assertStreamClosesOnRevoke(t *testing.T, streamH http.Handler, req *http.Request, ch *crud.CrudHandler, emitCtx context.Context, revoke func(), revokeName string) {
	t.Helper()
	sctx, cancel := context.WithCancel(req.Context())
	defer cancel()
	rec := &revocationStreamRecorder{
		ResponseRecorder: httptest.NewRecorder(),
		flushed:          make(chan struct{}, 4),
		onSubscribe: func() {
			ch.EmitEvent(emitCtx, event.EntityCreated, map[string]any{"id": "d-before", "body": "before-revoke"})
		},
	}
	done := make(chan struct{})
	go func() { streamH.ServeHTTP(rec, req.WithContext(sctx)); close(done) }()
	defer func() { cancel(); <-done }()
	for range 2 {
		select {
		case <-rec.flushed:
		case <-done:
			t.Fatalf("stream closed before pre-revocation write: %q", rec.Body.String())
		case <-time.After(3 * time.Second):
			t.Fatal("stream timed out waiting for pre-revocation write")
		}
	}
	revoke()
	ch.EmitEvent(emitCtx, event.EntityCreated, map[string]any{"id": "d-after", "body": "after-revoke-secret"})
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		cancel()
		<-done
		t.Errorf("SECURITY: stream still open 3s after %s was revoked", revokeName)
	}
	if body := rec.Body.String(); !strings.Contains(body, "before-revoke") || strings.Contains(body, "after-revoke-secret") {
		t.Errorf("SECURITY: unexpected stream body after %s revoke: %q", revokeName, body)
	}
}

func TestEventStreamClosesOnRevocation(t *testing.T) {
	withRead := func(c *entity.EntityConfig) {
		c.Exposure = &entity.ExposureConfig{Access: entity.AccessControl{Read: "docs:read"}}
	}
	withReadTenant := func(c *entity.EntityConfig) { withRead(c); c.Scope = &entity.ScopeConfig{MultiTenant: true} }
	wrapTenant := func(h http.Handler) (http.Handler, context.Context) {
		return tenant.ResolveMiddleware(func(ctx context.Context) string {
			if GetCurrentUser(ctx) == nil {
				return ""
			}
			return "tenant-a"
		})(h), tenant.SetTenantID(context.Background(), "tenant-a")
	}
	for _, c := range []eventRevocationCase{
		{name: "session-deleted", revokeName: "session", setupCred: setupSessionEventCred},
		{name: "session-deleted-access", revokeName: "session", setupCred: setupSessionEventCred, entityMod: withRead},
		{name: "session-deleted-tenant", revokeName: "session", setupCred: setupSessionEventCred, entityMod: withReadTenant, wrapStream: wrapTenant},
		{name: "role-dropped", revokeName: "role", setupCred: setupSessionEventCred, entityMod: withRead, dropRole: func(drop func()) func() { return drop }},
		{name: "token-revoked", revokeName: "token", setupCred: setupTokenEventCred},
		{name: "jwt-user-deleted", revokeName: "user", setupCred: setupJWTEventCred},
	} {
		t.Run(c.name, func(t *testing.T) { runEventStreamRevocationCase(t, c) })
	}
}
