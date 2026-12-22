// Package notes is the app: one entity and its screens. The server and the
// browser worker both build it from here; nothing in it knows which it is.
package notes

import (
	"context"
	"database/sql"
	"net/http"

	appui "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entityui"
	"github.com/DonaldMurillo/gofastr/framework/owner"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

type user struct{ id string }

func (u user) GetID() string      { return u.id }
func (u user) GetEmail() string   { return u.id + "@example.test" }
func (u user) GetRoles() []string { return nil }

const Owner = "demo-user"

func UserCtx(ctx context.Context) context.Context { return handler.SetUser(ctx, user{Owner}) }

type list struct {
	component.ContextOnly
	ui    *entityui.UI
	where string
}

func (s *list) ScreenTitle(context.Context) string       { return "Notes" }
func (s *list) ScreenDescription(context.Context) string { return "Notes" }
func (s *list) RenderCtx(ctx context.Context) render.HTML {
	return ui.Stack(ui.StackConfig{}, render.Text("Rendered by: "+s.where),
		s.ui.List("notes").Base("/notes").RenderCtx(ctx))
}

type record struct {
	component.ContextOnly
	ui *entityui.UI
	id string
}

func (s *record) SetParams(p map[string]string)            { s.id = p["id"] }
func (s *record) ScreenTitle(context.Context) string       { return "Note" }
func (s *record) ScreenDescription(context.Context) string { return "A note" }
func (s *record) RenderCtx(ctx context.Context) render.HTML {
	return s.ui.Record("notes", s.id).Base("/notes").Delete().RenderCtx(ctx)
}

type create struct {
	component.ContextOnly
	ui *entityui.UI
}

func (s *create) ScreenTitle(context.Context) string       { return "New note" }
func (s *create) ScreenDescription(context.Context) string { return "New note" }
func (s *create) RenderCtx(ctx context.Context) render.HTML {
	return s.ui.Create("notes").Base("/notes").RenderCtx(ctx)
}

// Build assembles the app on db. where is printed on the list page.
func Build(db *sql.DB, secret, where string, opts ...uihost.Option) *framework.App {
	owner.SetExtractor(func(ctx context.Context) (any, bool) {
		if u, ok := handler.GetUser(ctx); ok {
			if u, ok := u.(user); ok {
				return u.id, true
			}
		}
		return nil, false
	})
	app := framework.NewApp(framework.WithDB(db), framework.WithSecret(secret),
		framework.WithConfig(framework.AppConfig{Name: "notes", APIPrefix: "api", DisableSignalHandling: true}))
	app.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(UserCtx(r.Context())))
		})
	})
	app.Entity("notes", framework.EntityConfig{
		Scope:        &framework.ScopeConfig{OwnerField: "user_id", SoftDelete: true},
		SearchFields: []string{"title", "body"},
		Display: &framework.DisplayConfig{
			Singular: "Note", Plural: "Notes", TitleFields: []string{"title"},
			Columns: []string{"title", "updated_at"},
			Fields:  map[string]framework.FieldDisplay{"user_id": {Omit: true}},
		},
		Fields: []schema.Field{
			{Name: "user_id", Type: schema.String},
			{Name: "title", Type: schema.String, Required: true, Max: new(200.0)},
			{Name: "body", Type: schema.Text},
		},
	})
	site := appui.NewApp("notes")
	layout := appui.NewLayout("app", appui.LayoutSpec{}, func(_ context.Context, l *appui.LayoutTree) render.HTML {
		return ui.Container(ui.ContainerConfig{Width: ui.ContainerPage, Pad: ui.ContainerPadPage}, l.Primary())
	})
	eui := app.EntityUI(entityui.Extensions{})
	site.Register("/", &list{ui: eui, where: where}, layout)
	site.Register("/notes", &list{ui: eui, where: where}, layout)
	site.Register("/notes/create", &create{ui: eui}, layout)
	site.Register("/notes/{id}", &record{ui: eui}, layout)
	app.Mount(uihost.New(site, opts...))
	return app
}
