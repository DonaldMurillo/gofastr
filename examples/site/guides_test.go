package main

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/examples/site/internal/guidesgen"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

func checkPublishedGuide(t *testing.T, fetchPage func(string) string, slug string) {
	t.Helper()
	guide := componentGuides[slug]
	if !guide.published() {
		t.Fatal("guide not published")
	}
	page := fetchPage("/components/" + slug)
	if strings.Count(page, "<h1") != 1 || !strings.Contains(page, "gofastr new component "+slug) {
		t.Error("expected one page title and component generator command")
	}
	for _, ex := range guide.Examples {
		if len(ex.Source) == 0 || strings.Count(page, `id="`+ex.ID+`"`) != 1 {
			t.Errorf("%s: expected Go source and unique anchor", ex.Title)
		}
	}
	mustContain(t, slug, page, `id="generate"`, `id="reference"`, `id="related"`)
	if len(headlessSpecsFor(slug, guide.Use)) > 0 {
		mustContain(t, slug, page, `id="headless"`, `/docs/ui-headless`)
	}
}

func checkGuideHeadlessLinks(t *testing.T, fetchPage func(string) string) {
	t.Helper()
	for slug, specs := range map[string]string{
		"link": "Button", "copybutton": "CopyButton", "optimisticaction": "OptimisticAction", "toggleaction": "ToggleAction",
		"textfield": "Field Input", "textarea": "Field Textarea", "searchinput": "Field Input", "passwordinput": "Field Password",
		"onetimecode": "Field OneTimeCode", "numberfield": "Field Input", "numberinput": "NumberInput", "inputgroup": "InputGroup",
		"counter": "Counter", "checkbox": "Choice", "checkboxgroup": "Group Choice", "radio": "Group Choice",
		"switch": "Switch", "select": "Field Select", "multiselect": "MultiSelect", "taginput": "TagInput",
		"slider": "Slider", "rangeslider": "RangeSlider", "rating": "Rating", "colorfield": "Field Color",
		"datefield": "Field Input", "datepicker": "DatePicker DatePickerMonth", "datetimefield": "Field Input", "timepicker": "Field Input",
		"form": "Form", "formfield": "Field FieldRow", "formsection": "Fieldset", "validationsummary": "ValidationSummary",
		"conditionalfield": "ConditionalField", "formrepeater": "Repeater", "repeater": "Repeater", "fileupload": "FileUpload",
		"stepwizard": "StepWizard", "progresssteps": "Steps", "container": "Container", "stack": "Stack",
		"cluster": "Cluster Spacer", "grid": "Grid", "resizable": "Resizable", "fullscreen": "Fullscreen",
		"divider": "Divider", "card": "Card", "pageheader": "PageHeader", "panehost": "PaneHost",
		"breadcrumbs": "Breadcrumbs", "tabs": "Tabs", "sidebar": "Sidebar SidebarRegion", "sidebardrawertrigger": "SidebarDrawerTrigger",
		"toc": "TableOfContents", "anchoredrail": "Rail", "steprail": "Rail", "backtotop": "BackToTop",
		"tree": "Tree", "menu": "Menu", "tooltip": "Tooltip", "collapsible": "Disclosure", "disclosure": "Disclosure",
		"banner": "SystemBanner Alert", "callout": "Alert", "notification": "Alert", "notificationbell": "NotificationBell",
		"toast": "Toast ToastStack ToastTemplate", "emptystate": "EmptyState", "spinner": "Spinner", "progress": "Progress",
		"skeleton": "Skeleton", "skeletontimeline": "Skeleton", "skeletonline": "Skeleton", "networkretrybanner": "SystemBanner",
		"detaillist": "DetailList", "timeline": "Timeline", "tag": "Tag", "statusbadge": "Badge",
		"statcard": "StatCard", "animatedcounter": "Counter", "gallery": "Gallery", "lightbox": "LightboxViewer",
		"carousel": "Carousel", "jsonviewer": "JSONTree", "selection": "Selection SelectionItem", "globalsearch": "Combobox ComboboxRows",
		"datatable": "Table", "sortablelist": "SortableList SortableItems",
	} {
		page := fetchPage("/components/" + slug)
		mustContain(t, "/components/"+slug, page, "/docs/ui-headless")
		for _, sp := range strings.Fields(specs) {
			mustContain(t, "/components/"+slug, page, "headless."+sp, `href="`+headlessPath(sp)+`"`)
		}
		if slug == "link" {
			mustContain(t, "/components/link", page, `target="_blank"`, `rel="noopener noreferrer"`, "ui.LinkButton")
		}
	}
}

func TestLiveGuides(t *testing.T) {
	t.Parallel()
	testApp := newTestApp(t)
	fetchPage := func(path string) string { return appBody(t, testApp, path) }
	slugs := strings.Fields("button link copybutton toolbar actionlist shortcuthint kbd optimisticaction toggleaction textfield textarea searchinput passwordinput onetimecode numberfield numberinput inputgroup counter checkbox checkboxgroup radio switch toggle select multiselect taginput segmented slider rangeslider rating colorpicker colorfield datefield datepicker datetimefield timepicker form formfield formsection formframe validationsummary conditionalfield formrepeater repeater fileupload dropzone stepwizard progresssteps container stack cluster grid resizable center box divider aspectratio sticky card pageheader listdetail workbench panehost fullscreen breadcrumbs tabs tabnav segmentedlinks sidebar sidebardrawertrigger sidebarbrand section-menu toc anchoredrail steprail backtotop skiplink tree languagemenu menu dropdown tooltip popover collapsible disclosure modal confirmaction drawer drawerbar bottomsheet banner consentbanner callout notification notificationbell toast emptystate spinner progress skeleton skeletontimeline skeletonline pollingindicator networkretrybanner recordsummary detaillist factbox entrylist timeline commentthread changelist shortid tag statusbadge statuspill rating-display statcard statstrip metricband animatedcounter gauge barchart linechart piechart scatterchart heatmap sparkline waterfall icon image pipelineimage thumbnail avatar avatargroup gallery lightbox carousel codeblock codetabs diffviewer jsonviewer markdown terminalblock hero herosplit pricingcard authcard themetoggle themepicker rpc-signal rpc-open-widget rpc-form-signal rpc-navigate optimisticinlineedit optimisticcreate optimisticdelete optimisticslow signal-store signal-animate scroll-reveal combobox globalsearch commandpalette searchresults filtertoolbar filterchipbar filterrows pagination selection columnpicker sortablelist")
	for _, slug := range slugs {
		t.Run(slug, func(t *testing.T) { checkPublishedGuide(t, fetchPage, slug) })
	}
	for _, entry := range componentCatalog {
		if entry.Slug != "datatable" && !componentGuides[entry.Slug].published() {
			t.Errorf("catalog entry %q not published in componentGuides", entry.Slug)
		}
	}
	checkGuideHeadlessLinks(t, fetchPage)
}

func guideDesk(t *testing.T, path string, actions ...chromedp.Action[chromedp.Void]) {
	t.Helper()
	skipShort(t)
	e2eRunVP(t, siteE2EServer(t), 1280, 900, path, actions...)
}

type guideCase struct {
	name string
	w, h int64
	path string
	do   []chromedp.Action[chromedp.Void]
}

func runGuideCases(t *testing.T, cases ...guideCase) {
	t.Helper()
	skipShort(t)
	base := siteE2EServer(t)
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w, h := c.w, c.h
			if w == 0 {
				w, h = 1280, 900
			}
			e2eRunVP(t, base, w, h, c.path, c.do...)
		})
	}
}

func TestE2E_SearchGuides(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base := siteE2EServer(t)
	mustDo(t, siteBrowserCtx(t),
		chromedp.Navigate(base+"/components/globalsearch"), pageReady(), waitMod("headless-combobox"),
		sendID("component-search", "date pick"),
		waitFor(`!!document.querySelector('#component-search-listbox a[href="/components/searchresults?q=date+pick"]')`),
		chromedp.KeyEvent(kb.ArrowDown),
		waitFor(`document.getElementById(document.activeElement.getAttribute('aria-activedescendant'))?.pathname === '/components/datepicker'`),
		chromedptest.PressEnter(), waitFor(`location.pathname === '/components/datepicker'`),
	)
	mustDo(t, siteBrowserCtx(t),
		chromedp.Navigate(base+"/components/commandpalette"), pageReady(),
		chromedp.KeyEvent("/", chromedp.KeyModifiers(chromedp.ModifierCtrl)),
		waitFor(`document.activeElement.id === 'search-guide-palette-input'`),
		sendID("search-guide-palette-input", "filter"),
		waitFor(`[...document.querySelectorAll('#search-guide-palette-input-listbox [role=option]')].filter(r => r.offsetParent).map(r => r.getAttribute('href')).join() === '/components/filtertoolbar'`),
		chromedp.KeyEvent(kb.Escape), waitFor(`!document.querySelector('#search-guide-palette-input')?.offsetParent`),
	)
	mustDo(t, siteBrowserCtx(t),
		chromedp.Navigate(base+catalogSearchPath), pageReady(),
		sendID("catalog-search", "zzz"),
		waitFor(`document.querySelector('[data-search-page-status]').textContent.includes('No pages match') && !document.querySelector('[data-search-page-list] li')`),
		clickCSS(`#example .fui-search__clear`), waitFor(`document.querySelectorAll('[data-search-page-list] > li').length === 6`),
		clickCSS(`[data-search-page-pager] a[href*="page=2"]`),
		waitFor(`location.search.includes('page=2') && document.querySelectorAll('[data-search-page-list] > li').length === 6`),
	)
}

func TestE2E_CopyButtonGuide(t *testing.T) {
	skipShort(t)
	e2eRunVP(t, siteE2EServer(t), 320, 720, "/components/copybutton", waitMod("headless-copy"),
		waitFor(`document.documentElement.scrollWidth <= innerWidth`),
		evalVoid(`window.__copied = ''; Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText: (t) => { window.__copied = t; return Promise.resolve(); } } });`),
		clickID("guide-copy-cmd-btn"),
		waitFor(`window.__copied === 'go run ./cmd/gofastr dev' && document.querySelector('#guide-copy-cmd-btn').closest('[data-hui-copy]').getAttribute('data-hui-copy-state') === 'done'`),
		evalVoid(`Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText: () => Promise.reject(new Error('denied')) } });`),
		clickID("guide-copy-ghost-btn"),
		waitFor(`document.querySelector('#guide-copy-ghost-btn').closest('[data-hui-copy]').getAttribute('data-hui-copy-state') === 'failed'`),
	)
}

func TestInvalidPriorityOrder(t *testing.T) {
	site := newTestApp(t)
	for _, order := range []string{"", "retry,search", "retry,search,retry", "export,search,unknown"} {
		req := httptest.NewRequest(http.MethodPost, "/__site/sortable/move?list=priorities", strings.NewReader("priorities="+strings.ReplaceAll(order, ",", "&priorities=")))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		site.Router().ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest || rec.Header().Get("Set-Cookie") != "" {
			t.Errorf("%q: %d, headers %v", order, rec.Code, rec.Header())
		}
	}
}

func TestNativePriorityOrder(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/__site/sortable/move?list=priorities", strings.NewReader("priorities=search&priorities=retry&priorities=export"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	newTestApp(t).Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/components/sortablelist" || !strings.Contains(rec.Header().Get("Set-Cookie"), "search,retry,export") {
		t.Fatalf("native save: %d, %v", rec.Code, rec.Header())
	}
}

func TestE2E_SortablePriorities(t *testing.T) {
	skipShort(t)
	base := siteE2EServer(t)
	const order = `[...document.querySelectorAll('#priorities [data-hui-sort-key]')].map(item => item.dataset.huiSortKey).join()`
	e2eRunVP(t, base, 320, 720, "/components/sortablelist", waitMod("headless-sortablelist"),
		focusCSS(`#priorities [data-hui-sort-key="retry"]`), chromedp.KeyEvent(" "), chromedp.KeyEvent(kb.ArrowDown), chromedp.KeyEvent(" "),
		waitFor(order+` === 'export,retry,search'`),
		focusCSS(`#example button[type=reset]`), chromedptest.PressEnter(), waitFor(order+` === 'retry,export,search'`),
		focusCSS(`#priorities [data-hui-sort-key="retry"]`), chromedp.KeyEvent(" "), chromedp.KeyEvent(kb.ArrowDown), chromedp.KeyEvent(" "),
		evalVoid(`window.draft = document.querySelector('#priorities')`),
		focusCSS(`#example button[type=submit]`), chromedptest.PressEnter(), waitFor(`!window.draft.isConnected`),
		focusCSS(`#priorities [data-hui-sort-key="retry"]`), chromedp.KeyEvent(" "), chromedp.KeyEvent(kb.ArrowDown), chromedp.KeyEvent(" "),
		waitFor(order+` === 'export,search,retry'`),
		focusCSS(`#example button[type=reset]`), chromedptest.PressEnter(), waitFor(order+` === 'export,retry,search'`),
		chromedp.Navigate(base+"/components/sortablelist"), pageReady(), waitFor(order+` === 'export,retry,search'`),
	)
}

func TestE2E_ToolbarGuide(t *testing.T) {
	chromedptest.Parallel(t)
	guideDesk(t, "/components/toolbar",
		waitFor(`document.querySelectorAll('#guide-toolbar-editor .fui-toolbar__group').length === 3`),
		waitFor(`document.querySelector('#guide-toolbar-plain .fui-toolbar__group').getAttribute('aria-label') === 'Publish'`),
		waitFor(`getComputedStyle(document.querySelector('#guide-toolbar-editor .fui-toolbar__group'), '::after').display !== 'none'`),
		waitFor(`getComputedStyle(document.querySelector('#guide-toolbar-plain .fui-toolbar__group'), '::after').display === 'none'`),
		clickCSS(`#guide-toolbar-editor button[aria-label="Bold"]`),
		waitFor(`document.querySelector('#guide-toolbar-editor button[aria-label="Bold"]').getAttribute('aria-pressed') === 'true' && document.querySelector('#example strong[data-cui-signal="guide-toolbar-bold"]').textContent.trim() === 'true'`),
		clickCSS(`#guide-toolbar-editor button[aria-label="Italic"]`),
		waitFor(`document.querySelector('#guide-toolbar-editor button[aria-label="Italic"]').getAttribute('aria-pressed') === 'true'`),
		clickCSS(`#guide-toolbar-editor button[aria-label="Bold"]`),
		waitFor(`document.querySelector('#guide-toolbar-editor button[aria-label="Bold"]').getAttribute('aria-pressed') === 'false'`),
		clickCSS(`[data-hui-menu="guide-toolbar-insert"] > summary`), waitFor(`document.querySelector('[data-hui-menu="guide-toolbar-insert"]').open === true`),
		chromedp.KeyEvent(kb.Escape), waitFor(`document.querySelector('[data-hui-menu="guide-toolbar-insert"]').open === false`),
		clickCSS(`[data-hui-menu="guide-toolbar-insert"] > summary`), clickCSS(`[data-hui-menu="guide-toolbar-insert"] [data-cui-rpc]`),
		waitFor(`[...document.querySelectorAll('.ui-toast, [data-cui-comp="ui-toast"], [role="status"]')].some(e => e.textContent.includes('Code block added')) && location.pathname === '/components/toolbar'`),
		clickCSS(`#guide-toolbar-plain [aria-label="Publish"] button.fui-button--primary`),
		waitFor(`document.querySelector('#plain-between strong').textContent.trim() === 'Published'`),
		clickCSS(`[data-hui-menu="guide-toolbar-doc-menu"] > summary`), waitFor(`document.querySelector('[data-hui-menu="guide-toolbar-doc-menu"]').open === true`),
		chromedp.KeyEvent(kb.Escape),
		chromedp.EmulateViewport(390, 844),
		waitFor(`document.querySelector('.cui-phone-sheet__body').offsetHeight === 0`),
		waitFor(`document.querySelector('#guide-toolbar-editor > [data-hui-toolbar-overflow-menu]').hidden === false && document.querySelector('#guide-toolbar-editor > [aria-label="Text style"]') !== null && document.querySelector('#guide-toolbar-editor > [aria-label="Insert"]') !== null && document.querySelector('#guide-toolbar-editor [data-hui-toolbar-overflow-panel] [aria-label="Copy and export"]') !== null && document.querySelector('#guide-toolbar-plain .fui-toolbar__group').getAttribute('aria-label') === 'Publish'`),
		clickCSS(`#guide-toolbar-editor > [data-hui-toolbar-overflow-menu] > summary`), waitFor(`document.querySelector('#guide-toolbar-editor > [data-hui-toolbar-overflow-menu]').open === true`),
		chromedp.KeyEvent(kb.Escape),
		clickCSS(`#guide-toolbar-plain > [data-hui-toolbar-overflow-menu] > summary`), waitFor(`document.querySelector('#guide-toolbar-plain > [data-hui-toolbar-overflow-menu]').open === true`),
		clickCSS(`#guide-toolbar-plain [data-hui-toolbar-overflow-panel] a[href="/docs/"]`), waitFor(`location.pathname === '/docs/'`),
		evalVoid(`history.back()`),
		waitFor(`location.pathname === '/components/toolbar' && document.querySelector('#guide-toolbar-plain > [data-hui-toolbar-overflow-menu]').hidden === false && document.querySelector('#guide-toolbar-plain [data-hui-toolbar-overflow-panel] a[href="/docs/"]') !== null`),
		chromedp.EmulateViewport(1280, 900),
		waitFor(`document.querySelector('#guide-toolbar-editor > [data-hui-toolbar-overflow-menu]').hidden === true && document.querySelector('#guide-toolbar-editor > [aria-label="Copy and export"]') !== null`),
	)
}

