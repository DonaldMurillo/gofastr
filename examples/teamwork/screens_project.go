package main

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	uiapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/live"
	ui "github.com/DonaldMurillo/gofastr/framework/ui"
)

// --- project header --------------------------------------------------

// projectHeader is the project's summary: the live progress band and the
// list/board switch.
func projectHeader(ctx context.Context, p project, board bool) render.HTML {
	return ui.RecordSummary(ui.RecordSummaryConfig{
		Eyebrow:      teamName(ctx, p.TeamID),
		Title:        p.Name,
		HeadingLevel: 1,
		Metrics:      progressLive.Render(ctx, live.Params{"project_id": p.ID}),
		Actions: ui.SegmentedLinks(ui.SegmentedLinksConfig{Ctx: ctx, Label: "View", Items: []ui.SegmentLink{
			{Text: "List", Href: projectPath(p.ID), Icon: "list", Current: !board},
			{Text: "Board", Href: boardPath(p.ID), Icon: "columns", Current: board},
		}}),
	})
}

// progressRegion renders the project's done/total band and its blocked
// count, read as the viewer.
func progressRegion(ctx context.Context, p live.Params) (render.HTML, error) {
	r := readsFor(ctx)
	if _, err := r.project(p["project_id"]); err != nil {
		return "", err
	}
	done, total, err := r.progress(p["project_id"])
	if err != nil {
		return "", err
	}
	blocked, err := r.blockedCount(p["project_id"])
	if err != nil {
		return "", err
	}
	pct := 0
	if total > 0 {
		pct = done * 100 / total
	}
	return ui.MetricBand(ui.MetricBandConfig{Items: []ui.MetricBandItem{
		{Label: "Done", Value: fmt.Sprintf("%d of %d", done, total), Hint: fmt.Sprintf("%d%% complete", pct)},
		{Label: "Open", Value: strconv.Itoa(total - done)},
		{Label: "Blocked", Value: strconv.Itoa(blocked), Hint: "by an open issue you can see"},
	}}), nil
}

func teamName(ctx context.Context, teamID string) string {
	rd, err := readsFor(ctx).reader("teams")
	if err != nil {
		return ""
	}
	row, err := rd.Get(teamID)
	if err != nil {
		return ""
	}
	return str(row["name"])
}

// --- issue list ------------------------------------------------------

// IssueListScreen is the project's issue list: saved views and search in
// the query string, filtered and paged in SQL.
type IssueListScreen struct {
	component.ContextOnly
	p project
}

func (s *IssueListScreen) SetParams(map[string]string) {}

func (s *IssueListScreen) Load(ctx context.Context) error {
	p, err := resolvedProject.Get(ctx)
	s.p = p
	return err
}

func (s *IssueListScreen) ScreenTitle(context.Context) string { return "Issues" }

func (s *IssueListScreen) RenderCtx(ctx context.Context) render.HTML {
	q := uiapp.QueryFromContext(ctx)
	v := parseListView(q)
	strip := make([]ui.SegmentLink, 0, len(views))
	for _, view := range views {
		next := v
		next.View, next.Page = view.Key, 1
		strip = append(strip, ui.SegmentLink{Text: view.Label, Href: hrefWith(projectPath(s.p.ID), next.query()), Current: view.Key == v.View})
	}
	// The region's params are the page's query, so a sync renders the
	// same view, search and page the reader is on.
	params := live.Params{"project_id": s.p.ID, "view": v.View, "q": v.Q, "p": strconv.Itoa(v.Page)}
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyBetween},
			ui.SegmentedLinks(ui.SegmentedLinksConfig{Ctx: ctx, Label: "Saved views", Items: strip}),
			ui.SearchInput(ui.SearchInputConfig{Ctx: ctx, Name: "q", ID: "issue-search", Placeholder: "Search titles", Action: projectPath(s.p.ID), Method: "GET"}),
		),
		issueListLive.Render(ctx, params),
	)
}

