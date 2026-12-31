package admin

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/embed"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/internal/clientip"
)

func gatedEnv(t *testing.T, cfg Config) *env {
	return setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, cfg, func(x *env, c *Config) {
		c.Entities = []string{"posts"}
		c.Queue = newDBQueue(t, x.db)
	})
}

var gatedPages = []string{
	"/admin", "/admin/search", "/admin/queue", "/admin/audit",
	"/admin/entities/posts", "/admin/entities/posts/create", "/admin/entities/posts/p1", "/admin/_count/posts",
}

func TestGateRefusesAnonymous(t *testing.T) {
	x := gatedEnv(t, Config{})
	for _, p := range gatedPages {
		mustStatus(t, get(x.as(nil), p), http.StatusUnauthorized)
	}
	mustStatus(t, post(x.as(nil), "/admin/_palette", url.Values{"q": {"a"}}), http.StatusUnauthorized)
}

func TestGateRefusesNonAdmin(t *testing.T) {
	x := gatedEnv(t, Config{})
	for _, user := range []any{aReader, struct{}{}} {
		for _, p := range gatedPages {
			mustStatus(t, get(x.as(user), p), http.StatusForbidden)
		}
		mustStatus(t, post(x.as(user), "/admin/api/posts", url.Values{"title": {"x"}}), http.StatusForbidden)
	}
	var n int
	_ = x.db.QueryRow(`SELECT COUNT(*) FROM posts`).Scan(&n)
	if n != 0 {
		t.Fatalf("refused create wrote %d rows", n)
	}
}

func TestGateAdmitsAdmin(t *testing.T) {
	x := gatedEnv(t, Config{})
	for _, p := range []string{"/admin", "/admin/search", "/admin/queue", "/admin/audit", "/admin/entities/posts"} {
		mustStatus(t, get(x.as(theAdmin), p), http.StatusOK)
	}
}

func TestGateHonorsAdminRole(t *testing.T) {
	x := gatedEnv(t, Config{AdminRole: "ops"})
	mustStatus(t, get(x.as(theAdmin), "/admin"), http.StatusForbidden)
	mustStatus(t, get(x.as(roleUser{id: "o", roles: []string{"ops"}}), "/admin"), http.StatusOK)
}

func TestGateSendsSignedOutToLogin(t *testing.T) {
	x := gatedEnv(t, Config{LoginPath: "/login"})
	rr := get(x.as(nil), "/admin/queue")
	if (rr.Code != http.StatusSeeOther && rr.Code != http.StatusFound) || rr.Header().Get("Location") != "/login?next=%2Fadmin%2Fqueue" {
		t.Fatalf("signed-out page = %d %q", rr.Code, rr.Header().Get("Location"))
	}
	rr = get(x.as(nil), "/admin/_count/posts")
	if rr.Code != http.StatusSeeOther || rr.Header().Get("Location") != "/login?next=%2Fadmin%2F_count%2Fposts" {
		t.Errorf("signed-out count = %d %q", rr.Code, rr.Header().Get("Location"))
	}
	for p, want := range map[string]string{
		"/admin/entities/posts/a%2Fb": "/login?next=%2Fadmin%2Fentities%2Fposts%2Fa%252Fb",
		"/admin/_count/a%2Fb":         "/login?next=%2Fadmin%2F_count%2Fa%252Fb",
	} {
		if loc := get(x.as(nil), p).Header().Get("Location"); loc != want {
			t.Errorf("signed-out %s: Location %q, want %q", p, loc, want)
		}
	}
	mustStatus(t, post(x.as(nil), "/admin/queue/_replay/j1", nil), http.StatusUnauthorized)
	mustStatus(t, get(x.as(aReader), "/admin/queue"), http.StatusForbidden)
}

func TestGateRefusesAnEmbedGrant(t *testing.T) {
	ctx := embed.WithGrant(handler.SetUser(context.Background(), theAdmin), embed.Grant{Surface: "reports", Subject: "root", Scopes: []string{"reports:read"}, Origin: "https://acme.example"})
	if (&Battery{}).authorized(ctx) || (&Battery{cfg: Config{Authorize: func(context.Context) bool { return true }}}).authorized(ctx) {
		t.Error("embed grant reached back office")
	}
	if !(&Battery{}).authorized(handler.SetUser(context.Background(), theAdmin)) {
		t.Error("admin session refused")
	}
}

func TestAuthorizeCannotLiftAScopelessToken(t *testing.T) {
	open := &Battery{cfg: Config{Authorize: func(context.Context) bool { return true }}}
	for _, scopes := range [][]string{{"customers:read"}, {}} {
		if open.authorized(auth.WithTokenScopes(handler.SetUser(context.Background(), theAdmin), scopes)) {
			t.Errorf("Authorize lifted refusal of %v token", scopes)
		}
	}
	if !open.authorized(auth.WithTokenScopes(handler.SetUser(context.Background(), theAdmin), []string{AdminScope})) {
		t.Error("Authorize refused token with AdminScope")
	}
}

