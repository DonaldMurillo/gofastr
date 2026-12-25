package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

//gofastr:test-reads /gofastr.settings.yml

func newInProcessAssuranceRig(t *testing.T) (*AuthManager, *TwoFAPlugin, *MemorySessionStore, User) {
	t.Helper()
	return newInProcessAssuranceRigWithConfig(t, AuthConfig{GlobalSessionLookup: true})
}

func newInProcessAssuranceRigWithConfig(t *testing.T, config AuthConfig) (*AuthManager, *TwoFAPlugin, *MemorySessionStore, User) {
	t.Helper()
	users := newUserStoreWithPassword()
	user := &BasicUser{ID: "42", Email: "local@example.com", Roles: []string{"user"}}
	e := &storeEntry{user: user}
	users.users[user.Email], users.byID[user.ID] = e, e
	sessions, twofa := NewMemorySessionStore(), NewTwoFAPlugin(TwoFAConfig{Store: NewMemoryTwoFAStore()})
	config.JWTSecret, config.UserStore, config.SessionStore, config.AllowInMemoryStores = "inprocess-assurance-test", users, sessions, true
	manager := New(config)
	manager.Use(NewCorePlugin().WithTwoFactorURL("/login/2fa"))
	manager.Use(twofa)
	okErr(t, manager.Init(nil))
	t.Cleanup(func() { okErr(t, manager.OnStop(context.Background())) })
	return manager, twofa, sessions, user
}

func newBuiltInAssuranceRig(t *testing.T) (*AuthManager, *TwoFAPlugin, *MemorySessionStore, User) {
	t.Helper()
	return newBuiltInAssuranceRigWithConfig(t, AuthConfig{})
}

func newBuiltInAssuranceRigWithConfig(t *testing.T, config AuthConfig) (*AuthManager, *TwoFAPlugin, *MemorySessionStore, User) {
	t.Helper()
	manager, twofa, sessions, user := newInProcessAssuranceRigWithConfig(t, config)
	db := setupTestDB(t)
	t.Cleanup(func() { okErr(t, db.Close()) })
	pgExec(t, db, `INSERT INTO users (id, email, password_hash) VALUES (?, ?, ?)`, user.GetID(), user.GetEmail(), "unused")
	manager.SetUserStore(NewEntityUserStore(db, "users"))
	return manager, twofa, sessions, user
}

func newBuiltInSessionAssuranceRig(t *testing.T, storeKind string) (*AuthManager, *TwoFAPlugin, SessionStore, User) {
	t.Helper()
	manager, twofa, _, user := newBuiltInAssuranceRig(t)
	if storeKind == "entity" {
		manager.SetSessionStore(NewEntitySessionStore(manager.UserStore().(*EntityUserStore).db, "sessions"))
	}
	return manager, twofa, manager.SessionStore(), user
}

func inProcessOuterContext(t *testing.T, manager *AuthManager, tokens ...string) context.Context {
	t.Helper()
	return inProcessOuterContextThrough(t, t.Context(), manager, nil, tokens...)
}

func inProcessOuterContextThrough(t *testing.T, ctx context.Context, manager *AuthManager, derive func(http.Handler) http.Handler, tokens ...string) context.Context {
	t.Helper()
	var captured context.Context
	var next http.Handler = http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { captured = r.Context() })
	if derive != nil {
		next = derive(next)
	}
	req := httptest.NewRequest(http.MethodGet, "/outer", nil).WithContext(ctx)
	for _, tok := range tokens {
		req.AddCookie(&http.Cookie{Name: manager.Config().SessionCookie, Value: tok})
	}
	SessionMiddleware(manager)(next).ServeHTTP(httptest.NewRecorder(), req)
	if captured == nil || GetCurrentUser(captured) == nil {
		t.Fatal("outer SessionMiddleware did not authenticate the cookie")
	}
	return captured
}

func inProcessAssuranceApp(manager *AuthManager, twofa *TwoFAPlugin) *framework.App {
	app := framework.NewApp()
	noContent := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	protected := twofa.RequireTwoFA()(noContent)
	app.Router().Get("/protected", SessionMiddleware(manager)(RequireAuth(manager.JWT())(protected)))
	app.Router().Get("/twofa-only", protected)
	app.Router().Get("/session-only", SessionMiddleware(manager)(RequireSession()(noContent)))
	manager.RegisterRoutes(app.Router())
	return app
}

func enableAssuranceTwoFA(t *testing.T, twofa *TwoFAPlugin, userID string) {
	t.Helper()
	okErr(t, twofa.store.SetTwoFA(t.Context(), userID, &TwoFAState{Enabled: true}))
}

