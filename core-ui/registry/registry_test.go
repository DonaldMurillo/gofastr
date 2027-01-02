//gofastr:test-reads core-ui/runtime/frag/ core-ui/runtime/src/

package registry

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
)

type stubComponent struct{ html string }

func (s *stubComponent) Render() render.HTML { return render.HTML(s.html) }

var _ component.Component = (*stubComponent)(nil)

func rowA(context.Context) render.HTML { return render.HTML("<p>a</p>") }
func rowB(context.Context) render.HTML { return render.HTML("<p>b</p>") }

func mustPanic(t *testing.T, want string, fn func()) {
	t.Helper()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatalf("expected panic mentioning %q", want)
		}
		if want != "" && !strings.Contains(fmt.Sprint(r), want) {
			t.Fatalf("panic %q does not mention %q", r, want)
		}
	}()
	fn()
}

func names(es []*Entry) []string {
	out := make([]string, len(es))
	for i, e := range es {
		out[i] = e.Name
	}
	return out
}

func TestRegisterAndLookup(t *testing.T) {
	reset()
	h := RegisterStyle("modal", func(style.Theme) string { return ".x { color: red }" })
	if got, ok := Lookup("modal"); h.Name() != "modal" || !ok || got != h.Entry() {
		t.Fatalf("Register/Lookup mismatch: name=%q ok=%v", h.Name(), ok)
	}
}

func TestIdempotentRegistration(t *testing.T) {
	reset()
	fn := func(style.Theme) string { return "" }
	if RegisterStyle("a", fn).Entry() != RegisterStyle("a", fn).Entry() {
		t.Fatal("expected same Entry on identical re-registration")
	}
}

func TestRegisterAfterFreezePanics(t *testing.T) {
	IsolateForTest(t)
	fn := func(style.Theme) string { return ".a{}" }
	RegisterStyle("before-freeze", fn)
	Freeze()
	RegisterStyle("before-freeze", fn)
	mustPanic(t, `registry: style "late" registered after the component catalog froze; register styles at package init`, func() {
		RegisterStyle("late", fn)
	})
}

func TestIsolateForTestStartsUnfrozen(t *testing.T) {
	IsolateForTest(t)
	Freeze()
	t.Run("inner", func(t *testing.T) {
		IsolateForTest(t)
		RegisterStyle("inside", func(style.Theme) string { return "" })
	})
	mu.Lock()
	defer mu.Unlock()
	if !frozen {
		t.Fatal("restoring inner isolation cleared outer freeze")
	}
}

func TestRegisterStyleRefusesBadName(t *testing.T) {
	IsolateForTest(t)
	fn := func(style.Theme) string { return "" }
	for _, name := range []string{`x" onclick="alert(1)`, "evil/../escape", "Upper", "9lead", "has space", "-lead", strings.Repeat("a", 65)} {
		mustPanic(t, "must match ^[a-z][a-z0-9-]{0,63}$", func() { RegisterStyle(name, fn) })
	}
	RegisterStyle("ui-ok-2", fn)
}

func TestConflictingRegistrationPanics(t *testing.T) {
	reset()
	fn1 := func(style.Theme) string { return "x" }
	fn2 := func(style.Theme) string { return "y" }
	RegisterStyle("a", fn1)
	defer func() {
		msg, _ := recover().(string)
		if !strings.Contains(msg, `duplicate name "a"`) || strings.Count(msg, "registry_test.go:") < 2 {
			t.Fatalf("unexpected panic:\n%s", msg)
		}
	}()
	RegisterStyle("a", fn2)
}

func TestStyleRenderNilPanicHelpful(t *testing.T) {
	reset()
	s := RegisterStyle("nilc", func(style.Theme) string { return "" })
	defer func() {
		msg, _ := recover().(string)
		if !strings.Contains(msg, "Render(nil)") || !strings.Contains(msg, "WrapHTML") {
			t.Errorf("panic must mention Render(nil) and WrapHTML; got %q", msg)
		}
	}()
	s.Render(nil)
}

func TestRenderInjectsMarker(t *testing.T) {
	reset()
	h := RegisterStyle("modal", func(style.Theme) string { return "" })
	if got := h.Render(&stubComponent{html: `<div class="x">hi</div>`}); !strings.Contains(string(got), `data-cui-comp="modal"`) {
		t.Errorf("marker not injected: %s", got)
	}
}

func TestRenderRejectsBareText(t *testing.T) {
	reset()
	h := RegisterStyle("toast", func(style.Theme) string { return "" })
	mustPanic(t, "", func() { h.Render(&stubComponent{html: "plain text"}) })
}

func TestRenderRejectsMultiSibling(t *testing.T) {
	reset()
	h := RegisterStyle("multi", func(style.Theme) string { return "" })
	if got := h.Render(&stubComponent{html: `<a></a><b></b>`}); !strings.Contains(string(got), `<a data-cui-comp="multi">`) {
		t.Errorf("first tag must carry marker: %s", got)
	}
}

func TestScanFindsAllMarkers(t *testing.T) {
	if got := Scan(`<div data-cui-comp="modal"><span data-cui-comp="badge"></span><p data-cui-comp="modal"></p></div>`); !slices.Equal(got, []string{"badge", "modal"}) {
		t.Fatalf("Scan got %v", got)
	}
}

func TestScanReadsScopeMarkers(t *testing.T) {
	html := `<div data-cui-scope="board"><article class="fui-card" data-cui-comp="card" data-cui-scope="review"></article></div>`
	if got := strings.Join(Scan(html), ","); got != "board,card,review" {
		t.Fatalf("Scan got %q, want board,card,review", got)
	}
}

func TestScanRefusesUnsafeScopeNames(t *testing.T) {
	for _, html := range []string{`<div data-cui-scope="../x"></div>`, `<div data-cui-scope="a b"></div>`, `<div data-cui-scope="a?b"></div>`, `<div data-cui-scope=""></div>`, `<div xdata-cui-scope="masquerade"></div>`} {
		if got := Scan(html); len(got) != 0 {
			t.Errorf("Scan(%s) = %v, want none", html, got)
		}
	}
}

func TestScanIgnoresOtherAttrs(t *testing.T) {
	if got := Scan(`<div data-cui-rpc="/x" data-other="modal" class="modal"></div>`); len(got) != 0 {
		t.Errorf("Scan should ignore non-comp attrs: %v", got)
	}
}

