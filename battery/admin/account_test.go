package admin

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/battery/email"
	"github.com/DonaldMurillo/gofastr/battery/queue"
	appui "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/dsl"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/entityui"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/framework/owner"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
)

func accountEnv(t *testing.T) (*env, *auth.EntityUserStore, auth.User) {
	t.Helper()
	var users *auth.EntityUserStore
	var u auth.User
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{Entities: []string{"posts"}}, func(x *env, c *Config) {
		ctx := context.Background()
		users = auth.NewEntityUserStore(x.db, "users")
		mustNoErr(t, users.EnsureSchema(ctx))
		hash, err := auth.HashPassword("oldpw123")
		mustNoErr(t, err)
		u, err = users.CreateUser(ctx, "ada@example.com", hash, []string{"admin", "billing"})
		mustNoErr(t, err)
		c.Auth = auth.New(auth.AuthConfig{JWTSecret: "test-secret", UserStore: users})
	})
	return x, users, u
}

func TestAccountPageShowsProfile(t *testing.T) {
	x, _, u := accountEnv(t)
	body := mustStatus(t, get(x.as(u), "/admin/account"), http.StatusOK)
	mustContain(t, body, "Account settings", "ada@example.com", "Unverified", ">admin<", ">billing<", "data-hui-theme-toggle")
	form := regexp.MustCompile(`(?s)<form[^>]*id="admin-password-form".*?</form>`).FindString(body)
	if form == "" {
		t.Fatal("no password form")
	}
	mustContain(t, form, `data-cui-rpc="/auth/password"`, `autocomplete="current-password"`, `autocomplete="new-password"`)
	var got []string
	for _, n := range regexp.MustCompile(`<input[^>]*\bname="([^"]+)"`).FindAllStringSubmatch(form, -1) {
		got = append(got, n[1])
	}
	if strings.Join(got, ",") != "current_password,password" {
		t.Errorf("the form sends %v; the route refuses any field but its own", got)
	}
}

func TestAccountPageNoPasswordAccount(t *testing.T) {
	x, users, u := accountEnv(t)
	mustNoErr(t, users.ClearPassword(context.Background(), u.GetID()))
	body := get(x.as(u), "/admin/account").Body.String()
	mustNotContain(t, body, `id="admin-password-form"`)
	mustContain(t, body, "signs in without a password")
}

func TestAccountPageWithoutAuth(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{Entities: []string{"posts"}}, nil)
	body := get(x.as(theAdmin), "/admin/account").Body.String()
	mustContain(t, body, "Account settings")
	mustNotContain(t, body, `id="admin-password-form"`)
	mustContain(t, get(x.as(theAdmin), "/admin").Body.String(), `href="/admin/account"`)
	if rr := get(x.as(nil), "/admin/account"); rr.Code == http.StatusOK {
		t.Errorf("SECURITY: an anonymous caller read the account page: %d", rr.Code)
	}
}

func TestAccountNameNamesTheShell(t *testing.T) {
	x, users, u := accountEnv(t)
	ctx := context.Background()
	other, err := users.CreateUser(ctx, "grace@example.com", "hash", []string{"user"})
	mustNoErr(t, err)
	h := x.as(u)
	form := regexp.MustCompile(`(?s)<form[^>]*id="admin-name-form".*?</form>`).FindString(get(h, "/admin/account").Body.String())
	mustContain(t, form, `data-cui-rpc="/admin/account/_name"`, `name="name"`)
	rr := post(h, "/admin/account/_name", url.Values{"name": {"  Ada Lovelace "}, "user_id": {other.GetID()}})
	if resultOf(t, rr) != "name-saved" {
		t.Fatalf("save name: %d %s", rr.Code, rr.Header().Get("Location"))
	}
	mustContain(t, get(h, rr.Header().Get("Location")).Body.String(), "Name saved")
	if name, _ := users.UserName(ctx, u.GetID()); name != "Ada Lovelace" {
		t.Errorf("caller name = %q", name)
	}
	if name, _ := users.UserName(ctx, other.GetID()); name != "" {
		t.Errorf("SECURITY: the post named another user %q", name)
	}
	mustContain(t, get(h, "/admin").Body.String(), "Signed in as Ada Lovelace", ">AL<")
	rr = post(h, "/admin/account/_name", url.Values{"name": {"Ada\nLovelace"}})
	if resultOf(t, rr) != "name-refused" {
		t.Errorf("newline name: %d %s", rr.Code, rr.Header().Get("Location"))
	}
	mustContain(t, get(h, rr.Header().Get("Location")).Body.String(), "with no control characters")
	if name, _ := users.UserName(ctx, u.GetID()); name != "Ada Lovelace" {
		t.Errorf("refused name changed stored name to %q", name)
	}
	if rr := post(x.as(nil), "/admin/account/_name", url.Values{"name": {"Mallory"}}); rr.Code == http.StatusSeeOther && strings.Contains(rr.Header().Get("Location"), "name-saved") {
		t.Error("SECURITY: an anonymous caller saved a name")
	}
}

func TestAccountNameChangeIsAudited(t *testing.T) {
	x, _, u := accountEnv(t)
	if got := resultOf(t, post(x.as(u), "/admin/account/_name", url.Values{"name": {"  Ada Lovelace "}})); got != "name-saved" {
		t.Fatalf("save name result = %q", got)
	}
	var actor, record, diff string
	mustNoErr(t, x.db.QueryRow(`SELECT actor_id, record_id, diff FROM audit_log WHERE entity = 'account' AND op = 'set-name'`).Scan(&actor, &record, &diff))
	if actor != u.GetID() || record != u.GetID() || !strings.Contains(diff, `"Ada Lovelace"`) {
		t.Errorf("audit row actor=%q record=%q diff=%s", actor, record, diff)
	}
	post(x.as(u), "/admin/account/_name", url.Values{"name": {"Ada\nLovelace"}})
	if ops := x.auditOps("account"); len(ops) != 1 {
		t.Errorf("audit ops after a refused name = %v, want the one set-name", ops)
	}
}

type idlessAdmin struct{}

func (idlessAdmin) GetRoles() []string { return []string{"admin"} }

type idlessMailAdmin struct{ idlessAdmin }

func (idlessMailAdmin) GetEmail() string { return "ada@example.com" }

func TestAccountNameNeedsUserID(t *testing.T) {
	x, users, _ := accountEnv(t)
	_, err := x.db.Exec(`UPDATE users SET id = 'unknown'`)
	mustNoErr(t, err)
	mustNotContain(t, get(x.as(idlessAdmin{}), "/admin/account").Body.String(), `id="admin-name-form"`)
	rr := post(x.as(idlessAdmin{}), "/admin/account/_name", url.Values{"name": {"Mallory"}})
	if loc := rr.Header().Get("Location"); strings.Contains(loc, "name-saved") || !strings.Contains(loc, "result=failed") {
		t.Errorf("an id-less caller's name post = %d %s, want result=failed", rr.Code, loc)
	}
	if name, _ := users.UserName(context.Background(), "unknown"); name != "" {
		t.Errorf("the post named user %q: %q", "unknown", name)
	}
}

type recordingUsers struct {
	*auth.EntityUserStore
	asked []string
}

func (s *recordingUsers) IsEmailVerified(ctx context.Context, id string) (bool, error) {
	s.asked = append(s.asked, "verified:"+id)
	return s.EntityUserStore.IsEmailVerified(ctx, id)
}

func (s *recordingUsers) HasPassword(ctx context.Context, id string) (bool, error) {
	s.asked = append(s.asked, "password:"+id)
	return s.EntityUserStore.HasPassword(ctx, id)
}

func TestAccountPageNeedsUserID(t *testing.T) {
	var users *recordingUsers
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{Entities: []string{"posts"}}, func(x *env, c *Config) {
		users = &recordingUsers{EntityUserStore: auth.NewEntityUserStore(x.db, "users")}
		mustNoErr(t, users.EnsureSchema(context.Background()))
		c.Auth = auth.New(auth.AuthConfig{JWTSecret: "test-secret", UserStore: users})
	})
	mustStatus(t, get(x.as(idlessMailAdmin{}), "/admin/account"), http.StatusOK)
	if len(users.asked) != 0 {
		t.Errorf("the account page asked the store about %q", users.asked)
	}
}

func sampleEmails() []EmailPreview {
	welcome := email.Template{Subject: "Welcome, {{.name}}", TextBody: "Hi {{.name}}, thanks for joining.", HTMLBody: `<h1>Hi {{.name}}</h1><p>Thanks for joining.</p>`}
	reset := email.Template{Subject: "Reset your password", TextBody: "Open {{.link}} to pick a new password."}
	return []EmailPreview{
		{Name: "welcome", Render: func(context.Context) (email.Email, error) {
			return email.Execute(welcome, map[string]any{"name": "Ada <script>"})
		}},
		{Name: "password-reset", Render: func(context.Context) (email.Email, error) {
			return email.Execute(reset, map[string]any{"link": "https://example.test/r/1"})
		}},
	}
}

func TestEmailsPageShowsFirstTemplate(t *testing.T) {
	x := setup(t, nil, Config{EmailPreviews: sampleEmails()}, nil)
	body := mustStatus(t, get(x.as(theAdmin), "/admin/emails"), http.StatusOK)
	mustContain(t, body, `href="/admin/emails?name=welcome"`, `href="/admin/emails?name=password-reset"`,
		"Welcome, Ada &lt;script&gt;", "Hi Ada &lt;script&gt;, thanks for joining.", `src="/admin/_email/welcome"`, `sandbox=""`)
	mustNotContain(t, body, "<h1>Hi Ada")
}

func TestEmailsPageSelectsByQuery(t *testing.T) {
	x := setup(t, nil, Config{EmailPreviews: sampleEmails()}, nil)
	body := get(x.as(theAdmin), "/admin/emails?name=password-reset").Body.String()
	mustContain(t, body, "Open https://example.test/r/1 to pick a new password.", "This template has no HTML body.")
	mustNotContain(t, body, `src="/admin/_email/password-reset"`)
}

func TestEmailFrameIsSandboxed(t *testing.T) {
	x := setup(t, nil, Config{EmailPreviews: sampleEmails()}, nil)
	rr := get(x.as(theAdmin), "/admin/_email/welcome")
	mustContain(t, mustStatus(t, rr, http.StatusOK), "<h1>Hi Ada &lt;script&gt;</h1>")
	h := rr.Header()
	csp := h.Get("Content-Security-Policy")
	mustContain(t, csp, "sandbox", "default-src 'none'", "frame-ancestors 'self'")
	mustNotContain(t, csp, "script-src")
	if h.Get("X-Frame-Options") != "SAMEORIGIN" || h.Get("Cache-Control") != "no-store" || !strings.HasPrefix(h.Get("Content-Type"), "text/html") {
		t.Errorf("headers = %v", h)
	}
}

func TestEmailsRefuseNonAdmins(t *testing.T) {
	x := setup(t, nil, Config{EmailPreviews: sampleEmails()}, nil)
	for _, path := range []string{"/admin/emails", "/admin/_email/welcome"} {
		mustStatus(t, get(x.as(aReader), path), http.StatusForbidden)
		mustNotContain(t, mustStatus(t, get(x.as(nil), path), http.StatusUnauthorized), "Ada")
	}
}

func TestEmailFrameUnknownName404(t *testing.T) {
	x := setup(t, nil, Config{EmailPreviews: sampleEmails()}, nil)
	mustStatus(t, get(x.as(theAdmin), "/admin/_email/nope"), http.StatusNotFound)
}

func TestEmailRenderErrorStaysGeneric(t *testing.T) {
	broken := []EmailPreview{
		{Name: "broken", Render: func(context.Context) (email.Email, error) { return email.Email{}, errors.New("db password is hunter2") }},
		{Name: "panics", Render: func(context.Context) (email.Email, error) { panic("hunter2") }},
	}
	h := setup(t, nil, Config{EmailPreviews: broken}, nil).as(theAdmin)
	for _, name := range []string{"broken", "panics"} {
		body := get(h, "/admin/emails?name="+name).Body.String()
		mustContain(t, body, "did not render with its sample data")
		frame := mustStatus(t, get(h, "/admin/_email/"+name), http.StatusInternalServerError)
		mustNotContain(t, body+frame, "hunter2")
	}
}

func TestEmailsNavOnlyWithPreviews(t *testing.T) {
	mustContain(t, get(setup(t, nil, Config{EmailPreviews: sampleEmails()}, nil).as(theAdmin), "/admin").Body.String(), `href="/admin/emails"`)
	bare := setup(t, nil, Config{}, nil).as(theAdmin)
	mustNotContain(t, get(bare, "/admin").Body.String(), `href="/admin/emails"`)
	mustStatus(t, get(bare, "/admin/emails"), http.StatusNotFound)
}

func TestEmailPreviewsConfigRefused(t *testing.T) {
	render := func(context.Context) (email.Email, error) { return email.Email{}, nil }
	for name, previews := range map[string][]EmailPreview{
		"empty name":   {{Name: "", Render: render}},
		"bad name":     {{Name: "Welcome Mail", Render: render}},
		"slash":        {{Name: "a/b", Render: render}},
		"duplicate":    {{Name: "welcome", Render: render}, {Name: "welcome", Render: render}},
		"no render fn": {{Name: "welcome"}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, _, err := trySetup(t, nil, Config{EmailPreviews: previews}, nil); err == nil {
				t.Error("Init accepted the previews")
			}
		})
	}
}

func TestEmailsPathReservedForPages(t *testing.T) {
	if !reservedPagePath("/emails") {
		t.Error("an app page could take /emails")
	}
}

func TestEmailRenderRunsUnelevated(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": lockedPosts()}, Config{Entities: []string{"posts"}}, nil)
	ch, err := x.app.CrudHandler("posts")
	mustNoErr(t, err)
	p := access.NewRolePolicy()
	_ = p.Grant("admin", "unrelated:thing")
	ctx := x.b.elevate(access.WithRoles(access.WithPolicy(context.Background(), p), []string{"admin"}))
	if !ch.CanReadScoped(ctx) {
		t.Fatal("setup: elevated context cannot read posts")
	}
	sawElevated := true
	_, _ = x.b.renderEmail(ctx, EmailPreview{Name: "probe", Render: func(ctx context.Context) (email.Email, error) {
		sawElevated = ch.CanReadScoped(ctx)
		return email.Email{Subject: "s"}, nil
	}})
	if sawElevated {
		t.Error("SECURITY: an email preview's Render ran with the admin's elevation")
	}
}

func TestEmailRenderFailureLogsTypeNotText(t *testing.T) {
	var buf bytes.Buffer
	x := setup(t, nil, Config{Logger: capturingLogger(&buf)}, nil)
	_, _ = x.b.renderEmail(context.Background(), EmailPreview{Name: "broken", Render: func(context.Context) (email.Email, error) {
		return email.Email{}, errors.New("db password is hunter2")
	}})
	if log := buf.String(); strings.Contains(log, "hunter2") || !strings.Contains(log, "broken") {
		t.Errorf("the failure log must name the preview and not the error's text: %s", log)
	}
}

type fakeModules struct {
	list  []framework.ProcessModuleInfo
	err   error
	calls []string
}

func (f *fakeModules) List() []framework.ProcessModuleInfo { return f.list }
func (f *fakeModules) Enable(_ context.Context, name string) error {
	f.calls = append(f.calls, "enable:"+name)
	return f.err
}
func (f *fakeModules) Disable(_ context.Context, name string) error {
	f.calls = append(f.calls, "disable:"+name)
	return f.err
}
func (f *fakeModules) BumpGeneration(_ context.Context, name string) (uint64, error) {
	f.calls = append(f.calls, "bump:"+name)
	return 2, f.err
}
func (f *fakeModules) RevokeGrants(_ context.Context, name string, grants []access.Permission) (uint64, error) {
	for _, g := range grants {
		f.calls = append(f.calls, "revoke:"+name+":"+string(g))
	}
	return 3, f.err
}

func moduleInfo(name string, state framework.ProcessState, edit ...func(*framework.ProcessModuleInfo)) framework.ProcessModuleInfo {
	m := framework.ProcessModuleInfo{Name: name, State: state, TrustTier: framework.TrustTrusted,
		DesiredGeneration: 1, ObservedGeneration: 1, RouteCount: 2, ToolCount: 1}
	for _, e := range edit {
		e(&m)
	}
	return m
}

func modulesEnv(t *testing.T, f *fakeModules) *env {
	return setup(t, nil, Config{ProcessModules: f, Authorize: func(ctx context.Context) bool {
		return len(callerHeldRoles(ctx)) > 0
	}}, func(_ *env, c *Config) {
		p := access.NewRolePolicy()
		_ = p.Grant("admin", access.Wildcard)
		_ = p.Grant("viewer", "posts:read")
		c.Policy = p
	})
}

var viewer = roleUser{id: "viewer-1", roles: []string{"viewer"}}

func TestModulesPageShowsEveryState(t *testing.T) {
	f := &fakeModules{list: []framework.ProcessModuleInfo{
		moduleInfo("billing", framework.StateReady),
		moduleInfo("search", framework.StateInstalledDisabled),
		moduleInfo("mailer", framework.StateCrashed, func(m *framework.ProcessModuleInfo) {
			m.CircuitOpen, m.LeaseFailing, m.DesiredGeneration, m.LastExit = true, true, 3, "exit status 2"
		}),
	}}
	body := get(modulesEnv(t, f).as(theAdmin), "/admin/modules").Body.String()
	mustContain(t, body, "billing", "Serving", "search", "Serves 404", "mailer", "Serves 503",
		"Circuit open", "Lease failing", "3 / 1", "exit status 2",
		`action="/admin/modules/_disable"`, `action="/admin/modules/_enable"`, `action="/admin/modules/_bump"`, `action="/admin/modules/_revoke"`)
	mustContain(t, get(modulesEnv(t, &fakeModules{}).as(theAdmin), "/admin/modules").Body.String(), "No process modules")
}

