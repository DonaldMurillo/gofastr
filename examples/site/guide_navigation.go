package main

import (
	"context"
	"strconv"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core-ui/store"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core-ui/widget/preset"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/gallery"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/icons"
)

var guideTabsSlice = store.New("guide-tabs").Int("active", 1)

var navigationGuides = map[string]componentGuide{
	"breadcrumbs": {
		Use:     "Show the current page's place in a route hierarchy and let readers step back up to ancestor sections. Keep the final crumb unlinked or marked Current.",
		Notes:   "Pass steps via BreadcrumbsConfig.Items, variadic Crumb arguments, or both (variadic crumbs append after Items). Separators are CSS generated content with empty alt text so screen readers never speak slashes. Set CompactMobile to collapse deep trails to the parent and current step below 48rem with ellipsis; inside a toolbar, place it in a NoWrap + Shrink Cluster. Label defaults to the localized 'Breadcrumb' landmark name.",
		Symbols: []string{"Breadcrumbs", "BreadcrumbsConfig", "Crumb"},
		Related: []string{"tabnav", "sidebar", "pageheader"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Compact mobile trail",
				Description: "CompactMobile hides ancestor steps beyond the parent below 48rem and ellipsizes long labels onto one line.",
				Demo:        exampleBreadcrumbsCompactMobile,
				Source:      []string{"exampleBreadcrumbsCompactMobile"},
			},
			{
				ID:          "items-slice",
				Title:       "Items slice with explicit Current",
				Description: "Pass a dynamic Items slice and mark Current even when the final crumb keeps an Href.",
				Demo:        exampleBreadcrumbsItemsSlice,
				Source:      []string{"exampleBreadcrumbsItemsSlice"},
			},
		},
	},
	"tabs": {
		Use:     "Switch between pre-rendered views on the same URL using a client signal. Use TabNav when each tab should own a shareable URL and browser history entry.",
		Notes:   "Requires SignalName or a typed store.Slice[int] (Slice sets both the signal name and initial active index; supports up to 24 tabs). ArrowLeft/ArrowRight, Home, and End move across tabs with roving tabindex; fragment hrefs work without script. Set VacateHidden to ship inactive panels in a JSON stash restored on first open, and StateAttrs to mirror data-state=\"active\"/\"inactive\" onto each tab.",
		Symbols: []string{"Tabs", "TabsConfig", "TabItem"},
		Related: []string{"tabnav", "segmented", "segmentedlinks", "codetabs"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Three panels with local signal",
				Description: "Each tab maps 1:1 to a pre-rendered panel with StateAttrs enabled.",
				Demo:        exampleTabsThreePanels,
				Source:      []string{"exampleTabsThreePanels"},
			},
			{
				ID:          "slice-vacate",
				Title:       "Initial tab from store.Slice with VacateHidden",
				Description: "Seed the starting index from a package-level store.Slice[int] and defer inactive panel markup until opened.",
				RenderCtx:   exampleTabsSliceVacate,
				Source:      []string{"guideTabsSlice", "exampleTabsSliceVacate"},
			},
		},
	},
	"tabnav": {
		Use:     "Navigate between peer routes or query-backed views where the server settles the active tab on every request and browser Back restores it. Use Tabs for local in-page panels.",
		Notes:   "Label and at least one TabNavItem with Text and Href are required; marking more than one item Current panics so only one link claims aria-current=\"page\". Badge renders as an aria-hidden tabular count inside the link, and End places a trailing control on the same baseline rule.",
		Symbols: []string{"TabNav", "TabNavConfig", "TabNavItem"},
		Related: []string{"tabs", "segmentedlinks", "breadcrumbs"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "URL-backed tabs with counts and trailing action",
				Description: "Click any tab to navigate via ?guide-tab= so the server sets aria-current=\"page\" and browser Back restores the prior tab.",
				RenderCtx:   exampleTabNavWithEndAction,
				Source:      []string{"exampleTabNavWithEndAction"},
			},
		},
	},
	"segmentedlinks": {
		Use:     "Switch between URL-backed filters or display modes in a compact segmented strip. Use SegmentedControl when the choice belongs to a form input or local signal rather than navigation.",
		Notes:   "Requires Label and non-empty Items, each with Text and Href. Current sets aria-current=\"true\" on the active link; unsafe URLs degrade to aria-disabled spans. Set IconOnly with registered Icon names to render compact icon switches where Text becomes aria-label and title.",
		Symbols: []string{"SegmentedLinks", "SegmentedLinksConfig", "SegmentLink"},
		Related: []string{"segmented", "tabnav", "filtertoolbar"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Query-backed filter strip with counts",
				Description: "Each segment updates ?guide-status= while showing its item count and server-selected aria-current=\"true\" state.",
				RenderCtx:   exampleSegmentedLinksFilter,
				Source:      []string{"exampleSegmentedLinksFilter"},
			},
			{
				ID:          "icon-only",
				Title:       "Icon-only view switcher",
				Description: "IconOnly hides visible text while keeping Text as aria-label and title and updating ?guide-view=.",
				RenderCtx:   exampleSegmentedLinksIconOnly,
				Source:      []string{"exampleSegmentedLinksIconOnly"},
			},
		},
	},
	"sidebar": {
		Use:     "Provide primary multi-section navigation for an app or documentation shell, adapting into a slide-over drawer below md (or lg with DrawerBreakpoint).",
		Notes:   "Sidebar returns a component.Component (call .Render() or mount in a layout slot); pass the same SidebarConfig to MountSidebar so the drawer matches the inline rail. Variant defaults to SidebarPersistent; SidebarCollapsible persists state in localStorage under CollapseStorageKey unless Collapse is SidebarCollapseExpanded or SidebarCollapseCollapsed. Set CurrentPath, Active, or MatchPath for active-link highlighting, Open on parent items to expand groups initially, and SuppressDrawerTrigger when relocating the hamburger with SidebarDrawerTrigger.",
		Symbols: []string{"Sidebar", "SidebarConfig", "SidebarItem", "SidebarVariant", "SidebarCollapse"},
		Related: []string{"sidebardrawertrigger", "sidebarbrand", "section-menu"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Persistent rail with brand, open group, active link, and counts",
				Description: "SectionLabels, RaisedCurrent, Prepend brand, an initially open group, and a muted footer.",
				Demo:        exampleSidebarActiveAndOpenGroup,
				Source:      []string{"guideSidebarConfig", "exampleSidebarActiveAndOpenGroup"},
			},
			{
				ID:          "compact-docs",
				Title:       "Compact documentation rail",
				Description: "Compact tightens link rows and switches to a thin current-page marker.",
				Demo:        exampleSidebarCompactDocs,
				Source:      []string{"exampleSidebarCompactDocs"},
			},
		},
	},
	"sidebardrawertrigger": {
		Use:     "Place a sidebar's drawer toggle in a separate top header bar while setting SuppressDrawerTrigger: true on the Sidebar itself.",
		Notes:   "Pass the same SidebarConfig (especially DrawerName, Variant, Compact, and DrawerBreakpoint) to Sidebar, SidebarDrawerTrigger, and MountSidebar. The trigger hides at or above md (48rem), or lg (64rem) when DrawerBreakpoint is StackBelowLG; Variant SidebarOffCanvas keeps it visible at all widths. Set Compact to show a labelled pill using NavLabel instead of an icon-only hamburger.",
		Symbols: []string{"SidebarDrawerTrigger", "SidebarConfig", "SidebarVariant"},
		Related: []string{"sidebar", "sidebarbrand", "drawer"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Always-visible off-canvas trigger paired with a brand",
				Description: "SidebarOffCanvas keeps the trigger visible on desktop and opens the mounted ui-sidebar-drawer widget.",
				Demo:        exampleSidebarDrawerTriggerOffCanvas,
				Source:      []string{"exampleSidebarDrawerTriggerOffCanvas"},
			},
		},
	},
	"sidebarbrand": {
		Use:     "Display the product or workspace mark at the top of a Sidebar via SidebarConfig.Prepend.",
		Notes:   "Name is required and panics if empty; Sub adds a muted subtitle line. Leave Logo empty to draw the name's initial in a square Avatar tile, or pass an image URL in Logo. Inside a collapsed SidebarCollapsible rail (data-collapsed=\"true\"), SidebarBrand centers the tile and visually clips the text while keeping it accessible to screen readers.",
		Symbols: []string{"SidebarBrand", "SidebarBrandConfig"},
		Related: []string{"sidebar", "sidebardrawertrigger", "avatar"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Initial tile vs. custom logo image",
				Description: "Compare the default initial fallback with an explicit square Logo image.",
				Demo:        exampleSidebarBrandLogoAndInitial,
				Source:      []string{"exampleSidebarBrandLogoAndInitial"},
			},
			{
				ID:          "collapsed-rail",
				Title:       "Brand inside a server-collapsed sidebar rail",
				Description: "With SidebarCollapseCollapsed, the tile centers automatically while keeping the brand name for assistive tech.",
				Demo:        exampleSidebarBrandCollapsedRail,
				Source:      []string{"exampleSidebarBrandCollapsedRail"},
			},
		},
	},
	"section-menu": {
		Use:     "Render grouped section navigation as a sticky filterable rail on wide viewports and a current-page trigger pill plus bottom sheet below SwapAt (900px by default).",
		Notes:   "Lives in core-ui/interactive. Mount the matching sheet once at startup with widget.MountBuilder(r, interactive.SectionMenuDrawer(cfg)) (or SectionMenuDrawerFunc for per-request items) using the same DrawerName. Set Filter for client-side substring filtering with highlighted matches and an empty status announcement, Active on the current SectionItem to mark aria-current=\"page\" and label the mobile pill, and Collapsed on SectionGroup to start groups closed in the sheet unless they contain the active link. Groups with Href link directly while keeping an independent disclosure toggle in the sheet.",
		Symbols: []string{"interactive.SectionMenu", "interactive.SectionMenuConfig", "interactive.SectionGroup", "interactive.SectionItem"},
		Related: []string{"sidebar", "anchoredrail", "bottomsheet"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Filtered rail with linked group headers and custom empty text",
				Description: "Reuses the site's mounted demo-section-menu sheet so the inline trigger works alongside the desktop filter.",
				Demo:        exampleSectionMenuFilteredRail,
				Source:      []string{"exampleSectionMenuFilteredRail"},
			},
		},
	},
	"toc": {
		Use:     "List in-page headings as fragment links and highlight whichever heading is currently in view as the reader scrolls.",
		Notes:   "Each TOCItem requires ID (without '#') and Label; Level (1–6, default 2) controls nesting indentation. Set Target to the CSS selector of the region whose headings headless-toc observes to toggle aria-current=\"true\"; omit Target for a static anchor list. Label defaults to 'On this page'. Set PhoneSheet (with optional PhoneSheetTop and Breakpoint) to fold long outlines into a popover sheet on narrow viewports; plain fragment links work with zero JS.",
		Symbols: []string{"TableOfContents", "TOCConfig", "TOCItem"},
		Related: []string{"anchoredrail", "steprail", "backtotop"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Nested heading levels targeting a scrollable region",
				Description: "Level 2, 3, and 4 entries wired to matching headings inside a bounded Box.",
				Demo:        exampleTOCBoundedScroll,
				Source:      []string{"exampleTOCBoundedScroll"},
			},
		},
	},
	"anchoredrail": {
		Use:     "Provide a sticky in-page rail with optional ordinal eyebrows and item counts that tracks major sections. Use TableOfContents for nested prose headings.",
		Notes:   "Label and Items (each with Anchor without '#' and Text) are required; Eyebrow and non-zero Count render as chips. Set ObserveSelector to enable headless-rail scroll-spy against TargetSelector (defaults to .fui-section[id]). Set PhoneSheet (with SwapAt and optional PhoneSheetTop) to collapse the rail into a pill-triggered bottom sheet on narrow viewports.",
		Symbols: []string{"AnchoredRail", "AnchoredRailConfig", "RailItem"},
		Related: []string{"toc", "steprail", "section-menu"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Observed sections with eyebrows and counts",
				Description: "ObserveSelector tracks the three ui.Section blocks (.fui-section[id]) inside the bounded container.",
				Demo:        exampleAnchoredRailObserved,
				Source:      []string{"exampleAnchoredRailObserved"},
			},
		},
	},
	"steprail": {
		Use:     "Sticky numbered side-rail jump list for a long single-page tutorial, setup checklist, or onboarding guide (like /get-started). Pair it beside numbered sections so readers see which step is active and can jump directly to any #anchor section. Use ProgressSteps for multi-step form progression or TOC for auto-extracted doc headings.",
		Notes:   "Requires at least one StepRailItem; ActiveIndex selects the initial highlighted step (0-based, or -1 for none) and panics if out of range. Set ObserveSelector (and optional TargetSelector, default .fui-section[id]) to arm headless-rail so clicking any rail entry or scrolling through sections updates the active step live. Each Anchor becomes href=\"#<Anchor>\" with fragment-unsafe characters percent-encoded. Meta and MetaHref append a supplemental text or link line below the list. Renders as a sticky complementary aside that drops stickiness automatically inside containers <= 720px.",
		Symbols: []string{"StepRail", "StepRailConfig", "StepRailItem"},
		Related: []string{"anchoredrail", "toc", "progresssteps", "stepwizard"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Interactive 4-step deployment guide with live active-step tracking",
				Description: "Tap any step in the rail to jump to that section and move the active highlight immediately; ObserveSelector also updates the active step as you scroll.",
				RenderCtx:   exampleStepRailLinked,
				Source:      []string{"exampleStepRailLinked"},
			},
		},
	},
	"backtotop": {
		Use:     "Offer a floating return-to-top anchor on long pages that stays hidden until the reader scrolls past ThresholdPx.",
		Notes:   "Renders a semantic <a> with href=\"#top\" (or href=\"#<ScrollTarget>\", fragment-escaped, when ScrollTarget is set) so it degrades without script. Defaults: Position BackToTopBottomRight, ThresholdPx 400, Smooth BackToTopSmooth, Size BackToTopMD, Variant BackToTopPrimary, and localized 'Back to top' aria-label. Set ScrollTarget to an element ID (with or without '#') to scroll to a specific landmark instead of the top of the document, or Smooth: BackToTopInstant to disable smooth scrolling.",
		Symbols: []string{"BackToTop", "BackToTopConfig", "BackToTopPosition", "BackToTopVariant"},
		Related: []string{"skiplink", "toc", "anchoredrail"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Targeted bottom-left secondary variant",
				Description: "Anchors to BackToTopBottomLeft with a lower threshold and returns focus to a specific heading.",
				Demo:        exampleBackToTopConfigured,
				Source:      []string{"exampleBackToTopConfigured"},
			},
		},
	},
	"skiplink": {
		Use:     "Let keyboard and screen-reader users jump past repeated header and navigation chrome on the first Tab press (WCAG 2.4.1). Place it as the first focusable element inside <body>.",
		Notes:   "Target defaults to \"main-content\" and renders href=\"#<Target>\"; give the target landmark a matching id (and tabindex=\"-1\" if it is a non-focusable container). Text defaults to the localized 'Skip to main content' using Ctx. The link stays visually off-screen until keyboard focus lands on it.",
		Symbols: []string{"SkipLink", "SkipLinkConfig"},
		Related: []string{"backtotop", "breadcrumbs", "sidebar"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Custom target landmark for keyboard focus",
				Description: "Tab from the button into the hidden SkipLink, then press Enter to move focus directly to the target box.",
				Demo:        exampleSkipLinkWithTarget,
				Source:      []string{"exampleSkipLinkWithTarget"},
			},
		},
	},
	"tree": {
		Use:     "Present hierarchical collections such as file trees or nested categories with WAI-ARIA treeview keyboard navigation.",
		Notes:   "ID, Label, and at least one TreeItem are required; every TreeItem needs a unique fragment-safe ID and Label. ArrowUp/ArrowDown move across visible nodes, ArrowRight expands a closed branch or moves into its first child, ArrowLeft collapses an open branch or moves to its parent, Home/End jump to ends, and character keys perform type-ahead. Set LazyPath together with LazySignalPrefix to fetch children on first expand; static branches and leaf Href links work without script.",
		Symbols: []string{"Tree", "TreeConfig", "TreeItem"},
		Related: []string{"collapsible", "sidebar", "section-menu"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Multi-level hierarchy with selected node and links",
				Description: "Three levels deep with roving tabindex, keyboard expansion, type-ahead, and working leaf links.",
				Demo:        exampleTreeNestedSelection,
				Source:      []string{"exampleTreeNestedSelection"},
			},
		},
	},
	"languagemenu": {
		Use:     "Render a globe-triggered language switcher that links the current page and query string in every locale registered with framework.WithLocalePrefixes.",
		Notes:   "Pass the request context in Ctx; without path locales configured, LanguageMenu returns empty HTML so layouts can render it unconditionally. Each item emits rel=\"alternate\", hreflang, and lang, displays each language's autonym by default (override per tag with Names), and marks the active locale with aria-checked=\"true\". Position anchors the panel (use MenuBottomEnd in top-right headers). This docs site has no locale-prefixed routes, so the interactive preview demonstrates the same radio-menu selection pattern without dead /es/ links.",
		Symbols: []string{"LanguageMenu", "LanguageMenuConfig"},
		Related: []string{"menu", "dropdown", "themetoggle"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Interactive radio menu with right-aligned panel",
				Description: "Demonstrates MenuBottomEnd alignment, globe trigger icon, and keyboard-selectable radio items.",
				Demo:        exampleLanguageMenuInteractivePreview,
				Source:      []string{"exampleLanguageMenuInteractivePreview"},
			},
			{
				ID:          "no-locale-fallback",
				Title:       "Safe empty render without locale prefixes",
				Description: "Calling LanguageMenu with a context that has no PathLocales returns empty HTML so callers need no guard.",
				Demo:        exampleLanguageMenuNoLocaleFallback,
				Source:      []string{"exampleLanguageMenuNoLocaleFallback"},
			},
		},
	},
	"menu": {
		Use:     "Display a dropdown list of commands, navigation links, radio/checkbox options, or nested submenus with full WAI-ARIA role=\"menu\" keyboard navigation. Use ActionList for a non-menu panel or Dropdown for arbitrary popover content.",
		Notes:   "Built on native <details>/<summary> enhanced by headless-disclosure and headless-menu: ArrowDown/ArrowUp traverse enabled items, Home/End jump to ends, character keys type-ahead, ArrowRight/ArrowLeft open and close Children submenus, and Escape or outside click dismisses the panel and returns focus to the trigger. Trigger modes: Label, Icon+Label, IconOnly ('more' glyph), Avatar, TriggerHTML, or TriggerElement. Items support Href, RPC/Do, Action (CSRF form), Copy, Radio, Check, Disabled, Danger, Separator, and Children. Set LazyPanel to defer panel DOM until first open.",
		Symbols: []string{"Menu", "MenuConfig", "MenuItem", "MenuPosition", "MenuCopy"},
		Related: []string{"dropdown", "actionlist", "languagemenu", "columnpicker"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Icons, submenu, checkboxes, copy, and danger RPC",
				Description: "Combines navigation, clipboard copy with toast, nested radio submenu, checkbox state, disabled item, separator, and a danger RPC action.",
				Demo:        exampleMenuActionsAndStates,
				Source:      []string{"exampleMenuActionsAndStates"},
			},
			{
				ID:          "triggers",
				Title:       "IconOnly and Avatar triggers aligned to bottom-end",
				Description: "Compact row-actions and account-avatar triggers using MenuBottomEnd.",
				Demo:        exampleMenuTriggers,
				Source:      []string{"exampleMenuTriggers"},
			},
		},
	},
	"dropdown": {
		Use:     "Toggle a lightweight anchored panel holding arbitrary markup (status summaries, mixed links, or inline controls) with click-outside and Escape dismissal. Use ui.Menu when the panel is a command list needing role=\"menu\" arrow-key roving.",
		Notes:   "Lives in core-ui/interactive. Dropdown injects data-cui-dropdown, aria-expanded=\"false\", and aria-haspopup=\"true\" onto trigger, and data-cui-dropdown-panel plus hidden onto panel. Outside clicks and Escape close the panel and reset aria-expanded while letting standard Tab focus work across mixed controls inside the panel.",
		Symbols: []string{"interactive.Dropdown"},
		Related: []string{"menu", "tooltip", "collapsible", "actionlist"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Arbitrary content panel with status and link action",
				Description: "Contrasts Dropdown's free-form panel content against ui.Menu's strict menuitem list.",
				Demo:        exampleDropdownRichPanel,
				Source:      []string{"exampleDropdownRichPanel"},
			},
		},
	},
	"tooltip": {
		Use:     "Attach a short, non-essential hint or keyboard shortcut label to an already-focusable control on hover and keyboard focus. Never put required instructions or interactive controls inside a tooltip.",
		Notes:   "Text is required and panics if empty. Tooltip wraps the trigger with a role=\"tooltip\" pop and links it via aria-describedby. Placement accepts TooltipTop (default), TooltipBottom, TooltipLeft, or TooltipRight. The headless-tooltip module raises the pop into the top layer, keeps it open while hovering the pop, and closes it on Escape. Always wrap a natively focusable element such as Button or LinkButton.",
		Symbols: []string{"Tooltip", "TooltipConfig", "TooltipPlacement"},
		Related: []string{"dropdown", "shortcuthint", "button"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Four placements on focusable and icon-only buttons",
				Description: "Tab through or hover each control to test TooltipTop, TooltipBottom, TooltipLeft, and TooltipRight; press Escape to dismiss.",
				Demo:        exampleTooltipPlacements,
				Source:      []string{"exampleTooltipPlacements"},
			},
		},
	},
	"collapsible": {
		Use:     "Hide secondary details behind a clickable heading using native <details>/<summary>, working with zero JavaScript and browser find-in-page.",
		Notes:   "Summary is required and panics if empty. Set Open: true to start expanded. Pass the same Name across sibling Collapsibles to form a native mutually exclusive accordion where opening one closes the others. Enter and Space toggle natively, and headless-disclosure adds Escape to close and mirrors aria-expanded.",
		Symbols: []string{"Collapsible", "CollapsibleConfig"},
		Related: []string{"disclosure", "tree", "tabs"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Exclusive accordion group using Name",
				Description: "Sharing Name links native <details> elements so opening one automatically closes the others.",
				Demo:        exampleCollapsibleAccordion,
				Source:      []string{"exampleCollapsibleAccordion"},
			},
			{
				ID:          "rich-body",
				Title:       "Closed and open sections with structured body",
				Description: "Independent collapsibles mixing badges, prose, and links inside their body slots.",
				Demo:        exampleCollapsibleRichBody,
				Source:      []string{"exampleCollapsibleRichBody"},
			},
		},
	},
	"disclosure": {
		Use:     "Reveal a single FAQ answer or block of supporting copy inline via ui.Collapsible. GoFastr uses ui.Collapsible as its single native <details>/<summary> primitive for both collapsible sections and disclosures.",
		Notes:   "Both /components/collapsible and /components/disclosure use ui.Collapsible. Native <details> supports keyboard Enter/Space toggling and browser find-in-page with zero JS; headless-disclosure adds Escape to close. Omit Name so readers can keep multiple FAQ answers open at once, or set Name for an exclusive accordion.",
		Symbols: []string{"Collapsible", "CollapsibleConfig"},
		Related: []string{"collapsible", "tooltip", "dropdown"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Independent FAQ disclosures",
				Description: "Multiple questions without Name so readers can compare answers side by side.",
				Demo:        exampleDisclosureFAQ,
				Source:      []string{"exampleDisclosureFAQ"},
			},
		},
	},
	"modal": {
		Use:     "Interrupt the current workflow for a focused dialog (editing a record, reviewing a form, or confirming an action) with a backdrop, focus trap, and Escape dismissal.",
		Notes:   "Mount the modal once at startup via widget.MountBuilder(r, preset.Modal(name).Hidden().LabelledBy(headingID).Slot(\"body\", body)), optionally scoped with .Pages(...). Add .DeepLink(key, value).DeepLinkParam(param) to mirror open state into the URL query string so reloads and shared links reopen it. Trigger with interactive.OpenOnClick(btn, name) or after a 2xx server response with interactive.OnClick(btn, interactive.Post(path).OnSuccess(interactive.OpenWidget(name))). Dismissal returns focus to the trigger.",
		Symbols: []string{"preset.Modal", "widget.MountBuilder", "interactive.OpenOnClick", "interactive.OpenWidget"},
		Related: []string{"confirmaction", "drawer", "bottomsheet", "rpc-open-widget"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Trigger with a URL deep-link parameter",
				Description: "Opens the mounted site-demo-modal widget and writes ?modal=user-edit&user_id=7 into the URL.",
				Demo:        exampleModalDeepLinkTrigger,
				Source:      []string{"exampleModalDeepLinkTrigger"},
				Setup:       []string{"guideRegisterModal"},
			},
			{
				ID:          "after-rpc",
				Title:       "Open modal only after a 2xx server RPC",
				Description: "Posts to the server first and opens demo-result-modal only when the response succeeds.",
				Demo:        exampleModalAfterRPC,
				Source:      []string{"exampleModalAfterRPC"},
			},
		},
	},
	"confirmaction": {
		Use:     "Guard destructive or high-impact mutations behind a two-step alertdialog that focuses Cancel by default before posting an RPC.",
		Notes:   "ui.ConfirmAction returns (triggerHTML, *widget.Builder); mount the returned builder once at startup with widget.MountBuilder(r, modal). Required fields: Name, TriggerLabel, Title, Body, and RPCPath. TriggerVariant defaults to \"danger\" and RPCMethod defaults to \"POST\"; CancelLabel and ConfirmLabel default to localized strings. Cancel receives initial focus unless AutofocusConfirm is true, and SuccessSignal writes a 2xx response body to a bound signal. Below, the live trigger targets the site's pre-mounted opt-delete-fail-n1 alertdialog so Cancel and Confirm can be tested safely without deleting demo rows.",
		Symbols: []string{"ConfirmAction", "ConfirmActionConfig", "widget.MountBuilder"},
		Related: []string{"modal", "optimisticdelete", "button"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Trigger wired to a mounted alertdialog",
				Description: "Opens a real role=\"alertdialog\" with Cancel focused first and a safe 422 demo handler on Confirm.",
				Demo:        exampleConfirmActionWired,
				Source:      []string{"exampleConfirmActionWired"},
			},
		},
	},
	"drawer": {
		Use:     "Slide an edge-mounted panel over the current screen for filters, inspectors, or navigation while keeping the underlying page mounted.",
		Notes:   "Build with preset.Drawer(name) (left edge by default; chain .Mount(widget.EdgeRight) for a right-edge panel), add .Hidden(), .LabelledBy(headingID), and .Slot(\"body\", body), then mount once via widget.MountBuilder(r, builder). Includes backdrop, focus trap, scroll lock, Escape, click-outside dismissal, and optional .DeepLink(...). Trigger directly with interactive.OpenOnClick or after an RPC with interactive.OpenWidget.",
		Symbols: []string{"preset.Drawer", "widget.MountBuilder", "interactive.OpenOnClick", "interactive.OpenWidget"},
		Related: []string{"drawerbar", "bottomsheet", "modal", "sidebar"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Direct and RPC-backed triggers for a mounted drawer",
				Description: "Both triggers open the mounted site-demo-drawer widget directly or after a 2xx POST.",
				Demo:        exampleDrawerTriggers,
				Source:      []string{"exampleDrawerTriggers"},
				Setup:       []string{"guideRegisterDrawer"},
			},
		},
	},
	"drawerbar": {
		Use:     "The sticky top header bar inside a slide-over detail drawer opened from a list (app.InterceptFrom). Gives the user Close (×), the record's URL path, Previous/Next record stepping (^/v), Copy link, and Open as full page — while the underlying list stays mounted.",
		Notes:   "Render DrawerBar at the top of a detail screen when _, ok := app.OverlayFromContext(ctx); ok is true. Path is required and panics if empty. Setting either Prev or Next renders both step buttons (an omitted side draws disabled) with data-cui-intercept-swap so stepping swaps records inside the drawer. CopyURL wires an icon-only CopyButton with toast feedback, PageURL opens the canonical standalone page via data-cui-intercept-page, and the close button carries data-cui-intercept-close.",
		Symbols: []string{"DrawerBar", "DrawerBarConfig"},
		Related: []string{"drawer", "copybutton", "pageheader", "listdetail"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Try it live: tap a product to open an intercepted drawer",
				Description: "Tap any row below to slide open a real intercepted drawer with DrawerBar at the top — test × close, ^/v prev/next stepping between products, Copy link, and Open as full page.",
				Demo:        exampleDrawerBarLiveIntercept,
				Source:      []string{"exampleDrawerBarLiveIntercept"},
			},
			{
				ID:          "boundary-step",
				Title:       "Bar anatomy and first-record boundary state",
				Description: "Standalone preview of DrawerBar when Prev is omitted (Previous draws disabled automatically) alongside Next, CopyURL, PageURL, and a trailing action.",
				Demo:        exampleDrawerBarBoundaryStep,
				Source:      []string{"exampleDrawerBarBoundaryStep"},
			},
		},
	},
	"bottomsheet": {
		Use:     "Present a bottom-anchored modal sheet tailored for mobile actions, pickers, or share menus with touch drag-to-dismiss.",
		Notes:   "Build with preset.BottomSheet(name), which mounts at widget.Bottom with Backdrop, Dismissible (Escape and backdrop click), role=\"dialog\", and DragDismiss (~80px downward drag on the handle dismisses the sheet). Mount once via widget.MountBuilder(r, builder.Hidden().LabelledBy(headingID).Slot(\"body\", body)). Add data-cui-action=\"close\" to any button inside the sheet body for explicit button dismissal.",
		Symbols: []string{"preset.BottomSheet", "widget.MountBuilder", "interactive.OpenOnClick", "interactive.OpenWidget"},
		Related: []string{"drawer", "modal", "section-menu"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Icon trigger and RPC-backed trigger for a mounted sheet",
				Description: "Opens the mounted site-demo-bottomsheet widget directly or after a 2xx server response.",
				Demo:        exampleBottomSheetTriggers,
				Source:      []string{"exampleBottomSheetTriggers"},
				Setup:       []string{"guideRegisterBottomSheet"},
			},
		},
	},
}

