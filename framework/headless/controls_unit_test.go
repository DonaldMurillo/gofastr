package headless

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/check"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime/minify"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	xnethtml "golang.org/x/net/html"
)

var (
	nameAttr            = regexp.MustCompile(`(?i)\sname="`)
	optionTagRe         = regexp.MustCompile(`<option([^>]*)>([^<]*)</option>`)
	optionValRe         = regexp.MustCompile(`value="([^"]*)"`)
	optionSelRe         = regexp.MustCompile(`(^|\s)selected(\s|=|$)`)
	instanceIDAttr      = regexp.MustCompile(` id="([^"]+)"`)
	refIDAttr           = regexp.MustCompile(`(?:for|aria-describedby)="([^"]+)"`)
	emptyEnumeratedAttr = regexp.MustCompile(`\s(draggable|contenteditable|spellcheck|translate|autocapitalize|autocorrect|writingsuggestions)=""`)
)

// --- Controls (Counter, NumberInput, Slider, RangeSlider, Rating) ---

func TestCounterRendersTheKernelIncrementContract(t *testing.T) {
	got := Counter(CounterProps{Signal: "qty", Label: "Quantity", Value: 2}, nil)
	hasAll(t, got, `data-cui-signal-inc="qty:-1"`, `data-cui-signal-inc="qty"`, `data-cui-signal="qty"`, ">2</span>")
	hasAll(t, Counter(CounterProps{Signal: "qty", Label: "Quantity", Step: 5}, nil), `data-cui-signal-inc="qty:5"`)
	hasAll(t, Counter(CounterProps{Signal: "seats", Label: "Seats", Name: "seats", Value: 4}, nil), `data-cui-signal-attr="value"`, `name="seats"`)
}

func TestCounterAnimationHooksRenderOnlyWhenAnimated(t *testing.T) {
	from := 4000
	animated := Counter(CounterProps{Signal: "deployed", Label: "Deployed", Value: 4820, AnimateFrom: &from, DurationMS: 600}, nil)
	hasAll(t, animated, `data-hui-counter-animate=""`, `data-hui-counter-from="4000"`, `data-hui-counter-ms="600"`, ">4,820</span>", `data-hui-counter-to="4820"`)
	hasNone(t, Counter(CounterProps{Signal: "qty", Label: "Qty"}, nil),
		"data-hui-counter-animate", "data-hui-counter-from", "data-hui-counter-to", "data-hui-counter-ms")
}

func TestCounterSeedsItsValueOnlyWhenNothingElseDoes(t *testing.T) {
	hasAll(t, Counter(CounterProps{Signal: "qty", Label: "Qty", Value: 4}, nil), `data-hui-counter-value="4"`)
	hasAll(t, Counter(CounterProps{Signal: "seats", Label: "Seats", Name: "seats", Value: 7}, nil), `data-hui-counter-value="7"`)
	hasNone(t, Counter(CounterProps{Signal: "qty", Label: "Qty", Value: 4, Seeded: true}, nil), "data-hui-counter-value")
	hasNone(t, Counter(CounterProps{Signal: "n", Value: 4, Display: true}, nil), "data-hui-counter-value")
	if big := int(^uint(0) >> 1); !jsSafeInt(big) {
		hasNone(t, Counter(CounterProps{Signal: "n", Label: "N", Value: big}, nil), "data-hui-counter-value")
	}
}

func TestCounterRefusesAReservedSignalAndBadStep(t *testing.T) {
	for _, tc := range []struct {
		prop string
		p    CounterProps
	}{
		{"reserved", CounterProps{Signal: "__proto__", Label: "Qty"}},
		{"positive", CounterProps{Signal: "qty", Label: "Qty", Step: -2}},
		{"negative", CounterProps{Signal: "qty", Label: "Qty", DurationMS: -1}},
		{"Signal", CounterProps{Label: "Qty"}},
		{"not a form field", CounterProps{Signal: "n", Display: true, Name: "n"}},
	} {
		refuse(t, tc.prop, func() { Counter(tc.p, nil) })
	}
}

func TestCounterHugeValueSkipsAnimation(t *testing.T) {
	from := 0
	huge := Counter(CounterProps{Signal: "n", Display: true, Value: 1<<53 + 1, AnimateFrom: &from}, nil)
	hasNone(t, huge, "data-hui-counter-animate")
	hasAll(t, huge, ">9,007,199,254,740,993</span>")
	hasAll(t, Counter(CounterProps{Signal: "n", Display: true, Value: 1<<53 - 1, AnimateFrom: &from}, nil), `data-hui-counter-animate=""`)
}

func TestCounterWhitespaceLabelTakesTheDefault(t *testing.T) {
	hasAll(t, Counter(CounterProps{Signal: "qty", Label: "   "}, nil), `aria-label="Counter"`)
}

func TestNamedCounterBindsTheValueAttribute(t *testing.T) {
	input := regexp.MustCompile(`<input[^>]*>`).FindString(string(Counter(CounterProps{Signal: "seats", Label: "Seats", Name: "seats", Value: 4}, nil)))
	for k, v := range (Bind{Signal: "seats", Mode: "attr", Attr: "value"}).attrs() {
		hasAll(t, input, k+`="`+v+`"`)
	}
}

func TestNumberInputStepsAreNamedAndWired(t *testing.T) {
	min, max, neg := 1, 10, -5
	got := NumberInput(NumberInputProps{Name: "replicas", Label: "Replicas", Value: "3", Min: &min, Max: &max}, nil)
	hasAll(t, got, `aria-label="Decrement Replicas"`, `aria-label="Increment Replicas"`,
		`data-hui-number-input-for="replicas"`, `min="1"`, `max="10"`, `step="1"`, `value="3"`, `inputmode="numeric"`)
	hasNone(t, NumberInput(NumberInputProps{Name: "offset", Label: "Offset", Min: &neg}, nil), `inputmode=`)
	hasAll(t, NumberInput(NumberInputProps{Name: "port", Label: "Port", Help: "1024 up"}, nil), `aria-describedby="port-hint"`)
	hasAll(t, NumberInput(NumberInputProps{Name: "port", Label: "Port", Error: "Taken"}, nil), `aria-describedby="port-error"`, `aria-invalid="true"`)
}

func TestNumberInputRefusesBrokenConfigAndKeepsPostedData(t *testing.T) {
	min, max, lowMax := 1, 10, 0
	for _, tc := range []struct {
		prop string
		p    NumberInputProps
	}{
		{"Name", NumberInputProps{Label: "Port"}},
		{"Label", NumberInputProps{Name: "port"}},
		{"Label", NumberInputProps{Name: "port", Label: "   "}},
		{"positive", NumberInputProps{Name: "port", Label: "Port", Step: -1}},
		{"is above Max", NumberInputProps{Name: "port", Label: "Port", Min: &max, Max: &lowMax}},
	} {
		refuse(t, tc.prop, func() { NumberInput(tc.p, nil) })
	}
	hasAll(t, NumberInput(NumberInputProps{Name: "port", Label: "Port", Value: "11", Min: &min, Max: &max}, nil), `value="11"`)
	hasAll(t, NumberInput(NumberInputProps{Name: "port", Label: "Port", Value: "abc"}, nil), `value="abc"`)
}

func TestNumberInputScrubsControlBytes(t *testing.T) {
	got := NumberInput(NumberInputProps{Name: "port", Label: "Port", Value: "80\r\n08"}, nil)
	hasAll(t, got, `value="8008"`)
	hasNone(t, got, "\r")
}

func TestSliderOutputAndEdges(t *testing.T) {
	got := Slider(SliderProps{Name: "cpu", Label: "CPU share", Value: 40, ShowValue: true, ShowEdgeLabels: true}, nil)
	hasAll(t, got, `<output data-cui-internal="" data-hui-slider-output="" for="cpu">40</output>`, ">0</span>", ">100</span>")
	hasNone(t, Slider(SliderProps{Name: "mem", Label: "Memory"}, nil), "data-hui-slider-output")
}

func TestSliderRefusesBrokenConfigAndClampsPostedValues(t *testing.T) {
	refuse(t, "below Max", func() { Slider(SliderProps{Name: "cpu", Label: "CPU", Min: 5}, nil) })
	refuse(t, "positive", func() { Slider(SliderProps{Name: "cpu", Label: "CPU", Min: 0, Max: 100, Step: -1}, nil) })
	refuse(t, "Label", func() { Slider(SliderProps{Name: "cpu", Label: "  "}, nil) })
	hasAll(t, Slider(SliderProps{Name: "cpu", Label: "CPU", Min: 10, Max: 20, Value: 5}, nil), `value="10"`)
	hasAll(t, Slider(SliderProps{Name: "cpu", Label: "CPU", Min: 10, Max: 20, Value: 99}, nil), `value="20"`)
	hasAll(t, Slider(SliderProps{Name: "cpu", Label: "CPU", Min: 0, Max: 100, Step: 10, Value: 5}, nil), `value="5"`)
}

func TestRangeSliderPairContract(t *testing.T) {
	got := RangeSlider(RangeSliderProps{Name: "price", Label: "Price", ValueLow: new(20), ValueHigh: new(80), ShowValue: true}, nil)
	hasAll(t, got, `name="price-min"`, `name="price-max"`, `aria-label="Minimum Price"`, `aria-label="Maximum Price"`,
		`data-hui-range-slider-output="{{low}} to {{high}}"`, `>20 to 80</output>`)
}

