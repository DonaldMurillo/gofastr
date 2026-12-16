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

// native delivers through the framework's live data (framework/live). The
// bus carries only stale marks; each open screen then posts one sync to
// /__gofastr/live and the framework renders its region again as the
// viewer:
//
//   - the project screen is one region per project, depending on the
//     project's issues and on the viewer's own memberships;
//   - the region reads through App.Reader, so the entity read hooks decide
//     what the viewer sees, and the open-blocker counts come from
//     Reader.CountRelated under the same hooks;
//   - a write calls Changed after its commit, outside any transaction, so
//     the marks go out at once;
//   - a viewer who loses the team sees the region's revoked marker and no
//     rows, and the region stays subscribed so a later grant brings the
//     rows back.
//
// Cursors stay on the island push path (the baseline's code): the live
// API has no ephemeral lane, by design.
type native struct {
	env     *Env
	lv      *live.Live
	project *live.Region
	doc     *live.Region
	cursors *baseline
	writes  *contention
	events  atomic.Uint64
}

// Dependencies: memberships is not an entity of the app, only a topic.
// OnActor ties each region to the rows of memberships whose member is the
// viewer, so a membership write marks exactly that viewer's screens.
const (
	depMemberships = "memberships"
	depMember      = "member"
)

func newNative(env *Env) (Delivery, error) {
	n := &native{env: env, lv: env.App.Live(), cursors: &baseline{env: env}}
	actor := live.OnActor(depMemberships, depMember)
	n.project = n.lv.Region("project", n.renderProject, live.On("issues", "project"), actor)
	n.doc = n.lv.Region("doc", n.renderDoc, live.On("documents", "id"), actor)
	n.writes = newContention(env, n.lv)
	return n, nil
}

// ProjectScreen and DocScreen render the screens as live regions.
func (n *native) ProjectScreen(ctx context.Context, project int) render.HTML {
	return n.project.Render(ctx, live.Params{"project": itoa(project)})
}

func (n *native) DocScreen(ctx context.Context, doc int) render.HTML {
	return n.doc.Render(ctx, live.Params{"id": itoa(doc)})
}

// IssueScreen is the optimistic-contention workload's screen.
func (n *native) IssueScreen(ctx context.Context, issue int) render.HTML {
	return n.writes.screen(ctx, issue)
}

// lostAccess is the region's answer when the viewer may not read its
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

func (n *native) renderProject(ctx context.Context, p live.Params) (render.HTML, error) {
	screen := "p:" + p["project"]
	if _, ok := userOf(ctx); !ok {
		return lostAccess(screen), nil
	}
	projects, err := n.env.App.Reader(ctx, "projects")
	if err != nil {
		return "", err
	}
	if _, err := projects.Get(p["project"]); noAccess(err) {
		return lostAccess(screen), nil
	} else if err != nil {
		return "", err
	}
	issues, err := n.env.App.Reader(ctx, "issues")
	if err != nil {
		return "", err
	}
	list, err := issues.List(crud.ListOptions{
		Where: &filter.Predicate{Field: "project", Op: filter.OpEq, Value: p["project"]},
		Sorts: []filter.ParsedSort{{Field: "id"}}, Limit: 100,
	})
	if err != nil {
		return "", err
	}
	ids := make([]string, len(list))
	for i, m := range list {
		ids[i] = toString(m["id"])
	}
	open, err := issues.CountRelated("blockers", ids, openBlocker)
	if err != nil {
		return "", err
	}
	items := make([]render.HTML, len(list))
	for i, m := range list {
		r := rowFromMap(m)
		r.Blocked = open[ids[i]]
		// No sequence and no cause: the content tag must change only
		// when a row does, or every sync would answer with the region.
		items[i] = RenderRow(r, 0, "")
	}
	return render.Join(RenderScreenState(screen, wire.ScreenOK, 0), render.Tag("ul", nil, items...)), nil
}

func (n *native) renderDoc(ctx context.Context, p live.Params) (render.HTML, error) {
	screen := "d:" + p["id"]
	if _, ok := userOf(ctx); !ok {
		return lostAccess(screen), nil
	}
	docs, err := n.env.App.Reader(ctx, "documents")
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
func (n *native) IssuesChanged(ctx context.Context, c IssueChange) {
	n.events.Add(1)
	for _, id := range c.Affected {
		n.lv.Changed(ctx, "issues", itoa(id), map[string]any{"project": c.Project, "id": id})
	}
}

func (n *native) DocChanged(ctx context.Context, c DocChange) {
	n.events.Add(1)
	n.lv.Changed(ctx, "documents", itoa(c.Doc), map[string]any{"id": c.Doc})
}

// CursorMoved stays on the island push path: carets are ephemeral and the
// live API carries no values on the bus.
func (n *native) CursorMoved(ctx context.Context, c CursorMove) error {
	return n.cursors.CursorMoved(ctx, c)
}

// MembershipChanged marks the screens of the user whose membership moved;
// each re-renders as that user and drops or regains its rows.
func (n *native) MembershipChanged(ctx context.Context, c MembershipChange) {
	n.events.Add(1)
	n.lv.Changed(ctx, depMemberships, itoa(c.Team)+"-"+itoa(c.User), map[string]any{depMember: c.User})
}

func (n *native) Stats() wire.PushStats {
	cur := n.cursors.Stats()
	cur.Events += n.events.Load()
	return cur
}
