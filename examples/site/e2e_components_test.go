package main

import (
	"bytes"
	"context"
	"fmt"
	"image/png"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	cdnetwork "github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"

	"github.com/DonaldMurillo/gofastr/framework/testkit/axetest"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

func assertCompCount(t *testing.T, path, sel string, minCount int) {
	t.Helper()
	ctx, _ := e2eVisit(t, path)
	if n := evalInt(t, ctx, `document.querySelectorAll('`+sel+`').length`); n < minCount {
		t.Errorf("%s: expected ≥%d of %s, got %d", path, minCount, sel, n)
	}
}

func assertCompHeading(t *testing.T, path string) {
	t.Helper()
	ctx, _ := e2eVisit(t, path)
	if evalStr(t, ctx, `document.querySelector('h1')?.textContent || ''`) == "" {
		t.Errorf("expected a heading on %s", path)
	}
}

func assertCompAttr(t *testing.T, path, sel, attr, want string) {
	t.Helper()
	ctx, _ := e2eVisit(t, path)
	if got := evalStr(t, ctx, `document.querySelector('`+sel+`')?.getAttribute('`+attr+`') || ''`); got != want {
		t.Errorf("%s %s[%s] = %q, want %q", path, sel, attr, got, want)
	}
}

// ─── Component showcase smoke & ARIA checks ──────────────────────────────────

func TestE2E_NewComponents_KbdPrimitive(t *testing.T) {
	chromedptest.Parallel(t)
	assertCompCount(t, "/components/kbd", "main kbd", 2)
}

func TestE2E_NewComponents_AvatarGroupOverflow(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/avatargroup")
	if n := evalInt(t, ctx, `document.querySelectorAll('[data-cui-comp="ui-avatar-group"] .fui-avatar').length`); n < 1 {
		t.Errorf("expected ≥1 avatar rendered, got %d", n)
	}
	if ov := evalStr(t, ctx, `document.querySelector('[data-cui-comp="ui-avatar-group"] .fui-avatar-group__overflow')?.textContent || ''`); !strings.Contains(ov, "+") {
		t.Errorf("expected overflow chip with +N, got %q", ov)
	}
}

func TestE2E_NewComponents_ShortcutHintRendersChips(t *testing.T) {
	chromedptest.Parallel(t)
	assertCompCount(t, "/components/shortcuthint", `[data-cui-comp="ui-shortcut-hint"]`, 1)
}
func TestE2E_NewComponents_SegmentedControlRole(t *testing.T) {
	chromedptest.Parallel(t)
	assertCompAttr(t, "/components/segmented", `.fui-segmented[role="radiogroup"]`, "role", "radiogroup")
}
func TestE2E_NewComponents_ConfirmActionPageLoads(t *testing.T) {
	chromedptest.Parallel(t)
	assertCompHeading(t, "/components/confirmaction")
}
func TestE2E_NewComponents_FilterChipBarToolbarRole(t *testing.T) {
	chromedptest.Parallel(t)
	assertCompCount(t, "/components/filterchipbar", `[data-cui-comp="ui-filter-bar"] .fui-tag`, 1)
}
func TestE2E_NewComponents_ComboboxPageLoads(t *testing.T) {
	chromedptest.Parallel(t)
	assertCompHeading(t, "/components/combobox")
}

func TestE2E_NewComponents_TreeViewARIA(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/tree")
	if r := evalStr(t, ctx, `document.querySelector('[role="tree"]')?.getAttribute('role') || ''`); r != "tree" {
		t.Errorf("expected role=tree, got %q", r)
	}
	if n := evalInt(t, ctx, `document.querySelectorAll('[role="tree"] > [role="treeitem"]').length`); n < 2 {
		t.Errorf("expected ≥2 root treeitems, got %d", n)
	}
	if ex := evalStr(t, ctx, `document.getElementById('guide-tree-app')?.getAttribute('aria-expanded') || ''`); ex != "true" {
		t.Errorf("expected guide-tree-app aria-expanded=true, got %q", ex)
	}
}

func TestE2E_NewComponents_BannerVariantsAndRoles(t *testing.T) {
	chromedptest.Parallel(t)
	assertCompCount(t, "/components/banner", `[data-cui-comp="ui-banner"]`, 1)
}
func TestE2E_NewComponents_TimelineItems(t *testing.T) {
	chromedptest.Parallel(t)
	assertCompCount(t, "/components/timeline", `[data-cui-comp="ui-timeline"] .fui-timeline__item`, 3)
}

func TestE2E_NewComponents_RatingRadioGroup(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/rating")
	if r := evalStr(t, ctx, `document.querySelector('[data-cui-comp="ui-rating"]')?.getAttribute('role') || ''`); r != "radiogroup" {
		t.Errorf("expected role=radiogroup, got %q", r)
	}
	if n := evalInt(t, ctx, `document.querySelectorAll('[data-cui-comp="ui-rating"] input[type=radio]').length`); n < 5 {
		t.Errorf("expected ≥5 radios, got %d", n)
	}
}

func TestE2E_NewComponents_ColorPickerNativeInput(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/colorpicker")
	if n := evalInt(t, ctx, `document.querySelectorAll('[data-cui-comp="ui-color-picker"] input[type=color]').length`); n < 1 {
		t.Errorf("expected ≥1 native color input, got %d", n)
	}
	if evalStr(t, ctx, `document.querySelector('[data-cui-comp="ui-color-picker"] input[type=color]')?.value || ''`) == "" {
		t.Error("expected initial Value reflected as input value")
	}
}

func TestE2E_NewComponents_CommandPalettePageLoads(t *testing.T) {
	chromedptest.Parallel(t)
	assertCompHeading(t, "/components/commandpalette")
}
func TestE2E_Container_RendersDivWithMaxWidth(t *testing.T) {
	chromedptest.Parallel(t)
	assertCompCount(t, "/components/container", `[data-cui-comp="ui-container"]`, 1)
}

func TestE2E_Disclosure_OpenAndKeyboard(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/disclosure")
	open0 := evalBool(t, ctx, `(window.__open0 = document.querySelector('[data-cui-comp="fui-collapsible"]').hasAttribute('open'))`)
	mustDo(t, ctx,
		evalVoid(`document.querySelector('[data-cui-comp="fui-collapsible"] .fui-collapsible__summary').click()`),
		waitFor(`document.querySelector('[data-cui-comp="fui-collapsible"]').hasAttribute('open') !== window.__open0`),
	)
	if evalBool(t, ctx, `document.querySelector('[data-cui-comp="fui-collapsible"]').hasAttribute('open')`) == open0 {
		t.Errorf("clicking summary should toggle open; stayed %v", open0)
	}
}

func TestE2E_TimePicker_NativeInputAndLabel(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/timepicker")
	if n := evalInt(t, ctx, `document.querySelectorAll('[data-cui-comp="ui-time-picker"] input[type=time]').length`); n < 1 {
		t.Errorf("expected ≥1 native time input, got %d", n)
	}
	if evalStr(t, ctx, `document.querySelector('[data-cui-comp="ui-time-picker"] label')?.getAttribute('for') || ''`) == "" {
		t.Error("expected <label for=…> wired to the time input")
	}
}

func TestE2E_Toolbar_RoleAndGroups(t *testing.T) {
	chromedptest.Parallel(t)
	assertCompAttr(t, "/components/toolbar", `[data-cui-comp="ui-toolbar"]`, "role", "group")
}

func TestE2E_Sparkline_RendersSVGPath(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/sparkline")
	if evalInt(t, ctx, `document.querySelectorAll('[data-cui-comp="ui-sparkline"]').length`) < 1 ||
		evalInt(t, ctx, `document.querySelectorAll('[data-cui-comp="ui-sparkline"] path').length`) < 1 {
		t.Error("expected ≥1 sparkline with ≥1 line path")
	}
}

func TestE2E_PieChart_RendersSlices(t *testing.T) {
	chromedptest.Parallel(t)
	assertCompCount(t, "/components/piechart", `[data-cui-comp="ui-pie-chart"]`, 1)
}
func TestE2E_BarChart_RendersBars(t *testing.T) {
	chromedptest.Parallel(t)
	assertCompCount(t, "/components/barchart", `[data-cui-comp="ui-bar-chart"] rect.fui-bar-chart__bar`, 4)
}
func TestE2E_LineChart_SeriesAndLegend(t *testing.T) {
	chromedptest.Parallel(t)
	assertCompCount(t, "/components/linechart", `[data-cui-comp="ui-line-chart"] path.fui-line-chart__line`, 1)
}
func TestE2E_JSONViewer_DetailsNodes(t *testing.T) {
	chromedptest.Parallel(t)
	assertCompCount(t, "/components/jsonviewer", `[data-cui-comp="ui-json-viewer"] details.fui-json-viewer__node`, 1)
}
func TestE2E_DiffViewer_UnifiedPresent(t *testing.T) {
	chromedptest.Parallel(t)
	assertCompCount(t, "/components/diffviewer", `[data-cui-comp="ui-diff-viewer"]`, 1)
}
func TestE2E_Markdown_RendersHeadings(t *testing.T) {
	chromedptest.Parallel(t)
	assertCompCount(t, "/components/markdown", `[data-cui-comp="ui-markdown"] h2`, 1)
}
func TestE2E_TOC_PageLoads(t *testing.T) {
	chromedptest.Parallel(t)
	assertCompCount(t, "/components/toc", `[data-cui-comp="ui-toc"]`, 1)
}
func TestE2E_Gallery_PageLoads(t *testing.T) {
	chromedptest.Parallel(t)
	assertCompHeading(t, "/components/gallery")
}
func TestE2E_Lightbox_PageLoads(t *testing.T) {
	chromedptest.Parallel(t)
	assertCompHeading(t, "/components/lightbox")
}
func TestE2E_NotificationBell_PageLoads(t *testing.T) {
	chromedptest.Parallel(t)
	assertCompHeading(t, "/components/notificationbell")
}
func TestE2E_SortableList_PageLoads(t *testing.T) {
	chromedptest.Parallel(t)
	assertCompHeading(t, "/components/sortablelist")
}
func TestE2E_GlobalSearch_PageLoads(t *testing.T) {
	chromedptest.Parallel(t)
	assertCompHeading(t, "/components/globalsearch")
}

func TestE2E_Carousel_PrevNextScrollsTrack(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/carousel")
	x1 := evalFloat(t, ctx, `(window.__cx0 = document.querySelector('[data-hui-carousel] [data-hui-carousel-track]').scrollLeft)`)
	mustDo(t, ctx,
		evalVoid(`document.querySelector('[data-hui-carousel] [data-hui-carousel-next]').click()`),
		waitFor(`(() => { const x = document.querySelector('[data-hui-carousel] [data-hui-carousel-track]').scrollLeft; const still = x === window.__cxLast; window.__cxLast = x; return still && x > window.__cx0; })()`),
	)
	if x2 := evalFloat(t, ctx, `document.querySelector('[data-hui-carousel] [data-hui-carousel-track]').scrollLeft`); x2 <= x1 {
		t.Errorf("Next button should scroll the track; before=%f after=%f", x1, x2)
	}
}

// ─── Component interactions ──────────────────────────────────────────────────

func TestE2E_SegmentedControl_ClickSlidesIndicator(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/segmented")
	if evalStr(t, ctx, `document.querySelector('.fui-segmented input:checked')?.value || ''`) == "" {
		t.Error("expected an initial checked radio")
	}
	mustDo(t, ctx,
		evalVoid(`document.querySelectorAll('.fui-segmented')[0].querySelectorAll('input[type="radio"]')[0].click()`),
		waitFor(`document.querySelector('.fui-segmented input:checked')?.value === 'compact'`),
	)
	if got := evalStr(t, ctx, `document.querySelector('.fui-segmented input:checked')?.value || ''`); got != "compact" {
		t.Errorf("expected compact checked after click, got %q", got)
	}
}

func TestE2E_SegmentedControl_EqualWidthColumns(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/segmented")
	ws := evalInto[[]int](t, ctx, `Array.from(document.querySelector('.fui-segmented').querySelectorAll('.fui-segmented__option'), o => Math.round(o.getBoundingClientRect().width))`)
	if len(ws) < 2 || ws[0] != ws[1] {
		t.Errorf("option widths must be equal (grid 1fr), got %v", ws)
	}
}

func TestE2E_Slider_OutputMirrorsValue(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/slider")
	if evalStr(t, ctx, `document.querySelector('input[type=range]')?.value || ''`) == "" {
		t.Fatal("slider not found")
	}
	mustDo(t, ctx,
		evalVoid(`const r = document.querySelector('input[type=range]'); if (r) { r.value = '24'; r.dispatchEvent(new Event('input', {bubbles: true})); }`),
		waitFor(`(() => { const r = document.querySelector('input[type=range]'); const o = r && document.querySelector('output[for="' + r.id + '"]'); return !!o && o.textContent === '24'; })()`),
	)
	if got := evalStr(t, ctx, `(() => { const r = document.querySelector('input[type=range]'); return r ? (document.querySelector('output[for="' + r.id + '"]')?.textContent || '') : ''; })()`); got != "24" {
		t.Errorf("output should reflect 24, got %q", got)
	}
}

func TestE2E_NumberInput_PlusIncrementsValue(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/numberinput")
	before := evalStr(t, ctx, `(window.__qty0 = document.querySelector('input[type=number][name="retries"]')?.value || '')`)
	if before == "" {
		t.Fatal("numberinput retries not found")
	}
	mustDo(t, ctx, evalVoid(`document.querySelector('[data-hui-number-input-increment]')?.click()`), waitFor(`document.querySelector('input[type=number][name="retries"]').value !== window.__qty0`))
	if after := evalStr(t, ctx, `document.querySelector('input[type=number][name="retries"]')?.value || ''`); after == before {
		t.Errorf("+ button should increment value; before=%q after=%q", before, after)
	}
}

func TestE2E_NumberInput_MinusClampsToMin(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/numberinput",
		evalVoid(`const i = document.querySelector('input[type=number][name="timeout_sec"]'); window.__qty0 = i?.value; const b = document.querySelector('[data-hui-number-input-for="guide-ni-timeout"][data-hui-number-input-decrement]'); if (b) { b.click(); b.click(); b.click(); }`),
		waitFor(`document.querySelector('input[type=number][name="timeout_sec"]').value !== window.__qty0`),
	)
	val := evalStr(t, ctx, `document.querySelector('input[type=number][name="timeout_sec"]')?.value || ''`)
	if v, _ := strconv.ParseFloat(val, 64); val == "" || v != 5 {
		t.Errorf("− button should clamp to Min=5; got value=%q", val)
	}
}