func TestGateHonorsADeciderDeny(t *testing.T) {
	deny := func(context.Context, []string, access.Permission, access.Ref) access.Decision {
		return access.DecisionDeny
	}
	abstain := func(context.Context, []string, access.Permission, access.Ref) access.Decision {
		return access.DecisionAbstain
	}
	ctx := access.WithDecider(handler.SetUser(context.Background(), theAdmin), deny)
	if (&Battery{}).authorized(ctx) || (&Battery{cfg: Config{Authorize: func(context.Context) bool { return true }}}).authorized(ctx) {
		t.Error("Decider deny admitted admin")
	}
	if !(&Battery{}).authorized(access.WithDecider(handler.SetUser(context.Background(), theAdmin), abstain)) {
		t.Error("abstaining Decider refused admin")
	}
}

func TestGateHeadersOnEveryAnswer(t *testing.T) {
	x := gatedEnv(t, Config{})
	for _, p := range []string{"/admin", "/admin/entities/posts", "/admin/_count/posts"} {
		for _, user := range []any{nil, theAdmin} {
			rr := get(x.as(user), p)
			if !strings.Contains(rr.Header().Get("Cache-Control"), "no-store") || rr.Header().Get("X-Content-Type-Options") != "nosniff" {
				t.Errorf("%s (%v) headers missing: %v", p, user, rr.Header())
			}
		}
	}
	rr := post(x.as(theAdmin), "/admin/_palette", url.Values{"q": {"po"}})
	if rr.Code != http.StatusOK || !strings.Contains(rr.Header().Get("Cache-Control"), "no-store") {
		t.Errorf("palette = %d %q", rr.Code, rr.Header().Get("Cache-Control"))
	}
}

func TestGateRefusesCrossSitePosts(t *testing.T) {
	x := gatedEnv(t, Config{})
	for _, p := range []string{"/admin/api/posts", "/admin/queue/_replay/j1", "/admin/_palette"} {
		req := newPost(p, url.Values{"title": {"x"}})
		req.Header.Set("Sec-Fetch-Site", "cross-site")
		req.Header.Set("Origin", "https://evil.example")
		mustContain(t, mustStatus(t, serve(x.as(theAdmin), req), http.StatusForbidden), "cross-site")
	}
	var n int
	_ = x.db.QueryRow(`SELECT COUNT(*) FROM posts`).Scan(&n)
	if n != 0 {
		t.Fatalf("cross-site create wrote %d rows", n)
	}
	req := newPost("/admin/_palette", url.Values{"q": {"a"}})
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	mustStatus(t, serve(x.as(theAdmin), req), http.StatusOK)
}

