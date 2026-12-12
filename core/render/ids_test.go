package render

import (
	"context"
	"slices"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

func TestUniqueIDSuffixesRepeats(t *testing.T) {
	ctx := WithIDScope(context.Background())
	ReserveID(ctx, "plans")
	got := []string{
		UniqueID(ctx, "features"),
		UniqueID(ctx, "features"),
		UniqueID(ctx, "features-3"),
		UniqueID(ctx, "features"),
		UniqueID(ctx, "plans"),
	}
	want := []string{"features", "features-2", "features-3", "features-4", "plans-2"}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("call %d = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestUniqueIDWithoutScopeKeepsID(t *testing.T) {
	ctx := context.Background()
	if a, b := UniqueID(ctx, "x"), UniqueID(ctx, "x"); a != "x" || b != "x" {
		t.Errorf("no scope: %q, %q", a, b)
	}
	var none context.Context // a component config whose Ctx is unset
	if got := UniqueID(none, "x"); got != "x" {
		t.Errorf("nil ctx: %q", got)
	}
}

func TestRegionBatchSettlesInOrder(t *testing.T) {
	ctx := WithIDScope(context.Background())
	UniqueID(ctx, "a") // the screen took "a" before the regions
	render := func(rctx context.Context) HTML {
		x, y := UniqueID(rctx, "a"), UniqueID(rctx, "b")
		ReserveID(rctx, "keep")
		return HTML(`<h2 id="` + x + `"></h2><p aria-labelledby="` + x + `-title" id="` + y + `"></p>`)
	}
	b := NewRegionBatch(ctx, 2)
	// Region 1 renders first, region 0 second: Settle order decides.
	h1 := render(b.Context(1))
	h0 := render(b.Context(0))
	got := []HTML{b.Settle(0)(h0), b.Settle(1)(h1)}
	want := []HTML{
		`<h2 id="a-2"></h2><p aria-labelledby="a-2-title" id="b"></p>`,
		`<h2 id="a-3"></h2><p aria-labelledby="a-3-title" id="b-2"></p>`,
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("region %d = %s, want %s", i, got[i], want[i])
		}
	}
	if got := UniqueID(ctx, "keep"); got != "keep-2" {
		t.Errorf("a region's explicit id is not taken on the page: %q", got)
	}
}

func TestRegionBatchNestsInARegion(t *testing.T) {
	ctx := WithIDScope(context.Background())
	outer := NewRegionBatch(ctx, 1)
	octx := outer.Context(0)
	inner := NewRegionBatch(octx, 2)
	h0, h1 := HTML(UniqueID(inner.Context(0), "a")), HTML(UniqueID(inner.Context(1), "a"))
	h := inner.Settle(0)(h0) + " " + inner.Settle(1)(h1)
	if got := outer.Settle(0)(h); got != "a a-2" {
		t.Errorf("nested = %q, want %q", got, "a a-2")
	}
}

func TestRegionBatchOwnsChildSuffixes(t *testing.T) {
	ctx := WithIDScope(context.Background())
	b := NewRegionBatch(ctx, 2)
	children := []string{"-title"}
	UniqueID(b.Context(0), "card", children...)
	UniqueID(b.Context(0), "card.tab", children...)
	ReserveID(b.Context(0), "panel", children...)
	children[0] = "-label"

	var ids []string
	for _, id := range []string{"card", "card.tab", "panel"} {
		ids = append(ids, UniqueID(b.Context(1), id+"-title"), UniqueID(b.Context(1), id+"-label"))
	}
	b.Settle(0)
	want := HTML("card-title-2 card-label card.tab-title-2 card.tab-label panel-title-2 panel-label")
	if got := b.Settle(1)(HTML(strings.Join(ids, " "))); got != want {
		t.Errorf("settled ids = %q, want %q", got, want)
	}
}

func TestRegionBatchUnsafeIDKeepsBytes(t *testing.T) {
	ctx := WithIDScope(context.Background())
	b := NewRegionBatch(ctx, 1)
	rctx := b.Context(0)
	h := HTML(UniqueID(rctx, "a.b") + " " + UniqueID(rctx, "a.b"))
	if got := b.Settle(0)(h); got != "a.b a.b-2" {
		t.Errorf("unsafe ids = %q", got)
	}
}

func TestRegionBatchWithoutScope(t *testing.T) {
	b := NewRegionBatch(context.Background(), 2)
	if got := UniqueID(b.Context(1), "a"); got != "a" {
		t.Errorf("no scope: %q", got)
	}
	if got := b.Settle(1)("x"); got != "x" {
		t.Errorf("settle: %q", got)
	}
}

func TestUniqueIDTakesTheFamily(t *testing.T) {
	ctx := WithIDScope(context.Background())
	got := []string{
		UniqueID(ctx, "features", "-title"),
		UniqueID(ctx, "features-title", "-title"),
		UniqueID(ctx, "features"),
	}
	want := []string{"features", "features-title-2", "features-2"}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("call %d = %q, want %q", i, got[i], want[i])
		}
	}
	ReserveID(ctx, "plans", "-title")
	if got := UniqueID(ctx, "plans-title"); got != "plans-title-2" {
		t.Errorf("an explicit id's family is taken: %q", got)
	}
}

