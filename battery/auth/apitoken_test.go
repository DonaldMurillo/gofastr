package auth

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

// ─── shared API token test fixtures ─────────────────────────────────────────

func newTokenTestDB(t *testing.T) (*sql.DB, *SQLAPITokenStore, *SQLServiceAccountStore) {
	t.Helper()
	db := sqltest.OpenMemory(t)
	ts, err := NewSQLAPITokenStore(db)
	pkMust(t, err)
	ss, err := NewSQLServiceAccountStore(db)
	pkMust(t, err)
	return db, ts, ss
}

type staticUserStore struct{ byID map[string]User }

func (s *staticUserStore) FindByEmail(context.Context, string) (User, string, error) {
	return nil, "", ErrUserNotFound
}
func (s *staticUserStore) FindByID(_ context.Context, id string) (User, error) {
	if u, ok := s.byID[id]; ok {
		return u, nil
	}
	return nil, ErrUserNotFound
}
func (s *staticUserStore) CreateUser(context.Context, string, string, []string) (User, error) {
	return nil, ErrEmailTaken
}
func (s *staticUserStore) UpdateRoles(context.Context, string, []string) error { return nil }

func tokSingleUser(id string) *staticUserStore {
	return &staticUserStore{byID: map[string]User{id: &BasicUser{ID: id, Email: id + "@example.com", Roles: []string{"user"}}}}
}

func bearerRequest(method, target, plaintext, body string) *http.Request {
	var r *http.Request
	if body != "" {
		r = httptest.NewRequest(method, target, strings.NewReader(body))
	} else {
		r = httptest.NewRequest(method, target, nil)
	}
	r.Header.Set("Authorization", "Bearer "+plaintext)
	return r
}

func bearerRequestWithJSON(method, target, body string) *http.Request {
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	return r
}

func tokMustIssue(t *testing.T, ts APITokenStore, spec TokenSpec) (string, APIToken) {
	t.Helper()
	pt, rec, err := IssueToken(context.Background(), ts, spec)
	pkMust(t, err)
	return pt, rec
}

func tokPluginRig(t *testing.T, ts APITokenStore) *TokensPlugin {
	t.Helper()
	p := NewTokensPlugin(ts)
	pkMust(t, p.Init(newAuthRig(t, rigUserStore(nil)).mgr))
	return p
}

func tokServeCtx(h http.Handler, method, target, body string, ctxFn func(context.Context) context.Context) *httptest.ResponseRecorder {
	var opts []reqOption
	if body != "" {
		opts = append(opts, withContentType("application/json"))
	}
	if ctxFn != nil {
		opts = append(opts, withCtx(ctxFn))
	}
	return serveReq(h, method, target, strings.NewReader(body), opts...)
}

func tokServeUser(h http.Handler, method, target, body string, u User) *httptest.ResponseRecorder {
	return tokServeCtx(h, method, target, body, func(ctx context.Context) context.Context { return handler.SetUser(ctx, u) })
}

func tokServeDelete(p *TokensPlugin, id string, u User) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodDelete, "/auth/tokens/"+id, nil)
	req.SetPathValue("id", id)
	rec := httptest.NewRecorder()
	p.revokeTokenHandler().ServeHTTP(rec, req.WithContext(handler.SetUser(req.Context(), u)))
	return rec
}

type tokProbe struct {
	user           User
	scopes         []string
	scopesOK, idOK bool
	id             string
}

func tokProbeMW(mw func(http.Handler) http.Handler, req *http.Request) tokProbe {
	var p tokProbe
	mw(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		p.user = GetCurrentUser(r.Context())
		p.scopes, p.scopesOK = TokenScopes(r.Context())
		p.id, p.idOK = TokenID(r.Context())
	})).ServeHTTP(httptest.NewRecorder(), req)
	return p
}

func tokServeScopes(h http.Handler, method, path string, scopes []string) int {
	var opts []reqOption
	if scopes != nil {
		opts = append(opts, withCtx(func(ctx context.Context) context.Context { return context.WithValue(ctx, tokenScopesKey{}, scopes) }))
	}
	return serveReq(h, method, path, nil, opts...).Code
}

func driveAPIScopes(t *testing.T, prefix, method, path string, scopes []string) int {
	t.Helper()
	h := RequireAPIScopes(prefix)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	return tokServeScopes(h, method, path, scopes)
}

