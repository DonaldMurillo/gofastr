package island

import (
	"context"
	"fmt"
	"log"
	"runtime/debug"

	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
)

// Island is a server-rendered region with an identity for RPC and optional SSE updates.
type Island struct {
	push      bool
	ID        string              // unique island ID
	Component component.Component // the component that renders this island
}

// NewIsland creates a new server-driven island.
func NewIsland(id string, comp component.Component) *Island {
	return &Island{
		ID:        id,
		Component: comp,
	}
}

// WithPush opts this island into background updates on the shared SSE bus.
func (is *Island) WithPush() *Island {
	if is != nil {
		is.push = true
	}
	return is
}

func (is *Island) attributes() string {
	attrs := fmt.Sprintf(`data-island="%s"`, render.Escape(is.ID))
	if is.push {
		attrs += ` data-cui-push=""`
	}
	return attrs
}

// Render renders the island's component wrapped in a data-island attribute.
func (is *Island) Render() (out render.HTML) {
	if is == nil {
		return ""
	}
	defer func() {
		if r := recover(); r != nil {
			log.Printf("island: render panic for %q: %s\n%s", is.ID, textsafe.Recovered(r), debug.Stack())
			out = render.Raw(fmt.Sprintf(`<div %s></div>`, is.attributes()))
		}
	}()
	if is.Component == nil {
		return render.Raw(fmt.Sprintf(`<div %s></div>`, is.attributes()))
	}
	inner := is.Component.Render()
	return render.Raw(fmt.Sprintf(`<div %s>%s</div>`, is.attributes(), string(inner)))
}

// RenderCtx is Render with a render context, for a component that reads one
// (component.ContextComponent).
func (is *Island) RenderCtx(ctx context.Context) render.HTML {
	if is == nil {
		return ""
	}
	shell := render.Raw(fmt.Sprintf(`<div %s></div>`, is.attributes()))
	if is.Component == nil {
		return shell
	}
	ids := render.NewRegionBatch(render.WithIDNamespace(ctx, is.ID), 1)
	inner, err := component.SafeRenderCtx(ids.Context(0), is.Component)
	if err != nil {
		log.Printf("island: render failed for %q: %s", is.ID, textsafe.Recovered(err.Error()))
		return shell
	}
	ids.ReserveRendered(0, inner)
	inner = ids.Settle(0)(inner)
	return render.Raw(fmt.Sprintf(`<div %s>%s</div>`, is.attributes(), string(inner)))
}
