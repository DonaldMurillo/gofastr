package headless

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	stdhtml "html"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/check"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime/minify"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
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
	if strconv.IntSize < 64 {
		t.Skip("every 32-bit int is exact in JavaScript")
	}
	from, past := 0, int64(1<<53+1)
	huge := Counter(CounterProps{Signal: "n", Display: true, Value: int(past), AnimateFrom: &from}, nil)
	hasNone(t, huge, "data-hui-counter-animate")
	hasAll(t, huge, ">9,007,199,254,740,993</span>")
	hasAll(t, Counter(CounterProps{Signal: "n", Display: true, Value: int(past - 2), AnimateFrom: &from}, nil), `data-hui-counter-animate=""`)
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
		// AutoHighlight + FetchOnFocus + static disabled skip + stale/pending RPC clear (TestE2E_ComboboxAutoHighlightAndFetchOnFocus): 2927 measured + 2.
		{ComboboxBehaviorName, "combobox.js", 2929},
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

const datepickerLoaded = `!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules['headless-datepicker'])`

func TestDateRangeUsesGridCalendar(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ tag, calendar string }{{"th-TH", "buddhist"}, {"fa-IR", "persian"}, {"th-TH-u-ca-gregory", "gregory"}, {"", "gregory"}} {
		t.Run(tc.tag, func(t *testing.T) {
			locale := i18n.WithContext(t.Context(), i18n.Locale{Tag: tc.tag})
			ctx := datePickerServer(t, func(month string) DatePickerProps {
				return DatePickerProps{ID: "stay", Label: "Stay", Month: "2026-11-12",
					Strings: DefaultStrings().ForRequest(locale),
					Range:   &DateRange{StartName: "arrival", EndName: "departure", Start: "2026-05-03"},
					Island:  Island{Endpoint: "/island/cal", Signal: "stay-cal"}}
			})
			chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(`[data-hui-date="2026-11-12"]`)))
			if !pollTrue(ctx, fmt.Sprintf(`document.getElementById('stay-status').textContent.includes(
				%q ? new Date('2026-05-03T00:00:00Z').toLocaleDateString(
				  %q, {dateStyle:'full', timeZone:'UTC', calendar:%q}) : '2026-05-03')`, tc.tag, tc.tag, tc.calendar)) {
				var status string
				chromedptest.MustDo(t, ctx, chromedptest.Into(&status, chromedp.Text(chromedp.CSS(`#stay-status`))))
				t.Fatalf("range announcement uses another calendar or host locale: %q", status)
			}
		})
	}
}

func TestE2E_DatePickerLocaleCalendarsPostISO(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ tag, calendar, month, year, first, firstDay, dayLabel, picked string }{
		{"th-TH", "buddhist", "มีนาคม", "2569", "2026-03-01", "1", "1 มีนาคม", "2026-03-21"},
		{"fa-IR", "persian", "فروردین", "۱۴۰۵", "2026-03-21", "۱", "۱۴۰۵ فروردین ۱, شنبه", "2026-04-02"},
	} {
		t.Run(tc.tag, func(t *testing.T) {
			locale := i18n.WithContext(t.Context(), i18n.Locale{Tag: tc.tag})
			ctx := datePickerServer(t, func(month string) DatePickerProps {
				return DatePickerProps{ID: "due", Label: "Due", Name: "due", Month: month, Today: "2026-03-21",
					Strings: DefaultStrings().ForRequest(locale), Island: Island{Endpoint: "/island/cal", Signal: "due-cal"}}
			})
			if !pollTrue(ctx, fmt.Sprintf(`(() => {
				const grid = document.querySelector('[data-hui-datepicker-grid]');
				const first = grid.querySelector('[data-hui-date]');
				const cap = document.querySelector('[data-hui-datepicker-caption]').textContent;
				return grid.dataset.huiDatepickerCalendarId === %q && first.dataset.huiDate === %q && first.textContent.trim() === %q &&
				  cap.includes(%q) && cap.includes(%q) && first.getAttribute('aria-label').includes(%q);
			})()`, tc.calendar, tc.first, tc.firstDay, tc.month, tc.year, tc.dayLabel)) {
				t.Fatalf("the grid did not render %s %s starting at %s", tc.month, tc.year, tc.first)
			}
			chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(`[data-hui-date="`+tc.picked+`"]`)))
			if !pollTrue(ctx, `document.getElementById('due-status').textContent.trim().length > 0`) {
				t.Fatal("the date selection was not announced")
			}
			chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.ID("save")))
			if !pollTrue(ctx, fmt.Sprintf(`document.getElementById('got')?.textContent === %q`, "due="+tc.picked)) {
				t.Fatalf("the selected day did not submit as %s", tc.picked)
			}
		})
	}
}

func TestE2E_DatePickerNavigatesPersianMonths(t *testing.T) {
	t.Parallel()
	locale := i18n.WithContext(t.Context(), i18n.Locale{Tag: "fa-IR"})
	ctx := datePickerServerWith(t, func(month string) DatePickerProps {
		return DatePickerProps{ID: "due", Label: "Due", Name: "due", Month: month, Today: "2026-03-21",
			Strings: DefaultStrings().ForRequest(locale), Island: Island{Endpoint: "/island/cal", Signal: "due-cal"}}
	}, 160*time.Millisecond, "")
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS(`[data-hui-date="2026-03-21"]`)), dpKey(kb.PageDown), dpKey(kb.PageDown))
	if !pollTrue(ctx, `document.activeElement.dataset.huiDate === '2026-05-22' &&
		document.querySelector('[data-hui-datepicker-caption]').textContent.includes('خرداد')`) {
		t.Fatal("two PageDown keys did not focus the first of Khordad")
	}
	chromedptest.MustDo(t, ctx, dpShiftKey(kb.PageUp))
	if !pollTrue(ctx, `document.activeElement.dataset.huiDate === '2025-05-22'`) {
		t.Fatal("Shift+PageUp did not move back one Persian year")
	}
}

func TestE2E_DatePickerPageKeysUseTheUnclippedMonth(t *testing.T) {
	t.Parallel()
	locale := i18n.WithContext(t.Context(), i18n.Locale{Tag: "fa-IR"})
	ctx := datePickerServer(t, func(month string) DatePickerProps {
		return DatePickerProps{ID: "due", Label: "Due", Name: "due", Month: orDefault(month, "0001-01-21"),
			Strings: DefaultStrings().ForRequest(locale), Island: Island{Endpoint: "/island/cal", Signal: "due-cal"}}
	})
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS(`[data-hui-date="0001-01-21"]`)), dpKey(kb.PageUp))
	if !pollTrue(ctx, `document.activeElement.dataset.huiDate === '0001-01-01'`) {
		t.Fatal("PageUp did not clamp focus to the first rendered day")
	}
	chromedptest.MustDo(t, ctx, dpKey(kb.PageDown))
	if !pollTrue(ctx, `document.activeElement.dataset.huiDate === '0001-01-31'`) {
		t.Fatal("PageDown did not preserve day eleven of the Persian month")
	}
}

func TestE2E_DatePickerPreservesKeyOrderAfterTimeout(t *testing.T) {
	t.Parallel()
	ctx := datePickerServerWith(t, func(month string) DatePickerProps {
		return DatePickerProps{ID: "due", Label: "Due", Name: "due", Month: orDefault(month, "2026-11"),
			Island: Island{Endpoint: "/island/cal", Signal: "due-cal"}}
	}, 400*time.Millisecond, "")
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS(`[data-hui-date="2026-11-15"]`)),
		dpKey(kb.PageDown), dpKey(kb.PageDown), chromedptest.EvalInto(`(() => {
			const now = Date.now;
			Date.now = () => now() + 6000;
			try {
				document.activeElement.dispatchEvent(new KeyboardEvent('keydown', {
					key: 'ArrowRight', bubbles: true, cancelable: true
				}));
			} finally {
				Date.now = now;
			}
		})()`, nil))
	if !pollTrue(ctx, `document.activeElement.dataset.huiDate === '2027-01-16'`) {
		t.Fatal("the calendar lost a key pressed after the month request timed out")
	}
}

// datePickerServer serves a page whose host form holds the picker,
// the island endpoint that answers DatePickerMonth for the asked
// month, and the form's target, which echoes what it received.
func datePickerServer(t *testing.T, props func(month string) DatePickerProps) context.Context {
	t.Helper()
	return datePickerServerWith(t, props, 0, "")
}

// datePickerServerWith is datePickerServer whose endpoint answers after
// delay, and with a 500 for the month failMonth.
func datePickerServerWith(t *testing.T, props func(month string) DatePickerProps, delay time.Duration, failMonth string) context.Context {
	t.Helper()
	page := `<form id="host" method="post" action="/submit">` +
		string(DatePicker(props(""), nil)) +
		`<button id="save" type="submit">Save</button></form>`
	b := startBehaviorServer(t, page, func(mux *http.ServeMux) {
		mux.HandleFunc("/island/cal", func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(delay)
			if failMonth != "" && r.URL.Query().Get("month") == failMonth {
				http.Error(w, "no", http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, DatePickerMonth(props(r.URL.Query().Get("month")), nil))
		})
		mux.HandleFunc("/submit", func(w http.ResponseWriter, r *http.Request) {
			r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
			if err := r.ParseForm(); err != nil {
				http.Error(w, "bad form", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprintf(w, `<!doctype html><p id="got">%s</p>`, stdhtml.EscapeString(r.PostForm.Encode()))
		})
	})
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, datepickerLoaded) {
		t.Fatal("the picker's marker never loaded headless-datepicker")
	}
	return ctx
}

func dpKey(key string) chromedp.Action[chromedp.Void] {
	return chromedp.KeyEvent(key)
}

// dpShiftKey sends key with Shift held, the year jump's chord.
func dpShiftKey(key string) chromedp.Action[chromedp.Void] {
	return chromedp.KeyEvent(key, chromedp.KeyModifiers(chromedp.ModifierShift))
}

// The issue's bar: selecting a day round-trips. A click writes the day
// into the native input; the keys move through the grid and across a
// month, the island swapping the new month in with focus on the day
// the key named; Enter picks; and the host form posts the picked date
// to the server, exactly as a typed one would.
func TestE2E_DatePickerSelectingADayRoundTrips(t *testing.T) {
	t.Parallel()
	ctx := datePickerServer(t, func(month string) DatePickerProps {
		return DatePickerProps{ID: "due", Label: "Due date", Name: "due_on",
			Month: orDefault(month, "2026-11"), Today: "2026-11-02",
			Days:   map[string]DateDay{"2026-11-20": {Disabled: true, Note: "Closed"}},
			Island: Island{Endpoint: "/island/cal", Signal: "due-cal"}}
	})

	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(`[data-hui-date="2026-11-12"]`)))
	if !pollTrue(ctx, `document.getElementById('due').value === '2026-11-12' &&
		document.querySelector('[data-hui-date="2026-11-12"]').closest('td').getAttribute('aria-selected') === 'true' &&
		document.querySelector('[data-hui-date="2026-11-02"]').closest('td').getAttribute('aria-selected') === 'false'`) {
		t.Fatal("a click did not write the day into the native input and mark its cell")
	}
	if !pollTrue(ctx, `document.getElementById('due-status').textContent === 'Thursday, November 12, 2026 selected.'`) {
		t.Fatal("the pick was not announced")
	}

	// A refused day stays reachable but picks nothing.
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(`[data-hui-date="2026-11-20"]`)))
	if !pollTrue(ctx, `document.getElementById('due').value === '2026-11-12'`) {
		t.Fatal("a disabled day was picked")
	}

	// Arrows move focus a day and a week, and the tab stop follows.
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS(`[data-hui-date="2026-11-12"]`)), dpKey(kb.ArrowRight), dpKey(kb.ArrowDown))
	if !pollTrue(ctx, `document.activeElement.getAttribute('data-hui-date') === '2026-11-20' &&
		document.activeElement.getAttribute('tabindex') === '0' &&
		document.querySelectorAll('#due-calendar [tabindex="0"]').length === 1`) {
		t.Fatal("ArrowRight then ArrowDown did not move focus to November 20 with one tab stop")
	}

	// PageDown crosses the month: the island swaps December in and
	// focus lands on the same day of it.
	chromedptest.MustDo(t, ctx, dpKey(kb.PageDown))
	if !pollTrue(ctx, `document.getElementById('due-caption').textContent === 'December 2026' &&
		document.activeElement.getAttribute('data-hui-date') === '2026-12-20'`) {
		t.Fatal("PageDown did not swap December in with focus on December 20")
	}
	if !pollTrue(ctx, `document.getElementById('due-status').textContent === 'December 2026'`) {
		t.Fatal("the new month was not announced")
	}
	// The swapped month knows nothing of the pick; the module marks it
	// from the input, so going back to November shows the 12th again,
	// on the cell and on the focusable button.
	chromedptest.MustDo(t, ctx, dpKey(kb.PageUp))
	if !pollTrue(ctx, `document.getElementById('due-caption').textContent === 'November 2026' &&
		document.activeElement.getAttribute('data-hui-date') === '2026-11-20' &&
		document.querySelector('[data-hui-date="2026-11-12"]').closest('td').getAttribute('aria-selected') === 'true' &&
		document.querySelector('[data-hui-date="2026-11-12"]').getAttribute('aria-pressed') === 'true'`) {
		t.Fatal("back in November, the 12th is not marked as the pick")
	}
	chromedptest.MustDo(t, ctx, dpKey(kb.PageDown))
	if !pollTrue(ctx, `document.activeElement.getAttribute('data-hui-date') === '2026-12-20'`) {
		t.Fatal("PageDown did not return to December 20")
	}
	chromedptest.MustDo(t, ctx, dpKey(kb.ArrowLeft), chromedptest.PressEnter())
	if !pollTrue(ctx, `document.getElementById('due').value === '2026-12-19' &&
		document.querySelector('[data-hui-date="2026-12-19"]').closest('td').getAttribute('aria-selected') === 'true'`) {
		t.Fatal("Enter on December 19 did not pick it")
	}

	// Shift+PageUp is a year back, through the year anchor.
	chromedptest.MustDo(t, ctx, dpShiftKey(kb.PageUp))
	if !pollTrue(ctx, `document.getElementById('due-caption').textContent === 'December 2025' &&
		document.activeElement.getAttribute('data-hui-date') === '2025-12-19'`) {
		t.Fatal("Shift+PageUp did not move a year back")
	}

	// A mouse on the nav anchor keeps focus on it across the swap.
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(`[data-hui-datepicker-nav="next-year"]`)))
	if !pollTrue(ctx, `document.getElementById('due-caption').textContent === 'December 2026' &&
		document.activeElement.getAttribute('data-hui-datepicker-nav') === 'next-year' &&
		document.querySelector('[data-hui-date="2026-12-19"]').closest('td').getAttribute('aria-selected') === 'true'`) {
		t.Fatal("the next-year anchor did not keep focus, or the swapped month lost the pick's mark")
	}

	// Typing a date in the native input moves the mark with it.
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`(() => { const i = document.getElementById('due'); i.value = '2026-12-03'; i.dispatchEvent(new Event('input', {bubbles: true})); })()`))
	if !pollTrue(ctx, `document.querySelector('[data-hui-date="2026-12-03"]').closest('td').getAttribute('aria-selected') === 'true' &&
		document.querySelector('[data-hui-date="2026-12-19"]').closest('td').getAttribute('aria-selected') === 'false'`) {
		t.Fatal("a typed date did not move the grid's mark")
	}

	// The round trip: the host form posts the native input's value.
	// The announcement lands in the unstyled status region and moves
	// what is under it, so the click on Save waits for it.
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(`[data-hui-date="2026-12-24"]`)))
	if !pollTrue(ctx, `document.getElementById('due-status').textContent === 'Thursday, December 24, 2026 selected.'`) {
		t.Fatal("the last pick was not announced")
	}
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.ID(`save`)))
	if !pollTrue(ctx, `!!document.getElementById('got') && document.getElementById('got').textContent === 'due_on=2026-12-24'`) {
		var got string
		_ = chromedp.Do(ctx, chromedptest.EvalInto(`document.body ? document.body.innerText : ''`, &got))
		t.Fatalf("the form did not post the picked date; the page says %q", got)
	}
}