// issueListRegion renders one page of the list.
func issueListRegion(ctx context.Context, p live.Params) (render.HTML, error) {
	v := parseListView(url.Values{"view": {p["view"]}, "q": {p["q"]}, "p": {p["p"]}})
	r := readsFor(ctx)
	pr, err := r.project(p["project_id"])
	if err != nil {
		return "", err
	}
	rows, pages, err := r.issuePage(pr.ID, v)
	if err != nil {
		return "", err
	}
	people, err := r.people()
	if err != nil {
		return "", err
	}
	if len(rows) == 0 {
		return ui.EmptyState(ui.EmptyStateConfig{Title: "No issues in this view", Description: "Try another view or clear the search.", HeadingLevel: 2}), nil
	}
	cards := make([]render.HTML, 0, len(rows))
	for _, it := range rows {
		cards = append(cards, ui.Card(ui.CardConfig{
			Variant:      ui.CardRow,
			Heading:      issueKey(pr, it),
			Description:  it.Title,
			Href:         issuePath(pr.ID, it.ID),
			HeadingLevel: 2,
		}, issueFacts(ctx, it, people)))
	}
	return ui.Stack(ui.StackConfig{Gap: ui.GapSM},
		ui.Stack(ui.StackConfig{Gap: ui.GapXS, ExtraAttrs: html.Attrs{"data-test": "issue-list"}}, cards...),
		ui.Pagination(ui.PaginationConfig{Ctx: ctx, Page: v.Page, Pages: pages, Path: projectPath(pr.ID), Query: v.query(), PageParam: "p"}),
	), nil
}

// issueFacts is the badge row of a list row.
func issueFacts(ctx context.Context, it issue, people map[string]person) render.HTML {
	parts := []render.HTML{statusLive.Render(ctx, it.Row), priorityLive.Render(ctx, it.Row)}
	if a, ok := people[it.AssigneeID]; ok {
		parts = append(parts, ui.Muted(render.Text(a.Name)))
	}
	parts = append(parts, blockedIndicator(it))
	return ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM}, parts...)
}

// blockedIndicator says how many open issues the viewer can read block
// this one. The count comes from Reader.CountRelated, so a blocker in a
// project the viewer cannot see is never counted or named.
func blockedIndicator(it issue) render.HTML {
	if it.Blockers == 0 {
		return ""
	}
	label := "Blocked by 1 issue"
	if it.Blockers > 1 {
		label = fmt.Sprintf("Blocked by %d issues", it.Blockers)
	}
	return ui.StatusBadge(ui.StatusBadgeConfig{Label: label, Variant: ui.StatusDanger, Dot: true, ExtraAttrs: html.Attrs{"data-test": "blocked"}})
}

func statusBadge(status string) render.HTML {
	return ui.StatusBadge(ui.StatusBadgeConfig{Label: statusLabel(status), Variant: statusVariant(status)})
}

func priorityBadge(priority string) render.HTML {
	return ui.StatusBadge(ui.StatusBadgeConfig{Label: priorityLabel(priority), Variant: priorityVariant(priority), Dot: true})
}

// propertyControl shows one property of an issue as a live field and
// offers its other values in a dropdown. Each value is a Field.Option
// button: an optimistic write with script, a plain form post without.
func propertyControl(ctx context.Context, it issue, field string) render.HTML {
	f, m, values, labelOf, name := priorityLive, priorityMutation, issuePriorities, priorityLabel, "Priority"
	if field == "status" {
		f, m, values, labelOf, name = statusLive, statusMutation, issueStatuses, statusLabel, "Status"
	}
	buttons := make([]render.HTML, 0, len(values))
	action := ""
	for _, v := range values {
		attrs := f.Option(ctx, it.Row, m, v)
		action = attrs["formaction"]
		delete(attrs, "type")
		buttons = append(buttons, ui.Button(ui.ButtonConfig{
			Label: labelOf(v), Variant: ui.ButtonGhost, Type: "submit", ExtraAttrs: attrs,
		}))
	}
	return ui.Cluster(ui.ClusterConfig{Gap: ui.GapXS, NoWrap: true},
		f.Render(ctx, it.Row),
		ui.Dropdown(ui.DropdownConfig{
			ID:    field + "-" + it.ID,
			Label: "Set " + strings.ToLower(name),
			Icon:  "chevron-down",
			Content: ui.Form(ui.FormConfig{Ctx: ctx, Action: action, HideSubmit: true},
				ui.Stack(ui.StackConfig{Gap: ui.GapXS}, buttons...)),
		}),
	)
}

// --- board -----------------------------------------------------------

// BoardScreen is the project's board: one sortable column per status.
type BoardScreen struct {
	component.ContextOnly
	p project
}

func (s *BoardScreen) SetParams(map[string]string) {}

func (s *BoardScreen) Load(ctx context.Context) error {
	p, err := resolvedProject.Get(ctx)
	s.p = p
	return err
}