func mintAssuranceSession(t *testing.T, sessions SessionStore, userID string) *Session {
	t.Helper()
	sess, err := sessions.Create(t.Context(), userID, time.Hour)
	okErr(t, err)
	return sess
}

func mintVerifiedAssuranceSession(t *testing.T, sessions SessionStore, userID string) *Session {
	t.Helper()
	sess := mintAssuranceSession(t, sessions, userID)
	okErr(t, sessions.(SessionTwoFAMarker).MarkTwoFactorVerified(t.Context(), sess.Token))
	return sess
}

func serveCtx(h http.Handler, method, path string, ctx context.Context, opts ...reqOption) *httptest.ResponseRecorder {
	all := append([]reqOption{withCtx(func(context.Context) context.Context { return ctx })}, opts...)
	return serveReq(h, method, path, nil, all...)
}

// ─── tenant resolution & recheck ────────────────────────────────────────────

func TestSessionRecheckAfterTenantResolution(t *testing.T) {
	for _, storeKind := range []string{"memory", "entity"} {
		t.Run(storeKind, func(t *testing.T) { testSessionRecheckAfterTenantResolution(t, storeKind) })
	}
}

func testSessionRecheckAfterTenantResolution(t *testing.T, storeKind string) {
	t.Helper()
	manager, twofa, sessions, user := newBuiltInSessionAssuranceRig(t, storeKind)
	enableAssuranceTwoFA(t, twofa, user.GetID())
	session := mintVerifiedAssuranceSession(t, sessions, user.GetID())
	resolvedTenant := "tenant-a"
	resolve := tenant.ResolveMiddleware(func(ctx context.Context) string {
		if GetCurrentUser(ctx) == nil {
			t.Fatal("tenant resolution ran before session authentication")
		}
		return resolvedTenant
	})
	ctx := inProcessOuterContextThrough(t, t.Context(), manager, resolve, session.Token)
	for _, tenantID := range []string{"tenant-a", "tenant-b", ""} {
		resolvedTenant = tenantID
		refreshed, ok := handler.RecheckPrincipal(ctx)
		if !ok || handler.GetTenantID(refreshed) != tenantID || GetCurrentUser(refreshed).GetID() != user.GetID() {
			t.Fatalf("RecheckPrincipal(%q) failed: ok=%v", tenantID, ok)
		}
		wantCode(t, serveCtx(inProcessAssuranceApp(manager, twofa).InProcessHandler(), http.MethodGet, "/protected", refreshed), http.StatusNoContent)
		ctx = refreshed
	}
	_, err := sessions.(SessionUserPurger).DeleteByUser(t.Context(), user.GetID())
	okErr(t, err)
	if _, ok := handler.RecheckPrincipal(ctx); ok {
		t.Fatal("revoked session kept the held request authenticated")
	}
}

func TestInProcessTwoFAAssuranceAfterTenantResolution(t *testing.T) {
	for _, tc := range []struct {
		name, storeKind string
		mint            func(*testing.T, SessionStore, string) *Session
		want            int
	}{
		{"memory/Verified", "memory", mintVerifiedAssuranceSession, http.StatusNoContent},
		{"memory/Unverified", "memory", mintAssuranceSession, http.StatusForbidden},
		{"entity/Verified", "entity", mintVerifiedAssuranceSession, http.StatusNoContent},
		{"entity/Unverified", "entity", mintAssuranceSession, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manager, twofa, sessions, user := newBuiltInSessionAssuranceRig(t, tc.storeKind)
			enableAssuranceTwoFA(t, twofa, user.GetID())
			sess := tc.mint(t, sessions, user.GetID())
			resolve := tenant.ResolveMiddleware(func(ctx context.Context) string {
				if GetCurrentUser(ctx) == nil {
					t.Fatal("tenant resolution ran before session authentication")
				}
				return "tenant-a"
			})
			ctx := inProcessOuterContextThrough(t, t.Context(), manager, resolve, sess.Token)
			if handler.GetTenantID(ctx) != "tenant-a" {
				t.Fatal("outer request did not resolve tenant-a")
			}
			wantCode(t, serveCtx(inProcessAssuranceApp(manager, twofa).InProcessHandler(), http.MethodGet, "/protected", ctx), tc.want)
		})
	}
}

// ─── 2FA assurance matrix ───────────────────────────────────────────────────

type assuranceCase struct {
	name       string
	unenrolled bool
	verified   bool
	second     string
	status     int
}

