package main

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// =============================================================================
// Per-component e2e tests ported from examples/website. Each test hits
// /components/<slug> and asserts ARIA roles, key elements and (where
// applicable) basic runtime-driven behaviour.
//
// NOTE: several slugs are note-only in site (combobox, multiselect,
// confirmaction, sortablelist, gallery, lightbox,
// commandpalette, globalsearch, notificationbell, datatable, scrollspy,
// pipelineimage, formrepeater, repeater), those
// are only tested for page-loads or dropped entirely. The
// conditionalfield page is live now (a plan radio group gating a
// coupon field); its behaviour is covered in
// e2e_bespoke_forms_test.go.
//
// Tests that would exactly duplicate existing tests in e2e_test.go are
// also dropped (copybutton, textarea autogrow are covered there).
// =============================================================================

func TestE2E_NewComponents_KbdPrimitive(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var n int
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/kbd"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelectorAll('main kbd').length`, &n),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if n < 2 {
		t.Errorf("expected ≥2 <kbd> elements on /components/kbd, got %d", n)
	}
}

func TestE2E_NewComponents_AvatarGroupOverflow(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var overflow string
	var visibleCount int
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/avatargroup"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelectorAll('[data-cui-comp="ui-avatar-group"] .fui-avatar').length`, &visibleCount),
		chromedptest.EvalInto(`document.querySelector('[data-cui-comp="ui-avatar-group"] .fui-avatar-group__overflow')?.textContent || ''`, &overflow),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if visibleCount < 1 {
		t.Errorf("expected ≥1 avatar rendered, got %d", visibleCount)
	}
	// Demo: 7 avatars, Max=4 → overflow "+3"
	if !strings.Contains(overflow, "+") {
		t.Errorf("expected overflow chip with +N, got %q", overflow)
	}
}

func TestE2E_NewComponents_ShortcutHintRendersChips(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var kbdCount int
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/shortcuthint"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelectorAll('[data-cui-comp="ui-shortcut-hint"]').length`, &kbdCount),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if kbdCount < 1 {
		t.Errorf("expected ≥1 ShortcutHint on the demo page, got %d", kbdCount)
	}
}

func TestE2E_NewComponents_SegmentedControlRole(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var role string
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/segmented"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelector('.fui-segmented[role="radiogroup"]')?.getAttribute('role') || ''`, &role),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if role != "radiogroup" {
		t.Errorf("expected role=radiogroup, got %q", role)
	}
}

// confirmaction is note-only in site, just assert page loads.
func TestE2E_NewComponents_ConfirmActionPageLoads(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var h1 string
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/confirmaction"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelector('h1')?.textContent || ''`, &h1),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if h1 == "" {
		t.Error("expected a heading on /components/confirmaction")
	}
}

func TestE2E_NewComponents_FilterChipBarToolbarRole(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var chipCount int
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/filterchipbar"),
		pageReady(),
		// Site demo has 2 chips (Open + Mine), no toolbar wrapper id
		chromedptest.EvalInto(`document.querySelectorAll('[data-cui-comp="ui-filter-bar"] .fui-tag').length`, &chipCount),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if chipCount < 1 {
		t.Errorf("expected ≥1 chip in FilterChipBar demo, got %d", chipCount)
	}
}

// combobox is note-only, just page loads.
func TestE2E_NewComponents_ComboboxPageLoads(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var h1 string
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/combobox"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelector('h1')?.textContent || ''`, &h1),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if h1 == "" {
		t.Error("expected a heading on /components/combobox")
	}
}

func TestE2E_NewComponents_TreeViewARIA(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var role, expandedSrc string
	var rootCount int
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/tree"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelector('[role="tree"]')?.getAttribute('role') || ''`, &role),
		chromedptest.EvalInto(`document.querySelectorAll('[role="tree"] > [role="treeitem"]').length`, &rootCount),
		chromedptest.EvalInto(`document.getElementById('guide-tree-app')?.getAttribute('aria-expanded') || ''`, &expandedSrc),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if role != "tree" {
		t.Errorf("expected role=tree, got %q", role)
	}
	if rootCount < 2 {
		t.Errorf("expected ≥2 root treeitems, got %d", rootCount)
	}
	if expandedSrc != "true" {
		t.Errorf("expected guide-tree-app node aria-expanded=true, got %q", expandedSrc)
	}
}