func exampleBreadcrumbsCompactMobile() render.HTML {
	return ui.Cluster(ui.ClusterConfig{NoWrap: true, Shrink: true, Gap: ui.GapSM},
		ui.Breadcrumbs(ui.BreadcrumbsConfig{
			ID:            "guide-breadcrumbs-compact",
			Label:         "Invoice location",
			CompactMobile: true,
		},
			ui.Crumb{Text: "Home", Href: "/"},
			ui.Crumb{Text: "Docs", Href: "/docs/"},
			ui.Crumb{Text: "Components", Href: "/components/"},
			ui.Crumb{Text: "Navigation", Href: "/components/#navigation"},
			ui.Crumb{Text: "Breadcrumbs"},
		),
	)
}

func exampleBreadcrumbsItemsSlice() render.HTML {
	return ui.Breadcrumbs(ui.BreadcrumbsConfig{
		ID:    "guide-breadcrumbs-items",
		Label: "Catalog location",
		Items: []ui.Crumb{
			{Text: "Examples", Href: "/examples"},
			{Text: "Catalog", Href: "/examples/catalog"},
			{Text: "Pour-over kettle", Href: "/examples/catalog/kettle", Current: true},
		},
	})
}

func exampleTabsThreePanels() render.HTML {
	return ui.Tabs(ui.TabsConfig{
		ID:         "guide-tabs-service",
		SignalName: "guide-tabs-service",
		StateAttrs: true,
		Tabs: []ui.TabItem{
			{
				Label: "Overview",
				Content: ui.Stack(ui.StackConfig{Gap: ui.GapSM},
					ui.StatusBadge(ui.StatusBadgeConfig{Label: "Healthy", Variant: ui.StatusSuccess}),
					html.Paragraph(html.TextConfig{}, render.Text("Primary API serving orders, billing, and webhook delivery across three availability zones.")),
				),
			},
			{
				Label: "Endpoints",
				Content: ui.Stack(ui.StackConfig{Gap: ui.GapSM},
					html.Paragraph(html.TextConfig{}, render.Text("GET /api/orders, POST /api/orders, and GET /api/orders/{id} share this service config.")),
				),
			},
			{
				Label: "Limits",
				Content: ui.Stack(ui.StackConfig{Gap: ui.GapSM},
					html.Paragraph(html.TextConfig{}, render.Text("600 requests/minute per API key; 4 MiB maximum request body.")),
				),
			},
		},
	})
}