func TestModulesLeversNeedManage(t *testing.T) {
	f := &fakeModules{list: []framework.ProcessModuleInfo{moduleInfo("billing", framework.StateReady)}}
	x := modulesEnv(t, f)
	body := get(x.as(viewer), "/admin/modules").Body.String()
	mustContain(t, body, "billing")
	mustNotContain(t, body, "/admin/modules/_")
	for _, op := range []string{"enable", "disable", "bump", "revoke"} {
		mustStatus(t, rpc(x.as(viewer), "/admin/modules/_"+op, map[string]any{"module": "billing", "grant": "x:y"}), http.StatusForbidden)
	}
	if len(f.calls) != 0 {
		t.Fatalf("SECURITY: refused levers reached the supervisor: %v", f.calls)
	}
	if want := []string{"module_enable_refused", "module_disable_refused", "module_bump_refused", "module_revoke_refused"}; !slices.Equal(x.auditOps("module"), want) {
		t.Fatalf("audit ops = %v", x.auditOps("module"))
	}
}

func TestModulesLeversRefusedWithoutPolicy(t *testing.T) {
	f := &fakeModules{list: []framework.ProcessModuleInfo{moduleInfo("billing", framework.StateReady)}}
	x := setup(t, nil, Config{ProcessModules: f}, nil)
	if got := resultOf(t, post(x.as(theAdmin), "/admin/modules/_enable", url.Values{"module": {"billing"}})); got != "module-refused" || len(f.calls) != 0 {
		t.Fatalf("result=%q calls=%v", got, f.calls)
	}
}

func TestModulesLeversCallAndAudit(t *testing.T) {
	f := &fakeModules{}
	x := modulesEnv(t, f)
	for _, c := range []struct{ op, result string }{
		{"enable", "module-enabled"}, {"disable", "module-disabled"}, {"bump", "module-bumped"}, {"revoke", "module-revoked"},
	} {
		if got := resultOf(t, post(x.as(theAdmin), "/admin/modules/_"+c.op, url.Values{"module": {"billing"}, "grant": {"billing:refund"}})); got != c.result {
			t.Errorf("%s result = %q, want %s", c.op, got, c.result)
		}
	}
	if want := []string{"enable:billing", "disable:billing", "bump:billing", "revoke:billing:billing:refund"}; !slices.Equal(f.calls, want) {
		t.Fatalf("calls = %v", f.calls)
	}
	if want := []string{"module_enable", "module_disable", "module_bump", "module_revoke"}; !slices.Equal(x.auditOps("module"), want) {
		t.Fatalf("audit ops = %v", x.auditOps("module"))
	}
}

func TestModulesLeverRefusesBadInput(t *testing.T) {
	f := &fakeModules{}
	x := modulesEnv(t, f)
	if got := resultOf(t, post(x.as(theAdmin), "/admin/modules/_enable", url.Values{"module": {"  "}})); got != "bad-input" {
		t.Errorf("no module result = %q", got)
	}
	if got := resultOf(t, post(x.as(theAdmin), "/admin/modules/_revoke", url.Values{"module": {"billing"}})); got != "bad-input" {
		t.Errorf("no grant result = %q", got)
	}
	if len(f.calls) != 0 || len(x.auditOps("module")) != 0 {
		t.Fatalf("bad input reached supervisor (%v) or audit log", f.calls)
	}
}

func TestModulesLeverErrorHidesItsText(t *testing.T) {
	f := &fakeModules{err: errors.New("boom: /var/run/secret.sock")}
	x := modulesEnv(t, f)
	mustNotContain(t, mustStatus(t, rpc(x.as(theAdmin), "/admin/modules/_enable", map[string]any{"module": "billing"}), http.StatusConflict), "secret")
	loc := post(x.as(theAdmin), "/admin/modules/_enable", url.Values{"module": {"billing"}}).Header().Get("Location")
	if loc != "/admin/modules?result=module-failed" {
		t.Fatalf("Location = %q", loc)
	}
	body := get(x.as(theAdmin), loc).Body.String()
	mustNotContain(t, body, "boom")
	mustContain(t, body, "fui-callout")
	if len(x.auditOps("module")) != 0 {
		t.Fatal("a failed lever was audited as done")
	}
}

func TestResultNoticeIgnoresUnknownNames(t *testing.T) {
	mustNotContain(t, get(modulesEnv(t, &fakeModules{}).as(theAdmin), "/admin/modules?result="+url.QueryEscape("<b>pwned</b>")).Body.String(), "pwned")
}

func TestModulesUnwiredHasNoPage(t *testing.T) {
	mustStatus(t, get(setup(t, nil, Config{}, nil).as(theAdmin), "/admin/modules"), http.StatusNotFound)
}

func capturingLogger(buf *bytes.Buffer) *slog.Logger {
	return slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelError}))
}

func (x *env) seedAudit(id, tenantID, ent, op, record, actor string, at time.Time) {
	x.t.Helper()
	x.seedAuditDiff(id, tenantID, ent, op, record, actor, at, "")
}

func (x *env) seedAuditDiff(id, tenantID, ent, op, record, actor string, at time.Time, diff string) {
	x.t.Helper()
	var tid, d any
	if tenantID != "" {
		tid = tenantID
	}
	if diff != "" {
		d = diff
	}
	if _, err := x.db.Exec(`INSERT INTO audit_log (id, entity, op, record_id, actor_id, tenant_id, created_at, diff) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		id, ent, op, record, actor, tid, at, d); err != nil {
		x.t.Fatalf("seed audit %s: %v", id, err)
	}
}

func seedAuditDays(x *env, now time.Time) {
	x.seedAudit("d1", "", "posts", "create", "r-day1", "u1", now.AddDate(0, 0, -2))
	x.seedAudit("d2", "", "posts", "delete", "r-day2", "u2", now.AddDate(0, 0, -1))
	x.seedAudit("d3", "", "notes", "create", "r-day3", "u1", now)
}

func auditRowsShown(body string) int { return strings.Count(body, `data-label="Record"`) }

var auditRowIDRe = regexp.MustCompile(`<tr id="(a[0-9])"`)

func auditIDsShown(body string) []string {
	var out []string
	for _, m := range auditRowIDRe.FindAllStringSubmatch(body, -1) {
		out = append(out, m[1])
	}
	return out
}

func TestAuditChangesHideHookMaskedField(t *testing.T) {
	cases := entity.EntityConfig{
		Table: "cases",
		Fields: []schema.Field{
			{Name: "title", Type: schema.String, Required: true},
			{Name: "secret", Type: schema.String},
			{Name: "status", Type: schema.Enum, Values: []string{"open", "closed"}, Default: "open"},
		},
	}.WithTimestamps(false)
	mask := func(x *env, _ *Config) {
		framework.OnAfterGet(x.app, "cases", func(_ context.Context, p *hook.GetPayload) error {
			if s, _ := p.Result["secret"].(string); s != "" {
				p.Result["secret"] = "****"
			}
			return nil
		})
	}
	x := setup(t, map[string]entity.EntityConfig{"cases": cases}, Config{Entities: []string{"cases"}}, mask)
	x.insert("cases", map[string]any{"id": "c-1", "title": "Case one", "status": "closed"})
	x.seedAuditDiff("a1", "", "cases", "update", "c-1", "admin-1", time.Now().UTC(),
		`{"old":{"title":"Case one","secret":"old-secret-value","status":"open"},"new":{"title":"Case one","secret":"new-secret-value","status":"closed"}}`)
	for _, p := range []string{"/admin/audit", "/admin"} {
		body := get(x.as(theAdmin), p).Body.String()
		mustNotContain(t, body, "secret-value")
		mustContain(t, body, `>Closed</span></ins>`)
	}
}

func TestAuditChangesAskHooksOncePerRealRecord(t *testing.T) {
	cases := entity.EntityConfig{
		Table: "cases",
		Fields: []schema.Field{
			{Name: "title", Type: schema.String, Required: true},
			{Name: "secret", Type: schema.String},
			{Name: "notes", Type: schema.String},
			{Name: "status", Type: schema.Enum, Values: []string{"open", "closed"}, Default: "open"},
		},
	}.WithTimestamps(false)
	var mu sync.Mutex
	probes := 0
	mask := func(x *env, _ *Config) {
		framework.OnAfterGet(x.app, "cases", func(_ context.Context, p *hook.GetPayload) error {
			if p.ID != "c-1" {
				return fmt.Errorf("no such case %q", p.ID)
			}
			if p.Result["notes"] == "entityui-probe" {
				mu.Lock()
				probes++
				mu.Unlock()
			}
			p.Result["secret"] = "****"
			return nil
		})
	}
	x := setup(t, map[string]entity.EntityConfig{"cases": cases}, Config{Entities: []string{"cases"}}, mask)
	x.insert("cases", map[string]any{"id": "c-1", "title": "Case one", "secret": "s", "status": "closed"})
	now := time.Now().UTC()
	for i := range 3 {
		x.seedAuditDiff(fmt.Sprintf("a%d", i), "", "cases", "update", "c-1", "admin-1", now.Add(time.Duration(i)*time.Second),
			`{"old":{"id":"c-1","title":"Case one","secret":"old-secret-value","status":"open"},"new":{"id":"c-1","title":"Case one","secret":"new-secret-value","status":"closed"}}`)
	}
	for _, p := range []string{"/admin/audit", "/admin"} {
		mu.Lock()
		probes = 0
		mu.Unlock()
		body := get(x.as(theAdmin), p).Body.String()
		mustNotContain(t, body, "secret-value")
		mustContain(t, body, `>Closed</span></ins>`)
		mu.Lock()
		if probes != 1 {
			t.Errorf("%s probed %d times, want 1", p, probes)
		}
		mu.Unlock()
	}
}

func TestAuditPageListsRows(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{Entities: []string{"posts"}}, nil)
	x.insert("posts", map[string]any{"id": "p-42", "title": "Launch notes", "status": "published"})
	now := time.Now().UTC()
	x.seedAuditDiff("a1", "", "posts", "update", "p-42", "admin-1", now,
		`{"old":{"title":"Launch notes","status":"draft"},"new":{"title":"Launch notes","status":"published"}}`)
	x.seedAuditDiff("a2", "", "posts", "delete", "p-43", "", now.Add(time.Second), `{"old":{"title":"Old & gone","status":"draft"}}`)
	x.seedAudit("a3", "", "billing", "create", "<b>raw</b>", "admin-1", now.Add(2*time.Second))
	body := get(x.as(theAdmin), "/admin/audit").Body.String()
	mustContain(t, body, `href="/admin/entities/posts/p-42"`, ">Launch notes</a>", "Old &amp; gone", `>Draft</span></del>`, `>Published</span></ins>`, "System", "billing")
	mustNotContain(t, body, `href="/admin/entities/posts/p-43"`, `fui-change-list__label">Title`, "<b>raw</b>")
}

func TestAuditChangesKeepBigIntegers(t *testing.T) {
	ledger := entity.EntityConfig{
		Table:  "ledger",
		Fields: []schema.Field{{Name: "title", Type: schema.String, Required: true}, {Name: "ref", Type: schema.Int}},
	}.WithTimestamps(false)
	x := setup(t, map[string]entity.EntityConfig{"ledger": ledger}, Config{Entities: []string{"ledger"}}, nil)
	x.insert("ledger", map[string]any{"id": "l-1", "title": "Wire", "ref": 7})
	x.seedAuditDiff("a1", "", "ledger", "update", "l-1", "admin-1", time.Now().UTC(),
		`{"old":{"title":"Wire","ref":7},"new":{"title":"Wire","ref":9007199254740993}}`)
	_, body, _ := strings.Cut(get(x.as(theAdmin), "/admin/audit").Body.String(), "<body")
	_, list, _ := strings.Cut(body, `data-cui-comp="ui-change-list"`)
	mustContain(t, list, "9007199254740993")
}

func TestAuditStaysInsideTheTenant(t *testing.T) {
	x := setup(t, nil, Config{}, nil)
	t0 := time.Now().UTC().Add(-time.Hour)
	x.seedAudit("a-1", "tenant-a", "docs", "create", "rec-tenant-a", "admin-a", t0)
	for i := range 3 {
		x.seedAudit(fmt.Sprintf("b-%d", i), "tenant-b", "billing", "update",
			fmt.Sprintf("rec-tenant-b-%d", i), "admin-b", t0.Add(time.Duration(i+1)*time.Minute))
	}
	a := asTenant(x.h, roleUser{id: "admin-a", roles: []string{"admin"}}, "tenant-a")
	for _, p := range []string{"/admin/audit", "/admin"} {
		body := get(a, p).Body.String()
		mustContain(t, body, "rec-tenant-a")
		mustNotContain(t, body, "rec-tenant-b", "admin-b")
	}
	mustContain(t, get(x.as(theAdmin), "/admin/audit").Body.String(), "rec-tenant-b-2")
}

func TestAuditLoadFailureIsLogged(t *testing.T) {
	var buf bytes.Buffer
	x := setup(t, nil, Config{AuditTable: "no_such_table", Logger: capturingLogger(&buf)}, nil)
	body := get(x.as(theAdmin), "/admin/audit").Body.String()
	mustNotContain(t, body, "no such table")
	mustContain(t, body, "fui-callout")
	mustContain(t, buf.String(), "no_such_table")
}

func TestAuditWriteFailureIsLogged(t *testing.T) {
	var buf bytes.Buffer
	r := newRBACEnv(t, Config{AuditTable: "no_such_table", Logger: capturingLogger(&buf)})
	if got := resultOf(t, post(r.as(theAdmin), "/admin/rbac/_grant", url.Values{"role": {"editor"}, "permission": {"posts:write"}})); got != "granted" {
		t.Fatalf("result = %q", got)
	}
	if !canAs(r.policy, "editor", "posts:write") {
		t.Fatal("grant did not apply")
	}
	mustContain(t, buf.String(), "audit write failed", "editor")
}

func TestAuditOpKindFoldsKeyedOps(t *testing.T) {
	for _, op := range []string{"transition:send", "transition:mark_paid", "state_override"} {
		if opVariant(op) != ui.StatusInfo || opIcon(op) != "repeat" {
			t.Errorf("%q variant=%v icon=%q", op, opVariant(op), opIcon(op))
		}
	}
	if got := opKind("transitional"); got != "transitional" {
		t.Errorf("opKind folded transitional: %q", got)
	}
}

func TestAuditDigestIDLinksNothing(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{Entities: []string{"posts"}}, nil)
	digest := "sha256:" + strings.Repeat("ab", 32)
	x.insert("posts", map[string]any{"id": digest, "title": "Planted", "status": "draft"})
	x.seedAudit("a1", "", "posts", "update", digest, "admin-1", time.Now().UTC())
	mustNotContain(t, get(x.as(theAdmin), "/admin/audit").Body.String(), "Planted", `href="/admin/entities/posts/sha256`)
}

func TestAuditNamesARecordOnlyTheElevationReads(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": lockedPosts()}, Config{Entities: []string{"posts"}}, nil)
	x.insert("posts", map[string]any{"id": "p1", "title": "Locked one", "status": "draft"})
	x.seedAudit("a1", "", "posts", "update", "p1", "u1", time.Now().UTC())
	mustContain(t, get(withPolicy(x.as(theAdmin)), "/admin/audit").Body.String(), "Locked one")
}

func TestAuditWithNoDatabaseIsLogged(t *testing.T) {
	var buf bytes.Buffer
	(&Battery{cfg: Config{Logger: capturingLogger(&buf)}}).appendAudit(context.Background(), "access", "grant", "editor", "u1", nil)
	mustContain(t, buf.String(), "no audit database", "editor")
}

func TestParseLimitIsCapped(t *testing.T) {
	for raw, want := range map[string]int{"": 50, "-3": 50, "x": 50, "20": 20, "5000": 1000} {
		if _, got := decodePage(url.Values{"limit": {raw}}, 50, opsMaxLimit); got != want {
			t.Errorf("decodePage limit %q = %d, want %d", raw, got, want)
		}
	}
}

func auditFilterEnv(t *testing.T) *env {
	t.Helper()
	return setup(t, map[string]entity.EntityConfig{"posts": postsConfig(), "notes": notesConfig()}, Config{Entities: []string{"posts", "notes"}}, nil)
}

func TestAuditFilterByActor(t *testing.T) {
	x := auditFilterEnv(t)
	seedAuditDays(x, time.Now().UTC())
	body := get(x.as(theAdmin), "/admin/audit?actor=u1").Body.String()
	if auditRowsShown(body) != 2 {
		t.Fatalf("actor=u1 showed %d rows, want 2", auditRowsShown(body))
	}
	mustNotContain(t, body, "r-day2")
}

func TestAuditFilterByEntityAndOp(t *testing.T) {
	x := auditFilterEnv(t)
	seedAuditDays(x, time.Now().UTC())
	body := get(x.as(theAdmin), "/admin/audit?entity=posts&op=delete").Body.String()
	if auditRowsShown(body) != 1 || !strings.Contains(body, "r-day2") {
		t.Fatalf("entity=posts&op=delete wrong rows")
	}
}

func TestAuditFilterByOpsPageOp(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{Entities: []string{"posts"}}, nil)
	now := time.Now().UTC()
	x.seedAudit("o1", "", "queue", "replay", "job-1", "u1", now)
	x.seedAudit("o2", "", "access", "grant", "editor", "u1", now)
	x.seedAudit("o3", "", "access", "assign-roles", "user-9", "u1", now)
	x.seedAudit("o4", "", "module", "module_disable", "billing", "u1", now)
	x.seedAudit("o5", "", "posts", "create", "p-1", "u1", now)
	for op, record := range map[string]string{"replay": "job-1", "grant": "editor", "assign-roles": "user-9", "module_disable": "billing"} {
		body := get(x.as(theAdmin), "/admin/audit?op="+op).Body.String()
		if auditRowsShown(body) != 1 || !strings.Contains(body, record) {
			t.Errorf("op=%s showed %d rows, want %s", op, auditRowsShown(body), record)
		}
		mustContain(t, body, `selected="" value="`+op+`"`)
	}
}

