package store

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core-ui/island"
	"github.com/DonaldMurillo/gofastr/core/render"
)

type withCallback struct {
	Theme    string
	Callback func() string `json:"-"`
}
type receiver struct{ v string }

func (r *receiver) Value() string { return r.v }
func capture(v string) func() string {
	return func() string { return v }
}
func callbackA() string { return "a" }

type inner struct{ Tags []string }
type withEmbed struct {
	inner
	Name string
}
type seedCard struct{ HTML string }
type seedingIsland struct{ text *Slice[string] }

func (seedingIsland) Render() render.HTML { return "" }
func (c seedingIsland) RenderCtx(ctx context.Context) render.HTML {
	h := `<h2 id="` + render.UniqueID(ctx, "features") + `">`
	c.text.Seed(ctx, h)
	return render.HTML(h)
}

func extractText(s string) string {
	i, j := strings.IndexByte(s, '>'), strings.LastIndexByte(s, '<')
	if i < 0 || j <= i {
		return ""
	}
	return s[i+1 : j]
}

func mustPanic(t *testing.T, what string, fn func()) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Errorf("%s: expected panic", what)
		}
	}()
	fn()
}

func TestSliceNameNamespaced(t *testing.T) {
	resetForTest()
	if got := New("org").String("companyName", "Acme").Name(); got != "org.companyName" {
		t.Fatalf("name = %q, want org.companyName", got)
	}
}

func TestSliceNameNoNamespace(t *testing.T) {
	resetForTest()
	if got := New("").String("x", "").Name(); got != "x" {
		t.Fatalf("name = %q, want x", got)
	}
}

func TestBindEmitsAttrAndValue(t *testing.T) {
	resetForTest()
	out := string(New("org").String("companyName", "Acme Corp").Bind(context.Background(), "span", map[string]string{"class": "site-name"}))
	for _, want := range []string{`data-cui-signal="org.companyName"`, `class="site-name"`, ">Acme Corp<"} {
		if !strings.Contains(out, want) {
			t.Errorf("Bind missing %q: %s", want, out)
		}
	}
}

func TestBindStampsResolvedValue(t *testing.T) {
	resetForTest()
	name := New("org").String("companyName", "DefaultCo")
	ctx := WithValues(context.Background())
	name.Seed(ctx, "TenantCo")
	if out := string(name.Bind(ctx, "span", nil)); !strings.Contains(out, ">TenantCo<") {
		t.Fatalf("Bind did not stamp request value: %s", out)
	}
}

func TestBindStampsIntValue(t *testing.T) {
	resetForTest()
	out := string(New("cart").Int("count", 7).Bind(context.Background(), "strong", nil))
	if !strings.Contains(out, `data-cui-signal="cart.count"`) || !strings.Contains(out, ">7<") {
		t.Errorf("int bind wrong: %s", out)
	}
}

func TestBindAttrMode(t *testing.T) {
	resetForTest()
	out := string(New("org").String("companyName", "Acme").BindAttr(context.Background(), "img", "alt", map[string]string{"src": "/logo.png"}))
	for _, want := range []string{`data-cui-signal="org.companyName"`, `data-cui-signal-mode="attr"`, `data-cui-signal-attr="alt"`, `alt="Acme"`, `src="/logo.png"`} {
		if !strings.Contains(out, want) {
			t.Errorf("attr-mode missing %q: %s", want, out)
		}
	}
}

func TestBindEscapesValue(t *testing.T) {
	resetForTest()
	out := string(New("x").String("v", `<script>alert(1)</script>`).Bind(context.Background(), "span", nil))
	if strings.Contains(out, "<script>alert") || !strings.Contains(out, "&lt;script&gt;") {
		t.Fatalf("text value not escaped: %s", out)
	}
}

func TestDuplicateSameDefaultIsIdempotent(t *testing.T) {
	resetForTest()
	New("a").String("b", "1")
	New("a").String("b", "1")
}

func TestDuplicateConflictingDefaultPanics(t *testing.T) {
	resetForTest()
	New("a").String("b", "1")
	mustPanic(t, "conflicting re-declaration", func() { New("a").String("b", "DIFFERENT") })
}