func TestE2E_TagInput_EnterCommitsChip(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/taginput")
	before := evalInt(t, ctx, `(window.__chips0 = document.querySelectorAll('[data-cui-comp="ui-tag-input"] [data-hui-tag-input-remove]').length)`)
	mustDo(t, ctx, focusCSS(`[data-hui-tag-input-field]`), sendCSS(`[data-hui-tag-input-field]`, "rust"), chromedp.KeyEvent(kb.Enter),
		waitFor(`document.querySelectorAll('[data-cui-comp="ui-tag-input"] [data-hui-tag-input-remove]').length !== window.__chips0`))
	if after := evalInt(t, ctx, `document.querySelectorAll('[data-cui-comp="ui-tag-input"] [data-hui-tag-input-remove]').length`); after != before+1 {
		t.Errorf("Enter should add 1 chip; before=%d after=%d", before, after)
	}
}

func TestE2E_TagInput_LegitSubmitNotEatenAfterEnter(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/taginput",
		focusCSS(`[data-hui-tag-input-field]`), sendCSS(`[data-hui-tag-input-field]`, "first"), chromedp.KeyEvent(kb.Enter),
		evalVoid(`window.__laterTask = false; setTimeout(() => { window.__laterTask = true; }, 0)`),
		waitFor(`window.__laterTask === true`),
	)
	if !evalBool(t, ctx, `(() => { const f = document.querySelector('[data-hui-tag-input-field]').form; if (!f) return false; let reached = false; f.addEventListener('submit', e => { reached = !e.defaultPrevented; e.preventDefault(); }, {once: true}); f.dispatchEvent(new Event('submit', {bubbles:true, cancelable:true})); return reached; })()`) {
		t.Error("legit submit after Enter-in-tag-input was swallowed")
	}
}

func TestE2E_TagInput_BackspaceRemovesLast(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/taginput")
	before := evalInt(t, ctx, `(window.__chips0 = document.querySelectorAll('[data-cui-comp="ui-tag-input"] [data-hui-tag-input-remove]').length)`)
	mustDo(t, ctx, focusCSS(`[data-hui-tag-input-field]`), chromedp.KeyEvent(kb.Backspace),
		waitFor(`document.querySelectorAll('[data-cui-comp="ui-tag-input"] [data-hui-tag-input-remove]').length !== window.__chips0`))
	if after := evalInt(t, ctx, `document.querySelectorAll('[data-cui-comp="ui-tag-input"] [data-hui-tag-input-remove]').length`); after != before-1 {
		t.Errorf("Backspace should remove 1 chip; before=%d after=%d", before, after)
	}
}

func TestE2E_AnimatedCounter_SSRRendersValue(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/animatedcounter")
	if evalStr(t, ctx, `document.querySelector('[data-hui-counter-animate] .fui-animated-counter__value')?.textContent || ''`) == "" {
		t.Error("AnimatedCounter value should be rendered")
	}
}

func TestE2E_Disclosure_ClickSummaryToggles(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/disclosure")
	openA := evalBool(t, ctx, `(window.__open0 = document.querySelectorAll('[data-cui-comp="fui-collapsible"]')[0].hasAttribute('open'))`)
	mustDo(t, ctx,
		evalVoid(`document.querySelectorAll('[data-cui-comp="fui-collapsible"]')[0].querySelector('.fui-collapsible__summary').click()`),
		waitFor(`document.querySelectorAll('[data-cui-comp="fui-collapsible"]')[0].hasAttribute('open') !== window.__open0`),
	)
	if evalBool(t, ctx, `document.querySelectorAll('[data-cui-comp="fui-collapsible"]')[0].hasAttribute('open')`) == openA {
		t.Errorf("summary click should toggle open; stayed %v", openA)
	}
}