func TestRegionExplicitIDWins(t *testing.T) {
	ctx := WithIDScope(context.Background())
	b := NewRegionBatch(ctx, 2)
	// Region 0 derives "features" before region 1 (and region 0 itself)
	// names it explicitly.
	h0 := HTML(UniqueID(b.Context(0), "features", "-title"))
	ReserveID(b.Context(0), "plans")
	ReserveID(b.Context(1), "features")
	h1 := HTML(UniqueID(b.Context(1), "plans"))
	got := []HTML{b.Settle(0)(h0), b.Settle(1)(h1)}
	if got[0] != "features-2" || got[1] != "plans-2" {
		t.Errorf("derived ids = %v, want [features-2 plans-2]", got)
	}
}

func TestUnsafeIDsSettleAcrossRegions(t *testing.T) {
	ctx := WithIDScope(context.Background())
	b := NewRegionBatch(ctx, 3)
	// Region 1 renders first; both derive a tab strip named "cart.view".
	h1 := HTML(UniqueID(b.Context(1), "cart.view", "-tab-0") + "-tab-0")
	h0 := HTML(UniqueID(b.Context(0), "cart.view", "-tab-0") + "-tab-0")
	// Region 2 names "x.y" explicitly after region 0 derived it.
	h2 := HTML(UniqueID(b.Context(0), "x.y"))
	ReserveID(b.Context(2), "x.y")
	got := []HTML{b.Settle(0)(h0 + " " + h2), b.Settle(1)(h1)}
	want := []HTML{"cart.view-tab-0 x.y-2", "cart.view-2-tab-0"}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("region %d = %q, want %q", i, got[i], want[i])
		}
	}
	// A region nested in a region settles through the outer one.
	ob := NewRegionBatch(ctx, 1)
	ib := NewRegionBatch(ob.Context(0), 1)
	ih := HTML(UniqueID(ib.Context(0), "cart.view"))
	ih = ib.Settle(0)(ih)
	if got := ob.Settle(0)(ih); got != "cart.view-3" {
		t.Errorf("nested unsafe id = %q, want cart.view-3", got)
	}
	// In a namespace the unsafe id takes the namespace as well.
	nb := NewRegionBatch(WithIDNamespace(ctx, "cart"), 1)
	h := HTML(UniqueID(nb.Context(0), "a.b"))
	if got := nb.Settle(0)(h); got != "cart--a.b" {
		t.Errorf("namespaced unsafe id = %q, want cart--a.b", got)
	}
}