func exampleTabsSliceVacate(ctx context.Context) render.HTML {
	return ui.Tabs(ui.TabsConfig{
		ID:           "guide-tabs-slice",
		Slice:        guideTabsSlice,
		VacateHidden: true,
		Ctx:          ctx,
		Tabs: []ui.TabItem{
			{
				Label:   "Draft",
				Content: html.Paragraph(html.TextConfig{}, render.Text("Inactive panel content stays stashed in JSON until you select Draft.")),
			},
			{
				Label:   "Published",
				Content: html.Paragraph(html.TextConfig{}, render.Text("Published opens first because the typed store slice defaults to index 1.")),
			},
			{
				Label:   "Archived",
				Content: html.Paragraph(html.TextConfig{}, render.Text("VacateHidden keeps heavy inactive tabs out of the initial live DOM.")),
			},
		},
	})
}

func exampleTabNavWithEndAction(ctx context.Context) render.HTML {
	active := guideQuery(ctx).Get("guide-tab")
	if active != "deployments" && active != "audit" {
		active = "overview"
	}
	copy := map[string]string{
		"overview":    "Overview: 3 healthy services across eu-west-1.",
		"deployments": "Deployments: v2.4.1 promoted 14 minutes ago.",
		"audit":       "Audit log: 12 signed admin actions in the last 24 hours.",
	}[active]
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		ui.TabNav(ui.TabNavConfig{
			ID:    "guide-tabnav-components",
			Label: "Service views",
			Items: []ui.TabNavItem{
				{Text: "Overview", Href: "/components/tabnav?guide-tab=overview", Current: active == "overview", Badge: "3"},
				{Text: "Deployments", Href: "/components/tabnav?guide-tab=deployments", Current: active == "deployments", Badge: "14"},
				{Text: "Audit log", Href: "/components/tabnav?guide-tab=audit", Current: active == "audit", Badge: "12"},
			},
			End: ui.LinkButton(ui.LinkButtonConfig{
				Label:   "All components",
				Href:    "/components/",
				Variant: ui.ButtonGhost,
				Size:    ui.ButtonSizeSmall,
			}),
		}),
		ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Outlined: true, ExtraAttrs: html.Attrs{"data-guide-tabnav-view": active}},
			html.Paragraph(html.TextConfig{}, render.Text(copy)),
		),
	)
}

