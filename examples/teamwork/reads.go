package main

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"strconv"

	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/filter"
)

// Every read the screens make goes through this file, and every function
// here reads through App.Reader: the entity gates in entities.go are the
// only visibility rule, and nothing reads a table with a trusted handle on
// behalf of a viewer.

// pageSize is the issue list's page length.
const pageSize = 25

type project struct {
	ID, TeamID, Name, Key string
	BoardVersion          int
}

type issue struct {
	ID, ProjectID, Title, Status, Priority, AssigneeID string
	Number, Rank, Version                              int
	// Blockers counts the open issues blocking this one that the viewer
	// can read. It is filled after pagination, for the page only.
	Blockers int
	// Row is the record as read; live fields render from it and stamp its
	// version.
	Row map[string]any
}

type person struct{ ID, Name, Email string }

type team struct {
	ID, Name string
	Version  int
	Members  []member
}

type member struct {
	MembershipID, UserID, Name, Role string
}

// reads is the viewer's scoped view of the data: one value per request.
type reads struct {
	app *framework.App
	ctx context.Context
}

func readsFor(ctx context.Context) reads { return reads{app: theApp, ctx: ctx} }

func (r reads) reader(entity string) (*crud.Reader, error) { return r.app.Reader(r.ctx, entity) }

// projects lists the projects the viewer can read, by name.
func (r reads) projects() ([]project, error) {
	rd, err := r.reader("projects")
	if err != nil {
		return nil, err
	}
	rows, err := rd.List(crud.ListOptions{Sorts: []filter.ParsedSort{{Field: "name"}}, Limit: 200})
	if err != nil {
		return nil, err
	}
	out := make([]project, 0, len(rows))
	for _, row := range rows {
		out = append(out, toProject(row))
	}
	return out, nil
}

// project reads one project; a project the viewer cannot read is the same
// not-found as one that does not exist.
func (r reads) project(id string) (project, error) {
	rd, err := r.reader("projects")
	if err != nil {
		return project{}, err
	}
	row, err := rd.Get(id)
	if err != nil {
		return project{}, err
	}
	return toProject(row), nil
}

// progress counts the project's done and total issues as the viewer sees
// them.
func (r reads) progress(projectID string) (done, total int, err error) {
	rd, err := r.reader("issues")
	if err != nil {
		return 0, 0, err
	}
	scope := eq("project_id", projectID)
	if total, err = rd.Count(crud.ListOptions{Filters: scope}); err != nil {
		return 0, 0, err
	}
	done, err = rd.Count(crud.ListOptions{Filters: append(scope, eq("status", "done")...)})
	return done, total, err
}

// listView is the issue list's state, all of it from the query string.
type listView struct {
	View string // open, mine, urgent, blocked, done, all
	Q    string
	Page int
}

// views are the saved views, in strip order.
var views = []struct{ Key, Label string }{
	{"open", "Open"}, {"mine", "Mine"}, {"urgent", "Urgent"},
	{"blocked", "Blocked"}, {"done", "Done"}, {"all", "All"},
}

func parseListView(q url.Values) listView {
	v := listView{View: q.Get("view"), Q: q.Get("q"), Page: 1}
	known := false
	for _, s := range views {
		known = known || s.Key == v.View
	}
	if !known {
		v.View = "open"
	}
	if n, err := strconv.Atoi(q.Get("p")); err == nil && n > 1 {
		v.Page = n
	}
	return v
}

// query renders v back to a query string, dropping defaults.
func (v listView) query() url.Values {
	q := url.Values{}
	if v.View != "open" {
		q.Set("view", v.View)
	}
	if v.Q != "" {
		q.Set("q", v.Q)
	}
	return q
}

// options turns a view into list options: every filter runs in SQL before
// pagination, the blocked view included.
func (v listView) options(projectID, viewer string) crud.ListOptions {
	opts := crud.ListOptions{
		Filters: eq("project_id", projectID),
		Sorts:   []filter.ParsedSort{{Field: "number"}},
		Search:  v.Q,
	}
	switch v.View {
	case "open":
		opts.Filters = append(opts.Filters, neq("status", "done")...)
	case "mine":
		opts.Filters = append(opts.Filters, eq("assignee_id", viewer)...)
		opts.Filters = append(opts.Filters, neq("status", "done")...)
	case "urgent":
		opts.Filters = append(opts.Filters, eq("priority", "urgent")...)
		opts.Filters = append(opts.Filters, neq("status", "done")...)
	case "blocked":
		opts.Filters = append(opts.Filters, neq("status", "done")...)
		// Kept only when a blocker the viewer can read is still open:
		// the Reader scopes the nested filter to readable blockers.
		opts.NestedFilters = []crud.NestedFilter{{Relation: "blockers", Field: "status", Op: filter.OpNe, Value: "done"}}
	case "done":
		opts.Filters = append(opts.Filters, eq("status", "done")...)
	}
	return opts
}

// issuePage reads one page of a project's issues for v, then counts each
// row's open blockers in one grouped query.
func (r reads) issuePage(projectID string, v listView) (rows []issue, pages int, err error) {
	rd, err := r.reader("issues")
	if err != nil {
		return nil, 0, err
	}
	opts := v.options(projectID, viewerID(r.ctx))
	total, err := rd.Count(opts)
	if err != nil {
		return nil, 0, err
	}
	pages = (total + pageSize - 1) / pageSize
	if pages == 0 {
		pages = 1
	}
	opts.Limit, opts.Offset = pageSize, (v.Page-1)*pageSize
	list, err := rd.List(opts)
	if err != nil {
		return nil, 0, err
	}
	rows = toIssues(list)
	return rows, pages, r.countBlockers(rd, rows)
}