func TestAuditFilterByDateRange(t *testing.T) {
	x := auditFilterEnv(t)
	now := time.Now().UTC()
	seedAuditDays(x, now)
	day2 := now.AddDate(0, 0, -1).Format("2006-01-02")
	body := get(x.as(theAdmin), "/admin/audit?from="+day2+"&to="+day2).Body.String()
	if auditRowsShown(body) != 1 || !strings.Contains(body, "r-day2") {
		t.Fatalf("from=to=%s wrong rows", day2)
	}
	body = get(x.as(theAdmin), "/admin/audit?from="+day2).Body.String()
	if auditRowsShown(body) != 2 || strings.Contains(body, "r-day1") {
		t.Fatalf("from=%s wrong rows", day2)
	}
}

func TestAuditFiltersCombineWithAnd(t *testing.T) {
	x := auditFilterEnv(t)
	seedAuditDays(x, time.Now().UTC())
	if got := auditRowsShown(get(x.as(theAdmin), "/admin/audit?entity=notes&actor=u2").Body.String()); got != 0 {
		t.Fatalf("entity=notes&actor=u2 showed %d rows, want 0", got)
	}
}

func TestAuditFilterIgnoresBadValues(t *testing.T) {
	x := auditFilterEnv(t)
	seedAuditDays(x, time.Now().UTC())
	q := url.Values{"entity": {"nope"}, "op": {"rm -rf"}, "from": {"not-a-date"}, "to": {"31-12-2026"}, "actor": {strings.Repeat("x", 201)}}
	body := mustStatus(t, get(x.as(theAdmin), "/admin/audit?"+q.Encode()), http.StatusOK)
	if auditRowsShown(body) != 3 {
		t.Fatalf("invalid filters narrowed list: %d rows, want 3", auditRowsShown(body))
	}
	for _, param := range []string{"entity", "op", "from", "to", "actor"} {
		if !strings.Contains(body, `"`+param+`" was ignored`) && !strings.Contains(body, "&#34;"+param+"&#34; was ignored") && !strings.Contains(body, "&quot;"+param+"&quot; was ignored") {
			t.Errorf("no warning names ignored %q", param)
		}
	}
	mustContain(t, body, "fui-callout")
	if body := mustStatus(t, get(x.as(theAdmin), "/admin/audit?actor="+url.QueryEscape("a\x00b")), http.StatusOK); auditRowsShown(body) != 3 {
		t.Fatalf("control-byte actor showed %d rows, want 3", auditRowsShown(body))
	}
}

func TestAuditFilterInjectionActorMatchesNothing(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{Entities: []string{"posts"}}, nil)
	seedAuditDays(x, time.Now().UTC())
	body := mustStatus(t, get(x.as(theAdmin), "/admin/audit?actor="+url.QueryEscape("' OR 1=1 --")), http.StatusOK)
	if n := auditRowsShown(body); n != 0 {
		t.Fatalf("SECURITY: injection-shaped actor matched %d rows", n)
	}
}

func TestAuditFilterIgnoresInvalidActorUTF8(t *testing.T) {
	x := auditFilterEnv(t)
	seedAuditDays(x, time.Now().UTC())
	body := mustStatus(t, get(x.as(theAdmin), "/admin/audit?actor=u%FF"), http.StatusOK)
	if n := auditRowsShown(body); n != 3 {
		t.Errorf("invalid UTF-8 actor showed %d rows, want 3", n)
	}
	if !strings.Contains(body, "actor&#34; was ignored") && !strings.Contains(body, "actor&quot; was ignored") {
		t.Error("missing ignored-actor warning")
	}
}

func TestAuditFilterFormDraws(t *testing.T) {
	x := auditFilterEnv(t)
	body := get(x.as(theAdmin), "/admin/audit").Body.String()
	mustContain(t, body, `action="/admin/audit"`, `method="GET"`, `name="actor"`, `name="entity"`, `name="op"`, `name="from"`, `name="to"`, `type="date"`, `href="/admin/audit"`, `value="posts">Posts`, `value="notes">Notes`)
	body = get(x.as(theAdmin), "/admin/audit?entity=posts&op=delete&actor=u1").Body.String()
	mustContain(t, body, `selected="" value="posts"`, `selected="" value="delete"`, `value="u1"`, `<span class="fui-dropmenu__count" data-cui-internal="">3</span>`)
	_, markup, _ := strings.Cut(body, "<body")
	if !strings.Contains(markup, "fui-filter-toolbar--dropdown") || strings.Count(markup, "fui-filter-toolbar__apply") != 1 {
		t.Errorf("audit filters are not one Filters dropdown")
	}
}

func TestAuditFilterStillCapsRows(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{Entities: []string{"posts"}, AuditListLimit: 2}, nil)
	now := time.Now().UTC()
	for i, id := range []string{"c1", "c2", "c3"} {
		x.seedAudit(id, "", "posts", "create", "r-cap"+id, "u1", now.Add(time.Duration(i)*time.Second))
	}
	if n := auditRowsShown(get(x.as(theAdmin), "/admin/audit?actor=u1").Body.String()); n != 2 {
		t.Fatalf("capped page showed %d rows, want 2", n)
	}
}

func TestAuditPagesOlderRows(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{Entities: []string{"posts"}, AuditListLimit: 2}, nil)
	now := time.Now().UTC()
	for i, id := range []string{"a1", "a2", "a3", "a4", "a5"} {
		x.seedAudit(id, "", "posts", "create", "r-"+id, "u1", now.Add(time.Duration(i)*time.Second))
	}
	x.seedAudit("b1", "", "posts", "create", "r-other", "u2", now.Add(time.Minute))
	for _, c := range []struct {
		query string
		want  []string
	}{
		{"actor=u1", []string{"a5", "a4"}},
		{"actor=u1&p=2", []string{"a3", "a2"}},
		{"actor=u1&p=3", []string{"a1"}},
		{"actor=u1&p=99", []string{"a1"}},
	} {
		if got := auditIDsShown(get(x.as(theAdmin), "/admin/audit?"+c.query).Body.String()); !slices.Equal(got, c.want) {
			t.Errorf("%s shows %v, want %v", c.query, got, c.want)
		}
	}
	next := regexp.MustCompile(`<a[^>]*href="([^"]*)"[^>]*>3</a>`).FindStringSubmatch(get(x.as(theAdmin), "/admin/audit?actor=u1").Body.String())
	if next == nil {
		t.Fatal("first page has no link to page 3")
	}
	mustContain(t, html.UnescapeString(next[1]), "actor=u1", "p=3")
}

func TestAuditPagesBreakTimeTiesByID(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{Entities: []string{"posts"}, AuditListLimit: 2}, nil)
	now := time.Now().UTC()
	for _, id := range []string{"a2", "a4", "a1", "a3"} {
		x.seedAudit(id, "", "posts", "create", "r-"+id, "u1", now)
	}
	var got []string
	for _, p := range []string{"1", "2"} {
		got = append(got, auditIDsShown(get(x.as(theAdmin), "/admin/audit?p="+p).Body.String())...)
	}
	if want := []string{"a4", "a3", "a2", "a1"}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestAuditNamesAccessChanges(t *testing.T) {
	x, userID := activityEnv(t)
	now := time.Now().UTC()
	for i, r := range []struct{ op, record, diff string }{
		{"grant", "billing", `{"permission":"plans:write"}`},
		{"revoke", "support", `{"permission":"queue:read"}`},
		{"grant-refused", "ops", `{"permission":"users:delete"}`},
		{"revoke-refused", "ops", `{"permission":"users:read"}`},
		{"assign-roles", userID, `{"roles":["billing","support"]}`},
		{"assign-roles-refused", userID, `{"roles":["admin"],"refused_role":"admin"}`},
		{"assign-roles", "u-gone", `{"roles":[]}`},
		{"grant", "nodetail", ``},
		{"grant", "noperm", `{}`},
	} {
		x.seedAuditDiff("ac"+strconv.Itoa(i), "", "access", r.op, r.record, userID, now.Add(-time.Duration(i)*time.Minute), r.diff)
	}
	body := get(x.as(theAdmin), "/admin/audit").Body.String()
	mustContain(t, body, "Role · </span>billing", "User · </span>ada@example.com", ">billing</span>", "Refused to assign <code", "User · </span>u-gone", "No roles")
	for _, pat := range []string{
		`Granted <code[^>]*>plans:write</code>`, `Revoked <code[^>]*>queue:read</code>`,
		`Refused to grant <code[^>]*>users:delete</code>`, `Refused to revoke <code[^>]*>users:read</code>`,
		`Refused to assign <code[^>]*>admin</code>`, `access <code[^>]*>nodetail</code>`, `access <code[^>]*>noperm</code>`,
	} {
		if !regexp.MustCompile(pat).MatchString(body) {
			t.Errorf("audit page does not match %q", pat)
		}
	}
}

func TestAuditNamesBulkRuns(t *testing.T) {
	x, userID := activityEnv(t)
	now := time.Now().UTC()
	for i, d := range []string{
		`{"action":"delete","count":2,"done":2,"skipped":0,"failed":0,"status":"done"}`,
		`{"action":"restore","count":3,"done":1,"skipped":2,"failed":0,"status":"done"}`,
		`{"action":"set:status:published","count":1,"done":0,"skipped":0,"failed":1,"status":"done"}`,
		`{"action":"archive","count":2,"done":2,"skipped":0,"failed":0,"status":"done"}`,
		`not json`,
	} {
		id := "bk" + strconv.Itoa(i)
		x.seedAuditDiff(id, "", "posts", "bulk", "run-"+id, userID, now.Add(-time.Duration(i)*time.Minute), d)
	}
	body := get(x.as(theAdmin), "/admin/audit").Body.String()
	mustContain(t, body, ">2 posts<", "Deleted", ">3 posts<", "Restored", "2 skipped", ">1 post<", "Updated", "1 failed", "run-bk3", "run-bk4", "fui-data-table--responsive-cards")
	mustNotContain(t, body, "run-bk0", "run-bk1", "run-bk2")
}

func TestAuditHidesOtherOwnersRecords(t *testing.T) {
	memos := entity.EntityConfig{
		Table:  "memos",
		Fields: []schema.Field{{Name: "title", Type: schema.String, Required: true}, {Name: "user_id", Type: schema.String, Hidden: true}},
		Scope:  &entity.ScopeConfig{OwnerField: "user_id"},
	}.WithTimestamps(false)
	x := setup(t, map[string]entity.EntityConfig{"memos": memos}, Config{Entities: []string{"memos"}}, nil)
	x.insert("memos", map[string]any{"id": "m1", "title": "Mine now", "user_id": "admin-1"})
	x.insert("memos", map[string]any{"id": "m2", "title": "Their plan now", "user_id": "u2"})
	now := time.Now().UTC()
	x.seedAuditDiff("a1", "", "memos", "update", "m1", "admin-1", now, `{"old":{"title":"Mine before"},"new":{"title":"Mine now"}}`)
	x.seedAuditDiff("a2", "", "memos", "update", "m2", "u2", now.Add(time.Second), `{"old":{"title":"Their plan before"},"new":{"title":"Their plan now"}}`)
	x.seedAuditDiff("a3", "", "memos", "delete", "m3", "u2", now.Add(2*time.Second), `{"old":{"title":"Their gone memo","user_id":"u2"}}`)
	x.seedAuditDiff("a4", "", "memos", "delete", "m4", "admin-1", now.Add(3*time.Second), `{"old":{"title":"My gone memo","user_id":"admin-1"}}`)
	me := asTenant(x.h, &auth.BasicUser{ID: "admin-1", Email: "admin@example.com", Roles: []string{"admin"}}, "")
	for _, page := range []string{"/admin/audit", "/admin"} {
		body := get(me, page).Body.String()
		mustNotContain(t, body, "Their plan", "Their gone memo")
		mustContain(t, body, "Mine now", "Mine before", "My gone memo")
	}
	cross := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		me.ServeHTTP(w, r.WithContext(owner.AllowCrossOwner(r.Context())))
	})
	mustContain(t, get(cross, "/admin/audit").Body.String(), "Their gone memo")
}

const (
	hooksOpen = iota
	hooksRestrict
	hooksFail
)

func purgedAuditEnv(t *testing.T, mode int) http.Handler {
	t.Helper()
	notes := entity.EntityConfig{Table: "notes", Fields: []schema.Field{{Name: "title", Type: schema.String, Required: true}}}.WithTimestamps(false)
	hooks := func(x *env, _ *Config) {
		scope := func(_ context.Context, data any) error {
			if mode == hooksOpen {
				return nil
			}
			if mode == hooksFail {
				return errors.New("scope lookup failed")
			}
			switch p := data.(type) {
			case *hook.ListPayload:
				p.AddWhere("title <> $1", "x")
			case *hook.GetPayload:
				p.AddWhere("title <> $1", "x")
			}
			return nil
		}
		reg := x.app.HookRegistry("notes")
		reg.RegisterHook(hook.BeforeList, scope)
		reg.RegisterHook(hook.BeforeGet, scope)
	}
	x := setup(t, map[string]entity.EntityConfig{"notes": notes}, Config{Entities: []string{"notes"}}, hooks)
	x.seedAuditDiff("a-gone", "", "notes", "update", "n-gone", "admin-1", time.Now().UTC(), `{"old":{"title":"PURGED old title"},"new":{"title":"PURGED new title"}}`)
	return withPolicy(x.as(theAdmin))
}

func TestAuditPurgedRecordFollowsHooks(t *testing.T) {
	for _, mode := range []int{hooksRestrict, hooksFail, hooksOpen} {
		restrict := mode != hooksOpen
		body := serve(purgedAuditEnv(t, mode), preq(http.MethodGet, "/admin/audit", "")).Body.String()
		if restrict && !strings.Contains(body, "n-gone") {
			t.Errorf("mode %d: restricted viewer lost id", mode)
		}
		if shown := strings.Contains(body, "PURGED"); restrict && shown {
			t.Errorf("SECURITY: mode %d: restricted viewer saw purged values", mode)
		} else if !restrict && !shown {
			t.Errorf("unrestricted viewer lost purged record values")
		}
	}
}

func activityEnv(t *testing.T, more ...func(*Config)) (*env, string) {
	t.Helper()
	var userID string
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{Entities: []string{"posts"}}, func(x *env, c *Config) {
		ctx := context.Background()
		users := auth.NewEntityUserStore(x.db, "users")
		mustNoErr(t, users.EnsureSchema(ctx))
		u, err := users.CreateUser(ctx, "ada@example.com", "$2a$10$hash", []string{"admin"})
		mustNoErr(t, err)
		userID = u.GetID()
		c.Auth = auth.New(auth.AuthConfig{JWTSecret: "test-secret", UserStore: users})
		for _, f := range more {
			f(c)
		}
	})
	x.insert("posts", map[string]any{"id": "p-1", "title": "Hello world", "status": "draft"})
	return x, userID
}

func TestRecentActivityReadsAsSentences(t *testing.T) {
	x, userID := activityEnv(t)
	now := time.Now().UTC()
	x.seedAudit("a1", "", "posts", "update", "p-1", userID, now.Add(-5*time.Minute))
	x.seedAudit("a2", "", "posts", "delete", "p-9", "", now.Add(-2*time.Hour))
	x.seedAudit("a3", "", "billing", "create", "rec-9", "ghost-1", now.Add(-3*24*time.Hour))
	body := get(x.as(theAdmin), "/admin").Body.String()
	mustNotContain(t, body, "/admin/entities/posts/p-9", userID)
	mustContain(t, body,
		`title="ada@example.com">ada</strong> updated <span class="fui-muted" data-cui-comp="ui-muted">Post</span> <a`,
		`href="/admin/entities/posts/p-1"`, `>Hello world</a>`, "5m ago",
		"<strong>System</strong> deleted Post", "2h ago",
		"<strong>ghost-1</strong> created billing rec-9", "3d ago")
}

func TestRecentActivityEscapesTitles(t *testing.T) {
	x, userID := activityEnv(t)
	x.insert("posts", map[string]any{"id": "p-2", "title": "<img src=x onerror=alert(1)>", "status": "draft"})
	x.insert("posts", map[string]any{"id": "p-3", "title": "{actor}", "status": "draft"})
	now := time.Now().UTC()
	x.seedAudit("a1", "", "posts", "update", "p-2", userID, now)
	x.seedAudit("a2", "", "posts", "update", "p-3", userID, now)
	x.seedAudit("a3", "", "posts", "update", "p-1", "<i>ghost</i>", now)
	x.seedAudit("a4", "", "billing", "create", "<u>r</u>", "", now)
	body := get(x.as(theAdmin), "/admin").Body.String()
	mustNotContain(t, body, "<u>r", "<i>ghost", "<img src=x")
	mustContain(t, body, "created billing &lt;u&gt;r&lt;/u&gt;", "<strong>&lt;i&gt;ghost&lt;/i&gt;</strong>",
		">&lt;img src=x onerror=alert(1)&gt;</a>", `data-cui-comp="ui-link">{actor}</a>`)
}

func TestAuditPageNamesTheActor(t *testing.T) {
	x, userID := activityEnv(t)
	x.seedAudit("a1", "", "posts", "update", "p-1", userID, time.Now().UTC())
	body := get(x.as(theAdmin), "/admin/audit").Body.String()
	mustContain(t, body, "ada@example.com")
	mustNotContain(t, body, ">"+userID+"<")
}

