package ui

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
)

func TestCopyButtonBasic(t *testing.T) {
	t.Parallel()
	out := string(CopyButton(CopyButtonConfig{Target: "#code-1"}))
	wants := []string{
		`data-hui-copy-target="code-1"`,
		`data-hui-copy-sentence="Copied"`,
		`type="button"`,
		`class="fui-copy-btn__label"`,
		`>Copy<`,
		`class="fui-copy-btn__copied"`,
		`aria-hidden="true"`,
		`role="status"`,
		`aria-live="polite"`,
		`data-hui-copy-status=""`,
	}
	for _, w := range wants {
		if !strings.Contains(out, w) {
			t.Errorf("CopyButton missing %q\nout: %s", w, out)
		}
	}
}

func TestCopyButtonTile(t *testing.T) {
	t.Parallel()
	out := string(CopyButton(CopyButtonConfig{Target: "icon-name-search", Label: "search", Icon: "search", Tile: true, AriaLabel: "Copy search icon name"}))
	for _, want := range []string{`fui-copy-btn-wrap--tile`, `fui-copy-btn--tile`, `width="24"`, `title="search"`, `aria-label="Copy search icon name"`, `data-hui-copy-target="icon-name-search"`, `role="status"`} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s in tile: %s", want, out)
		}
	}
	for _, cfg := range []CopyButtonConfig{
		{Target: "x", Tile: true, IconOnly: true},
		{Target: "x", Tile: true, Inline: true},
		{Target: "x", Tile: true, Ghost: true},
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Error("Tile accepted an incompatible layout")
				}
			}()
			CopyButton(cfg)
		}()
	}
}

func TestCopyButtonPanicsWithoutTarget(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Error("expected panic on missing Target")
		}
	}()
	CopyButton(CopyButtonConfig{})
}

func TestCopyButtonCustomLabels(t *testing.T) {
	t.Parallel()
	out := string(CopyButton(CopyButtonConfig{
		Target:       "#tok",
		Label:        "Copy token",
		CopiedLabel:  "Token copied",
		AnnounceText: "Token copied to clipboard",
	}))
	if !strings.Contains(out, ">Copy token<") {
		t.Errorf("expected custom Label, got: %s", out)
	}
	if !strings.Contains(out, ">Token copied<") {
		t.Errorf("expected custom CopiedLabel, got: %s", out)
	}
	if !strings.Contains(out, `data-hui-copy-sentence="Token copied to clipboard"`) {
		t.Errorf("expected custom AnnounceText, got: %s", out)
	}
}

func TestCopyButtonIconOnly(t *testing.T) {
	t.Parallel()
	out := string(CopyButton(CopyButtonConfig{
		Target:   "#code",
		IconOnly: true,
	}))
	if !strings.Contains(out, `aria-label="Copy to clipboard"`) {
		t.Errorf("icon-only must have default aria-label, got: %s", out)
	}
	// Whole tokens, both spellings: the negative refuses the label
	// span whichever vocabulary emitted it without a substring match
	// (fui- contains ui-).
	if classTokenPresent(out, "fui-copy-btn__label") || classTokenPresent(out, "ui-copy-btn__label") {
		t.Errorf("icon-only must not render visible label span, got: %s", out)
	}
	if !strings.Contains(out, "fui-copy-btn--icon") {
		t.Errorf("expected icon modifier class, got: %s", out)
	}
}

// wantCopyModifier checks that cfg, an icon-only button with one
// modifier set, draws class, the plain icon-only button does not, and the
// sheet's rule for class starts with rule.
func wantCopyModifier(t *testing.T, cfg CopyButtonConfig, class, rule string) {
	t.Helper()
	if out := string(CopyButton(cfg)); !classTokenPresent(out, class) {
		t.Errorf("the modifier lacks %s: %s", class, out)
	}
	if out := string(CopyButton(CopyButtonConfig{Target: "x", IconOnly: true})); classTokenPresent(out, class) {
		t.Errorf("the default draws %s: %s", class, out)
	}
	if !strings.Contains(copyButtonCSS(style.Theme{}), "."+class+" {\n"+rule) {
		t.Errorf("the %s rule does not start with %q", class, rule)
	}
}

// Inline adds its class, and its rule sets the knobs on the button
// itself with the 24px floor.
func TestCopyButtonInline(t *testing.T) {
	t.Parallel()
	wantCopyModifier(t, CopyButtonConfig{Target: "x", IconOnly: true, Inline: true}, "fui-copy-btn--inline",
		"  --ui-copy-btn-size: 1.5rem;")
}