func TestInProcessTwoFAAssurance(t *testing.T) {
	for _, tc := range []assuranceCase{
		{"SteppedUp", false, true, "", http.StatusNoContent},
		{"Unenrolled", true, false, "", http.StatusNoContent},
		{"Unverified", false, false, "", http.StatusForbidden},
		{"UnverifiedThenVerified", false, false, "verified", http.StatusNoContent},
		{"VerifiedThenUnverified", false, true, "unverified", http.StatusNoContent},
		{"OtherUserVerified", false, false, "other", http.StatusForbidden},
		{"PendingVerified", false, false, "pending", http.StatusForbidden},
		{"ExpiredVerified", false, false, "expired", http.StatusForbidden},
		{"RevokedVerified", false, false, "revoked", http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) { runAssuranceCase(t, tc) })
	}
}

func runAssuranceCase(t *testing.T, tc assuranceCase) {
	t.Helper()
	manager, twofa, sessions, user := newInProcessAssuranceRig(t)
	if !tc.unenrolled {
		enableAssuranceTwoFA(t, twofa, user.GetID())
	}
	sess := mintAssuranceSession(t, sessions, user.GetID())
	if tc.verified {
		okErr(t, sessions.MarkTwoFactorVerified(t.Context(), sess.Token))
	}
	tokens := []string{sess.Token}
	if tc.second != "" {
		tokens = append(tokens, buildSecondAssuranceToken(t, manager, sessions, user, tc.second))
	}
	app, outerCtx := inProcessAssuranceApp(manager, twofa), inProcessOuterContext(t, manager, tokens...)
	var ckOpts []reqOption
	for _, tok := range tokens {
		ckOpts = append(ckOpts, withCookie(&http.Cookie{Name: manager.Config().SessionCookie, Value: tok}))
	}
	t.Run("Network", func(t *testing.T) {
		wantCode(t, serveCtx(app.Router(), http.MethodGet, "/twofa-only", outerCtx, ckOpts...), tc.status)
	})
	t.Run("Local", func(t *testing.T) {
		wantCode(t, serveCtx(app.InProcessHandler(), http.MethodGet, "/protected", outerCtx), tc.status)
	})
}

func buildSecondAssuranceToken(t *testing.T, manager *AuthManager, sessions *MemorySessionStore, user User, kind string) string {
	t.Helper()
	secondUser := user
	if kind == "other" {
		var err error
		secondUser, err = manager.UserStore().CreateUser(t.Context(), "other@example.com", "", nil)
		okErr(t, err)
	}
	steppedUp := mintAssuranceSession(t, sessions, secondUser.GetID())
	if kind != "unverified" {
		okErr(t, sessions.MarkTwoFactorVerified(t.Context(), steppedUp.Token))
	}
	mutateSessionState(t, sessions, steppedUp.Token, kind)
	return steppedUp.Token
}

func mutateSessionState(t *testing.T, sessions *MemorySessionStore, token, kind string) {
	t.Helper()
	switch kind {
	case "pending":
		okErr(t, sessions.MarkPendingTwoFactor(t.Context(), token))
	case "expired":
		sessions.mu.Lock()
		sessions.sessions[token].ExpiresAt = time.Now().Add(-time.Hour)
		sessions.mu.Unlock()
	case "revoked":
		okErr(t, sessions.Delete(t.Context(), token))
	}
}

// ─── principal, manager & tenant binding ────────────────────────────────────

func TestInProcessTwoFAAssurancePrincipalBinding(t *testing.T) {
	manager, twofa, sessions, user := newInProcessAssuranceRig(t)
	outerCtx := inProcessOuterContext(t, manager, mintAssuranceSession(t, sessions, user.GetID()).Token)
	app := inProcessAssuranceApp(manager, twofa)
	for _, tc := range []struct {
		name string
		ctx  context.Context
	}{
		{"SwappedUser", handler.SetUser(outerCtx, &BasicUser{ID: "other-user"})},
		{"ClearedUser", handler.SetUser(outerCtx, nil)},
		{"NoAssurance", handler.SetUser(t.Context(), user)},
		{"NoAssuranceEmptyUserID", handler.SetUser(t.Context(), &BasicUser{})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantErrReason(t, serveCtx(app.InProcessHandler(), http.MethodGet, "/twofa-only", tc.ctx), http.StatusUnauthorized, "no_session")
		})
	}
}

