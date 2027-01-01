package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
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
		page := appBody(t, app, path)
		if strings.Count(page, "<h1") != 1 {
			t.Errorf("%s: expected exactly 1 <h1>", path)
		}
		mustContain(t, path, page, `id="usage"`, `id="reference"`)
	}
}

func TestHeadlessIndexFilters(t *testing.T) {
	app := newTestApp(t)
	mustContain(t, "/headless/", appBody(t, app, "/headless/"), "Headless primitives", "Forms and inputs", "Search, lists and tables", "/headless/?group=data")
	mustContain(t, "/headless/?group=data", appBody(t, app, "/headless/?group=data"), "headless.Selection", "headless.SelectionItem", "headless.Table", "/headless/selection")
	mustContain(t, "/headless/?q=selection-signal", appBody(t, app, "/headless/?q=selection-signal"), "/headless/selection")
	mustContain(t, "/headless/?q=zzzznotaprimitive", appBody(t, app, "/headless/?q=zzzznotaprimitive"), "No matching primitives")
}

func TestHeadlessAndComponentCrossLinks(t *testing.T) {
	for _, ex := range []struct {
		name string
		got  render.HTML
		want []string
	}{
		{"Button", headlessButtonExample(`<svg viewBox="0 0 16 16"></svg>`), []string{`type="button"`, `target="_blank"`, `rel="noopener noreferrer"`}},
		{"CopyButton", headlessCopyButtonExample(), []string{`data-hui-copy-target="install-cmd"`, `data-hui-copy-label=""`}},
		{"Field", headlessFieldExample(), []string{`aria-describedby="custom-domain-error custom-domain-hint"`, `data-hui-field-error=""`}},
		{"Input", headlessInputExample(), []string{`name="workspace_slug"`, `min="1"`}},
		{"Textarea", headlessTextareaExample(), []string{`data-cui-autogrow=""`, `data-hui-json="Enter valid JSON"`}},
		{"Password", headlessPasswordExample(), []string{`data-hui-reveal=""`, `data-hui-password=""`}},
		{"OneTimeCode", headlessOneTimeCodeExample(), []string{`data-hui-otp=""`, `data-hui-otp-cell="0"`, `data-hui-otp-input=""`}},
		{"NumberInput", headlessNumberInputExample(), []string{`data-hui-number-input-decrement=""`, `data-hui-number-input-for="worker-replicas"`}},
		{"InputGroup", headlessInputGroupExample(), []string{`class="my-input-group"`, `aria-hidden="true"`}},
		{"Counter", headlessCounterExample(), []string{`data-hui-counter-value="4"`, `data-hui-counter-animate=""`}},
		{"Choice", headlessChoiceExample(), []string{`data-hui-choice=""`, `name="weekly_digest"`, `type="radio"`}},
		{"Group", headlessGroupExample(), []string{`<fieldset`, `data-required=""`}},
		{"Switch", headlessSwitchExample(), []string{`role="switch"`, `data-hui-choice=""`}},
		{"Select", headlessSelectExample(), []string{`<select`, `name="role"`}},
		{"MultiSelect", headlessMultiSelectExample(), []string{`data-hui-multiselect=""`, `data-hui-multiselect-chips=""`}},
		{"TagInput", headlessTagInputExample(), []string{`data-hui-tag-input="keywords"`, `data-hui-tag-input-maxlength="24"`}},
		{"Slider", headlessSliderExample(), []string{`data-hui-slider=""`, `data-hui-slider-output=""`}},
		{"RangeSlider", headlessRangeSliderExample(), []string{`data-hui-range-slider=""`, `data-hui-range-slider-low=""`}},
		{"Rating", headlessRatingExample(), []string{`role="radiogroup"`, `name="score"`}},
		{"Color", headlessColorExample(), []string{`data-hui-color=""`, `data-hui-affix-swatch=""`}},
		{"DatePicker", headlessDatePickerExample(), []string{`data-hui-datepicker=""`, `data-hui-datepicker-range-mode=""`}},
		{"DatePickerMonth", headlessDatePickerMonthExample("2026-12"), []string{`data-hui-datepicker-grid="2026-12"`, `2026-12-01`}},
		{"Form", headlessFormExample(headlessValidationSummaryExample(), headlessFieldsetExample(`<input name="x">`), `<button type="submit">Save</button>`), []string{`data-hui-form-errors=""`, `data-hui-leave-guard=""`, `role="alert"`}},
		{"ConditionalField", headlessConditionalFieldExample(`<input name="host">`), []string{`data-hui-when="deploy_target"`, `data-hui-when-in=`}},
		{"Repeater", headlessRepeaterExample([]headless.RepeaterItem{{Fields: []render.HTML{`<input name="h[0]">`}}}), []string{`data-hui-repeater="headers"`, `data-cui-rpc="/island/headers?op=add"`}},
		{"FileUpload", headlessFileUploadExample(), []string{`data-hui-drop-input="release-logs"`, `data-hui-drop-list=""`}},
		{"FileTrigger", headlessFileTriggerExample(), []string{`data-hui-drop-trigger=""`, `for="candidate-cv"`}},
		{"StepWizard", headlessStepWizardExample(`<input name="slug">`, `<div role="alert">err</div>`), []string{`data-hui-step-wizard=""`, `data-hui-form-errors=""`}},
		{"Steps", headlessStepsExample(), []string{`aria-current="step"`, `data-state="done"`}},
		{"Container", headlessContainerExample(`<p>hi</p>`), []string{`my-container--sm`, `<section`}},
		{"Stack", headlessStackExample(`<p>a</p>`, `<p>b</p>`), []string{`my-stack--gap-lg`, `my-stack--align-start`}},
		{"Cluster", headlessClusterExample(`<span>a</span>`, `<span>b</span>`, `<span>c</span>`), []string{`my-cluster--between`}},
		{"Grid", headlessGridExample(`<div>a</div>`, `<div>b</div>`), []string{`my-grid--min-md`, `my-grid--gap-lg`}},
		{"Section", headlessSectionExample(`<p>body</p>`, `<button>Add</button>`), []string{`aria-labelledby="webhooks-title"`}},
		{"Divider", headlessDividerExample(), []string{`role="separator"`, `aria-orientation="vertical"`}},
		{"Spacer", headlessSpacerExample(), []string{`data-hui-grow="1"`, `my-spacer--leader`}},
		{"Card", headlessCardExample(`<span>v2</span>`, `<a href="/a">A</a>`, `<p>body</p>`), []string{`<article`, `my-card__title-link`}},
		{"PageHeader", headlessPageHeaderExample(`<span>Active</span>`, `<button>Edit</button>`), []string{`<header`, `my-page-header__title-row`}},
		{"PaneHost", headlessPaneHostExample(`<p>main</p>`, `<p>sec</p>`, `<p>ter</p>`), []string{`data-hui-panehost=""`, `data-hui-pane-deeplink="pane"`}},
		{"Breadcrumbs", headlessBreadcrumbsExample(), []string{`aria-current="page"`, `my-crumbs__sep`}},
		{"Tabs", headlessTabsExample(`<p>a</p>`, `<p>b</p>`), []string{`role="tablist"`, `data-state="active"`}},
		{"Tree", headlessTreeExample(), []string{`role="tree"`, `data-hui-tree=""`}},
		{"Rail", headlessRailExample(), []string{`data-hui-rail=""`, `data-hui-rail-observe="#release-sections"`}},
		{"TableOfContents", headlessTableOfContentsExample(), []string{`data-hui-toc=""`, `my-toc__item--nested`}},
		{"Sidebar", headlessSidebarExample(), []string{`data-hui-sidebar=""`, `data-hui-sidebar-storage="app.sidebar.collapsed"`}},
		{"SidebarRegion", headlessSidebarRegionExample(), []string{`my-sidebar-region`, `aria-current="page"`}},
		{"SidebarDrawerTrigger", headlessSidebarDrawerTriggerExample(), []string{`data-cui-open="app-nav-drawer"`}},
		{"BackToTop", headlessBackToTopExample(), []string{`data-hui-back-to-top=""`, `data-hui-back-to-top-target="main-content"`}},
		{"Menu", headlessMenuExample(), []string{`role="menu"`, `my-menu__submenu`}},
		{"Disclosure", headlessDisclosureExample(`<p>opts</p>`), []string{`data-hui-disclosure=""`, `data-hui-disclosure-dismiss=""`}},
		{"Tooltip", headlessTooltipExample(`<button type="button">Share</button>`), []string{`aria-describedby="copy-hint"`, `role="tooltip"`}},
		{"OptimisticAction", headlessOptimisticActionExample(`<svg></svg>`, `<svg></svg>`), []string{`data-hui-action-endpoint="/api/invoices/42/approve"`, `class="sr-only"`}},
		{"ToggleAction", headlessToggleActionExample(`<svg></svg>`, `<svg></svg>`), []string{`data-hui-action-untoggle="/api/items/42/unbookmark"`, `data-hui-action-group="billing-plan"`, `class="sr-only"`}},
		{"Selection", headlessSelectionExample(headlessSelectionItemExample("<span>AL</span>"), "<button>Invite</button>"), []string{`data-hui-selection-signal="selected-reviewers"`, `class="avatar-pick"`}},
		{"Toolbar", headlessToolbarExample(`<input type="search">`, `<button>Sort</button>`, `<button>New</button>`), []string{`id="records-toolbar"`, `data-cui-rpc="/island/records"`, `class="my-toolbar__spacer"`}},
		{"ToolbarGroup", headlessToolbarGroupExample(`<button>Name</button>`, `<button>Date</button>`), []string{`class="my-toolbar__label"`}},
		{"ToolbarSpacer", headlessToolbarSpacerExample(`<span>A</span>`, `<span>B</span>`), []string{`class="my-toolbar__spacer"`}},
		{"ToolbarSearch", headlessToolbarSearchExample(`<input type="search">`), []string{`data-cui-rpc-signal="records"`}},
		{"Alert", headlessAlertExample(`<svg></svg>`, `<a href="/logs">Logs</a>`), []string{`role="alert"`, `my-alert--danger`}},
		{"SystemBanner", headlessSystemBannerExample(`<a href="/status">Status</a>`), []string{`data-hui-system-offline=""`, `data-hui-system-id="maint-2026-12"`}},
		{"Toast", headlessToastExample(), []string{`data-hui-toast=""`, `data-hui-toast-ttl-ms="4000"`}},
		{"ToastStack", headlessToastStackExample(), []string{`data-cui-toast-stack="Notifications"`, `data-hui-toast-max="4"`}},
		{"ToastTemplate", headlessToastTemplateExample(), []string{`data-hui-toast-template=""`, `data-cui-comp="my-toast"`}},
		{"NotificationBell", headlessNotificationBellExample(`<svg></svg>`), []string{`data-hui-notification-bell=""`, `data-cui-open="inbox-popover"`}},
		{"Progress", headlessProgressExample(), []string{`aria-labelledby="media-upload-label"`, `aria-label="Rebuilding search index"`}},
		{"Spinner", headlessSpinnerExample(), []string{`role="status"`, `my-spinner__dots`}},
		{"Skeleton", headlessSkeletonExample(), []string{`data-hui-lines="3"`, `data-hui-skeleton-last=""`}},
		{"EmptyState", headlessEmptyStateExample(`<a href="/new">New</a>`), []string{`role="region"`, `aria-labelledby="empty-webhooks-title"`}},
		{"DetailList", headlessDetailListExample(`<span>Healthy</span>`), []string{`<dl`, `my-details__term`}},
		{"Badge", headlessBadgeExample(`<svg></svg>`), []string{`id="status-healthy"`, `aria-hidden="true"`}},
		{"Tag", headlessTagExample(), []string{`data-cui-rpc="/islands/tags?dismiss=beta"`, `my-tag__dismiss`}},
		{"Timeline", headlessTimelineExample(`<svg></svg>`), []string{`<ol`, `datetime="2026-12-13T14:32:00Z"`}},
		{"JSONTree", headlessJSONTreeExample(), []string{`<details`, `my-json__key`}},
		{"StatCard", headlessStatCardExample(`<svg></svg>`, `<button>Details</button>`), []string{`data-direction="up"`, `my-stat__trend--up`}},
		{"Gallery", headlessGalleryExample(), []string{`data-cui-open="asset-viewer"`, `data-fui-lightbox-group="release-shots"`}},
		{"LightboxViewer", headlessLightboxViewerExample(`<svg></svg>`, `<svg></svg>`, `<svg></svg>`), []string{`data-hui-lightbox="asset-viewer"`, `data-hui-lightbox-next="asset-viewer"`}},
		{"Carousel", headlessCarouselExample(`<p>1</p>`, `<p>2</p>`, `<p>3</p>`), []string{`data-hui-carousel=""`, `data-hui-carousel-rotate-ms="6000"`}},
		{"FieldRow", headlessFieldRowExample(`<div>A</div>`, `<div>B</div>`), []string{`class="my-field-row"`}},
		{"Combobox", headlessComboboxExample(), []string{`data-hui-combobox=""`, `action="/search"`}},
		{"ComboboxRows", headlessComboboxRowsExample(), []string{`role="option"`, `my-combobox__meta`}},
		{"Table", headlessTableExample(), []string{`data-hui-table=""`, `data-hui-table-select-all="invoice_id"`}},
		{"Pagination", headlessPaginationExample(), []string{`aria-current="page"`, `my-pagination__gap`}},
		{"SortableList", headlessSortableListExample(), []string{`data-hui-sortable=""`, `data-hui-sortable-conflict="/api/backlog/rows"`}},
		{"SortableItems", headlessSortableItemsExample(), []string{`data-hui-sort-key="task-2"`, `my-sortable__grip`}},
	} {
		mustContain(t, "compiled headless"+ex.name+"Example", string(ex.got), ex.want...)
	}
	for _, spec := range headless.Specs() {
		if guide, ok := headlessGuides[spec.Name]; !ok || len(guide.Source) == 0 {
			t.Errorf("headless spec %q missing compiled headlessGuides entry", spec.Name)
		}
	}
	wantHTML := "<div>\n  <div>\n    <form id=\"bulk\"></form>\n  </div>\n  <div>\n    <p>rows</p>\n  </div>\n</div>"
	if pretty := formatHeadlessHTML(`<div><div><form id="bulk"></form></div><div><p>rows</p></div></div>`); pretty != wantHTML {
		t.Fatalf("formatHeadlessHTML:\ngot:\n%s\nwant:\n%s", pretty, wantHTML)
	}
	spec, _ := headless.SpecOf("Combobox")
	if starter := starterClassesCode(spec); !strings.Contains(starter, "headless.PartRoot:  ") {
		t.Fatalf("starterClassesCode not gofmt-aligned:\n%s", starter)
	}
	app := newTestApp(t)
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
		"FileTrigger":          {"headlessFileTriggerExample", `href="/components/fileupload"`, "FileTriggerProps", "data-hui-drop-trigger"},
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
		mustContain(t, path, appBody(t, app, path), want...)
	}
	for _, name := range []string{"ToolbarGroup", "ToolbarSpacer", "SidebarRegion", "SidebarDrawerTrigger", "FieldRow", "ComboboxRows", "SortableItems"} {
		mustNotContain(t, headlessPath(name), appBody(t, app, headlessPath(name)), name+"Props")
	}
}

