package ui

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/store"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
)

func TestStatusPillRendersLabelAndMarker(t *testing.T) {
	t.Parallel()
	h := StatusPill(StatusPillConfig{Label: "Get started · v0.0.4"})
	for _, want := range []string{
		`data-cui-comp="ui-status-pill"`,
		"Get started · v0.0.4",
	} {
		if !strings.Contains(string(h), want) {
			t.Errorf("StatusPill missing %q\n%s", want, h)
		}
	}
}

func TestStatusPillDotOptIn(t *testing.T) {
	t.Parallel()
	with := string(StatusPill(StatusPillConfig{Label: "x", Dot: true}))
	if !strings.Contains(with, "fui-status-pill__dot") {
		t.Errorf("Dot:true should emit the dot span:\n%s", with)
	}
	without := string(StatusPill(StatusPillConfig{Label: "x"}))
	if strings.Contains(without, "fui-status-pill__dot") {
		t.Errorf("Dot defaults off; should not emit dot span:\n%s", without)
	}
}

func TestStatusPillAccentToneModifier(t *testing.T) {
	t.Parallel()
	h := string(StatusPill(StatusPillConfig{Label: "x", Tone: StatusPillAccent}))
	if !strings.Contains(h, "fui-status-pill--accent") {
		t.Errorf("accent tone should emit modifier class:\n%s", h)
	}
	neutral := string(StatusPill(StatusPillConfig{Label: "x"}))
	if strings.Contains(neutral, "fui-status-pill--accent") {
		t.Errorf("neutral (default) tone should not emit accent modifier:\n%s", neutral)
	}
}

func TestStatusPillRequiresLabel(t *testing.T) {
	t.Parallel()
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("StatusPill with neither Label nor Slice should panic")
		}
	}()
	StatusPill(StatusPillConfig{})
}

func TestStatusPillRejectsUnknownTone(t *testing.T) {
	t.Parallel()
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("StatusPill with unknown Tone should panic")
		}
	}()
	StatusPill(StatusPillConfig{Label: "x", Tone: "glow"})
}

func TestStatusPillExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := StatusPill(StatusPillConfig{Label: "v0.1.0", ExtraAttrs: map[string]string{"data-test": "hook"}})
	wantRootHook(t, string(h), "StatusPill root")
}

// A pill hidden by script (el.hidden = true, the pattern a page uses
// to show one of a pair) must actually disappear: the component's
// author-origin display rule outranks the UA's [hidden] rule, so the
// stylesheet has to restate it.
func TestStatusPillHonorsHidden(t *testing.T) {
	t.Parallel()
	css := statusPillCSS(style.Theme{})
	// The plain hidden state is display: none; hidden="until-found"
	// stays out of the rule so the UA's revealable state survives.
	if !strings.Contains(css, `[data-cui-comp="ui-status-pill"][hidden]:not([hidden="until-found"]) {
  display: none;
}`) {
		t.Fatalf("status pill CSS has no [hidden] rule that spares until-found:\n%s", css)
	}
}

// The pill's and the fact box's custom properties are host knobs, not
// class names: the site overrides the pill's accent border by name,
// and a rename detaches it (the captures caught it once).
func TestStatusPillAndFactBoxKeepTheirHostKnobs(t *testing.T) {
	t.Parallel()
	pill := statusPillCSS(style.Theme{})
	if !strings.Contains(pill, "var(--ui-status-pill-accent-border,") {
		t.Errorf("the pill's accent border knob was renamed:\n%s", pill)
	}
	box := factBoxCSS(style.Theme{})
	for _, knob := range []string{"var(--ui-fact-box-value-size,", "var(--ui-fact-box-value-color,"} {
		if !strings.Contains(box, knob) {
			t.Errorf("the fact box lost %s:\n%s", knob, box)
		}
	}
}