func TestGateRefusesEveryForgeableCrossSiteShape(t *testing.T) {
	x := gatedEnv(t, Config{})
	plain := httptest.NewRequest(http.MethodPost, "/admin/_palette", strings.NewReader("q=a"))
	plain.Header.Set("Content-Type", "text/plain")
	plain.Header.Set("Sec-Fetch-Site", "cross-site")
	bodyless := httptest.NewRequest(http.MethodPost, "/admin/queue/_replay/j1", nil)
	bodyless.Header.Set("Sec-Fetch-Site", "cross-site")
	sibling := newPost("/admin/_palette", url.Values{"q": {"a"}})
	sibling.Header.Set("Sec-Fetch-Site", "same-site")
	sibling.Header.Set("Origin", "https://other.example.com")
	shapes := map[string]*http.Request{"text/plain": plain, "bodyless": bodyless, "same-site sibling": sibling}
	for _, m := range []string{http.MethodPut, http.MethodPatch, http.MethodDelete} {
		req := httptest.NewRequest(m, "/admin/api/posts/1", strings.NewReader("title=x"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Sec-Fetch-Site", "cross-site")
		shapes[m] = req
	}
	for _, req := range shapes {
		mustContain(t, mustStatus(t, serve(x.as(theAdmin), req), http.StatusForbidden), "cross-site")
	}
}

func TestAdmitJobPutsThePolicyOnABareContext(t *testing.T) {
	p, held := access.NewRolePolicy(), access.NewRolePolicy()
	b := &Battery{cfg: Config{Policy: p}}
	if access.PolicyFromContext(b.admitJob(context.Background())) != p || access.PolicyFromContext(b.admitJob(access.WithPolicy(context.Background(), held))) != held {
		t.Error("admitJob policy propagation mismatch")
	}
}

func TestGateRefusesASeededNilUser(t *testing.T) {
	if (&Battery{}).authorized(handler.SetUser(context.Background(), nil)) {
		t.Error("nil user reached back office")
	}
}

func TestGateLoginRedirectKeepsQuery(t *testing.T) {
	x := gatedEnv(t, Config{LoginPath: "/login"})
	for _, target := range []string{"/admin/audit?actor=u1&op=delete&p=2", "/admin/entities/posts?view=mine&p=3", "/admin/_count/posts?view=mine", "/admin/entities/posts/a%2Fb?tab=notes"} {
		rr := get(x.as(nil), target)
		loc, err := url.Parse(rr.Header().Get("Location"))
		if (rr.Code != http.StatusSeeOther && rr.Code != http.StatusFound) || err != nil || loc.Path != "/login" || loc.Query().Get("next") != target {
			t.Errorf("signed-out %s = %d %q", target, rr.Code, rr.Header().Get("Location"))
		}
	}
}

func TestGateLoginRedirectBeforeFragment(t *testing.T) {
	for _, tc := range []struct {
		name, loginPath string
		wantLoc         func(string) string
	}{
		{"fragment only", "/auth#login", func(n string) string { return "/auth?next=" + url.QueryEscape(n) + "#login" }},
		{"existing query", "/login?x=1", func(n string) string { return "/login?next=" + url.QueryEscape(n) + "&x=1" }},
		{"query and fragment", "/auth?tab=1#login", func(n string) string { return "/auth?next=" + url.QueryEscape(n) + "&tab=1#login" }},
		{"question mark inside fragment", "/auth#step?a=1", func(n string) string { return "/auth?next=" + url.QueryEscape(n) + "#step?a=1" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := gatedEnv(t, Config{LoginPath: tc.loginPath})
			for _, target := range []string{"/admin/audit?actor=u1", "/admin/_count/posts?view=mine"} {
				rr := get(x.as(nil), target)
				if (rr.Code != http.StatusSeeOther && rr.Code != http.StatusFound) || rr.Header().Get("Location") != tc.wantLoc(target) {
					t.Errorf("%s = %d %q, want %q", target, rr.Code, rr.Header().Get("Location"), tc.wantLoc(target))
				}
			}
		})
	}
}

func arrivalEnv(t *testing.T, cfg Config) (http.Handler, string) {
	t.Helper()
	var mgr *auth.AuthManager
	var cookie string
	cfg.Entities = []string{"posts"}
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, cfg, func(x *env, c *Config) {
		ctx := context.Background()
		users := auth.NewEntityUserStore(x.db, "users")
		mustNoErr(t, users.EnsureSchema(ctx))
		u, err := users.CreateUser(ctx, "ada@example.com", "x", []string{"admin"})
		mustNoErr(t, err)
		mgr = auth.New(auth.AuthConfig{JWTSecret: "test-secret", UserStore: users, DevMode: true})
		sess, err := mgr.SessionStore().Create(ctx, u.GetID(), time.Hour)
		mustNoErr(t, err)
		cookie, c.Auth = sess.Token, mgr
	})
	return auth.SessionMiddleware(mgr, auth.WithSessionLogger(nil))(x.h), cookie
}

func arrive(h http.Handler, path, site, cookie string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("Sec-Fetch-Site", site)
	req.Header.Set("Sec-Fetch-Mode", "navigate")
	req.Header.Set("Sec-Fetch-Dest", "document")
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: "session_id", Value: cookie})
	}
	return serve(h, req)
}

func TestCrossSiteArrivalIsNotSentToLogin(t *testing.T) {
	for _, cfg := range []Config{{LoginPath: "/login"}, {}} {
		h, cookie := arrivalEnv(t, cfg)
		for _, path := range []string{"/admin/audit?actor=u1", "/admin/_count/posts?x=1"} {
			rr := arrive(h, path, "cross-site", "")
			if rr.Header().Get("Location") != "" || rr.Code != http.StatusOK || rr.Header().Get("Refresh") != "0;url="+path {
				t.Fatalf("cross-site %s = %d loc=%q refresh=%q", path, rr.Code, rr.Header().Get("Location"), rr.Header().Get("Refresh"))
			}
			if rr := arrive(h, path, "same-origin", cookie); rr.Code != http.StatusOK || rr.Header().Get("Refresh") != "" {
				t.Fatalf("reload %s = %d refresh=%q", path, rr.Code, rr.Header().Get("Refresh"))
			}
		}
	}
}

func TestCrossSiteArrivalReloadSignedOutGetsLogin(t *testing.T) {
	h, _ := arrivalEnv(t, Config{LoginPath: "/login"})
	for path, next := range map[string]string{
		"/admin/audit?actor=u1":   "/login?next=%2Fadmin%2Faudit%3Factor%3Du1",
		"/admin/_count/posts?x=1": "/login?next=%2Fadmin%2F_count%2Fposts%3Fx%3D1",
	} {
		rr := arrive(h, path, "same-origin", "")
		if rr.Code != http.StatusSeeOther || rr.Header().Get("Location") != next || rr.Header().Get("Refresh") != "" {
			t.Fatalf("signed-out reload %s = %d %q %q", path, rr.Code, rr.Header().Get("Location"), rr.Header().Get("Refresh"))
		}
	}
	h, _ = arrivalEnv(t, Config{})
	if rr := arrive(h, "/admin/audit", "same-origin", ""); rr.Code != http.StatusUnauthorized || rr.Header().Get("Refresh") != "" {
		t.Fatalf("signed-out no LoginPath = %d %q", rr.Code, rr.Header().Get("Refresh"))
	}
}

