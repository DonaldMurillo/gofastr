package main

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/live"
)

// A project page joins its project's channel, whose join admits only members of the project's
// team; each region rerenders as its viewer through App.Reader when the channel is bumped.

var (
	// projectChannel is bumped by writes to the project, its issues and any blocker link.
	projectChannel *live.Channel

	statusLive, priorityLive *live.Field

	statusMutation, priorityMutation *live.Mutation

	progressLive, issueListLive, boardLive, issueDetailLive *live.Region
)

// joinProject admits a viewer who can read the project; anyone else is denied.
func joinProject(ctx context.Context, p live.Params) (live.Audience, error) {
	if _, err := readsFor(ctx).project(p["project_id"]); err != nil {
		return live.Deny, nil
	}
	return "member", nil
}

// Every region renders with a project_id param, the address of the channel it follows.
func registerLive(app *framework.App) {
	lv := app.Live()
	projectChannel = lv.Channel("project/{project_id}", joinProject).
		From("issues", "project_id").
		FromMap("projects", map[string]string{"id": "project_id"}).
		From("issue_links")
	// A membership change reruns its member's joins, so a removed viewer stops following.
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
	// The detail shows blockers too, so it rereads on every project bump, not only its record's.
	issueDetailLive = lv.Region("issue-detail", issueDetailRegion, projectChannel)
}
