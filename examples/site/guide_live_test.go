package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

func TestLiveGuides(t *testing.T) {
	t.Parallel()
	for _, slug := range []string{"button", "link", "copybutton", "toolbar", "actionlist", "shortcuthint", "kbd", "optimisticaction", "toggleaction", "textfield", "textarea", "searchinput", "passwordinput", "onetimecode", "numberfield", "numberinput", "inputgroup", "counter", "checkbox", "checkboxgroup", "radio", "switch", "toggle", "select", "multiselect", "taginput", "segmented", "slider", "rangeslider", "rating", "colorpicker", "colorfield", "datefield", "datepicker", "datetimefield", "timepicker", "form", "formfield", "formsection", "formframe", "validationsummary", "conditionalfield", "formrepeater", "repeater", "fileupload", "dropzone", "stepwizard", "progresssteps", "container", "stack", "cluster", "grid", "resizable", "center", "box", "divider", "aspectratio", "sticky", "card", "pageheader", "listdetail", "workbench", "panehost", "fullscreen", "breadcrumbs", "tabs", "tabnav", "segmentedlinks", "sidebar", "sidebardrawertrigger", "sidebarbrand", "section-menu", "toc", "anchoredrail", "steprail", "backtotop", "skiplink", "tree", "languagemenu", "menu", "dropdown", "tooltip", "popover", "collapsible", "disclosure", "modal", "confirmaction", "drawer", "drawerbar", "bottomsheet", "banner", "consentbanner", "callout", "notification", "notificationbell", "toast", "emptystate", "spinner", "progress", "skeleton", "skeletontimeline", "skeletonline", "pollingindicator", "networkretrybanner", "recordsummary", "detaillist", "factbox", "entrylist", "timeline", "commentthread", "changelist", "shortid", "tag", "statusbadge", "statuspill", "rating-display", "statcard", "statstrip", "metricband", "animatedcounter", "gauge", "barchart", "linechart", "piechart", "scatterchart", "heatmap", "sparkline", "waterfall", "icon", "image", "pipelineimage", "thumbnail", "avatar", "avatargroup", "gallery", "lightbox", "carousel", "codeblock", "codetabs", "diffviewer", "jsonviewer", "markdown", "terminalblock", "hero", "herosplit", "pricingcard", "authcard", "themetoggle", "themepicker", "rpc-signal", "rpc-open-widget", "rpc-form-signal", "rpc-navigate", "optimisticinlineedit", "optimisticcreate", "optimisticdelete", "optimisticslow", "signal-store", "signal-animate", "scroll-reveal", "combobox", "globalsearch", "commandpalette", "searchresults", "filtertoolbar", "filterchipbar", "filterrows", "pagination", "selection", "columnpicker", "sortablelist"} {
		t.Run(slug, func(t *testing.T) {
			guide := componentGuides[slug]
			if !guide.published() {
				t.Fatal("guide not published")
			}
			page := body(t, "/components/"+slug)
			if strings.Count(page, "<h1") != 1 || !strings.Contains(page, "gofastr new component "+slug) {
				t.Error("expected one page title and the component generator command")
			}
			for _, example := range guide.Examples {
				if len(example.Source) == 0 || strings.Count(page, `id="`+example.ID+`"`) != 1 {
					t.Errorf("%s: expected Go source and a unique anchor", example.Title)
				}
			}
			for _, anchor := range []string{"generate", "reference", "related"} {
				if !strings.Contains(page, `id="`+anchor+`"`) {
					t.Errorf("missing %s", anchor)
				}
			}
			if specs := headlessSpecsFor(slug, componentGuides[slug].Use); len(specs) > 0 {
				if !strings.Contains(page, `id="headless"`) || !strings.Contains(page, `/docs/ui-headless`) {
					t.Errorf("missing headless section or /docs/ui-headless link")
				}
			}
		})
	}
	for _, entry := range componentCatalog {
		if entry.Slug == "datatable" {
			continue
		}
		if !componentGuides[entry.Slug].published() {
			t.Errorf("catalog entry %q is not yet published in componentGuides", entry.Slug)
		}
	}
	for slug, want := range map[string][]string{
		"link":                 {"headless.Button", `href="/headless/button"`, `target="_blank"`, `rel="noopener noreferrer"`, "ui.LinkButton"},
		"copybutton":           {"headless.CopyButton", `href="/headless/copybutton"`, "/docs/ui-headless"},
		"optimisticaction":     {"headless.OptimisticAction", `href="/headless/optimisticaction"`, "/docs/ui-headless"},
		"toggleaction":         {"headless.ToggleAction", `href="/headless/toggleaction"`, "/docs/ui-headless"},
		"textfield":            {"headless.Field", `href="/headless/field"`, "headless.Input", `href="/headless/input"`, "/docs/ui-headless"},
		"textarea":             {"headless.Field", `href="/headless/field"`, "headless.Textarea", `href="/headless/textarea"`, "/docs/ui-headless"},
		"searchinput":          {"headless.Field", `href="/headless/field"`, "headless.Input", `href="/headless/input"`, "/docs/ui-headless"},
		"passwordinput":        {"headless.Field", `href="/headless/field"`, "headless.Password", `href="/headless/password"`, "/docs/ui-headless"},
		"onetimecode":          {"headless.Field", `href="/headless/field"`, "headless.OneTimeCode", `href="/headless/onetimecode"`, "/docs/ui-headless"},
		"numberfield":          {"headless.Field", `href="/headless/field"`, "headless.Input", `href="/headless/input"`, "/docs/ui-headless"},
		"numberinput":          {"headless.NumberInput", `href="/headless/numberinput"`, "/docs/ui-headless"},
		"inputgroup":           {"headless.InputGroup", `href="/headless/inputgroup"`, "/docs/ui-headless"},
		"counter":              {"headless.Counter", `href="/headless/counter"`, "/docs/ui-headless"},
		"checkbox":             {"headless.Choice", `href="/headless/choice"`, "/docs/ui-headless"},
		"checkboxgroup":        {"headless.Group", `href="/headless/group"`, "headless.Choice", `href="/headless/choice"`, "/docs/ui-headless"},
		"radio":                {"headless.Group", `href="/headless/group"`, "headless.Choice", `href="/headless/choice"`, "/docs/ui-headless"},
		"switch":               {"headless.Switch", `href="/headless/switch"`, "/docs/ui-headless"},
		"select":               {"headless.Field", `href="/headless/field"`, "headless.Select", `href="/headless/select"`, "/docs/ui-headless"},
		"multiselect":          {"headless.MultiSelect", `href="/headless/multiselect"`, "/docs/ui-headless"},
		"taginput":             {"headless.TagInput", `href="/headless/taginput"`, "/docs/ui-headless"},
		"slider":               {"headless.Slider", `href="/headless/slider"`, "/docs/ui-headless"},
		"rangeslider":          {"headless.RangeSlider", `href="/headless/rangeslider"`, "/docs/ui-headless"},
		"rating":               {"headless.Rating", `href="/headless/rating"`, "/docs/ui-headless"},
		"colorfield":           {"headless.Field", `href="/headless/field"`, "headless.Color", `href="/headless/color"`, "/docs/ui-headless"},
		"datefield":            {"headless.Field", `href="/headless/field"`, "headless.Input", `href="/headless/input"`, "/docs/ui-headless"},
		"datepicker":           {"headless.DatePicker", `href="/headless/datepicker"`, "headless.DatePickerMonth", `href="/headless/datepickermonth"`, "/docs/ui-headless"},
		"datetimefield":        {"headless.Field", `href="/headless/field"`, "headless.Input", `href="/headless/input"`, "/docs/ui-headless"},
		"timepicker":           {"headless.Field", `href="/headless/field"`, "headless.Input", `href="/headless/input"`, "/docs/ui-headless"},
		"form":                 {"headless.Form", `href="/headless/form"`, "/docs/ui-headless"},
		"formfield":            {"headless.Field", `href="/headless/field"`, "headless.FieldRow", `href="/headless/fieldrow"`, "/docs/ui-headless"},
		"formsection":          {"headless.Fieldset", `href="/headless/fieldset"`, "/docs/ui-headless"},
		"validationsummary":    {"headless.ValidationSummary", `href="/headless/validationsummary"`, "/docs/ui-headless"},
		"conditionalfield":     {"headless.ConditionalField", `href="/headless/conditionalfield"`, "/docs/ui-headless"},
		"formrepeater":         {"headless.Repeater", `href="/headless/repeater"`, "/docs/ui-headless"},
		"repeater":             {"headless.Repeater", `href="/headless/repeater"`, "/docs/ui-headless"},
		"fileupload":           {"headless.FileUpload", `href="/headless/fileupload"`, "/docs/ui-headless"},
		"stepwizard":           {"headless.StepWizard", `href="/headless/stepwizard"`, "/docs/ui-headless"},
		"progresssteps":        {"headless.Steps", `href="/headless/steps"`, "/docs/ui-headless"},
		"container":            {"headless.Container", `href="/headless/container"`, "/docs/ui-headless"},
		"stack":                {"headless.Stack", `href="/headless/stack"`, "/docs/ui-headless"},
		"cluster":              {"headless.Cluster", `href="/headless/cluster"`, "headless.Spacer", `href="/headless/spacer"`, "/docs/ui-headless"},
		"grid":                 {"headless.Grid", `href="/headless/grid"`, "/docs/ui-headless"},
		"resizable":            {"headless.Resizable", `href="/headless/resizable"`, "/docs/ui-headless"},
		"fullscreen":           {"headless.Fullscreen", `href="/headless/fullscreen"`, "/docs/ui-headless"},
		"divider":              {"headless.Divider", `href="/headless/divider"`, "/docs/ui-headless"},
		"card":                 {"headless.Card", `href="/headless/card"`, "/docs/ui-headless"},
		"pageheader":           {"headless.PageHeader", `href="/headless/pageheader"`, "/docs/ui-headless"},
		"panehost":             {"headless.PaneHost", `href="/headless/panehost"`, "/docs/ui-headless"},
		"breadcrumbs":          {"headless.Breadcrumbs", `href="/headless/breadcrumbs"`, "/docs/ui-headless"},
		"tabs":                 {"headless.Tabs", `href="/headless/tabs"`, "/docs/ui-headless"},
		"sidebar":              {"headless.Sidebar", `href="/headless/sidebar"`, "headless.SidebarRegion", `href="/headless/sidebarregion"`, "/docs/ui-headless"},
		"sidebardrawertrigger": {"headless.SidebarDrawerTrigger", `href="/headless/sidebardrawertrigger"`, "/docs/ui-headless"},
		"toc":                  {"headless.TableOfContents", `href="/headless/tableofcontents"`, "/docs/ui-headless"},
		"anchoredrail":         {"headless.Rail", `href="/headless/rail"`, "/docs/ui-headless"},
		"steprail":             {"headless.Rail", `href="/headless/rail"`, "/docs/ui-headless"},
		"backtotop":            {"headless.BackToTop", `href="/headless/backtotop"`, "/docs/ui-headless"},
		"tree":                 {"headless.Tree", `href="/headless/tree"`, "/docs/ui-headless"},
		"menu":                 {"headless.Menu", `href="/headless/menu"`, "/docs/ui-headless"},
		"tooltip":              {"headless.Tooltip", `href="/headless/tooltip"`, "/docs/ui-headless"},
		"collapsible":          {"headless.Disclosure", `href="/headless/disclosure"`, "/docs/ui-headless"},
		"disclosure":           {"headless.Disclosure", `href="/headless/disclosure"`, "/docs/ui-headless"},
		"banner":               {"headless.SystemBanner", `href="/headless/systembanner"`, "headless.Alert", `href="/headless/alert"`, "/docs/ui-headless"},
		"callout":              {"headless.Alert", `href="/headless/alert"`, "/docs/ui-headless"},
		"notification":         {"headless.Alert", `href="/headless/alert"`, "/docs/ui-headless"},
		"notificationbell":     {"headless.NotificationBell", `href="/headless/notificationbell"`, "/docs/ui-headless"},
		"toast":                {"headless.Toast", `href="/headless/toast"`, "headless.ToastStack", `href="/headless/toaststack"`, "headless.ToastTemplate", `href="/headless/toasttemplate"`, "/docs/ui-headless"},
		"emptystate":           {"headless.EmptyState", `href="/headless/emptystate"`, "/docs/ui-headless"},
		"spinner":              {"headless.Spinner", `href="/headless/spinner"`, "/docs/ui-headless"},
		"progress":             {"headless.Progress", `href="/headless/progress"`, "/docs/ui-headless"},
		"skeleton":             {"headless.Skeleton", `href="/headless/skeleton"`, "/docs/ui-headless"},
		"skeletontimeline":     {"headless.Skeleton", `href="/headless/skeleton"`, "/docs/ui-headless"},
		"skeletonline":         {"headless.Skeleton", `href="/headless/skeleton"`, "/docs/ui-headless"},
		"networkretrybanner":   {"headless.SystemBanner", `href="/headless/systembanner"`, "/docs/ui-headless"},
		"detaillist":           {"headless.DetailList", `href="/headless/detaillist"`, "/docs/ui-headless"},
		"timeline":             {"headless.Timeline", `href="/headless/timeline"`, "/docs/ui-headless"},
		"tag":                  {"headless.Tag", `href="/headless/tag"`, "/docs/ui-headless"},
		"statusbadge":          {"headless.Badge", `href="/headless/badge"`, "/docs/ui-headless"},
		"statcard":             {"headless.StatCard", `href="/headless/statcard"`, "/docs/ui-headless"},
		"animatedcounter":      {"headless.Counter", `href="/headless/counter"`, "/docs/ui-headless"},
		"gallery":              {"headless.Gallery", `href="/headless/gallery"`, "/docs/ui-headless"},
		"lightbox":             {"headless.LightboxViewer", `href="/headless/lightboxviewer"`, "/docs/ui-headless"},
		"carousel":             {"headless.Carousel", `href="/headless/carousel"`, "/docs/ui-headless"},
		"jsonviewer":           {"headless.JSONTree", `href="/headless/jsontree"`, "/docs/ui-headless"},
		"selection":            {"headless.Selection", `href="/headless/selection"`, "headless.SelectionItem", `href="/headless/selectionitem"`, "/docs/ui-headless"},
		"globalsearch":         {"headless.Combobox", `href="/headless/combobox"`, "headless.ComboboxRows", `href="/headless/comboboxrows"`, "/docs/ui-headless"},
		"datatable":            {"headless.Table", `href="/headless/table"`, "/docs/ui-headless"},
		"sortablelist":         {"headless.SortableList", `href="/headless/sortablelist"`, "headless.SortableItems", `href="/headless/sortableitems"`, "/docs/ui-headless"},
	} {
		page := body(t, "/components/"+slug)
		for _, fragment := range want {
			if !strings.Contains(page, fragment) {
				t.Errorf("/components/%s: missing %q", slug, fragment)
			}
		}
	}
}

func TestE2E_SearchGuides(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	if err := chromedp.Do(siteBrowserCtx(t),
		chromedp.Navigate(base+"/components/globalsearch"), pageReady(),
		waitModule(`!!window.__gofastr?.loadedModules?.['headless-combobox']`),
		chromedp.SendKeys(chromedp.ID("component-search"), "date pick"),
		waitFor(`!!document.querySelector('#component-search-listbox a[href="/components/searchresults?q=date+pick"]')`),
		chromedp.KeyEvent(kb.ArrowDown),
		waitFor(`document.getElementById(document.activeElement.getAttribute('aria-activedescendant'))?.pathname === '/components/datepicker'`),
		chromedptest.PressEnter(),
		waitFor(`location.pathname === '/components/datepicker'`),
	); err != nil {
		t.Fatalf("suggestions: %v", err)
	}
	if err := chromedp.Do(siteBrowserCtx(t),
		chromedp.Navigate(base+"/components/commandpalette"), pageReady(),
		chromedp.KeyEvent("/", chromedp.KeyModifiers(chromedp.ModifierCtrl)),
		waitFor(`document.activeElement.id === 'search-guide-palette-input'`),
		chromedp.SendKeys(chromedp.ID("search-guide-palette-input"), "filter"),
		waitFor(`[...document.querySelectorAll('#search-guide-palette-input-listbox [role=option]')].filter(row => row.offsetParent).map(row => row.getAttribute('href')).join() === '/components/filtertoolbar'`),
		chromedp.KeyEvent(kb.Escape),
		waitFor(`!document.querySelector('#search-guide-palette-input')?.offsetParent`),
	); err != nil {
		t.Fatalf("palette: %v", err)
	}
	if err := chromedp.Do(siteBrowserCtx(t),
		chromedp.Navigate(base+catalogSearchPath), pageReady(),
		chromedp.SendKeys(chromedp.ID("catalog-search"), "zzz"),
		waitFor(`document.querySelector('[data-search-page-status]').textContent.includes('No pages match') && !document.querySelector('[data-search-page-list] li')`),
		chromedp.Click(chromedp.CSS(`#example .fui-search__clear`)),
		waitFor(`document.querySelectorAll('[data-search-page-list] > li').length === 6`),
		chromedp.Click(chromedp.CSS(`[data-search-page-pager] a[href*="page=2"]`)),
		waitFor(`location.search.includes('page=2') && document.querySelectorAll('[data-search-page-list] > li').length === 6`),
	); err != nil {
		t.Fatal(err)
	}
}