func TestScanRequiresAttributeBoundary(t *testing.T) {
	if got := Scan(`<div xdata-cui-comp="masquerade"></div>`); len(got) != 0 {
		t.Errorf("Scan matched unanchored attr: %v", got)
	}
	if got := Scan(`<div data-cui-comp="real"></div>`); !slices.Equal(got, []string{"real"}) {
		t.Errorf("Scan missed anchored marker: %v", got)
	}
}

func TestEagerNamesOnlyLoadAlways(t *testing.T) {
	reset()
	noop := func(style.Theme) string { return "" }
	RegisterStyle("auto", noop)
	RegisterStyle("prewarm", noop, WithLoad(LoadPrewarm))
	RegisterStyle("always-a", noop, WithLoad(LoadAlways))
	RegisterStyle("always-b", noop, WithLoad(LoadAlways))
	if got := EagerNames(); !slices.Equal(got, []string{"always-a", "always-b"}) {
		t.Fatalf("EagerNames got %v", got)
	}
}

func TestIsolateForTest_HidesExistingEntriesAndRestores(t *testing.T) {
	reset()
	noop := func(style.Theme) string { return "" }
	RegisterStyle("pollute-auto", noop)
	RegisterStyle("pollute-eager", noop, WithLoad(LoadAlways))
	t.Run("isolated", func(t *testing.T) {
		IsolateForTest(t)
		if got := All(); len(got) != 0 {
			t.Fatalf("isolated registry must be empty, got %v", names(got))
		}
		if got := EagerNames(); len(got) != 0 {
			t.Fatalf("isolated EagerNames must be empty, got %v", got)
		}
	})
	if _, ok := Lookup("pollute-auto"); !ok {
		t.Fatal("must restore pre-existing entries")
	}
	if got := EagerNames(); !slices.Equal(got, []string{"pollute-eager"}) {
		t.Fatalf("restored EagerNames = %v", got)
	}
}

func TestIsolateForTest_PremiseUnderPollution(t *testing.T) {
	reset()
	noop := func(style.Theme) string { return "" }
	for _, n := range []string{"ui-button", "ui-page-header", "ui-sidebar"} {
		RegisterStyle(n, noop, WithLoad(LoadAlways))
	}
	if len(EagerNames()) != 3 {
		t.Fatalf("precondition failed: %v", EagerNames())
	}
	t.Run("single component under pollution", func(t *testing.T) {
		IsolateForTest(t)
		RegisterStyle("single", noop)
		if got := EagerNames(); len(got) != 0 {
			t.Fatalf("eager set = %v, want empty", got)
		}
	})
	t.Run("one eager component under pollution", func(t *testing.T) {
		IsolateForTest(t)
		RegisterStyle("always", noop, WithLoad(LoadAlways))
		if got := EagerNames(); !slices.Equal(got, []string{"always"}) {
			t.Fatalf("eager set = %v", got)
		}
	})
}

func TestIsolateForTest_RegistrationsDoNotLeak(t *testing.T) {
	reset()
	noop := func(style.Theme) string { return "" }
	RegisterStyle("survivor", noop)
	t.Run("isolated", func(t *testing.T) {
		IsolateForTest(t)
		RegisterStyle("test-local", noop, WithLoad(LoadAlways))
		if _, ok := Lookup("test-local"); !ok {
			t.Fatal("test-local must be visible during isolation")
		}
	})
	if _, ok := Lookup("test-local"); ok {
		t.Fatal("test-local leaked out of isolation")
	}
	if _, ok := Lookup("survivor"); !ok {
		t.Fatal("survivor lost after restore")
	}
}

func TestCSSAndVersionCacheStable(t *testing.T) {
	reset()
	calls := 0
	h := RegisterStyle("c", func(style.Theme) string { calls++; return ".x { color: red }" })
	theme := style.DefaultTheme()
	if h.Entry().CSSFor(theme) != h.Entry().CSSFor(theme) || calls != 1 {
		t.Fatalf("cache miss: calls=%d", calls)
	}
	if v1, v2 := h.Entry().VersionFor(theme), h.Entry().VersionFor(theme); v1 == "" || v1 != v2 {
		t.Errorf("Version unstable: %q vs %q", v1, v2)
	}
}

func TestHashVariantsMatchThemeVariants(t *testing.T) {
	reset()
	h := RegisterStyle("c", func(style.Theme) string { return ".x { color: red }" })
	theme := style.DefaultTheme()
	th := style.ThemeHash(theme)
	if h.Entry().VersionForHash(theme, th) != h.Entry().VersionFor(theme) || h.Entry().CSSForHash(theme, th) != h.Entry().CSSFor(theme) {
		t.Fatal("hash variants diverged from theme variants")
	}
}