func TestInProcessTwoFAAssuranceManagerBinding(t *testing.T) {
	issuer, _, issuerSessions, issuerUser := newInProcessAssuranceRig(t)
	receiver, twofa, receiverSessions, receiverUser := newInProcessAssuranceRig(t)
	if issuerUser.GetID() != "42" || receiverUser.GetID() != issuerUser.GetID() {
		t.Fatal("auth realms must contain the same user id")
	}
	enableAssuranceTwoFA(t, twofa, receiverUser.GetID())
	for _, tc := range []struct {
		name     string
		mgr      *AuthManager
		sessions *MemorySessionStore
		want     int
	}{
		{"OtherManager", issuer, issuerSessions, http.StatusUnauthorized},
		{"OwnManager", receiver, receiverSessions, http.StatusNoContent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sess := mintVerifiedAssuranceSession(t, tc.sessions, "42")
			ctx := handler.SetUser(inProcessOuterContext(t, tc.mgr, sess.Token), receiverUser)
			rec := serveCtx(inProcessAssuranceApp(receiver, twofa).InProcessHandler(), http.MethodGet, "/protected", ctx)
			if tc.want == http.StatusUnauthorized {
				wantErrReason(t, rec, http.StatusUnauthorized, "no_session")
			} else {
				wantCode(t, rec, tc.want)
			}
		})
	}
}

type tenantScopedAssuranceUsers struct {
	UserStore
	tenantID string
}

func (s tenantScopedAssuranceUsers) FindByID(ctx context.Context, userID string) (User, error) {
	if handler.GetTenantID(ctx) != s.tenantID {
		return nil, ErrUserNotFound
	}
	return s.UserStore.FindByID(ctx, userID)
}

type tenantScopedAssuranceSessions struct {
	SessionStore
	tenantID string
}

func (s tenantScopedAssuranceSessions) Get(ctx context.Context, token string) (*Session, error) {
	if handler.GetTenantID(ctx) != s.tenantID {
		return nil, ErrSessionNotFound
	}
	return s.SessionStore.Get(ctx, token)
}

func newTenantScopedAssuranceRig(t *testing.T, tenantID string) (*AuthManager, *TwoFAPlugin, *MemorySessionStore, User) {
	t.Helper()
	manager, twofa, sessions, user := newInProcessAssuranceRigWithConfig(t, AuthConfig{})
	manager.SetUserStore(tenantScopedAssuranceUsers{UserStore: manager.UserStore(), tenantID: tenantID})
	manager.SetSessionStore(tenantScopedAssuranceSessions{SessionStore: sessions, tenantID: tenantID})
	return manager, twofa, sessions, user
}

func TestInProcessTwoFAAssuranceTenantBinding(t *testing.T) {
	manager, twofa, sessions, user := newTenantScopedAssuranceRig(t, "tenant-a")
	enableAssuranceTwoFA(t, twofa, user.GetID())
	sess := mintVerifiedAssuranceSession(t, sessions, user.GetID())
	ctx := inProcessOuterContextThrough(t, handler.SetTenantID(t.Context(), "tenant-a"), manager, nil, sess.Token)
	for _, tc := range []struct {
		tenant string
		status int
	}{{"tenant-a", http.StatusNoContent}, {"tenant-b", http.StatusUnauthorized}, {"", http.StatusUnauthorized}} {
		t.Run(tc.tenant, func(t *testing.T) {
			wantCode(t, serveCtx(inProcessAssuranceApp(manager, twofa).InProcessHandler(), http.MethodGet, "/protected", handler.SetTenantID(ctx, tc.tenant)), tc.status)
		})
	}
}

func TestInProcessTwoFAAssuranceCustomStoreDefaultTenantBinding(t *testing.T) {
	testInProcessTwoFAAssuranceCustomStoreTenantBinding(t, AuthConfig{}, func(target string) int {
		if target == "tenant-a" {
			return http.StatusNoContent
		}
		return http.StatusUnauthorized
	})
}

func TestInProcessTwoFAAssuranceCustomStoreGlobalSessionLookup(t *testing.T) {
	testInProcessTwoFAAssuranceCustomStoreTenantBinding(t, AuthConfig{GlobalSessionLookup: true}, func(string) int {
		return http.StatusNoContent
	})
}