func tokWaitLastUsed(t *testing.T, db *sql.DB, id string) *time.Time {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		var raw any
		pkMust(t, db.QueryRow("SELECT last_used_at FROM auth_api_tokens WHERE id = $1", id).Scan(&raw))
		if p := timePtrFromRaw(raw); p != nil {
			return p
		}
	}
	t.Fatal("last_used_at never set within timeout")
	return nil
}

func tokMustExecSQL(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	_, err := db.ExecContext(context.Background(), q, args...)
	pkMust(t, err)
}

// ─── IssueToken & SQL stores ────────────────────────────────────────────────

func TestIssueToken_ValidatesSpec(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	big := make([]string, 33)
	for i := range big {
		big[i] = "posts:read"
	}
	for _, tc := range []struct {
		name string
		spec TokenSpec
		want string
	}{
		{"empty name", TokenSpec{OwnerKind: "user", OwnerID: "u1"}, "name"},
		{"bad owner kind", TokenSpec{Name: "n", OwnerKind: "alien", OwnerID: "u1"}, "owner_kind"},
		{"empty owner id", TokenSpec{Name: "n", OwnerKind: "user"}, "owner_id"},
		{"bad scope format", TokenSpec{Name: "n", OwnerKind: "user", OwnerID: "u1", Scopes: []string{"nope"}}, "scope"},
		{"too many scopes", TokenSpec{Name: "n", OwnerKind: "user", OwnerID: "u1", Scopes: big}, "scopes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := IssueToken(context.Background(), ts, tc.spec)
			pkWantErrSub(t, err, tc.want)
		})
	}
}

func TestIssueToken_WildcardScopesIssuable(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	for _, scopes := range [][]string{{"*:*"}, {"*:read"}, {"posts:*"}} {
		if pt, _ := tokMustIssue(t, ts, TokenSpec{Name: "n", OwnerKind: "user", OwnerID: "u1", Scopes: scopes}); pt == "" {
			t.Fatalf("IssueToken(scopes=%v) returned empty plaintext", scopes)
		}
	}
}

func TestIssueToken_PlaintextFormat(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	pt, rec := tokMustIssue(t, ts, TokenSpec{Name: "ci", OwnerKind: "user", OwnerID: "u1", Scopes: []string{"posts:read"}})
	if !strings.HasPrefix(pt, TokenPrefix) || len(pt) != 45 || len(rec.Prefix) != tokenPrefixLen || rec.Prefix != pt[:tokenPrefixLen] {
		t.Fatalf("plaintext=%q (len=%d) prefix=%q", pt, len(pt), rec.Prefix)
	}
}

func TestSQLAPIToken_FindByHash(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	ctx := context.Background()
	pt, rec := tokMustIssue(t, ts, TokenSpec{Name: "t", OwnerKind: "user", OwnerID: "u1", Scopes: []string{"a:b"}})
	if got, err := ts.FindByHash(ctx, sha256hex(pt)); err != nil || got == nil || got.ID != rec.ID || got.Name != rec.Name || len(got.Scopes) != 1 || got.Scopes[0] != "a:b" {
		t.Fatalf("FindByHash = %+v, %v", got, err)
	}
	if other, err := ts.FindByHash(ctx, sha256hex("gfsk_nope_no_real_token_here")); err != nil || other != nil {
		t.Errorf("unknown hash = %v, %v; want nil,nil", other, err)
	}
}

func TestSQLServiceAccount_CreateGet(t *testing.T) {
	_, _, ss := newTokenTestDB(t)
	ctx, sa := context.Background(), NewServiceAccount("deploy-bot", []string{"admin", "deploy"})
	pkMust(t, ss.Create(ctx, sa))
	if got, err := ss.Get(ctx, sa.ID); err != nil || got == nil || got.Name != "deploy-bot" || len(got.Roles) != 2 {
		t.Fatalf("Get = %+v, %v", got, err)
	}
	_, err := ss.Get(ctx, "missing")
	pkMust(t, err)
}