// A range: the first pick is the start and asks for the end, the
// second is the end and the cells between are marked; a pick before
// the start restarts the range; both inputs post.
func TestE2E_DatePickerPicksARange(t *testing.T) {
	t.Parallel()
	ctx := datePickerServer(t, func(month string) DatePickerProps {
		return DatePickerProps{ID: "stay", Label: "Stay",
			Range:  &DateRange{StartName: "check_in", EndName: "check_out"},
			Month:  orDefault(month, "2026-11"),
			Island: Island{Endpoint: "/island/cal", Signal: "stay-cal"}}
	})
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(`[data-hui-date="2026-11-10"]`)))
	if !pollTrue(ctx, `document.getElementById('stay-start').value === '2026-11-10' && document.getElementById('stay-end').value === '' &&
		document.getElementById('stay-status').textContent === 'Tuesday, November 10, 2026 selected. Choose the end date.'`) {
		t.Fatal("the first pick did not set the start and ask for the end")
	}
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(`[data-hui-date="2026-11-13"]`)))
	if !pollTrue(ctx, `document.getElementById('stay-end').value === '2026-11-13' &&
		document.querySelector('[data-hui-date="2026-11-11"]').closest('td').getAttribute('data-hui-datepicker-range') === 'inside' &&
		document.querySelector('[data-hui-date="2026-11-13"]').closest('td').getAttribute('data-hui-datepicker-range') === 'end' &&
		document.querySelectorAll('#stay-calendar td[aria-selected="true"]').length === 4 &&
		document.getElementById('stay-status').textContent === 'Tuesday, November 10, 2026 to Friday, November 13, 2026 selected.'`) {
		t.Fatal("the second pick did not set the end and mark the range")
	}
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(`[data-hui-date="2026-11-05"]`)))
	if !pollTrue(ctx, `document.getElementById('stay-start').value === '2026-11-05' && document.getElementById('stay-end').value === '' &&
		document.querySelectorAll('#stay-calendar td[aria-selected="true"]').length === 1`) {
		t.Fatal("a pick after a whole range did not restart it")
	}
	// The end in the next month: the range crosses the swap.
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(`[data-hui-datepicker-nav="next-month"]`)))
	if !pollTrue(ctx, `document.getElementById('stay-caption').textContent === 'December 2026'`) {
		t.Fatal("the next-month anchor did not swap December in")
	}
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(`[data-hui-date="2026-12-02"]`)))
	if !pollTrue(ctx, `document.getElementById('stay-end').value === '2026-12-02' &&
		document.querySelector('[data-hui-date="2026-12-01"]').closest('td').getAttribute('data-hui-datepicker-range') === 'inside' &&
		document.getElementById('stay-status').textContent === 'Thursday, November 5, 2026 to Wednesday, December 2, 2026 selected.'`) {
		t.Fatal("an end in the next month did not mark the days before it")
	}
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.ID(`save`)))
	if !pollTrue(ctx, `!!document.getElementById('got') && document.getElementById('got').textContent === 'check_in=2026-11-05&check_out=2026-12-02'`) {
		t.Fatal("the form did not post the range")
	}
}

// On a right-to-left page ArrowLeft is the next day and ArrowRight the
// one before, the way the grid is read; Home and End are the week's
// first and last drawn days, whatever the direction.
func TestE2E_DatePickerKeysFollowTheDirection(t *testing.T) {
	t.Parallel()
	box := DatePicker(DatePickerProps{ID: "rtl", Label: "Date", Name: "d", Month: "2026-11",
		Island: Island{Endpoint: "/island/none", Signal: "rtl-cal"}}, nil)
	b := startBehaviorServer(t, `<div dir="rtl">`+string(box)+`</div>`)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, datepickerLoaded) {
		t.Fatal("the picker's marker never loaded headless-datepicker")
	}
	at := func(want string) bool {
		return pollTrue(ctx, `document.activeElement.getAttribute('data-hui-date') === '`+want+`'`)
	}
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS(`[data-hui-date="2026-11-11"]`)), dpKey(kb.ArrowLeft))
	if !at("2026-11-12") {
		t.Fatal("ArrowLeft on a right-to-left page did not move to the next day")
	}
	chromedptest.MustDo(t, ctx, dpKey(kb.ArrowRight), dpKey(kb.ArrowRight))
	if !at("2026-11-10") {
		t.Fatal("ArrowRight on a right-to-left page did not move to the day before")
	}
	chromedptest.MustDo(t, ctx, dpKey(kb.Home))
	if !at("2026-11-08") {
		t.Fatal("Home did not move to the week's first day")
	}
	chromedptest.MustDo(t, ctx, dpKey(kb.End))
	if !at("2026-11-14") {
		t.Fatal("End did not move to the week's last day")
	}
}

// The month loads slowly, and the reader does not wait for it. Keys
// pressed during the load count from the day the last one asked for,
// so three quick PageDowns land three months on; an arrow across the
// month's edge crosses it; and a reader who has moved to another field
// by the time the month lands keeps their place.
func TestE2E_DatePickerKeepsUpWithTheReader(t *testing.T) {
	t.Parallel()
	ctx := datePickerServerWith(t, func(month string) DatePickerProps {
		return DatePickerProps{ID: "due", Label: "Due date", Name: "due_on",
			Month: orDefault(month, "2026-11"), Max: "2027-03-31",
			Island: Island{Endpoint: "/island/cal", Signal: "due-cal"}}
	}, 400*time.Millisecond, "")
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS(`[data-hui-date="2026-11-15"]`)),
		dpKey(kb.PageDown), dpKey(kb.PageDown), dpKey(kb.PageDown))
	if !pollTrue(ctx, `document.getElementById('due-caption').textContent === 'February 2027' &&
		document.activeElement.getAttribute('data-hui-date') === '2027-02-15'`) {
		t.Fatal("three quick PageDowns did not land on February 15")
	}
	// A key toward a month past Max does nothing, and focus stays put.
	chromedptest.MustDo(t, ctx, dpKey(kb.PageDown), dpKey(kb.PageDown))
	if !pollTrue(ctx, `document.getElementById('due-caption').textContent === 'March 2027' &&
		document.activeElement.getAttribute('data-hui-date') === '2027-03-15'`) {
		t.Fatal("PageDown did not reach March 15")
	}
	time.Sleep(600 * time.Millisecond)
	if !pollTrue(ctx, `document.getElementById('due-caption').textContent === 'March 2027' &&
		document.activeElement.getAttribute('data-hui-date') === '2027-03-15' &&
		document.querySelector('[data-hui-datepicker-nav="next-month"]').getAttribute('aria-disabled') === 'true'`) {
		t.Fatal("a key toward a month past Max moved the calendar or lost focus")
	}
	// ArrowRight from the month's last day crosses into the next.
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS(`[data-hui-date="2027-03-31"]`)), dpKey(kb.ArrowUp), dpKey(kb.PageUp))
	if !pollTrue(ctx, `document.activeElement.getAttribute('data-hui-date') === '2027-02-24'`) {
		t.Fatal("ArrowUp then PageUp did not land on February 24")
	}
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS(`[data-hui-date="2027-02-28"]`)), dpKey(kb.ArrowRight))
	if !pollTrue(ctx, `document.getElementById('due-caption').textContent === 'March 2027' &&
		document.activeElement.getAttribute('data-hui-date') === '2027-03-01'`) {
		t.Fatal("ArrowRight from February 28 did not cross into March 1")
	}
	// The reader leaves for the input while a month loads.
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS(`[data-hui-date="2027-03-01"]`)), dpKey(kb.PageUp),
		chromedp.Focus(chromedp.ID(`due`)))
	if !pollTrue(ctx, `document.getElementById('due-caption').textContent === 'February 2027'`) {
		t.Fatal("PageUp did not load February")
	}
	time.Sleep(200 * time.Millisecond)
	if !pollTrue(ctx, `document.activeElement === document.getElementById('due')`) {
		t.Fatal("the month landing took focus back from the field the reader moved to")
	}
}

// A month that fails to load says so (the kernel's toast titled by the
// anchor), the calendar stays on the month it had, and the keys still
// work afterwards.
func TestE2E_DatePickerSaysAFailedMonth(t *testing.T) {
	t.Parallel()
	ctx := datePickerServerWith(t, func(month string) DatePickerProps {
		return DatePickerProps{ID: "due", Label: "Due date", Name: "due_on",
			Month:  orDefault(month, "2026-11"),
			Island: Island{Endpoint: "/island/cal", Signal: "due-cal"}}
	}, 0, "2026-12")
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS(`[data-hui-date="2026-11-15"]`)), dpKey(kb.PageDown))
	if !pollTrue(ctx, `document.body.innerText.includes('The month could not be loaded.')`) {
		t.Fatal("a failed month was not said")
	}
	if !pollTrue(ctx, `document.getElementById('due-caption').textContent === 'November 2026'`) {
		t.Fatal("a failed month changed the calendar")
	}
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS(`[data-hui-date="2026-11-15"]`)), dpKey(kb.PageUp))
	if !pollTrue(ctx, `document.getElementById('due-caption').textContent === 'October 2026'`) {
		t.Fatal("the keys stopped working after a failed month")
	}
}