func testInProcessTwoFAAssuranceCustomStoreTenantBinding(t *testing.T, config AuthConfig, wantFor func(string) int) {
	t.Helper()
	for _, storeKind := range []string{"users", "sessions", "both"} {
		t.Run(storeKind, func(t *testing.T) {
			manager, twofa, sessions, user := newBuiltInAssuranceRigWithConfig(t, config)
			if storeKind != "sessions" {
				manager.SetUserStore(tenantScopedAssuranceUsers{UserStore: manager.UserStore(), tenantID: "tenant-a"})
			}
			if storeKind != "users" {
				manager.SetSessionStore(tenantScopedAssuranceSessions{SessionStore: sessions, tenantID: "tenant-a"})
			}
			enableAssuranceTwoFA(t, twofa, user.GetID())
			sess := mintVerifiedAssuranceSession(t, sessions, user.GetID())
			ctx := inProcessOuterContextThrough(t, handler.SetTenantID(t.Context(), "tenant-a"), manager, nil, sess.Token)
			checkCustomTenantTargets(t, manager, twofa, ctx, wantFor)
		})
	}
}

func checkCustomTenantTargets(t *testing.T, manager *AuthManager, twofa *TwoFAPlugin, ctx context.Context, wantFor func(string) int) {
	t.Helper()
	for _, targetTenant := range []string{"tenant-a", "tenant-b", ""} {
		t.Run(targetTenant, func(t *testing.T) {
			app := inProcessAssuranceApp(manager, twofa)
			app.Use(tenant.ResolveMiddleware(func(context.Context) string { return targetTenant }))
			wantCode(t, serveCtx(app.InProcessHandler(), http.MethodGet, "/protected", ctx), wantFor(targetTenant))
		})
	}
}

func TestSessionRecheckPreservesLookupTenant(t *testing.T) {
	for _, lookupTenant := range []string{"tenant-a", ""} {
		t.Run(lookupTenant, func(t *testing.T) { checkLookupTenantRecheck(t, lookupTenant) })
	}
}

func checkLookupTenantRecheck(t *testing.T, lookupTenant string) {
	t.Helper()
	manager, twofa, sessions, user := newTenantScopedAssuranceRig(t, lookupTenant)
	enableAssuranceTwoFA(t, twofa, user.GetID())
	sess := mintVerifiedAssuranceSession(t, sessions, user.GetID())
	resolve := tenant.ResolveMiddleware(func(context.Context) string { return "tenant-b" })
	ctx := inProcessOuterContextThrough(t, handler.SetTenantID(t.Context(), lookupTenant), manager, resolve, sess.Token)
	for range 2 {
		refreshed, ok := handler.RecheckPrincipal(ctx)
		if !ok || handler.GetTenantID(refreshed) != "tenant-b" {
			t.Fatal("identity recheck lost lookup tenant or overrode authorization tenant")
		}
		ctx = refreshed
	}
	for _, tc := range []struct {
		target string
		want   int
	}{{lookupTenant, http.StatusNoContent}, {"tenant-b", http.StatusUnauthorized}} {
		wantCode(t, serveCtx(inProcessAssuranceApp(manager, twofa).InProcessHandler(), http.MethodGet, "/protected", handler.SetTenantID(ctx, tc.target)), tc.want)
	}
	_, err := sessions.DeleteByUser(t.Context(), user.GetID())
	okErr(t, err)
	if _, ok := handler.RecheckPrincipal(ctx); ok {
		t.Fatal("revoked partitioned session kept the held request authenticated")
	}
}

// ─── recheck candidates & boundary tests ────────────────────────────────────

type recheckCandidateCase struct {
	name, change, secondUserID string
	recheck                    bool
	status                     int
}

func TestInProcessTwoFAAssuranceRecheckCandidates(t *testing.T) {
	for _, tc := range []recheckCandidateCase{
		{"LaterVerified", "", "42", true, http.StatusNoContent},
		{"FirstRevoked", "first-revoked", "42", true, http.StatusNoContent},
		{"AllRevoked", "all-revoked", "42", false, 0},
		{"LaterPending", "pending", "42", true, http.StatusForbidden},
		{"LaterExpired", "expired", "42", true, http.StatusForbidden},
		{"LaterRevoked", "second-revoked", "42", true, http.StatusForbidden},
		{"OtherUser", "", "other-user", true, http.StatusForbidden},
		{"CannotSwitchUser", "first-revoked", "other-user", false, 0},
		{"DownstreamTenantChange", "tenant", "42", true, http.StatusNoContent},
	} {
		t.Run(tc.name, func(t *testing.T) { runRecheckCandidateCase(t, tc) })
	}
}