func TestE2E_HeadlessLivePreviews(t *testing.T) {
	chromedptest.Parallel(t)
	skipShort(t)
	base := siteE2EServer(t)
	t.Run("overlay-placements-and-handle", func(t *testing.T) {
		e2eRunVP(t, base, 390, 844, "/headless/overlay", waitMod("headless-overlay", "overlay"),
			chromedp.Click(chromedp.CSS(`#headless-demo-drawer [data-hui-overlay-trigger]`)),
			waitFor(`(() => { const p = document.querySelector('#headless-demo-drawer [data-hui-overlay-panel]'); const d = document.querySelector('#headless-demo-drawer dialog'); return d?.open && p && Math.abs(p.getBoundingClientRect().right - window.innerWidth) <= 2; })()`),
			chromedp.KeyEvent(kb.Escape), waitFor(`!document.querySelector('#headless-demo-drawer dialog')?.open`),
			chromedp.Click(chromedp.CSS(`#headless-demo-sheet [data-hui-overlay-trigger]`)),
			waitFor(`(() => { const p = document.querySelector('#headless-demo-sheet [data-hui-overlay-panel]'); const h = document.querySelector('#headless-demo-sheet [data-cui-drag-handle]'); const d = document.querySelector('#headless-demo-sheet dialog'); return d?.open && p && Math.abs(p.getBoundingClientRect().bottom - window.innerHeight) <= 2 && h && h.getBoundingClientRect().height >= 20; })()`),
			chromedp.Click(chromedp.CSS(`#headless-demo-sheet [data-hui-overlay-close]`)), waitFor(`!document.querySelector('#headless-demo-sheet dialog')?.open`),
			chromedp.Click(chromedp.CSS(`#headless-demo-modal [data-hui-overlay-trigger]`)),
			waitFor(`(() => { const p = document.querySelector('#headless-demo-modal [data-hui-overlay-panel]'); const d = document.querySelector('#headless-demo-modal dialog'); if (!d?.open || !p) return false; const r = p.getBoundingClientRect(); return r.top > 40 && r.bottom < window.innerHeight - 40; })()`),
			chromedp.KeyEvent(kb.Escape), waitFor(`!document.querySelector('#headless-demo-modal dialog')?.open`),
		)
	})
	t.Run("tabs-switch", func(t *testing.T) {
		e2eRunVP(t, base, 1280, 900, "/headless/tabs", waitMod("headless-tabs"),
			chromedp.Click(chromedp.CSS(`#preview [role="tab"]:nth-of-type(2)`)),
			waitFor(`document.querySelector('#preview [role="tab"]:nth-of-type(2)')?.getAttribute('aria-selected') === 'true' && !document.querySelector('#preview [role="tabpanel"]:nth-of-type(2)')?.hidden`),
		)
	})
	t.Run("resizable-preset", func(t *testing.T) {
		e2eRunVP(t, base, 1280, 900, "/headless/resizable", waitMod("headless-resizable"),
			chromedp.Click(chromedp.CSS(`#headless-demo-resizable [data-hui-resizable-preset="320"]`)),
			waitFor(`(() => { const p = document.querySelector('#headless-demo-resizable [data-hui-resizable-pane]'); return p && Math.abs(p.getBoundingClientRect().width - 320) <= 4; })()`),
		)
	})
	t.Run("panehost-open-swap-close", func(t *testing.T) {
		e2eRunVP(t, base, 1280, 900, "/headless/panehost", waitMod("headless-panehost"),
			chromedp.Click(chromedp.CSS(`#headless-demo-panehost [data-hui-pane-open-control="secondary"]`)),
			waitFor(`!document.querySelector('#headless-demo-panehost [data-hui-pane="secondary"]')?.hidden`),
			chromedp.Click(chromedp.CSS(`#headless-demo-panehost [data-hui-pane-swap="tertiary"]`)),
			waitFor(`document.querySelector('#headless-demo-panehost [data-hui-pane="secondary"]')?.hidden && !document.querySelector('#headless-demo-panehost [data-hui-pane="tertiary"]')?.hidden`),
			chromedp.Click(chromedp.CSS(`#headless-demo-panehost [data-hui-pane="tertiary"] [data-hui-pane-close]`)),
			waitFor(`document.querySelector('#headless-demo-panehost [data-hui-pane="tertiary"]')?.hidden`),
		)
	})
	t.Run("fullscreen-open-close", func(t *testing.T) {
		e2eRunVP(t, base, 1280, 900, "/headless/fullscreen", waitMod("headless-fullscreen"),
			chromedp.Click(chromedp.CSS(`#headless-demo-fullscreen [data-hui-fullscreen-trigger]`)),
			waitFor(`document.querySelector('#headless-demo-fullscreen [data-hui-fullscreen-dialog]')?.open === true`),
			chromedp.Click(chromedp.CSS(`#headless-demo-fullscreen [data-hui-fullscreen-close]`)),
			waitFor(`document.querySelector('#headless-demo-fullscreen [data-hui-fullscreen-dialog]')?.open === false`),
		)
	})
}

