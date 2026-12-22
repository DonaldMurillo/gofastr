package main

import (
	"context"
	"net/http"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/entityui"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

// crudSection is one entity with list, create and record screens.
type crudSection struct {
	entity, plural, singular string
	related                  []string
}

var crudSections = []crudSection{
	{"jobs", "Jobs", "Job", []string{"job_notes", "job_files"}},
	{"customers", "Customers", "Customer", []string{"sites", "jobs"}},
	{"sites", "Sites", "Site", []string{"jobs"}},
	{"technicians", "Technicians", "Technician", []string{"jobs"}},
	{"job_notes", "Notes", "Note", nil},
	{"job_files", "Files", "File", nil},
	{"emails", "Emails", "Email", nil},
}

type entityScreen struct {
	component.ContextOnly
	ui      *entityui.UI
	section crudSection
	mode    string
	id      string
}

func (s *entityScreen) SetParams(p map[string]string) { s.id = p["id"] }
func (s *entityScreen) ScreenType() app.ScreenType    { return app.ScreenPage }
func (s *entityScreen) ScreenDescription(context.Context) string {
	return s.section.plural + " for your company."
}

func (s *entityScreen) ScreenTitle(context.Context) string {
	switch s.mode {
	case "list":
		return s.section.plural
	case "create":
		return "New " + strings.ToLower(s.section.singular)
	}
	return s.section.singular
}

func (s *entityScreen) RenderCtx(ctx context.Context) render.HTML {
	base := "/" + s.section.entity
	var body render.HTML
	switch s.mode {
	case "list":
		list := s.ui.List(s.section.entity).Base(base).Delete()
		if s.section.entity == "emails" {
			list = s.ui.List("emails").Base(base).NoCreate().NoLinks()
		}
		body = list.RenderCtx(ctx)
	case "create":
		body = s.ui.Create(s.section.entity).Base(base).RenderCtx(ctx)
	default:
		rec := s.ui.Record(s.section.entity, s.id).Base(base).Delete()
		for _, rel := range s.section.related {
			rec = rec.RelatedAt(rel, "/"+rel)
		}
		if s.section.entity == "jobs" && !access.Can(ctx, "jobs:write") {
			rec = rec.Omit("title", "customer_id", "site_id", "technician_id", "scheduled_for")
		}
		body = rec.RenderCtx(ctx)
	}
	return ui.Stack(ui.StackConfig{Gap: ui.GapXL}, body)
}

func registerCRUDScreens(fwApp *framework.App, site *app.App, eui *entityui.UI) {
	for _, sec := range crudSections {
		base := "/" + sec.entity
		add := func(path, mode string, permission access.Permission) {
			site.RegisterScreen(app.NewScreen(path, &entityScreen{ui: eui, section: sec, mode: mode}).WithPolicy(permissionPolicy(permission)), nil)
		}
		add(base, "list", access.Permission(sec.entity+":read"))
		if sec.entity == "emails" {
			continue
		}
		add(base+"/create", "create", createPermission(sec.entity))
		add(base+"/{id}", "record", access.Permission(sec.entity+":read"))
	}
	fwApp.Use(invalidateOnWrite)
}

func createPermission(entity string) access.Permission {
	if entity == "job_files" || entity == "job_notes" {
		return access.Permission(entity + ":create")
	}
	return access.Permission(entity + ":write")
}

// invalidateOnWrite evicts cached screens after any API write.
func invalidateOnWrite(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead && strings.HasPrefix(r.URL.Path, "/api/") {
			ui.InvalidateScreens(w, "*")
		}
		next.ServeHTTP(w, r)
	})
}