// Without script the month anchors are plain links to the page itself:
// the page reads the month from its query and renders that month, and
// the native input still submits.
func TestE2E_DatePickerChangesMonthWithoutScript(t *testing.T) {
	t.Parallel()
	props := func(month string) DatePickerProps {
		return DatePickerProps{ID: "due", Label: "Due date", Name: "due_on",
			Month: orDefault(month, "2026-11"), Path: "/book",
			Island: Island{Endpoint: "/island/cal", Signal: "due-cal"}}
	}
	b := startBehaviorServer(t, "", func(mux *http.ServeMux) {
		mux.HandleFunc("/book", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprintf(w, `<!doctype html><html><head><title>book</title></head><body><span id="ready">ready</span>%s</body></html>`,
				DatePicker(props(r.URL.Query().Get("month")), nil))
		})
	})
	ctx := freshBehaviorBrowserCtx(t)
	chromedptest.MustDo(t, ctx, chromedptest.Send(emulation.SetScriptExecutionDisabled, emulation.SetScriptExecutionDisabledParams{Value: true}),
		chromedp.Navigate(b.srv.URL+"/book"), chromedp.WaitVisible(chromedp.ID(`ready`)),
		chromedp.Click(chromedp.CSS(`[data-hui-datepicker-nav="next-month"]`)))
	if !pollTrue(ctx, `location.pathname + location.search === '/book?month=2026-12' &&
		document.getElementById('due-caption').textContent === 'December 2026'`) {
		t.Fatal("without script, the next-month anchor did not load December")
	}
}

func setViewport(w, h int64) chromedp.Action[chromedp.Void] {
	return chromedptest.Send(emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: w, Height: h, DeviceScaleFactor: 1})
}

// --- Disclosure dismiss, escape, link close, persistence, trap ---

func TestE2E_DisclosureRestoreKeepsCurrentSidebarRouteVisible(t *testing.T) {
	ctx := openBehavior(t, `<nav><details id="section" data-hui-disclosure data-hui-disclosure-persist="current-section"><summary>Section</summary><a data-cui-activelink aria-current="page" href="/">Current</a></details><details id="other" data-hui-disclosure data-hui-disclosure-persist="other-section"><summary>Other</summary>Other</details></nav>`, DisclosureBehaviorName)
	mustEval(t, ctx, `sessionStorage.setItem('gofastr.disclosure.current-section','0');sessionStorage.setItem('gofastr.disclosure.other-section','0');document.getElementById('section').open=false;document.getElementById('other').open=false;window.dispatchEvent(new CustomEvent('gofastr:navigate',{detail:{path:'/'}}));`)
	mustPoll(t, ctx, `document.getElementById('section').open && !document.getElementById('other').open`, "saved closed state hid current route")
}

func TestE2E_DisclosureDismissOutside(t *testing.T) {
	pop := Disclosure(DisclosureProps{Summary: render.Text("Filters"), Dismiss: true, Open: true, ID: "pop", Content: render.HTML(`<input id="inside" aria-label="q">`)}, nil)
	plain := Disclosure(DisclosureProps{Summary: render.Text("Section"), Open: true, ID: "plain", Content: render.Text("body")}, nil)
	menu := Menu(MenuProps{ID: "m", Label: "Options", Items: []MenuItem{{Label: "One", Href: "/one"}}}, nil)
	ctx := openBehavior(t, string(pop)+string(plain)+string(menu)+`<p id="outside">outside</p>`, DisclosureBehaviorName)
	mustClick(t, ctx, `#inside`)
	mustPoll(t, ctx, `document.getElementById('pop').open`, "press inside closed popup")
	mustClick(t, ctx, `details[data-hui-menu="m"] > summary`)
	mustPoll(t, ctx, `document.querySelector('details[data-hui-menu="m"]').open && !document.getElementById('pop').open`, "opening menu did not dismiss popup")
	mustClick(t, ctx, `#outside`)
	mustPoll(t, ctx, `!document.querySelector('details[data-hui-menu="m"]').open && document.getElementById('plain').open`, "outside click failed to close menu or closed plain section")
}

func TestE2E_DisclosureDismissOnTouchRelease(t *testing.T) {
	pop := Disclosure(DisclosureProps{Summary: render.Text("Filters"), Dismiss: true, Open: true, ID: "pop", Content: render.Text("panel")}, nil)
	ctx := openBehavior(t, string(pop)+`<main tabindex="-1"><p id="outside">outside</p><button id="off" disabled>off</button></main>`, DisclosureBehaviorName)
	release := func(id, kind string) {
		mustEval(t, ctx, fmt.Sprintf(`document.getElementById(%q).dispatchEvent(new PointerEvent('pointerup', { bubbles: true, pointerType: %q })); true`, id, kind))
	}
	release("outside", "mouse")
	mustPoll(t, ctx, `document.getElementById('pop').open`, "mouse pointerup closed popup")
	release("pop", "touch")
	mustPoll(t, ctx, `document.getElementById('pop').open`, "touch release inside closed popup")
	release("outside", "touch")
	mustPoll(t, ctx, `!document.getElementById('pop').open`, "touch release outside left popup open")
	mustEval(t, ctx, `document.getElementById('pop').open = true; true`)
	release("off", "touch")
	mustPoll(t, ctx, `!document.getElementById('pop').open`, "touch release on disabled control left popup open")
}

func TestE2E_TapBelowPopupHitsTarget(t *testing.T) {
	pop := Disclosure(DisclosureProps{Summary: render.Text("Filters"), Dismiss: true, Open: true, ID: "pop", Content: render.HTML(`<div style="height:300px">panel</div>`)}, nil)
	ctx := openBehavior(t, string(pop)+`<button id="below" style="height:40px">below</button><div style="height:2000px"></div>`, DisclosureBehaviorName)
	mustEval(t, ctx, `window.hits = 0; document.getElementById('below').addEventListener('click', () => window.hits++); true`)
	at := evalInto[[]float64](t, ctx, `(() => { const r = document.getElementById('below').getBoundingClientRect(); return [r.left + r.width / 2, r.top + r.height / 2]; })()`)
	chromedptest.MustDo(t, ctx,
		chromedptest.Send(emulation.SetTouchEmulationEnabled, emulation.SetTouchEmulationEnabledParams{Enabled: true}),
		chromedptest.Send(input.DispatchTouchEvent, input.DispatchTouchEventParams{Type: input.DispatchTouchEventTypeTouchStart, TouchPoints: []*input.TouchPoint{{X: at[0], Y: at[1]}}}),
		chromedptest.Send(input.DispatchTouchEvent, input.DispatchTouchEventParams{Type: input.DispatchTouchEventTypeTouchEnd, TouchPoints: []*input.TouchPoint{}}),
	)
	mustPoll(t, ctx, `!document.getElementById('pop').open && window.hits === 1`, "tap below popup did not close popup and hit button")
}

func TestE2E_ComboboxEscapeInsideDisclosureClosesOneLevel(t *testing.T) {
	box := Combobox(ComboboxProps{ID: "cq", Name: "q", Label: "Search", Options: []ComboboxOption{{Label: "Alpha"}, {Label: "Beta"}}}, nil)
	d := Disclosure(DisclosureProps{ID: "pop", Summary: render.Text("Filter"), Open: true, Dismiss: true, Content: box}, nil)
	ctx := openBehavior(t, string(d), DisclosureBehaviorName, ComboboxBehaviorName)
	mustClick(t, ctx, `#cq`)
	mustPoll(t, ctx, `document.getElementById('cq').getAttribute('aria-expanded') === 'true'`, "listbox never opened")
	chromedptest.MustDo(t, ctx, chromedp.KeyEvent("\u001b"))
	time.Sleep(200 * time.Millisecond)
	if got := evalString(t, ctx, `JSON.stringify([document.getElementById('cq').getAttribute('aria-expanded'), document.getElementById('pop').open])`); got != `["false",true]` {
		t.Fatalf("one Escape left %s, want [\"false\",true]", got)
	}
	chromedptest.MustDo(t, ctx, chromedp.KeyEvent("\u001b"))
	mustPoll(t, ctx, `!document.getElementById('pop').open`, "second Escape left popover open")
}

func TestE2E_EscapeElsewhereClosesPopupsNotSections(t *testing.T) {
	faq := Disclosure(DisclosureProps{ID: "faq", Summary: render.Text("Shipping"), Open: true, Content: render.Text("We ship.")}, nil)
	pop := Disclosure(DisclosureProps{ID: "pop", Summary: render.Text("Filter"), Open: true, Dismiss: true, Content: render.Text("Filters")}, nil)
	ctx := openBehavior(t, `<input id="other" type="text">`+string(faq)+string(pop), DisclosureBehaviorName)
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS(`#other`)), chromedp.KeyEvent("\u001b"))
	mustPoll(t, ctx, `!document.getElementById('pop').open`, "Escape outside left popup open")
	if !evalBool(t, ctx, `document.getElementById('faq').open`) {
		t.Fatal("Escape closed accordion section")
	}
}

func TestE2E_TabClickInsideDisclosureKeepsItOpen(t *testing.T) {
	d := Disclosure(DisclosureProps{ID: "acc", Summary: render.Text("Details"), Open: true, Content: tabsStrip("inner", "One", "Two")}, nil)
	ctx := openBehavior(t, string(d), DisclosureBehaviorName, TabsBehaviorName)
	mustClick(t, ctx, `#acc [role="tab"][data-cui-tab-index="1"]`)
	time.Sleep(300 * time.Millisecond)
	if !evalBool(t, ctx, `document.getElementById('acc').open`) {
		t.Fatal("tab click collapsed disclosure")
	}
}

func TestE2E_DisclosureClosesOnlyForAFollowedLink(t *testing.T) {
	links := `<a id="taken" href="#taken-x">Taken</a><a id="blank" href="#blank-x" target="_blank">Blank</a><a id="plain" href="#plain-x">Plain</a>`
	pop := Disclosure(DisclosureProps{ID: "pop", Summary: render.Text("Menu"), Open: true, Dismiss: true, Content: render.Raw(links)}, nil)
	sec := Disclosure(DisclosureProps{ID: "sec", Summary: render.Text("Section"), Open: true, Content: render.Raw(`<a id="read" href="#read-x">Read on</a>`)}, nil)
	ctx := openBehavior(t, string(pop)+string(sec), DisclosureBehaviorName)
	mustEval(t, ctx, `document.getElementById('taken').addEventListener('click', e => e.preventDefault())`)
	for _, c := range []struct{ name, js string }{
		{"prevented click", `document.getElementById('taken').click()`},
		{"ctrl-click", `document.getElementById('plain').dispatchEvent(new MouseEvent('click', {bubbles: true, cancelable: true, ctrlKey: true}))`},
		{"target=_blank", `document.getElementById('blank').click()`},
		{"middle click", `document.getElementById('plain').dispatchEvent(new MouseEvent('click', {bubbles: true, cancelable: true, button: 1}))`},
	} {
		mustEval(t, ctx, c.js)
		if !evalBool(t, ctx, `document.getElementById('pop').open`) {
			t.Fatalf("%s closed popup", c.name)
		}
	}
	mustEval(t, ctx, `document.getElementById('plain').click()`)
	mustPoll(t, ctx, `!document.getElementById('pop').open`, "plain followed link left popup open")
	mustEval(t, ctx, `document.getElementById('read').click()`)
	if !evalBool(t, ctx, `document.getElementById('sec').open`) {
		t.Fatal("followed link closed reading section")
	}
}

func TestE2E_DrawerClosesOnAFollowedLink(t *testing.T) {
	d := Disclosure(DisclosureProps{ID: "drawer", Summary: render.Text("Menu"), Trap: true, Content: render.Raw(`<a id="pricing" href="#pricing-x">Pricing</a>`)}, nil)
	ctx := openBehavior(t, string(d), DisclosureBehaviorName)
	mustClick(t, ctx, `#drawer > summary`)
	mustPoll(t, ctx, `document.getElementById('drawer').open`, "drawer never opened")
	mustClick(t, ctx, `#pricing`)
	mustPoll(t, ctx, `!document.getElementById('drawer').open && document.querySelectorAll('body > [inert]').length === 0`, "followed link left drawer open or page inert")
}

func TestE2E_DrawerOpenAtLoadIsTrapped(t *testing.T) {
	d := Disclosure(DisclosureProps{ID: "drawer", Summary: render.Text("Menu"), Trap: true, Open: true, Content: render.Raw(`<a id="pricing" href="#pricing-x">Pricing</a>`)}, nil)
	ctx := openBehavior(t, string(d), DisclosureBehaviorName)
	mustPoll(t, ctx, `document.querySelectorAll('body > [inert]').length > 0`, "page under open drawer not inert")
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`window.__gofastr._moduleScanners['headless-disclosure'](document)`),
		chromedp.Click(chromedp.CSS(`#drawer > summary`)),
	)
	mustPoll(t, ctx, `!document.getElementById('drawer').open && document.querySelectorAll('body > [inert]').length === 0`, "closing drawer left page inert")
}