func runRecheckCandidateCase(t *testing.T, tc recheckCandidateCase) {
	t.Helper()
	manager, twofa, sessions, user := newInProcessAssuranceRig(t)
	enableAssuranceTwoFA(t, twofa, user.GetID())
	first := mintAssuranceSession(t, sessions, user.GetID())
	second := mintVerifiedAssuranceSession(t, sessions, tc.secondUserID)
	manager.UserStore().(*userStoreWithPassword).byID["other-user"] = &storeEntry{user: &BasicUser{ID: "other-user"}}

	ctx := inProcessOuterContextThrough(t, handler.SetTenantID(t.Context(), "tenant-a"), manager, nil, first.Token, second.Token)
	if assurance, ok := ctx.Value(sessionAssuranceKey{}).(sessionAssurance); !ok || assurance.tenantID != "" {
		t.Fatal("global lookup recorded a tenant binding from the pre-seeded context")
	}
	ctx = applyRecheckChange(t, sessions, first.Token, second.Token, ctx, tc.change)
	refreshed, ok := handler.RecheckPrincipal(ctx)
	if ok != tc.recheck {
		t.Fatalf("RecheckPrincipal = %v, want %v", ok, tc.recheck)
	}
	if !ok {
		return
	}
	for range 2 {
		wantCode(t, serveCtx(inProcessAssuranceApp(manager, twofa).InProcessHandler(), http.MethodGet, "/protected", refreshed), tc.status)
		if refreshed, ok = handler.RecheckPrincipal(refreshed); !ok {
			t.Fatal("refreshed principal lost its recheck")
		}
	}
}

func applyRecheckChange(t *testing.T, sessions *MemorySessionStore, firstTok, secondTok string, ctx context.Context, change string) context.Context {
	t.Helper()
	if change == "all-revoked" || change == "first-revoked" {
		okErr(t, sessions.Delete(t.Context(), firstTok))
	}
	switch change {
	case "all-revoked", "second-revoked":
		mutateSessionState(t, sessions, secondTok, "revoked")
	case "pending", "expired":
		mutateSessionState(t, sessions, secondTok, change)
	case "tenant":
		return handler.SetTenantID(ctx, "tenant-b")
	}
	return ctx
}

func TestInProcessTwoFAAssuranceResolvesPrincipalOnce(t *testing.T) {
	manager, twofa, sessions, user := newInProcessAssuranceRig(t)
	enableAssuranceTwoFA(t, twofa, user.GetID())
	unverified := mintAssuranceSession(t, sessions, user.GetID())
	verified := mintVerifiedAssuranceSession(t, sessions, user.GetID())
	lookups, orig := 0, manager.UserStore()
	uStore := newHookUserStore()
	uStore.onFindByID = func(ctx context.Context, userID string) (User, error) {
		lookups++
		if lookups > 1 {
			return nil, errors.New("a later user lookup failed")
		}
		return orig.FindByID(ctx, userID)
	}
	manager.SetUserStore(uStore)
	outerCtx := inProcessOuterContext(t, manager, unverified.Token, verified.Token)
	wantCode(t, serveCtx(inProcessAssuranceApp(manager, twofa).InProcessHandler(), http.MethodGet, "/protected", outerCtx), http.StatusNoContent)
	if lookups != 1 {
		t.Fatalf("user lookups = %d, want 1", lookups)
	}
}

func TestInProcessTwoFAAssuranceNetworkBoundary(t *testing.T) {
	manager, twofa, sessions, user := newInProcessAssuranceRig(t)
	outerCtx := inProcessOuterContext(t, manager, mintAssuranceSession(t, sessions, user.GetID()).Token)
	outerCtx = context.WithValue(outerCtx, sessionAssuranceKey{}, sessionAssurance{manager: manager, userID: user.GetID(), verified: true})
	wantErrReason(t, serveCtx(inProcessAssuranceApp(manager, twofa).Router(), http.MethodGet, "/twofa-only", outerCtx), http.StatusUnauthorized, "no_session")
}

func TestInProcessTwoFAAssuranceNestedAnonymous(t *testing.T) {
	manager, twofa, sessions, user := newInProcessAssuranceRig(t)
	enableAssuranceTwoFA(t, twofa, user.GetID())
	sess := mintVerifiedAssuranceSession(t, sessions, user.GetID())
	outerCtx := inProcessOuterContext(t, manager, sess.Token)
	other, _, _, _ := newInProcessAssuranceRig(t)
	app := inProcessAssuranceApp(manager, twofa)
	inner := SessionMiddleware(other)(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
		if GetCurrentUser(req.Context()) != nil {
			t.Fatal("inner anonymous SessionMiddleware retained outer principal")
		}
		wantCode(t, serveCtx(app.InProcessHandler(), http.MethodGet, "/twofa-only", handler.SetUser(req.Context(), user)), http.StatusUnauthorized)
		for _, op := range []struct {
			method, path string
			status       int
		}{
			{http.MethodGet, "/twofa-only", http.StatusUnauthorized},
			{http.MethodPost, "/auth/logout", http.StatusForbidden},
			{http.MethodPost, "/auth/2fa/disable", http.StatusForbidden},
		} {
			wantCode(t, serveCtx(app.InProcessHandler(), op.method, op.path, req.Context()), op.status)
		}
	}))
	serveCtx(inner, http.MethodGet, "/inner", outerCtx)
	_, err := sessions.Get(t.Context(), sess.Token)
	okErr(t, err)
	if st, err := twofa.store.GetTwoFA(t.Context(), user.GetID()); err != nil || st == nil || !st.Enabled {
		t.Fatalf("Local disable changed outer factor: %+v, %v", st, err)
	}
}