func (s *BoardScreen) ScreenTitle(context.Context) string { return "Board" }

func (s *BoardScreen) RenderCtx(ctx context.Context) render.HTML {
	return boardLive.Render(ctx, live.Params{"project_id": s.p.ID})
}

// boardRegion renders the three columns.
func boardRegion(ctx context.Context, params live.Params) (render.HTML, error) {
	r := readsFor(ctx)
	p, err := r.project(params["project_id"])
	if err != nil {
		return "", err
	}
	cols := make([]render.HTML, 0, len(issueStatuses))
	for _, st := range issueStatuses {
		cfg, err := boardColumn(ctx, p, st)
		if err != nil {
			return "", err
		}
		cols = append(cols, ui.Section(ui.SectionConfig{Ctx: ctx, Heading: statusLabel(st), Compact: true}, ui.SortableList(cfg)))
	}
	return ui.Grid(ui.GridConfig{Min: "16rem", Gap: ui.GapMD}, cols...), nil
}

// boardColumn is one status column, also the conflict refresh's answer.
func boardColumn(ctx context.Context, p project, status string) (ui.SortableListConfig, error) {
	r := readsFor(ctx)
	all, err := r.projectIssues(p.ID)
	if err != nil {
		return ui.SortableListConfig{}, err
	}
	people, err := r.people()
	if err != nil {
		return ui.SortableListConfig{}, err
	}
	var items []ui.SortableItem
	for _, it := range all {
		if it.Status != status {
			continue
		}
		key := issueKey(p, it)
		items = append(items, ui.SortableItem{
			Key:   it.ID,
			Label: key + " " + it.Title,
			Content: ui.Stack(ui.StackConfig{Gap: ui.GapXS},
				ui.Link(ui.LinkConfig{Href: issuePath(p.ID, it.ID), Text: key + " · " + it.Title}),
				ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM},
					propertyControl(ctx, it, "priority"),
					assigneeName(people, it),
					blockedIndicator(it),
				),
			),
		})
	}
	return ui.SortableListConfig{
		Ctx:              ctx,
		Label:            statusLabel(status),
		Group:            "board-" + p.ID,
		Container:        status,
		RPCPath:          "/commands/projects/" + p.ID + "/board",
		Version:          strconv.Itoa(p.BoardVersion),
		ConflictRPC:      "/commands/projects/" + p.ID + "/board/column?status=" + url.QueryEscape(status),
		InteractiveItems: true,
		Items:            items,
	}, nil
}

func assigneeName(people map[string]person, it issue) render.HTML {
	if a, ok := people[it.AssigneeID]; ok {
		return ui.Muted(render.Text(a.Name))
	}
	return ""
}

// --- issue detail ----------------------------------------------------

// IssueScreen is one issue: a full page on a direct load, a drawer over
// the list or the board on an in-app navigation.
type IssueScreen struct {
	component.ContextOnly
	p     project
	id    string
	title string
	found bool
}

func (s *IssueScreen) SetParams(p map[string]string) { s.id = p["issue"] }

func (s *IssueScreen) Load(ctx context.Context) error {
	p, err := resolvedProject.Get(ctx)
	if err != nil {
		return err
	}
	s.p = p
	it, _, _, err := readsFor(ctx).issue(s.id)
	if err != nil || it.ProjectID != p.ID {
		// Unreadable and missing read the same.
		return uiapp.ErrNotFound
	}
	s.title, s.found = issueKey(p, it)+" "+it.Title, true
	return nil
}

func (s *IssueScreen) ScreenTitle(context.Context) string {
	if !s.found {
		return "Issue"
	}
	return s.title
}

func (s *IssueScreen) RenderCtx(ctx context.Context) render.HTML {
	if !s.found {
		return ""
	}
	path := issuePath(s.p.ID, s.id)
	var bar render.HTML
	if _, overlay := uiapp.OverlayFromContext(ctx); overlay {
		bar = ui.DrawerBar(ui.DrawerBarConfig{Ctx: ctx, Path: path, PageURL: path})
	}
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD, ExtraAttrs: html.Attrs{"data-test": "issue-detail"}},
		bar,
		issueDetailLive.Render(ctx, live.Params{"project_id": s.p.ID, "id": s.id}),
	)
}