func TestE2E_CheckboxInASummaryChanges(t *testing.T) {
	d := Disclosure(DisclosureProps{ID: "acc", Content: render.Text("Body"),
		Summary: render.Raw(`<input type="checkbox" id="pick"><input type="radio" id="only"><button type="button" id="more">More</button>`)}, nil)
	ctx := openBehavior(t, string(d), DisclosureBehaviorName)
	state := `['pick', 'only'].map((id) => document.getElementById(id).checked) + ' open=' + document.getElementById('acc').open`
	for _, step := range []struct{ id, want string }{{"pick", "true,false open=false"}, {"only", "true,true open=false"}, {"more", "true,true open=true"}} {
		mustClick(t, ctx, `#`+step.id)
		if got := evalString(t, ctx, state); got != step.want {
			t.Errorf("after #%s: %s, want %s", step.id, got, step.want)
		}
	}
}

func TestE2E_PersistedDisclosureBootMatchesHydration(t *testing.T) {
	owned := Disclosure(DisclosureProps{ID: "owned", Summary: render.Text("Owned"), Open: true, PersistKey: "parity:owned",
		Content: render.Raw(`<a href="/" data-cui-activelink aria-current="page">Here</a>`)}, nil)
	hand := Disclosure(DisclosureProps{ID: "hand", Summary: render.Text("Hand"), Open: true, PersistKey: "parity:hand",
		Content: render.Raw(`<a href="/elsewhere" aria-current="page">Hand-marked</a>`)}, nil)
	watch := `<script>window.__opens = []; new MutationObserver((ms) => { for (const m of ms) {` +
		`const was = m.oldValue !== null, now = m.target.hasAttribute('open');` +
		`if (was !== now) window.__opens.push({id: m.target.id, now, mod: !!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules['headless-disclosure'])});` +
		`} }).observe(document.querySelector('main'), {subtree: true, attributes: true, attributeFilter: ['open'], attributeOldValue: true});</script>`
	ctx := openBehavior(t, string(owned)+string(hand)+watch, DisclosureBehaviorName)
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`sessionStorage.setItem('gofastr.disclosure.' + encodeURIComponent('parity:owned'), '0'); sessionStorage.setItem('gofastr.disclosure.' + encodeURIComponent('parity:hand'), '0')`),
		chromedp.Reload(),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
	)
	mustPoll(t, ctx, modLoadedExpr(DisclosureBehaviorName), "disclosure never reloaded")
	time.Sleep(300 * time.Millisecond)
	got := evalInto[struct {
		Owned, Hand bool
		Opens       []map[string]any
	}](t, ctx, `({owned: document.getElementById('owned').open, hand: document.getElementById('hand').open, opens: window.__opens})`)
	if !got.Owned || got.Hand {
		t.Errorf("owned=%v hand=%v, want true false", got.Owned, got.Hand)
	}
	for _, o := range got.Opens {
		if o["mod"] == true {
			t.Errorf("hydration disagreed with boot: %v", got.Opens)
		}
	}
}

func embedDisclosureServer(t *testing.T) *httptest.Server {
	t.Helper()
	js, err := runtime.EmbedJS()
	if err != nil {
		t.Fatal(err)
	}
	block := runtime.BehaviorsJSON()
	plain := Disclosure(DisclosureProps{ID: "plain", Summary: render.Text("Plain"), Content: render.Text("plain body")}, nil)
	kept := Disclosure(DisclosureProps{ID: "kept", Summary: render.Text("Kept"), PersistKey: "embed:kept", Content: render.Text("kept body")}, nil)
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/embed-runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Write([]byte(js))
	})
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/__gofastr/runtime/"), ".js")
		if src, ok := runtime.Module(name); ok {
			w.Header().Set("Content-Type", "application/javascript")
			w.Write([]byte(src))
			return
		}
		http.NotFound(w, r)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><html><head><title>embed</title>`+
			`<script>window.__errs = []; addEventListener('error', (e) => window.__errs.push(String(e.message))); addEventListener('unhandledrejection', (e) => window.__errs.push(String(e.reason)));</script>`+
			`<script type="application/json" id="gofastr-behaviors">%s</script></head><body><main role="main"><span id="ready">ready</span>%s%s</main><script src="/__gofastr/embed-runtime.js"></script></body></html>`,
			block, plain, kept)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestE2E_DisclosureRunsInTheEmbedFrame(t *testing.T) {
	srv := embedDisclosureServer(t)
	ctx := behaviorBrowserCtx(t)
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)))
	mustPoll(t, ctx, modLoadedExpr(DisclosureBehaviorName), "disclosure did not load in embed")
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(`#plain > summary`)), chromedp.Click(chromedp.CSS(`#kept > summary`)), chromedp.Sleep(200*time.Millisecond))
	if errs := evalInto[[]string](t, ctx, `window.__errs`); len(errs) > 0 {
		t.Fatalf("embed errors: %v", errs)
	}
	if got := evalString(t, ctx, `document.querySelector('#plain > summary').getAttribute('aria-expanded') || ''`); got != "true" {
		t.Errorf("plain aria-expanded=%q", got)
	}
	chromedptest.MustDo(t, ctx, chromedp.Reload(), chromedp.WaitVisible(chromedp.ID(`ready`)))
	mustPoll(t, ctx, modLoadedExpr(DisclosureBehaviorName), "disclosure did not reload")
	mustPoll(t, ctx, `document.getElementById('kept').open`, "persisted disclosure came back closed")
	got := evalInto[struct {
		Kept, Plain bool
		Expanded    string
		Errs        []string
	}](t, ctx, `({kept: document.getElementById('kept').open, plain: document.getElementById('plain').open, expanded: document.querySelector('#kept > summary').getAttribute('aria-expanded') || '', errs: window.__errs})`)
	if len(got.Errs) > 0 || got.Plain || got.Expanded != "true" {
		t.Fatalf("after reload: %+v", got)
	}
}

func TestE2E_TrapHiddenByBreakpointLetsGo(t *testing.T) {
	chromedptest.Parallel(t)
	for _, tc := range []struct {
		name     string
		observer bool
	}{{"resize-observer", true}, {"no-resize-observer", false}} {
		t.Run(tc.name, func(t *testing.T) { trapHiddenByBreakpointLetsGo(t, tc.observer) })
	}
}

func trapHiddenByBreakpointLetsGo(t *testing.T, observer bool) {
	menu := Disclosure(DisclosureProps{ID: "menu", Summary: render.Text("Menu"), Trap: true, Content: render.Raw(`<a id="in-menu" href="#x">Pricing</a>`)}, nil)
	b := startBehaviorServer(t, `<style>@media (min-width: 700px) { #menu { display: none; } }</style>`+string(menu)+`<a id="desktop-link" href="#y">Pricing</a><button id="outside" type="button">Save</button>`)
	ctx := freshBehaviorBrowserCtx(t)
	if !observer {
		chromedptest.MustDo(t, ctx, chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			_, err := chromedp.Call(ctx, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{Source: `Object.defineProperty(window, 'ResizeObserver', { value: undefined, configurable: true });`})
			return err
		}))
	}
	chromedptest.MustDo(t, ctx, setViewport(400, 800), chromedp.Navigate(b.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)))
	mustPoll(t, ctx, modLoadedExpr(DisclosureBehaviorName), "disclosure never loaded")
	if evalBool(t, ctx, `!!window.ResizeObserver`) != observer {
		t.Fatalf("ResizeObserver mismatch, want %v", observer)
	}
	const armed = `document.getElementById('menu').open && document.getElementById('region').hasAttribute('inert')`
	const free = `!document.getElementById('region').hasAttribute('inert') && !document.getElementById('menu').open`
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`(() => { const r = document.createElement('div'); r.id = 'region'; r.innerHTML = '<button id="dismiss" type="button">Dismiss</button>'; document.body.appendChild(r); })()`),
		chromedp.Click(chromedp.CSS(`#menu > summary`)),
	)
	mustPoll(t, ctx, armed, "trap never armed")
	chromedptest.MustDo(t, ctx, setViewport(1000, 800))
	mustPoll(t, ctx, `getComputedStyle(document.getElementById('menu')).display === 'none'`, "wide viewport did not hide menu")
	if observer {
		mustPoll(t, ctx, free, "ResizeObserver did not release hidden trap")
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.activeElement && document.activeElement.blur()`), chromedp.KeyEvent(kb.Tab))
	if focused := evalString(t, ctx, `document.activeElement.id || document.activeElement.tagName`); focused != "desktop-link" {
		t.Fatalf("Tab landed on %q, want desktop-link", focused)
	}
	mustPoll(t, ctx, free+` && document.querySelector('#menu > summary').getAttribute('aria-expanded') === 'false'`, "hidden trap stayed armed or expanded")
	chromedptest.MustDo(t, ctx, setViewport(400, 800), chromedp.WaitVisible(chromedp.CSS(`#menu > summary`)), chromedp.Click(chromedp.CSS(`#menu > summary`)))
	mustPoll(t, ctx, armed, "re-opened narrow trap did not arm")
	mustClick(t, ctx, `#menu > summary`)
	mustPoll(t, ctx, free, "closing re-opened trap left page inert")
}

func TestE2E_TrapDrawnSurvivesResize(t *testing.T) {
	menu := Disclosure(DisclosureProps{ID: "menu", Summary: render.Text("Menu"), Trap: true, Content: render.Raw(`<a id="in-menu" href="#x">Pricing</a>`)}, nil)
	b := startBehaviorServer(t, string(menu)+`<button id="outside" type="button">Save</button>`)
	ctx := behaviorBrowserCtx(t)
	chromedptest.MustDo(t, ctx, setViewport(400, 800), chromedp.Navigate(b.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)))
	mustPoll(t, ctx, modLoadedExpr(DisclosureBehaviorName), "disclosure never loaded")
	const armed = `document.getElementById('menu').open && document.getElementById('region').hasAttribute('inert')`
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`(() => { const r = document.createElement('div'); r.id = 'region'; document.body.appendChild(r); })()`),
		chromedp.Click(chromedp.CSS(`#menu > summary`)),
	)
	mustPoll(t, ctx, armed, "trap never armed")
	chromedptest.MustDo(t, ctx, setViewport(1000, 600),
		chromedp.Evaluate[chromedp.Void](`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(() => r(true))))`, chromedp.EvalAwaitPromise),
		chromedp.KeyEvent(kb.Tab),
	)
	if !evalBool(t, ctx, armed) || evalString(t, ctx, `document.activeElement.id || document.activeElement.tagName`) == "outside" {
		t.Fatal("drawn trap lost trap or let Tab escape on resize")
	}
}

// --- Overlay ---

func TestOverlayPanicsOnUnknownPlacement(t *testing.T) {
	t.Parallel()
	mustRefuse(t, "unknown Placement", func() { _ = Overlay(OverlayProps{Placement: "diagonal"}, nil) })
}

func overlayPage(t *testing.T) context.Context {
	t.Helper()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	page := string(render.Join(
		Overlay(OverlayProps{ID: "demo-drawer", Placement: OverlayEnd, Title: "Release details", TriggerLabel: "Open drawer"}, nil,
			render.Tag("a", map[string]string{"id": "ov-link", "href": "#x"}, render.Text("Docs")),
			render.Tag("button", map[string]string{"id": "ov-action", "type": "button"}, render.Text("Promote")),
		),
		render.Tag("button", map[string]string{"id": "ext-open", "type": "button", "data-hui-overlay-open": "demo-drawer"}, render.Text("External open")),
	))
	return openBehavior(t, page, OverlayBehaviorName, "overlay")
}