func TestNamespaceBoundaryIsUnambiguous(t *testing.T) {
	page := WithIDScope(context.Background())
	a := UniqueID(WithIDNamespace(page, "a"), "b--c", "-tab-0")
	ab := UniqueID(WithIDNamespace(page, "a--b"), "c", "-tab-0")
	if a == ab {
		t.Errorf("islands a and a--b both derived %q", a)
	}
	for _, ns := range []string{"a-", "-a", "a_b", "A"} {
		got := UniqueID(WithIDNamespace(page, ns), "x")
		if strings.Contains(strings.TrimSuffix(got, "--x"), "--") || strings.HasSuffix(strings.TrimSuffix(got, "--x"), "-") {
			t.Errorf("namespace %q gives %q: the boundary is not the first --", ns, got)
		}
	}
	if got := UniqueID(WithIDNamespace(page, "my-cart"), "features"); got != "my-cart--features" {
		t.Errorf("a plain namespace reads %q, want my-cart--features", got)
	}
}

func TestNamespaceIsTokenSafe(t *testing.T) {
	ns := `x" onmouseover="alert(1)" data-x="`
	page := WithIDScope(context.Background())
	if got := UniqueID(WithIDNamespace(page, ns), "f"); !tokenSafe(got, nil) {
		t.Errorf("namespaced id %q carries unsafe bytes", got)
	}
	b := NewRegionBatch(WithIDNamespace(page, ns), 1)
	h := HTML(`<h2 id="` + UniqueID(b.Context(0), "features") + `">`)
	got := string(b.Settle(0)(h))
	id := strings.TrimSuffix(strings.TrimPrefix(got, `<h2 id="`), `">`)
	if !tokenSafe(id, nil) {
		t.Errorf("settled id %q carries unsafe bytes: %s", id, got)
	}
}

func TestSettleIDsFollowsNestedRegions(t *testing.T) {
	ctx := WithIDScope(context.Background())
	UniqueID(ctx, "a")
	outer := NewRegionBatch(ctx, 1)
	inner := NewRegionBatch(WithIDNamespace(outer.Context(0), "cart"), 1)
	plain := NewRegionBatch(outer.Context(0), 1)
	kept := UniqueID(inner.Context(0), "b") + " " + UniqueID(outer.Context(0), "a") + " " +
		UniqueID(inner.Context(0), "c.d") + " " + UniqueID(plain.Context(0), "a")
	if got := SettleIDs(ctx, kept); got != kept {
		t.Errorf("before any settle: %q", got)
	}
	inner.Settle(0)("")
	plain.Settle(0)("")
	outer.Settle(0)("")
	if want := "cart--b a-2 cart--c.d a-3"; SettleIDs(ctx, kept) != want {
		t.Errorf("settled = %q, want %q", SettleIDs(ctx, kept), want)
	}
}

// An id a component writes without ReserveID still wins over a derived
// one once the region's output is read for its id attributes.
func TestRegionReservesRenderedIDs(t *testing.T) {
	ctx := WithIDScope(context.Background())
	b := NewRegionBatch(ctx, 2)
	h0 := HTML(`<b id="` + UniqueID(b.Context(0), "counter") + `"></b>`)
	h1 := HTML(`<i id="counter"></i><i data-id="plans" id="a&amp;b"></i>`)
	b.ReserveRendered(0, h0)
	b.ReserveRendered(1, h1)
	got := string(b.Settle(0)(h0))
	if got != `<b id="counter-2"></b>` {
		t.Errorf("derived id = %s, want counter-2 beside the written counter", got)
	}
	// The written ids are reserved as the page spells them, unescaped;
	// data-id is no id.
	if UniqueID(ctx, "a&b") != "a&b-2" || UniqueID(ctx, "plans") != "plans" {
		t.Error("ReserveRendered read the wrong attributes")
	}
}