func TestRevoke_IdempotentAndOwnerScoped(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	ctx := context.Background()
	_, rec := tokMustIssue(t, ts, TokenSpec{Name: "t", OwnerKind: "user", OwnerID: "alice"})
	pkMust(t, ts.Revoke(ctx, rec.ID, "user", "alice"))
	pkMust(t, ts.Revoke(ctx, rec.ID, "user", "alice"))
	pkWantErrIs(t, ts.Revoke(ctx, rec.ID, "user", "bob"), ErrTokenNotFound)
}

// ─── middleware, identity, branding & management ────────────────────────────

func TestTokenMiddleware_AuthUser(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	pt, _ := tokMustIssue(t, ts, TokenSpec{Name: "t", OwnerKind: "user", OwnerID: "alice", Scopes: []string{"posts:read"}})
	if p := tokProbeMW(TokenMiddleware(tokSingleUser("alice"), nil, ts), bearerRequest("GET", "/x", pt, "")); p.user == nil || p.user.GetID() != "alice" || !p.scopesOK || len(p.scopes) != 1 || p.scopes[0] != "posts:read" {
		t.Fatalf("probe = %+v", p)
	}
}

func TestTokenMiddleware_AuthServiceAccount(t *testing.T) {
	_, ts, ss := newTokenTestDB(t)
	sa := NewServiceAccount("ci-runner", []string{"deploy", "reader"})
	pkMust(t, ss.Create(context.Background(), sa))
	pt, _ := tokMustIssue(t, ts, TokenSpec{Name: "ci", OwnerKind: "service", OwnerID: sa.ID, Scopes: []string{"deploys:run"}})
	if p := tokProbeMW(TokenMiddleware(nil, ss, ts), bearerRequest("POST", "/deploys", pt, "")); p.user == nil || p.user.GetID() != sa.ID || len(p.user.GetRoles()) != 2 || p.user.GetRoles()[0] != "deploy" || p.user.GetEmail() != "" {
		t.Fatalf("service principal = %+v", p.user)
	}
}

func TestTokenMiddleware_ExposesTokenID(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	pt, issued := tokMustIssue(t, ts, TokenSpec{Name: "meter-me", OwnerKind: "user", OwnerID: "alice"})
	if p := tokProbeMW(TokenMiddleware(tokSingleUser("alice"), nil, ts), bearerRequest("GET", "/x", pt, "")); !p.idOK || p.id != issued.ID {
		t.Fatalf("TokenID(ctx) = (%q, %v), want (%q, true)", p.id, p.idOK, issued.ID)
	}
	if id, ok := TokenID(context.Background()); ok || id != "" {
		t.Fatalf("TokenID on non-token ctx = (%q, %v), want empty", id, ok)
	}
}

func tokFindByID(t *testing.T, toks []APIToken, id string) APIToken {
	t.Helper()
	for _, tok := range toks {
		if tok.ID == id {
			return tok
		}
	}
	t.Fatalf("token %s missing from %+v", id, toks)
	return APIToken{}
}

func TestSQLAPITokenStore_AdminListAndRevoke(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	ctx := context.Background()
	_, ta := tokMustIssue(t, ts, TokenSpec{Name: "a", OwnerKind: "user", OwnerID: "alice"})
	_, tb := tokMustIssue(t, ts, TokenSpec{Name: "b", OwnerKind: "user", OwnerID: "bob"})

	all, err := ts.ListAll(ctx)
	if err != nil || len(all) != 2 {
		t.Fatalf("ListAll = %d, %v", len(all), err)
	}
	if a, b := tokFindByID(t, all, ta.ID), tokFindByID(t, all, tb.ID); a.Prefix == "" || b.Prefix == "" || a.OwnerID != "alice" || b.OwnerID != "bob" {
		t.Fatalf("ListAll tokens: %+v %+v", a, b)
	}
	pkMust(t, ts.RevokeAny(ctx, tb.ID))
	all, err = ts.ListAll(ctx)
	pkMust(t, err)
	if tokFindByID(t, all, tb.ID).RevokedAt == nil || tokFindByID(t, all, ta.ID).RevokedAt != nil {
		t.Fatalf("unexpected RevokedAt state: %+v", all)
	}
	pkMust(t, ts.RevokeAny(ctx, tb.ID))
	pkWantErrIs(t, ts.RevokeAny(ctx, "no-such-id"), ErrTokenNotFound)
}

