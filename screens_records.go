package main

import (
	"context"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/entityui"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

// section is one entity with list, create and record screens.
type section struct {
	entity, path, title, singular string
	related                       []string
}

var sections = []section{
	{"jobs", "/jobs", "Jobs", "Job", []string{"job_notes", "attachments"}},
	{"customers", "/customers", "Customers", "Customer", []string{"sites", "jobs"}},
	{"sites", "/sites", "Sites", "Site", []string{"jobs"}},
	{"technicians", "/technicians", "Technicians", "Technician", []string{"jobs"}},
	{"job_notes", "/notes", "Notes", "Note", nil},
	{"attachments", "/files", "Files", "File", nil},
}

// basePaths maps an entity to the path its screens live at.
func basePaths() map[string]string {
	out := map[string]string{}
	for _, s := range sections {
		out[s.entity] = s.path
	}
	return out
}

func registerRecordScreens(site *app.App, records *entityui.UI) {
	for _, s := range sections {
		gated := func(sc *app.Screen, verb string) *app.Screen {
			return sc.WithPolicy(auth.SessionPolicy()).WithPolicy(memberOnly).WithPolicy(may(access.Permission(s.entity + ":" + verb)))
		}
		site.RegisterScreen(gated(app.NewScreen(s.path, &listScreen{s: s, ui: records}), "read"), nil)
		site.RegisterScreen(gated(app.NewScreen(s.path+"/create", &createScreen{s: s, ui: records}), "create"), nil)
		site.RegisterScreen(gated(app.NewScreen(s.path+"/{id}", &recordScreen{s: s, ui: records}), "read"), nil)
	}
}

type listScreen struct {
	component.ContextOnly
	s  section
	ui *entityui.UI
}

func (l *listScreen) ScreenTitle(context.Context) string       { return l.s.title }
func (l *listScreen) ScreenDescription(context.Context) string { return "" }
func (l *listScreen) ScreenType() app.ScreenType               { return app.ScreenPage }
func (l *listScreen) RenderCtx(ctx context.Context) render.HTML {
	return l.ui.List(l.s.entity).Base(l.s.path).Delete().RenderCtx(ctx)
}

type createScreen struct {
	component.ContextOnly
	s  section
	ui *entityui.UI
}

func (c *createScreen) ScreenTitle(context.Context) string       { return "New " + c.s.singular }
func (c *createScreen) ScreenDescription(context.Context) string { return "" }
func (c *createScreen) ScreenType() app.ScreenType               { return app.ScreenPage }
func (c *createScreen) RenderCtx(ctx context.Context) render.HTML {
	return c.ui.Create(c.s.entity).Base(c.s.path).RenderCtx(ctx)
}

type recordScreen struct {
	component.ContextOnly
	s  section
	ui *entityui.UI
	id string
}

func (r *recordScreen) SetParams(p map[string]string)            { r.id = p["id"] }
func (r *recordScreen) ScreenTitle(context.Context) string       { return r.s.singular }
func (r *recordScreen) ScreenDescription(context.Context) string { return "" }
func (r *recordScreen) ScreenType() app.ScreenType               { return app.ScreenPage }
func (r *recordScreen) RenderCtx(ctx context.Context) render.HTML {
	paths := basePaths()
	b := r.ui.Record(r.s.entity, r.id).Base(r.s.path).Delete()
	if r.s.entity == "jobs" && !seesWholeCompany(ctx) {
		b = b.Omit("title", "customer_id", "site_id", "technician_id", "scheduled_for")
	}
	for _, rel := range r.s.related {
		b = b.RelatedAt(rel, paths[rel])
	}
	if isAdmin(ctx) {
		b = b.Activity()
	}
	if r.s.entity == "jobs" && access.Can(ctx, "emails:read") {
		b = b.RelatedAt("emails", "")
	}
	return ui.Stack(ui.StackConfig{Gap: ui.GapLG}, b.RenderCtx(ctx))
}
