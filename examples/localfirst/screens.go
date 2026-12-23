package main

import (
	"context"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/battery/localfirst"
	uiapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entityui"
	"github.com/DonaldMurillo/gofastr/framework/live"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func registerScreens(app *framework.App, site *uiapp.App, records *entityui.UI, offline *localfirst.Battery) {
	lv := app.Live()
	mine := lv.Channel("person/{user_id}", func(ctx context.Context, p live.Params) (live.Audience, error) {
		if p["user_id"] != viewer(ctx) {
			return live.Deny, nil
		}
		return "self", nil
	}).From("tasks", "user_id").From("lists", "user_id")
	list := func(status, heading string) func(context.Context, live.Params) (render.HTML, error) {
		return func(ctx context.Context, _ live.Params) (render.HTML, error) {
			return records.List("tasks").Key(status).Where("status", status).Base("/tasks").
				Heading(heading, 2).NoCreate().Embedded().RenderCtx(ctx), nil
		}
	}
	toDo := lv.Region("to-do", list("to_do", "To do"), mine)
	done := lv.Region("done", list("done", "Done"), mine)

	site.Register("/sign-in", &signInScreen{}, uiapp.NewLayout("signed-out", uiapp.LayoutSpec{},
		func(_ context.Context, l *uiapp.LayoutTree) render.HTML { return l.Primary() }))

	signedIn := uiapp.NewScreenGroup("/", shell(offline), auth.SessionPolicy(auth.WithRedirect("/sign-in"))).Standalone()
	add := func(path, title string, draw func(ctx context.Context, id string) render.HTML) {
		signedIn.Screen(uiapp.NewScreen(path, &screen{title: title, draw: draw}).WithTitle(title), nil)
	}
	tasks := func(ctx context.Context, _ string) render.HTML {
		who := live.Params{"user_id": viewer(ctx)}
		return ui.Stack(ui.StackConfig{Gap: ui.GapXL},
			ui.PageHeader(ui.PageHeaderConfig{Title: "Tasks",
				Actions: ui.LinkButton(ui.LinkButtonConfig{Label: "New task", Href: "/tasks/create", Variant: ui.ButtonPrimary})}),
			toDo.Render(ctx, who), done.Render(ctx, who))
	}
	add("/", "Tasks", tasks)
	add("/tasks", "Tasks", tasks)
	add("/tasks/create", "New task", func(ctx context.Context, _ string) render.HTML {
		return records.Create("tasks").Base("/tasks").RenderCtx(ctx)
	})
	add("/tasks/{id}", "Task", func(ctx context.Context, id string) render.HTML {
		return records.Record("tasks", id).Base("/tasks").Delete().RenderCtx(ctx)
	})
	add("/lists", "Lists", func(ctx context.Context, _ string) render.HTML {
		return records.List("lists").Base("/lists").RenderCtx(ctx)
	})
	add("/lists/create", "New list", func(ctx context.Context, _ string) render.HTML {
		return records.Create("lists").Base("/lists").RenderCtx(ctx)
	})
	add("/lists/{id}", "List", func(ctx context.Context, id string) render.HTML {
		return records.Record("lists", id).Base("/lists").Delete().RelatedAt("tasks", "/tasks").RenderCtx(ctx)
	})
	signedIn.Screen(uiapp.NewScreen("/changes", localfirst.ChangesScreen(offline)), nil)
	site.Router.ScreenGroup(signedIn)
}

func viewer(ctx context.Context) string {
	if u := auth.GetCurrentUser(ctx); u != nil {
		return u.GetID()
	}
	return ""
}

func shell(offline *localfirst.Battery) *uiapp.Layout {
	return uiapp.NewLayout("shell", uiapp.LayoutSpec{}, func(ctx context.Context, l *uiapp.LayoutTree) render.HTML {
		email := ""
		if u := auth.GetCurrentUser(ctx); u != nil {
			email = u.GetEmail()
		}
		return ui.Container(ui.ContainerConfig{Width: ui.ContainerPage, Pad: ui.ContainerPadPage},
			ui.Stack(ui.StackConfig{Gap: ui.GapLG},
				ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyBetween},
					html.Nav(html.NavConfig{Label: "Main"}, ui.Cluster(ui.ClusterConfig{},
						ui.Link(ui.LinkConfig{Text: "Tasks", Href: "/"}), ui.Link(ui.LinkConfig{Text: "Lists", Href: "/lists"}))),
					ui.Cluster(ui.ClusterConfig{},
						offline.Status(ctx), ui.Muted(render.Text(email)), ui.SignOut(ui.SignOutConfig{Ctx: ctx}))),
				l.Primary()))
	})
}

type screen struct {
	component.ContextOnly
	title string
	draw  func(ctx context.Context, id string) render.HTML
	id    string
}

func (s *screen) SetParams(p map[string]string)             { s.id = p["id"] }
func (s *screen) ScreenTitle(context.Context) string        { return s.title }
func (s *screen) RenderCtx(ctx context.Context) render.HTML { return s.draw(ctx, s.id) }

// signInScreen has one form for each demo account.
type signInScreen struct{ component.ContextOnly }

func (*signInScreen) ScreenTitle(context.Context) string { return "Sign in" }

func (*signInScreen) RenderCtx(ctx context.Context) render.HTML {
	next := handler.SafeRelativePathOr(uiapp.QueryFromContext(ctx).Get("next"), "/")
	var forms []render.HTML
	for _, u := range demoUsers {
		var fields []render.HTML
		for _, f := range [][2]string{{"email", u.Email}, {"password", demoPassword}, {"next", next}} {
			fields = append(fields, html.Input(html.InputConfig{Type: "hidden", Name: f[0], Value: f[1]}))
		}
		forms = append(forms, ui.Form(ui.FormConfig{Ctx: ctx, Action: "/auth/login",
			SubmitLabel: "Continue as " + u.Name, SubmitFullWidth: true}, fields...))
	}
	return ui.Container(ui.ContainerConfig{Width: ui.ContainerNarrow, Pad: ui.ContainerPadPage},
		ui.AuthCard(ui.AuthCardConfig{
			Title:  "Sign in",
			Notice: ui.Muted(render.Text("Two demo accounts. Signing in needs a connection. After that the tasks are in this browser too.")),
			Body:   ui.Stack(ui.StackConfig{Gap: ui.GapSM}, forms...),
		}))
}
