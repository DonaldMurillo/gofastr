package sut

import (
	"context"
	"errors"
	"sync/atomic"

	"github.com/DonaldMurillo/gofastr/benchmarks/reactive/internal/wire"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/live"
)

func init() {
	RegisterDelivery("native", newNative)
}

// liveBase is what both live paths share. A screen joins the channel of
// what it shows; cursors stay on the island push path.
type liveBase struct {
	env              *Env
	lv               *live.Live
	project, docChan *live.Channel
	doc              *live.Region
	cursors          *baseline
	writes           *contention
	events           atomic.Uint64
}

const member live.Audience = "member"

func newLiveBase(env *Env) *liveBase {
	b := &liveBase{env: env, lv: env.App.Live(), cursors: &baseline{env: env}}
	b.project = b.lv.Channel("project/{project}", b.joinProject).From("issues", "project")
	b.docChan = b.lv.Channel("doc/{id}", b.joinDoc).FromMap("documents", map[string]string{"id": "id"})
	b.doc = b.lv.Region("doc", b.renderDoc, b.docChan)
	b.writes = newContention(env, b.lv, b.project)
	return b
}

func (b *liveBase) joinProject(ctx context.Context, p live.Params) (live.Audience, error) {
	if ok, err := b.canReadProject(ctx, p["project"]); !ok || err != nil {
		return live.Deny, err
	}
	return member, nil
}

func (b *liveBase) joinDoc(ctx context.Context, p live.Params) (live.Audience, error) {
	if _, ok := userOf(ctx); !ok {
		return live.Deny, nil
	}
	docs, err := b.env.App.Reader(ctx, "documents")
	if err != nil {
		return live.Deny, err
	}
	if _, err := docs.Get(p["id"]); noAccess(err) {
		return live.Deny, nil
	} else if err != nil {
		return live.Deny, err
	}
	return member, nil
}

func (b *liveBase) DocScreen(ctx context.Context, doc int) render.HTML {
	return b.doc.Render(ctx, live.Params{"id": itoa(doc)})
}

func (b *liveBase) IssueScreen(ctx context.Context, issue int) render.HTML {
	return b.writes.screen(ctx, issue)
}

func lostAccess(screen string) render.HTML { return RenderScreenState(screen, wire.ScreenRevoked, 0) }

func noAccess(err error) bool {
	return crud.IsNotFound(err) || errors.Is(err, crud.ErrForbidden) || errors.Is(err, ErrDenied)
}

var openBlocker = crud.ListOptions{Filters: []filter.ParsedFilter{{Field: "status", Op: filter.OpNe, Value: "done"}}}

func (b *liveBase) canReadProject(ctx context.Context, p string) (bool, error) {
	if _, ok := userOf(ctx); !ok {
		return false, nil
	}
	projects, err := b.env.App.Reader(ctx, "projects")
	if err != nil {
		return false, err
	}
	if _, err := projects.Get(p); noAccess(err) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	return true, nil
}

func (b *liveBase) readRows(ctx context.Context, where *filter.Predicate, limit int) ([]Row, error) {
	issues, err := b.env.App.Reader(ctx, "issues")
	if err != nil {
		return nil, err
	}
	list, err := issues.List(crud.ListOptions{Where: where, Sorts: []filter.ParsedSort{{Field: "id"}}, Limit: limit})
	if err != nil || len(list) == 0 {
		return nil, err
	}
	ids := make([]string, len(list))
	for i, m := range list {
		ids[i] = toString(m["id"])
	}
	open, err := issues.CountRelated("blockers", ids, openBlocker)
	if err != nil {
		return nil, err
	}
	rows := make([]Row, len(list))
	for i, m := range list {
		rows[i] = rowFromMap(m)
		rows[i].Blocked = open[ids[i]]
	}
	return rows, nil
}

