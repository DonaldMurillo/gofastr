package livehub

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/render"
)

// countedRegion registers a region following chans whose render counts
// its runs and shows secret.
func countedRegion(h *Hub, runs *atomic.Int32, secret string, chans ...*ChannelSpec) *RegionSpec {
	spec := &RegionSpec{Name: uniq("gated"), Channels: chans,
		Render: func(context.Context, map[string]string) (render.HTML, error) {
			runs.Add(1)
			return render.HTML(secret), nil
		}}
	h.RegisterRegion(spec)
	return spec
}

func denyAll(context.Context, map[string]string) (string, error) { return "", nil }

// assertGated fails unless out is the empty element a refused region
// renders and the region's render never ran.
func assertGated(t *testing.T, what, out string, runs *atomic.Int32) {
	t.Helper()
	if runs.Load() != 0 {
		t.Fatalf("%s: the render of a denied region ran %d times", what, runs.Load())
	}
	if strings.Contains(out, "secret") || strings.Contains(out, "data-cui-live") {
		t.Fatalf("%s: a denied region rendered %q, want an empty element with no descriptor", what, out)
	}
}

// The first render runs every followed channel's join before the region's
// render, so a denied viewer never gets the HTML in the page response.
func TestDeniedRegionNeverRenders(t *testing.T) {
	h := newTestHub(newMemStore())
	open := testChannel(h, "open/{grp}", nil)
	shut := testChannel(h, "shut/{grp}", denyAll)
	var runs atomic.Int32
	spec := countedRegion(h, &runs, "secret", open, shut)
	out := string(h.RenderRegion(asUser("u1"), spec, map[string]string{"grp": "a"}))
	assertGated(t, "top-level region", out, &runs)

	noKeys := New(Env{Logger: h.env.Logger})
	shut2 := testChannel(noKeys, "shut/{grp}", denyAll)
	spec2 := countedRegion(noKeys, &runs, "secret", shut2)
	out = string(noKeys.RenderRegion(asUser("u1"), spec2, map[string]string{"grp": "a"}))
	assertGated(t, "region on a hub with no keys", out, &runs)
}

// A region nested in an admitted parent's render is gated on its own
// channels.
func TestDeniedNestedRegionNeverRenders(t *testing.T) {
	h := newTestHub(newMemStore())
	open := testChannel(h, "open/{grp}", nil)
	shut := testChannel(h, "shut/{grp}", denyAll)
	var runs atomic.Int32
	child := countedRegion(h, &runs, "secret", shut)
	var inner string
	parent := &RegionSpec{Name: uniq("parent"), Channels: []*ChannelSpec{open},
		Render: func(ctx context.Context, p map[string]string) (render.HTML, error) {
			inner = string(h.RenderRegion(ctx, child, p))
			return render.HTML("parent:" + inner), nil
		}}
	h.RegisterRegion(parent)
	out := string(h.RenderRegion(asUser("u1"), parent, map[string]string{"grp": "a"}))
	if !strings.Contains(out, "parent:") || !strings.Contains(out, "data-cui-live=") {
		t.Fatalf("the admitted parent did not render: %q", out)
	}
	assertGated(t, "nested region", inner, &runs)
}

// A region whose params are past the descriptor bound renders static,
// but only after its joins admit the viewer.
func TestDeniedRegionPastTheDescriptorBoundNeverRenders(t *testing.T) {
	h := newTestHub(newMemStore())
	shut := testChannel(h, "shut/{grp}", denyAll)
	var runs atomic.Int32
	spec := countedRegion(h, &runs, "secret", shut)
	p := map[string]string{"grp": "a", "pad": strings.Repeat("a", 1600)}
	out := string(h.RenderRegion(asUser("u1"), spec, p))
	assertGated(t, "region past the descriptor bound", out, &runs)
}

// One request runs each address's join once: a parent and the regions
// nested in it share the answer, and so do sibling regions rendered on a
// context WithJoinMemo set up. Another viewer on the same context gets
// its own answer.
func TestRegionJoinRunsOncePerAddressPerRequest(t *testing.T) {
	h := newTestHub(newMemStore())
	var joins atomic.Int32
	ch := testChannel(h, "grp/{grp}", func(context.Context, map[string]string) (string, error) {
		joins.Add(1)
		return "member", nil
	})
	var runs atomic.Int32
	child := countedRegion(h, &runs, "child", ch)
	parent := &RegionSpec{Name: uniq("parent"), Channels: []*ChannelSpec{ch},
		Render: func(ctx context.Context, p map[string]string) (render.HTML, error) {
			return h.RenderRegion(ctx, child, p) + h.RenderRegion(ctx, child, p), nil
		}}
	h.RegisterRegion(parent)
	p := map[string]string{"grp": "a"}

	h.RenderRegion(asUser("u1"), parent, p)
	if joins.Load() != 1 || runs.Load() != 2 {
		t.Fatalf("a parent and two nested regions on one address ran %d joins and %d renders, want 1 and 2", joins.Load(), runs.Load())
	}
	joins.Store(0)
	ctx := WithJoinMemo(asUser("u1"))
	h.RenderRegion(ctx, parent, p)
	h.RenderRegion(ctx, child, p)
	if joins.Load() != 1 {
		t.Fatalf("sibling regions in one request ran %d joins, want 1", joins.Load())
	}
	h.RenderRegion(inTenant(ctx, "t2"), child, p)
	if joins.Load() != 2 {
		t.Fatalf("another tenant on the same request reused an answer: %d joins, want 2", joins.Load())
	}

	joins.Store(0)
	desc := h.sign(asUser("u1"), descriptor{Name: parent.Name, Params: p})
	if _, code := syncAs(t, h, asUser("u1"), syncRequest{Regions: []syncRegion{{I: 0, D: desc}}}); code != http.StatusOK {
		t.Fatal(code)
	}
	if joins.Load() != 1 {
		t.Fatalf("a sync of a parent with nested regions ran %d joins, want 1", joins.Load())
	}
}

// The memo keeps at most maxJoinMemo answers; past that a join runs each
// time and nothing more is kept.
func TestJoinMemoIsBounded(t *testing.T) {
	h := newTestHub(newMemStore())
	var joins atomic.Int32
	ch := testChannel(h, "grp/{grp}", func(context.Context, map[string]string) (string, error) {
		joins.Add(1)
		return "member", nil
	})
	ctx := WithJoinMemo(asUser("u1"))
	for i := range maxJoinMemo + 10 {
		p := map[string]string{"grp": fmt.Sprint(i)}
		h.joinOnce(ctx, ch, p, "grp/"+p["grp"])
	}
	m := ctx.Value(joinMemoKey{}).(*joinMemo)
	if len(m.aud) != maxJoinMemo {
		t.Fatalf("the memo holds %d answers, want %d", len(m.aud), maxJoinMemo)
	}
	joins.Store(0)
	h.joinOnce(ctx, ch, map[string]string{"grp": "0"}, "grp/0")
	last := fmt.Sprint(maxJoinMemo + 5)
	h.joinOnce(ctx, ch, map[string]string{"grp": last}, "grp/"+last)
	if joins.Load() != 1 {
		t.Fatalf("after the memo filled, a kept and an unkept address ran %d joins, want 1", joins.Load())
	}
}