func exampleSegmentedLinksFilter(ctx context.Context) render.HTML {
	status := guideQuery(ctx).Get("guide-status")
	if status != "open" && status != "closed" {
		status = "all"
	}
	return ui.Stack(ui.StackConfig{Gap: ui.GapSM},
		ui.SegmentedLinks(ui.SegmentedLinksConfig{
			Label: "Guide issue status",
			Items: []ui.SegmentLink{
				{Text: "All", Href: "/components/segmentedlinks?guide-status=all", Count: "24", Current: status == "all"},
				{Text: "Open", Href: "/components/segmentedlinks?guide-status=open", Count: "9", Current: status == "open"},
				{Text: "Closed", Href: "/components/segmentedlinks?guide-status=closed", Count: "15", Current: status == "closed"},
			},
		}),
		html.Paragraph(html.TextConfig{ExtraAttrs: html.Attrs{"data-guide-seglinks-status": status}},
			render.Text("Active filter: "),
			html.Strong(html.TextConfig{}, render.Text(status)),
		),
	)
}

func exampleSegmentedLinksIconOnly(ctx context.Context) render.HTML {
	view := guideQuery(ctx).Get("guide-view")
	if view != "grid" && view != "table" {
		view = "list"
	}
	return ui.Stack(ui.StackConfig{Gap: ui.GapSM},
		ui.SegmentedLinks(ui.SegmentedLinksConfig{
			Label:    "Guide layout mode",
			IconOnly: true,
			Items: []ui.SegmentLink{
				{Text: "List view", Href: "/components/segmentedlinks?guide-view=list", Icon: icons.List, Current: view == "list"},
				{Text: "Grid view", Href: "/components/segmentedlinks?guide-view=grid", Icon: icons.Grid, Current: view == "grid"},
				{Text: "Table view", Href: "/components/segmentedlinks?guide-view=table", Icon: icons.Table, Current: view == "table"},
			},
		}),
		html.Paragraph(html.TextConfig{ExtraAttrs: html.Attrs{"data-guide-seglinks-view": view}},
			render.Text("Active layout: "),
			html.Strong(html.TextConfig{}, render.Text(view)),
		),
	)
}

