package app

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/render"
)

type testNodeScreen struct {
	component.ContextOnly
}

func (testNodeScreen) RenderNode(context.Context) render.Node {
	return render.El("section", map[string]string{"id": "node-screen"}, render.TextNode("hello node"))
}

type testStreamScreen struct {
	component.ContextOnly
}

func (testStreamScreen) RenderTo(_ context.Context, w *render.Buf) {
	w.WriteString(`<section id="stream-screen">hello stream</section>`)
}

type testPanicNodeScreen struct {
	component.ContextOnly
	boundary bool
}

func (s testPanicNodeScreen) RenderNode(context.Context) render.Node {
	return render.Func(func(w *render.Buf) {
		w.WriteString(`<div id="partial-leak">should roll back</div>`)
		panic("boom")
	})
}

type testBoundaryNodeScreen struct {
	testPanicNodeScreen
}

func (testBoundaryNodeScreen) RenderError(err error) render.HTML {
	return `<div id="boundary-fallback">caught</div>`
}

func TestNewNodeLayoutStreamsFullAndPartial(t *testing.T) {
	a := NewApp("NodeApp")
	shell := NewNodeLayout("shell", LayoutSpec{
		Areas: []AreaSpec{{Name: "crumbs"}},
	}, func(ctx context.Context, l *LayoutTree) render.Node {
		return render.El("div", map[string]string{"data-shell": "1"},
			l.RouteAreaNode("crumbs", func(_ context.Context, m Match) render.Node {
				return render.TextNode("path:" + m.Path())
			}),
			l.PrimaryNode(),
		)
	})
	a.SetDefaultLayout(shell)
	a.RegisterScreen(NewScreen("/node", testNodeScreen{}).WithTitle("Node"), nil)
	a.RegisterScreen(NewScreen("/stream", testStreamScreen{}).WithTitle("Stream"), nil)

	res, err := a.RenderPageResult(context.Background(), "/node")
	if err != nil {
		t.Fatalf("RenderPageResult(/node): %v", err)
	}
	got := string(res.HTML)
	for _, want := range []string{`<!DOCTYPE html>`, `<title>Node — NodeApp</title>`, `data-shell="1"`, `path:/node`, `id="main-content"`, `id="node-screen"`, `hello node`} {
		if !strings.Contains(got, want) {
			t.Errorf("full /node missing %q in %s", want, got)
		}
	}

	sres, err := a.RenderPageResult(context.Background(), "/stream")
	if err != nil {
		t.Fatalf("RenderPageResult(/stream): %v", err)
	}
	if !strings.Contains(string(sres.HTML), `id="stream-screen"`) {
		t.Errorf("full /stream missing stream-screen: %s", sres.HTML)
	}

	pres, err := a.RenderPartialFromResult(context.Background(), "/stream", "/node")
	if err != nil {
		t.Fatalf("RenderPartialFromResult: %v", err)
	}
	if !strings.Contains(string(pres.HTML), `id="stream-screen"`) {
		t.Errorf("partial /stream missing stream-screen: %s", pres.HTML)
	}
	if len(pres.Fills) == 0 {
		t.Errorf("partial /stream did not collect route area fills")
	}
}

func TestNodePagePanicRollsBackAndHonorsErrorBoundary(t *testing.T) {
	a := NewApp("NodeApp")
	a.SetDefaultLayout(NewNodeLayout("shell", LayoutSpec{}, func(_ context.Context, l *LayoutTree) render.Node {
		return l.PrimaryNode()
	}))
	a.RegisterScreen(NewScreen("/panic", testPanicNodeScreen{}), nil)
	a.RegisterScreen(NewScreen("/boundary", testBoundaryNodeScreen{}), nil)

	if _, err := a.RenderPageResult(context.Background(), "/panic"); !errors.Is(err, ErrScreenPanicked) {
		t.Fatalf("expected ErrScreenPanicked, got %v", err)
	}

	res, err := a.RenderPageResult(context.Background(), "/boundary")
	if err != nil {
		t.Fatalf("boundary screen failed: %v", err)
	}
	got := string(res.HTML)
	if strings.Contains(got, "partial-leak") {
		t.Errorf("partial output leaked before ErrorBoundary rollback: %s", got)
	}
	if !strings.Contains(got, `id="boundary-fallback"`) {
		t.Errorf("missing ErrorBoundary fallback: %s", got)
	}
}