func TestE2E_CopyButtonGuide(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(320, 720),
		chromedp.Navigate(base+"/components/copybutton"), pageReady(),
		waitModule(`!!window.__gofastr?.loadedModules?.['headless-copy']`),
		waitFor(`document.documentElement.scrollWidth <= innerWidth`),
		chromedp.Evaluate[chromedp.Void](`window.__copied = ''; Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText: (t) => { window.__copied = t; return Promise.resolve(); } } });`),
		chromedp.Click(chromedp.ID("guide-copy-cmd-btn")),
		waitFor(`window.__copied === 'go run ./cmd/gofastr dev' && document.querySelector('#guide-copy-cmd-btn').closest('[data-hui-copy]').getAttribute('data-hui-copy-state') === 'done'`),
		chromedp.Evaluate[chromedp.Void](`Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText: () => Promise.reject(new Error('denied')) } });`),
		chromedp.Click(chromedp.ID("guide-copy-ghost-btn")),
		waitFor(`document.querySelector('#guide-copy-ghost-btn').closest('[data-hui-copy]').getAttribute('data-hui-copy-state') === 'failed'`),
	); err != nil {
		t.Fatalf("copybutton e2e: %v", err)
	}
}

func TestInvalidPriorityOrder(t *testing.T) {
	t.Parallel()
	site := newTestApp(t)
	for _, order := range []string{"", "retry,search", "retry,search,retry", "export,search,unknown"} {
		fields := "priorities=" + strings.ReplaceAll(order, ",", "&priorities=")
		req := httptest.NewRequest(http.MethodPost, "/__site/sortable/move?list=priorities", strings.NewReader(fields))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		site.Router().ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest || rec.Header().Get("Set-Cookie") != "" {
			t.Errorf("unexpected response for %q: %d, headers %v", order, rec.Code, rec.Header())
		}
	}
}

func TestNativePriorityOrder(t *testing.T) {
	t.Parallel()
	const fields = "priorities=search&priorities=retry&priorities=export"
	req := httptest.NewRequest(http.MethodPost, "/__site/sortable/move?list=priorities", strings.NewReader(fields))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	newTestApp(t).Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/components/sortablelist" || !strings.Contains(rec.Header().Get("Set-Cookie"), "search,retry,export") {
		t.Fatalf("native save: %d, %v", rec.Code, rec.Header())
	}
}

func TestE2E_SortablePriorities(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	const order = `[...document.querySelectorAll('#priorities [data-hui-sort-key]')].map(item => item.dataset.huiSortKey).join()`
	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(320, 720),
		chromedp.Navigate(base+"/components/sortablelist"), pageReady(),
		waitModule(`!!window.__gofastr?.loadedModules?.['headless-sortablelist']`),
		chromedp.Focus(chromedp.CSS(`#priorities [data-hui-sort-key="retry"]`)),
		chromedp.KeyEvent(" "), chromedp.KeyEvent(kb.ArrowDown), chromedp.KeyEvent(" "),
		waitFor(order+` === 'export,retry,search'`),
		chromedp.Focus(chromedp.CSS(`#example button[type=reset]`)),
		chromedptest.PressEnter(),
		waitFor(order+` === 'retry,export,search'`),
		chromedp.Focus(chromedp.CSS(`#priorities [data-hui-sort-key="retry"]`)),
		chromedp.KeyEvent(" "), chromedp.KeyEvent(kb.ArrowDown), chromedp.KeyEvent(" "),
		chromedp.Evaluate[chromedp.Void](`window.draft = document.querySelector('#priorities')`),
		chromedp.Focus(chromedp.CSS(`#example button[type=submit]`)),
		chromedptest.PressEnter(),
		waitFor(`!window.draft.isConnected`),
		chromedp.Focus(chromedp.CSS(`#priorities [data-hui-sort-key="retry"]`)),
		chromedp.KeyEvent(" "), chromedp.KeyEvent(kb.ArrowDown), chromedp.KeyEvent(" "),
		waitFor(order+` === 'export,search,retry'`),
		chromedp.Focus(chromedp.CSS(`#example button[type=reset]`)),
		chromedptest.PressEnter(),
		waitFor(order+` === 'export,retry,search'`),
		chromedp.Navigate(base+"/components/sortablelist"), pageReady(),
		waitFor(order+` === 'export,retry,search'`),
	); err != nil {
		t.Fatal(err)
	}
}

func TestE2E_ToolbarGuide(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(1280, 900),
		chromedp.Navigate(base+"/components/toolbar"), pageReady(),
		waitFor(`document.querySelectorAll('#guide-toolbar-editor .fui-toolbar__group').length === 3`),
		// The pinned group is first, so the plain bar reads the same at every width.
		waitFor(`document.querySelector('#guide-toolbar-plain .fui-toolbar__group').getAttribute('aria-label') === 'Publish'`),
		waitFor(`getComputedStyle(document.querySelector('#guide-toolbar-editor .fui-toolbar__group'), '::after').display !== 'none'`),
		waitFor(`getComputedStyle(document.querySelector('#guide-toolbar-plain .fui-toolbar__group'), '::after').display === 'none'`),
		chromedp.Click(chromedp.CSS(`#guide-toolbar-editor button[aria-label="Bold"]`)),
		waitFor(`document.querySelector('#guide-toolbar-editor button[aria-label="Bold"]').getAttribute('aria-pressed') === 'true'`),
		waitFor(`document.querySelector('#example strong[data-cui-signal="guide-toolbar-bold"]').textContent.trim() === 'true'`),
		chromedp.Click(chromedp.CSS(`#guide-toolbar-editor button[aria-label="Italic"]`)),
		waitFor(`document.querySelector('#guide-toolbar-editor button[aria-label="Italic"]').getAttribute('aria-pressed') === 'true'`),
		chromedp.Click(chromedp.CSS(`#guide-toolbar-editor button[aria-label="Bold"]`)),
		waitFor(`document.querySelector('#guide-toolbar-editor button[aria-label="Bold"]').getAttribute('aria-pressed') === 'false'`),
		chromedp.Click(chromedp.CSS(`[data-hui-menu="guide-toolbar-insert"] > summary`)),
		waitFor(`document.querySelector('[data-hui-menu="guide-toolbar-insert"]').open === true`),
		chromedp.KeyEvent(kb.Escape),
		waitFor(`document.querySelector('[data-hui-menu="guide-toolbar-insert"]').open === false`),
		// A menu row acts in place: it never leaves the page.
		chromedp.Click(chromedp.CSS(`[data-hui-menu="guide-toolbar-insert"] > summary`)),
		chromedp.Click(chromedp.CSS(`[data-hui-menu="guide-toolbar-insert"] [data-cui-rpc]`)),
		waitFor(`[...document.querySelectorAll('.ui-toast, [data-cui-comp="ui-toast"], [role="status"]')].some(e => e.textContent.includes('Code block added'))`),
		waitFor(`location.pathname === '/components/toolbar'`),
		chromedp.Click(chromedp.CSS(`#guide-toolbar-plain [aria-label="Publish"] button.fui-button--primary`)),
		waitFor(`document.querySelector('#plain-between strong').textContent.trim() === 'Published'`),
		chromedp.Click(chromedp.CSS(`[data-hui-menu="guide-toolbar-doc-menu"] > summary`)),
		waitFor(`document.querySelector('[data-hui-menu="guide-toolbar-doc-menu"]').open === true`),
		chromedp.KeyEvent(kb.Escape),
		// Shrink to phone width: Text style and Insert stay on the bar, the last group moves into the overflow popover.
		chromedp.EmulateViewport(390, 844),
		waitFor(`document.querySelector('#guide-toolbar-editor > [data-hui-toolbar-overflow-menu]').hidden === false`),
		waitFor(`document.querySelector('#guide-toolbar-editor > [aria-label="Text style"]') !== null`),
		waitFor(`document.querySelector('#guide-toolbar-editor > [aria-label="Insert"]') !== null`),
		waitFor(`document.querySelector('#guide-toolbar-editor [data-hui-toolbar-overflow-panel] [aria-label="Copy and export"]') !== null`),
		waitFor(`document.querySelector('#guide-toolbar-plain .fui-toolbar__group').getAttribute('aria-label') === 'Publish'`),
		chromedp.Click(chromedp.CSS(`#guide-toolbar-editor > [data-hui-toolbar-overflow-menu] > summary`)),
		waitFor(`document.querySelector('#guide-toolbar-editor > [data-hui-toolbar-overflow-menu]').open === true`),
		chromedp.KeyEvent(kb.Escape),
		// Navigate away via a link inside the collapsed overflow popover, then press Browser Back:
		// the overflow trigger and collapsed items must survive SPA cache replay intact.
		chromedp.Click(chromedp.CSS(`#guide-toolbar-plain > [data-hui-toolbar-overflow-menu] > summary`)),
		waitFor(`document.querySelector('#guide-toolbar-plain > [data-hui-toolbar-overflow-menu]').open === true`),
		chromedp.Click(chromedp.CSS(`#guide-toolbar-plain [data-hui-toolbar-overflow-panel] a[href="/docs/"]`)),
		waitFor(`location.pathname === '/docs/'`),
		chromedp.Evaluate[chromedp.Void](`history.back()`),
		waitFor(`location.pathname === '/components/toolbar'`),
		waitFor(`document.querySelector('#guide-toolbar-plain > [data-hui-toolbar-overflow-menu]').hidden === false`),
		waitFor(`document.querySelector('#guide-toolbar-plain [data-hui-toolbar-overflow-panel] a[href="/docs/"]') !== null`),
		// Widen back to desktop: all groups return to the bar and the overflow trigger hides again.
		chromedp.EmulateViewport(1280, 900),
		waitFor(`document.querySelector('#guide-toolbar-editor > [data-hui-toolbar-overflow-menu]').hidden === true`),
		waitFor(`document.querySelector('#guide-toolbar-editor > [aria-label="Copy and export"]') !== null`),
	); err != nil {
		t.Fatalf("toolbar guide e2e: %v", err)
	}
}

func TestE2E_ActionListGuide(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(1280, 900),
		chromedp.Navigate(base+"/components/actionlist"), pageReady(),
		waitFor(`document.getElementById('guide-actionlist-panel').getAttribute('role') === null`),
		waitFor(`document.querySelectorAll('#guide-actionlist-panel .fui-action-list__sep').length === 1`),
		waitFor(`document.querySelector('#guide-actionlist-panel .fui-action-list__item--disabled').getAttribute('aria-disabled') === 'true'`),
		// Confirm-gated danger RPC row opens confirm dialog and toasts on accept.
		chromedp.Click(chromedp.CSS(`#guide-actionlist-panel .fui-action-list__item--danger`)),
		waitFor(`document.querySelector('dialog[open] [data-cui-confirm-part="accept-danger"]') !== null`),
		chromedp.Click(chromedp.CSS(`dialog[open] [data-cui-confirm-part="accept-danger"]`)),
		waitFor(`document.querySelector('[data-cui-toast-stack] [data-hui-toast-title]')?.textContent?.includes('Draft archived')`),
		// Account panel dropdown mixes ThemeTogglePill with ActionList rows and external link.
		chromedp.Click(chromedp.CSS(`#account-panel details summary`)),
		waitFor(`document.querySelector('#account-panel details').open === true`),
		waitFor(`document.querySelector('#guide-actionlist-account a[target="_blank"][rel="noopener noreferrer"]') !== null`),
	); err != nil {
		t.Fatalf("actionlist guide e2e: %v", err)
	}
}

func TestE2E_ShortcutHintGuide(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(1280, 900),
		chromedp.Navigate(base+"/components/shortcuthint"), pageReady(),
		waitFor(`document.getElementById('guide-shortcut-hint')?.getAttribute('data-hui-shortcut-click') === 'Mod+Shift+K'`),
		waitFor(`document.getElementById('guide-shortcut-refresh')?.getAttribute('aria-keyshortcuts') === 'Alt+L'`),
		// Bound Mod+Shift+K increments the counter via BindTarget.
		chromedp.Evaluate[chromedp.Void](`document.dispatchEvent(new KeyboardEvent('keydown',{key:'K',code:'KeyK',metaKey:true,shiftKey:true,bubbles:true,cancelable:true}))`),
		waitFor(`document.querySelector('[data-cui-signal="guide-shortcut-hits"]')?.textContent?.trim() === '1'`),
		// macOS Option+L (e.key="¬", e.code="KeyL") triggers the Button.Shortcut handler.
		chromedp.Evaluate[chromedp.Void](`document.dispatchEvent(new KeyboardEvent('keydown',{key:'¬',code:'KeyL',altKey:true,bubbles:true,cancelable:true}))`),
		waitFor(`document.querySelector('[data-cui-signal="guide-shortcut-status"]')?.textContent?.trim() === 'Latest loaded'`),
		chromedp.Click(chromedp.ID(`guide-shortcut-reset`)),
		waitFor(`document.querySelector('[data-cui-signal="guide-shortcut-status"]')?.textContent?.trim() === 'Idle'`),
		// Platform CSS swaps both Mod (⌘/Ctrl) and Alt (⌥/Alt) via html[data-cui-os].
		chromedp.Evaluate[chromedp.Void](`document.documentElement.setAttribute('data-cui-os','mac')`),
		waitFor(`getComputedStyle(document.querySelector('#guide-shortcut-refresh .fui-shortcut-hint__mod-mac')).display !== 'none' && getComputedStyle(document.querySelector('#guide-shortcut-refresh .fui-shortcut-hint__mod-other')).display === 'none'`),
		chromedp.Evaluate[chromedp.Void](`document.documentElement.setAttribute('data-cui-os','other')`),
		waitFor(`getComputedStyle(document.querySelector('#guide-shortcut-refresh .fui-shortcut-hint__mod-other')).display !== 'none' && getComputedStyle(document.querySelector('#guide-shortcut-refresh .fui-shortcut-hint__mod-mac')).display === 'none'`),
	); err != nil {
		t.Fatalf("shortcuthint guide e2e: %v", err)
	}
}

func TestE2E_KbdGuide(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(1280, 900),
		chromedp.Navigate(base+"/components/kbd"), pageReady(),
		// Leaf <kbd> gets built-in keycap border, while nested wrapper <kbd> stays unboxed.
		waitFor(`getComputedStyle(document.querySelector('#guide-kbd-chord kbd')).borderTopStyle === 'solid'`),
		waitFor(`getComputedStyle(document.getElementById('guide-kbd-chord')).borderTopStyle === 'none'`),
		// Package-qualified symbol links to core-ui/html#Kbd instead of framework/ui#Kbd.
		waitFor(`document.querySelector('#reference a[href="https://pkg.go.dev/github.com/DonaldMurillo/gofastr/core-ui/html#Kbd"]') !== null`),
		// Bound Alt+T shortcut (including macOS Option+T e.code fallback) toggles the live flag.
		chromedp.Evaluate[chromedp.Void](`document.dispatchEvent(new KeyboardEvent('keydown',{key:'†',code:'KeyT',altKey:true,bubbles:true,cancelable:true}))`),
		waitFor(`document.querySelector('[data-cui-signal="guide-kbd-flag"]')?.textContent?.trim() === 'true'`),
	); err != nil {
		t.Fatalf("kbd guide e2e: %v", err)
	}
}

