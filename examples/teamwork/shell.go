package main

import (
	"context"
	stdhtml "html"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	uiapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	ui "github.com/DonaldMurillo/gofastr/framework/ui"
)

// The Layout API pieces: the shell (sidebar, crumbs, primary slot) wraps
// every signed-in page, and the project layer under it carries the
// project header, which a route area re-renders on every navigation so
// its progress is never the layer's stale copy.
var (
	shellLayout   *uiapp.Layout
	projectLayout *uiapp.Layout
	// resolvedProject is the project a /projects/{project} page is about,
	// read through the viewer's Reader; an unreadable one is a 404.
	resolvedProject = uiapp.NewKey[project]("project")
)

func registerScreens(site *uiapp.App) {
	site.Register("/sign-in", &SignInScreen{}, nil)

	shellLayout = uiapp.NewLayout("shell", uiapp.LayoutSpec{
		Areas: []uiapp.AreaSpec{{Name: "crumbs", Transition: uiapp.FadeThrough(120 * time.Millisecond)}},
	}, buildShell)
	shell := uiapp.NewScreenGroup("/", shellLayout, auth.SessionPolicy(auth.WithRedirect("/sign-in"))).Standalone()
	shell.Screen(uiapp.NewScreen("/", &HomeScreen{}).WithTitle("Projects"), nil)
	shell.Screen(uiapp.NewScreen("/teams", &TeamsScreen{}).WithTitle("Teams"), nil)

	projectLayout = uiapp.NewLayout("project", uiapp.LayoutSpec{
		Areas: []uiapp.AreaSpec{{Name: "project-head"}},
	}, buildProject)
	group := shell.SubGroup("/projects/{project}", projectLayout)
	group.Resolve(resolvedProject.From(func(ctx context.Context) (project, error) {
		m, _ := uiapp.MatchFromContext(ctx)
		p, err := readsFor(ctx).project(m.Param("project"))
		if err != nil {
			return project{}, uiapp.ErrNotFound
		}
		return p, nil
	}))
	group.Requires(resolvedProject)
	group.Screen(uiapp.NewScreen("/projects/{project}", &IssueListScreen{}).WithTitle("Issues"), nil)
	group.Screen(uiapp.NewScreen("/projects/{project}/board", &BoardScreen{}).WithTitle("Board"), nil)
	// The issue detail is a page of its own on a direct load, and a
	// drawer over the list or the board on an in-app navigation.
	detail := uiapp.NewScreen("/projects/{project}/issues/{issue}", &IssueScreen{}).WithTitle("Issue")
	uiapp.InterceptFrom("/projects/{project}", uiapp.ScreenDrawer, "/projects/{project}/board")(detail)
	group.Screen(detail, nil)
	site.Router.ScreenGroup(shell)
}

// sidebarConfig is the navigation, built per request so its footer names
// the signed-in person.
func sidebarConfig(ctx context.Context) ui.SidebarConfig {
	name := "Signed out"
	if me, ok := readsFor(ctx).people(); ok == nil {
		if p, found := me[viewerID(ctx)]; found {
			name = p.Name
		}
	}
	return ui.SidebarConfig{
		Ctx:         ctx,
		Title:       appName,
		NavLabel:    "Primary",
		DrawerTitle: appName,
		DrawerName:  "teamwork-nav",
		Items: []ui.SidebarItem{
			{Label: "Projects", Href: "/", Icon: ui.Icon("folder", ui.IconConfig{}), MatchPath: "/projects"},
			{Label: "Teams", Href: "/teams", Icon: ui.Icon("users", ui.IconConfig{}), MatchPath: "/teams"},
		},
		Footer: ui.Stack(ui.StackConfig{Gap: ui.GapSM},
			ui.Muted(render.Text("Signed in as "+name)),
			ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM},
				ui.Link(ui.LinkConfig{Href: "/sign-in", Text: "Switch person"}),
				ui.ThemeToggle(ui.ThemeToggleConfig{Variant: ui.ThemeToggleIcon}),
			),
		),
	}
}

// buildShell is the signed-in frame: the sidebar, a toolbar row holding
// the crumbs area, and the primary slot.
func buildShell(ctx context.Context, l *uiapp.LayoutTree) render.HTML {
	nav, _ := component.SafeRenderCtx(ctx, ui.Sidebar(sidebarConfig(ctx)))
	return ui.ContentRow(ui.ContentRowConfig{
		Ctx:     ctx,
		Sidebar: nav,
		Toolbar: l.RouteArea("crumbs", crumbsArea),
	}, l.Primary())
}

