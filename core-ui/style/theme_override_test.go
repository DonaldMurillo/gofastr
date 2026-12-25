package style

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestRegisterThemeOverrideIdempotent(t *testing.T) {
	th := DefaultTheme()
	th.Colors.Primary = Color{Name: "primary", Value: "#FF0000"}
	a := RegisterThemeOverride(th)
	b := RegisterThemeOverride(th)
	if a.Hash() != b.Hash() {
		t.Errorf("idempotent registration should return same hash; got %s vs %s", a.Hash(), b.Hash())
	}
	if a.Class() != b.Class() {
		t.Errorf("same content must name the same class: %q vs %q", a.Class(), b.Class())
	}
	if !strings.HasPrefix(a.Class(), "cui-theme-") {
		t.Errorf("Class should be cui-theme-<hash>: %q", a.Class())
	}
}

func TestThemeOverrideCSSWrapsInClass(t *testing.T) {
	th := DefaultTheme()
	th.Colors.Primary = Color{Name: "primary", Value: "#FF00FF"}
	ref := RegisterThemeOverride(th)
	css := ThemeOverrideCSS(ref.Hash(), th)
	if !strings.Contains(css, ".cui-theme-"+ref.Hash()+" {") {
		t.Errorf("CSS should open with class selector: %q", css)
	}
	if !strings.Contains(css, "--color-primary: #FF00FF;") {
		t.Errorf("override should include changed token: %q", css)
	}
}

// The class also works on <html> itself (ui.ThemePicker puts it there):
// each block names a :root compound beside the descendant selector, so
// the root match outranks the canonical :root[data-color-scheme="dark"]
// block instead of tying with it, and the dark blocks match a document
// whose own element carries the class.
func TestThemeOverrideCSSMatchesRootElement(t *testing.T) {
	th := DefaultTheme()
	th.Colors.Primary = Color{Name: "primary", Value: "#00AA00"}
	th.DarkColors = map[string]string{"primary": "#AAFFAA"}
	ref := RegisterThemeOverride(th)
	css := ThemeOverrideCSS(ref.Hash(), th)
	c := ".cui-theme-" + ref.Hash()
	for _, want := range []string{
		":root" + c + ",\n" + c + " {\n",
		"\n[data-color-scheme=\"dark\"]:root" + c + ",\n[data-color-scheme=\"dark\"] " + c + " {\n",
		"  :root" + c + ":not([data-color-scheme=\"light\"]),\n  :root:not([data-color-scheme=\"light\"]) " + c + " {\n",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("override CSS lacks the selector group %q:\n%s", want, css)
		}
	}
}

// Registering must not hash: the documented package-level pattern
// (`var Dark = style.RegisterThemeOverride(...)` in a library package
// that does not import framework/ui) runs during init, before the
// component-options compiler is registered, and a hash computed there
// would freeze the hook with none registered — framework/ui's later
// init would panic. Hashing happens on first use instead, and never
// reaches the compiler at all: only emitting CSS latches the freeze.
func TestRegisterThemeOverrideDoesNotHash(t *testing.T) {
	resetComponentOptionsForTest()
	t.Cleanup(resetComponentOptionsForTest)

	th := themeWithComponents(map[string]string{"density": "compact"})
	th.DarkColors = map[string]string{"background": "#0a0a0a"}
	ref := RegisterThemeOverride(th)
	if componentOptionsFrozenForTest() {
		t.Fatal("registering an override froze the compiler hook: the package-level registration pattern must not hash during init")
	}

	// The late registration the pattern needs to survive: this is
	// framework/ui's init running after the library package's.
	RegisterComponentOptionsCompiler(echoCompiler, testOptionDefaults)

	class := ref.Class()
	if !strings.HasPrefix(class, "cui-theme-") {
		t.Errorf("Class() = %q, want cui-theme-<hash>", class)
	}
	// Hashing is compiler-independent (the flat options join the
	// token CSS), so even the first use of the handle leaves the hook
	// open; only emitting CSS with compiled options freezes it.
	if componentOptionsFrozenForTest() {
		t.Error("Class() froze the compiler hook: hashing must not touch the compiler, or a hash during init would freeze it")
	}
	// The handle's hash still addresses the stored theme: the scope CSS
	// is servable under it, options compiled, and that emission is
	// what freezes the hook.
	css := ThemeOverrideCSS(ref.Hash(), AllThemeOverrides()[ref.Hash()])
	if !strings.Contains(css, "--fui-test-density: compact;") {
		t.Errorf("compiled options missing from the scope block under the handle's hash:\n%s", css)
	}
	if !componentOptionsFrozenForTest() {
		t.Error("emitting the scope CSS with compiled options must freeze the compiler hook")
	}
}

