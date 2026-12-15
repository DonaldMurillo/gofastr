package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/testkit/axetest"
)

func TestHeadlessCatalogCoversEverySpec(t *testing.T) {
	seen := make(map[string]int)
	for _, group := range headlessGroups {
		for _, spec := range group.Specs {
			seen[spec.Name]++
		}
	}
	all := headless.Specs()
	if len(seen) != len(all) {
		t.Fatalf("headlessGroups has %d unique specs, want %d", len(seen), len(all))
	}
	for _, spec := range all {
		if seen[spec.Name] != 1 {
			t.Errorf("headless spec %q appears %d times in headlessGroups, want 1", spec.Name, seen[spec.Name])
		}
	}

	app := newTestApp(t)
	for _, spec := range all {
		path := headlessPath(spec.Name)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Host = "localhost:8083"
		app.Router().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: got %d, want 200", path, rec.Code)
		}
		page := rec.Body.String()
		if strings.Count(page, "<h1") != 1 {
			t.Errorf("%s: expected exactly 1 <h1>", path)
		}
		for _, anchor := range []string{"usage", "reference"} {
			if !strings.Contains(page, `id="`+anchor+`"`) {
				t.Errorf("%s: missing section #%s", path, anchor)
			}
		}
	}
}

func TestHeadlessIndexFilters(t *testing.T) {
	index := body(t, "/headless/")
	for _, want := range []string{"Headless primitives", "Forms and inputs", "Search, lists and tables", "/headless/?group=data"} {
		if !strings.Contains(index, want) {
			t.Errorf("/headless/: missing %q", want)
		}
	}
	filtered := body(t, "/headless/?group=data")
	for _, want := range []string{"headless.Selection", "headless.SelectionItem", "headless.Table", "/headless/selection"} {
		if !strings.Contains(filtered, want) {
			t.Errorf("/headless/?group=data: missing %q", want)
		}
	}
	searched := body(t, "/headless/?q=selection-signal")
	if !strings.Contains(searched, "/headless/selection") {
		t.Errorf("/headless/?q=selection-signal: expected Selection primitive match by hook")
	}
	empty := body(t, "/headless/?q=zzzznotaprimitive")
	if !strings.Contains(empty, "No matching primitives") {
		t.Errorf("/headless/?q=zzzznotaprimitive: expected empty state")
	}
}

