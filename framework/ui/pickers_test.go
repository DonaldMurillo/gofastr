package ui

import (
	"context"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
)

var testFieldControl = headless.FieldControl{ID: "f1", DescribedBy: "f1-error f1-hint", Invalid: true, Required: true}

func TestColorFieldTextInputHoldsTheRawValue(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"#4F46E5", "transparent", "var(--brand)", "rgb(1 2 3 / 50%)"} {
		out := string(ColorField(ColorFieldConfig{Name: "brand", Value: raw, SwatchLabel: "brand colour"}))
		mustContainS(t, out, `value="`+raw+`"`)
		hex := out[strings.Index(out, `data-hui-affix-input`):]
		mustContainS(t, hex[:strings.Index(hex, ">")], `value="`+raw+`"`)
		pickable := strings.HasPrefix(raw, "#") && (len(raw) == 4 || len(raw) == 7)
		if pickable && strings.Contains(out, `data-invalid`) {
			t.Errorf("pickable Value %q must not mark the shell data-invalid:\n%s", raw, out)
		} else if !pickable && !strings.Contains(out, `data-invalid`) {
			t.Errorf("unpickable Value %q must mark the shell data-invalid:\n%s", raw, out)
		}
	}
}

func TestColorFieldSwatchAndTextAreSeparateValues(t *testing.T) {
	t.Parallel()
	out := string(ColorField(ColorFieldConfig{Name: "brand", Value: "var(--brand)", SwatchLabel: "brand colour"}))
	mustContainS(t, out, `value="#000000"`)
	mustCount(t, out, `value="var(--brand)"`, 1)
}

func TestColorFieldRequiresName(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { _ = ColorField(ColorFieldConfig{Value: "#fff", SwatchLabel: "x"}) })
}

func TestColorFieldRequiresAnAccessibleSwatchName(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { _ = ColorField(ColorFieldConfig{Name: "n", Value: "#fff"}) })
}

func TestColorFieldNamesBothInputs(t *testing.T) {
	t.Parallel()
	out := string(ColorField(ColorFieldConfig{Name: "accent", Value: "#fff", SwatchLabel: "Brand colour"}))
	mustContainS(t, out, `aria-label="Pick accent"`, `aria-label="Brand colour"`)

	out = string(ColorField(ColorFieldConfig{Name: "accent", Value: "#fff", SwatchLabel: "swatch", TextLabel: "hex value"}))
	mustContainS(t, out, `aria-label="hex value"`)
}

func TestColorFieldDoesNotOverrideACallerSuppliedName(t *testing.T) {
	t.Parallel()
	out := string(ColorField(ColorFieldConfig{Name: "accent", Value: "#fff", SwatchLabel: "swatch", TextLabel: "ignored", TextAttrs: map[string]string{"aria-labelledby": "my-label"}}))
	mustContainS(t, out, `aria-labelledby="my-label"`)
	mustNotContainS(t, out, `aria-label="ignored"`)
}

func TestColorFieldPassesAttrsToBothInputs(t *testing.T) {
	t.Parallel()
	out := string(ColorField(ColorFieldConfig{
		Name: "accent", Value: "#fff", SwatchLabel: "x",
		SwatchAttrs: map[string]string{"data-token": "color-primary", "data-type": "color-swatch"},
		TextAttrs:   map[string]string{"data-token": "color-primary", "data-type": "color"},
	}))
	swatch := out[strings.Index(out, `data-hui-affix-swatch`):]
	swatch = swatch[:strings.Index(swatch, ">")]
	if !strings.Contains(swatch, `data-token="color-primary"`) || !strings.Contains(swatch, `data-type="color-swatch"`) { // not-a-secret: a selector for the editor's colour-primary row; data-token is the theme TOKEN NAME, not a credential
		t.Errorf("swatch attrs lost:\n%s", swatch)
	}
	hex := out[strings.Index(out, `data-hui-affix-input`):]
	hex = hex[:strings.Index(hex, ">")]
	if !strings.Contains(hex, `data-token="color-primary"`) || !strings.Contains(hex, `data-type="color"`) { // not-a-secret: a selector for the editor's colour-primary row; data-token is the theme TOKEN NAME, not a credential
		t.Errorf("text attrs lost:\n%s", hex)
	}
}

func TestColorFieldShipsTheHeadlessHooks(t *testing.T) {
	t.Parallel()
	out := string(ColorField(ColorFieldConfig{Name: "accent", Value: "#4F46E5", SwatchLabel: "x"}))
	mustContainS(t, out, `data-hui-affix`, `data-hui-color`, `data-hui-affix-swatch`, `data-hui-affix-input`, `tabindex="-1"`)
	swatch := out[strings.Index(out, `data-hui-affix-swatch`):]
	swatch = swatch[:strings.Index(swatch, ">")]
	mustContainS(t, swatch, `tabindex="-1"`)
}

func TestColorFieldCarriesTheFieldsWiring(t *testing.T) {
	t.Parallel()
	out := string(ColorField(ColorFieldConfig{Name: "accent", Value: "#fff", TextID: "ignored", SwatchLabel: "x", Field: testFieldControl}))
	idx := strings.Index(out, `data-hui-affix-input`)
	start := strings.LastIndex(out[:idx], "<")
	hex := out[start : idx+strings.Index(out[idx:], ">")+1]
	mustContainS(t, hex, `id="f1"`, `aria-describedby="f1-error f1-hint"`, `aria-invalid="true"`, " required")
	mustNotContainS(t, out[:start], " required")
}

func TestColorFieldStandaloneRequired(t *testing.T) {
	t.Parallel()
	for _, required := range []bool{false, true} {
		out := string(ColorField(ColorFieldConfig{Name: "accent", SwatchLabel: "Accent", Required: required}))
		_, afterHook, _ := strings.Cut(out, "data-hui-affix-input")
		attrs, _, _ := strings.Cut(afterHook, ">")
		mustEq(t, strings.Contains(attrs, " required"), required)
	}
}

func TestColorFieldLaysOutAsARow(t *testing.T) {
	t.Parallel()
	css := colorFieldCSS(style.Theme{})
	root := sectionOf(t, css, ".fui-color {")
	mustContainS(t, root, "display: flex")
	if _, ok := hasBorderRule(css, ".fui-color__text {", "min-inline-size: 0"); !ok {
		t.Fatalf("the text input keeps its intrinsic width and will overflow the rail:\n%s", css)
	}
}

func TestColorFieldExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := ColorField(ColorFieldConfig{Name: "n", SwatchLabel: "Colour", ExtraAttrs: map[string]string{"data-test": "hook"}})
	wantRootHook(t, string(h), "root")
}

func TestColorFieldDisabled(t *testing.T) {
	t.Parallel()
	out := string(ColorField(ColorFieldConfig{Name: "brand", Value: "#2563EB", SwatchLabel: "Brand color", Disabled: true}))
	if strings.Count(out, `disabled=""`) != 2 {
		t.Fatalf("expected both swatch and hex input to be disabled:\n%s", out)
	}
}

func TestColorPickerRequiresName(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { ColorPicker(ColorPickerConfig{Label: "x"}) })
}

func TestColorPickerRequiresLabel(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { ColorPicker(ColorPickerConfig{Name: "x"}) })
}

func TestColorPickerEmitsColorInput(t *testing.T) {
	t.Parallel()
	mustContain(t, ColorPicker(ColorPickerConfig{Name: "c", Label: "Color", Value: "#FF0000"}), `type="color"`, `value="#FF0000"`)
}

func TestColorPickerLabelAssociatedWithInput(t *testing.T) {
	t.Parallel()
	mustContain(t, ColorPicker(ColorPickerConfig{Name: "brand", Label: "Brand"}), `for="brand"`, `id="brand"`)
}

func TestColorPickerDisabledClassAndAttr(t *testing.T) {
	t.Parallel()
	mustContain(t, ColorPicker(ColorPickerConfig{Name: "c", Label: "x", Disabled: true}), "is-disabled", "disabled")
}

func TestColorPickerSwatchPrecedesLabel(t *testing.T) {
	t.Parallel()
	h := string(ColorPicker(ColorPickerConfig{Name: "fg", Label: "Bars"}))
	input := strings.Index(h, "<input")
	label := strings.Index(h, "<label")
	fatalIf(t, input == -1 || label == -1, "expected both input and label:\n%s", h)
	mustTrue(t, input <= label, "swatch must precede its label (input at %d, label at %d):\n%s", input, label, h)
}

func TestColorPickerExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := ColorPicker(ColorPickerConfig{Name: "fg", Label: "Bars", ExtraAttrs: map[string]string{"data-test": "hook"}})
	wantRootHook(t, string(h), "wrapper root")
}

func TestComboboxRendersStyledFieldWithHiddenStatus(t *testing.T) {
	t.Parallel()
	h := string(Combobox(ComboboxConfig{ID: "c", Name: "q", Label: "Filter components", Options: []headless.ComboboxOption{{Label: "Card"}}}))
	root := h[:strings.Index(h, ">")+1]
	mustContainS(t, root, `class="fui-combobox"`, `data-cui-comp="ui-combobox"`)
	mustContainS(t, h, `class="fui-combobox__label"`, `class="fui-combobox__input"`, `class="fui-combobox__listbox"`, `class="fui-combobox__empty"`)
	mustContainS(t, h, `<span class="fui-visually-hidden" data-cui-internal="" data-hui-combobox-no-results`)
}
func TestComboboxLabelHiddenUsesRecipe(t *testing.T) {
	t.Parallel()
	h := string(Combobox(ComboboxConfig{ID: "c", Name: "q", Label: "Filter", LabelHidden: true, Options: []headless.ComboboxOption{{Label: "Card"}}}))
	mustContainS(t, h, `class="fui-combobox__label fui-visually-hidden"`)
}

func TestComboboxCSSStylesFieldHidesStatusAndHonoursHidden(t *testing.T) {
	t.Parallel()
	css := comboboxCSS(style.Theme{})
	mustContainS(t, css, ".fui-combobox__input {", "border: var(--stroke-thin, 1px) solid var(--color-border", "[data-cui-comp=\"ui-combobox\"] .fui-visually-hidden {", "[data-cui-comp=\"ui-combobox\"] .fui-combobox__option[hidden]", "[data-cui-comp=\"ui-combobox\"] .fui-combobox__empty {", "[data-cui-comp=\"ui-combobox\"] .fui-combobox__empty[hidden] { display: none; }")
}

func TestComboboxEmptyTextFlowsToMarkup(t *testing.T) {
	t.Parallel()
	h := string(Combobox(ComboboxConfig{ID: "c", Name: "q", Label: "Filter", EmptyText: "No matching widgets.", Options: []ComboboxOption{{Label: "Card"}}}))
	mustContainS(t, h, `<p aria-hidden="true" class="fui-combobox__empty" data-cui-internal="" data-hui-combobox-empty="" hidden="">No matching widgets.</p>`, `data-hui-combobox-no-results="No matching widgets."`)
}

func TestDatePickerSingleIsAField(t *testing.T) {
	t.Parallel()
	out := string(DatePicker(DatePickerConfig{ID: "due", Label: "Due date", Name: "due_on", Value: "2026-11-05", Endpoint: "/island/due", Help: "Weekdays only.", Error: "is required"}))
	mustContainS(t, out, `data-cui-comp="ui-form-field"`, `data-cui-comp="ui-datepicker"`, `<label class="fui-field__label" data-cui-internal="" for="due">Due date</label>`, `aria-describedby="due-error due-hint"`, `aria-invalid="true"`, `class="fui-input"`, `type="date"`, `name="due_on"`, `data-cui-signal="due-calendar"`, `data-cui-rpc="/island/due?month=2026-12"`, `class="fui-visually-hidden"`)
	mustCount(t, out, "<label", 1)
}

func TestDatePickerRangeIsAFieldset(t *testing.T) {
	t.Parallel()
	out := string(DatePicker(DatePickerConfig{ID: "stay", Label: "Your stay", Endpoint: "/island/stay",
		Range: &DatePickerRange{StartName: "check_in", EndName: "check_out", StartLabel: "Check-in"},
		Help:  "Two nights at least."}))
	mustContainS(t, out, `<fieldset`, `<legend class="fui-field__label"`, `>Your stay</legend>`, `aria-describedby="stay-group-desc"`, `for="stay-start">Check-in</label>`, `for="stay-end">End date</label>`, `name="check_in"`, `name="check_out"`, `data-hui-datepicker-range-mode`)
}

func TestDatePickerSaysItsWordsThroughCtx(t *testing.T) {
	t.Parallel()
	ctx := i18n.WithContext(context.Background(), i18n.Locale{Tag: "fr"})
	out := string(DatePickerMonth(DatePickerConfig{ID: "due", Label: "Échéance", Name: "due_on", Month: "2026-11", Endpoint: "/island/due", Ctx: ctx}))
	mustContainS(t, out, `>novembre 2026<`, `aria-label="jeudi 5 novembre 2026"`, `<th abbr="lundi" class="fui-datepicker__weekday" scope="col">lun.</th>`)
}

func TestDatePickerRequiresEndpoint(t *testing.T) {
	t.Parallel()
	defer func() {
		if r := recover(); r == nil || !strings.Contains(r.(string), "Endpoint") {
			t.Fatalf("panic = %v, want one naming Endpoint", r)
		}
	}()
	DatePicker(DatePickerConfig{ID: "due", Label: "Due", Name: "due_on"})
}

func TestPickerRendersAFieldAroundAPickCombobox(t *testing.T) {
	t.Parallel()
	h := string(Picker(PickerConfig{
		Name: "customer_id", Label: "Customer", Help: "Who pays.", Required: true,
		Value: "c1", ValueLabel: "Ada", Endpoint: "/api/invoices/_options/customer_id",
		Options: []PickerOption{{Value: "c1", Label: "Ada"}, {Value: "c2", Label: "Grace", Meta: "Globex"}},
		More:    "Showing 2 of 40. Type to find others.", Action: render.HTML(`<a href="/new">New</a>`),
	}))
	mustContainS(t, h, `for="pick-customer_id"`, `name="customer_id" type="hidden" value="c1"`, `aria-required="true"`, `aria-describedby="`, `value="Ada"`, `data-cui-rpc="/api/invoices/_options/customer_id"`, `data-cui-signal="pick-customer_id"`, `aria-disabled="true"`, `Showing 2 of 40. Type to find others.`, `<a href="/new">New</a>`)
	mustCount(t, h, "<label", 1)
}

func TestPickerRowsUseThePickerIDs(t *testing.T) {
	t.Parallel()
	mustContain(t, PickerRows("pick-customer_id", []PickerOption{{Value: "c2", Label: "Grace"}}, ""), `id="pick-customer_id-listbox-opt-0"`, `data-value="c2"`)
}

func TestRangeSliderRequiresName(t *testing.T) {
	mustPanic(t, func() { RangeSlider(RangeSliderConfig{Label: "x"}) })
}

func TestRangeSliderRequiresLabel(t *testing.T) {
	mustPanic(t, func() { RangeSlider(RangeSliderConfig{Name: "x"}) })
}

func TestRangeSliderEmitsTwoInputs(t *testing.T) {
	h := string(RangeSlider(RangeSliderConfig{Name: "price", Label: "Price", Min: 0, Max: 1000, ValueLow: new(100), ValueHigh: new(800)}))
	mustCount(t, h, `type="range"`, 2)
	mustContainS(t, h, `name="price-min"`, `name="price-max"`, `value="100"`, `value="800"`)
}

func TestRangeSliderOrdersCrossedPostedValues(t *testing.T) {
	h := string(RangeSlider(RangeSliderConfig{Name: "x", Label: "x", Min: 0, Max: 100, ValueLow: new(80), ValueHigh: new(20)}))
	mustContainS(t, h, `name="x-min" step="1" type="range" value="20"`, `name="x-max" step="1" type="range" value="80"`)
}

func TestRangeSliderZeroPairRoundTrips(t *testing.T) {
	h := string(RangeSlider(RangeSliderConfig{Name: "x", Label: "x", ValueLow: new(0), ValueHigh: new(0), ShowValue: true}))
	mustContainS(t, h, `name="x-max" step="1" type="range" value="0"`, ">0 to 0</output>")
}

