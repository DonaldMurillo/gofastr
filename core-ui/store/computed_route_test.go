package store

import (
	"context"
	"strings"
	"testing"
)

func mustPanicNaming(t *testing.T, name, what string, fn func()) {
	t.Helper()
	defer func() {
		r := recover()
		msg, _ := r.(string)
		if r == nil || !strings.Contains(msg, name) {
			t.Errorf("%s: want panic naming %s, got %v", what, name, r)
		}
	}()
	fn()
}

func TestComputedEmitsWiringAttrs(t *testing.T) {
	resetForTest()
	_ = New("org").String("companyName", "Acme")
	out := string(Computed[string](New("org"), "greeting", "greet", "org.companyName").Bind(context.Background(), "h1", nil))
	for _, want := range []string{`data-cui-signal="org.greeting"`, `data-cui-computed="greet"`, `data-cui-computed-deps="org.companyName"`} {
		if !strings.Contains(out, want) {
			t.Errorf("computed bind missing %q: %s", want, out)
		}
	}
}

func TestComputedExcludedFromSeedButDepsSeeded(t *testing.T) {
	resetForTest()
	_ = New("org").String("companyName", "Acme")
	_ = Computed[string](New("org"), "greeting", "greet", "org.companyName")
	seed := ResolveSeed(context.Background(), []string{"org.companyName", "org.greeting"})
	if _, ok := seed["org.greeting"]; ok || seed["org.companyName"] != "Acme" {
		t.Errorf("unexpected seed: %v", seed)
	}
}

func TestComputedMultipleDeps(t *testing.T) {
	resetForTest()
	_ = New("cart").Int("a", 1)
	_ = New("cart").Int("b", 2)
	out := string(Computed[int](New("cart"), "total", "sum", "cart.a", "cart.b").Bind(context.Background(), "span", nil))
	if !strings.Contains(out, `data-cui-computed-deps="cart.a,cart.b"`) {
		t.Errorf("multi-dep list wrong: %s", out)
	}
}

func TestComputedSnapshotsDeps(t *testing.T) {
	resetForTest()
	cart := New("cart")
	deps := []string{cart.Int("a", 1).Name(), cart.Int("b", 2).Name()}
	total := Computed[int](cart, "total", "sum", deps...)
	deps[0] = total.Name()
	if out := string(total.Bind(context.Background(), "span", nil)); !strings.Contains(out, `data-cui-computed-deps="cart.a,cart.b"`) {
		t.Fatalf("deps mutated: %s", out)
	}
}

func TestComputedNameConflictPanics(t *testing.T) {
	resetForTest()
	_ = New("x").String("v", "1")
	mustPanic(t, "redeclare value as computed", func() { _ = Computed[string](New("x"), "v", "r") })
}

func TestComputedRedeclareDifferentDepsPanics(t *testing.T) {
	for _, tt := range []struct {
		name, reducer, dep string
		want               any
	}{
		{"different deps", "sum", "cart.total", `store: computed "cart.total" re-declared with a different reducer or dependencies ("sum" ["cart.a"] vs "sum" ["cart.total"])`},
		{"different reducer", "other", "cart.a", `store: computed "cart.total" re-declared with a different reducer or dependencies ("sum" ["cart.a"] vs "other" ["cart.a"])`},
		{"identical", "sum", "cart.a", nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			resetForTest()
			cart := New("cart")
			_ = cart.Int("a", 1)
			_ = Computed[int](cart, "total", "sum", "cart.a")
			defer func() {
				if got := recover(); got != tt.want {
					t.Fatalf("panic = %v, want %v", got, tt.want)
				}
			}()
			_ = Computed[int](cart, "total", tt.reducer, tt.dep)
		})
	}
}