func TestE2E_RangeSlider_CrossClampPreventsCross(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/rangeslider",
		evalVoid(`const lo = document.querySelector('input[name="guide-latency-min"]'), hi = document.querySelector('input[name="guide-latency-max"]'); if (lo && hi) { lo.value = String(parseFloat(hi.value) + 50); lo.dispatchEvent(new Event('input', {bubbles: true})); }`),
		waitFor(`parseFloat(document.querySelector('input[name="guide-latency-min"]').value) <= parseFloat(document.querySelector('input[name="guide-latency-max"]').value)`),
	)
	lo := evalStr(t, ctx, `document.querySelector('input[name="guide-latency-min"]')?.value || ''`)
	hi := evalStr(t, ctx, `document.querySelector('input[name="guide-latency-max"]')?.value || ''`)
	if lo == "" || hi == "" {
		t.Fatal("guide-latency-min/max inputs not found")
	}
	loN, _ := strconv.ParseFloat(lo, 64)
	hiN, _ := strconv.ParseFloat(hi, 64)
	if loN > hiN {
		t.Errorf("cross-clamp failed: lo=%s > hi=%s", lo, hi)
	}
}

func TestE2E_RangeSlider_ValueMirrorUpdates(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/rangeslider")
	before := evalStr(t, ctx, `(window.__out0 = document.querySelector('[data-hui-range-slider-output]')?.textContent || '')`)
	if before == "" {
		t.Fatal("range slider output not found")
	}
	mustDo(t, ctx,
		evalVoid(`const lo = document.querySelector('input[name="guide-latency-min"]'); if (lo) { lo.value = '40'; lo.dispatchEvent(new Event('input', {bubbles: true})); }`),
		waitFor(`document.querySelector('[data-hui-range-slider-output]').textContent !== window.__out0`),
	)
	if after := evalStr(t, ctx, `document.querySelector('[data-hui-range-slider-output]')?.textContent || ''`); after == before {
		t.Errorf("output mirror should change; before=%q after=%q", before, after)
	}
}

func TestE2E_Banner_DismissHidesElement(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/banner",
		evalVoid(`localStorage.removeItem("hui.system.dismissed"); document.cookie = "gofastr.banner-dismiss.feature-filter-chips-2026-05=;path=/;max-age=0"`),
		chromedp.Reload(), pageReady(),
	)
	const hiddenExpr = `(document.querySelector("[data-hui-system-id]")?.closest('[data-cui-comp="ui-banner"]')?.hasAttribute("hidden") ?? null) + ""`
	if before := evalStr(t, ctx, hiddenExpr); before != "false" {
		t.Fatalf("persistent banner before click = %q, want false", before)
	}
	mustDo(t, ctx, evalVoid(`document.querySelector("[data-hui-system-dismiss]")?.click()`), waitFor(`document.querySelector("[data-hui-system-id]").closest('[data-cui-comp="ui-banner"]').hasAttribute("hidden")`))
	if after := evalStr(t, ctx, hiddenExpr); after != "true" {
		t.Errorf("clicking dismiss should hide banner; hidden=%s", after)
	}
}

func TestE2E_TreeView_ArrowRightExpandsLazyBranch(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/tree")
	if evalStr(t, ctx, `document.getElementById('guide-tree-assets')?.getAttribute('aria-expanded') || ''`) == "" {
		t.Fatal("guide-tree-assets treeitem not found")
	}
	mustDo(t, ctx, evalVoid(`document.querySelector('#guide-tree-assets [data-hui-tree-toggle]')?.click()`), waitFor(`document.getElementById('guide-tree-assets').getAttribute('aria-expanded') === 'true'`))
	if got := evalStr(t, ctx, `document.getElementById('guide-tree-assets')?.getAttribute('aria-expanded') || ''`); got != "true" {
		t.Errorf("guide-tree-assets aria-expanded = %q, want true", got)
	}
}

func TestE2E_TreeView_ArrowDownMovesFocus(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/tree",
		focusCSS(`#guide-tree-app`), waitFor(`document.activeElement?.id === 'guide-tree-app'`),
		chromedp.KeyEvent(kb.ArrowDown), waitFor(`document.activeElement?.id === 'guide-tree-screens'`),
	)
	if id := evalStr(t, ctx, `document.activeElement.id`); id != "guide-tree-screens" {
		t.Errorf("ArrowDown focused %q, want guide-tree-screens", id)
	}
}

func TestE2E_FileDropzone_AriaRegionAndDragoverClass(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/dropzone")
	if r := evalStr(t, ctx, `document.querySelector('.fui-drop__zone')?.getAttribute('role') || ''`); r != "region" {
		t.Errorf("dropzone role = %q, want region", r)
	}
	mustDo(t, ctx,
		evalVoid(`document.querySelector('.fui-drop__zone')?.dispatchEvent(new DragEvent('dragenter', {bubbles: true, cancelable: true, dataTransfer: new DataTransfer()}))`),
		waitFor(`document.querySelector('.fui-drop').hasAttribute('data-hui-drop-over')`),
	)
	if !evalBool(t, ctx, `document.querySelector('.fui-drop').hasAttribute('data-hui-drop-over')`) {
		t.Error("expected data-hui-drop-over on dragenter")
	}
	mustDo(t, ctx,
		evalVoid(`document.querySelector('.fui-drop__zone')?.dispatchEvent(new DragEvent('dragleave', {bubbles: true, cancelable: true, relatedTarget: document.body}))`),
		waitFor(`!document.querySelector('.fui-drop').hasAttribute('data-hui-drop-over')`),
	)
	if evalBool(t, ctx, `document.querySelector('.fui-drop').hasAttribute('data-hui-drop-over')`) {
		t.Error("data-hui-drop-over should be removed on dragleave")
	}
}

func TestE2E_ToggleAction_CommitUntoggle(t *testing.T) {
	chromedptest.Parallel(t)
	const btn = `document.querySelector('[data-hui-action][data-hui-action-endpoint]:not([data-hui-action-group])')`
	ctx, _ := e2eVisit(t, "/components/toggleaction")
	if got := evalStr(t, ctx, btn+`.getAttribute('data-state')`); got != "idle" {
		t.Errorf("initial data-state = %q, want idle", got)
	}
	mustDo(t, ctx, evalVoid(btn+`.click()`), waitFor(btn+`.getAttribute('data-state') === 'committed'`))
	if evalStr(t, ctx, btn+`.getAttribute('data-state')`) != "committed" ||
		evalStr(t, ctx, btn+`.getAttribute('aria-pressed')`) != "true" ||
		!evalBool(t, ctx, `!`+btn+`.querySelector('[data-hui-action-done]').hidden`) {
		t.Error("committed toggle action state mismatch")
	}
	mustDo(t, ctx, evalVoid(btn+`.click()`), waitFor(btn+`.getAttribute('data-state') === 'idle'`))
	if got := evalStr(t, ctx, btn+`.getAttribute('data-state')`); got != "idle" {
		t.Errorf("data-state after untoggle = %q, want idle", got)
	}
}

func TestE2E_ToggleAction_GroupMutex(t *testing.T) {
	chromedptest.Parallel(t)
	const group = `document.querySelectorAll('[data-hui-action-group="guide-digest-freq"]')`
	ctx, _ := e2eVisit(t, "/components/toggleaction")
	if evalStr(t, ctx, group+`[0].getAttribute('data-state')`) != "committed" || evalStr(t, ctx, group+`[1].getAttribute('data-state')`) != "idle" {
		t.Error("initial group mutex states wrong")
	}
	mustDo(t, ctx, evalVoid(group+`[1].click()`), waitFor(group+`[1].getAttribute('data-state') === 'committed' && `+group+`[0].getAttribute('data-state') === 'idle'`))
	if evalStr(t, ctx, group+`[0].getAttribute('data-state')`) != "idle" || evalStr(t, ctx, group+`[1].getAttribute('data-state')`) != "committed" {
		t.Error("group mutex did not flip Free→idle / Pro→committed")
	}
}

func TestE2E_ToggleAction_RebindAfterSwap(t *testing.T) {
	chromedptest.Parallel(t)
	const btn = `document.querySelector('[data-hui-action][data-hui-action-endpoint]:not([data-hui-action-group])')`
	ctx, _ := e2eVisit(t, "/components/toggleaction",
		waitMod("headless"),
		evalVoid(`window.__swapScanned = false; const b = `+btn+`; b.outerHTML = window.__gofastr._html(b.outerHTML); setTimeout(() => { window.__swapScanned = true; }, 0);`),
		waitFor(`window.__swapScanned === true`),
		evalVoid(btn+`.click()`), waitFor(btn+`.getAttribute('data-state') === 'committed'`),
	)
	if got := evalStr(t, ctx, btn+`.getAttribute('data-state')`); got != "committed" {
		t.Errorf("data-state after swap-and-click = %q, want committed", got)
	}
}