func TestRangeSliderShowValueAddsMirror(t *testing.T) {
	on := string(RangeSlider(RangeSliderConfig{Name: "x", Label: "x", ShowValue: true}))
	mustContainS(t, on, `data-hui-range-slider-output="{{low}} to {{high}}"`, ">0 to 100</output>")
	mustNotContain(t, RangeSlider(RangeSliderConfig{Name: "x", Label: "x"}), "data-hui-range-slider-output")
}

func TestRangeSliderModuleMarkersPaired(t *testing.T) {
	mustContain(t, RangeSlider(RangeSliderConfig{Name: "x", Label: "x", ID: "rs1"}), `data-hui-range-slider-low=""`, `data-hui-range-slider-high=""`, `data-hui-range-slider=""`)
}

func TestRangeSliderExtraAttrsCannotOverrideOwned(t *testing.T) {
	h := string(RangeSlider(RangeSliderConfig{
		Name: "price", Label: "Price", Class: "mine",
		ExtraAttrs: map[string]string{"data-test": "hook", "role": "evil", "aria-label": "evil", "Class": "evil", "data-hui-range-slider": "spoof"},
	}))
	root := h[:strings.Index(h, ">")+1]
	mustNotContainS(t, root, "evil", "spoof")
	mustContainS(t, root, `data-test="hook"`, `role="group"`, `aria-label="Price"`, `class="fui-range-slider mine"`)
}

func TestRatingIsAnImageNotARadioGroup(t *testing.T) {
	t.Parallel()
	out := string(Rating(RatingDisplayConfig{Value: 4}))
	mustContainS(t, out, `role="img"`, `aria-label="4 out of 5"`, `data-cui-comp="ui-rating-display"`)
	mustNotContainS(t, out, "<input", "radiogroup", "<fieldset")
	mustCount(t, out, "fui-rating-display__glyph", 5)
	mustCount(t, out, "is-on", 4)
}

func TestRatingLabelAndMax(t *testing.T) {
	t.Parallel()
	out := string(Rating(RatingDisplayConfig{Value: 2, Max: 3, Label: "Two of three hearts", Shape: RatingShapeHeart}))
	mustContainS(t, out, `aria-label="Two of three hearts"`)
	mustCount(t, out, "fui-rating-display__glyph", 3)
	mustContainS(t, out, "fui-rating--heart")
}

func TestRatingRejectsOutOfRange(t *testing.T) {
	t.Parallel()
	for _, v := range []float64{-1, -0.1, 5.1, 6, math.NaN(), math.Inf(1)} {
		func() {
			defer func() {
				mustTrue(t, recover() != nil, "Value %v did not panic", v)
			}()
			Rating(RatingDisplayConfig{Value: v})
		}()
	}
}

func TestRatingFractionalPartialFill(t *testing.T) {
	t.Parallel()
	out := string(Rating(RatingDisplayConfig{Value: 4.8}))
	mustContainS(t, out, `aria-label="4.8 out of 5"`, `data-value="4.8"`, `is-partial`, `x="0" y="0" width="19.2" height="24" viewBox="0 0 19.2 24" class="fui-rating-display__fill fui-rating-display__fill--ltr"`, `x="4.8" y="0" width="19.2" height="24" viewBox="4.8 0 19.2 24" class="fui-rating-display__fill fui-rating-display__fill--rtl"`)
	mustCount(t, out, "is-on", 4)
	mustCount(t, out, "is-partial", 1)
	low := string(Rating(RatingDisplayConfig{Value: 3.3}))
	mustContainS(t, low, `width="7.2" height="24" viewBox="0 0 7.2 24"`)
	mustCount(t, low, "is-on", 3)
}

func TestRatingCustomIconPartialFill(t *testing.T) {
	t.Parallel()
	icon := render.HTML(`<svg viewBox="0 0 24 24" fill="currentColor"><polygon points="12,2 22,22 2,22"/></svg>`)
	mustContain(t, Rating(RatingDisplayConfig{Value: 2.3, Icon: icon}), `is-partial is-custom`, `class="fui-rating-display__overlay"`, `data-fill="30"`)
}

func TestRatingCustomIconRejectsIDs(t *testing.T) {
	t.Parallel()
	for _, bad := range []render.HTML{
		`<svg viewBox="0 0 24 24"><defs><linearGradient id="g"/></defs></svg>`, `<svg viewBox="0 0 24 24"><defs><linearGradient x1="0"id="g"/></defs></svg>`,
		`<svg viewBox="0 0 24 24"><title/><defs><linearGradient id="g"/></defs></svg>`,
		`<svg viewBox="0 0 24 24"><style/><defs><linearGradient id="g"/></defs></svg>`, `<svg viewBox="0 0 24 24"><title ID = 't'>star</title></svg>`,
	} {
		assertPanics(t, "Rating "+string(bad), func() { Rating(RatingDisplayConfig{Value: 3.5, Icon: bad}) })
		assertPanics(t, "RatingInput "+string(bad), func() { RatingInput(RatingConfig{Name: "r", Label: "Rate", Icon: bad}) })
		assertPanics(t, "headless.Rating "+string(bad), func() { headless.Rating(headless.RatingProps{Name: "r", Label: "Rate", Icon: bad}, nil) })
	}
	for _, ok := range []render.HTML{
		`<svg width="24" data-id="x" viewBox="0 0 24 24"><circle cx="12" cy="12" r="10"/></svg>`,
		`<svg aria-label="Grid id=4" viewBox="0 0 24 24"><desc>user id = 3</desc><circle cx="12" cy="12" r="10"/></svg>`,
	} {
		_ = Rating(RatingDisplayConfig{Value: 3.5, Icon: ok})
		_ = RatingInput(RatingConfig{Name: "r", Label: "Rate", Icon: ok})
		_ = headless.Rating(headless.RatingProps{Name: "r", Label: "Rate", Icon: ok}, nil)
	}
}

func TestRatingSheetHasNoTapTargets(t *testing.T) {
	t.Parallel()
	css := ratingDisplayStyle.Entry().CSSFor(theme.Default())
	mustNotContainS(t, css, "touch-target")
	mustContainS(t, css, "--ui-rating-color")
}

func TestRatingRTLClipsWithoutMirroringGlyphs(t *testing.T) {
	t.Parallel()
	css := ratingDisplayStyle.Entry().CSSFor(theme.Default())
	mustNotContainS(t, css, "scaleX(-1)")
	mustContainS(t, css, `:dir(rtl) .fui-rating-display__fill--ltr`, `:dir(rtl) .fui-rating-display__fill--rtl`)
	thumb := string(Rating(RatingDisplayConfig{Value: 3.5, Shape: RatingShapeThumb}))
	mustContainS(t, thumb, `x="12" y="0" width="12" height="24" viewBox="12 0 12 24" class="fui-rating-display__fill fui-rating-display__fill--rtl"`)
}

func TestRatingRequiresName(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { RatingInput(RatingConfig{Label: "x"}) })
}

func TestRatingRequiresLabel(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { RatingInput(RatingConfig{Name: "x"}) })
}

func TestRatingDefault5Stars(t *testing.T) {
	t.Parallel()
	h := string(RatingInput(RatingConfig{Name: "r", Label: "Rate"}))
	mustCount(t, h, `type="radio"`, 5)
}

func TestRatingMaxOverride(t *testing.T) {
	t.Parallel()
	h := string(RatingInput(RatingConfig{Name: "r", Label: "Rate", Max: 7}))
	mustCount(t, h, `type="radio"`, 7)
}

func TestRatingValueInitialChecked(t *testing.T) {
	t.Parallel()
	h := string(RatingInput(RatingConfig{Name: "r", Label: "Rate", Value: 4}))
	mustCount(t, h, " checked", 1)
}

func TestRatingHeartVariantClass(t *testing.T) {
	t.Parallel()
	mustContain(t, RatingInput(RatingConfig{Name: "r", Label: "Rate", Shape: RatingShapeHeart}), "fui-rating--heart")
}

func TestRatingSizeAndGapVariantClasses(t *testing.T) {
	t.Parallel()
	mustContain(t, RatingInput(RatingConfig{Name: "r", Label: "Rate", Size: RatingSizeLarge, Gap: RatingGapWide}), "fui-rating--large", "fui-rating--gap-wide")
}