func TestComputedRefusesCycles(t *testing.T) {
	refused := map[string]string{"self": "c.a", "pair": "c.b", "three": "c.c"}
	paths := map[string]string{"self": "c.a -> c.a", "pair": "c.b -> c.a -> c.b", "three": "c.c -> c.a -> c.b -> c.c"}
	for name, declare := range map[string]func(){
		"self": func() { _ = Computed[int](New("c"), "a", "r", "c.a") },
		"pair": func() {
			_ = Computed[int](New("c"), "a", "r", "c.b")
			_ = Computed[int](New("c"), "b", "r", "c.a")
		},
		"three": func() {
			_ = Computed[int](New("c"), "a", "r", "c.x", "c.b")
			_ = Computed[int](New("c"), "b", "r", "c.c")
			_ = Computed[int](New("c"), "c", "r", "c.a")
		},
	} {
		t.Run(name, func(t *testing.T) {
			resetForTest()
			mustPanicNaming(t, "cycle: "+paths[name], name, declare)
			if _, kept := declRegistry[refused[name]]; kept {
				t.Errorf("%s stayed registered after cycle refusal", refused[name])
			}
		})
	}
	resetForTest()
	_ = New("d").Int("x", 0)
	_ = Computed[int](New("d"), "a", "r", "d.x")
	_ = Computed[int](New("d"), "b", "r", "d.x")
	_ = Computed[int](New("d"), "c", "r", "d.a", "d.b")
	_ = Computed[int](New("d"), "c", "r", "d.a", "d.b")
}

func TestComputedValidatesDeps(t *testing.T) {
	for _, dep := range []string{"", "a,b", "a b", "__proto__", "constructor"} {
		t.Run(dep, func(t *testing.T) {
			resetForTest()
			mustPanic(t, "dep "+dep, func() { _ = Computed[int](New("v"), "x", "r", dep) })
		})
	}
	resetForTest()
	_ = Computed[string](New("v"), "crumbs", "r", "route.path", "route.params.id")
}

func TestComputedAttrAndHTMLBindsWire(t *testing.T) {
	resetForTest()
	_ = New("state").Int("count", 0)
	ready := Computed[bool](New("state"), "isReady", "readyFn", "state.count")
	label := Computed[string](New("state"), "label", "labelFn", "state.count")
	ctx := context.Background()
	for name, out := range map[string]string{
		"attr": string(ready.BindAttr(ctx, "button", "disabled", nil)),
		"html": string(label.BindHTML(ctx, "div", nil)),
	} {
		if !strings.Contains(out, `data-cui-computed="`) || !strings.Contains(out, `data-cui-computed-deps="state.count"`) {
			t.Errorf("%s bind missing wiring: %s", name, out)
		}
	}
}

func TestClaimGivesASliceOneSourcePerPage(t *testing.T) {
	if !claim(context.Background(), "s", "a") || !claim(context.Background(), "s", "b") {
		t.Fatal("claim outside UI host refused")
	}
	ctx := WithValues(context.Background())
	if !claim(ctx, "s", "a") || !claim(ctx, "s", "a") || claim(ctx, "s", "b") || !claim(ctx, "t", "b") || !claim(WithValues(context.Background()), "s", "b") {
		t.Fatal("per-request claim ownership invariant violated")
	}
}

func TestClaimedSliceRefusesBindHTML(t *testing.T) {
	sl := New("claimhtml").String("note", "<b>x</b>")
	ctx := WithValues(context.Background())
	if !claim(ctx, sl.Name(), "doc/1") {
		t.Fatal("first claim refused")
	}
	mustPanicNaming(t, sl.Name(), "BindHTML after claim", func() { _ = sl.BindHTML(ctx, "div", nil) })
	if got := string(sl.Bind(ctx, "span", nil)); !strings.Contains(got, "&lt;b&gt;") {
		t.Errorf("Bind not escaped: %s", got)
	}
	other := WithValues(context.Background())
	if got := string(sl.BindHTML(other, "div", nil)); !strings.Contains(got, "<b>x</b>") {
		t.Errorf("BindHTML without claim: %s", got)
	}
	mustPanicNaming(t, sl.Name(), "claim after BindHTML", func() { claim(other, sl.Name(), "doc/1") })
}