func guideSidebarConfig() ui.SidebarConfig {
	return ui.SidebarConfig{
		NavLabel:      "Guide workspace navigation",
		Variant:       ui.SidebarCollapsible,
		DrawerName:    "guide-sidebar-drawer",
		SectionLabels: true,
		RaisedCurrent: true,
		CurrentPath:   "/components/sidebar",
		Prepend: app.NewStaticComponent(ui.SidebarBrand(ui.SidebarBrandConfig{
			Name: "Acme",
			Sub:  "Workspace",
		})),
		Items: []ui.SidebarItem{
			{
				Label: "Navigation",
				Open:  true,
				Children: []ui.SidebarItem{
					{Label: "Sidebar", Href: "/components/sidebar", Icon: ui.Icon(icons.Layers, ui.IconConfig{Size: "16"}), Count: render.Text("15")},
					{Label: "Tabs", Href: "/components/tabs", Icon: ui.Icon(icons.Columns, ui.IconConfig{Size: "16"})},
					{Label: "Breadcrumbs", Href: "/components/breadcrumbs", Icon: ui.Icon(icons.Bookmark, ui.IconConfig{Size: "16"})},
				},
			},
			{
				Label: "Reference",
				Children: []ui.SidebarItem{
					{Label: "All docs", Href: "/docs/", Icon: ui.Icon(icons.BookOpen, ui.IconConfig{Size: "16"})},
					{Label: "All components", Href: "/components/", Icon: ui.Icon(icons.Grid, ui.IconConfig{Size: "16"})},
				},
			},
		},
		Footer: ui.Muted(render.Text("v2 workspace")),
	}
}

func exampleSidebarActiveAndOpenGroup() render.HTML {
	return ui.Box(ui.BoxConfig{Outlined: true},
		ui.Sidebar(guideSidebarConfig()).Render(),
	)
}

func guideSidebarCompactConfig() ui.SidebarConfig {
	return ui.SidebarConfig{
		Title:      "Documentation",
		NavLabel:   "Guide documentation navigation",
		Variant:    ui.SidebarPersistent,
		Compact:    true,
		DrawerName: "guide-sidebar-compact",
		Items: []ui.SidebarItem{
			{Label: "Overview", Href: "/docs/"},
			{Label: "Sidebar", Href: "/components/sidebar", Active: true},
			{Label: "Section Menu", Href: "/components/section-menu"},
		},
	}
}

func exampleSidebarCompactDocs() render.HTML {
	return ui.Box(ui.BoxConfig{Outlined: true},
		ui.Sidebar(guideSidebarCompactConfig()).Render(),
	)
}

func exampleSidebarDrawerTriggerOffCanvas() render.HTML {
	cfg := gallery.SidebarShowcaseConfig
	cfg.Variant = ui.SidebarOffCanvas
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Outlined: true},
		ui.Cluster(ui.ClusterConfig{Align: ui.AlignCenter, Justify: ui.JustifyBetween, Gap: ui.GapMD},
			ui.SidebarBrand(ui.SidebarBrandConfig{Name: "Docs", Sub: "Off-canvas shell"}),
			ui.SidebarDrawerTrigger(cfg),
		),
	)
}

func exampleSidebarBrandLogoAndInitial() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Outlined: true},
			ui.SidebarBrand(ui.SidebarBrandConfig{
				Name: "Northwind",
				Sub:  "Operations",
			}),
		),
		ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Outlined: true},
			ui.SidebarBrand(ui.SidebarBrandConfig{
				Name: "GoFastr",
				Sub:  "Component guide",
				Logo: "/__gofastr/icons/icon-192.png",
			}),
		),
	)
}

func guideSidebarBrandRailConfig() ui.SidebarConfig {
	return ui.SidebarConfig{
		DrawerTitle: "Meridian",
		NavLabel:    "Guide collapsed brand rail",
		Variant:     ui.SidebarCollapsible,
		Collapse:    ui.SidebarCollapseCollapsed,
		DrawerName:  "guide-brand-rail",
		Prepend: app.NewStaticComponent(ui.SidebarBrand(ui.SidebarBrandConfig{
			Name: "Meridian",
			Sub:  "Back office",
		})),
		Items: []ui.SidebarItem{
			{Label: "Home", Href: "/", Icon: ui.Icon(icons.Home, ui.IconConfig{Size: "16"})},
			{Label: "Components", Href: "/components/", Icon: ui.Icon(icons.Grid, ui.IconConfig{Size: "16"}), Active: true},
			{Label: "Docs", Href: "/docs/", Icon: ui.Icon(icons.BookOpen, ui.IconConfig{Size: "16"})},
		},
	}
}

func exampleSidebarBrandCollapsedRail() render.HTML {
	return ui.Box(ui.BoxConfig{Outlined: true},
		ui.Sidebar(guideSidebarBrandRailConfig()).Render(),
	)
}

func exampleSectionMenuFilteredRail() render.HTML {
	return interactive.SectionMenu(interactive.SectionMenuConfig{
		ID:                "guide-section-menu",
		AriaLabel:         "Guide component groups",
		TriggerLabel:      "Browse groups",
		DrawerName:        "demo-section-menu",
		InlineTrigger:     true,
		Filter:            true,
		FilterPlaceholder: "Filter guides",
		FilterEmpty:       "No matching guides",
		Lead:              &interactive.SectionItem{Label: "All components", Href: "/components/"},
		Groups: []interactive.SectionGroup{
			{
				Eyebrow: "01",
				Label:   "Navigation",
				Href:    "/components/#navigation",
				Items: []interactive.SectionItem{
					{Label: "Section Menu", Href: "/components/section-menu", Active: true},
					{Label: "Breadcrumbs", Href: "/components/breadcrumbs"},
					{Label: "Tabs", Href: "/components/tabs"},
					{Label: "Tree", Href: "/components/tree"},
				},
			},
			{
				Eyebrow:   "02",
				Label:     "Overlays",
				Collapsed: true,
				Items: []interactive.SectionItem{
					{Label: "Modal", Href: "/components/modal"},
					{Label: "Drawer", Href: "/components/drawer"},
					{Label: "BottomSheet", Href: "/components/bottomsheet"},
				},
			},
		},
	})
}