// An explicit id that only starts like a placeholder is reserved like
// any other; a real placeholder is not.
func TestReserveIDTakesTokenLookalike(t *testing.T) {
	ctx := WithIDScope(context.Background())
	ReserveID(ctx, "gofastr-idref-guide")
	if got := UniqueID(ctx, "gofastr-idref-guide"); got != "gofastr-idref-guide-2" {
		t.Errorf("derived id = %q, want the explicit lookalike reserved", got)
	}
	b := NewRegionBatch(ctx, 1)
	tok := UniqueID(b.Context(0), "plans")
	ReserveID(ctx, tok)
	if got := b.Settle(0)(HTML(tok)); got != "plans" {
		t.Errorf("a placeholder was reserved as an id: %q", got)
	}
}

// Only an element's own id attribute is read: a comment, another
// attribute's value and script text are not.
func TestWrittenIDsReadElementsOnly(t *testing.T) {
	h := `<!-- a > b <i id="a"> --><p title=' id="b" ' data-x=" id=&quot;c&quot;"></p>` +
		`<script>x = '<i id="d">'</script><style>/* <i id="e"> */</style>` +
		`<textarea></textareax><b id="i"></b></textarea><iframe><b id="j"></b></iframe>` +
		`<i class=x id="f"></i><input id=g><br ID='h'/>`
	got := strings.Join(writtenIDs(h), " ")
	if got != "f g h" {
		t.Errorf("writtenIDs = %q, want \"f g h\"", got)
	}
}

// An attribute decodes character references by the attribute rules: a
// legacy entity with no semicolon stays literal before a letter, a
// digit or "=". Text rules turned id="a&notit;" into a¬it; and left the
// real id unreserved.
func TestWrittenIDsAttributeEntities(t *testing.T) {
	cases := map[string]string{
		`<i id="a&notit;">`:       "a&notit;",
		`<i id="a&not=1">`:        "a&not=1",
		`<i id="a&amp1">`:         "a&amp1",
		`<i id="a&not;b">`:        "a¬b",
		`<i id="a&not b">`:        "a¬ b",
		`<i id="a&notin;b">`:      "a∉b",
		`<i id="a&#65;&#x42;">`:   "aAB",
		`<i id="a&amp;&lt">`:      "a&<",
		`<i id="a&bogus;">`:       "a&bogus;",
		`<i id="&semi;x">`:        ";x",
		`<i id=a&notit;>`:         "a&notit;",
		`<i id="a&#65x">`:         "aAx",
		`<i id="&AMP">`:           "&",
		`<i id="&ampx;">`:         "&ampx;",
		`<i id="a&#x;">`:          "a&#x;",
		`<i id="a&#;">`:           "a&#;",
		`<i id="a&#0">`:           "a\uFFFD",
		`<i id="a&#4294967361;">`: "a\uFFFD",
		`<i id="a&#xD800;">`:      "a\uFFFD",
		`<i id="a&#128;">`:        "a€",
		`<i id="a&#x1F600;">`:     "a😀",
	}
	for in, want := range cases {
		if got := writtenIDs(in); len(got) != 1 || got[0] != want {
			t.Errorf("writtenIDs(%s) = %q, want %q", in, got, want)
		}
	}
}

// A kind namespace never meets a plain one: island "_l-a" encodes its
// underscore, outlet "a" of kind l does not. A kind outside g-z or an
// empty namespace panics.
func TestIDNamespaceKindIsApart(t *testing.T) {
	ctx := WithIDScope(context.Background())
	outlet := UniqueID(WithIDNamespaceKind(ctx, 'l', "a"), "x")
	island := UniqueID(WithIDNamespace(ctx, "_l-a"), "x")
	if outlet != "_l-a--x" || island == outlet {
		t.Errorf("outlet id %q, island id %q: want _l-a--x and another", outlet, island)
	}
	for name, f := range map[string]func(){
		"kind a":   func() { WithIDNamespaceKind(ctx, 'a', "x") },
		"kind {":   func() { WithIDNamespaceKind(ctx, '{', "x") },
		"empty ns": func() { WithIDNamespaceKind(ctx, 'l', "") },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: no panic", name)
				}
			}()
			f()
		}()
	}
}