func TestHeadlessPagesLinkALiveThemeDemo(t *testing.T) {
	app := newTestApp(t)
	const demo = "/examples/headless/default/dashboard"
	for _, path := range []string{"/headless/", headlessPath("button")} {
		page := appBody(t, app, path)
		mustContain(t, path, page, `href="`+demo+`"`)
		mustNotContain(t, path, page, "/minimal/dashboard")
	}
	if rec := appServe(app, http.MethodGet, demo); rec.Code != http.StatusOK {
		t.Errorf("GET %s = %d, want 200", demo, rec.Code)
	}
}

func serveSubscribe(t *testing.T, contentType, raw string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, landingSubscribePath, strings.NewReader(raw))
	req.Header.Set("Content-Type", contentType)
	req.Host = "localhost:8083"
	newTestApp(t).Router().ServeHTTP(rec, req)
	return rec
}

func TestHeadlessSubscribeRouterGuards(t *testing.T) {
	big := `{"email":"` + strings.Repeat("a", 5<<10) + `@example.com","theme":"default"}`
	bigForm := url.Values{"email": {strings.Repeat("a", 5<<10)}, "theme": {"default"}}.Encode()
	for _, c := range []struct {
		name, ct, raw, want, notBody string
		code                         int
	}{
		{"oversized JSON body", "application/json", big, "request body too large", "", http.StatusRequestEntityTooLarge},
		{"malformed JSON body", "application/json", `{"email":"a@example.com","theme":"default","evil_extra":"x"}`, "invalid JSON body", "evil_extra", http.StatusBadRequest},
		{"oversized form body", "application/x-www-form-urlencoded", bigForm, "request body too large", "", http.StatusRequestEntityTooLarge},
		{"malformed form body", "application/x-www-form-urlencoded", "email=%zz&theme=default", "invalid form body", "%zz", http.StatusBadRequest},
		{"unknown theme carry (JSON)", "application/json", `{"email":"a@example.com","theme":"retro"}`, "unknown theme", "", http.StatusBadRequest},
		{"unknown theme carry (form)", "application/x-www-form-urlencoded", "email=a%40example.com&theme=retro", "unknown theme", "", http.StatusBadRequest},
	} {
		t.Run(c.name, func(t *testing.T) {
			rec := serveSubscribe(t, c.ct, c.raw)
			if rec.Code != c.code {
				t.Fatalf("status = %d, want %d (body: %s)", rec.Code, c.code, rec.Body.String())
			}
			mustContain(t, c.name, rec.Body.String(), c.want)
			if c.notBody != "" {
				mustNotContain(t, c.name, rec.Body.String(), c.notBody)
			}
		})
	}
}