func exampleTOCBoundedScroll() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		ui.TableOfContents(ui.TOCConfig{
			ID:     "guide-toc-outline",
			Label:  "Guide outline",
			Target: "#guide-toc-region",
			Items: []ui.TOCItem{
				{ID: "guide-toc-overview", Label: "Overview", Level: 2},
				{ID: "guide-toc-levels", Label: "Heading levels", Level: 3},
				{ID: "guide-toc-deep", Label: "Nested detail", Level: 4},
				{ID: "guide-toc-mobile", Label: "Mobile phone sheet", Level: 2},
			},
		}),
		ui.Box(ui.BoxConfig{ID: "guide-toc-region", Pad: ui.BoxPadMD, Outlined: true, Bounded: true},
			ui.Stack(ui.StackConfig{Gap: ui.GapLG},
				html.Heading(html.HeadingConfig{Level: 3, ID: "guide-toc-overview"}, render.Text("Overview")),
				html.Paragraph(html.TextConfig{}, render.Text("Each TOCItem maps a fragment ID to a visible label so links jump reliably even with JavaScript disabled.")),
				html.Heading(html.HeadingConfig{Level: 4, ID: "guide-toc-levels"}, render.Text("Heading levels")),
				html.Paragraph(html.TextConfig{}, render.Text("Levels 3 through 6 indent progressively so subsections read visually under their parent heading.")),
				html.Heading(html.HeadingConfig{Level: 5, ID: "guide-toc-deep"}, render.Text("Nested detail")),
				html.Paragraph(html.TextConfig{}, render.Text("The headless-toc observer watches Target and sets aria-current=\"true\" on the active link as headings scroll through view.")),
				html.Heading(html.HeadingConfig{Level: 3, ID: "guide-toc-mobile"}, render.Text("Mobile phone sheet")),
				html.Paragraph(html.TextConfig{}, render.Text("Enable PhoneSheet on long documentation pages to fold the outline into a bottom sheet below md or lg.")),
			),
		),
	)
}

func exampleAnchoredRailObserved() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		ui.AnchoredRail(ui.AnchoredRailConfig{
			ID:              "guide-rail-nav",
			Label:           "Release checklist",
			ObserveSelector: "#guide-rail-sections",
			Items: []ui.RailItem{
				{Eyebrow: "01", Text: "Schema", Anchor: "guide-rail-schema", Count: 3},
				{Eyebrow: "02", Text: "Handlers", Anchor: "guide-rail-handlers", Count: 4},
				{Eyebrow: "03", Text: "Deploy", Anchor: "guide-rail-deploy", Count: 2},
			},
		}),
		ui.Box(ui.BoxConfig{ID: "guide-rail-sections", Pad: ui.BoxPadMD, Outlined: true, Bounded: true},
			ui.Stack(ui.StackConfig{Gap: ui.GapXL},
				ui.Section(ui.SectionConfig{ID: "guide-rail-schema", Heading: "Schema", Compact: true},
					html.Paragraph(html.TextConfig{}, render.Text("Verify migrations, indexes, and foreign keys before cutting a release.")),
				),
				ui.Section(ui.SectionConfig{ID: "guide-rail-handlers", Heading: "Handlers", Compact: true},
					html.Paragraph(html.TextConfig{}, render.Text("Confirm server-side validation, scope checks, and CSRF tokens on every mutating route.")),
				),
				ui.Section(ui.SectionConfig{ID: "guide-rail-deploy", Heading: "Deploy", Compact: true},
					html.Paragraph(html.TextConfig{}, render.Text("Run readiness checks and watch structured logs after rollout.")),
				),
			),
		),
	)
}

func exampleStepRailLinked(ctx context.Context) render.HTML {
	guideSteps := []struct {
		num, anchor, label, summary, cmd string
	}{
		{"01", "guide-step-scaffold", "Scaffold app", "Create a new server-first GoFastr workspace with embedded assets and migrations.", "gofastr new acme-billing"},
		{"02", "guide-step-schema", "Define schema", "Declare typed entities and per-user ownership scopes in Go; SQL migrations generate automatically.", "gofastr generate migrations"},
		{"03", "guide-step-migrate", "Run migrations", "Apply pending forward migrations to SQLite or Postgres before routing traffic.", "gofastr migrate up"},
		{"04", "guide-step-verify", "Verify readiness", "Start the single binary and confirm the /healthz readiness check returns 200 OK.", "curl -fsS http://localhost:8080/healthz"},
	}
	active := 1
	if n, err := strconv.Atoi(guideQuery(ctx).Get("guide-step")); err == nil && n >= 0 && n < len(guideSteps) {
		active = n
	}
	railItems := make([]ui.StepRailItem, len(guideSteps))
	sections := make([]render.HTML, len(guideSteps))
	for i, s := range guideSteps {
		railItems[i] = ui.StepRailItem{Number: s.num, Label: s.label, Anchor: s.anchor}
		var stateRow render.HTML
		if i == active {
			stateRow = ui.StatusBadge(ui.StatusBadgeConfig{Label: "Active in rail", Variant: ui.StatusInfo, Dot: true})
		} else {
			stateRow = ui.LinkButton(ui.LinkButtonConfig{
				Label:   "Mark step " + s.num + " active",
				Href:    "/components/steprail?guide-step=" + strconv.Itoa(i) + "#" + s.anchor,
				Variant: ui.ButtonGhost,
				Size:    ui.ButtonSizeSmall,
			})
		}
		sections[i] = ui.Section(ui.SectionConfig{ID: s.anchor, Heading: s.num + " · " + s.label, Compact: true},
			ui.Stack(ui.StackConfig{Gap: ui.GapSM},
				html.Paragraph(html.TextConfig{}, render.Text(s.summary)),
				html.Code(html.TextConfig{}, render.Text(s.cmd)),
				ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter}, stateRow),
			),
		)
	}
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		ui.StepRail(ui.StepRailConfig{
			Title:           "Deploy walkthrough",
			ActiveIndex:     active,
			ObserveSelector: "#guide-step-rail-sections",
			Meta:            "Read /get-started guide",
			MetaHref:        "/get-started",
			Items:           railItems,
		}),
		ui.Box(ui.BoxConfig{ID: "guide-step-rail-sections", Pad: ui.BoxPadMD, Outlined: true, Bounded: true},
			ui.Stack(ui.StackConfig{Gap: ui.GapXL}, sections...),
		),
	)
}

func exampleBackToTopConfigured() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapSM},
		html.Heading(html.HeadingConfig{Level: 3, ID: "guide-btt-anchor", ExtraAttrs: html.Attrs{"tabindex": "-1"}}, render.Text("Targeted jump landmark")),
		html.Paragraph(html.TextConfig{}, render.Text("Scroll past 300px to reveal the bottom-left secondary BackToTop anchor; activating it scrolls back to this heading and moves keyboard focus here.")),
		ui.BackToTop(ui.BackToTopConfig{
			ID:           "guide-btt-secondary",
			Position:     ui.BackToTopBottomLeft,
			Variant:      ui.BackToTopSecondary,
			Size:         ui.BackToTopSM,
			ThresholdPx:  300,
			ScrollTarget: "guide-btt-anchor",
			Label:        "Return to targeted guide section",
		}),
	)
}

func exampleSkipLinkWithTarget() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter},
			ui.Button(ui.ButtonConfig{ID: "guide-skip-before", Label: "Focus here, then press Tab", Variant: ui.ButtonSecondary}),
			ui.SkipLink(ui.SkipLinkConfig{
				ID:     "guide-skip-link",
				Target: "guide-skip-target",
				Text:   "Skip to guide content",
			}),
		),
		ui.Box(ui.BoxConfig{
			ID:         "guide-skip-target",
			Pad:        ui.BoxPadMD,
			Outlined:   true,
			ExtraAttrs: html.Attrs{"tabindex": "-1"},
		},
			html.Paragraph(html.TextConfig{}, render.Text("Target landmark (#guide-skip-target): activating the focused SkipLink lands keyboard focus right here.")),
		),
	)
}

func exampleTreeNestedSelection() render.HTML {
	return ui.Tree(ui.TreeConfig{
		ID:    "guide-tree-routes",
		Label: "Guide application structure",
		Items: []ui.TreeItem{
			{
				ID:       "guide-tree-app",
				Label:    "app",
				Expanded: true,
				Children: []ui.TreeItem{
					{
						ID:       "guide-tree-screens",
						Label:    "screens",
						Expanded: true,
						Children: []ui.TreeItem{
							{ID: "guide-tree-home", Label: "home.go", Href: "/", Selected: true},
							{ID: "guide-tree-components", Label: "components.go", Href: "/components/"},
						},
					},
					{
						ID:    "guide-tree-assets",
						Label: "assets",
						Children: []ui.TreeItem{
							{ID: "guide-tree-icons", Label: "icons.go", Href: "/components/icon"},
							{ID: "guide-tree-themes", Label: "themes.go", Href: "/components/themepicker"},
						},
					},
				},
			},
			{
				ID:    "guide-tree-docs",
				Label: "docs",
				Children: []ui.TreeItem{
					{ID: "guide-tree-arch", Label: "overview.md", Href: "/docs/"},
					{ID: "guide-tree-examples", Label: "examples.md", Href: "/examples"},
				},
			},
		},
	})
}