func TestHasIDScope(t *testing.T) {
	var none context.Context // scopeOf reads a nil context as no scope
	if HasIDScope(context.Background()) || HasIDScope(none) {
		t.Error("a context with no scope reports one")
	}
	if !HasIDScope(WithIDScope(context.Background())) {
		t.Error("WithIDScope's context reports none")
	}
}

// With no scope a batch reserves nothing; after the first Settle,
// ReserveRendered reserves in the parent scope at once.
func TestReserveRenderedEdges(t *testing.T) {
	NewRegionBatch(context.Background(), 1).ReserveRendered(0, `<i id="x">`)
	ctx := WithIDScope(context.Background())
	b := NewRegionBatch(ctx, 1)
	h := HTML(`<b id="` + UniqueID(b.Context(0), "y") + `"></b>`)
	b.Settle(0)(h)
	b.ReserveRendered(0, `<i id="late">`)
	if got := UniqueID(ctx, "late"); got != "late-2" {
		t.Errorf("UniqueID after a late ReserveRendered = %q, want late-2", got)
	}
}

func TestNamespacedRegionExplicitIDWins(t *testing.T) {
	ctx := WithIDScope(context.Background())
	b := NewRegionBatch(ctx, 1)
	rctx := b.Context(0)
	kctx := WithIDNamespaceKind(rctx, 'k', "l:shell")
	h := HTML(`<header id="` + UniqueID(kctx, "shared") + `"></header><span id="_k-l_3ashell--shared"></span>`)
	b.ReserveRendered(0, h)
	got := string(b.Settle(0)(h))
	want := `<header id="_k-l_3ashell--shared-2"></header><span id="_k-l_3ashell--shared"></span>`
	if got != want {
		t.Errorf("namespaced explicit collision:\ngot:  %s\nwant: %s", got, want)
	}
}

func TestGeneratedNamespaceResolvesPlaceholderBeforeEncoding(t *testing.T) {
	ctx := WithIDScope(context.Background())
	b := NewRegionBatch(ctx, 1)
	rctx := b.Context(0)
	parent := UniqueID(rctx, "toolbar")
	child := UniqueID(WithIDNamespace(rctx, parent), "search")
	h := HTML(`<div id="` + parent + `"><input id="` + child + `"></div>`)
	b.ReserveRendered(0, h)
	got := string(b.Settle(0)(h))
	want := `<div id="toolbar"><input id="toolbar--search"></div>`
	if got != want {
		t.Errorf("generated namespace leaked placeholder:\ngot:  %s\nwant: %s", got, want)
	}

	// Colliding explicit "toolbar" suffixes parent to toolbar-2 and resolves namespace to toolbar-2--search.
	ctx2 := WithIDScope(context.Background())
	b2 := NewRegionBatch(ctx2, 1)
	rctx2 := b2.Context(0)
	parent2 := UniqueID(rctx2, "toolbar")
	child2 := UniqueID(WithIDNamespace(rctx2, parent2), "search")
	h2 := HTML(`<div id="` + parent2 + `"><input id="` + child2 + `"></div><span id="toolbar"></span>`)
	b2.ReserveRendered(0, h2)
	got2 := string(b2.Settle(0)(h2))
	want2 := `<div id="toolbar-2"><input id="toolbar-2--search"></div><span id="toolbar"></span>`
	if got2 != want2 {
		t.Errorf("collided generated namespace:\ngot:  %s\nwant: %s", got2, want2)
	}
}