func TestE2E_OptimisticActionGuide(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(1280, 900),
		chromedp.Navigate(base+"/components/optimisticaction"), pageReady(),
		waitFor(`document.getElementById('guide-opt-disabled')?.disabled === true`),
		waitFor(`document.querySelector('#headless a[href="/headless/optimisticaction"]') !== null`),
		// 204 commit flips immediately to committed and stays there.
		chromedp.Click(chromedp.ID(`guide-opt-ok`)),
		waitFor(`document.getElementById('guide-opt-ok').getAttribute('data-state') === 'committed'`),
		// 500ms slow commit sets aria-busy without disabling focus, then commits.
		chromedp.Click(chromedp.ID(`guide-opt-slow`)),
		waitFor(`document.getElementById('guide-opt-slow').getAttribute('data-state') === 'committed'`),
		// 422 rollback announces FailedText in a visually-hidden status span (1px wide, never expanding button) and reverts to idle.
		chromedp.Click(chromedp.ID(`guide-opt-fail`)),
		waitFor(`document.querySelector('#guide-opt-fail [data-hui-action-status]')?.textContent === 'Sync failed and was reverted.'`),
		waitFor(`getComputedStyle(document.querySelector('#guide-opt-fail [data-hui-action-status]')).width === '1px'`),
		waitFor(`document.getElementById('guide-opt-fail').getAttribute('data-state') === 'idle'`),
	); err != nil {
		t.Fatalf("optimisticaction guide e2e: %v", err)
	}
}

func TestE2E_ToggleActionGuide(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(1280, 900),
		chromedp.Navigate(base+"/components/toggleaction"), pageReady(),
		waitFor(`document.getElementById('guide-toggle-disabled')?.disabled === true`),
		waitFor(`document.querySelector('#headless a[href="/headless/toggleaction"]') !== null`),
		// Reversible toggle flips aria-pressed false -> true -> false.
		chromedp.Click(chromedp.ID(`guide-toggle-bookmark`)),
		waitFor(`document.getElementById('guide-toggle-bookmark').getAttribute('aria-pressed') === 'true'`),
		chromedp.Click(chromedp.ID(`guide-toggle-bookmark`)),
		waitFor(`document.getElementById('guide-toggle-bookmark').getAttribute('aria-pressed') === 'false'`),
		// Mutex group: committing Weekly revokes Daily.
		chromedp.Click(chromedp.ID(`guide-toggle-digest-weekly`)),
		waitFor(`document.getElementById('guide-toggle-digest-weekly').getAttribute('aria-pressed') === 'true' && document.getElementById('guide-toggle-digest-daily').getAttribute('aria-pressed') === 'false'`),
		// 422 rollback announces FailedText in a visually-hidden 1px status span and reverts to idle.
		chromedp.Click(chromedp.ID(`guide-toggle-fail`)),
		waitFor(`document.querySelector('#guide-toggle-fail [data-hui-action-status]')?.textContent === 'Could not update watch preference.'`),
		waitFor(`getComputedStyle(document.querySelector('#guide-toggle-fail [data-hui-action-status]')).width === '1px'`),
		waitFor(`document.getElementById('guide-toggle-fail').getAttribute('data-state') === 'idle' && document.getElementById('guide-toggle-fail').getAttribute('aria-pressed') === 'false'`),
	); err != nil {
		t.Fatalf("toggleaction guide e2e: %v", err)
	}
}

func TestE2E_TextFieldGuide(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(1280, 900),
		chromedp.Navigate(base+"/components/textfield"), pageReady(),
		// Error ID precedes help ID in aria-describedby on the invalid field.
		waitFor(`document.getElementById('guide-tf-domain')?.getAttribute('aria-invalid') === 'true'`),
		waitFor(`document.getElementById('guide-tf-domain')?.getAttribute('aria-describedby') === 'guide-tf-domain-error guide-tf-domain-hint'`),
		// Disabled field shows not-allowed cursor and disabled state.
		waitFor(`document.getElementById('guide-tf-region')?.disabled === true && getComputedStyle(document.getElementById('guide-tf-region')).cursor === 'not-allowed'`),
		// LabelHidden keeps the label in the DOM at 1px for screen readers.
		waitFor(`getComputedStyle(document.querySelector('label[for="guide-tf-note"]')).width === '1px'`),
		// Cross-links to both headless.Field and headless.Input.
		waitFor(`document.querySelector('#headless a[href="/headless/field"]') !== null && document.querySelector('#headless a[href="/headless/input"]') !== null`),
		// The page's own patterns refuse what the server refuses.
		waitFor(`(() => { const ok = (id, v) => { const el = document.getElementById(id); el.value = v; return el.checkValidity(); };
			return ok('guide-tf-slug', 'acme-ops') && !ok('guide-tf-slug', '12!@# ASDF^*()') &&
				ok('guide-tf-domain', 'app.example.com') && !ok('guide-tf-domain', 'bad domain still bad'); })()`),
		// Live submit echoes the note from Go.
		chromedp.SendKeys(chromedp.ID(`guide-tf-note`), "Deployed v2"),
		chromedp.Click(chromedp.CSS(`#guide-tf-quick-form button[type="submit"]`)),
		waitFor(`document.querySelector('[data-cui-signal="guide-tf-reply"]')?.textContent?.includes('Deployed v2')`),
	); err != nil {
		t.Fatalf("textfield guide e2e: %v", err)
	}
}

func TestE2E_TextAreaGuide(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(1280, 900),
		chromedp.Navigate(base+"/components/textarea"), pageReady(),
		waitModule(`!!window.__gofastr?.loadedModules?.textarea && !!window.__gofastr?.loadedModules?.['headless-controls']`),
		// Autogrow expands when adding lines and shrinks back when shortened.
		chromedp.Evaluate[chromedp.Void](`(() => {
			const ta = document.getElementById('guide-ta-message');
			window.__taInitialH = ta.getBoundingClientRect().height;
			ta.value = 'Line 1\nLine 2\nLine 3\nLine 4\nLine 5\nLine 6\nLine 7';
			ta.dispatchEvent(new Event('input', { bubbles: true }));
		})()`),
		waitFor(`document.getElementById('guide-ta-message').getBoundingClientRect().height > window.__taInitialH`),
		chromedp.Evaluate[chromedp.Void](`(() => {
			const ta = document.getElementById('guide-ta-message');
			window.__taGrownH = ta.getBoundingClientRect().height;
			ta.value = 'Short note';
			ta.dispatchEvent(new Event('input', { bubbles: true }));
		})()`),
		waitFor(`document.getElementById('guide-ta-message').getBoundingClientRect().height < window.__taGrownH`),
		// Submitting the form updates the bound signal from Go.
		chromedp.Click(chromedp.CSS(`#guide-ta-form button[type="submit"]`)),
		waitFor(`document.querySelector('[data-cui-signal="guide-ta-result"]')?.textContent?.includes('Short note')`),
		// Invalid JSON marks aria-invalid and sets custom validity; valid JSON clears both.
		chromedp.Evaluate[chromedp.Void](`(() => {
			const ta = document.getElementById('guide-ta-json');
			ta.value = '{"broken": ';
			ta.dispatchEvent(new Event('input', { bubbles: true }));
		})()`),
		waitFor(`document.getElementById('guide-ta-json')?.getAttribute('aria-invalid') === 'true' && document.getElementById('guide-ta-json').validationMessage !== ''`),
		chromedp.Evaluate[chromedp.Void](`(() => {
			const ta = document.getElementById('guide-ta-json');
			ta.value = '{"event": "invoice.paid"}';
			ta.dispatchEvent(new Event('input', { bubbles: true }));
		})()`),
		waitFor(`document.getElementById('guide-ta-json')?.getAttribute('aria-invalid') === null && document.getElementById('guide-ta-json').validationMessage === ''`),
		// Fixed-height scrollable textarea overflows vertically and keeps vertical resize.
		waitFor(`(() => { const ta = document.getElementById('guide-ta-scroll'); return ta && ta.scrollHeight > ta.clientHeight && getComputedStyle(ta).resize === 'vertical'; })()`),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('guide-ta-scroll').scrollTop = 40`),
		waitFor(`document.getElementById('guide-ta-scroll').scrollTop > 0`),
		// Server error starts invalid, clears on valid >=20-char submit, and returns on short submit.
		waitFor(`document.getElementById('guide-ta-error')?.getAttribute('aria-invalid') === 'true' && document.getElementById('guide-ta-error')?.getAttribute('aria-describedby') === 'guide-ta-error-error guide-ta-error-hint'`),
		chromedp.Evaluate[chromedp.Void](`(() => {
			const ta = document.getElementById('guide-ta-error');
			ta.value = 'Primary replica stalled for 4m; failed over cleanly and verified replication.';
			ta.dispatchEvent(new Event('input', { bubbles: true }));
		})()`),
		chromedp.Click(chromedp.CSS(`#guide-ta-states-form button[type="submit"]`)),
		waitFor(`document.getElementById('guide-ta-error')?.getAttribute('aria-invalid') === null && (document.getElementById('guide-ta-error-error')?.textContent || '').trim() === ''`),
		chromedp.Evaluate[chromedp.Void](`(() => {
			const ta = document.getElementById('guide-ta-error');
			ta.value = 'Still short.';
			ta.dispatchEvent(new Event('input', { bubbles: true }));
		})()`),
		chromedp.Click(chromedp.CSS(`#guide-ta-states-form button[type="submit"]`)),
		waitFor(`document.getElementById('guide-ta-error')?.getAttribute('aria-invalid') === 'true' && document.getElementById('guide-ta-error-error')?.textContent?.includes('at least 20 characters')`),
		waitFor(`document.getElementById('guide-ta-disabled')?.disabled === true && getComputedStyle(document.getElementById('guide-ta-disabled')).cursor === 'not-allowed' && getComputedStyle(document.getElementById('guide-ta-disabled')).resize === 'none'`),
		// Cross-links to headless.Field and headless.Textarea.
		waitFor(`document.querySelector('#headless a[href="/headless/field"]') !== null && document.querySelector('#headless a[href="/headless/textarea"]') !== null`),
	); err != nil {
		t.Fatalf("textarea guide e2e: %v", err)
	}
}

func TestE2E_SearchInputGuide(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(1280, 900),
		chromedp.Navigate(base+"/components/searchinput"), pageReady(),
		waitModule(`!!window.__gofastr?.loadedModules?.searchinput`),
		// Standalone prefilled input exposes the clear button, clears on click, and refocuses.
		waitFor(`document.getElementById('guide-search-standalone')?.value === 'button'`),
		waitFor(`!document.querySelector('label[for="guide-search-standalone"] .fui-search__clear')?.hasAttribute('hidden')`),
		chromedp.Click(chromedp.CSS(`label[for="guide-search-standalone"] .fui-search__clear`)),
		waitFor(`document.getElementById('guide-search-standalone')?.value === '' && document.activeElement?.id === 'guide-search-standalone'`),
		waitFor(`document.querySelector('label[for="guide-search-standalone"] .fui-search__clear')?.hasAttribute('hidden')`),
		// Typing and pressing Escape clears the standalone input without navigating.
		chromedp.SendKeys(chromedp.ID(`guide-search-standalone`), "modal"),
		waitFor(`document.getElementById('guide-search-standalone')?.value === 'modal'`),
		chromedp.KeyEvent(kb.Escape),
		waitFor(`document.getElementById('guide-search-standalone')?.value === '' && location.search === ''`),
		// GET form inside <search> landmark filters on the server and restores Value from URL.
		waitFor(`document.getElementById('guide-search-get')?.closest('search') !== null`),
		chromedp.Click(chromedp.ID(`guide-search-get`)),
		chromedp.SendKeys(chromedp.ID(`guide-search-get`), "text"),
		chromedptest.PressEnter(),
		waitFor(`new URLSearchParams(location.search).get('q') === 'text'`),
		waitFor(`document.getElementById('guide-search-get')?.value === 'text' && document.getElementById('guide-search-summary')?.textContent?.includes('2 matches')`),
		waitFor(`!document.querySelector('label[for="guide-search-get"] .fui-search__clear')?.hasAttribute('hidden')`),
		// Clearing the GET search box resubmits and resets the URL and results.
		chromedp.Click(chromedp.CSS(`label[for="guide-search-get"] .fui-search__clear`)),
		waitFor(`(new URLSearchParams(location.search).get('q') || '') === ''`),
		waitFor(`document.getElementById('guide-search-summary')?.textContent?.includes('Showing all 6')`),
		// Cross-links to headless.Field and headless.Input.
		waitFor(`document.querySelector('#headless a[href="/headless/field"]') !== null && document.querySelector('#headless a[href="/headless/input"]') !== null`),
	); err != nil {
		t.Fatalf("searchinput guide e2e: %v", err)
	}
}

func TestE2E_PasswordInputGuide(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(1280, 900),
		chromedp.Navigate(base+"/components/passwordinput"), pageReady(),
		waitModule(`!!window.__gofastr?.loadedModules?.headless`),
		// Autofill attributes and spellcheck/autocapitalize guards on both inputs.
		waitFor(`document.getElementById('guide-pw-current')?.getAttribute('autocomplete') === 'current-password' && document.getElementById('guide-pw-current')?.getAttribute('spellcheck') === 'false'`),
		waitFor(`document.getElementById('guide-pw-new')?.getAttribute('autocomplete') === 'new-password'`),
		// Reveal button flips type password <-> text, swaps Show/Hide text & aria-label, and keeps focus on the input.
		chromedp.SendKeys(chromedp.ID(`guide-pw-current`), "hunter2secret"),
		chromedp.Click(chromedp.CSS(`#guide-pw-form [data-hui-reveal]`)),
		waitFor(`document.getElementById('guide-pw-current')?.type === 'text' && document.querySelector('#guide-pw-form [data-hui-reveal]')?.textContent === 'Hide' && document.querySelector('#guide-pw-form [data-hui-reveal]')?.getAttribute('aria-label') === 'Hide password' && document.activeElement?.id === 'guide-pw-current'`),
		chromedp.Click(chromedp.CSS(`#guide-pw-form [data-hui-reveal]`)),
		waitFor(`document.getElementById('guide-pw-current')?.type === 'password' && document.querySelector('#guide-pw-form [data-hui-reveal]')?.textContent === 'Show' && document.querySelector('#guide-pw-form [data-hui-reveal]')?.getAttribute('aria-label') === 'Show password'`),
		// Server validation clears on valid >=12-char passphrase and re-triggers on short submit.
		waitFor(`document.getElementById('guide-pw-vault')?.getAttribute('aria-invalid') === 'true'`),
		chromedp.SendKeys(chromedp.ID(`guide-pw-vault`), "correct-horse-battery"),
		chromedp.Click(chromedp.CSS(`#guide-pw-states-form button[type="submit"]`)),
		waitFor(`document.getElementById('guide-pw-vault')?.getAttribute('aria-invalid') === null && (document.getElementById('guide-pw-vault-error')?.textContent || '').trim() === ''`),
		chromedp.Evaluate[chromedp.Void](`(() => {
			const el = document.getElementById('guide-pw-vault');
			el.value = 'short';
			el.dispatchEvent(new Event('input', { bubbles: true }));
		})()`),
		chromedp.Click(chromedp.CSS(`#guide-pw-states-form button[type="submit"]`)),
		waitFor(`document.getElementById('guide-pw-vault')?.getAttribute('aria-invalid') === 'true' && document.getElementById('guide-pw-vault-error')?.textContent?.includes('at least 12 characters')`),
		// Disabled PasswordInput disables both the input and its reveal toggle.
		waitFor(`document.getElementById('guide-pw-disabled')?.disabled === true && document.getElementById('guide-pw-disabled')?.closest('[data-hui-affix]')?.querySelector('[data-hui-reveal]')?.disabled === true`),
		// Cross-links to headless.Field and headless.Password.
		waitFor(`document.querySelector('#headless a[href="/headless/field"]') !== null && document.querySelector('#headless a[href="/headless/password"]') !== null`),
	); err != nil {
		t.Fatalf("passwordinput guide e2e: %v", err)
	}
}