func TestRatingCustomIconOverridesShape(t *testing.T) {
	t.Parallel()
	custom := render.HTML(`<svg viewBox="0 0 4 4"><circle cx="2" cy="2" r="2"/></svg>`)
	h := string(RatingInput(RatingConfig{Name: "r", Label: "Rate", Shape: RatingShapeHeart, Icon: custom}))
	mustContainS(t, h, "viewBox=\"0 0 4 4\"")
	mustNotClass(t, h, "fui-rating--heart")
}

func TestRatingRadioInputsHaveAriaLabel(t *testing.T) {
	t.Parallel()
	mustContain(t, RatingInput(RatingConfig{Name: "r", Label: "Rate"}), `aria-label="1 out of 5"`, `aria-label="5 out of 5"`)
}

func TestRatingRejectsUnknownShape(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { RatingInput(RatingConfig{Name: "r", Label: "Rate", Shape: RatingShape("bogus")}) })
}

func TestRatingRejectsUnknownSize(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { RatingInput(RatingConfig{Name: "r", Label: "Rate", Size: RatingSize("huge")}) })
}

func TestRatingRejectsUnknownGap(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { RatingInput(RatingConfig{Name: "r", Label: "Rate", Gap: RatingGap("nope")}) })
}

func TestRatingExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := RatingInput(RatingConfig{Name: "r", Label: "Rate", ExtraAttrs: map[string]string{"data-test": "hook"}})
	wantRootHook(t, string(h), "RatingInput root")
}

func TestSliderRequiresName(t *testing.T) {
	mustPanic(t, func() { Slider(SliderConfig{Label: "x"}) })
}

func TestSliderRequiresLabel(t *testing.T) {
	mustPanic(t, func() { Slider(SliderConfig{Name: "x"}) })
}

func TestSliderRejectsMinGTEMax(t *testing.T) {
	mustPanic(t, func() { Slider(SliderConfig{Name: "x", Label: "x", Min: 10, Max: 5}) })
}

func TestSliderEmitsRangeInputWithBounds(t *testing.T) {
	mustContain(t, Slider(SliderConfig{Name: "vol", Label: "Volume", Min: 0, Max: 100, Step: 5, Value: 25}), `type="range"`, `min="0"`, `max="100"`, `step="5"`, `value="25"`)
}

func TestSliderClampsPostedValueIntoRange(t *testing.T) {
	low := string(Slider(SliderConfig{Name: "x", Label: "x", Min: 10, Max: 90, Value: 5}))
	mustContainS(t, low, `value="10"`)
	mustContain(t, Slider(SliderConfig{Name: "x", Label: "x", Min: 10, Max: 90, Value: 200}), `value="90"`)
}

func TestSliderShowValueAddsMirrorMarker(t *testing.T) {
	on := string(Slider(SliderConfig{Name: "x", Label: "x", ShowValue: true}))
	mustContainS(t, on, `data-hui-slider-output=""`, `<output `)
	mustNotContain(t, Slider(SliderConfig{Name: "x", Label: "x"}), "data-hui-slider-output")
}

func TestSliderIsNamedByItsLabelAndSpeaksItsValue(t *testing.T) {
	h := string(Slider(SliderConfig{Name: "vol", ID: "vol", Label: "Volume", Value: 40, ShowValue: true}))
	mustNotContainS(t, h, `aria-label=`)
	mustContainS(t, h, `<label class="fui-slider__label" data-cui-internal="" for="vol">Volume</label>`, `aria-valuetext="40"`)
	mustNotContainS(t, string(Slider(SliderConfig{Name: "vol", Label: "Volume"})), "aria-valuetext")
}

func TestSliderExtraAttrsCannotOverrideOwned(t *testing.T) {
	h := string(Slider(SliderConfig{
		Name: "vol", Label: "Volume", Min: 0, Max: 100, Step: 5, Value: 25, Class: "mine",
		ExtraAttrs: map[string]string{"data-test": "hook", "min": "evil", "value": "evil", "Class": "evil", "data-hui-slider": "spoof"},
	}))
	mustNotContainS(t, h, "evil", "spoof")
	mustContainS(t, h, `data-test="hook"`, `type="range"`, `name="vol"`, `min="0"`, `max="100"`, `step="5"`, `value="25"`, `class="fui-slider__input"`)
}

func TestSliderAndRangeSliderPutValueBesideLabel(t *testing.T) {
	for _, tc := range []struct {
		name string
		css  string
	}{
		{"slider", sheetCSS(&sliderStyle)},
		{"range-slider", sheetCSS(&rangeSliderStyle)},
	} {
		mustContainS(t, tc.css, `grid-template-columns: minmax(0, 1fr) auto;`, `grid-column: 2;`, `grid-column: 1 / -1;`)
	}
}

func TestSweepPickersDatePickerSignalIsPerPicker(t *testing.T) {
	t.Parallel()
	sig := regexp.MustCompile(`data-cui(?:-rpc)?-signal="([^"]*)"`)
	for _, id := range []string{"arrive", "leave"} {
		h := string(DatePicker(DatePickerConfig{ID: id, Label: "When", Name: id, Endpoint: "/cal", Today: "2026-01-05"}))
		got := sig.FindAllStringSubmatch(h, -1)
		fatalIf(t, len(got) == 0, "picker %q renders no signal:\n%s", id, h)
		for _, m := range got {
			mustTrue(t, m[1] == id+"-calendar", "picker %q uses signal %q, want %q: two pickers on a page would answer each other's months", id, m[1], id+"-calendar")
		}
	}
}

func TestSweepPickersDatePickerSheetKeysStatesOnAttributes(t *testing.T) {
	t.Parallel()
	css := sheetCSS(&datePickerStyle)
	mustEq(t, regexp.MustCompile(`\.is-[a-z-]+`).FindString(css), "")
	mustContainS(t, css, `[aria-selected="true"]`, `[aria-current="date"]`, `[aria-disabled="true"]`, `[data-hui-datepicker-range="inside"]`)
}

func TestSweepPickersRuntimeChipsKeyOnHooks(t *testing.T) {
	t.Parallel()
	sheets := map[string][]string{
		sheetCSS(&multiselectStyle): {`[data-cui-comp="ui-multiselect"] [data-hui-multiselect-chip] {`, `[data-cui-comp="ui-multiselect"] [data-hui-multiselect-remove] {`},
		tagInputCSS(style.Theme{}):  {`[data-cui-comp="ui-tag-input"] [data-hui-tag-input-remove] {`, `[data-cui-comp="ui-tag-input"] [data-hui-tag-input-remove] > button {`},
	}
	for css, wants := range sheets {
		for _, want := range wants {
			mustContainS(t, css, want)
		}
	}
}

func TestSweepPickersDropRootsShareTheHooks(t *testing.T) {
	t.Parallel()
	hook := regexp.MustCompile(`(data-hui-drop(?:-[a-z]+)?)="([^"]*)"`)
	hooks := func(h string) map[string]string {
		out := map[string]string{}
		for _, m := range hook.FindAllStringSubmatch(h, -1) {
			if _, dup := out[m[1]]; dup {
				t.Errorf("%s renders twice:\n%s", m[1], h)
			}
			out[m[1]] = m[2]
		}
		return out
	}
	for _, multiple := range []bool{false, true} {
		upload := string(FileUpload(FileUploadConfig{Name: "docs", Label: "Docs", Multiple: multiple}))
		zone := string(FileDropzone(FileDropzoneConfig{Name: "docs", Label: "Docs", Multiple: multiple}))
		if u, z := hooks(upload), hooks(zone); !maps.Equal(u, z) || len(u) != 8 {
			t.Errorf("FileDropzone's drop hooks drifted from headless.FileUpload's:\nupload %v\nzone   %v", u, z)
		}
		for name, h := range map[string]string{"FileUpload": upload, "FileDropzone": zone} {
			if !regexp.MustCompile(`<label [^>]*for="docs"`).MatchString(h) {
				t.Errorf("%s's drop surface is not a label for the file input:\n%s", name, h)
			}
		}
	}
}

func TestSweepPickersSegmentedLabelReservesBoldWidth(t *testing.T) {
	t.Parallel()
	h := string(SegmentedControl(SegmentedControlConfig{Name: "v", Options: []SegmentedOption{{Label: "Grid", Value: "g"}, {Label: "List view", Value: "l"}}}))
	for _, label := range []string{"Grid", "List view"} {
		mustContainS(t, h, `<span class="fui-segmented__label" data-label="`+label+`">`+label+`</span>`)
	}
	mustContainS(t, sheetCSS(&segmentedStyle), "content: attr(data-label);")
}