func TestRegionBatchPreviewDoesNotMutateScope(t *testing.T) {
	page := WithIDScope(context.Background())
	ReserveID(page, "taken")

	b := NewRegionBatch(page, 1)
	rctx := b.Context(0)
	first := UniqueID(rctx, "taken")
	nsCtx := WithIDNamespaceKind(rctx, 'k', "l:shell")
	second := UniqueID(nsCtx, "shared")
	genNS := WithIDNamespace(rctx, first)
	third := UniqueID(genNS, "item")
	raw := HTML(`<a id="` + first + `"></a><b id="` + second + `"></b><c id="` + third + `"></c><d id="_k-l_3ashell--shared"></d>`)
	b.ReserveRendered(0, raw)

	prev1 := b.Preview(0)(raw)
	prev2 := b.Preview(0)(raw)
	if prev1 != prev2 {
		t.Fatalf("Preview mutated state across calls:\nfirst:  %s\nsecond: %s", prev1, prev2)
	}
	settled := b.Settle(0)(raw)
	if prev1 != settled {
		t.Fatalf("Preview != Settle:\npreview: %s\nsettled: %s", prev1, settled)
	}
	want := HTML(`<a id="taken-2"></a><b id="_k-l_3ashell--shared-2"></b><c id="taken-2--item"></c><d id="_k-l_3ashell--shared"></d>`)
	if settled != want {
		t.Errorf("settled = %s, want %s", settled, want)
	}
}

func TestNestedBatchGeneratedNamespaceResolvesPlaceholder(t *testing.T) {
	for _, collide := range []bool{false, true} {
		page := WithIDScope(context.Background())
		outer := NewRegionBatch(page, 1)
		inner := NewRegionBatch(outer.Context(0), 1)
		ictx := inner.Context(0)
		if collide {
			ReserveID(ictx, "toolbar")
		}
		toolbar := UniqueID(ictx, "toolbar")
		nsCtx := WithIDNamespace(ictx, toolbar)
		search := UniqueID(nsCtx, "search")
		raw := HTML(`<div id="` + toolbar + `"><input id="` + search + `"></div>`)
		innerOut := inner.Settle(0)(raw)
		got := outer.Settle(0)(innerOut)
		want := HTML(`<div id="toolbar"><input id="toolbar--search"></div>`)
		if collide {
			want = HTML(`<div id="toolbar-2"><input id="toolbar-2--search"></div>`)
		}
		if got != want {
			t.Errorf("collide=%v:\ngot:  %s\nwant: %s", collide, got, want)
		}
	}
}

func TestRegionBatchPreviewAfterPartialSettleDoesNotDoubleCount(t *testing.T) {
	page := WithIDScope(context.Background())
	b := NewRegionBatch(page, 2)
	id0 := UniqueID(b.Context(0), "x")
	id1 := UniqueID(b.Context(1), "x")
	r0 := HTML(`<i id="` + id0 + `"></i>`)
	r1 := HTML(`<i id="` + id1 + `"></i>`)

	if got := b.Settle(0)(r0); got != `<i id="x"></i>` {
		t.Fatalf("Settle(0) = %s, want <i id=\"x\"></i>", got)
	}
	if got := b.Preview(0)(r0); got != `<i id="x"></i>` {
		t.Fatalf("Preview(0) after Settle(0) = %s, want <i id=\"x\"></i>", got)
	}
	if got := b.Preview(1)(r1); got != `<i id="x-2"></i>` {
		t.Fatalf("Preview(1) after Settle(0) = %s, want <i id=\"x-2\"></i>", got)
	}
	if got := b.Settle(1)(r1); got != `<i id="x-2"></i>` {
		t.Fatalf("Settle(1) = %s, want <i id=\"x-2\"></i>", got)
	}
}

func TestRegionBatchResetClearsUnsettledRegion(t *testing.T) {
	page := WithIDScope(context.Background())
	b := NewRegionBatch(page, 2)
	r0 := HTML(`<a id="` + UniqueID(b.Context(0), "x") + `"></a>`)
	_ = UniqueID(b.Context(1), "x")
	b.ReserveRendered(1, `<b id="discarded"></b>`)
	b.Reset(1)
	r1 := HTML(`<c id="` + UniqueID(b.Context(1), "discarded") + `"></c>`)
	s0, s1 := b.Settle(0), b.Settle(1)
	if got := s0(r0); got != `<a id="x"></a>` {
		t.Errorf("region 0 = %s, want <a id=\"x\"></a>", got)
	}
	if got := s1(r1); got != `<c id="discarded"></c>` {
		t.Errorf("region 1 after Reset = %s, want <c id=\"discarded\">", got)
	}
}