func TestE2E_OneTimeCodeGuide(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(1280, 900),
		chromedp.Navigate(base+"/components/onetimecode"), pageReady(),
		// Segmented cells hydrated by headless-otp alongside canonical input.
		waitFor(`(() => { const el = document.getElementById('guide-otp-code'); const root = el && el.closest('[data-hui-otp]'); return root && root.hasAttribute('data-hui-otp-ready') && root.querySelectorAll('[data-hui-otp-cell]').length === 6 && el.type === 'text' && el.getAttribute('autocomplete') === 'one-time-code' && el.getAttribute('inputmode') === 'numeric' && el.getAttribute('pattern') === '[0-9]{6}'; })()`),
		// Typing digits into cell 0 auto-advances across all 6 cells, ignores letters, and preserves leading zeros.
		chromedp.Click(chromedp.CSS(`#guide-otp-form [data-hui-otp-cell="0"]`)),
		chromedp.SendKeys(chromedp.CSS(`#guide-otp-form [data-hui-otp-cell="0"]`), "0a42819"),
		waitFor(`document.getElementById('guide-otp-code').value === '042819' && document.getElementById('guide-otp-code').checkValidity() === true`),
		// Pasting a formatted code into any cell distributes across all 6 cells.
		chromedp.Evaluate[chromedp.Void](`(() => {
			const cell = document.querySelector('#guide-otp-form [data-hui-otp-cell="3"]');
			cell.focus();
			const dt = new DataTransfer();
			dt.setData('text/plain', '042-819');
			cell.dispatchEvent(new ClipboardEvent('paste', { bubbles: true, cancelable: true, clipboardData: dt }));
		})()`),
		waitFor(`document.getElementById('guide-otp-code').value === '042819'`),
		chromedp.Click(chromedp.CSS(`#guide-otp-form button[type="submit"]`)),
		waitFor(`document.querySelector('[data-cui-signal="guide-otp-result"]')?.textContent?.includes('042819')`),
		// Grouped 3-3, 8-digit 4-4 recovery code, and disabled cells.
		waitFor(`document.getElementById('guide-otp-grouped')?.closest('[data-hui-otp]')?.querySelectorAll('.fui-otp__sep').length === 1`),
		waitFor(`document.getElementById('guide-otp-eight')?.getAttribute('pattern') === '[0-9]{8}' && document.getElementById('guide-otp-eight')?.closest('[data-hui-otp]')?.querySelectorAll('[data-hui-otp-cell]').length === 8`),
		waitFor(`document.getElementById('guide-otp-disabled')?.disabled === true && [...document.getElementById('guide-otp-disabled').closest('[data-hui-otp]').querySelectorAll('[data-hui-otp-cell]')].every(c => c.disabled)`),
		// Cross-links to headless.Field and headless.OneTimeCode.
		waitFor(`document.querySelector('#headless a[href="/headless/field"]') !== null && document.querySelector('#headless a[href="/headless/onetimecode"]') !== null`),
	); err != nil {
		t.Fatalf("onetimecode guide e2e: %v", err)
	}
}

func TestE2E_NumberFieldGuide(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(1280, 900),
		chromedp.Navigate(base+"/components/numberfield"), pageReady(),
		// Native bounds emitted including zero Min="0".
		waitFor(`(() => { const el = document.getElementById('guide-nf-discount'); return el && el.type === 'number' && el.min === '0' && el.max === '100' && el.step === '0.5'; })()`),
		// Out-of-range and off-step values fail native validity.
		chromedp.Evaluate[chromedp.Void](`(() => { const el = document.getElementById('guide-nf-discount'); el.value = '150'; el.dispatchEvent(new Event('input', { bubbles: true })); })()`),
		waitFor(`document.getElementById('guide-nf-discount').checkValidity() === false`),
		chromedp.Evaluate[chromedp.Void](`(() => { const el = document.getElementById('guide-nf-discount'); el.value = '12.3'; el.dispatchEvent(new Event('input', { bubbles: true })); })()`),
		waitFor(`document.getElementById('guide-nf-discount').checkValidity() === false`),
		chromedp.Evaluate[chromedp.Void](`(() => { const el = document.getElementById('guide-nf-discount'); el.value = '25.5'; el.dispatchEvent(new Event('input', { bubbles: true })); })()`),
		waitFor(`document.getElementById('guide-nf-discount').checkValidity() === true`),
		// Server range validation clears on valid 1..50 submit and returns on >50 submit.
		waitFor(`document.getElementById('guide-nf-seats')?.getAttribute('aria-invalid') === 'true'`),
		chromedp.Evaluate[chromedp.Void](`(() => { const el = document.getElementById('guide-nf-seats'); el.value = '25'; el.dispatchEvent(new Event('input', { bubbles: true })); })()`),
		chromedp.Click(chromedp.CSS(`#guide-nf-seats-form button[type="submit"]`)),
		waitFor(`document.getElementById('guide-nf-seats')?.getAttribute('aria-invalid') === null && (document.getElementById('guide-nf-seats-error')?.textContent || '').trim() === ''`),
		chromedp.Evaluate[chromedp.Void](`(() => { const el = document.getElementById('guide-nf-seats'); el.value = '99'; el.dispatchEvent(new Event('input', { bubbles: true })); })()`),
		chromedp.Click(chromedp.CSS(`#guide-nf-seats-form button[type="submit"]`)),
		waitFor(`document.getElementById('guide-nf-seats')?.getAttribute('aria-invalid') === 'true' && document.getElementById('guide-nf-seats-error')?.textContent?.includes('at most 50')`),
		// Disabled NumberField and headless cross-links.
		waitFor(`document.getElementById('guide-nf-included')?.disabled === true`),
		waitFor(`document.querySelector('#headless a[href="/headless/field"]') !== null && document.querySelector('#headless a[href="/headless/input"]') !== null`),
	); err != nil {
		t.Fatalf("numberfield guide e2e: %v", err)
	}
}

func TestE2E_NumberInputGuide(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(1280, 900),
		chromedp.Navigate(base+"/components/numberinput"), pageReady(),
		waitModule(`!!window.__gofastr?.loadedModules?.['headless-controls']`),
		// Decrement at Min=1 clamps at 1; increment steps up and clamps at Max=5.
		chromedp.Click(chromedp.CSS(`[data-hui-number-input-for="guide-ni-retries"][data-hui-number-input-decrement]`)),
		waitFor(`document.getElementById('guide-ni-retries')?.value === '1'`),
		chromedp.Click(chromedp.CSS(`[data-hui-number-input-for="guide-ni-retries"][data-hui-number-input-increment]`)),
		waitFor(`document.getElementById('guide-ni-retries')?.value === '2'`),
		// Step=5 advances 10 -> 15 -> 10.
		chromedp.Click(chromedp.CSS(`[data-hui-number-input-for="guide-ni-timeout"][data-hui-number-input-increment]`)),
		waitFor(`document.getElementById('guide-ni-timeout')?.value === '15'`),
		chromedp.Click(chromedp.CSS(`[data-hui-number-input-for="guide-ni-timeout"][data-hui-number-input-decrement]`)),
		waitFor(`document.getElementById('guide-ni-timeout')?.value === '10'`),
		// Error and disabled states + headless.NumberInput cross-link.
		waitFor(`document.getElementById('guide-ni-error')?.getAttribute('aria-invalid') === 'true'`),
		waitFor(`document.getElementById('guide-ni-disabled')?.disabled === true && document.querySelector('[data-hui-number-input-for="guide-ni-disabled"][data-hui-number-input-increment]')?.disabled === true`),
		waitFor(`document.querySelector('#headless a[href="/headless/numberinput"]') !== null`),
	); err != nil {
		t.Fatalf("numberinput guide e2e: %v", err)
	}
}

func TestE2E_InputGroupGuide(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(1280, 900),
		chromedp.Navigate(base+"/components/inputgroup"), pageReady(),
		// Prepend/Append addons are decorative aria-hidden="true".
		waitFor(`[...document.querySelectorAll('#guide-ig-amount-form .fui-input-group__prepend, #guide-ig-amount-form .fui-input-group__append')].every(el => el.getAttribute('aria-hidden') === 'true')`),
		// Submitting posts only the raw number without $ or USD.
		chromedp.Click(chromedp.CSS(`#guide-ig-amount-form button[type="submit"]`)),
		waitFor(`(() => { const s = document.querySelector('[data-cui-signal="guide-ig-amount-result"]')?.textContent || ''; return s.includes('250.00') && !s.includes('$') && !s.includes('USD'); })()`),
		// Submitting the domain form posts only the subdomain segment.
		chromedp.Click(chromedp.CSS(`#guide-ig-domain-form button[type="submit"]`)),
		waitFor(`(() => { const s = document.querySelector('[data-cui-signal="guide-ig-domain-result"]')?.textContent || ''; return s.includes('acme') && !s.includes('https://'); })()`),
		// Disabled input inside InputGroup + headless.InputGroup cross-link.
		waitFor(`document.getElementById('guide-ig-disabled')?.disabled === true && getComputedStyle(document.getElementById('guide-ig-disabled')).cursor === 'not-allowed'`),
		waitFor(`document.querySelector('#headless a[href="/headless/inputgroup"]') !== null`),
	); err != nil {
		t.Fatalf("inputgroup guide e2e: %v", err)
	}
}

func TestE2E_CounterGuide(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(1280, 900),
		chromedp.Navigate(base+"/components/counter"), pageReady(),
		// Local signal counter steps 0 -> 1 -> 0 and mirrors to sibling BindText.
		waitFor(`document.querySelector('#example [role="group"]')?.getAttribute('aria-label') === 'Local clicks'`),
		chromedp.Click(chromedp.CSS(`#example .fui-counter__inc`)),
		waitFor(`document.querySelector('#example .fui-counter__value')?.textContent?.trim() === '1' && document.querySelector('#example strong[data-cui-signal="guide-counter-local"]')?.textContent?.trim() === '1'`),
		chromedp.Click(chromedp.CSS(`#example .fui-counter__dec`)),
		waitFor(`document.querySelector('#example .fui-counter__value')?.textContent?.trim() === '0' && document.querySelector('#example strong[data-cui-signal="guide-counter-local"]')?.textContent?.trim() === '0'`),
		// Seeded store.Slice[int] starts at 4 and steps by 2 (4 -> 6 -> 4), proving page seed works.
		waitFor(`document.querySelector('#seeded-store [role="group"]')?.getAttribute('aria-label') === 'Seat count'`),
		waitFor(`document.querySelector('#seeded-store .fui-counter__value')?.textContent?.trim() === '4' && document.querySelector('#seeded-store strong[data-cui-signal="guidecounter.seats"]')?.textContent?.trim() === '4'`),
		chromedp.Click(chromedp.CSS(`#seeded-store .fui-counter__inc`)),
		waitFor(`document.querySelector('#seeded-store .fui-counter__value')?.textContent?.trim() === '6' && document.querySelector('#seeded-store strong[data-cui-signal="guidecounter.seats"]')?.textContent?.trim() === '6'`),
		chromedp.Click(chromedp.CSS(`#seeded-store .fui-counter__dec`)),
		waitFor(`document.querySelector('#seeded-store .fui-counter__value')?.textContent?.trim() === '4' && document.querySelector('#seeded-store strong[data-cui-signal="guidecounter.seats"]')?.textContent?.trim() === '4'`),
		// Cross-link to headless.Counter.
		waitFor(`document.querySelector('#headless a[href="/headless/counter"]') !== null`),
	); err != nil {
		t.Fatalf("counter guide e2e: %v", err)
	}
}

func TestE2E_CheckboxAndRadioGuides(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(1280, 900),
		// Checkbox: GET payload readout (hidden false fallback vs omitted) + live RPC terms validation.
		chromedp.Navigate(base+"/components/checkbox"), pageReady(),
		chromedp.Click(chromedp.ID("guide-digest")),
		chromedp.Click(chromedp.CSS(`#guide-checkbox-form button[type="submit"]`)),
		waitFor(`document.querySelector('[data-guide-checkbox-payload]')?.textContent?.includes('guide-digest=[false]') && document.querySelector('[data-guide-checkbox-payload]')?.textContent?.includes('guide-marketing=(omitted)')`),
		waitFor(`document.getElementById('guide-terms')?.getAttribute('aria-invalid') === 'true'`),
		chromedp.Click(chromedp.ID("guide-terms")),
		chromedp.Click(chromedp.CSS(`#guide-checkbox-terms-form button[type="submit"]`)),
		waitFor(`document.getElementById('guide-terms')?.getAttribute('aria-invalid') === null && (document.getElementById('guide-terms-error')?.textContent || '').trim() === ''`),
		chromedp.Click(chromedp.ID("guide-terms")),
		chromedp.Click(chromedp.CSS(`#guide-checkbox-terms-form button[type="submit"]`)),
		waitFor(`document.getElementById('guide-terms')?.getAttribute('aria-invalid') === 'true' && (document.getElementById('guide-terms-error')?.textContent || '').trim().length > 0`),
		waitFor(`document.getElementById('guide-audit')?.disabled === true && document.querySelector('#headless a[href="/headless/choice"]') !== null`),
		// CheckboxGroup: repeated GET values + fieldset error clearing.
		chromedp.Navigate(base+"/components/checkboxgroup"), pageReady(),
		chromedp.Click(chromedp.ID("guide-channels-2")),
		chromedp.Click(chromedp.CSS(`#guide-channels-form button[type="submit"]`)),
		waitFor(`document.querySelector('[data-guide-channels-payload]')?.textContent?.includes('email, slack, webhook')`),
		waitFor(`document.getElementById('guide-regions-error')?.textContent?.includes('Select at least one region')`),
		chromedp.Click(chromedp.ID("guide-regions-0")),
		chromedp.Click(chromedp.CSS(`#guide-regions-form button[type="submit"]`)),
		waitFor(`document.getElementById('guide-regions-error') === null && document.querySelector('[data-guide-regions-status]')?.textContent?.includes('us-east')`),
		waitFor(`document.querySelector('#headless a[href="/headless/group"]') !== null && document.querySelector('#headless a[href="/headless/choice"]') !== null`),
		// Radio: arrow-key selection skipping disabled + GET submit readout + standalone radios.
		chromedp.Navigate(base+"/components/radio"), pageReady(),
		chromedp.Focus(chromedp.ID("guide-plan-0")),
		chromedp.KeyEvent(kb.ArrowDown),
		waitFor(`document.getElementById('guide-plan-1')?.checked === true`),
		chromedp.Click(chromedp.CSS(`#guide-plan-form button[type="submit"]`)),
		waitFor(`document.querySelector('[data-guide-radio-payload]')?.textContent?.includes('annual')`),
		waitFor(`document.getElementById('guide-deploy-canary')?.getAttribute('aria-invalid') === 'true' && document.querySelector('#headless a[href="/headless/group"]') !== null`),
	); err != nil {
		t.Fatalf("checkbox/radio guides e2e: %v", err)
	}
}

func TestE2E_SwitchAndToggleGuides(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(1280, 900),
		// Switch: GET form payload readout + live RPC MFA validation + disabled state + headless.Switch link.
		chromedp.Navigate(base+"/components/switch"), pageReady(),
		chromedp.Click(chromedp.ID("guide-maintenance")),
		chromedp.Click(chromedp.CSS(`#guide-switch-form button[type="submit"]`)),
		waitFor(`document.querySelector('[data-guide-switch-payload]')?.textContent?.includes('guide-auto-deploy=true, guide-maintenance=true')`),
		waitFor(`document.getElementById('guide-enforce-mfa')?.getAttribute('aria-invalid') === 'true'`),
		chromedp.Click(chromedp.ID("guide-enforce-mfa")),
		chromedp.Click(chromedp.CSS(`#guide-switch-mfa-form button[type="submit"]`)),
		waitFor(`document.getElementById('guide-enforce-mfa')?.getAttribute('aria-invalid') === null && (document.getElementById('guide-enforce-mfa-error')?.textContent || '').trim() === ''`),
		chromedp.Click(chromedp.ID("guide-enforce-mfa")),
		chromedp.Click(chromedp.CSS(`#guide-switch-mfa-form button[type="submit"]`)),
		waitFor(`document.getElementById('guide-enforce-mfa')?.getAttribute('aria-invalid') === 'true' && (document.getElementById('guide-enforce-mfa-error')?.textContent || '').trim().length > 0`),
		waitFor(`document.getElementById('guide-sso')?.disabled === true && document.querySelector('#headless a[href="/headless/switch"]') !== null`),
		// Toggle (SignalToggle): local signal hides panel + seeded store.Slice[bool] starts true and flips true -> false -> true.
		chromedp.Navigate(base+"/components/toggle"), pageReady(),
		waitFor(`document.querySelector('[data-guide-toggle-panel]')?.hidden === false`),
		chromedp.Click(chromedp.CSS(`#example button[role="switch"]`)),
		waitFor(`document.querySelector('#example button[role="switch"]')?.getAttribute('aria-checked') === 'true' && document.querySelector('[data-guide-toggle-panel]')?.hidden === true`),
		waitFor(`document.querySelector('#slice button[role="switch"]')?.getAttribute('aria-checked') === 'true' && document.querySelector('#slice strong[data-cui-signal="guide.compact"]')?.textContent?.trim() === 'true'`),
		chromedp.Click(chromedp.CSS(`#slice button[role="switch"]`)),
		waitFor(`document.querySelector('#slice button[role="switch"]')?.getAttribute('aria-checked') === 'false' && document.querySelector('#slice strong[data-cui-signal="guide.compact"]')?.textContent?.trim() === 'false'`),
		chromedp.Click(chromedp.CSS(`#slice button[role="switch"]`)),
		waitFor(`document.querySelector('#slice button[role="switch"]')?.getAttribute('aria-checked') === 'true'`),
		// Verify SignalToggle is discoverable via /search.
		chromedp.Navigate(base+"/search?q=SignalToggle"), pageReady(),
		waitFor(`document.querySelector('a[href="/components/toggle"]') !== null`),
	); err != nil {
		t.Fatalf("switch/toggle guides e2e: %v", err)
	}
}

