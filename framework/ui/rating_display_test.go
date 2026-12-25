package ui

import (
	"math"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
)

// A testimonial's five stars were a disabled RatingInput: a radio group
// a screen reader announces as a form control, dimmed to 60% and spaced
// on 44px tap targets. Rating is the read-only picture of a score.
func TestRatingIsAnImageNotARadioGroup(t *testing.T) {
	t.Parallel()
	out := string(Rating(RatingDisplayConfig{Value: 4}))
	for _, want := range []string{`role="img"`, `aria-label="4 out of 5"`, `data-cui-comp="ui-rating-display"`} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s in:\n%s", want, out)
		}
	}
	for _, bad := range []string{"<input", "radiogroup", "<fieldset"} {
		if strings.Contains(out, bad) {
			t.Errorf("display rating carries %s:\n%s", bad, out)
		}
	}
	if got := strings.Count(out, "fui-rating-display__glyph"); got != 5 {
		t.Errorf("glyphs = %d, want 5", got)
	}
	if got := strings.Count(out, "is-on"); got != 4 {
		t.Errorf("filled glyphs = %d, want 4", got)
	}
}

func TestRatingLabelAndMax(t *testing.T) {
	t.Parallel()
	out := string(Rating(RatingDisplayConfig{Value: 2, Max: 3, Label: "Two of three hearts", Shape: RatingShapeHeart}))
	if !strings.Contains(out, `aria-label="Two of three hearts"`) {
		t.Errorf("label not applied:\n%s", out)
	}
	if got := strings.Count(out, "fui-rating-display__glyph"); got != 3 {
		t.Errorf("glyphs = %d, want 3", got)
	}
	if !strings.Contains(out, "fui-rating--heart") {
		t.Errorf("heart shape lost its colour modifier:\n%s", out)
	}
}

func TestRatingRejectsOutOfRange(t *testing.T) {
	t.Parallel()
	for _, v := range []float64{-1, -0.1, 5.1, 6, math.NaN(), math.Inf(1)} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("Value %v did not panic", v)
				}
			}()
			Rating(RatingDisplayConfig{Value: v})
		}()
	}
}

func TestRatingFractionalPartialFill(t *testing.T) {
	t.Parallel()
	out := string(Rating(RatingDisplayConfig{Value: 4.8}))
	for _, want := range []string{
		`aria-label="4.8 out of 5"`,
		`data-value="4.8"`,
		`is-partial`,
		`x="0" y="0" width="19.2" height="24" viewBox="0 0 19.2 24" class="fui-rating-display__fill fui-rating-display__fill--ltr"`,
		`x="4.8" y="0" width="19.2" height="24" viewBox="4.8 0 19.2 24" class="fui-rating-display__fill fui-rating-display__fill--rtl"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("4.8 rating missing %q:\n%s", want, out)
		}
	}
	if got := strings.Count(out, "is-on"); got != 4 {
		t.Errorf("4.8 full glyphs = %d, want 4", got)
	}
	if got := strings.Count(out, "is-partial"); got != 1 {
		t.Errorf("4.8 partial glyphs = %d, want 1", got)
	}

	low := string(Rating(RatingDisplayConfig{Value: 3.3}))
	if !strings.Contains(low, `width="7.2" height="24" viewBox="0 0 7.2 24"`) {
		t.Errorf("3.3 rating missing 30%% clip (7.2/24):\n%s", low)
	}
	if got := strings.Count(low, "is-on"); got != 3 {
		t.Errorf("3.3 full glyphs = %d, want 3", got)
	}
}

func TestRatingCustomIconPartialFill(t *testing.T) {
	t.Parallel()
	icon := render.HTML(`<svg viewBox="0 0 24 24" fill="currentColor"><polygon points="12,2 22,22 2,22"/></svg>`)
	out := string(Rating(RatingDisplayConfig{Value: 2.3, Icon: icon}))
	for _, want := range []string{
		`is-partial is-custom`,
		`class="fui-rating-display__overlay"`,
		`data-fill="30"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("custom icon partial rating missing %q:\n%s", want, out)
		}
	}
}

func TestRatingCustomIconRejectsIDs(t *testing.T) {
	t.Parallel()
	for _, bad := range []render.HTML{
		`<svg viewBox="0 0 24 24"><defs><linearGradient id="g"/></defs></svg>`,
		`<svg viewBox="0 0 24 24"><defs><linearGradient x1="0"id="g"/></defs></svg>`,
		`<svg viewBox="0 0 24 24"><title/><defs><linearGradient id="g"/></defs></svg>`,
		`<svg viewBox="0 0 24 24"><style/><defs><linearGradient id="g"/></defs></svg>`,
		`<svg viewBox="0 0 24 24"><title ID = 't'>star</title></svg>`,
	} {
		assertPanics(t, "Rating "+string(bad), func() { Rating(RatingDisplayConfig{Value: 3.5, Icon: bad}) })
		assertPanics(t, "RatingInput "+string(bad), func() { RatingInput(RatingConfig{Name: "r", Label: "Rate", Icon: bad}) })
		assertPanics(t, "headless.Rating "+string(bad), func() { headless.Rating(headless.RatingProps{Name: "r", Label: "Rate", Icon: bad}, nil) })
	}
	// data-id, width, attribute values, and text nodes must not false-positive.
	for _, ok := range []render.HTML{
		`<svg width="24" data-id="x" viewBox="0 0 24 24"><circle cx="12" cy="12" r="10"/></svg>`,
		`<svg aria-label="Grid id=4" viewBox="0 0 24 24"><desc>user id = 3</desc><circle cx="12" cy="12" r="10"/></svg>`,
	} {
		_ = Rating(RatingDisplayConfig{Value: 3.5, Icon: ok})
		_ = RatingInput(RatingConfig{Name: "r", Label: "Rate", Icon: ok})
		_ = headless.Rating(headless.RatingProps{Name: "r", Label: "Rate", Icon: ok}, nil)
	}
}

// The display sizes to its glyphs: nothing in its sheet reaches for the
// touch-target floor that spaces the input's stars 44px apart.
func TestRatingSheetHasNoTapTargets(t *testing.T) {
	t.Parallel()
	css := ratingDisplayStyle.Entry().CSSFor(theme.Default())
	if strings.Contains(css, "touch-target") {
		t.Errorf("display sheet sizes glyphs on the tap-target floor:\n%s", css)
	}
	if !strings.Contains(css, "--ui-rating-color") {
		t.Errorf("display sheet does not read the shared --ui-rating-color knob:\n%s", css)
	}
}

func TestRatingRTLClipsWithoutMirroringGlyphs(t *testing.T) {
	t.Parallel()
	css := ratingDisplayStyle.Entry().CSSFor(theme.Default())
	if strings.Contains(css, "scaleX(-1)") {
		t.Errorf("RTL partial fill must clip from the right instead of mirroring asymmetric glyphs:\n%s", css)
	}
	for _, want := range []string{
		`:dir(rtl) .fui-rating-display__fill--ltr`,
		`:dir(rtl) .fui-rating-display__fill--rtl`,
	} {
		if !strings.Contains(css, want) {
			t.Errorf("RTL partial fill sheet missing %q:\n%s", want, css)
		}
	}
	thumb := string(Rating(RatingDisplayConfig{Value: 3.5, Shape: RatingShapeThumb}))
	if !strings.Contains(thumb, `x="12" y="0" width="12" height="24" viewBox="12 0 12 24" class="fui-rating-display__fill fui-rating-display__fill--rtl"`) {
		t.Errorf("3.5 thumb rating missing right-aligned RTL clip:\n%s", thumb)
	}
}