func TestHeadlessSubscribeIslandAnswersRegion(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{`{"email":"","theme":"default"}`, "hl-subscribe-errors"},
		{`{"email":"reader@example.com","theme":"default"}`, "hl-subscribe-done"},
	} {
		rec := serveSubscribe(t, "application/json", tc.raw)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body: %s)", rec.Code, rec.Body.String())
		}
		mustContain(t, tc.raw, rec.Body.String(), tc.want)
	}
}

func TestHeadlessSubscribeNoScriptRedirects(t *testing.T) {
	for _, tc := range []struct{ form, wantLoc, notInLoc string }{
		{"email=not-an-address&theme=default", landingRoutePath("default") + "?subscribe=invalid", "not-an-address"},
		{"email=&theme=default", landingRoutePath("default") + "?subscribe=blank", ""},
		{"email=reader%40example.com&theme=dense", landingRoutePath("dense") + "?subscribe=ok", ""},
	} {
		rec := serveSubscribe(t, "application/x-www-form-urlencoded", tc.form)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("%s: status = %d, want 303", tc.form, rec.Code)
		}
		if loc := rec.Header().Get("Location"); loc != tc.wantLoc {
			t.Errorf("%s: Location = %q, want %q", tc.form, loc, tc.wantLoc)
		} else if tc.notInLoc != "" && strings.Contains(loc, tc.notInLoc) {
			t.Errorf("Location %q leaks submitted address", loc)
		}
	}
}