// crumbsArea follows the route: re-rendered by the server on every
// navigation the shell survives.
func crumbsArea(ctx context.Context, m uiapp.Match) render.HTML {
	crumbs := []ui.Crumb{{Text: "Projects", Href: "/"}}
	switch {
	case m.Path() == "/teams":
		crumbs = []ui.Crumb{{Text: "Teams", Current: true}}
	case strings.HasPrefix(m.Path(), "/projects/"):
		if p, err := readsFor(ctx).project(m.Param("project")); err == nil {
			crumbs = append(crumbs, ui.Crumb{Text: p.Name, Href: projectPath(p.ID)})
			switch {
			case strings.HasSuffix(m.Path(), "/board"):
				crumbs = append(crumbs, ui.Crumb{Text: "Board", Current: true})
			case m.Param("issue") != "":
				crumbs = append(crumbs, ui.Crumb{Text: "Issue", Current: true})
			default:
				crumbs[len(crumbs)-1].Current = true
			}
		}
	default:
		crumbs[0].Current = true
	}
	return ui.Breadcrumbs(ui.BreadcrumbsConfig{Label: "Breadcrumb", CompactMobile: true}, crumbs...)
}

// buildProject is the project layer: the header area above the page.
func buildProject(ctx context.Context, l *uiapp.LayoutTree) render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapLG},
		l.RouteArea("project-head", projectHeadArea),
		l.Primary(),
	)
}

// projectHeadArea renders the project header for the route's project.
func projectHeadArea(ctx context.Context, m uiapp.Match) render.HTML {
	p, err := readsFor(ctx).project(m.Param("project"))
	if err != nil {
		return ""
	}
	board := strings.HasSuffix(m.Path(), "/board")
	return projectHeader(ctx, p, board)
}

// --- sign in ---------------------------------------------------------

// SignInScreen is the dev picker: one button per demo person, each a form
// posting that person's address and the shared demo password to the auth
// battery's /auth/login. The battery sets the session cookie; every page
// after reads the person from the session middleware's context.
type SignInScreen struct{ component.ContextOnly }

func (s *SignInScreen) ScreenTitle(context.Context) string { return "Sign in" }

func (s *SignInScreen) RenderCtx(ctx context.Context) render.HTML {
	forms := make([]render.HTML, 0, len(demoUsers))
	for _, u := range demoUsers {
		forms = append(forms, ui.Form(ui.FormConfig{
			Ctx:             ctx,
			Action:          "/auth/login",
			SubmitLabel:     "Continue as " + u.Name,
			SubmitFullWidth: true,
			ExtraAttrs:      html.Attrs{"aria-label": "Sign in as " + u.Name},
		},
			html.Input(html.InputConfig{Type: "hidden", Name: "email", Value: u.Email}),
			html.Input(html.InputConfig{Type: "hidden", Name: "password", Value: demoPassword}),
		))
	}
	return ui.Container(ui.ContainerConfig{Width: ui.ContainerNarrow},
		ui.AuthCard(ui.AuthCardConfig{
			Title: "Who are you today?",
			Notice: ui.Muted(render.Text("A demo picker. Each person belongs to two of the three teams, " +
				"so each sees a different two of the three projects.")),
			Body: ui.Stack(ui.StackConfig{Gap: ui.GapSM}, forms...),
		}),
	)
}

func projectPath(id string) string     { return "/projects/" + id }
func boardPath(id string) string       { return "/projects/" + id + "/board" }
func issuePath(pid, iid string) string { return "/projects/" + pid + "/issues/" + iid }

// csrfHead puts the request's CSRF token in a <meta name="csrf-token">,
// which the runtime forwards as X-CSRF-Token on its own POSTs (the board's
// sortable commit). Each screen sets it in Load.
type csrfHead struct{ token string }

func (c *csrfHead) setCSRF(ctx context.Context) { c.token = auth.CSRFTokenFromCtx(ctx) }

func (c *csrfHead) HeadHTML() string {
	if c.token == "" {
		return ""
	}
	return `<meta name="csrf-token" content="` + stdhtml.EscapeString(c.token) + `">`
}
