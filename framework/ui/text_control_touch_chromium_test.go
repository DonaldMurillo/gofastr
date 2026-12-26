package ui_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

// textEntry matches every element iOS Safari zooms into on focus. It
// names element types, not kit classes, so a new control cannot slip
// past a list of names.
const textEntry = `input:not([type=checkbox]):not([type=radio]):not([type=range]):not([type=color]):not([type=file]):not([type=hidden]):not([type=submit]):not([type=button]):not([type=reset]):not([type=image]), textarea, select`

// textControlPage renders every framework text-entry control, each in a
// box named for it, so a failure names the control.
func textControlPage(t *testing.T) string {
	t.Helper()
	_, palette := ui.CommandPalette(ui.CommandPaletteConfig{
		Commands:     []ui.PaletteCommand{{Label: "Invoices", Href: "/invoices"}},
		FallbackHref: "/commands",
	})
	var paletteBody render.HTML
	for _, s := range palette.Definition().Slots {
		if s.Name == "body" {
			paletteBody = s.Component.Render()
		}
	}
	if paletteBody == "" {
		t.Fatal("the command palette has no body slot")
	}
	controls := []struct {
		name string
		html render.HTML
	}{
		{"Field", ui.TextField(ui.TextFieldConfig{Name: "number", Label: "Number", ID: "number", Value: "INV-1010"})},
		{"Textarea", ui.TextArea(ui.TextAreaConfig{Name: "notes", Label: "Notes"})},
		{"Select", ui.Select(ui.SelectConfig{Name: "status", Label: "Status", Options: []ui.SelectOption{{Value: "open", Text: "Open"}}})},
		{"Combobox", ui.Combobox(ui.ComboboxConfig{ID: "cb", Name: "cb", Label: "Customer", Options: []ui.ComboboxOption{{Value: "a", Label: "Acme"}}})},
		{"InputGroup", ui.InputGroup(ui.InputGroupConfig{Prepend: render.Text("$"), Input: render.HTML(`<input name="amount" aria-label="Amount">`), Append: render.Text("USD")})},
		{"InputGroupSelect", ui.InputGroup(ui.InputGroupConfig{Prepend: render.Text("Unit"), Input: render.HTML(`<select name="unit" aria-label="Unit"><option>kg</option></select>`)})},
		{"NumberInput", ui.NumberInput(ui.NumberInputConfig{Name: "qty", Label: "Quantity", Min: 0, Max: 99, Value: 1})},
		{"TagInput", ui.TagInput(ui.TagInputConfig{Name: "tags", Label: "Tags", Values: []string{"go"}})},
		{"TimePicker", ui.TimePicker(ui.TimePickerConfig{Name: "at", Label: "Time"})},
		{"PasswordInput", ui.PasswordInput(ui.PasswordInputConfig{Name: "pw", ID: "pw"})},
		{"SearchInput", ui.SearchInput(ui.SearchInputConfig{Name: "q", ID: "q"})},
		{"DatePicker", ui.DatePicker(ui.DatePickerConfig{ID: "due", Label: "Due date", Name: "due_on", Value: "2026-11-05", Endpoint: "/island/due"})},
		{"GlobalSearch", ui.GlobalSearch(ui.GlobalSearchConfig{ID: "gs", Name: "gq", Label: "Search", RPCPath: "/search", SignalName: "results", NoScriptAction: "/search"})},
		{"CommandPalette", render.HTML(`<div data-cui-comp="ui-cmd-palette">` + string(paletteBody) + `</div>`)},
		{"OneTimeCode", ui.OneTimeCode(ui.OneTimeCodeConfig{Field: headless.FieldControl{ID: "otp"}})},
		{"ColorField", ui.ColorField(ui.ColorFieldConfig{Name: "tint", Value: "#38bdf8", SwatchLabel: "Tint"})},
		{"SectionMenuFilter", interactive.SectionMenu(interactive.SectionMenuConfig{Filter: true, Groups: []interactive.SectionGroup{{Label: "Docs", Items: []interactive.SectionItem{{Label: "Intro", Href: "/intro"}}}}})},
	}
	var b strings.Builder
	for _, c := range controls {
		fmt.Fprintf(&b, `<section data-control=%q>%s</section>`, c.name, c.html)
	}
	return b.String()
}

type textControlSize struct {
	Control string  `json:"control"`
	Tag     string  `json:"tag"`
	Size    float64 `json:"size"`
}

type textControlProbe struct {
	Coarse  bool              `json:"coarse"`
	Fine    bool              `json:"fine"`
	Empty   []string          `json:"empty"`
	Sizes   []textControlSize `json:"sizes"`
	Visited int               `json:"visited"`
}