func exampleLanguageMenuInteractivePreview() render.HTML {
	return ui.Menu(ui.MenuConfig{
		ID:       "guide-lang-menu",
		Icon:     icons.Globe,
		Label:    "English",
		Position: ui.MenuBottomEnd,
		Items: []ui.MenuItem{
			{Label: "English", Radio: "guide-locale", Checked: true, ExtraAttrs: map[string]string{"lang": "en"}},
			{Label: "Castellano", Radio: "guide-locale", ExtraAttrs: map[string]string{"lang": "es"}},
			{Label: "Français", Radio: "guide-locale", ExtraAttrs: map[string]string{"lang": "fr"}},
		},
	})
}

func exampleLanguageMenuNoLocaleFallback() render.HTML {
	menu := ui.LanguageMenu(ui.LanguageMenuConfig{
		Ctx:      context.Background(),
		ID:       "guide-lang-auto",
		Position: ui.MenuBottomEnd,
		Names:    map[string]string{"es": "Castellano"},
	})
	if menu == "" {
		return ui.Muted(render.Text("LanguageMenu returned empty HTML because no path locales are mounted on this context."))
	}
	return menu
}

func exampleMenuActionsAndStates() render.HTML {
	archiveAction := interactive.Post("/__site/toggle/noop").OnSuccessToast("Draft archived")
	return ui.Stack(ui.StackConfig{Gap: ui.GapSM},
		ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter},
			ui.Muted(render.Text("Invoice ID:")),
			html.Code(html.TextConfig{ID: "guide-menu-invoice-id"}, render.Text("inv_2026_042")),
		),
		ui.Menu(ui.MenuConfig{
			ID:       "guide-menu-actions",
			Icon:     icons.Sliders,
			Label:    "Invoice actions",
			Position: ui.MenuBottomStart,
			Items: []ui.MenuItem{
				{
					Label: "Browse components",
					Href:  "/components/",
					Icon:  ui.Icon(icons.ExternalLink, ui.IconConfig{Size: "16"}),
				},
				{
					Label: "Copy invoice ID",
					Icon:  ui.Icon(icons.Copy, ui.IconConfig{Size: "16"}),
					Copy:  &ui.MenuCopy{Target: "guide-menu-invoice-id", Toast: "Invoice ID copied"},
				},
				{
					Label: "Row density",
					Children: []ui.MenuItem{
						{Label: "Comfortable", Radio: "guide-density", Checked: true},
						{Label: "Compact", Radio: "guide-density"},
					},
				},
				{Label: "Include archived", Check: true},
				{Label: "Export PDF (Enterprise)", Disabled: true},
				{Separator: true},
				{
					Label:  "Archive draft",
					Icon:   ui.Icon(icons.Archive, ui.IconConfig{Size: "16"}),
					Danger: true,
					Do:     &archiveAction,
				},
			},
		}),
	)
}

func exampleMenuTriggers() render.HTML {
	return ui.Cluster(ui.ClusterConfig{Gap: ui.GapMD, Align: ui.AlignCenter},
		ui.Menu(ui.MenuConfig{
			ID:       "guide-menu-icononly",
			Label:    "Row actions",
			IconOnly: true,
			Position: ui.MenuBottomEnd,
			Items: []ui.MenuItem{
				{Label: "View catalog", Href: "/examples/catalog"},
				{Label: "Read docs", Href: "/docs/"},
			},
		}),
		ui.Menu(ui.MenuConfig{
			ID:       "guide-menu-avatar",
			Label:    "Account menu",
			Avatar:   &ui.AvatarConfig{Name: "Ada Lovelace"},
			Position: ui.MenuBottomEnd,
			Items: []ui.MenuItem{
				{Label: "Workspace demo", Href: "/examples/workspace"},
				{Label: "Components", Href: "/components/"},
			},
		}),
	)
}

func exampleDropdownRichPanel() render.HTML {
	trigger := ui.Button(ui.ButtonConfig{
		ID:      "guide-dropdown-trigger",
		Label:   "System status",
		Icon:    icons.Info,
		Variant: ui.ButtonSecondary,
	})
	panel := html.Div(html.DivConfig{ID: "guide-dropdown-panel"},
		ui.Box(ui.BoxConfig{Pad: ui.BoxPadSM},
			ui.Stack(ui.StackConfig{Gap: ui.GapSM},
				ui.StatusBadge(ui.StatusBadgeConfig{Label: "All systems operational", Variant: ui.StatusSuccess}),
				html.Paragraph(html.TextConfig{}, render.Text("Dropdown panels hold any markup with normal Tab focus; press Escape or click outside to close.")),
				ui.LinkButton(ui.LinkButtonConfig{
					Label:   "Compare with Menu",
					Href:    "/components/menu",
					Variant: ui.ButtonGhost,
					Size:    ui.ButtonSizeSmall,
				}),
			),
		),
	)
	return interactive.Dropdown(trigger, panel)
}

func exampleTooltipPlacements() render.HTML {
	return ui.Cluster(ui.ClusterConfig{Gap: ui.GapMD, Align: ui.AlignCenter},
		ui.Tooltip(ui.TooltipConfig{ID: "guide-tip-top", Text: "Top placement (default)", Placement: ui.TooltipTop},
			ui.Button(ui.ButtonConfig{Label: "Top", Variant: ui.ButtonSecondary}),
		),
		ui.Tooltip(ui.TooltipConfig{ID: "guide-tip-bottom", Text: "Bottom placement", Placement: ui.TooltipBottom},
			ui.Button(ui.ButtonConfig{Label: "Bottom", Variant: ui.ButtonSecondary}),
		),
		ui.Tooltip(ui.TooltipConfig{ID: "guide-tip-left", Text: "Start-side placement", Placement: ui.TooltipLeft},
			ui.Button(ui.ButtonConfig{Label: "Left", Variant: ui.ButtonSecondary}),
		),
		ui.Tooltip(ui.TooltipConfig{ID: "guide-tip-right", Text: "Settings (icon-only trigger)", Placement: ui.TooltipRight},
			ui.Button(ui.ButtonConfig{Label: "Settings", Icon: icons.Settings, IconOnly: true, Variant: ui.ButtonGhost}),
		),
	)
}

func exampleCollapsibleAccordion() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapXS},
		ui.Collapsible(ui.CollapsibleConfig{ID: "guide-col-1", Name: "guide-accordion", Summary: "Does it require JavaScript?", Open: true},
			html.Paragraph(html.TextConfig{}, render.Text("No. Native <details>/<summary> handles toggling and browser find-in-page; headless-disclosure adds Escape to close.")),
		),
		ui.Collapsible(ui.CollapsibleConfig{ID: "guide-col-2", Name: "guide-accordion", Summary: "How does exclusive opening work?"},
			html.Paragraph(html.TextConfig{}, render.Text("Giving sibling Collapsibles the same Name sets the HTML details name attribute so opening one closes the others.")),
		),
		ui.Collapsible(ui.CollapsibleConfig{ID: "guide-col-3", Name: "guide-accordion", Summary: "Can I allow multiple sections open?"},
			html.Paragraph(html.TextConfig{}, render.Text("Leave Name empty when readers should be able to compare several panels simultaneously.")),
		),
	)
}

func exampleCollapsibleRichBody() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapXS},
		ui.Collapsible(ui.CollapsibleConfig{ID: "guide-col-closed", Summary: "Release notes (closed initially)"},
			ui.Stack(ui.StackConfig{Gap: ui.GapSM},
				ui.StatusBadge(ui.StatusBadgeConfig{Label: "SSR native", Variant: ui.StatusInfo}),
				html.Paragraph(html.TextConfig{}, render.Text("Structured children render cleanly inside the collapsible content slot.")),
			),
		),
		ui.Collapsible(ui.CollapsibleConfig{ID: "guide-col-open", Summary: "Documentation links (open initially)", Open: true},
			ui.Cluster(ui.ClusterConfig{Gap: ui.GapMD},
				ui.LinkButton(ui.LinkButtonConfig{Href: "/docs/", Label: "Read docs", Variant: ui.ButtonSecondary, Size: ui.ButtonSizeSmall}),
				ui.LinkButton(ui.LinkButtonConfig{Href: "/components/disclosure", Label: "See FAQ disclosure", Variant: ui.ButtonGhost, Size: ui.ButtonSizeSmall}),
			),
		),
	)
}

func exampleDisclosureFAQ() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapXS},
		ui.Collapsible(ui.CollapsibleConfig{ID: "guide-disc-1", Summary: "Is Disclosure a separate constructor?", Open: true},
			html.Paragraph(html.TextConfig{}, render.Text("No. Use ui.Collapsible directly for both general collapsible panels and FAQ disclosures.")),
		),
		ui.Collapsible(ui.CollapsibleConfig{ID: "guide-disc-2", Summary: "Does browser Find (Ctrl/Cmd+F) search inside closed answers?"},
			html.Paragraph(html.TextConfig{}, render.Text("Yes. Modern browsers expand matching native <details> blocks automatically during find-in-page.")),
		),
		ui.Collapsible(ui.CollapsibleConfig{ID: "guide-disc-3", Summary: "Which keys control a focused summary?"},
			html.Paragraph(html.TextConfig{}, render.Text("Press Enter or Space to toggle open state, and Escape to close an open section.")),
		),
	)
}