func TestE2E_OptimisticAction_RebindAfterSwap(t *testing.T) {
	chromedptest.Parallel(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	var fetches atomic.Int32
	chromedp.Listen(ctx, func(ev any) {
		if req, ok := ev.(*cdnetwork.EventRequestWillBeSent); ok && strings.Contains(req.Request.URL, "/headless.js") {
			fetches.Add(1)
		}
	})
	const btn = `document.querySelector('[data-hui-action-endpoint="/__site/optimistic/edit/ok"]')`
	mustDo(t, ctx,
		chromedptest.Send(cdnetwork.Enable, cdnetwork.EnableParams{}),
		chromedp.Navigate(base+"/components/optimisticinlineedit"),
		waitMod("headless"),
		evalVoid(`window.__swapScanned = false; const b = `+btn+`; b.outerHTML = window.__gofastr._html(b.outerHTML); setTimeout(() => { window.__swapScanned = true; }, 0);`),
		waitFor(`window.__swapScanned === true`),
		evalVoid(btn+`.click()`), waitFor(btn+`.getAttribute('data-state') === 'committed'`),
	)
	if got := evalStr(t, ctx, btn+`.getAttribute('data-state')`); got != "committed" {
		t.Errorf("data-state after swap-and-click = %q, want committed", got)
	}
	if !evalBool(t, ctx, `!!window.__gofastr.loadedModules?.['headless']`) {
		t.Error("loadedModules.headless is unset")
	}
	if n := fetches.Load(); n != 1 {
		t.Errorf("headless.js fetched %d times across swap, want 1", n)
	}
}

// ─── Overlays, toast, menu, sidebar, surfaces ────────────────────────────────

func TestE2E_Modal_OpensWithCorrectARIA(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	ctx, _ := e2eVisit(t, "/components/modal",
		evalVoid(`document.querySelector('button[data-cui-open="site-demo-modal"]').click()`),
		waitFor(`(() => { const el = document.querySelector('[data-cui-widget="site-demo-modal"]'); return !!el && !el.hasAttribute('hidden') && getComputedStyle(el).display !== 'none' && el.matches(':modal'); })()`),
	)
	const sel = `document.querySelector('[data-cui-widget="site-demo-modal"]')`
	if tag := evalStr(t, ctx, sel+`?.tagName.toLowerCase()`); tag != "dialog" {
		t.Errorf("modal root = <%s>, want <dialog>", tag)
	}
	if !evalBool(t, ctx, `!!`+sel+`?.matches(':modal')`) {
		t.Error("modal should match :modal")
	}
	if lbl := evalStr(t, ctx, sel+`?.getAttribute('aria-labelledby')`); lbl != "site-demo-modal-heading" {
		t.Errorf("aria-labelledby = %q, want site-demo-modal-heading", lbl)
	}
}

func TestE2E_Modal_EscClosesAndReturnsFocus(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	ctx, _ := e2eVisit(t, "/components/modal",
		evalVoid(`const b = document.querySelector('button[data-cui-open="site-demo-modal"]'); b.focus(); b.click();`),
		waitFor(`(() => { const el = document.querySelector('[data-cui-widget="site-demo-modal"]'); return !!el && !el.hasAttribute('hidden') && getComputedStyle(el).display !== 'none'; })()`),
		pageReady(),
		evalVoid(`document.dispatchEvent(new KeyboardEvent('keydown', {key: 'Escape', bubbles: true}))`),
		waitFor(`(() => { const el = document.querySelector('[data-cui-widget="site-demo-modal"]'); const closed = !el || el.hasAttribute('hidden') || getComputedStyle(el).display === 'none'; return closed && document.documentElement.style.overflow === '' && document.activeElement === document.querySelector('button[data-cui-open="site-demo-modal"]'); })()`),
	)
	if !evalBool(t, ctx, `(() => { const el = document.querySelector('[data-cui-widget="site-demo-modal"]'); return !el || el.hasAttribute('hidden') || getComputedStyle(el).display === 'none'; })()`) {
		t.Error("modal should be dismissed after Esc")
	}
	if ov := evalStr(t, ctx, `document.documentElement.style.overflow`); ov != "" {
		t.Errorf("overflow = %q, want ''", ov)
	}
	if !evalBool(t, ctx, `document.activeElement === document.querySelector('button[data-cui-open="site-demo-modal"]')`) {
		t.Error("focus should return to opener button on close")
	}
}

func TestE2E_Modal_DeepLinkOpensFromURL(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	ctx, _ := e2eVisit(t, "/components/modal?modal=user-edit&user_id=42",
		waitFor(`(document.querySelector('[data-cui-widget="site-demo-modal"] h3')?.textContent || '').includes('Edit user')`),
	)
	if h := evalStr(t, ctx, `document.querySelector('[data-cui-widget="site-demo-modal"] h3')?.textContent`); !strings.Contains(h, "Edit user") {
		t.Errorf("deeplinked modal heading = %q, want Edit user", h)
	}
}

func TestE2E_Drawer_OpensWithBackdropAndScrollLock(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	const sel = `document.querySelector('[data-cui-widget="site-demo-drawer"]')`
	ctx, _ := e2eVisit(t, "/components/drawer",
		evalVoid(`document.querySelector('button[data-cui-open="site-demo-drawer"]').click()`),
		waitFor(`!!`+sel+`?.matches(':modal') && document.documentElement.style.overflow === 'hidden'`),
	)
	if evalStr(t, ctx, sel+`?.tagName.toLowerCase()`) != "dialog" ||
		!evalBool(t, ctx, `!!`+sel+`?.matches(':modal')`) ||
		evalStr(t, ctx, `document.documentElement.style.overflow`) != "hidden" {
		t.Error("drawer did not open as scroll-locked modal dialog")
	}
}

func TestE2E_Toast_ServerHeaderFiresToast(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	ctx, _ := e2eVisit(t, "/components/toast",
		evalVoid(`document.getElementById('guide-toast-server-header').click()`),
		waitFor(`Array.from(document.querySelectorAll('.fui-notification__title')).some(n => n.textContent.includes('Saved'))`),
	)
	if titles := evalStr(t, ctx, `Array.from(document.querySelectorAll('.fui-notification__title'), n => n.textContent).join(',')`); !strings.Contains(titles, "Saved") {
		t.Errorf("expected server toast 'Saved' in %q", titles)
	}
}

func TestE2E_Toast_ClientJSAPIFiresToast(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	ctx, _ := e2eVisit(t, "/components/toast",
		evalVoid(`window.__gofastr.toast({variant: 'danger', title: 'Test alert', body: 'body'})`),
		waitFor(`document.querySelector('.fui-notification__title')?.textContent === 'Test alert'`),
	)
	if evalStr(t, ctx, `document.querySelector('.fui-notification__title')?.textContent`) != "Test alert" ||
		evalStr(t, ctx, `document.querySelector('.fui-notification')?.getAttribute('role')`) != "alert" ||
		evalBool(t, ctx, `document.querySelector('.fui-notification')?.hasAttribute('aria-live')`) {
		t.Error("danger client toast contract mismatch")
	}
}

func TestE2E_Menu_RolesAndKeyboardNav(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	ctx, _ := e2eVisit(t, "/components/menu")
	if evalStr(t, ctx, `document.querySelector('summary.fui-menu__trigger')?.getAttribute('aria-haspopup')`) != "menu" {
		t.Error("expected aria-haspopup=menu")
	}
	mustDo(t, ctx,
		evalVoid(`document.querySelector('summary.fui-menu__trigger').click()`),
		waitFor(`(() => { const d = document.querySelector('summary.fui-menu__trigger').closest('details'), item = document.querySelector('[role="menuitem"]'); return d.open && !!item && item.getClientRects().length > 0; })()`),
	)
	if evalStr(t, ctx, `document.querySelector('[role="menu"]')?.getAttribute('role')`) != "menu" {
		t.Error("expected panel role=menu")
	}
	res := evalInto[struct{ Down, End, TypeA string }](t, ctx, `(() => {
		const items = document.querySelectorAll('[role="menuitem"]');
		const send = (el, key) => { el.dispatchEvent(new KeyboardEvent('keydown', {key, bubbles:true, cancelable:true})); return document.activeElement?.textContent.trim() || ''; };
		items[0].focus(); const down = send(items[0], 'ArrowDown');
		const end = send(document.activeElement, 'End');
		items[0].focus(); const typeA = send(items[0], 'a');
		return {down, end, typeA};
	})()`)
	if res.Down != "Copy invoice ID" || res.End != "Archive draft" || res.TypeA != "Archive draft" {
		t.Errorf("menu keyboard nav = %+v", res)
	}
}

func TestE2E_Sidebar_HamburgerOpensDrawer(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	const extractNav = `(root) => [...document.querySelectorAll(root + ' nav a[href]')].map(a => ({href: a.getAttribute('href') || '', label: (a.querySelector('.fui-sidebar__label')?.textContent || a.textContent || '').trim(), current: a.getAttribute('aria-current') || ''}))`
	type navLink struct{ Href, Label, Current string }
	ctx, _ := e2eVisit(t, "/components/sidebar")
	if !evalBool(t, ctx, `!!document.querySelector('button.fui-sidebar__hamburger[data-cui-open="guide-sidebar-drawer"]')`) {
		t.Fatal("hamburger trigger missing")
	}
	inlineLinks := evalInto[[]navLink](t, ctx, `(`+extractNav+`)('#example [data-hui-sidebar] .fui-sidebar__inline')`)
	mustDo(t, ctx,
		evalVoid(`document.querySelector('button.fui-sidebar__hamburger[data-cui-open="guide-sidebar-drawer"]')?.click()`),
		waitFor(`!!document.querySelector('[data-cui-widget="guide-sidebar-drawer"]')`),
	)
	if evalStr(t, ctx, `document.querySelector('[data-cui-widget="guide-sidebar-drawer"]')?.tagName.toLowerCase() ?? ''`) != "dialog" ||
		!evalBool(t, ctx, `!!document.querySelector('[data-cui-widget="guide-sidebar-drawer"]')?.matches(':modal')`) {
		t.Error("sidebar drawer did not open as modal dialog")
	}
	drawerLinks := evalInto[[]navLink](t, ctx, `(`+extractNav+`)('[data-cui-widget="guide-sidebar-drawer"]')`)
	if len(inlineLinks) == 0 || len(drawerLinks) != len(inlineLinks) {
		t.Fatalf("drawer links %d != inline links %d", len(drawerLinks), len(inlineLinks))
	}
	foundCurrent := false
	for i := range inlineLinks {
		if drawerLinks[i] != inlineLinks[i] {
			t.Errorf("drawer link[%d] = %+v, want %+v", i, drawerLinks[i], inlineLinks[i])
		}
		if drawerLinks[i].Href == "/components/sidebar" && drawerLinks[i].Current == "page" {
			foundCurrent = true
		}
	}
	if !foundCurrent {
		t.Errorf("sidebar drawer missing aria-current=page: %+v", drawerLinks)
	}
}

func TestE2E_SidebarVariantsAdaptAndPersist(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	const storageKey = "gofastr.sidebar.guide-sidebar-drawer.collapsed"
	ctx, _ := e2eVisit(t, "/components/sidebar",
		evalVoid(`localStorage.removeItem("`+storageKey+`")`),
		chromedp.Reload(), pageReady(),
		chromedp.WaitVisible(chromedp.CSS(`[data-hui-sidebar-toggle]`)),
		clickCSS(`[data-hui-sidebar-toggle]`),
	)
	collapsed := evalBool(t, ctx, `document.querySelector('[data-hui-sidebar]')?.dataset.collapsed === 'true'`)
	expanded := evalStr(t, ctx, `document.querySelector('[data-hui-sidebar-toggle]')?.getAttribute('aria-expanded') ?? ''`)
	labelHidden := evalBool(t, ctx, `(() => { const l = document.querySelector('[data-hui-sidebar] .fui-sidebar__label'), cs = getComputedStyle(l); return cs.position === 'absolute' && l.getBoundingClientRect().width <= 1 && cs.display !== 'none'; })()`)
	inlineWidth := evalFloat(t, ctx, `document.querySelector('[data-hui-sidebar] .fui-sidebar__inline').getBoundingClientRect().width`)
	mustDo(t, ctx, chromedp.Reload(), pageReady())
	persisted := evalBool(t, ctx, `document.querySelector('[data-hui-sidebar]')?.dataset.collapsed === 'true'`)
	offCanvas := evalInto[[]bool](t, ctx, `(() => {
		const s = document.querySelector('[data-hui-sidebar]');
		s.classList.remove('fui-sidebar--collapsible'); s.classList.add('fui-sidebar--off-canvas');
		s.querySelector('.fui-sidebar__hamburger').classList.replace('fui-sidebar__hamburger--collapsible', 'fui-sidebar__hamburger--off-canvas');
		return [getComputedStyle(s.querySelector('.fui-sidebar__inline')).display === 'none', getComputedStyle(s.querySelector('.fui-sidebar__hamburger')).display !== 'none'];
	})()`)
	if !collapsed || expanded != "false" || !labelHidden || inlineWidth > 80 {
		t.Errorf("collapsed state incomplete: collapsed=%v expanded=%q labelHidden=%v width=%.1f", collapsed, expanded, labelHidden, inlineWidth)
	}
	if !persisted {
		t.Error("collapsed state did not survive reload")
	}
	if len(offCanvas) != 2 || !offCanvas[0] || !offCanvas[1] {
		t.Errorf("off-canvas desktop state incorrect: %v", offCanvas)
	}
}

func TestE2E_ModalSlotPaintsSurface(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	ctx, _ := e2eVisit(t, "/components/modal",
		evalVoid(`document.querySelector('button[data-cui-open="site-demo-modal"]').click()`),
		waitFor(`(s => !!s && !['rgba(0, 0, 0, 0)', 'transparent'].includes(getComputedStyle(s).backgroundColor) && getComputedStyle(s).paddingTop !== '0px' && getComputedStyle(s).borderTopLeftRadius !== '0px')(document.querySelector('[data-cui-widget="site-demo-modal"] .cui-panel'))`),
	)
	got := evalInto[struct{ BG, PadTop, Radius string }](t, ctx, `(() => { const s = document.querySelector('[data-cui-widget="site-demo-modal"] .cui-panel'); if (!s) return {}; const cs = getComputedStyle(s); return {bg: cs.backgroundColor, padTop: cs.paddingTop, radius: cs.borderTopLeftRadius}; })()`)
	if got.BG == "" || got.BG == "rgba(0, 0, 0, 0)" || got.BG == "transparent" || got.PadTop == "0px" || got.Radius == "0px" {
		t.Errorf("modal surface incomplete: %+v", got)
	}
}

func TestE2E_SheetPaintsSurface(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	ctx, _ := e2eVisit(t, "/components/bottomsheet",
		evalVoid(`document.querySelector('button[data-cui-open="site-demo-bottomsheet"]').click()`),
		waitFor(`(w => !!w && !['rgba(0, 0, 0, 0)', 'transparent'].includes(getComputedStyle(w).backgroundColor))(document.querySelector('[data-cui-widget="site-demo-bottomsheet"]'))`),
	)
	if bg := evalStr(t, ctx, `(() => { const w = document.querySelector('[data-cui-widget="site-demo-bottomsheet"]'); return w ? getComputedStyle(w).backgroundColor : ''; })()`); bg == "" || bg == "rgba(0, 0, 0, 0)" || bg == "transparent" {
		t.Errorf("sheet background = %q", bg)
	}
}

func TestE2E_PaletteSlotUnstyled(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	ctx, _ := e2eVisit(t, "/",
		evalVoid(`document.querySelector('[data-cui-open="site-command-palette"]').click()`),
		waitFor(`(p => !!p && !!document.querySelector('[data-cui-widget="site-command-palette"] .cui-panel') && !['rgba(0, 0, 0, 0)', 'transparent', ''].includes(getComputedStyle(p).backgroundColor) && [...document.querySelectorAll('link[rel="stylesheet"]')].every(l => !!l.sheet))(document.querySelector('[data-cui-widget="site-command-palette"] [data-cui-comp="ui-cmd-palette"]'))`),
	)
	panelBG := evalStr(t, ctx, `(() => { const p = document.querySelector('[data-cui-widget="site-command-palette"] .cui-panel'); return p ? getComputedStyle(p).backgroundColor : ''; })()`)
	palBG := evalStr(t, ctx, `(() => { const c = document.querySelector('[data-cui-widget="site-command-palette"] [data-cui-comp="ui-cmd-palette"]'); return c ? getComputedStyle(c).backgroundColor : ''; })()`)
	if panelBG != "rgba(0, 0, 0, 0)" && panelBG != "transparent" {
		t.Errorf("panel background = %q — cmd-palette opt-out not applied", panelBG)
	}
	if palBG == "" || palBG == "rgba(0, 0, 0, 0)" || palBG == "transparent" {
		t.Errorf("palette own background = %q", palBG)
	}
}

// ─── Wave 7 + Primitives ─────────────────────────────────────────────────────

func TestE2E_Select_BasicRenders(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/select")
	if evalInt(t, ctx, `document.querySelectorAll('[data-cui-comp="ui-select"]').length`) < 1 ||
		!evalBool(t, ctx, `document.querySelector('[data-cui-comp="ui-form-field"] label.fui-field__label') !== null`) {
		t.Error("expected ui-select and fui-field__label")
	}
}

func TestE2E_Select_HasOptions(t *testing.T) {
	chromedptest.Parallel(t)
	assertCompCount(t, "/components/select", `select[data-cui-comp="ui-select"] option`, 3)
}

func TestE2E_Select_CustomArrow(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/select")
	if m := evalStr(t, ctx, `(() => { const s = document.querySelector('select[data-cui-comp="ui-select"]'); return s ? getComputedStyle(s.parentElement, '::after').maskImage : ''; })()`); m == "" || m == "none" {
		t.Error("expected chevron mask on select ::after")
	}
}

func TestE2E_AspectRatio_RendersBoxes(t *testing.T) {
	chromedptest.Parallel(t)
	assertCompCount(t, "/components/aspectratio", `[data-cui-comp="ui-aspect-ratio"]`, 1)
}

func TestE2E_AspectRatio_CSSAppliesAspectRatio(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/aspectratio")
	if ar := evalStr(t, ctx, `(() => { const el = document.querySelector('[data-cui-comp="ui-aspect-ratio"]'); return el ? getComputedStyle(el).aspectRatio : ''; })()`); ar == "" || ar == "auto" {
		t.Errorf("expected aspect-ratio CSS, got %q", ar)
	}
}

func TestE2E_SkipLink_Renders(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/skiplink")
	if evalStr(t, ctx, `document.querySelector('a[data-cui-comp="ui-skip-link"]')?.getAttribute('href') || ''`) == "" ||
		!strings.Contains(evalStr(t, ctx, `document.querySelector('a[data-cui-comp="ui-skip-link"]')?.textContent || ''`), "Skip") {
		t.Error("expected skip link with href and Skip text")
	}
}

func TestE2E_SkipLink_HiddenByDefault(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/skiplink")
	if !evalBool(t, ctx, `(() => { const l = document.querySelector('a[data-cui-comp="ui-skip-link"]'); if (!l) return false; const r = l.getBoundingClientRect(); return r.left < -100 || (r.width === 0 && r.height === 0); })()`) {
		t.Error("SkipLink should be off-screen by default")
	}
}

func TestE2E_ThemeToggle_Renders(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/themetoggle")
	if !evalBool(t, ctx, `document.querySelector('[data-hui-theme-cycle],[data-hui-theme-toggle]') !== null`) {
		t.Error("expected at least one ThemeToggle button")
	}
}

func TestE2E_ThemeToggle_ClickCyclesScheme(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/themetoggle")
	before := evalStr(t, ctx, `window.__schemeBefore = document.documentElement.getAttribute('data-color-scheme') || ''`)
	mustDo(t, ctx, evalVoid(`document.querySelector('[data-hui-theme-cycle]').click()`), waitFor(`(document.documentElement.getAttribute('data-color-scheme') || '') !== window.__schemeBefore`))
	if after := evalStr(t, ctx, `document.documentElement.getAttribute('data-color-scheme') || ''`); before == "" || after == "" || after == before {
		t.Errorf("data-color-scheme went %q → %q", before, after)
	}
}

func TestE2E_Sticky_Renders(t *testing.T) {
	chromedptest.Parallel(t)
	assertCompCount(t, "/components/sticky", `[data-cui-comp="ui-sticky"]`, 1)
}

func TestE2E_Sticky_TopHasStickyCSS(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/sticky")
	if pos := evalStr(t, ctx, `(() => { const el = document.querySelector('[data-cui-comp="ui-sticky"].fui-sticky--top'); return el ? getComputedStyle(el).position : 'none'; })()`); pos != "sticky" && pos != "-webkit-sticky" {
		t.Errorf("expected position:sticky, got %q", pos)
	}
}

func TestE2E_BackToTop_Renders(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/backtotop")
	if !evalBool(t, ctx, `document.querySelector('[data-hui-back-to-top]') !== null`) ||
		evalStr(t, ctx, `document.querySelector('[data-hui-back-to-top]')?.tagName?.toLowerCase() || ''`) != "a" ||
		evalStr(t, ctx, `document.querySelector('[data-hui-back-to-top]')?.getAttribute('aria-label') || ''`) == "" {
		t.Error("BackToTop anchor/aria-label contract failed")
	}
}

func TestE2E_BackToTop_HiddenByDefault(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/backtotop")
	if evalBool(t, ctx, `document.querySelector('[data-hui-back-to-top]')?.hasAttribute('data-hui-back-to-top-visible') || false`) {
		t.Error("expected visibility mark absent initially")
	}
}

func TestE2E_BackToTop_RuntimeModuleLoads(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/backtotop", waitMod("headless-navigation"))
	if !evalBool(t, ctx, `!!window.__gofastr?.loadedModules?.['headless-navigation']`) {
		t.Error("expected headless-navigation module loaded")
	}
}

func TestE2E_BackToTop_ScrollShowsButton(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/backtotop",
		evalVoid(`window.scrollTo(0, 600)`),
		waitFor(`!!document.querySelector('[data-hui-back-to-top]')?.hasAttribute('data-hui-back-to-top-visible')`),
	)
	if !evalBool(t, ctx, `document.querySelector('[data-hui-back-to-top]')?.hasAttribute('data-hui-back-to-top-visible') || false`) {
		t.Error("expected visibility mark after scrolling")
	}
}