func TestHeadlessLandingRendersSubscribeQuery(t *testing.T) {
	app := newTestApp(t)
	mustContain(t, "invalid", appBody(t, app, landingRoutePath("default")+"?subscribe=invalid"), `data-hui-form-errors`, "hl-subscribe-errors", "does not parse as an email")
	mustContain(t, "blank", appBody(t, app, landingRoutePath("default")+"?subscribe=blank"), "Enter an email address.")
	mustContain(t, "ok", appBody(t, app, landingRoutePath("default")+"?subscribe=ok"), "hl-subscribe-done")
	mustNotContain(t, "plain", appBody(t, app, landingRoutePath("default")), "hl-subscribe-errors", "hl-subscribe-done")
}

func TestStaticExportWritesHeadlessLanding(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := newTestApp(t).ExportStatic(context.Background(), dir, "/gofastr"); err != nil {
		t.Fatalf("ExportStatic: %v", err)
	}
	for _, r := range landingRoutes {
		t.Run(r.Segment, func(t *testing.T) {
			page, err := os.ReadFile(filepath.Join(dir, "examples", "headless", r.Segment, "landing", "index.html"))
			if err != nil {
				t.Fatalf("exported page missing: %v", err)
			}
			mustContain(t, r.Segment, string(page), r.Ref.Class(), `data-cui-static`, landingSubscribePath, `data-cui-rpc`, "/gofastr/__gofastr/app.css")
		})
	}
	css, err := os.ReadFile(filepath.Join(dir, "__gofastr", "app.css"))
	if err != nil {
		t.Fatalf("exported app.css missing: %v", err)
	}
	sheet := string(css)
	mustContain(t, "app.css", sheet, "--fui-button-radius", "--fui-density-control-h")
	denseBlock := scopedCSSBlock(sheet, landingRefDense.Class())
	if denseBlock == "" {
		t.Fatalf("no scope block for dense theme in app.css")
	}
	mustContain(t, "dense scope", denseBlock, "--fui-density-control-h", "--fui-button-radius")
	for _, r := range landingRoutes {
		mustContain(t, "app.css", sheet, "."+r.Ref.Class())
		routeTokens := withoutOptionLines(scopedCSSBlock(sheet, r.Ref.Class()))
		twinTokens := withoutOptionLines(scopedCSSBlock(sheet, r.Twin.Class()))
		if routeTokens == "" || twinTokens == "" {
			t.Fatalf("%s: missing scope block for route or twin", r.Segment)
		}
		if routeTokens != twinTokens {
			t.Errorf("%s: option-only twin palette drifted:\nroute: %s\ntwin: %s", r.Segment, routeTokens, twinTokens)
		}
	}
}

func withoutOptionLines(block string) string {
	var keep []string
	for _, decl := range strings.Split(block, ";") {
		if decl = strings.TrimSpace(decl); decl != "" && !strings.HasPrefix(decl, "--fui-") {
			keep = append(keep, decl)
		}
	}
	return strings.Join(keep, ";")
}

func scopedCSSBlock(sheet, ref string) string {
	_, rest, ok := strings.Cut(sheet, "."+ref)
	if !ok {
		return ""
	}
	_, inner, ok := strings.Cut(rest, "{")
	if !ok {
		return ""
	}
	block, _, ok := strings.Cut(inner, "}")
	if !ok {
		return ""
	}
	return block
}