func TestE2E_OverlayOpenTrapEscapeAndFocusRestore(t *testing.T) {
	ctx := overlayPage(t)
	const closed = `document.querySelector('#demo-drawer dialog')?.open === false && document.querySelector('#demo-drawer [data-hui-overlay-trigger]').getAttribute('aria-expanded') === 'false'`
	mustClick(t, ctx, `#demo-drawer [data-hui-overlay-trigger]`)
	mustPoll(t, ctx, `document.querySelector('#demo-drawer dialog')?.open === true`, "inline trigger did not open overlay")
	if !evalBool(t, ctx, `getComputedStyle(document.documentElement).overflow === 'hidden'`) {
		t.Error("open overlay did not lock scroll")
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.getElementById('ov-action').focus()`), chromedp.KeyEvent(kb.Tab))
	if !evalBool(t, ctx, `document.activeElement === document.querySelector('#demo-drawer [data-hui-overlay-close]')`) {
		t.Error("Tab did not wrap to first control")
	}
	chromedptest.MustDo(t, ctx, chromedp.KeyEvent(kb.Escape))
	mustPoll(t, ctx, closed, "Escape did not close overlay")
	if !evalBool(t, ctx, `document.activeElement === document.querySelector('#demo-drawer [data-hui-overlay-trigger]')`) {
		t.Error("Escape did not restore focus to trigger")
	}
	mustClick(t, ctx, `#ext-open`)
	mustPoll(t, ctx, `document.querySelector('#demo-drawer dialog')?.open === true`, "external trigger did not open overlay")
	mustClick(t, ctx, `#demo-drawer [data-hui-overlay-close]`)
	mustPoll(t, ctx, closed, "close button did not close overlay")
	if !evalBool(t, ctx, `document.activeElement === document.getElementById('ext-open')`) {
		t.Error("close button did not restore focus to ext-open")
	}
}

func TestE2E_OverlayNestedPaneTrap(t *testing.T) {
	menu := Disclosure(DisclosureProps{
		ID: "menu", Trap: true, Summary: render.Text("Options"),
		Content: render.HTML(`<button id="option">Option</button>`),
	}, nil)
	panes := PaneHost(PaneHostProps{
		Primary: render.HTML(`<button id="show" data-hui-pane-open-control="secondary">Show</button>`),
		Secondary: render.Join(render.HTML(`<a id="first" href="#x">Details</a>`), menu,
			render.HTML(`<button id="last" data-hui-pane-close="secondary">Done</button>`)),
	}, nil)
	page := Overlay(OverlayProps{Title: "Details", TriggerLabel: "Open"}, nil, panes, render.HTML(`<button id="after">Next</button>`))
	ctx := openBehavior(t, string(page), OverlayBehaviorName, PaneHostBehaviorName, DisclosureBehaviorName)
	chromedptest.MustDo(t, ctx, setViewport(390, 800))
	mustClick(t, ctx, "[data-hui-overlay-trigger]")
	mustClick(t, ctx, "#show")
	mustPoll(t, ctx, `document.querySelector('[data-hui-pane-mode="overlay"]') && document.activeElement.id === 'first'`, "drawer did not take focus")
	mustEval(t, ctx, `window.addEventListener('keydown', e => window.stepped = e.defaultPrevented)`)
	step := func(key chromedp.Action[chromedp.Void], want string) {
		t.Helper()
		chromedptest.MustDo(t, ctx, key)
		if !evalBool(t, ctx, fmt.Sprintf("window.stepped && document.activeElement.matches(%q)", want)) {
			t.Fatalf("expected explicit Tab step to %s, got %s", want, evalString(t, ctx, "document.activeElement.outerHTML"))
		}
	}
	tab, back := dpKey(kb.Tab), dpShiftKey(kb.Tab)
	step(back, "#last")
	step(tab, "#first")
	step(tab, "#menu > summary")
	mustClick(t, ctx, "#menu > summary")
	step(back, "#option")
	step(tab, "#menu > summary")
	mustClick(t, ctx, "#menu > summary")
	step(tab, "#last")
	mustClick(t, ctx, "#last")
	step(tab, "#after")
	step(back, "#show")
}

func TestE2E_OverlayReopenBeforeCloseEvent(t *testing.T) {
	ctx := overlayPage(t)
	var failure string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`(async () => {
		const dialog = document.querySelector('#demo-drawer dialog'), inline = document.querySelector('#demo-drawer [data-hui-overlay-trigger]'), external = document.getElementById('ext-open');
		let notifications = 0;
		document.addEventListener('overlay:close', () => notifications++);
		const closed = () => new Promise(resolve => dialog.addEventListener('close', resolve, { once: true }));
		inline.click(); const first = closed(); dialog.close(); external.click(); await first;
		if (!dialog.open || inline.getAttribute('aria-expanded') !== 'true' || getComputedStyle(document.documentElement).overflow !== 'hidden') return 'old close tore down reopened drawer';
		const second = closed(); dialog.close(); await second;
		if (document.activeElement !== external) return 'old close consumed new opener';
		if (inline.getAttribute('aria-expanded') !== 'false' || getComputedStyle(document.documentElement).overflow === 'hidden') return 'final close left drawer active';
		inline.click(); const both = closed().then(closed); dialog.close(); external.click(); dialog.close(); await both;
		if (document.activeElement !== external) return 'two queued closes restored wrong opener';
		if (notifications !== 4) return 'missing overlay:close notification';
		return '';
	})()`, &failure, chromedp.EvalAwaitPromise))
	if failure != "" {
		t.Fatal(failure)
	}
}

// --- Resizable ---

func TestE2E_ResizablePresetsKeyboardAndPointerDrag(t *testing.T) {
	if testing.Short() {
		t.Skip("browser test")
	}
	ctx := openBehavior(t, resizableE2EMarkup(), "headless-resizable")
	t.Run("horizontal", func(t *testing.T) { testResizableHorizontal(t, ctx) })
	t.Run("vertical", func(t *testing.T) { testResizableVertical(t, ctx) })
	t.Run("split", func(t *testing.T) { testResizableSplit(t, ctx) })
	t.Run("initial preset in a narrow parent", func(t *testing.T) {
		if !pollTrue(ctx, `document.querySelector('#rz-init [data-hui-resizable-size]')?.textContent === '380px'`) {
			t.Fatal("the pane did not settle at its parent's width")
		}
		if got := evalString(t, ctx, `[...document.querySelectorAll('#rz-init [aria-pressed=true]')].map(b => b.textContent).join()`); got != "500px" {
			t.Errorf("pressed presets = %q, want 500px", got)
		}
	})
}

func resizableE2EMarkup() string {
	classes := Classes{
		PartRoot: "r-root", PartResizableStage: "r-stage", PartResizablePane: "r-pane",
		PartResizableSecondary: "r-sec", PartResizableHandle: "r-handle", PartResizablePreset: "r-preset", PartResizableSize: "r-size",
	}
	return `<style>.r-root{width:800px;margin-bottom:24px}.r-stage{display:flex;width:100%}.r-pane{flex:0 1 auto;width:min(var(--hui-resizable-size,100%),100%);box-sizing:border-box}.r-handle{flex:0 0 20px;width:20px;cursor:col-resize;touch-action:none}#rz-init{width:400px}#rz-v .r-stage{flex-direction:column}#rz-v .r-pane{width:100%;height:var(--hui-resizable-size,180px)}#rz-v .r-handle{width:100%;height:20px;cursor:row-resize}#rz-split .r-pane{flex:0 0 auto;width:var(--hui-resizable-size,50%)}#rz-split .r-sec{flex:1 1 0;min-width:0}</style>` +
		string(Resizable(ResizableProps{ID: "rz", Min: 240, Step: 40, ShowSize: true, Presets: []ResizablePreset{{Label: "320px", Width: 320}, {Label: "500px", Width: 500}, {Width: 0}}}, classes, render.HTML("<p>Body</p>"))) +
		string(Resizable(ResizableProps{ID: "rz-init", Min: 240, Initial: 500, ShowSize: true, Presets: []ResizablePreset{{Label: "500px", Width: 500}, {Label: "600px", Width: 600}, {Width: 0}}}, classes, render.HTML("<p>Initial</p>"))) +
		string(Resizable(ResizableProps{ID: "rz-v", Axis: "vertical", Min: 120, Max: 500, Initial: 200, Step: 30, ShowSize: true}, classes, render.HTML("<p>Vertical</p>"))) +
		string(Resizable(ResizableProps{ID: "rz-split", Min: 150, MinSecondary: 150, ShowSize: true, Secondary: render.HTML("<p>Right</p>"), HandleContent: render.Text("⋮")}, classes, render.HTML("<p>Left</p>")))
}

func dragResizable(t *testing.T, ctx context.Context, id, coord, edge string, pid, delta int) {
	t.Helper()
	mustEval(t, ctx, fmt.Sprintf(`(() => {
		const h = document.querySelector('#%s [data-hui-resizable-handle]'), r = h.getBoundingClientRect();
		h.dispatchEvent(new PointerEvent('pointerdown', { pointerId: %d, pointerType: 'mouse', button: 0, %s: r.%s + 5, bubbles: true }));
		h.dispatchEvent(new PointerEvent('pointermove', { pointerId: %d, pointerType: 'mouse', %s: r.%s + %d, bubbles: true }));
		h.dispatchEvent(new PointerEvent('pointerup', { pointerId: %d, pointerType: 'mouse', %s: r.%s + %d, bubbles: true }));
	})()`, id, pid, coord, edge, pid, coord, edge, 5+delta, pid, coord, edge, 5+delta))
}

func testResizableHorizontal(t *testing.T, ctx context.Context) {
	mustPoll(t, ctx, `document.querySelector('#rz [data-hui-resizable-size]')?.textContent === '780px'`, "initial size != 780px")
	mustClick(t, ctx, `#rz [data-hui-resizable-preset="320"]`)
	mustPoll(t, ctx, `document.querySelector('#rz [data-hui-resizable-size]')?.textContent === '320px' && document.querySelector('#rz [data-hui-resizable-preset="320"]')?.getAttribute('aria-pressed') === 'true'`, "preset 320px failed")
	mustEval(t, ctx, `document.querySelector('#rz [data-hui-resizable-handle]').focus()`)
	dispatchKey(t, ctx, `#rz [data-hui-resizable-handle]`, "ArrowRight")
	mustPoll(t, ctx, `document.querySelector('#rz [data-hui-resizable-size]')?.textContent === '360px'`, "ArrowRight failed")
	dragResizable(t, ctx, "rz", "clientX", "left", 1, 100)
	mustPoll(t, ctx, `document.querySelector('#rz [data-hui-resizable-size]')?.textContent === '460px'`, "pointer drag failed")
	dispatchKey(t, ctx, `#rz [data-hui-resizable-handle]`, "End")
	mustPoll(t, ctx, `document.querySelector('#rz [data-hui-resizable-size]')?.textContent === '780px' && document.querySelector('#rz [data-hui-resizable-preset="0"]')?.getAttribute('aria-pressed') === 'true'`, "End reset failed")
}

func testResizableVertical(t *testing.T, ctx context.Context) {
	mustPoll(t, ctx, `document.querySelector('#rz-v [data-hui-resizable-size]')?.textContent === '200px'`, "vertical initial != 200px")
	dispatchKey(t, ctx, `#rz-v [data-hui-resizable-handle]`, "ArrowDown")
	mustPoll(t, ctx, `document.querySelector('#rz-v [data-hui-resizable-size]')?.textContent === '230px'`, "vertical ArrowDown failed")
	dragResizable(t, ctx, "rz-v", "clientY", "top", 2, 70)
	mustPoll(t, ctx, `document.querySelector('#rz-v [data-hui-resizable-size]')?.textContent === '300px'`, "vertical pointer drag failed")
}

func testResizableSplit(t *testing.T, ctx context.Context) {
	dragResizable(t, ctx, "rz-split", "clientX", "left", 3, 495)
	mustPoll(t, ctx, `document.querySelector('#rz-split [data-hui-resizable-size]')?.textContent === '630px' && Math.round(document.querySelector('#rz-split [data-hui-resizable-secondary]').getBoundingClientRect().width) === 150`, "split clamp failed")
}

