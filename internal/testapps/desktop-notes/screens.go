package main

import (
	"context"
	"fmt"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
	desktopui "github.com/DonaldMurillo/gofastr/battery/desktop/ui"
	appui "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entityui"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

type notesListScreen struct {
	component.ContextOnly
	ui *entityui.UI
}

func (s *notesListScreen) ScreenTitle(ctx context.Context) string       { return "Notes" }
func (s *notesListScreen) ScreenDescription(ctx context.Context) string { return "Local-first notes" }

func (s *notesListScreen) RenderCtx(ctx context.Context) render.HTML {
	return s.ui.List("notes").Base("/notes").RenderCtx(ctx)
}

type noteDetailScreen struct {
	component.ContextOnly
	ch    *crud.CrudHandler
	ui    *entityui.UI
	id    string
	title string
}

func (s *noteDetailScreen) SetParams(p map[string]string) { s.id = p["id"] }

func (s *noteDetailScreen) Load(ctx context.Context) error {
	s.title = "Note"
	row, err := s.ch.GetOne(ctx, s.id, nil)
	if err != nil || row == nil {
		return nil
	}
	if v, present := row["title"]; present {
		t, ok := v.(string)
		if !ok {
			return fmt.Errorf("desktop-notes: title column is %T, want string", v)
		}
		if t != "" {
			s.title = t
		}
	}
	return nil
}

func (s *noteDetailScreen) ScreenTitle(ctx context.Context) string       { return s.title }
func (s *noteDetailScreen) ScreenDescription(ctx context.Context) string { return "A note" }

func (s *noteDetailScreen) RenderCtx(ctx context.Context) render.HTML {
	return s.ui.Record("notes", s.id).Base("/notes").Delete().RenderCtx(ctx)
}

type noteCreateScreen struct {
	component.ContextOnly
	ui *entityui.UI
}

func (s *noteCreateScreen) ScreenTitle(ctx context.Context) string       { return "New note" }
func (s *noteCreateScreen) ScreenDescription(ctx context.Context) string { return "Create a note" }

func (s *noteCreateScreen) RenderCtx(ctx context.Context) render.HTML {
	return s.ui.Create("notes").Base("/notes").RenderCtx(ctx)
}

type quickNoteScreen struct {
	component.ContextOnly
}

func (s *quickNoteScreen) ScreenTitle(ctx context.Context) string { return "Quick note" }
func (s *quickNoteScreen) ScreenDescription(ctx context.Context) string {
	return "The floating quick-note widget"
}

func (s *quickNoteScreen) RenderCtx(ctx context.Context) render.HTML {
	header := ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter},
		html.Div(html.DivConfig{ExtraAttrs: html.Attrs{"data-cui-window-drag": ""}},
			render.Text("Quick note")),
		ui.Spacer(),
		ui.Button(ui.ButtonConfig{
			Label:      "Close",
			AriaLabel:  "Close the quick note widget",
			Variant:    ui.ButtonGhost,
			ExtraAttrs: html.Attrs{"data-notes-widget-close": ""},
		}),
	)
	form := ui.Form(ui.FormConfig{
		Action:      "/api/notes",
		Method:      "POST",
		SubmitLabel: "Add note",
		Ctx:         ctx,
		ExtraAttrs:  interactive.Post("/api/notes").OnSuccess(interactive.ResetForm()).Attrs(),
	}, ui.FormField(ui.FormFieldConfig{
		Label: "Note",
		For:   "widget-note-title",
		Input: func(fc headless.FieldControl) render.HTML {
			return ui.Control(ui.ControlConfig{
				Field:       fc,
				Type:        "text",
				Name:        "title",
				Placeholder: "What is on your mind?",
			})
		},
	}))
	return ui.Card(ui.CardConfig{Header: header}, form)
}

func buildSite(app *framework.App, d *desktop.Battery) (*appui.App, error) {
	site := appui.NewApp("desktop-notes")
	layout := containerLayout("app")

	notesUI := app.EntityUI(entityui.Extensions{})
	notes := app.MustCrudHandler("notes")

	site.Register("/", &notesListScreen{ui: notesUI}, layout)
	site.Register("/notes", &notesListScreen{ui: notesUI}, layout)
	site.Register("/notes/create", &noteCreateScreen{ui: notesUI}, layout)
	site.Register("/notes/{id}", &noteDetailScreen{ch: notes, ui: notesUI}, layout)
	site.Register("/widget", &quickNoteScreen{}, desktopui.WidgetLayout())
	site.Register("/settings", desktop.PreferencesScreen(d, desktop.PreferencesScreenPath("/settings")), layout)
	return site, nil
}

func containerLayout(name string) *appui.Layout {
	return appui.NewLayout(name, appui.LayoutSpec{}, func(_ context.Context, l *appui.LayoutTree) render.HTML {
		return ui.Container(ui.ContainerConfig{Width: ui.ContainerPage, Pad: ui.ContainerPadPage}, l.Primary())
	})
}