func TestE2E_ActionListGuide(t *testing.T) {
	guideDesk(t, "/components/actionlist",
		waitFor(`document.getElementById('guide-actionlist-panel').getAttribute('role') === null && document.querySelectorAll('#guide-actionlist-panel .fui-action-list__sep').length === 1 && document.querySelector('#guide-actionlist-panel .fui-action-list__item--disabled').getAttribute('aria-disabled') === 'true'`),
		clickCSS(`#guide-actionlist-panel .fui-action-list__item--danger`),
		waitFor(`document.querySelector('dialog[open] [data-cui-confirm-part="accept-danger"]') !== null`),
		clickCSS(`dialog[open] [data-cui-confirm-part="accept-danger"]`),
		waitFor(`document.querySelector('[data-cui-toast-stack] [data-hui-toast-title]')?.textContent?.includes('Draft archived')`),
		clickCSS(`#account-panel details summary`),
		waitFor(`document.querySelector('#account-panel details').open === true && document.querySelector('#guide-actionlist-account a[target="_blank"][rel="noopener noreferrer"]') !== null`),
	)
}

func TestE2E_ShortcutHintGuide(t *testing.T) {
	guideDesk(t, "/components/shortcuthint",
		waitFor(`document.getElementById('guide-shortcut-hint')?.getAttribute('data-hui-shortcut-click') === 'Mod+Shift+K' && document.getElementById('guide-shortcut-refresh')?.getAttribute('aria-keyshortcuts') === 'Alt+L'`),
		evalVoid(`document.dispatchEvent(new KeyboardEvent('keydown',{key:'K',code:'KeyK',metaKey:true,shiftKey:true,bubbles:true,cancelable:true}))`),
		waitFor(`document.querySelector('[data-cui-signal="guide-shortcut-hits"]')?.textContent?.trim() === '1'`),
		evalVoid(`document.dispatchEvent(new KeyboardEvent('keydown',{key:'¬',code:'KeyL',altKey:true,bubbles:true,cancelable:true}))`),
		waitFor(`document.querySelector('[data-cui-signal="guide-shortcut-status"]')?.textContent?.trim() === 'Latest loaded'`),
		clickID("guide-shortcut-reset"), waitFor(`document.querySelector('[data-cui-signal="guide-shortcut-status"]')?.textContent?.trim() === 'Idle'`),
		evalVoid(`document.documentElement.setAttribute('data-cui-os','mac')`),
		waitFor(`getComputedStyle(document.querySelector('#guide-shortcut-refresh .fui-shortcut-hint__mod-mac')).display !== 'none' && getComputedStyle(document.querySelector('#guide-shortcut-refresh .fui-shortcut-hint__mod-other')).display === 'none'`),
		evalVoid(`document.documentElement.setAttribute('data-cui-os','other')`),
		waitFor(`getComputedStyle(document.querySelector('#guide-shortcut-refresh .fui-shortcut-hint__mod-other')).display !== 'none' && getComputedStyle(document.querySelector('#guide-shortcut-refresh .fui-shortcut-hint__mod-mac')).display === 'none'`),
	)
}

func TestE2E_KbdGuide(t *testing.T) {
	guideDesk(t, "/components/kbd",
		waitFor(`getComputedStyle(document.querySelector('#guide-kbd-chord kbd')).borderTopStyle === 'solid' && getComputedStyle(document.getElementById('guide-kbd-chord')).borderTopStyle === 'none' && document.querySelector('#reference a[href="https://pkg.go.dev/github.com/DonaldMurillo/gofastr/core-ui/html#Kbd"]') !== null`),
		evalVoid(`document.dispatchEvent(new KeyboardEvent('keydown',{key:'†',code:'KeyT',altKey:true,bubbles:true,cancelable:true}))`),
		waitFor(`document.querySelector('[data-cui-signal="guide-kbd-flag"]')?.textContent?.trim() === 'true'`),
	)
}

func TestE2E_OptimisticActionGuide(t *testing.T) {
	chromedptest.Parallel(t)
	guideDesk(t, "/components/optimisticaction",
		waitFor(`document.getElementById('guide-opt-disabled')?.disabled === true && document.querySelector('#headless a[href="/headless/optimisticaction"]') !== null`),
		clickID("guide-opt-ok"), waitFor(`document.getElementById('guide-opt-ok').getAttribute('data-state') === 'committed'`),
		clickID("guide-opt-slow"), waitFor(`document.getElementById('guide-opt-slow').getAttribute('data-state') === 'committed'`),
		clickID("guide-opt-fail"),
		waitFor(`document.querySelector('#guide-opt-fail [data-hui-action-status]')?.textContent === 'Sync failed and was reverted.' && getComputedStyle(document.querySelector('#guide-opt-fail [data-hui-action-status]')).width === '1px' && document.getElementById('guide-opt-fail').getAttribute('data-state') === 'idle'`),
	)
}

func TestE2E_ToggleActionGuide(t *testing.T) {
	chromedptest.Parallel(t)
	guideDesk(t, "/components/toggleaction",
		waitFor(`document.getElementById('guide-toggle-disabled')?.disabled === true && document.querySelector('#headless a[href="/headless/toggleaction"]') !== null`),
		clickID("guide-toggle-bookmark"), waitFor(`document.getElementById('guide-toggle-bookmark').getAttribute('aria-pressed') === 'true'`),
		clickID("guide-toggle-bookmark"), waitFor(`document.getElementById('guide-toggle-bookmark').getAttribute('aria-pressed') === 'false'`),
		clickID("guide-toggle-digest-weekly"),
		waitFor(`document.getElementById('guide-toggle-digest-weekly').getAttribute('aria-pressed') === 'true' && document.getElementById('guide-toggle-digest-daily').getAttribute('aria-pressed') === 'false'`),
		clickID("guide-toggle-fail"),
		waitFor(`document.querySelector('#guide-toggle-fail [data-hui-action-status]')?.textContent === 'Could not update watch preference.' && getComputedStyle(document.querySelector('#guide-toggle-fail [data-hui-action-status]')).width === '1px' && document.getElementById('guide-toggle-fail').getAttribute('data-state') === 'idle' && document.getElementById('guide-toggle-fail').getAttribute('aria-pressed') === 'false'`),
	)
}

func TestE2E_TextFieldGuide(t *testing.T) {
	guideDesk(t, "/components/textfield",
		waitFor(`document.getElementById('guide-tf-domain')?.getAttribute('aria-invalid') === 'true' && document.getElementById('guide-tf-domain')?.getAttribute('aria-describedby') === 'guide-tf-domain-error guide-tf-domain-hint'`),
		waitFor(`document.getElementById('guide-tf-region')?.disabled === true && getComputedStyle(document.getElementById('guide-tf-region')).cursor === 'not-allowed' && getComputedStyle(document.querySelector('label[for="guide-tf-note"]')).width === '1px'`),
		waitFor(`document.querySelector('#headless a[href="/headless/field"]') !== null && document.querySelector('#headless a[href="/headless/input"]') !== null`),
		waitFor(`(() => { const ok = (id, v) => { const el = document.getElementById(id); el.value = v; return el.checkValidity(); }; return ok('guide-tf-slug', 'acme-ops') && !ok('guide-tf-slug', '12!@# ASDF^*()') && ok('guide-tf-domain', 'app.example.com') && !ok('guide-tf-domain', 'bad domain still bad'); })()`),
		sendID("guide-tf-note", "Deployed v2"), clickCSS(`#guide-tf-quick-form button[type="submit"]`),
		waitFor(`document.querySelector('[data-cui-signal="guide-tf-reply"]')?.textContent?.includes('Deployed v2')`),
	)
}

func TestE2E_TextAreaGuide(t *testing.T) {
	guideDesk(t, "/components/textarea", waitMod("textarea", "headless-controls"),
		evalVoid(`window.__taInitialH = document.getElementById('guide-ta-message').getBoundingClientRect().height`),
		setVal("guide-ta-message", "Line 1\nLine 2\nLine 3\nLine 4\nLine 5\nLine 6\nLine 7"),
		waitFor(`document.getElementById('guide-ta-message').getBoundingClientRect().height > window.__taInitialH`),
		evalVoid(`window.__taGrownH = document.getElementById('guide-ta-message').getBoundingClientRect().height`),
		setVal("guide-ta-message", "Short note"),
		waitFor(`document.getElementById('guide-ta-message').getBoundingClientRect().height < window.__taGrownH`),
		clickCSS(`#guide-ta-form button[type="submit"]`), waitFor(`document.querySelector('[data-cui-signal="guide-ta-result"]')?.textContent?.includes('Short note')`),
		setVal("guide-ta-json", `{"broken": `),
		waitFor(`document.getElementById('guide-ta-json')?.getAttribute('aria-invalid') === 'true' && document.getElementById('guide-ta-json').validationMessage !== ''`),
		setVal("guide-ta-json", `{"event": "invoice.paid"}`),
		waitFor(`document.getElementById('guide-ta-json')?.getAttribute('aria-invalid') === null && document.getElementById('guide-ta-json').validationMessage === ''`),
		waitFor(`(() => { const ta = document.getElementById('guide-ta-scroll'); return ta && ta.scrollHeight > ta.clientHeight && getComputedStyle(ta).resize === 'vertical'; })()`),
		evalVoid(`document.getElementById('guide-ta-scroll').scrollTop = 40`), waitFor(`document.getElementById('guide-ta-scroll').scrollTop > 0`),
		waitFor(`document.getElementById('guide-ta-error')?.getAttribute('aria-invalid') === 'true' && document.getElementById('guide-ta-error')?.getAttribute('aria-describedby') === 'guide-ta-error-error guide-ta-error-hint'`),
		setVal("guide-ta-error", "Primary replica stalled for 4m; failed over cleanly and verified replication."),
		clickCSS(`#guide-ta-states-form button[type="submit"]`),
		waitFor(`document.getElementById('guide-ta-error')?.getAttribute('aria-invalid') === null && (document.getElementById('guide-ta-error-error')?.textContent || '').trim() === ''`),
		setVal("guide-ta-error", "Still short."), clickCSS(`#guide-ta-states-form button[type="submit"]`),
		waitFor(`document.getElementById('guide-ta-error')?.getAttribute('aria-invalid') === 'true' && document.getElementById('guide-ta-error-error')?.textContent?.includes('at least 20 characters')`),
		waitFor(`document.getElementById('guide-ta-disabled')?.disabled === true && getComputedStyle(document.getElementById('guide-ta-disabled')).cursor === 'not-allowed' && getComputedStyle(document.getElementById('guide-ta-disabled')).resize === 'none'`),
		waitFor(`document.querySelector('#headless a[href="/headless/field"]') !== null && document.querySelector('#headless a[href="/headless/textarea"]') !== null`),
	)
}

func TestE2E_SearchInputGuide(t *testing.T) {
	guideDesk(t, "/components/searchinput", waitMod("searchinput"),
		waitFor(`document.getElementById('guide-search-standalone')?.value === 'button' && !document.querySelector('label[for="guide-search-standalone"] .fui-search__clear')?.hasAttribute('hidden')`),
		clickCSS(`label[for="guide-search-standalone"] .fui-search__clear`),
		waitFor(`document.getElementById('guide-search-standalone')?.value === '' && document.activeElement?.id === 'guide-search-standalone' && document.querySelector('label[for="guide-search-standalone"] .fui-search__clear')?.hasAttribute('hidden')`),
		sendID("guide-search-standalone", "modal"), waitFor(`document.getElementById('guide-search-standalone')?.value === 'modal'`),
		chromedp.KeyEvent(kb.Escape), waitFor(`document.getElementById('guide-search-standalone')?.value === '' && location.search === ''`),
		waitFor(`document.getElementById('guide-search-get')?.closest('search') !== null`),
		clickID("guide-search-get"), sendID("guide-search-get", "text"), chromedptest.PressEnter(),
		waitFor(`new URLSearchParams(location.search).get('q') === 'text' && document.getElementById('guide-search-get')?.value === 'text' && document.getElementById('guide-search-summary')?.textContent?.includes('2 matches') && !document.querySelector('label[for="guide-search-get"] .fui-search__clear')?.hasAttribute('hidden')`),
		clickCSS(`label[for="guide-search-get"] .fui-search__clear`),
		waitFor(`(new URLSearchParams(location.search).get('q') || '') === '' && document.getElementById('guide-search-summary')?.textContent?.includes('Showing all 6') && document.querySelector('#headless a[href="/headless/field"]') !== null && document.querySelector('#headless a[href="/headless/input"]') !== null`),
	)
}