func TestE2E_ResizablePersistKeyRestoresAndResets(t *testing.T) {
	if testing.Short() {
		t.Skip("browser test")
	}
	for _, bad := range []string{" ", "a\nb"} {
		func() {
			defer func() {
				if recover() == nil {
					t.Fatalf("PersistKey %q did not panic", bad)
				}
			}()
			Resizable(ResizableProps{PersistKey: bad}, nil, render.HTML("<p>Body</p>"))
		}()
	}
	classes := Classes{
		PartRoot: "r-root", PartResizableStage: "r-stage", PartResizablePane: "r-pane",
		PartResizableSecondary: "r-sec", PartResizableHandle: "r-handle", PartResizableSize: "r-size",
	}
	markup := `<style>.r-root{width:800px}.r-stage{display:flex;width:100%}.r-pane{flex:0 0 auto;width:var(--hui-resizable-size,260px);box-sizing:border-box}.r-handle{flex:0 0 20px;width:20px;cursor:col-resize}.r-sec{flex:1 1 0;min-width:0}#hid-narrow,#hid-wide{display:none}#hid-narrow .r-root{width:394px}#hid-wide .r-root{width:800px}</style>` +
		string(Resizable(ResizableProps{ID: "rz-p", Min: 180, Max: 420, Step: 40, PersistKey: "split.nav", ShowSize: true, Secondary: render.HTML("<p>Main</p>")}, classes, render.HTML("<p>Nav</p>"))) +
		`<div id="hid-narrow">` + string(Resizable(ResizableProps{ID: "rz-hn", Min: 150, MinSecondary: 150, Initial: 260, PersistKey: "split.hidden", ShowSize: true, Secondary: render.HTML("<p>Right</p>")}, classes, render.HTML("<p>Left</p>"))) + `</div>` +
		`<div id="hid-wide">` + string(Resizable(ResizableProps{ID: "rz-hw", Min: 150, MinSecondary: 150, Initial: 260, PersistKey: "split.hidden", ShowSize: true, Secondary: render.HTML("<p>Right</p>")}, classes, render.HTML("<p>Left</p>"))) + `</div>`
	ctx := openBehavior(t, markup, ResizableBehaviorName)
	mustEval(t, ctx, `localStorage.removeItem('gofastr.resizable.split.nav'); localStorage.setItem('gofastr.resizable.split.hidden', '600'); document.querySelector('#rz-p [data-hui-resizable-handle]').focus()`)
	dispatchKey(t, ctx, `#rz-p [data-hui-resizable-handle]`, "ArrowRight")
	mustPoll(t, ctx, `localStorage.getItem('gofastr.resizable.split.nav') === '300'`, "ArrowRight did not persist width")
	chromedptest.MustDo(t, ctx, chromedp.Reload())
	mustPoll(t, ctx, modLoadedExpr(ResizableBehaviorName)+` && document.querySelector('#rz-p [data-hui-resizable-pane]').style.getPropertyValue('--hui-resizable-size') === '300px'`, "reload did not restore persisted width")
	mustEval(t, ctx, `document.getElementById('hid-narrow').style.display = 'block'; document.getElementById('hid-wide').style.display = 'block';`)
	mustPoll(t, ctx, `document.querySelector('#rz-hn [data-hui-resizable-pane]').style.getPropertyValue('--hui-resizable-size') === '224px' && Math.round(document.querySelector('#rz-hn [data-hui-resizable-secondary]').getBoundingClientRect().width) >= 150`, "hidden narrow split did not clamp to measurable stage bounds")
	mustPoll(t, ctx, `document.querySelector('#rz-hw [data-hui-resizable-pane]').style.getPropertyValue('--hui-resizable-size') === '600px'`, "hidden wide split clamped to Initial instead of restoring 600px")
	// Shrinking an already-restored split container reclamps the non-preset width without losing the secondary minimum.
	mustEval(t, ctx, `document.querySelector('#hid-wide .r-root').style.width = '388px';`)
	mustPoll(t, ctx, `document.querySelector('#rz-hw [data-hui-resizable-pane]').style.getPropertyValue('--hui-resizable-size') === '218px' && Math.round(document.querySelector('#rz-hw [data-hui-resizable-secondary]').getBoundingClientRect().width) >= 150`, "shrinking restored split did not reclamp width")
	mustEval(t, ctx, `document.querySelector('#rz-p [data-hui-resizable-handle]').dispatchEvent(new MouseEvent('dblclick', {bubbles: true}))`)
	mustPoll(t, ctx, `localStorage.getItem('gofastr.resizable.split.nav') === null && document.querySelector('#rz-p [data-hui-resizable-pane]').style.getPropertyValue('--hui-resizable-size') === ''`, "dblclick reset did not clear persisted width")
}

const (
	moduleLoadedExpr = `!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules.headless)`
	bootSettledExpr  = `(document.readyState === 'interactive' || document.readyState === 'complete') && !!window.__gofastr`
	awayRoutes       = `<script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/away"}]</script>`
)

type behaviorServer struct {
	srv  *httptest.Server
	hits atomic.Int32
}

func behaviorBrowserCtx(t *testing.T) context.Context {
	t.Helper()
	chromedptest.Parallel(t)
	return chromedptest.Context(t, chromedptest.Reusable(), chromedptest.AllocatorOptions(chromedp.ExecPath(chromedptest.BrowserPath(t))))
}

func freshBehaviorBrowserCtx(t *testing.T) context.Context {
	t.Helper()
	chromedptest.Parallel(t)
	return chromedptest.Context(t, chromedptest.AllocatorOptions(chromedp.ExecPath(chromedptest.BrowserPath(t))))
}

func startBehaviorServer(t *testing.T, body string, extra ...func(mux *http.ServeMux)) *behaviorServer {
	t.Helper()
	chromedptest.Parallel(t)
	js, err := runtime.RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	mod, ok := runtime.Module(BehaviorName)
	if !ok {
		t.Fatalf("%s is not served by runtime.Module", BehaviorName)
	}
	block := runtime.BehaviorsJSON()
	if block == nil {
		t.Fatal("runtime.BehaviorsJSON returned nil")
	}
	b := &behaviorServer{}
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Write([]byte(js))
	})
	mux.HandleFunc("/__hui/ok", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	mux.HandleFunc("/__hui/fail", func(w http.ResponseWriter, r *http.Request) { http.Error(w, "no", http.StatusUnprocessableEntity) })
	mux.HandleFunc("/__gofastr/runtime/headless.js", func(w http.ResponseWriter, r *http.Request) {
		b.hits.Add(1)
		w.Header().Set("Content-Type", "application/javascript")
		w.Write([]byte(mod))
	})
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/__gofastr/runtime/"), ".js")
		w.Header().Set("Content-Type", "application/javascript")
		if src, ok := runtime.Module(name); ok {
			w.Write([]byte(src))
			return
		}
		http.NotFound(w, r)
	})
	for _, add := range extra {
		add(mux)
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { chromeShellPage(w, "", body) })
	b.srv = httptest.NewServer(mux)
	t.Cleanup(b.srv.Close)
	return b
}

func behaviorPage(t *testing.T, b *behaviorServer) context.Context {
	t.Helper()
	ctx := behaviorBrowserCtx(t)
	chromedptest.MustDof(t, ctx, "navigating to behavior page",
		chromedp.Navigate(b.srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
	)
	return ctx
}

func modLoadedExpr(modules ...string) string {
	if len(modules) == 0 {
		return bootSettledExpr
	}
	parts := make([]string, len(modules))
	for i, m := range modules {
		parts[i] = fmt.Sprintf(`window.__gofastr.loadedModules[%q]`, m)
	}
	return `!!(window.__gofastr && window.__gofastr.loadedModules && ` + strings.Join(parts, ` && `) + `)`
}

func openBehavior(t *testing.T, body string, modules ...string) context.Context {
	t.Helper()
	_, ctx := openBehaviorMux(t, body, nil, modules...)
	return ctx
}

func openBehaviorMux(t *testing.T, body string, extra func(*http.ServeMux), modules ...string) (*behaviorServer, context.Context) {
	t.Helper()
	var opts []func(*http.ServeMux)
	if extra != nil {
		opts = []func(*http.ServeMux){extra}
	}
	b := startBehaviorServer(t, body, opts...)
	ctx := behaviorPage(t, b)
	mustPoll(t, ctx, modLoadedExpr(modules...), "modules never loaded: "+strings.Join(modules, ","))
	return b, ctx
}

func pollTrue(ctx context.Context, js string) bool {
	for range 40 {
		var v bool
		if err := chromedp.Do(ctx, chromedptest.EvalInto(js, &v)); err == nil && v {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return false
}

func mustPoll(t *testing.T, ctx context.Context, js, msg string) {
	t.Helper()
	if !pollTrue(ctx, js) {
		t.Fatal(msg)
	}
}

func mustPollf(t *testing.T, ctx context.Context, js, format string, args ...any) {
	t.Helper()
	if !pollTrue(ctx, js) {
		t.Fatalf(format, args...)
	}
}

func mustEval(t *testing.T, ctx context.Context, js string) {
	t.Helper()
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](js))
}

func evalString(t *testing.T, ctx context.Context, js string) string {
	t.Helper()
	var s string
	chromedptest.MustDof(t, ctx, "eval "+js, chromedptest.EvalInto(js, &s))
	return s
}

func evalBool(t *testing.T, ctx context.Context, js string) bool {
	t.Helper()
	var v bool
	chromedptest.MustDof(t, ctx, "eval "+js, chromedptest.EvalInto(js, &v))
	return v
}

func evalInt(t *testing.T, ctx context.Context, js string) int {
	t.Helper()
	var n int
	chromedptest.MustDof(t, ctx, "eval "+js, chromedptest.EvalInto(js, &n))
	return n
}

func evalInto[T any](t *testing.T, ctx context.Context, js string) T {
	t.Helper()
	var v T
	chromedptest.MustDof(t, ctx, "eval "+js, chromedptest.EvalInto(js, &v))
	return v
}

func pressKey(key string) chromedp.Action[chromedp.Void] {
	return chromedp.Evaluate[chromedp.Void](fmt.Sprintf(
		`document.activeElement.dispatchEvent(new KeyboardEvent('keydown', {key: %q, bubbles: true, cancelable: true}))`, key))
}

func dispatchKey(t *testing.T, ctx context.Context, selector, key string) {
	t.Helper()
	target := `document.activeElement`
	if selector != "" {
		target = fmt.Sprintf(`document.querySelector(%q)`, selector)
	}
	mustEval(t, ctx, fmt.Sprintf(`%s.dispatchEvent(new KeyboardEvent('keydown', {key: %q, bubbles: true, cancelable: true}))`, target, key))
}

func mustClick(t *testing.T, ctx context.Context, selector string) {
	t.Helper()
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(selector)))
}

func mustFocus(t *testing.T, ctx context.Context, selector string) {
	t.Helper()
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS(selector)))
}

func mustSendKeys(t *testing.T, ctx context.Context, selector, text string) {
	t.Helper()
	chromedptest.MustDo(t, ctx, chromedp.SendKeys(chromedp.CSS(selector), text))
}

func readMenuRadioStates(t *testing.T, ctx context.Context, selector string) map[string]string {
	t.Helper()
	state := evalString(t, ctx, `JSON.stringify(Array.from(document.querySelectorAll('`+selector+`')).map(r => [r.textContent.trim(), r.getAttribute('aria-checked')]))`)
	var pairs [][2]string
	if err := json.Unmarshal([]byte(state), &pairs); err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, p := range pairs {
		out[p[0]] = p[1]
	}
	return out
}

func shellPage(w http.ResponseWriter, body string) { chromeShellPage(w, "", body) }

func chromeShellPage(w http.ResponseWriter, chrome, body string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	header := ""
	if chrome != "" {
		header = "<header>" + chrome + "</header>"
	}
	fmt.Fprintf(w, `<!doctype html><html><head><title>headless</title>`+
		`<script type="application/json" id="gofastr-behaviors">%s</script></head><body>`+
		`%s<main role="main"><span id="ready">ready</span>%s</main>`+
		`<script src="/__gofastr/runtime.js"></script></body></html>`, runtime.BehaviorsJSON(), header, body)
}

func awaitRelease(request *http.Request, release <-chan struct{}) bool {
	select {
	case <-release:
		return true
	case <-request.Context().Done():
		return false
	}
}

func waitSignal(t *testing.T, ch <-chan struct{}, d time.Duration, msg string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(d):
		t.Fatal(msg)
	}
}

var probeToastClasses = Classes{
	PartToastItem: "item", PartRoot: "row", PartToastToneWord: "tone", PartIcon: "ico",
	PartTitle: "ttl", PartBody: "bdy", PartDismiss: "dis", PartToastAction: "act",
	"root--success": "row--success", "root--danger": "row--danger",
}

func offlineBannerPage() string {
	return `<div id="wrap" data-hui-system="" data-hui-system-id="net" data-hui-system-offline="" hidden="" role="alert"><p>Connection lost</p><div><a href="/__hui/health" data-hui-network-retry="">Retry now</a></div></div>`
}

func toastStackWithTemplate() string {
	return string(ToastStack(ToastStackProps{ID: "stack", Label: "Notifications", Toasts: []render.HTML{
		ToastTemplate(ToastTemplateProps{Glyphs: map[string]string{"success": "✓", "danger": "✕"}}, probeToastClasses),
	}}, nil))
}

func enableFocusEmulation(t *testing.T, ctx context.Context) {
	t.Helper()
	chromedptest.MustDo(t, ctx, chromedptest.Send(emulation.SetFocusEmulationEnabled, emulation.SetFocusEmulationEnabledParams{Enabled: true}))
}

func focusEmulatedToastPage(t *testing.T, body string) context.Context {
	t.Helper()
	ctx := openBehavior(t, body, FeedbackBehaviorName)
	enableFocusEmulation(t, ctx)
	return ctx
}

// --- Network retry & Runtime Toast ---