func TestTokenPrefixBranding(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	users := tokSingleUser("alice")
	pt, rec := tokMustIssue(t, ts, TokenSpec{Name: "branded", OwnerKind: "user", OwnerID: "alice", Prefix: "btk_"})
	if !strings.HasPrefix(pt, "btk_") || !strings.HasPrefix(rec.Prefix, "btk_") {
		t.Fatalf("branded prefix: pt=%q display=%q", pt, rec.Prefix)
	}
	t.Run("branded middleware authenticates", func(t *testing.T) {
		if p := tokProbeMW(TokenMiddleware(users, nil, ts, WithTokenPrefix("btk_")), bearerRequest("GET", "/x", pt, "")); p.user == nil || p.user.GetID() != "alice" {
			t.Fatalf("branded auth got %+v", p.user)
		}
	})
	t.Run("default middleware passes branded token through untouched", func(t *testing.T) {
		req := bearerRequest("GET", "/x", pt, "")
		if p := tokProbeMW(TokenMiddleware(users, nil, ts), req.WithContext(handler.SetUser(req.Context(), &BasicUser{ID: "outer"}))); p.user == nil || p.user.GetID() != "outer" {
			t.Fatalf("non-matching prefix must preserve outer ctx, got %+v", p.user)
		}
	})
	t.Run("invalid prefixes rejected", func(t *testing.T) {
		for _, bad := range []string{"NoCaps_", "nounderscore"} {
			_, _, err := IssueToken(context.Background(), ts, TokenSpec{Name: "bad", OwnerKind: "user", OwnerID: "a", Prefix: bad})
			pkWantErr(t, err, "prefix "+bad+" accepted")
		}
	})
}

func TestTokensPlugin_RejectsTokenAuthCaller(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	plugin := tokPluginRig(t, ts)
	tokCtx := func(ctx context.Context) context.Context {
		return WithTokenScopes(handler.SetUser(ctx, &BasicUser{ID: "alice", Roles: []string{"user"}}), []string{"posts:read"})
	}
	wantCode(t, tokServeCtx(plugin.createTokenHandler(), "POST", "/auth/tokens", `{"name":"pwn","scopes":["*:*"]}`, tokCtx), http.StatusUnauthorized)
	wantCode(t, tokServeCtx(plugin.listTokensHandler(), "GET", "/auth/tokens", "", tokCtx), http.StatusUnauthorized)
	wantCode(t, tokServeCtx(plugin.revokeTokenHandler(), "DELETE", "/auth/tokens/some-id", "", tokCtx), http.StatusUnauthorized)
	if list, err := ts.List(context.Background(), OwnerKindUser, "alice"); err != nil || len(list) != 0 {
		t.Fatalf("token-auth caller minted %d tokens (err=%v)", len(list), err)
	}
}

func TestTokensPlugin_CreateListRevoke(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	plugin, alice := tokPluginRig(t, ts), &BasicUser{ID: "alice", Email: "alice@example.com", Roles: []string{"user"}}
	createRec := tokServeUser(plugin.createTokenHandler(), "POST", "/auth/tokens", `{"name":"ci","scopes":["posts:read"],"ttl_seconds":3600,"owner_kind":"service","owner_id":"evil"}`, alice)
	wantCode(t, createRec, http.StatusOK)
	created := decodeJSON[struct {
		Token, ID, Prefix string
		ExpiresAt         *time.Time
	}](t, createRec)
	if !strings.HasPrefix(created.Token, TokenPrefix) || created.ExpiresAt == nil {
		t.Fatalf("created = %+v", created)
	}
	listRec := tokServeUser(plugin.listTokensHandler(), "GET", "/auth/tokens", "", alice)
	wantCode(t, listRec, http.StatusOK)
	if strings.Contains(listRec.Body.String(), created.Token) || !strings.Contains(listRec.Body.String(), created.Prefix) {
		t.Fatalf("list body = %s", listRec.Body)
	}
	mw := TokenMiddleware(tokSingleUser("alice"), nil, ts)
	if p := tokProbeMW(mw, bearerRequest("GET", "/x", created.Token, "")); p.user == nil || p.user.GetID() != "alice" {
		t.Fatalf("before revoke: got %+v", p.user)
	}
	wantCode(t, tokServeDelete(plugin, created.ID, alice), http.StatusNoContent)
	if p := tokProbeMW(mw, bearerRequest("GET", "/x", created.Token, "")); p.user != nil {
		t.Fatalf("after revoke: got %+v, want nil", p.user)
	}
}