func TestHeadlessAndComponentCrossLinks(t *testing.T) {
	btn := headlessButtonExample(`<svg viewBox="0 0 16 16"></svg>`)
	if !strings.Contains(string(btn), `type="button"`) || !strings.Contains(string(btn), `target="_blank"`) || !strings.Contains(string(btn), `rel="noopener noreferrer"`) {
		t.Fatalf("compiled headlessButtonExample missing expected button/external anchor markup:\n%s", btn)
	}
	cp := headlessCopyButtonExample()
	if !strings.Contains(string(cp), `data-hui-copy-target="install-cmd"`) || !strings.Contains(string(cp), `data-hui-copy-label=""`) {
		t.Fatalf("compiled headlessCopyButtonExample missing expected hooks:\n%s", cp)
	}
	fld := headlessFieldExample()
	if !strings.Contains(string(fld), `aria-describedby="custom-domain-error custom-domain-hint"`) || !strings.Contains(string(fld), `data-hui-field-error=""`) {
		t.Fatalf("compiled headlessFieldExample missing expected wiring:\n%s", fld)
	}
	inp := headlessInputExample()
	if !strings.Contains(string(inp), `name="workspace_slug"`) || !strings.Contains(string(inp), `min="1"`) {
		t.Fatalf("compiled headlessInputExample missing expected attributes:\n%s", inp)
	}
	tx := headlessTextareaExample()
	if !strings.Contains(string(tx), `data-cui-autogrow=""`) || !strings.Contains(string(tx), `data-hui-json="Enter valid JSON"`) {
		t.Fatalf("compiled headlessTextareaExample missing expected hooks:\n%s", tx)
	}
	pw := headlessPasswordExample()
	if !strings.Contains(string(pw), `data-hui-reveal=""`) || !strings.Contains(string(pw), `data-hui-password=""`) {
		t.Fatalf("compiled headlessPasswordExample missing expected hooks:\n%s", pw)
	}
	otp := headlessOneTimeCodeExample()
	if !strings.Contains(string(otp), `data-hui-otp=""`) || !strings.Contains(string(otp), `data-hui-otp-cell="0"`) || !strings.Contains(string(otp), `data-hui-otp-input=""`) {
		t.Fatalf("compiled headlessOneTimeCodeExample missing expected hooks:\n%s", otp)
	}
	ni := headlessNumberInputExample()
	if !strings.Contains(string(ni), `data-hui-number-input-decrement=""`) || !strings.Contains(string(ni), `data-hui-number-input-for="worker-replicas"`) {
		t.Fatalf("compiled headlessNumberInputExample missing expected hooks:\n%s", ni)
	}
	ig := headlessInputGroupExample()
	if !strings.Contains(string(ig), `class="my-input-group"`) || !strings.Contains(string(ig), `aria-hidden="true"`) {
		t.Fatalf("compiled headlessInputGroupExample missing expected structure:\n%s", ig)
	}
	ctr := headlessCounterExample()
	if !strings.Contains(string(ctr), `data-hui-counter-value="4"`) || !strings.Contains(string(ctr), `data-hui-counter-animate=""`) {
		t.Fatalf("compiled headlessCounterExample missing expected hooks:\n%s", ctr)
	}
	ch := headlessChoiceExample()
	if !strings.Contains(string(ch), `data-hui-choice=""`) || !strings.Contains(string(ch), `name="weekly_digest"`) || !strings.Contains(string(ch), `type="radio"`) {
		t.Fatalf("compiled headlessChoiceExample missing expected hooks:\n%s", ch)
	}
	grp := headlessGroupExample()
	if !strings.Contains(string(grp), `<fieldset`) || !strings.Contains(string(grp), `data-required=""`) {
		t.Fatalf("compiled headlessGroupExample missing expected structure:\n%s", grp)
	}
	sw := headlessSwitchExample()
	if !strings.Contains(string(sw), `role="switch"`) || !strings.Contains(string(sw), `data-hui-choice=""`) {
		t.Fatalf("compiled headlessSwitchExample missing expected hooks:\n%s", sw)
	}
	sl := headlessSelectExample()
	if !strings.Contains(string(sl), `<select`) || !strings.Contains(string(sl), `name="role"`) {
		t.Fatalf("compiled headlessSelectExample missing expected markup:\n%s", sl)
	}
	ms := headlessMultiSelectExample()
	if !strings.Contains(string(ms), `data-hui-multiselect=""`) || !strings.Contains(string(ms), `data-hui-multiselect-chips=""`) {
		t.Fatalf("compiled headlessMultiSelectExample missing expected hooks:\n%s", ms)
	}
	ti := headlessTagInputExample()
	if !strings.Contains(string(ti), `data-hui-tag-input="keywords"`) || !strings.Contains(string(ti), `data-hui-tag-input-maxlength="24"`) {
		t.Fatalf("compiled headlessTagInputExample missing expected hooks:\n%s", ti)
	}
	sld := headlessSliderExample()
	if !strings.Contains(string(sld), `data-hui-slider=""`) || !strings.Contains(string(sld), `data-hui-slider-output=""`) {
		t.Fatalf("compiled headlessSliderExample missing expected hooks:\n%s", sld)
	}
	rng := headlessRangeSliderExample()
	if !strings.Contains(string(rng), `data-hui-range-slider=""`) || !strings.Contains(string(rng), `data-hui-range-slider-low=""`) {
		t.Fatalf("compiled headlessRangeSliderExample missing expected hooks:\n%s", rng)
	}
	rt := headlessRatingExample()
	if !strings.Contains(string(rt), `role="radiogroup"`) || !strings.Contains(string(rt), `name="score"`) {
		t.Fatalf("compiled headlessRatingExample missing expected structure:\n%s", rt)
	}
	clr := headlessColorExample()
	if !strings.Contains(string(clr), `data-hui-color=""`) || !strings.Contains(string(clr), `data-hui-affix-swatch=""`) {
		t.Fatalf("compiled headlessColorExample missing expected hooks:\n%s", clr)
	}
	dp := headlessDatePickerExample()
	if !strings.Contains(string(dp), `data-hui-datepicker=""`) || !strings.Contains(string(dp), `data-hui-datepicker-range-mode=""`) {
		t.Fatalf("compiled headlessDatePickerExample missing expected hooks:\n%s", dp)
	}
	dpm := headlessDatePickerMonthExample("2026-12")
	if !strings.Contains(string(dpm), `data-hui-datepicker-grid="2026-12"`) || !strings.Contains(string(dpm), `2026-12-01`) {
		t.Fatalf("compiled headlessDatePickerMonthExample missing expected markup:\n%s", dpm)
	}
	frm := headlessFormExample(headlessValidationSummaryExample(), headlessFieldsetExample(`<input name="x">`), `<button type="submit">Save</button>`)
	if !strings.Contains(string(frm), `data-hui-form-errors=""`) || !strings.Contains(string(frm), `data-hui-leave-guard=""`) || !strings.Contains(string(frm), `role="alert"`) {
		t.Fatalf("compiled headlessForm/Fieldset/ValidationSummary examples missing expected hooks:\n%s", frm)
	}
	cf := headlessConditionalFieldExample(`<input name="host">`)
	if !strings.Contains(string(cf), `data-hui-when="deploy_target"`) || !strings.Contains(string(cf), `data-hui-when-in=`) {
		t.Fatalf("compiled headlessConditionalFieldExample missing expected hooks:\n%s", cf)
	}
	rep := headlessRepeaterExample([]headless.RepeaterItem{{Fields: []render.HTML{`<input name="h[0]">`}}})
	if !strings.Contains(string(rep), `data-hui-repeater="headers"`) || !strings.Contains(string(rep), `data-cui-rpc="/island/headers?op=add"`) {
		t.Fatalf("compiled headlessRepeaterExample missing expected hooks:\n%s", rep)
	}
	fu := headlessFileUploadExample()
	if !strings.Contains(string(fu), `data-hui-drop-input="release-logs"`) || !strings.Contains(string(fu), `data-hui-drop-list=""`) {
		t.Fatalf("compiled headlessFileUploadExample missing expected hooks:\n%s", fu)
	}
	swz := headlessStepWizardExample(`<input name="slug">`, `<div role="alert">err</div>`)
	if !strings.Contains(string(swz), `data-hui-step-wizard=""`) || !strings.Contains(string(swz), `data-hui-form-errors=""`) {
		t.Fatalf("compiled headlessStepWizardExample missing expected hooks:\n%s", swz)
	}
	stp := headlessStepsExample()
	if !strings.Contains(string(stp), `aria-current="step"`) || !strings.Contains(string(stp), `data-state="done"`) {
		t.Fatalf("compiled headlessStepsExample missing expected markup:\n%s", stp)
	}
	if s := string(headlessContainerExample(`<p>hi</p>`)); !strings.Contains(s, `my-container--sm`) || !strings.Contains(s, `<section`) {
		t.Fatalf("compiled headlessContainerExample missing expected markup:\n%s", s)
	}
	if s := string(headlessStackExample(`<p>a</p>`, `<p>b</p>`)); !strings.Contains(s, `my-stack--gap-lg`) || !strings.Contains(s, `my-stack--align-start`) {
		t.Fatalf("compiled headlessStackExample missing expected markup:\n%s", s)
	}
	if s := string(headlessClusterExample(`<span>a</span>`, `<span>b</span>`, `<span>c</span>`)); !strings.Contains(s, `my-cluster--between`) {
		t.Fatalf("compiled headlessClusterExample missing expected markup:\n%s", s)
	}
	if s := string(headlessGridExample(`<div>a</div>`, `<div>b</div>`)); !strings.Contains(s, `my-grid--min-md`) || !strings.Contains(s, `my-grid--gap-lg`) {
		t.Fatalf("compiled headlessGridExample missing expected markup:\n%s", s)
	}
	if s := string(headlessSectionExample(`<p>body</p>`, `<button>Add</button>`)); !strings.Contains(s, `aria-labelledby="webhooks-title"`) {
		t.Fatalf("compiled headlessSectionExample missing expected markup:\n%s", s)
	}
	if s := string(headlessDividerExample()); !strings.Contains(s, `role="separator"`) || !strings.Contains(s, `aria-orientation="vertical"`) {
		t.Fatalf("compiled headlessDividerExample missing expected markup:\n%s", s)
	}
	if s := string(headlessSpacerExample()); !strings.Contains(s, `data-hui-grow="1"`) || !strings.Contains(s, `my-spacer--leader`) {
		t.Fatalf("compiled headlessSpacerExample missing expected markup:\n%s", s)
	}
	if s := string(headlessCardExample(`<span>v2</span>`, `<a href="/a">A</a>`, `<p>body</p>`)); !strings.Contains(s, `<article`) || !strings.Contains(s, `my-card__title-link`) {
		t.Fatalf("compiled headlessCardExample missing expected markup:\n%s", s)
	}
	if s := string(headlessPageHeaderExample(`<span>Active</span>`, `<button>Edit</button>`)); !strings.Contains(s, `<header`) || !strings.Contains(s, `my-page-header__title-row`) {
		t.Fatalf("compiled headlessPageHeaderExample missing expected markup:\n%s", s)
	}
	if s := string(headlessPaneHostExample(`<p>main</p>`, `<p>sec</p>`, `<p>ter</p>`)); !strings.Contains(s, `data-hui-panehost=""`) || !strings.Contains(s, `data-hui-pane-deeplink="pane"`) {
		t.Fatalf("compiled headlessPaneHostExample missing expected markup:\n%s", s)
	}
	if s := string(headlessBreadcrumbsExample()); !strings.Contains(s, `aria-current="page"`) || !strings.Contains(s, `my-crumbs__sep`) {
		t.Fatalf("compiled headlessBreadcrumbsExample missing expected markup:\n%s", s)
	}
	if s := string(headlessTabsExample(`<p>a</p>`, `<p>b</p>`)); !strings.Contains(s, `role="tablist"`) || !strings.Contains(s, `data-state="active"`) {
		t.Fatalf("compiled headlessTabsExample missing expected markup:\n%s", s)
	}
	if s := string(headlessTreeExample()); !strings.Contains(s, `role="tree"`) || !strings.Contains(s, `data-hui-tree=""`) {
		t.Fatalf("compiled headlessTreeExample missing expected markup:\n%s", s)
	}
	if s := string(headlessRailExample()); !strings.Contains(s, `data-hui-rail=""`) || !strings.Contains(s, `data-hui-rail-observe="#release-sections"`) {
		t.Fatalf("compiled headlessRailExample missing expected markup:\n%s", s)
	}
	if s := string(headlessTableOfContentsExample()); !strings.Contains(s, `data-hui-toc=""`) || !strings.Contains(s, `my-toc__item--nested`) {
		t.Fatalf("compiled headlessTableOfContentsExample missing expected markup:\n%s", s)
	}
	if s := string(headlessSidebarExample()); !strings.Contains(s, `data-hui-sidebar=""`) || !strings.Contains(s, `data-hui-sidebar-storage="app.sidebar.collapsed"`) {
		t.Fatalf("compiled headlessSidebarExample missing expected markup:\n%s", s)
	}
	if s := string(headlessSidebarRegionExample()); !strings.Contains(s, `my-sidebar-region`) || !strings.Contains(s, `aria-current="page"`) {
		t.Fatalf("compiled headlessSidebarRegionExample missing expected markup:\n%s", s)
	}
	if s := string(headlessSidebarDrawerTriggerExample()); !strings.Contains(s, `data-cui-open="app-nav-drawer"`) {
		t.Fatalf("compiled headlessSidebarDrawerTriggerExample missing expected markup:\n%s", s)
	}
	if s := string(headlessBackToTopExample()); !strings.Contains(s, `data-hui-back-to-top=""`) || !strings.Contains(s, `data-hui-back-to-top-target="main-content"`) {
		t.Fatalf("compiled headlessBackToTopExample missing expected markup:\n%s", s)
	}
	if s := string(headlessMenuExample()); !strings.Contains(s, `role="menu"`) || !strings.Contains(s, `my-menu__submenu`) {
		t.Fatalf("compiled headlessMenuExample missing expected markup:\n%s", s)
	}
	if s := string(headlessDisclosureExample(`<p>opts</p>`)); !strings.Contains(s, `data-hui-disclosure=""`) || !strings.Contains(s, `data-hui-disclosure-dismiss=""`) {
		t.Fatalf("compiled headlessDisclosureExample missing expected markup:\n%s", s)
	}
	if s := string(headlessTooltipExample(`<button type="button">Share</button>`)); !strings.Contains(s, `aria-describedby="copy-hint"`) || !strings.Contains(s, `role="tooltip"`) {
		t.Fatalf("compiled headlessTooltipExample missing expected markup:\n%s", s)
	}
	oa := headlessOptimisticActionExample(`<svg></svg>`, `<svg></svg>`)
	if !strings.Contains(string(oa), `data-hui-action-endpoint="/api/invoices/42/approve"`) || !strings.Contains(string(oa), `class="sr-only"`) {
		t.Fatalf("compiled headlessOptimisticActionExample missing expected hooks/classes:\n%s", oa)
	}
	ta := headlessToggleActionExample(`<svg></svg>`, `<svg></svg>`)
	if !strings.Contains(string(ta), `data-hui-action-untoggle="/api/items/42/unbookmark"`) || !strings.Contains(string(ta), `data-hui-action-group="billing-plan"`) || !strings.Contains(string(ta), `class="sr-only"`) {
		t.Fatalf("compiled headlessToggleActionExample missing expected hooks/classes:\n%s", ta)
	}
	sel := headlessSelectionExample(headlessSelectionItemExample("<span>AL</span>"), "<button>Invite</button>")
	if !strings.Contains(string(sel), `data-hui-selection-signal="selected-reviewers"`) || !strings.Contains(string(sel), `class="avatar-pick"`) {
		t.Fatalf("compiled headless examples did not render expected hooks/classes")
	}
	tb := headlessToolbarExample(`<input type="search">`, `<button>Sort</button>`, `<button>New</button>`)
	if !strings.Contains(string(tb), `id="records-toolbar"`) || !strings.Contains(string(tb), `data-cui-rpc="/island/records"`) || !strings.Contains(string(tb), `class="my-toolbar__spacer"`) {
		t.Fatalf("compiled headlessToolbarExample missing expected structure:\n%s", tb)
	}
	if got := string(headlessToolbarGroupExample(`<button>Name</button>`, `<button>Date</button>`)); !strings.Contains(got, `class="my-toolbar__label"`) {
		t.Fatalf("compiled headlessToolbarGroupExample missing label part:\n%s", got)
	}
	if got := string(headlessToolbarSpacerExample(`<span>A</span>`, `<span>B</span>`)); !strings.Contains(got, `class="my-toolbar__spacer"`) {
		t.Fatalf("compiled headlessToolbarSpacerExample missing spacer part:\n%s", got)
	}
	if got := string(headlessToolbarSearchExample(`<input type="search">`)); !strings.Contains(got, `data-cui-rpc-signal="records"`) {
		t.Fatalf("compiled headlessToolbarSearchExample missing signal:\n%s", got)
	}
	if got := string(headlessAlertExample(`<svg></svg>`, `<a href="/logs">Logs</a>`)); !strings.Contains(got, `role="alert"`) || !strings.Contains(got, `my-alert--danger`) {
		t.Fatalf("compiled headlessAlertExample missing role/variant:\n%s", got)
	}
	if got := string(headlessSystemBannerExample(`<a href="/status">Status</a>`)); !strings.Contains(got, `data-hui-system-offline=""`) || !strings.Contains(got, `data-hui-system-id="maint-2026-12"`) {
		t.Fatalf("compiled headlessSystemBannerExample missing hooks:\n%s", got)
	}
	if got := string(headlessToastExample()); !strings.Contains(got, `data-hui-toast=""`) || !strings.Contains(got, `data-hui-toast-ttl-ms="4000"`) {
		t.Fatalf("compiled headlessToastExample missing hooks:\n%s", got)
	}
	if got := string(headlessToastStackExample()); !strings.Contains(got, `data-cui-toast-stack="Notifications"`) || !strings.Contains(got, `data-hui-toast-max="4"`) {
		t.Fatalf("compiled headlessToastStackExample missing hooks:\n%s", got)
	}
	if got := string(headlessToastTemplateExample()); !strings.Contains(got, `data-hui-toast-template=""`) || !strings.Contains(got, `data-cui-comp="my-toast"`) {
		t.Fatalf("compiled headlessToastTemplateExample missing hooks:\n%s", got)
	}
	if got := string(headlessNotificationBellExample(`<svg></svg>`)); !strings.Contains(got, `data-hui-notification-bell=""`) || !strings.Contains(got, `data-cui-open="inbox-popover"`) {
		t.Fatalf("compiled headlessNotificationBellExample missing hooks:\n%s", got)
	}
	if got := string(headlessProgressExample()); !strings.Contains(got, `aria-labelledby="media-upload-label"`) || !strings.Contains(got, `aria-label="Rebuilding search index"`) {
		t.Fatalf("compiled headlessProgressExample missing progress markup:\n%s", got)
	}
	if got := string(headlessSpinnerExample()); !strings.Contains(got, `role="status"`) || !strings.Contains(got, `my-spinner__dots`) {
		t.Fatalf("compiled headlessSpinnerExample missing spinner markup:\n%s", got)
	}
	if got := string(headlessSkeletonExample()); !strings.Contains(got, `data-hui-lines="3"`) || !strings.Contains(got, `data-hui-skeleton-last=""`) {
		t.Fatalf("compiled headlessSkeletonExample missing hooks:\n%s", got)
	}
	if got := string(headlessEmptyStateExample(`<a href="/new">New</a>`)); !strings.Contains(got, `role="region"`) || !strings.Contains(got, `aria-labelledby="empty-webhooks-title"`) {
		t.Fatalf("compiled headlessEmptyStateExample missing region wiring:\n%s", got)
	}
	if got := string(headlessDetailListExample(`<span>Healthy</span>`)); !strings.Contains(got, `<dl`) || !strings.Contains(got, `my-details__term`) {
		t.Fatalf("compiled headlessDetailListExample missing dl markup:\n%s", got)
	}
	if got := string(headlessBadgeExample(`<svg></svg>`)); !strings.Contains(got, `id="status-healthy"`) || !strings.Contains(got, `aria-hidden="true"`) {
		t.Fatalf("compiled headlessBadgeExample missing badge markup:\n%s", got)
	}
	if got := string(headlessTagExample()); !strings.Contains(got, `data-cui-rpc="/islands/tags?dismiss=beta"`) || !strings.Contains(got, `my-tag__dismiss`) {
		t.Fatalf("compiled headlessTagExample missing dismiss wiring:\n%s", got)
	}
	if got := string(headlessTimelineExample(`<svg></svg>`)); !strings.Contains(got, `<ol`) || !strings.Contains(got, `datetime="2026-12-13T14:32:00Z"`) {
		t.Fatalf("compiled headlessTimelineExample missing timeline markup:\n%s", got)
	}
	if got := string(headlessJSONTreeExample()); !strings.Contains(got, `<details`) || !strings.Contains(got, `my-json__key`) {
		t.Fatalf("compiled headlessJSONTreeExample missing details tree markup:\n%s", got)
	}
	if got := string(headlessStatCardExample(`<svg></svg>`, `<button>Details</button>`)); !strings.Contains(got, `data-direction="up"`) || !strings.Contains(got, `my-stat__trend--up`) {
		t.Fatalf("compiled headlessStatCardExample missing trend variant:\n%s", got)
	}
	if got := string(headlessGalleryExample()); !strings.Contains(got, `data-cui-open="asset-viewer"`) || !strings.Contains(got, `data-fui-lightbox-group="release-shots"`) {
		t.Fatalf("compiled headlessGalleryExample missing lightbox wiring:\n%s", got)
	}
	if got := string(headlessLightboxViewerExample(`<svg></svg>`, `<svg></svg>`, `<svg></svg>`)); !strings.Contains(got, `data-hui-lightbox="asset-viewer"`) || !strings.Contains(got, `data-hui-lightbox-next="asset-viewer"`) {
		t.Fatalf("compiled headlessLightboxViewerExample missing viewer hooks:\n%s", got)
	}
	if got := string(headlessCarouselExample(`<p>1</p>`, `<p>2</p>`, `<p>3</p>`)); !strings.Contains(got, `data-hui-carousel=""`) || !strings.Contains(got, `data-hui-carousel-rotate-ms="6000"`) {
		t.Fatalf("compiled headlessCarouselExample missing carousel hooks:\n%s", got)
	}
	if got := string(headlessFieldRowExample(`<div>A</div>`, `<div>B</div>`)); !strings.Contains(got, `class="my-field-row"`) {
		t.Fatalf("compiled headlessFieldRowExample missing class:\n%s", got)
	}
	if got := string(headlessComboboxExample()); !strings.Contains(got, `data-hui-combobox=""`) || !strings.Contains(got, `action="/search"`) {
		t.Fatalf("compiled headlessComboboxExample missing combobox hooks:\n%s", got)
	}
	if got := string(headlessComboboxRowsExample()); !strings.Contains(got, `role="option"`) || !strings.Contains(got, `my-combobox__meta`) {
		t.Fatalf("compiled headlessComboboxRowsExample missing option rows:\n%s", got)
	}
	if got := string(headlessTableExample()); !strings.Contains(got, `data-hui-table=""`) || !strings.Contains(got, `data-hui-table-select-all="invoice_id"`) {
		t.Fatalf("compiled headlessTableExample missing table hooks:\n%s", got)
	}
	if got := string(headlessPaginationExample()); !strings.Contains(got, `aria-current="page"`) || !strings.Contains(got, `my-pagination__gap`) {
		t.Fatalf("compiled headlessPaginationExample missing pagination markup:\n%s", got)
	}
	if got := string(headlessSortableListExample()); !strings.Contains(got, `data-hui-sortable=""`) || !strings.Contains(got, `data-hui-sortable-conflict="/api/backlog/rows"`) {
		t.Fatalf("compiled headlessSortableListExample missing sortable hooks:\n%s", got)
	}
	if got := string(headlessSortableItemsExample()); !strings.Contains(got, `data-hui-sort-key="task-2"`) || !strings.Contains(got, `my-sortable__grip`) {
		t.Fatalf("compiled headlessSortableItemsExample missing sortable fragment markup:\n%s", got)
	}
	for _, spec := range headless.Specs() {
		if guide, ok := headlessGuides[spec.Name]; !ok || len(guide.Source) == 0 {
			t.Errorf("headless spec %q missing compiled headlessGuides entry", spec.Name)
		}
	}
	pretty := formatHeadlessHTML(`<div><div><form id="bulk"></form></div><div><p>rows</p></div></div>`)
	wantHTML := "<div>\n  <div>\n    <form id=\"bulk\"></form>\n  </div>\n  <div>\n    <p>rows</p>\n  </div>\n</div>"
	if pretty != wantHTML {
		t.Fatalf("formatHeadlessHTML:\ngot:\n%s\nwant:\n%s", pretty, wantHTML)
	}
	spec, _ := headless.SpecOf("Combobox")
	starter := starterClassesCode(spec)
	if !strings.Contains(starter, "headless.PartRoot:  ") {
		t.Fatalf("starterClassesCode not gofmt-aligned:\n%s", starter)
	}
	for specName, want := range map[string][]string{
		"Button":               {"headlessButtonExample", `href="/components/button"`, `href="/components/link"`},
		"CopyButton":           {"headlessCopyButtonExample", `href="/components/copybutton"`, "data-hui-copy-target"},
		"Field":                {"headlessFieldExample", `href="/components/textfield"`, "data-hui-field-error"},
		"Input":                {"headlessInputExample", `href="/components/textfield"`, `href="/components/searchinput"`, `href="/components/numberfield"`, "InputProps", "workspace_slug"},
		"Textarea":             {"headlessTextareaExample", `href="/components/textarea"`, "TextareaProps", "data-hui-json"},
		"Password":             {"headlessPasswordExample", `href="/components/passwordinput"`, "PasswordProps", "data-hui-reveal"},
		"OneTimeCode":          {"headlessOneTimeCodeExample", `href="/components/onetimecode"`, "OneTimeCodeProps", "data-hui-otp"},
		"NumberInput":          {"headlessNumberInputExample", `href="/components/numberinput"`, "NumberInputProps", "data-hui-number-input-decrement"},
		"InputGroup":           {"headlessInputGroupExample", `href="/components/inputgroup"`, "InputGroupProps", "my-input-group"},
		"Counter":              {"headlessCounterExample", `href="/components/counter"`, `href="/components/animatedcounter"`, "CounterProps", "data-hui-counter-value"},
		"Choice":               {"headlessChoiceExample", `href="/components/checkbox"`, `href="/components/checkboxgroup"`, `href="/components/radio"`, "ChoiceProps", "data-hui-choice"},
		"Group":                {"headlessGroupExample", `href="/components/checkboxgroup"`, `href="/components/radio"`, "GroupProps", "data-required"},
		"Switch":               {"headlessSwitchExample", `href="/components/switch"`, "SwitchProps", "data-hui-choice"},
		"Select":               {"headlessSelectExample", `href="/components/select"`, "SelectProps", "my-select"},
		"MultiSelect":          {"headlessMultiSelectExample", `href="/components/multiselect"`, "MultiSelectProps", "data-hui-multiselect"},
		"TagInput":             {"headlessTagInputExample", `href="/components/taginput"`, "TagInputProps", "data-hui-tag-input"},
		"Slider":               {"headlessSliderExample", `href="/components/slider"`, "SliderProps", "data-hui-slider-output"},
		"RangeSlider":          {"headlessRangeSliderExample", `href="/components/rangeslider"`, "RangeSliderProps", "data-hui-range-slider-low"},
		"Rating":               {"headlessRatingExample", `href="/components/rating"`, "RatingProps", "my-rating__star"},
		"Color":                {"headlessColorExample", `href="/components/colorfield"`, "ColorProps", "data-hui-color"},
		"DatePicker":           {"headlessDatePickerExample", `href="/components/datepicker"`, "DatePickerProps", "data-hui-datepicker"},
		"DatePickerMonth":      {"headlessDatePickerMonthExample", `href="/components/datepicker"`, "data-hui-datepicker-grid"},
		"Form":                 {"headlessFormExample", `href="/components/form"`, "FormProps", "data-hui-form-errors"},
		"Fieldset":             {"headlessFieldsetExample", `href="/components/formsection"`, "FieldsetProps", "my-fieldset__legend"},
		"ValidationSummary":    {"headlessValidationSummaryExample", `href="/components/validationsummary"`, "ValidationSummaryProps", "my-summary__link"},
		"ConditionalField":     {"headlessConditionalFieldExample", `href="/components/conditionalfield"`, "ConditionalFieldProps", "data-hui-when"},
		"Repeater":             {"headlessRepeaterExample", `href="/components/formrepeater"`, `href="/components/repeater"`, "RepeaterProps", "data-hui-repeater"},
		"FileUpload":           {"headlessFileUploadExample", `href="/components/fileupload"`, "FileUploadProps", "data-hui-drop-input"},
		"StepWizard":           {"headlessStepWizardExample", `href="/components/stepwizard"`, "StepWizardProps", "data-hui-step-wizard"},
		"Steps":                {"headlessStepsExample", `href="/components/progresssteps"`, "StepsProps", "my-steps__marker"},
		"Container":            {"headlessContainerExample", `href="/components/container"`, "ContainerProps", "my-container--sm"},
		"Stack":                {"headlessStackExample", `href="/components/stack"`, "StackProps", "my-stack--gap-lg"},
		"Cluster":              {"headlessClusterExample", `href="/components/cluster"`, "ClusterProps", "my-cluster--between"},
		"Grid":                 {"headlessGridExample", `href="/components/grid"`, "GridProps", "my-grid--min-md"},
		"Section":              {"headlessSectionExample", "SectionProps", "my-section__body"},
		"Divider":              {"headlessDividerExample", `href="/components/divider"`, "DividerProps", "my-divider__line"},
		"Spacer":               {"headlessSpacerExample", `href="/components/cluster"`, "SpacerProps", "data-hui-grow"},
		"Card":                 {"headlessCardExample", `href="/components/card"`, "CardProps", "my-card__title-link"},
		"PageHeader":           {"headlessPageHeaderExample", `href="/components/pageheader"`, "PageHeaderProps", "my-page-header__actions"},
		"PaneHost":             {"headlessPaneHostExample", `href="/components/panehost"`, "PaneHostProps", "data-hui-panehost"},
		"Breadcrumbs":          {"headlessBreadcrumbsExample", `href="/components/breadcrumbs"`, "BreadcrumbsProps", "my-crumbs__sep"},
		"Tabs":                 {"headlessTabsExample", `href="/components/tabs"`, "TabsProps", "my-tabs__panel"},
		"Tree":                 {"headlessTreeExample", `href="/components/tree"`, "TreeProps", "data-hui-tree"},
		"Rail":                 {"headlessRailExample", `href="/components/anchoredrail"`, `href="/components/steprail"`, "RailProps", "data-hui-rail"},
		"TableOfContents":      {"headlessTableOfContentsExample", `href="/components/toc"`, "TableOfContentsProps", "data-hui-toc"},
		"Sidebar":              {"headlessSidebarExample", `href="/components/sidebar"`, "SidebarProps", "data-hui-sidebar"},
		"SidebarRegion":        {"headlessSidebarRegionExample", `href="/components/sidebar"`, "my-sidebar-region"},
		"SidebarDrawerTrigger": {"headlessSidebarDrawerTriggerExample", `href="/components/sidebardrawertrigger"`, "my-sidebar-trigger"},
		"BackToTop":            {"headlessBackToTopExample", `href="/components/backtotop"`, "BackToTopProps", "data-hui-back-to-top"},
		"Menu":                 {"headlessMenuExample", `href="/components/menu"`, "MenuProps", "my-menu__submenu"},
		"Disclosure":           {"headlessDisclosureExample", `href="/components/collapsible"`, `href="/components/disclosure"`, "DisclosureProps", "data-hui-disclosure"},
		"Tooltip":              {"headlessTooltipExample", `href="/components/tooltip"`, "TooltipProps", "data-hui-tooltip"},
		"Alert":                {"headlessAlertExample", `href="/components/banner"`, `href="/components/callout"`, `href="/components/notification"`, "AlertProps", "my-alert--danger"},
		"SystemBanner":         {"headlessSystemBannerExample", `href="/components/banner"`, `href="/components/networkretrybanner"`, "SystemBannerProps", "data-hui-system-offline"},
		"Toast":                {"headlessToastExample", `href="/components/toast"`, "ToastProps", "data-hui-toast-ttl-ms"},
		"ToastStack":           {"headlessToastStackExample", `href="/components/toast"`, "ToastStackProps", "data-hui-toast-stack"},
		"ToastTemplate":        {"headlessToastTemplateExample", `href="/components/toast"`, "ToastTemplateProps", "data-hui-toast-template"},
		"NotificationBell":     {"headlessNotificationBellExample", `href="/components/notificationbell"`, "NotificationBellProps", "data-hui-notification-bell"},
		"Progress":             {"headlessProgressExample", `href="/components/progress"`, "ProgressProps", "my-progress__bar"},
		"Spinner":              {"headlessSpinnerExample", `href="/components/spinner"`, "SpinnerProps", "my-spinner__dots"},
		"Skeleton":             {"headlessSkeletonExample", `href="/components/skeleton"`, `href="/components/skeletontimeline"`, `href="/components/skeletonline"`, "SkeletonProps", "data-hui-lines"},
		"EmptyState":           {"headlessEmptyStateExample", `href="/components/emptystate"`, "EmptyStateProps", "my-empty__action"},
		"DetailList":           {"headlessDetailListExample", `href="/components/detaillist"`, "DetailListProps", "my-details__term"},
		"Badge":                {"headlessBadgeExample", `href="/components/statusbadge"`, "BadgeProps", "my-badge__icon"},
		"Tag":                  {"headlessTagExample", `href="/components/tag"`, "TagProps", "my-tag__dismiss"},
		"Timeline":             {"headlessTimelineExample", `href="/components/timeline"`, "TimelineProps", "my-timeline__time"},
		"JSONTree":             {"headlessJSONTreeExample", `href="/components/jsonviewer"`, "JSONTreeProps", "my-json__key"},
		"StatCard":             {"headlessStatCardExample", `href="/components/statcard"`, "StatCardProps", "my-stat__trend--up"},
		"Gallery":              {"headlessGalleryExample", `href="/components/gallery"`, "GalleryProps", "my-gallery__caption"},
		"LightboxViewer":       {"headlessLightboxViewerExample", `href="/components/lightbox"`, "LightboxViewerProps", "data-hui-lightbox"},
		"Carousel":             {"headlessCarouselExample", `href="/components/carousel"`, "CarouselProps", "data-hui-carousel"},
		"OptimisticAction":     {"headlessOptimisticActionExample", `href="/components/optimisticaction"`, "data-hui-action-endpoint", "headless.PartActionIdle"},
		"ToggleAction":         {"headlessToggleActionExample", `href="/components/toggleaction"`, "data-hui-action-untoggle", "data-hui-action-group"},
		"Selection":            {"headlessSelectionExample", "data-hui-selection-signal", `href="/components/selection"`, "CustomBar", "Rendered HTML"},
		"SelectionItem":        {"headlessSelectionItemExample", `href="/components/selection"`, "SelectionItemProps", "Rendered HTML"},
		"Toolbar":              {"headlessToolbarExample", `href="/components/toolbar"`, `href="/components/filtertoolbar"`},
		"ToolbarGroup":         {"headlessToolbarGroupExample", `href="/components/toolbar"`},
		"ToolbarSpacer":        {"headlessToolbarSpacerExample", `href="/components/toolbar"`},
		"ToolbarSearch":        {"headlessToolbarSearchExample", `href="/components/toolbar"`, `href="/components/filtertoolbar"`},
		"Combobox":             {"headlessComboboxExample", `href="/components/combobox"`, `href="/components/globalsearch"`, `href="/components/commandpalette"`, "ComboboxProps"},
		"ComboboxRows":         {"headlessComboboxRowsExample", `href="/components/combobox"`, "my-combobox__meta"},
		"FieldRow":             {"headlessFieldRowExample", `href="/components/formfield"`, "my-field-row"},
		"Table":                {"headlessTableExample", `href="/components/datatable"`, "TableProps", "data-hui-table-select-all"},
		"Pagination":           {"headlessPaginationExample", `href="/components/pagination"`, "PaginationProps", "my-pagination__link"},
		"SortableList":         {"headlessSortableListExample", `href="/components/sortablelist"`, "SortableListProps", "data-hui-sortable-conflict"},
		"SortableItems":        {"headlessSortableItemsExample", `href="/components/sortablelist"`, "my-sortable__grip"},
	} {
		path := headlessPath(specName)
		page := body(t, path)
		for _, fragment := range want {
			if !strings.Contains(page, fragment) {
				t.Errorf("%s: missing %q", path, fragment)
			}
		}
	}
	assertNoDeadHeadlessProps(t)
}