func TestE2E_NetworkRetry2xxHidesTheBanner(t *testing.T) {
	_, ctx := openBehaviorMux(t, offlineBannerPage(), func(mux *http.ServeMux) {
		mux.HandleFunc("/__hui/health", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	}, FeedbackBehaviorName)
	mustEval(t, ctx, `window.__gofastr.networkStatus.reportFailure(); document.getElementById('wrap').hidden = false; document.querySelector('[data-hui-network-retry]').click()`)
	mustPoll(t, ctx, `document.getElementById('wrap').hidden`, "2xx health probe did not hide banner")
}

func TestE2E_NetworkRetryFailedProbeLeavesItShown(t *testing.T) {
	_, ctx := openBehaviorMux(t, offlineBannerPage(), func(mux *http.ServeMux) {
		mux.HandleFunc("/__hui/health", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) })
	}, FeedbackBehaviorName)
	mustEval(t, ctx, `document.getElementById('wrap').hidden = false; document.querySelector('[data-hui-network-retry]').click()`)
	if evalBool(t, ctx, `document.getElementById('wrap').hidden`) {
		t.Fatal("failed health probe hid banner")
	}
}

func TestE2E_NetworkRetryMarksChecking(t *testing.T) {
	release := make(chan struct{})
	var probes atomic.Int32
	_, ctx := openBehaviorMux(t, offlineBannerPage(), func(mux *http.ServeMux) {
		mux.HandleFunc("/__hui/health", func(w http.ResponseWriter, r *http.Request) {
			probes.Add(1)
			awaitRelease(r, release)
			w.WriteHeader(http.StatusServiceUnavailable)
		})
	}, FeedbackBehaviorName)
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	const link = `document.querySelector('[data-hui-network-retry]')`
	mustEval(t, ctx, `document.getElementById('wrap').hidden = false; `+link+`.click()`)
	mustPoll(t, ctx, `document.getElementById('wrap').getAttribute('data-state') === 'checking' && `+link+`.getAttribute('aria-busy') === 'true'`, "banner did not mark checking/aria-busy")
	mustEval(t, ctx, link+`.click()`)
	time.Sleep(200 * time.Millisecond)
	if n := probes.Load(); n != 1 {
		t.Errorf("second click while checking fired %d probes", n)
	}
	close(release)
	mustPoll(t, ctx, `!document.getElementById('wrap').hasAttribute('data-state') && !`+link+`.hasAttribute('aria-busy')`, "checking state did not clear")
	mustPoll(t, ctx, `!document.getElementById('wrap').hidden`, "failed probe hid banner")
}

func TestE2E_RuntimeToastSaysItsTone(t *testing.T) {
	ctx := openBehavior(t, string(ToastStack(ToastStackProps{ID: "stack", Label: "Notifications"}, nil)), FeedbackBehaviorName)
	mustEval(t, ctx, `window.__gofastr.toast({variant:'success', title:'Saved', body:'Your changes are persisted.'})`)
	mustPoll(t, ctx, `(function(){var s=document.querySelector('[data-hui-toast-stack] [data-hui-toast-tone]'); var n=s&&s.nextElementSibling; return !!s && s.textContent==='Success: ' && !!n && n.hasAttribute('data-hui-toast-title') && n.textContent==='Saved' && s.parentElement.className==='' && s.parentElement.querySelector('[data-hui-toast-icon]')===null;})()`,
		"runtime toast missing tone before title")
}

func TestE2E_RuntimeToastWearsTheTemplate(t *testing.T) {
	ctx := openBehavior(t, toastStackWithTemplate(), FeedbackBehaviorName)
	mustEval(t, ctx, `window.__gofastr.toast({variant:'success', title:'Saved'})`)
	mustPoll(t, ctx, `(function(){var r=document.querySelector('[data-hui-toast-stack] [data-hui-toast-id] [data-hui-toast]'); if(!r) return false; var ico=r.querySelector('[data-hui-toast-icon]'), d=r.querySelector('[data-hui-toast-dismiss]'); return r.className==='row row--success' && r.parentElement.className==='item' && r.getAttribute('role')==='status' && !!ico && ico.textContent==='✓' && ico.className==='ico' && r.querySelector('[data-hui-toast-title]').textContent==='Saved' && r.querySelector('[data-hui-toast-body]')===null && !!d && d.getAttribute('aria-label')==='Dismiss: Saved';})()`,
		"runtime toast did not wear template")
}

func TestE2E_RuntimeToastAction(t *testing.T) {
	ctx := openBehavior(t, toastStackWithTemplate(), FeedbackBehaviorName)
	mustEval(t, ctx, `window.__gofastr.toast({variant:'success', title:'Plain'});
		window.__gofastr.toast({variant:'success', title:'Empty', action:{label:'Broken', attrs:{'data-cui-rpc':''}}});
		window.__gofastr.toast({variant:'success', title:'Deleted', action:{label:'Undo', attrs:{'data-cui-rpc':'/undo', 'data-cui-rpc-method':'POST', 'data-cui-rpc-signal':'result', 'onclick':'window.__bad=1', 'data-cui-signal-set':'x', 'class':'evil'}}})`)
	mustPoll(t, ctx, `(function(){var rows=document.querySelectorAll('[data-hui-toast-stack] [data-hui-toast-id]'); if(rows.length!==3 || rows[0].querySelector('[data-hui-toast-action]')!==null || rows[1].querySelector('[data-hui-toast-action]')!==null) return false; var a=rows[2].querySelector('[data-hui-toast-action]'); return !!a && a.tagName==='BUTTON' && a.type==='button' && a.textContent==='Undo' && a.className==='act' && !a.hidden && a.getAttribute('data-cui-rpc')==='/undo' && a.getAttribute('data-cui-rpc-method')==='POST' && a.getAttribute('data-cui-rpc-signal')==='result' && !a.hasAttribute('onclick') && !a.hasAttribute('data-cui-signal-set');})()`,
		"action toast button contract mismatch")
	mustEval(t, ctx, `document.querySelector('[data-hui-toast-action]').click()`)
	mustPoll(t, ctx, `document.querySelectorAll('[data-hui-toast-stack] [data-hui-toast-id]').length===2`, "action click did not close row")
}

func TestE2E_AnAnsweredSubmitClosesTheLostRow(t *testing.T) {
	ctx := openBehavior(t, toastStackWithTemplate(), FeedbackBehaviorName)
	mustEval(t, ctx, `window.__gofastr.toast({variant:'error', title:'No answer', ttl:300, lost:true}); window.__gofastr.toast({title:'Other', ttl:0});`)
	const rows = `document.querySelectorAll('[data-hui-toast-stack] [data-hui-toast-id]')`
	mustPoll(t, ctx, rows+`.length===2`, "two rows never showed")
	mustEval(t, ctx, `document.body.dispatchEvent(new CustomEvent('gofastr:formresult', {bubbles:true, detail:{ok:true}}))`)
	mustPoll(t, ctx, rows+`.length===1 && `+rows+`[0].textContent.includes('Other')`, "lost row stayed after answered submit")
}

func TestE2E_ServerToastWithATTLLeaves(t *testing.T) {
	row := Toast(ToastProps{Tone: "info", Title: "Build started", TTLMS: 300}, nil)
	ctx := openBehavior(t, string(ToastStack(ToastStackProps{ID: "stack", Label: "Notifications", Toasts: []render.HTML{row}}, nil)), FeedbackBehaviorName)
	mustPoll(t, ctx, `document.querySelector('[data-hui-toast]') === null`, "server toast with TTL never left")
}

func TestE2E_ToastHoldsWhileFocused(t *testing.T) {
	ctx := focusEmulatedToastPage(t, toastStackWithTemplate()+`<button id="out">out</button>`)
	id := evalString(t, ctx, `window.__gofastr.toast({variant:'success', title:'Deleted', ttl:600, action:{label:'Undo', attrs:{'data-cui-rpc':'/undo'}}})`)
	timer := `window.__gofastr._toastTimers.get(` + "`" + id + "`" + `).timer`
	for _, s := range []struct{ js, want, why string }{
		{`document.querySelector('[data-hui-toast-action]').focus()`, `=== 0`, "focus did not pause timer"},
		{`(function(){var r=document.querySelector('[data-hui-toast-id]');r.dispatchEvent(new MouseEvent('mouseenter'));r.dispatchEvent(new MouseEvent('mouseleave'));})()`, `=== 0`, "pointer leave resumed while focused"},
		{`document.getElementById('out').focus(); window.__t1 = ` + timer, `!== 0`, "focus leave did not re-arm timer"},
		{`document.querySelector('[data-hui-toast-id]').dispatchEvent(new MouseEvent('mouseleave'))`, `=== window.__t1`, "second leave orphaned timer"},
	} {
		mustEval(t, ctx, s.js)
		if !evalBool(t, ctx, timer+` `+s.want) {
			t.Fatal(s.why)
		}
	}
}

// --- Bell, Toast Arrival, Focus, Island Focus, Live Regions ---

func TestBellKeepsLabelWithLiveCount(t *testing.T) {
	words := DefaultStrings()
	words.NotificationCount = "{{n}} pendientes"
	body := NotificationBell(NotificationBellProps{ID: "inbox", Href: "/inbox", Label: "Inbox", UnreadBind: &Bind{Signal: "inbox"}}, nil) +
		NotificationBell(NotificationBellProps{ID: "alerts", Href: "/alerts", Label: "Alerts {{n}} & news", UnreadCount: 7, UnreadBind: &Bind{Signal: "alerts"}, Strings: words}, nil)
	ctx := openBehavior(t, string(body), BellBehaviorName)
	if !evalBool(t, ctx, `document.getElementById('inbox').getAttribute('aria-label') === 'Inbox: 0 unread notifications' && document.getElementById('alerts').getAttribute('aria-label') === 'Alerts {{n}} & news: 7 pendientes'`) {
		t.Error("initial bell label mismatch")
	}
	mustEval(t, ctx, `window.__gofastr.setSignal('inbox', 23); window.__gofastr.setSignal('alerts', 0);`)
	mustPoll(t, ctx, `document.getElementById('inbox').getAttribute('aria-label') === 'Inbox: 23 unread notifications' && document.getElementById('alerts').getAttribute('aria-label') === 'Alerts {{n}} & news: 0 pendientes'`,
		"signal update broke bell label")
}

func TestServerToastArrivalHasLiveRole(t *testing.T) {
	stack := ToastStack(ToastStackProps{Label: "News", ID: "news"}, nil)
	rows := Toast(ToastProps{ID: "default", Title: "Saved"}, nil) +
		Toast(ToastProps{ID: "polite", Title: "Synced", Live: LivePolite}, nil) +
		Toast(ToastProps{ID: "assertive", Title: "Failed", Live: LiveAssertive}, nil)
	_, ctx := openBehaviorMux(t, string(stack), func(mux *http.ServeMux) {
		mux.HandleFunc("/news", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(rows))
		})
	})
	mustEval(t, ctx, `fetch('/news').then(r => r.text()).then(m => document.getElementById('news').insertAdjacentHTML('beforeend', m))`)
	mustPoll(t, ctx, `document.querySelectorAll('#news [data-hui-toast]').length === 3`, "server toasts never arrived")
	if !evalBool(t, ctx, `['default', 'polite', 'assertive'].every(id => { const row = document.getElementById(id); return row.getAttribute('role') === (id === 'assertive' ? 'alert' : 'status') && !row.hasAttribute('aria-live'); }) && !document.getElementById('news').hasAttribute('aria-live')`) {
		t.Fatal("server toast lacks role-only live region")
	}
}

type toastFocusCase struct {
	name     string
	neighbor bool
	tabIndex string
}

func TestToastDismissRestoresFocus(t *testing.T) {
	chromedptest.Parallel(t)
	for _, control := range []string{"dismiss", "action"} {
		for _, tc := range []toastFocusCase{{"external", false, "0"}, {"next", true, "0"}, {"programmatic", false, "-1"}} {
			t.Run(control+"/"+tc.name, func(t *testing.T) { toastDismissRestoresFocus(t, control, tc) })
		}
	}
}