func TestInProcessTwoFAAssuranceSnapshot(t *testing.T) {
	manager, twofa, sessions, user := newInProcessAssuranceRig(t)
	enableAssuranceTwoFA(t, twofa, user.GetID())
	sess := mintVerifiedAssuranceSession(t, sessions, user.GetID())
	outerCtx := inProcessOuterContext(t, manager, sess.Token)
	okErr(t, sessions.Delete(t.Context(), sess.Token))
	wantCode(t, serveCtx(inProcessAssuranceApp(manager, twofa).InProcessHandler(), http.MethodGet, "/protected", outerCtx), http.StatusNoContent)
}

func TestInProcessTwoFAAssuranceResolutionFailure(t *testing.T) {
	manager, twofa, sessions, user := newInProcessAssuranceRig(t)
	outerCtx := inProcessOuterContext(t, manager, mintAssuranceSession(t, sessions, user.GetID()).Token)
	app := inProcessAssuranceApp(manager, twofa)
	for _, tc := range []struct {
		name       string
		session    *Session
		sessionErr error
		user       User
		userErr    error
	}{
		{"SessionStoreError", nil, errors.New("store unavailable"), user, nil},
		{"MissingSession", nil, ErrSessionNotFound, user, nil},
		{"NilSession", nil, nil, user, nil},
		{"PendingSession", &Session{UserID: user.GetID(), PendingTwoFactor: true}, nil, user, nil},
		{"UserStoreError", &Session{UserID: user.GetID()}, nil, nil, errors.New("store unavailable")},
		{"MissingUser", &Session{UserID: user.GetID()}, nil, nil, ErrUserNotFound},
		{"NilUser", &Session{UserID: user.GetID()}, nil, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sStore, uStore := newHookSessionStore(), newHookUserStore()
			sStore.onGet = func(context.Context, string) (*Session, error) { return tc.session, tc.sessionErr }
			uStore.onFindByID = func(context.Context, string) (User, error) { return tc.user, tc.userErr }
			innerRig := newAuthRig(t, rigSessionStore(sStore), rigUserStore(uStore))
			inner := SessionMiddleware(innerRig.mgr, WithSessionLogger(nil))(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if GetCurrentUser(r.Context()) != nil {
					t.Error("failed resolution kept the outer user")
				}
				app.InProcessHandler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/twofa-only", nil).WithContext(handler.SetUser(r.Context(), user)))
			}))
			rec := serveCtx(inner, http.MethodGet, "/inner", outerCtx, withCookie(&http.Cookie{Name: innerRig.mgr.Config().SessionCookie, Value: "inner"}))
			wantCode(t, rec, http.StatusUnauthorized)
		})
	}
}

func TestInProcessRequireSessionTrustsContextUser(t *testing.T) {
	manager, twofa, _, user := newInProcessAssuranceRig(t)
	wantCode(t, serveCtx(inProcessAssuranceApp(manager, twofa).InProcessHandler(), http.MethodGet, "/session-only", handler.SetUser(t.Context(), user)), http.StatusNoContent)
}