func TestComputedOverClaimedSliceRefusesBindHTML(t *testing.T) {
	ns := New("cfeed")
	note := ns.String("note", "<b>x</b>")
	_ = ns.String("plain", "")
	mid := Computed[string](ns, "mid", "r", "cfeed.note")
	top := Computed[string](ns, "top", "r", "cfeed.plain", "cfeed.mid")
	free := Computed[string](ns, "free", "r", "cfeed.plain")
	ctx := WithValues(context.Background())
	if !claim(ctx, note.Name(), "doc/1") {
		t.Fatal("first claim refused")
	}
	mustPanicNaming(t, note.Name(), "mid BindHTML", func() { _ = mid.BindHTML(ctx, "div", nil) })
	mustPanicNaming(t, note.Name(), "top BindHTML", func() { _ = top.BindHTML(ctx, "div", nil) })
	if got := string(free.BindHTML(ctx, "div", nil)); !strings.Contains(got, `data-cui-signal-mode="html"`) {
		t.Errorf("free computed BindHTML = %s", got)
	}
	other := WithValues(context.Background())
	_ = top.BindHTML(other, "div", nil)
	mustPanicNaming(t, top.Name(), "claim after computed BindHTML", func() { claim(other, note.Name(), "doc/1") })
}

func TestFedWalkStopsOnCycles(t *testing.T) {
	regMu.Lock()
	declRegistry["fcyc.a"] = &decl{name: "fcyc.a", computed: true, deps: []string{"fcyc.b"}}
	declRegistry["fcyc.b"] = &decl{name: "fcyc.b", computed: true, deps: []string{"fcyc.a", "fcyc.fed"}}
	regMu.Unlock()
	t.Cleanup(func() {
		regMu.Lock()
		delete(declRegistry, "fcyc.a")
		delete(declRegistry, "fcyc.b")
		regMu.Unlock()
	})
	sl := &Slice[string]{name: "fcyc.c", comp: &computedCfg{reducer: "r", deps: []string{"fcyc.a"}}}
	ctx := WithValues(context.Background())
	claim(ctx, "fcyc.fed", "doc/1")
	mustPanicNaming(t, "fcyc.fed", "BindHTML on cyclic computed", func() { _ = sl.BindHTML(ctx, "div", nil) })
}

func TestStoreRefusesRoutePrefix(t *testing.T) {
	for _, name := range []string{"route.path", "route.custom", "route.params.id"} {
		mustPanicNaming(t, "reserved", name, func() { _ = New("").String(name, "") })
	}
	mustPanic(t, `New("route").String`, func() { _ = New("route").String("x", "") })
	if Route.Title.Name() != "route.title" {
		t.Errorf("Route.Title = %q", Route.Title.Name())
	}
	if p1, p2 := Route.Param("id"), Route.Param("id"); p1 != p2 || p1.Name() != "route.params.id" {
		t.Error("Route.Param not idempotent")
	}
	if q1, q2 := Route.Query("q"), Route.Query("q"); q1 != q2 || q1.Name() != "route.query.q" {
		t.Error("Route.Query not idempotent")
	}
	if sl := New("t").String("plain", ""); sl.Name() != "t.plain" {
		t.Errorf("plain = %q", sl.Name())
	}
}

func TestRouteFamilyRefusesBindHTML(t *testing.T) {
	for name, sl := range map[string]*Slice[string]{
		"route.path": Route.Path, "route.title": Route.Title,
		"route.params.id": Route.Param("id"), "route.query.q": Route.Query("q"),
	} {
		mustPanicNaming(t, name, name+".BindHTML", func() { _ = sl.BindHTML(WithValues(context.Background()), "div", nil) })
		ctx := WithValues(context.Background())
		if sl.Bind(ctx, "span", nil) == "" || sl.BindAttr(ctx, "span", "data-x", nil) == "" {
			t.Errorf("%s Bind/BindAttr empty", name)
		}
	}
}