type tokCountingTouchStore struct {
	APITokenStore
	count *atomic.Int32
}

func (c *tokCountingTouchStore) TouchLastUsed(ctx context.Context, id string, at time.Time) error {
	c.count.Add(1)
	return c.APITokenStore.TouchLastUsed(ctx, id, at)
}

func TestTokenMiddleware_LastUsedThrottle(t *testing.T) {
	db, ts, _ := newTokenTestDB(t)
	pt, rec := tokMustIssue(t, ts, TokenSpec{Name: "t", OwnerKind: "user", OwnerID: "u"})
	var writeCount atomic.Int32
	mw := TokenMiddleware(tokSingleUser("u"), nil, &tokCountingTouchStore{APITokenStore: ts, count: &writeCount})
	tokProbeMW(mw, bearerRequest("GET", "/x", pt, ""))
	tokProbeMW(mw, bearerRequest("GET", "/x", pt, ""))
	first := tokWaitLastUsed(t, db, rec.ID)
	time.Sleep(50 * time.Millisecond)
	if c := writeCount.Load(); c != 1 {
		t.Errorf("TouchLastUsed calls = %d, want 1", c)
	}
	var raw any
	pkMust(t, db.QueryRow("SELECT last_used_at FROM auth_api_tokens WHERE id = $1", rec.ID).Scan(&raw))
	if p := timePtrFromRaw(raw); p == nil || !p.Equal(*first) {
		t.Errorf("last_used_at drifted: first=%v now=%v", first, p)
	}
}

// ─── scope matching, API scopes, CRUD mounts & export ───────────────────────

func TestScopeMatches(t *testing.T) {
	for _, c := range []struct {
		held []string
		want string
		ok   bool
	}{
		{[]string{"posts:read"}, "posts:read", true}, {[]string{"posts:read"}, "posts:write", false},
		{[]string{"posts:*"}, "posts:read", true}, {[]string{"posts:*"}, "users:read", false},
		{[]string{"*:*"}, "anything:here", true}, {[]string{"*:*"}, "posts:read", true},
		{nil, "posts:read", false}, {[]string{}, "posts:read", false},
		{[]string{"posts:read", "users:*"}, "users:delete", true},
	} {
		if scopeMatches(c.held, c.want) != c.ok || ScopeMatch(c.held, c.want) != c.ok {
			t.Errorf("scope match(%v, %q) != %v", c.held, c.want, c.ok)
		}
	}
}

func TestRequireScope_TokenAllowedDenied(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	allowed, _ := tokMustIssue(t, ts, TokenSpec{Name: "t", OwnerKind: "user", OwnerID: "u", Scopes: []string{"posts:read"}})
	none, _ := tokMustIssue(t, ts, TokenSpec{Name: "t", OwnerKind: "user", OwnerID: "u"})
	okH := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	for _, tc := range []struct {
		pt, scope string
		want      int
	}{
		{allowed, "posts:read", http.StatusOK}, {allowed, "posts:write", http.StatusForbidden}, {none, "posts:read", http.StatusForbidden},
	} {
		rec := httptest.NewRecorder()
		TokenMiddleware(tokSingleUser("u"), nil, ts)(RequireScope(tc.scope)(okH)).ServeHTTP(rec, bearerRequest("GET", "/x", tc.pt, ""))
		wantCode(t, rec, tc.want)
	}
}