func TestE2E_BackToTop_ClickScrollsToTop(t *testing.T) {
	chromedptest.Parallel(t)
	e2eVisit(t, "/components/backtotop",
		evalVoid(`window.scrollTo(0, 800)`),
		waitFor(`!!document.querySelector('[data-hui-back-to-top][data-hui-back-to-top-visible]')`),
		evalVoid(`document.querySelector('[data-hui-back-to-top][data-hui-back-to-top-visible]')?.click()`),
		waitFor(`window.scrollY === 0 && !document.querySelector('[data-hui-back-to-top-visible]')`),
	)
}

func TestE2E_Card_HeadingInsideTheCard(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/card")
	if evalStr(t, ctx, `document.querySelector('[data-cui-comp="ui-card"] h3')?.textContent.trim() || ''`) == "" {
		t.Error("card heading missing")
	}
	if r := evalStr(t, ctx, `document.querySelector('[data-cui-comp="ui-card"]')?.getAttribute('role') || ''`); r != "" {
		t.Errorf("card role = %q, want none", r)
	}
}

func TestE2E_Card_InteractiveIsAnchor(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/card")
	if evalStr(t, ctx, `document.querySelector('a[data-cui-comp="ui-card"]')?.tagName || ''`) != "A" ||
		evalStr(t, ctx, `document.querySelector('a[data-cui-comp="ui-card"]')?.getAttribute('href') || ''`) == "" {
		t.Error("interactive card must be an anchor with href")
	}
}

