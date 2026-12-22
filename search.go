package main

import (
	"context"
	"errors"
	"fmt"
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

const (
	hitsPerKind = 20
	maxQuery    = 200
)

// search finds customers, jobs (also by their customer's name) and notes. Each
// lookup is a Reader, so the caller's company, role and rows apply to it.
func search(ctx context.Context, fw *framework.App, q string) ([]ui.SearchResult, error) {
	customers, err := hits(ctx, fw, "customers", crud.ListOptions{Search: q})
	if err != nil {
		return nil, err
	}
	jobs, err := hits(ctx, fw, "jobs", crud.ListOptions{Search: q, Includes: []string{"customer"}})
	if err != nil {
		return nil, err
	}
	byCustomer, err := hits(ctx, fw, "jobs", crud.ListOptions{
		Includes:      []string{"customer"},
		NestedFilters: []crud.NestedFilter{{Relation: "customer", Field: "name", Op: filter.OpLike, Value: q}},
	})
	if err != nil {
		return nil, err
	}
	notes, err := hits(ctx, fw, "job_notes", crud.ListOptions{Search: q, Includes: []string{"job"}})
	if err != nil {
		return nil, err
	}

	var out []ui.SearchResult
	add := func(group, path string, id any, title, detail string) {
		result := ui.SearchResult{Group: group, URL: path + fmt.Sprint(id), Title: title}
		if detail != "" {
			result.Excerpt = []ui.SearchSegment{{Text: detail}}
		}
		out = append(out, result)
	}
	for _, c := range customers {
		add("Customer", "/customers/", c["id"], text(c, "name"), text(c, "email"))
	}
	seen := map[any]bool{}
	for _, j := range append(jobs, byCustomer...) {
		if !seen[j["id"]] {
			seen[j["id"]] = true
			add("Job", "/jobs/", j["id"], text(j, "title"), text(related(j, "customer"), "name"))
		}
	}
	for _, n := range notes {
		add("Note", "/jobs/", n["jobId"], text(related(n, "job"), "title"), textsafe.Truncate(text(n, "body"), 240))
	}
	return out, nil
}

func hits(ctx context.Context, fw *framework.App, entity string, opts crud.ListOptions) ([]map[string]any, error) {
	reader, err := fw.Reader(ctx, entity)
	if err != nil {
		return nil, err
	}
	opts.Limit = hitsPerKind
	return reader.List(opts)
}

func related(row map[string]any, relation string) map[string]any {
	r, _ := row[relation].(map[string]any)
	return r
}

func text(row map[string]any, field string) string {
	s, _ := row[field].(string)
	return s
}

// SearchScreen searches jobs, customers and notes.
type SearchScreen struct {
	component.ContextOnly
	fw *framework.App
}

func (*SearchScreen) ScreenTitle(context.Context) string       { return "Search" }
func (*SearchScreen) ScreenDescription(context.Context) string { return "" }
func (*SearchScreen) ScreenType() app.ScreenType               { return app.ScreenPage }

func (s *SearchScreen) RenderCtx(ctx context.Context) render.HTML {
	q := strings.TrimSpace(app.QueryFromContext(ctx).Get("q"))
	var results []ui.SearchResult
	var err error
	switch {
	case q == "":
	case len(q) > maxQuery || !textsafe.Storable(q):
		err = errors.New("the search text is too long or not readable")
	default:
		results, err = search(ctx, s.fw, q)
	}
	var alert render.HTML
	if err != nil {
		s.fw.Logger().WarnContext(ctx, "search", "error", err)
		alert = ui.Callout(ui.CalloutConfig{Title: "Search failed", Variant: ui.StatusWarning}, render.Text("Try a shorter or simpler text."))
		q = ""
	}
	return ui.Stack(ui.StackConfig{Gap: ui.GapLG},
		ui.PageHeader(ui.PageHeaderConfig{Title: "Search", Subtitle: "Jobs, customers and notes."}),
		alert,
		ui.SearchResults(ui.SearchResultsConfig{Ctx: ctx, Action: "/search", Query: q, Results: results, Total: len(results), Page: 1, PerPage: 4 * hitsPerKind}))
}