func TestRequireScope_SessionPasses(t *testing.T) {
	h := RequireScope("posts:read")(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	wantCode(t, tokServeUser(h, "GET", "/x", "", &BasicUser{ID: "u"}), http.StatusOK)
}

func TestAPIScopes_DerivedFromRoute(t *testing.T) {
	for _, c := range []struct {
		method, path string
		scopes       []string
		want         int
	}{
		{"GET", "/api/customers", []string{"customers:read"}, 200}, {"GET", "/api/customers/42", []string{"customers:*"}, 200},
		{"GET", "/api/customers/_events", []string{"customers:read"}, 200}, {"POST", "/api/customers", []string{"customers:read"}, 403},
		{"POST", "/api/customers", []string{"customers:write"}, 200}, {"PATCH", "/api/customers/_batch", []string{"customers:write"}, 200},
		{"DELETE", "/api/customers/42", []string{"*:*"}, 200}, {"GET", "/api/invoices", []string{"customers:*"}, 403},
		{"POST", "/api/invoices", []string{}, 403},
	} {
		if got := driveAPIScopes(t, "/api", c.method, c.path, c.scopes); got != c.want {
			t.Errorf("%s %s scopes=%v = %d, want %d", c.method, c.path, c.scopes, got, c.want)
		}
	}
}

func TestAPIScopes_SessionAndOffPrefixPass(t *testing.T) {
	for _, c := range []struct {
		method, path string
		scopes       []string
	}{
		{"DELETE", "/api/customers/42", nil}, {"GET", "/login", []string{}}, {"GET", "/apiary/things", []string{}},
	} {
		if got := driveAPIScopes(t, "/api", c.method, c.path, c.scopes); got != http.StatusOK {
			t.Errorf("%s %s = %d, want 200", c.method, c.path, got)
		}
	}
}

func tokCRUDRouter(mounts [][2]string) *router.Router {
	r := router.New()
	r.Use(RequireAPIScopes("/api"), func(http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	})
	for _, m := range mounts {
		ent := entity.Define(m[0], entity.EntityConfig{Fields: []schema.Field{{Name: "name", Type: schema.String}}})
		crud.RegisterCrudRoutes(r, crud.NewCrudHandler(ent, nil), m[1])
	}
	return r
}

func TestCRUDSubroutesScopeToTheirTable(t *testing.T) {
	r := tokCRUDRouter([][2]string{{"v1", "/api/v1"}, {"v3", "/api/v2/v3"}, {"posts", "/api/v2/posts"}})
	for _, tc := range []struct {
		method, path string
		scopes       []string
		want         int
	}{
		{"POST", "/api/v1/_batch", []string{"v1:write"}, 204}, {"POST", "/api/v1/_batch", []string{"_batch:write"}, 403},
		{"DELETE", "/api/v1/_batch", []string{"v1:write"}, 204}, {"GET", "/api/v1/_events", []string{"v1:read"}, 204},
		{"GET", "/api/v1/_events", []string{"_events:read"}, 403}, {"GET", "/api/v1/llm.md", []string{"v1:read"}, 204},
		{"GET", "/api/v1/llm.md", []string{"llm.md:read"}, 403}, {"POST", "/api/v2/v3/_batch", []string{"v3:write"}, 204},
		{"POST", "/api/v2/v3/_batch", []string{"_batch:write"}, 403}, {"GET", "/api/v2/v3/_events", []string{"v3:read"}, 204},
		{"POST", "/api/v2/posts/_batch", []string{"posts:write"}, 204}, {"GET", "/api/v2/posts/7", []string{"posts:read"}, 204},
		{"GET", "/api/v1/7", []string{"v1:read"}, 204},
	} {
		if got := tokServeScopes(r, tc.method, tc.path, tc.scopes); got != tc.want {
			t.Errorf("%s %s with %v = %d, want %d", tc.method, tc.path, tc.scopes, got, tc.want)
		}
	}
}

func TestCRUDMountScopesToEntityTable(t *testing.T) {
	r := tokCRUDRouter([][2]string{{"orders", "/api/orders/v1"}})
	for _, tc := range []struct {
		path, scope string
		want        int
	}{
		{"/api/orders/v1", "orders:read", 204}, {"/api/orders/v1", "v1:read", 403},
		{"/api/orders/v1/7", "orders:read", 204}, {"/api/orders/v1/_events", "v1:read", 403},
	} {
		if got := tokServeScopes(r, http.MethodGet, tc.path, []string{tc.scope}); got != tc.want {
			t.Errorf("GET %s with %s = %d, want %d", tc.path, tc.scope, got, tc.want)
		}
	}
}

func TestAPIScopes_VersionSegmentNeverSwallowsResource(t *testing.T) {
	versioned := []string{"/api/v1/posts", "/api/v1/posts/{id}", "/api/v2/posts", "/api/v1.2/posts"}
	v1Table := []string{"/api/v1", "/api/v1/{id}", "/api/v2"}
	for _, tc := range []struct {
		name         string
		routes       []string
		method, path string
		scopes       []string
		want         int
	}{
		{"v1 prefix maps to posts", versioned, "GET", "/api/v1/posts", []string{"posts:read"}, 200},
		{"v2 prefix maps to posts", versioned, "GET", "/api/v2/posts", []string{"posts:read"}, 200},
		{"versioned record maps to posts", versioned, "GET", "/api/v1/posts/7", []string{"posts:read"}, 200},
		{"minor version prefix", versioned, "GET", "/api/v1.2/posts", []string{"posts:read"}, 200},
		{"versioned write needs write", versioned, "POST", "/api/v1/posts", []string{"posts:read"}, 403},
		{"versioned path rejects wrong resource", versioned, "GET", "/api/v1/posts", []string{"orders:read"}, 403},
		{"table named v1 still gated", v1Table, "GET", "/api/v1", []string{"orders:read"}, 403},
		{"table named v1 allowed with scope", v1Table, "GET", "/api/v1", []string{"v1:read"}, 200},
		{"table named v2 write gated", v1Table, "POST", "/api/v2", []string{"v2:read"}, 403},
		{"v1 record id is not a resource", v1Table, "GET", "/api/v1/orders", []string{"orders:read"}, 403},
		{"v1 record needs v1 scope", v1Table, "GET", "/api/v1/orders", []string{"v1:read"}, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := router.New()
			r.Use(RequireAPIScopes("/api"))
			ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
			for _, p := range tc.routes {
				r.Get(p, ok)
				r.Post(p, ok)
			}
			if got := tokServeScopes(r, tc.method, tc.path, tc.scopes); got != tc.want {
				t.Errorf("%s %s with %v = %d, want %d", tc.method, tc.path, tc.scopes, got, tc.want)
			}
		})
	}
}