func toastDismissRestoresFocus(t *testing.T, control string, tc toastFocusCase) {
	_, ctx := openBehaviorMux(t, `<button id="origin" tabindex="`+tc.tabIndex+`">Origin</button>`+toastStackWithTemplate(), func(mux *http.ServeMux) {
		mux.HandleFunc("/undo", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	}, FeedbackBehaviorName)
	enableFocusEmulation(t, ctx)
	mustEval(t, ctx, `document.getElementById('origin').focus();
		window.__firstToast = window.__gofastr.toast({title:'First', ttl:60000, action:{label:'Undo', attrs:{'data-cui-rpc':'/undo'}}});
		window.__firstRow = document.querySelector('[data-hui-toast-id="' + window.__firstToast + '"]');
		window.__firstTimer = window.__gofastr._toastTimers.get(window.__firstToast);`)
	if tc.neighbor {
		mustEval(t, ctx, `window.__nextToast = window.__gofastr.toast({title:'Next'});`)
	}
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`window.__firstRow.querySelector('[data-hui-toast-`+control+`]').focus()`),
		chromedptest.PressEnter(),
	)
	mustPoll(t, ctx, `!window.__firstRow.isConnected`, "toast did not leave")
	want := `document.activeElement === document.getElementById('origin')`
	if tc.neighbor {
		want = `document.activeElement === document.querySelector('[data-hui-toast-id="' + window.__nextToast + '"] [data-hui-toast-dismiss]')`
	}
	mustPollf(t, ctx, want, "focus dropped: %s", evalString(t, ctx, `document.activeElement.tagName`))
	mustPoll(t, ctx, `window.__firstTimer.timer === 0 && !window.__gofastr._toastTimers.has(window.__firstToast)`, "leaving toast timer rearmed")
}

func TestToastFocusSkipsUnavailableRows(t *testing.T) {
	ctx := focusEmulatedToastPage(t, toastStackWithTemplate())
	mustEval(t, ctx, `(() => {
		window.__previous = window.__gofastr.toast({title:'Previous'});
		const current = window.__gofastr.toast({title:'Current'});
		const next = window.__gofastr.toast({title:'Unavailable'});
		document.querySelector('[data-hui-toast-id="' + next + '"] button').disabled = true;
		const c = document.querySelector('[data-hui-toast-id="' + current + '"] [data-hui-toast-dismiss]');
		c.focus(); c.click();
	})()`)
	mustPoll(t, ctx, `document.activeElement === document.querySelector('[data-hui-toast-id="' + window.__previous + '"] [data-hui-toast-dismiss]')`, "did not skip unavailable next row")
}

func TestToastRemovalRespectsNewFocus(t *testing.T) {
	ctx := focusEmulatedToastPage(t, `<button id="origin">Origin</button><button id="other">Other</button>`+toastStackWithTemplate())
	mustEval(t, ctx, `(() => { document.getElementById('origin').focus();
		const id = window.__gofastr.toast({title:'Leaving'});
		window.__row = document.querySelector('[data-hui-toast-id="' + id + '"]');
		const d = window.__row.querySelector('[data-hui-toast-dismiss]');
		d.focus(); d.click(); document.getElementById('other').focus(); })()`)
	mustPoll(t, ctx, `!window.__row.isConnected && document.activeElement.id === 'other'`, "dismissal stole external focus")
	mustEval(t, ctx, `(() => { const id = window.__gofastr.toast({title:'Timed', ttl:50}); window.__timed = document.querySelector('[data-hui-toast-id="' + id + '"]'); })()`)
	mustPoll(t, ctx, `!window.__timed.isConnected && document.activeElement.id === 'other'`, "timed removal stole external focus")
}

func TestToastCapacityPreservesFocus(t *testing.T) {
	ctx := focusEmulatedToastPage(t, toastStackWithTemplate())
	mustEval(t, ctx, `document.querySelector('[data-cui-toast-stack]').setAttribute('data-hui-toast-max', '1');
		const id = window.__gofastr.toast({title:'First'});
		document.querySelector('[data-hui-toast-id="' + id + '"] [data-hui-toast-dismiss]').focus();
		window.__latest = window.__gofastr.toast({title:'Second'});`)
	mustPoll(t, ctx, `document.activeElement === document.querySelector('[data-hui-toast-id="' + window.__latest + '"] [data-hui-toast-dismiss]')`, "capacity eviction dropped focus")
}

type islandToastCase struct {
	name      string
	ttl       int
	moveFocus bool
	refuse    bool
}

func TestIslandToastReturnsFocus(t *testing.T) {
	chromedptest.Parallel(t)
	for _, tc := range []islandToastCase{{name: "persistent"}, {name: "timed", ttl: 60000}, {name: "focus moved", moveFocus: true}, {name: "refused dismissal", refuse: true}} {
		t.Run(tc.name, func(t *testing.T) { islandToastReturnsFocus(t, tc) })
	}
}

func islandToastReturnsFocus(t *testing.T, tc islandToastCase) {
	requested, release := make(chan struct{}, 1), make(chan struct{}, 1)
	toast := Toast(ToastProps{ID: "server-toast", Title: "Saved", TTLMS: tc.ttl, DismissHref: "/dismiss", Island: Island{Endpoint: "/island/dismiss", Signal: "notices"}}, nil)
	region := render.HTML(`<div data-cui-signal="notices" data-cui-signal-mode="html">` + string(toast) + `</div>`)
	body := `<button id="origin">Origin</button><button id="other">Other</button>` + string(ToastStack(ToastStackProps{Label: "News", Toasts: []render.HTML{region}}, nil))
	_, ctx := openBehaviorMux(t, body, func(mux *http.ServeMux) {
		mux.HandleFunc("/island/dismiss", func(w http.ResponseWriter, r *http.Request) {
			requested <- struct{}{}
			<-release
			w.Header().Set("Content-Type", "text/html")
			if tc.refuse {
				http.Error(w, "dismissal refused", http.StatusConflict)
				return
			}
			w.WriteHeader(http.StatusOK)
		})
	}, FeedbackBehaviorName)
	t.Cleanup(func() { close(release) })
	enableFocusEmulation(t, ctx)
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.getElementById('origin').focus(); document.querySelector('#server-toast [data-hui-toast-dismiss]').focus()`),
		chromedptest.PressEnter(),
	)
	waitSignal(t, requested, 5*time.Second, "dismiss did not reach Island endpoint")
	want := "origin"
	if tc.moveFocus {
		want = "other"
		mustEval(t, ctx, `document.getElementById('other').focus()`)
	}
	release <- struct{}{}
	if tc.refuse {
		mustPoll(t, ctx, `window.__gofastr.getSignal('notices')?.ok === false`, "refused dismissal missing signal")
		mustPoll(t, ctx, `document.activeElement === document.querySelector('#server-toast [data-hui-toast-dismiss]')`, "refused dismissal moved focus")
		return
	}
	mustPoll(t, ctx, `!document.getElementById('server-toast')`, "Island response did not remove toast")
	mustPollf(t, ctx, `document.activeElement.id === '`+want+`'`, "Island dismissal focus = %s, want %s", evalString(t, ctx, `document.activeElement.tagName + '#' + document.activeElement.id`), want)
}

func TestRuntimeToastUsesRoleOnly(t *testing.T) {
	chromedptest.Parallel(t)
	for _, tc := range []struct{ name, body string }{
		{"bare", string(ToastStack(ToastStackProps{Label: "Updates"}, nil))},
		{"template", toastStackWithTemplate()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := openBehavior(t, tc.body, FeedbackBehaviorName)
			if !evalBool(t, ctx, `['info', 'success', 'warning', 'danger'].every(variant => {
				const id = window.__gofastr.toast({variant, title: variant});
				const item = document.querySelector('[data-hui-toast-id="' + id + '"]');
				const row = item.querySelector('[data-hui-toast]') || item;
				return row.getAttribute('role') === (['warning', 'danger'].includes(variant) ? 'alert' : 'status') && !row.hasAttribute('aria-live');
			})`) {
				t.Fatal("runtime toast duplicates live semantics")
			}
		})
	}
}

func TestSortableLiveUsesRoleOnly(t *testing.T) {
	browser, _ := sortableServer(t, sortablePage(SortableItem{Key: "a", Label: "Alpha"}, SortableItem{Key: "b", Label: "Beta"}), false)
	ctx := behaviorPage(t, browser)
	mustPoll(t, ctx, modLoadedExpr(SortableListBehaviorName), "sortable did not load")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-hui-sort-key="a"]').focus()`), pressKey(" "))
	if !evalBool(t, ctx, `(() => { const live = document.getElementById('hui-sortable-live'); return live?.getAttribute('role') === 'status' && !live.hasAttribute('aria-live'); })()`) {
		t.Fatal("sortable live region duplicates live semantics")
	}
}

// --- Table Select-All & Selection Digits ---

func TestE2E_SelectAllGovernsItsRows(t *testing.T) {
	box := func(v string) render.HTML {
		return Choice(ChoiceProps{Type: "checkbox", Name: "ids", Value: v, Label: "Select " + v}, nil)
	}
	table := func(id string, n int) string {
		rows := make([]Row, n)
		for i := range rows {
			v := id + string(rune('a'+i))
			rows[i] = Row{ID: v, Cells: map[string]render.HTML{"pick": box(v), "name": render.Text(v)}}
		}
		return string(Table(TableProps{ID: id, Columns: []Column{{Key: "pick", SelectAll: "ids"}, {Key: "name", Header: "Name"}}, Rows: rows}, nil))
	}
	ctx := openBehavior(t, table("one", 3)+table("two", 1), BehaviorName)
	state := func() map[string]any {
		return evalInto[map[string]any](t, ctx, `(() => {
			const all = document.querySelector('#one [data-hui-table-select-all]');
			const rows = [...document.querySelectorAll('#one input[name=ids]')].map(b => b.checked);
			return {checked: all.checked, mixed: all.indeterminate, rows: rows.join(','), other: document.querySelector('#two input[name=ids]').checked};
		})()`)
	}
	mustClick(t, ctx, `#one [data-hui-table-select-all]`)
	if g := state(); g["rows"] != "true,true,true" || g["checked"] != true || g["other"] != false {
		t.Fatalf("select-all check: %v", g)
	}
	mustClick(t, ctx, `#one input[value=oneb]`)
	if g := state(); g["checked"] != false || g["mixed"] != true {
		t.Fatalf("partial selection: %v", g)
	}
	mustClick(t, ctx, `#one input[value=oneb]`)
	if g := state(); g["checked"] != true || g["mixed"] != false {
		t.Fatalf("recheck last row: %v", g)
	}
	mustClick(t, ctx, `#one [data-hui-table-select-all]`)
	if g := state(); g["rows"] != "false,false,false" || g["checked"] != false || g["mixed"] != false {
		t.Fatalf("select-all clear: %v", g)
	}
}

func TestE2E_SelectionCountUsesPageDigits(t *testing.T) {
	sel := Selection(SelectionProps{Floating: true, Form: "bulk", Bar: render.HTML(`<form id="bulk"></form>`),
		Body: render.HTML(`<input type="checkbox" id="r1" name="ids" value="1" form="bulk">`)}, nil)
	ctx := openBehavior(t, string(sel), BehaviorName)
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.documentElement.lang = 'ar-EG'`), chromedp.Click(chromedp.ID(`r1`)))
	mustPoll(t, ctx, `document.querySelector('[data-hui-selection-count]').textContent === (1).toLocaleString('ar-EG') && (1).toLocaleString('ar-EG') === '١'`,
		"selection count did not use ar-EG digits")
}

func TestSelectionInitialCountUsesTheReadersDigits(t *testing.T) {
	t.Parallel()
	ctx := i18n.WithContext(context.Background(), i18n.Locale{Tag: "ar-EG"})
	if i18n.Number(ctx, 0) == "0" {
		t.Skip("number formatter writes ar-EG zero as 0")
	}
	h := Selection(SelectionProps{Floating: true, Strings: (*Strings)(nil).ForRequest(ctx),
		Bar: render.HTML(`<form id="bulk"></form>`), Body: render.HTML(`<input type="checkbox" form="bulk">`)}, nil)
	hasAll(t, h, `<span data-hui-selection-count="">`+i18n.Number(ctx, 0)+`</span>`)
}

func TestE2E_OverlayDetachReleasesScrollLock(t *testing.T) {
	t.Parallel()
	ctx := overlayPage(t)
	var locked, unlocked, cleared bool
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.CSS(`#demo-drawer [data-hui-overlay-trigger]`)),
		chromedp.Poll[chromedp.Void](`document.querySelector('#demo-drawer dialog')?.open === true`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedptest.EvalInto(`window.__gofastr.doc.scrollLocked() === true && document.documentElement.style.overflow === 'hidden'`, &locked),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('demo-drawer').remove(); window.dispatchEvent(new CustomEvent('gofastr:navigate')); true`),
		chromedp.Poll[chromedp.Void](`window.__gofastr.doc.scrollLocked() === false && document.documentElement.style.overflow === ''`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedptest.EvalInto(`window.__gofastr.doc.scrollLocked() === false`, &unlocked),
		chromedptest.EvalInto(`document.documentElement.style.overflow === ''`, &cleared),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !locked {
		t.Fatal("open overlay did not acquire scroll lock")
	}
	if !unlocked || !cleared {
		t.Errorf("detaching open overlay leaked scroll lock: unlocked=%v overflowCleared=%v", unlocked, cleared)
	}
}