// issueDetailRegion renders the issue's properties and its links, read
// as the viewer.
func issueDetailRegion(ctx context.Context, p live.Params) (render.HTML, error) {
	r := readsFor(ctx)
	pr, err := r.project(p["project_id"])
	if err != nil {
		return "", err
	}
	it, blockers, blocking, err := r.issue(p["id"])
	if err != nil {
		return "", err
	}
	if it.ProjectID != pr.ID {
		return "", fmt.Errorf("issue %s is not in project %s: %w", it.ID, pr.ID, sql.ErrNoRows)
	}
	people, err := r.people()
	if err != nil {
		return "", err
	}
	assignee := render.HTML(ui.Muted(render.Text("Unassigned")))
	if a, ok := people[it.AssigneeID]; ok {
		assignee = render.Text(a.Name)
	}
	// The section scopes PageHeader's <header>: in a drawer, outside
	// <main>, it would otherwise read as a second banner landmark.
	return ui.Section(ui.SectionConfig{Label: issueKey(pr, it), Compact: true}, ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		ui.PageHeader(ui.PageHeaderConfig{Eyebrow: issueKey(pr, it), Title: it.Title, Compact: true, HeadingLevel: 2}),
		ui.DetailList(ui.DetailListConfig{Inline: true, Items: []ui.DetailItem{
			{Label: "Status", Value: propertyControl(ctx, it, "status")},
			{Label: "Priority", Value: propertyControl(ctx, it, "priority")},
			{Label: "Assignee", Value: assignee},
		}}),
		linkedIssues(ctx, "Blocked by", "No open blockers you can see.", blockers),
		linkedIssues(ctx, "Blocks", "Blocks nothing you can see.", blocking),
	)), nil
}

// linkedIssues lists related issues the viewer can read; a link to an
// issue in another project goes to that project's page for it.
func linkedIssues(ctx context.Context, heading, empty string, rows []issue) render.HTML {
	if len(rows) == 0 {
		return ui.Section(ui.SectionConfig{Heading: heading, Compact: true}, ui.Muted(render.Text(empty)))
	}
	links := make([]render.HTML, 0, len(rows))
	for _, it := range rows {
		links = append(links, ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM},
			ui.Link(ui.LinkConfig{Href: issuePath(it.ProjectID, it.ID), Text: it.Title}),
			statusLive.Render(ctx, it.Row),
		))
	}
	return ui.Section(ui.SectionConfig{Heading: heading, Compact: true}, ui.Stack(ui.StackConfig{Gap: ui.GapXS}, links...))
}

// --- shared ----------------------------------------------------------

// blockedCount counts the project's open issues that have an open blocker
// the viewer can read, in SQL.
func (r reads) blockedCount(projectID string) (int, error) {
	rd, err := r.reader("issues")
	if err != nil {
		return 0, err
	}
	return rd.Count(crud.ListOptions{
		Filters:       append(eq("project_id", projectID), neq("status", "done")...),
		NestedFilters: []crud.NestedFilter{{Relation: "blockers", Field: "status", Op: filter.OpNe, Value: "done"}},
	})
}

func issueKey(p project, it issue) string { return fmt.Sprintf("%s-%d", p.Key, it.Number) }

// noticeCallout explains a form post that lost a version race.
func noticeCallout(q url.Values) render.HTML {
	if q.Get("notice") != "conflict" {
		return ""
	}
	return ui.Callout(ui.CalloutConfig{Title: "Someone else changed this first", Variant: ui.StatusWarning},
		render.Text("Your change was not saved. This page shows their version; make your change again if it still applies."))
}

func hrefWith(path string, q url.Values) string {
	if len(q) == 0 {
		return path
	}
	return path + "?" + q.Encode()
}

var statusLabels = map[string]string{"todo": "To do", "in_progress": "In progress", "done": "Done"}

func statusLabel(s string) string { return statusLabels[s] }

func statusVariant(s string) ui.StatusVariant {
	switch s {
	case "done":
		return ui.StatusSuccess
	case "in_progress":
		return ui.StatusInfo
	}
	return ui.StatusNeutral
}

func priorityLabel(p string) string {
	if p == "" {
		return ""
	}
	return string(p[0]-'a'+'A') + p[1:]
}

func priorityVariant(p string) ui.StatusVariant {
	switch p {
	case "urgent":
		return ui.StatusDanger
	case "high":
		return ui.StatusWarning
	case "medium":
		return ui.StatusInfo
	}
	return ui.StatusNeutral
}