func TestRangeSliderOrdersAndClampsPostedPairs(t *testing.T) {
	refuse(t, "below Max", func() { RangeSlider(RangeSliderProps{Name: "price", Label: "Price", Min: 100, Max: 0}, nil) })
	refuse(t, "positive", func() { RangeSlider(RangeSliderProps{Name: "price", Label: "Price", Min: 0, Max: 100, Step: -1}, nil) })
	refuse(t, "Label", func() { RangeSlider(RangeSliderProps{Name: "price", Label: " "}, nil) })
	crossed := RangeSlider(RangeSliderProps{Name: "price", Label: "Price", Min: 0, Max: 100, ValueLow: new(80), ValueHigh: new(20)}, nil)
	hasAll(t, crossed, `data-hui-range-slider-low="" id="price-min" max="100" min="0" name="price-min" step="1" type="range" value="20"`, `value="80"`)
	outside := RangeSlider(RangeSliderProps{Name: "price", Label: "Price", Min: 0, Max: 50, ValueLow: new(60), ValueHigh: new(90)}, nil)
	hasAll(t, outside, `name="price-min" step="1" type="range" value="50"`, `name="price-max" step="1" type="range" value="50"`)
	RangeSlider(RangeSliderProps{Name: "w", Label: "W", ValueLow: new(5), ValueHigh: new(5)}, nil)
}

func TestRangeSliderZeroPairRoundTrips(t *testing.T) {
	zero := RangeSlider(RangeSliderProps{Name: "delay", Label: "Delay", ValueLow: new(0), ValueHigh: new(0), ShowValue: true}, nil)
	hasAll(t, zero, `name="delay-max" step="1" type="range" value="0"`, `>0 to 0</output>`)
	hasAll(t, RangeSlider(RangeSliderProps{Name: "delay", Label: "Delay", ShowValue: true}, nil), `>0 to 100</output>`)
	hasAll(t, RangeSlider(RangeSliderProps{Name: "delay", Label: "Delay", Min: 10, Max: 50, ValueLow: new(20), ShowValue: true}, nil), `>20 to 50</output>`)
	hasAll(t, RangeSlider(RangeSliderProps{Name: "delay", Label: "Delay", Min: 10, Max: 50, ValueHigh: new(30), ShowValue: true}, nil), `>10 to 30</output>`)
	hasAll(t, RangeSlider(RangeSliderProps{Name: "delay", Label: "Delay", Min: 10, Max: 50, ValueLow: new(0), ValueHigh: new(0), ShowValue: true}, nil), `>10 to 10</output>`)
}

func TestRatingRadioContract(t *testing.T) {
	got := Rating(RatingProps{Name: "score", Label: "Score", Value: 3}, nil)
	hasAll(t, got, `role="radiogroup"`, `aria-label="3 out of 5"`, `aria-label="3 out of 5" checked=""`)
	at := func(v int) int { return strings.Index(string(got), `value="`+strconv.Itoa(v)+`"`) }
	for v := 1; v < 5; v++ {
		if at(v) == -1 || at(v+1) < at(v) {
			t.Fatalf("choice %d does not precede %d in DOM order", v, v+1)
		}
	}
}

func TestRatingRefusesBrokenGroupsAndClampsPostedValues(t *testing.T) {
	refuse(t, "Name", func() { Rating(RatingProps{Label: "Score"}, nil) })
	refuse(t, "Label", func() { Rating(RatingProps{Name: "score"}, nil) })
	refuse(t, "below 1", func() { Rating(RatingProps{Name: "score", Label: "Score", Max: -2}, nil) })
	hasAll(t, Rating(RatingProps{Name: "score", Label: "Score", Max: 3, Value: 4}, nil), `aria-label="3 out of 3" checked=""`)
	hasNone(t, Rating(RatingProps{Name: "score", Label: "Score", Value: -1}, nil), `checked=""`)
}

func TestNumberInputAndSliderGiveTheIDToTheControlOnly(t *testing.T) {
	for name, got := range map[string]render.HTML{
		"NumberInput": NumberInput(NumberInputProps{Name: "size", Label: "Size", ID: "size-ctl"}, nil),
		"Slider":      Slider(SliderProps{Name: "size", Label: "Size", ID: "size-ctl"}, nil),
	} {
		s := string(got)
		if n := strings.Count(s, `id="size-ctl"`); n != 1 {
			t.Errorf("%s: id count = %d, want 1", name, n)
		}
		input := s[strings.Index(s, "<input "):]
		hasAll(t, input[:strings.Index(input, ">")+1], `id="size-ctl"`)
		hasAll(t, s, `for="size-ctl"`)
	}
}

func TestNumbersFollowRequestLocale(t *testing.T) {
	fr := DefaultStrings().ForRequest(i18n.WithContext(context.Background(), i18n.Locale{Tag: "fr"}))
	hasAll(t, Counter(CounterProps{Signal: "n", Label: "Seats", Value: 4820, Strings: fr}, nil), ">4\u202f820<", `data-cui-signal-mode="number"`)
	steps := make([]Step, 12)
	for i := range steps {
		steps[i].Label = "Step"
	}
	hasAll(t, Steps(StepsProps{Steps: steps, Strings: fr}, nil), ">12<")
	ar := DefaultStrings().ForRequest(i18n.WithContext(context.Background(), i18n.Locale{Tag: "ar-EG"}))
	hasAll(t, NotificationBell(NotificationBellProps{Label: "Inbox", Href: "/inbox", UnreadCount: 3, Strings: ar}, nil), ">٣<")
	hasAll(t, Counter(CounterProps{Signal: "n", Label: "Seats", Value: 4820}, nil), ">4,820<")
}

// --- Required props, anchor policy, folding, Color ---

func TestInputRefusesANamelessControl(t *testing.T) {
	refuse(t, "Name", func() { Input(InputProps{}, nil) })
}
func TestTextareaRefusesANamelessControl(t *testing.T) {
	refuse(t, "Name", func() { Textarea(TextareaProps{}, nil) })
}
func TestSelectRefusesANamelessControl(t *testing.T) {
	refuse(t, "Name", func() { Select(SelectProps{}, nil) })
}
func TestPasswordRefusesANamelessControl(t *testing.T) {
	refuse(t, "Name", func() { Password(PasswordProps{}, nil) })
}
func TestColorRefusesANamelessControl(t *testing.T) {
	refuse(t, "Name", func() { Color(ColorProps{}, nil) })
}
func TestChoiceRefusesAnUnlabelledControl(t *testing.T) {
	refuse(t, "Label", func() { Choice(ChoiceProps{Type: "checkbox"}, nil) })
}
func TestSwitchRefusesAnUnlabelledControl(t *testing.T) {
	refuse(t, "Label", func() { Switch(SwitchProps{}, nil) })
}
func TestFormRefusesAnActionlessSubmit(t *testing.T) {
	refuse(t, "Action", func() { Form(FormProps{}, nil) })
}
func TestChoiceRefusesAnUnknownType(t *testing.T) {
	refuse(t, "Type", func() { Choice(ChoiceProps{Type: "bananna", Name: "n", Label: "L"}, nil) })
}
func TestPaginationRefusesAnUnnamedNav(t *testing.T) {
	refuse(t, "AriaLabel", func() { Pagination(PaginationProps{Page: 1, Pages: 2, Path: "/x", Island: fixtureIsland}, nil) })
}
func TestTableRefusesASortingSelectAll(t *testing.T) {
	refuse(t, "SelectAll", func() {
		Table(TableProps{Path: "/x", Columns: []Column{{Key: "pick", SelectAll: "ids", Sortable: true}}}, nil)
	})
}
func TestChoiceFamilyRefusesWhatCannotSubmitOrBeNamed(t *testing.T) {
	refuse(t, "Name", func() { Choice(ChoiceProps{Type: "checkbox", Label: "L"}, nil) })
	refuse(t, "Value", func() { Choice(ChoiceProps{Type: "radio", Name: "n", Label: "L"}, nil) })
	refuse(t, "Name", func() { Switch(SwitchProps{Label: "L"}, nil) })
	refuse(t, "Legend", func() { Group(GroupProps{}, nil) })
}
func TestCardRefusesAnUnknownTitleTag(t *testing.T) {
	refuse(t, "TitleTag", func() { Card(CardProps{Title: "T", TitleTag: "h33"}, nil) })
	refuse(t, "TitleTag", func() { Card(CardProps{Title: "T", TitleTag: "input"}, nil) })
}
func TestInputOwnedIsForBoundsOnly(t *testing.T) {
	refuse(t, "Owned", func() { Input(InputProps{Name: "n", AriaLabel: "n", Owned: html.Attrs{"type": "text"}}, nil) })
	hasAll(t, Input(InputProps{Name: "n", AriaLabel: "n", Owned: html.Attrs{"min": "1", "MAX": "9"}}, nil), `min="1"`, `max="9"`)
}
func TestPaginationRefusesAPathTheAnchorPolicyRejects(t *testing.T) {
	refuse(t, "same-origin", func() { Pagination(PaginationProps{Page: 1, Pages: 2, Path: "javascript:x", AriaLabel: "Pages"}, nil) })
}
func TestHrefsGoThroughTheAnchorPolicy(t *testing.T) {
	got := Button(ButtonProps{Label: "Go", Href: "javascript:alert(1)"}, nil)
	hasNone(t, got, "href=")
	hasAll(t, got, `aria-disabled="true"`)
	refuse(t, "Action", func() { Form(FormProps{Action: "javascript:alert(1)"}, nil) })
	refuse(t, "DismissHref", func() { Tag(TagProps{Label: "x", DismissHref: "data:text/html,x", Island: fixtureIsland}, nil) })
	refuse(t, "DismissHref", func() { Alert(AlertProps{Title: "T", DismissHref: "//evil/x", Island: fixtureIsland}, nil) })
	refuse(t, "Path", func() { Pagination(PaginationProps{Page: 1, Pages: 2, Path: "//evil/x", AriaLabel: "Pages"}, nil) })
	refuse(t, "data-cui-rpc", func() {
		Button(ButtonProps{Label: "Go", Type: "button", Action: html.Attrs{"data-cui-rpc": "//evil/x"}}, nil)
	})
	refuse(t, "data-cui-rpc", func() { Button(ButtonProps{Label: "Go", Type: "button", Action: html.Attrs{"data-cui-rpc": ""}}, nil) })
}
func TestInputOwnedRefusesOneKeyUnderTwoSpellings(t *testing.T) {
	refuse(t, "repeats", func() { Input(InputProps{Name: "n", AriaLabel: "n", Owned: html.Attrs{"min": "1", "MIN": "2"}}, nil) })
}
func TestTimelineRefusesAMachineValueThatIsNotATimestamp(t *testing.T) {
	refuse(t, "RFC 3339", func() {
		Timeline(TimelineProps{Events: []Event{{Title: "Deployed", When: "soon", Machine: "tomorrow"}}}, nil)
	})
}
func TestExtrasAndOverridesStoreKeysFolded(t *testing.T) {
	got := Input(InputProps{Name: "owner", AriaLabel: "n", Extra: html.Attrs{"NAME": "caller", "Data-Testid": "kept"}}, nil)
	if n := len(nameAttr.FindAllString(string(got), -1)); n != 1 {
		t.Errorf("input carries %d name attrs, want 1", n)
	}
	hasAll(t, got, `name="owner"`, `data-testid="kept"`)
	refuse(t, "two spellings", func() {
		Badge(BadgeProps{Label: "x", ExtraAttrs: html.Attrs{"data-testid": "a", "DATA-TESTID": "b"}}, nil)
	})
	for _, sp := range Specs() {
		if sp.WithParts != nil {
			refuse(t, "two spellings", func() {
				sp.WithParts(Classes{PartRoot: "real"}, Parts{Attrs: PartAttrs{PartRoot: html.Attrs{"role": "a", "ROLE": "b"}}})
			})
			break
		}
	}
}
func TestColorAcceptsShortHexAndExpandsItForThePicker(t *testing.T) {
	h := Color(ColorProps{Name: "primary", Value: "#FFF"}, nil)
	hasAll(t, h, `value="#FFFFFF"`, `value="#FFF"`)
	hasNone(t, h, "data-invalid")
	hasAll(t, Color(ColorProps{Name: "primary", Value: "var(--brand)"}, nil), "data-invalid", "var(--brand)")
}