func TestE2E_SelectMultiSelectTagInputGuides(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(1280, 900),
		// Select: required placeholder blocks empty submit, selecting applies GET readout, live RPC region validation clears error.
		chromedp.Navigate(base+"/components/select"), pageReady(),
		waitFor(`document.getElementById('guide-role')?.checkValidity() === false`),
		chromedp.SetValue(chromedp.ID("guide-role"), "editor"),
		waitFor(`document.getElementById('guide-role')?.checkValidity() === true`),
		// Start over empties the choice before a submit and after one.
		chromedp.Click(chromedp.CSS(`#guide-role-form button[type="reset"]`)),
		waitFor(`document.getElementById('guide-role')?.value === ''`),
		chromedp.SetValue(chromedp.ID("guide-role"), "viewer"),
		chromedp.Click(chromedp.CSS(`#guide-role-form button[type="submit"]`)),
		waitFor(`document.querySelector('[data-guide-select-payload]')?.textContent?.includes('viewer')`),
		chromedp.Click(chromedp.CSS(`#guide-role-form a[href="/components/select"]`)),
		waitFor(`document.getElementById('guide-role')?.value === '' && document.querySelector('[data-guide-select-payload]')?.textContent?.includes('Not submitted')`),
		chromedp.SetValue(chromedp.ID("guide-role"), "editor"),
		chromedp.Click(chromedp.CSS(`#guide-role-form button[type="submit"]`)),
		waitFor(`document.querySelector('[data-guide-select-payload]')?.textContent?.includes('editor')`),
		waitFor(`document.getElementById('guide-region')?.getAttribute('aria-invalid') === 'true'`),
		chromedp.SetValue(chromedp.ID("guide-region"), "eu"),
		chromedp.Click(chromedp.CSS(`#guide-select-states-form button[type="submit"]`)),
		waitFor(`document.getElementById('guide-region')?.getAttribute('aria-invalid') === null && (document.getElementById('guide-region-error')?.textContent || '').trim() === ''`),
		waitFor(`document.getElementById('guide-env')?.disabled === true && document.querySelector('#headless a[href="/headless/select"]') !== null`),
		// MultiSelect: preselected chip renders label, checking second adds chip, removing first chip unchecks it, GET submits machine value.
		chromedp.Navigate(base+"/components/multiselect"), pageReady(),
		waitModule(`!!window.__gofastr?.loadedModules?.['headless-multiselect']`),
		waitFor(`document.querySelectorAll('#guide-regions [data-hui-multiselect-chip]').length === 1`),
		chromedp.Click(chromedp.ID("guide-regions-opt-1")),
		waitFor(`document.querySelectorAll('#guide-regions [data-hui-multiselect-chip]').length === 2`),
		chromedp.Click(chromedp.CSS(`#guide-regions [data-hui-multiselect-chip]:first-child [data-hui-multiselect-remove]`)),
		waitFor(`document.querySelectorAll('#guide-regions [data-hui-multiselect-chip]').length === 1 && document.getElementById('guide-regions-opt-0')?.checked === false`),
		chromedp.Click(chromedp.CSS(`#guide-regions-form button[type="submit"]`)),
		waitFor(`document.querySelector('[data-guide-ms-payload]')?.textContent?.includes('eu-central-1') && !document.querySelector('[data-guide-ms-payload]')?.textContent?.includes('us-east-1')`),
		waitFor(`document.querySelector('#headless a[href="/headless/multiselect"]') !== null`),
		// TagInput: add new tag via Enter, duplicate "go" ignored, GET submits all tags; disabled TagInput refuses chip removal.
		chromedp.Navigate(base+"/components/taginput"), pageReady(),
		waitModule(`!!window.__gofastr?.loadedModules?.['headless-collections']`),
		chromedp.SendKeys(chromedp.ID("guide-keywords-field"), "htmx\r"),
		waitFor(`document.querySelectorAll('#guide-keywords [data-hui-tag-input-remove]').length === 3`),
		chromedp.SendKeys(chromedp.ID("guide-keywords-field"), "go"),
		chromedp.Click(chromedp.CSS(`#guide-keywords [data-hui-tag-input-add]`)),
		waitFor(`document.getElementById('guide-keywords-field')?.value === '' && document.querySelectorAll('#guide-keywords [data-hui-tag-input-remove]').length === 3`),
		chromedp.Click(chromedp.CSS(`#guide-keywords-form button[type="submit"]`)),
		waitFor(`document.querySelector('[data-guide-tags-payload]')?.textContent?.includes('ssr, go, htmx')`),
		// Clicking a chip in the disabled TagInput must NOT remove it.
		waitFor(`document.querySelector('#guide-locked-tags [data-hui-tag-input-remove] > button')?.disabled === true`),
		chromedp.Click(chromedp.CSS(`#guide-locked-tags [data-hui-tag-input-remove]:first-child`)),
		waitFor(`document.querySelectorAll('#guide-locked-tags [data-hui-tag-input-remove]').length === 2`),
		waitFor(`document.querySelector('#headless a[href="/headless/taginput"]') !== null`),
	); err != nil {
		t.Fatalf("select/multiselect/taginput guides e2e: %v", err)
	}
}

func TestE2E_RemainingChoiceAndSliderGuides(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(1280, 900),
		// SegmentedControl: pick Compact and submit GET readout; disabled Spacious stays disabled.
		chromedp.Navigate(base+"/components/segmented"), pageReady(),
		chromedp.Click(chromedp.CSS(`label[for="guide-density--0"]`)),
		chromedp.Click(chromedp.CSS(`#guide-density-form button[type="submit"]`)),
		waitFor(`document.querySelector('[data-guide-segmented-payload]')?.textContent?.includes('compact')`),
		waitFor(`document.getElementById('guide-density--2')?.disabled === true`),
		// The RPC demo posts on click, and the clicked option stays chosen.
		chromedp.Click(chromedp.CSS(`label[for="guide-billing--1"]`)),
		waitFor(`document.getElementById('guide-billing--1').checked === true`),
		// Slider: keyboard ArrowRight steps by 2 (8 -> 10) and updates live <output> + submits.
		chromedp.Navigate(base+"/components/slider"), pageReady(),
		waitModule(`!!window.__gofastr?.loadedModules?.['headless-controls']`),
		chromedp.Focus(chromedp.ID("guide-concurrency")),
		chromedp.KeyEvent(kb.ArrowRight),
		waitFor(`document.querySelector('#guide-slider-form output')?.textContent?.trim() === '10'`),
		chromedp.Click(chromedp.CSS(`#guide-slider-form button[type="submit"]`)),
		waitFor(`document.querySelector('[data-guide-slider-payload]')?.textContent?.includes('10')`),
		waitFor(`document.querySelector('#headless a[href="/headless/slider"]') !== null`),
		// RangeSlider: close thumbs (85..100) cross-clamp when low tries to exceed high, and GET submits -min/-max.
		chromedp.Navigate(base+"/components/rangeslider"), pageReady(),
		waitModule(`!!window.__gofastr?.loadedModules?.['headless-controls']`),
		chromedp.Evaluate[chromedp.Void](`(() => { const lo = document.getElementById('guide-latency-min'); lo.value = '120'; lo.dispatchEvent(new Event('input', { bubbles: true })); })()`),
		waitFor(`document.getElementById('guide-latency-min')?.value === '100' && document.querySelector('#guide-range-form output')?.textContent?.includes('100')`),
		chromedp.Click(chromedp.CSS(`#guide-range-form button[type="submit"]`)),
		waitFor(`document.querySelector('[data-guide-range-payload]')?.textContent?.includes('guide-latency-min=100, guide-latency-max=100')`),
		waitFor(`document.querySelector('#headless a[href="/headless/rangeslider"]') !== null`),
		// Rating: pick 5th star and submit GET readout + cross-link to headless.Rating.
		chromedp.Navigate(base+"/components/rating"), pageReady(),
		chromedp.Click(chromedp.CSS(`label[for="guide-score-5"]`)),
		chromedp.Click(chromedp.CSS(`#guide-rating-form button[type="submit"]`)),
		waitFor(`document.querySelector('[data-guide-rating-payload]')?.textContent?.includes('5 / 5')`),
		waitFor(`document.querySelector('#headless a[href="/headless/rating"]') !== null`),
		// ColorPicker: native swatch submits lowercase #rrggbb; disabled stays disabled.
		chromedp.Navigate(base+"/components/colorpicker"), pageReady(),
		chromedp.Evaluate[chromedp.Void](`(() => { const el = document.getElementById('guide-brand-hex'); el.value = '#10b981'; el.dispatchEvent(new Event('input', { bubbles: true })); })()`),
		chromedp.Click(chromedp.CSS(`#guide-color-form button[type="submit"]`)),
		waitFor(`document.querySelector('[data-guide-colorpicker-payload]')?.textContent?.includes('#10b981')`),
		waitFor(`document.getElementById('guide-locked-hex')?.disabled === true`),
		// ColorField: swatch syncs uppercase #RRGGBB to text, invalid text marks shell data-invalid, disabled locks both inputs.
		chromedp.Navigate(base+"/components/colorfield"), pageReady(),
		waitModule(`!!window.__gofastr?.loadedModules?.['headless']`),
		chromedp.Evaluate[chromedp.Void](`(() => { const sw = document.getElementById('guide-primary-color-picker'); sw.value = '#10b981'; sw.dispatchEvent(new Event('input', { bubbles: true })); })()`),
		waitFor(`document.getElementById('guide-primary-color')?.value.toUpperCase() === '#10B981'`),
		chromedp.Click(chromedp.CSS(`#guide-colorfield-form button[type="submit"]`)),
		waitFor(`document.querySelector('[data-guide-colorfield-payload]')?.textContent?.toUpperCase().includes('#10B981')`),
		waitFor(`document.getElementById('guide-bad-color')?.closest('[data-hui-color]')?.hasAttribute('data-invalid') === true`),
		waitFor(`document.getElementById('guide-disabled-color')?.disabled === true && document.getElementById('guide-disabled-color-picker')?.disabled === true`),
		waitFor(`document.querySelector('#headless a[href="/headless/color"]') !== null`),
	); err != nil {
		t.Fatalf("remaining choice/slider guides e2e: %v", err)
	}
}

func TestE2E_DateAndTimeGuides(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(1280, 900),
		// DateField: native bounds + GET ISO readout + live validation recovery.
		chromedp.Navigate(base+"/components/datefield"), pageReady(),
		chromedp.Evaluate[chromedp.Void](`(() => { const el = document.getElementById('guide-release-date'); el.value = '2026-09-22'; el.dispatchEvent(new Event('input', { bubbles: true })); })()`),
		chromedp.Click(chromedp.CSS(`#guide-datefield-form button[type="submit"]`)),
		waitFor(`document.querySelector('[data-guide-datefield-payload]')?.textContent?.includes('2026-09-22')`),
		chromedp.Evaluate[chromedp.Void](`(() => { const el = document.getElementById('guide-expiry-date'); el.value = '2026-01-15'; el.dispatchEvent(new Event('input', { bubbles: true })); })()`),
		chromedp.Click(chromedp.CSS(`#guide-datefield-renewal-form button[type="submit"]`)),
		waitFor(`document.querySelector('[data-guide-datefield-renewal]')?.textContent?.includes('2026-01-15') && !document.querySelector('#guide-datefield-renewal-form .fui-field__error')`),
		// DatePicker: clicking a calendar day syncs input, Next month swaps month island, GET submits booked day.
		chromedp.Navigate(base+"/components/datepicker"), pageReady(),
		waitModule(`!!window.__gofastr?.loadedModules?.['headless-datepicker']`),
		chromedp.Click(chromedp.CSS(`#guide-appointment-form button[data-hui-date="2026-12-18"]`)),
		waitFor(`document.getElementById('guide-appointment')?.value === '2026-12-18'`),
		chromedp.Click(chromedp.CSS(`#guide-appointment-form button[type="submit"]`)),
		waitFor(`document.querySelector('[data-guide-dp-single-payload]')?.textContent?.includes('2026-12-18')`),
		chromedp.Click(chromedp.CSS(`#guide-stay-form a[data-hui-datepicker-nav="next-month"]`)),
		waitFor(`document.querySelector('#guide-stay-form .fui-datepicker__caption')?.textContent?.includes('December')`),
		waitFor(`document.querySelector('#headless a[href="/headless/datepicker"]') !== null`),
		// DateTimeField: wall-clock + IANA timezone converted to UTC by Go + live cutoff validation.
		chromedp.Navigate(base+"/components/datetimefield"), pageReady(),
		chromedp.Click(chromedp.CSS(`#guide-schedule-form button[type="submit"]`)),
		waitFor(`document.querySelector('[data-guide-datetime-payload]')?.textContent?.includes('2026-10-15T18:30:00Z')`),
		chromedp.Evaluate[chromedp.Void](`(() => { const el = document.getElementById('guide-window-end'); el.value = '2026-10-15T03:00:15'; el.dispatchEvent(new Event('input', { bubbles: true })); })()`),
		chromedp.Click(chromedp.CSS(`#guide-datetime-cutoff-form button[type="submit"]`)),
		waitFor(`document.querySelector('[data-guide-datetime-cutoff]')?.textContent?.includes('2026-10-15T03:00:15')`),
		// TimePicker: 24-hour HH:MM GET readout + live cutoff validation + disabled cursor.
		chromedp.Navigate(base+"/components/timepicker"), pageReady(),
		chromedp.Evaluate[chromedp.Void](`(() => { const el = document.getElementById('guide-standup'); el.value = '14:45'; el.dispatchEvent(new Event('input', { bubbles: true })); })()`),
		chromedp.Click(chromedp.CSS(`#guide-time-form button[type="submit"]`)),
		waitFor(`document.querySelector('[data-guide-time-payload]')?.textContent?.includes('14:45')`),
		chromedp.Evaluate[chromedp.Void](`(() => { const el = document.getElementById('guide-cutoff'); el.value = '16:30'; el.dispatchEvent(new Event('input', { bubbles: true })); })()`),
		chromedp.Click(chromedp.CSS(`#guide-time-cutoff-form button[type="submit"]`)),
		waitFor(`document.querySelector('[data-guide-time-cutoff]')?.textContent?.includes('16:30')`),
		waitFor(`document.getElementById('guide-quiet-start')?.disabled === true && getComputedStyle(document.getElementById('guide-quiet-start')).cursor === 'not-allowed'`),
	); err != nil {
		t.Fatalf("date/time guides e2e: %v", err)
	}
}

