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

// liveBase is what both live paths share: the document screen, cursors,
// the contention mutation, and the marks every write sends. The bus
// carries only stale marks; each open screen posts one sync to
// /__gofastr/live and the framework renders its regions again as the
// viewer, through App.Reader, so the entity read hooks decide what the
// viewer sees.
//
// Cursors stay on the island push path (the baseline's code): the live
// API has no ephemeral lane, by design.
type liveBase struct {
	env     *Env
	lv      *live.Live
	doc     *live.Region
	cursors *baseline
	writes  *contention
	events  atomic.Uint64
}

// Dependencies: memberships is not an entity of the app, only a topic.
// OnActor ties a region to the rows of memberships whose member is the
// viewer, so a membership write marks exactly that viewer's screens.
const (
	depMemberships = "memberships"
	depMember      = "member"
)

func newLiveBase(env *Env) *liveBase {
	b := &liveBase{env: env, lv: env.App.Live(), cursors: &baseline{env: env}}
	b.doc = b.lv.Region("doc", b.renderDoc, live.On("documents", "id"), live.OnActor(depMemberships, depMember))
	b.writes = newContention(env, b.lv)
	return b
}

func (b *liveBase) DocScreen(ctx context.Context, doc int) render.HTML {
	return b.doc.Render(ctx, live.Params{"id": itoa(doc)})
}

// IssueScreen is the optimistic-contention workload's screen.
func (b *liveBase) IssueScreen(ctx context.Context, issue int) render.HTML {
	return b.writes.screen(ctx, issue)
}

// lostAccess is a screen region's answer when the viewer may not read the
// screen. It is content, not an error: a region that errors with
// not-found goes gone and is unsubscribed, so a later grant could not
// bring it back.
func lostAccess(screen string) render.HTML { return RenderScreenState(screen, wire.ScreenRevoked, 0) }

// noAccess reports an error that means the viewer cannot read the row.
func noAccess(err error) bool {
	return crud.IsNotFound(err) || errors.Is(err, crud.ErrForbidden) || errors.Is(err, ErrDenied)
}

// openBlocker counts a blocker that is not done.
var openBlocker = crud.ListOptions{Filters: []filter.ParsedFilter{{Field: "status", Op: filter.OpNe, Value: "done"}}}

// canReadProject reports whether the viewer may read project p.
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

// readRows lists issues through the viewer's Reader with their open
// blocker counts.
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

// IssuesChanged marks every changed row's project and the row itself. The
// handler wrote with plain SQL and has committed, so Changed sends the
// marks at once. Both By columns are named: one left out counts as
// unknown and marks every region that depends on it.
func (b *liveBase) IssuesChanged(ctx context.Context, c IssueChange) {
	b.events.Add(1)
	for _, id := range c.Affected {
		b.lv.Changed(ctx, "issues", itoa(id), map[string]any{"project": c.Project, "id": id})
	}
}

func (b *liveBase) DocChanged(ctx context.Context, c DocChange) {
	b.events.Add(1)
	b.lv.Changed(ctx, "documents", itoa(c.Doc), map[string]any{"id": c.Doc})
}

// CursorMoved stays on the island push path: carets are ephemeral and the
// live API carries no values on the bus.
func (b *liveBase) CursorMoved(ctx context.Context, c CursorMove) error {
	return b.cursors.CursorMoved(ctx, c)
}

// MembershipChanged marks the screens of the user whose membership moved;
// each re-renders as that user and drops or regains its rows.
func (b *liveBase) MembershipChanged(ctx context.Context, c MembershipChange) {
	b.events.Add(1)
	b.lv.Changed(ctx, depMemberships, itoa(c.Team)+"-"+itoa(c.User), map[string]any{depMember: c.User})
}

func (b *liveBase) Stats() wire.PushStats {
	cur := b.cursors.Stats()
	cur.Events += b.events.Load()
	return cur
}

// native splits the project screen per row, the shape to use for a list
// whose rows change one at a time:
//
//   - the screen is a region that depends only on the viewer's
//     memberships, so a write never re-renders it; it renders the revoked
//     marker or the list, each row inside a region of its own, and a
//     grant brings the rows back;
//   - a row region depends on its issue (live.On("issues", "id")) and
//     renders that row with its open-blocker count;
//   - a write marks every row it changed, the dependents whose count moved
//     included, so each viewer re-reads only those rows.
type native struct {
	*liveBase
	screen, row *live.Region
}

func newNative(env *Env) (Delivery, error) {
	n := &native{liveBase: newLiveBase(env)}
	n.screen = n.lv.Region("project", n.renderScreen, live.OnActor(depMemberships, depMember))
	n.row = n.lv.Region("issue-row", n.renderRow, live.On("issues", "id"))
	return n, nil
}

func (n *native) ProjectScreen(ctx context.Context, project int) render.HTML {
	return n.screen.Render(ctx, live.Params{"project": itoa(project)})
}

// prefetchKey carries the rows the screen read to the row regions it
// renders, so a screen of 100 rows reads them in one list and one count
// instead of 100 of each. A row region outside that render reads its row.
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
		items[i] = render.Tag("li", nil, n.row.Render(pre, live.Params{"id": itoa(r.ID)}))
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
		// A row the viewer cannot read renders empty; the screen region
		// shows the revoked marker.
		return "", err
	}
	return RenderRow(rows[0], 0, ""), nil
}
