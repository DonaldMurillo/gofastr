package auth

import (
	"bytes"
	"context"
	"errors"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

// ─── shared test doubles, managers & error helpers ──────────────────────────

func mustNoErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func mustOK[T any](v T, err error) func(*testing.T) T {
	return func(t *testing.T) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

type fakeSessionStore struct {
	get func(ctx context.Context, token string) (*Session, error)
}

func (f *fakeSessionStore) Create(context.Context, string, time.Duration) (*Session, error) {
	return nil, errors.New("not used")
}
func (f *fakeSessionStore) Get(ctx context.Context, token string) (*Session, error) {
	return f.get(ctx, token)
}
func (f *fakeSessionStore) Delete(context.Context, string) error { return nil }
func (f *fakeSessionStore) Cleanup(context.Context) (int, error) { return 0, nil }

type fakeUserStore struct {
	findByID func(ctx context.Context, id string) (User, error)
}

func (f *fakeUserStore) FindByEmail(context.Context, string) (User, string, error) {
	return nil, "", ErrUserNotFound
}
func (f *fakeUserStore) FindByID(ctx context.Context, id string) (User, error) {
	return f.findByID(ctx, id)
}
func (f *fakeUserStore) CreateUser(context.Context, string, string, []string) (User, error) {
	return nil, errors.New("not used")
}
func (f *fakeUserStore) UpdateRoles(context.Context, string, []string) error { return nil }

func newTestManagerWithStores(t *testing.T, sess SessionStore, user UserStore) *AuthManager {
	t.Helper()
	return newAuthRig(t, rigSessionStore(sess), rigUserStore(user), rigConfig(func(c *AuthConfig) {
		c.SessionTTL, c.SessionCookie = time.Hour, "test_session"
	})).mgr
}

func newMultiTenantTestMgr(t *testing.T) *AuthManager {
	t.Helper()
	db := sqltest.OpenMemory(t)
	return newAuthRig(t, rigCore(), rigConfig(func(c *AuthConfig) {
		c.JWTSecret = "tenant-test"
		c.UserStore = NewEntityUserStore(db, "users")
		c.SessionStore = NewEntitySessionStore(db, "sessions")
		c.SessionTTL, c.SessionCookie = time.Hour, "inner_tenant_session"
	})).mgr
}

// ─── session middleware: credential, multitenant, observability ──────────────

func TestSessionMiddlewareNamesTheSignIn(t *testing.T) {
	r := newAuthRig(t, rigConfig(func(c *AuthConfig) {
		c.JWTSecret, c.SessionCookie = "test", "s"
		c.UserStore, c.SessionStore = newMultiTenantTestMgr(t).UserStore(), NewMemorySessionStore()
	}))
	user := mustOK(r.mgr.UserStore().CreateUser(t.Context(), "alice@example.com", "x", nil))(t)
	name := func(token string) (got string) {
		opts := []reqOption{withCtx(func(ctx context.Context) context.Context {
			return handler.SetCredential(handler.SetUser(ctx, &BasicUser{ID: "outer"}), "outer")
		})}
		if token != "" {
			opts = append(opts, withCookie(&http.Cookie{Name: r.mgr.Config().SessionCookie, Value: token}))
		}
		serveReq(SessionMiddleware(r.mgr)(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
			got = handler.Credential(req.Context())
		})), http.MethodGet, "/", nil, opts...)
		return got
	}
	var names []string
	for range 2 {
		sess, _ := r.mintSession(user.GetID())
		n := name(sess.Token)
		if n == "" || n != name(sess.Token) || strings.Contains(n, sess.Token) {
			t.Fatalf("a sign-in is named %q", n)
		}
		names = append(names, n)
	}
	if names[0] == names[1] {
		t.Error("two sign-ins of one user have one name")
	}
	if n := name(""); n != "" {
		t.Errorf("an anonymous request keeps the name %q", n)
	}
}

