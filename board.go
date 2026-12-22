package main

import (
	"context"
	"fmt"
	"slices"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/live"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/framework/ui"

	"fieldops/entities"
)

// boardColumns are the states the board shows; cancelled jobs are left out.
var boardColumns = []struct{ status, title string }{
	{entities.StatusNew, "New"},
	{entities.StatusScheduled, "Scheduled"},
	{entities.StatusInProgress, "In progress"},
	{entities.StatusCompleted, "Completed"},
}

const boardLimit = 200

// liveBoard registers the dispatch board. Every open board follows one channel
// per company; each viewer's copy is rendered again with their own access.
func liveBoard(fw *framework.App) *live.Region {
	lv := fw.Live()
	lv.RecheckOn("memberships", "user_id")
	channel := lv.Channel("board", func(ctx context.Context, _ live.Params) (live.Audience, error) {
		if tenant.GetTenantID(ctx) == "" || !access.Can(ctx, "jobs:read") {
			return live.Deny, nil
		}
		return "member", nil
	}).From("jobs").From("customers").From("technicians")

	ent := fw.MustCrudHandler("jobs").Entity
	return lv.Region("board", func(ctx context.Context, _ live.Params) (render.HTML, error) {
		jobs, err := fw.Reader(ctx, "jobs")
		if err != nil {
			return "", err
		}
		rows, err := jobs.List(crud.ListOptions{
			Where:    &filter.Predicate{Field: "status", Op: filter.OpNe, Value: entities.StatusCancelled},
			Sorts:    []filter.ParsedSort{{Field: "updated_at", Desc: true}},
			Includes: []string{"customer", "technician"},
			Limit:    boardLimit,
		})
		if err != nil {
			return "", err
		}
		return drawBoard(ctx, ent, rows), nil
	}, channel)
}

func drawBoard(ctx context.Context, jobs *entity.Entity, rows []map[string]any) render.HTML {
	columns := make([]render.HTML, 0, len(boardColumns))
	for _, col := range boardColumns {
		cards := []render.HTML{}
		for _, job := range rows {
			if job["status"] == col.status {
				cards = append(cards, jobCard(ctx, jobs, job))
			}
		}
		count := len(cards)
		if count == 0 {
			cards = append(cards, ui.Muted(render.Text("No jobs")))
		}
		columns = append(columns, html.Section(html.SectionConfig{Label: col.title, ExtraAttrs: html.Attrs{"data-column": col.status}},
			ui.Stack(ui.StackConfig{Gap: ui.GapSM},
				html.Heading(html.HeadingConfig{Level: 2}, render.Text(fmt.Sprintf("%s (%d)", col.title, count))),
				ui.Stack(ui.StackConfig{Gap: ui.GapSM}, cards...),
			)))
	}
	return ui.Grid(ui.GridConfig{Min: "15rem", Gap: ui.GapLG}, columns...)
}

func jobCard(ctx context.Context, jobs *entity.Entity, job map[string]any) render.HTML {
	id := fmt.Sprint(job["id"])
	name := func(relation, fallback string) string {
		if row, ok := job[relation].(map[string]any); ok {
			return fmt.Sprint(row["name"])
		}
		return fallback
	}
	var moves []render.HTML
	for _, move := range jobs.Config.States.Transitions {
		if !slices.Contains(move.From, fmt.Sprint(job["status"])) || move.Variant == "danger" {
			continue
		}
		if move.Permission != "" && !access.Can(ctx, access.Permission(move.Permission)) {
			continue
		}
		moves = append(moves, ui.Button(ui.ButtonConfig{
			Label: move.Label, AriaLabel: move.Label + ": " + fmt.Sprint(job["title"]), Variant: ui.ButtonSecondary,
			ExtraAttrs: interactive.Post("/api/jobs/" + id + "/transitions/" + move.Key).OnErrorToast("The job did not move").Attrs(),
		}))
	}
	return ui.Card(ui.CardConfig{Heading: fmt.Sprint(job["title"]), HeadingHref: "/jobs/" + id, Article: true,
		Footer: ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM}, moves...)},
		ui.DetailList(ui.DetailListConfig{Inline: true, Items: []ui.DetailItem{
			{Label: "Customer", Value: render.Text(name("customer", "Unknown"))},
			{Label: "Technician", Value: render.Text(name("technician", "Unassigned"))},
		}}))
}

// BoardScreen is the dispatch board.
type BoardScreen struct {
	component.ContextOnly
	board *live.Region
}

func (*BoardScreen) ScreenTitle(context.Context) string       { return "Board" }
func (*BoardScreen) ScreenDescription(context.Context) string { return "" }
func (*BoardScreen) ScreenType() app.ScreenType               { return app.ScreenPage }

func (s *BoardScreen) RenderCtx(ctx context.Context) render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapLG},
		ui.PageHeader(ui.PageHeaderConfig{Title: "Dispatch board", Subtitle: "Changes made by others appear here as they happen."}),
		s.board.Render(ctx, live.Params{}))
}
