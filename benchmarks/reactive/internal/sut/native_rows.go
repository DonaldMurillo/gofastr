package sut

import (
	"context"

	"github.com/DonaldMurillo/gofastr/benchmarks/reactive/internal/wire"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/live"
)

func init() {
	RegisterDelivery("native-rows", newNativeRows)
}

// nativeRows is native with the project screen split per row, the shape
// an app author would pick for a list whose rows change one at a time:
//
//   - the screen is a region that depends only on the viewer's
//     memberships, so a write never re-renders it; it renders the revoked
//     marker or the list, each row inside a region of its own;
//   - a row region depends on its issue (live.On("issues", "id")) and
//     renders that row with its open-blocker count;
//   - a write marks every row it changed, the dependents whose count moved
//     included, so each viewer re-reads only those rows.
//
// Documents and cursors are native's.
type nativeRows struct {
	*native
	screen, row *live.Region
}

func newNativeRows(env *Env) (Delivery, error) {
	d, err := newNative(env)
	if err != nil {
		return nil, err
	}
	n := &nativeRows{native: d.(*native)}
	n.screen = n.lv.Region("project-rows", n.renderScreen, live.OnActor(depMemberships, depMember))
	n.row = n.lv.Region("issue-row", n.renderRow, live.On("issues", "id"))
	return n, nil
}

func (n *nativeRows) ProjectScreen(ctx context.Context, project int) render.HTML {
	return n.screen.Render(ctx, live.Params{"project": itoa(project)})
}

// prefetchKey carries the rows the screen read to the row regions it
// renders, so a screen of 100 rows reads them in one list and one count
// instead of 100 of each. A row region outside that render reads its row.
type prefetchKey struct{}

func (n *nativeRows) renderScreen(ctx context.Context, p live.Params) (render.HTML, error) {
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

func (n *nativeRows) renderRow(ctx context.Context, p live.Params) (render.HTML, error) {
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

// readRows lists issues through the viewer's Reader with their open
// blocker counts.
func (n *nativeRows) readRows(ctx context.Context, where *filter.Predicate, limit int) ([]Row, error) {
	issues, err := n.env.App.Reader(ctx, "issues")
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
