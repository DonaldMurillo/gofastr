package main

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

const searchLimit = 25

// SearchScreen finds jobs, customers and notes. A job also matches on its
// customer. Every lookup is a Reader, so company and technician scopes hold.
type SearchScreen struct {
	component.ContextOnly
	fw *framework.App
}

func (s *SearchScreen) ScreenTitle(context.Context) string       { return "Search" }
func (s *SearchScreen) ScreenDescription(context.Context) string { return "" }
func (s *SearchScreen) ScreenType() app.ScreenType               { return app.ScreenPage }

func (s *SearchScreen) RenderCtx(ctx context.Context) render.HTML {
	term := strings.TrimSpace(app.QueryFromContext(ctx).Get("q"))
	if runes := []rune(term); len(runes) > 100 {
		term = string(runes[:100])
	}
	var results []ui.SearchResult
	if term != "" {
		var err error
		if results, err = searchAll(ctx, s.fw, term); err != nil {
			slog.ErrorContext(ctx, "search", "err", err)
			return ui.EmptyState(ui.EmptyStateConfig{Title: "Search is not available right now"})
		}
	}
	return ui.Stack(ui.StackConfig{Gap: ui.GapLG},
		ui.PageHeader(ui.PageHeaderConfig{Title: "Search", Subtitle: "Jobs, customers and notes."}),
		ui.SearchResults(ui.SearchResultsConfig{Ctx: ctx, Action: "/search", Query: term, Results: results, Total: len(results), Page: 1, PerPage: 4 * searchLimit}),
	)
}

func searchAll(ctx context.Context, fw *framework.App, term string) ([]ui.SearchResult, error) {
	find := func(entity string, opts crud.ListOptions) ([]map[string]any, error) {
		reader, err := fw.Reader(ctx, entity)
		if err != nil {
			return nil, err
		}
		opts.Limit = searchLimit
		return reader.List(opts)
	}
	customers, err := find("customers", crud.ListOptions{Search: term})
	if err != nil {
		return nil, err
	}
	jobs, err := find("jobs", crud.ListOptions{Search: term, Includes: []string{"customer"}})
	if err != nil {
		return nil, err
	}
	if len(customers) > 0 {
		ids := make([]string, len(customers))
		for i, c := range customers {
			ids[i] = fmt.Sprint(c["id"])
		}
		theirs, err := find("jobs", crud.ListOptions{
			Where: &filter.Predicate{Field: "customer_id", Op: filter.OpIn, Values: ids}, Includes: []string{"customer"},
		})
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, theirs...)
	}
	notes, err := find("job_notes", crud.ListOptions{Search: term, Includes: []string{"job"}})
	if err != nil {
		return nil, err
	}

	var out []ui.SearchResult
	seen := map[string]bool{}
	add := func(url, group, title, excerpt string) {
		if !seen[url] {
			seen[url] = true
			out = append(out, ui.SearchResult{URL: url, Group: group, Title: title, Excerpt: []ui.SearchSegment{{Text: excerpt}}})
		}
	}
	for _, j := range jobs {
		add("/jobs/"+fmt.Sprint(j["id"]), "Job", fmt.Sprint(j["title"]), relatedText(j, "customer", "name"))
	}
	for _, c := range customers {
		contact, _ := c["email"].(string)
		add("/customers/"+fmt.Sprint(c["id"]), "Customer", fmt.Sprint(c["name"]), contact)
	}
	for _, n := range notes {
		add("/notes/"+fmt.Sprint(n["id"]), "Note", relatedText(n, "job", "title"), fmt.Sprint(n["body"]))
	}
	return out, nil
}
