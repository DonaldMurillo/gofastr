package agentpermissions

import (
	"context"
	"net/http"

	"github.com/DonaldMurillo/gofastr/battery/admin"
	"github.com/DonaldMurillo/gofastr/battery/auth"
	appui "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/entityui"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

const (
	policyPage   = "/agent-policy"
	activityPage = "/agent-activity"
)

// ConfigureAdmin opts into the two company pages. It matches the generated
// adminBatteryConfigurators hook and leaves the application's gate intact.
func (p *Plugin) ConfigureAdmin(cfg *admin.Config) {
	prefix := adminPrefix(cfg)
	policyURL := prefix + policyPage
	actionURL := admin.PageActionPath(prefix, policyPage)
	build := func(activity bool) func(*http.Request) (component.Component, error) {
		return func(r *http.Request) (component.Component, error) {
			ctx, ok := p.browserSession(r)
			if !ok || !activity && middleware.TokenFromContext(ctx) == "" {
				return nil, hidden
			}
			s, err := p.apply(ctx, auth.GetCurrentUser(ctx).GetID(), "", activity, nil)
			if err != nil {
				return nil, err
			}
			s.Path, s.ActivityPath = actionURL, prefix+activityPage
			if activity {
				s.Path = policyURL
			}
			return appui.NewContextComponent(s.content), nil
		}
	}
	save := p.session(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.page(w, r, "", false, policyURL)
	}))
	cfg.Pages = append(cfg.Pages,
		admin.Page{Path: policyPage, Title: policyTitle, Nav: &entity.EntityNav{}, Access: p.companyAdmin, NoCache: true, Build: build(false), Action: save.ServeHTTP},
		admin.Page{Path: activityPage, Title: activityTitle, Nav: &entity.EntityNav{}, Access: p.companyAdmin, NoCache: true, Build: build(true)},
	)
}

// The admin battery calls Access for navigation as well as direct requests.
// Recheck membership in the same transaction as each read and write in apply.
func (p *Plugin) companyAdmin(ctx context.Context) bool {
	if !p.human(ctx) {
		return false
	}
	user := auth.GetCurrentUser(ctx)
	tx, err := p.DB.BeginTx(ctx, nil)
	if err != nil {
		return false
	}
	defer tx.Rollback()
	v, err := p.Directory.Viewer(ctx, tx, user.GetID())
	return err == nil && v.Company != "" && v.Admin
}

// AddAgentTab opts an existing profile entity into a read-only tab. The
// generated app shares these extensions between its CRUD and admin screens.
func (p *Plugin) AddAgentTab(ext *entityui.Extensions, name string) {
	if ext.Entities == nil {
		ext.Entities = make(map[string]entityui.Extension)
	}
	e := ext.Entities[name]
	e.Tabs = append(e.Tabs, entityui.Tab{Key: "agent_permissions", Label: tabTitle, Build: p.agentTab})
	ext.Entities[name] = e
}

func (p *Plugin) agentTab(tc entityui.TabContext) (component.Component, error) {
	return appui.NewContextComponent(func(ctx context.Context) render.HTML {
		unavailable := paragraph(noAccess.Text(ctx))
		r := appui.RequestFromContext(tc.Ctx)
		id := tc.Record.ID
		if r == nil || !agentID.MatchString(id) {
			return unavailable
		}
		ctx, ok := p.browserSession(r.WithContext(tc.Ctx))
		if !ok {
			return unavailable
		}
		s, err := p.record(ctx, id)
		if err != nil {
			return unavailable
		}
		return p.summary(ctx, s, auth.GetCurrentUser(ctx).GetID())
	}), nil
}

func (p *Plugin) record(ctx context.Context, id string) (screen, error) {
	user := auth.GetCurrentUser(ctx).GetID()
	tx, err := p.DB.BeginTx(ctx, nil)
	if err != nil {
		return screen{}, hidden
	}
	defer tx.Rollback()
	viewer, err := p.Directory.Viewer(ctx, tx, user)
	if err != nil {
		return screen{}, hidden
	}
	v, err := p.load(ctx, tx, viewer.Company, id)
	if err != nil || (!viewer.Admin && v.Owner != user) {
		return screen{}, hidden
	}
	events, err := history(ctx, tx, v)
	if err != nil {
		return screen{}, hidden
	}
	return screen{View: v, Events: events}, tx.Commit()
}

func (p *Plugin) summary(ctx context.Context, s screen, user string) render.HTML {
	v := s.View
	items := []render.HTML{paragraph(responsible.Text(ctx, map[string]any{"owner": v.Owner, "resource": v.Resource}))}
	for _, o := range v.Options {
		state := notGranted.Text(ctx)
		if o.Granted {
			state = granted.Text(ctx)
		} else if !o.Allowed {
			state = o.reasonText(ctx)
		}
		items = append(items, paragraph(o.Label+" · "+state))
	}
	if v.Owner == user {
		items = append(items, ui.Link(ui.LinkConfig{Text: manage.Text(ctx), Href: p.manager.Config().BasePath + "/agents/" + v.AgentID + "/permissions"}))
	}
	items = append(items, ui.Card(ui.CardConfig{Heading: recent.Text(ctx)}, s.eventList(ctx)))
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD}, items...)
}
