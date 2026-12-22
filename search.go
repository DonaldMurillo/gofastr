package main

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

const searchLimit = 20

type searchHit struct{ Title, Href, Snippet string }

type searchGroup struct {
	heading string
	hits    []searchHit
}

// search looks through jobs, customers and notes as the caller. App.Reader applies the
// company, the role and the technician's own-jobs filter, so no result needs re-checking.
func search(ctx context.Context, fw *framework.App, q string) ([]searchGroup, error) {
	find := func(entity string, opts crud.ListOptions) ([]map[string]any, error) {
		opts.Limit = searchLimit
		r, err := fw.Reader(ctx, entity)
		if err != nil {
			return nil, err
		}
		return r.List(opts)
	}
	customers, err := find("customers", crud.ListOptions{Search: q})
	if err != nil {
		return nil, err
	}
	withCustomer := []string{"customer"}
	jobs, err := find("jobs", crud.ListOptions{Search: q, Includes: withCustomer})
	if err != nil {
		return nil, err
	}
	if len(customers) > 0 {
		ids := make([]string, len(customers))
		for i, c := range customers {
			ids[i] = fmt.Sprint(c["id"])
		}
		theirs, err := find("jobs", crud.ListOptions{Includes: withCustomer,
			Filters: []filter.ParsedFilter{{Field: "customer_id", Op: filter.OpIn, Value: strings.Join(ids, ",")}}})
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, theirs...)
	}
	notes, err := find("job_notes", crud.ListOptions{Search: q, Includes: []string{"job"}})
	if err != nil {
		return nil, err
	}

	groups := []searchGroup{{heading: "Jobs"}, {heading: "Customers"}, {heading: "Notes"}}
	seen := map[string]bool{}
	for _, j := range jobs {
		id := fmt.Sprint(j["id"])
		if seen[id] {
			continue
		}
		seen[id] = true
		groups[0].hits = append(groups[0].hits, searchHit{Title: fmt.Sprint(j["title"]), Href: "/jobs/" + id,
			Snippet: relatedName(j["customer"]) + " · " + statusLabels[fmt.Sprint(j["status"])]})
	}
	for _, c := range customers {
		groups[1].hits = append(groups[1].hits, searchHit{Title: fmt.Sprint(c["name"]), Href: "/customers/" + fmt.Sprint(c["id"])})
	}
	for _, n := range notes {
		job, _ := n["job"].(map[string]any)
		if job == nil {
			continue
		}
		groups[2].hits = append(groups[2].hits, searchHit{Title: "Note on " + fmt.Sprint(job["title"]), Href: "/jobs/" + fmt.Sprint(job["id"]) + "?tab=related",
			Snippet: truncate(fmt.Sprint(n["body"]), 200)})
	}
	return groups, nil
}

// SearchScreen searches jobs, customers and notes.
type SearchScreen struct {
	component.ContextOnly
	app *framework.App
}

func (s *SearchScreen) ScreenTitle(context.Context) string { return "Search" }
func (s *SearchScreen) ScreenDescription(context.Context) string {
	return "Search jobs, customers and notes."
}
func (s *SearchScreen) ScreenType() app.ScreenType { return app.ScreenPage }

func (s *SearchScreen) RenderCtx(ctx context.Context) render.HTML {
	q := truncate(strings.TrimSpace(app.QueryFromContext(ctx).Get("q")), 200)
	body := []render.HTML{
		ui.PageHeader(ui.PageHeaderConfig{Title: "Search"}),
		ui.Form(ui.FormConfig{Ctx: ctx, Action: "/search", Method: "GET", SubmitLabel: "Search"},
			ui.TextField(ui.TextFieldConfig{Ctx: ctx, Label: "Jobs, customers and notes", Name: "q", Value: q, MaxLength: 200})),
	}
	if q != "" && textsafe.Storable(q) {
		groups, err := search(ctx, s.app, q)
		if err != nil {
			slog.ErrorContext(ctx, "search", "error", err)
			body = append(body, ui.Callout(ui.CalloutConfig{Variant: ui.StatusDanger, Title: "Search failed. Try again."}))
		}
		found := false
		for _, g := range groups {
			if len(g.hits) == 0 {
				continue
			}
			found = true
			cards := make([]render.HTML, len(g.hits))
			for i, h := range g.hits {
				cards[i] = ui.Card(ui.CardConfig{Heading: h.Title, Description: h.Snippet, Href: h.Href})
			}
			body = append(body, ui.Section(ui.SectionConfig{Heading: g.heading}, ui.Stack(ui.StackConfig{Gap: ui.GapSM}, cards...)))
		}
		if !found && err == nil {
			body = append(body, ui.EmptyState(ui.EmptyStateConfig{Title: "Nothing matches “" + q + "”"}))
		}
	}
	return ui.Stack(ui.StackConfig{Gap: ui.GapLG}, body...)
}
