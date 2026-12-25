package ui

import (
	"context"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/component"
)

type testRoleKey struct{}

func TestSidebarRolesFilterEveryRenderPath(t *testing.T) {
	t.Parallel()
	prev := rolesExtractor
	SetRolesExtractor(func(ctx context.Context) []string {
		roles, _ := ctx.Value(testRoleKey{}).([]string)
		return roles
	})
	t.Cleanup(func() { rolesExtractor = prev })

	adminCtx := context.WithValue(context.Background(), testRoleKey{}, []string{"admin"})
	guestCtx := context.WithValue(context.Background(), testRoleKey{}, []string{"guest"})

	cfg := SidebarConfig{
		Items: []SidebarItem{
			{Label: "Dashboard", Href: "/"},
			{Label: "Admin Billing", Href: "/admin/billing", Roles: []string{"admin"}},
		},
	}

	// Happy path: admin sees the admin item through both RenderCtx and SidebarBody.
	if got := string(component.RenderComponentCtx(adminCtx, Sidebar(cfg))); !strings.Contains(got, "/admin/billing") {
		t.Fatalf("admin lost gated item in Sidebar.RenderCtx: %s", got)
	}
	adminBodyCfg := cfg
	adminBodyCfg.Ctx = adminCtx
	if got := string(SidebarBody(adminBodyCfg)); !strings.Contains(got, "/admin/billing") {
		t.Fatalf("admin lost gated item in SidebarBody: %s", got)
	}

	// Every non-admin / contextless render surface must omit role-gated items.
	surfaces := []struct {
		name string
		html string
	}{
		{"Sidebar.RenderCtx(guest)", string(component.RenderComponentCtx(guestCtx, Sidebar(cfg)))},
		{"Sidebar.Render()", string(Sidebar(cfg).Render())},
		{"sidebarDrawerSlot.Render()", string(sidebarDrawerSlot{cfg: cfg}.Render())},
		{"SidebarBody(no-ctx)", string(SidebarBody(cfg))},
		{"SidebarBody(guest)", string(SidebarBody(SidebarConfig{Ctx: guestCtx, Items: cfg.Items}))},
	}
	for _, s := range surfaces {
		t.Run(s.name, func(t *testing.T) {
			if strings.Contains(s.html, "/admin/billing") || strings.Contains(s.html, "Admin Billing") {
				t.Errorf("SECURITY: %s leaked role-gated sidebar item to unprivileged viewer:\n%s", s.name, s.html)
			}
			if !strings.Contains(s.html, `href="/"`) {
				t.Errorf("%s dropped public Dashboard entry:\n%s", s.name, s.html)
			}
		})
	}
}