func asToken(h http.Handler, user any, scopes ...string) http.Handler {
	inner := asTenant(h, user, "")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		inner.ServeHTTP(w, r.WithContext(auth.WithTokenScopes(r.Context(), scopes)))
	})
}

func TestScopedTokenRefusedAdmin(t *testing.T) {
	f := &fakeModules{list: []framework.ProcessModuleInfo{moduleInfo("billing", framework.StateReady)}}
	r := newRBACEnv(t, Config{ProcessModules: f})
	owner := roleUser{id: "admin-1", roles: []string{"admin"}}
	for _, scopes := range [][]string{{"customers:read"}, {}} {
		tok := asToken(r.h, owner, scopes...)
		for _, p := range []string{"/admin", "/admin/audit", "/admin/modules"} {
			mustStatus(t, get(tok, p), http.StatusForbidden)
		}
		mustStatus(t, post(tok, "/admin/modules/_disable", url.Values{"module": {"billing"}}), http.StatusForbidden)
	}
	if len(f.calls) != 0 {
		t.Errorf("SECURITY: refused token toggled modules: %v", f.calls)
	}
	for _, scopes := range [][]string{{AdminScope}, {"admin:*"}, {"*:*"}} {
		mustStatus(t, get(asToken(r.h, owner, scopes...), "/admin/audit"), http.StatusOK)
	}
}

func TestOpsRPCRefusesAmbiguousKeys(t *testing.T) {
	r := newRBACEnv(t, Config{})
	for _, body := range []string{`{"role":"viewer","permission":"posts:write","role":"editor"}`, `{"role":"viewer","ROLE":"editor","permission":"posts:write"}`} {
		req := httptest.NewRequest(http.MethodPost, "/admin/rbac/_grant", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		mustStatus(t, serve(r.as(theAdmin), req), http.StatusBadRequest)
	}
	for _, role := range []string{"viewer", "editor"} {
		if canAs(r.policy, role, "posts:write") {
			t.Errorf("ambiguous post granted %s posts:write", role)
		}
	}
}

func TestOpsRefusalIsTheHandlerEnvelope(t *testing.T) {
	for _, tc := range []struct {
		status int
		name   string
		fields []string
		want   string
	}{
		{http.StatusBadRequest, "bad-input", []string{"name"}, `{"code":400,"error":"Fill in every field the form asks for.","fields":{"name":"Fill in every field the form asks for."},"reason":"bad-input","success":false}`},
		{http.StatusConflict, "replay-duplicate", nil, ""},
		{http.StatusInternalServerError, "replay-unsupported", nil, ""},
	} {
		r := httptest.NewRequest(http.MethodPost, "/admin/jobs/_replay", strings.NewReader("{}"))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		(&Battery{}).refuse(w, r, "/admin/jobs", tc.status, tc.name, tc.fields...)
		got := strings.TrimSpace(w.Body.String())
		if tc.want != "" && got != tc.want {
			t.Errorf("%s: got %s, want %s", tc.name, got, tc.want)
		}
		text := results[tc.name].key.Text(r.Context())
		body := handler.ErrorBody(tc.status, text, tc.name)
		if len(tc.fields) > 0 {
			fields := map[string]string{}
			for _, f := range tc.fields {
				fields[f] = text
			}
			body["fields"] = fields
		}
		want, _ := json.Marshal(body)
		if got != string(want) || w.Code != tc.status || w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: code=%d body=%s want=%s", tc.name, w.Code, got, want)
		}
	}
}

func TestOpsOversizeBodyAnswersTheOpsEnvelope(t *testing.T) {
	x := modulesEnv(t, &fakeModules{})
	big := strings.Repeat("x", 2<<20)
	rr := rpc(x.as(theAdmin), "/admin/modules/_enable", map[string]any{"module": big})
	mustContain(t, mustStatus(t, rr, http.StatusRequestEntityTooLarge), `"error"`)
	if rr.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("Content-Type = %q", rr.Header().Get("Content-Type"))
	}
	if got := resultOf(t, post(x.as(theAdmin), "/admin/modules/_enable", url.Values{"module": {big}})); got != "body-too-large" || len(x.auditOps("module")) != 0 {
		t.Fatalf("plain oversize result=%q audit=%v", got, x.auditOps("module"))
	}
}

