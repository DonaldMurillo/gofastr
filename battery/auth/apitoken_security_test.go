package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

// ─── audit sink & middleware helpers ────────────────────────────────────────

type capturingSink struct {
	mu     sync.Mutex
	events []SecurityEvent
}

func (c *capturingSink) SecurityEvent(_ context.Context, ev SecurityEvent) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, ev)
}

func (c *capturingSink) assertNoLeak(t *testing.T, needle string) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, ev := range c.events {
		if strings.Contains(ev.Kind, needle) {
			t.Errorf("audit event[%d].Kind contains plaintext: %q", i, ev.Kind)
		}
		for k, v := range ev.Meta {
			if strings.Contains(v, needle) {
				t.Errorf("audit event[%d].Meta[%q] contains plaintext: %q", i, k, v)
			}
		}
	}
}

func (c *capturingSink) assertAuthFailedReason(t *testing.T, reason string) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, ev := range c.events {
		if ev.Kind == "token.auth_failed" && ev.Meta["reason"] == reason {
			return
		}
	}
	t.Errorf("missing token.auth_failed reason=%s audit event", reason)
}

func tokRunMwClearsUser(t *testing.T, users UserStore, accounts ServiceAccountStore, tokens APITokenStore, cred string, opts ...TokenMiddlewareOption) User {
	t.Helper()
	req := bearerRequest("GET", "/x", cred, "")
	return tokProbeMW(TokenMiddleware(users, accounts, tokens, opts...), req.WithContext(handler.SetUser(req.Context(), &BasicUser{ID: "outer-user", Email: "outer@example.com"}))).user
}

// ─── plaintext storage, fail-closed auth & auditing ─────────────────────────

func TestAPIToken_PlaintextNeverStored(t *testing.T) {
	db, ts, _ := newTokenTestDB(t)
	pt, rec := tokMustIssue(t, ts, TokenSpec{Name: "secret", OwnerKind: "user", OwnerID: "u1", Scopes: []string{"a:b"}})
	if !strings.HasPrefix(pt, TokenPrefix) || len(pt) != 45 {
		t.Fatalf("unexpected token shape: %q", pt)
	}
	cols := []string{"id", "name", "owner_kind", "owner_id", "prefix", "hash", "scopes", "expires_at", "last_used_at", "revoked_at", "created_at"}
	rawVals, ptrs := make([]any, len(cols)), make([]any, len(cols))
	for i := range rawVals {
		ptrs[i] = &rawVals[i]
	}
	pkMust(t, db.QueryRow("SELECT "+strings.Join(cols, ", ")+" FROM auth_api_tokens WHERE id = $1", rec.ID).Scan(ptrs...))
	for i, col := range cols {
		if got := fmt.Sprintf("%v", rawVals[i]); strings.Contains(got, pt) {
			t.Errorf("column %q contains plaintext token: %q", col, got)
		}
	}
}

func TestAPIToken_UnknownTokenClearsUser(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	cred, _ := generateAPITokenPlaintext(TokenPrefix)
	if seen := tokRunMwClearsUser(t, tokSingleUser("u"), nil, ts, cred); seen != nil {
		t.Errorf("IDENTITY LEAK: unknown gfsk_ token left outer user %+v", seen)
	}
}

func TestAPIToken_RevokedTokenClearsUser(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	pt, rec := tokMustIssue(t, ts, TokenSpec{Name: "t", OwnerKind: "user", OwnerID: "u"})
	pkMust(t, ts.Revoke(context.Background(), rec.ID, "user", "u"))
	if seen := tokRunMwClearsUser(t, tokSingleUser("u"), nil, ts, pt); seen != nil {
		t.Errorf("IDENTITY LEAK: revoked token left outer user %+v", seen)
	}
}

func TestAPIToken_ExpiredTokenClearsUser(t *testing.T) {
	db, ts, _ := newTokenTestDB(t)
	pt, rec := tokMustIssue(t, ts, TokenSpec{Name: "t", OwnerKind: "user", OwnerID: "u", TTL: time.Hour})
	tokMustExecSQL(t, db, "UPDATE auth_api_tokens SET expires_at = $1 WHERE id = $2", time.Now().Add(-time.Hour), rec.ID)
	if seen := tokRunMwClearsUser(t, tokSingleUser("u"), nil, ts, pt); seen != nil {
		t.Errorf("IDENTITY LEAK: expired token left outer user %+v", seen)
	}
}

