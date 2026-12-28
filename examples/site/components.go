package main

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/examples/site/docpage"
	"github.com/DonaldMurillo/gofastr/framework/gallery"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

type componentEntry = gallery.Entry
type kanbanCard = gallery.KanbanCard
type kanbanColumn = gallery.KanbanColumn
type optimisticNote = gallery.OptimisticNote

var (
	componentCatalog       = gallery.Catalog
	initialKanbanColumns   = gallery.InitialKanbanColumns
	initialOptimisticNotes = gallery.InitialOptimisticNotes
	componentPkg           = gallery.PkgForSlug
)

func (sess *demoState) columnByID(id string) (int, *kanbanColumn) {
	for i := range sess.kanban {
		if sess.kanban[i].ID == id {
			return i, &sess.kanban[i]
		}
	}
	return -1, nil
}

func resetKanbanBoard()     { resetDemoSessions() }
func resetOptimisticNotes() { resetDemoSessions() }

func kanbanDemo(ctx context.Context) render.HTML {
	sess := demoStateRead(ctx)
	sess.mu.Lock()
	defer sess.mu.Unlock()
	return gallery.RenderKanbanBoard(sess.kanban, sess.kanbanVer)
}

type ComponentShowcaseScreen struct{ Entry componentEntry }

func (s *ComponentShowcaseScreen) ScreenTitle(context.Context) string       { return s.Entry.Name }
func (s *ComponentShowcaseScreen) ScreenDescription(context.Context) string { return s.Entry.Desc }
func (s *ComponentShowcaseScreen) ScreenType() app.ScreenType               { return app.ScreenPage }
func (s *ComponentShowcaseScreen) Render() render.HTML                      { return s.RenderCtx(context.Background()) }

func (s *ComponentShowcaseScreen) crumbs(ctx context.Context) render.HTML {
	group := groupForComponent(s.Entry.Slug)
	return docpage.Crumbs(ctx, "Components", []ui.Crumb{
		{Text: "Components", Href: "/components/"},
		{Text: group.Name, Href: "/components/#" + group.ID},
		{Text: s.Entry.Name, Current: true},
	})
}

func (s *ComponentShowcaseScreen) RenderCtx(ctx context.Context) render.HTML {
	if s.Entry.Slug == "datatable" {
		return invoiceGuide(ctx)
	}
	return componentGuides[s.Entry.Slug].render(ctx, s)
}

func (s *ComponentShowcaseScreen) registeredBehaviorSection() render.HTML {
	if s.Entry.Slug != "button" {
		return ""
	}
	return ui.Section(ui.SectionConfig{
		Heading: "Registered behaviour", Compact: true,
		Description: "This button's behaviour is registered by the site itself with registry.RegisterBehavior and demand-loaded by the runtime when it sees the data-site-ping marker. It counts pings in the browser and sends no request.",
	}, ui.Cluster(ui.ClusterConfig{Align: ui.AlignCenter},
		ui.Button(ui.ButtonConfig{
			Label: "Ping", ID: "site-ping-btn",
			ExtraAttrs: html.Attrs{"data-site-ping": "1", "data-cui-prefetch": "site-ping", "aria-pressed": "false"},
		}),
		html.Span(html.TextConfig{ExtraAttrs: html.Attrs{"data-site-ping-count": "", "role": "status"}}, render.Text("No pings yet")),
	))
}