func TestE2E_PasswordInputGuide(t *testing.T) {
	guideDesk(t, "/components/passwordinput", waitMod("headless"),
		waitFor(`document.getElementById('guide-pw-current')?.getAttribute('autocomplete') === 'current-password' && document.getElementById('guide-pw-current')?.getAttribute('spellcheck') === 'false' && document.getElementById('guide-pw-new')?.getAttribute('autocomplete') === 'new-password'`),
		sendID("guide-pw-current", "hunter2secret"), clickCSS(`#guide-pw-form [data-hui-reveal]`),
		waitFor(`document.getElementById('guide-pw-current')?.type === 'text' && document.querySelector('#guide-pw-form [data-hui-reveal]')?.textContent === 'Hide' && document.querySelector('#guide-pw-form [data-hui-reveal]')?.getAttribute('aria-label') === 'Hide password' && document.activeElement?.id === 'guide-pw-current'`),
		clickCSS(`#guide-pw-form [data-hui-reveal]`),
		waitFor(`document.getElementById('guide-pw-current')?.type === 'password' && document.querySelector('#guide-pw-form [data-hui-reveal]')?.textContent === 'Show' && document.querySelector('#guide-pw-form [data-hui-reveal]')?.getAttribute('aria-label') === 'Show password'`),
		waitFor(`document.getElementById('guide-pw-vault')?.getAttribute('aria-invalid') === 'true'`),
		sendID("guide-pw-vault", "correct-horse-battery"), clickCSS(`#guide-pw-states-form button[type="submit"]`),
		waitFor(`document.getElementById('guide-pw-vault')?.getAttribute('aria-invalid') === null && (document.getElementById('guide-pw-vault-error')?.textContent || '').trim() === ''`),
		setVal("guide-pw-vault", "short"), clickCSS(`#guide-pw-states-form button[type="submit"]`),
		waitFor(`document.getElementById('guide-pw-vault')?.getAttribute('aria-invalid') === 'true' && document.getElementById('guide-pw-vault-error')?.textContent?.includes('at least 12 characters')`),
		waitFor(`document.getElementById('guide-pw-disabled')?.disabled === true && document.getElementById('guide-pw-disabled')?.closest('[data-hui-affix]')?.querySelector('[data-hui-reveal]')?.disabled === true && document.querySelector('#headless a[href="/headless/field"]') !== null && document.querySelector('#headless a[href="/headless/password"]') !== null`),
	)
}

func TestE2E_OneTimeCodeGuide(t *testing.T) {
	guideDesk(t, "/components/onetimecode",
		waitFor(`(() => { const el = document.getElementById('guide-otp-code'); const root = el && el.closest('[data-hui-otp]'); return root && root.hasAttribute('data-hui-otp-ready') && root.querySelectorAll('[data-hui-otp-cell]').length === 6 && el.type === 'text' && el.getAttribute('autocomplete') === 'one-time-code' && el.getAttribute('inputmode') === 'numeric' && el.getAttribute('pattern') === '[0-9]{6}'; })()`),
		clickCSS(`#guide-otp-form [data-hui-otp-cell="0"]`), sendCSS(`#guide-otp-form [data-hui-otp-cell="0"]`, "0a42819"),
		waitFor(`document.getElementById('guide-otp-code').value === '042819' && document.getElementById('guide-otp-code').checkValidity() === true`),
		evalVoid(`(() => { const cell = document.querySelector('#guide-otp-form [data-hui-otp-cell="3"]'); cell.focus(); const dt = new DataTransfer(); dt.setData('text/plain', '042-819'); cell.dispatchEvent(new ClipboardEvent('paste', { bubbles: true, cancelable: true, clipboardData: dt })); })()`),
		waitFor(`document.getElementById('guide-otp-code').value === '042819'`),
		clickCSS(`#guide-otp-form button[type="submit"]`), waitFor(`document.querySelector('[data-cui-signal="guide-otp-result"]')?.textContent?.includes('042819')`),
		waitFor(`document.getElementById('guide-otp-grouped')?.closest('[data-hui-otp]')?.querySelectorAll('.fui-otp__sep').length === 1 && document.getElementById('guide-otp-eight')?.getAttribute('pattern') === '[0-9]{8}' && document.getElementById('guide-otp-eight')?.closest('[data-hui-otp]')?.querySelectorAll('[data-hui-otp-cell]').length === 8 && document.getElementById('guide-otp-disabled')?.disabled === true && [...document.getElementById('guide-otp-disabled').closest('[data-hui-otp]').querySelectorAll('[data-hui-otp-cell]')].every(c => c.disabled) && document.querySelector('#headless a[href="/headless/field"]') !== null && document.querySelector('#headless a[href="/headless/onetimecode"]') !== null`),
	)
}

func TestE2E_NumberFieldGuide(t *testing.T) {
	guideDesk(t, "/components/numberfield",
		waitFor(`(() => { const el = document.getElementById('guide-nf-discount'); return el && el.type === 'number' && el.min === '0' && el.max === '100' && el.step === '0.5'; })()`),
		setVal("guide-nf-discount", "150"), waitFor(`document.getElementById('guide-nf-discount').checkValidity() === false`),
		setVal("guide-nf-discount", "12.3"), waitFor(`document.getElementById('guide-nf-discount').checkValidity() === false`),
		setVal("guide-nf-discount", "25.5"), waitFor(`document.getElementById('guide-nf-discount').checkValidity() === true`),
		waitFor(`document.getElementById('guide-nf-seats')?.getAttribute('aria-invalid') === 'true'`),
		setVal("guide-nf-seats", "25"), clickCSS(`#guide-nf-seats-form button[type="submit"]`),
		waitFor(`document.getElementById('guide-nf-seats')?.getAttribute('aria-invalid') === null && (document.getElementById('guide-nf-seats-error')?.textContent || '').trim() === ''`),
		setVal("guide-nf-seats", "99"), clickCSS(`#guide-nf-seats-form button[type="submit"]`),
		waitFor(`document.getElementById('guide-nf-seats')?.getAttribute('aria-invalid') === 'true' && document.getElementById('guide-nf-seats-error')?.textContent?.includes('at most 50')`),
		waitFor(`document.getElementById('guide-nf-included')?.disabled === true && document.querySelector('#headless a[href="/headless/field"]') !== null && document.querySelector('#headless a[href="/headless/input"]') !== null`),
	)
}

func TestE2E_NumberInputGuide(t *testing.T) {
	guideDesk(t, "/components/numberinput", waitMod("headless-controls"),
		clickCSS(`[data-hui-number-input-for="guide-ni-retries"][data-hui-number-input-decrement]`), waitFor(`document.getElementById('guide-ni-retries')?.value === '1'`),
		clickCSS(`[data-hui-number-input-for="guide-ni-retries"][data-hui-number-input-increment]`), waitFor(`document.getElementById('guide-ni-retries')?.value === '2'`),
		clickCSS(`[data-hui-number-input-for="guide-ni-timeout"][data-hui-number-input-increment]`), waitFor(`document.getElementById('guide-ni-timeout')?.value === '15'`),
		clickCSS(`[data-hui-number-input-for="guide-ni-timeout"][data-hui-number-input-decrement]`), waitFor(`document.getElementById('guide-ni-timeout')?.value === '10'`),
		waitFor(`document.getElementById('guide-ni-error')?.getAttribute('aria-invalid') === 'true' && document.getElementById('guide-ni-disabled')?.disabled === true && document.querySelector('[data-hui-number-input-for="guide-ni-disabled"][data-hui-number-input-increment]')?.disabled === true && document.querySelector('#headless a[href="/headless/numberinput"]') !== null`),
	)
}

func TestE2E_InputGroupGuide(t *testing.T) {
	guideDesk(t, "/components/inputgroup",
		waitFor(`[...document.querySelectorAll('#guide-ig-amount-form .fui-input-group__prepend, #guide-ig-amount-form .fui-input-group__append')].every(el => el.getAttribute('aria-hidden') === 'true')`),
		clickCSS(`#guide-ig-amount-form button[type="submit"]`),
		waitFor(`(() => { const s = document.querySelector('[data-cui-signal="guide-ig-amount-result"]')?.textContent || ''; return s.includes('250.00') && !s.includes('$') && !s.includes('USD'); })()`),
		clickCSS(`#guide-ig-domain-form button[type="submit"]`),
		waitFor(`(() => { const s = document.querySelector('[data-cui-signal="guide-ig-domain-result"]')?.textContent || ''; return s.includes('acme') && !s.includes('https://'); })()`),
		waitFor(`document.getElementById('guide-ig-disabled')?.disabled === true && getComputedStyle(document.getElementById('guide-ig-disabled')).cursor === 'not-allowed' && document.querySelector('#headless a[href="/headless/inputgroup"]') !== null`),
	)
}

func TestE2E_CounterGuide(t *testing.T) {
	guideDesk(t, "/components/counter",
		waitFor(`document.querySelector('#example [role="group"]')?.getAttribute('aria-label') === 'Local clicks'`),
		clickCSS(`#example .fui-counter__inc`),
		waitFor(`document.querySelector('#example .fui-counter__value')?.textContent?.trim() === '1' && document.querySelector('#example strong[data-cui-signal="guide-counter-local"]')?.textContent?.trim() === '1'`),
		clickCSS(`#example .fui-counter__dec`),
		waitFor(`document.querySelector('#example .fui-counter__value')?.textContent?.trim() === '0' && document.querySelector('#example strong[data-cui-signal="guide-counter-local"]')?.textContent?.trim() === '0'`),
		waitFor(`document.querySelector('#seeded-store [role="group"]')?.getAttribute('aria-label') === 'Seat count' && document.querySelector('#seeded-store .fui-counter__value')?.textContent?.trim() === '4' && document.querySelector('#seeded-store strong[data-cui-signal="guidecounter.seats"]')?.textContent?.trim() === '4'`),
		clickCSS(`#seeded-store .fui-counter__inc`),
		waitFor(`document.querySelector('#seeded-store .fui-counter__value')?.textContent?.trim() === '6' && document.querySelector('#seeded-store strong[data-cui-signal="guidecounter.seats"]')?.textContent?.trim() === '6'`),
		clickCSS(`#seeded-store .fui-counter__dec`),
		waitFor(`document.querySelector('#seeded-store .fui-counter__value')?.textContent?.trim() === '4' && document.querySelector('#seeded-store strong[data-cui-signal="guidecounter.seats"]')?.textContent?.trim() === '4' && document.querySelector('#headless a[href="/headless/counter"]') !== null`),
	)
}

func TestE2E_CheckboxAndRadioGuides(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base := siteE2EServer(t)
	e2eRunVP(t, base, 1280, 900, "/components/checkbox",
		clickID("guide-digest"), clickCSS(`#guide-checkbox-form button[type="submit"]`),
		waitFor(`document.querySelector('[data-guide-checkbox-payload]')?.textContent?.includes('guide-digest=[false]') && document.querySelector('[data-guide-checkbox-payload]')?.textContent?.includes('guide-marketing=(omitted)') && document.getElementById('guide-terms')?.getAttribute('aria-invalid') === 'true'`),
		clickID("guide-terms"), clickCSS(`#guide-checkbox-terms-form button[type="submit"]`),
		waitFor(`document.getElementById('guide-terms')?.getAttribute('aria-invalid') === null && (document.getElementById('guide-terms-error')?.textContent || '').trim() === ''`),
		clickID("guide-terms"), clickCSS(`#guide-checkbox-terms-form button[type="submit"]`),
		waitFor(`document.getElementById('guide-terms')?.getAttribute('aria-invalid') === 'true' && (document.getElementById('guide-terms-error')?.textContent || '').trim().length > 0 && document.getElementById('guide-audit')?.disabled === true && document.querySelector('#headless a[href="/headless/choice"]') !== null`),
		chromedp.Navigate(base+"/components/checkboxgroup"), pageReady(),
		clickID("guide-channels-2"), clickCSS(`#guide-channels-form button[type="submit"]`),
		waitFor(`document.querySelector('[data-guide-channels-payload]')?.textContent?.includes('email, slack, webhook') && document.getElementById('guide-regions-error')?.textContent?.includes('Select at least one region')`),
		clickID("guide-regions-0"), clickCSS(`#guide-regions-form button[type="submit"]`),
		waitFor(`document.getElementById('guide-regions-error') === null && document.querySelector('[data-guide-regions-status]')?.textContent?.includes('us-east') && document.querySelector('#headless a[href="/headless/group"]') !== null && document.querySelector('#headless a[href="/headless/choice"]') !== null`),
		chromedp.Navigate(base+"/components/radio"), pageReady(),
		focusID("guide-plan-0"), chromedp.KeyEvent(kb.ArrowDown), waitFor(`document.getElementById('guide-plan-1')?.checked === true`),
		clickCSS(`#guide-plan-form button[type="submit"]`),
		waitFor(`document.querySelector('[data-guide-radio-payload]')?.textContent?.includes('annual') && document.getElementById('guide-deploy-canary')?.getAttribute('aria-invalid') === 'true' && document.querySelector('#headless a[href="/headless/group"]') !== null`),
	)
}

func TestE2E_SwitchAndToggleGuides(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base := siteE2EServer(t)
	e2eRunVP(t, base, 1280, 900, "/components/switch",
		clickID("guide-maintenance"), clickCSS(`#guide-switch-form button[type="submit"]`),
		waitFor(`document.querySelector('[data-guide-switch-payload]')?.textContent?.includes('guide-auto-deploy=true, guide-maintenance=true') && document.getElementById('guide-enforce-mfa')?.getAttribute('aria-invalid') === 'true'`),
		clickID("guide-enforce-mfa"), clickCSS(`#guide-switch-mfa-form button[type="submit"]`),
		waitFor(`document.getElementById('guide-enforce-mfa')?.getAttribute('aria-invalid') === null && (document.getElementById('guide-enforce-mfa-error')?.textContent || '').trim() === ''`),
		clickID("guide-enforce-mfa"), clickCSS(`#guide-switch-mfa-form button[type="submit"]`),
		waitFor(`document.getElementById('guide-enforce-mfa')?.getAttribute('aria-invalid') === 'true' && (document.getElementById('guide-enforce-mfa-error')?.textContent || '').trim().length > 0 && document.getElementById('guide-sso')?.disabled === true && document.querySelector('#headless a[href="/headless/switch"]') !== null`),
		chromedp.Navigate(base+"/components/toggle"), pageReady(),
		waitFor(`document.querySelector('[data-guide-toggle-panel]')?.hidden === false`),
		clickCSS(`#example button[role="switch"]`),
		waitFor(`document.querySelector('#example button[role="switch"]')?.getAttribute('aria-checked') === 'true' && document.querySelector('[data-guide-toggle-panel]')?.hidden === true && document.querySelector('#slice button[role="switch"]')?.getAttribute('aria-checked') === 'true' && document.querySelector('#slice strong[data-cui-signal="guide.compact"]')?.textContent?.trim() === 'true'`),
		clickCSS(`#slice button[role="switch"]`),
		waitFor(`document.querySelector('#slice button[role="switch"]')?.getAttribute('aria-checked') === 'false' && document.querySelector('#slice strong[data-cui-signal="guide.compact"]')?.textContent?.trim() === 'false'`),
		clickCSS(`#slice button[role="switch"]`), waitFor(`document.querySelector('#slice button[role="switch"]')?.getAttribute('aria-checked') === 'true'`),
		chromedp.Navigate(base+"/search?q=SignalToggle"), pageReady(), waitFor(`document.querySelector('a[href="/components/toggle"]') !== null`),
	)
}

