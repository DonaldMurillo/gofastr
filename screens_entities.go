package main

import (
	"context"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/entityui"
)

// entityPages describes the list, create and record screens of one entity.
type entityPages struct {
	entity, base, plural, singular string
	related                        map[string]string
	readOnly                       bool
}

var pages = []entityPages{
	{entity: "jobs", base: "/jobs", plural: "Jobs", singular: "Job", related: map[string]string{"job_notes": "/notes", "job_files": "/attachments"}},
	{entity: "customers", base: "/customers", plural: "Customers", singular: "Customer", related: map[string]string{"sites": "/sites", "jobs": "/jobs"}},
	{entity: "sites", base: "/sites", plural: "Sites", singular: "Site", related: map[string]string{"jobs": "/jobs"}},
	{entity: "technicians", base: "/technicians", plural: "Technicians", singular: "Technician", related: map[string]string{"jobs": "/jobs"}},
	{entity: "job_notes", base: "/notes", plural: "Notes", singular: "Note"},
	{entity: "job_files", base: "/attachments", plural: "Files", singular: "File"},
	{entity: "customer_emails", base: "/emails", plural: "Emails", singular: "Email", readOnly: true},
}

// registerEntityScreens mounts every entity's screens behind a session.
func registerEntityScreens(site *app.App, eui *entityui.UI) {
	for _, p := range pages {
		for path, screen := range map[string]component.Component{
			p.base:             &listScreen{pages: p, eui: eui},
			p.base + "/create": &createScreen{pages: p, eui: eui},
		} {
			if p.readOnly && path != p.base {
				continue
			}
			perm := access.Permission(p.entity + ":read")
			if path != p.base {
				perm = access.Permission(p.entity + ":create")
			}
			site.RegisterScreen(app.NewScreen(path, screen).WithPolicy(auth.SessionPolicy()).WithPolicy(companyPolicy).WithPolicy(needs(perm)), nil)
		}
		site.RegisterScreen(app.NewScreen(p.base+"/{id:uuid}", &recordScreen{pages: p, eui: eui}).WithPolicy(auth.SessionPolicy()).WithPolicy(companyPolicy), nil)
	}
}

type listScreen struct {
	component.ContextOnly
	pages entityPages
	eui   *entityui.UI
}

func (s *listScreen) ScreenTitle(context.Context) string       { return s.pages.plural }
func (s *listScreen) ScreenDescription(context.Context) string { return "" }
func (s *listScreen) ScreenType() app.ScreenType               { return app.ScreenPage }
func (s *listScreen) RenderCtx(ctx context.Context) render.HTML {
	return s.eui.List(s.pages.entity).Base(s.pages.base).Delete().RenderCtx(ctx)
}

type createScreen struct {
	component.ContextOnly
	pages entityPages
	eui   *entityui.UI
}

func (s *createScreen) ScreenTitle(context.Context) string       { return "New " + s.pages.singular }
func (s *createScreen) ScreenDescription(context.Context) string { return "" }
func (s *createScreen) ScreenType() app.ScreenType               { return app.ScreenPage }
func (s *createScreen) RenderCtx(ctx context.Context) render.HTML {
	return s.eui.Create(s.pages.entity).Base(s.pages.base).RenderCtx(ctx)
}

type recordScreen struct {
	component.ContextOnly
	pages entityPages
	eui   *entityui.UI
	id    string
}

func (s *recordScreen) SetParams(p map[string]string)            { s.id = p["id"] }
func (s *recordScreen) ScreenTitle(context.Context) string       { return s.pages.singular }
func (s *recordScreen) ScreenDescription(context.Context) string { return "" }
func (s *recordScreen) ScreenType() app.ScreenType               { return app.ScreenPage }
func (s *recordScreen) RenderCtx(ctx context.Context) render.HTML {
	rec := s.eui.Record(s.pages.entity, s.id).Base(s.pages.base).Delete()
	for name, base := range s.pages.related {
		rec = rec.RelatedAt(name, base)
	}
	if framework.Can(ctx, permAudit) {
		rec = rec.Activity()
	}
	if s.pages.entity == "jobs" && isTechnician(ctx) {
		rec = rec.Omit("title", "description", "customer_id", "site_id", "technician_id", "scheduled_for")
	}
	return rec.RenderCtx(ctx)
}
