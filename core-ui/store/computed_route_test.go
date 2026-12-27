package store

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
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

type lockedFlag bool
type paintFlag bool
type paintPair struct {
	A string `json:"a"`
	B int    `json:"10"`
}

func bindTagForAttr(attr string) string {
	if strings.EqualFold(attr, "src") {
		return "img"
	}
	return "a"
}

func hasDangerousScheme(out string) bool {
	low := strings.ReplaceAll(strings.ToLower(out), " ", "")
	return strings.Contains(low, "javascript:") || strings.Contains(low, "vbscript:") || strings.Contains(low, "data:text/html")
}

func TestBindAttrBlocksDangerousSchemeAtSSR(t *testing.T) {
	dangerous := []string{
		"javascript:alert(1)", "vbscript:msgbox(1)", "data:text/html,<script>alert(1)</script>",
		"  javascript:alert(1)", "java\tscript:alert(1)", "JavaScript:alert(1)",
	}
	for _, attr := range []string{"href", "src", "action", "xlink:href", "formaction"} {
		for _, val := range dangerous {
			resetForTest()
			out := string(New("t").String("u", val).BindAttr(context.Background(), bindTagForAttr(attr), attr, nil))
			if hasDangerousScheme(out) {
				t.Errorf("SECURITY: [ssr-scheme] BindAttr stamped %q into %s: %s", val, attr, out)
			}
		}
	}
}

func TestBindAttrAllowsSafeURLAtSSR(t *testing.T) {
	for _, val := range []string{"/logo.png", "https://example.com/x", "#frag", "data:image/png;base64,AAAA"} {
		resetForTest()
		out := string(New("t").String("u", val).BindAttr(context.Background(), "a", "href", nil))
		if !strings.Contains(out, "href=") || (!strings.Contains(out, val) && !strings.Contains(out, strings.ReplaceAll(val, "&", "&amp;"))) {
			t.Errorf("SECURITY: [ssr-scheme] safe URL %q dropped: %s", val, out)
		}
	}
}

func TestBindAttrLeavesNonURLAttrsAlone(t *testing.T) {
	resetForTest()
	out := string(New("t").String("u", "javascript:not-a-url-here").BindAttr(context.Background(), "img", "alt", map[string]string{"src": "/x.png"}))
	if !strings.Contains(out, "javascript:not-a-url-here") {
		t.Errorf("non-URL attr alt modified: %s", out)
	}
}

func TestSignalAttrModeDeniesSrcdoc(t *testing.T) {
	for _, attr := range []string{"srcdoc", "style", "data-behavior", "onclick", "OnClick", "data-cui-rpc", "sandbox"} {
		resetForTest()
		out := string(New("t").String("u", "PAYLOAD").BindAttr(context.Background(), "iframe", attr, nil))
		if strings.Contains(strings.ToLower(out), strings.ToLower(attr)) || strings.Contains(out, "PAYLOAD") {
			t.Errorf("SECURITY: [xss] BindAttr allowed %q: %s", attr, out)
		}
	}
	for _, attr := range []string{"value", "href", "src", "alt", "class", "data-active", "aria-checked"} {
		resetForTest()
		out := string(New("t").String("u", "ok").BindAttr(context.Background(), "a", attr, nil))
		if !strings.Contains(out, `data-cui-signal-attr="`+attr+`"`) {
			t.Errorf("BindAttr refused legitimate attr %q: %s", attr, out)
		}
	}
}