func runInnerMiddlewareWithOuterUser(mgr *AuthManager, opts ...reqOption) User {
	outer := &BasicUser{ID: "outer-user", Email: "outer@example.com"}
	var seen User
	h := SessionMiddleware(mgr)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = GetCurrentUser(r.Context())
		w.WriteHeader(http.StatusOK)
	}))
	all := append([]reqOption{withCtx(func(ctx context.Context) context.Context { return handler.SetUser(ctx, outer) })}, opts...)
	serveReq(h, http.MethodGet, "/inner", nil, all...)
	return seen
}

func TestSessionMiddleware_ClearsUserOnAnonymousFallthrough(t *testing.T) {
	if seen := runInnerMiddlewareWithOuterUser(newMultiTenantTestMgr(t)); seen != nil {
		t.Errorf("IDENTITY LEAK: inner handler saw outer user %+v", seen)
	}
}

func TestSessionMiddleware_ClearsUserOnStoreError(t *testing.T) {
	mgr := newTestManagerWithStores(t,
		&fakeSessionStore{get: func(context.Context, string) (*Session, error) { return nil, ErrSessionNotFound }},
		&fakeUserStore{findByID: func(context.Context, string) (User, error) { return nil, ErrUserNotFound }},
	)
	if seen := runInnerMiddlewareWithOuterUser(mgr, withCookie(&http.Cookie{Name: mgr.Config().SessionCookie, Value: "anything"})); seen != nil {
		t.Errorf("IDENTITY LEAK on store-error: handler saw %+v", seen)
	}
}

func TestUnreadSessionIsNotNobody(t *testing.T) {
	away := errors.New("the database is away")
	session := func(context.Context, string) (*Session, error) { return &Session{UserID: "ana"}, nil }
	for name, c := range map[string]struct {
		session func(context.Context, string) (*Session, error)
		user    error
		known   bool
	}{
		"no such session":           {func(context.Context, string) (*Session, error) { return nil, ErrSessionNotFound }, nil, true},
		"no such user":              {session, ErrUserNotFound, true},
		"the session store is away": {func(context.Context, string) (*Session, error) { return nil, away }, nil, false},
		"the user store is away":    {session, away, false},
		"one cookie of two is unknown": {func(_ context.Context, token string) (*Session, error) {
			return nil, map[string]error{"a": away, "b": ErrSessionNotFound}[token]
		}, nil, false},
	} {
		mgr := newTestManagerWithStores(t, &fakeSessionStore{get: c.session},
			&fakeUserStore{findByID: func(context.Context, string) (User, error) { return nil, c.user }})
		cn := mgr.Config().SessionCookie
		var user User
		known := !c.known
		h := SessionMiddleware(mgr)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			user = GetCurrentUser(r.Context())
			_, known = handler.RecheckPrincipal(r.Context())
		}))
		serveReq(h, http.MethodGet, "/", nil, withCookies(&http.Cookie{Name: cn, Value: "a"}, &http.Cookie{Name: cn, Value: "b"}))
		if user != nil || known != c.known {
			t.Errorf("%s: user=%v known=%v, want nil/%v", name, user, known, c.known)
		}
	}
}

func runSessionMWWithLog(t *testing.T, sess SessionStore, user UserStore, level slog.Level, tok string) string {
	t.Helper()
	var sink bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&sink, &slog.HandlerOptions{Level: level}))
	mgr := newTestManagerWithStores(t, sess, user)
	h := SessionMiddleware(mgr, WithSessionLogger(logger))(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	serveReq(h, http.MethodGet, "/", nil, withCookie(&http.Cookie{Name: mgr.Config().SessionCookie, Value: tok}))
	return sink.String()
}

