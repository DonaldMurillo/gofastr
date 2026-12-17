package main

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/live"
)

// What stays current on an open page. A project page joins the
// project's channel; its join reads the project as the viewer, so only
// a member of the project's team follows it. Each region re-renders as
// its viewer through App.Reader when the channel is bumped, so a sync
// never shows a row the viewer's gates refuse.

// The App's live channel, fields, mutations and regions. registerLive
// sets them on the one running App (theApp).
var (
	// projectChannel is bumped by every write to one of the project's
	// issues, to the project itself, and to any blocker link: a link can
	// join issues of two projects.
	projectChannel *live.Channel

	statusLive, priorityLive *live.Field

	// statusMutation and priorityMutation set an issue's status and
	// priority; each writes only its own field.
	statusMutation, priorityMutation *live.Mutation

	progressLive, issueListLive, boardLive, issueDetailLive *live.Region
)

// joinProject admits a viewer who can read the project: a member of its
// team. Anyone else, the anonymous viewer included, is denied.
func joinProject(ctx context.Context, p live.Params) (live.Audience, error) {
	if _, err := readsFor(ctx).project(p["project_id"]); err != nil {
		return live.Deny, nil
	}
	return "member", nil
}

// registerLive registers the channel, the fields, the mutations and the
// regions on app. Every region below is rendered with a project_id
// param, which names the address of the channel it follows.
func registerLive(app *framework.App) {
	lv := app.Live()
	projectChannel = lv.Channel("project/{project_id}", joinProject).
		From("issues", "project_id").
		FromMap("projects", map[string]string{"id": "project_id"}).
		From("issue_links")
	// A membership change reruns the joins of the member's streams, so a
	// viewer removed from a team stops following its projects.
	lv.RecheckOn("team_memberships", "user_id")

	statusLive = lv.Field("issues", "status", func(_ context.Context, row map[string]any) render.HTML {
		return statusBadge(str(row["status"]))
	})
	priorityLive = lv.Field("issues", "priority", func(_ context.Context, row map[string]any) render.HTML {
		return priorityBadge(str(row["priority"]))
	})
	statusMutation = statusLive.Mutation("issue-status", setIssueField)
	priorityMutation = priorityLive.Mutation("issue-priority", setIssueField)

	progressLive = lv.Region("progress", progressRegion, projectChannel)
	issueListLive = lv.Region("issue-list", issueListRegion, projectChannel)
	boardLive = lv.Region("board", boardRegion, projectChannel)
	// The detail shows the issue's blockers too, so it re-reads on every
	// bump of the project rather than only on its own record's.
	issueDetailLive = lv.Region("issue-detail", issueDetailRegion, projectChannel)
}