func TestSweepPickersDropzoneDropsEveryHuiKey(t *testing.T) {
	t.Parallel()
	h := string(FileDropzone(FileDropzoneConfig{Name: "docs", Label: "Docs", ExtraAttrs: map[string]string{"data-hui-drop-list": "", "data-HUI-drop-status": "", "data-testid": "zone"}}))
	root := h[:strings.Index(h, ">")]
	failIf(t, strings.Contains(strings.ToLower(root), "data-hui-drop-list") || strings.Contains(strings.ToLower(root), "data-hui-drop-status"), "a forged data-hui-* key reached the drop root:\n%s", root)
	mustContainS(t, root, `data-testid="zone"`)
}

func TestSweepPickersComboboxSheetRidesTheWrapper(t *testing.T) {
	t.Parallel()
	mustContainS(t, comboboxCSS(style.Theme{}), `:where([data-cui-comp="ui-combobox"]).fui-combobox {`)
	h := string(Picker(PickerConfig{Name: "owner", Label: "Owner", Endpoint: "/pick"}))
	mustContainS(t, h, `<div class="fui-combobox fui-combobox--fill" data-cui-comp="ui-combobox"`, `<span class="fui-visually-hidden" data-cui-internal="" data-hui-combobox-no-results`)
}

func TestSweepPickersRatingSizeKeepsTheTapTarget(t *testing.T) {
	t.Parallel()
	css := sheetCSS(&ratingStyle)
	for _, size := range []string{"small", "large"} {
		rule := regexp.MustCompile(`\.fui-rating--` + size + ` \{([^}]*)\}`).FindStringSubmatch(css)
		fatalIf(t, rule == nil, "no rule for the %s size", size)
		if decl := strings.TrimSpace(rule[1]); !regexp.MustCompile(`^--ui-rating-glyph: \d+px;$`).MatchString(decl) {
			t.Errorf("the %s size sets more than the glyph: %q", size, decl)
		}
	}
	mustContainS(t, sectionOf(t, css, ".fui-rating__choice {"), "min-block-size: var(--spacing-touch-target, 44px);")
}

func TestSweepPickersInlineEditSavesAndRefusesForeignPaths(t *testing.T) {
	t.Parallel()
	cfg := InlineEditConfig{Display: "Open", Label: "Edit status", Control: `<input name="s">`, Action: "/api/x", Return: "/x", Method: "PATCH"}
	h := string(InlineEdit(cfg))
	mustContainS(t, h, `data-cui-rpc-method="PATCH"`, `data-cui-rpc-success-toast="Saved"`, `data-cui-rpc-navigate="/x"`)
	for _, bad := range []InlineEditConfig{
		{Action: "api/x", Return: "/x"}, {Action: "https://evil.example/x", Return: "/x"},
		{Action: "/api/x", Return: `/\evil.example`}, {Action: "//evil.example/x", Return: "/x"},
	} {
		bad.Display, bad.Label, bad.Control = cfg.Display, cfg.Label, cfg.Control
		func() {
			mustPanic(t, func() { InlineEdit(bad) })
		}()
	}
}

var reRadioOption = regexp.MustCompile(`<button [^>]*role="radio"[^>]*>([^<]*)</button>`)
var reAttr = func(name string) *regexp.Regexp { return regexp.MustCompile(name + `="([^"]*)"`) }

func radioStates(t *testing.T, out string) [][3]string {
	t.Helper()
	var states [][3]string
	for _, m := range reRadioOption.FindAllStringSubmatch(out, -1) {
		checked, tab := "", ""
		if c := reAttr("aria-checked").FindStringSubmatch(m[0]); c != nil {
			checked = c[1]
		}
		if c := reAttr("tabindex").FindStringSubmatch(m[0]); c != nil {
			tab = c[1]
		}
		states = append(states, [3]string{m[1], checked, tab})
	}
	return states
}

func TestThemeRadiosSSRCheckFirstVisit(t *testing.T) {
	t.Parallel()
	alt := style.DefaultTheme()
	alt.Colors.Primary = style.Color{Name: "primary", Value: "#00aa00"}
	brutal := style.RegisterThemeOverride(alt)
	picker := string(ThemePicker(ThemePickerConfig{Themes: []ThemeChoice{{Label: testPhrase("Brutal"), Theme: brutal}}}))
	pill := string(ThemeToggle(ThemeToggleConfig{Variant: ThemeTogglePill}))
	for name, tc := range map[string]struct {
		out  string
		want [][3]string
	}{
		"picker": {picker, [][3]string{{"Default", "true", "0"}, {"Brutal", "false", "-1"}}},
		"pill":   {pill, [][3]string{{"Light", "false", "-1"}, {"Auto", "true", "0"}, {"Dark", "false", "-1"}}},
	} {
		got := radioStates(t, tc.out)
		fatalIf(t, len(got) != len(tc.want), "%s: options = %v, want %v\n%s", name, got, tc.want, tc.out)
		for i := range got {
			mustTrue(t, got[i] == tc.want[i], "%s option %d = %v, want %v", name, i, got[i], tc.want[i])
		}
	}
}

func TestThemePickerLabelTranslates(t *testing.T) {
	t.Parallel()
	brutal := testPhrase("Brutal look")
	cat := i18n.NewMapCatalog()
	cat.Set("es", brutal.Key(), i18n.Message{Text: "Aspecto brutal"})
	ctx := i18n.WithTranslator(i18n.WithContext(context.Background(), i18n.Locale{Tag: "es"}), i18n.NewTranslator(cat, "en"))
	out := string(ThemePicker(ThemePickerConfig{Ctx: ctx, Themes: []ThemeChoice{{Label: brutal, Theme: style.RegisterThemeOverride(style.DefaultTheme())}}}))
	failIf(t, !strings.Contains(out, ">Aspecto brutal</button>") || strings.Contains(out, "Brutal look"), "the theme's label is not translated:\n%s", out)
}

func TestThemePickerRendersOneOptionPerTheme(t *testing.T) {
	t.Parallel()
	th := style.DefaultTheme()
	th.Colors.Primary = style.Color{Name: "primary", Value: "#123456"}
	ref := style.RegisterThemeOverride(th)
	out := string(ThemePicker(ThemePickerConfig{
		ID:         "tp",
		Themes:     []ThemeChoice{{Label: testPhrase("Brutal"), Theme: ref}},
		ExtraAttrs: map[string]string{"data-test": "hook", "data-hui-theme-pick": "evil"},
	}))
	mustContainS(t, out, `data-hui-theme-picker=""`, `role="radiogroup"`, `aria-label="Theme"`, `id="tp"`, `data-test="hook"`, `data-hui-theme-pick="" role="radio" tabindex="0" type="button">Default</button>`, `data-hui-theme-pick="`+ref.Class()+`" role="radio" tabindex="-1" type="button">Brutal</button>`)
	mustCount(t, out, `aria-checked="true"`, 1)
	mustNotContainS(t, out, "evil")
}

func TestThemePickerRefusesZeroTheme(t *testing.T) {
	t.Parallel()
	defer func() {
		r := recover()
		if s, _ := r.(string); !strings.Contains(s, "ThemeRef") {
			t.Fatalf("recover() = %v, want the zero-ThemeRef panic", r)
		}
	}()
	ThemePicker(ThemePickerConfig{Themes: []ThemeChoice{{Label: testPhrase("Nope")}}})
}

func TestThemeToggleExtraAttrsOnEveryRootShape(t *testing.T) {
	t.Parallel()
	extra := map[string]string{
		"data-test": "hook", "aria-label": "evil", "DATA-HUI-THEME-OPTION": "evil", "data-hui-theme-pick": "evil",
		"data-hui-theme-cycle": "evil",
	}
	for name, h := range map[string]render.HTML{
		"icon":  ThemeToggle(ThemeToggleConfig{ExtraAttrs: extra}),
		"label": ThemeToggle(ThemeToggleConfig{Variant: ThemeToggleLabel, ExtraAttrs: extra}),
		"pill":  ThemeToggle(ThemeToggleConfig{Variant: ThemeTogglePill, ExtraAttrs: extra}),
	} {
		root := string(h)[:strings.Index(string(h), ">")+1]
		mustContainS(t, root, `data-test="hook"`)
		mustNotContainS(t, root, "evil")
		failIf(t, name == "pill" && strings.Contains(root, "data-hui-theme-cycle"), "pill root kept the cycle hook:\n%s", root)
	}
}