func TestSessionMiddleware_LogsStoreError(t *testing.T) {
	out := runSessionMWWithLog(t,
		&fakeSessionStore{get: func(context.Context, string) (*Session, error) { return nil, errors.New("connection refused") }},
		&fakeUserStore{findByID: func(context.Context, string) (User, error) { return nil, ErrUserNotFound }},
		slog.LevelDebug, "anything",
	)
	low := strings.ToLower(out)
	if !strings.Contains(low, "session") || !strings.Contains(low, "warn") || !strings.Contains(out, "connection refused") {
		t.Errorf("expected WARN session log with 'connection refused', got: %q", out)
	}
}

func TestSessionMiddleware_LogsUserStoreError(t *testing.T) {
	sess := &Session{Token: "tok", UserID: "u1", ExpiresAt: time.Now().Add(time.Hour)}
	out := runSessionMWWithLog(t,
		&fakeSessionStore{get: func(context.Context, string) (*Session, error) { return sess, nil }},
		&fakeUserStore{findByID: func(context.Context, string) (User, error) { return nil, errors.New("db pool drained") }},
		slog.LevelDebug, "tok",
	)
	if !strings.Contains(out, "db pool drained") {
		t.Errorf("user-store error not logged: %q", out)
	}
}

func TestSessionMiddleware_NotFoundIsNotLouder(t *testing.T) {
	out := runSessionMWWithLog(t,
		&fakeSessionStore{get: func(context.Context, string) (*Session, error) { return nil, ErrSessionNotFound }},
		&fakeUserStore{findByID: func(context.Context, string) (User, error) { return nil, ErrUserNotFound }},
		slog.LevelWarn, "expired",
	)
	if out != "" {
		t.Errorf("expired session emitted WARN-or-above noise: %q", out)
	}
}

func TestSessionMiddleware_PanicsOnNilUserStore(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic on nil UserStore")
		}
	}()
	_ = SessionMiddleware(New(AuthConfig{
		JWTSecret:    "x",
		SessionStore: &fakeSessionStore{get: func(context.Context, string) (*Session, error) { return nil, ErrSessionNotFound }},
	}))
}

func TestSessionMiddleware_PanicsOnNilManager(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic on nil mgr")
		}
	}()
	_ = SessionMiddleware(nil)
}

// ─── session rules & cookie shadowing ───────────────────────────────────────

func TestMemorySessionExpiredIsNotFound(t *testing.T) {
	st := NewMemorySessionStore()
	sess := mustOK(st.Create(context.Background(), "u1", time.Millisecond))(t)
	time.Sleep(5 * time.Millisecond)
	if _, err := st.Get(context.Background(), sess.Token); !errors.Is(err, ErrSessionNotFound) {
		t.Errorf("expired session Get = %v, want ErrSessionNotFound", err)
	}
}

func TestRequireSession_RedirectOnlyForHTML(t *testing.T) {
	h := RequireSession(WithRedirectOnFail("/login"))(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	rec := serveReq(h, http.MethodGet, "/x", nil, withReqHeader("Accept", "text/html;q=0.9, */*"))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Errorf("HTML request = %d %q, want 303 /login", rec.Code, rec.Header().Get("Location"))
	}
	wantCode(t, serveReq(h, http.MethodGet, "/x", nil, withReqHeader("Accept", "application/json")), http.StatusUnauthorized)
}

func TestRequireSessionRedirectsForSplitAccept(t *testing.T) {
	h := RequireSession(WithRedirectOnFail("/login"))(http.NotFoundHandler())
	rec := serveReq(h, http.MethodGet, "/x", nil, func(r *http.Request) {
		r.Header.Add("Accept", "application/json")
		r.Header.Add("Accept", "text/html")
	})
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || loc != "/login" {
		t.Errorf("split Accept: got %d %q, want 303 /login", rec.Code, loc)
	}
}

func TestRequestSessionPrefersRequestedKind(t *testing.T) {
	r := newAuthRig(t)
	full, cFull := r.mintSession("u1")
	pend, cPend := r.mintSession("u1")
	_ = r.sessions.(*MemorySessionStore).MarkPendingTwoFactor(context.Background(), pend.Token)
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	req.AddCookie(cFull)
	req.AddCookie(cPend)
	if s, err := r.mgr.requestSession(req, true); err != nil || s.Token != pend.Token {
		t.Errorf("preferPending picked %+v, %v", s, err)
	}
	if s, err := r.mgr.requestSession(req, false); err != nil || s.Token != full.Token {
		t.Errorf("non-pending picked %+v, %v", s, err)
	}
}

