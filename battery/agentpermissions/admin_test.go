package agentpermissions

import (
	"context"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/battery/admin"
	"github.com/DonaldMurillo/gofastr/battery/auth"
	appui "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/entityui"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

const (
	adminPolicy   = "/ops/agent-policy"
	adminAction   = "/ops/_action/agent-policy"
	adminActivity = "/ops/agent-activity"
	adminRecord   = "/ops/entities/agents/builder"
	adminTab      = adminRecord + "?tab=agent_permissions"
)

// Exercise the same EntityUI and admin hooks as a generated app. All three
// test users can enter the shell. Only one can set company policy.
func adminRig(t *testing.T, pages, tab bool) *rig {
	t.Helper()
	return setupWithAuth(t, func(p *Plugin, mgr *auth.AuthManager) http.Handler {
		return mountAdmin(t, p, mgr, pages, tab)
	})
}

func mountAdmin(t *testing.T, p *Plugin, mgr *auth.AuthManager, pages, tab bool) http.Handler {
	t.Helper()
	db := p.DB
	fw := framework.NewApp(framework.WithDB(db), framework.WithoutDefaultMiddleware())
	mgr.Use(auth.NewCorePlugin().WithTwoFactorURL("/login/2fa"))
	if !pages {
		mgr.Use(p)
	}
	if err := mgr.Init(fw); err != nil {
		t.Fatal(err)
	}
	fw.Use(auth.SessionMiddleware(mgr))
	if !pages {
		fw.Use(auth.CSRF())
	}
	fw.Entity("agents", entity.EntityConfig{Table: "agents", Fields: []schema.Field{{Name: "name", Type: schema.String, Required: true}}}.WithTimestamps(false))
	if err := framework.AutoMigrate(db, fw.Registry); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO agents(id,name) VALUES ('builder','Builder')"); err != nil {
		t.Fatal(err)
	}
	ext := entityui.Extensions{Entities: map[string]entityui.Extension{"agents": {Tabs: []entityui.Tab{{
		Key: "notes", Build: func(tc entityui.TabContext) (component.Component, error) {
			return appui.NewContextComponent(func(context.Context) render.HTML { return paragraph("Existing notes") }), nil
		},
	}}}}}
	if tab {
		p.AddAgentTab(&ext, "agents")
	}
	cfg := admin.Config{DB: db, UI: fw.EntityUI(ext), AllEntities: true, PathPrefix: "/ops/", Authorize: func(ctx context.Context) bool { return auth.GetCurrentUser(ctx) != nil }}
	fw.Mount(p.Host.(*uihost.UIHost))
	if pages {
		p.Host = nil
		if err := p.MountGenerated(fw, mgr, &cfg); err != nil {
			t.Fatal(err)
		}
	}
	fw.Router().Post("/auth/agents/independent", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	if err := admin.New(cfg).Init(fw); err != nil {
		t.Fatal(err)
	}
	return fw.Router()

}

func TestAdminOptIn(t *testing.T) {
	g := adminRig(t, false, false)
	g.admin.request(t, adminPolicy, nil, false, 404)
	body := g.admin.request(t, adminRecord+"?tab=notes", nil, false, 200)
	if strings.Contains(body, "Agent permissions") || strings.Contains(body, "Company agent policy") || !strings.Contains(body, "Existing notes") {
		t.Fatal("unexpected change to existing admin")
	}
}

func TestAdminPolicyAndActivity(t *testing.T) {
	g := adminRig(t, true, true)
	g.other.request(t, "/auth/agents/independent", Choice{}, false, 204)
	body := g.admin.request(t, adminPolicy, nil, false, 200)
	for _, want := range []string{adminAction, adminActivity, "Save selection", "Read build status"} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q", want)
		}
	}
	field := func(key string) string {
		m := regexp.MustCompile(`name="` + key + `"[^>]*value="([^"]+)"`).FindStringSubmatch(body)
		if m == nil {
			t.Fatalf("missing %s", key)
		}
		return html.UnescapeString(m[1])
	}
	form := url.Values{"version": {field("version")}, "mode": {"custom"}, "actions": {read}}
	g.admin.request(t, adminAction, form, false, 403)
	form.Set("_csrf", field("_csrf"))
	g.admin.request(t, adminAction, form, false, 303)
	g.admin.request(t, adminAction, form, false, 409)
	g.check(t, read, false)
	g.owner.choose(t, permissionsPath, "all")
	g.check(t, read, true)
	g.check(t, rotate, false)
	g.admin.request(t, permissionsPath, nil, true, 404)
	body = g.admin.request(t, adminActivity, nil, false, 200)
	for _, want := range []string{"allow " + read, g.dir.agent.Owner, g.dir.admin, "Company policy"} {
		if !strings.Contains(body, want) {
			t.Errorf("activity missing %q", want)
		}
	}
	for _, path := range []string{adminPolicy, adminActivity} {
		g.other.request(t, path, nil, false, 403)
	}
	g.other.request(t, policy, nil, true, 404) // Obtain a valid CSRF cookie.
	g.other.request(t, adminAction, Choice{g.admin.view(t, policy).Version, "all", nil}, true, 403)
	g.dir.admin = ""
	g.admin.request(t, adminAction, form, false, 403)
	g.admin.request(t, adminActivity, nil, false, 403)
}