func TestE2E_FormValidationAndStructureGuides(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(1280, 900),
		// Form: server-rendered ValidationSummary + FormFieldFor recovery + zero-reload RPC formerrors.js validation.
		chromedp.Navigate(base+"/components/form"), pageReady(),
		waitFor(`document.querySelector('#guide-form-errors-errors a[href="#guide-form-slug"]') !== null`),
		chromedp.Evaluate[chromedp.Void](`(() => { document.getElementById('guide-form-slug').value = 'meridian-web'; document.getElementById('guide-form-seats').value = '5'; })()`),
		chromedp.Click(chromedp.CSS(`#guide-form-errors button[type="submit"]`)),
		waitFor(`document.getElementById('guide-form-errors-errors') === null && document.querySelector('#example')?.textContent?.includes('Project saved')`),
		// Zero-reload RPC form validation populates reserved [data-hui-field-error] slots, then clears on valid retry.
		chromedp.Click(chromedp.CSS(`#guide-form-rpc button[type="submit"]`)),
		waitFor(`document.getElementById('guide-rpc-slug')?.getAttribute('aria-invalid') === 'true' && document.getElementById('guide-rpc-seats')?.getAttribute('aria-invalid') === 'true'`),
		chromedp.Evaluate[chromedp.Void](`(() => { document.getElementById('guide-rpc-slug').value = 'meridian-web'; document.getElementById('guide-rpc-seats').value = '5'; })()`),
		chromedp.Click(chromedp.CSS(`#guide-form-rpc button[type="submit"]`)),
		waitFor(`document.getElementById('guide-rpc-slug')?.getAttribute('aria-invalid') === null && document.getElementById('guide-rpc-seats')?.getAttribute('aria-invalid') === null`),
		waitFor(`document.querySelector('#headless a[href="/headless/form"]') !== null`),
		// FormField: FormFieldFor starts errored for "meridian", clears in place over SPA GET when given a valid handle.
		chromedp.Navigate(base+"/components/formfield"), pageReady(),
		waitFor(`document.getElementById('guide-ff-handle')?.getAttribute('aria-invalid') === 'true' && document.getElementById('guide-ff-handle-error')?.textContent?.includes('Handle is already taken.')`),
		chromedp.Evaluate[chromedp.Void](`(() => { document.getElementById('guide-ff-handle').value = 'acme-ops'; })()`),
		chromedp.Click(chromedp.CSS(`#guide-ff-form button[type="submit"]`)),
		waitFor(`document.getElementById('guide-ff-handle')?.getAttribute('aria-invalid') === null && document.querySelector('[data-guide-ff-status]')?.textContent?.includes('Available: acme-ops')`),
		waitFor(`document.querySelector('#headless a[href="/headless/field"]') !== null`),
		// ValidationSummary: error link jumps focus to #guide-vs-title; correcting fields removes summary.
		chromedp.Navigate(base+"/components/validationsummary"), pageReady(),
		chromedp.Click(chromedp.CSS(`#guide-vs-summary a[href="#guide-vs-title"]`)),
		waitFor(`document.activeElement?.id === 'guide-vs-title'`),
		chromedp.Evaluate[chromedp.Void](`(() => { document.getElementById('guide-vs-title').value = 'Q4 Launch'; document.getElementById('guide-vs-budget').value = '500'; })()`),
		chromedp.Click(chromedp.CSS(`#guide-vs-form button[type="submit"]`)),
		waitFor(`document.getElementById('guide-vs-summary') === null && document.querySelector('#example')?.textContent?.includes('All fields valid')`),
		// ConditionalField: cloud disables/omits hidden fields; self enables & submits both.
		chromedp.Navigate(base+"/components/conditionalfield"), pageReady(),
		waitModule(`!!window.__gofastr?.loadedModules?.['headless-when']`),
		waitFor(`document.getElementById('guide-cf-host')?.disabled === true && document.getElementById('guide-cf-bundle')?.disabled === true`),
		chromedp.Click(chromedp.CSS(`#guide-cf-form button[type="submit"]`)),
		waitFor(`document.querySelector('[data-guide-cf-payload]')?.textContent?.includes('target=cloud, host=(omitted), bundle=(omitted)')`),
		chromedp.Click(chromedp.ID("guide-cf-target-1")),
		waitFor(`document.getElementById('guide-cf-host')?.disabled === false && document.getElementById('guide-cf-bundle')?.disabled === false`),
		chromedp.Click(chromedp.CSS(`#guide-cf-form button[type="submit"]`)),
		waitFor(`document.querySelector('[data-guide-cf-payload]')?.textContent?.includes('target=self, host=registry.internal, bundle=LIC-2026')`),
	); err != nil {
		t.Fatalf("form validation/structure guides e2e: %v", err)
	}
}

func TestE2E_RepeaterUploadAndWizardGuides(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	run := func(name string, actions ...chromedp.Action[chromedp.Void]) {
		t.Run(name, func(t *testing.T) {
			ctx := siteBrowserCtx(t)
			all := append([]chromedp.Action[chromedp.Void]{chromedp.EmulateViewport(1280, 900)}, actions...)
			if err := chromedp.Do(ctx, all...); err != nil {
				t.Fatalf("%s e2e: %v", name, err)
			}
		})
	}
	run("formrepeater",
		chromedp.Navigate(base+"/components/formrepeater"), pageReady(),
		chromedp.Click(chromedp.CSS(`#guide-fr-headers button[data-hui-repeater-action="add"]`)),
		waitFor(`document.querySelectorAll('#guide-fr-headers [data-hui-repeater-item]').length === 3 && document.querySelector('#guide-fr-headers button[data-hui-repeater-action="add"]')?.disabled === true`),
		chromedp.Click(chromedp.CSS(`#guide-fr-headers button[data-hui-repeater-action="remove"][value="1"]`)),
		waitFor(`document.querySelectorAll('#guide-fr-headers [data-hui-repeater-item]').length === 2 && document.querySelector('[data-guide-fr-payload]')?.textContent?.includes('guide-headers_remove=1')`),
	)
	run("repeater",
		chromedp.Navigate(base+"/components/repeater"), pageReady(),
		waitFor(`document.querySelectorAll('#guide-rep-reviewers [data-hui-repeater-item]').length === 2 && document.querySelector('#guide-rep-reviewers button[data-hui-repeater-action="remove"]')?.disabled === true`),
		chromedp.Click(chromedp.CSS(`#guide-rep-reviewers button[data-hui-repeater-action="add"]`)),
		waitFor(`document.querySelectorAll('#guide-rep-reviewers [data-hui-repeater-item]').length === 3 && document.querySelector('#guide-rep-reviewers button[data-hui-repeater-action="remove"]')?.disabled === false`),
	)
	run("fileupload",
		chromedp.Navigate(base+"/components/fileupload"), pageReady(),
		waitModule(`!!window.__gofastr?.loadedModules?.['headless']`),
		chromedp.Evaluate[chromedp.Void](`(() => {
			const input = document.getElementById('guide-upload-multi');
			const dt = new DataTransfer();
			dt.items.add(new File(['ok'], 'build.log', { type: 'text/plain' }));
			dt.items.add(new File(['{}'], 'meta.json', { type: 'application/json' }));
			input.files = dt.files;
			input.dispatchEvent(new Event('change', { bubbles: true }));
		})()`),
		waitFor(`document.querySelector('#example [data-hui-drop-list]')?.textContent?.includes('build.log') && document.querySelector('#example [data-hui-drop-status]')?.textContent?.includes('2')`),
		waitFor(`document.getElementById('guide-upload-err')?.getAttribute('aria-invalid') === 'true' && document.getElementById('guide-upload-disabled')?.disabled === true`),
	)
	run("dropzone",
		chromedp.Navigate(base+"/components/dropzone"), pageReady(),
		waitModule(`!!window.__gofastr?.loadedModules?.['headless'] && !!window.__gofastr?.loadedModules?.['filedropzone']`),
		chromedp.Evaluate[chromedp.Void](`(() => {
			const png = Uint8Array.from(atob('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+ip1sAAAAASUVORK5CYII='), c => c.charCodeAt(0));
			const input = document.getElementById('guide-dz-cover');
			const dt = new DataTransfer();
			dt.items.add(new File([png], 'cover.png', { type: 'image/png' }));
			input.files = dt.files;
			input.dispatchEvent(new Event('change', { bubbles: true }));
		})()`),
		waitFor(`document.querySelector('[data-fui-dropzone-preview-for="guide-dz-cover"] img.fui-drop__preview')?.src?.startsWith('data:image/png')`),
		waitFor(`document.getElementById('guide-dz-err')?.getAttribute('aria-describedby') === 'guide-dz-err-error guide-dz-err-help'`),
	)
	run("stepwizard",
		chromedp.Navigate(base+"/components/stepwizard"), pageReady(),
		chromedp.Click(chromedp.CSS(`#guide-wiz-live input[name="guide-wiz-plan"][value="enterprise"]`)),
		chromedp.Click(chromedp.CSS(`#guide-wiz-live button[data-hui-step-wizard-action="next"]:not([hidden])`)),
		waitFor(`document.getElementById('guide-wiz-live')?.getAttribute('data-hui-step-wizard-current') === '1'`),
		chromedp.Click(chromedp.CSS(`#guide-wiz-live button[data-hui-step-wizard-action="next"]:not([hidden])`)),
		waitFor(`document.getElementById('guide-wiz-live-errors') !== null`),
		chromedp.Click(chromedp.CSS(`#guide-wiz-live button[data-hui-step-wizard-action="back"]`)),
		waitFor(`document.getElementById('guide-wiz-live')?.getAttribute('data-hui-step-wizard-current') === '0' && document.querySelector('#guide-wiz-live input[name="guide-wiz-plan"][value="enterprise"]')?.checked === true`),
		chromedp.Click(chromedp.CSS(`#guide-wiz-live button[data-hui-step-wizard-action="next"]:not([hidden])`)),
		waitFor(`document.getElementById('guide-wiz-live-slug') !== null`),
		chromedp.Evaluate[chromedp.Void](`(() => { document.getElementById('guide-wiz-live-slug').value = 'meridian-ops'; })()`),
		chromedp.Click(chromedp.CSS(`#guide-wiz-live button[data-hui-step-wizard-action="next"]:not([hidden])`)),
		waitFor(`document.getElementById('guide-wiz-live')?.getAttribute('data-hui-step-wizard-current') === '2' && document.getElementById('guide-wiz-live')?.textContent?.includes('enterprise') && document.getElementById('guide-wiz-live')?.textContent?.includes('meridian-ops')`),
		chromedp.Click(chromedp.CSS(`#guide-wiz-live button[data-hui-step-wizard-action="next"]:not([hidden])`)),
		waitFor(`document.querySelector('#example')?.textContent?.includes('Workspace ready')`),
	)
	run("progresssteps",
		chromedp.Navigate(base+"/components/progresssteps"), pageReady(),
		waitFor(`document.querySelectorAll('#guide-progress-horizontal a.fui-progress-steps__row').length === 3`),
		chromedp.Click(chromedp.CSS(`#guide-progress-horizontal a[href*="guide-stage=plan"]`)),
		waitFor(`document.querySelector('[data-guide-progress-stage]')?.textContent?.includes('Plan') && document.querySelectorAll('#guide-progress-horizontal a.fui-progress-steps__row').length === 1`),
		chromedp.Click(chromedp.CSS(`#guide-progress-horizontal a[href*="guide-stage=configure"]`)),
		waitFor(`document.querySelector('[data-guide-progress-stage]')?.textContent?.includes('Configure') && document.querySelectorAll('#guide-progress-horizontal a.fui-progress-steps__row').length === 2`),
	)
}

func TestE2E_LayoutAndStructureGuides(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	run := func(name string, w, h int64, actions ...chromedp.Action[chromedp.Void]) {
		t.Run(name, func(t *testing.T) {
			ctx := siteBrowserCtx(t)
			all := append([]chromedp.Action[chromedp.Void]{chromedp.EmulateViewport(w, h)}, actions...)
			if err := chromedp.Do(ctx, all...); err != nil {
				t.Fatalf("%s e2e: %v", name, err)
			}
		})
	}
	run("listdetail-desktop", 1280, 900,
		chromedp.Navigate(base+"/components/listdetail"), pageReady(),
		waitFor(`document.querySelector('[data-guide-ld-detail="layouts"]') !== null`),
		chromedp.Click(chromedp.CSS(`#example a[href="/components/listdetail?guide-topic=reactivity"]`)),
		waitFor(`document.querySelector('[data-guide-ld-detail="reactivity"]') !== null`),
	)
	run("listdetail-phone", 390, 844,
		chromedp.Navigate(base+"/components/listdetail?guide-topic=panehost"), pageReady(),
		waitFor(`document.querySelector('[data-guide-ld-detail="panehost"]') !== null && document.querySelector('#example a.fui-list-detail__back')?.offsetParent !== null`),
	)
	run("sticky-bounded", 1280, 900,
		chromedp.Navigate(base+"/components/sticky"), pageReady(),
		chromedp.Evaluate[chromedp.Void](`(() => { const b = document.querySelector('#example .fui-box--bounded'); b.scrollTop = 180; })()`),
		waitFor(`(() => { const b = document.querySelector('#example .fui-box--bounded'); const s = b.querySelector('.fui-sticky'); return b.scrollTop > 100 && s.getBoundingClientRect().top >= b.getBoundingClientRect().top - 2 && s.getBoundingClientRect().top <= b.getBoundingClientRect().top + 40; })()`),
	)
	run("panehost-desktop", 1280, 900,
		chromedp.Navigate(base+"/components/panehost"), pageReady(),
		waitModule(`!!window.__gofastr?.loadedModules?.['headless-panehost']`),
		chromedp.Click(chromedp.CSS(`#guide-pane-host button[data-hui-pane-open-control="secondary"]`)),
		waitFor(`!document.querySelector('#guide-pane-host [data-hui-pane="secondary"]')?.hidden`),
		chromedp.Click(chromedp.CSS(`#guide-pane-host [data-hui-pane="secondary"] button[data-hui-pane-swap="tertiary"]`)),
		waitFor(`document.querySelector('#guide-pane-host [data-hui-pane="secondary"]')?.hidden && !document.querySelector('#guide-pane-host [data-hui-pane="tertiary"]')?.hidden`),
		chromedp.Click(chromedp.CSS(`#guide-pane-host [data-hui-pane="tertiary"] button[data-hui-pane-close]`)),
		waitFor(`document.querySelector('#guide-pane-host [data-hui-pane="tertiary"]')?.hidden`),
	)
	run("panehost-phone-focus-return", 390, 844,
		chromedp.Navigate(base+"/components/panehost"), pageReady(),
		waitModule(`!!window.__gofastr?.loadedModules?.['headless-panehost']`),
		chromedp.Click(chromedp.CSS(`#guide-pane-host button[data-hui-pane-open-control="secondary"]`)),
		waitFor(`!document.querySelector('#guide-pane-host [data-hui-pane="secondary"]')?.hidden`),
		chromedp.KeyEvent(kb.Escape),
		waitFor(`document.querySelector('#guide-pane-host [data-hui-pane="secondary"]')?.hidden && document.activeElement === document.querySelector('#guide-pane-host button[data-hui-pane-open-control="secondary"]')`),
	)
}