func TestRequireSessionMixedCaseHTML(t *testing.T) {
	h := RequireSession(WithRedirectOnFail("/login"))(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	for _, tc := range []struct {
		accept string
		want   int
	}{
		{"application/json, Text/HTML; charset=utf-8", http.StatusSeeOther},
		{"Application/XHTML+XML", http.StatusSeeOther},
		{"text/html;q=0", http.StatusSeeOther},
		{`application/json; profile="unterminated, text/html`, http.StatusSeeOther},
		{"", http.StatusUnauthorized},
		{"*/*", http.StatusUnauthorized},
	} {
		wantCode(t, serveReq(h, http.MethodGet, "/x", nil, withReqHeader("Accept", tc.accept)), tc.want)
	}
}

func TestSessionReadsTryEveryCookieCandidate(t *testing.T) {
	mgr := newMultiTenantTestMgr(t)
	user := mustOK(mgr.UserStore().(*EntityUserStore).CreateUser(context.Background(), "shadow@example.com", "x", nil))(t)
	sess := mustOK(mgr.SessionStore().Create(context.Background(), user.GetID(), time.Hour))(t)
	cn := mgr.Config().SessionCookie
	shadowed := withCookies(&http.Cookie{Name: cn, Value: "stale-token-from-a-dead-deployment"}, &http.Cookie{Name: cn, Value: sess.Token})
	core := NewCorePlugin()
	mustNoErr(t, core.Init(mgr))

	t.Run("SessionMiddleware", func(t *testing.T) {
		var seen User
		h := SessionMiddleware(mgr)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { seen = GetCurrentUser(r.Context()) }))
		serveReq(h, http.MethodGet, "/", nil, shadowed)
		if seen == nil || seen.GetID() != user.GetID() {
			t.Fatalf("valid session shadowed by stale duplicate: got %+v", seen)
		}
	})
	t.Run("me handler", func(t *testing.T) {
		wantCode(t, serveReq(http.HandlerFunc(core.meHandler()), http.MethodGet, "/auth/me", nil, shadowed), http.StatusOK)
	})
	t.Run("logout revokes every candidate", func(t *testing.T) {
		sess2 := mustOK(mgr.SessionStore().Create(context.Background(), user.GetID(), time.Hour))(t)
		serveReq(http.HandlerFunc(core.logoutHandler()), http.MethodPost, "/auth/logout", nil,
			withCookies(&http.Cookie{Name: cn, Value: sess.Token}, &http.Cookie{Name: cn, Value: sess2.Token}))
		for i, tok := range []string{sess.Token, sess2.Token} {
			if s, err := mgr.SessionStore().Get(context.Background(), tok); err == nil && s != nil {
				t.Errorf("logout left session %d alive", i+1)
			}
		}
	})
}

// ─── arrival hop writer & locale prefixes ───────────────────────────────────

type failingHopFlush struct{ *httptest.ResponseRecorder }

func (failingHopFlush) FlushError() error { return io.ErrClosedPipe }

func TestArrivalWriterFlushResult(t *testing.T) {
	w := &arrivalHopWriter{ResponseWriter: failingHopFlush{httptest.NewRecorder()}}
	if err := http.NewResponseController(w).Flush(); err != io.ErrClosedPipe || !w.wrote {
		t.Fatalf("flush = %v, wrote = %t", err, w.wrote)
	}
	w.hopped = true
	mustNoErr(t, http.NewResponseController(w).Flush())
}