func TestActorNamedByTheAppsUI(t *testing.T) {
	var ada string
	var askedForAda atomic.Int32
	name := func(_ context.Context, id string) string {
		switch id {
		case ada:
			askedForAda.Add(1)
		case "ghost-1":
			return " "
		case "boom-1":
			panic("account store down")
		case "crew-1":
			return "<b>Kim</b> @ Depot"
		case "desk-3":
			return "dispatch@depot-3"
		}
		return "Dispatcher " + id
	}
	without := func(m *auth.AuthManager) *env {
		x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{Entities: []string{"posts"}, Auth: m},
			func(_ *env, c *Config) { c.UI = c.UI.WithActorName(name) })
		x.insert("posts", map[string]any{"id": "p-1", "title": "Hello world", "status": "draft"})
		return x
	}
	withAuth, userID := activityEnv(t, func(c *Config) { c.UI = c.UI.WithActorName(name) })
	ada = userID
	now := time.Now().UTC()
	for _, x := range []*env{without(nil), without(auth.New(auth.AuthConfig{JWTSecret: "test-secret"})), withAuth} {
		x.seedAudit("n1", "", "posts", "update", "p-1", "emp-7", now)
		x.seedAudit("n2", "", "posts", "update", "p-1", "ghost-1", now.Add(-time.Minute))
		x.seedAudit("n4", "", "posts", "update", "p-1", "boom-1", now.Add(-time.Minute))
		x.seedAudit("n5", "", "posts", "update", "p-1", "crew-1", now.Add(-time.Minute))
		x.seedAudit("n6", "", "posts", "update", "p-1", "desk-3", now.Add(-time.Minute))
		for _, path := range []string{"/admin", "/admin/audit", "/admin/entities/posts/p-1?tab=activity"} {
			mustContain(t, get(x.as(theAdmin), path).Body.String(), "Dispatcher emp-7", "ghost-1", "boom-1", "&lt;b&gt;Kim&lt;/b&gt; @ Depot<", "dispatch@depot-3<")
		}
	}
	withAuth.seedAudit("n3", "", "posts", "update", "p-1", userID, now)
	mustContain(t, get(withAuth.as(theAdmin), "/admin/audit").Body.String(), "ada@example.com")
	if got := withAuth.b.actorName(context.Background(), userID); got != "ada@example.com" || askedForAda.Load() != 0 {
		t.Errorf("actorName = %q after asking the app %d times, want the account's email without asking", got, askedForAda.Load())
	}
	_, err := withAuth.db.Exec("UPDATE users SET email = ''")
	mustNoErr(t, err)
	mustContain(t, get(withAuth.as(theAdmin), "/admin/audit").Body.String(), "Dispatcher "+userID)
}

func TestRecentActivityNamesDeletedRecord(t *testing.T) {
	x, _ := activityEnv(t)
	now := time.Now().UTC()
	x.seedAuditDiff("a1", "", "posts", "delete", "p-9", "", now, `{"old":{"id":"p-9","title":"Old news"}}`)
	x.seedAuditDiff("a2", "", "posts", "delete", "p-1", "", now.Add(-time.Minute), `{"old":{"id":"p-1","title":"Draft title"}}`)
	for _, path := range []string{"/admin", "/admin/audit"} {
		body := get(x.as(theAdmin), path).Body.String()
		mustContain(t, body, "Old news", "Draft title")
		mustNotContain(t, body, "/admin/entities/posts/p-")
	}
	mustContain(t, get(x.as(theAdmin), "/admin").Body.String(), `<strong>System</strong> deleted <span class="fui-muted" data-cui-comp="ui-muted">Post</span> Old news`)
}

func TestRecentActivityListsChanges(t *testing.T) {
	x, userID := activityEnv(t)
	now := time.Now().UTC()
	x.seedAuditDiff("a1", "", "posts", "update", "p-1", userID, now, `{"old":{"title":"Hello world","status":"draft"},"new":{"title":"Hello world","status":"published"}}`)
	x.seedAuditDiff("a2", "", "posts", "create", "p-1", userID, now.Add(-time.Minute), `{"new":{"title":"Hello world","status":"draft"}}`)
	_, body, _ := strings.Cut(get(x.as(theAdmin), "/admin").Body.String(), "<body")
	if n := strings.Count(body, `data-cui-comp="ui-change-list"`); n != 1 {
		t.Fatalf("recent activity draws %d change lists, want 1", n)
	}
	mustContain(t, body[strings.Index(body, `data-cui-comp="ui-change-list"`):], "Status", ">Draft<", ">Published<")
}

func TestRecentActivityNamesBulkRuns(t *testing.T) {
	feed := func(diffs []string) string {
		x, userID := activityEnv(t)
		now := time.Now().UTC()
		for i, d := range diffs {
			id := "b" + strconv.Itoa(i)
			x.seedAuditDiff(id, "", "posts", "bulk", "run-"+id, userID, now.Add(-time.Duration(i)*time.Minute), d)
		}
		return get(x.as(theAdmin), "/admin").Body.String()
	}
	named := []string{
		`{"action":"delete","count":2,"done":2,"skipped":0,"failed":0,"status":"done"}`,
		`{"action":"restore","count":3,"done":1,"skipped":2,"failed":0,"status":"done"}`,
		`{"action":"set:status:published","count":4,"done":4,"skipped":0,"failed":0,"status":"done"}`,
		`{"action":"move:publish","count":2,"done":2,"skipped":0,"failed":0,"status":"done"}`,
	}
	mustContain(t, feed(named), "</strong> deleted 2 posts in bulk", "</strong> restored 1 post in bulk", "</strong> updated 4 posts in bulk", "</strong> updated 2 posts in bulk")
	generic := []string{
		`{"action":"archive","count":2,"done":2,"skipped":0,"failed":0,"status":"done"}`,
		`{"action":"delete","count":2,"done":0,"skipped":2,"failed":0,"status":"done"}`,
		`not json`,
	}
	if strings.Count(feed(generic), "ran a bulk action on") != len(generic) {
		t.Errorf("generic bulk activity lines missing")
	}
}

func TestCountKeepsUpdatedAge(t *testing.T) {
	world := setup(t, map[string]entity.EntityConfig{"posts": postsConfig().WithTimestamps(true)}, Config{Entities: []string{"posts"}}, nil)
	world.insert("posts", map[string]any{"id": "recent", "title": "Recent", "status": "draft", "updated_at": time.Now().UTC().Format(time.RFC3339)})
	previous := countDeadline
	countDeadline = 0
	t.Cleanup(func() { countDeadline = previous })
	for _, path := range []string{"/admin", "/admin/_count/posts"} {
		mustContain(t, mustStatus(t, get(world.as(theAdmin), path), http.StatusOK), "Updated ")
	}
}

func TestDashboardHonorsCreateGate(t *testing.T) {
	for _, scenario := range []string{"allowed", "denied", "owner_missing"} {
		t.Run(scenario, func(t *testing.T) { runCreateGateScenario(t, scenario) })
	}
}

func runCreateGateScenario(t *testing.T, scenario string) {
	cfg := lockedPosts()
	caller := theAdmin
	if scenario == "owner_missing" {
		cfg.Scope = &entity.ScopeConfig{OwnerField: "owner_id"}
		cfg.Fields = append(cfg.Fields, schema.Field{Name: "owner_id", Type: schema.String})
		caller.id = ""
	}
	world := setup(t, map[string]entity.EntityConfig{"posts": cfg}, Config{Entities: []string{"posts"}, DashboardNew: "posts"}, nil)
	denyWrite := func(_ context.Context, _ []string, perm access.Permission, _ access.Ref) access.Decision {
		if perm == "posts:write" {
			return access.DecisionDeny
		}
		return access.DecisionAbstain
	}
	for _, path := range []string{"/admin", "/admin/_count/posts"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if scenario == "denied" {
			req = req.WithContext(access.WithDecider(req.Context(), denyWrite))
		}
		body := mustStatus(t, serve(world.as(caller), req), http.StatusOK)
		if strings.Contains(body, "/admin/entities/posts/create") != (scenario == "allowed") {
			t.Errorf("%s: offers create mismatch for %s", path, scenario)
		}
	}
}

func ordersConfig() entity.EntityConfig {
	return entity.EntityConfig{
		Table: "orders",
		Fields: []schema.Field{
			{Name: "ref", Type: schema.String, Required: true},
			{Name: "amount", Type: schema.Decimal},
			{Name: "status", Type: schema.Enum, Values: []string{"open", "late", "paid"}, Default: "open"},
		},
		Display: &entity.DisplayConfig{Views: []entity.ListView{{Key: "late", Label: "Late", Where: `status = "late"`}}},
	}.WithTimestamps(false)
}

func ordersEnv(t *testing.T, cfg Config) *env {
	t.Helper()
	x := setup(t, map[string]entity.EntityConfig{"orders": ordersConfig()}, cfg, nil)
	for _, row := range [][3]string{{"a", "10.50", "open"}, {"b", "20.00", "late"}, {"c", "5.25", "late"}, {"d", "99", "paid"}} {
		_, err := x.db.Exec(`INSERT INTO orders (id, ref, amount, status) VALUES (?, ?, ?, ?)`, row[0], row[0], row[1], row[2])
		mustNoErr(t, err)
	}
	return x
}

func funcViewEnv(t *testing.T, where string, show bool) *env {
	t.Helper()
	cfg := ordersConfig()
	cfg.Display.Views = append(cfg.Display.Views, entity.ListView{Key: "picked", Label: "Picked"})
	ext := entityui.Extensions{Entities: map[string]entityui.Extension{"orders": {
		Views: map[string]entityui.ViewFunc{"picked": {
			Filter: func(context.Context) (*filter.Predicate, error) { return dsl.ParsePredicate(where, cfg.Fields) },
			Show:   func(context.Context) bool { return show },
		}},
	}}}
	x := setupExt(t, map[string]entity.EntityConfig{"orders": cfg}, ext,
		Config{Entities: []string{"orders"}, Attention: []Watch{{Entity: "orders", View: "picked"}}}, nil)
	for _, row := range [][3]string{{"a", "10.50", "open"}, {"b", "20.00", "late"}} {
		_, err := x.db.Exec(`INSERT INTO orders (id, ref, amount, status) VALUES (?, ?, ?, ?)`, row[0], row[0], row[1], row[2])
		mustNoErr(t, err)
	}
	return x
}

func TestAttentionCountsFilterFuncView(t *testing.T) {
	dash := get(funcViewEnv(t, `ref = "b"`, true).as(theAdmin), "/admin").Body.String()
	mustContain(t, dash, `href="/admin/entities/orders/b"`)
	mustNotContain(t, dash, `href="/admin/entities/orders/a"`)
	mustContain(t, get(funcViewEnv(t, `ref = "none"`, true).as(theAdmin), "/admin").Body.String(), "Nothing needs attention.")
}

func TestAttentionReportsFailedViewCount(t *testing.T) {
	x := funcViewEnv(t, `ref = "b"`, true)
	_, err := x.db.Exec("DROP TABLE orders")
	mustNoErr(t, err)
	dash := get(x.as(theAdmin), "/admin").Body.String()
	mustNotContain(t, dash, "Nothing needs attention.")
	mustContain(t, dash, "Could not check every watched view.")
}

func TestAttentionSkipsHiddenView(t *testing.T) {
	dash := mustStatus(t, get(funcViewEnv(t, `ref = "b"`, false).as(theAdmin), "/admin"), http.StatusOK)
	mustNotContain(t, dash, `href="/admin/entities/orders/a"`, "?view=picked")
	mustContain(t, dash, "Nothing needs attention.")
}

func TestMetricsStripDrawsAndPolls(t *testing.T) {
	x := ordersEnv(t, Config{Entities: []string{"orders"}, Metrics: []Metric{
		{Label: testPhrase("Open orders"), Entity: "orders", Where: `status = "open"`},
		{Label: testPhrase("Late"), Entity: "orders", Where: `status = "late"`, View: "late", Icon: "clock",
			Detail: &Metric{Label: testPhrase("owed"), Agg: "sum", Field: "amount", Where: `status = "late"`, Format: "money"}},
	}})
	dash := get(x.as(theAdmin), "/admin").Body.String()
	mustContain(t, dash, "Open orders", "Late", "$25.25 owed", `href="/admin/entities/orders?view=late"`, `data-cui-poll-src="/admin/_metric/0"`, `data-cui-poll-src="/admin/_metric/1"`)
	if i, j := strings.Index(dash, "Open orders"), strings.Index(dash, `/admin/_count/orders`); i < 0 || j < 0 || i > j {
		t.Errorf("strip must sit above entity cards")
	}
	mustContain(t, get(x.as(theAdmin), "/admin/_metric/1").Body.String(), ">2<", "$25.25 owed")
	mustStatus(t, get(x.as(theAdmin), "/admin/_metric/2"), http.StatusNotFound)
	mustStatus(t, get(x.as(aReader), "/admin/_metric/0"), http.StatusForbidden)
}