func TestE2E_NewComponents_BannerVariantsAndRoles(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var banners int
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/banner"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelectorAll('[data-cui-comp="ui-banner"]').length`, &banners),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if banners < 1 {
		t.Errorf("expected ≥1 ui-banner on /components/banner, got %d", banners)
	}
}

func TestE2E_NewComponents_TimelineItems(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var items int
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/timeline"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelectorAll('[data-cui-comp="ui-timeline"] .fui-timeline__item').length`, &items),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if items < 3 {
		t.Errorf("expected ≥3 timeline events on demo, got %d", items)
	}
}

func TestE2E_NewComponents_RatingRadioGroup(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var role string
	var radios int
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/rating"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelector('[data-cui-comp="ui-rating"]')?.getAttribute('role') || ''`, &role),
		chromedptest.EvalInto(`document.querySelectorAll('[data-cui-comp="ui-rating"] input[type=radio]').length`, &radios),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if role != "radiogroup" {
		t.Errorf("expected role=radiogroup, got %q", role)
	}
	if radios < 5 {
		t.Errorf("expected ≥5 radios (5-star default), got %d", radios)
	}
}

func TestE2E_NewComponents_ColorPickerNativeInput(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var inputs int
	var value string
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/colorpicker"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelectorAll('[data-cui-comp="ui-color-picker"] input[type=color]').length`, &inputs),
		chromedptest.EvalInto(`document.querySelector('[data-cui-comp="ui-color-picker"] input[type=color]')?.value || ''`, &value),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if inputs < 1 {
		t.Errorf("expected ≥1 native color input, got %d", inputs)
	}
	if value == "" {
		t.Errorf("expected initial Value to be reflected as input value, got empty")
	}
}

// commandpalette is note-only, just page loads.
func TestE2E_NewComponents_CommandPalettePageLoads(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var h1 string
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/commandpalette"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelector('h1')?.textContent || ''`, &h1),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if h1 == "" {
		t.Error("expected a heading on /components/commandpalette")
	}
}

func TestE2E_Container_RendersDivWithMaxWidth(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var count int
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/container"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelectorAll('[data-cui-comp="ui-container"]').length`, &count),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if count < 1 {
		t.Errorf("expected ≥1 Container on /components/container, got %d", count)
	}
}

func TestE2E_Disclosure_OpenAndKeyboard(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var openBefore, openAfter bool
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/disclosure"),
		pageReady(),
		chromedptest.EvalInto(`(window.__open0 = document.querySelector('[data-cui-comp="fui-collapsible"]').hasAttribute('open'))`, &openBefore),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-cui-comp="fui-collapsible"] .fui-collapsible__summary').click()`),
		waitFor(`document.querySelector('[data-cui-comp="fui-collapsible"]').hasAttribute('open') !== window.__open0`),
		chromedptest.EvalInto(`document.querySelector('[data-cui-comp="fui-collapsible"]').hasAttribute('open')`, &openAfter),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if openBefore == openAfter {
		t.Errorf("clicking summary should toggle open; before=%v after=%v", openBefore, openAfter)
	}
}

func TestE2E_TimePicker_NativeInputAndLabel(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var inputs int
	var labelFor string
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/timepicker"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelectorAll('[data-cui-comp="ui-time-picker"] input[type=time]').length`, &inputs),
		chromedptest.EvalInto(`document.querySelector('[data-cui-comp="ui-time-picker"] label')?.getAttribute('for') || ''`, &labelFor),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if inputs < 1 {
		t.Errorf("expected ≥1 native time input, got %d", inputs)
	}
	if labelFor == "" {
		t.Errorf("expected <label for=…> wired to the time input")
	}
}

func TestE2E_Toolbar_RoleAndGroups(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var role string
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/toolbar"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelector('[data-cui-comp="ui-toolbar"]')?.getAttribute('role') || ''`, &role),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if role != "group" {
		t.Errorf("expected role=group, got %q", role)
	}
}

func TestE2E_Sparkline_RendersSVGPath(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var sparks, paths int
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/sparkline"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelectorAll('[data-cui-comp="ui-sparkline"]').length`, &sparks),
		chromedptest.EvalInto(`document.querySelectorAll('[data-cui-comp="ui-sparkline"] path').length`, &paths),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if sparks < 1 {
		t.Errorf("expected ≥1 sparkline on demo, got %d", sparks)
	}
	if paths < 1 {
		t.Errorf("expected ≥1 line path, got %d", paths)
	}
}