const textControlProbeJS = `(() => {
	const sizes = [], empty = [];
	let visited = 0;
	for (const box of document.querySelectorAll('section[data-control]')) {
		const els = box.querySelectorAll(` + "`" + textEntry + "`" + `);
		if (els.length === 0) empty.push(box.dataset.control);
		for (const el of els) {
			visited++;
			sizes.push({control: box.dataset.control + (el.className ? " ." + String(el.className).split(" ")[0] : ""), tag: el.tagName.toLowerCase() + (el.type ? "[" + el.type + "]" : ""), size: parseFloat(getComputedStyle(el).fontSize)});
		}
	}
	return {coarse: matchMedia("(pointer: coarse)").matches, fine: matchMedia("(pointer: fine)").matches, empty, sizes, visited};
})()`

func serveTextControlPage(t *testing.T, th style.Theme, body string) string {
	t.Helper()
	var css strings.Builder
	for _, e := range registry.All() {
		css.WriteString(e.CSSFor(th))
		css.WriteString("\n")
	}
	head := "<style>" + th.CSSCustomProperties() + "\n" + css.String() + "</style>"
	return themeTestPageWithHead(t, head, body).URL
}

func measureTextControls(t *testing.T, url string, browser []chromedptest.Option, opts ...chromedp.Action[chromedp.Void]) textControlProbe {
	t.Helper()
	var got textControlProbe
	ctx := chromedptest.Context(t, browser...)
	acts := append(append([]chromedp.Action[chromedp.Void]{}, opts...),
		chromedp.Navigate(url), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedptest.EvalInto(textControlProbeJS, &got))
	if err := chromedp.Do(ctx, acts...); err != nil {
		t.Fatalf("probe: %v", err)
	}
	if len(got.Empty) > 0 {
		t.Fatalf("these controls rendered no text-entry element, so the check proves nothing for them: %v", got.Empty)
	}
	return got
}

func assertTouchFloorSizes(t *testing.T, got textControlProbe, width, height int64) {
	t.Helper()
	if !got.Coarse {
		t.Fatalf("the touch context reports no coarse pointer, so the check proves nothing: %+v", got)
	}
	for _, s := range got.Sizes {
		if s.Size < 16 {
			t.Errorf("%s %s is %vpx at %dx%d on touch, want at least 16px or iOS zooms on focus", s.Control, s.Tag, s.Size, width, height)
		}
	}
	t.Logf("%d text-entry elements checked", got.Visited)
}

func assertDesktopMouseSizes(t *testing.T, got textControlProbe) {
	t.Helper()
	if !got.Fine {
		t.Fatalf("the desktop context reports no fine pointer, so the check proves nothing: %+v", got)
	}
	// The palette's search and the code cells are drawn large on
	// purpose; every other control keeps the dense text-sm.
	large := map[string]bool{"CommandPalette": true, "OneTimeCode": true}
	for _, s := range got.Sizes {
		name, _, _ := strings.Cut(s.Control, " ")
		if large[name] {
			if s.Size < 16 {
				t.Errorf("%s %s is %vpx on a desktop mouse, want its 16px floor", s.Control, s.Tag, s.Size)
			}
			continue
		}
		if s.Size != 14 {
			t.Errorf("%s %s is %vpx on a desktop mouse, want the dense 14px", s.Control, s.Tag, s.Size)
		}
	}
}

// Text controls are 14px on a desktop mouse, but iOS Safari zooms the
// page into a focused control under 16px. A phone in landscape is wider
// than md, so only the coarse-pointer floor holds it at 16px there.
func TestTextControlsFloorAt16pxInChrome(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	body := textControlPage(t)
	standard := serveTextControlPage(t, theme.Default(), body)
	compactTheme := theme.Default()
	compactTheme.Typography.Base.Value = "0.8125rem"
	compactTheme.Typography.SM.Value = "0.75rem"
	compact := serveTextControlPage(t, compactTheme, body)

	touch := chromedptest.Send(emulation.SetTouchEmulationEnabled, emulation.SetTouchEmulationEnabledParams{Enabled: true, MaxTouchPoints: 5})
	coarseMedia := chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		return chromedp.Do(ctx, chromedptest.Send(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Features: []*emulation.MediaFeature{{Name: "pointer", Value: "coarse"}}}))
	})
	// A CI runner's headless Chrome answers pointer: none, so the mouse
	// browser pins a fine pointer that hovers.
	mouseBrowser := []chromedptest.Option{chromedptest.AllocatorOptions(chromedp.Flag("blink-settings",
		"primaryPointerType=4,availablePointerTypes=4,primaryHoverType=2,availableHoverTypes=2"))}

	for _, tc := range []struct {
		name          string
		url           string
		width, height int64
	}{
		{"iPhone portrait", standard, 390, 844},
		{"iPhone landscape", standard, 932, 430},
		{"iPad", standard, 820, 1180},
		{"compact theme, iPhone landscape", compact, 932, 430},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := measureTextControls(t, tc.url, nil, chromedp.EmulateViewport(tc.width, tc.height), touch, coarseMedia)
			assertTouchFloorSizes(t, got, tc.width, tc.height)
		})
	}

	t.Run("desktop mouse", func(t *testing.T) {
		got := measureTextControls(t, standard, mouseBrowser, chromedp.EmulateViewport(1280, 800))
		assertDesktopMouseSizes(t, got)
	})
}