func underLocalePrefix(t *testing.T, h http.Handler) http.Handler {
	t.Helper()
	cat := i18n.NewMapCatalog()
	cat.Set("es", oauthHopContinue.Key(), i18n.Message{Text: "Continuar"})
	app := framework.NewApp(framework.WithI18n(i18n.NewTranslator(cat, "en")), framework.WithLocalePrefixes())
	app.Router().NotFound(h)
	return app.Router()
}

type linkHopPages struct{ *recordPages }

func (linkHopPages) Hop(w http.ResponseWriter, _ *http.Request, d HopPageData) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, `<!doctype html><title>hop</title><a href="`+html.EscapeString(d.Target)+`">go</a>`)
}

var (
	hopBodyURL    = regexp.MustCompile(`(?:href="|http-equiv="refresh" content="0;url=)([^"]*)"`)
	hopRefreshURL = regexp.MustCompile(`^0;url=(.*)$`)
)

func hopBodyURLs(body string) []string {
	var urls []string
	for _, b := range hopBodyURL.FindAllStringSubmatch(body, -1) {
		urls = append(urls, html.UnescapeString(b[1]))
	}
	return urls
}

func assertAllHopURLsEqual(t *testing.T, w *httptest.ResponseRecorder, want, label string) {
	t.Helper()
	m := hopRefreshURL.FindStringSubmatch(w.Header().Get("Refresh"))
	if w.Code != http.StatusOK || m == nil {
		t.Fatalf("got %d Refresh %q, want hop page: %s", w.Code, w.Header().Get("Refresh"), w.Body.String())
	}
	urls := append([]string{m[1]}, hopBodyURLs(w.Body.String())...)
	if len(urls) < 2 {
		t.Fatalf("hop page carries no URL: %s", w.Body.String())
	}
	for _, u := range urls {
		if u != want {
			t.Fatalf("%s = %q, want %q\nRefresh: %s\n%s", label, u, want, w.Header().Get("Refresh"), w.Body.String())
		}
	}
}

type localeHopSite struct {
	name  string
	build func(t *testing.T, pages Pages) (http.Handler, *http.Request, string)
}

func crossSiteNavReq(target string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, target, nil)
	for k, v := range navigation("cross-site") {
		req.Header[k] = v
	}
	return req
}

func localeHopSites() []localeHopSite {
	verifyLink := func(t *testing.T, pages Pages) (*claimRig, string) {
		c := newClaimRig(t)
		c.mgr.config.Pages = pages
		const email, pw = "owner@example.com", "owner-chosen-pw-1"
		c.json("/auth/register", map[string]string{"email": email, "password": pw}, "")
		wantCode(t, c.json("/auth/send-verification", map[string]string{}, c.login(email, pw)), http.StatusOK)
		_, body := c.verifies.snapshot()
		return c, "/auth/verify-email?token=" + url.QueryEscape(extractTokenFromBody(body))
	}
	return []localeHopSite{
		{"session arrival", func(t *testing.T, pages Pages) (http.Handler, *http.Request, string) {
			r := newAuthRig(t, rigCore(), rigConfig(func(c *AuthConfig) { c.Pages = pages }))
			const target = "/app/orders?status=open&q=two%20words"
			return SessionMiddleware(r.mgr, WithSessionLogger(nil))(RequireSession()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, "orders")
			}))), crossSiteNavReq(target), target
		}},
		{"email verification", func(t *testing.T, pages Pages) (http.Handler, *http.Request, string) {
			c, link := verifyLink(t, pages)
			return c.r, crossSiteNavReq(link), link
		}},
		{"email verification without fetch metadata", func(t *testing.T, pages Pages) (http.Handler, *http.Request, string) {
			c, link := verifyLink(t, pages)
			return c.r, httptest.NewRequest(http.MethodGet, link, nil), link + "&gofastr_hop=1"
		}},
		{"oauth sign-in callback", func(t *testing.T, pages Pages) (http.Handler, *http.Request, string) {
			prov := &hookOAuthProvider{name: "mock", authURL: "https://idp.example/authorize", token: &OAuth2Token{AccessToken: "at"}, info: &OAuth2UserInfo{ID: "idp-1", Email: "new@example.com", EmailVerified: true}}
			r := newAuthRig(t,
				rigConfig(func(c *AuthConfig) { c.SessionTTL = time.Hour; c.UserStore = newLinkingUserStore(); c.Pages = pages }),
				rigPlugins(NewOAuth2Plugin(OAuth2Config{Providers: map[string]OAuth2Provider{"mock": prov}, StateSecret: "test-secret-key-state"})),
			)
			req := startedFlow(t, r.router)
			req.Header.Set("Sec-Fetch-Site", "cross-site")
			return r.router, req, "/"
		}},
		{"oauth link callback", func(t *testing.T, pages Pages) (http.Handler, *http.Request, string) {
			_, r, store, mgr := linkFixture(t, &OAuth2UserInfo{ID: "prov", Email: "owner@example.com", Provider: "stub", EmailVerified: true})
			mgr.config.Pages = pages
			sess := mustOK(mgr.SessionStore().Create(context.Background(), store.preExistingUser("owner@example.com").GetID(), time.Hour))(t)
			w := serveReq(r, http.MethodGet, "/auth/oauth/stub/link", nil, withCookie(&http.Cookie{Name: "session_id", Value: sess.Token}))
			loc, _ := url.Parse(w.Header().Get("Location"))
			target := "/auth/oauth/stub/callback?state=" + url.QueryEscape(loc.Query().Get("state")) + "&code=c"
			req := crossSiteNavReq(target)
			for _, c := range w.Result().Cookies() {
				req.AddCookie(c)
			}
			return r, req, target
		}},
	}
}