func TestMetricsRefuseWhatCannotCompute(t *testing.T) {
	for name, m := range map[string]Metric{
		"no label":           {Entity: "orders"},
		"unexposed entity":   {Label: testPhrase("x"), Entity: "ghosts"},
		"unknown agg":        {Label: testPhrase("x"), Entity: "orders", Agg: "avg"},
		"sum of text":        {Label: testPhrase("x"), Entity: "orders", Agg: "sum", Field: "ref"},
		"bad filter":         {Label: testPhrase("x"), Entity: "orders", Where: `nope = 1`},
		"unknown view":       {Label: testPhrase("x"), Entity: "orders", View: "overdue"},
		"bad icon":           {Label: testPhrase("x"), Entity: "orders", Icon: "no-such-icon"},
		"detail no label":    {Label: testPhrase("x"), Entity: "orders", Detail: &Metric{}},
		"detail bad field":   {Label: testPhrase("x"), Entity: "orders", Detail: &Metric{Label: testPhrase("y"), Agg: "sum", Field: "nope"}},
		"detail has a view":  {Label: testPhrase("x"), Entity: "orders", Detail: &Metric{Label: testPhrase("y"), View: "late"}},
		"detail has a child": {Label: testPhrase("x"), Entity: "orders", Detail: &Metric{Label: testPhrase("y"), Detail: &Metric{Label: testPhrase("z")}}},
	} {
		if _, _, err := trySetup(t, map[string]entity.EntityConfig{"orders": ordersConfig()}, Config{Entities: []string{"orders"}, Metrics: []Metric{m}}, nil); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestAttentionPreviewsWatchedViews(t *testing.T) {
	x := ordersEnv(t, Config{Entities: []string{"orders"}, Attention: []Watch{{Entity: "orders", View: "late", Columns: []string{"ref", "amount"}}}})
	dash := get(x.as(theAdmin), "/admin").Body.String()
	mustContain(t, dash, "Needs attention", `href="/admin/entities/orders?view=late"`, `href="/admin/entities/orders/b"`, `href="/admin/entities/orders/c"`)
	mustNotContain(t, dash, `href="/admin/entities/orders/a"`)
	_, err := x.db.Exec(`UPDATE orders SET status = 'paid'`)
	mustNoErr(t, err)
	dash = get(x.as(theAdmin), "/admin").Body.String()
	mustContain(t, dash, "Nothing needs attention.")
	mustNotContain(t, dash, `href="/admin/entities/orders?view=late"`)
	for name, w := range map[string]Watch{
		"unexposed":      {Entity: "ghosts", View: "late"},
		"no view":        {Entity: "orders"},
		"unknown view":   {Entity: "orders", View: "overdue"},
		"unknown column": {Entity: "orders", View: "late", Columns: []string{"nope"}},
		"negative rows":  {Entity: "orders", View: "late", Rows: -1},
		"too many rows":  {Entity: "orders", View: "late", Rows: 21},
	} {
		if _, _, err := trySetup(t, map[string]entity.EntityConfig{"orders": ordersConfig()}, Config{Entities: []string{"orders"}, Attention: []Watch{w}}, nil); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestDashboardNew(t *testing.T) {
	x := ordersEnv(t, Config{Entities: []string{"orders"}, DashboardNew: "orders"})
	pageHeader := func(body string) string {
		i := strings.Index(body, `class="fui-page-header"`)
		if i < 0 {
			t.Fatal("no page header")
		}
		return body[i : i+strings.Index(body[i:], "</header>")]
	}
	mustContain(t, pageHeader(get(x.as(theAdmin), "/admin").Body.String()), `href="/admin/entities/orders/create"`, "New Order")
	mustNotContain(t, pageHeader(get(ordersEnv(t, Config{Entities: []string{"orders"}}).as(theAdmin), "/admin").Body.String()), "/create")
	if _, _, err := trySetup(t, map[string]entity.EntityConfig{"orders": ordersConfig()}, Config{Entities: []string{"orders"}, DashboardNew: "nope"}, nil); err == nil {
		t.Error("DashboardNew accepted unexposed entity")
	}
}

func TestMetricsAreOneStrip(t *testing.T) {
	x := ordersEnv(t, Config{Entities: []string{"orders"}, Metrics: []Metric{
		{Label: testPhrase("Open orders"), Entity: "orders", Where: `status = "open"`},
		{Label: testPhrase("Late"), Entity: "orders", Where: `status = "late"`,
			Detail: &Metric{Label: testPhrase("owed"), Agg: "sum", Field: "amount", Where: `status = "late"`, Format: "money", Tone: ui.TrendDown}},
	}})
	mustContain(t, get(x.as(theAdmin), "/admin").Body.String(), `fui-stat-strip fui-stat-strip--2`, `fui-stat-card--plain`, `fui-stat-card__trend--down`)
	mustContain(t, get(x.as(theAdmin), "/admin/_metric/1").Body.String(), `fui-stat-card--plain`)
	seven := make([]Metric, 7)
	for i := range seven {
		seven[i] = Metric{Label: testPhrase("x"), Entity: "orders"}
	}
	for name, ms := range map[string][]Metric{
		"seven figures":  seven,
		"unknown tone":   {{Label: testPhrase("x"), Entity: "orders", Detail: &Metric{Label: testPhrase("y"), Tone: "sideways"}}},
		"top-level tone": {{Label: testPhrase("x"), Entity: "orders", Tone: ui.TrendUp}},
	} {
		if _, _, err := trySetup(t, map[string]entity.EntityConfig{"orders": ordersConfig()}, Config{Entities: []string{"orders"}, Metrics: ms}, nil); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestQueueTakesOneMetricSlot(t *testing.T) {
	if err := (&Battery{cfg: Config{Queue: &fakeQueue{}, Metrics: make([]Metric, maxFigures)}}).checkConfig(); err == nil || !strings.Contains(err.Error(), "at most 5") {
		t.Errorf("err = %v, want at most 5", err)
	}
}

func paletteEnv(t *testing.T, cfg Config) *env {
	cfg.Entities = []string{"posts"}
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, cfg, nil)
	x.insert("posts", map[string]any{"id": "p1", "title": "Quarterly report", "status": "draft"})
	x.insert("posts", map[string]any{"id": "p2", "title": "Launch notes", "status": "draft"})
	return x
}

func TestPaletteFindsPagesAndRecords(t *testing.T) {
	x := paletteEnv(t, Config{Commands: []ui.PaletteCommand{{Label: "Open docs", Href: "/docs"}}})
	body := post(x.as(theAdmin), "/admin/_palette", url.Values{"q": {"report"}}).Body.String()
	mustContain(t, body, "Quarterly report", "/admin/entities/posts/p1")
	mustNotContain(t, body, "Launch notes")
	all := post(x.as(theAdmin), "/admin/_palette", url.Values{"q": {""}}).Body.String()
	mustContain(t, all, "Dashboard", "/admin/entities/posts", "/admin/entities/posts/create", "/docs")
	mustNotContain(t, all, "Quarterly report")
}

func TestSearchPageListsMatches(t *testing.T) {
	x := paletteEnv(t, Config{})
	mustContain(t, get(x.as(theAdmin), "/admin/search?q=launch").Body.String(), "Launch notes", `href="/admin/entities/posts/p2"`)
	mustContain(t, get(x.as(theAdmin), "/admin/search?q=zzz").Body.String(), "fui-empty")
}

func TestPaletteRecordsNeedTheGate(t *testing.T) {
	x := paletteEnv(t, Config{})
	for _, c := range x.b.paletteCommands(handler.SetUser(context.Background(), aReader), "report") {
		if strings.Contains(c.Href, "/p1") {
			t.Fatal("SECURITY: paletteCommands listed a record for a caller the gate refuses")
		}
	}
}

func TestPaletteCapsTheQueryAndBody(t *testing.T) {
	x := paletteEnv(t, Config{})
	mustStatus(t, post(x.as(theAdmin), "/admin/_palette", url.Values{"q": {strings.Repeat("é", 5000)}}), http.StatusBadRequest)
	x.insert("posts", map[string]any{"id": "p3", "title": strings.Repeat("é", 200), "status": "draft"})
	cmds := x.b.paletteCommands(handler.SetUser(context.Background(), theAdmin), strings.Repeat("é", 200)+"zzz")
	if len(cmds) != 1 || !strings.HasSuffix(cmds[0].Href, "/p3") {
		t.Errorf("query not cut at 200 runes: %+v", cmds)
	}
}

func TestPaletteHidesRefusedPages(t *testing.T) {
	p := page("/secret", "Secret plans", says("x"))
	p.Access = func(context.Context) bool { return false }
	x := setup(t, nil, Config{Pages: []Page{p}}, nil)
	mustNotContain(t, post(x.as(theAdmin), "/admin/_palette", url.Values{"q": {"secret"}}).Body.String(), "Secret plans")
}

func TestOpsPostBodyIsCapped(t *testing.T) {
	r := newRBACEnv(t, Config{})
	if got := resultOf(t, post(r.as(theAdmin), "/admin/rbac/_grant", url.Values{"role": {"editor"}, "permission": {strings.Repeat("x", 2<<20)}})); got != "body-too-large" {
		t.Fatalf("result=%q, want body-too-large", got)
	}
	mustStatus(t, rpc(r.as(theAdmin), "/admin/rbac/_grant", map[string]any{"role": "editor", "permission": strings.Repeat("x", 2<<20)}), http.StatusRequestEntityTooLarge)
	if len(r.auditOps("access")) != 0 {
		t.Fatal("a refused body was audited")
	}
}

func TestPaletteAnswerIsCapped(t *testing.T) {
	var cmds []ui.PaletteCommand
	for i := range paletteCap + 5 {
		cmds = append(cmds, ui.PaletteCommand{Label: "zz command " + strconv.Itoa(i), Href: "/docs"})
	}
	if got := paletteEnv(t, Config{Commands: cmds}).b.paletteCommands(handler.SetUser(context.Background(), theAdmin), "zz"); len(got) != paletteCap {
		t.Errorf("got %d rows, want %d", len(got), paletteCap)
	}
}

func TestPaletteRecordSearchIsElevated(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": lockedPosts()}, Config{Entities: []string{"posts"}}, nil)
	x.insert("posts", map[string]any{"id": "p1", "title": "Locked report", "status": "draft"})
	mustContain(t, post(withPolicy(x.as(theAdmin)), "/admin/_palette", url.Values{"q": {"locked"}}).Body.String(), "/admin/entities/posts/p1")
}

func lockedPosts() entity.EntityConfig {
	c := postsConfig()
	c.Exposure = &entity.ExposureConfig{Access: entity.AccessControl{Read: "posts:read", Create: "posts:write", Update: "posts:write", Delete: "posts:write"}}
	return c
}

func trashedPosts() entity.EntityConfig {
	c := lockedPosts()
	c.Scope = &entity.ScopeConfig{SoftDelete: true}
	return c
}

func statefulPosts() entity.EntityConfig {
	c := lockedPosts()
	c.States = &entity.StatesConfig{Field: "status", Transitions: []entity.Transition{{Key: "publish", From: []string{"draft"}, To: "published"}}}
	return c
}

func orgDocs() entity.EntityConfig {
	return entity.EntityConfig{Table: "org_docs", Scope: &entity.ScopeConfig{MultiTenant: true}, Fields: []schema.Field{{Name: "title", Type: schema.String, Required: true}}}.WithTimestamps(false)
}

func withPolicy(h http.Handler) http.Handler {
	p := access.NewRolePolicy()
	_ = p.Grant("admin", "unrelated:thing")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := access.WithPolicy(r.Context(), p)
		h.ServeHTTP(w, r.WithContext(access.WithRoles(ctx, callerHeldRoles(ctx))))
	})
}

func (x *env) withGrant(user roleUser, perms ...access.Permission) http.Handler {
	p := access.NewRolePolicy()
	p.Register(perms...)
	mustNoErr(x.t, p.Grant("admin", perms...))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := access.WithRoles(access.WithPolicy(handler.SetUser(r.Context(), user), p), user.roles)
		x.h.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (x *env) postStatus(id string) string {
	x.t.Helper()
	var s string
	mustNoErr(x.t, x.db.QueryRow(`SELECT status FROM posts WHERE id = ?`, id).Scan(&s))
	return s
}

func jsonReq(method, path, body string) *http.Request {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	return req
}

func TestElevationStopsAtExposedEntities(t *testing.T) {
	notes := lockedPosts()
	notes.Table, notes.Exposure = "notes", &entity.ExposureConfig{Access: entity.AccessControl{Read: "notes:read"}}
	x := setup(t, map[string]entity.EntityConfig{"posts": lockedPosts(), "notes": notes}, Config{Entities: []string{"posts"}}, nil)
	p := access.NewRolePolicy()
	_ = p.Grant("admin", "unrelated:thing")
	ctx := x.b.elevate(access.WithRoles(access.WithPolicy(context.Background(), p), []string{"admin"}))
	for name, want := range map[string]bool{"posts": true, "notes": false} {
		ch, err := x.app.CrudHandler(name)
		mustNoErr(t, err)
		if ch.CanReadScoped(ctx) != want {
			t.Errorf("SECURITY: elevated read of %s != %v", name, want)
		}
	}
}

func TestEntitiesNoneExposedByDefault(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{}, nil)
	mustStatus(t, get(x.as(theAdmin), "/admin/entities/posts"), http.StatusNotFound)
	if serve(x.as(theAdmin), jsonReq(http.MethodPost, "/admin/api/posts", `{"title":"x"}`)).Code == http.StatusCreated {
		t.Fatal("SECURITY: admin API wrote unexposed entity")
	}
}

func TestEntitiesUnknownNameFailsBoot(t *testing.T) {
	if _, _, err := trySetup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{Entities: []string{"post"}}, nil); err == nil || !strings.Contains(err.Error(), `"post"`) {
		t.Fatalf("Init = %v", err)
	}
}

func TestEntitiesNeedTheUI(t *testing.T) {
	if _, _, err := trySetup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{Entities: []string{"posts"}}, func(_ *env, c *Config) { c.UI = nil }); err == nil || !strings.Contains(err.Error(), "Config.UI") {
		t.Fatalf("Init = %v", err)
	}
}

func TestEntitiesOnlyNamedAreExposed(t *testing.T) {
	h := setup(t, map[string]entity.EntityConfig{"posts": postsConfig(), "notes": notesConfig()}, Config{Entities: []string{"posts"}}, nil).as(theAdmin)
	mustStatus(t, get(h, "/admin/entities/notes"), http.StatusNotFound)
	mustStatus(t, get(h, "/admin/_count/notes"), http.StatusNotFound)
	mustNotContain(t, get(h, "/admin").Body.String(), "/admin/entities/notes")
}

func TestAllEntitiesSkipsCRUDOff(t *testing.T) {
	off, no := notesConfig(), false
	off.Exposure = &entity.ExposureConfig{CRUD: &no}
	h := setup(t, map[string]entity.EntityConfig{"posts": postsConfig(), "notes": off}, Config{AllEntities: true}, nil).as(theAdmin)
	mustStatus(t, get(h, "/admin/entities/posts"), http.StatusOK)
	mustStatus(t, get(h, "/admin/entities/notes"), http.StatusNotFound)
}

func TestRawTableNotServed(t *testing.T) {
	addRaw := func(x *env, _ *Config) {
		x.app.Table(migrate.Table{Name: "claims", Columns: []migrate.Column{
			{Name: "room", Type: schema.UUID, RawType: "UUID", PrimaryKey: true},
			{Name: "slot", Type: schema.String, PrimaryKey: true},
			{Name: "label", Type: schema.String},
		}})
	}
	h := setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{AllEntities: true}, addRaw).as(theAdmin)
	mustStatus(t, get(h, "/admin/entities/posts"), http.StatusOK)
	mustStatus(t, get(h, "/admin/entities/claims"), http.StatusNotFound)
	if _, _, err := trySetup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{Entities: []string{"posts", "claims"}}, addRaw); err == nil || !strings.Contains(err.Error(), "more than one spelling") {
		t.Errorf("UUID raw table = %v", err)
	}
}

func TestEntityListEscapesValues(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{Entities: []string{"posts"}}, nil)
	x.insert("posts", map[string]any{"id": "p1", "title": "<script>alert(1)</script>", "status": "draft"})
	x.insert("posts", map[string]any{"id": "p2", "title": "Second", "status": "published"})
	body := get(x.as(theAdmin), "/admin/entities/posts").Body.String()
	mustNotContain(t, body, "<script>alert(1)</script>")
	mustContain(t, body, "&lt;script&gt;", "Second")
}

func TestEntityElevationLiftsAccess(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": lockedPosts()}, Config{Entities: []string{"posts"}}, nil)
	x.insert("posts", map[string]any{"id": "p1", "title": "Locked one", "status": "draft"})
	h := withPolicy(x.as(theAdmin))
	mustStatus(t, get(h, "/posts"), http.StatusForbidden)
	for _, p := range []string{"/admin/entities/posts", "/admin/entities/posts/p1", "/admin/_count/posts"} {
		if body := get(h, p).Body.String(); !strings.Contains(body, "Locked one") && !strings.Contains(body, ">1<") {
			t.Errorf("admin cannot read %s", p)
		}
	}
	mustStatus(t, serve(h, jsonReq(http.MethodPost, "/admin/api/posts", `{"title":"Made here","status":"draft"}`)), http.StatusCreated)
	mustStatus(t, serve(h, jsonReq(http.MethodPatch, "/admin/api/posts/p1", `{"title":"Renamed"}`)), http.StatusOK)
	if len(x.auditOps("posts")) != 2 {
		t.Fatalf("audit ops = %v", x.auditOps("posts"))
	}
	mustStatus(t, serve(withPolicy(x.as(aReader)), jsonReq(http.MethodDelete, "/admin/api/posts/p1", "")), http.StatusForbidden)
}

func TestEntityElevationKeepsTenantScope(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"org_docs": orgDocs()}, Config{Entities: []string{"org_docs"}}, nil)
	x.insert("org_docs", map[string]any{"id": "da", "title": "doc for tenant-a", "tenant_id": "tenant-a"})
	x.insert("org_docs", map[string]any{"id": "db", "title": "doc for tenant-b", "tenant_id": "tenant-b"})
	a := asTenant(x.h, theAdmin, "tenant-a")
	list := get(a, "/admin/entities/org_docs").Body.String()
	mustContain(t, list, "doc for tenant-a")
	mustNotContain(t, list, "doc for tenant-b")
	mustNotContain(t, get(a, "/admin/entities/org_docs/db").Body.String(), "doc for tenant-b")
	if serve(a, jsonReq(http.MethodPatch, "/admin/api/org_docs/db", `{"title":"hijacked"}`)).Code == http.StatusOK {
		t.Error("SECURITY: updated other tenant's row")
	}
	mustContain(t, get(a, "/admin/_count/org_docs").Body.String(), ">1<")
	mustNotContain(t, get(x.as(theAdmin), "/admin/entities/org_docs").Body.String(), "doc for tenant")
}

func TestEntityRecordTitleInCrumbs(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{Entities: []string{"posts"}}, nil)
	x.insert("posts", map[string]any{"id": "p1", "title": "Hello world", "status": "draft"})
	mustContain(t, get(x.as(theAdmin), "/admin/entities/posts/p1").Body.String(), "<title>Hello world", `aria-current="page"`, "Hello world")
	mustNotContain(t, get(x.as(theAdmin), "/admin/entities/posts/missing").Body.String(), "Hello world")
}

func TestEntityCountReadsAndFormats(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig().WithTimestamps(true)}, Config{Entities: []string{"posts"}}, nil)
	for _, id := range []string{"p1", "p2", "p3"} {
		x.insert("posts", map[string]any{"id": id, "title": id, "status": "draft"})
	}
	body := mustStatus(t, get(x.as(theAdmin), "/admin/_count/posts"), http.StatusOK)
	mustContain(t, body, ">3<", `href="/admin/entities/posts"`)
	mustNotContain(t, body, "Updated")
	mustContain(t, get(x.as(theAdmin), "/admin").Body.String(), `data-cui-poll-src="/admin/_count/posts"`, `href="/admin/entities/posts/create"`)
	x.insert("posts", map[string]any{"id": "p4", "title": "p4", "status": "draft", "updated_at": time.Now().UTC().Add(-2*time.Hour - time.Minute).Format("2006-01-02 15:04:05")})
	mustContain(t, get(x.as(theAdmin), "/admin/_count/posts").Body.String(), "Updated 2h ago")
	ctx := context.Background()
	if countText(ctx, 12345, true) != "10,000+" || countText(ctx, 9999, true) != "9,999" || countText(i18n.WithContext(ctx, i18n.Locale{Tag: "fr"}), 9999, true) != "9\u202f999" || countText(ctx, 3, false) != "—" {
		t.Error("countText formatting mismatch")
	}
}

func TestCountFallsBackToBoundedRead(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig().WithTimestamps(true)}, Config{Entities: []string{"posts"}}, nil)
	for _, id := range []string{"p1", "p2", "p3"} {
		x.insert("posts", map[string]any{"id": id, "title": id, "status": "draft"})
	}
	prev := countDeadline
	countDeadline = 0
	t.Cleanup(func() { countDeadline = prev })
	mustContain(t, get(x.as(theAdmin), "/admin/_count/posts").Body.String(), ">3<")
}

func TestCountTextStopsBeingExactAtManyRows(t *testing.T) {
	if got := countText(context.Background(), manyRows, true); got != "10,000+" {
		t.Errorf("countText(%d) = %q", manyRows, got)
	}
}

func TestEntityScreensOpenAsDrawers(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{Entities: []string{"posts"}}, nil)
	posts, err := x.app.Registry.Get("posts")
	mustNoErr(t, err)
	list := x.b.entityBase(posts)
	want := map[string]bool{list + "/create": false, list + "/:id": false}
	for _, r := range x.site.Routes() {
		if _, ok := want[r.Path]; !ok {
			if r.Path == list && r.Intercept != nil {
				t.Errorf("list intercepts: %+v", r.Intercept)
			}
			continue
		}
		if r.Intercept == nil || r.Intercept.From != list || r.Intercept.As != appui.ScreenDrawer {
			t.Errorf("%s bad intercept: %+v", r.Path, r.Intercept)
		}
		want[r.Path] = true
	}
	for p, seen := range want {
		if !seen {
			t.Errorf("no screen at %s", p)
		}
	}
}

