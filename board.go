package main

import (
	"context"
	"fmt"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/live"
	"github.com/DonaldMurillo/gofastr/framework/ui"

	"local/fieldops/entities"
)

const boardLaneLimit = 50

type lane struct{ status, title string }

var lanes = []lane{
	{entities.StatusScheduled, "Scheduled"},
	{entities.StatusEnRoute, "En route"},
	{entities.StatusInProgress, "In progress"},
	{entities.StatusCompleted, "Completed"},
}

// newBoard registers one live region per lane on the company's jobs channel.
// Every read goes through a Reader, so a technician's board holds own jobs only.
func newBoard(fw *framework.App) *live.Region {
	lv := fw.Live()
	channel := lv.Channel("dispatch", func(ctx context.Context, _ live.Params) (live.Audience, error) {
		if m, ok := memberFrom(ctx); ok && framework.Can(ctx, "jobs:read") {
			return live.Audience(m.Role), nil
		}
		return live.Deny, nil
	}).From("jobs").From("customers").From("technicians")

	return lv.Region("lane", func(ctx context.Context, p live.Params) (render.HTML, error) {
		jobs, err := fw.Reader(ctx, "jobs")
		if err != nil {
			return "", err
		}
		inLane := &filter.Predicate{Field: "status", Op: filter.OpEq, Value: p["status"]}
		total, err := jobs.Count(crud.ListOptions{Where: inLane})
		if err != nil {
			return "", err
		}
		rows, err := jobs.List(crud.ListOptions{
			Where: inLane, Limit: boardLaneLimit, Includes: []string{"customer", "technician"},
			Sorts: []filter.ParsedSort{{Field: "updated_at", Desc: true}},
		})
		if err != nil {
			return "", err
		}
		cards := make([]render.HTML, 0, len(rows)+1)
		for _, row := range rows {
			cards = append(cards, jobCard(ctx, row))
		}
		if len(rows) == 0 {
			cards = append(cards, ui.Muted(render.Text("No jobs")))
		}
		return ui.Section(ui.SectionConfig{Heading: fmt.Sprintf("%s (%d)", p["title"], total), ID: "lane-" + p["status"], Compact: true},
			ui.Stack(ui.StackConfig{Gap: ui.GapSM}, cards...)), nil
	}, channel)
}

func jobCard(ctx context.Context, row map[string]any) render.HTML {
	id, status := fmt.Sprint(row["id"]), fmt.Sprint(row["status"])
	var moves []render.HTML
	for _, t := range entities.JobStates.Transitions {
		if !canMove(ctx, t.From, status, t.Permission) || t.Variant == "danger" {
			continue
		}
		moves = append(moves, ui.Button(ui.ButtonConfig{
			Label: t.Label, Size: ui.ButtonSizeSmall, Variant: ui.ButtonSecondary,
			Action: interactive.Post("/api/jobs/" + id + "/transitions/" + t.Key).WithBody("{}").
				OnSuccessToast("Job updated").OnErrorToast("Could not update this job"),
		}))
	}
	who := relatedText(row, "technician", "name")
	if who == "" {
		who = "Unassigned"
	}
	return ui.Card(ui.CardConfig{
		Heading: fmt.Sprint(row["title"]), HeadingHref: "/jobs/" + id, HeadingLevel: 3, Article: true,
		Footer: ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM}, moves...),
	}, ui.Stack(ui.StackConfig{Gap: ui.GapXS}, related(row, "customer", "name"), ui.Muted(render.Text(who))))
}

// BoardScreen is the live dispatch board.
type BoardScreen struct {
	component.ContextOnly
	lane *live.Region
}

func (s *BoardScreen) ScreenTitle(context.Context) string       { return "Dispatch board" }
func (s *BoardScreen) ScreenDescription(context.Context) string { return "" }
func (s *BoardScreen) ScreenType() app.ScreenType               { return app.ScreenPage }

func (s *BoardScreen) RenderCtx(ctx context.Context) render.HTML {
	columns := make([]render.HTML, 0, len(lanes))
	for _, l := range lanes {
		columns = append(columns, s.lane.Render(ctx, live.Params{"status": l.status, "title": l.title}))
	}
	return ui.Stack(ui.StackConfig{Gap: ui.GapLG},
		ui.PageHeader(ui.PageHeaderConfig{Title: "Dispatch board", Subtitle: "Changes from everyone in your company appear here as they happen."}),
		ui.Grid(ui.GridConfig{Min: "15rem", Gap: ui.GapMD}, columns...),
	)
}