func checkLocaleHopVariant(t *testing.T, site localeHopSite, pages Pages) {
	t.Helper()
	h, req, want := site.build(t, pages)
	plain := httptest.NewRecorder()
	h.ServeHTTP(plain, req.Clone(req.Context()))
	assertAllHopURLsEqual(t, plain, want, "unprefixed hop URL")

	h, req, want = site.build(t, pages)
	req.URL.Path = "/es" + req.URL.Path
	rec := httptest.NewRecorder()
	underLocalePrefix(t, h).ServeHTTP(rec, req)
	assertAllHopURLsEqual(t, rec, "/es"+strings.TrimSuffix(want, "/"), "hop URL under /es")
}

func TestHopKeepsLocalePrefix(t *testing.T) {
	variants := []struct {
		name  string
		pages Pages
	}{{"plain page", nil}, {"host page", linkHopPages{&recordPages{}}}}
	for _, site := range localeHopSites() {
		for _, pv := range variants {
			t.Run(site.name+"/"+pv.name, func(t *testing.T) { checkLocaleHopVariant(t, site, pv.pages) })
		}
	}
}

func TestPrefixedHopIsNoOpenRedirect(t *testing.T) {
	r := newAuthRig(t, rigCore())
	h := underLocalePrefix(t, SessionMiddleware(r.mgr, WithSessionLogger(nil))(RequireSession()(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))))
	hops := 0
	for _, path := range []string{"/es//evil.example/x", "/es/%2Fevil.example/x", `/es/\evil.example/x`, "/es/https:/evil.example"} {
		req := crossSiteNavReq("/")
		req.URL.Path = path
		if strings.Contains(path, "%2F") {
			req.URL.Path, req.URL.RawPath = "/es//evil.example/x", path
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		for _, u := range append(hopBodyURLs(rec.Body.String()), strings.TrimPrefix(rec.Header().Get("Refresh"), "0;url=")) {
			if u == "" {
				continue
			}
			hops++
			if !strings.HasPrefix(u, "/es/") || strings.HasPrefix(u, "/es//") {
				t.Errorf("SECURITY: %q hopped to %q (status %d)", path, u, rec.Code)
			}
		}
	}
	if hops == 0 {
		t.Fatal("no path hopped")
	}
}