func TestE2E_SelectMultiSelectTagInputGuides(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base := siteE2EServer(t)
	e2eRunVP(t, base, 1280, 900, "/components/select",
		waitFor(`document.getElementById('guide-role')?.checkValidity() === false`),
		setID("guide-role", "editor"), waitFor(`document.getElementById('guide-role')?.checkValidity() === true`),
		clickCSS(`#guide-role-form button[type="reset"]`), waitFor(`document.getElementById('guide-role')?.value === ''`),
		setID("guide-role", "viewer"), clickCSS(`#guide-role-form button[type="submit"]`),
		waitFor(`document.querySelector('[data-guide-select-payload]')?.textContent?.includes('viewer')`),
		clickCSS(`#guide-role-form a[href="/components/select"]`),
		waitFor(`document.getElementById('guide-role')?.value === '' && document.querySelector('[data-guide-select-payload]')?.textContent?.includes('Not submitted')`),
		setID("guide-role", "editor"), clickCSS(`#guide-role-form button[type="submit"]`),
		waitFor(`document.querySelector('[data-guide-select-payload]')?.textContent?.includes('editor') && document.getElementById('guide-region')?.getAttribute('aria-invalid') === 'true'`),
		setID("guide-region", "eu"), clickCSS(`#guide-select-states-form button[type="submit"]`),
		waitFor(`document.getElementById('guide-region')?.getAttribute('aria-invalid') === null && (document.getElementById('guide-region-error')?.textContent || '').trim() === '' && document.getElementById('guide-env')?.disabled === true && document.querySelector('#headless a[href="/headless/select"]') !== null`),
		chromedp.Navigate(base+"/components/multiselect"), pageReady(), waitMod("headless-multiselect"),
		waitFor(`document.querySelectorAll('#guide-regions [data-hui-multiselect-chip]').length === 1`),
		clickID("guide-regions-opt-1"), waitFor(`document.querySelectorAll('#guide-regions [data-hui-multiselect-chip]').length === 2`),
		clickCSS(`#guide-regions [data-hui-multiselect-chip]:first-child [data-hui-multiselect-remove]`),
		waitFor(`document.querySelectorAll('#guide-regions [data-hui-multiselect-chip]').length === 1 && document.getElementById('guide-regions-opt-0')?.checked === false`),
		clickCSS(`#guide-regions-form button[type="submit"]`),
		waitFor(`document.querySelector('[data-guide-ms-payload]')?.textContent?.includes('eu-central-1') && !document.querySelector('[data-guide-ms-payload]')?.textContent?.includes('us-east-1') && document.querySelector('#headless a[href="/headless/multiselect"]') !== null`),
		chromedp.Navigate(base+"/components/taginput"), pageReady(), waitMod("headless-collections"),
		sendID("guide-keywords-field", "htmx\r"), waitFor(`document.querySelectorAll('#guide-keywords [data-hui-tag-input-remove]').length === 3`),
		sendID("guide-keywords-field", "go"), clickCSS(`#guide-keywords [data-hui-tag-input-add]`),
		waitFor(`document.getElementById('guide-keywords-field')?.value === '' && document.querySelectorAll('#guide-keywords [data-hui-tag-input-remove]').length === 3`),
		clickCSS(`#guide-keywords-form button[type="submit"]`),
		waitFor(`document.querySelector('[data-guide-tags-payload]')?.textContent?.includes('ssr, go, htmx') && document.querySelector('#guide-locked-tags [data-hui-tag-input-remove] > button')?.disabled === true`),
		clickCSS(`#guide-locked-tags [data-hui-tag-input-remove]:first-child`),
		waitFor(`document.querySelectorAll('#guide-locked-tags [data-hui-tag-input-remove]').length === 2 && document.querySelector('#headless a[href="/headless/taginput"]') !== null`),
	)
}

func TestE2E_RemainingChoiceAndSliderGuides(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base := siteE2EServer(t)
	e2eRunVP(t, base, 1280, 900, "/components/segmented",
		clickCSS(`label[for="guide-density--0"]`), clickCSS(`#guide-density-form button[type="submit"]`),
		waitFor(`document.querySelector('[data-guide-segmented-payload]')?.textContent?.includes('compact') && document.getElementById('guide-density--2')?.disabled === true`),
		clickCSS(`label[for="guide-billing--1"]`), waitFor(`document.getElementById('guide-billing--1').checked === true`),
		chromedp.Navigate(base+"/components/slider"), pageReady(), waitMod("headless-controls"),
		focusID("guide-concurrency"), chromedp.KeyEvent(kb.ArrowRight),
		waitFor(`document.querySelector('#guide-slider-form output')?.textContent?.trim() === '10'`),
		clickCSS(`#guide-slider-form button[type="submit"]`),
		waitFor(`document.querySelector('[data-guide-slider-payload]')?.textContent?.includes('10') && document.querySelector('#headless a[href="/headless/slider"]') !== null`),
		chromedp.Navigate(base+"/components/rangeslider"), pageReady(), waitMod("headless-controls"),
		setVal("guide-latency-min", "120"),
		waitFor(`document.getElementById('guide-latency-min')?.value === '100' && document.querySelector('#guide-range-form output')?.textContent?.includes('100')`),
		clickCSS(`#guide-range-form button[type="submit"]`),
		waitFor(`document.querySelector('[data-guide-range-payload]')?.textContent?.includes('guide-latency-min=100, guide-latency-max=100') && document.querySelector('#headless a[href="/headless/rangeslider"]') !== null`),
		chromedp.Navigate(base+"/components/rating"), pageReady(),
		clickCSS(`label[for="guide-score-5"]`), clickCSS(`#guide-rating-form button[type="submit"]`),
		waitFor(`document.querySelector('[data-guide-rating-payload]')?.textContent?.includes('5 / 5') && document.querySelector('#headless a[href="/headless/rating"]') !== null`),
		chromedp.Navigate(base+"/components/colorpicker"), pageReady(),
		setVal("guide-brand-hex", "#10b981"), clickCSS(`#guide-color-form button[type="submit"]`),
		waitFor(`document.querySelector('[data-guide-colorpicker-payload]')?.textContent?.includes('#10b981') && document.getElementById('guide-locked-hex')?.disabled === true`),
		chromedp.Navigate(base+"/components/colorfield"), pageReady(), waitMod("headless"),
		setVal("guide-primary-color-picker", "#10b981"),
		waitFor(`document.getElementById('guide-primary-color')?.value.toUpperCase() === '#10B981'`),
		clickCSS(`#guide-colorfield-form button[type="submit"]`),
		waitFor(`document.querySelector('[data-guide-colorfield-payload]')?.textContent?.toUpperCase().includes('#10B981') && document.getElementById('guide-bad-color')?.closest('[data-hui-color]')?.hasAttribute('data-invalid') === true && document.getElementById('guide-disabled-color')?.disabled === true && document.getElementById('guide-disabled-color-picker')?.disabled === true && document.querySelector('#headless a[href="/headless/color"]') !== null`),
	)
}

func TestE2E_DateAndTimeGuides(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base := siteE2EServer(t)
	e2eRunVP(t, base, 1280, 900, "/components/datefield",
		setVal("guide-release-date", "2026-09-22"), clickCSS(`#guide-datefield-form button[type="submit"]`),
		waitFor(`document.querySelector('[data-guide-datefield-payload]')?.textContent?.includes('2026-09-22')`),
		setVal("guide-expiry-date", "2026-01-15"), clickCSS(`#guide-datefield-renewal-form button[type="submit"]`),
		waitFor(`document.querySelector('[data-guide-datefield-renewal]')?.textContent?.includes('2026-01-15') && !document.querySelector('#guide-datefield-renewal-form .fui-field__error')`),
		chromedp.Navigate(base+"/components/datepicker"), pageReady(), waitMod("headless-datepicker"),
		clickCSS(`#guide-appointment-form button[data-hui-date="2026-12-18"]`), waitFor(`document.getElementById('guide-appointment')?.value === '2026-12-18'`),
		clickCSS(`#guide-appointment-form button[type="submit"]`), waitFor(`document.querySelector('[data-guide-dp-single-payload]')?.textContent?.includes('2026-12-18')`),
		clickCSS(`#guide-stay-form a[data-hui-datepicker-nav="next-month"]`),
		waitFor(`document.querySelector('#guide-stay-form .fui-datepicker__caption')?.textContent?.includes('December') && document.querySelector('#headless a[href="/headless/datepicker"]') !== null`),
		chromedp.Navigate(base+"/components/datetimefield"), pageReady(),
		clickCSS(`#guide-schedule-form button[type="submit"]`), waitFor(`document.querySelector('[data-guide-datetime-payload]')?.textContent?.includes('2026-10-15T18:30:00Z')`),
		setVal("guide-window-end", "2026-10-15T03:00:15"), clickCSS(`#guide-datetime-cutoff-form button[type="submit"]`),
		waitFor(`document.querySelector('[data-guide-datetime-cutoff]')?.textContent?.includes('2026-10-15T03:00:15')`),
		chromedp.Navigate(base+"/components/timepicker"), pageReady(),
		setVal("guide-standup", "14:45"), clickCSS(`#guide-time-form button[type="submit"]`),
		waitFor(`document.querySelector('[data-guide-time-payload]')?.textContent?.includes('14:45')`),
		setVal("guide-cutoff", "16:30"), clickCSS(`#guide-time-cutoff-form button[type="submit"]`),
		waitFor(`document.querySelector('[data-guide-time-cutoff]')?.textContent?.includes('16:30') && document.getElementById('guide-quiet-start')?.disabled === true && getComputedStyle(document.getElementById('guide-quiet-start')).cursor === 'not-allowed'`),
	)
}

func TestE2E_FormValidationAndStructureGuides(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base := siteE2EServer(t)
	e2eRunVP(t, base, 1280, 900, "/components/form",
		waitFor(`document.querySelector('#guide-form-errors-errors a[href="#guide-form-slug"]') !== null`),
		evalVoid(`document.getElementById('guide-form-slug').value = 'meridian-web'; document.getElementById('guide-form-seats').value = '5';`),
		clickCSS(`#guide-form-errors button[type="submit"]`),
		waitFor(`document.getElementById('guide-form-errors-errors') === null && document.querySelector('#example')?.textContent?.includes('Project saved')`),
		clickCSS(`#guide-form-rpc button[type="submit"]`),
		waitFor(`document.getElementById('guide-rpc-slug')?.getAttribute('aria-invalid') === 'true' && document.getElementById('guide-rpc-seats')?.getAttribute('aria-invalid') === 'true'`),
		evalVoid(`document.getElementById('guide-rpc-slug').value = 'meridian-web'; document.getElementById('guide-rpc-seats').value = '5';`),
		clickCSS(`#guide-form-rpc button[type="submit"]`),
		waitFor(`document.getElementById('guide-rpc-slug')?.getAttribute('aria-invalid') === null && document.getElementById('guide-rpc-seats')?.getAttribute('aria-invalid') === null && document.querySelector('#headless a[href="/headless/form"]') !== null`),
		chromedp.Navigate(base+"/components/formfield"), pageReady(),
		waitFor(`document.getElementById('guide-ff-handle')?.getAttribute('aria-invalid') === 'true' && document.getElementById('guide-ff-handle-error')?.textContent?.includes('Handle is already taken.')`),
		evalVoid(`document.getElementById('guide-ff-handle').value = 'acme-ops';`),
		clickCSS(`#guide-ff-form button[type="submit"]`),
		waitFor(`document.getElementById('guide-ff-handle')?.getAttribute('aria-invalid') === null && document.querySelector('[data-guide-ff-status]')?.textContent?.includes('Available: acme-ops') && document.querySelector('#headless a[href="/headless/field"]') !== null`),
		chromedp.Navigate(base+"/components/validationsummary"), pageReady(),
		clickCSS(`#guide-vs-summary a[href="#guide-vs-title"]`), waitFor(`document.activeElement?.id === 'guide-vs-title'`),
		evalVoid(`document.getElementById('guide-vs-title').value = 'Q4 Launch'; document.getElementById('guide-vs-budget').value = '500';`),
		clickCSS(`#guide-vs-form button[type="submit"]`),
		waitFor(`document.getElementById('guide-vs-summary') === null && document.querySelector('#example')?.textContent?.includes('All fields valid')`),
		chromedp.Navigate(base+"/components/conditionalfield"), pageReady(), waitMod("headless-when"),
		waitFor(`document.getElementById('guide-cf-host')?.disabled === true && document.getElementById('guide-cf-bundle')?.disabled === true`),
		clickCSS(`#guide-cf-form button[type="submit"]`),
		waitFor(`document.querySelector('[data-guide-cf-payload]')?.textContent?.includes('target=cloud, host=(omitted), bundle=(omitted)')`),
		clickID("guide-cf-target-1"),
		waitFor(`document.getElementById('guide-cf-host')?.disabled === false && document.getElementById('guide-cf-bundle')?.disabled === false`),
		clickCSS(`#guide-cf-form button[type="submit"]`),
		waitFor(`document.querySelector('[data-guide-cf-payload]')?.textContent?.includes('target=self, host=registry.internal, bundle=LIC-2026')`),
	)
}

func TestE2E_RepeaterUploadAndWizardGuides(t *testing.T) {
	chromedptest.Parallel(t)
	runGuideCases(t,
		guideCase{name: "formrepeater", path: "/components/formrepeater", do: []chromedp.Action[chromedp.Void]{
			clickCSS(`#guide-fr-headers button[data-hui-repeater-action="add"]`),
			waitFor(`document.querySelectorAll('#guide-fr-headers [data-hui-repeater-item]').length === 3 && document.querySelector('#guide-fr-headers button[data-hui-repeater-action="add"]')?.disabled === true`),
			clickCSS(`#guide-fr-headers button[data-hui-repeater-action="remove"][value="1"]`),
			waitFor(`document.querySelectorAll('#guide-fr-headers [data-hui-repeater-item]').length === 2 && document.querySelector('[data-guide-fr-payload]')?.textContent?.includes('guide-headers_remove=1')`),
		}},
		guideCase{name: "repeater", path: "/components/repeater", do: []chromedp.Action[chromedp.Void]{
			waitFor(`document.querySelectorAll('#guide-rep-reviewers [data-hui-repeater-item]').length === 2 && document.querySelector('#guide-rep-reviewers button[data-hui-repeater-action="remove"]')?.disabled === true`),
			clickCSS(`#guide-rep-reviewers button[data-hui-repeater-action="add"]`),
			waitFor(`document.querySelectorAll('#guide-rep-reviewers [data-hui-repeater-item]').length === 3 && document.querySelector('#guide-rep-reviewers button[data-hui-repeater-action="remove"]')?.disabled === false`),
		}},
		guideCase{name: "fileupload", path: "/components/fileupload", do: []chromedp.Action[chromedp.Void]{
			waitMod("headless"),
			evalVoid(`(() => { const input = document.getElementById('guide-upload-multi'); const dt = new DataTransfer(); dt.items.add(new File(['ok'], 'build.log', { type: 'text/plain' })); dt.items.add(new File(['{}'], 'meta.json', { type: 'application/json' })); input.files = dt.files; input.dispatchEvent(new Event('change', { bubbles: true })); })()`),
			waitFor(`document.querySelector('#example [data-hui-drop-list]')?.textContent?.includes('build.log') && document.querySelector('#example [data-hui-drop-status]')?.textContent?.includes('2') && document.getElementById('guide-upload-err')?.getAttribute('aria-invalid') === 'true' && document.getElementById('guide-upload-disabled')?.disabled === true`),
		}},
		guideCase{name: "dropzone", path: "/components/dropzone", do: []chromedp.Action[chromedp.Void]{
			waitMod("headless", "filedropzone", "headless-upload-preview"),
			evalVoid(`(() => { const png = Uint8Array.from(atob('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+ip1sAAAAASUVORK5CYII='), c => c.charCodeAt(0)); const input = document.getElementById('guide-dz-cover'); const dt = new DataTransfer(); dt.items.add(new File([png], 'cover.png', { type: 'image/png' })); input.files = dt.files; input.dispatchEvent(new Event('change', { bubbles: true })); })()`),
			waitFor(`(() => { const img = document.querySelector('[data-fui-dropzone-preview-for="guide-dz-cover"] img.fui-drop__preview'); return !!img && img.src.startsWith('data:image/png') && img.complete && img.naturalWidth > 0 && document.getElementById('guide-dz-err')?.getAttribute('aria-describedby') === 'guide-dz-err-error guide-dz-err-help'; })()`),
		}},
		guideCase{name: "stepwizard", path: "/components/stepwizard", do: []chromedp.Action[chromedp.Void]{
			clickCSS(`#guide-wiz-live input[name="guide-wiz-plan"][value="enterprise"]`),
			clickCSS(`#guide-wiz-live button[data-hui-step-wizard-action="next"]:not([hidden])`),
			waitFor(`document.getElementById('guide-wiz-live')?.getAttribute('data-hui-step-wizard-current') === '1'`),
			clickCSS(`#guide-wiz-live button[data-hui-step-wizard-action="next"]:not([hidden])`),
			waitFor(`document.getElementById('guide-wiz-live-errors') !== null`),
			clickCSS(`#guide-wiz-live button[data-hui-step-wizard-action="back"]`),
			waitFor(`document.getElementById('guide-wiz-live')?.getAttribute('data-hui-step-wizard-current') === '0' && document.querySelector('#guide-wiz-live input[name="guide-wiz-plan"][value="enterprise"]')?.checked === true`),
			clickCSS(`#guide-wiz-live button[data-hui-step-wizard-action="next"]:not([hidden])`),
			waitFor(`document.getElementById('guide-wiz-live-slug') !== null`),
			evalVoid(`document.getElementById('guide-wiz-live-slug').value = 'meridian-ops';`),
			clickCSS(`#guide-wiz-live button[data-hui-step-wizard-action="next"]:not([hidden])`),
			waitFor(`document.getElementById('guide-wiz-live')?.getAttribute('data-hui-step-wizard-current') === '2' && document.getElementById('guide-wiz-live')?.textContent?.includes('enterprise') && document.getElementById('guide-wiz-live')?.textContent?.includes('meridian-ops')`),
			clickCSS(`#guide-wiz-live button[data-hui-step-wizard-action="next"]:not([hidden])`),
			waitFor(`document.querySelector('#example')?.textContent?.includes('Workspace ready')`),
		}},
		guideCase{name: "progresssteps", path: "/components/progresssteps", do: []chromedp.Action[chromedp.Void]{
			waitFor(`document.querySelectorAll('#guide-progress-horizontal a.fui-progress-steps__row').length === 3`),
			clickCSS(`#guide-progress-horizontal a[href*="guide-stage=plan"]`),
			waitFor(`document.querySelector('[data-guide-progress-stage]')?.textContent?.includes('Plan') && document.querySelectorAll('#guide-progress-horizontal a.fui-progress-steps__row').length === 1`),
			clickCSS(`#guide-progress-horizontal a[href*="guide-stage=configure"]`),
			waitFor(`document.querySelector('[data-guide-progress-stage]')?.textContent?.includes('Configure') && document.querySelectorAll('#guide-progress-horizontal a.fui-progress-steps__row').length === 2`),
		}},
	)
}

