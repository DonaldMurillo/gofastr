package main

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/live"
	ui "github.com/DonaldMurillo/gofastr/framework/ui"
)

// What stays current on an open page. Each region re-renders as its
// viewer through App.Reader when a dependency changes, so a sync never
// shows a row the viewer's gates refuse.

// viewerDeps are what every project region reads: the project's issues,
// the blocker links, and the viewer's own memberships, which decide
// which projects and blockers they can see at all.
func viewerDeps(extra ...live.Dep) []live.Dep {
	return append([]live.Dep{
		live.On("issue_links"),
		live.OnActor("team_memberships", "user_id"),
	}, extra...)
}

var (
	statusLive = live.NewField("issues", "status", func(_ context.Context, row map[string]any) render.HTML {
		return statusBadge(str(row["status"]))
	})
	priorityLive = live.NewField("issues", "priority", func(_ context.Context, row map[string]any) render.HTML {
		return priorityBadge(str(row["priority"]))
	})

	// issueFieldMutation sets an issue's priority or status.
	issueFieldMutation = live.NewMutation("issue-field", setIssueField)

	progressLive    = live.NewRegion("progress", progressRegion, viewerDeps(live.On("issues", "project_id"))...)
	issueListLive   = live.NewRegion("issue-list", issueListRegion, viewerDeps(live.On("issues", "project_id"))...)
	boardLive       = live.NewRegion("board", boardRegion, viewerDeps(live.On("issues", "project_id"))...)
	issueDetailLive = live.NewRegion("issue-detail", issueDetailRegion, viewerDeps(live.On("issues", "id"))...)
)

// lostAccess is what a project region shows once its viewer can no
// longer read the project, such as after leaving the team.
func lostAccess() render.HTML {
	return ui.Callout(ui.CalloutConfig{Title: "You no longer have access to this project", Variant: ui.StatusWarning},
		render.Text("A team lead removed you from its team."))
}