func TestAgentRecordTab(t *testing.T) {
	g := adminRig(t, true, true)
	g.admin.choose(t, policy, "custom", read)
	g.owner.choose(t, permissionsPath, "all")
	g.check(t, read, true)
	body := g.admin.request(t, adminTab, nil, false, 200)
	for _, want := range []string{"Read build status · Granted", "Blocked by company policy", "allow " + read, g.dir.agent.Owner, "Agent permissions"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(body, "Manage permissions") {
		t.Error("company admin offered owner controls")
	}
	owner := g.owner.request(t, adminTab, nil, false, 200)
	if !strings.Contains(owner, permissionsPath) {
		t.Error("missing owner link")
	}
	other := g.other.request(t, adminTab, nil, false, 200)
	for _, s := range []string{"Read build status", g.dir.agent.Owner, "allow " + read, adminPolicy, adminActivity} {
		if strings.Contains(other, s) {
			t.Errorf("exposed %q", s)
		}
	}
	if !strings.Contains(g.admin.request(t, adminRecord+"?tab=notes", nil, false, 200), "Existing notes") {
		t.Fatal("lost existing tab")
	}
}

func TestTwoFactorRecheckedAcrossAdmin(t *testing.T) {
	store := auth.NewMemoryTwoFAStore()
	g := setupWithAuth(t, func(p *Plugin, mgr *auth.AuthManager) http.Handler {
		mgr.Use(auth.NewTwoFAPlugin(auth.TwoFAConfig{Store: store}))
		return mountAdmin(t, p, mgr, true, true)
	})
	g.admin.request(t, adminPolicy, nil, false, 200)
	if err := store.SetTwoFA(t.Context(), g.dir.admin, &auth.TwoFAState{Enabled: true, Verified: true}); err != nil {
		t.Fatal(err)
	}
	g.admin.request(t, adminPolicy, nil, false, 403)
	g.admin.request(t, policy, nil, true, 401)
	if body := g.admin.request(t, adminTab, nil, false, 200); strings.Contains(body, g.dir.agent.Owner) {
		t.Error("unverified session could read consent")
	}
}

// A required passkey is a second step too. A session from before RequiredFor
// named its person has not passed it, and the token routes refuse it.
func TestRequiredPasskeyGuardsPages(t *testing.T) {
	required := false
	g := setupWithAuth(t, func(p *Plugin, m *auth.AuthManager) http.Handler {
		m.Use(auth.NewCorePlugin().WithTwoFactorURL("/step"))
		m.Use(auth.NewPasskeyPlugin(auth.PasskeyConfig{RPID: "example.com", Origins: []string{"https://example.com"},
			TwoFactorURL: "/step", RequiredFor: func(context.Context, string) (bool, error) { return required, nil }}))
		m.Use(p)
		if err := m.Init(nil); err != nil {
			t.Fatal(err)
		}
		r := router.New()
		r.Use(auth.SessionMiddleware(m), auth.CSRF())
		m.RegisterRoutes(r)
		return r
	})
	g.admin.request(t, policy, nil, true, 200)
	required = true
	g.admin.request(t, policy, nil, true, 401)
	g.owner.request(t, permissionsPath, nil, true, 401)
}