func TestScanSkipsInertTemplates(t *testing.T) {
	for _, c := range []struct{ name, html, want, held string }{
		{"template content", `<template data-cui-confirm-dialog><dialog data-cui-comp="dlg"></dialog></template><div data-cui-comp="real"></div>`, "real", "dlg"},
		{"marker on the template", `<template data-cui-comp="tpl"></template><i data-cui-comp="real"></i>`, "real", "tpl"},
		{"nested", `<template><template><i data-cui-comp="a"></i></template><i data-cui-comp="b"></i></template><i data-cui-comp="c"></i>`, "c", "a,b"},
		{"unterminated", `<i data-cui-comp="c"></i><template><i data-cui-comp="a"></i>`, "c", "a"},
		{"uppercase", `<TEMPLATE><i data-cui-comp="a"></i></TEMPLATE><i data-cui-comp="c"></i>`, "c", "a"},
		{"declarative shadow root renders", `<div><template shadowrootmode="open"><i data-cui-comp="shadow"></i></template></div>`, "shadow", ""},
		{"shadow root name in uppercase", `<div><template SHADOWROOTMODE=open><i data-cui-comp="shadow"></i></template></div>`, "shadow", ""},
		{"shadowrootmode as a value", `<template title="shadowrootmode"><i data-cui-comp="c"></i></template>`, "", "c"},
		{"shadowrootmode after a value", `<template data-x='a b' shadowrootmode="open"><i data-cui-comp="shadow"></i></template>`, "shadow", ""},
		{"custom element named template-x", `<template-x data-cui-comp="t"></template-x>`, "t", ""},
		{"text mentioning a template", `<p>&lt;template&gt;</p><i data-cui-comp="c"></i>`, "c", ""},
		{"held and rendered", `<template><i data-cui-comp="c"></i><i data-cui-comp="d"></i></template><i data-cui-comp="c"></i>`, "c", "d"},
		{"two templates", `<template><i data-cui-comp="a"></i></template><p></p><template><i data-cui-comp="b"></i></template>`, "", "a,b"},
		{"template in a comment", `<!-- <template> --><i data-cui-comp="c"></i>`, "c", ""},
		{"template in an attribute", `<p title="<template>"></p><i data-cui-comp="c"></i>`, "c", ""},
		{"template in a script", `<script>let t = "<template>";</script><i data-cui-comp="c"></i>`, "c", ""},
		{"template in a textarea", `<TEXTAREA><template></TEXTAREA><i data-cui-comp="c"></i>`, "c", ""},
		{"end tag in a held comment", `<template><!-- </template> --><i data-cui-comp="a"></i></template><i data-cui-comp="c"></i>`, "c", "a"},
		{"unterminated comment", `<i data-cui-comp="c"></i><!-- <template>`, "c", ""},
		{"empty comment", `<!--><template><i data-cui-comp="a"></i></template><i data-cui-comp="c"></i><!-- end -->`, "c", "a"},
		{"held empty comment", `<template><!--><i data-cui-comp="a"></i></template><i data-cui-comp="c"></i><!-- end -->`, "c", "a"},
		{"empty comment with a dash", `<!---><template><i data-cui-comp="a"></i></template><i data-cui-comp="c"></i><!-- end -->`, "c", "a"},
		{"held empty comment with a dash", `<template><!---><i data-cui-comp="a"></i></template><i data-cui-comp="c"></i><!-- end -->`, "c", "a"},
		{"comment closed by --!>", `<!-- x --!><template><i data-cui-comp="a"></i></template><i data-cui-comp="c"></i><!-- end -->`, "c", "a"},
		{"held comment closed by --!>", `<template><!-- x --!><i data-cui-comp="a"></i></template><i data-cui-comp="c"></i><!-- end -->`, "c", "a"},
		{"a less-than before a digit is text", `1 <3 2 <template><i data-cui-comp="a"></i></template>`, "", "a"},
		{"unterminated script", `<i data-cui-comp="c"></i><script>var t = "<template>"`, "c", ""},
		{"unterminated script tag", `<i data-cui-comp="c"></i><script title="<template>"`, "c", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := strings.Join(Scan(c.html), ","); got != c.want {
				t.Fatalf("Scan = %q, want %q", got, c.want)
			}
			live, held := ScanSplit(c.html)
			if strings.Join(live, ",") != c.want || strings.Join(held, ",") != c.held {
				t.Fatalf("ScanSplit = (%v, %v), want (%q, %q)", live, held, c.want, c.held)
			}
		})
	}
}

func TestVersionCoversServedBytes(t *testing.T) {
	reset()
	e := RegisterStyle("c", func(style.Theme) string { return ".x {\n  color: red;\n}\n/* note */" }).Entry()
	theme := style.DefaultTheme()
	th := themeHash(theme)
	sum := sha256.Sum256([]byte(th + "\x00" + e.ServedCSSForHash(theme, th)))
	if got, want := e.VersionForHash(theme, th), hex.EncodeToString(sum[:6]); got != want {
		t.Fatalf("version %s, want %s", got, want)
	}
}

func TestRegisterBehaviorAfterFreezePanics(t *testing.T) {
	IsolateForTest(t)
	RegisterBehavior("before-freeze", `(function(){})();`, Markers("[data-bf]"))
	Freeze()
	RegisterBehavior("before-freeze", `(function(){})();`, Markers("[data-bf]"))
	mustPanic(t, "registered after the host built its manifest", func() {
		RegisterBehavior("late-behavior", `(function(){})();`, Markers("[data-late]"))
	})
}

func TestRuntimeStyleRegistersAfterFreeze(t *testing.T) {
	IsolateForTest(t)
	Freeze()
	s := RegisterRuntimeStyle("late-sheet", func(style.Theme) string { return ".a{}" })
	if got, ok := Lookup("late-sheet"); !ok || got != s.Entry() {
		t.Fatal("runtime style registered after Freeze is missing")
	}
}

func TestEvictThemeDropsTheServedSheet(t *testing.T) {
	IsolateForTest(t)
	n := 0
	s := RegisterStyle("evict-served", func(style.Theme) string { n++; return fmt.Sprintf(".a { order: %d }", n) })
	th := style.DefaultTheme()
	first := s.Entry().ServedCSSFor(th)
	EvictTheme(style.ThemeHash(th))
	if again := s.Entry().ServedCSSFor(th); again == first {
		t.Fatalf("ServedCSSFor after EvictTheme still serves %q", again)
	}
}

func TestIsolateForTestHidesAndRestoresDataBlocks(t *testing.T) {
	IsolateForTest(t)
	RegisterDataBlock("gofastr-outer", func() []byte { return []byte(`{}`) })
	t.Run("inner", func(t *testing.T) {
		IsolateForTest(t)
		if DataBlocksHTML() != "" {
			t.Fatal("isolated registry sees outer data block")
		}
		RegisterDataBlock("gofastr-inner", func() []byte { return []byte(`{}`) })
	})
	if got := DataBlocksHTML(); !strings.Contains(got, "gofastr-outer") || strings.Contains(got, "gofastr-inner") {
		t.Fatalf("after restore: %s", got)
	}
}

func TestTemplateScanIsLinearInComments(t *testing.T) {
	for name, comment := range map[string]string{"closed": "<!-- a -->", "closed --!": "<!-- a --!>", "dashes": "<!-- a - - -- b -->"} {
		page := "<template></template>" + strings.Repeat(comment+"<p>text</p>", 60000)
		start := time.Now()
		ScanSplit(page)
		if took := time.Since(start); took > 2*time.Second {
			t.Errorf("%s: 60000 comments took %v", name, took)
		}
	}
}