func TestE2E_OptimizedImage_HasWidthHeightAndLazyLoading(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/image")
	got := evalInto[struct{ W, H, Loading, Decoding string }](t, ctx, `(() => { const i = document.querySelector('.fui-image__img'); return {w: i?.getAttribute('width') || '', h: i?.getAttribute('height') || '', loading: i?.getAttribute('loading') || '', decoding: i?.getAttribute('decoding') || ''}; })()`)
	if got.W == "" || got.H == "" || got.Loading != "lazy" || got.Decoding != "async" {
		t.Errorf("image attrs = %+v", got)
	}
}

func TestE2E_Tooltip_TriggerHasAriaDescribedBy(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/tooltip")
	if evalStr(t, ctx, `document.querySelector('[data-cui-comp="ui-tooltip"] button')?.getAttribute('aria-describedby') || ''`) == "" ||
		evalStr(t, ctx, `document.querySelector('.fui-tooltip__pop')?.getAttribute('role') || ''`) != "tooltip" {
		t.Error("tooltip trigger aria-describedby or role=tooltip missing")
	}
}

func TestE2E_Tag_DismissButtonHasAccessibleLabel(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/tag")
	if !strings.HasPrefix(evalStr(t, ctx, `document.querySelector('a.fui-tag__dismiss')?.getAttribute('aria-label') || ''`), "Remove ") ||
		evalStr(t, ctx, `document.querySelector('a.fui-tag__dismiss')?.getAttribute('href') || ''`) == "" {
		t.Error("tag dismiss button aria-label or href missing")
	}
}

func TestE2E_Spinner_HasStatusRoleAndAriaBusy(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/spinner")
	if evalStr(t, ctx, `document.querySelector('[data-cui-comp="ui-spinner"]')?.getAttribute('role') || ''`) != "status" ||
		strings.TrimSpace(evalStr(t, ctx, `document.querySelector('[data-cui-comp="ui-spinner"] .fui-visually-hidden')?.textContent || ''`)) == "" {
		t.Error("spinner role=status or screen-reader label missing")
	}
}

func TestE2E_Divider_PlainUsesHR(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/divider")
	if tag := evalStr(t, ctx, `document.querySelector('hr[data-cui-comp="ui-divider"]')?.tagName || ''`); tag != "HR" {
		t.Errorf("plain divider tag = %q, want HR", tag)
	}
}

func TestE2E_FileUpload_NativeInputAndDropZone(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/fileupload")
	if evalStr(t, ctx, `document.querySelector('input[name="guide-attachments"]')?.getAttribute('type') || ''`) != "file" ||
		evalStr(t, ctx, `document.querySelector('input[name="guide-attachments"]')?.getAttribute('accept') || ''`) == "" ||
		!evalBool(t, ctx, `document.querySelector('[data-hui-drop]') !== null`) {
		t.Error("fileupload native input or drop hook missing")
	}
}

func TestE2E_FileUpload_PreviewShowsFilename(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/fileupload",
		evalVoid(`const input = document.querySelector('input[name="guide-attachments"]'); if (input) { const dt = new DataTransfer(); dt.items.add(new File(["ok"], "build.log", {type: "text/plain"})); input.files = dt.files; input.dispatchEvent(new Event('change', {bubbles: true})); }`),
		waitFor(`(document.querySelector('[data-cui-comp="ui-fileupload"] [data-hui-drop-list]')?.textContent || '').includes('build.log')`),
	)
	if p := evalStr(t, ctx, `document.querySelector('[data-cui-comp="ui-fileupload"] [data-hui-drop-list]')?.textContent || ''`); !strings.Contains(p, "build.log") {
		t.Errorf("chosen-files list = %q, want build.log", p)
	}
}

// ─── Multiselect, combobox, kanban, record summary, placeholder ──────────────

func TestE2E_MultiselectChipShowsLabel(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/multiselect", waitMod("headless-multiselect"), waitFor(`(document.querySelector('[data-hui-multiselect-chip-text]')?.textContent || '') !== ''`))
	if got := evalStr(t, ctx, `document.querySelector('[data-hui-multiselect-chip-text]')?.textContent || ''`); got != "US East (Virginia)" {
		t.Errorf("boot chip = %q, want US East (Virginia)", got)
	}
	mustDo(t, ctx, evalVoid(`document.getElementById('guide-regions-opt-1').click()`), waitFor(`document.querySelectorAll('[data-hui-multiselect-chip]').length === 2`))
	if evalInt(t, ctx, `document.querySelectorAll('[data-hui-multiselect-chip]').length`) != 2 ||
		evalStr(t, ctx, `Array.from(document.querySelectorAll('[data-hui-multiselect-chip-text]'), s => s.textContent).join('|')`) != "US East (Virginia)|EU Central (Frankfurt)" {
		t.Error("multiselect chips did not show both labels")
	}
}