// Ghost adds its class, and its rule drops the outline and the
// touch-target floor a small icon Button also drops.
func TestCopyButtonGhost(t *testing.T) {
	t.Parallel()
	wantCopyModifier(t, CopyButtonConfig{Target: "x", IconOnly: true, Ghost: true}, "fui-copy-btn--ghost",
		"  --ui-copy-btn-size: auto;\n  --ui-copy-btn-border: transparent;")
}

func TestCopyButtonAriaLabelOverride(t *testing.T) {
	t.Parallel()
	out := string(CopyButton(CopyButtonConfig{
		Target:    "#x",
		IconOnly:  true,
		AriaLabel: "Copy API key",
	}))
	if !strings.Contains(out, `aria-label="Copy API key"`) {
		t.Errorf("expected custom AriaLabel, got: %s", out)
	}
}

func TestCopyButtonExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := CopyButton(CopyButtonConfig{
		Target:     "#code",
		ExtraAttrs: map[string]string{"data-test": "hook"},
	})
	wantRootHook(t, string(h), "wrapper root")
}

func TestCopyButtonTargetRefusesSelector(t *testing.T) {
	t.Parallel()
	for _, target := range []string{
		"#code .line", ".code", "pre > code", "[data-x]", "code:first-child", "div#code",
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("Target %q: expected a panic, got a render", target)
				}
			}()
			CopyButton(CopyButtonConfig{Target: target})
		}()
	}
}

func TestCopyButtonIDOnButtonOnly(t *testing.T) {
	t.Parallel()
	out := string(CopyButton(CopyButtonConfig{Target: "code", ID: "x"}))
	if n := strings.Count(out, `id="x"`); n != 1 {
		t.Fatalf("id=\"x\" appears %d times, want once on the button:\n%s", n, out)
	}
	btn := out[strings.Index(out, "<button"):]
	btn = btn[:strings.Index(btn, ">")+1]
	if !strings.Contains(btn, `id="x"`) {
		t.Errorf(`id="x" is not on the button: %s`, btn)
	}
	if out := string(CopyButton(CopyButtonConfig{Target: "code"})); strings.Contains(out, ` id=`) {
		t.Errorf("no ID set, yet an id attribute rendered:\n%s", out)
	}
}

func TestCopyButtonTargetAcceptsID(t *testing.T) {
	t.Parallel()
	for _, target := range []string{"code-1", "#code-1"} {
		out := string(CopyButton(CopyButtonConfig{Target: target}))
		if !strings.Contains(out, `data-hui-copy-target="code-1"`) {
			t.Errorf("Target %q: want data-hui-copy-target=\"code-1\"\nout: %s", target, out)
		}
	}
}

// A labelled button carries the failed label the module's failed state
// shows, and its sheet draws that state in the danger colour, so a
// refused clipboard is seen as well as announced.
func TestCopyButtonShowsAFailure(t *testing.T) {
	t.Parallel()
	h := string(CopyButton(CopyButtonConfig{Target: "code"}))
	if !strings.Contains(h, `class="fui-copy-btn__failed"`) || !strings.Contains(h, ">Not copied<") {
		t.Errorf("no failed label in:\n%s", h)
	}
	css := copyButtonCSS(style.Theme{})
	for _, want := range []string{
		`[data-hui-copy-state="failed"] .fui-copy-btn { background: color-mix(in oklab, var(--color-danger`,
		`[data-hui-copy-state] .fui-copy-btn .fui-copy-btn__label { opacity: 0; }`,
		`[data-hui-copy-state="failed"] .fui-copy-btn .fui-copy-btn__failed { display: inline;`,
		`.fui-copy-btn--tile :is(.fui-copy-btn__label, .fui-copy-btn__copied, .fui-copy-btn__failed)`,
	} {
		if !strings.Contains(css, want) {
			t.Errorf("copy sheet missing %q", want)
		}
	}
}

// The copied and failed words are aria-hidden, so the label must stay in
// the accessible name while they show: hidden from sight, never with
// display none, which would leave the button unnamed.
func TestCopyButtonKeepsItsNameWhileAStateShows(t *testing.T) {
	t.Parallel()
	css := copyButtonCSS(style.Theme{})
	for _, bad := range []string{
		`[data-hui-copy-state="done"] .fui-copy-btn .fui-copy-btn__label { display: none; }`,
		`[data-hui-copy-state="failed"] .fui-copy-btn .fui-copy-btn__label { display: none; }`,
	} {
		if strings.Contains(css, bad) {
			t.Errorf("the copy sheet hides the label from the accessible name: %s", bad)
		}
	}
	h := string(CopyButton(CopyButtonConfig{Target: "code"}))
	if strings.Contains(h, `class="fui-copy-btn__label" aria-hidden`) || strings.Contains(h, `aria-hidden="true" class="fui-copy-btn__label"`) {
		t.Errorf("the label is aria-hidden:\n%s", h)
	}
}
