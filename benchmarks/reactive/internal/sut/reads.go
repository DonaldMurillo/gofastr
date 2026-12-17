package sut

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/benchmarks/reactive/internal/wire"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/dsl"
)

func toInt(v any) int {
	switch n := v.(type) {
	case int64:
		return int(n)
	case int:
		return n
	case float64:
		return int(n)
	case string:
		i, _ := strconv.Atoi(n)
		return i
	}
	return 0
}

func toString(v any) string {
	switch s := v.(type) {
	case string:
		return s
	case []byte:
		return string(s)
	case nil:
		return ""
	}
	return fmt.Sprint(v)
}

func rowFromMap(m map[string]any) Row {
	return Row{
		ID: toInt(m["id"]), Project: toInt(m["project"]), Assignee: toInt(m["assignee"]), Version: toInt(m["version"]),
		Title: toString(m["title"]), Status: toString(m["status"]), Priority: toString(m["priority"]),
	}
}

func placeholders(n int) string {
	if n == 0 {
		return ""
	}
	return strings.Repeat("?,", n-1) + "?"
}

func intArgs(ids []int) []any {
	out := make([]any, len(ids))
	for i, id := range ids {
		out[i] = id
	}
	return out
}

// openBlockers counts each issue's blockers that are not done, in one
// batched query after the page was read.
func (s *Server) openBlockers(ctx context.Context, ids []int) (map[int]int, error) {
	out := make(map[int]int, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT l.blocked, count(*) FROM issue_links l JOIN issues b ON b.id = l.blocker
		WHERE b.status <> 'done' AND l.blocked IN (`+placeholders(len(ids))+`) GROUP BY l.blocked`, intArgs(ids)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

// rows is the trusted read the delivery path uses after a commit.
func (s *Server) rows(ctx context.Context, ids []int) ([]Row, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	q, err := s.DB.QueryContext(ctx, `SELECT id, project, title, status, priority, assignee, version FROM issues WHERE id IN (`+placeholders(len(ids))+`) ORDER BY id`, intArgs(ids)...)
	if err != nil {
		return nil, err
	}
	var out []Row
	for q.Next() {
		var r Row
		if err := q.Scan(&r.ID, &r.Project, &r.Title, &r.Status, &r.Priority, &r.Assignee, &r.Version); err != nil {
			q.Close()
			return nil, err
		}
		out = append(out, r)
	}
	q.Close()
	if err := q.Err(); err != nil {
		return nil, err
	}
	blocked, err := s.openBlockers(ctx, ids)
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].Blocked = blocked[out[i].ID]
	}
	return out, nil
}

// visibleProject asks the scoped projects reader whether the caller may
// see project.
func (s *Server) visibleProject(ctx context.Context, project int) bool {
	_, err := s.projects.GetOne(scoped(ctx), itoa(project), nil)
	return err == nil
}

// projectRows reads a project's issues as the caller may see them.
func (s *Server) projectRows(ctx context.Context, project int) ([]Row, error) {
	where, err := dsl.ParsePredicate("project = "+itoa(project), s.fields)
	if err != nil {
		return nil, err
	}
	sorts, err := dsl.ParseSort("id ASC", s.fields)
	if err != nil {
		return nil, err
	}
	list, err := s.issues.ListAll(scoped(ctx), framework.ListOptions{Where: where, Sorts: sorts, Limit: 100})
	if err != nil {
		return nil, err
	}
	out := make([]Row, len(list))
	ids := make([]int, len(list))
	for i, m := range list {
		out[i] = rowFromMap(m)
		ids[i] = out[i].ID
	}
	blocked, err := s.openBlockers(ctx, ids)
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].Blocked = blocked[out[i].ID]
	}
	return out, nil
}

// screenParam is the {id} route param; the app sets it on each fresh
// screen instance.
type screenParam struct{ id int }

func (p *screenParam) SetParams(params map[string]string) {
	p.id, _ = strconv.Atoi(params["id"])
}

// projectScreen is the list screen: every issue of one project with its
// open-blocker count. A viewer who is not a team member gets the denied
// marker and no rows.
type projectScreen struct {
	s *Server
	screenParam
}

func (p *projectScreen) Render() render.HTML { return p.RenderCtx(context.Background()) }

func (p *projectScreen) RenderCtx(ctx context.Context) render.HTML {
	p.s.http.pages.Add(1)
	project := p.id
	seq := p.s.seq.Load()
	screen := "p:" + itoa(project)
	if sc, ok := p.s.Delivery.(Screens); ok && project > 0 {
		return sc.ProjectScreen(ctx, project)
	}
	if _, ok := userOf(ctx); !ok || project == 0 || !p.s.visibleProject(ctx, project) {
		return RenderScreenState(screen, wire.ScreenDenied, seq)
	}
	rows, err := p.s.projectRows(ctx, project)
	if err != nil {
		return RenderScreenState(screen, "error", seq)
	}
	items := make([]render.HTML, len(rows))
	for i, r := range rows {
		items[i] = RenderRow(r, seq, "")
	}
	return render.Join(RenderScreenState(screen, wire.ScreenOK, seq), render.Tag("ul", nil, items...))
}

// PresenceTopics puts the viewer on this screen's topic even when the
// screen is denied, so a later grant can reach the tab. Issue data never
// travels on the topic without the per-change reader check.
func (p *projectScreen) PresenceTopics(ctx context.Context) []string {
	u, ok := userOf(ctx)
	project := p.id
	if _, live := p.s.Delivery.(Screens); live || !ok || project == 0 {
		return nil
	}
	return []string{ProjectTopic(project, u)}
}

// issueScreen shows one issue with optimistic write controls, on a
// delivery that has them.
type issueScreen struct {
	s *Server
	screenParam
}

func (i *issueScreen) Render() render.HTML { return i.RenderCtx(context.Background()) }

func (i *issueScreen) RenderCtx(ctx context.Context) render.HTML {
	i.s.http.pages.Add(1)
	if sc, ok := i.s.Delivery.(IssueScreens); ok && i.id > 0 {
		return sc.IssueScreen(ctx, i.id)
	}
	return RenderScreenState("i:"+itoa(i.id), wire.ScreenDenied, 0)
}

// docScreen shows one document's current revision.
type docScreen struct {
	s *Server
	screenParam
}

func (d *docScreen) Render() render.HTML { return d.RenderCtx(context.Background()) }

func (d *docScreen) RenderCtx(ctx context.Context) render.HTML {
	d.s.http.pages.Add(1)
	doc := d.id
	seq := d.s.seq.Load()
	screen := "d:" + itoa(doc)
	if sc, ok := d.s.Delivery.(Screens); ok && doc > 0 {
		return sc.DocScreen(ctx, doc)
	}
	m, err := d.s.docs.GetOne(scoped(ctx), itoa(doc), nil)
	if doc == 0 || err != nil {
		return RenderScreenState(screen, wire.ScreenDenied, seq)
	}
	return render.Join(RenderScreenState(screen, wire.ScreenOK, seq),
		RenderDocState(doc, toInt(m["revision"]), seq, ""),
		render.Tag("h1", nil, render.Text(toString(m["title"]))))
}

func (d *docScreen) PresenceTopics(ctx context.Context) []string {
	u, ok := userOf(ctx)
	doc := d.id
	if !ok || doc == 0 {
		return nil
	}
	return []string{DocTopic(doc, u)}
}