func TestE2E_MultiselectChipRemove(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/multiselect",
		waitMod("headless-multiselect"),
		waitFor(`!!document.querySelector('[data-hui-multiselect-remove="guide-regions-opt-0"]')`),
		clickCSS(`[data-hui-multiselect-remove="guide-regions-opt-0"]`),
		waitFor(`document.querySelectorAll('[data-hui-multiselect-chip]').length === 0 && !document.getElementById('guide-regions-opt-0').checked`),
	)
	if evalInt(t, ctx, `document.querySelectorAll('[data-hui-multiselect-chip]').length`) != 0 || evalBool(t, ctx, `document.getElementById('guide-regions-opt-0').checked`) {
		t.Error("removing chip must leave 0 chips and uncheck checkbox")
	}
}

func TestE2E_ComboboxFilterAndSelect(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/combobox", waitMod("headless-combobox"))
	if evalStr(t, ctx, `document.getElementById('demo-combobox').getAttribute('aria-expanded')`) != "false" ||
		!evalBool(t, ctx, `document.getElementById('demo-combobox-listbox').hasAttribute('hidden')`) {
		t.Error("static combobox must SSR closed")
	}
	mustDo(t, ctx,
		sendID(`demo-combobox`, "acc"),
		waitFor(`Array.from(document.querySelectorAll('#demo-combobox-listbox [role="option"]')).filter(o => !o.hidden).length === 1`),
	)
	if evalInt(t, ctx, `Array.from(document.querySelectorAll('#demo-combobox-listbox [role="option"]')).filter(o => !o.hidden).length`) != 1 {
		t.Error("typing 'acc' should leave 1 visible option")
	}
	mustDo(t, ctx,
		evalVoid(`Array.from(document.querySelectorAll('#demo-combobox-listbox [role="option"]')).find(o => !o.hidden).click()`),
		waitFor(`document.getElementById('demo-combobox').value === 'accordion' && document.getElementById('demo-combobox-listbox').hasAttribute('hidden')`),
	)
	if evalStr(t, ctx, `document.getElementById('demo-combobox').value`) != "accordion" ||
		evalStr(t, ctx, `document.getElementById('demo-combobox').getAttribute('aria-expanded')`) != "false" ||
		!evalBool(t, ctx, `document.getElementById('demo-combobox-listbox').hasAttribute('hidden')`) {
		t.Error("picking option must fill value and close listbox")
	}
}

func TestE2E_ComboboxEscapeDismisses(t *testing.T) {
	chromedptest.Parallel(t)
	ctx, _ := e2eVisit(t, "/components/combobox",
		waitMod("headless-combobox"),
		clickID(`demo-combobox`), waitFor(`document.getElementById('demo-combobox').getAttribute('aria-expanded') === 'true'`),
	)
	if evalStr(t, ctx, `document.getElementById('demo-combobox').getAttribute('aria-expanded')`) != "true" {
		t.Error("click must open listbox")
	}
	mustDo(t, ctx, sendID(`demo-combobox`, kb.Escape), waitFor(`document.getElementById('demo-combobox').getAttribute('aria-expanded') === 'false' && document.getElementById('demo-combobox-listbox').hasAttribute('hidden')`))
	if evalStr(t, ctx, `document.getElementById('demo-combobox').getAttribute('aria-expanded')`) != "false" ||
		!evalBool(t, ctx, `document.getElementById('demo-combobox-listbox').hasAttribute('hidden')`) {
		t.Error("Escape must dismiss open listbox")
	}
}

func kanbanMove(key, arrow string) chromedp.Action[chromedp.Void] {
	return evalVoid(`(() => { const item = document.querySelector('[data-hui-sort-key="` + key + `"]'); item.focus(); [' ', '` + arrow + `', ' '].forEach(k => item.dispatchEvent(new KeyboardEvent('keydown', {key: k, bubbles: true, cancelable: true}))); })()`)
}

func TestE2E_SortableKanbanDragPersist(t *testing.T) {
	skipShort(t)
	resetKanbanBoard()
	t.Cleanup(resetKanbanBoard)
	const colOfK1 = `document.querySelector('[data-hui-sort-key="k1"]').closest('[data-hui-sortable-container]').getAttribute('data-hui-sortable-container')`
	ctx, base := e2eVisit(t, "/components/sortablelist", waitMod("headless-sortablelist"))
	if got := evalStr(t, ctx, colOfK1); got != "todo" {
		t.Errorf("k1 should start in todo, got %q", got)
	}
	mustDo(t, ctx,
		kanbanMove("k1", "ArrowRight"),
		waitFor(`(() => { const d = document.querySelector('[data-hui-sort-key="k1"]').closest('[data-hui-sortable-container]'), saved = d.getAttribute('data-hui-sortable-s-saved') || '', live = document.getElementById('hui-sortable-live'); return saved !== '' && !!live && live.textContent === saved.replace(/\{\{(label|list|position)\}\}/g, ''); })()`),
	)
	if got := evalStr(t, ctx, colOfK1); got != "doing" {
		t.Errorf("k1 should be in doing after move, got %q", got)
	}
	mustDo(t, ctx, chromedp.Navigate(base+"/components/sortablelist"), pageReady())
	if got := evalStr(t, ctx, colOfK1); got != "doing" {
		t.Errorf("k1 should persist in doing after reload, got %q", got)
	}
}

func TestE2E_SortableKanbanThreeMoves(t *testing.T) {
	skipShort(t)
	resetKanbanBoard()
	t.Cleanup(resetKanbanBoard)
	settled := func(tok string) chromedp.Action[chromedp.Void] {
		return waitFor(`document.querySelectorAll('[data-hui-sortable-group="kanban-demo"]').length === 3 && Array.from(document.querySelectorAll('[data-hui-sortable-group="kanban-demo"]')).every(l => !l.__huiN && l.getAttribute('data-hui-sortable-version') === '` + tok + `')`)
	}
	const cols = `Array.from(document.querySelectorAll('[data-hui-sortable-container]'), l => l.getAttribute('data-hui-sortable-container') + ':' + Array.from(l.querySelectorAll('[data-hui-sort-key]'), r => r.getAttribute('data-hui-sort-key')).join(',')).join(' ')`
	ctx, base := e2eVisit(t, "/components/sortablelist",
		waitMod("headless-sortablelist"),
		kanbanMove("k1", "ArrowDown"), settled("v2"),
		kanbanMove("k1", "ArrowRight"), settled("v3"),
		kanbanMove("k3", "ArrowDown"), settled("v4"),
	)
	after := evalStr(t, ctx, cols)
	mustDo(t, ctx, chromedp.Navigate(base+"/components/sortablelist"), pageReady())
	reloaded := evalStr(t, ctx, cols)
	if want := "todo:k2 doing:k1,k3 done:k4"; after != want || reloaded != want {
		t.Fatalf("board shows %q and reloads as %q, want %q", after, reloaded, want)
	}
}

type recordSummaryCase struct {
	name          string
	width, height int64
	wantColumns   int
	maxTitlePX    float64
}

type recordSummaryMetrics struct {
	ViewportWidth, DocumentWidth, SummaryWidth, SummaryRight, SummaryClient, SummaryScroll float64
	WorstChildRight, ActionsWidth, ActionsTop, PrimaryActionEnd, HighlightTop              float64
	InitialClearance, StatusInset, MetricBandWidth, LastMetricWidth                        float64
	ActionWrap, LeadColumns, OverflowBG, TitleSize, MetricColumns, LastMetricAlign         string
}

const recordSummaryProbeJS = `(() => {
	const root = document.querySelector('[data-cui-comp="ui-record-summary"]');
	const actions = root.querySelector('.fui-record-summary__actions'), ac = actions.querySelector('.fui-cluster');
	const avatars = [...root.querySelectorAll('.fui-avatar-group .fui-avatar')];
	const band = root.querySelector('[data-cui-comp="ui-metric-band"]'), last = band.querySelector('.fui-metric-band__item:last-child');
	return {
		viewportWidth: window.innerWidth, documentWidth: document.documentElement.scrollWidth,
		summaryWidth: root.getBoundingClientRect().width, summaryRight: root.getBoundingClientRect().right,
		summaryClient: root.clientWidth, summaryScroll: root.scrollWidth,
		worstChildRight: Math.max(...[root, ...root.querySelectorAll('*')].map(el => el.getBoundingClientRect().right)),
		actionsWidth: actions.getBoundingClientRect().width, actionsTop: actions.getBoundingClientRect().top,
		primaryActionEnd: actions.querySelector('.fui-button').getBoundingClientRect().bottom,
		actionWrap: ac ? getComputedStyle(ac).flexWrap : "missing",
		highlightTop: root.querySelector('.fui-record-summary__highlight').getBoundingClientRect().top,
		leadColumns: getComputedStyle(root.querySelector('.fui-record-summary__lead')).gridTemplateColumns,
		overflowBG: getComputedStyle(root.querySelector('.fui-avatar-group__overflow')).backgroundColor,
		initialClearance: Math.min(...avatars.slice(1).map((a, i) => a.querySelector('.fui-avatar__initials').getBoundingClientRect().left - avatars[i].getBoundingClientRect().right)),
		statusInset: Math.min(...avatars.filter(a => a.querySelector('.fui-avatar__status')).map(a => { const ar = a.getBoundingClientRect(), sr = a.querySelector('.fui-avatar__status').getBoundingClientRect(); return Math.min(ar.right - sr.right, ar.bottom - sr.bottom); })),
		titleSize: getComputedStyle(root.querySelector('.fui-record-summary__title')).fontSize,
		metricColumns: getComputedStyle(band).gridTemplateColumns,
		metricBandWidth: band.getBoundingClientRect().width,
		lastMetricWidth: last.getBoundingClientRect().width,
		lastMetricAlign: getComputedStyle(last).textAlign,
	};
})()`