// projectIssues reads every issue of a project for the board, ordered by
// rank inside each status column.
func (r reads) projectIssues(projectID string) ([]issue, error) {
	rd, err := r.reader("issues")
	if err != nil {
		return nil, err
	}
	list, err := rd.List(crud.ListOptions{
		Filters: eq("project_id", projectID),
		Sorts:   []filter.ParsedSort{{Field: "rank"}, {Field: "number"}},
		Limit:   500,
	})
	if err != nil {
		return nil, err
	}
	rows := toIssues(list)
	return rows, r.countBlockers(rd, rows)
}

// countBlockers fills Blockers for rows: one grouped count over the
// "blockers" relation, run after pagination, applying the issues entity's
// own gate to every blocker, so a blocker in a project the viewer cannot
// read never counts.
func (r reads) countBlockers(rd *crud.Reader, rows []issue) error {
	if len(rows) == 0 {
		return nil
	}
	ids := make([]string, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	counts, err := rd.CountRelated("blockers", ids, crud.ListOptions{Filters: neq("status", "done")})
	if err != nil {
		return err
	}
	for i := range rows {
		rows[i].Blockers = counts[rows[i].ID]
	}
	return nil
}

// issue reads one issue with the blockers and blocked issues the viewer
// can read.
func (r reads) issue(id string) (it issue, blockers, blocking []issue, err error) {
	rd, err := r.reader("issues")
	if err != nil {
		return issue{}, nil, nil, err
	}
	row, err := rd.Get(id, "blockers", "blocking")
	if err != nil {
		return issue{}, nil, nil, err
	}
	it = toIssue(row)
	blockers = toIssues(rowsOf(row["blockers"]))
	blocking = toIssues(rowsOf(row["blocking"]))
	for _, b := range blockers {
		if b.Status != "done" {
			it.Blockers++
		}
	}
	return it, blockers, blocking, nil
}

// people reads the users the viewer can see, by id.
func (r reads) people() (map[string]person, error) {
	rd, err := r.reader("users")
	if err != nil {
		return nil, err
	}
	rows, err := rd.List(crud.ListOptions{Limit: 500})
	if err != nil {
		return nil, err
	}
	out := make(map[string]person, len(rows))
	for _, row := range rows {
		p := person{ID: str(row["id"]), Name: str(row["name"]), Email: str(row["email"])}
		out[p.ID] = p
	}
	return out, nil
}

// teams reads the viewer's teams with their members.
func (r reads) teams() ([]team, error) {
	trd, err := r.reader("teams")
	if err != nil {
		return nil, err
	}
	trows, err := trd.List(crud.ListOptions{Sorts: []filter.ParsedSort{{Field: "name"}}, Limit: 200})
	if err != nil {
		return nil, err
	}
	mrd, err := r.reader("team_memberships")
	if err != nil {
		return nil, err
	}
	mrows, err := mrd.List(crud.ListOptions{Limit: 1000})
	if err != nil {
		return nil, err
	}
	people, err := r.people()
	if err != nil {
		return nil, err
	}
	byTeam := map[string][]member{}
	for _, m := range mrows {
		uid := str(m["userId"])
		byTeam[str(m["teamId"])] = append(byTeam[str(m["teamId"])], member{
			MembershipID: str(m["id"]), UserID: uid, Name: people[uid].Name, Role: str(m["role"]),
		})
	}
	out := make([]team, 0, len(trows))
	for _, t := range trows {
		ms := byTeam[str(t["id"])]
		sort.Slice(ms, func(i, j int) bool { return ms[i].Name < ms[j].Name })
		out = append(out, team{ID: str(t["id"]), Name: str(t["name"]), Version: num(t["version"]), Members: ms})
	}
	return out, nil
}

// --- helpers ---------------------------------------------------------

func eq(field, value string) []filter.ParsedFilter {
	return []filter.ParsedFilter{{Field: field, Op: filter.OpEq, Value: value}}
}

func neq(field, value string) []filter.ParsedFilter {
	return []filter.ParsedFilter{{Field: field, Op: filter.OpNe, Value: value}}
}

func toProject(row map[string]any) project {
	return project{
		ID: str(row["id"]), TeamID: str(row["teamId"]), Name: str(row["name"]),
		Key: str(row["key"]), BoardVersion: num(row["boardVersion"]),
	}
}

func toIssue(row map[string]any) issue {
	return issue{
		ID: str(row["id"]), ProjectID: str(row["projectId"]), Title: str(row["title"]),
		Status: str(row["status"]), Priority: str(row["priority"]), AssigneeID: str(row["assigneeId"]),
		Number: num(row["number"]), Rank: num(row["rank"]), Version: num(row["version"]),
		Row: row,
	}
}

func toIssues(rows []map[string]any) []issue {
	out := make([]issue, 0, len(rows))
	for _, row := range rows {
		out = append(out, toIssue(row))
	}
	return out
}

func rowsOf(v any) []map[string]any {
	switch t := v.(type) {
	case []map[string]any:
		return t
	case []any:
		out := make([]map[string]any, 0, len(t))
		for _, e := range t {
			if m, ok := e.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	}
	return nil
}

func str(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

func num(v any) int {
	switch t := v.(type) {
	case int:
		return t
	case int64:
		return int(t)
	case float64:
		return int(t)
	case string:
		n, _ := strconv.Atoi(t)
		return n
	}
	return 0
}