func TestDerivedIDFromNamespacedIDResolvesPlaceholder(t *testing.T) {
	page := WithIDScope(context.Background())
	b := NewRegionBatch(page, 1)
	rctx := b.Context(0)
	ReserveID(rctx, "cart--title-help")
	ReserveID(rctx, "cart--title&help")
	title := UniqueID(WithIDNamespace(rctx, "cart"), "title")
	help := UniqueID(rctx, title+"-help")
	unsafeHelp := UniqueID(rctx, title+"&help")
	raw := HTML(`<h2 id="` + title + `"></h2><p id="` + help + `"></p><span id="` + Escape(unsafeHelp) + `"></span>`)

	prev := b.Preview(0)(raw)
	settled := b.Settle(0)(raw)
	want := HTML(`<h2 id="cart--title"></h2><p id="cart--title-help-2"></p><span id="cart--title&amp;help-2"></span>`)
	if prev != want {
		t.Errorf("preview = %s, want %s", prev, want)
	}
	if settled != want {
		t.Errorf("settled = %s, want %s", settled, want)
	}
	if got := SettleIDs(page, help); got != "cart--title-help-2" {
		t.Errorf("SettleIDs(help) = %q, want cart--title-help-2", got)
	}
}

func TestResolvePendingTokenTerminatesOnSelfAndCyclicRefs(t *testing.T) {
	page := WithIDScope(context.Background())
	p := tokenPrefix + "99x0x"
	selfRep := &tokenReplacer{
		prefix: p,
		tokens: []settledToken{
			{z: p + "0z-extra", hasZ: true},
			{z: p + "2z", hasZ: true},
			{z: p + "1z", hasZ: true},
		},
	}
	if got := resolvePendingToken(page, selfRep, p+"0z"); got != p+"0z-extra" {
		t.Errorf("self-reference expansion = %q, want %q", got, p+"0z-extra")
	}
	if got := resolvePendingToken(page, selfRep, p+"1z"); got != p+"1z" {
		t.Errorf("cyclic expansion = %q, want %q", got, p+"1z")
	}
}

func TestRegionBatchRebindPreservesValuesCancelAndNamespaces(t *testing.T) {
	type ctxKey struct{}
	page := WithIDScope(context.Background())
	b := NewRegionBatch(page, 2)

	cancelCtx, cancel := context.WithCancel(b.Context(1))
	defer cancel()
	valCtx := context.WithValue(cancelCtx, ctxKey{}, "keep-me")
	nsCtx := WithIDNamespaceKind(valCtx, 'k', "g:/docs/:sub~nav")

	rebound := b.Rebind(0, nsCtx)
	if rebound.Value(ctxKey{}) != "keep-me" {
		t.Fatalf("Rebind dropped context value: %v", rebound.Value(ctxKey{}))
	}
	idFromRebound := UniqueID(rebound, "x")
	b.Reset(1)
	idFromRegion1 := UniqueID(WithIDNamespaceKind(b.Context(1), 'k', "g:/docs/:sub~nav"), "x")

	cancel()
	if rebound.Err() != context.Canceled {
		t.Errorf("Rebind dropped cancellation: err=%v", rebound.Err())
	}

	s0, s1 := b.Settle(0), b.Settle(1)
	got0 := string(s1(s0(HTML(idFromRebound))))
	got1 := string(s1(s0(HTML(idFromRegion1))))
	if got0 != "_k-g_3a_2fdocs_2f_3asub_7enav--x" {
		t.Errorf("rebound ID = %q, want _k-g_3a_2fdocs_2f_3asub_7enav--x", got0)
	}
	if got1 != "_k-g_3a_2fdocs_2f_3asub_7enav--x-2" {
		t.Errorf("subsequent region 1 ID = %q, want _k-g_3a_2fdocs_2f_3asub_7enav--x-2", got1)
	}
}

