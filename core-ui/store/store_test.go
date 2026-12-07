package store

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"
)

func TestSliceNameNamespaced(t *testing.T) {
	resetForTest()
	s := New("org")
	name := s.String("companyName", "Acme").Name()
	if name != "org.companyName" {
		t.Fatalf("name = %q, want org.companyName", name)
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
	name := New("org").String("companyName", "Acme Corp")
	html := string(name.Bind(context.Background(), "span", map[string]string{"class": "site-name"}))
	if !strings.Contains(html, `data-cui-signal="org.companyName"`) {
		t.Errorf("missing binding attr: %s", html)
	}
	if !strings.Contains(html, `class="site-name"`) {
		t.Errorf("missing passthrough attr: %s", html)
	}
	if !strings.Contains(html, ">Acme Corp<") {
		t.Errorf("initial value not stamped: %s", html)
	}
}

func TestBindStampsResolvedValue(t *testing.T) {
	resetForTest()
	name := New("org").String("companyName", "DefaultCo")
	ctx := WithValues(context.Background())
	name.Seed(ctx, "TenantCo")
	// Bind must stamp the SAME value the seed carries (request value),
	// or the DOM and _signals diverge on first paint.
	html := string(name.Bind(ctx, "span", nil))
	if !strings.Contains(html, ">TenantCo<") {
		t.Fatalf("Bind did not stamp the resolved request value: %s", html)
	}
}

func TestBindStampsIntValue(t *testing.T) {
	resetForTest()
	cnt := New("cart").Int("count", 7)
	html := string(cnt.Bind(context.Background(), "strong", nil))
	if !strings.Contains(html, `data-cui-signal="cart.count"`) || !strings.Contains(html, ">7<") {
		t.Errorf("int bind wrong: %s", html)
	}
}

func TestBindAttrMode(t *testing.T) {
	resetForTest()
	logo := New("org").String("companyName", "Acme")
	html := string(logo.BindAttr(context.Background(), "img", "alt", map[string]string{"src": "/logo.png"}))
	for _, want := range []string{
		`data-cui-signal="org.companyName"`,
		`data-cui-signal-mode="attr"`,
		`data-cui-signal-attr="alt"`,
		`alt="Acme"`,
		`src="/logo.png"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("attr-mode missing %q: %s", want, html)
		}
	}
}

func TestBindEscapesValue(t *testing.T) {
	resetForTest()
	s := New("x").String("v", `<script>alert(1)</script>`)
	html := string(s.Bind(context.Background(), "span", nil))
	if strings.Contains(html, "<script>alert") {
		t.Fatalf("text value not escaped — XSS: %s", html)
	}
	if !strings.Contains(html, "&lt;script&gt;") {
		t.Fatalf("expected HTML-escaped value: %s", html)
	}
}

func TestDuplicateSameDefaultIsIdempotent(t *testing.T) {
	resetForTest()
	New("a").String("b", "1")
	// identical re-declaration must NOT panic (package re-init / shared decl)
	New("a").String("b", "1")
}

func TestDuplicateConflictingDefaultPanics(t *testing.T) {
	resetForTest()
	New("a").String("b", "1")
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic on conflicting re-declaration")
		}
	}()
	New("a").String("b", "DIFFERENT")
}

func TestJSONDefaultSnapshot(t *testing.T) {
	for _, source := range []string{"caller", "Default", "Value", "ResolveSeed"} {
		t.Run(source, func(t *testing.T) {
			resetForTest()
			def := map[string][]string{"theme": {"original"}}
			sl := JSON(New("prefs"), "settings", def)
			ctx := context.Background()
			readSeed := func() map[string][]string {
				v := ResolveSeed(ctx, []string{sl.Name()})[sl.Name()]
				m, ok := v.(map[string][]string)
				if !ok {
					t.Fatalf("seed has type %T, want map[string][]string", v)
				}
				return m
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
			if got := sl.Default()["theme"][0]; got != "original" {
				t.Errorf("Default theme after %s mutation = %q, want original", source, got)
			}
			if got := readSeed()["theme"][0]; got != "original" {
				t.Errorf("seed theme after %s mutation = %q, want original", source, got)
			}
		})
	}
}

type withCallback struct {
	Theme    string
	Callback func() string `json:"-"`
}

type receiver struct{ v string }

func (r *receiver) Value() string { return r.v }

func capture(v string) func() string { return func() string { return v } }

func callbackA() string { return "a" }

func TestJSONRedeclareComparesDeclaredValues(t *testing.T) {
	shared := &withCallback{Theme: "dark", Callback: callbackA}
	sharedSlice := []withCallback{*shared}
	nanMap := map[string]float64{"x": math.NaN()}
	nanPtr := &struct{ F float64 }{math.NaN()}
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

type inner struct{ Tags []string }

type withEmbed struct {
	inner
	Name string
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
	got, ok := sl.Default().(*config)
	if !ok || got == original || got.Count != count || got.Items[0].([]string)[0] != "original" {
		t.Fatalf("Default = %#v, want a detached *config preserving the exact int64 and nested slice", got)
	}

	embedded := JSON(s, "embedded", withEmbed{inner: inner{Tags: []string{"a"}}, Name: "n"})
	embedded.Default().Tags[0] = "edited"
	if got := embedded.Default().Tags[0]; got != "a" {
		t.Fatalf("Default promoted Tags after mutation = %q, want a", got)
	}

	cycle := map[string]any{}
	cycle["self"] = cycle
	cyclic := JSON(s, "cyclic", cycle)
	copied := cyclic.Default()
	copied["self"].(map[string]any)["marker"] = true
	if copied["marker"] != true || cycle["marker"] != nil || cyclic.Default()["marker"] != nil {
		t.Fatal("copy did not preserve and detach the cycle")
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
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("expected panic for invalid name %q", bad)
				}
			}()
			New("").String(bad, "")
		}()
	}
}

func TestScanReferencedFindsAllForms(t *testing.T) {
	resetForTest()
	html := `<span data-cui-signal="a">x</span>` +
		`<button data-cui-signal-set="b:1">s</button>` +
		`<button data-cui-signal-inc="c:2">+</button>` +
		`<button data-cui-signal-toggle="d">t</button>` +
		`<h1 data-cui-computed="e">e</h1>`
	got := ScanReferenced(html)
	want := map[string]bool{"a": true, "b": true, "c": true, "d": true, "e": true}
	if len(got) != len(want) {
		t.Fatalf("scan got %v, want keys %v", got, want)
	}
	for _, n := range got {
		if !want[n] {
			t.Errorf("unexpected name %q", n)
		}
	}
}

func TestScanIgnoresAttrInTextContent(t *testing.T) {
	resetForTest()
	// A literal mention inside text/code must not be treated as a binding.
	html := `<pre>data-cui-signal="ghost"</pre><span data-cui-signal="real">x</span>`
	got := ScanReferenced(html)
	for _, n := range got {
		if n == "ghost" {
			t.Fatalf("scan matched a non-attribute mention: %v", got)
		}
	}
}

func TestResolveSeedPrefersRequestValue(t *testing.T) {
	resetForTest()
	name := New("org").String("companyName", "DefaultCo")
	ctx := WithValues(context.Background())
	name.Seed(ctx, "TenantCo")

	seed := ResolveSeed(ctx, []string{"org.companyName"})
	if seed["org.companyName"] != "TenantCo" {
		t.Fatalf("seed = %v, want request value TenantCo", seed["org.companyName"])
	}
}

func TestResolveSeedFallsBackToDefault(t *testing.T) {
	resetForTest()
	New("org").String("companyName", "DefaultCo")
	seed := ResolveSeed(context.Background(), []string{"org.companyName"})
	if seed["org.companyName"] != "DefaultCo" {
		t.Fatalf("seed = %v, want default DefaultCo", seed["org.companyName"])
	}
}

func TestResolveSeedSkipsUnregistered(t *testing.T) {
	resetForTest()
	seed := ResolveSeed(context.Background(), []string{"never.declared"})
	if _, ok := seed["never.declared"]; ok {
		t.Fatalf("unregistered name should not seed: %v", seed)
	}
}

func TestGlobalNamesOnlyGlobalScope(t *testing.T) {
	resetForTest()
	New("a").String("page", "p")          // ScopePage (default)
	New("a").String("glob", "g").Global() // ScopeGlobal
	names := GlobalNames()
	if len(names) != 1 || names[0] != "a.glob" {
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
	seed := ResolveSeed(ctx, []string{"edited"})["edited"]
	for name, got := range map[string]map[string]string{
		"h1.Default": h1.Default(), "h2.Default": h2.Default(),
		"h2.Value": h2.Value(ctx), "seed": seed.(map[string]string),
	} {
		if got["theme"] != "original" {
			t.Errorf("%s theme = %q, want the first snapshot's %q", name, got["theme"], "original")
		}
	}
	defer func() {
		if recover() == nil {
			t.Error("redeclaring with the original value after an in-place edit did not panic; the check should read the edited first value")
		}
	}()
	JSON(s, "edited", map[string]string{"theme": "original"})
}