var (
	statusPillStore    = store.New("statuspilltest")
	statusPillState    = statusPillStore.String("state", "Idle")
	statusPillDerived  = store.Computed[string](statusPillStore, "derived", "statuspilltest.derived", "statuspilltest.state")
	statusPillBoundRe  = regexp.MustCompile(`<span class="fui-status-pill__label"[^>]*>([^<]*)</span>`)
	statusPillSignalRe = regexp.MustCompile(`data-cui-signal="([^"]*)"`)
)

// A pill given a Slice binds a label span of its own to the signal and
// paints the request's value, so the dot beside it survives the
// runtime's text update and the first paint matches the seed.
func TestStatusPillSliceBindsTheLabel(t *testing.T) {
	t.Parallel()
	ctx := store.WithValues(context.Background())
	statusPillState.Seed(ctx, "Degraded")
	h := string(StatusPill(StatusPillConfig{Slice: statusPillState, Ctx: ctx, Dot: true, Tone: StatusPillAccent}))
	m := statusPillBoundRe.FindStringSubmatch(h)
	if m == nil {
		t.Fatalf("no label span in a bound pill:\n%s", h)
	}
	if m[1] != "Degraded" {
		t.Errorf("bound label paints %q, want the request's Degraded:\n%s", m[1], h)
	}
	if !strings.Contains(m[0], `data-cui-signal="statuspilltest.state"`) {
		t.Errorf("label span does not carry the signal binding:\n%s", m[0])
	}
	sigs := statusPillSignalRe.FindAllStringSubmatch(h, -1)
	if len(sigs) != 1 {
		t.Errorf("bound pill carries %d signal bindings, want exactly the label's:\n%s", len(sigs), h)
	}
	if !strings.Contains(h, `data-cui-comp="ui-status-pill"`) || !strings.Contains(h, "fui-status-pill--accent") {
		t.Errorf("bound pill lost its marker or tone class:\n%s", h)
	}
	dot := strings.Index(h, "fui-status-pill__dot")
	if dot < 0 || dot > strings.Index(h, "fui-status-pill__label") {
		t.Errorf("the dot must render before the bound label, outside it:\n%s", h)
	}
}

// A computed slice keeps its reducer wiring on the bound label, and a
// bound pill needs no Label: the slice's value is the text.
func TestStatusPillComputedSliceKeepsItsReducer(t *testing.T) {
	t.Parallel()
	ctx := store.WithValues(context.Background())
	statusPillDerived.Seed(ctx, "All clear")
	h := string(StatusPill(StatusPillConfig{Slice: statusPillDerived, Ctx: ctx, Label: "ignored"}))
	for _, want := range []string{
		`data-cui-signal="statuspilltest.derived"`,
		`data-cui-computed="statuspilltest.derived"`,
		`data-cui-computed-deps="statuspilltest.state"`,
		">All clear</span>",
	} {
		if !strings.Contains(h, want) {
			t.Errorf("computed pill missing %q:\n%s", want, h)
		}
	}
	if strings.Contains(h, "ignored") {
		t.Errorf("Slice wins over Label, but the Label text rendered:\n%s", h)
	}
}

// ExtraAttrs still cannot reach the signal wiring on a bound pill, so
// a caller's data-cui-signal never rebinds the root.
func TestStatusPillSliceRefusesExtraAttrWiring(t *testing.T) {
	t.Parallel()
	h := string(StatusPill(StatusPillConfig{
		Slice:      statusPillState,
		ExtraAttrs: html.Attrs{"data-cui-signal": "other", "aria-live": "polite"},
	}))
	if strings.Contains(h, `data-cui-signal="other"`) {
		t.Errorf("ExtraAttrs set a signal binding:\n%s", h)
	}
	if !strings.Contains(h, `aria-live="polite"`) {
		t.Errorf("ExtraAttrs dropped aria-live:\n%s", h)
	}
	if m := statusPillBoundRe.FindStringSubmatch(h); m == nil || m[1] != "Idle" {
		t.Errorf("a pill with no request seed paints %v, want the default Idle:\n%s", m, h)
	}
}