func TestComputedOverRouteSliceRefusesBindHTML(t *testing.T) {
	ns := New("croute")
	_ = ns.String("plain", "")
	echo := Computed[string](ns, "echo", "r", "route.query.q")
	banner := Computed[string](ns, "banner", "r", "croute.plain", "croute.echo")
	free := Computed[string](ns, "free", "r", "croute.plain")
	for name, ctx := range map[string]context.Context{"bag": WithValues(context.Background()), "no bag": context.Background()} {
		mustPanicNaming(t, "route.query.q", name+" echo", func() { _ = echo.BindHTML(ctx, "div", nil) })
		mustPanicNaming(t, "route.query.q", name+" banner", func() { _ = banner.BindHTML(ctx, "div", nil) })
		if got := string(free.BindHTML(ctx, "div", nil)); !strings.Contains(got, `data-cui-signal-mode="html"`) {
			t.Errorf("%s free = %s", name, got)
		}
	}
}

func assertNoRouteKeys(t *testing.T, m map[string]any, label string) {
	t.Helper()
	for k := range m {
		if strings.HasPrefix(k, "route.") {
			t.Fatalf("%s unexpectedly carries %q", label, k)
		}
	}
}

func TestRouteSeedDueGatesTheWriters(t *testing.T) {
	plainHTML := `<span data-cui-signal="cart.n">0</span>`
	ctx := WithValues(context.Background())
	assertNoRouteKeys(t, SeedFor(ctx, plainHTML), "SeedFor")
	page, global := SeedSplit(ctx, plainHTML)
	assertNoRouteKeys(t, page, "SeedSplit page")
	assertNoRouteKeys(t, global, "SeedSplit global")
	if _, ok := SeedFor(ctx, `<span data-cui-computed="crumbs" data-cui-computed-deps="route.path,cart.n">x</span>`)["route.path"]; !ok {
		t.Error("missing route.path for computed dep")
	}
	fresh := WithValues(context.Background())
	_ = Route.Title.Bind(fresh, "span", nil)
	if _, ok := SeedFor(fresh, plainHTML)["route.title"]; !ok {
		t.Error("missing route.title after Bind")
	}
	fresh2 := WithValues(context.Background())
	MarkRouteArea(fresh2)
	emptyPage, _ := SeedSplit(fresh2, "")
	if _, ok := SeedFor(fresh2, plainHTML)["route.path"]; !ok || SeedFor(fresh2, "")["route.path"] == nil || emptyPage["route.path"] == nil {
		t.Error("MarkRouteArea did not seed route.path")
	}
}

func TestRouteDepMustStartAName(t *testing.T) {
	resetForTest()
	ctx := WithValues(context.Background())
	for _, out := range []string{`<i data-cui-computed-deps="aroute.path"></i>`, `<i data-cui-computed-deps="a,xroute.path"></i>`} {
		if _, ok := SeedFor(ctx, out)["route.path"]; ok {
			t.Errorf("%s seeded route.path", out)
		}
	}
	if _, ok := SeedFor(ctx, `<i data-cui-computed-deps="a,route.path"></i>`)["route.path"]; !ok {
		t.Error("comma-separated route.path not seeded")
	}
}

func TestSeedRouteSeedsUndeclaredParams(t *testing.T) {
	ctx := WithValues(context.Background())
	SeedRoute(ctx, "/x", "/x", "X", map[string]string{"fresh": "7"}, nil)
	if got := Route.Param("fresh").Value(ctx); got != "7" {
		t.Fatalf("param = %q, want 7", got)
	}
	if got := SeedRouteQueryFrom(map[string][]string{"q": {"a", "b"}, "e": nil}); len(got) != 1 || got["q"] != "a" {
		t.Fatalf("SeedRouteQueryFrom = %v", got)
	}
}