func writtenIDsReference(s string) []string {
	var out []string
	z := html.NewTokenizer(strings.NewReader(s))
	for {
		switch z.Next() {
		case html.ErrorToken:
			return out
		case html.StartTagToken, html.SelfClosingTagToken:
			if id := referenceTagID(z); id != "" && !containsToken(id) {
				out = append(out, id)
			}
		}
	}
}

func referenceTagID(z *html.Tokenizer) string {
	_, more := z.TagName()
	for more {
		var k, v []byte
		k, v, more = z.TagAttr()
		if string(k) == "id" {
			return string(v)
		}
	}
	return ""
}

func TestWrittenIDsMatchesHTMLTokenizer(t *testing.T) {
	cases := []string{
		`<div id="a"></div>`,
		`<DIV ID='b' id="c"></DIV>`,
		`<span id=unquoted></span><br id=self/>`,
		`<!-- <div id="commented"> --> <p id="after-comment"></p>`,
		`<script>var s = '<div id="in-script">';</script><div id="after-script"></div>`,
		`<style>#x { content: "<b id='in-style'>"; }</style><i id="after-style"></i>`,
		`<textarea><b id="in-ta"></b></textarea><b id="after-ta"></b>`,
		`<title><b id="in-title"></b></title><b id="after-title"></b>`,
		`<xmp><b id="in-xmp"></b></xmp><b id="after-xmp"></b>`,
		`<a id="a&amp;b"></a><a id="a&copy=1"></a><a id="&#x41;&#66;"></a>`,
		`<A id=&">`,
		`<a id='&amp;"'></a>`,
		`<div id="a` + "\r\n" + `b"></div>`,
		`<div data-x=">" id="quoted-gt"></div>`,
		`<div data-x='>' id="single-quoted-gt"></div>`,
		`a < b <div id="after-lt"></div>`,
		`<div id="unfinished"`,
		`<div id=""></div><div id></div>`,
		`<input disabled id="after-bool" checked><svg><g id="in-svg"/></svg>`,
		`<?xml id="pi"?><!DOCTYPE html><!bogus id="bogus"><p id="ok"></p>`,
		`<a id="a" data-id="b" xid="c" id="dup"></a>`,
		`<script><!--<script></script><textarea>--></script><p id=real>`,
		`<script><!--<script><p id="fake"></script>--></script><p id="after-escaped">`,
		`</div title="><i id=ghost>"><p id=real>`,
		`</div title="><script>"><p id=real>`,
		`<script></script title="><script>"><p id=real>`,
		`<style></style data-x=">"><p id=real>`,
		`<script>` + strings.Repeat(`</x>`, 2000) + `</script><p id="after-many-end">`,
	}
	for _, tc := range cases {
		got := writtenIDs(tc)
		want := writtenIDsReference(tc)
		if !slices.Equal(got, want) {
			t.Errorf("writtenIDs(%q) = %#v, want %#v", tc, got, want)
		}
	}
}

func FuzzWrittenIDsMatchesHTMLTokenizer(f *testing.F) {
	seeds := []string{
		`<div id="a"><span id='b'></span></div>`,
		`<!-- <i id="c"> --><script><i id="d"></script><i id="e">`,
		`<a id="x&amp;y" id="z">`,
		`<div data=">" id=foo/bar><p id="unclosed"`,
		`<textarea><div id="in"></textarea><div id="out">`,
		`<!><!---><b id="after-short-comment">`,
		`<p id = "spaced" >`,
		`<script><!--<script></script><textarea>--></script><p id=real>`,
		`</div title="><i id=ghost>"><p id=real>`,
		`</div title="><script>"><p id=real>`,
	}
	for _, s := range seeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		got := writtenIDs(s)
		want := writtenIDsReference(s)
		if !slices.Equal(got, want) {
			t.Fatalf("writtenIDs(%q) = %#v, want %#v", s, got, want)
		}
	})
}