func TestTimePickerRequiresName(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { TimePicker(TimePickerConfig{Label: "x"}) })
}

func TestTimePickerRequiresLabel(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { TimePicker(TimePickerConfig{Name: "x"}) })
}

func TestTimePickerEmitsTimeInput(t *testing.T) {
	t.Parallel()
	mustContain(t, TimePicker(TimePickerConfig{Name: "wake", Label: "Wake at", Value: "07:30"}), `type="time"`, `value="07:30"`)
}

func TestTimePickerMinMaxStep(t *testing.T) {
	t.Parallel()
	mustContain(t, TimePicker(TimePickerConfig{Name: "x", Label: "x", Min: "09:00", Max: "17:00", Step: 900}), `min="09:00"`, `max="17:00"`, `step="900"`)
}

func TestTimePickerLabelAssociation(t *testing.T) {
	t.Parallel()
	mustContain(t, TimePicker(TimePickerConfig{Name: "wake", Label: "Wake at"}), `for="wake"`, `aria-label="Wake at"`)
}

func TestTimePickerErrorState(t *testing.T) {
	t.Parallel()
	mustContain(t, TimePicker(TimePickerConfig{Name: "x", Label: "x", Error: "Too late"}), "is-error", `aria-invalid="true"`)
}

func TestTimePickerExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := TimePicker(TimePickerConfig{Name: "at", Label: "At", ExtraAttrs: map[string]string{"data-test": "hook"}})
	wantRootHook(t, string(h), "wrapper div")
}

func TestTimePickerCSSInvalidAndDisabled(t *testing.T) {
	t.Parallel()
	css := timePickerCSS(style.Theme{})
	mustContainS(t, css, `.fui-time-picker__input:is(:user-invalid, [aria-invalid="true"])`, `.fui-time-picker__input:disabled`, `cursor: not-allowed`)
}

func testConfirmSlot(titleID, bodyID, title, body, rpcPath, rpcMethod string) *confirmDialogSlot {
	return &confirmDialogSlot{titleID: titleID, bodyID: bodyID, title: title, body: body, rpcPath: rpcPath, rpcMethod: rpcMethod, confirmLabel: "OK", cancelLabel: "Cancel"}
}

func TestModal_TitleXSS(t *testing.T) {
	t.Parallel()
	h := testConfirmSlot("test-modal-title-xss-title", "test-modal-title-xss-body", `<script>alert("xss")</script>`, "Safe body", "", "").Render()
	mustNotContain(t, h, "<script>")
	mustContain(t, h, "&lt;script&gt;")
}

func TestModal_BodyXSS(t *testing.T) {
	t.Parallel()
	h := testConfirmSlot("test-modal-body-xss-title", "test-modal-body-xss-body", "Safe title", `<img src=x onerror="alert(1)">`, "", "").Render()
	mustNotContain(t, h, "<img")
	mustContain(t, h, "&lt;img")
}

func TestModal_ActionURLXSS(t *testing.T) {
	t.Parallel()
	mustPanicSub(t, "same-origin", func() {
		_ = testConfirmSlot("test-modal-url-xss-title", "test-modal-url-xss-body", "Delete?", "Sure?", `javascript:alert(1)`, "POST").Render()
	})
}

func TestModal_ClassInjection(t *testing.T) {
	t.Parallel()
	h := testConfirmSlot("x-title", "x-body", "Title", `Body"><script>alert(1)</script><span class="`, "", "").Render()
	mustNotContain(t, h, "<script>", `class=""><script`)
}

func TestModal_IDInjection(t *testing.T) {
	t.Parallel()
	h := testConfirmSlot(`my-modal"><script>alert(1)</script>`, `my-modal-body"><img src=x onerror=alert(1)>`, "Test", "Body", "", "").Render()
	mustNotContain(t, h, "<script>", "<img")
}

func TestModal_EmptyBodyHandled(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() {
		ConfirmAction(ConfirmActionConfig{Name: "test-modal-empty", TriggerLabel: "Open", Title: "Title", Body: "", RPCPath: "/test"})
	})
}

func TestDrawer_TitleXSS(t *testing.T) {
	t.Parallel()
	h := sidebarBodyRegion(context.Background(), SidebarConfig{Title: `<script>alert("xss")</script>`, Items: []SidebarItem{{Label: "Home", Href: "/"}}}, "t", "fui-sidebar fui-sidebar__body")
	mustNotContain(t, h, "<script>")
	mustContain(t, h, "&lt;script&gt;")
}

func TestDrawer_BodyXSS(t *testing.T) {
	t.Parallel()
	h := sidebarBodyRegion(context.Background(), SidebarConfig{Items: []SidebarItem{{Label: `<img src=x onerror="alert(1)">`, Href: "/safe"}}}, "t", "fui-sidebar fui-sidebar__body")
	mustNotContain(t, h, "<img")
	mustContain(t, h, "&lt;img")
}

func TestDrawer_PositionInjection(t *testing.T) {
	t.Parallel()
	h := Sidebar(SidebarConfig{Title: "Nav", Items: []SidebarItem{{Label: "Home", Href: "/"}}, DrawerName: `drawer"><script>alert(1)</script>`}).Render()
	mustNotContain(t, h, "<script>")
}

func TestDrawer_ClassInjection(t *testing.T) {
	t.Parallel()
	h := string(sidebarBodyRegion(context.Background(), SidebarConfig{Items: []SidebarItem{{Label: `" onclick="alert(1)" data-x="`, Href: "/safe"}}}, "t", "fui-sidebar fui-sidebar__body"))
	mustClass(t, h, "fui-sidebar__label")
}

func TestDropdown_ItemsXSS(t *testing.T) {
	t.Parallel()
	h := Menu(MenuConfig{Label: "Menu", Items: []MenuItem{{Label: `<script>alert(1)</script>`}}})
	mustNotContain(t, h, "<script>")
	mustContain(t, h, "&lt;script&gt;")
}

func TestDropdown_ItemValueXSS(t *testing.T) {
	t.Parallel()
	mustNotContain(t, Menu(MenuConfig{Label: "Menu", Items: []MenuItem{{Label: "Click", Href: `javascript:alert(1)`}}}), `javascript:`)
}

func TestDropdown_ClassInjection(t *testing.T) {
	t.Parallel()
	mustNotContain(t, Menu(MenuConfig{Label: "Menu", PanelClass: `" onclick="alert(1)`, Items: []MenuItem{{Label: "Safe"}}}), "<script>", ` onclick="alert(1)`)
}

func TestDropdown_EmptyItemsHandled(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { Menu(MenuConfig{Label: "Empty"}) })
}

func TestMenu_ItemsXSS(t *testing.T) {
	t.Parallel()
	mustNotContain(t, Menu(MenuConfig{Label: "Menu", Items: []MenuItem{{Label: `"><iframe src="data:text/html,<script>alert(1)</script>">`}}}), "<iframe", "<script>")
}

func TestMenu_ItemsHrefXSS(t *testing.T) {
	t.Parallel()
	h := Menu(MenuConfig{Label: "Menu", Items: []MenuItem{{Label: "Evil", Href: `javascript:alert(document.cookie)`}, {Label: "Data", Href: `data:text/html,<script>alert(1)</script>`}}})
	mustNotContain(t, h, `javascript:alert`, `href="data:text/html,<script>`)
}

func TestMenu_ClassInjection(t *testing.T) {
	t.Parallel()
	mustNotContain(t, Menu(MenuConfig{Label: "Menu", TriggerClass: `"><script>alert(1)</script>`, Items: []MenuItem{{Label: "Safe"}}}), "<script>")
}

func TestCommandPalette_ItemsXSS(t *testing.T) {
	t.Parallel()
	trigger, _ := CommandPalette(CommandPaletteConfig{RPCPath: "/commands", FallbackHref: "/search", TriggerLabel: `<script>alert("xss")</script>`})
	mustNotContain(t, trigger, "<script>")
	mustContain(t, trigger, "&lt;script&gt;")
}