func mountAccountGatePlugins(t *testing.T, manager *AuthManager, twofa *TwoFAPlugin, app *framework.App) {
	t.Helper()
	_, tokens, _ := newTokenTestDB(t)
	plugins := []AuthPlugin{
		NewAccountsPlugin(),
		NewTokensPlugin(tokens),
		NewPasskeyPlugin(PasskeyConfig{NoAddedNotice: true, RPID: "example.com", Origins: []string{"https://example.com"}, TwoFactorURL: "/2fa"}),
		NewOAuth2Plugin(OAuth2Config{TwoFactorURL: "/2fa"}),
		NewEmailVerificationPlugin(EmailVerificationConfig{BaseURL: "https://example.com"}),
		NewPasswordResetPlugin(PasswordResetConfig{BaseURL: "https://example.com"}),
		NewMagicLinkPlugin(MagicLinkConfig{BaseURL: "https://example.com", TwoFactorURL: "/2fa"}),
	}
	gateHandler := func(fn func(http.ResponseWriter, *http.Request) bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if fn(w, r) {
				w.WriteHeader(http.StatusNoContent)
			}
		}
	}
	for _, plugin := range plugins {
		okErr(t, plugin.Init(manager))
		plugin.(AuthPluginRoutes).RegisterRoutes(app.Router(), manager.Config().BasePath)
		switch g := plugin.(type) {
		case *AccountsPlugin:
			app.Router().Get("/account-gate/accounts", gateHandler(func(w http.ResponseWriter, r *http.Request) bool { _, ok := g.requireUserID(w, r); return ok }))
		case *TokensPlugin:
			app.Router().Get("/account-gate/tokens", gateHandler(func(w http.ResponseWriter, r *http.Request) bool { _, ok := g.requireSessionUserID(w, r); return ok }))
		case *PasskeyPlugin:
			app.Router().Get("/account-gate/passkeys", gateHandler(func(w http.ResponseWriter, r *http.Request) bool { _, ok := g.requireFullSession(w, r); return ok }))
		case *OAuth2Plugin:
			app.Router().Get("/account-gate/oauth", gateHandler(func(w http.ResponseWriter, r *http.Request) bool { _, ok := g.requireSessionUserID(w, r); return ok }))
		}
		if stopper, ok := plugin.(AuthPluginOnStop); ok {
			t.Cleanup(func() { okErr(t, stopper.OnStop(context.Background())) })
		}
	}
	app.Router().Post("/step-up", gateHandler(func(w http.ResponseWriter, r *http.Request) bool {
		_, ok := twofa.requireStepUpSession(w, r)
		return ok
	}))
}

func TestInProcessAccountOperations(t *testing.T) {
	manager, twofa, sessions, user := newInProcessAssuranceRig(t)
	app := inProcessAssuranceApp(manager, twofa)
	mountAccountGatePlugins(t, manager, twofa, app)
	outerCtx := inProcessOuterContext(t, manager, mintAssuranceSession(t, sessions, user.GetID()).Token)
	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/auth/login"}, {http.MethodPost, "/auth/register"},
		{http.MethodPost, "/auth/logout"}, {http.MethodGet, "/auth/me"},
		{http.MethodPost, "/auth/password"}, {http.MethodPost, "/auth/2fa/enroll"},
		{http.MethodPost, "/auth/2fa/verify"}, {http.MethodPost, "/auth/2fa/challenge"},
		{http.MethodPost, "/auth/2fa/disable"}, {http.MethodPost, "/auth/2fa/backup-codes"},
		{http.MethodPost, "/step-up"}, {http.MethodGet, "/account-gate/accounts"},
		{http.MethodGet, "/account-gate/tokens"}, {http.MethodGet, "/account-gate/passkeys"},
		{http.MethodGet, "/account-gate/oauth"}, {http.MethodPost, "/auth/passkey/login/options"},
		{http.MethodPost, "/auth/passkey/login"}, {http.MethodPost, "/auth/passkey/register/options"},
		{http.MethodPost, "/auth/passkey/register"}, {http.MethodGet, "/auth/passkey/list"},
		{http.MethodPost, "/auth/passkey/delete"}, {http.MethodPost, "/auth/tokens"},
		{http.MethodGet, "/auth/tokens"}, {http.MethodDelete, "/auth/tokens/token-id"},
		{http.MethodGet, "/auth/oauth/provider"}, {http.MethodGet, "/auth/oauth/provider/link"},
		{http.MethodGet, "/auth/oauth/provider/callback"}, {http.MethodGet, "/auth/accounts"},
		{http.MethodDelete, "/auth/unlink/provider"}, {http.MethodPost, "/auth/send-verification"},
		{http.MethodGet, "/auth/verify-email"}, {http.MethodPost, "/auth/forgot-password"},
		{http.MethodPost, "/auth/reset-password"}, {http.MethodPost, "/auth/magic-link/send"},
		{http.MethodGet, "/auth/magic-link/verify"}, {http.MethodPost, "/auth/magic-link/verify"},
	} {
		t.Run(tc.method+tc.path, func(t *testing.T) {
			rec := serveReq(app.InProcessHandler(), tc.method, tc.path, strings.NewReader(`{}`),
				withContentType("application/json"), withCtx(func(context.Context) context.Context { return outerCtx }))
			wantCode(t, rec, http.StatusForbidden)
		})
	}
}