func TestRecordDrawerSteps(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{Entities: []string{"posts"}}, nil)
	for _, p := range [][2]string{{"p1", "Alpha"}, {"p2", "Bravo"}, {"p3", "Charlie"}} {
		x.insert("posts", map[string]any{"id": p[0], "title": p[1], "status": "draft"})
	}
	posts, err := x.app.Registry.Get("posts")
	mustNoErr(t, err)
	list := x.b.entityBase(posts)
	req := httptest.NewRequest(http.MethodGet, list+"/p2", nil)
	req.Header.Set("X-Gofastr-Navigate", "1")
	req.Header.Set("X-Gofastr-Intercept", "1")
	req.Header.Set("X-Gofastr-From", list+"?sort=title&dir=desc")
	body := serve(x.as(theAdmin), req).Body.String()
	for label, want := range map[string]string{"Previous": list + "/p3", "Next": list + "/p1"} {
		mustContain(t, regexp.MustCompile(`<a[^>]*aria-label="`+label+` record"[^>]*>`).FindString(body), `href="`+want+`"`, "data-cui-intercept-swap")
	}
}

func commentsConfig() entity.EntityConfig {
	return entity.EntityConfig{
		Table: "comments",
		Fields: []schema.Field{
			{Name: "body", Type: schema.String, Required: true},
			{Name: "post_id", Type: schema.Relation, To: "posts"},
		},
		Relations: []entity.Relation{entity.BelongsTo("post", "posts", "post_id")},
	}.WithTimestamps(false)
}

func TestCreateOpensOverRelatedRecord(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig(), "comments": commentsConfig()}, Config{Entities: []string{"posts", "comments"}}, nil)
	also := map[string][]string{}
	for _, r := range x.site.Routes() {
		if r.Intercept != nil {
			also[r.Path] = r.Intercept.AlsoFrom
		}
	}
	if !slices.Equal(also["/admin/entities/comments/create"], []string{"/admin/entities/posts/:id"}) || len(also["/admin/entities/posts/create"]) != 0 {
		t.Errorf("create intercept mismatch: %v", also)
	}
}

func TestRelatedRecordStacksAsDrawer(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig(), "comments": commentsConfig()}, Config{Entities: []string{"posts", "comments"}}, nil)
	x.insert("posts", map[string]any{"id": "p1", "title": "Alpha", "status": "draft"})
	x.insert("comments", map[string]any{"id": "c1", "body": "First", "post_id": "p1"})
	drawer := func(path, from string) bool {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("X-Gofastr-Navigate", "1")
		req.Header.Set("X-Gofastr-Intercept", "1")
		req.Header.Set("X-Gofastr-From", from)
		return strings.Contains(serve(x.as(theAdmin), req).Body.String(), `data-cui-comp="ui-drawer-bar"`)
	}
	if !drawer("/admin/entities/posts/p1", "/admin/entities/comments/c1") || !drawer("/admin/entities/comments/c1", "/admin/entities/posts/p1") || drawer("/admin/entities/posts/p1", "/admin/") {
		t.Error("related record drawer stacking mismatch")
	}
}

func TestHasManyIsNoParentOrRelatedList(t *testing.T) {
	posts := postsConfig()
	posts.Relations = []entity.Relation{entity.HasMany("comments", "comments", "post_id")}
	comments := commentsConfig()
	comments.Relations = nil
	x := setup(t, map[string]entity.EntityConfig{"posts": posts, "comments": comments}, Config{Entities: []string{"posts", "comments"}}, nil)
	x.insert("posts", map[string]any{"id": "p1", "title": "Alpha", "status": "draft"})
	x.insert("comments", map[string]any{"id": "c1", "body": "First words", "post_id": "p1"})
	mustNotContain(t, get(x.as(theAdmin), "/admin/entities/comments/c1?tab=related").Body.String(), i18nui.EntitySlotFailedBody.English(), "?tab=related")
	mustContain(t, get(x.as(theAdmin), "/admin/entities/posts/p1?tab=related").Body.String(), `id="eui-related-comments"`, "First words")
	also := map[string][]string{}
	for _, r := range x.site.Routes() {
		if r.Intercept != nil {
			also[r.Path] = r.Intercept.AlsoFrom
		}
	}
	for path, want := range map[string][]string{
		"/admin/entities/posts/create": nil, "/admin/entities/comments/create": {"/admin/entities/posts/:id"},
		"/admin/entities/posts/:id": {"/admin/entities/comments/:id"}, "/admin/entities/comments/:id": {"/admin/entities/posts/:id"},
	} {
		if !slices.Equal(also[path], want) {
			t.Errorf("%s opens over %v, want %v", path, also[path], want)
		}
	}
}

func TestAdminTrashRestoresAndPurges(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": trashedPosts()}, Config{Entities: []string{"posts"}}, nil)
	x.insert("posts", map[string]any{"id": "p1", "title": "Binned one", "status": "draft", "deleted_at": "2026-01-01T00:00:00Z"})
	x.insert("posts", map[string]any{"id": "p2", "title": "Binned two", "status": "draft", "deleted_at": "2026-01-01T00:00:00Z"})
	h := withPolicy(x.as(theAdmin))
	mustContain(t, get(h, "/admin/entities/posts?view=deleted").Body.String(), "Binned one")
	mustStatus(t, serve(withPolicy(x.as(aReader)), jsonReq(http.MethodPost, "/admin/api/posts/p1/_restore", `{}`)), http.StatusForbidden)
	mustStatus(t, serve(h, jsonReq(http.MethodPost, "/admin/api/posts/p1/_restore", `{}`)), http.StatusOK)
	body := get(h, "/admin/entities/posts").Body.String()
	mustContain(t, body, "Binned one")
	if !regexp.MustCompile(`>All<span [^>]*class="fui-tab-nav__badge"[^>]*>1</span>`).MatchString(body) || !regexp.MustCompile(`>Deleted<span [^>]*class="fui-tab-nav__badge"[^>]*>1</span>`).MatchString(body) {
		t.Fatal("view tabs missing counts")
	}
	mustStatus(t, serve(h, jsonReq(http.MethodPost, "/admin/api/posts/p2/_purge", `{}`)), http.StatusOK)
	var n int
	mustNoErr(t, x.db.QueryRow(`SELECT COUNT(*) FROM posts WHERE id = 'p2'`).Scan(&n))
	if n != 0 {
		t.Fatal("purged row still stored")
	}
}

func TestAdminOverrideNeedsCapability(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": statefulPosts()}, Config{Entities: []string{"posts"}}, nil)
	x.insert("posts", map[string]any{"id": "p1", "title": "Stuck one", "status": "published"})
	body := `{"state":"draft","reason":"published by mistake"}`
	plain := withPolicy(x.as(theAdmin))
	mustNotContain(t, get(plain, "/admin/entities/posts/p1").Body.String(), "published by mistake", "-override")
	msg := mustStatus(t, serve(plain, jsonReq(http.MethodPost, "/admin/api/posts/p1/_override", body)), http.StatusForbidden)
	if strings.Contains(msg, "{entity}") || x.postStatus("p1") != "published" {
		t.Fatalf("refusal/status mismatch: %s / %s", msg, x.postStatus("p1"))
	}
	granted := x.withGrant(theAdmin, "posts:override_state")
	mustContain(t, get(granted, "/admin/entities/posts/p1").Body.String(), "-override")
	mustStatus(t, serve(granted, jsonReq(http.MethodPost, "/admin/api/posts/p1/_override", body)), http.StatusOK)
	if x.postStatus("p1") != "draft" || !slices.Equal(x.auditOps("posts"), []string{"state_override"}) {
		t.Fatalf("status=%q ops=%v", x.postStatus("p1"), x.auditOps("posts"))
	}
}

func TestAdminToolsMountTogether(t *testing.T) {
	c := statefulPosts()
	c.Scope = &entity.ScopeConfig{SoftDelete: true}
	h := setup(t, map[string]entity.EntityConfig{"posts": c}, Config{Entities: []string{"posts"}, SavedViews: true}, nil).as(theAdmin)
	rr := post(h, "/admin/api/posts/_views", url.Values{"name": {"Drafts"}, "filter": {`status = "draft"`}, "back": {"/admin/entities/posts"}})
	mustStatus(t, rr, http.StatusSeeOther)
	saved, err := url.Parse(rr.Header().Get("Location"))
	mustNoErr(t, err)
	mustStatus(t, post(h, "/admin/api/posts/_views/_delete?id="+url.QueryEscape(saved.Query().Get("saved")), url.Values{"back": {"/admin/entities/posts"}}), http.StatusSeeOther)
	mustNotContain(t, get(h, "/admin/entities/posts").Body.String(), "Drafts")
}

func TestAdminSavedViewsPerAdmin(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{Entities: []string{"posts"}, SavedViews: true}, nil)
	x.insert("posts", map[string]any{"id": "p1", "title": "Draft one", "status": "draft"})
	x.insert("posts", map[string]any{"id": "p2", "title": "Live one", "status": "published"})
	h := x.as(theAdmin)
	rr := post(h, "/admin/api/posts/_views", url.Values{"name": {"Drafts only"}, "filter": {`status = "draft"`}, "back": {"/admin/entities/posts"}})
	mustStatus(t, rr, http.StatusSeeOther)
	loc := rr.Header().Get("Location")
	if !strings.HasPrefix(loc, "/admin/entities/posts?") || !strings.Contains(loc, "saved=") {
		t.Fatalf("loc = %q", loc)
	}
	page := get(h, loc).Body.String()
	mustContain(t, page, "Drafts only", "Draft one")
	mustNotContain(t, page, "Live one")
	other := get(x.as(roleUser{id: "admin-2", roles: []string{"admin"}}), loc).Body.String()
	mustNotContain(t, other, "Drafts only")
	mustContain(t, other, "Live one")
	if vs, err := x.b.SavedViews().List(context.Background(), "posts"); err == nil && len(vs) != 0 {
		t.Fatal("SECURITY: store listed views without user")
	}
}

func TestAdminSavesAViewOfALockedEntity(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": lockedPosts()}, Config{Entities: []string{"posts"}, SavedViews: true}, nil)
	mustStatus(t, post(withPolicy(x.as(theAdmin)), "/admin/api/posts/_views", url.Values{"name": {"Drafts only"}, "filter": {`status = "draft"`}, "back": {"/admin/entities/posts"}}), http.StatusSeeOther)
}

func enrollmentsEnv(t *testing.T) *env {
	t.Helper()
	x := setup(t, map[string]entity.EntityConfig{"enrollments": entity.EntityConfig{
		Table: "enrollments", PrimaryKey: []string{"student_id", "course_id"}, SearchFields: []string{"grade"},
		Fields: []schema.Field{{Name: "student_id", Type: schema.String, Required: true}, {Name: "course_id", Type: schema.String, Required: true}, {Name: "grade", Type: schema.String}},
	}.WithTimestamps(false)}, Config{Entities: []string{"enrollments"}}, nil)
	x.insert("enrollments", map[string]any{"student_id": "s1", "course_id": "c1", "grade": "Alpha"})
	x.insert("enrollments", map[string]any{"student_id": "a/b", "course_id": "c1", "grade": "Gamma"})
	return x
}

func (x *env) grade(student, course string) string {
	x.t.Helper()
	var g string
	if err := x.db.QueryRow(`SELECT grade FROM enrollments WHERE student_id = ? AND course_id = ?`, student, course).Scan(&g); err != nil {
		return "<" + err.Error() + ">"
	}
	return g
}

func TestCompositeRecordScreen(t *testing.T) {
	h := enrollmentsEnv(t).as(theAdmin)
	mustContain(t, mustStatus(t, get(h, "/admin/entities/enrollments/s1/c1"), http.StatusOK), "Alpha")
	mustContain(t, mustStatus(t, get(h, "/admin/entities/enrollments/a%2Fb/c1"), http.StatusOK), "Gamma")
	mustStatus(t, get(h, "/admin/entities/enrollments/s1"), http.StatusNotFound)
	mustStatus(t, get(h, "/admin/entities/enrollments/a/b/c1"), http.StatusNotFound)
}

func TestAdminMissingRecord404(t *testing.T) {
	h := enrollmentsEnv(t).as(theAdmin)
	mustContain(t, mustStatus(t, get(h, "/admin/entities/enrollments/s9/c9"), http.StatusNotFound), `aria-label="Not found"`)
	req := httptest.NewRequest(http.MethodGet, "/admin/entities/enrollments/s9/c9", nil)
	req.Header.Set("X-Gofastr-Navigate", "1")
	mustStatus(t, serve(h, req), http.StatusNotFound)
}

func TestCompositeCrumbNamesSlashKey(t *testing.T) {
	mustContain(t, get(enrollmentsEnv(t).as(theAdmin), "/admin/entities/enrollments/a%2Fb/c1").Body.String(), `aria-current="page" class="fui-breadcrumbs__link">a/b</span>`)
}

func TestCompositeAdminWrites(t *testing.T) {
	x := enrollmentsEnv(t)
	mustStatus(t, serve(x.as(theAdmin), jsonReq(http.MethodPatch, "/admin/api/enrollments/a%2Fb/c1", `{"grade":"Delta"}`)), http.StatusOK)
	if x.grade("a/b", "c1") != "Delta" || x.grade("s1", "c1") != "Alpha" {
		t.Fatalf("grades = %q / %q", x.grade("a/b", "c1"), x.grade("s1", "c1"))
	}
	if rr := serve(x.as(theAdmin), jsonReq(http.MethodDelete, "/admin/api/enrollments/s1/c1", "")); rr.Code/100 != 2 || !strings.HasPrefix(x.grade("s1", "c1"), "<") {
		t.Fatalf("delete failed: %d %q", rr.Code, x.grade("s1", "c1"))
	}
}

func TestCompositeSavedViewsMount(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"enrollments": entity.EntityConfig{
		Table: "enrollments", PrimaryKey: []string{"student_id", "course_id"}, Scope: &entity.ScopeConfig{SoftDelete: true},
		Fields: []schema.Field{{Name: "student_id", Type: schema.String, Required: true}, {Name: "course_id", Type: schema.String, Required: true}, {Name: "grade", Type: schema.String}},
	}.WithTimestamps(false)}, Config{Entities: []string{"enrollments"}, SavedViews: true}, nil)
	x.insert("enrollments", map[string]any{"student_id": "s1", "course_id": "c1", "grade": "Alpha"})
	h := x.as(theAdmin)
	rr := post(h, "/admin/api/enrollments/_views", url.Values{"name": {"Alphas"}, "filter": {`grade = "Alpha"`}, "back": {"/admin/entities/enrollments"}})
	mustStatus(t, rr, http.StatusSeeOther)
	saved, err := url.Parse(rr.Header().Get("Location"))
	mustNoErr(t, err)
	mustStatus(t, post(h, "/admin/api/enrollments/_views/_delete?id="+url.QueryEscape(saved.Query().Get("saved")), url.Values{"back": {"/admin/entities/enrollments"}}), http.StatusSeeOther)
	mustNotContain(t, get(h, "/admin/entities/enrollments").Body.String(), "Alphas")
	if rr := serve(h, jsonReq(http.MethodDelete, "/admin/api/enrollments/s1/c1", "")); rr.Code/100 != 2 {
		t.Fatalf("delete = %d", rr.Code)
	}
	mustStatus(t, serve(h, jsonReq(http.MethodPost, "/admin/api/enrollments/s1/c1/_restore", `{}`)), http.StatusOK)
}

func TestCompositeRecordHref(t *testing.T) {
	x := enrollmentsEnv(t)
	x.insert("enrollments", map[string]any{"student_id": "a b", "course_id": "c1", "grade": "Epsilon"})
	e, _ := x.b.exposedNamed("enrollments")
	if got := x.b.recordHref(e, entity.JoinKey([]string{"a b", "c1"})); got != "/admin/entities/enrollments/a%20b/c1" {
		t.Errorf("recordHref = %q", got)
	}
	for _, bad := range []string{"s1", "a%2520b/c1/x", "%61/c1"} {
		if got := x.b.recordHref(e, bad); got != "" {
			t.Errorf("recordHref(%q) = %q", bad, got)
		}
	}
	body := post(x.as(theAdmin), "/admin/_palette", url.Values{"q": {"Epsilon"}}).Body.String()
	mustContain(t, body, "/admin/entities/enrollments/a%20b/c1")
	mustNotContain(t, body, "%2520")
	mustContain(t, mustStatus(t, get(x.as(theAdmin), "/admin/entities/enrollments/a%20b/c1"), http.StatusOK), "Epsilon")
}

func TestAdminListsEntityWithNoFields(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"tags": {Table: "tags"}}, Config{Entities: []string{"tags"}}, nil)
	for _, id := range []string{"tag-1", "tag-2"} {
		_, err := x.db.Exec(`INSERT INTO tags (id) VALUES (?)`, id)
		mustNoErr(t, err)
	}
	mustContain(t, mustStatus(t, get(x.as(theAdmin), "/admin/entities/tags"), http.StatusOK), `href="/admin/entities/tags/tag-1"`, `href="/admin/entities/tags/tag-2"`)
}

func TestAdminListRejectsRowCountChange(t *testing.T) {
	for _, change := range []string{"drop", "append"} {
		t.Run(change, func(t *testing.T) {
			x, h := parityEnv(t)
			calls := 0
			x.app.HookRegistry("cases").RegisterHook(hook.AfterList, func(_ context.Context, data any) error {
				calls++
				p := data.(*hook.ListPayload)
				if change == "append" {
					p.Results = append(p.Results, p.Results[0])
				} else {
					p.Results = nil
				}
				return nil
			})
			body := serve(h, preq(http.MethodGet, "/admin/entities/cases", "")).Body.String()
			if calls == 0 || !strings.Contains(body, "See server logs.") {
				t.Fatalf("accepted %s (calls=%d)", change, calls)
			}
		})
	}
}

