package main

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/live"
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

// The App's live fields, mutations and regions. registerLive sets them
// on the one running App (theApp).
var (
	statusLive, priorityLive *live.Field

	// statusMutation and priorityMutation set an issue's status and
	// priority; each writes only its own field.
	statusMutation, priorityMutation *live.Mutation

	progressLive, issueListLive, boardLive, issueDetailLive *live.Region
)

// registerLive registers the fields, the mutations and the regions on
// app. Every region below is rendered with a param for each By column
// it declares: project_id, or id for the detail.
func registerLive(app *framework.App) {
	lv := app.Live()
	statusLive = lv.Field("issues", "status", func(_ context.Context, row map[string]any) render.HTML {
		return statusBadge(str(row["status"]))
	})
	priorityLive = lv.Field("issues", "priority", func(_ context.Context, row map[string]any) render.HTML {
		return priorityBadge(str(row["priority"]))
	})
	statusMutation = statusLive.Mutation("issue-status", setIssueField)
	priorityMutation = priorityLive.Mutation("issue-priority", setIssueField)

	byProject := viewerDeps(live.On("issues", "project_id"))
	progressLive = lv.Region("progress", progressRegion, byProject...)
	issueListLive = lv.Region("issue-list", issueListRegion, byProject...)
	boardLive = lv.Region("board", boardRegion, byProject...)
	issueDetailLive = lv.Region("issue-detail", issueDetailRegion, viewerDeps(live.On("issues", "id"))...)
}