func TestNodeLayoutPanicReturnsErrScreenPanicked(t *testing.T) {
	a := NewApp("NodeApp")
	a.SetDefaultLayout(NewNodeLayout("shell", LayoutSpec{}, func(_ context.Context, _ *LayoutTree) render.Node {
		return render.Func(func(w *render.Buf) {
			w.WriteString(`<div id="layout-partial">leaked</div>`)
			panic("layout boom")
		})
	}))
	a.RegisterScreen(NewScreen("/node", testNodeScreen{}), nil)

	res, err := a.RenderPageResult(context.Background(), "/node")
	if !errors.Is(err, ErrScreenPanicked) {
		t.Fatalf("expected ErrScreenPanicked on panicking node layout, got err=%v html=%q", err, res.HTML)
	}
	if res.HTML != "" {
		t.Errorf("panicking node layout must not return HTML, got %q", res.HTML)
	}
}

func TestNodeLayoutValidatesPrimarySlotAndAreas(t *testing.T) {
	t.Run("duplicate primary rejected", func(t *testing.T) {
		a := NewApp("NodeApp")
		a.SetDefaultLayout(NewNodeLayout("dup", LayoutSpec{}, func(_ context.Context, l *LayoutTree) render.Node {
			return render.Group(l.PrimaryNode(), l.PrimaryNode())
		}))
		a.RegisterScreen(NewScreen("/node", testNodeScreen{}), nil)
		if _, err := a.RenderPageResult(context.Background(), "/node"); err == nil {
			t.Fatalf("expected error for duplicate PrimaryNode")
		}
	})

	t.Run("duplicate primary preserves first screen panic", func(t *testing.T) {
		a := NewApp("NodeApp")
		a.SetDefaultLayout(NewNodeLayout("dup", LayoutSpec{}, func(_ context.Context, l *LayoutTree) render.Node {
			return render.Group(l.PrimaryNode(), l.PrimaryNode())
		}))
		a.RegisterScreen(NewScreen("/panic", testPanicNodeScreen{}), nil)
		if _, err := a.RenderPageResult(context.Background(), "/panic"); !errors.Is(err, ErrScreenPanicked) {
			t.Fatalf("expected ErrScreenPanicked preserved on duplicate PrimaryNode, got %v", err)
		}
	})

	t.Run("omitted primary rejected", func(t *testing.T) {
		a := NewApp("NodeApp")
		a.SetDefaultLayout(NewNodeLayout("empty", LayoutSpec{}, func(_ context.Context, _ *LayoutTree) render.Node {
			return render.El("div", nil, render.TextNode("no primary"))
		}))
		a.RegisterScreen(NewScreen("/node", testNodeScreen{}), nil)
		if _, err := a.RenderPageResult(context.Background(), "/node"); err == nil {
			t.Fatalf("expected error for omitted PrimaryNode")
		}
	})

	t.Run("omitted declared route area rejected", func(t *testing.T) {
		a := NewApp("NodeApp")
		a.SetDefaultLayout(NewNodeLayout("missing-area", LayoutSpec{
			Areas: []AreaSpec{{Name: "crumbs"}},
		}, func(_ context.Context, l *LayoutTree) render.Node {
			return l.PrimaryNode()
		}))
		a.RegisterScreen(NewScreen("/node", testNodeScreen{}), nil)
		if _, err := a.RenderPageResult(context.Background(), "/node"); err == nil {
			t.Fatalf("expected error for omitted declared RouteArea")
		}
	})

	t.Run("HTML Primary accessor works inside NewNodeLayout", func(t *testing.T) {
		a := NewApp("NodeApp")
		a.SetDefaultLayout(NewNodeLayout("html-primary", LayoutSpec{}, func(_ context.Context, l *LayoutTree) render.Node {
			return l.Primary()
		}))
		a.RegisterScreen(NewScreen("/node", testNodeScreen{}), nil)
		res, err := a.RenderPageResult(context.Background(), "/node")
		if err != nil {
			t.Fatalf("RenderPageResult with l.Primary(): %v", err)
		}
		if !strings.Contains(string(res.HTML), `id="node-screen"`) {
			t.Errorf("expected screen content via l.Primary(), got %s", res.HTML)
		}
	})
}
