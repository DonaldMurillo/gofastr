package admin

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/battery/email"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/entity"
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

func (f *fakeModules) List() []framework.ProcessModuleInfo                  { return f.list }
func (f *fakeModules) Enable(_ context.Context, name string) error          { f.calls = append(f.calls, "enable:"+name); return f.err }
func (f *fakeModules) Disable(_ context.Context, name string) error         { f.calls = append(f.calls, "disable:"+name); return f.err }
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