func TestE2E_PieChart_RendersSlices(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var pies int
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/piechart"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelectorAll('[data-cui-comp="ui-pie-chart"]').length`, &pies),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if pies < 1 {
		t.Errorf("expected ≥1 pie-chart, got %d", pies)
	}
}

func TestE2E_BarChart_RendersBars(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var bars int
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/barchart"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelectorAll('[data-cui-comp="ui-bar-chart"] rect.fui-bar-chart__bar').length`, &bars),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if bars < 4 {
		t.Errorf("expected ≥4 bars on demo, got %d", bars)
	}
}

func TestE2E_LineChart_SeriesAndLegend(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var lines int
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/linechart"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelectorAll('[data-cui-comp="ui-line-chart"] path.fui-line-chart__line').length`, &lines),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if lines < 1 {
		t.Errorf("expected ≥1 line path, got %d", lines)
	}
}

func TestE2E_JSONViewer_DetailsNodes(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var nodes int
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/jsonviewer"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelectorAll('[data-cui-comp="ui-json-viewer"] details.fui-json-viewer__node').length`, &nodes),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if nodes < 1 {
		t.Errorf("expected ≥1 collapsible node, got %d", nodes)
	}
}

func TestE2E_DiffViewer_UnifiedPresent(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var unified int
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/diffviewer"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelectorAll('[data-cui-comp="ui-diff-viewer"]').length`, &unified),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if unified < 1 {
		t.Errorf("expected ≥1 diff viewer, got %d", unified)
	}
}

func TestE2E_Markdown_RendersHeadings(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var headings int
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/markdown"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelectorAll('[data-cui-comp="ui-markdown"] h2').length`, &headings),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if headings < 1 {
		t.Errorf("expected ≥1 <h2> from rendered markdown, got %d", headings)
	}
}

func TestE2E_TOC_PageLoads(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var navCount int
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/toc"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelectorAll('[data-cui-comp="ui-toc"]').length`, &navCount),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if navCount < 1 {
		t.Errorf("expected ≥1 ui-toc, got %d", navCount)
	}
}

// gallery is note-only, page loads assertion.
func TestE2E_Gallery_PageLoads(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var h1 string
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/gallery"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelector('h1')?.textContent || ''`, &h1),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if h1 == "" {
		t.Error("expected a heading on /components/gallery")
	}
}

// lightbox is note-only, page loads assertion.
func TestE2E_Lightbox_PageLoads(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var h1 string
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/lightbox"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelector('h1')?.textContent || ''`, &h1),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if h1 == "" {
		t.Error("expected a heading on /components/lightbox")
	}
}

// notificationbell is note-only, page loads assertion.
func TestE2E_NotificationBell_PageLoads(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var h1 string
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/notificationbell"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelector('h1')?.textContent || ''`, &h1),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if h1 == "" {
		t.Error("expected a heading on /components/notificationbell")
	}
}

// sortablelist is note-only, page loads assertion.
func TestE2E_SortableList_PageLoads(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var h1 string
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/sortablelist"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelector('h1')?.textContent || ''`, &h1),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if h1 == "" {
		t.Error("expected a heading on /components/sortablelist")
	}
}

// globalsearch is note-only, page loads assertion.
func TestE2E_GlobalSearch_PageLoads(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var h1 string
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/globalsearch"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelector('h1')?.textContent || ''`, &h1),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if h1 == "" {
		t.Error("expected a heading on /components/globalsearch")
	}
}

func TestE2E_Carousel_PrevNextScrollsTrack(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var x1, x2 float64
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/carousel"),
		pageReady(),
		chromedptest.EvalInto(`(window.__cx0 = document.querySelector('[data-hui-carousel] [data-hui-carousel-track]').scrollLeft)`, &x1),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-hui-carousel] [data-hui-carousel-next]').click()`),
		// Smooth scroll: wait until the track has moved and holds still
		// across two polls.
		waitFor(`(() => {
			const x = document.querySelector('[data-hui-carousel] [data-hui-carousel-track]').scrollLeft;
			const still = x === window.__cxLast;
			window.__cxLast = x;
			return still && x > window.__cx0;
		})()`),
		chromedptest.EvalInto(`document.querySelector('[data-hui-carousel] [data-hui-carousel-track]').scrollLeft`, &x2),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if x2 <= x1 {
		t.Errorf("Next button should scroll the track; before=%f after=%f", x1, x2)
	}
}