func TestE2ERecordSummaryResponsiveContract(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base := siteE2EServer(t)
	for _, tc := range []recordSummaryCase{{"desktop", 1440, 1000, 5, 40}, {"mobile", 390, 844, 2, 32}} {
		for _, scheme := range axetest.Schemes {
			t.Run(tc.name+"/"+scheme, func(t *testing.T) {
				checkRecordSummaryViewport(t, base, tc, scheme)
			})
		}
	}
}

func checkRecordSummaryViewport(t *testing.T, base string, tc recordSummaryCase, scheme string) {
	t.Helper()
	ctx := siteBrowserCtx(t)
	var got recordSummaryMetrics
	var shot, fullShot []byte
	mustDo(t, ctx,
		chromedp.EmulateViewport(tc.width, tc.height),
		chromedp.Navigate(base+"/components/recordsummary"),
		chromedp.WaitReady(chromedp.CSS("body")),
		axetest.Prepare(scheme),
		chromedptest.EvalInto(recordSummaryProbeJS, &got),
		chromedptest.Into(&shot, chromedp.CaptureScreenshot()),
		chromedptest.Into(&fullShot, chromedp.FullScreenshot(100)),
	)
	assertRecordSummaryGeometry(t, tc, got, fullShot)
	assertRecordSummaryTypography(t, tc, scheme, got)
	if dir := os.Getenv("GOFASTR_VISUAL_DIR"); dir != "" {
		mustOK(t, os.MkdirAll(dir, 0o755))
		mustOK(t, os.WriteFile(filepath.Join(dir, fmt.Sprintf("recordsummary-%s-%s.png", tc.name, scheme)), shot, 0o644))
		mustOK(t, os.WriteFile(filepath.Join(dir, fmt.Sprintf("recordsummary-%s-%s-full.png", tc.name, scheme)), fullShot, 0o644))
	}
}

func assertRecordSummaryGeometry(t *testing.T, tc recordSummaryCase, got recordSummaryMetrics, fullShot []byte) {
	t.Helper()
	if got.DocumentWidth > got.ViewportWidth+1 {
		t.Errorf("page overflows horizontally: doc=%.1f vp=%.1f", got.DocumentWidth, got.ViewportWidth)
	}
	if cfg, err := png.DecodeConfig(bytes.NewReader(fullShot)); err != nil || cfg.Width != int(tc.width) {
		t.Errorf("full screenshot width=%d want %d (err=%v)", cfg.Width, tc.width, err)
	}
	if got.SummaryScroll > got.SummaryClient+1 || got.SummaryRight > got.ViewportWidth+1 || got.WorstChildRight > got.ViewportWidth+1 {
		t.Errorf("RecordSummary overflow/clip: %+v", got)
	}
	if got.ActionsWidth >= got.SummaryWidth*.9 || got.ActionWrap != "wrap" {
		t.Errorf("actions stretched/nowrap: width=%.1f/%.1f wrap=%q", got.ActionsWidth, got.SummaryWidth, got.ActionWrap)
	}
	leadCols := len(strings.Fields(got.LeadColumns))
	if tc.name == "desktop" && leadCols != 2 {
		t.Errorf("desktop lead cols = %d, want 2", leadCols)
	}
	if tc.name == "mobile" && (leadCols != 1 || got.ActionsTop >= got.HighlightTop || got.PrimaryActionEnd > float64(tc.height)) {
		t.Errorf("mobile lead/action layout invalid: cols=%d actTop=%.1f hlTop=%.1f end=%.1f", leadCols, got.ActionsTop, got.HighlightTop, got.PrimaryActionEnd)
	}
}

func assertRecordSummaryTypography(t *testing.T, tc recordSummaryCase, scheme string, got recordSummaryMetrics) {
	t.Helper()
	if scheme == "dark" && got.OverflowBG == "rgb(229, 229, 229)" {
		t.Errorf("dark mode overflow chip light fallback: %s", got.OverflowBG)
	}
	if got.InitialClearance < -0.5 || got.StatusInset < 0.5 {
		t.Errorf("avatar geometry: clearance=%.1f inset=%.1f", got.InitialClearance, got.StatusInset)
	}
	if titlePX, err := strconv.ParseFloat(strings.TrimSuffix(got.TitleSize, "px"), 64); err != nil || titlePX > tc.maxTitlePX {
		t.Errorf("title size = %q, want <= %.0fpx", got.TitleSize, tc.maxTitlePX)
	}
	if cols := len(strings.Fields(got.MetricColumns)); cols != tc.wantColumns {
		t.Errorf("MetricBand columns = %d, want %d", cols, tc.wantColumns)
	}
	if tc.name == "mobile" && (got.LastMetricWidth < got.MetricBandWidth-1 || got.LastMetricAlign != "center") {
		t.Errorf("mobile odd metric item: width=%.1f/%.1f align=%q", got.LastMetricWidth, got.MetricBandWidth, got.LastMetricAlign)
	}
}

func TestE2EPlaceholderPaints(t *testing.T) {
	chromedptest.Parallel(t)
	base, ctx := siteE2EServer(t), siteBrowserCtx(t)
	var geo struct {
		Found, TopMostIsRealImage, Lazy                    bool
		NaturalWidth, NaturalHeight                        int
		Width, Height, DeltaLeft, DeltaTop, DeltaW, DeltaH float64
		TopMostClass, Position, Decoding                   string
	}
	var hidden bool
	var shot []byte
	mustDo(t, ctx,
		chromedp.Navigate(base+"/components/pipelineimage"),
		chromedp.WaitVisible(chromedp.CSS(".fui-image__lqip")),
		chromedptest.EvalInto(`(() => {
			const lqip = document.querySelector('.fui-image--placeheld .fui-image__lqip');
			if (!lqip) return {found: false};
			const real = lqip.closest('[data-cui-comp="ui-image"]')?.querySelector('.fui-image__img');
			const a = lqip.getBoundingClientRect(), b = real ? real.getBoundingClientRect() : a, cs = getComputedStyle(lqip);
			const mid = document.elementFromPoint(b.left + b.width / 2, b.top + b.height / 2);
			return {found: true, naturalWidth: lqip.naturalWidth, naturalHeight: lqip.naturalHeight, width: a.width, height: a.height, deltaLeft: Math.abs(a.left - b.left), deltaTop: Math.abs(a.top - b.top), deltaW: Math.abs(a.width - b.width), deltaH: Math.abs(a.height - b.height), topMostIsRealImage: mid === real, topMostClass: mid ? String(mid.className) : '', position: cs.position, lazy: lqip.getAttribute('loading') === 'lazy', decoding: lqip.getAttribute('decoding') || ''};
		})()`, &geo),
		chromedptest.EvalInto(`(() => { const img = document.querySelector('.fui-image--placeheld .fui-image__img'); if (!img) return false; img.style.opacity = '0'; return true; })()`, &hidden),
		chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			res, err := chromedp.Call(ctx, page.CaptureScreenshot, page.CaptureScreenshotParams{FromSurface: new(true)})
			shot = res.Data
			return err
		}),
	)
	if !geo.Found || !hidden {
		t.Fatalf("placeholder missing or real image not hidden: found=%v hidden=%v", geo.Found, hidden)
	}
	if geo.NaturalWidth == 0 || geo.NaturalHeight == 0 || geo.Width < 1 || geo.Height < 1 ||
		geo.Position != "absolute" || geo.Lazy || geo.Decoding != "sync" || !geo.TopMostIsRealImage ||
		geo.DeltaLeft > 1 || geo.DeltaTop > 1 || geo.DeltaW > 1 || geo.DeltaH > 1 {
		t.Errorf("placeholder geometry invalid: %+v", geo)
	}
	img, err := png.Decode(bytes.NewReader(shot))
	if err != nil {
		t.Fatalf("decode screenshot: %v", err)
	}
	best := 0
	for b := img.Bounds(); b.Min.Y < b.Max.Y; b.Min.Y += 2 {
		for x := b.Min.X; x < b.Max.X; x += 2 {
			r, g, bl, _ := img.At(x, b.Min.Y).RGBA()
			r8, g8, b8 := int(r>>8), int(g>>8), int(bl>>8)
			if spread := max(r8, g8, b8) - min(r8, g8, b8); spread > best {
				best = spread
			}
		}
	}
	if best < 30 {
		t.Errorf("no saturated pixels found (max channel spread %d); the blur did not paint", best)
	}
}

func mustOK(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