func TestAllThemeOverridesCSSDeterministic(t *testing.T) {
	// Register two overrides; output must be byte-stable across calls.
	th1 := DefaultTheme()
	th1.Colors.Primary = Color{Name: "primary", Value: "#AAAAAA"}
	_ = RegisterThemeOverride(th1)
	th2 := DefaultTheme()
	th2.Colors.Primary = Color{Name: "primary", Value: "#BBBBBB"}
	_ = RegisterThemeOverride(th2)
	// Another hash, the same declarations: only the class tells them apart.
	same := th2.Clone()
	same.Components = map[string]string{"density": "compact"}
	_ = RegisterThemeOverride(same)
	first := AllThemeOverridesCSS()
	for i := range 20 {
		if got := AllThemeOverridesCSS(); got != first {
			t.Fatalf("non-deterministic at iter %d", i)
		}
	}
}

// gzip finds a repeat only within 32 KB, so copies must stand close and in one order.
func TestThemeOverridesLineUpForGzip(t *testing.T) {
	var pairs [][2]ThemeRef
	for i := range 8 {
		th := DefaultTheme()
		th.Colors.Accent.Value = fmt.Sprintf("#12%02d56", i)
		th.DarkColors = map[string]string{"border": "#111111", "border-strong": "#222222", "text": "#eeeeee"}
		twin := th.Clone()
		twin.DarkColors["text"] = "#dddddd"
		pairs = append(pairs, [2]ThemeRef{RegisterThemeOverride(th), RegisterThemeOverride(twin)})
	}
	css := AllThemeOverridesCSS()
	place := map[string]int{}
	for i, m := range regexp.MustCompile(`(?m)^:root\.(cui-theme-[0-9a-f]+),$`).FindAllStringSubmatch(css, -1) {
		place[m[1]] = i
	}
	for i, p := range pairs {
		if a, b := place[p[0].Class()], place[p[1].Class()]; a-b != 1 && b-a != 1 {
			t.Errorf("themes %d, alike but for one dark colour, stand at %d and %d", i, a, b)
		}
	}
	base, rest, _ := strings.Cut(ThemeOverrideCSS("x", AllThemeOverrides()[pairs[0][0].Hash()]), "}")
	_, light, _ := strings.Cut(rest, "@scope")
	order := func(block string) []string {
		return regexp.MustCompile(`--color-(?:border|border-strong|text):`).FindAllString(block, -1)
	}
	if b, l := order(base), order(light); len(b) != 3 || !slices.Equal(b, l) {
		t.Errorf("the nearest-light block orders its tokens %v, the base block %v", l, b)
	}
}

// A zero ThemeRef is a mistake with a reason, not a nil dereference.
func TestZeroThemeRefPanicsWithAReason(t *testing.T) {
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("Class() on a zero ThemeRef returned instead of panicking")
		}
		if msg, _ := r.(string); !strings.Contains(msg, "RegisterThemeOverride") {
			t.Fatalf("the panic does not say where a handle comes from: %v", r)
		}
	}()
	_ = ThemeRef{}.Class()
}