func TestJSONDefaultSnapshot(t *testing.T) {
	for _, source := range []string{"caller", "Default", "Value", "ResolveSeed"} {
		t.Run(source, func(t *testing.T) {
			resetForTest()
			def := map[string][]string{"theme": {"original"}}
			sl := JSON(New("prefs"), "settings", def)
			ctx := context.Background()
			readSeed := func() map[string][]string {
				return ResolveSeed(ctx, []string{sl.Name()})[sl.Name()].(map[string][]string)
			}
			switch source {
			case "Default":
				def = sl.Default()
			case "Value":
				def = sl.Value(ctx)
			case "ResolveSeed":
				def = readSeed()
			}
			def["theme"][0] = "edited"
			if sl.Default()["theme"][0] != "original" || readSeed()["theme"][0] != "original" {
				t.Errorf("%s mutation leaked into stored default", source)
			}
		})
	}
}

func TestJSONRedeclareComparesDeclaredValues(t *testing.T) {
	shared := &withCallback{Theme: "dark", Callback: callbackA}
	sharedSlice := []withCallback{*shared}
	nanMap, nanPtr := map[string]float64{"x": math.NaN()}, &struct{ F float64 }{math.NaN()}
	cyclic := map[string]any{"k": 1, "cb": callbackA}
	cyclic["self"] = cyclic
	otherCyclic := map[string]any{"k": 2, "cb": callbackA}
	otherCyclic["self"] = otherCyclic
	a, b := &receiver{"a"}, &receiver{"b"}
	for _, tt := range []struct {
		name        string
		first, next any
		panics      bool
	}{
		{"same pointer with func", shared, shared, false},
		{"same slice with func", sharedSlice, sharedSlice, false},
		{"same map holding NaN", nanMap, nanMap, false},
		{"same pointer holding NaN", nanPtr, nanPtr, false},
		{"same cyclic map with func", cyclic, cyclic, false},
		{"equal pointer with func", shared, &withCallback{Theme: "dark", Callback: callbackA}, true},
		{"closures over other captures", &withCallback{Theme: "dark", Callback: capture("a")}, &withCallback{Theme: "dark", Callback: capture("b")}, true},
		{"method values on other receivers", &withCallback{Theme: "dark", Callback: a.Value}, &withCallback{Theme: "dark", Callback: b.Value}, true},
		{"other theme", &withCallback{Theme: "dark"}, &withCallback{Theme: "light"}, true},
		{"other cyclic map", cyclic, otherCyclic, true},
		{"nil slice vs empty", []string(nil), []string{}, true},
		{"other key", map[string]int{"a": 1}, map[string]int{"b": 1}, true},
		{"nil vs value", nil, map[string]int{}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			resetForTest()
			s := New("prefs")
			JSON(s, "cb", tt.first)
			want := ""
			if tt.panics {
				want = fmt.Sprintf("store: slice \"prefs.cb\" re-declared with a different default (%T vs %T)", tt.first, tt.next)
			}
			defer func() {
				got := ""
				if r := recover(); r != nil {
					got = fmt.Sprint(r)
				}
				if got != want {
					t.Fatalf("redeclare panic = %q, want %q", got, want)
				}
			}()
			JSON(s, "cb", tt.next)
		})
	}
}

func TestJSONDefaultPreservesGoValues(t *testing.T) {
	resetForTest()
	type config struct {
		Items [1]any
		Count int64
	}
	const count int64 = 1<<53 + 1
	items := []string{"original"}
	original := &config{Items: [1]any{items}, Count: count}
	s := New("prefs")
	sl := JSON[any](s, "config", original)
	items[0] = "edited"
	if got, ok := sl.Default().(*config); !ok || got == original || got.Count != count || got.Items[0].([]string)[0] != "original" {
		t.Fatalf("Default = %#v, want detached *config", got)
	}
	embedded := JSON(s, "embedded", withEmbed{inner: inner{Tags: []string{"a"}}, Name: "n"})
	embedded.Default().Tags[0] = "edited"
	if embedded.Default().Tags[0] != "a" {
		t.Fatal("embedded slice mutated")
	}
	cycle := map[string]any{}
	cycle["self"] = cycle
	cyclic := JSON(s, "cyclic", cycle)
	copied := cyclic.Default()
	copied["self"].(map[string]any)["marker"] = true
	if copied["marker"] != true || cycle["marker"] != nil || cyclic.Default()["marker"] != nil {
		t.Fatal("copy did not preserve and detach cycle")
	}
}

