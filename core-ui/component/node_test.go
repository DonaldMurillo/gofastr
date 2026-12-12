package component

import (
	"context"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/render"
)

type testStreamNodeComponent struct {
	streamBody string
	nodeBody   string
	htmlBody   string
}

func (c testStreamNodeComponent) Render() render.HTML { return render.HTML(c.htmlBody) }
func (c testStreamNodeComponent) RenderNode(ctx context.Context) render.Node {
	return render.HTML(c.nodeBody)
}
func (c testStreamNodeComponent) RenderTo(ctx context.Context, b *render.Buf) {
	b.WriteString(c.streamBody)
}

type testOnlyNodeComponent struct {
	nodeBody string
}

func (c testOnlyNodeComponent) Render() render.HTML { return "fallback" }
func (c testOnlyNodeComponent) RenderNode(ctx context.Context) render.Node {
	return render.HTML(c.nodeBody)
}

type testPanickingStreamComponent struct {
	withBoundary bool
}

func (c testPanickingStreamComponent) Render() render.HTML { return "" }
func (c testPanickingStreamComponent) RenderTo(ctx context.Context, b *render.Buf) {
	b.WriteString("<div class=\"partial\">leaked-before-panic")
	panic("boom <script>")
}

type testPanickingBoundaryStream struct{}

func (testPanickingBoundaryStream) Render() render.HTML { return "" }
func (testPanickingBoundaryStream) RenderTo(ctx context.Context, b *render.Buf) {
	b.WriteString("<p>partial-fragment")
	panic("boundary-boom")
}
func (testPanickingBoundaryStream) RenderError(err error) render.HTML {
	return `<div class="custom-fallback">handled</div>`
}

func TestSafeRenderToPrefersStreamThenNode(t *testing.T) {
	var b render.Buf
	SafeRenderTo(context.Background(), testStreamNodeComponent{
		streamBody: "<p>stream</p>",
		nodeBody:   "<p>node</p>",
		htmlBody:   "<p>html</p>",
	}, &b)
	if got := string(b.HTML()); got != "<p>stream</p>" {
		t.Fatalf("StreamComponent priority: got %q, want %q", got, "<p>stream</p>")
	}

	b.Truncate(0)
	SafeRenderTo(context.Background(), testOnlyNodeComponent{nodeBody: "<p>node-only</p>"}, &b)
	if got := string(b.HTML()); got != "<p>node-only</p>" {
		t.Fatalf("NodeComponent priority: got %q, want %q", got, "<p>node-only</p>")
	}
}

func TestSafeRenderToRollsBackPartialWritesOnPanic(t *testing.T) {
	var b render.Buf
	b.WriteString("<header>keep</header>")
	SafeRenderTo(context.Background(), testPanickingStreamComponent{}, &b)
	got := string(b.HTML())
	if !strings.HasPrefix(got, "<header>keep</header>") {
		t.Fatalf("prior buffer content lost: %q", got)
	}
	if strings.Contains(got, "leaked-before-panic") {
		t.Fatalf("partial write before panic was not truncated: %q", got)
	}
	if strings.Contains(got, "<script>") {
		t.Fatalf("panic payload was not escaped: %q", got)
	}

	b.Truncate(0)
	b.WriteString("<header>keep</header>")
	SafeRenderTo(context.Background(), testPanickingBoundaryStream{}, &b)
	got = string(b.HTML())
	want := `<header>keep</header><div class="custom-fallback">handled</div>`
	if got != want {
		t.Fatalf("ErrorBoundary rollback: got %q, want %q", got, want)
	}
}