func TestAPIToken_DisabledServiceAccountAnonymous(t *testing.T) {
	_, ts, ss := newTokenTestDB(t)
	ctx, sa := context.Background(), NewServiceAccount("bot", []string{"deploy"})
	pkMust(t, ss.Create(ctx, sa))
	pt, _ := tokMustIssue(t, ts, TokenSpec{Name: "t", OwnerKind: "service", OwnerID: sa.ID})
	pkMust(t, ss.SetDisabled(ctx, sa.ID, true))
	if seen := tokRunMwClearsUser(t, nil, ss, ts, pt); seen != nil {
		t.Errorf("IDENTITY LEAK: disabled service account resolved as %+v", seen)
	}
}

func TestAPIToken_OwnerMissingAudits(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	pt, _ := tokMustIssue(t, ts, TokenSpec{Name: "t", OwnerKind: "user", OwnerID: "ghost"})
	sink := &capturingSink{}
	if seen := tokRunMwClearsUser(t, &staticUserStore{byID: map[string]User{}}, nil, ts, pt, WithTokenAudit(sink)); seen != nil {
		t.Errorf("owner_missing token resolved as %+v, want anonymous", seen)
	}
	sink.assertAuthFailedReason(t, "owner_missing")
	sink.assertNoLeak(t, pt)
}

func TestAPIToken_NonGfskBearerPassesThrough(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	if seen := tokRunMwClearsUser(t, tokSingleUser("u"), nil, ts, "plain-jwt-value"); seen == nil || seen.GetID() != "outer-user" {
		t.Errorf("non-gfsk bearer must pass through; saw %+v, want outer-user", seen)
	}
}

func TestAPIToken_CreateIgnoresBodyOwner(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	ctx := context.Background()
	wantCode(t, tokServeUser(tokPluginRig(t, ts).createTokenHandler(), "POST", "/auth/tokens", `{"name":"pwn","owner_kind":"service","owner_id":"evil","scopes":["a:b"]}`, &BasicUser{ID: "alice"}), http.StatusOK)
	if toks, err := ts.List(ctx, "user", "alice"); err != nil || len(toks) != 1 {
		t.Errorf("alice tokens = %d (err=%v), want 1", len(toks), err)
	}
	for _, kind := range []string{"user", "service"} {
		if toks, _ := ts.List(ctx, kind, "evil"); len(toks) != 0 {
			t.Errorf("body owner leaked: %d %s tokens owned by evil", len(toks), kind)
		}
	}
}

func TestAPIToken_RevokeOwnerScopedHTTP(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	plugin, alice, bob := tokPluginRig(t, ts), &BasicUser{ID: "alice"}, &BasicUser{ID: "bob"}
	createRec := tokServeUser(plugin.createTokenHandler(), "POST", "/auth/tokens", `{"name":"alice-tok"}`, alice)
	wantCode(t, createRec, http.StatusOK)
	id := decodeJSON[struct{ ID string }](t, createRec).ID
	wantCode(t, tokServeDelete(plugin, id, bob), http.StatusNotFound)
	wantCode(t, tokServeDelete(plugin, id, alice), http.StatusNoContent)
}

func TestAPIToken_EmptyScopesDenied(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	users := tokSingleUser("u")
	pt, _ := tokMustIssue(t, ts, TokenSpec{Name: "t", OwnerKind: "user", OwnerID: "u"})
	var got bool
	TokenMiddleware(users, nil, ts)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = HasScope(r.Context(), "anything:read") })).ServeHTTP(httptest.NewRecorder(), bearerRequest("GET", "/x", pt, ""))
	if got {
		t.Error("empty-scopes token HasScope = true, want false")
	}
	rec := httptest.NewRecorder()
	TokenMiddleware(users, nil, ts)(RequireScope("posts:read")(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))).ServeHTTP(rec, bearerRequest("GET", "/x", pt, ""))
	wantCode(t, rec, http.StatusForbidden)
}

func TestAPIToken_AuditNeverContainsPlaintext(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	pt, rec := tokMustIssue(t, ts, TokenSpec{Name: "t", OwnerKind: "user", OwnerID: "u"})
	pkMust(t, ts.Revoke(context.Background(), rec.ID, "user", "u"))
	sink := &capturingSink{}
	tokProbeMW(TokenMiddleware(tokSingleUser("u"), nil, ts, WithTokenAudit(sink)), bearerRequest("GET", "/x", pt, ""))
	sink.assertAuthFailedReason(t, "revoked")
	sink.assertNoLeak(t, pt)
}