func BenchmarkResolveJSONDefault(b *testing.B) {
	resetForTest()
	b.Cleanup(resetForTest)
	st := New("prefs")
	sl := JSON(st, "settings", map[string][]string{"themes": {"light", "dark"}, "languages": {"en-US", "es-MX"}})
	count := st.Int("count", 7)
	ctx := WithValues(context.Background())
	for _, name := range []string{sl.Name(), count.Name()} {
		b.Run(name, func(b *testing.B) {
			names := []string{name}
			b.ReportAllocs()
			for b.Loop() {
				if _, err := json.Marshal(ResolveSeed(ctx, names)); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestInvalidNamePanics(t *testing.T) {
	resetForTest()
	for _, bad := range []string{`a"b`, "a<b", "a b", "a\nb", "a]b"} {
		mustPanic(t, bad, func() { New("").String(bad, "") })
	}
}

func TestScanReferencedFindsAllForms(t *testing.T) {
	resetForTest()
	out := `<span data-cui-signal="a">x</span><button data-cui-signal-set="b:1">s</button><button data-cui-signal-inc="c:2">+</button><button data-cui-signal-toggle="d">t</button><h1 data-cui-computed="e">e</h1>`
	got := ScanReferenced(out)
	want := map[string]bool{"a": true, "b": true, "c": true, "d": true, "e": true}
	if len(got) != len(want) {
		t.Fatalf("scan got %v", got)
	}
	for _, n := range got {
		if !want[n] {
			t.Errorf("unexpected name %q", n)
		}
	}
}

func TestScanIgnoresAttrInTextContent(t *testing.T) {
	resetForTest()
	for _, n := range ScanReferenced(`<pre>data-cui-signal="ghost"</pre><span data-cui-signal="real">x</span>`) {
		if n == "ghost" {
			t.Fatal("scan matched non-attribute mention")
		}
	}
}

func TestResolveSeedPrefersRequestValue(t *testing.T) {
	resetForTest()
	name := New("org").String("companyName", "DefaultCo")
	ctx := WithValues(context.Background())
	name.Seed(ctx, "TenantCo")
	if got := ResolveSeed(ctx, []string{"org.companyName"})["org.companyName"]; got != "TenantCo" {
		t.Fatalf("seed = %v, want TenantCo", got)
	}
}

func TestResolveSeedFallsBackToDefault(t *testing.T) {
	resetForTest()
	New("org").String("companyName", "DefaultCo")
	if got := ResolveSeed(context.Background(), []string{"org.companyName"})["org.companyName"]; got != "DefaultCo" {
		t.Fatalf("seed = %v, want DefaultCo", got)
	}
}

func TestResolveSeedSkipsUnregistered(t *testing.T) {
	resetForTest()
	if _, ok := ResolveSeed(context.Background(), []string{"never.declared"})["never.declared"]; ok {
		t.Fatal("unregistered name should not seed")
	}
}

func TestGlobalNamesOnlyGlobalScope(t *testing.T) {
	resetForTest()
	New("a").String("page", "p")
	New("a").String("glob", "g").Global()
	if names := GlobalNames(); len(names) != 1 || names[0] != "a.glob" {
		t.Fatalf("GlobalNames = %v, want [a.glob]", names)
	}
}

func TestJSONRedeclareAfterEditSharesFirstSnapshot(t *testing.T) {
	resetForTest()
	s := New("")
	m := map[string]string{"theme": "original"}
	h1 := JSON(s, "edited", m)
	m["theme"] = "edited"
	h2 := JSON(s, "edited", m)
	ctx := context.Background()
	seed := ResolveSeed(ctx, []string{"edited"})["edited"].(map[string]string)
	for name, got := range map[string]map[string]string{"h1.Default": h1.Default(), "h2.Default": h2.Default(), "h2.Value": h2.Value(ctx), "seed": seed} {
		if got["theme"] != "original" {
			t.Errorf("%s theme = %q, want original", name, got["theme"])
		}
	}
	mustPanic(t, "redeclare original after edit", func() { JSON(s, "edited", map[string]string{"theme": "original"}) })
}

func TestSliceValueResolvesTheRequestSeed(t *testing.T) {
	resetForTest()
	qty := New("cart").Int("qty", 0)
	var nilCtx context.Context
	ctx := WithValues(context.Background())
	if qty.Value(context.Background()) != 0 || qty.Value(nilCtx) != 0 || qty.Value(ctx) != 0 {
		t.Fatal("unseeded Value != 0")
	}
	qty.Seed(ctx, 7)
	if qty.Value(ctx) != 7 || ResolveSeed(ctx, []string{qty.Name()})[qty.Name()] != 7 || qty.Default() != 0 {
		t.Fatal("seeded Value/ResolveSeed/Default mismatch")
	}
}

func TestPublishWiresRPCSignal(t *testing.T) {
	resetForTest()
	sl := New("org").String("companyName", "Acme")
	out := string(interactive.OnClick(render.Tag("button", nil, render.Text("Rename")), sl.Publish(interactive.Post("/island/org/rename"))))
	if !strings.Contains(out, `data-cui-rpc="/island/org/rename"`) || !strings.Contains(out, `data-cui-rpc-signal="org.companyName"`) {
		t.Errorf("Publish wiring wrong: %s", out)
	}
}

func TestInvariant_SeedEqualsStampedValue(t *testing.T) {
	for _, c := range []struct {
		name string
		bind func(context.Context) (string, string)
	}{
		{"string", func(ctx context.Context) (string, string) {
			s := New("t").String("s", "Acme & Co <ok>")
			return s.Name(), string(s.Bind(ctx, "span", nil))
		}},
		{"int", func(ctx context.Context) (string, string) {
			s := New("t").Int("i", 42)
			return s.Name(), string(s.Bind(ctx, "span", nil))
		}},
		{"bool", func(ctx context.Context) (string, string) {
			s := New("t").Bool("b", true)
			return s.Name(), string(s.Bind(ctx, "span", nil))
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			resetForTest()
			ctx := context.Background()
			sig, bound := c.bind(ctx)
			seedStr := valueString(ResolveSeed(ctx, []string{sig})[sig])
			if domVal := html.UnescapeString(extractText(bound)); domVal != seedStr {
				t.Fatalf("DRIFT: DOM=%q seed=%q", domVal, seedStr)
			}
		})
	}
}

func TestInvariant_SeededRequestValueMatches(t *testing.T) {
	resetForTest()
	s := New("org").String("companyName", "DefaultCo")
	ctx := WithValues(context.Background())
	s.Seed(ctx, "Tenant <X>")
	bound := html.UnescapeString(extractText(string(s.Bind(ctx, "span", nil))))
	seed := valueString(ResolveSeed(ctx, []string{s.Name()})[s.Name()])
	if bound != seed || bound != "Tenant <X>" {
		t.Fatalf("dom=%q seed=%q", bound, seed)
	}
}

func TestSeedSplitSeparatesGlobals(t *testing.T) {
	resetForTest()
	s := New("split")
	s.Int("page", 1)
	s.Int("cart", 2).Global()
	ctx := WithValues(context.Background())
	out := `<span data-cui-signal="split.page"></span>`
	if got := SeedFor(ctx, out); got["split.page"] != 1 || got["split.cart"] != 2 {
		t.Fatalf("SeedFor = %v", got)
	}
	page, global := SeedSplit(ctx, out)
	if _, ok := page["split.cart"]; ok || page["split.page"] != 1 {
		t.Fatalf("page = %v", page)
	}
	if _, ok := global["split.page"]; ok || global["split.cart"] != 2 {
		t.Fatalf("global = %v", global)
	}
}

func TestSeedCarriesSettledIDs(t *testing.T) {
	st := New("seedids")
	text, htm, card, count := st.String("text", ""), JSON(st, "html", render.HTML("")), JSON(st, "card", seedCard{}), st.Int("count", 0)
	ctx := render.WithIDScope(WithValues(context.Background()))
	ids := render.NewRegionBatch(ctx, 1)
	rctx := ids.Context(0)
	render.UniqueID(ctx, "features")
	id := render.UniqueID(rctx, "features")
	text.Seed(rctx, `<h2 id="`+id+`">`)
	htm.Seed(rctx, render.HTML(`<h2 id="`+id+`">`))
	card.Seed(rctx, seedCard{HTML: `<h2 id="` + id + `">`})
	count.Seed(rctx, 3)
	ids.Settle(0)("")
	got := ResolveSeed(ctx, []string{text.Name(), htm.Name(), card.Name(), count.Name()})
	if got[text.Name()] != `<h2 id="features-2">` || got[htm.Name()] != render.HTML(`<h2 id="features-2">`) || got[count.Name()] != 3 {
		t.Fatalf("settled seeds = %#v", got)
	}
	if j, _ := json.Marshal(got[card.Name()]); string(j) != `{"HTML":"\u003ch2 id=\"features-2\"\u003e"}` {
		t.Errorf("struct seed = %q", j)
	}
}

func TestIslandSeedSettlesWithoutPage(t *testing.T) {
	text := New("seedisland").String("text", "")
	ctx := WithValues(context.Background())
	out := island.NewIsland("cart", seedingIsland{text: text}).RenderCtx(ctx)
	if got, _ := ResolveSeed(ctx, []string{text.Name()})[text.Name()].(string); got != `<h2 id="cart--features">` || !strings.Contains(string(out), got) {
		t.Fatalf("seed=%q markup=%s", got, out)
	}
}

func assertValueStrings(t *testing.T, cases []struct {
	in   any
	want string
}) {
	t.Helper()
	for _, tc := range cases {
		if got := valueString(tc.in); got != tc.want {
			t.Errorf("valueString(%#v %T) = %q, want %q", tc.in, tc.in, got, tc.want)
		}
	}
}

func TestValueStringMatchesJSNumber(t *testing.T) {
	assertValueStrings(t, []struct {
		in   any
		want string
	}{
		{1e-7, "1e-7"}, {1.23e23, "1.23e+23"}, {1e21, "1e+21"}, {123456.5, "123456.5"},
		{0.000001, "0.000001"}, {float32(1e-7), "1e-7"}, {float32(0.1), "0.1"}, {-2.5, "-2.5"},
		{math.Copysign(0, -1), "0"}, {math.Float32frombits(1 << 31), "0"}, {0.0, "0"},
		{int64(42), "42"}, {int64(1<<53 + 1), "9007199254740992"}, {1<<53 + 1, "9007199254740992"}, {math.NaN(), "NaN"},
		{json.Number("1e400"), "Infinity"}, {json.Number("-1e400"), "-Infinity"}, {json.Number("0.0"), "0"}, {make(chan int), ""},
		{math.Inf(1), "Infinity"}, {math.Inf(-1), "-Infinity"}, {float32(math.Inf(1)), "Infinity"}, {float32(math.Inf(-1)), "-Infinity"}, {float32(math.NaN()), "NaN"},
	})
}

func TestBooleanAttrFollowsJSTruthiness(t *testing.T) {
	for _, tc := range []struct {
		in   any
		want bool
	}{
		{nil, false}, {false, false}, {true, true}, {"false", false}, {"", false}, {"x", true}, {0, false}, {1.5, true},
		{[]int{}, true}, {map[string]int{}, true}, {make(chan int), false}, {json.Number("1e400"), true}, {json.Number("0e5"), false},
	} {
		if got := booleanAttrOn(tc.in); got != tc.want {
			t.Errorf("booleanAttrOn(%#v) = %v, want %v", tc.in, got, tc.want)
		}
	}
	st := New("boolattr")
	open := st.Bool("open", true)
	if got := string(open.BindAttr(context.Background(), "details", "open", nil)); !strings.Contains(got, ` open=""`) {
		t.Errorf("a true slice stamps the boolean attribute: %s", got)
	}
	if open.Scope() != ScopePage || ScopeOf(open.Name()) != ScopePage || ScopeOf("boolattr.undeclared") != ScopePage {
		t.Errorf("scopes = %v, %v, %v; want page for all three", open.Scope(), ScopeOf(open.Name()), ScopeOf("boolattr.undeclared"))
	}
}

func TestSeedForFragmentsReadsEveryFragmentAndTheRoute(t *testing.T) {
	st := New("fragseed")
	open, label := st.Bool("open", false), st.String("label", "hi")
	ctx := WithValues(context.Background())
	SeedRoute(ctx, "/x/7", "/x/{id}", "X", map[string]string{"id": "7"}, map[string]string{"tab": "open"})
	if tab, id := Route.Query("tab").Value(ctx), Route.Param("id").Value(ctx); tab != "open" || id != "7" {
		t.Errorf("route seeds: tab %q id %q", tab, id)
	}
	if SeedRouteQueryFrom(nil) != nil {
		t.Error("an empty query should seed nothing")
	}
	got := SeedForFragments(ctx, "", `<p data-cui-signal="`+open.Name()+`"></p>`, `<i data-cui-signal="`+label.Name()+`"></i>`)
	for name, want := range map[string]any{open.Name(): false, label.Name(): "hi", "route.path": "/x/7", "route.pattern": "/x/{id}", "route.title": "X"} {
		if got[name] != want {
			t.Errorf("seed[%s] = %#v, want %#v", name, got[name], want)
		}
	}
	htm, list := JSON(st, "html", render.HTML("")), JSON(st, "list", []string(nil))
	scoped := render.WithIDScope(WithValues(context.Background()))
	htm.Seed(scoped, render.HTML("<b>static</b>"))
	list.Seed(scoped, []string{"a", "b"})
	settled := ResolveSeed(scoped, []string{htm.Name(), list.Name()})
	if settled[htm.Name()] != render.HTML("<b>static</b>") || !slices.Equal(settled[list.Name()].([]string), []string{"a", "b"}) {
		t.Errorf("seeds that name no id should come back as seeded: %#v", settled)
	}
}

func TestValueStringMatchesJSStringify(t *testing.T) {
	type pair struct {
		A string `json:"a"`
	}
	assertValueStrings(t, []struct {
		in   any
		want string
	}{
		{[]string{"a<b", "c&d", "e>f"}, `["a<b","c&d","e>f"]`},
		{map[string]string{"k": "<x>"}, `{"k":"<x>"}`},
		{pair{A: "&"}, `{"a":"&"}`},
		{nil, ""}, {[]string(nil), ""}, {map[string]int(nil), ""}, {(*pair)(nil), ""},
	})
}

func TestValueStringJSStringAndKeyOrder(t *testing.T) {
	s := `say "hi" <b>`
	type keyed struct {
		B   int `json:"b"`
		One int `json:"1"`
		A   int `json:"a"`
	}
	assertValueStrings(t, []struct {
		in   any
		want string
	}{
		{&s, `say "hi" <b>`}, {[]byte("hi"), "aGk="},
		{map[string]int{"10": 1, "9": 2, "a": 3, "01": 4}, `{"9":2,"10":1,"01":4,"a":3}`},
		{keyed{B: 1, One: 2, A: 3}, `{"1":2,"b":1,"a":3}`},
		{[]any{map[string]any{"10": "x", "9": []int{1}}}, `[{"9":[1],"10":"x"}]`},
		{map[string]int{"!": 0, "4294967295": 1, "7": 2}, `{"7":2,"!":0,"4294967295":1}`},
	})
}

func TestRace_PerRequestValueIsolation(t *testing.T) {
	resetForTest()
	slice := New("org").String("companyName", "DefaultCo")
	const n = 64
	var wg sync.WaitGroup
	errs := make([]string, n)
	for i := range n {
		wg.Go(func() {
			want := "Tenant-" + strconv.Itoa(i)
			ctx := WithValues(context.Background())
			slice.Seed(ctx, want)
			if bound := string(slice.Bind(ctx, "span", nil)); !strings.Contains(bound, ">"+want+"<") {
				errs[i] = fmt.Sprintf("bind bled: %s", bound)
			} else if seed := ResolveSeed(ctx, []string{slice.Name()}); seed[slice.Name()] != want {
				errs[i] = fmt.Sprintf("seed bled: %v", seed[slice.Name()])
			}
		})
	}
	wg.Wait()
	for i, e := range errs {
		if e != "" {
			t.Errorf("goroutine %d: %s", i, e)
		}
	}
}

func TestRace_ConcurrentIdenticalRegistration(t *testing.T) {
	resetForTest()
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() { _ = New("x").Int("count", 0) })
	}
	wg.Wait()
}

func FuzzScanReferenced(f *testing.F) {
	for _, s := range []string{`<span data-cui-signal="a">x</span>`, `<button data-cui-signal-set="b:1">s</button>`, `<pre>data-cui-signal="ghost"</pre>`, `data-cui-signal="`, ``} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, input string) {
		for _, n := range ScanReferenced(input) {
			if !strings.Contains(input, n) {
				t.Fatalf("scan returned %q absent from input", n)
			}
		}
	})
}

func isSafeSignalRune(r rune) bool {
	switch {
	case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		return true
	case r == '.' || r == '_' || r == '-':
		return true
	default:
		return false
	}
}

func FuzzValidateName(f *testing.F) {
	for _, s := range []string{"org.companyName", `a"b`, "a<b", "a b"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, name string) {
		accepted := true
		func() {
			defer func() { accepted = recover() == nil }()
			validateName(name)
		}()
		if !accepted {
			return
		}
		for _, r := range name {
			if !isSafeSignalRune(r) {
				t.Fatalf("validateName accepted unsafe rune %q in %q", r, name)
			}
		}
	})
}