func TestOpsBadInputAnswersRefuseShape(t *testing.T) {
	x := modulesEnv(t, &fakeModules{})
	req := httptest.NewRequest(http.MethodPost, "/admin/modules/_enable", strings.NewReader(`{"module":`))
	req.Header.Set("Content-Type", "application/json")
	rec := serve(x.as(theAdmin), req)
	if rec.Code != http.StatusBadRequest || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("malformed RPC = %d %s", rec.Code, rec.Header().Get("Content-Type"))
	}
}

func platformEnv(t *testing.T) (*rbacEnv, *fakeQueue, *fakeModules) {
	t.Helper()
	q := &fakeQueue{jobs: failedJobs("job-1")}
	f := &fakeModules{list: []framework.ProcessModuleInfo{moduleInfo("billing", framework.StateReady)}}
	return newRBACEnv(t, Config{Queue: q, ProcessModules: f}), q, f
}

func TestTenantAdminRefusedPlatformPages(t *testing.T) {
	r, q, f := platformEnv(t)
	tenantAdmin := asTenant(r.h, theAdmin, "t1")
	pages := []string{"/admin/queue", "/admin/rbac/users", "/admin/rbac/roles", "/admin/modules", "/admin/_metric/jobs"}
	for _, p := range pages {
		mustStatus(t, get(tenantAdmin, p), http.StatusForbidden)
	}
	posts := map[string]url.Values{
		"/admin/queue/_replay/job-1": {}, "/admin/queue/_replay_all": {},
		"/admin/rbac/_grant":       {"role": {"editor"}, "permission": {"posts:write"}},
		"/admin/rbac/_permissions": {"role": {"editor"}, "permission": {"posts:write"}, "grant": {"editor|posts:write"}},
		"/admin/rbac/_assign":      {"user_id": {r.editor.GetID()}, "roles": {"admin"}},
		"/admin/modules/_enable":   {"name": {"billing"}}, "/admin/modules/_disable": {"name": {"billing"}},
		"/admin/modules/_bump": {"name": {"billing"}}, "/admin/modules/_revoke": {"name": {"billing"}, "grant": {"posts:read"}},
	}
	for _, p := range slices.Sorted(maps.Keys(posts)) {
		mustStatus(t, post(tenantAdmin, p, posts[p]), http.StatusForbidden)
	}
	if len(q.replayed) != 0 || len(f.calls) != 0 || canAs(r.policy, "editor", "posts:write") || !slices.Equal(r.rolesOf(r.editor.GetID()), []string{"editor"}) {
		t.Error("refused tenant posts mutated platform state")
	}
	for _, p := range pages {
		mustStatus(t, get(r.as(theAdmin), p), http.StatusOK)
	}
}

func TestTenantAdminNavOmitsPlatformPages(t *testing.T) {
	r, _, _ := platformEnv(t)
	mustNotContain(t, get(asTenant(r.h, theAdmin, "t1"), "/admin").Body.String(), "/admin/queue", "/admin/rbac/", "/admin/modules", "/admin/_metric/jobs", "Needs attention")
	mustContain(t, get(r.as(theAdmin), "/admin").Body.String(), "/admin/queue", "/admin/rbac/users", "/admin/modules", "/admin/_metric/jobs")
}

func TestTenantAttentionOmitsFailedJobs(t *testing.T) {
	x := ordersEnv(t, Config{Entities: []string{"orders"}, Queue: &fakeQueue{jobs: failedJobs("job-1")}, Attention: []Watch{{Entity: "orders", View: "late", Columns: []string{"ref", "amount"}}}})
	mustNotContain(t, get(asTenant(x.h, theAdmin, "t1"), "/admin").Body.String(), "/admin/queue")
	mustContain(t, get(x.as(theAdmin), "/admin").Body.String(), "/admin/queue")
}

func TestAdminKeepsTheAppSecurityHeaders(t *testing.T) {
	page := New(Config{}).headers(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	app := middleware.SecurityHeaders(middleware.SecurityHeadersConfig{NoTrustedTypes: true, CSPReportURI: middleware.CSPReportPath})(page)
	w := get(app, "/admin/posts")
	csp := w.Header().Get("Content-Security-Policy")
	if strings.Contains(csp, "trusted-types") || !strings.Contains(csp, "report-uri "+middleware.CSPReportPath) || w.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("app chain headers broken: csp=%q cc=%q", csp, w.Header().Get("Cache-Control"))
	}
	onlyCSP := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'self'")
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		page.ServeHTTP(w, r)
	})
	w = get(onlyCSP, "/admin/posts")
	if w.Header().Get("Content-Security-Policy") != "default-src 'self'" || w.Header().Get("X-Frame-Options") != "SAMEORIGIN" {
		t.Errorf("onlyCSP headers overwritten: %v", w.Header())
	}
	for _, name := range []string{"X-Content-Type-Options", "Referrer-Policy", "Cross-Origin-Opener-Policy"} {
		if w.Header().Get(name) == "" {
			t.Errorf("missing %s", name)
		}
	}
	referrerOnly := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
		page.ServeHTTP(w, r)
	})
	w = get(referrerOnly, "/admin/posts")
	if w.Header().Get("Referrer-Policy") != "strict-origin-when-cross-origin" || !strings.Contains(w.Header().Get("Content-Security-Policy"), "require-trusted-types-for") {
		t.Errorf("referrerOnly headers mismatch: %v", w.Header())
	}
	assertAdminHSTSFill(t, onlyCSP)
	w = get(page, "/admin/posts")
	if !strings.Contains(w.Header().Get("Content-Security-Policy"), "require-trusted-types-for") || w.Header().Get("X-Frame-Options") != "DENY" {
		t.Errorf("default headers missing: %v", w.Header())
	}
}