func TestAPIToken_IssueTokenErrorsNoPlaintext(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	good, _ := tokMustIssue(t, ts, TokenSpec{Name: "t", OwnerKind: "user", OwnerID: "u"})
	if _, _, err := IssueToken(context.Background(), ts, TokenSpec{OwnerKind: "user", OwnerID: "u"}); err == nil || strings.Contains(err.Error(), good) {
		t.Errorf("validation error leaked plaintext: %v", err)
	}
}

func TestAPIToken_MalformedGfskTokenAnonymous(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	valid, err := generateAPITokenPlaintext(TokenPrefix)
	pkMust(t, err)
	for i, cred := range []string{valid[:len(TokenPrefix)+3], TokenPrefix + strings.Repeat("z", 40), valid[:len(TokenPrefix)]} {
		if seen := tokRunMwClearsUser(t, tokSingleUser("u"), nil, ts, cred); seen != nil {
			t.Errorf("malformed gfsk_[%d] %q resolved as %+v", i, cred, seen)
		}
	}
}

func TestTokenCreateRejectsNegativeTTL(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	wantCode(t, tokServeUser(tokPluginRig(t, ts).createTokenHandler(), "POST", "/auth/tokens", `{"name":"oops","ttl_seconds":-1}`, &BasicUser{ID: "alice"}), http.StatusBadRequest)
	if rows, err := ts.List(context.Background(), "user", "alice"); err != nil || len(rows) != 0 {
		t.Fatalf("negative-ttl mint left %d rows (err=%v)", len(rows), err)
	}
}

type tokFailingStore struct {
	APITokenStore
	err error
}

func (s tokFailingStore) Create(context.Context, APIToken, string) error { return s.err }

func TestTokenCreate_StoreErrNotLeaked(t *testing.T) {
	w := tokServeUser(tokPluginRig(t, tokFailingStore{err: errors.New("pq: connect ECONNREFUSED internal-host.db:5432 SENTINEL-7f3a2b")}).createTokenHandler(), "POST", "/auth/tokens", `{"name":"n"}`, &BasicUser{ID: "alice"})
	if strings.Contains(w.Body.String(), "SENTINEL-7f3a2b") {
		t.Errorf("SECURITY: POST /auth/tokens echoed raw store error: %s", w.Body)
	}
	wantCode(t, w, http.StatusInternalServerError)
}