func exampleModalDeepLinkTrigger() render.HTML {
	return ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM},
		interactive.OpenOnClick(
			ui.Button(ui.ButtonConfig{
				ID:         "guide-modal-deeplink",
				Label:      "Inspect user #7",
				Variant:    ui.ButtonPrimary,
				ExtraAttrs: html.Attrs{"data-cui-deeplink": "user_id=7"},
			}),
			"site-demo-modal",
		),
	)
}

func exampleModalAfterRPC() render.HTML {
	return ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM},
		interactive.OnClick(
			ui.Button(ui.ButtonConfig{
				ID:      "guide-modal-rpc",
				Label:   "Verify then open dialog",
				Variant: ui.ButtonSecondary,
			}),
			interactive.Post("/__site/interactive/open-drawer").
				OnSuccess(interactive.OpenWidget("demo-result-modal")),
		),
	)
}

func exampleConfirmActionWired() render.HTML {
	trigger, _ := ui.ConfirmAction(ui.ConfirmActionConfig{
		Name:           "opt-delete-fail-n1",
		TriggerLabel:   "Delete draft item",
		TriggerVariant: "secondary",
		Title:          "Delete this note?",
		Body:           "The demo handler rejects this with 422 so you can test Cancel and Confirm safely.",
		ConfirmLabel:   "Delete it",
		CancelLabel:    "Keep it",
		RPCPath:        "/__site/optimistic/delete/fail?id=n1",
		SuccessSignal:  "opt-delete-list",
	})
	return ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM}, trigger)
}

func exampleDrawerTriggers() render.HTML {
	return ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM},
		interactive.OpenOnClick(
			ui.Button(ui.ButtonConfig{
				ID:      "guide-drawer-filters",
				Label:   "Filter results",
				Icon:    icons.Filter,
				Variant: ui.ButtonSecondary,
			}),
			"site-demo-drawer",
		),
		interactive.OnClick(
			ui.Button(ui.ButtonConfig{
				ID:      "guide-drawer-rpc",
				Label:   "Load then open drawer",
				Variant: ui.ButtonGhost,
			}),
			interactive.Post("/__site/interactive/open-drawer").
				OnSuccess(interactive.OpenWidget("site-demo-drawer")),
		),
	)
}

func exampleDrawerBarLiveIntercept() render.HTML {
	rows := make([]render.HTML, 0, len(catalogItems))
	for _, it := range catalogItems {
		rows = append(rows, ui.Card(ui.CardConfig{
			Variant:      ui.CardRow,
			Heading:      it.Name,
			HeadingLevel: 3,
			Description:  it.Category + " · " + it.Price + " — tap to open in drawer",
			Href:         "/examples/catalog/" + it.ID,
		}))
	}
	return ui.Stack(ui.StackConfig{Gap: ui.GapSM}, rows...)
}

func exampleDrawerBarBoundaryStep() render.HTML {
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Outlined: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapSM},
			ui.DrawerBar(ui.DrawerBarConfig{
				Path:    "/examples/catalog/kettle",
				Next:    "/examples/catalog/grinder",
				CopyURL: siteOrigin + "/examples/catalog/kettle",
				PageURL: "/examples/catalog/kettle",
				Actions: []render.HTML{
					ui.LinkButton(ui.LinkButtonConfig{
						Label:   "Full catalog",
						Href:    "/examples/catalog",
						Variant: ui.ButtonSecondary,
						Size:    ui.ButtonSizeSmall,
					}),
				},
			}),
			ui.Muted(render.Text("Inline preview: Close (×), mono path, disabled Previous (first item), enabled Next, Copy link, Open as full page, and an optional trailing action.")),
		),
	)
}

func exampleBottomSheetTriggers() render.HTML {
	return ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM},
		interactive.OpenOnClick(
			ui.Button(ui.ButtonConfig{
				ID:      "guide-sheet-share",
				Label:   "Share page",
				Icon:    icons.Share2,
				Variant: ui.ButtonSecondary,
			}),
			"site-demo-bottomsheet",
		),
		interactive.OnClick(
			ui.Button(ui.ButtonConfig{
				ID:      "guide-sheet-rpc",
				Label:   "Prepare share sheet",
				Variant: ui.ButtonGhost,
			}),
			interactive.Post("/__site/interactive/open-drawer").
				OnSuccess(interactive.OpenWidget("site-demo-bottomsheet")),
		),
	)
}

func guideRegisterModal(r *router.Router) {
	body := ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyBetween, Align: ui.AlignCenter, NoWrap: true},
			html.Heading(html.HeadingConfig{Level: 3, ID: "site-demo-modal-heading"}, render.Text("Edit user")),
			ui.Button(ui.ButtonConfig{Label: "Close", Icon: icons.X, IconOnly: true, Variant: ui.ButtonGhost, ExtraAttrs: html.Attrs{"data-cui-action": "close"}}),
		),
		ui.TextField(ui.TextFieldConfig{ID: "edit-name", Name: "display_name", Label: "Display name", Value: "Ada Lovelace"}),
		ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyEnd, Gap: ui.GapSM},
			ui.Button(ui.ButtonConfig{Label: "Cancel", Variant: ui.ButtonGhost, ExtraAttrs: html.Attrs{"data-cui-action": "close"}}),
			ui.Button(ui.ButtonConfig{Label: "Save changes", Variant: ui.ButtonPrimary, ExtraAttrs: html.Attrs{"data-cui-action": "close"}}),
		),
	)
	widget.MountBuilder(r, preset.Modal("site-demo-modal").
		DeepLink("modal", "user-edit").
		DeepLinkParam("user_id").
		LabelledBy("site-demo-modal-heading").
		Slot("body", app.NewStaticComponent(body)).
		Hidden())
}

func guideRegisterDrawer(r *router.Router) {
	body := ui.Stack(ui.StackConfig{Gap: ui.GapLG},
		ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyBetween, Align: ui.AlignCenter, NoWrap: true},
			html.Heading(html.HeadingConfig{Level: 3, ID: "site-demo-drawer-heading"}, render.Text("Filters")),
			ui.Button(ui.ButtonConfig{Label: "Close", Icon: icons.X, IconOnly: true, Variant: ui.ButtonGhost, ExtraAttrs: html.Attrs{"data-cui-action": "close"}}),
		),
		ui.Select(ui.SelectConfig{
			Name:  "status",
			Label: "Status",
			Options: []ui.SelectOption{
				{Value: "all", Text: "All statuses"},
				{Value: "open", Text: "Open"},
				{Value: "shipped", Text: "Shipped"},
			},
		}),
		ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyEnd, Gap: ui.GapSM},
			ui.Button(ui.ButtonConfig{Label: "Reset", Variant: ui.ButtonGhost, ExtraAttrs: html.Attrs{"data-cui-action": "close"}}),
			ui.Button(ui.ButtonConfig{Label: "Apply filters", Variant: ui.ButtonPrimary, ExtraAttrs: html.Attrs{"data-cui-action": "close"}}),
		),
	)
	widget.MountBuilder(r, preset.Drawer("site-demo-drawer").
		LabelledBy("site-demo-drawer-heading").
		Slot("body", app.NewStaticComponent(body)).
		Hidden())
}

func guideRegisterBottomSheet(r *router.Router) {
	body := ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyBetween, Align: ui.AlignCenter, NoWrap: true},
			html.Heading(html.HeadingConfig{Level: 3, ID: "site-demo-sheet-heading"}, render.Text("Share")),
			ui.Button(ui.ButtonConfig{Label: "Close", Icon: icons.X, IconOnly: true, Variant: ui.ButtonGhost, ExtraAttrs: html.Attrs{"data-cui-action": "close"}}),
		),
		ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyBetween, Align: ui.AlignCenter, Gap: ui.GapSM},
			html.Code(html.TextConfig{ID: "share-url"}, render.Text("https://example.com/share/meridian")),
			ui.CopyButton(ui.CopyButtonConfig{Target: "share-url", Label: "Copy link", Icon: icons.Copy, ToastOnCopy: true}),
		),
		ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyEnd},
			ui.Button(ui.ButtonConfig{Label: "Done", Variant: ui.ButtonSecondary, ExtraAttrs: html.Attrs{"data-cui-action": "close"}}),
		),
	)
	widget.MountBuilder(r, preset.BottomSheet("site-demo-bottomsheet").
		LabelledBy("site-demo-sheet-heading").
		Slot("body", app.NewStaticComponent(body)).
		Hidden())
}