func assertAdminHSTSFill(t *testing.T, onlyCSP http.Handler) {
	t.Helper()
	trusted := clientip.ParseProxies([]string{"192.0.2.1"})
	tlsReq := httptest.NewRequest(http.MethodGet, "/admin/posts", nil)
	tlsReq.TLS = &tls.ConnectionState{}
	proxyReq := httptest.NewRequest(http.MethodGet, "/admin/posts", nil)
	proxyReq.Header.Set("X-Forwarded-Proto", "https")
	proxyReq = proxyReq.WithContext(clientip.WithTrusted(proxyReq.Context(), trusted))
	for _, r := range []*http.Request{tlsReq, proxyReq} {
		if serve(onlyCSP, r).Header().Get("Strict-Transport-Security") == "" {
			t.Error("HTTPS admin answer lacks HSTS")
		}
	}
	untrusted := httptest.NewRequest(http.MethodGet, "/admin/posts", nil)
	untrusted.Header.Set("X-Forwarded-Proto", "https")
	for _, r := range []*http.Request{httptest.NewRequest(http.MethodGet, "/admin/posts", nil), untrusted} {
		if serve(onlyCSP, r).Header().Get("Strict-Transport-Security") != "" {
			t.Error("non-HTTPS/untrusted answer carries HSTS")
		}
	}
}

func TestShellWidgetsNeedTheGate(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{Entities: []string{"posts"}}, nil)
	for _, p := range []string{"/core-ui/widget/admin-nav/chrome", "/core-ui/widget/admin-palette/chrome"} {
		if get(x.as(theAdmin), p).Code == http.StatusNotFound {
			t.Fatalf("%s is 404", p)
		}
		for _, user := range []any{nil, aReader} {
			if rr := get(x.as(user), p); rr.Code != http.StatusUnauthorized && rr.Code != http.StatusForbidden {
				t.Errorf("SECURITY: %v GET %s = %d", user, p, rr.Code)
			}
		}
	}
}

func TestShellFrame(t *testing.T) {
	nav := postsConfig()
	nav.Display = &entity.DisplayConfig{Nav: &entity.EntityNav{Group: "content", Icon: "file"}}
	x := setup(t, map[string]entity.EntityConfig{"posts": nav}, Config{Entities: []string{"posts"}, Title: "Acme", SignOutPath: "/logout"},
		func(x *env, c *Config) { c.Queue = newDBQueue(t, x.db) })
	body := get(x.as(theAdmin), "/admin/queue").Body.String()
	mustContain(t, body, "Acme", `href="/admin/entities/posts"`, `href="/admin/queue"`, `href="/admin/audit"`, `aria-current="page"`, `href="/admin/search"`, "/logout", "fui-content-row--dense")
	mustContain(t, get(x.as(theAdmin), "/core-ui/widget/admin-palette/chrome").Body.String(), "/admin/_palette")
	_, markup, _ := strings.Cut(body, "<body")
	mustNotContain(t, markup, "<style")
}

func TestNavRowsCountRecords(t *testing.T) {
	notes := notesConfig()
	notes.Display = &entity.DisplayConfig{Nav: &entity.EntityNav{HideCount: true}}
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig(), "notes": notes}, Config{Entities: []string{"posts", "notes"}}, nil)
	x.insert("posts", map[string]any{"id": "p1", "title": "One", "status": "draft"})
	x.insert("posts", map[string]any{"id": "p2", "title": "Two", "status": "draft"})
	x.insert("notes", map[string]any{"id": "n1", "text": "hidden count"})
	body := get(x.as(theAdmin), "/admin").Body.String()
	link := regexp.MustCompile(`href="/admin/entities/posts"[^>]*>.*?</a>`).FindString(body)
	if !regexp.MustCompile(`<span class="fui-sidebar__count"><span data-cui-area="[^"]*~count-posts"[^>]*>2</span></span></a>$`).MatchString(link) {
		t.Errorf("posts count link mismatch: %s", link)
	}
	mustNotContain(t, body, "~count-notes")
	x.insert("posts", map[string]any{"id": "p3", "title": "Three", "status": "draft"})
	req := httptest.NewRequest(http.MethodGet, "/admin/entities/posts", nil)
	req.Header.Set("X-Gofastr-Navigate", "1")
	req.Header.Set("X-Gofastr-From", "/admin")
	req.Header.Set("X-Gofastr-Fills", "2")
	if !regexp.MustCompile(`data-cui-fill="[^"]*~count-posts"[^>]*>3</template>`).MatchString(serve(x.as(theAdmin), req).Body.String()) {
		t.Error("client navigation missing count fill 3")
	}
	mustNotContain(t, get(x.as(theAdmin), "/core-ui/widget/admin-nav/chrome").Body.String(), "fui-sidebar__count")
	posts := x.b.ents[slices.IndexFunc(x.b.ents, func(e *entity.Entity) bool { return e.GetName() == "posts" })]
	if got := x.b.navCount(handler.SetUser(context.Background(), aReader), posts); got != "" {
		t.Errorf("SECURITY: reader got elevated count %q", got)
	}
}