func TestCommandPalette_PlaceholderXSS(t *testing.T) {
	t.Parallel()
	_, palette := CommandPalette(CommandPaletteConfig{RPCPath: "/commands", FallbackHref: "/search", Placeholder: `<img src=x onerror="alert(1)">`})
	h := palette.Definition().Slots[0].Component.Render()
	mustNotContain(t, h, "<img")
	mustContain(t, h, `placeholder="&lt;img src=x onerror=`)
}

func TestCommandPalette_ClassInjection(t *testing.T) {
	t.Parallel()
	trigger, palette := CommandPalette(CommandPaletteConfig{Name: `cmd"><script>alert(1)</script>`, RPCPath: "/commands", FallbackHref: "/search"})
	h := string(trigger) + string(palette.Definition().Slots[0].Component.Render())
	mustNotContainS(t, h, "<script>")
	if !strings.Contains(h, "cmd&#34;&gt;&lt;script&gt;") && !strings.Contains(h, "cmd&quot;&gt;&lt;script&gt;") {
		t.Fatalf("escaped palette name is missing: %s", h)
	}
}

func TestPaletteHrefDropsUnsafeSchemes(t *testing.T) {
	t.Parallel()
	slot := &commandPaletteSlot{
		widgetName: "cmdk",
		options:    paletteCommandsToOptions([]PaletteCommand{{Label: "Evil", Href: "javascript:alert(1)"}, {Label: "Docs", Href: "/docs"}}),
	}
	h := strings.ToLower(string(slot.Render()))
	mustNotContainS(t, h, "javascript:")
	mustContainS(t, h, `data-cui-push-state="/docs"`)
}

func TestNotification_TitleXSS(t *testing.T) {
	t.Parallel()
	h := Notification(NotificationConfig{Title: `<script>alert("xss")</script>`})
	mustNotContain(t, h, "<script>")
	mustContain(t, h, "&lt;script&gt;")
}

func TestNotification_MessageXSS(t *testing.T) {
	t.Parallel()
	mustNotContain(t, Notification(NotificationConfig{Title: "Alert", Body: `<img src=x onerror="alert(1)">`}), "<img")
}

func TestNotification_ActionLinkXSS(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() {
		Notification(NotificationConfig{Title: "Dismiss me", DismissHref: `javascript:alert(1)`, Island: headless.Island{Endpoint: "/island/n", Signal: "n"}})
	})
}

func TestNotification_TypeInjection(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() {
		Notification(NotificationConfig{Title: "Test", Variant: StatusVariant(`<script>alert(1)</script>`)})
	})
}

func TestNotification_ClassInjection(t *testing.T) {
	t.Parallel()
	h := string(Notification(NotificationConfig{Title: "Test", Class: `" onclick="alert(1)`}))
	mustNotAttrBreakout(t, h, `onclick="alert(1)`)
	mustNotContainS(t, h, "<script>")
}

func TestNotification_EmptyTitleHandled(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { Notification(NotificationConfig{Title: ""}) })
}

func TestNotification_VeryLongMessage(t *testing.T) {
	t.Parallel()
	h := Notification(NotificationConfig{Title: "Long", Body: strings.Repeat(`<script>alert("xss")</script> `, 1000)})
	mustNotContain(t, h, "<script>")
	mustContain(t, h, "&lt;script&gt;")
}

func TestNotificationBell_ClassInjection(t *testing.T) {
	t.Parallel()
	trigger, _ := NotificationBell(NotificationBellConfig{Name: "bell", Label: "Notifications", Href: "/notifications", Class: `" onclick="alert(1)`})
	h := string(trigger)
	mustNotContainS(t, h, `<script>`)
	mustNotAttrBreakout(t, h, `onclick="alert(1)`)
}

func TestNotification_VariantHandling(t *testing.T) {
	t.Parallel()
	for _, v := range []StatusVariant{StatusSuccess, StatusWarning, StatusDanger, StatusInfo, StatusNeutral} {
		h := Notification(NotificationConfig{Title: "Test", Variant: v})
		mustContain(t, h, "fui-notification--"+string(v))
		mustNotContain(t, h, `"><script`)
	}
}

func TestNotification_ConcurrentRender(t *testing.T) {
	t.Parallel()
	var wg sync.WaitGroup
	errs := make(chan string, 50)
	for i := range 50 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			h := string(Notification(NotificationConfig{Title: "Concurrent-" + strings.Repeat("x", id%100), Body: `<script>alert(` + strings.Repeat("A", id%50) + `)</script>`, Variant: StatusInfo}))
			if strings.Contains(h, "<script>") {
				errs <- "concurrent-xss-leak"
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Errorf("SECURITY: [notification-concurrent-render] %s", e)
	}
}

func TestFileUpload_ActionXSS(t *testing.T) {
	t.Parallel()
	h := FileUpload(FileUploadConfig{Name: `javascript:alert(1)`, Label: "Upload"})
	mustNotContain(t, h, `href="javascript:`)
	mustContain(t, h, `name="`)
}

func TestFileUpload_ClassInjection(t *testing.T) {
	t.Parallel()
	h := string(FileUpload(FileUploadConfig{Name: "upload", Label: "Upload", Class: `" onclick="alert(1)`}))
	mustNotAttrBreakout(t, h, `onclick="alert(1)`)
	mustNotContainS(t, h, "<script>")
}

func TestFileUpload_AcceptInjection(t *testing.T) {
	t.Parallel()
	h := string(FileUpload(FileUploadConfig{Name: "upload", Label: "Upload", Accept: `image/*" onclick="alert(1)" x="`}))
	mustNotAttrBreakout(t, h, `onclick="alert(1)"`)
}

func TestFileUpload_MultipleAttribute(t *testing.T) {
	t.Parallel()
	mustContain(t, FileUpload(FileUploadConfig{Name: "upload", Label: "Upload", Multiple: true}), `multiple=""`)
}

func TestFileUpload_IDInjection(t *testing.T) {
	t.Parallel()
	mustNotContain(t, FileUpload(FileUploadConfig{Name: `my-id"><script>alert(1)</script>`, Label: "Upload"}), "<script>")
}

func TestFileUpload_EmptyActionHandled(t *testing.T) {
	t.Parallel()
	mustPanic(t, func() { FileUpload(FileUploadConfig{Name: "", Label: "Upload"}) })
}

func TestDropzone_ActionXSS(t *testing.T) {
	t.Parallel()
	h := FileDropzone(FileDropzoneConfig{Name: `drop" autofocus onfocus="alert(1)`, Label: "Drop files"})
	mustNotContain(t, h, `" autofocus`, ` onfocus="`)
	mustContain(t, h, `name="drop&quot; autofocus onfocus=&quot;alert(1)"`)
}

func TestDropzone_ClassInjection(t *testing.T) {
	t.Parallel()
	h := string(FileDropzone(FileDropzoneConfig{Name: "drop", Label: "Drop", Class: `" onmouseover="alert(1)`}))
	mustNotAttrBreakout(t, h, `onmouseover="alert(1)`)
	mustNotContainS(t, h, "<script>")
}

func TestDropzone_MaxSizeEnforced(t *testing.T) {
	t.Parallel()
	h := FileDropzone(FileDropzoneConfig{Name: "drop", Label: "Drop", MaxSizeMB: 10})
	mustContain(t, h, "10 MB")
	mustNotContain(t, h, "<script>")
}

func TestDropzone_AcceptAttributeSafe(t *testing.T) {
	t.Parallel()
	h := string(FileDropzone(FileDropzoneConfig{Name: "drop", Label: "Drop", Accept: `.pdf" onfocus="alert(1)" data-x="`}))
	mustNotAttrBreakout(t, h, `onfocus="alert(1)"`)
}