func TestAPIScopes_UnroutedNeedsEveryCandidate(t *testing.T) {
	for _, c := range []struct {
		path   string
		scopes []string
		want   int
	}{
		{"/api/v1/orders", []string{"orders:read"}, 403}, {"/api/v1/orders", []string{"v1:read"}, 403},
		{"/api/v1/orders", []string{"v1:read", "orders:read"}, 200},
		{"/api/v1", []string{"v1:read"}, 200}, {"/api/v1/", []string{"orders:read"}, 403},
	} {
		if got := driveAPIScopes(t, "/api", "GET", c.path, c.scopes); got != c.want {
			t.Errorf("GET %s with %v = %d, want %d", c.path, c.scopes, got, c.want)
		}
	}
}

func TestExportRestoreKeepsServiceAccountsTheirTokensName(t *testing.T) {
	ctx := context.Background()
	srcDB, srcTokens, srcAccounts := newTokenTestDB(t)
	sa := NewServiceAccount("ci-bot", []string{"deployer"})
	pkMust(t, srcAccounts.Create(ctx, sa))
	plaintext, _ := tokMustIssue(t, srcTokens, TokenSpec{Name: "ci", OwnerKind: OwnerKindService, OwnerID: sa.ID, Scopes: []string{"deploy:write"}})
	resolve := func(ts APITokenStore, ss ServiceAccountStore) (User, string) {
		tok, err := ts.FindByHash(ctx, sha256hex(plaintext))
		if err != nil || tok == nil {
			return nil, "token_missing"
		}
		return resolveTokenOwner(ctx, tok, nil, ss, nil)
	}
	if u, reason := resolve(srcTokens, srcAccounts); u == nil {
		t.Fatalf("before export: %s", reason)
	}
	dir := t.TempDir()
	pkMust(t, framework.NewApp(framework.WithDB(srcDB)).ExportData(ctx, dir))
	dstDB, dstTokens, dstAccounts := newTokenTestDB(t)
	pkMust(t, framework.NewApp(framework.WithDB(dstDB)).ImportData(ctx, dir))
	if tok, err := dstTokens.FindByHash(ctx, sha256hex(plaintext)); err != nil || tok == nil {
		t.Fatalf("service token not restored: %v", err)
	}
	if got, _ := dstAccounts.Get(ctx, sa.ID); got == nil {
		t.Errorf("service account %q missing from restored archive", sa.ID)
	}
	if u, reason := resolve(dstTokens, dstAccounts); u == nil {
		t.Errorf("restored service token does not authenticate: %s", reason)
	}
}