func TestShellLandmarksAreDistinct(t *testing.T) {
	body := get(setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{Entities: []string{"posts"}}, nil).as(theAdmin), "/admin").Body.String()
	seen := map[string]bool{}
	for _, m := range regexp.MustCompile(`<(nav|section|aside)\b[^>]*aria-label="([^"]*)"`).FindAllStringSubmatch(body, -1) {
		key := m[1] + "/" + m[2]
		if seen[key] {
			t.Errorf("duplicate landmark %s", key)
		}
		seen[key] = true
	}
	if !seen["section/Admin toolbar"] {
		t.Errorf("missing toolbar landmark; seen=%v", seen)
	}
}

func TestShellBareAdmin(t *testing.T) {
	body := mustStatus(t, get(setup(t, nil, Config{}, nil).as(theAdmin), "/admin"), http.StatusOK)
	mustContain(t, body, "Dashboard")
	mustNotContain(t, body, `href="/admin/queue"`, `href="/admin/rbac/roles"`)
}

func TestInitNeedsAUIHost(t *testing.T) {
	if err := New(Config{}).Init(newBareApp(t)); err == nil || !strings.Contains(err.Error(), "UI host") {
		t.Fatalf("Init without host = %v", err)
	}
}

func TestReservedEmbedPrefixFollowsPathPrefix(t *testing.T) {
	if got := New(Config{PathPrefix: "/ops/"}).ReservedEmbedPrefixes(); len(got) != 1 || got[0] != "/ops" {
		t.Fatalf("ReservedEmbedPrefixes = %v", got)
	}
	x := setup(t, nil, Config{PathPrefix: "/ops"}, nil)
	mustStatus(t, get(x.as(nil), "/ops"), http.StatusUnauthorized)
	mustStatus(t, get(x.as(theAdmin), "/ops"), http.StatusOK)
}

func TestScreenRechecksTheGate(t *testing.T) {
	x := setup(t, nil, Config{}, nil)
	s := &adminScreen{b: x.b, title: func(context.Context, map[string]string) string { return "T" }, draw: func(context.Context, map[string]string) render.HTML { return "drawn" }, elevate: true}
	reader := handler.SetUser(context.Background(), aReader)
	if s.ctx(reader) != reader || s.RenderCtx(reader) != "" {
		t.Error("SECURITY: screen elevated/drew for refused caller")
	}
	if s.Load(reader); s.ScreenTitle(context.Background()) != "" {
		t.Error("screen resolved title for refused caller")
	}
	admin := handler.SetUser(context.Background(), theAdmin)
	if s.ctx(admin) == admin || s.RenderCtx(admin) != "drawn" {
		t.Error("screen did not elevate and draw for admin")
	}
}

func TestShortcutHelpSheet(t *testing.T) {
	h := setup(t, nil, Config{}, nil).as(theAdmin)
	mustContain(t, get(h, "/admin").Body.String(), `data-cui-open="admin-keys"`, `data-hui-shortcut-click="?"`, `href="/admin/shortcuts"`)
	mustContain(t, get(h, "/admin/shortcuts").Body.String(), "Keyboard shortcuts", "Open the command palette", "Search the list", "Show these shortcuts")
}

func TestThemePickerOnAccountPage(t *testing.T) {
	brutal := style.RegisterThemeOverride(theme.Brutal())
	h := setup(t, nil, Config{Themes: []ui.ThemeChoice{{Label: testPhrase("Brutal"), Theme: brutal}}}, nil).as(theAdmin)
	mustContain(t, get(h, "/admin/account").Body.String(), `data-hui-theme-picker=""`, ">Brutal<", ">Look<")
	shell := get(h, "/admin").Body.String()
	panel := regexp.MustCompile(`(?s)<details class="fui-dropmenu fui-dropmenu--end"[^>]*>.*?</details>`).FindString(shell)
	mustContain(t, panel, "fui-dropmenu__trigger--avatar", `data-hui-theme-picker=""`, ">Look<", ">Theme<", `role="radio"`, `href="/admin/account"`)
	if strings.Count(shell, "data-hui-theme-picker") != 1 {
		t.Error("theme picker drew outside account panel")
	}
	mustNotContain(t, get(setup(t, nil, Config{}, nil).as(theAdmin), "/admin/account").Body.String(), "data-hui-theme-picker")
}