func TestShouldTouchLastUsedBoundaries(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name string
		last *time.Time
		want bool
	}{
		{"never used", nil, true},
		{"59s ago", new(now.Add(-59 * time.Second)), false},
		{"61s ago", new(now.Add(-lastUsedTouchInterval - time.Second)), true},
	} {
		if got := shouldTouchLastUsed(tc.last); got != tc.want {
			t.Errorf("%s: shouldTouchLastUsed = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestTokenExpiryBoundaryFailsClosed(t *testing.T) {
	db, ts, _ := newTokenTestDB(t)
	users := tokSingleUser("u")
	atBoundary, rec := tokMustIssue(t, ts, TokenSpec{Name: "boundary", OwnerKind: "user", OwnerID: "u", TTL: time.Hour})
	tokMustExecSQL(t, db, "UPDATE auth_api_tokens SET expires_at = $1 WHERE id = $2", time.Now().UTC(), rec.ID)
	if seen := tokRunMwClearsUser(t, users, nil, ts, atBoundary); seen != nil {
		t.Errorf("SECURITY: at-now expiry resolved as %+v", seen)
	}
	future, _ := tokMustIssue(t, ts, TokenSpec{Name: "future", OwnerKind: "user", OwnerID: "u", TTL: time.Hour})
	if p := tokProbeMW(TokenMiddleware(users, nil, ts), bearerRequest("GET", "/x", future, "")); p.user == nil || p.user.GetID() != "u" {
		t.Errorf("future-expiry control got %v, want u", p.user)
	}
}

func TestGarbageOwnerKindFailsClosed(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	cred, err := generateAPITokenPlaintext(TokenPrefix)
	pkMust(t, err)
	pkMust(t, ts.Create(context.Background(), APIToken{
		ID: "tok-garbage-kind", Name: "t", OwnerKind: "attacker", OwnerID: "u",
		Prefix: tokenDisplayPrefix(cred), Scopes: []string{"a:read"}, CreatedAt: time.Now().UTC(),
	}, sha256hex(cred)))
	sink := &capturingSink{}
	if p := tokProbeMW(TokenMiddleware(tokSingleUser("u"), nil, ts, WithTokenAudit(sink)), bearerRequest("GET", "/x", cred, "")); p.user != nil {
		t.Errorf("SECURITY: garbage owner_kind resolved as %+v", p.user)
	}
	sink.assertAuthFailedReason(t, "owner_missing")
	sink.assertNoLeak(t, cred)
}

// ─── erasure, mint step-up, TTL bounds & text validation ────────────────────

func TestEraseRemovesUserAPITokens(t *testing.T) {
	db, ctx := sqltest.OpenMemory(t), context.Background()
	s, err := NewSQLAPITokenStore(db, WithAPITokenTable("machine_tokens"))
	pkMust(t, err)
	for _, tok := range []APIToken{
		{ID: "t1", Name: "mine", OwnerKind: OwnerKindUser, OwnerID: "u1"},
		{ID: "t2", Name: "svc", OwnerKind: OwnerKindService, OwnerID: "u1"},
		{ID: "t3", Name: "theirs", OwnerKind: OwnerKindUser, OwnerID: "u2"},
	} {
		tok.Prefix, tok.CreatedAt = "gf_", time.Now()
		pkMust(t, s.Create(ctx, tok, "hash-"+tok.ID))
	}
	app, dir := framework.NewApp(framework.WithDB(db)), t.TempDir()
	pkMust(t, app.ExportData(ctx, dir))
	if rows := ndjsonRows(t, dir, "auth_api_tokens-machine_tokens"); len(rows) != 3 {
		t.Errorf("export holds %d token row(s), want 3", len(rows))
	}
	_, err = app.EraseUserData(ctx, "u1")
	pkMust(t, err)
	for hash, want := range map[string]bool{"hash-t1": false, "hash-t2": true, "hash-t3": true} {
		if got, err := s.FindByHash(ctx, hash); err != nil || (got != nil) != want {
			t.Errorf("token %s stored = %v (err=%v), want %v", hash, got != nil, err, want)
		}
	}
}

type tokMintRig struct {
	t           *testing.T
	sessH, jwtH http.Handler
	tokens      *SQLAPITokenStore
}

func newTokMintRig(t *testing.T) *tokMintRig {
	t.Helper()
	_, ts, _ := newTokenTestDB(t)
	r := newAuthRig(t, rigProd(),
		rigConfig(func(c *AuthConfig) {
			c.JWTSecret, c.SessionCookie = "mint-secret-0123456789abcdef-0123456789abcdef", "session_id"
		}),
		rigPlugins(NewCorePlugin().WithTwoFactorURL("/login/2fa"), NewTwoFAPlugin(TwoFAConfig{RateLimit: new(pkTightLimit(1000))}), NewTokensPlugin(ts)),
	)
	r.seedUser("victim@example.com", "victim-password-1")
	return &tokMintRig{t: t, sessH: SessionMiddleware(r.mgr)(r.router), jwtH: RequireAuth(r.mgr.JWT())(r.router), tokens: ts}
}

func (g *tokMintRig) do(h http.Handler, method, path, body, bearer, cookie string) *httptest.ResponseRecorder {
	var opts []reqOption
	if body != "" {
		opts = append(opts, withContentType("application/json"))
	}
	if bearer != "" {
		opts = append(opts, withBearer(bearer))
	}
	if cookie != "" {
		opts = append(opts, withReqHeader("Cookie", "session_id="+cookie))
	}
	return serveReq(h, method, path, strings.NewReader(body), opts...)
}

func (g *tokMintRig) login() (cookie, jwt string) {
	g.t.Helper()
	w := g.do(g.sessH, http.MethodPost, "/auth/login", `{"email":"victim@example.com","password":"victim-password-1"}`, "", "")
	wantCode(g.t, w, http.StatusOK)
	return mustCookie(g.t, w, "session_id").Value, decodeJSON[struct{ Token string }](g.t, w).Token
}

func (g *tokMintRig) enroll(cookie string) {
	g.t.Helper()
	secret := decodeJSON[struct{ Secret string }](g.t, g.do(g.sessH, http.MethodPost, "/auth/2fa/enroll", "", "", cookie)).Secret
	wantCode(g.t, g.do(g.sessH, http.MethodPost, "/auth/2fa/verify", fmt.Sprintf(`{"code":%q}`, totpNow(secret)), "", cookie), http.StatusOK)
}

const tokMintAll = `{"name":"x","scopes":["*:*"]}`

func TestTokenMintNeedsSteppedUpSessionOn2FAAccount(t *testing.T) {
	g := newTokMintRig(t)
	early, earlyJWT := g.login()
	owner, _ := g.login()
	wantCode(t, g.do(g.sessH, http.MethodPost, "/auth/tokens", tokMintAll, "", early), http.StatusOK)
	g.enroll(owner)
	wantCode(t, g.do(g.sessH, http.MethodPost, "/auth/tokens", tokMintAll, "", early), http.StatusForbidden)
	wantCode(t, g.do(g.sessH, http.MethodGet, "/auth/tokens", "", "", early), http.StatusForbidden)
	wantCode(t, g.do(g.jwtH, http.MethodPost, "/auth/tokens", tokMintAll, earlyJWT, ""), http.StatusUnauthorized)
	wantCode(t, g.do(g.sessH, http.MethodPost, "/auth/tokens", tokMintAll, "", owner), http.StatusOK)
	wantCode(t, serveReq(g.sessH, http.MethodGet, "/auth/tokens", nil, withReqHeader("Cookie", "session_id="+early+"; session_id="+owner)), http.StatusOK)
}

func TestTokenMintRefusesWrappingTTL(t *testing.T) {
	g := newTokMintRig(t)
	cookie, _ := g.login()
	for _, ttl := range []string{"-1", "-36028797018963968", "18446744074", "9223372036854775807"} {
		wantCode(t, g.do(g.sessH, http.MethodPost, "/auth/tokens", `{"name":"x","ttl_seconds":`+ttl+`}`, "", cookie), http.StatusBadRequest)
	}
	w := g.do(g.sessH, http.MethodPost, "/auth/tokens", fmt.Sprintf(`{"name":"x","ttl_seconds":%d}`, maxTokenTTLSeconds), "", cookie)
	wantCode(t, w, http.StatusOK)
	if exp := decodeJSON[struct{ ExpiresAt *time.Time }](t, w).ExpiresAt; exp == nil || time.Until(*exp) < 200*365*24*time.Hour {
		t.Errorf("max ttl expires at %v, want ~292 years out", exp)
	}
}

func tokAssertUnreadableTimestampFailsClosed(t *testing.T, expr string) {
	t.Helper()
	db, ts, _ := newTokenTestDB(t)
	pt, rec := tokMustIssue(t, ts, TokenSpec{Name: "n", OwnerKind: OwnerKindUser, OwnerID: "alice"})
	tokMustExecSQL(t, db, "UPDATE auth_api_tokens SET revoked_at = "+expr+", expires_at = "+expr+" WHERE id = $1", rec.ID)
	got, err := ts.FindByHash(context.Background(), sha256hex(pt))
	pkMust(t, err)
	if got.RevokedAt == nil || got.ExpiresAt == nil || got.ExpiresAt.After(time.Now()) {
		t.Errorf("SECURITY: %s read as live: revoked=%v expires=%v", expr, got.RevokedAt, got.ExpiresAt)
	}
	if p := tokProbeMW(TokenMiddleware(tokSingleUser("alice"), nil, ts), bearerRequest(http.MethodGet, "/x", pt, "")); p.user != nil {
		t.Errorf("SECURITY: token with revoked_at = %s authenticated", expr)
	}
}

func TestTokenUnreadableRevokedAtFailsClosed(t *testing.T) {
	for _, expr := range []string{"unixepoch()", "julianday('now')", "'2026-11-01T10:00:00.123+0000'", "CURRENT_TIMESTAMP"} {
		tokAssertUnreadableTimestampFailsClosed(t, expr)
	}
	_, ts, _ := newTokenTestDB(t)
	pt, _ := tokMustIssue(t, ts, TokenSpec{Name: "n", OwnerKind: OwnerKindUser, OwnerID: "alice"})
	if got, _ := ts.FindByHash(context.Background(), sha256hex(pt)); got.RevokedAt != nil || got.ExpiresAt != nil {
		t.Errorf("NULL timestamps read as set: %+v", got)
	}
}

func TestTokenDisplayPrefixKeepsRandomChars(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	for _, brand := range []string{"", "gfsk_", "acmecorpprod_", "abcdefghijklmno_"} {
		_, a := tokMustIssue(t, ts, TokenSpec{Name: "a", OwnerKind: OwnerKindUser, OwnerID: "u", Prefix: brand})
		_, b := tokMustIssue(t, ts, TokenSpec{Name: "b", OwnerKind: OwnerKindUser, OwnerID: "u", Prefix: brand})
		want := brand
		if want == "" {
			want = TokenPrefix
		}
		if !strings.HasPrefix(a.Prefix, want) || len(a.Prefix) != len(want)+tokenDisplayRandLen || a.Prefix == b.Prefix {
			t.Errorf("brand %q: prefixes a=%q b=%q", brand, a.Prefix, b.Prefix)
		}
	}
	if got := tokenDisplayPrefix("no-underscore-here-at-all"); got != "no-underscor" {
		t.Errorf("unbranded input: %q", got)
	}
}

func TestAuthReservesItsBasePathFromEmbeds(t *testing.T) {
	mgr := New(AuthConfig{JWTSecret: "x", DevMode: true, BasePath: "/account"})
	var er interface{ ReservedEmbedPrefixes() []string } = mgr
	p := NewTokensPlugin(nil).WithPrefix("acme_")
	pkMust(t, p.Init(mgr))
	for _, got := range [][]string{er.ReservedEmbedPrefixes(), p.ReservedEmbedPrefixes()} {
		if len(got) != 1 || got[0] != "/account" {
			t.Errorf("ReservedEmbedPrefixes = %v, want [/account]", got)
		}
	}
}

func TestTokenTextRejectedBeforeStore(t *testing.T) {
	db, store, _ := newTokenTestDB(t)
	ctx := context.Background()
	for _, invalid := range []string{"a\x00b", "other\xff", "short\xe2\x82", strings.Repeat("x", 257)} {
		_, _, err := IssueToken(ctx, store, TokenSpec{Name: invalid, OwnerKind: OwnerKindUser, OwnerID: "alice"})
		pkWantErrIs(t, err, ErrInvalidTokenSpec)
	}
	for _, invalid := range []string{"owner\x00", "owner\xfe"} {
		_, _, err := IssueToken(ctx, store, TokenSpec{Name: "valid", OwnerKind: OwnerKindUser, OwnerID: invalid})
		pkWantErrIs(t, err, ErrInvalidTokenSpec)
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM auth_api_tokens`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("invalid token text wrote %d rows: %v", count, err)
	}
	for _, name := range []string{strings.Repeat("x", 256), strings.Repeat("é", 128)} {
		tokMustIssue(t, store, TokenSpec{Name: name, OwnerKind: OwnerKindUser, OwnerID: "alice"})
	}
}

func TestTokenNameRefusalNamesField(t *testing.T) {
	rig := newTokMintRig(t)
	cookie, _ := rig.login()
	for _, name := range []string{"a\x00b", strings.Repeat("z", 257)} {
		body, _ := json.Marshal(map[string]string{"name": name})
		w := rig.do(rig.sessH, http.MethodPost, "/auth/tokens", string(body), "", cookie)
		if w.Code != http.StatusBadRequest || decodeJSON[struct{ Fields map[string]string }](t, w).Fields["name"] == "" {
			t.Errorf("got %d %s", w.Code, w.Body)
		}
	}
	var count int
	if err := rig.tokens.db.QueryRow(`SELECT COUNT(*) FROM auth_api_tokens`).Scan(&count); err != nil || count != 0 {
		t.Errorf("invalid names wrote %d tokens: %v", count, err)
	}
}

// ─── scope error envelope & read-surface parity ─────────────────────────────

func TestScopeErrorFlatEnvelope(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	check := func(t *testing.T, h http.Handler, method, path, scope string) {
		t.Helper()
		rec := serveReq(h, method, path, nil, withCtx(func(ctx context.Context) context.Context {
			return context.WithValue(ctx, tokenScopesKey{}, []string{scope})
		}))
		wantCode(t, rec, http.StatusForbidden)
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
			t.Fatalf("Content-Type = %q, want application/json", ct)
		}
		env := decodeJSON[struct {
			Error   any
			Success *bool
			Code    int
		}](t, rec)
		if msg, ok := env.Error.(string); !ok || msg == "" || env.Success == nil || *env.Success || env.Code != http.StatusForbidden {
			t.Fatalf("flat envelope invalid: %+v", env)
		}
	}
	t.Run("RequireAPIScopes", func(t *testing.T) { check(t, RequireAPIScopes("/api")(ok), "POST", "/api/customers", "invoices:read") })
	t.Run("RequireScope", func(t *testing.T) { check(t, RequireScope("posts:read")(ok), "GET", "/anything", "other:read") })
}

type tokScopeSurface struct {
	name string
	read func() ([]string, error)
}

func tokReadSurfaces(ctx context.Context, ts *SQLAPITokenStore, pt, ownerID string) []tokScopeSurface {
	return []tokScopeSurface{
		{"FindByHash", func() ([]string, error) {
			tok, err := ts.FindByHash(ctx, sha256hex(pt))
			if err != nil || tok == nil {
				return nil, fmt.Errorf("FindByHash: %v %v", tok, err)
			}
			return tok.Scopes, nil
		}},
		{"List", func() ([]string, error) {
			toks, err := ts.List(ctx, "user", ownerID)
			if err != nil || len(toks) != 1 {
				return nil, fmt.Errorf("List: %d toks, err %v", len(toks), err)
			}
			return toks[0].Scopes, nil
		}},
		{"ListAll", func() ([]string, error) {
			toks, err := ts.ListAll(ctx)
			if err != nil || len(toks) != 1 {
				return nil, fmt.Errorf("ListAll: %d toks, err %v", len(toks), err)
			}
			return toks[0].Scopes, nil
		}},
	}
}

func tokAssertScopesOnAllSurfaces(t *testing.T, ts *SQLAPITokenStore, pt, ownerID string, want []string) {
	t.Helper()
	wantJoined := strings.Join(want, "\x00")
	for _, s := range tokReadSurfaces(context.Background(), ts, pt, ownerID) {
		got, err := s.read()
		pkMust(t, err)
		if strings.Join(got, "\x00") != wantJoined {
			t.Errorf("SECURITY: [token-scope-envelope] %s returned %q, want %q", s.name, got, want)
		}
	}
}

func TestScopesRoundTripEveryReadSurface(t *testing.T) {
	for _, shape := range []struct {
		name   string
		scopes []string
	}{
		{"nil scopes", nil}, {"empty scopes", []string{}},
		{"single scope", []string{"customers:read"}}, {"multiple scopes", []string{"customers:*", "invoices:read"}},
	} {
		t.Run(shape.name, func(t *testing.T) {
			_, ts, _ := newTokenTestDB(t)
			pt, _ := tokMustIssue(t, ts, TokenSpec{Name: "t-" + shape.name, OwnerKind: "user", OwnerID: "u1", Scopes: shape.scopes})
			tokAssertScopesOnAllSurfaces(t, ts, pt, "u1", shape.scopes)
		})
	}
}

func TestTouchRevokeKeepScopeEnvelope(t *testing.T) {
	_, ts, _ := newTokenTestDB(t)
	ctx, want := context.Background(), []string{"customers:read", "invoices:write"}
	pt, rec := tokMustIssue(t, ts, TokenSpec{Name: "t", OwnerKind: "user", OwnerID: "u1", Scopes: want})
	pkMust(t, ts.TouchLastUsed(ctx, rec.ID, time.Now().UTC()))
	pkMust(t, ts.Revoke(ctx, rec.ID, "user", "u1"))
	if tok, err := ts.FindByHash(ctx, sha256hex(pt)); err != nil || tok == nil || tok.RevokedAt == nil || strings.Join(tok.Scopes, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("after touch+revoke: tok=%+v err=%v", tok, err)
	}
}

func TestCorruptScopesColumnNoPanicEverySurface(t *testing.T) {
	db, ts, _ := newTokenTestDB(t)
	pt, rec := tokMustIssue(t, ts, TokenSpec{Name: "t", OwnerKind: "user", OwnerID: "u1", Scopes: []string{"a:read"}})
	tokMustExecSQL(t, db, `UPDATE auth_api_tokens SET scopes = 'not-json{' WHERE id = $1`, rec.ID)
	tokAssertScopesOnAllSurfaces(t, ts, pt, "u1", nil)
}