func TestRegisterBehaviorRules(t *testing.T) {
	IsolateForTest(t)
	for _, bad := range []struct {
		name, src, want string
		opts            []BehaviorOption
	}{
		{"Bad Name", "x", "must match", []BehaviorOption{Markers("[data-x]")}},
		{"", "x", "must match", []BehaviorOption{Markers("[data-x]")}},
		{"../evil", "x", "must match", []BehaviorOption{Markers("[data-x]")}},
		{"empty", "  \n", "source is empty", []BehaviorOption{Markers("[data-x]")}},
		{"root-api", "x", "RootScoped", []BehaviorOption{OnRequest(), RootScoped()}},
		{"root-dep", "x", "RootScoped", []BehaviorOption{Markers("[data-x]"), Requires("rpc"), RootScoped()}},
		{"root-replay", "x", "RootScoped", []BehaviorOption{Markers("[data-x]"), Interactions(Interaction{Event: "click", Selector: "[data-x]"}), RootScoped()}},
		{"nomarker", "x", "no Markers", nil},
		{"cls", "x", "attribute selector", []BehaviorOption{Markers(".a-class")}},
		{"role", "x", "attribute selector", []BehaviorOption{Markers(`[role="tree"]`)}},
		{"bare", "x", "attribute selector", []BehaviorOption{Markers("data-x")}},
		{"nested", "x", "attribute selector", []BehaviorOption{Markers(`[data-x="a]b"]`)}},
		{"newline", "x", "attribute selector", []BehaviorOption{Markers("[data-x=\"a\nb\"]")}},
		{"backslash", "x", "attribute selector", []BehaviorOption{Markers(`[data-x="a\"]`)}},
		{"del", "x", "attribute selector", []BehaviorOption{Markers("[data-x=\"a\x7fb\"]")}},
		{"quote", "x", "attribute selector", []BehaviorOption{Markers(`[data-x="a"b"]`)}},
		{"tab", "x", "attribute selector", []BehaviorOption{Markers("[data-x=\"a\tb\"]")}},
		{"idle-sel", "x", "LazyLoad selector", []BehaviorOption{Markers("[data-x]"), LazyLoad(LazyIdle, ".a-class")}},
		{"idle-api", "x", "OnRequest takes no LazyLoad", []BehaviorOption{OnRequest(), LazyLoad(LazyIdle)}},
		{"class", "x", "is not LazyIdle or LazyEager", []BehaviorOption{Markers("[data-x]"), LazyLoad("never")}},
		{"a" + strings.Repeat("b", 64), "x", "must match", []BehaviorOption{Markers("[data-x]")}},
	} {
		mustPanic(t, bad.want, func() { RegisterBehavior(bad.name, bad.src, bad.opts...) })
	}
	RegisterBehavior("spaced-ok", "x", Markers(`[data-x="a b"]`))
	RegisterBehavior("a"+strings.Repeat("b", 63), "x", Markers("[data-x]"))
	b := RegisterBehavior("good", "(()=>{})()", Markers("[data-x]", `[data-y="v"]`), LoadIdle())
	if b.Name() != "good" || !b.Entry().Idle || len(b.Entry().Markers) != 2 || len(b.Entry().SourceHash()) != 16 {
		t.Fatalf("unexpected entry: %+v", b.Entry())
	}
}

func TestRegisterBehaviorDuplicates(t *testing.T) {
	IsolateForTest(t)
	a := RegisterBehavior("dup", "(()=>{})()", Markers("[data-x]"))
	mustPanic(t, "duplicate name", func() { RegisterBehavior("dup", "(()=>{})()", Markers("[data-x]"), RootScoped()) })
	if RegisterBehavior("dup", "(()=>{})()", Markers("[data-x]")).Entry() != a.Entry() {
		t.Fatal("identical re-registration did not return existing entry")
	}
	mustPanic(t, "duplicate name", func() { RegisterBehavior("dup", "(()=>{ /* other */ })()", Markers("[data-x]")) })
	mustPanic(t, "duplicate name", func() { RegisterBehavior("dup", "(()=>{})()", Markers("[data-z]")) })
	mustPanic(t, "duplicate name", func() { RegisterBehavior("dup", "(()=>{})()", Markers("[data-x]"), LoadIdle()) })
	mustPanic(t, "duplicate name", func() { RegisterBehavior("dup", "(()=>{})()", Markers("[data-x]"), LazyLoad(LazyIdle)) })
	RegisterBehavior("dup-lazy", "x", Markers("[data-x]"), LazyLoad(LazyIdle))
	mustPanic(t, "duplicate name", func() { RegisterBehavior("dup-lazy", "x", Markers("[data-x]"), LazyLoad(LazyEager)) })
	mustPanic(t, "duplicate name", func() {
		RegisterBehavior("dup", "(()=>{})()", Markers("[data-x]"), func(e *BehaviorEntry) { e.Source = "(()=>{ /* other */ })()" })
	})
}

func TestRegisterBehaviorRefusesReservedNames(t *testing.T) {
	IsolateForTest(t)
	ReserveBehaviorNames("copy")
	mustPanic(t, "embedded runtime module", func() { RegisterBehavior("copy", "x", Markers("[data-x]")) })
}

func TestReservationRefusesAnEarlierRegistration(t *testing.T) {
	IsolateForTest(t)
	RegisterBehavior("early", "x", Markers("[data-x]"))
	mustPanic(t, "already registered", func() { ReserveBehaviorNames("other", "early") })
}

func TestBehaviorsListingAndIsolation(t *testing.T) {
	IsolateForTest(t)
	RegisterBehavior("zeta", "x", Markers("[data-z]"))
	RegisterBehavior("alpha", "x", Markers("[data-a]"))
	var got []string
	for _, e := range Behaviors() {
		got = append(got, e.Name)
	}
	if strings.Join(got, ",") != "alpha,zeta" {
		t.Fatalf("order %v", got)
	}
	if _, ok := LookupBehavior("alpha"); !ok {
		t.Fatal("lookup missed alpha")
	}
	func() {
		IsolateForTest(t)
		if len(Behaviors()) != 0 {
			t.Fatal("nested isolation sees outer registrations")
		}
	}()
}

func TestIsolationScopesMarkerAttrs(t *testing.T) {
	IsolateForTest(t)
	RegisterBehavior("outer-probe", "x", Markers("[data-outer-probe]"))
	t.Run("inner", func(t *testing.T) {
		IsolateForTest(t)
		if IsMarkerAttr("data-outer-probe") {
			t.Fatal("isolated registry reports outer marker")
		}
		RegisterBehavior("inner-probe", "x", Markers("[data-inner-probe]"))
	})
	if IsMarkerAttr("data-inner-probe") || !IsMarkerAttr("data-outer-probe") {
		t.Fatalf("after restore: inner=%v outer=%v", IsMarkerAttr("data-inner-probe"), IsMarkerAttr("data-outer-probe"))
	}
}