func TestAccountMenuWithNoUser(t *testing.T) {
	if got := New(Config{}).accountMenu(context.Background()); got != "" {
		t.Errorf("accountMenu = %q, want empty", got)
	}
}

func TestNavCountAndCrumbReadElevated(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": lockedPosts()}, Config{Entities: []string{"posts"}}, nil)
	x.insert("posts", map[string]any{"id": "p1", "title": "Locked one", "status": "draft"})
	h := withPolicy(x.as(theAdmin))
	link := regexp.MustCompile(`href="/admin/entities/posts"[^>]*>.*?</a>`).FindString(get(h, "/admin").Body.String())
	if !regexp.MustCompile(`~count-posts"[^>]*>1</span>`).MatchString(link) {
		t.Errorf("nav row count mismatch: %s", link)
	}
	mustContain(t, regexp.MustCompile(`(?s)<nav[^>]*fui-breadcrumbs.*?</nav>`).FindString(get(h, "/admin/entities/posts/p1").Body.String()), "Locked one")
}

func TestFeatureConfigRefusals(t *testing.T) {
	ok := New(Config{}).cfg
	for name, cfg := range map[string]Config{
		"bad table":   {SavedViewsTable: "Views-1"},
		"no database": {SavedViewsTable: ok.SavedViewsTable, SavedViews: true},
		"no UI":       {SavedViewsTable: ok.SavedViewsTable, BulkJobs: &BulkJobs{}},
	} {
		if (&Battery{cfg: cfg}).checkFeatureConfig() == nil {
			t.Errorf("%s accepted", name)
		}
	}
	mustNoErr(t, (&Battery{cfg: ok}).checkFeatureConfig())
}

func TestSmallAdminWordsAndCells(t *testing.T) {
	ctx := context.Background()
	posts := postsConfig()
	posts.Display = &entity.DisplayConfig{Singular: "Article", Plural: "Articles", Views: []entity.ListView{{Key: "live", Label: "Live", Where: `status = "published"`}}}
	x := setup(t, map[string]entity.EntityConfig{"posts": posts, "notes": notesConfig()}, Config{Entities: []string{"posts", "notes"}}, nil)
	post, _ := x.b.exposedNamed("posts")
	note, _ := x.b.exposedNamed("notes")
	sink := headerSink(http.Header{})
	sink.WriteHeader(http.StatusTeapot)
	n, err := sink.Write([]byte("dropped"))
	for name, pair := range map[string][2]string{
		"one of a named entity":       {entityNoun(ctx, post, 1), "article"},
		"many of a named entity":      {entityNoun(ctx, post, 2), "articles"},
		"a transition":                {activityVerb(ctx, "transition:publish"), i18nui.AdminVerbTransition.Text(ctx)},
		"an op with no verb":          {activityVerb(ctx, "reindex"), "reindex"},
		"a job with no status":        {string(jobStatusBadge(ctx, "")), "—"},
		"a module with no version":    {string(moduleNameCell(framework.ProcessModuleInfo{Name: "queue"})), string(html.Code(html.TextConfig{}, render.Text("queue")))},
		"no roles yet":                {rolesEmpty(ctx, false).Title, i18nui.AdminNoRoles.Text(ctx)},
		"roles with no permissions":   {rolesEmpty(ctx, true).Title, i18nui.AdminNoPermissions.Text(ctx)},
		"views an entity declares":    {fmt.Sprint(len(listViews(post)), len(listViews(note))), "1 0"},
		"what a header sink swallows": {fmt.Sprint(n, err, len(sink.Header())), "7 <nil> 0"},
		"the battery's name":          {x.b.Name(), "admin"},
	} {
		if pair[0] != pair[1] {
			t.Errorf("%s: %q, want %q", name, pair[0], pair[1])
		}
	}
	mustContain(t, string(jobStatusBadge(ctx, "parked")), "parked")
	mustContain(t, string(moduleNameCell(framework.ProcessModuleInfo{Name: "queue", Version: "v1.4.2"})), "queue", "v1.4.2")
	mustContain(t, string(permissionInput(ctx, nil, "editor")), `id="admin-perm-editor"`, `name="permission"`)
	mustContain(t, string(permissionInput(ctx, []access.Permission{"posts:read"}, "")), `id="admin-perm"`, "<select", "posts:read")
	if New(Config{}).logger() != slog.Default() {
		t.Error("an admin with no Logger did not fall back to the default one")
	}
}