func TestRelatedThroughCompositeForeignKey(t *testing.T) {
	orders := entity.Define("orders", entity.EntityConfig{PrimaryKey: []string{"store", "no"}, Fields: []schema.Field{{Name: "store", Type: schema.String, Required: true}, {Name: "no", Type: schema.Int, Required: true}}})
	lines := entity.Define("lines", entity.EntityConfig{Fields: []schema.Field{{Name: "order_store", Type: schema.String}, {Name: "order_no", Type: schema.Int}}, Relations: []entity.Relation{entity.BelongsTo("order", "orders", "order_store", "order_no")}})
	b := &Battery{ents: []*entity.Entity{orders, lines}}
	if !slices.Equal(b.relatedTo(orders), []string{"lines"}) || !slices.Equal(b.parentRecords(lines), []string{"/entities/orders/:store/:no"}) {
		t.Error("composite FK relation mismatch")
	}
}

func TestMixedCaseAuditTable(t *testing.T) {
	run := func(t *testing.T, db *sql.DB) {
		ctx := context.Background()
		mustNoErr(t, framework.EnsureAuditTable(db, "AuditLog"))
		mustNoErr(t, framework.AppendAuditEvent(ctx, db, "AuditLog", "notes", "create", "n1", "u1", nil))
		b := New(Config{AuditTable: "AuditLog"})
		b.db = db
		if n, err := b.countAuditWhere(ctx, auditFilter{}); err != nil || n != 1 {
			t.Fatalf("count = %d %v", n, err)
		}
		if rows, err := b.queryAudit(ctx, 10); err != nil || len(rows) != 1 {
			t.Fatalf("rows = %d %v", len(rows), err)
		}
	}
	t.Run("sqlite", func(t *testing.T) { run(t, newDB(t)) })
	t.Run("postgres", func(t *testing.T) { run(t, pgtest.DB(t)) })
}

func TestUndecodablePairWarns(t *testing.T) {
	const w = "Filter not applied"
	x := auditFilterEnv(t)
	seedAuditDays(x, time.Now().UTC())
	for _, p := range []string{"/admin/audit?entity=posts%ZZ", "/admin/audit?actor=u1%ZZ", "/admin/audit?op=create%ZZ", "/admin/audit?from=2026-01-01%ZZ", "/admin/audit?ent%ZZity=posts"} {
		mustContain(t, get(x.as(theAdmin), p).Body.String(), w)
	}
	mustNotContain(t, get(x.as(theAdmin), "/admin/audit?entity=posts&limit=5%ZZ").Body.String(), w)
	qh := queueEnv(t, &fakeQueue{}).as(theAdmin)
	mustContain(t, get(qh, "/admin/queue?status=failed%ZZ").Body.String(), w)
	mustNotContain(t, get(qh, "/admin/queue?status=failed").Body.String(), w)
	mustContain(t, get(paletteEnv(t, Config{}).as(theAdmin), "/admin/search?q=launch%ZZ").Body.String(), w)
}

func TestAdminRelationCellLinksExposedRecord(t *testing.T) {
	ents := map[string]entity.EntityConfig{
		"authors": entity.EntityConfig{Table: "authors", Fields: []schema.Field{{Name: "name", Type: schema.String}}, Exposure: &entity.ExposureConfig{Public: true}}.WithTimestamps(false),
		"posts":   entity.EntityConfig{Table: "posts", Fields: []schema.Field{{Name: "title", Type: schema.String}, {Name: "author_id", Type: schema.Relation, To: "authors"}}}.WithTimestamps(false),
	}
	for _, tc := range []struct {
		exposed []string
		link    bool
	}{{[]string{"posts", "authors"}, true}, {[]string{"posts"}, false}} {
		x := setup(t, ents, Config{Entities: tc.exposed}, nil)
		x.insert("authors", map[string]any{"id": "a1", "name": "Ada Writer"})
		x.insert("posts", map[string]any{"id": "p1", "title": "Hello", "author_id": "a1"})
		body := get(withPolicy(x.as(theAdmin)), "/admin/entities/posts").Body.String()
		mustContain(t, body, "Ada Writer")
		if strings.Contains(body, `href="/admin/entities/authors/a1"`) != tc.link {
			t.Errorf("exposed %v link mismatch", tc.exposed)
		}
	}
}

func TestCatalogHidesAdminWidgets(t *testing.T) {
	setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{}, nil)
	names := func(user any, page string) []string {
		req := httptest.NewRequest(http.MethodGet, "/__gofastr/widgets?page="+page, nil)
		if user != nil {
			req = req.WithContext(handler.SetUser(req.Context(), user))
		}
		rec := httptest.NewRecorder()
		widget.ServeWidgetList(rec, req)
		var list []struct {
			Cfg struct {
				Name string `json:"name"`
			} `json:"cfg"`
		}
		mustNoErr(t, json.Unmarshal(rec.Body.Bytes(), &list))
		out := make([]string, 0, len(list))
		for _, w := range list {
			out = append(out, w.Cfg.Name)
		}
		return out
	}
	adminOnly := map[string]bool{}
	for _, n := range names(theAdmin, "/admin") {
		adminOnly[n] = true
	}
	for _, n := range names(theAdmin, "/elsewhere") {
		delete(adminOnly, n)
	}
	if len(adminOnly) < 3 {
		t.Fatalf("adminOnly = %v", adminOnly)
	}
	for _, user := range []any{aReader, nil} {
		for _, n := range names(user, "/admin") {
			if adminOnly[n] {
				t.Errorf("catalog for %v lists admin widget %s", user, n)
			}
		}
	}
}

func TestRelatedTabSkipsAKeyNoListCanFilterOn(t *testing.T) {
	prev := owner.GetExtractor()
	owner.SetExtractor(func(context.Context) (any, bool) { return theAdmin.id, true })
	t.Cleanup(func() { owner.SetExtractor(prev) })
	title := schema.Field{Name: "title", Type: schema.String}
	assignee := schema.Field{Name: "assignee_id", Type: schema.Relation, To: "users"}
	author := entity.BelongsTo("user", "users", "user_id")
	for name, tc := range map[string]struct {
		notes  entity.EntityConfig
		listed bool
	}{
		"owner column":           {entity.EntityConfig{Fields: []schema.Field{title}, Scope: &entity.ScopeConfig{OwnerField: "user_id"}, Relations: []entity.Relation{author}}, false},
		"hidden relation field":  {entity.EntityConfig{Fields: []schema.Field{title, {Name: "user_id", Type: schema.Relation, To: "users", Hidden: true}}}, false},
		"NoQuery relation field": {entity.EntityConfig{Fields: []schema.Field{title, {Name: "user_id", Type: schema.Relation, To: "users", NoQuery: true}}}, false},
		"owner + visible key":    {entity.EntityConfig{Fields: []schema.Field{title, assignee}, Scope: &entity.ScopeConfig{OwnerField: "user_id"}, Relations: []entity.Relation{author}}, true},
	} {
		t.Run(name, func(t *testing.T) {
			tc.notes.Table = "notes"
			users := entity.EntityConfig{Table: "users", Fields: []schema.Field{{Name: "name", Type: schema.String}}}.WithTimestamps(false)
			x := setup(t, map[string]entity.EntityConfig{"users": users, "notes": tc.notes.WithTimestamps(false)}, Config{Entities: []string{"users", "notes"}}, nil)
			for _, id := range []string{"u1", theAdmin.id} {
				x.insert("users", map[string]any{"id": id, "name": "User " + id})
			}
			note := map[string]any{"id": "n1", "title": "Water the plants", "user_id": theAdmin.id}
			if tc.listed {
				note["assignee_id"] = "u1"
			}
			x.insert("notes", note)
			body := get(x.as(theAdmin), "/admin/entities/users/u1?tab=related").Body.String()
			mustContain(t, body, "User u1")
			mustNotContain(t, body, i18nui.EntitySlotFailedBody.English())
			if strings.Contains(body, "?tab=related") != tc.listed || strings.Contains(body, "Water the plants") != tc.listed {
				t.Errorf("listed mismatch for %s", name)
			}
		})
	}
}

var undoAttr = regexp.MustCompile(`data-cui-rpc-method="DELETE"[^>]*data-cui-rpc-success-action="([^"]*)"|data-cui-rpc-success-action="([^"]*)"[^>]*data-cui-rpc-method="DELETE"`)

func TestAdminDeleteOffersUndo(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": trashedPosts()}, Config{Entities: []string{"posts"}}, nil)
	x.insert("posts", map[string]any{"id": "p1", "title": "Keep me", "status": "draft"})
	h := withPolicy(x.as(theAdmin))
	for _, path := range []string{"/admin/entities/posts", "/admin/entities/posts/p1"} {
		m := undoAttr.FindStringSubmatch(get(h, path).Body.String())
		if m == nil {
			t.Fatalf("%s missing Undo", path)
		}
		var a struct {
			Label string            `json:"label"`
			Attrs map[string]string `json:"attrs"`
		}
		mustNoErr(t, json.Unmarshal([]byte(html.UnescapeString(m[1]+m[2])), &a))
		if a.Label != "Undo" || a.Attrs["data-cui-rpc"] != "/admin/api/posts/p1/_restore" {
			t.Fatalf("%s Undo = %+v", path, a)
		}
	}
	if rr := serve(h, jsonReq(http.MethodDelete, "/admin/api/posts/p1", "")); rr.Code/100 != 2 {
		t.Fatalf("delete = %d", rr.Code)
	}
	mustNotContain(t, get(h, "/admin/entities/posts").Body.String(), "Keep me")
	mustStatus(t, serve(h, jsonReq(http.MethodPost, "/admin/api/posts/p1/_restore", `{}`)), http.StatusOK)
	mustContain(t, get(h, "/admin/entities/posts").Body.String(), "Keep me")
}

func TestAdminBulkDeleteOffersUndo(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": trashedPosts()}, Config{Entities: []string{"posts"}}, nil)
	x.insert("posts", map[string]any{"id": "p1", "title": "Keep me", "status": "draft"})
	x.insert("posts", map[string]any{"id": "p2", "title": "Me too", "status": "draft"})
	h := withPolicy(x.as(theAdmin))
	mustContain(t, get(h, "/admin/entities/posts").Body.String(), `name="undo" type="hidden" value="1"`, `name="back" type="hidden" value="/admin/entities/posts"`)
	rr := serve(h, jsonReq(http.MethodPost, "/admin/api/posts/_bulk", `{"action":"delete","scope":"selected","ids":["p1","p2"],"undo":"1","back":"/admin/entities/posts"}`))
	mustStatus(t, rr, http.StatusOK)
	var toasts []struct {
		Action struct {
			Label string            `json:"label"`
			Attrs map[string]string `json:"attrs"`
		} `json:"action"`
	}
	if err := json.Unmarshal([]byte(rr.Header().Get("X-Gofastr-Toast")), &toasts); err != nil || len(toasts) != 1 {
		t.Fatalf("toast = %q (%v)", rr.Header().Get("X-Gofastr-Toast"), err)
	}
	undo := toasts[0].Action
	if undo.Label != "Undo" || undo.Attrs["data-cui-rpc"] != "/admin/api/posts/_bulk" || undo.Attrs["data-cui-rpc-navigate"] != "/admin/entities/posts" {
		t.Fatalf("Undo = %+v", undo)
	}
	mustNotContain(t, get(h, "/admin/entities/posts").Body.String(), "Keep me", "Me too")
	mustStatus(t, serve(h, jsonReq(http.MethodPost, "/admin/api/posts/_bulk", undo.Attrs["data-cui-rpc-body"])), http.StatusOK)
	mustContain(t, get(h, "/admin/entities/posts").Body.String(), "Keep me", "Me too")
}

type jobsEnv struct {
	*env
	q      *queue.MemoryQueue
	policy *access.RolePolicy
	mu     sync.Mutex
	roles  map[string][]string
}

func buildJobsEnv(t *testing.T, posts int) *jobsEnv {
	t.Helper()
	return buildJobsEnvWith(t, posts, lockedPosts())
}

func buildJobsEnvWith(t *testing.T, posts int, postsCfg entity.EntityConfig) *jobsEnv {
	t.Helper()
	policy := access.NewRolePolicy()
	mustNoErr(t, policy.Grant("editor", "posts:read", "posts:write"))
	j := &jobsEnv{q: queue.NewMemoryQueue(1), policy: policy, roles: map[string][]string{}}
	jobs, err := NewBulkJobs(j.q, j.principal)
	mustNoErr(t, err)
	db := newDB(t)
	mustNoErr(t, framework.EnsureAuditTable(db, ""))
	app := framework.NewUIHostApp(uihost.New(appui.NewApp("admin-test")), framework.WithDB(db), framework.WithoutDefaultMiddleware())
	app.Entity("posts", postsCfg)
	app.Entity("notes", notesConfig())
	mustNoErr(t, framework.AutoMigrate(db, app.Registry))
	app.WithAuditLog(framework.AuditConfig{})
	ui := app.EntityUI(entityui.Extensions{Jobs: jobs})
	b := New(Config{Entities: []string{"posts"}, UI: ui, BulkJobs: jobs})
	j.env = &env{t: t, db: db, app: app, b: b, h: app.Router()}
	t.Cleanup(func() { _ = j.q.Close() })
	for i := range posts {
		j.env.insert("posts", map[string]any{"id": fmt.Sprintf("p%03d", i), "title": fmt.Sprintf("Post %d", i), "status": "draft"})
	}
	return j
}

func (j *jobsEnv) init(t *testing.T) { t.Helper(); mustNoErr(t, j.env.b.Init(j.env.app)) }

func newJobsEnv(t *testing.T, posts int) *jobsEnv {
	t.Helper()
	j := buildJobsEnv(t, posts)
	j.init(t)
	return j
}

func (j *jobsEnv) principal(ctx context.Context, userID, tenantID string) (context.Context, error) {
	roles, ok := j.principalRolesOK(userID)
	if !ok {
		return nil, fmt.Errorf("no user %q", userID)
	}
	c := access.WithRoles(access.WithPolicy(handler.SetUser(ctx, roleUser{id: userID, roles: roles}), j.policy), roles)
	if tenantID != "" {
		c = tenant.SetTenantID(c, tenantID)
	}
	return c, nil
}

func (j *jobsEnv) asUser(id string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		roles, _ := j.principalRolesOK(id)
		ctx := r.Context()
		if roles != nil {
			ctx = handler.SetUser(ctx, roleUser{id: id, roles: roles})
		}
		j.h.ServeHTTP(w, r.WithContext(access.WithRoles(access.WithPolicy(ctx, j.policy), roles)))
	})
}

func (j *jobsEnv) setRoles(id string, roles ...string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.roles[id] = roles
}

func (j *jobsEnv) forgetUser(id string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	delete(j.roles, id)
}

func (j *jobsEnv) principalRolesOK(id string) ([]string, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	roles, ok := j.roles[id]
	return roles, ok
}