// --- ConditionalField, OTP, Dictate, Select, Textarea ---

func TestConditionalFieldIsRenderedVisible(t *testing.T) {
	got := ConditionalField(ConditionalFieldProps{When: "notify", Value: "webhook"}, nil, render.Text("inner"))
	hasAll(t, got, "<div")
	hasNone(t, got, "hidden")
}
func TestConditionalFieldCarriesItsHooks(t *testing.T) {
	hasAll(t, ConditionalField(ConditionalFieldProps{When: "notify", Value: "webhook"}, nil), `data-hui-when="notify"`, `data-hui-when-value="webhook"`)
}
func TestConditionalFieldRefusesIncompleteConditions(t *testing.T) {
	mustRefuse(t, "no watched field", func() { ConditionalField(ConditionalFieldProps{Value: "webhook"}, nil) })
	mustRefuse(t, "no value", func() { ConditionalField(ConditionalFieldProps{When: "notify"}, nil) })
}
func TestConditionalFieldHooksCannotBeStolen(t *testing.T) {
	got := ConditionalField(ConditionalFieldProps{When: "notify", Value: "webhook",
		ExtraAttrs: html.Attrs{"data-hui-when": "evil", "data-hui-when-value": "evil"}}, nil, render.Text("x"))
	hasAll(t, got, `data-hui-when="notify"`)
	hasNone(t, got, `"evil"`)
}
func TestConditionalFieldInEncodesListAsJSON(t *testing.T) {
	hostile := `webhook, "both"]`
	got := ConditionalField(ConditionalFieldProps{When: "notify", Values: []string{"email", hostile}}, nil)
	raw, err := json.Marshal([]string{"email", hostile})
	if err != nil {
		t.Fatal(err)
	}
	hasAll(t, got, `data-hui-when="notify"`, `data-hui-when-in="`+render.Escape(string(raw))+`"`)
	hasNone(t, got, `data-hui-when-value`)
}
func TestConditionalFieldInRefusesAmbiguousConditions(t *testing.T) {
	mustRefuse(t, "value and values", func() {
		ConditionalField(ConditionalFieldProps{When: "notify", Value: "email", Values: []string{"email"}}, nil)
	})
	mustRefuse(t, "empty list", func() { ConditionalField(ConditionalFieldProps{When: "notify", Values: []string{}}, nil) })
	mustRefuse(t, "list with empty", func() { ConditionalField(ConditionalFieldProps{When: "notify", Values: []string{"email", ""}}, nil) })
}
func TestConditionalFieldInHookCannotBeStolen(t *testing.T) {
	got := ConditionalField(ConditionalFieldProps{When: "notify", Values: []string{"email"},
		ExtraAttrs: html.Attrs{"data-hui-when-in": `["evil"]`}}, nil, render.Text("x"))
	hasAll(t, got, `data-hui-when-in="[&quot;email&quot;]"`)
	hasNone(t, got, "evil")
}

func TestOneTimeCodeStructureAndDefaults(t *testing.T) {
	got := Field(FieldProps{Label: "Authentication code", For: "otp", Required: true}, nil, func(c FieldControl) render.HTML {
		return OneTimeCode(OneTimeCodeProps{Name: "code", ID: c.ID, Required: c.Required, DescribedBy: c.DescribedBy, Placeholder: "042819"}, nil)
	})
	hasAll(t, got, `data-hui-otp=""`, `data-hui-otp-cells=""`, `data-hui-otp-cell="0"`, `data-hui-otp-cell="5"`,
		`data-hui-otp-input=""`, `name="code"`, `id="otp"`, `for="otp"`, `autocomplete="one-time-code"`,
		`inputmode="numeric"`, `pattern="[0-9]{6}"`, `minlength="6"`, `maxlength="6"`,
		`aria-label="Digit 1 of 6"`, `aria-label="Digit 6 of 6"`, `placeholder="042819"`, `placeholder="0"`, `placeholder="9"`)
	if count(got, `data-hui-otp-cell=`) != 6 {
		t.Errorf("expected 6 digit cells")
	}
	hasNone(t, got, `class=`)
}
func TestOneTimeCodeGroupSizeAndValueSanitization(t *testing.T) {
	got := OneTimeCode(OneTimeCodeProps{Name: "recovery", ID: "rec", Digits: 8, GroupSize: 4,
		Value: "0042-8190abc", Placeholder: "Locked", Disabled: true, Invalid: true}, nil)
	if n := count(got, `>–</span>`); n != 1 {
		t.Errorf("separator count = %d, want 1", n)
	}
	hasAll(t, got, `value="00428190"`, `placeholder="Locked"`, `data-invalid=""`, `aria-invalid="true"`)
	hasNone(t, got, `placeholder="L"`)
}
func TestOneTimeCodePanicsOnInvalidProps(t *testing.T) {
	for _, tc := range []struct {
		name string
		p    OneTimeCodeProps
	}{
		{"missing name", OneTimeCodeProps{}},
		{"negative digits", OneTimeCodeProps{Name: "code", Digits: -1}},
		{"negative group size", OneTimeCodeProps{Name: "code", GroupSize: -2}},
	} {
		t.Run(tc.name, func(t *testing.T) { mustRefuse(t, tc.name, func() { OneTimeCode(tc.p, nil) }) })
	}
}

func TestInputAndTextareaDictateProps(t *testing.T) {
	in := Input(InputProps{Name: "q", Dictate: true, DictateModel: "whisper-tiny.en", DictateWorker: "speech-whisper", DictateLang: "es", DictateStatus: "none"}, nil)
	hasAll(t, in, `data-cui-dictate="whisper-tiny.en"`, `data-cui-dictate-worker="speech-whisper"`, `data-cui-dictate-lang="es"`, `data-cui-dictate-status="none"`)
	hasAll(t, Textarea(TextareaProps{Name: "notes", DictateModel: "whisper-base"}, nil), `data-cui-dictate="whisper-base"`)
	hasNone(t, Input(InputProps{Name: "plain", DictateStatus: "none"}, nil), "data-cui-dictate")
}
func TestButtonDictateTriggerWiring(t *testing.T) {
	hasAll(t, Button(ButtonProps{Label: "Dictate", Action: html.Attrs{"data-cui-dictate-trigger": "note-id"}}, nil), `data-cui-dictate-trigger="note-id"`)
	for _, tc := range []struct {
		name string
		p    ButtonProps
	}{
		{"empty trigger id", ButtonProps{Label: "Dictate", Action: html.Attrs{"data-cui-dictate-trigger": ""}}},
		{"control byte in trigger id", ButtonProps{Label: "Dictate", Action: html.Attrs{"data-cui-dictate-trigger": "a\nb"}}},
		{"trigger on link button", ButtonProps{Label: "Dictate", Href: "/go", Action: html.Attrs{"data-cui-dictate-trigger": "note-id"}}},
	} {
		t.Run(tc.name, func(t *testing.T) { mustRefuse(t, tc.name, func() { Button(tc.p, nil) }) })
	}
}

