package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/live"
	"github.com/DonaldMurillo/gofastr/framework/ui"

	"local/fieldops/entities"
)

const boardColumnLimit = 50

var statusLabels = map[string]string{
	"scheduled": "Scheduled", "en_route": "En route", "in_progress": "In progress",
	"completed": "Completed", "cancelled": "Cancelled",
}

// board is the dispatch board. Office staff follow every job of their company;
// a technician follows a channel of their own, so nobody hears of a job they cannot read.
type board struct {
	app              *framework.App
	office, personal *live.Region
}

func newBoard(app *framework.App) *board {
	b := &board{app: app}
	lv := app.Live()
	everyJob := lv.Channel("jobs", func(ctx context.Context, _ live.Params) (live.Audience, error) {
		if officeStaff(ctx) && access.Can(ctx, "jobs:read") {
			return "office", nil
		}
		return live.Deny, nil
	}).From("jobs").From("customers").From("technicians")
	ownJobs := lv.Channel("technician-jobs/{technician_id}", func(ctx context.Context, p live.Params) (live.Audience, error) {
		id, err := b.technicianID(ctx)
		if err != nil {
			return live.Deny, err
		}
		if id == "" || id != p["technician_id"] || !access.Can(ctx, "jobs:read") {
			return live.Deny, nil
		}
		return "technician", nil
	}).From("jobs", "technician_id")
	lv.RecheckOn("memberships", "user_id")
	b.office = lv.Region("dispatch-board", b.render, everyJob)
	b.personal = lv.Region("technician-board", b.render, ownJobs)
	return b
}

func (b *board) technicianID(ctx context.Context) (string, error) {
	var id sql.NullString
	err := b.app.DB.QueryRowContext(ctx, `SELECT technician_id FROM memberships WHERE user_id = $1`, userID(ctx)).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id.String, err
}

func (b *board) render(ctx context.Context, _ live.Params) (render.HTML, error) {
	jobs, err := b.app.Reader(ctx, "jobs")
	if err != nil {
		return "", err
	}
	columns := make([]render.HTML, 0, len(entities.JobStatuses))
	for _, status := range entities.JobStatuses {
		rows, err := jobs.List(crud.ListOptions{
			Filters:  []filter.ParsedFilter{{Field: "status", Op: filter.OpEq, Value: status}},
			Sorts:    []filter.ParsedSort{{Field: "updated_at", Desc: true}},
			Includes: []string{"customer", "technician"},
			Limit:    boardColumnLimit,
		})
		if err != nil {
			return "", err
		}
		cards := make([]render.HTML, 0, len(rows)+1)
		for _, row := range rows {
			cards = append(cards, jobCard(ctx, status, row))
		}
		if len(cards) == 0 {
			cards = append(cards, ui.Muted(render.Text("No jobs")))
		}
		columns = append(columns, ui.Section(ui.SectionConfig{Heading: statusLabels[status]},
			ui.Stack(ui.StackConfig{Gap: ui.GapSM}, cards...)))
	}
	return ui.Grid(ui.GridConfig{Min: "11rem", Gap: ui.GapMD}, columns...), nil
}

func jobCard(ctx context.Context, status string, row map[string]any) render.HTML {
	id := fmt.Sprint(row["id"])
	who := "Unassigned"
	if name := relatedName(row["technician"]); name != "" {
		who = name
	}
	var moves []render.HTML
	for _, move := range entities.JobMoves {
		if !slices.Contains(move.From, status) || !access.Can(ctx, "jobs:update") ||
			(move.Permission != "" && !access.Can(ctx, access.Permission(move.Permission))) {
			continue
		}
		variant := ui.ButtonSecondary
		action := interactive.Post("/api/jobs/" + id + "/transitions/" + move.Key).WithBody("{}").OnErrorToast("The job did not move")
		if move.Variant == "danger" {
			variant = ui.ButtonGhost
			action = action.WithConfirm(move.Label + "? This cannot be undone.")
		}
		moves = append(moves, ui.Button(ui.ButtonConfig{Label: move.Label, Variant: variant, Size: ui.ButtonSizeSmall, ExtraAttrs: action.Attrs()}))
	}
	return ui.Card(ui.CardConfig{
		Heading: fmt.Sprint(row["title"]), HeadingHref: "/jobs/" + id, Article: true,
		Description: relatedName(row["customer"]) + " · " + who,
		ExtraAttrs:  map[string]string{"data-job": id, "data-status": status},
	},
		ui.Cluster(ui.ClusterConfig{Gap: ui.GapXS}, moves...))
}

func relatedName(v any) string {
	if m, ok := v.(map[string]any); ok {
		if name, ok := m["name"].(string); ok {
			return name
		}
	}
	return ""
}

// BoardScreen shows the board that fits the viewer's role.
type BoardScreen struct {
	component.ContextOnly
	board *board
}

func (s *BoardScreen) ScreenTitle(context.Context) string { return "Dispatch board" }
func (s *BoardScreen) ScreenDescription(context.Context) string {
	return "Jobs by status, kept current as they change."
}
func (s *BoardScreen) ScreenType() app.ScreenType { return app.ScreenPage }

func (s *BoardScreen) RenderCtx(ctx context.Context) render.HTML {
	var region render.HTML
	if officeStaff(ctx) {
		region = s.board.office.Render(ctx, live.Params{})
	} else if id, err := s.board.technicianID(ctx); err == nil && id != "" {
		region = s.board.personal.Render(ctx, live.Params{"technician_id": id})
	} else {
		region = ui.EmptyState(ui.EmptyStateConfig{Title: "No jobs are assigned to you"})
	}
	return ui.Stack(ui.StackConfig{Gap: ui.GapLG}, ui.PageHeader(ui.PageHeaderConfig{Title: "Dispatch board"}), region)
}

func registerBoard(fwApp *framework.App, site *app.App) {
	site.RegisterScreen(app.NewScreen("/board", &BoardScreen{board: newBoard(fwApp)}).WithPolicy(permissionPolicy("jobs:read")), nil)
}