func TestSignalURLGuardMirrorsRuntimeAttrs(t *testing.T) {
	for _, attr := range []string{"href", "src", "action", "xlink:href", "formaction", "HREF", "Src", "ACTION", "XLink:Href", "FORMACTION"} {
		resetForTest()
		out := string(New("t").String("u", "javascript:alert(1)").BindAttr(context.Background(), bindTagForAttr(attr), attr, nil))
		if hasDangerousScheme(out) || !strings.Contains(out, `data-cui-signal-attr="`+attr+`"`) {
			t.Errorf("SECURITY: [signal-url-parity] case variant %q failed: %s", attr, out)
		}
	}
	b, err := os.ReadFile("../runtime/frag/kernel.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	_, rest, ok := strings.Cut(src, "_isUnsafeSignalUrl(attr, value)")
	if !ok {
		t.Fatal("missing _isUnsafeSignalUrl in kernel.js")
	}
	body, _, _ := strings.Cut(rest, "register(id")
	if !strings.Contains(body, "toLowerCase()") {
		t.Error("SECURITY: _isUnsafeSignalUrl missing toLowerCase()")
	}
	for _, attr := range []string{"href", "src", "action", "xlink:href", "formaction"} {
		if !strings.Contains(body, "'"+attr+"'") {
			t.Errorf("SECURITY: _isUnsafeSignalUrl missing %q", attr)
		}
	}
}

func TestBindAttrAttrNameStaysInert(t *testing.T) {
	for _, attr := range []string{`aria-label" onclick="alert(1)`, `aria-"><img src=x onerror=alert(1)>`, `aria-x onmouseover=alert(1)`} {
		resetForTest()
		out := string(New("t").String("u", "PAYLOAD").BindAttr(context.Background(), "span", attr, nil))
		low := strings.ToLower(out)
		for _, live := range []string{`onclick="`, `onmouseover="`, `onerror="`, `<img`, `<svg`} {
			if strings.Contains(low, live) {
				t.Errorf("SECURITY: [signal-attr-name] %q smuggled %q: %s", attr, live, out)
			}
		}
		if !strings.Contains(out, `data-cui-signal-attr="`) {
			t.Errorf("binding marker dropped for %q: %s", attr, out)
		}
	}
}

func TestValidateNameRejectsReservedKeys(t *testing.T) {
	for _, name := range []string{"__proto__", "constructor", "prototype"} {
		t.Run(name, func(t *testing.T) {
			resetForTest()
			mustPanic(t, "reserved "+name, func() { _ = New("").String(name, "v") })
		})
	}
}

func assertBoolAttrAbsent(t *testing.T, attr, out string) {
	t.Helper()
	if strings.Contains(strings.ToLower(out), " "+strings.ToLower(attr)+"=") {
		t.Errorf("%s should be absent: %s", attr, out)
	}
}

func TestBindAttrBooleanOmitsFalse(t *testing.T) {
	ctx := context.Background()
	for _, attr := range []string{"disabled", "hidden", "checked", "open", "selected", "Disabled"} {
		resetForTest()
		st := New("t")
		assertBoolAttrAbsent(t, attr, string(st.Bool("off", false).BindAttr(ctx, "input", attr, map[string]string{attr: ""})))
		if on := string(st.Bool("on", true).BindAttr(ctx, "input", attr, nil)); !strings.Contains(on, " "+attr+`=""`) {
			t.Errorf("%s true missing attr: %s", attr, on)
		}
		assertBoolAttrAbsent(t, attr, string(st.String("sempty", "").BindAttr(ctx, "input", attr, nil)))
		assertBoolAttrAbsent(t, attr, string(st.String("sfalse", "false").BindAttr(ctx, "input", attr, nil)))
		assertBoolAttrAbsent(t, attr, string(st.Int("zero", 0).BindAttr(ctx, "input", attr, nil)))
	}
	resetForTest()
	if v := string(New("t").Bool("b", false).BindAttr(ctx, "div", "data-state", nil)); !strings.Contains(v, `data-state="false"`) {
		t.Errorf("data-state false: %s", v)
	}
}

func TestBooleanAttrOnFollowsJSON(t *testing.T) {
	for _, v := range []any{nil, false, "", "false", 0, int32(0), uint(0), uint8(0), float32(0), 0.0, lockedFlag(false), json.Number("0"), json.Number("1e-400")} {
		if booleanAttrOn(v) {
			t.Errorf("%T(%v) reads on, want off", v, v)
		}
	}
	for _, v := range []any{true, "x", "0", 1, uint(3), float32(0.5), lockedFlag(true), json.Number("2"), json.Number("1e400"), json.Number("-1e400"), []int{}, map[string]int{}} {
		if !booleanAttrOn(v) {
			t.Errorf("%T(%v) reads off, want on", v, v)
		}
	}
}

func TestSignalURLGuardParity(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("requires Node.js")
	}
	src, err := os.ReadFile("../runtime/frag/kernel.js")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(src), "_isUnsafeSignalUrl(attr, value) {")
	body, ok2 := "", false
	if ok {
		body, _, ok2 = strings.Cut(rest, "\n    },")
	}
	if !ok || !ok2 {
		t.Fatal("could not locate _isUnsafeSignalUrl in kernel.js")
	}
	cases := [][2]string{
		{"href", "javascript:alert(1)"}, {"HREF", "JavaScript:x"}, {"src", " \tjava\nscript:x"},
		{"href", "\x00javascript:x"}, {"action", "vbscript:x"}, {"formaction", "data:text/html,x"},
		{"xlink:href", "data:image/png;base64,AA"}, {"src", "DATA:IMAGE/svg+xml,x"}, {"href", "/ok"},
		{"href", "https://example.com"}, {"title", "javascript:x"}, {"data-x", "data:text/html,x"},
		{"href", "\u00a0javascript:x"}, {"href", "\ufeffjavascript:x"}, {"href", "java\u2028script:x"},
		{"href", "\u0085javascript:x"}, {"href", "\u3000vbscript:x"}, {"href", "jav\x7fascript:x"},
	}
	in, _ := json.Marshal(cases)
	script := "const f = function(attr, value) {" + body + "\n};\nconst cases = JSON.parse(process.argv[1]);\nprocess.stdout.write(JSON.stringify(cases.map(c => f(c[0], c[1]))));\n"
	out, err := exec.Command(node, "-e", script, string(in)).Output()
	if err != nil {
		t.Fatalf("node: %v", err)
	}
	var js []bool
	if err := json.Unmarshal(out, &js); err != nil || len(js) != len(cases) {
		t.Fatalf("node answered %q: %v", out, err)
	}
	for i, c := range cases {
		if goBlank := sanitizeSignalURL(c[0], c[1]) == ""; goBlank != js[i] {
			t.Errorf("%s=%q: Go=%v runtime=%v", c[0], c[1], goBlank, js[i])
		}
	}
}