func TestE2E_NavigationGuides(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	run := func(name string, actions ...chromedp.Action[chromedp.Void]) {
		t.Run(name, func(t *testing.T) {
			ctx := siteBrowserCtx(t)
			all := append([]chromedp.Action[chromedp.Void]{chromedp.EmulateViewport(1280, 900)}, actions...)
			if err := chromedp.Do(ctx, all...); err != nil {
				t.Fatalf("%s e2e: %v", name, err)
			}
		})
	}
	run("breadcrumbs",
		chromedp.Navigate(base+"/components/breadcrumbs"), pageReady(),
		waitFor(`document.querySelector('[data-guide-crumb-level="invoice"]') !== null`),
		chromedp.Click(chromedp.CSS(`#guide-breadcrumbs-compact a[href="/components/breadcrumbs?guide-crumb=billing"]`)),
		waitFor(`document.querySelector('[data-guide-crumb-level="billing"]') !== null && document.querySelector('#guide-breadcrumbs-compact [aria-current="page"]')?.textContent?.trim() === 'Billing & Invoices'`),
		chromedp.Evaluate[chromedp.Void](`history.back()`),
		waitFor(`document.querySelector('[data-guide-crumb-level="invoice"]') !== null && document.querySelector('#guide-breadcrumbs-compact [aria-current="page"]')?.textContent?.includes('INV-2026-0418')`),
		chromedp.Click(chromedp.CSS(`#guide-breadcrumbs-items a[href="/components/breadcrumbs?guide-catalog=coffee#items-slice"]`)),
		waitFor(`document.querySelector('#guide-breadcrumbs-items [aria-current="page"]')?.textContent?.trim() === 'Coffee gear'`),
	)
	run("tabs",
		chromedp.Navigate(base+"/components/tabs"), pageReady(),
		waitModule(`!!window.__gofastr?.loadedModules?.['headless-tabs']`),
		chromedp.Click(chromedp.ID("guide-tabs-service-tab-1")),
		waitFor(`document.getElementById('guide-tabs-service-tab-1')?.getAttribute('aria-selected') === 'true' && !document.getElementById('guide-tabs-service-panel-1')?.hidden`),
		chromedp.KeyEvent(kb.ArrowRight),
		waitFor(`document.getElementById('guide-tabs-service-tab-2')?.getAttribute('aria-selected') === 'true'`),
		// Disabled tab ignores click and is skipped by ArrowRight (wraps back to Overview).
		chromedp.Click(chromedp.ID("guide-tabs-service-tab-3")),
		waitFor(`document.getElementById('guide-tabs-service-tab-2')?.getAttribute('aria-selected') === 'true' && document.getElementById('guide-tabs-service-tab-3')?.getAttribute('aria-disabled') === 'true'`),
		chromedp.Focus(chromedp.ID("guide-tabs-service-tab-2")),
		chromedp.KeyEvent(kb.ArrowRight),
		waitFor(`document.getElementById('guide-tabs-service-tab-0')?.getAttribute('aria-selected') === 'true'`),
		// VacateHidden strip starts on index 1 (Published) from guideTabsSlice and external button restores Draft.
		waitFor(`document.getElementById('guide-tabs-slice-tab-1')?.getAttribute('aria-selected') === 'true'`),
		chromedp.Click(chromedp.ID("guide-tabs-jump-draft")),
		waitFor(`document.getElementById('guide-tabs-slice-tab-0')?.getAttribute('aria-selected') === 'true' && document.getElementById('guide-tabs-slice-panel-0')?.textContent?.includes('v2.5.0-rc1')`),
		chromedp.Click(chromedp.ID("guide-tabs-jump-published")),
		waitFor(`document.getElementById('guide-tabs-slice-tab-1')?.getAttribute('aria-selected') === 'true'`),
	)
	run("tabnav-back",
		chromedp.Navigate(base+"/components/tabnav"), pageReady(),
		waitFor(`document.querySelector('[data-guide-tabnav-view="overview"]') !== null`),
		chromedp.Click(chromedp.CSS(`#guide-tabnav-components a[href="/components/tabnav?guide-tab=deployments"]`)),
		waitFor(`document.querySelector('[data-guide-tabnav-view="deployments"]') !== null && document.querySelector('#guide-tabnav-components a[aria-current="page"]')?.textContent?.includes('Deployments')`),
		chromedp.Evaluate[chromedp.Void](`history.back()`),
		waitFor(`document.querySelector('[data-guide-tabnav-view="overview"]') !== null && document.querySelector('#guide-tabnav-components a[aria-current="page"]')?.textContent?.includes('Overview')`),
	)
	run("segmentedlinks",
		chromedp.Navigate(base+"/components/segmentedlinks"), pageReady(),
		chromedp.Click(chromedp.CSS(`#example a[href="/components/segmentedlinks?guide-status=open"]`)),
		waitFor(`document.querySelector('[data-guide-seglinks-status="open"]') !== null`),
		chromedp.Click(chromedp.CSS(`#icon-only a[href*="guide-view=grid"]`)),
		waitFor(`document.querySelector('[data-guide-seglinks-view="grid"]') !== null && document.querySelector('[data-guide-seglinks-status="open"]') !== null`),
	)
	run("section-menu",
		chromedp.Navigate(base+"/components/section-menu"), pageReady(),
		waitModule(`!!window.__gofastr?.loadedModules?.['sectionmenu']`),
		chromedp.SendKeys(chromedp.CSS(`#guide-section-menu input[type="search"]`), "Modal"),
		waitFor(`document.querySelector('#guide-section-menu a[href="/components/modal"]')?.offsetParent !== null`),
		chromedp.Evaluate[chromedp.Void](`(() => { const inp = document.querySelector('#guide-section-menu input[type="search"]'); inp.value = 'zzzz'; inp.dispatchEvent(new Event('input', { bubbles: true })); })()`),
		waitFor(`document.querySelector('#guide-section-menu')?.textContent?.includes('No matching guides')`),
	)
	run("toc",
		chromedp.Navigate(base+"/components/toc"), pageReady(),
		waitModule(`!!window.__gofastr?.loadedModules?.['headless-toc']`),
		waitFor(`document.querySelector('#guide-toc-outline a[href="#guide-toc-overview"]')?.getAttribute('aria-current') === 'true'`),
		chromedp.Click(chromedp.CSS(`#guide-toc-outline a[href="#guide-toc-mobile"]`)),
		waitFor(`document.querySelector('#guide-toc-outline a[href="#guide-toc-mobile"]')?.getAttribute('aria-current') === 'true'`),
		waitFor(`document.getElementById('guide-toc-region')?.scrollTop > 0`),
	)
	run("anchoredrail",
		chromedp.Navigate(base+"/components/anchoredrail"), pageReady(),
		waitModule(`!!window.__gofastr?.loadedModules?.['headless-rail']`),
		waitFor(`document.querySelector('#guide-rail-nav a[href="#guide-rail-schema"]')?.getAttribute('aria-current') === 'true'`),
		chromedp.Click(chromedp.CSS(`#guide-rail-nav a[href="#guide-rail-deploy"]`)),
		waitFor(`document.querySelector('#guide-rail-nav a[href="#guide-rail-deploy"]')?.getAttribute('aria-current') === 'true'`),
		waitFor(`document.getElementById('guide-rail-sections')?.scrollTop > 0`),
	)
	run("tree",
		chromedp.Navigate(base+"/components/tree"), pageReady(),
		waitModule(`!!window.__gofastr?.loadedModules?.['headless-tree']`),
		// Expand assets by clicking its branch label, then expand docs via keyboard and select overview.md:
		// screens, assets, and docs must all stay open after the SPA swap.
		chromedp.Click(chromedp.CSS(`#guide-tree-assets > .fui-tree__row`)),
		waitFor(`document.getElementById('guide-tree-assets')?.getAttribute('aria-expanded') === 'true'`),
		chromedp.Focus(chromedp.CSS(`#guide-tree-routes [role="treeitem"][tabindex="0"]`)),
		chromedp.KeyEvent("d"),
		waitFor(`document.activeElement?.closest?.('[role="treeitem"]')?.textContent?.includes('docs')`),
		chromedp.KeyEvent(kb.ArrowRight),
		waitFor(`document.activeElement?.closest?.('[role="treeitem"]')?.getAttribute('aria-expanded') === 'true'`),
		chromedp.Click(chromedp.CSS(`#guide-tree-arch a`)),
		waitFor(`document.querySelector('[data-guide-tree-file="overview"]') !== null`),
		waitFor(`document.getElementById('guide-tree-screens')?.getAttribute('aria-expanded') === 'true' && document.getElementById('guide-tree-assets')?.getAttribute('aria-expanded') === 'true' && document.getElementById('guide-tree-docs')?.getAttribute('aria-expanded') === 'true'`),
	)
	run("skiplink",
		chromedp.Navigate(base+"/components/skiplink"), pageReady(),
		chromedp.Focus(chromedp.ID("guide-skip-before")),
		chromedp.KeyEvent(kb.Tab),
		waitFor(`document.activeElement?.id === 'guide-skip-link'`),
		waitFor(`(() => { const r = document.getElementById('guide-skip-link')?.getBoundingClientRect(); return !!r && r.left >= 0 && r.top >= 0 && r.width > 60; })()`),
		chromedptest.PressEnter(),
		waitFor(`location.hash === '#guide-skip-target'`),
		waitFor(`document.activeElement?.id === 'guide-skip-target'`),
	)
	run("backtotop",
		chromedp.Navigate(base+"/components/backtotop"), pageReady(),
		waitModule(`!!window.__gofastr?.loadedModules?.['headless-navigation']`),
		chromedp.Click(chromedp.CSS(`a[href="/components/backtotop?guide-pos=bc"]`)),
		waitFor(`document.getElementById('guide-btt-secondary')?.classList.contains('fui-back-to-top--bc')`),
		chromedp.Click(chromedp.CSS(`a[href="/components/backtotop?guide-pos=bc&guide-label=1"]`)),
		waitFor(`document.getElementById('guide-btt-secondary')?.classList.contains('fui-back-to-top--labelled')`),
		chromedp.Click(chromedp.CSS(`a[href="/components/backtotop?guide-pos=bc&guide-label=1&guide-icon=svg"]`)),
		waitFor(`document.querySelector('#guide-btt-secondary svg circle') !== null`),
		chromedp.Evaluate[chromedp.Void](`window.scrollTo(0, 500)`),
		waitFor(`document.getElementById('guide-btt-secondary')?.hasAttribute('data-hui-back-to-top-visible')`),
	)
	run("languagemenu",
		chromedp.Navigate(base+"/components/languagemenu"), pageReady(),
		waitModule(`!!window.__gofastr?.loadedModules?.['headless-menu']`),
		chromedp.Click(chromedp.CSS(`#example details[data-hui-menu="guide-lang-menu"] > summary`)),
		waitFor(`document.querySelector('#example details[data-hui-menu="guide-lang-menu"]')?.open === true`),
		chromedp.Click(chromedp.CSS(`a[href="/components/languagemenu?guide-lang=es"]`)),
		waitFor(`document.querySelector('[data-guide-lang="es"]') !== null && document.querySelector('#example details[data-hui-menu="guide-lang-menu"] > summary')?.textContent.includes('Castellano')`),
	)
}

func TestE2E_MenusAndDialogsGuides(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	run := func(name string, actions ...chromedp.Action[chromedp.Void]) {
		t.Run(name, func(t *testing.T) {
			ctx := siteBrowserCtx(t)
			all := append([]chromedp.Action[chromedp.Void]{chromedp.EmulateViewport(1280, 900)}, actions...)
			if err := chromedp.Do(ctx, all...); err != nil {
				t.Fatalf("%s e2e: %v", name, err)
			}
		})
	}
	run("menu",
		chromedp.Navigate(base+"/components/menu"), pageReady(),
		waitModule(`!!window.__gofastr?.loadedModules?.['headless-menu']`),
		chromedp.Click(chromedp.CSS(`#example details.fui-menu > summary`)),
		waitFor(`document.querySelector('#example details.fui-menu')?.open === true`),
		chromedp.KeyEvent(kb.ArrowDown),
		waitFor(`!!document.activeElement?.closest?.('#example details.fui-menu [role="menuitem"], #example details.fui-menu [role="menuitemcheckbox"], #example details.fui-menu [role="menuitemradio"]')`),
		chromedp.KeyEvent(kb.Escape),
		waitFor(`document.querySelector('#example details.fui-menu')?.open === false && document.activeElement === document.querySelector('#example details.fui-menu > summary')`),
		chromedp.Click(chromedp.CSS(`#example details.fui-menu > summary`)),
		waitFor(`document.querySelector('#example details.fui-menu')?.open === true`),
		chromedp.Click(chromedp.CSS(`#example a[href="/components/menu?guide-archived=1"]`)),
		waitFor(`document.querySelector('#example [role="menuitemcheckbox"]')?.getAttribute('aria-checked') === 'true' && document.querySelector('#example')?.textContent?.includes('Archived: shown')`),
	)
	run("dropdown",
		chromedp.Navigate(base+"/components/dropdown"), pageReady(),
		chromedp.Click(chromedp.CSS(`#guide-ui-dropdown-filters > summary`)),
		waitFor(`document.getElementById('guide-ui-dropdown-filters')?.open === true`),
		chromedp.Click(chromedp.ID("guide-dd-alerts")),
		chromedp.Click(chromedp.CSS(`#guide-ui-dropdown-filters button[type="submit"]`)),
		waitFor(`document.querySelector('[data-guide-dd-count="1"]') !== null`),
		chromedp.Click(chromedp.ID("guide-dropdown-trigger")),
		waitFor(`document.getElementById('guide-dropdown-trigger')?.getAttribute('aria-expanded') === 'true' && !document.getElementById('guide-dropdown-panel')?.hidden`),
		chromedp.KeyEvent(kb.Escape),
		waitFor(`document.getElementById('guide-dropdown-trigger')?.getAttribute('aria-expanded') === 'false' && document.getElementById('guide-dropdown-panel')?.hidden === true`),
	)
	run("tooltip",
		chromedp.Navigate(base+"/components/tooltip"), pageReady(),
		waitModule(`!!window.__gofastr?.loadedModules?.['headless-tooltip']`),
		waitFor(`document.querySelector('#example button[aria-describedby="guide-tip-top"]') !== null && document.getElementById('guide-tip-top')?.getAttribute('role') === 'tooltip'`),
	)
	run("popover",
		chromedp.Navigate(base+"/components/popover"), pageReady(),
		chromedp.Click(chromedp.ID("guide-pop-share")),
		waitFor(`(() => { const p = document.querySelector('[data-cui-widget="site-demo-popover"]'); const r = p?.getBoundingClientRect(); return !!p?.matches(':popover-open') && !!r && r.width > 120 && r.height > 60 && document.getElementById('site-demo-popover-heading')?.textContent === 'Quick share'; })()`),
		chromedp.Click(chromedp.ID("guide-pop-release")),
		waitFor(`document.querySelector('[data-cui-widget="site-demo-popover"]')?.matches(':popover-open') && document.getElementById('site-demo-popover-heading')?.textContent === 'Release v1.4.0'`),
		chromedp.Click(chromedp.ID("guide-pop-shortcuts")),
		waitFor(`document.querySelector('[data-cui-widget="site-demo-popover"]')?.matches(':popover-open') && document.getElementById('site-demo-popover-heading')?.textContent === 'Keyboard & dismiss'`),
		chromedp.Click(chromedp.CSS(`[data-cui-widget="site-demo-popover"] button[data-cui-action="close"]`)),
		waitFor(`!document.querySelector('[data-cui-widget="site-demo-popover"]')?.matches(':popover-open')`),
		chromedp.Click(chromedp.ID("guide-pop-left")),
		waitFor(`(() => { const p = document.querySelector('[data-cui-widget="site-demo-popover"]'); return !!p?.matches(':popover-open') && !!p.getAttribute('data-cui-popover-side') && document.getElementById('site-demo-popover-heading')?.textContent === 'Anchored: Left'; })()`),
		chromedp.KeyEvent(kb.Escape),
		waitFor(`!document.querySelector('[data-cui-widget="site-demo-popover"]')?.matches(':popover-open')`),
	)
	run("collapsible-and-disclosure",
		chromedp.Navigate(base+"/components/collapsible"), pageReady(),
		waitFor(`document.getElementById('guide-col-1')?.open === true && document.getElementById('guide-col-2')?.open === false`),
		chromedp.Click(chromedp.CSS(`#guide-col-2 > summary`)),
		waitFor(`document.getElementById('guide-col-2')?.open === true && document.getElementById('guide-col-1')?.open === false`),
		chromedp.Navigate(base+"/components/disclosure"), pageReady(),
		chromedp.Click(chromedp.CSS(`#guide-disc-2 > summary`)),
		waitFor(`document.getElementById('guide-disc-1')?.open === true && document.getElementById('guide-disc-2')?.open === true`),
	)
	run("confirmaction",
		chromedp.Navigate(base+"/components/confirmaction"), pageReady(),
		chromedp.Click(chromedp.CSS(`#example button[data-cui-open="opt-delete-fail-n1"]`)),
		waitFor(`document.querySelector('[data-cui-widget="opt-delete-fail-n1"]')?.matches(':modal')`),
		chromedp.Click(chromedp.CSS(`[data-cui-widget="opt-delete-fail-n1"] button[data-cui-action="close"]`)),
		waitFor(`!document.querySelector('[data-cui-widget="opt-delete-fail-n1"]')?.matches(':modal')`),
	)
	run("modal-drawer-sheet",
		chromedp.Navigate(base+"/components/modal"), pageReady(),
		chromedp.Click(chromedp.ID("guide-modal-deeplink")),
		waitFor(`document.querySelector('[data-cui-widget="site-demo-modal"]')?.matches(':modal')`),
		pageReady(),
		chromedp.KeyEvent(kb.Escape),
		waitFor(`!document.querySelector('[data-cui-widget="site-demo-modal"]')?.matches(':modal')`),
		chromedp.Navigate(base+"/components/drawer"), pageReady(),
		chromedp.Click(chromedp.ID("guide-drawer-filters")),
		waitFor(`document.querySelector('[data-cui-widget="site-demo-drawer"]')?.matches(':modal')`),
		pageReady(),
		chromedp.KeyEvent(kb.Escape),
		waitFor(`!document.querySelector('[data-cui-widget="site-demo-drawer"]')?.matches(':modal')`),
		chromedp.Navigate(base+"/components/bottomsheet"), pageReady(),
		chromedp.Click(chromedp.ID("guide-sheet-share")),
		waitFor(`document.querySelector('[data-cui-widget="site-demo-bottomsheet"]')?.matches(':modal')`),
		pageReady(),
		chromedp.KeyEvent(kb.Escape),
		waitFor(`!document.querySelector('[data-cui-widget="site-demo-bottomsheet"]')?.matches(':modal')`),
	)
}

