package sut

import (
	"context"

	"github.com/DonaldMurillo/gofastr/benchmarks/reactive/internal/wire"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/live"
)

func init() {
	RegisterDelivery("native-screen", newNativeScreen)
}

// nativeScreen is the coarse live shape, kept to measure what per-row
// regions save: the project screen is one region per project, following
// the project's channel, so every write re-renders all 100 rows for every
// viewer. Everything else is native's.
type nativeScreen struct {
	*liveBase
	screen *live.Region
}

func newNativeScreen(env *Env) (Delivery, error) {
	n := &nativeScreen{liveBase: newLiveBase(env)}
	n.screen = n.lv.Region("project", n.renderProject, n.liveBase.project)
	return n, nil
}

func (n *nativeScreen) ProjectScreen(ctx context.Context, project int) render.HTML {
	return n.screen.Render(ctx, live.Params{"project": itoa(project)})
}

func (n *nativeScreen) renderProject(ctx context.Context, p live.Params) (render.HTML, error) {
	screen := "p:" + p["project"]
	if ok, err := n.canReadProject(ctx, p["project"]); !ok || err != nil {
		return lostAccess(screen), err
	}
	rows, err := n.readRows(ctx, &filter.Predicate{Field: "project", Op: filter.OpEq, Value: p["project"]}, 100)
	if err != nil {
		return "", err
	}
	items := make([]render.HTML, len(rows))
	for i, r := range rows {
		// No sequence and no cause: the content tag must change only when
		// a row does, or every sync would answer with the region.
		items[i] = RenderRow(r, 0, "")
	}
	return render.Join(RenderScreenState(screen, wire.ScreenOK, 0), render.Tag("ul", nil, items...)), nil
}