func paintTestValues() []any {
	s := "say \"hi\" <b>"
	return []any{
		"", "plain", "a<b & c>d", "false", "0", true, false, paintFlag(false),
		0, 7, -3, int32(0), uint(5), 0.0, math.Copysign(0, -1), 0.1, -2.5, 1e-7, 0.000001,
		1e21, 1.23e23, 123456.5, float32(0.1), float32(1e-7), json.Number("1e-400"),
		json.Number("1e400"), json.Number("-1e400"), json.Number("-0"), json.Number("1.50"),
		int64(1<<53 + 1), int64(-(1<<60 + 1)), uint64(math.MaxUint64),
		nil, []string{"a<b", "c"}, []string{}, []int(nil), map[string]int{"10": 1, "9": 2, "a": 3, "01": 4},
		map[string]any{}, paintPair{A: "&", B: 2}, (*paintPair)(nil), []any{map[string]any{"10": "x", "9": []int{1}}},
		[]byte("hi"), &s,
	}
}

func TestSignalPaintMatchesSSRStamp(t *testing.T) {
	resetForTest()
	t.Cleanup(resetForTest)
	values := paintTestValues()
	st := New("paint")
	var body strings.Builder
	seeds := make([]string, len(values))
	for i, v := range values {
		sl := JSON[any](st, fmt.Sprintf("v%d", i), v)
		ctx := context.Background()
		body.WriteString(string(sl.Bind(ctx, "span", map[string]string{"id": fmt.Sprintf("t%d", i)})))
		body.WriteString(string(sl.BindAttr(ctx, "span", "title", map[string]string{"id": fmt.Sprintf("a%d", i)})))
		body.WriteString(string(sl.BindAttr(ctx, "span", "hidden", map[string]string{"id": fmt.Sprintf("b%d", i)})))
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("value %d: %v", i, err)
		}
		seeds[i] = string(b)
	}
	js, err := runtime.RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	read := `(n) => [...Array(n).keys()].map(i => [document.getElementById('t'+i).textContent, document.getElementById('a'+i).getAttribute('title'), String(document.getElementById('b'+i).hasAttribute('hidden'))])`
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(js))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<!doctype html><html><head><title>paint</title></head><body>%s<script>window.__ssr = (%s)(%d);</script><script src="/__gofastr/runtime.js"></script><p id="ready">ready</p></body></html>`, body.String(), read, len(values))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	seedJSON, _ := json.Marshal(seeds)
	paint := fmt.Sprintf(`(() => { const seeds = %s; seeds.forEach((s, i) => window.__gofastr.setSignal('paint.v' + i, JSON.parse(s))); return JSON.stringify({ssr: window.__ssr, client: (%s)(seeds.length)}); })()`, seedJSON, read)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	var out string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr && typeof window.__gofastr.setSignal === 'function'`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedptest.EvalInto(paint, &out),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	var got struct{ SSR, Client [][3]*string }
	if err := json.Unmarshal([]byte(out), &got); err != nil || len(got.SSR) != len(values) || len(got.Client) != len(values) {
		t.Fatalf("browser answered %q: %v", out, err)
	}
	assertPaintParity(t, values, seeds, got.SSR, got.Client)
}

func assertPaintParity(t *testing.T, values []any, seeds []string, ssrRows, clientRows [][3]*string) {
	t.Helper()
	modes := [3]string{"text", "title", "hidden"}
	for i, v := range values {
		for m, name := range modes {
			if ssr, client := deref(ssrRows[i][m]), deref(clientRows[i][m]); ssr != client {
				t.Errorf("%T %s: SSR %s=%s runtime=%s", v, seeds[i], name, ssr, client)
			}
		}
	}
}

func deref(s *string) string {
	if s == nil {
		return "(absent)"
	}
	return fmt.Sprintf("%q", *s)
}