func TestE2E_LayoutAndStructureGuides(t *testing.T) {
	chromedptest.Parallel(t)
	runGuideCases(t,
		guideCase{name: "listdetail-desktop", path: "/components/listdetail", do: []chromedp.Action[chromedp.Void]{
			waitFor(`document.querySelector('[data-guide-ld-detail="layouts"]') !== null`),
			clickCSS(`#example a[href="/components/listdetail?guide-topic=reactivity"]`),
			waitFor(`document.querySelector('[data-guide-ld-detail="reactivity"]') !== null`),
		}},
		guideCase{name: "listdetail-phone", w: 390, h: 844, path: "/components/listdetail?guide-topic=panehost", do: []chromedp.Action[chromedp.Void]{
			waitFor(`document.querySelector('[data-guide-ld-detail="panehost"]') !== null && document.querySelector('#example a.fui-list-detail__back')?.offsetParent !== null`),
		}},
		guideCase{name: "sticky-bounded", path: "/components/sticky", do: []chromedp.Action[chromedp.Void]{
			evalVoid(`document.querySelector('#example .fui-box--bounded').scrollTop = 180`),
			waitFor(`(() => { const b = document.querySelector('#example .fui-box--bounded'); const s = b.querySelector('.fui-sticky'); return b.scrollTop > 100 && s.getBoundingClientRect().top >= b.getBoundingClientRect().top - 2 && s.getBoundingClientRect().top <= b.getBoundingClientRect().top + 40; })()`),
		}},
		guideCase{name: "panehost-desktop", path: "/components/panehost", do: []chromedp.Action[chromedp.Void]{
			waitMod("headless-panehost"),
			clickCSS(`#guide-pane-host button[data-hui-pane-open-control="secondary"]`),
			waitFor(`!document.querySelector('#guide-pane-host [data-hui-pane="secondary"]')?.hidden`),
			clickCSS(`#guide-pane-host [data-hui-pane="secondary"] button[data-hui-pane-swap="tertiary"]`),
			waitFor(`document.querySelector('#guide-pane-host [data-hui-pane="secondary"]')?.hidden && !document.querySelector('#guide-pane-host [data-hui-pane="tertiary"]')?.hidden`),
			clickCSS(`#guide-pane-host [data-hui-pane="tertiary"] button[data-hui-pane-close]`),
			waitFor(`document.querySelector('#guide-pane-host [data-hui-pane="tertiary"]')?.hidden`),
		}},
		guideCase{name: "panehost-phone-focus-return", w: 390, h: 844, path: "/components/panehost", do: []chromedp.Action[chromedp.Void]{
			waitMod("headless-panehost"),
			clickCSS(`#guide-pane-host button[data-hui-pane-open-control="secondary"]`),
			waitFor(`!document.querySelector('#guide-pane-host [data-hui-pane="secondary"]')?.hidden`),
			chromedp.KeyEvent(kb.Escape),
			waitFor(`document.querySelector('#guide-pane-host [data-hui-pane="secondary"]')?.hidden && document.activeElement === document.querySelector('#guide-pane-host button[data-hui-pane-open-control="secondary"]')`),
		}},
	)
}

func TestE2E_NavigationGuides(t *testing.T) {
	chromedptest.Parallel(t)
	runGuideCases(t,
		guideCase{name: "breadcrumbs", path: "/components/breadcrumbs", do: []chromedp.Action[chromedp.Void]{
			waitFor(`document.querySelector('[data-guide-crumb-level="invoice"]') !== null`),
			clickCSS(`#guide-breadcrumbs-compact a[href="/components/breadcrumbs?guide-crumb=billing"]`),
			waitFor(`document.querySelector('[data-guide-crumb-level="billing"]') !== null && document.querySelector('#guide-breadcrumbs-compact [aria-current="page"]')?.textContent?.trim() === 'Billing & Invoices'`),
			evalVoid(`history.back()`),
			waitFor(`document.querySelector('[data-guide-crumb-level="invoice"]') !== null && document.querySelector('#guide-breadcrumbs-compact [aria-current="page"]')?.textContent?.includes('INV-2026-0418')`),
			clickCSS(`#guide-breadcrumbs-items a[href="/components/breadcrumbs?guide-catalog=coffee#items-slice"]`),
			waitFor(`document.querySelector('#guide-breadcrumbs-items [aria-current="page"]')?.textContent?.trim() === 'Coffee gear'`),
		}},
		guideCase{name: "tabs", path: "/components/tabs", do: []chromedp.Action[chromedp.Void]{
			waitMod("headless-tabs"),
			clickID("guide-tabs-service-tab-1"), waitFor(`document.getElementById('guide-tabs-service-tab-1')?.getAttribute('aria-selected') === 'true' && !document.getElementById('guide-tabs-service-panel-1')?.hidden`),
			chromedp.KeyEvent(kb.ArrowRight), waitFor(`document.getElementById('guide-tabs-service-tab-2')?.getAttribute('aria-selected') === 'true'`),
			clickID("guide-tabs-service-tab-3"), waitFor(`document.getElementById('guide-tabs-service-tab-2')?.getAttribute('aria-selected') === 'true' && document.getElementById('guide-tabs-service-tab-3')?.getAttribute('aria-disabled') === 'true'`),
			focusID("guide-tabs-service-tab-2"), chromedp.KeyEvent(kb.ArrowRight), waitFor(`document.getElementById('guide-tabs-service-tab-0')?.getAttribute('aria-selected') === 'true' && document.getElementById('guide-tabs-slice-tab-1')?.getAttribute('aria-selected') === 'true'`),
			clickID("guide-tabs-jump-draft"), waitFor(`document.getElementById('guide-tabs-slice-tab-0')?.getAttribute('aria-selected') === 'true' && document.getElementById('guide-tabs-slice-panel-0')?.textContent?.includes('v2.5.0-rc1')`),
			clickID("guide-tabs-jump-published"), waitFor(`document.getElementById('guide-tabs-slice-tab-1')?.getAttribute('aria-selected') === 'true'`),
		}},
		guideCase{name: "tabnav-back", path: "/components/tabnav", do: []chromedp.Action[chromedp.Void]{
			waitFor(`document.querySelector('[data-guide-tabnav-view="overview"]') !== null`),
			clickCSS(`#guide-tabnav-components a[href="/components/tabnav?guide-tab=deployments"]`),
			waitFor(`document.querySelector('[data-guide-tabnav-view="deployments"]') !== null && document.querySelector('#guide-tabnav-components a[aria-current="page"]')?.textContent?.includes('Deployments')`),
			evalVoid(`history.back()`),
			waitFor(`document.querySelector('[data-guide-tabnav-view="overview"]') !== null && document.querySelector('#guide-tabnav-components a[aria-current="page"]')?.textContent?.includes('Overview')`),
		}},
		guideCase{name: "segmentedlinks", path: "/components/segmentedlinks", do: []chromedp.Action[chromedp.Void]{
			clickCSS(`#example a[href="/components/segmentedlinks?guide-status=open"]`), waitFor(`document.querySelector('[data-guide-seglinks-status="open"]') !== null`),
			clickCSS(`#icon-only a[href*="guide-view=grid"]`), waitFor(`document.querySelector('[data-guide-seglinks-view="grid"]') !== null && document.querySelector('[data-guide-seglinks-status="open"]') !== null`),
		}},
		guideCase{name: "section-menu", path: "/components/section-menu", do: []chromedp.Action[chromedp.Void]{
			waitMod("sectionmenu"),
			sendCSS(`#guide-section-menu input[type="search"]`, "Modal"), waitFor(`document.querySelector('#guide-section-menu a[href="/components/modal"]')?.offsetParent !== null`),
			evalVoid(`(() => { const inp = document.querySelector('#guide-section-menu input[type="search"]'); inp.value = 'zzzz'; inp.dispatchEvent(new Event('input', { bubbles: true })); })()`),
			waitFor(`document.querySelector('#guide-section-menu')?.textContent?.includes('No matching guides')`),
		}},
		guideCase{name: "toc", path: "/components/toc", do: []chromedp.Action[chromedp.Void]{
			waitMod("headless-toc"),
			waitFor(`document.querySelector('#guide-toc-outline a[href="#guide-toc-overview"]')?.getAttribute('aria-current') === 'true'`),
			clickCSS(`#guide-toc-outline a[href="#guide-toc-mobile"]`),
			waitFor(`document.querySelector('#guide-toc-outline a[href="#guide-toc-mobile"]')?.getAttribute('aria-current') === 'true' && document.getElementById('guide-toc-region')?.scrollTop > 0`),
		}},
		guideCase{name: "anchoredrail", path: "/components/anchoredrail", do: []chromedp.Action[chromedp.Void]{
			waitMod("headless-rail"),
			waitFor(`document.querySelector('#guide-rail-nav a[href="#guide-rail-schema"]')?.getAttribute('aria-current') === 'true'`),
			clickCSS(`#guide-rail-nav a[href="#guide-rail-deploy"]`),
			waitFor(`document.querySelector('#guide-rail-nav a[href="#guide-rail-deploy"]')?.getAttribute('aria-current') === 'true' && document.getElementById('guide-rail-sections')?.scrollTop > 0`),
		}},
		guideCase{name: "tree", path: "/components/tree", do: []chromedp.Action[chromedp.Void]{
			waitMod("headless-tree"),
			clickCSS(`#guide-tree-assets > .fui-tree__row`), waitFor(`document.getElementById('guide-tree-assets')?.getAttribute('aria-expanded') === 'true'`),
			focusCSS(`#guide-tree-routes [role="treeitem"][tabindex="0"]`), chromedp.KeyEvent("d"),
			waitFor(`document.activeElement?.closest?.('[role="treeitem"]')?.textContent?.includes('docs')`),
			chromedp.KeyEvent(kb.ArrowRight), waitFor(`document.activeElement?.closest?.('[role="treeitem"]')?.getAttribute('aria-expanded') === 'true'`),
			clickCSS(`#guide-tree-arch a`),
			waitFor(`document.querySelector('[data-guide-tree-file="overview"]') !== null && document.getElementById('guide-tree-screens')?.getAttribute('aria-expanded') === 'true' && document.getElementById('guide-tree-assets')?.getAttribute('aria-expanded') === 'true' && document.getElementById('guide-tree-docs')?.getAttribute('aria-expanded') === 'true'`),
		}},
		guideCase{name: "skiplink", path: "/components/skiplink", do: []chromedp.Action[chromedp.Void]{
			focusID("guide-skip-before"), chromedp.KeyEvent(kb.Tab),
			waitFor(`document.activeElement?.id === 'guide-skip-link' && (() => { const r = document.getElementById('guide-skip-link')?.getBoundingClientRect(); return !!r && r.left >= 0 && r.top >= 0 && r.width > 60; })()`),
			chromedptest.PressEnter(), waitFor(`location.hash === '#guide-skip-target' && document.activeElement?.id === 'guide-skip-target'`),
		}},
		guideCase{name: "backtotop", path: "/components/backtotop", do: []chromedp.Action[chromedp.Void]{
			waitMod("headless-navigation"),
			clickCSS(`a[href="/components/backtotop?guide-pos=bc"]`), waitFor(`document.getElementById('guide-btt-secondary')?.classList.contains('fui-back-to-top--bc')`),
			clickCSS(`a[href="/components/backtotop?guide-pos=bc&guide-label=1"]`), waitFor(`document.getElementById('guide-btt-secondary')?.classList.contains('fui-back-to-top--labelled')`),
			clickCSS(`a[href="/components/backtotop?guide-pos=bc&guide-label=1&guide-icon=svg"]`), waitFor(`document.querySelector('#guide-btt-secondary svg circle') !== null`),
			evalVoid(`window.scrollTo(0, 500)`), waitFor(`document.getElementById('guide-btt-secondary')?.hasAttribute('data-hui-back-to-top-visible')`),
		}},
		guideCase{name: "languagemenu", path: "/components/languagemenu", do: []chromedp.Action[chromedp.Void]{
			waitMod("headless-menu"),
			clickCSS(`#example details[data-hui-menu="guide-lang-menu"] > summary`), waitFor(`document.querySelector('#example details[data-hui-menu="guide-lang-menu"]')?.open === true`),
			clickCSS(`a[href="/components/languagemenu?guide-lang=es"]`),
			waitFor(`document.querySelector('[data-guide-lang="es"]') !== null && document.querySelector('#example details[data-hui-menu="guide-lang-menu"] > summary')?.textContent.includes('Castellano')`),
		}},
	)
}

