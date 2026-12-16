package main

import (
	"context"
	"fmt"
	"strconv"

	uiapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	ui "github.com/DonaldMurillo/gofastr/framework/ui"
)

// HomeScreen lists the projects the viewer can read, each with its
// progress.
type HomeScreen struct {
	component.ContextOnly
	csrfHead
}

func (s *HomeScreen) Load(ctx context.Context) error { s.setCSRF(ctx); return nil }

func (s *HomeScreen) ScreenTitle(context.Context) string { return "Projects" }

func (s *HomeScreen) RenderCtx(ctx context.Context) render.HTML {
	r := readsFor(ctx)
	projects, err := r.projects()
	if err != nil {
		return ui.Callout(ui.CalloutConfig{Title: "Your projects could not be read", Variant: ui.StatusDanger})
	}
	cards := make([]render.HTML, 0, len(projects))
	for _, p := range projects {
		done, total, err := r.progress(p.ID)
		if err != nil {
			continue
		}
		cards = append(cards, ui.Card(ui.CardConfig{
			Heading:      p.Name,
			HeadingHref:  projectPath(p.ID),
			Description:  teamName(ctx, p.TeamID) + " · " + p.Key,
			HeadingLevel: 2,
		}, ui.Progress(ui.ProgressConfig{
			Value: float64(done), Max: float64(max(total, 1)),
			Label: p.Name + " progress", ShowLabel: true,
			Description: fmt.Sprintf("%d of %d done", done, total),
		})))
	}
	body := render.HTML(ui.Grid(ui.GridConfig{Min: "18rem", Gap: ui.GapMD}, cards...))
	if len(cards) == 0 {
		body = ui.EmptyState(ui.EmptyStateConfig{Title: "No projects yet", Description: "Projects appear here once a team lead adds you to their team.", HeadingLevel: 2})
	}
	return ui.Stack(ui.StackConfig{Gap: ui.GapLG},
		ui.PageHeader(ui.PageHeaderConfig{Title: "Projects", Subtitle: "Projects of the teams you belong to."}),
		body,
	)
}

// TeamsScreen lists the viewer's teams and their members. A team's lead
// can add a person they can see, or remove a member.
type TeamsScreen struct {
	component.ContextOnly
	csrfHead
}

func (s *TeamsScreen) Load(ctx context.Context) error { s.setCSRF(ctx); return nil }

func (s *TeamsScreen) ScreenTitle(context.Context) string { return "Teams" }

func (s *TeamsScreen) RenderCtx(ctx context.Context) render.HTML {
	r := readsFor(ctx)
	teams, err := r.teams()
	if err != nil {
		return ui.Callout(ui.CalloutConfig{Title: "Your teams could not be read", Variant: ui.StatusDanger})
	}
	people, err := r.people()
	if err != nil {
		return ui.Callout(ui.CalloutConfig{Title: "Your teams could not be read", Variant: ui.StatusDanger})
	}
	me := viewerID(ctx)
	cards := make([]render.HTML, 0, len(teams))
	for _, t := range teams {
		cards = append(cards, teamCard(ctx, t, people, me))
	}
	return ui.Stack(ui.StackConfig{Gap: ui.GapLG},
		ui.PageHeader(ui.PageHeaderConfig{Title: "Teams", Subtitle: "You see the projects of every team you are on."}),
		noticeCallout(uiapp.QueryFromContext(ctx)),
		ui.Grid(ui.GridConfig{Min: "20rem", Gap: ui.GapMD}, cards...),
	)
}

func teamCard(ctx context.Context, t team, people map[string]person, me string) render.HTML {
	lead := false
	members := map[string]bool{}
	for _, m := range t.Members {
		members[m.UserID] = true
		lead = lead || (m.UserID == me && m.Role == "lead")
	}
	items := make([]ui.DetailItem, 0, len(t.Members))
	for _, m := range t.Members {
		value := []render.HTML{ui.StatusBadge(ui.StatusBadgeConfig{Label: roleLabel(m.Role), Variant: roleVariant(m.Role)})}
		if lead && m.UserID != me {
			value = append(value, membershipForm(ctx, t, m.UserID, "remove", "Remove "+m.Name))
		}
		items = append(items, ui.DetailItem{Label: m.Name, Value: ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM}, value...)})
	}
	body := []render.HTML{ui.DetailList(ui.DetailListConfig{Inline: true, Items: items})}
	if lead {
		var opts []ui.SelectOption
		for _, p := range people {
			if !members[p.ID] {
				opts = append(opts, ui.SelectOption{Value: p.ID, Text: p.Name})
			}
		}
		if len(opts) > 0 {
			body = append(body, ui.Form(ui.FormConfig{
				Ctx: ctx, Action: "/commands/teams/" + t.ID + "/members", SubmitLabel: "Add to " + t.Name,
				ID: "add-" + t.ID,
			},
				ui.Select(ui.SelectConfig{Ctx: ctx, Name: "user_id", Label: "Person", Options: opts, ID: "add-user-" + t.ID}),
				hidden("action", "add"), hidden("v", strconv.Itoa(t.Version)), hidden("return", "/teams"),
			))
		}
	}
	return ui.Card(ui.CardConfig{Heading: t.Name, HeadingLevel: 2, ExtraAttrs: html.Attrs{"data-test": "team-" + t.Name}}, body...)
}

// membershipForm is one membership command as a one-button form.
func membershipForm(ctx context.Context, t team, userID, action, label string) render.HTML {
	return ui.Form(ui.FormConfig{
		Ctx: ctx, Action: "/commands/teams/" + t.ID + "/members", HideSubmit: true,
	},
		hidden("user_id", userID), hidden("action", action), hidden("v", strconv.Itoa(t.Version)), hidden("return", "/teams"),
		ui.Button(ui.ButtonConfig{Ctx: ctx, Label: "Remove", AriaLabel: label, Type: "submit", Variant: ui.ButtonGhost}),
	)
}

func hidden(name, value string) render.HTML {
	return html.Input(html.InputConfig{Type: "hidden", Name: name, Value: value})
}

func roleLabel(r string) string {
	if r == "lead" {
		return "Lead"
	}
	return "Member"
}

func roleVariant(r string) ui.StatusVariant {
	if r == "lead" {
		return ui.StatusInfo
	}
	return ui.StatusNeutral
}