func selectOptions(t *testing.T, out string) (vals []string, selected map[string]bool, text map[string]string) {
	t.Helper()
	selected, text = map[string]bool{}, map[string]string{}
	for _, m := range optionTagRe.FindAllStringSubmatch(out, -1) {
		v := optionValRe.FindStringSubmatch(m[1])
		if v == nil {
			t.Fatalf("option with no value: %s", m[0])
		}
		vals = append(vals, v[1])
		selected[v[1]] = optionSelRe.MatchString(m[1])
		text[v[1]] = m[2]
	}
	return vals, selected, text
}
func TestSelectKeepsUnlistedValue(t *testing.T) {
	opts := []Option{{Value: "basic", Label: "Basic"}, {Value: "pro", Label: "Pro"}}
	for _, ph := range []string{"", "Choose one"} {
		out := string(Select(SelectProps{Name: "tier", Placeholder: ph, Selected: "legacy", Options: opts}, nil))
		vals, sel, text := selectOptions(t, out)
		if !sel["legacy"] || text["legacy"] != "legacy" || sel[""] || sel["basic"] || sel["pro"] || strings.Count(strings.Join(vals, ","), "legacy") != 1 {
			t.Errorf("placeholder %q: unexpected options %v sel=%v text=%v", ph, vals, sel, text)
		}
	}
}
func TestSelectListedValueAddsNothing(t *testing.T) {
	opts := []Option{{Value: "basic", Label: "Basic"}, {Value: "pro", Label: "Pro"}}
	for _, s := range []string{"", "pro"} {
		vals, sel, _ := selectOptions(t, string(Select(SelectProps{Name: "tier", Selected: s, Options: opts}, nil)))
		if strings.Join(vals, ",") != "basic,pro" || (s != "" && !sel[s]) {
			t.Errorf("Selected %q: vals=%v sel=%v", s, vals, sel)
		}
	}
}