func TestE2E_MenusAndDialogsGuides(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base := siteE2EServer(t)
	run := func(name, path string, do ...chromedp.Action[chromedp.Void]) {
		t.Run(name, func(t *testing.T) { e2eRunVP(t, base, 1280, 900, path, do...) })
	}
	run("menu", "/components/menu", waitMod("headless-menu"),
		clickCSS(`#example details.fui-menu > summary`), waitFor(`document.querySelector('#example details.fui-menu')?.open === true`),
		chromedp.KeyEvent(kb.ArrowDown), waitFor(`!!document.activeElement?.closest?.('#example details.fui-menu [role="menuitem"], #example details.fui-menu [role="menuitemcheckbox"], #example details.fui-menu [role="menuitemradio"]')`),
		chromedp.KeyEvent(kb.Escape), waitFor(`document.querySelector('#example details.fui-menu')?.open === false && document.activeElement === document.querySelector('#example details.fui-menu > summary')`),
		clickCSS(`#example details.fui-menu > summary`), waitFor(`document.querySelector('#example details.fui-menu')?.open === true`),
		clickCSS(`#example a[href="/components/menu?guide-archived=1"]`),
		waitFor(`document.querySelector('#example [role="menuitemcheckbox"]')?.getAttribute('aria-checked') === 'true' && document.querySelector('#example')?.textContent?.includes('Archived: shown')`),
	)
	run("dropdown", "/components/dropdown",
		clickCSS(`#guide-ui-dropdown-filters > summary`), waitFor(`document.getElementById('guide-ui-dropdown-filters')?.open === true`),
		clickID("guide-dd-alerts"), clickCSS(`#guide-ui-dropdown-filters button[type="submit"]`), waitFor(`document.querySelector('[data-guide-dd-count="1"]') !== null`),
		clickID("guide-dropdown-trigger"), waitFor(`document.getElementById('guide-dropdown-trigger')?.getAttribute('aria-expanded') === 'true' && !document.getElementById('guide-dropdown-panel')?.hidden`),
		chromedp.KeyEvent(kb.Escape), waitFor(`document.getElementById('guide-dropdown-trigger')?.getAttribute('aria-expanded') === 'false' && document.getElementById('guide-dropdown-panel')?.hidden === true`),
	)
	run("tooltip", "/components/tooltip", waitMod("headless-tooltip"),
		waitFor(`document.querySelector('#example button[aria-describedby="guide-tip-top"]') !== null && document.getElementById('guide-tip-top')?.getAttribute('role') === 'tooltip'`),
	)
	run("popover", "/components/popover",
		clickID("guide-pop-share"), waitFor(`(() => { const p = document.querySelector('[data-cui-widget="site-demo-popover"]'); const r = p?.getBoundingClientRect(); return !!p?.matches(':popover-open') && !!r && r.width > 120 && r.height > 60 && document.getElementById('site-demo-popover-heading')?.textContent === 'Quick share'; })()`),
		clickID("guide-pop-release"), waitFor(`document.querySelector('[data-cui-widget="site-demo-popover"]')?.matches(':popover-open') && document.getElementById('site-demo-popover-heading')?.textContent === 'Release v1.4.0'`),
		clickID("guide-pop-shortcuts"), waitFor(`document.querySelector('[data-cui-widget="site-demo-popover"]')?.matches(':popover-open') && document.getElementById('site-demo-popover-heading')?.textContent === 'Keyboard & dismiss'`),
		clickCSS(`[data-cui-widget="site-demo-popover"] button[data-cui-action="close"]`), waitFor(`!document.querySelector('[data-cui-widget="site-demo-popover"]')?.matches(':popover-open')`),
		clickID("guide-pop-left"), waitFor(`(() => { const p = document.querySelector('[data-cui-widget="site-demo-popover"]'); return !!p?.matches(':popover-open') && !!p.getAttribute('data-cui-popover-side') && document.getElementById('site-demo-popover-heading')?.textContent === 'Anchored: Left'; })()`),
		chromedp.KeyEvent(kb.Escape), waitFor(`!document.querySelector('[data-cui-widget="site-demo-popover"]')?.matches(':popover-open')`),
	)
	run("collapsible-and-disclosure", "/components/collapsible",
		waitFor(`document.getElementById('guide-col-1')?.open === true && document.getElementById('guide-col-2')?.open === false`),
		clickCSS(`#guide-col-2 > summary`), waitFor(`document.getElementById('guide-col-2')?.open === true && document.getElementById('guide-col-1')?.open === false`),
		chromedp.Navigate(base+"/components/disclosure"), pageReady(),
		clickCSS(`#guide-disc-2 > summary`), waitFor(`document.getElementById('guide-disc-1')?.open === true && document.getElementById('guide-disc-2')?.open === true`),
	)
	run("confirmaction", "/components/confirmaction",
		clickCSS(`#example button[data-cui-open="opt-delete-fail-n1"]`), waitFor(`document.querySelector('[data-cui-widget="opt-delete-fail-n1"]')?.matches(':modal')`),
		clickCSS(`[data-cui-widget="opt-delete-fail-n1"] button[data-cui-action="close"]`), waitFor(`!document.querySelector('[data-cui-widget="opt-delete-fail-n1"]')?.matches(':modal')`),
	)
	run("modal-drawer-sheet", "/components/modal",
		clickID("guide-modal-deeplink"), waitFor(`document.querySelector('[data-cui-widget="site-demo-modal"]')?.matches(':modal')`), pageReady(),
		chromedp.KeyEvent(kb.Escape), waitFor(`!document.querySelector('[data-cui-widget="site-demo-modal"]')?.matches(':modal')`),
		chromedp.Navigate(base+"/components/drawer"), pageReady(),
		clickID("guide-drawer-filters"), waitFor(`document.querySelector('[data-cui-widget="site-demo-drawer"]')?.matches(':modal')`), pageReady(),
		chromedp.KeyEvent(kb.Escape), waitFor(`!document.querySelector('[data-cui-widget="site-demo-drawer"]')?.matches(':modal')`),
		chromedp.Navigate(base+"/components/bottomsheet"), pageReady(),
		clickID("guide-sheet-share"), waitFor(`document.querySelector('[data-cui-widget="site-demo-bottomsheet"]')?.matches(':modal')`), pageReady(),
		chromedp.KeyEvent(kb.Escape), waitFor(`!document.querySelector('[data-cui-widget="site-demo-bottomsheet"]')?.matches(':modal')`),
	)
}

func TestE2E_FeedbackAndLoadingGuides(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base := siteE2EServer(t)
	run := func(name, path string, do ...chromedp.Action[chromedp.Void]) {
		t.Run(name, func(t *testing.T) { e2eRunVP(t, base, 1280, 900, path, do...) })
	}
	run("banner", "/components/banner",
		waitFor(`document.getElementById('guide-banner-maintenance') !== null && !document.getElementById('guide-banner-maintenance').hidden`),
		clickCSS(`#guide-banner-maintenance button`), waitFor(`document.getElementById('guide-banner-maintenance')?.hidden === true || document.getElementById('guide-banner-maintenance') === null`),
	)
	run("notificationbell", "/components/notificationbell", waitMod("headless-bell"),
		clickID("guide-bell-set-five"), waitFor(`document.getElementById('guide-bell-trigger')?.getAttribute('aria-label')?.includes('5') === true`),
		clickID("guide-bell-mark-read"), waitFor(`document.getElementById('guide-bell-trigger')?.getAttribute('aria-label')?.includes('0') === true`),
		clickID("guide-bell-trigger"), waitFor(`document.querySelector('[data-cui-widget="guide-bell"]')?.getAttribute('data-open') === 'true' || document.querySelector('[data-cui-widget="guide-bell"]')?.matches(':popover-open, :modal')`),
	)
	run("toast", "/components/toast",
		clickID("guide-toast-info"), clickID("guide-toast-warning"), waitFor(`document.querySelectorAll('[data-hui-toast]').length >= 2`),
		clickID("guide-toast-server-header"), waitFor(`document.body.textContent.includes('Pushed from the server via the X-Gofastr-Toast header.')`),
	)
	run("spinner-and-skeletons", "/components/spinner",
		clickID("guide-spinner-live-rpc"), waitFor(`document.getElementById('guide-spinner-live-rpc')?.textContent?.trim() === 'Synced'`),
		chromedp.Navigate(base+"/components/skeleton"), pageReady(),
		clickID("guide-skeleton-tabs-tab-1"), waitFor(`document.getElementById('guide-skeleton-tabs-tab-1')?.getAttribute('aria-selected') === 'true' && getComputedStyle(document.getElementById('guide-skeleton-tabs-panel-1')).display !== 'none'`),
	)
	run("consentbanner", "/components/consentbanner",
		clickCSS(`#example button[value="reject"]`), waitFor(`performance.getEntriesByType('navigation')[0]?.redirectCount === 1 && location.pathname === '/components/consentbanner'`),
	)
	run("networkretrybanner", "/components/networkretrybanner",
		waitFor(`window.__gofastr?.sseStatus?.connected && document.getElementById('guide-network-retry')?.hidden === true`),
		clickID("guide-network-show-offline"), waitFor(`document.getElementById('guide-network-retry')?.hidden === false`),
		clickCSS(`#guide-network-retry a`), waitFor(`document.getElementById('guide-network-retry')?.hidden === true`),
	)
}

func TestE2E_RecordsAndCodeGuides(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base := siteE2EServer(t)
	run := func(name, path string, do ...chromedp.Action[chromedp.Void]) {
		t.Run(name, func(t *testing.T) { e2eRunVP(t, base, 1280, 900, path, do...) })
	}
	run("recordsummary-aside", "/components/recordsummary", waitMod("headless"),
		waitFor(`(() => { const row = document.querySelector('#guide-record-full .fui-record-summary__aside .fui-detail-list__row'); if (!row) return false; const dt = row.querySelector('dt')?.getBoundingClientRect(); const dd = row.querySelector('dd')?.getBoundingClientRect(); return !!dt && !!dd && dt.width > 0 && dd.width > 0 && dt.right <= dd.left; })()`),
		clickID("guide-record-ack"), waitFor(`document.getElementById('guide-record-ack')?.getAttribute('aria-pressed') === 'true' && document.getElementById('guide-record-ack')?.getAttribute('data-state') === 'committed'`),
	)
	run("tag-dismiss", "/components/tag",
		waitFor(`document.getElementById('guide-tag-dismiss-beta') !== null`),
		clickCSS(`#guide-tag-dismiss-beta a[aria-label="Remove beta tag"]`), waitFor(`document.getElementById('guide-tag-dismiss-beta') === null`),
	)
	run("shortid-and-terminal-copy", "/components/shortid",
		waitFor(`document.getElementById('guide-shortid-uuid')?.textContent?.includes('9f8b2d41-6c3e-4a7b-91d2-5e8a1c3f7b04') === true`),
		chromedp.Navigate(base+"/components/terminalblock"), pageReady(),
		waitFor(`document.getElementById('guide-terminal-cmd')?.textContent?.trim() === 'go test ./framework/ui/...' && document.getElementById('guide-terminal-copy')?.closest('[data-hui-copy-target]')?.getAttribute('data-hui-copy-target') === 'guide-terminal-cmd'`),
	)
	run("codetabs-and-jsonviewer", "/components/codetabs",
		clickID("guide-codetabs-sdk-tab-1"), waitFor(`document.getElementById('guide-codetabs-sdk-tab-1')?.getAttribute('aria-selected') === 'true'`),
		chromedp.Navigate(base+"/components/jsonviewer"), pageReady(),
		waitFor(`document.querySelectorAll('#guide-json-nested details[open]').length >= 2`),
		clickCSS(`#guide-json-nested details:not([open]) > summary`), waitFor(`document.querySelector('#guide-json-nested details:not([open])') === null`),
	)
}

func TestE2E_MetricsAndMediaGuides(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base := siteE2EServer(t)
	run := func(name, path string, do ...chromedp.Action[chromedp.Void]) {
		t.Run(name, func(t *testing.T) { e2eRunVP(t, base, 1280, 900, path, do...) })
	}
	run("icon-catalog", "/components/icon?q=bell",
		waitFor(`document.querySelector('[data-icon-name="bell"]') !== null && document.querySelectorAll('[data-icon-name]').length < 20`),
	)
	run("gallery-and-lightbox", "/components/gallery",
		clickCSS(`#guide-gallery-grid a[data-cui-open="guide-lightbox"]`), waitFor(`document.querySelector('[data-cui-widget="guide-lightbox"]')?.matches(':modal')`),
		chromedp.KeyEvent(kb.ArrowRight), waitFor(`document.querySelector('[data-cui-widget="guide-lightbox"] img')?.getAttribute('src')?.includes('icon-512.png') === true`),
		chromedp.KeyEvent(kb.ArrowLeft), waitFor(`document.querySelector('[data-cui-widget="guide-lightbox"] img')?.getAttribute('src')?.includes('flight.svg') === true`),
		focusCSS(`[data-cui-widget="guide-lightbox"] [data-fui-lightbox-viewport]`), chromedptest.PressEnter(),
		waitFor(`document.querySelector('[data-cui-widget="guide-lightbox"] [data-fui-lightbox-zoom-status]')?.textContent?.trim() !== '' || document.querySelector('[data-cui-widget="guide-lightbox"] [data-fui-lightbox-image]')?.getAttribute('data-zoomed') === 'true'`),
		chromedp.KeyEvent(kb.Escape), waitFor(`!document.querySelector('[data-cui-widget="guide-lightbox"]')?.matches(':modal') && document.activeElement?.closest?.('#guide-gallery-grid') !== null`),
		chromedp.Navigate(base+"/components/lightbox"), pageReady(),
		clickID("guide-lightbox-open-btn"), waitFor(`document.querySelector('[data-cui-widget="guide-lightbox"]')?.matches(':modal') && document.querySelector('[data-cui-widget="guide-lightbox"] img')?.getAttribute('src')?.includes('icon-512.png') === true`),
		chromedp.KeyEvent(kb.Escape), waitFor(`!document.querySelector('[data-cui-widget="guide-lightbox"]')?.matches(':modal') && document.activeElement?.id === 'guide-lightbox-open-btn'`),
	)
	run("carousel", "/components/carousel", waitMod("headless-carousel"),
		waitFor(`document.querySelector('#guide-carousel-bounded [data-hui-carousel-prev]')?.getAttribute('aria-disabled') === 'true'`),
		clickCSS(`#guide-carousel-bounded [data-hui-carousel-next]`), waitFor(`document.querySelector('#guide-carousel-bounded [data-hui-carousel-prev]')?.getAttribute('aria-disabled') !== 'true'`),
		clickCSS(`#guide-carousel-loop [data-hui-carousel-pause]`), waitFor(`document.querySelector('#guide-carousel-loop [data-hui-carousel-pause]')?.getAttribute('aria-pressed') === 'true'`),
	)
}