func TestLanguageMenuRefusesUnsafePaths(t *testing.T) {
	t.Parallel()
	hrefRe := regexp.MustCompile(`href="([^"]*)"`)
	happy := LanguageMenu(LanguageMenuConfig{Ctx: languageMenuCtx("es", "/es/pricing?plan=pro")})
	mustContain(t, happy, `href="/pricing?plan=pro"`, `href="/fr/pricing?plan=pro"`)
	for _, tc := range []struct{ name, target string }{
		{"double-slash", "/es//evil.example"},
		{"encoded-double-slash", "/es/%2F/evil.example"},
		{"encoded-backslash", "/es/%5Cevil.example"},
		{"dot-dot", "/es/.."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := string(LanguageMenu(LanguageMenuConfig{Ctx: languageMenuCtx("es", tc.target)}))
			matches := hrefRe.FindAllStringSubmatch(out, -1)
			fatalIf(t, len(matches) == 0, "expected alternate links in output:\n%s", out)
			for _, m := range matches {
				failIf(t, !handler.IsSafeRelativePath(m[1]) || strings.Contains(m[1], "evil.example"), "SECURITY: LanguageMenu(%q) emitted unsafe alternate href %q", tc.target, m[1])
			}
		})
	}
}

func TestResponsiveCacheRace(t *testing.T) {
	t.Parallel()
	var wg sync.WaitGroup
	wg.Add(64)
	for g := range 64 {
		go func(i int) {
			defer wg.Done()
			below := StackBelowMD
			if i%2 == 1 {
				below = StackBelowLG
			}
			for range 50 {
				if len(Responsive(ResponsiveConfig{Below: below}, render.Text("d"), render.Text("m"))) == 0 {
					t.Errorf("SECURITY: [responsive-cache-race] empty output for %q", below)
				}
			}
		}(g)
	}
	wg.Wait()
	mustContain(t, Responsive(ResponsiveConfig{Below: StackBelowLG}, render.Text("d"), render.Text("m")),
		"fui-responsive__desktop", "fui-responsive__mobile", "d", "m")
}

type testRoleKey struct{}

func TestSidebarRolesFilterEveryRenderPath(t *testing.T) {
	prev := rolesExtractor
	SetRolesExtractor(func(ctx context.Context) []string {
		roles, _ := ctx.Value(testRoleKey{}).([]string)
		return roles
	})
	t.Cleanup(func() { rolesExtractor = prev })
	adminCtx := context.WithValue(context.Background(), testRoleKey{}, []string{"admin"})
	guestCtx := context.WithValue(context.Background(), testRoleKey{}, []string{"guest"})
	cfg := SidebarConfig{Items: []SidebarItem{{Label: "Dashboard", Href: "/"}, {Label: "Admin Billing", Href: "/admin/billing", Roles: []string{"admin"}}}}
	mustContain(t, component.RenderComponentCtx(adminCtx, Sidebar(cfg)), "/admin/billing")
	adminBodyCfg := cfg
	adminBodyCfg.Ctx = adminCtx
	mustContain(t, SidebarBody(adminBodyCfg), "/admin/billing")
	for _, s := range []struct {
		name string
		html render.HTML
	}{
		{"Sidebar.RenderCtx(guest)", component.RenderComponentCtx(guestCtx, Sidebar(cfg))},
		{"Sidebar.Render()", Sidebar(cfg).Render()},
		{"sidebarDrawerSlot.Render()", sidebarDrawerSlot{cfg: cfg}.Render()},
		{"SidebarBody(no-ctx)", SidebarBody(cfg)},
		{"SidebarBody(guest)", SidebarBody(SidebarConfig{Ctx: guestCtx, Items: cfg.Items})},
	} {
		t.Run(s.name, func(t *testing.T) {
			mustNotContain(t, s.html, "/admin/billing", "Admin Billing")
			mustContain(t, s.html, `href="/"`)
		})
	}
}

func TestLightboxCaptionStaysTextMode(t *testing.T) {
	t.Parallel()
	payload := `"><img src=x onerror=alert(1)>`
	h := (&lightboxSlot{name: "lb", label: payload, navArrows: true, showCaption: true, allowDownload: true}).Render()
	mustNotContain(t, h, `data-cui-signal-mode="html"`, payload, "<img src=x")
	mustContain(t, h, `data-cui-signal-attr="src"`, `data-cui-signal-attr="href"`, "&lt;img")
}

var tokClassAttrRe = regexp.MustCompile(`class="([^"]*)"`)

func classTokenPresent(h, tok string) bool {
	for _, m := range tokClassAttrRe.FindAllStringSubmatch(h, -1) {
		if slices.Contains(strings.Fields(m[1]), tok) {
			return true
		}
	}
	return false
}

func classTokenIndex(h, tok string) int {
	for _, m := range tokClassAttrRe.FindAllStringSubmatchIndex(h, -1) {
		if slices.Contains(strings.Fields(h[m[2]:m[3]]), tok) {
			return m[0]
		}
	}
	return -1
}

func classTokenCount(h, tok string) int {
	n := 0
	for _, m := range tokClassAttrRe.FindAllStringSubmatch(h, -1) {
		for _, t := range strings.Fields(m[1]) {
			if t == tok {
				n++
			}
		}
	}
	return n
}

func classTokenPrefixPresent(h, prefix string) bool {
	for _, m := range tokClassAttrRe.FindAllStringSubmatch(h, -1) {
		for _, tok := range strings.Fields(m[1]) {
			if strings.HasPrefix(tok, prefix) {
				return true
			}
		}
	}
	return false
}

func sheetCSS(s *registry.LazyStyle) string { return s.Entry().CSSFor(style.DefaultTheme()) }
func flatCSS(s string) string {
	for {
		i := strings.Index(s, "/*")
		if i < 0 {
			break
		}
		j := strings.Index(s[i+2:], "*/")
		if j < 0 {
			break
		}
		s = s[:i] + " " + s[i+2+j+2:]
	}
	return strings.Join(strings.Fields(s), " ")
}

func mustContain(t *testing.T, h render.HTML, subs ...string) {
	t.Helper()
	mustContainS(t, string(h), subs...)
}

func mustNotContain(t *testing.T, h render.HTML, subs ...string) {
	t.Helper()
	mustNotContainS(t, string(h), subs...)
}

func mustContainS(t *testing.T, s string, subs ...string) {
	t.Helper()
	for _, sub := range subs {
		if !strings.Contains(s, sub) {
			t.Errorf("missing %q in:\n%s", sub, s)
		}
	}
}

func mustNotContainS(t *testing.T, s string, subs ...string) {
	t.Helper()
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			t.Errorf("unexpected %q in:\n%s", sub, s)
		}
	}
}

func mustClass(t *testing.T, h string, toks ...string) {
	t.Helper()
	for _, tok := range toks {
		if !classTokenPresent(h, tok) {
			t.Errorf("missing class %q in:\n%s", tok, h)
		}
	}
}

func mustNotClass(t *testing.T, h string, toks ...string) {
	t.Helper()
	for _, tok := range toks {
		if classTokenPresent(h, tok) {
			t.Errorf("unexpected class %q in:\n%s", tok, h)
		}
	}
}

func mustNotAttrBreakout(t *testing.T, h, inj string) {
	t.Helper()
	if strings.Contains(h, `" `+inj) || strings.Contains(h, `"`+inj+` `) {
		t.Errorf("SECURITY: attribute breakout detected for %q in:\n%s", inj, h)
	}
}

func mustPanic(t *testing.T, fn func()) {
	t.Helper()
	mustPanicSub(t, "", fn)
}

func mustPanicSub(t *testing.T, sub string, fn func()) {
	t.Helper()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatalf("expected panic (%q), got none", sub)
		}
		if sub != "" && !strings.Contains(fmt.Sprint(r), sub) {
			t.Fatalf("panic %v does not contain %q", r, sub)
		}
	}()
	fn()
}

func mustNoErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func mustTrue(t *testing.T, cond bool, format string, args ...any) {
	t.Helper()
	if !cond {
		t.Errorf(format, args...)
	}
}

func failIf(t *testing.T, cond bool, format string, args ...any) {
	t.Helper()
	if cond {
		t.Errorf(format, args...)
	}
}

func fatalIf(t *testing.T, cond bool, format string, args ...any) {
	t.Helper()
	if cond {
		t.Fatalf(format, args...)
	}
}

func mustCount(t *testing.T, s, sub string, want int) {
	t.Helper()
	if got := strings.Count(s, sub); got != want {
		t.Errorf("count(%q) = %d, want %d in:\n%s", sub, got, want, s)
	}
}

func mustEq[T comparable](t *testing.T, got, want T) {
	t.Helper()
	if got != want {
		t.Errorf("got %v, want %v", got, want)
	}
}