func parsedTextareaValue(t *testing.T, markup string) string {
	t.Helper()
	doc, err := xnethtml.Parse(strings.NewReader("<!doctype html><body>" + markup))
	if err != nil {
		t.Fatal(err)
	}
	var got string
	var walk func(*xnethtml.Node)
	walk = func(n *xnethtml.Node) {
		if n.Type == xnethtml.ElementNode && n.Data == "textarea" {
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				got += c.Data
			}
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return got
}
func TestTextareaKeepsLeadingNewline(t *testing.T) {
	const want = "\nfirst line after a blank one"
	for _, value := range []string{want, "\r" + want[1:]} {
		if got := parsedTextareaValue(t, string(Textarea(TextareaProps{Name: "body", Value: value}, nil))); got != want {
			t.Errorf("value %q: got %q, want %q", value, got, want)
		}
	}
}

// --- Instance IDs, Mark/Flag, Own, Slot marks, Binds, Validate, SlugID, Enumerated ---

func assertUniqueIDs(t *testing.T, what, h string) {
	t.Helper()
	seen := map[string]bool{}
	for _, m := range instanceIDAttr.FindAllStringSubmatch(h, -1) {
		if seen[m[1]] {
			t.Errorf("%s: id %q renders twice", what, m[1])
			return
		}
		seen[m[1]] = true
	}
}
func assertValidIDRefs(t *testing.T, name, h string) {
	t.Helper()
	for _, ref := range refIDAttr.FindAllStringSubmatch(h, -1) {
		for _, id := range strings.Fields(ref[1]) {
			if !strings.Contains(h, ` id="`+id+`"`) {
				t.Errorf("%s: reference names missing id %q", name, id)
			}
		}
	}
}
func TestRatingChoiceIDsDeriveFromID(t *testing.T) {
	ctx := render.WithIDScope(context.Background())
	h := string(Rating(RatingProps{Name: "stars", ID: "filter-stars", Label: "Stars", Max: 3, Ctx: ctx}, nil)) +
		string(Rating(RatingProps{Name: "stars", ID: "edit-stars", Label: "Stars", Max: 3, Ctx: ctx}, nil))
	assertUniqueIDs(t, "two IDed ratings", h)
	for _, id := range []string{"filter-stars-1", "filter-stars-3", "edit-stars-1", "edit-stars-3"} {
		hasAll(t, h, ` id="`+id+`"`, ` for="`+id+`"`)
	}
	hasNone(t, h, `id="stars-1"`)
	hasAll(t, Rating(RatingProps{Name: "stars", Label: "Stars", Max: 2}, nil), ` id="stars-2"`)
}
func TestFormControlIDsAreUniqueAcrossInstances(t *testing.T) {
	one, ten := 1, 10
	cases := map[string]func(context.Context) render.HTML{
		"MultiSelect": func(ctx context.Context) render.HTML {
			return MultiSelect(MultiSelectProps{Name: "tags", Label: "Tags", Ctx: ctx, Options: []MultiSelectOption{{Value: "a", Label: "A"}, {Value: "b", Label: "B"}}}, nil)
		},
		"Rating": func(ctx context.Context) render.HTML {
			return Rating(RatingProps{Name: "stars", Label: "Stars", Max: 3, Ctx: ctx}, nil)
		},
		"NumberInput": func(ctx context.Context) render.HTML {
			return NumberInput(NumberInputProps{Name: "qty", Label: "Quantity", Help: "Whole units", Error: "Too many", Min: &one, Max: &ten, Ctx: ctx}, nil)
		},
		"Slider": func(ctx context.Context) render.HTML {
			return Slider(SliderProps{Name: "vol", Label: "Volume", ShowValue: true, Ctx: ctx}, nil)
		},
		"RangeSlider": func(ctx context.Context) render.HTML {
			return RangeSlider(RangeSliderProps{Name: "price", Label: "Price", ShowValue: true, Ctx: ctx}, nil)
		},
		"TagInput": func(ctx context.Context) render.HTML {
			return TagInput(TagInputProps{Name: "topics", Label: "Topics", Help: "One word each", Ctx: ctx}, nil)
		},
	}
	for name, f := range cases {
		alone := string(f(render.WithIDScope(context.Background())))
		ctx := render.WithIDScope(context.Background())
		twice := string(f(ctx)) + string(f(ctx))
		assertUniqueIDs(t, name+" twice", twice)
		if plain := string(f(nil)); plain != alone {
			t.Errorf("%s: one instance in scope differs from no Ctx", name)
		}
		assertValidIDRefs(t, name, twice)
	}
}
func TestTagInputIDNotRepeated(t *testing.T) {
	h := string(TagInput(TagInputProps{ID: "topics", Name: "topics", Label: "Topics"}, nil))
	if n := strings.Count(h, ` id="topics"`); n != 1 {
		t.Fatalf(`id="topics" count = %d`, n)
	}
	field := regexp.MustCompile(`<input[^>]*data-hui-tag-input-field[^>]*>`).FindString(h)
	m := regexp.MustCompile(` id="([^"]+)"`).FindStringSubmatch(field)
	if m == nil || !regexp.MustCompile(`<label[^>]* for="`+regexp.QuoteMeta(m[1])+`"`).MatchString(h) {
		t.Fatalf("label does not name draft field: %s", h)
	}
}
func TestTagInputHelpDescribesTheField(t *testing.T) {
	for _, id := range []string{"", "labels"} {
		h := string(TagInput(TagInputProps{Name: "labels", ID: id, Label: "Labels", Help: "One word each, eight characters at most."}, nil))
		field := regexp.MustCompile(`<input[^>]*data-hui-tag-input-field[^>]*>`).FindString(h)
		m := regexp.MustCompile(`aria-describedby="([^"]+)"`).FindStringSubmatch(field)
		if m == nil || !strings.Contains(h, `id="`+m[1]+`">One word each`) {
			t.Fatalf("ID %q: missing Help description in %s", id, h)
		}
	}
	hasNone(t, TagInput(TagInputProps{Name: "labels", Label: "Labels"}, nil), "aria-describedby")
}

func TestMarkFlagTakesNilAttrs(t *testing.T) {
	if got := Mark(nil, "hidden"); got["hidden"] != "" || len(got) != 1 {
		t.Fatalf("Mark(nil) = %v", got)
	}
	if got := Flag(nil, "open", true); len(got) != 1 {
		t.Fatalf("Flag(nil, on) = %v", got)
	}
}

func TestOwnMarksEveryTopLevelElement(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{`<b>x</b>`, `<b data-cui-internal="">x</b>`},
		{`<a href="/x">1</a><a>2</a>`, `<a href="/x" data-cui-internal="">1</a><a data-cui-internal="">2</a>`},
		{`<span><i>inner</i></span>`, `<span data-cui-internal=""><i>inner</i></span>`},
		{`<svg viewBox="0 0 1 1"/>`, `<svg viewBox="0 0 1 1" data-cui-internal=""/>`},
		{`<input type="text"><b>x</b>`, `<input type="text" data-cui-internal=""><b data-cui-internal="">x</b>`},
		{`<b title="a > b">x</b>`, `<b title="a > b" data-cui-internal="">x</b>`},
		{`<b data-cui-internal="">x</b>`, `<b data-cui-internal="">x</b>`},
		{`<!-- <b> --><i>x</i>`, `<!-- <b> --><i data-cui-internal="">x</i>`},
		{`<style>.a>b{}</style><i>x</i>`, `<style data-cui-internal="">.a>b{}</style><i data-cui-internal="">x</i>`},
		{`text only`, `text only`},
		{``, ``},
	} {
		if got := string(Own(render.HTML(c.in))); got != c.want {
			t.Errorf("Own(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
func TestOwnedSlotNeedsEveryRootMarked(t *testing.T) {
	for _, c := range []struct {
		in   string
		want bool
	}{
		{``, false}, {`caller text`, false}, {`<b>x</b>`, false},
		{`<b data-cui-internal="">x</b>`, true},
		{`<b data-cui-internal="">x</b> <i data-cui-internal="">y</i>`, true},
		{`<b data-cui-internal="">x</b><i>y</i>`, false},
		{`<b data-cui-internal="">x</b>tail`, false},
		{`<b><i data-cui-internal="">x</i></b>`, false},
		{`<b title=" data-cui-internal">x</b>`, false},
	} {
		if got := ownedSlot(render.HTML(c.in)); got != c.want {
			t.Errorf("ownedSlot(%q) = %v, want %v", c.in, got, c.want)
		}
	}
	for _, in := range []string{`<b>x</b>`, `<b>1</b><i>2</i>`, `<svg/>`} {
		if !ownedSlot(Own(render.HTML(in))) {
			t.Errorf("ownedSlot(Own(%q)) = false", in)
		}
	}
}

func TestCardActionLeavesHeaderReachable(t *testing.T) {
	cls := Classes{PartCardHeader: "h", PartTitle: "t", PartCardAction: "a", PartCardBody: "b"}
	hasAll(t, Card(CardProps{Title: "Recent", Action: render.HTML("<b>all</b>")}, cls),
		`<div class="h"><h3 class="t" data-cui-internal="">Recent</h3>`, `<div class="a"><b>all</b></div>`, `<div class="b" data-cui-internal=""></div>`)
	hasAll(t, Card(CardProps{Title: "Recent"}, cls, render.HTML("<p>x</p>")),
		`<div class="h" data-cui-internal=""><h3 class="t">Recent</h3>`, `<div class="b"><p>x</p></div>`)
}
func TestTimelineIconLeavesMarkReachable(t *testing.T) {
	cls := Classes{PartTimelineItem: "i", PartTimelineMark: "m", PartTimelineBody: "bd"}
	hasAll(t, Timeline(TimelineProps{Events: []Event{{Title: "Edited", Icon: render.HTML("<i>p</i>")}}}, cls),
		`<li class="i">`, `<span aria-hidden="true" class="m"><i>p</i></span>`, `<div class="bd" data-cui-internal="">`)
	hasAll(t, Timeline(TimelineProps{Events: []Event{{Title: "Edited"}}}, cls), `<li class="i" data-cui-internal="">`)
}
func TestTimelineLeadLeavesTitleReachable(t *testing.T) {
	cls := Classes{PartTimelineItem: "i", PartTimelineMark: "m", PartTimelineBody: "bd", PartTimelineHead: "h", PartTimelineMeta: "mt", PartTitle: "t"}
	lead := render.HTML(`<b>dom</b> edited <a href="/r/1">INV-1</a>`)
	hasAll(t, Timeline(TimelineProps{Events: []Event{{Lead: lead, Meta: "2h ago", Icon: render.HTML("<i>p</i>")}}}, cls),
		`<li class="i">`, `<div class="bd"><div class="h"><p class="t" data-lead=""><b>dom</b> edited <a href="/r/1">INV-1</a></p><span class="mt" data-cui-internal="">2h ago</span></div>`)
	hasAll(t, Timeline(TimelineProps{Events: []Event{{Lead: lead}}}, cls),
		`<span aria-hidden="true" class="m" data-cui-internal=""></span>`, `<div class="bd"><p class="t" data-lead=""><b>dom</b>`)
	for _, e := range []Event{{Title: "x", Lead: lead}, {}} {
		mustRefuse(t, "invalid event", func() { Timeline(TimelineProps{Events: []Event{e}}, cls) })
	}
}

func TestBindLandsOnTheNamedPartOnly(t *testing.T) {
	got := Card(CardProps{Title: "CPU", Parts: Parts{Binds: Binds{PartCardHeader: {Signal: "cpu"}}}}, nil, render.HTML("<p>41%</p>"))
	hasAll(t, got, `data-cui-signal="cpu"`, `data-cui-signal-mode="text"`)
	if n := count(got, "data-cui-signal="); n != 1 {
		t.Errorf("binding landed %d times", n)
	}
	hasNone(t, got, "data-cui-signal-attr")
}
func TestBindAttrModeNamesItsAttribute(t *testing.T) {
	got := Card(CardProps{Title: "CPU", Parts: Parts{Binds: Binds{PartCardBody: {Signal: "busy", Mode: "attr", Attr: "title"}}}}, nil, render.HTML("<p>x</p>"))
	hasAll(t, got, `data-cui-signal-mode="attr"`, `data-cui-signal-attr="title"`)
}
func TestBindRefusesWhatTheRuntimeWouldRefuse(t *testing.T) {
	for _, c := range []struct {
		bind Bind
		want string
	}{
		{Bind{}, "needs a Signal"},
		{Bind{Signal: "__proto__"}, "reserved"},
		{Bind{Signal: "s", Mode: "innerText"}, "must be text, html or attr"},
		{Bind{Signal: "s", Mode: "attr"}, "needs the Attr"},
		{Bind{Signal: "s", Attr: "title"}, "takes no Attr"},
		{Bind{Signal: "s", Mode: "attr", Attr: "onclick"}, "may not write onclick"},
		{Bind{Signal: "s", Mode: "attr", Attr: "style"}, "may not write style"},
		{Bind{Signal: "s", Mode: "attr", Attr: "data-cui-rpc"}, "may not write data-cui-rpc"},
		{Bind{Signal: "s"}, "not a fillable part"},
		{Bind{Signal: "s", Mode: "html"}, "not a fillable part"},
		{Bind{Signal: "s", Mode: "attr", Attr: "aria-pressed"}, "the runtime owns it"},
		{Bind{Signal: "s", Mode: "attr", Attr: "aria-busy"}, "the runtime owns it"},
		{Bind{Signal: "s", Mode: "attr", Attr: "aria-live"}, "the runtime owns it"},
		{Bind{Signal: "s", Mode: "attr", Attr: "aria-invalid"}, "the runtime owns it"},
		{Bind{Signal: "s", Mode: "attr", Attr: "aria-expanded"}, "the runtime owns it"},
		{Bind{Signal: "s", Mode: "attr", Attr: "aria-current"}, "the runtime owns it"},
		{Bind{Signal: "s", Mode: "attr", Attr: "hidden"}, "the runtime owns it"},
		{Bind{Signal: "s", Mode: "attr", Attr: "disabled"}, "the runtime owns it"},
		{Bind{Signal: "s", Mode: "attr", Attr: "data-state"}, "the runtime owns it"},
		{Bind{Signal: "s", Mode: "attr", Attr: "data-hui-when"}, "the runtime owns it"},
	} {
		mustPanic(t, c.want, func() {
			Card(CardProps{Title: "x", Parts: Parts{Binds: Binds{PartCardBody: c.bind}}}, nil, render.HTML("<p>x</p>"))
		})
	}
}
func TestButtonActionAdmitsLocalSignalMutations(t *testing.T) {
	hasAll(t, Button(ButtonProps{Label: "+", Action: map[string]string{"data-cui-signal-inc": "count:5"}}, nil), `data-cui-signal-inc="count:5"`)
	hasNone(t, Button(ButtonProps{Label: "+", ExtraAttrs: map[string]string{"data-cui-signal-inc": "count"}}, nil), "data-cui-signal-inc")
	mustRefuse(t, "signal binding as action", func() { Button(ButtonProps{Label: "x", Action: map[string]string{"data-cui-signal": "count"}}, nil) })
}

func TestCheckSelectorRefusesBrokenValues(t *testing.T) {
	for _, sel := range []string{"", "#a\r\nb", "#a < b"} {
		mustRefuse(t, sel, func() { checkSelector("Rail", "ObserveSelector", sel) })
	}
	checkSelector("Rail", "ObserveSelector", `main section[id]:not([data-skip])`)
}
func TestCheckFragmentIDRefusesBrokenValues(t *testing.T) {
	for _, id := range []string{"", "ov\rerview", "#overview", "a<b", `"a"`, "two words"} {
		mustRefuse(t, id, func() { checkFragmentID("Rail", "Anchor", id) })
	}
	checkFragmentID("Rail", "Anchor", "overview-2")
}
func TestCheckStorageKeyRefusesBrokenValues(t *testing.T) {
	for _, key := range []string{"", " ", "\r\n"} {
		mustRefuse(t, key, func() { checkStorageKey("Disclosure", key) })
	}
	checkStorageKey("Disclosure", "nav.section.open")
}
func TestCheckEnumRefusesValuesOutsideTheSet(t *testing.T) {
	mustRefuse(t, "outside set", func() { checkEnum("Menu", "Position", "diagonal", "bottom-start", "bottom-end") })
	checkEnum("Menu", "Position", "bottom-start", "bottom-start", "bottom-end")
}
func TestCheckNoDuplicateIDsRefusesARepeatedID(t *testing.T) {
	mustRefuse(t, "duplicate", func() { checkNoDuplicateIDs("Menu", []string{"a", "b", "a"}) })
	checkNoDuplicateIDs("Menu", []string{"a", "b", "c"})
}
func TestCheckLabelRefusesWhitespaceOnlyLabels(t *testing.T) {
	for _, label := range []string{"", " ", "\t\n "} {
		mustRefuse(t, label, func() { checkLabel("Rail", "Label", label) })
	}
	checkLabel("Rail", "Label", "Getting started")
	checkLabel("Rail", "Label", "Sea\rch")
}
func TestSafeRefusesInlineHandlerKeys(t *testing.T) {
	got := Safe(html.Attrs{"onclick": "alert(1)", "ONLOAD": "alert(2)", "on": "bare", "data-ok": "kept"})
	if len(got) != 1 || got["data-ok"] != "kept" {
		t.Errorf("Safe = %v", got)
	}
}

func TestTableCaptionIDsDifferForDifferentNonLatinCaptions(t *testing.T) {
	cols := []Column{{Key: "n", Header: "N"}}
	idRe := regexp.MustCompile(`<caption id="([^"]+)"`)
	ia := idRe.FindStringSubmatch(string(Table(TableProps{Caption: "Заказы", Columns: cols}, nil)))
	ib := idRe.FindStringSubmatch(string(Table(TableProps{Caption: "Клиенты", Columns: cols}, nil)))
	if ia == nil || ib == nil || ia[1] == ib[1] {
		t.Fatalf("caption ids collided or missing: %v vs %v", ia, ib)
	}
}
func TestFieldsetAndSectionSlugIDsDifferForNonLatinTitles(t *testing.T) {
	descRe := regexp.MustCompile(`aria-describedby="([^"]+)"`)
	fa := string(Fieldset(FieldsetProps{Legend: "Уведомления", Description: "a"}, nil))
	fb := string(Fieldset(FieldsetProps{Legend: "Доступ", Description: "b"}, nil))
	if descRe.FindStringSubmatch(fa)[1] == descRe.FindStringSubmatch(fb)[1] {
		t.Error("fieldsets share description id")
	}
	lbRe := regexp.MustCompile(`aria-labelledby="([^"]+)"`)
	sa := string(Section(SectionProps{Title: "概要"}, nil))
	sb := string(Section(SectionProps{Title: "設定"}, nil))
	if lbRe.FindStringSubmatch(sa)[1] == lbRe.FindStringSubmatch(sb)[1] {
		t.Error("sections share heading id")
	}
}
func TestNoEnumeratedAttributeRendersEmpty(t *testing.T) {
	for _, sp := range Specs() {
		for _, c := range sp.Cases(Kit{}) {
			if m := emptyEnumeratedAttr.FindString(string(c.HTML)); m != "" {
				t.Errorf("%s / %s renders%s", sp.Name, c.Name, m)
			}
		}
	}
}

// --- Sweep Forms ---

func TestSweepFormsFormDefaultsToPostAndKeepsItsNativeTarget(t *testing.T) {
	hasAll(t, Form(FormProps{Action: "/apps"}, nil), `method="post"`)
	hasAll(t, Form(FormProps{Action: "/apps", Request: Action{"data-cui-rpc": "/apps/1", "data-cui-rpc-method": "PUT"}}, nil),
		`method="post"`, `action="/apps"`, `data-cui-rpc-method="PUT"`)
	hasAll(t, Form(FormProps{Action: "/apps", Method: "get", Island: Island{Endpoint: "/island/apps", Signal: "apps"}}, nil),
		`method="get"`, `data-cui-rpc-method="GET"`)
	hasAll(t, Form(FormProps{Action: "/apps", NoValidate: true}, nil), "novalidate")
}
func TestSweepFormsLeaveGuardAttrsNeedTheGuard(t *testing.T) {
	hasAll(t, Form(FormProps{Action: "/x", LeaveGuard: "Unsaved.", LeaveGuardTitle: "Discard?", LeaveGuardAccept: "Discard"}, nil),
		`data-hui-leave-guard=""`, `data-hui-leave-guard-message="Unsaved."`, `data-hui-leave-guard-title="Discard?"`, `data-hui-leave-guard-accept="Discard"`)
	hasNone(t, Form(FormProps{Action: "/x", LeaveGuardTitle: "Discard?", LeaveGuardAccept: "Discard"}, nil), "data-hui-leave-guard")
	hasNone(t, Form(FormProps{Action: "/x", LeaveGuard: "Unsaved."}, nil), "leave-guard-title", "leave-guard-accept")
}
func TestSweepFormsRequestRefusesBadValues(t *testing.T) {
	for name, a := range map[string]Action{
		"empty rpc":              {"data-cui-rpc": ""},
		"cross-origin rpc":       {"data-cui-rpc": "https://evil.example/x"},
		"unknown method":         {"data-cui-rpc": "/x", "data-cui-rpc-method": "post"},
		"empty signal":           {"data-cui-rpc": "/x", "data-cui-rpc-signal": ""},
		"empty navigate":         {"data-cui-rpc": "/x", "data-cui-rpc-navigate": ""},
		"cross-origin navigate":  {"data-cui-rpc": "/x", "data-cui-rpc-navigate": "//evil.example/"},
		"empty open":             {"data-cui-rpc": "/x", "data-cui-rpc-open": ""},
		"empty refresh":          {"data-cui-rpc": "/x", "data-cui-rpc-refresh": ""},
		"trigger other":          {"data-cui-rpc": "/x", "data-cui-rpc-trigger": "change"},
		"empty debounce":         {"data-cui-rpc": "/x", "data-cui-rpc-debounce-ms": ""},
		"debounce not a number":  {"data-cui-rpc": "/x", "data-cui-rpc-debounce-ms": "1.5"},
		"empty toast":            {"data-cui-rpc": "/x", "data-cui-rpc-success-toast": ""},
		"empty confirm":          {"data-cui-rpc": "/x", "data-cui-confirm": ""},
		"empty mount":            {"data-action-mount": ""},
		"mount with space":       {"data-action-mount": "a b"},
		"mount with control":     {"data-action-mount": "a\x7f"},
		"static body":            {"data-cui-rpc": "/x", "data-cui-rpc-body": `{"a":1}`},
		"decoration":             {"data-cui-rpc": "/x", "class": "x"},
		"two spellings of a key": {"data-cui-rpc": "/x", "DATA-CUI-RPC": "/y"},
	} {
		mustRefuse(t, "Form Request "+name, func() { Form(FormProps{Action: "/x", Request: a}, nil) })
	}
}
func TestSweepFormsRequestAdmitsItsVocabularyFolded(t *testing.T) {
	got := Form(FormProps{Action: "/x", Request: Action{
		"DATA-CUI-RPC": "/x", "data-cui-rpc-method": "PATCH", "data-cui-rpc-signal": "s",
		"data-cui-rpc-navigate": "/done", "data-cui-rpc-open": "w", "data-cui-rpc-refresh": "p",
		"data-cui-rpc-close": "", "data-cui-rpc-reset": "", "data-cui-rpc-trigger": "input",
		"data-cui-rpc-debounce-ms": "250", "data-cui-rpc-success-toast": "Saved", "data-cui-confirm": "Sure?",
		"data-action-mount": "mountIt",
	}}, nil)
	hasAll(t, got, `data-cui-rpc="/x"`, `data-cui-rpc-method="PATCH"`, `data-cui-rpc-signal="s"`,
		`data-cui-rpc-navigate="/done"`, `data-cui-rpc-open="w"`, `data-cui-rpc-refresh="p"`, "data-cui-rpc-close",
		"data-cui-rpc-reset", `data-cui-rpc-trigger="input"`, `data-cui-rpc-debounce-ms="250"`,
		`data-cui-rpc-success-toast="Saved"`, `data-cui-confirm="Sure?"`, `data-action-mount="mountIt"`)
	hasNone(t, got, "DATA-CUI-RPC")
}
func TestSweepFormsFieldRefusesALabelThatNamesNothing(t *testing.T) {
	ctl := func(c FieldControl) render.HTML { return Input(InputProps{Name: "n", ID: c.ID}, nil) }
	refuse(t, "Label", func() { Field(FieldProps{For: "n"}, nil, ctl) })
	refuse(t, "For", func() { Field(FieldProps{Label: "Name"}, nil, ctl) })
}
func TestSweepFormsFieldMarksItsHooksAndRequiredLabel(t *testing.T) {
	var seen FieldControl
	got := string(Field(FieldProps{Label: "Name", For: "n", Required: true, Error: "Enter a name.", Hint: "Letters only."}, nil,
		func(c FieldControl) render.HTML { seen = c; return Input(InputProps{Name: "n", ID: c.ID}, nil) }))
	if !strings.HasPrefix(got, "<div data-hui-field") {
		t.Errorf("field root missing data-hui-field: %s", got)
	}
	hasAll(t, got, `data-required="" for="n">Name</label>`, `data-hui-field-error="" id="n-error">Enter a name.</p>`, `id="n-hint">Letters only.</p>`)
	hasNone(t, got, `role="alert"`)
	l, h, c, e := strings.Index(got, "</label>"), strings.Index(got, "Letters only."), strings.Index(got, "<input"), strings.Index(got, "Enter a name.")
	if !(l < h && h < c && c < e) {
		t.Errorf("field order wrong: %s", got)
	}
	if !seen.Invalid || !seen.Required || seen.ID != "n" {
		t.Errorf("control state wrong: %+v", seen)
	}
}
func TestSweepFormsReservedErrorNodeIsWiredAndEmpty(t *testing.T) {
	var seen FieldControl
	got := Field(FieldProps{Label: "Token", For: "tok", Hint: "From the dashboard.", ReserveError: true}, nil,
		func(c FieldControl) render.HTML { seen = c; return Input(InputProps{Name: "tok", ID: c.ID}, nil) })
	if seen.DescribedBy != "tok-error tok-hint" || seen.Invalid {
		t.Errorf("reserved error control state = %+v", seen)
	}
	hasAll(t, got, `<input id="tok" name="tok" type="text"><p data-cui-internal="" data-hui-field-error="" id="tok-error"></p>`)
	set := Field(FieldProps{Label: "Token", For: "tok", Error: "Bad.", ReserveError: true}, nil,
		func(c FieldControl) render.HTML { return Input(InputProps{Name: "tok", ID: c.ID}, nil) })
	if n := count(set, `id="tok-error"`); n != 1 {
		t.Errorf("error node count = %d, want 1", n)
	}
}
func TestSweepFormsInputTypeDefaultsToText(t *testing.T) {
	hasAll(t, Input(InputProps{Name: "q"}, nil), `type="text"`)
	hasAll(t, Input(InputProps{Name: "q", Type: "email"}, nil), `type="email"`)
}
func TestSweepFormsInputOwnedBoundsBeatExtra(t *testing.T) {
	got := Input(InputProps{Name: "n", Type: "number", Extra: html.Attrs{"max": "999", "min": "-5"}, Owned: html.Attrs{"max": "10", "min": ""}}, nil)
	hasAll(t, got, `max="10"`, `min="-5"`)
	hasNone(t, got, `max="999"`)
	for _, k := range []string{"pattern", "class", "maxlength"} {
		refuse(t, "Owned", func() { Input(InputProps{Name: "n", Owned: html.Attrs{k: "1"}}, nil) })
	}
}
func TestSweepFormsTextareaHooksAndRows(t *testing.T) {
	hasAll(t, Textarea(TextareaProps{Name: "b", Autogrow: true, JSON: "Enter\x00 valid JSON", Rows: 4}, nil),
		"data-cui-autogrow", `data-hui-json="Enter valid JSON"`, `rows="4"`)
	plain := Textarea(TextareaProps{Name: "b", Value: "body"}, nil)
	hasNone(t, plain, "rows=", "data-cui-autogrow", "value=")
	hasAll(t, plain, ">body</textarea>")
}
func TestSweepFormsSelectPlaceholderIsAPrompt(t *testing.T) {
	opts := []Option{{Value: "", Label: "Any"}, {Value: "a", Label: "A", ExtraAttrs: html.Attrs{"value": "evil", "selected": "", "disabled": "", "lang": "en"}}}
	got := Select(SelectProps{Name: "s", Placeholder: "Pick one", Options: opts}, nil)
	hasAll(t, got, `disabled="" selected="" value="">Pick one</option>`, `<option data-cui-internal="" lang="en" value="a">A</option>`)
	if n := count(got, "selected"); n != 1 {
		t.Errorf("selected count = %d, want 1", n)
	}
	hasAll(t, Select(SelectProps{Name: "s", Placeholder: "Pick one", Selected: "a", Options: opts[1:]}, nil), `disabled="" value="">Pick one</option>`)
	hasAll(t, Select(SelectProps{Name: "s", Options: opts[:1]}, nil), `selected="" value="">Any</option>`)
}
func TestSweepFormsPasswordWiresTheInputNotTheShell(t *testing.T) {
	shell, rest, _ := strings.Cut(string(Password(PasswordProps{Name: "pw", ID: "pw", Invalid: true, Extra: html.Attrs{"autocomplete": "current-password"}}, nil)), "<input")
	if shell != `<div data-hui-affix="" data-invalid="">` {
		t.Errorf("shell = %q", shell)
	}
	input, _, _ := strings.Cut(rest, ">")
	hasAll(t, input, `autocomplete="current-password"`, `id="pw"`, `aria-invalid="true"`, `type="password"`)
}
func TestSweepFormsColorUnpickableValueIsKeptAndMarked(t *testing.T) {
	got := Color(ColorProps{Name: "accent", ID: "accent", Value: "var(--brand)"}, nil)
	hasAll(t, got, `type="color" value="#000000"`, `type="text" value="var(--brand)"`, `data-hui-affix="" data-hui-color="" data-invalid=""`, `id="accent-picker" tabindex="-1" type="color"`)
	hasNone(t, Color(ColorProps{Name: "accent"}, nil), "data-invalid")
}
func TestSweepFormsChoiceAndSwitchCarryTheChoiceHook(t *testing.T) {
	for name, got := range map[string]render.HTML{
		"Choice": Choice(ChoiceProps{Type: "checkbox", Name: "c", Label: "C"}, nil),
		"Switch": Switch(SwitchProps{Name: "s", Label: "S"}, nil),
	} {
		if !strings.HasPrefix(string(got), "<label data-hui-choice") {
			t.Errorf("%s root missing data-hui-choice: %s", name, got)
		}
	}
}
func TestSweepFormsRequiredGroupMarksItsLegend(t *testing.T) {
	hasAll(t, Group(GroupProps{Legend: "Plan", Required: true}, nil), `data-required="">Plan</legend>`)
	hasNone(t, Group(GroupProps{Legend: "Plan"}, nil), "data-required")
	refuse(t, "Legend", func() { Group(GroupProps{}, nil) })
}
func TestSweepFormsSummaryKeepsItsRoleAndTitle(t *testing.T) {
	got := ValidationSummary(ValidationSummaryProps{ID: "e", ExtraAttrs: html.Attrs{"role": "status", "tabindex": "0"},
		Errors: []FieldError{{For: "n", Message: "Enter a name."}}}, nil)
	hasAll(t, got, `role="alert"`, `tabindex="-1"`, `aria-labelledby="e-title"`, `<h2 data-cui-internal="" id="e-title">There is a problem</h2>`)
	mustRefuse(t, "FieldError without Message", func() { ValidationSummary(ValidationSummaryProps{ID: "e", Errors: []FieldError{{For: "n"}}}, nil) })
}
func TestSweepFormsTimelineEventNeedsOneHeadline(t *testing.T) {
	mustRefuse(t, "no events", func() { Timeline(TimelineProps{}, nil) })
	mustRefuse(t, "neither Title nor Lead", func() { Timeline(TimelineProps{Events: []Event{{}}}, nil) })
	mustRefuse(t, "both Title and Lead", func() { Timeline(TimelineProps{Events: []Event{{Title: "t", Lead: "<b>l</b>"}}}, nil) })
}
func TestSweepFormsFileUploadRefusesWhatItCannotLabel(t *testing.T) {
	refuse(t, "Name", func() { FileUpload(FileUploadProps{ID: "u", Label: "L"}, nil) })
	refuse(t, "ID", func() { FileUpload(FileUploadProps{Name: "u", Label: "L"}, nil) })
	refuse(t, "Label", func() { FileUpload(FileUploadProps{Name: "u", ID: "u"}, nil) })
	got := FileUpload(FileUploadProps{Name: "u", ID: "u", Label: "L", ExtraAttrs: html.Attrs{"type": "text", "name": "x"}}, nil)
	hasAll(t, got, `name="u"`, `data-hui-drop-one="`, `data-hui-drop-many="`)
	hasNone(t, got, `type="text"`)
}

// --- Sweep Core, LayerPrefix, Budget, Promises ---

func TestSweepCoreSafeRefusesEveryReservedKey(t *testing.T) {
	extra := html.Attrs{"data-testid": "kept"}
	for _, k := range []string{"STYLE", "onclick", "data-behavior", "Data-Island", "data-widget", "Data-Component",
		"DATA-BIND", "data-action", "data-hui-x", "data-cui-x", "data-fui-x", "data-action-run", "data-param-id", "data-kiln-x"} {
		extra[k] = "v"
	}
	if got := Safe(extra); len(got) != 1 || got["data-testid"] != "kept" {
		t.Errorf("Safe = %v", got)
	}
	if got := allowedPartAttrs(extra); len(got) != 1 || got["data-testid"] != "kept" {
		t.Errorf("allowedPartAttrs = %v", got)
	}
	for _, k := range []string{"STYLE", "Data-Widget", "ONCLICK", "DATA-CUI-RPC"} {
		if !refused(k) {
			t.Errorf("refused(%q) = false", k)
		}
	}
}
func TestSweepCoreSafeDropsOwnedKeysUnderAnySpelling(t *testing.T) {
	if got := Safe(html.Attrs{"role": "x", "Aria-Label": "y", "data-ok": "1"}, "ROLE", "aria-label"); len(got) != 1 || got["data-ok"] != "1" {
		t.Errorf("Safe = %v", got)
	}
}
func TestSweepCoreMergeLaterWins(t *testing.T) {
	a := html.Attrs{"role": "a", "x": "1"}
	got := Merge(a, html.Attrs{"role": "b"})
	if got["role"] != "b" || got["x"] != "1" || a["role"] != "a" {
		t.Errorf("Merge = %v, a = %v", got, a)
	}
}
func TestSweepCoreDescribeNeedsAnID(t *testing.T) {
	if d, h, e := Describe("", "hint", "err"); d != "" || h != "" || e != "" {
		t.Errorf("Describe empty = %q %q %q", d, h, e)
	}
	if d, h, e := Describe("f", "hint", "err"); d != "f-error f-hint" || h != "f-hint" || e != "f-error" {
		t.Errorf("Describe(f) = %q %q %q", d, h, e)
	}
}
func TestSweepCoreBindRefusesAFoldedRuntimeAttr(t *testing.T) {
	for _, a := range []string{"ARIA-PRESSED", "Hidden", "DATA-HUI-REVEAL"} {
		t.Run(a, func(t *testing.T) {
			refuse(t, "the runtime owns", func() { Bind{Signal: "s", Mode: "attr", Attr: a}.attrs() })
		})
	}
}
func TestSweepCorePartAttrsStoreKeysFolded(t *testing.T) {
	got := Box{Over: PartAttrs{PartRoot: {"DATA-TESTID": "x"}}}.El("div", PartRoot, nil)
	hasAll(t, got, `data-testid="x"`)
	hasNone(t, got, "DATA-TESTID")
}
func TestSweepCoreComponentAttrsBeatPartAttrs(t *testing.T) {
	got := Box{Over: PartAttrs{PartRoot: {"ROLE": "presentation", "class": "mine"}}}.El("div", PartRoot, html.Attrs{"role": "dialog", "class": "own"})
	hasAll(t, got, `role="dialog"`, `class="own mine"`)
}
func TestSweepCoreIslandTriggerNeedsAMethod(t *testing.T) {
	refuse(t, "method", func() { fixtureIsland.attrs("/apps", "") })
}
func TestSweepCoreIslandEndpointDropsItsFragment(t *testing.T) {
	if got := (Island{Endpoint: "/island/apps#top", Signal: "apps"}).attrs("/apps?page=2", "GET")["data-cui-rpc"]; got != "/island/apps?page=2" {
		t.Errorf("data-cui-rpc = %q", got)
	}
}
func TestSweepCoreFilledNeedsContent(t *testing.T) {
	b := Box{Slots: Slots{PartFooter: "", PartBody: "<p>x</p>"}}
	if b.Filled(PartFooter) || !b.Filled(PartBody) || b.Filled(PartHeader) {
		t.Error("Filled mismatch")
	}
}
func checkNonFillableParts(t *testing.T, sp Spec) {
	t.Helper()
	for _, p := range sp.Anatomy {
		if !slices.Contains(sp.Fillable, p) && strings.Contains(string(sp.WithParts(nil, Parts{Slots: Slots{p: "<i>sweep-slot</i>"}})), "sweep-slot") {
			t.Errorf("%s fills non-fillable part %q", sp.Name, p)
		}
	}
}
func TestSweepCoreASlotFillsOnlyAFillablePart(t *testing.T) {
	for _, sp := range Specs() {
		if sp.WithParts != nil {
			checkNonFillableParts(t, sp)
		}
	}
}
func TestSweepCoreOwnSkipsRawTextBodies(t *testing.T) {
	for in, want := range map[string]string{
		`<style>a<b{}</style><i>x</i>`:     `<style data-cui-internal="">a<b{}</style><i data-cui-internal="">x</i>`,
		`<script>a<b</script><i>x</i>`:     `<script data-cui-internal="">a<b</script><i data-cui-internal="">x</i>`,
		`<textarea><b></textarea><i>x</i>`: `<textarea data-cui-internal=""><b></textarea><i data-cui-internal="">x</i>`,
	} {
		if got := string(Own(render.HTML(in))); got != want {
			t.Errorf("Own(%q) = %q, want %q", in, got, want)
		}
	}
}
func TestSweepCoreRegisterRefusesAnEmptyOrRepeatedName(t *testing.T) {
	t.Run("empty", func(t *testing.T) { refuse(t, "no name", func() { Register(Spec{}) }) })
	t.Run("repeated", func(t *testing.T) { refuse(t, "two specs", func() { Register(Spec{Name: "Badge"}) }) })
}
func TestSweepCoreKitWithoutResolverIsUnstyled(t *testing.T) {
	if k := (Kit{Classes: Classes{PartRoot: "own"}}); k.For("Button") != nil || k.Variant("Alert", "danger") != nil {
		t.Error("Kit with no resolver dressed child")
	}
	if NewKit(Classes{PartRoot: "own"}, nil).For("Button") != nil {
		t.Error("NewKit with nil resolver dressed child")
	}
}

type sweepCoreKey struct{}

func TestSweepCoreForRequestLeavesTheProbeAlone(t *testing.T) {
	prev := stringsProbe
	stringsProbe = ProbeStrings()
	t.Cleanup(func() { stringsProbe = prev })
	ctx := context.WithValue(context.Background(), sweepCoreKey{}, 1)
	var w *Strings
	if got := w.ForRequest(ctx); got.ctx != ctx || stringsProbe.ctx != nil {
		t.Error("ForRequest mutated probe or lost ctx")
	}
}
func TestSweepCoreInstanceIDKeepsExplicitAndSuffixesDerived(t *testing.T) {
	ctx := render.WithIDScope(context.Background())
	for _, c := range []struct{ explicit, derived, want string }{
		{"", "tags", "tags"}, {"tags", "x", "tags"}, {"own", "x", "own"}, {"", "own", "own-2"},
	} {
		if got := instanceID(ctx, c.explicit, c.derived, "-hint"); got != c.want {
			t.Errorf("instanceID(%q, %q) = %q, want %q", c.explicit, c.derived, got, c.want)
		}
	}
	if got := instanceID(ctx, "", "fam", "-hint"); got != "fam" {
		t.Errorf("instanceID fam = %q", got)
	}
	if got := render.UniqueID(ctx, "fam-hint"); got != "fam-hint-2" {
		t.Errorf("fam-hint = %q, want fam-hint-2", got)
	}
}
func TestSweepCoreBehaviorReplaysColdSortAndPageClicks(t *testing.T) {
	e, ok := uiregistry.LookupBehavior(BehaviorName)
	if !ok {
		t.Fatalf("%q not registered", BehaviorName)
	}
	for _, sel := range []string{"[data-hui-table-sort]", "[data-hui-page]"} {
		if !slices.ContainsFunc(e.Interactions, func(in uiregistry.Interaction) bool { return in.Event == "click" && in.Selector == sel }) {
			t.Errorf("cold click on %s not retained", sel)
		}
	}
	if !slices.Contains(e.Requires, "action") {
		t.Error("module does not require action")
	}
}

func TestHeadlessNamesNoKitVocabulary(t *testing.T) {
	js, err := filepath.Glob("*.js")
	if err != nil || len(js) == 0 {
		t.Fatalf("glob *.js: %v (len=%d)", err, len(js))
	}
	if res, err := check.LintLayerPrefixJS(js...); err != nil {
		t.Fatal(err)
	} else if res.HasErrors() {
		t.Errorf("JS layer prefix:\n%s", strings.TrimSpace(res.Error()))
	}
	if res, err := check.LintLayerPrefixGo("."); err != nil {
		t.Fatal(err)
	} else if res.HasErrors() {
		t.Errorf("Go layer prefix:\n%s", strings.TrimSpace(res.Error()))
	}
	vdir := t.TempDir()
	if err := os.WriteFile(filepath.Join(vdir, "vacuity.js"), []byte("(function(){ const w = document.createElement('div'); w.className = 'fui-notification fui-notification--' + v; })();\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if res, err := check.LintLayerPrefixJS(vdir); err != nil {
		t.Fatal(err)
	} else if !res.HasErrors() {
		t.Error("VACUITY: LintLayerPrefixJS did not fire")
	}
}

func behaviorGzipSize(t *testing.T, file string) int {
	t.Helper()
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("read %s: %v", file, err)
	}
	var buf bytes.Buffer
	w, err := gzip.NewWriterLevel(&buf, gzip.DefaultCompression)
	if err != nil {
		t.Fatalf("gzip writer: %v", err)
	}
	if _, err := w.Write([]byte(minify.Minify(string(raw)))); err != nil {
		t.Fatalf("gzip write: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Len()
}
func TestBehaviorModuleSizeBudgets(t *testing.T) {
	for _, tc := range []struct {
		name, file string
		budget     int
	}{
		{TreeBehaviorName, "tree.js", 1536},
		{MultiSelectBehaviorName, "multiselect.js", 1024},
		{CopyBehaviorName, "copy.js", 1024},
		{DatePickerBehaviorName, "datepicker.js", 2944},
		{ComboboxBehaviorName, "combobox.js", 2664},
	} {
		got := behaviorGzipSize(t, tc.file)
		t.Logf("%s (%s) gzip = %d bytes (budget %d)", tc.name, tc.file, got, tc.budget)
		if got > tc.budget {
			t.Errorf("%s gzip = %d bytes — exceeds %d", tc.name, got, tc.budget)
		}
	}
}

func TestBadgeMeansWhatItsLabelSays(t *testing.T) {
	got := Badge(BadgeProps{Label: "restarting"}, Classes{PartRoot: "ds-badge ds-badge--warning"})
	hasAll(t, got, ">restarting<")
	if words := strings.TrimSpace(regexp.MustCompile(`<[^>]*>`).ReplaceAllString(string(got), "")); words != "restarting" {
		t.Errorf("badge reads %q", words)
	}
}
func TestColorSwatchAndTextCarryOneValue(t *testing.T) {
	got := Color(ColorProps{Name: "accent", Value: "#0EA5E9"}, nil)
	if count(got, `value="#0EA5E9"`) != 2 || count(got, `name="accent"`) != 1 {
		t.Errorf("color pair mismatch: %s", got)
	}
}
func TestTextareaIsNamedByItsFieldWiring(t *testing.T) {
	got := Field(FieldProps{Label: "Release notes", For: "notes", Hint: "Markdown welcome"}, nil, func(c FieldControl) render.HTML {
		return Textarea(TextareaProps{Name: "notes", ID: c.ID, DescribedBy: c.DescribedBy}, nil)
	})
	hasAll(t, got, "<textarea", `for="notes"`, `aria-describedby="notes-hint"`)
}
func TestFileUploadKeepsTheInputInTheTree(t *testing.T) {
	got := FileUpload(FileUploadProps{Name: "backup", ID: "up", Label: "Drag a backup here", CTA: "choose a file", Hint: ".tar.gz up to 2 GB"}, nil)
	hasAll(t, got, `type="file"`, `id="up"`, `for="up"`)
	hasNone(t, got, "hidden", "aria-hidden")
}
func TestToolbarDoesNotClaimTheToolbarPattern(t *testing.T) {
	hasNone(t, Toolbar(ToolbarProps{}, nil, Button(ButtonProps{Label: "New app"}, nil)), `role="toolbar"`)
	hasAll(t, Toolbar(ToolbarProps{ExtraAttrs: Attrs(map[string]string{"role": "toolbar", "aria-label": "Apps"})}, nil, Button(ButtonProps{Label: "New app"}, nil)), `role="toolbar"`)
}
func TestAlertToneReachesTheClasses(t *testing.T) {
	cls := Classes{PartRoot: "alert", "root--danger": "alert--danger"}
	hasAll(t, Alert(AlertProps{Title: "Deploy failed", Tone: "danger"}, cls), `class="alert alert--danger"`)
	hasAll(t, Alert(AlertProps{Title: "Deploy failed"}, cls), `class="alert"`)
}
func TestTimelineToneJoinsTheMarkClass(t *testing.T) {
	cls := Classes{PartTimelineMark: "dot", "timeline-mark--danger": "dot--danger"}
	got := Timeline(TimelineProps{Label: "History", Events: []Event{{Title: "Build failed", Tone: "danger"}, {Title: "Started"}}}, cls)
	hasAll(t, got, `class="dot dot--danger"`, `aria-hidden="true" class="dot"></span>`)
}
func TestPartialStringsFallBackToEnglish(t *testing.T) {
	hasAll(t, Password(PasswordProps{Name: "token", Strings: &Strings{RevealShow: "Montrer"}}, nil), ">Montrer<", `aria-label="Show password"`)
}
func TestTimelineRendersRelativeTextWithoutAMachineValueAsText(t *testing.T) {
	got := Timeline(TimelineProps{Events: []Event{{Title: "Deployed", When: "3 days ago"}}}, nil)
	hasNone(t, got, "<time")
	hasAll(t, got, ">3 days ago<")
	hasAll(t, Timeline(TimelineProps{Events: []Event{{Title: "Deployed", When: "3 days ago", Machine: "2026-09-08T11:04:00Z"}}}, nil),
		`<time datetime="2026-09-08T11:04:00Z">3 days ago</time>`)
}