func TestE2E_FeedbackAndLoadingGuides(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	run := func(name string, actions ...chromedp.Action[chromedp.Void]) {
		t.Run(name, func(t *testing.T) {
			ctx := siteBrowserCtx(t)
			all := append([]chromedp.Action[chromedp.Void]{chromedp.EmulateViewport(1280, 900)}, actions...)
			if err := chromedp.Do(ctx, all...); err != nil {
				t.Fatalf("%s e2e: %v", name, err)
			}
		})
	}
	run("banner",
		chromedp.Navigate(base+"/components/banner"), pageReady(),
		waitFor(`document.getElementById('guide-banner-maintenance') !== null && !document.getElementById('guide-banner-maintenance').hidden`),
		chromedp.Click(chromedp.CSS(`#guide-banner-maintenance button`)),
		waitFor(`document.getElementById('guide-banner-maintenance')?.hidden === true || document.getElementById('guide-banner-maintenance') === null`),
	)
	run("notificationbell",
		chromedp.Navigate(base+"/components/notificationbell"), pageReady(),
		waitModule(`!!window.__gofastr?.loadedModules?.['headless-bell']`),
		chromedp.Click(chromedp.ID("guide-bell-set-five")),
		waitFor(`document.getElementById('guide-bell-trigger')?.getAttribute('aria-label')?.includes('5') === true`),
		chromedp.Click(chromedp.ID("guide-bell-mark-read")),
		waitFor(`document.getElementById('guide-bell-trigger')?.getAttribute('aria-label')?.includes('0') === true`),
		chromedp.Click(chromedp.ID("guide-bell-trigger")),
		waitFor(`document.querySelector('[data-cui-widget="guide-bell"]')?.getAttribute('data-open') === 'true' || document.querySelector('[data-cui-widget="guide-bell"]')?.matches(':popover-open, :modal')`),
	)
	run("toast",
		chromedp.Navigate(base+"/components/toast"), pageReady(),
		chromedp.Click(chromedp.ID("guide-toast-info")),
		chromedp.Click(chromedp.ID("guide-toast-warning")),
		waitFor(`document.querySelectorAll('[data-hui-toast]').length >= 2`),
		chromedp.Click(chromedp.ID("guide-toast-server-header")),
		waitFor(`document.body.textContent.includes('Pushed from the server via the X-Gofastr-Toast header.')`),
	)
	run("spinner-and-skeletons",
		chromedp.Navigate(base+"/components/spinner"), pageReady(),
		chromedp.Click(chromedp.ID("guide-spinner-live-rpc")),
		waitFor(`document.getElementById('guide-spinner-live-rpc')?.textContent?.trim() === 'Synced'`),
		chromedp.Navigate(base+"/components/skeleton"), pageReady(),
		chromedp.Click(chromedp.ID("guide-skeleton-tabs-tab-1")),
		waitFor(`document.getElementById('guide-skeleton-tabs-tab-1')?.getAttribute('aria-selected') === 'true' && getComputedStyle(document.getElementById('guide-skeleton-tabs-panel-1')).display !== 'none'`),
	)
	run("consentbanner",
		chromedp.Navigate(base+"/components/consentbanner"), pageReady(),
		chromedp.Click(chromedp.CSS(`#example button[value="reject"]`)),
		waitFor(`performance.getEntriesByType('navigation')[0]?.redirectCount === 1 && location.pathname === '/components/consentbanner'`),
	)
	run("networkretrybanner",
		chromedp.Navigate(base+"/components/networkretrybanner"), pageReady(),
		// The page's first connection hides the banner too.
		waitFor(`window.__gofastr?.sseStatus?.connected && document.getElementById('guide-network-retry')?.hidden === true`),
		chromedp.Click(chromedp.ID("guide-network-show-offline")),
		waitFor(`document.getElementById('guide-network-retry')?.hidden === false`),
		chromedp.Click(chromedp.CSS(`#guide-network-retry a`)),
		waitFor(`document.getElementById('guide-network-retry')?.hidden === true`),
	)
}

func TestE2E_RecordsAndCodeGuides(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	run := func(name string, actions ...chromedp.Action[chromedp.Void]) {
		t.Run(name, func(t *testing.T) {
			ctx := siteBrowserCtx(t)
			all := append([]chromedp.Action[chromedp.Void]{chromedp.EmulateViewport(1280, 900)}, actions...)
			if err := chromedp.Do(ctx, all...); err != nil {
				t.Fatalf("%s e2e: %v", name, err)
			}
		})
	}
	run("recordsummary-aside",
		chromedp.Navigate(base+"/components/recordsummary"), pageReady(),
		waitModule(`!!window.__gofastr?.loadedModules?.headless`),
		waitFor(`(() => { const row = document.querySelector('#guide-record-full .fui-record-summary__aside .fui-detail-list__row'); if (!row) return false; const dt = row.querySelector('dt')?.getBoundingClientRect(); const dd = row.querySelector('dd')?.getBoundingClientRect(); return !!dt && !!dd && dt.width > 0 && dd.width > 0 && dt.right <= dd.left; })()`),
		chromedp.Click(chromedp.ID("guide-record-ack")),
		waitFor(`document.getElementById('guide-record-ack')?.getAttribute('aria-pressed') === 'true' && document.getElementById('guide-record-ack')?.getAttribute('data-state') === 'committed'`),
	)
	run("tag-dismiss",
		chromedp.Navigate(base+"/components/tag"), pageReady(),
		waitFor(`document.getElementById('guide-tag-dismiss-beta') !== null`),
		chromedp.Click(chromedp.CSS(`#guide-tag-dismiss-beta a[aria-label="Remove beta tag"]`)),
		waitFor(`document.getElementById('guide-tag-dismiss-beta') === null`),
	)
	run("shortid-and-terminal-copy",
		chromedp.Navigate(base+"/components/shortid"), pageReady(),
		waitFor(`document.getElementById('guide-shortid-uuid')?.textContent?.includes('9f8b2d41-6c3e-4a7b-91d2-5e8a1c3f7b04') === true`),
		chromedp.Navigate(base+"/components/terminalblock"), pageReady(),
		waitFor(`document.getElementById('guide-terminal-cmd')?.textContent?.trim() === 'go test ./framework/ui/...' && document.getElementById('guide-terminal-copy')?.closest('[data-hui-copy-target]')?.getAttribute('data-hui-copy-target') === 'guide-terminal-cmd'`),
	)
	run("codetabs-and-jsonviewer",
		chromedp.Navigate(base+"/components/codetabs"), pageReady(),
		chromedp.Click(chromedp.ID("guide-codetabs-sdk-tab-1")),
		waitFor(`document.getElementById('guide-codetabs-sdk-tab-1')?.getAttribute('aria-selected') === 'true'`),
		chromedp.Navigate(base+"/components/jsonviewer"), pageReady(),
		waitFor(`document.querySelectorAll('#guide-json-nested details[open]').length >= 2`),
		chromedp.Click(chromedp.CSS(`#guide-json-nested details:not([open]) > summary`)),
		waitFor(`document.querySelector('#guide-json-nested details:not([open])') === null`),
	)
}

func TestE2E_MetricsAndMediaGuides(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	run := func(name string, actions ...chromedp.Action[chromedp.Void]) {
		t.Run(name, func(t *testing.T) {
			ctx := siteBrowserCtx(t)
			all := append([]chromedp.Action[chromedp.Void]{chromedp.EmulateViewport(1280, 900)}, actions...)
			if err := chromedp.Do(ctx, all...); err != nil {
				t.Fatalf("%s e2e: %v", name, err)
			}
		})
	}
	run("icon-catalog",
		chromedp.Navigate(base+"/components/icon?q=bell"), pageReady(),
		waitFor(`document.querySelector('[data-icon-name="bell"]') !== null && document.querySelectorAll('[data-icon-name]').length < 20`),
	)
	run("gallery-and-lightbox",
		chromedp.Navigate(base+"/components/gallery"), pageReady(),
		chromedp.Click(chromedp.CSS(`#guide-gallery-grid a[data-cui-open="guide-lightbox"]`)),
		waitFor(`document.querySelector('[data-cui-widget="guide-lightbox"]')?.matches(':modal')`),
		chromedp.KeyEvent(kb.ArrowRight),
		waitFor(`document.querySelector('[data-cui-widget="guide-lightbox"] img')?.getAttribute('src')?.includes('icon-512.png') === true`),
		chromedp.KeyEvent(kb.ArrowLeft),
		waitFor(`document.querySelector('[data-cui-widget="guide-lightbox"] img')?.getAttribute('src')?.includes('flight.svg') === true`),
		chromedp.Focus(chromedp.CSS(`[data-cui-widget="guide-lightbox"] [data-fui-lightbox-viewport]`)),
		chromedptest.PressEnter(),
		waitFor(`document.querySelector('[data-cui-widget="guide-lightbox"] [data-fui-lightbox-zoom-status]')?.textContent?.trim() !== '' || document.querySelector('[data-cui-widget="guide-lightbox"] [data-fui-lightbox-image]')?.getAttribute('data-zoomed') === 'true'`),
		chromedp.KeyEvent(kb.Escape),
		waitFor(`!document.querySelector('[data-cui-widget="guide-lightbox"]')?.matches(':modal') && document.activeElement?.closest?.('#guide-gallery-grid') !== null`),
		chromedp.Navigate(base+"/components/lightbox"), pageReady(),
		chromedp.Click(chromedp.ID("guide-lightbox-open-btn")),
		waitFor(`document.querySelector('[data-cui-widget="guide-lightbox"]')?.matches(':modal') && document.querySelector('[data-cui-widget="guide-lightbox"] img')?.getAttribute('src')?.includes('icon-512.png') === true`),
		chromedp.KeyEvent(kb.Escape),
		waitFor(`!document.querySelector('[data-cui-widget="guide-lightbox"]')?.matches(':modal') && document.activeElement?.id === 'guide-lightbox-open-btn'`),
	)
	run("carousel",
		chromedp.Navigate(base+"/components/carousel"), pageReady(),
		waitModule(`!!window.__gofastr?.loadedModules?.['headless-carousel']`),
		waitFor(`document.querySelector('#guide-carousel-bounded [data-hui-carousel-prev]')?.getAttribute('aria-disabled') === 'true'`),
		chromedp.Click(chromedp.CSS(`#guide-carousel-bounded [data-hui-carousel-next]`)),
		waitFor(`document.querySelector('#guide-carousel-bounded [data-hui-carousel-prev]')?.getAttribute('aria-disabled') !== 'true'`),
		chromedp.Click(chromedp.CSS(`#guide-carousel-loop [data-hui-carousel-pause]`)),
		waitFor(`document.querySelector('#guide-carousel-loop [data-hui-carousel-pause]')?.getAttribute('aria-pressed') === 'true'`),
	)
}

func TestE2E_InteractionRecipeGuides(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	run := func(name string, actions ...chromedp.Action[chromedp.Void]) {
		t.Run(name, func(t *testing.T) {
			ctx := siteBrowserCtx(t)
			all := append([]chromedp.Action[chromedp.Void]{chromedp.EmulateViewport(1280, 900)}, actions...)
			if err := chromedp.Do(ctx, all...); err != nil {
				t.Fatalf("%s e2e: %v", name, err)
			}
		})
	}
	run("rpc-signal-and-open-widget",
		chromedp.Navigate(base+"/components/rpc-signal"), pageReady(),
		chromedp.Click(chromedp.ID("guide-rpc-fanout-btn")),
		waitFor(`document.getElementById('guide-rpc-count-primary')?.textContent?.trim() !== '0' && document.getElementById('guide-rpc-count-primary')?.textContent?.trim() === document.getElementById('guide-rpc-count-mirror')?.textContent?.trim()`),
		chromedp.Navigate(base+"/components/rpc-open-widget"), pageReady(),
		chromedp.Click(chromedp.CSS(`#example button[data-cui-rpc="/__site/interactive/open-drawer"]`)),
		waitFor(`document.querySelector('[data-cui-widget="demo-result-modal"]')?.matches(':modal')`),
		chromedp.KeyEvent(kb.Escape),
		waitFor(`!document.querySelector('[data-cui-widget="demo-result-modal"]')?.matches(':modal')`),
	)
	run("signal-store-and-animate",
		chromedp.Navigate(base+"/components/signal-store"), pageReady(),
		waitFor(`document.getElementById('guide-store-consumer-header')?.textContent?.trim() === 'Northwind'`),
		chromedp.Click(chromedp.ID("guide-store-contoso")),
		waitFor(`document.getElementById('guide-store-consumer-header')?.textContent?.trim() === 'Contoso' && document.getElementById('guide-store-consumer-summary')?.textContent?.trim() === 'Contoso'`),
		chromedp.Click(chromedp.ID("guide-store-reset")),
		waitFor(`document.getElementById('guide-store-consumer-header')?.textContent?.trim() === 'Northwind'`),
		chromedp.Navigate(base+"/components/signal-animate"), pageReady(),
		waitModule(`!!window.__gofastr?.loadedModules?.['animate']`),
		chromedp.Click(chromedp.ID("guide-anim-toggle-btn")),
		waitFor(`document.getElementById('guide-anim-target-a')?.classList?.contains('is-open') === true && document.getElementById('guide-anim-target-b')?.classList?.contains('is-highlighted') === true`),
		chromedp.Click(chromedp.ID("guide-anim-reset-btn")),
		waitFor(`document.getElementById('guide-anim-target-a')?.classList?.contains('is-open') === false`),
	)
	run("scroll-reveal",
		chromedp.Navigate(base+"/components/scroll-reveal"), pageReady(),
		waitModule(`!!window.__gofastr?.loadedModules?.['reveal']`),
		waitFor(`document.getElementById('guide-reveal-fade-up')?.classList?.contains('cui-revealed') === true`),
	)
}

func TestE2E_PagePatternsAndThemesGuides(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	run := func(name string, actions ...chromedp.Action[chromedp.Void]) {
		t.Run(name, func(t *testing.T) {
			ctx := siteBrowserCtx(t)
			all := append([]chromedp.Action[chromedp.Void]{chromedp.EmulateViewport(1280, 900)}, actions...)
			if err := chromedp.Do(ctx, all...); err != nil {
				t.Fatalf("%s e2e: %v", name, err)
			}
		})
	}
	run("themetoggle",
		chromedp.Navigate(base+"/components/themetoggle"), pageReady(),
		chromedp.Click(chromedp.CSS(`#guide-theme-pill [data-hui-theme-option="light"]`)),
		waitFor(`document.documentElement.getAttribute('data-color-scheme') === 'light'`),
		chromedp.Click(chromedp.CSS(`#guide-theme-pill [data-hui-theme-option="dark"]`)),
		waitFor(`document.documentElement.getAttribute('data-color-scheme') === 'dark'`),
		chromedp.Click(chromedp.CSS(`#guide-theme-pill [data-hui-theme-option="auto"]`)),
		waitFor(`localStorage.getItem('gofastr.colorScheme') === null && document.querySelector('#guide-theme-pill [data-hui-theme-option="auto"]')?.getAttribute('aria-checked') === 'true'`),
	)
	run("themepicker",
		chromedp.Navigate(base+"/components/themepicker"), pageReady(),
		chromedp.Click(chromedp.CSS(`#guide-theme-picker [role="radio"]:nth-of-type(2)`)),
		waitFor(`Array.from(document.documentElement.classList).some(c => c.startsWith('cui-theme-'))`),
		chromedp.Click(chromedp.CSS(`#guide-theme-picker [role="radio"]:nth-of-type(1)`)),
		waitFor(`!Array.from(document.documentElement.classList).some(c => c.startsWith('cui-theme-'))`),
	)
}