func (b *liveBase) renderDoc(ctx context.Context, p live.Params) (render.HTML, error) {
	screen := "d:" + p["id"]
	if _, ok := userOf(ctx); !ok {
		return lostAccess(screen), nil
	}
	docs, err := b.env.App.Reader(ctx, "documents")
	if err != nil {
		return "", err
	}
	m, err := docs.Get(p["id"])
	if noAccess(err) {
		return lostAccess(screen), nil
	} else if err != nil {
		return "", err
	}
	return render.Join(RenderScreenState(screen, wire.ScreenOK, 0),
		RenderDocState(toInt(m["id"]), toInt(m["revision"]), 0, ""),
		render.Tag("h1", nil, render.Text(toString(m["title"])))), nil
}

// IssuesChanged names the project: left out, every joined project bumps.
func (b *liveBase) IssuesChanged(ctx context.Context, c IssueChange) {
	b.events.Add(1)
	for _, id := range c.Affected {
		b.lv.Changed(ctx, "issues", itoa(id), map[string]any{"project": c.Project})
	}
}

func (b *liveBase) DocChanged(ctx context.Context, c DocChange) {
	b.events.Add(1)
	b.lv.Changed(ctx, "documents", itoa(c.Doc), map[string]any{"id": c.Doc})
}

func (b *liveBase) CursorMoved(ctx context.Context, c CursorMove) error {
	return b.cursors.CursorMoved(ctx, c)
}

func (b *liveBase) MembershipChanged(ctx context.Context, c MembershipChange) {
	b.events.Add(1)
	if err := b.lv.Recheck(ctx, itoa(c.User)); err != nil {
		b.env.App.Logger().Warn("bench: recheck failed", "err", err)
	}
}

func (b *liveBase) Stats() wire.PushStats {
	cur := b.cursors.Stats()
	cur.Events += b.events.Load()
	return cur
}

// native splits the project screen into one region per row, so a write
// rereads only the rows it changed.
type native struct {
	*liveBase
	screen, row *live.Region
}

func newNative(env *Env) (Delivery, error) {
	n := &native{liveBase: newLiveBase(env)}
	n.screen = n.lv.Region("project", n.renderScreen, n.project).ForRecord("projects", "project")
	n.row = n.lv.Region("issue-row", n.renderRow, n.project).ForRecord("issues", "id")
	return n, nil
}

func (n *native) ProjectScreen(ctx context.Context, project int) render.HTML {
	return n.screen.Render(ctx, live.Params{"project": itoa(project)})
}

// prefetchKey hands the screen's rows to the row regions it renders.
type prefetchKey struct{}

func (n *native) renderScreen(ctx context.Context, p live.Params) (render.HTML, error) {
	screen := "p:" + p["project"]
	if ok, err := n.canReadProject(ctx, p["project"]); !ok || err != nil {
		return lostAccess(screen), err
	}
	rows, err := n.readRows(ctx, &filter.Predicate{Field: "project", Op: filter.OpEq, Value: p["project"]}, 100)
	if err != nil {
		return "", err
	}
	pre := context.WithValue(ctx, prefetchKey{}, rows)
	items := make([]render.HTML, len(rows))
	for i, r := range rows {
		items[i] = render.Tag("li", nil, n.row.Render(pre, live.Params{"project": p["project"], "id": itoa(r.ID)}))
	}
	return render.Join(RenderScreenState(screen, wire.ScreenOK, 0), render.Tag("ul", nil, items...)), nil
}

func (n *native) renderRow(ctx context.Context, p live.Params) (render.HTML, error) {
	if rows, ok := ctx.Value(prefetchKey{}).([]Row); ok {
		for _, r := range rows {
			if itoa(r.ID) == p["id"] {
				return RenderRow(r, 0, ""), nil
			}
		}
	}
	if _, ok := userOf(ctx); !ok {
		return "", nil
	}
	rows, err := n.readRows(ctx, &filter.Predicate{Field: "id", Op: filter.OpEq, Value: p["id"]}, 1)
	if err != nil || len(rows) == 0 {
		return "", err
	}
	return RenderRow(rows[0], 0, ""), nil
}