func TestStyleAndBehaviorMayShareAName(t *testing.T) {
	IsolateForTest(t)
	RegisterStyle("shared", func(style.Theme) string { return ".x{}" })
	RegisterBehavior("shared", "x", Markers("[data-shared]"))
	if _, ok := Lookup("shared"); !ok {
		t.Fatal("style lost")
	}
	if _, ok := LookupBehavior("shared"); !ok {
		t.Fatal("behavior lost")
	}
}

func TestMarkerSubstring(t *testing.T) {
	for in, want := range map[string]string{
		"[data-x]": "data-x", `[data-x="v w"]`: `data-x="v w"`,
		`[data-x="a&b"]`: `data-x="a&amp;b"`, `[data-x="<v>"]`: `data-x="&lt;v&gt;"`,
		".class": "", "data-x": "", `[role="tree"]`: "", `[data-="v"]`: "",
	} {
		if got := MarkerSubstring(in); got != want {
			t.Errorf("MarkerSubstring(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRegisterBehaviorRequires(t *testing.T) {
	IsolateForTest(t)
	mustPanic(t, "must match", func() { RegisterBehavior("bad-req", "x", Markers("[data-x]"), Requires("../evil")) })
	mustPanic(t, "must match", func() { RegisterBehavior("bad-req", "x", Markers("[data-x]"), Requires("Bad Name")) })
	mustPanic(t, "cannot require itself", func() { RegisterBehavior("selfish", "x", Markers("[data-x]"), Requires("selfish")) })
	b := RegisterBehavior("needs", "x", Markers("[data-x]"), Requires("action", "action", "other"))
	if strings.Join(b.Entry().Requires, ",") != "action,other" {
		t.Fatalf("Requires = %v", b.Entry().Requires)
	}
	if e, ok := LookupBehavior("needs"); !ok || len(e.Requires) != 2 {
		t.Fatalf("LookupBehavior lost requirements: %v %v", e, ok)
	}
	mustPanic(t, "duplicate name", func() { RegisterBehavior("needs", "x", Markers("[data-x]"), Requires("action")) })
	if RegisterBehavior("needs", "x", Markers("[data-x]"), Requires("action", "other")).Entry() != b.Entry() {
		t.Fatal("identical re-registration did not return existing entry")
	}
}

func assertBadInteractions(t *testing.T) {
	t.Helper()
	for _, tc := range []struct {
		name, want string
		ia         Interaction
	}{
		{"ia-ev", "Event", Interaction{Event: "submit"}},
		{"ia-ev2", "Event", Interaction{Event: ""}},
		{"ia-click", "Selector is empty", Interaction{Event: "click"}},
		{"ia-click2", "Keys is set", Interaction{Event: "click", Selector: "[data-x-go]", Keys: []string{"Enter"}}},
		{"ia-click3", "Scope is set", Interaction{Event: "click", Selector: "[data-x-go]", Scope: "[data-x]"}},
		{"ia-key", "Keys is empty", Interaction{Event: "keydown", Scope: "[data-x-open]"}},
		{"ia-key2", "empty key", Interaction{Event: "keydown", Keys: []string{"Enter", ""}, Scope: "[data-x-open]"}},
		{"ia-key3", "Scope is empty", Interaction{Event: "keydown", Keys: []string{"Enter"}}},
		{"ia-key4", "Selector is set", Interaction{Event: "keydown", Keys: []string{"Enter"}, Scope: "[data-x-open]", Selector: "[data-x-go]"}},
	} {
		mustPanic(t, tc.want, func() { RegisterBehavior(tc.name, "x", Markers("[data-x]"), Interactions(tc.ia)) })
	}
	for _, bad := range []string{
		"a[href]", ".nav", "#go", "[data-x='v']", "[data-x=\"a\nb\"]", "[data-x=\"a\x7fb\"]",
		`[data-x="a\"]`, "[data-x", ":not([hidden]", ":not(.nav)", ":hover",
		"[data-x]:focus [data-y]", "[data-x] >", "[data-x],[data-y",
	} {
		mustPanic(t, "selector list of attribute selectors", func() {
			RegisterBehavior("ia-sel", "x", Markers("[data-x]"), Interactions(Interaction{Event: "click", Selector: bad}))
		})
		IsolateForTest(t)
		mustPanic(t, "selector list of attribute selectors", func() {
			RegisterBehavior("ia-scope", "x", Markers("[data-x]"), Interactions(Interaction{Event: "keydown", Keys: []string{"Enter"}, Scope: bad}))
		})
		IsolateForTest(t)
	}
}

func TestRegisterBehaviorInteractions(t *testing.T) {
	IsolateForTest(t)
	assertBadInteractions(t)
	RegisterBehavior("ia-focused", "x", Markers("[data-x]"), Interactions(
		Interaction{Event: "click", Selector: "[data-x]:focus"},
		Interaction{Event: "keydown", Keys: []string{"Enter"}, Scope: "[data-x]:not([hidden]) [data-x-target]:focus, [data-y]:focus"},
	))
	for _, ws := range []string{"\n", "\r", "\f", "\r\n", " \n\t"} {
		IsolateForTest(t)
		RegisterBehavior("ia-ws", "x", Markers("[data-x]"), Interactions(
			Interaction{Event: "click", Selector: "[data-x-a]" + ws + "[data-x-b]"},
			Interaction{Event: "click", Selector: "[data-x-a]" + ws + ">" + ws + "[data-x-b]"},
			Interaction{Event: "click", Selector: "[data-x-a]," + ws + "[data-x-b]"},
		))
	}
	IsolateForTest(t)
	keys := []string{"ArrowLeft", "ArrowRight"}
	kb := RegisterBehavior("ia-keys", "x", Markers("[data-x]"), Interactions(Interaction{Event: "keydown", Keys: keys, Scope: "[data-x-open]"}))
	keys[0] = "Escape"
	if got := kb.Entry().Interactions[0].Keys[0]; got != "ArrowLeft" {
		t.Fatalf("caller mutation reached registered entry: %q", got)
	}
	IsolateForTest(t)
	realOpts := Interactions(
		Interaction{Event: "click", Selector: "[data-x-prev],[data-x-next]"},
		Interaction{Event: "keydown", Keys: []string{"ArrowLeft", "ArrowRight"}, Scope: `[data-x-widget]:not([hidden]) [data-x-comp="viewer"][data-x]`},
		Interaction{Event: "click", Selector: "[data-x-widget] > [data-x-go]"},
	)
	b := RegisterBehavior("ia-real", "x", Markers("[data-x]"), realOpts)
	if ia := b.Entry().Interactions; len(ia) != 3 || ia[1].Keys[0] != "ArrowLeft" || ia[2].Selector != "[data-x-widget] > [data-x-go]" {
		t.Fatalf("interactions = %+v", ia)
	}
	if e, ok := LookupBehavior("ia-real"); !ok || len(e.Interactions) != 3 {
		t.Fatalf("LookupBehavior lost interactions: %v %v", e, ok)
	}
	mustPanic(t, "duplicate name", func() {
		RegisterBehavior("ia-real", "x", Markers("[data-x]"), Interactions(Interaction{Event: "click", Selector: "[data-x-other]"}))
	})
	if RegisterBehavior("ia-real", "x", Markers("[data-x]"), realOpts).Entry() != b.Entry() {
		t.Fatal("identical re-registration with interactions did not return existing entry")
	}
}

func TestRegisterBehaviorOnRequest(t *testing.T) {
	IsolateForTest(t)
	b := RegisterBehavior("api", "x", OnRequest())
	if !b.Entry().OnRequest || len(b.Entry().Markers) != 0 {
		t.Fatalf("entry = %+v", b.Entry())
	}
	for name, opt := range map[string]BehaviorOption{
		"markers": Markers("[data-x]"), "idle": LoadIdle(), "requires": Requires("action"),
		"interactions": func(e *BehaviorEntry) { e.Interactions = []Interaction{{Event: "click", Selector: "[data-x]"}} },
	} {
		mustPanic(t, "OnRequest takes no", func() { RegisterBehavior("api-"+name, "x", OnRequest(), opt) })
	}
	mustPanic(t, "OnRequest", func() { RegisterBehavior("no-way-in", "x") })
	mustPanic(t, "duplicate name", func() { RegisterBehavior("api", "x", Markers("[data-x]")) })
	if RegisterBehavior("api", "x", OnRequest()).Entry() != b.Entry() {
		t.Fatal("identical OnRequest must be no-op")
	}
}

func TestDuplicateWithOtherInteractionKeysPanics(t *testing.T) {
	IsolateForTest(t)
	spec := func(key string) BehaviorOption {
		return Interactions(Interaction{Event: "keydown", Keys: []string{key}, Scope: "[data-k-open]"})
	}
	RegisterBehavior("keys-dup", "x", Markers("[data-k]"), spec("Enter"))
	RegisterBehavior("keys-dup", "x", Markers("[data-k]"), spec("Enter"))
	mustPanic(t, "different definition", func() { RegisterBehavior("keys-dup", "x", Markers("[data-k]"), spec("Escape")) })
}

func TestRegisterDataBlock(t *testing.T) {
	IsolateForTest(t)
	if DataBlocksHTML() != "" {
		t.Fatal("empty registry rendered a block")
	}
	RegisterDataBlock("gofastr-zeta", func() []byte { return []byte(`{"x":"</script><!--<script>"}`) })
	RegisterDataBlock("gofastr-alpha", func() []byte { return []byte(`{}`) })
	RegisterDataBlock("gofastr-empty", func() []byte { return nil })
	want := `<script type="application/json" id="gofastr-alpha">{}</script>` +
		`<script type="application/json" id="gofastr-zeta">{"x":"\u003c/script>\u003c!--\u003cscript>"}</script>`
	if got := DataBlocksHTML(); got != want {
		t.Fatalf("DataBlocksHTML =\n%s\nwant\n%s", got, want)
	}
	mustPanic(t, "must match", func() { RegisterDataBlock("localdb", func() []byte { return nil }) })
	mustPanic(t, "must match", func() { RegisterDataBlock(`gofastr-x"><script>`, func() []byte { return nil }) })
	mustPanic(t, "non-nil", func() { RegisterDataBlock("gofastr-nil", nil) })
	mustPanic(t, "registered twice", func() { RegisterDataBlock("gofastr-alpha", func() []byte { return nil }) })
	for _, id := range []string{"gofastr-signals", "gofastr-routes", "gofastr-embed-root"} {
		mustPanic(t, "emits itself", func() { RegisterDataBlock(id, func() []byte { return nil }) })
	}
	if strings.Contains(DataBlocksHTML(), "gofastr-nil") {
		t.Fatal("refused registration landed")
	}
}

func checkRuntimeIDFile(t *testing.T, read *regexp.Regexp, f string) int {
	t.Helper()
	src, err := os.ReadFile(f)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, m := range read.FindAllStringSubmatch(string(src), -1) {
		n++
		if !reservedDataBlockIDs[m[1]] {
			t.Errorf("%s reads #%s, which RegisterDataBlock does not reserve", filepath.Base(f), m[1])
		}
	}
	return n
}

func TestRuntimeIDsReserved(t *testing.T) {
	read := regexp.MustCompile(`(?:_readInlineJSON|getElementById)\(['"](gofastr-[a-z0-9-]+)`)
	ids := 0
	for _, dir := range []string{"../runtime/frag", "../runtime/src"} {
		files, err := filepath.Glob(filepath.Join(dir, "*.js"))
		if err != nil || len(files) == 0 {
			t.Fatalf("glob %s: %v (%d files)", dir, err, len(files))
		}
		for _, f := range files {
			ids += checkRuntimeIDFile(t, read, f)
		}
	}
	if ids == 0 {
		t.Fatal("found no runtime element-id reads")
	}
}

func TestTemplateRegisterAndLookup(t *testing.T) {
	reset()
	if got := RegisterTemplate("row", rowA); got != "row" {
		t.Fatalf("RegisterTemplate returned %q", got)
	}
	if html, ok := Template(context.Background(), "row"); !ok || string(html) != "<p>a</p>" {
		t.Fatalf("Template = %q, %v", html, ok)
	}
	if _, ok := Template(context.Background(), "missing"); ok {
		t.Fatal("unregistered name reported template")
	}
}

func TestTemplateSameRendererTwiceIsANoop(t *testing.T) {
	reset()
	RegisterTemplate("row", rowA)
	RegisterTemplate("row", rowA)
	if html, _ := Template(context.Background(), "row"); string(html) != "<p>a</p>" {
		t.Fatalf("got %q", html)
	}
}

func TestTemplateDifferentRendererPanics(t *testing.T) {
	reset()
	RegisterTemplate("row", rowA)
	mustPanic(t, "registered twice", func() { RegisterTemplate("row", rowB) })
}

func TestTemplateEmptyNameAndNilRendererPanic(t *testing.T) {
	reset()
	for name, fn := range map[string]func(context.Context) render.HTML{"": rowA, "row": nil} {
		mustPanic(t, "", func() { RegisterTemplate(name, fn) })
	}
}

func TestIsolateForTestHidesAndRestoresTemplates(t *testing.T) {
	reset()
	RegisterTemplate("row", rowA)
	t.Run("isolated", func(t *testing.T) {
		IsolateForTest(t)
		if _, ok := Template(context.Background(), "row"); ok {
			t.Fatal("isolated registry sees outer template")
		}
		RegisterTemplate("row", rowB)
	})
	if html, ok := Template(context.Background(), "row"); !ok || string(html) != "<p>a</p>" {
		t.Fatalf("after isolation = %q, %v", html, ok)
	}
}

var templatePages = []string{
	``, `<`, `<template`, `<p>a < b</p><i data-cui-comp="c"></i>`,
	`<TeMpLaTe data-x=">"><i data-cui-comp="a"></i></template>`,
	`<!-- <template> --><i data-cui-comp="c"></i>`, `</template><i data-cui-comp="c"></i>`,
	`<<template><i data-cui-comp="a"></i>`, `<p title="<template>"></p>`,
}

func opensTemplate(html string) bool {
	for i := indexTemplateTag(html, 0); i >= 0; i = indexTemplateTag(html, i+1) {
		if html[i+1] != '/' {
			return true
		}
	}
	return false
}

func TestTemplateShortcutMissesNoTemplate(t *testing.T) {
	for _, html := range templatePages {
		if opensTemplate(html) && !mayHoldTemplate(html) {
			t.Errorf("%q opens a template and shortcut skipped it", html)
		}
	}
	for _, i := range []int{3, 6} {
		page := templatePages[i]
		scan := testing.AllocsPerRun(20, func() { scanNames(page, nil) })
		if split := testing.AllocsPerRun(20, func() { ScanSplit(page) }); split > scan {
			t.Errorf("%q split allocs %v > scan %v", page, split, scan)
		}
	}
}

func FuzzTemplateShortcut(f *testing.F) {
	for _, html := range templatePages {
		f.Add(html)
	}
	f.Fuzz(func(t *testing.T, html string) {
		if opensTemplate(html) && !mayHoldTemplate(html) {
			t.Fatalf("%q opens a template and shortcut skipped it", html)
		}
	})
}

func TestReadersWaitForPreparers(t *testing.T) {
	IsolateForTest(t)
	started, release := make(chan struct{}), make(chan struct{})
	fn := func(style.Theme) string { return "" }
	OnPrepare(func() {
		close(started)
		<-release
		RegisterStyle("built-in", fn)
	})
	go Freeze()
	<-started
	read := make(chan int)
	go func() { read <- len(All()) }()
	select {
	case n := <-read:
		t.Errorf("a reader got %d entries while registration was still running", n)
		close(release)
	case <-time.After(50 * time.Millisecond):
		close(release)
		if n := <-read; n != 1 {
			t.Errorf("after registration a reader got %d entries, want 1", n)
		}
	}
}

func TestFreezeOutlivesBuiltinRegistration(t *testing.T) {
	IsolateForTest(t)
	started, release := make(chan struct{}), make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		RegisterBuiltins(func() {
			close(started)
			<-release
		})
	}()
	<-started
	froze := make(chan struct{})
	go func() { Freeze(); close(froze) }()
	select {
	case <-froze:
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	<-done
	<-froze
	mu.RLock()
	defer mu.RUnlock()
	if !frozen {
		t.Error("a built-in registration that was running when Freeze was called left the catalog unfrozen")
	}
}

func TestTemplateLazyResolver(t *testing.T) {
	IsolateForTest(t)
	OnResolveTemplate(func(name string) bool {
		if name != "lazy-row" {
			return false
		}
		RegisterTemplate("lazy-row", rowA)
		return true
	})
	html, ok := Template(context.Background(), "lazy-row")
	if !ok || string(html) != "<p>a</p>" {
		t.Fatalf("Template(lazy-row) = %q, %v; want <p>a</p>, true", html, ok)
	}
	if _, ok := Template(context.Background(), "unknown"); ok {
		t.Fatal("unknown template should not resolve")
	}
}

func TestLazyStyleRegistersOnFirstUse(t *testing.T) {
	css := func(style.Theme) string { return ".lazy{}" }
	for name, use := range map[string]func(*LazyStyle){
		"Register": func(s *LazyStyle) { s.Register() },
		"Entry":    func(s *LazyStyle) { s.Entry() },
		"WrapHTML": func(s *LazyStyle) { s.WrapHTML("<p>x</p>") },
	} {
		t.Run(name, func(t *testing.T) {
			IsolateForTest(t)
			s := &LazyStyle{Name: "lazy", CSS: css, Load: LoadAlways}
			if _, ok := Lookup("lazy"); ok {
				t.Fatal("declaring a lazy style registered it")
			}
			Freeze()
			use(s)
			e, ok := Lookup("lazy")
			if !ok {
				t.Fatal("using a lazy style after Freeze did not register it")
			}
			if e != s.Entry() || e.Load != LoadAlways || e.StyleFn(style.Theme{}) != ".lazy{}" {
				t.Errorf("catalog entry = %+v, want the declared name, stylesheet and load mode", e)
			}
			if got, want := s.WrapHTML("<p>x</p>"), render.HTML(`<p data-cui-comp="lazy">x</p>`); got != want {
				t.Errorf("WrapHTML = %s, want %s", got, want)
			}
		})
	}
}

func TestLazyStyleRegistersOnceForEveryCaller(t *testing.T) {
	IsolateForTest(t)
	s := &LazyStyle{Name: "lazy", CSS: func(style.Theme) string { return "" }}
	handles := make([]*Style, 8)
	var wg sync.WaitGroup
	for i := range handles {
		wg.Go(func() { handles[i] = s.Register() })
	}
	wg.Wait()
	for i, h := range handles {
		if h == nil || h != handles[0] {
			t.Errorf("caller %d got handle %p, the first got %p", i, h, handles[0])
		}
	}
}

func TestRegisterBuiltinsOnceRunsOncePastTheFreeze(t *testing.T) {
	IsolateForTest(t)
	Freeze()
	var once sync.Once
	runs := 0
	for range 2 {
		RegisterBuiltinsOnce(&once, func() {
			runs++
			_ = RegisterBehavior("late-kit", "export {}", Markers("[data-late-kit]"))
		})
	}
	if runs != 1 {
		t.Errorf("ran %d times, want 1", runs)
	}
}

func TestUnlayeredSheetIsServedBareAndCached(t *testing.T) {
	IsolateForTest(t)
	calls := 0
	fn := func(style.Theme) string { calls++; return ".a { color: red; }" }
	bare := RegisterStyle("bare-sheet", fn, WithUnlayeredCSS()).Entry()
	kit := RegisterStyle("kit-sheet", func(style.Theme) string { return ".a { color: red; }" }).Entry()
	mustPanic(t, "StyleFn must be non-nil", func() { RegisterStyle("nil-fn", nil) })
	th := style.DefaultTheme()
	h := style.ThemeHash(th)
	if bare.HasCachedTheme(h) || !bare.IsUnlayered() || kit.IsUnlayered() || strings.Join(names(All()), ",") != "bare-sheet,kit-sheet" {
		t.Fatalf("fresh entries: cached=%v unlayered=%v/%v all=%v", bare.HasCachedTheme(h), bare.IsUnlayered(), kit.IsUnlayered(), names(All()))
	}
	served := bare.ServedCSSFor(th)
	if strings.Contains(served, "@layer") || !strings.Contains(served, "color:") || !strings.Contains(kit.ServedCSSFor(th), "@layer "+kitLayer) {
		t.Errorf("unlayered sheet served %q, layered sheet served %q", served, kit.ServedCSSFor(th))
	}
	if again := bare.ServedCSSFor(th); again != served || calls != 1 || !bare.HasCachedTheme(h) {
		t.Errorf("second serve re-ran the style fn: calls=%d cached=%v", calls, bare.HasCachedTheme(h))
	}
	EvictTheme("")
	if !bare.HasCachedTheme(h) {
		t.Error("EvictTheme with an empty hash dropped a cached theme")
	}
	EvictTheme(h)
	if bare.HasCachedTheme(h) {
		t.Error("EvictTheme left the served sheet cached")
	}
	if bare.CSSFor(th); !bare.HasCachedTheme(h) {
		t.Error("the raw CSS cache does not count as a cached theme")
	}
}

func TestLazyResolversAndPreparers(t *testing.T) {
	IsolateForTest(t)
	prepared := 0
	OnPrepare(nil)
	OnPrepare(func() { prepared++ })
	OnResolveBehavior(nil)
	OnResolveBehavior(func(name string) bool {
		if name != "lazy" {
			return false
		}
		RegisterBehavior("lazy", "x", Markers("[data-lazy]"))
		return true
	})
	if _, ok := LookupBehavior("ghost"); ok || ResolveBehavior("ghost") {
		t.Fatal("an unknown behaviour resolved")
	}
	e, ok := LookupBehavior("lazy")
	if !ok || e.Name != "lazy" || prepared != 1 {
		t.Fatalf("lazy lookup: ok=%v entry=%+v prepared=%d", ok, e, prepared)
	}
}

func TestBehaviorMarkerIndexAndCaches(t *testing.T) {
	IsolateForTest(t)
	good := RegisterBehavior("good", "x", Markers("[data-x]", `[data-y="a&b"]`)).Entry()
	RegisterBehavior("other", "x", Markers(`[data-x="v"]`))
	RegisterStyle("eager", func(style.Theme) string { return ".a{}" }, WithLoad(LoadAlways))
	if got := good.MarkerSubstrings(); !slices.Equal(got, []string{"data-x", `data-y="a&amp;b"`}) {
		t.Fatalf("MarkerSubstrings = %q", got)
	}
	idx := BehaviorMarkerIndex()
	x := idx["data-x"]
	slices.SortFunc(x, func(a, b BehaviorMarkerMatch) int { return strings.Compare(a.Name, b.Name) })
	if want := []BehaviorMarkerMatch{{Sub: "data-x", Name: "good"}, {Sub: `data-x="v"`, Name: "other"}}; !slices.Equal(x, want) ||
		!slices.Equal(idx["data-y"], []BehaviorMarkerMatch{{Sub: `data-y="a&amp;b"`, Name: "good"}}) || len(idx) != 2 {
		t.Fatalf("marker index = %v", idx)
	}
	if again := BehaviorMarkerIndex(); len(again) != 2 || &again["data-y"][0] != &idx["data-y"][0] {
		t.Error("the second BehaviorMarkerIndex call rebuilt the index")
	}
	keys := func(scope string) BehaviorOption {
		return Interactions(Interaction{Event: "keydown", Keys: []string{"k"}, Scope: scope})
	}
	IsolateForTest(t)
	RegisterBehavior("good", "x", Markers("[data-x]"))
	RegisterStyle("eager", func(style.Theme) string { return ".a{}" }, WithLoad(LoadAlways))
	RegisterBehavior("part", "x", Markers("[data-part]"), LazyLoad(LazyIdle, `[data-part-live="a&b"]`), LazyLoad(LazyEager, "[data-part-pick]"))
	RegisterBehavior("whole", "x", LazyLoad(LazyEager), Markers("[data-whole]"))
	RegisterBehavior("keys", "x", Markers("[data-keys]", "[data-keys-eager]"), keys("[data-keys]"), LazyLoad(LazyEager, "[data-keys-eager]"))
	RegisterBehavior("modal", "x", Markers("[data-modal]"), keys("[data-cui-widget]:not([hidden]) [data-modal]"))
	RegisterBehavior("either", "x", Markers("[data-either]"), keys("[data-cui-widget]:not([hidden]) [data-either],[data-either]"))
	var lazy []string
	for _, ms := range LazyIndex() {
		for _, m := range ms {
			lazy = append(lazy, m.Sub+" "+m.Name)
		}
	}
	slices.Sort(lazy)
	if want := []string{"data-either idle", "data-keys idle", "data-keys-eager eager", `data-part-live="a&amp;b" idle`, "data-part-pick eager", "data-whole eager"}; !slices.Equal(lazy, want) {
		t.Errorf("LazyIndex holds %q, want %q", lazy, want)
	}
	first, eager := Behaviors(), EagerNames()
	first[0], eager[0] = nil, "scribbled"
	if second := Behaviors(); len(second) != 6 || second[0] == nil || second[0].Name != "either" {
		t.Errorf("Behaviors handed out its cache: %v", second)
	}
	if got := EagerNames(); !slices.Equal(got, []string{"eager"}) {
		t.Errorf("EagerNames handed out its cache: %v", got)
	}
}