func assertNoDeadHeadlessProps(t *testing.T) {
	t.Helper()
	for _, bad := range []struct {
		path   string
		absent string
	}{
		{"/headless/toolbargroup", "ToolbarGroupProps"},
		{"/headless/toolbarspacer", "ToolbarSpacerProps"},
		{"/headless/sidebarregion", "SidebarRegionProps"},
		{"/headless/sidebardrawertrigger", "SidebarDrawerTriggerProps"},
		{"/headless/fieldrow", "FieldRowProps"},
		{"/headless/comboboxrows", "ComboboxRowsProps"},
		{"/headless/sortableitems", "SortableItemsProps"},
	} {
		if strings.Contains(body(t, bad.path), bad.absent) {
			t.Errorf("%s: unexpected dead props symbol %q", bad.path, bad.absent)
		}
	}
}

func TestE2E_HeadlessPagesAxeClean(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	browser := axetest.NewBrowser(t)
	if err := chromedp.Do(browser, chromedp.Navigate("about:blank")); err != nil {
		t.Fatalf("chrome warm-up: %v", err)
	}
	for _, path := range []string{"/headless/", "/headless/button", "/headless/copybutton", "/headless/field", "/headless/fieldrow", "/headless/input", "/headless/textarea", "/headless/password", "/headless/onetimecode", "/headless/numberinput", "/headless/inputgroup", "/headless/counter", "/headless/choice", "/headless/group", "/headless/switch", "/headless/select", "/headless/multiselect", "/headless/taginput", "/headless/slider", "/headless/rangeslider", "/headless/rating", "/headless/color", "/headless/datepicker", "/headless/datepickermonth", "/headless/form", "/headless/fieldset", "/headless/validationsummary", "/headless/conditionalfield", "/headless/repeater", "/headless/fileupload", "/headless/stepwizard", "/headless/steps", "/headless/container", "/headless/stack", "/headless/cluster", "/headless/grid", "/headless/section", "/headless/divider", "/headless/spacer", "/headless/card", "/headless/pageheader", "/headless/panehost", "/headless/breadcrumbs", "/headless/tabs", "/headless/tree", "/headless/rail", "/headless/tableofcontents", "/headless/sidebar", "/headless/sidebarregion", "/headless/sidebardrawertrigger", "/headless/backtotop", "/headless/menu", "/headless/disclosure", "/headless/tooltip", "/headless/alert", "/headless/systembanner", "/headless/toast", "/headless/toaststack", "/headless/toasttemplate", "/headless/notificationbell", "/headless/progress", "/headless/spinner", "/headless/skeleton", "/headless/emptystate", "/headless/detaillist", "/headless/badge", "/headless/tag", "/headless/timeline", "/headless/jsontree", "/headless/statcard", "/headless/gallery", "/headless/lightboxviewer", "/headless/carousel", "/headless/optimisticaction", "/headless/toggleaction", "/headless/toolbar", "/headless/toolbargroup", "/headless/toolbarspacer", "/headless/toolbarsearch", "/headless/selection", "/headless/selectionitem", "/headless/combobox", "/headless/comboboxrows", "/headless/table", "/headless/pagination", "/headless/sortablelist", "/headless/sortableitems", "/components/link", "/components/copybutton", "/components/toolbar", "/components/actionlist", "/components/shortcuthint", "/components/kbd", "/components/optimisticaction", "/components/toggleaction", "/components/textfield", "/components/textarea", "/components/searchinput", "/components/passwordinput", "/components/onetimecode", "/components/numberfield", "/components/numberinput", "/components/inputgroup", "/components/counter", "/components/checkbox", "/components/checkboxgroup", "/components/radio", "/components/switch", "/components/toggle", "/components/select", "/components/multiselect", "/components/taginput", "/components/segmented", "/components/slider", "/components/rangeslider", "/components/rating", "/components/colorpicker", "/components/colorfield", "/components/datefield", "/components/datepicker", "/components/datetimefield", "/components/timepicker", "/components/form", "/components/formfield", "/components/formsection", "/components/formframe", "/components/validationsummary", "/components/conditionalfield", "/components/formrepeater", "/components/repeater", "/components/fileupload", "/components/dropzone", "/components/stepwizard", "/components/progresssteps", "/components/container", "/components/stack", "/components/cluster", "/components/grid", "/components/center", "/components/box", "/components/divider", "/components/aspectratio", "/components/sticky", "/components/card", "/components/pageheader", "/components/listdetail", "/components/workbench", "/components/panehost", "/components/breadcrumbs", "/components/tabs", "/components/tabnav", "/components/segmentedlinks", "/components/sidebar", "/components/sidebardrawertrigger", "/components/sidebarbrand", "/components/section-menu", "/components/toc", "/components/anchoredrail", "/components/steprail", "/components/backtotop", "/components/skiplink", "/components/tree", "/components/languagemenu", "/components/menu", "/components/dropdown", "/components/tooltip", "/components/collapsible", "/components/disclosure", "/components/modal", "/components/confirmaction", "/components/drawer", "/components/drawerbar", "/components/bottomsheet", "/components/banner", "/components/callout", "/components/notification", "/components/notificationbell", "/components/toast", "/components/emptystate", "/components/spinner", "/components/progress", "/components/skeleton", "/components/skeletontimeline", "/components/skeletonline", "/components/pollingindicator", "/components/networkretrybanner", "/components/recordsummary", "/components/detaillist", "/components/factbox", "/components/entrylist", "/components/timeline", "/components/commentthread", "/components/changelist", "/components/shortid", "/components/tag", "/components/statusbadge", "/components/statuspill", "/components/rating-display", "/components/statcard", "/components/statstrip", "/components/metricband", "/components/animatedcounter", "/components/gauge", "/components/barchart", "/components/linechart", "/components/piechart", "/components/scatterchart", "/components/heatmap", "/components/sparkline", "/components/waterfall", "/components/icon", "/components/image", "/components/pipelineimage", "/components/thumbnail", "/components/avatar", "/components/avatargroup", "/components/gallery", "/components/lightbox", "/components/carousel", "/components/codeblock", "/components/codetabs", "/components/diffviewer", "/components/jsonviewer", "/components/markdown", "/components/terminalblock", "/components/hero", "/components/herosplit", "/components/pricingcard", "/components/authcard", "/components/themetoggle", "/components/themepicker", "/components/rpc-signal", "/components/rpc-open-widget", "/components/rpc-form-signal", "/components/rpc-navigate", "/components/optimisticinlineedit", "/components/optimisticcreate", "/components/optimisticdelete", "/components/optimisticslow", "/components/signal-store", "/components/signal-animate", "/components/scroll-reveal"} {
		for _, vp := range []struct {
			name string
			w, h int64
		}{
			{"desktop", 0, 0},
			{"mobile", 390, 844},
		} {
			vs := runAxeIn(t, browser, base, path, vp.name, vp.w, vp.h)
			for _, v := range vs {
				t.Errorf("%s [%s] axe violation [%s · %s · %s]: %s", path, vp.name, v.ID, v.Impact, v.Scheme, v.Help)
			}
		}
	}
}