func (j *jobsEnv) confirmBulk(t *testing.T, id string, n int) (int, map[string]any) {
	t.Helper()
	ids := make([]string, n)
	for i := range n {
		ids[i] = fmt.Sprintf("p%03d", i)
	}
	body, _ := json.Marshal(map[string]any{"action": "delete", "scope": "selected", "ids": ids})
	req := httptest.NewRequest(http.MethodPost, "/admin/api/posts/_bulk", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	rr := serve(j.asUser(id), req)
	out := map[string]any{}
	_ = json.Unmarshal(rr.Body.Bytes(), &out)
	return rr.Code, out
}

func (j *jobsEnv) mustConfirmBulk(t *testing.T, id string, n int) string {
	t.Helper()
	code, out := j.confirmBulk(t, id, n)
	jobID, _ := out["job"].(string)
	if code != http.StatusAccepted || jobID == "" {
		t.Fatalf("confirm = %d %v, want 202 with job", code, out)
	}
	return jobID
}

func (j *jobsEnv) countPosts(t *testing.T) int {
	t.Helper()
	var n int
	mustNoErr(t, j.db.QueryRow(`SELECT COUNT(*) FROM posts`).Scan(&n))
	return n
}

func (j *jobsEnv) bulkJobStatus(t *testing.T, id string) string {
	t.Helper()
	var status string
	mustNoErr(t, j.db.QueryRow(`SELECT status FROM gofastr_bulk_jobs WHERE id = ?`, id).Scan(&status))
	return status
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestBulkOverCapQueuedThenRunByDrain(t *testing.T) {
	j := newJobsEnv(t, 120)
	j.setRoles("u1", "admin", "editor")
	code, out := j.confirmBulk(t, "u1", 120)
	jobID, _ := out["job"].(string)
	if code != http.StatusAccepted || jobID == "" || out["count"] != float64(120) {
		t.Fatalf("confirm = %d %v", code, out)
	}
	if j.countPosts(t) != 120 || j.bulkJobStatus(t, jobID) != entityui.BulkQueued {
		t.Fatal("job ran inline or was not queued")
	}
	j.q.Start()
	waitFor(t, "drain finish", func() bool { return j.bulkJobStatus(t, jobID) == entityui.BulkDone })
	if j.countPosts(t) != 0 {
		t.Fatalf("drained run left %d rows", j.countPosts(t))
	}
	deletes := 0
	for _, op := range j.auditOps("posts") {
		if op == "delete" {
			deletes++
		}
	}
	if deletes != 120 {
		t.Fatalf("audit wrote %d deletes, want 120", deletes)
	}
}

func TestBulkQueuedRunsOnCRUDOffEntity(t *testing.T) {
	cfg := lockedPosts()
	no := false
	cfg.Exposure.CRUD = &no
	j := buildJobsEnvWith(t, 120, cfg)
	j.init(t)
	j.setRoles("u1", "admin", "editor")
	jobID := j.mustConfirmBulk(t, "u1", 120)
	j.q.Start()
	waitFor(t, "drain settle", func() bool { return j.bulkJobStatus(t, jobID) != entityui.BulkQueued })
	if j.bulkJobStatus(t, jobID) != entityui.BulkDone || j.countPosts(t) != 0 {
		t.Fatalf("status=%q posts=%d", j.bulkJobStatus(t, jobID), j.countPosts(t))
	}
}

func TestBulkQueuedRunsOnAppOnlyEntity(t *testing.T) {
	j := newJobsEnv(t, 0)
	j.setRoles("u1", "editor")
	ids := make([]string, 120)
	for i := range ids {
		ids[i] = fmt.Sprintf("n%03d", i)
		j.env.insert("notes", map[string]any{"id": ids[i], "text": "note"})
	}
	body, _ := json.Marshal(map[string]any{"action": "delete", "scope": "selected", "ids": ids})
	req := httptest.NewRequest(http.MethodPost, "/notes/_bulk", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	rr := serve(j.asUser("u1"), req)
	out := map[string]any{}
	_ = json.Unmarshal(rr.Body.Bytes(), &out)
	if rr.Code != http.StatusAccepted {
		t.Fatalf("confirm = %d %v", rr.Code, out)
	}
	jobID, _ := out["job"].(string)
	j.q.Start()
	waitFor(t, "drain settle", func() bool { return j.bulkJobStatus(t, jobID) != entityui.BulkQueued })
	var n int
	mustNoErr(t, j.db.QueryRow(`SELECT COUNT(*) FROM notes`).Scan(&n))
	if j.bulkJobStatus(t, jobID) != entityui.BulkDone || n != 0 {
		t.Fatalf("status=%q notes=%d", j.bulkJobStatus(t, jobID), n)
	}
}

func TestBulkJobsUnboundRefusals(t *testing.T) {
	if _, err := NewBulkJobs(nil, func(context.Context, string, string) (context.Context, error) { return nil, nil }); err == nil {
		t.Error("accepted nil queue")
	}
	q := queue.NewMemoryQueue(1)
	t.Cleanup(func() { _ = q.Close() })
	if _, err := NewBulkJobs(q, nil); err == nil {
		t.Error("accepted nil principal")
	}
	jobs, err := NewBulkJobs(q, func(context.Context, string, string) (context.Context, error) { return context.Background(), nil })
	mustNoErr(t, err)
	if err := jobs.Enqueue(context.Background(), entityui.BulkJob{ID: "j1", Entity: "posts"}); !errors.Is(err, errBulkJobsUnbound) {
		t.Fatalf("Enqueue before Bind = %v", err)
	}
	if stats, _ := q.Stats(context.Background()); len(stats) != 0 {
		t.Errorf("unbound Enqueue left stats: %v", stats)
	}
}

func TestBulkJobPayloadDecodesStrictly(t *testing.T) {
	j := newJobsEnv(t, 1)
	for _, c := range []struct{ payload, reason string }{
		{`{"id":"j1","ids":["p000"]}`, handler.ReasonJSONUnknownField.Key()},
		{`["j1"]`, handler.ReasonInvalidJSON.Key()},
	} {
		err := j.env.b.cfg.BulkJobs.run(context.Background(), queue.Job{Type: bulkJobType, Payload: []byte(c.payload)})
		if decodeErr, ok := errors.AsType[*handler.Error](err); !ok || decodeErr.Reason.Key() != c.reason {
			t.Errorf("payload %s: err=%v want %s", c.payload, err, c.reason)
		}
	}
	if err := j.env.b.cfg.BulkJobs.run(context.Background(), queue.Job{Type: bulkJobType, Payload: []byte(`{}`)}); err == nil || err.Error() != "admin: bulk job payload carries no id" {
		t.Errorf("payload {}: err=%v", err)
	}
}

func TestAuthPrincipalBuildsCurrentContext(t *testing.T) {
	store := &stubUserStore{users: map[string]*auth.BasicUser{"u1": {ID: "u1", Email: "u1@example.com", Roles: []string{"admin"}}}}
	p := AuthPrincipal(auth.New(auth.AuthConfig{JWTSecret: "test-secret", UserStore: store}), AnyTenant)
	store.setRoles("u1", "editor")
	ctx, err := p(context.Background(), "u1", "t9")
	mustNoErr(t, err)
	u, ok := handler.GetUser(ctx)
	if !ok || u.(interface{ GetID() string }).GetID() != "u1" || len(access.GetRoles(ctx)) != 1 || access.GetRoles(ctx)[0] != "editor" || tenant.GetTenantID(ctx) != "t9" {
		t.Fatalf("rebuilt ctx mismatch")
	}
	store.remove("u1")
	if _, err := p(context.Background(), "u1", ""); err == nil {
		t.Fatal("deleted user rebuilt ctx")
	}
	if _, err := AuthPrincipal(nil, AnyTenant)(context.Background(), "u1", ""); err == nil {
		t.Fatal("nil manager rebuilt ctx")
	}
}

func TestAuthPrincipalChecksTenantMember(t *testing.T) {
	store := &stubUserStore{users: map[string]*auth.BasicUser{"u1": {ID: "u1", Email: "u1@example.com", Roles: []string{"admin"}}}}
	am := auth.New(auth.AuthConfig{JWTSecret: "test-secret", UserStore: store})
	var members sync.Map
	members.Store("u1/t9", true)
	p := AuthPrincipal(am, func(_ context.Context, userID, tenantID string) (bool, error) {
		if tenantID == "broken" {
			return true, errors.New("membership store down")
		}
		_, ok := members.Load(userID + "/" + tenantID)
		return ok, nil
	})
	ctx, err := p(context.Background(), "u1", "t9")
	mustNoErr(t, err)
	if tenant.GetTenantID(ctx) != "t9" {
		t.Fatalf("tenant = %q", tenant.GetTenantID(ctx))
	}
	members.Delete("u1/t9")
	for _, tid := range []string{"t9", "broken"} {
		if _, err := p(context.Background(), "u1", tid); err == nil {
			t.Fatalf("SECURITY: admitted %s", tid)
		}
	}
	_, err = p(context.Background(), "u1", "")
	mustNoErr(t, err)
	if _, err := AuthPrincipal(am, nil)(context.Background(), "u1", "t9"); err == nil {
		t.Fatal("SECURITY: nil membership check stamped tenant")
	}
	_, err = AuthPrincipal(am, nil)(context.Background(), "u1", "")
	mustNoErr(t, err)
}

func TestBulkInitResumesOrphanJob(t *testing.T) {
	j := buildJobsEnv(t, 2)
	j.setRoles("u1", "admin", "editor")
	_, _ = j.db.Exec(`INSERT INTO gofastr_bulk_jobs (id, entity, action, count, creator, tenant, filter_hash, run_key, status, enqueued, created_at) VALUES ('orphan1', 'posts', 'delete', 2, 'u1', '', 'h', 'k', 'queued', 0, ?)`, time.Now().UTC().Add(-2*time.Minute))
	_, _ = j.db.Exec(`INSERT INTO gofastr_bulk_items (job_id, record_id, seq) VALUES ('orphan1', 'p000', 0), ('orphan1', 'p001', 1)`)
	j.init(t)
	j.q.Start()
	waitFor(t, "orphan finish", func() bool { return j.bulkJobStatus(t, "orphan1") == entityui.BulkDone })
	if j.countPosts(t) != 0 {
		t.Fatalf("resumed run left %d rows", j.countPosts(t))
	}
}

type stubUserStore struct {
	mu    sync.Mutex
	users map[string]*auth.BasicUser
}

func (s *stubUserStore) setRoles(id string, roles ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if u, ok := s.users[id]; ok {
		u.Roles = roles
	}
}

func (s *stubUserStore) remove(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.users, id)
}

func (s *stubUserStore) FindByEmail(_ context.Context, email string) (auth.User, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if u, ok := s.users[email]; ok {
		return u, "", nil
	}
	return nil, "", auth.ErrUserNotFound
}

func (s *stubUserStore) FindByID(_ context.Context, id string) (auth.User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if u, ok := s.users[id]; ok {
		return u, nil
	}
	return nil, auth.ErrUserNotFound
}

func (s *stubUserStore) CreateUser(_ context.Context, _, _ string, _ []string) (auth.User, error) {
	return nil, auth.ErrEmailTaken
}

func (s *stubUserStore) UpdateRoles(_ context.Context, _ string, _ []string) error {
	return auth.ErrUserNotFound
}

func TestBulkInitLeavesAYoungUnenqueuedJob(t *testing.T) {
	j := buildJobsEnv(t, 2)
	j.setRoles("u1", "admin", "editor")
	for id, age := range map[string]time.Duration{"young": 10 * time.Second, "old": 2 * time.Minute} {
		_, _ = j.db.Exec(`INSERT INTO gofastr_bulk_jobs (id, entity, action, count, creator, tenant, filter_hash, run_key, status, enqueued, created_at) VALUES (?, 'posts', 'delete', 2, 'u1', '', 'h', ?, 'queued', 0, ?)`, id, "k-"+id, time.Now().UTC().Add(-age))
	}
	j.init(t)
	for id, want := range map[string]int{"young": 0, "old": 1} {
		var enqueued int
		mustNoErr(t, j.db.QueryRow(`SELECT enqueued FROM gofastr_bulk_jobs WHERE id = ?`, id).Scan(&enqueued))
		if enqueued != want {
			t.Errorf("%s enqueued=%d want %d", id, enqueued, want)
		}
	}
}

func TestBulkJobPayloadWithAnUnknownFieldRunsNothing(t *testing.T) {
	j := newJobsEnv(t, 120)
	j.setRoles("u1", "admin", "editor")
	jobID := j.mustConfirmBulk(t, "u1", 120)
	if err := j.env.b.cfg.BulkJobs.run(context.Background(), queue.Job{Type: bulkJobType, Payload: []byte(`{"id":"` + jobID + `","ids":["p000"]}`)}); err == nil {
		t.Error("accepted unknown field")
	}
	if j.countPosts(t) != 120 {
		t.Errorf("refused payload ran: %d remain", j.countPosts(t))
	}
}

func TestBulkRunUsesCurrentRoles(t *testing.T) {
	j := newJobsEnv(t, 120)
	j.setRoles("u1", "admin")
	jobID := j.mustConfirmBulk(t, "u1", 120)
	j.setRoles("u1", "viewer")
	j.q.Start()
	waitFor(t, "stop", func() bool { return j.bulkJobStatus(t, jobID) == entityui.BulkStopped })
	if j.countPosts(t) != 120 {
		t.Fatalf("SECURITY: deleted rows under revoked role")
	}
	for _, op := range j.auditOps("posts") {
		if op == "delete" {
			t.Fatal("SECURITY: revoked-role run wrote delete audit")
		}
	}
}

func TestBulkRunStopsForGoneCreator(t *testing.T) {
	j := newJobsEnv(t, 120)
	j.setRoles("u1", "admin", "editor")
	jobID := j.mustConfirmBulk(t, "u1", 120)
	j.forgetUser("u1")
	j.q.Start()
	waitFor(t, "stop", func() bool { return j.bulkJobStatus(t, jobID) == entityui.BulkStopped })
	if j.countPosts(t) != 120 {
		t.Fatalf("SECURITY: deleted rows for gone creator")
	}
}

func TestBulkRunAdminIsElevated(t *testing.T) {
	j := newJobsEnv(t, 120)
	j.setRoles("u1", "admin")
	jobID := j.mustConfirmBulk(t, "u1", 120)
	j.q.Start()
	waitFor(t, "finish", func() bool { return j.bulkJobStatus(t, jobID) == entityui.BulkDone })
	if j.countPosts(t) != 0 {
		t.Fatalf("left %d rows", j.countPosts(t))
	}
}

func TestBulkQueueRefusesAPIToken(t *testing.T) {
	j := newJobsEnv(t, 120)
	j.setRoles("u1", "admin", "editor")

	ids := make([]string, 120)
	for i := range 120 {
		ids[i] = fmt.Sprintf("p%03d", i)
	}
	body, _ := json.Marshal(map[string]any{"action": "delete", "scope": "selected", "ids": ids})
	req := httptest.NewRequest(http.MethodPost, "/admin/api/posts/_bulk", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	tokHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		j.asUser("u1").ServeHTTP(w, r.WithContext(auth.WithTokenScopes(r.Context(), []string{AdminScope, "*:*"})))
	})
	rr := serve(tokHandler, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("SECURITY: API token queued a background bulk job: status = %d body = %s, want 403", rr.Code, rr.Body.String())
	}
	var jobCount int
	if err := j.db.QueryRow(`SELECT COUNT(*) FROM gofastr_bulk_jobs`).Scan(&jobCount); err != nil {
		t.Fatal(err)
	}
	if jobCount != 0 {
		t.Fatalf("SECURITY: refused API token left %d queued bulk jobs", jobCount)
	}
	if n := j.countPosts(t); n != 120 {
		t.Fatalf("SECURITY: refused API token mutated posts: %d remain of 120", n)
	}
	tokCtx := auth.WithTokenScopes(context.Background(), []string{AdminScope, "*:*"})
	if err := j.env.b.cfg.BulkJobs.Enqueue(tokCtx, entityui.BulkJob{ID: "j-tok", Entity: "posts", Creator: "u1"}); !errors.Is(err, errBulkJobNeedsSession) {
		t.Fatalf("BulkJobs.Enqueue with token scopes = %v, want errBulkJobNeedsSession", err)
	}
}

type bulkRetryCapture struct {
	handlerQueue
	jobs []queue.Job
	err  error
}

func (c *bulkRetryCapture) Enqueue(_ context.Context, job queue.Job) error {
	c.jobs = append(c.jobs, job)
	return c.err
}

func TestBulkLeaseRetriesAreDelayed(t *testing.T) {
	for _, mode := range []string{"busy", "lost", "enqueue-refused"} {
		t.Run(mode, func(t *testing.T) { runBulkLeaseRetryCase(t, mode) })
	}
}

func runBulkLeaseRetryCase(t *testing.T, mode string) {
	j := newJobsEnv(t, 120)
	j.setRoles("u1", "admin", "editor")
	jobID := j.mustConfirmBulk(t, "u1", 120)
	ctx := context.Background()
	job, err := j.q.Dequeue(ctx, bulkJobType)
	mustNoErr(t, err)
	job.Attempts, job.ClaimToken = bulkJobMaxAttempts, job.ID+"-old"
	capture := &bulkRetryCapture{handlerQueue: j.q}
	runner := j.b.cfg.BulkJobs
	runner.q = capture
	refused := errors.New("queue unavailable")
	if mode == "enqueue-refused" {
		capture.err = refused
	}
	if mode == "lost" {
		runner.principal = func(ctx context.Context, userID, tenantID string) (context.Context, error) {
			if _, err := j.db.Exec(`UPDATE gofastr_bulk_jobs SET claim_token = ?, lease_until = ? WHERE id = ?`, job.ID+"-other", time.Now().UTC().Add(5*time.Minute), jobID); err != nil {
				return nil, err
			}
			return j.principal(ctx, userID, tenantID)
		}
	} else {
		_, err = j.db.Exec(`UPDATE gofastr_bulk_jobs SET claim_token = ?, lease_until = ? WHERE id = ?`, job.ID+"-dead", time.Now().UTC().Add(3*time.Minute), jobID)
		mustNoErr(t, err)
	}
	started := time.Now()
	err = runner.run(ctx, job)
	if (capture.err != nil && !errors.Is(err, refused)) || (capture.err == nil && err != nil) {
		t.Errorf("run err = %v", err)
	}
	if len(capture.jobs) != 1 {
		t.Fatalf("followups=%d, want 1", len(capture.jobs))
	}
	next := capture.jobs[0]
	if next.ScheduledAt.Before(started.Add(5*time.Minute)) || next.ID != "" || next.ClaimToken != "" || next.Attempts != 0 || next.MaxAttempts != bulkJobMaxAttempts || next.Type != job.Type || string(next.Payload) != string(job.Payload) || next.UserID != "u1" {
		t.Errorf("retry mismatch: %+v", next)
	}
	if j.bulkJobStatus(t, jobID) != entityui.BulkQueued {
		t.Errorf("status=%s, want queued", j.bulkJobStatus(t, jobID))
	}
}

func TestBulkResumeExpiredEnqueuedJob(t *testing.T) {
	j := buildJobsEnv(t, 2)
	j.setRoles("u1", "admin", "editor")
	old := time.Now().UTC().Add(-2 * time.Minute)
	_, err := j.db.Exec(`INSERT INTO gofastr_bulk_jobs (id, entity, action, count, creator, tenant, filter_hash, run_key, status, enqueued, created_at, claim_token, lease_until) VALUES ('abandoned', 'posts', 'delete', 2, 'u1', '', 'h', 'k', 'queued', 1, ?, 'dead-worker', ?)`, old, old)
	mustNoErr(t, err)
	_, err = j.db.Exec(`INSERT INTO gofastr_bulk_items (job_id, record_id, seq, outcome) VALUES ('abandoned', 'p000', 0, 'done'), ('abandoned', 'p001', 1, NULL)`)
	mustNoErr(t, err)
	_, err = j.db.Exec(`DELETE FROM posts WHERE id = 'p000'`)
	mustNoErr(t, err)
	j.init(t)
	job, err := j.q.Dequeue(context.Background(), bulkJobType)
	mustNoErr(t, err)
	mustNoErr(t, j.b.cfg.BulkJobs.run(context.Background(), job))
	var done int
	mustNoErr(t, j.db.QueryRow(`SELECT done FROM gofastr_bulk_jobs WHERE id = 'abandoned'`).Scan(&done))
	if j.bulkJobStatus(t, "abandoned") != entityui.BulkDone || done != 2 || j.countPosts(t) != 0 {
		t.Fatalf("resumed status=%s done=%d posts=%d", j.bulkJobStatus(t, "abandoned"), done, j.countPosts(t))
	}
	deletes := 0
	for _, op := range j.auditOps("posts") {
		if op == "delete" {
			deletes++
		}
	}
	if deletes != 1 {
		t.Fatalf("resumed deletes=%d, want 1", deletes)
	}
}