func TestE2E_InteractionRecipeGuides(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base := siteE2EServer(t)
	run := func(name, path string, do ...chromedp.Action[chromedp.Void]) {
		t.Run(name, func(t *testing.T) { e2eRunVP(t, base, 1280, 900, path, do...) })
	}
	run("rpc-signal-and-open-widget", "/components/rpc-signal",
		clickID("guide-rpc-fanout-btn"),
		waitFor(`document.getElementById('guide-rpc-count-primary')?.textContent?.trim() !== '0' && document.getElementById('guide-rpc-count-primary')?.textContent?.trim() === document.getElementById('guide-rpc-count-mirror')?.textContent?.trim()`),
		chromedp.Navigate(base+"/components/rpc-open-widget"), pageReady(),
		clickCSS(`#example button[data-cui-rpc="/__site/interactive/open-drawer"]`), waitFor(`document.querySelector('[data-cui-widget="demo-result-modal"]')?.matches(':modal')`),
		chromedp.KeyEvent(kb.Escape), waitFor(`!document.querySelector('[data-cui-widget="demo-result-modal"]')?.matches(':modal')`),
	)
	run("signal-store-and-animate", "/components/signal-store",
		waitFor(`document.getElementById('guide-store-consumer-header')?.textContent?.trim() === 'Northwind'`),
		clickID("guide-store-contoso"), waitFor(`document.getElementById('guide-store-consumer-header')?.textContent?.trim() === 'Contoso' && document.getElementById('guide-store-consumer-summary')?.textContent?.trim() === 'Contoso'`),
		clickID("guide-store-reset"), waitFor(`document.getElementById('guide-store-consumer-header')?.textContent?.trim() === 'Northwind'`),
		chromedp.Navigate(base+"/components/signal-animate"), pageReady(), waitMod("animate"),
		clickID("guide-anim-toggle-btn"), waitFor(`document.getElementById('guide-anim-target-a')?.classList?.contains('is-open') === true && document.getElementById('guide-anim-target-b')?.classList?.contains('is-highlighted') === true`),
		clickID("guide-anim-reset-btn"), waitFor(`document.getElementById('guide-anim-target-a')?.classList?.contains('is-open') === false`),
	)
	run("scroll-reveal", "/components/scroll-reveal", waitMod("reveal"),
		waitFor(`document.getElementById('guide-reveal-fade-up')?.classList?.contains('cui-revealed') === true`),
	)
}

func TestE2E_PagePatternsAndThemesGuides(t *testing.T) {
	runGuideCases(t,
		guideCase{name: "themetoggle", path: "/components/themetoggle", do: []chromedp.Action[chromedp.Void]{
			clickCSS(`#guide-theme-pill [data-hui-theme-option="light"]`), waitFor(`document.documentElement.getAttribute('data-color-scheme') === 'light'`),
			clickCSS(`#guide-theme-pill [data-hui-theme-option="dark"]`), waitFor(`document.documentElement.getAttribute('data-color-scheme') === 'dark'`),
			clickCSS(`#guide-theme-pill [data-hui-theme-option="auto"]`), waitFor(`localStorage.getItem('gofastr.colorScheme') === null && document.querySelector('#guide-theme-pill [data-hui-theme-option="auto"]')?.getAttribute('aria-checked') === 'true'`),
		}},
		guideCase{name: "themepicker", path: "/components/themepicker", do: []chromedp.Action[chromedp.Void]{
			clickCSS(`#guide-theme-picker [role="radio"]:nth-of-type(2)`), waitFor(`Array.from(document.documentElement.classList).some(c => c.startsWith('cui-theme-'))`),
			clickCSS(`#guide-theme-picker [role="radio"]:nth-of-type(1)`), waitFor(`!Array.from(document.documentElement.classList).some(c => c.startsWith('cui-theme-'))`),
		}},
	)
}

func TestFilterGuidesReadTheQuery(t *testing.T) {
	testApp := newTestApp(t)
	for target, wants := range map[string][]string{
		"/components/filtertoolbar?q=studio&status=Overdue&order=amount-desc": {"2 of 12 invoices", "<code", "amount-desc"},
		"/components/filtertoolbar?status=Lost&order=bogus":                   {"12 of 12 invoices"},
		"/components/filterchipbar?q=pier&status=Paid":                        {"Search: pier", "Status: Paid", `href="/components/filterchipbar?q=pier"`},
		"/components/filterchipbar":                                           {"Status: Overdue", "Sort: Highest amount", "3 of 12 invoices"},
		"/components/filterchipbar?q=":                                        {"12 of 12 invoices"},
		"/components/filterrows":                                              {"Status is not Paid", "Amount is over 500", "5 of 12 invoices"},
		"/components/filterrows?field=amount&op=contains&value=5&field=customer&op=contains&value=cedar": {"Skipped", "2 of 12 invoices"},
		"/components/filterrows?field=customer&op=is&value=nobody":                                       {"No matching invoices", `href="/components/filterrows?field="`},
		"/components/filterrows?field=":                                                                  {"No conditions", "12 of 12 invoices"},
	} {
		mustContain(t, target, appBody(t, testApp, target), wants...)
	}
}

func TestFilterChipPostSwapsRegion(t *testing.T) {
	rec := serve(t, http.MethodPost, "/components/filterchipbar?status=Paid&order=newest")
	if rec.Code != http.StatusOK || rec.Header().Get("X-Gofastr-Push-State") != "/components/filterchipbar?status=Paid" {
		t.Fatalf("POST: %d push=%q", rec.Code, rec.Header().Get("X-Gofastr-Push-State"))
	}
	mustContain(t, "chip region", rec.Body.String(), "Status: Paid", "6 of 12 invoices")
	mustNotContain(t, "chip region", rec.Body.String(), "<main")
}

func TestFeedbackGuideQueryFilteringAndHighlight(t *testing.T) {
	testApp := newTestApp(t)
	slice := func(page, start, end string) string { return start + between(page, start, end) + end }
	p := appBody(t, testApp, "/components/entrylist?author=mina")
	list := slice(p, `id="guide-entry-list-ranked"`, "</ol>")
	mustContain(t, "entrylist author", p, "Active query filter: author=mina")
	mustContain(t, "entrylist author", list, `id="guide-entry-11"`)
	mustNotContain(t, "entrylist author", list, `id="guide-entry-12"`, `id="guide-entry-13"`)

	p = appBody(t, testApp, "/components/entrylist?topic=audit")
	list = slice(p, `id="guide-entry-list-ranked"`, "</ol>")
	mustContain(t, "entrylist topic", p, "Active query filter: topic=audit")
	mustContain(t, "entrylist topic", list, `id="guide-entry-13"`)
	mustNotContain(t, "entrylist topic", list, `id="guide-entry-11"`, `id="guide-entry-12"`)

	p = appBody(t, testApp, "/components/timeline?actor=mina")
	list = slice(p, `id="guide-timeline-deploy"`, "</ol>")
	mustContain(t, "timeline actor", p, "Filtering events by actor: mina")
	mustContain(t, "timeline actor", list, "Mina Chen")
	mustNotContain(t, "timeline actor", list, "Production rollout completed", "Canary paused for inspection", "Prior attempt aborted")

	p = appBody(t, testApp, "/components/commentthread?user=devon")
	mustContain(t, "commentthread", p, "Viewing participant: @devon")
	mustContain(t, "ct2", slice(p, `id="guide-comment-2"`, "</article>"), "Selected")
	mustNotContain(t, "ct1", slice(p, `id="guide-comment-1"`, "</article>"), "Selected")
}

func TestE2E_FilterGuides(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base := siteE2EServer(t)
	e2eRunVP(t, base, 320, 720, "/components/filtertoolbar",
		clickCSS(`#filter-toolbar-demo input[name="status"][value="Overdue"] + *`),
		setCSS(`#filter-toolbar-demo select[name="order"]`, "amount-desc"),
		clickCSS(`#filter-toolbar-demo button[type="submit"]`),
		waitFor(`location.search.includes('status=Overdue') && location.search.includes('order=amount-desc') && document.querySelector('#filter-toolbar-results tbody tr:first-child').textContent.includes('Studio K')`),
		chromedp.Navigate(base+"/components/filterchipbar?q=studio&status=Overdue&order=amount-desc"), pageReady(),
		waitFor(`document.querySelectorAll('#filter-chip-bar .fui-tag__dismiss').length === 3 && Array.from(document.querySelectorAll('#filter-chip-bar .fui-tag__dismiss')).every(link => { const target = getComputedStyle(link, '::after'); return parseFloat(target.width) >= 44 && parseFloat(target.height) >= 44; })`),
		clickCSS(`#filter-chip-bar a[aria-label*="Status"]`),
		waitFor(`!location.search.includes('status') && location.search.includes('q=studio') && document.querySelectorAll('#filter-chip-bar [data-cui-comp="ui-tag"]').length === 2 && !document.querySelector('#filter-chip-toolbar input[value="Overdue"]').checked`),
		clickCSS(`#filter-chip-bar .fui-filter-bar__clear`),
		waitFor(`location.search === '?q=' && !document.querySelector('#filter-chip-bar').children.length && document.querySelector('[data-cui-signal="invoice-filter-chips"]').textContent.includes('12 of 12 invoices')`),
		chromedp.Navigate(base+"/components/filterrows"), pageReady(),
		setCSS(`#invoice-conditions-2-v`, "1500"), clickCSS(`#filter-rows-toolbar button[type="submit"]`),
		waitFor(`location.search.includes('value=1500') && document.querySelector('#filter-rows-results').textContent.includes('2 of 12 invoices')`),
	)
}

func TestInvoiceGuideQueries(t *testing.T) {
	testApp := newTestApp(t)
	for query, want := range map[string]string{
		"": "invoice-bulk--selected--row--1048", "?q=north&status=Paid": "invoice-bulk--selected--row--1039",
		"?q=absent": "No matching invoices", "?selected=1048&selected=1048&selected=1047&selected=fake": "2 invoices · $1,725.00",
	} {
		live, _, found := strings.Cut(appBody(t, testApp, "/components/datatable"+query), `id="example"`)
		if !found || !strings.Contains(live, want) {
			t.Errorf("invoice guide %q: missing %q", query, want)
		}
	}
}

func TestE2E_InvoiceGuide(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	for _, width := range []int64{320, 390, 1280} {
		mustDo(t, ctx, chromedp.EmulateViewport(width, 844), chromedp.Navigate(base+"/components/datatable"), pageReady())
		layout := evalInto[struct{ Fits, Aligned, Columns bool }](t, ctx, `(() => {
			const table = document.querySelector('#invoice-table table');
			const rows = [...table.tBodies[0].rows];
			return {
				fits: document.documentElement.scrollWidth <= innerWidth && table.parentElement.scrollWidth <= table.parentElement.clientWidth,
				aligned: rows.length === 5 && rows.every(row => {
					const name = row.querySelector('a').getBoundingClientRect(), amount = row.querySelector('strong').getBoundingClientRect();
					return name.right < amount.left && (innerWidth > 500 || Math.abs(name.top - amount.top) < 5) && [...row.cells].every(c => c.scrollWidth <= c.clientWidth + 1);
				}),
				columns: table.tHead.getBoundingClientRect().width > 1
			};
		})()`)
		if !layout.Fits || !layout.Aligned || layout.Columns != (width == 1280) {
			t.Fatalf("%dpx invoice layout: %+v", width, layout)
		}
	}
	mustDo(t, ctx,
		clickCSS(`#invoice-table thead a[href*="sort=amount"]`), waitFor(`document.querySelector('#invoice-table tbody tr:first-child strong').textContent === '$85.00'`),
		clickCSS(`#invoice-table a[href*="p=2"]`), waitFor(`location.search.includes('p=2') && location.search.includes('sort=amount')`),
		chromedp.EmulateViewport(320, 710),
		clickCSS(`#invoice-table tbody tr:first-child a`), chromedp.WaitVisible(chromedp.CSS(`#invoice-detail`)),
		clickCSS(`#invoice-detail a`), chromedp.WaitVisible(chromedp.CSS(`#invoice-table a[aria-current="page"]`)),
		waitFor(`location.search.includes('p=2') && location.search.includes('sort=amount')`),
		clickCSS(`#invoice-table tbody tr:first-child label`), clickCSS(`#invoice-table tbody tr:nth-child(2) label`), clickCSS(`#invoice-bulk button`),
		waitFor(`document.querySelector('#invoice-review')?.textContent.includes('2 invoices')`),
		clickCSS(`#invoice-review a`), clickCSS(`#invoice-filters summary`),
		setCSS(`#invoice-filters select[name="status"]`, "Paid"), setCSS(`#invoice-filters select[name="order"]`, "amount-desc"),
		clickCSS(`#invoice-filters button[type="submit"]`), waitFor(`document.querySelector('#invoice-table tbody tr:first-child #invoice-bulk--selected--row--1039') !== null`),
		setCSS(`#invoice-filters input[name="q"]`, "absent"), clickCSS(`#invoice-filters summary`), clickCSS(`#invoice-filters button[type="submit"]`),
		clickCSS(`#invoice-table [data-cui-comp="ui-empty-state"] a`),
		waitFor(`!location.search && document.querySelector('#invoice-bulk--selected--row--1048') !== null`),
	)
}

func renderListGuide(guide func(context.Context) render.HTML, query string) string {
	return string(guide(app.WithRequest(context.Background(), httptest.NewRequest("GET", "/components/x"+query, nil))))
}

func TestPagerKeepsStatus(t *testing.T) {
	for query, wants := range map[string][]string{
		"":                       {"1–4 of 12", `aria-current="page" href="?page=1"`, `href="?page=2"`},
		"?status=Paid&page=2":    {"5–6 of 6", `href="?page=1&amp;status=Paid"`, "Rowan Labs"},
		"?page=99":               {"9–12 of 12"},
		"?status=bogus&page=abc": {"1–4 of 12"},
	} {
		mustContain(t, "pagination "+query, renderListGuide(guidePagination, query), wants...)
	}
}

func TestMarkPaidAndRestore(t *testing.T) {
	start := renderListGuide(guideSelection, "")
	if strings.Count(start, `id="mark-paid-`) != 6 || strings.Contains(start, `id="paid-receipt"`) {
		t.Fatal("selection start: want 6 unpaid rows and no receipt")
	}
	marked := renderListGuide(guideSelection, "?paid=1046&paid=1042&paid=1046&paid=1047&paid=fake")
	mustContain(t, "selection marked", marked, "2 invoices marked paid", "$2,570.50 collected", `value="1046"`, `href="/components/selection"`)
	if strings.Count(marked, `id="mark-paid-`) != 4 || strings.Contains(marked, "mark-paid-1046") {
		t.Error("selection marked: 1046 and 1042 should leave unpaid rows")
	}
	mustContain(t, "selection all paid", renderListGuide(guideSelection, "?paid=1048&paid=1046&paid=1045&paid=1043&paid=1042&paid=1038"), "Every invoice is paid")
}

func TestColumnPickerDrivesTable(t *testing.T) {
	for query, want := range map[string]string{
		"": "Customer Invoice Due date Amount", "?col=amount&col=bogus&col=amount&col=status": "Customer Amount Status", "?col=": "Customer",
	} {
		head := between(renderListGuide(guideColumnPicker, query), "<thead", "</thead>")
		var headers []string
		for _, cell := range strings.Split(head, "</th>")[:max(0, strings.Count(head, "</th>"))] {
			headers = append(headers, strings.TrimSpace(cell[strings.LastIndex(cell, ">")+1:]))
		}
		if strings.Join(headers, " ") != want {
			t.Errorf("columns %q: headers %q, want %q", query, headers, want)
		}
	}
	mustContain(t, "column links", renderListGuide(guideColumnPicker, ""),
		`href="/components/columnpicker?col=due&amp;col=number&amp;col=amount"`,
		`href="/components/columnpicker?col=number&amp;col=due&amp;col=amount&amp;col=status"`)
}

func TestE2E_ListGuides(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	fits := func(path string, width int64) {
		mustDo(t, ctx, chromedp.EmulateViewport(width, 760), chromedp.Navigate(base+path), pageReady())
		if !evalBool(t, ctx, `(() => {
			const article = document.getElementById('docs-article'), s = article && getComputedStyle(article.parentElement);
			const focusRoom = !article || getComputedStyle(article).overflowX === 'visible' && (innerWidth >= 900 || (parseFloat(s.paddingLeft) >= 4 && parseFloat(s.paddingRight) >= 4));
			return focusRoom && document.documentElement.scrollWidth <= innerWidth &&
				(document.querySelector('#example table').tHead.getBoundingClientRect().width > 1) === (innerWidth === 1280) &&
				[...document.querySelectorAll('[data-cui-comp="ui-data-table"] .fui-data-table__scroll')].every(b => b.scrollWidth <= b.clientWidth);
		})()`) {
			t.Fatalf("%s overflows, clips focus rings, or uses wrong table layout at %dpx", path, width)
		}
	}
	checkLedger := func(width int64) {
		if width > 500 {
			return
		}
		if !evalBool(t, ctx, `(() => {
			const rows = [...document.querySelectorAll('#example tbody tr')];
			return rows.length > 1 && rows.every(row => {
				const n = row.querySelector('th').getBoundingClientRect(), num = row.querySelector('.is-phone-subtitle').getBoundingClientRect();
				const badge = row.querySelector('.fui-badge').getBoundingClientRect(), price = row.querySelector('strong').getBoundingClientRect();
				return Math.abs(n.top - price.top) < 3 && Math.abs(num.top - badge.top) < 3 && Math.abs(badge.right - price.right) < 1 && price.bottom <= badge.top && [...row.cells].every(c => c.scrollWidth <= c.clientWidth + 1);
			});
		})()`) {
			t.Fatalf("%dpx: misaligned ledger row", width)
		}
	}
	for _, width := range []int64{320, 390, 444, 1280} {
		fits("/components/pagination", width)
		checkLedger(width)
		mustDo(t, ctx,
			clickCSS(`[data-cui-comp="ui-segmented-links"] a[href$="status=Paid"]`), waitFor(`location.search === '?status=Paid' && document.querySelectorAll('#pager-invoices tbody tr').length === 4`),
			clickCSS(`#pager-invoices .pagination a[href="?page=2&status=Paid"]`), waitFor(`location.search === '?page=2&status=Paid' && document.querySelector('#pager-invoices tbody').textContent.includes('Rowan Labs')`),
		)
		fits("/components/selection", width)
		checkLedger(width)
		mustDo(t, ctx,
			clickCSS(`#paid-invoices tbody tr:first-child label`), clickCSS(`#paid-invoices tbody tr:nth-child(2) label`), clickCSS(`#mark-paid button[type="submit"]`),
			waitFor(`document.querySelector('#paid-receipt')?.textContent.includes('2 invoices marked paid') && document.querySelectorAll('#paid-invoices tbody tr').length === 4`),
			clickCSS(`#paid-invoices tbody tr:first-child label`), clickCSS(`#mark-paid button[type="submit"]`),
			waitFor(`document.querySelector('#paid-receipt')?.textContent.includes('3 invoices marked paid') && document.querySelectorAll('#paid-invoices tbody tr').length === 3`),
			clickCSS(`#paid-receipt a`), waitFor(`!location.search && !document.querySelector('#paid-receipt') && document.querySelectorAll('#paid-invoices tbody tr').length === 6`),
		)
		if width == 1280 {
			mustDo(t, ctx,
				clickCSS(`#paid-invoices thead input[data-hui-table-select-all="paid"]`), waitFor(`document.querySelector('#paid-selection .fui-selection__count')?.textContent.trim() === '6 selected'`),
				clickCSS(`#mark-paid button[type="submit"]`), waitFor(`document.querySelector('#paid-invoices')?.textContent.includes('Every invoice is paid')`),
				clickCSS(`#paid-receipt a`), waitFor(`!location.search && document.querySelectorAll('#paid-invoices tbody tr').length === 6`),
				clickCSS(`#avatar-selection label:has(#avatar-invite--member--item--ada)`), clickCSS(`#avatar-selection label:has(#avatar-invite--member--item--grace)`),
				waitFor(`document.querySelector('#avatar-invite')?.textContent.includes('2 reviewers selected')`),
				clickCSS(`#avatar-invite button[type="reset"]`), waitFor(`document.querySelector('#avatar-selection .fui-selection__bar').offsetParent === null`),
			)
		}
		fits("/components/columnpicker", width)
		mustDo(t, ctx,
			clickCSS(`#invoice-columns summary`), clickCSS(`#invoice-columns a[href$="col=status"]`),
			waitFor(`document.querySelector('#column-invoices thead').textContent.includes('Status') && document.querySelector('#column-invoices tbody .is-phone-meta') !== null`),
			waitFor(`innerWidth > 500 || [...document.querySelectorAll('#column-invoices tbody tr')].every(row => { const r = document.createRange(); r.selectNodeContents(row.querySelector('.is-phone-subtitle')); const c = row.querySelector('th').getBoundingClientRect(), a = row.querySelector('strong').getBoundingClientRect(), b = row.querySelector('.fui-badge').getBoundingClientRect(); return Math.abs(c.left - r.getBoundingClientRect().left) < 1 && Math.abs(c.top - a.top) < 3 && Math.abs(a.right - b.right) < 1; })`),
		)
	}
}

func TestSuggestionsPostCatalogRows(t *testing.T) {
	site := newTestApp(t)
	for query, want := range map[string][]string{
		`{"q":"date picker"}`: {`href="/components/datepicker"`, `class="fui-global-search__option"`, `id="component-search-listbox-opt-0"`, `href="/components/searchresults?q=date+picker"`},
		`{"q":"zzzz"}`:        {"No components match", `aria-disabled="true"`},
		`{}`:                  {"View all matches (" + strconv.Itoa(len(catalogMatches(""))) + ")"},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, suggestionsPath, strings.NewReader(query))
		req.Header.Set("Content-Type", "application/json")
		site.Router().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST %s: %d", query, rec.Code)
		}
		mustContain(t, query, rec.Body.String(), want...)
	}
}

func TestSuggestionRequestValidation(t *testing.T) {
	for payload, want := range map[string]int{`{"q":"date"}{}`: http.StatusBadRequest, `{"q":"` + strings.Repeat("a", 4096) + `"}`: http.StatusRequestEntityTooLarge} {
		rec := httptest.NewRecorder()
		serveComponentSuggestions(rec, httptest.NewRequest(http.MethodPost, suggestionsPath, strings.NewReader(payload)))
		if rec.Code != want {
			t.Errorf("%d-byte payload: got %d, want %d", len(payload), rec.Code, want)
		}
	}
}

func TestCatalogResultsPageAndEmpty(t *testing.T) {
	for query, want := range map[string][]string{
		"?q=date": {"DatePicker", "DateField", "results for “date”"}, "?q=zzzz": {"No pages match “zzzz”"},
		"?page=2": {`href="/components/` + componentGroups[0].Entries[6].Slug + `"`, `aria-current="page"`}, "?q=search&page=9": {`href="/components/sortablelist"`},
	} {
		req := httptest.NewRequest(http.MethodGet, catalogSearchPath+query, nil)
		mustContain(t, query, string(guideSearchResults(app.WithRequest(context.Background(), req))), want...)
	}
	req := httptest.NewRequest(http.MethodGet, catalogSearchPath+"?page=2", nil)
	mustNotContain(t, "page 2", string(guideSearchResults(app.WithRequest(context.Background(), req))), `href="/components/`+componentGroups[0].Entries[0].Slug+`"`)
}

func TestHighlightMarksTheQuery(t *testing.T) {
	if seg := highlight("Pick a Date range", "date"); len(seg) != 3 || !seg[1].Hit || seg[1].Text != "Date" {
		t.Fatalf("highlight = %+v", seg)
	}
}

func TestSearchPaletteMountsAndLinksResolve(t *testing.T) {
	site := newTestApp(t)
	mounted := false
	for _, route := range site.Router().Routes() {
		mounted = mounted || strings.Contains(route.Pattern, searchGuidePalette)
	}
	if !mounted {
		t.Fatal("search guide palette widget has no routes")
	}
	mustContain(t, "palette trigger", string(guideCommandPalette(context.Background())),
		`data-cui-open="`+searchGuidePalette+`"`, `data-hui-shortcut-click="Mod+/"`, `href="`+catalogSearchPath+`"`)
	for _, cmd := range searchPalette().Commands {
		if rec := appServe(site, http.MethodGet, cmd.Href); rec.Code != http.StatusOK {
			t.Errorf("%s: got %d", cmd.Href, rec.Code)
		}
	}
}

func newDemoCookieSender(router http.Handler) func(method, target, payload string) *httptest.ResponseRecorder {
	var cookie *http.Cookie
	return func(method, target, payload string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, strings.NewReader(payload))
		if payload != "" {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		for _, got := range rec.Result().Cookies() {
			if got.Name == demoCookieName {
				cookie = got
			}
		}
		return rec
	}
}

func TestSortableMoveRenewsVersion(t *testing.T) {
	send := newDemoCookieSender(setupServer().Router())
	const hdr = "X-Gofastr-Sortable-Version"
	for i, m := range []struct{ order, ver, next string }{{"k2,k1", "v1", "v2"}, {"k1,k2", "v2", "v3"}, {"k2,k1", "v3", "v4"}} {
		if rec := send(http.MethodPost, "/__site/sortable/move", "container=todo&order="+m.order+"&version="+m.ver); rec.Code != http.StatusNoContent || rec.Header().Get(hdr) != m.next {
			t.Fatalf("move %d: %d %q, want 204 %q", i+1, rec.Code, rec.Header().Get(hdr), m.next)
		}
	}
	if rec := send(http.MethodPost, "/__site/sortable/move", "container=todo&order=k1,k2&version=v1"); rec.Code != http.StatusConflict || rec.Header().Get(hdr) != "" {
		t.Fatalf("stale move: %d %q", rec.Code, rec.Header().Get(hdr))
	}
	rec := send(http.MethodGet, "/__site/sortable/conflict?container=todo", "")
	if rec.Code != http.StatusOK || rec.Header().Get(hdr) != "v4" {
		t.Fatalf("conflict refresh: %d %q", rec.Code, rec.Header().Get(hdr))
	}
	if b := rec.Body.String(); strings.Index(b, `data-hui-sort-key="k2"`) > strings.Index(b, `data-hui-sort-key="k1"`) {
		t.Fatalf("conflict refresh rows not k2,k1: %s", b)
	}
}

func TestRecordsExamplesUseDemoFrame(t *testing.T) {
	t.Parallel()
	for _, tc := range [][2]string{
		{"/components/entrylist", `id="guide-entry-list-ranked"`},
		{"/components/timeline", `id="guide-timeline-deploy"`},
		{"/components/commentthread", `id="guide-comment-thread"`},
	} {
		page := body(t, tc[0])
		at := strings.Index(page, tc[1])
		if at < 0 {
			t.Fatalf("%s: missing %s", tc[0], tc[1])
		}
		mustContain(t, tc[0]+": the frame before "+tc[1], page[max(0, at-200):at], `fui-box fui-box--pad-lg fui-box--outlined`)
	}
}

func TestGuideLayouts(t *testing.T) {
	skipShort(t)
	base := siteE2EServer(t)
	const contrast = `
		document.querySelector('.fui-selection__body input[type=checkbox]:not([data-hui-table-select-all])').click();
		const bar = document.querySelector('.fui-selection__bar'), button = bar.querySelector('button[type=submit]');
		const canvas = document.createElement('canvas').getContext('2d', {willReadFrequently: true});
		const luminance = (color) => {
			canvas.fillStyle = color;
			canvas.fillRect(0, 0, 1, 1);
			const [r, g, b] = [...canvas.getImageData(0, 0, 1, 1).data].map(v => (v /= 255) <= 0.04045 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4);
			return 0.2126 * r + 0.7152 * g + 0.0722 * b;
		};
		const ratio = (a, b) => { const [x, y] = [luminance(a), luminance(b)]; return (Math.max(x, y) + 0.05) / (Math.min(x, y) + 0.05); };
		return ['dark', 'light'].every(scheme => {
			document.documentElement.setAttribute('data-color-scheme', scheme);
			for (const transition of button.getAnimations()) transition.finish();
			const style = getComputedStyle(button);
			return button.offsetWidth && ratio(style.backgroundColor, getComputedStyle(bar).backgroundColor) >= 3 && ratio(style.backgroundColor, style.color) >= 4.5;
		});`
	for _, tc := range []struct{ slug, check string }{
		{"selection", contrast},
		{"datatable", contrast},
		{"container", `
			const root = document.querySelector('[data-hui-resizable]');
			root.style.width = '140px';
			root.dir = 'rtl';
			return [...root.querySelectorAll('[data-hui-resizable-preset]')].every(preset => {
				preset.scrollIntoView({block: 'center'});
				const r = preset.getBoundingClientRect();
				if (!preset.contains(document.elementFromPoint(r.x + r.width/2, r.y + r.height/2))) return false;
				preset.click();
				const active = root.querySelectorAll('[data-hui-resizable-preset][aria-pressed=true]');
				return active.length === 1 && active[0] === preset;
			});`},
		{"formframe", `
			const root = document.querySelector('#guide-formframe-resizable');
			root.closest('[data-hui-fullscreen]')?.querySelector('[data-hui-fullscreen-trigger]').click();
			const columns = (preset) => {
				root.querySelector('[data-hui-resizable-preset="' + preset + '"]').click();
				return getComputedStyle(root.querySelector('.fui-form-frame__columns')).gridTemplateColumns.split(' ').length;
			};
			return columns(820) === 2 && columns(640) === 1;`},
		{"grid", `
			const example = document.querySelector('#auto-fill'), grid = example.querySelector('.fui-grid');
			return example.innerText.includes('14rem minimum') && [[688,3], [687,2], [456,2], [455,1]].every(([width, count]) => {
				grid.style.width = width + 'px';
				return getComputedStyle(grid).gridTemplateColumns.split(' ').length === count;
			});`},
		{"tabnav", `const nav = document.querySelector('.fui-tab-nav-row .fui-tab-nav'); return nav.scrollHeight === nav.clientHeight;`},
	} {
		t.Run(tc.slug, func(t *testing.T) {
			ctx := siteBrowserCtx(t)
			mustDo(t, ctx, chromedp.EmulateViewport(1280, 900), chromedp.Navigate(base+"/components/"+tc.slug), pageReady())
			if !evalBool(t, ctx, "(()=>{"+tc.check+"})()") {
				t.Errorf("%s guide layout check failed", tc.slug)
			}
		})
	}
}

//gofastr:test-reads examples/site/guide_inputs.go examples/site/guide_choices.go examples/site/guide_forms.go examples/site/guide_layout.go examples/site/guide_navigation.go examples/site/guide_feedback.go examples/site/guide_media.go examples/site/guide_recipes.go examples/site/guide_search.go examples/site/guide_filters.go examples/site/guide_lists.go examples/site/guide_sortable.go examples/site/headless_examples.go examples/site/components.go examples/site/component_index.go examples/site/canvas_latency.go examples/site/canvas_pages.go examples/site/screen_canvas.go examples/site/workflow.go examples/site/screen_workflow.go
func TestGuideSourcesArchiveMatchesGoFiles(t *testing.T) {
	want, err := guidesgen.Extract(".")
	if err != nil {
		t.Fatal(err)
	}
	got := guideSources()
	if !maps.Equal(got, want) {
		t.Fatalf("guide_sources.json.gz does not match parsed Go declarations (got %d decls, want %d decls); run: go generate ./examples/site", len(got), len(want))
	}
}
