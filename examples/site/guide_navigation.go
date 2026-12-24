package main

import (
	"context"
	"strconv"
	"strings"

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
				Description: "Click any ancestor crumb to step up the billing hierarchy in place (browser Back restores it). CompactMobile hides steps beyond the parent below 48rem and ellipsizes long labels onto one line.",
				RenderCtx:   exampleBreadcrumbsCompactMobile,
				Source:      []string{"exampleBreadcrumbsCompactMobile"},
			},
			{
				ID:          "items-slice",
				Title:       "Items slice with explicit Current",
				Description: "Pass a dynamic Items slice and mark Current even when the active crumb keeps an Href; ancestor steps stay clickable in place.",
				RenderCtx:   exampleBreadcrumbsItemsSlice,
				Source:      []string{"exampleBreadcrumbsItemsSlice"},
			},
		},
	},
	"tabs": {
		Use:     "Switch between pre-rendered views on the same URL using a client signal. Use TabNav when each tab should own a shareable URL and browser history entry.",
		Notes:   "Requires SignalName or a typed store.Slice[int] (Slice sets both the signal name and initial active index; supports up to 24 tabs). ArrowLeft/ArrowRight, Home, and End move across tabs with roving tabindex and skip Disabled tabs; fragment hrefs (or a custom same-origin TabItem.Href) work without script. Set VacateHidden to ship inactive panels in a JSON stash restored on first open, and StateAttrs to mirror data-state=\"active\"/\"inactive\" onto each tab.",
		Symbols: []string{"Tabs", "TabsConfig", "TabItem"},
		Related: []string{"tabnav", "segmented", "segmentedlinks", "codetabs"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Panels with local signal and disabled tab",
				Description: "Each active tab maps 1:1 to a pre-rendered panel with StateAttrs enabled; Disabled skips Audit during click and arrow-key roving.",
				Demo:        exampleTabsThreePanels,
				Source:      []string{"exampleTabsThreePanels"},
			},
			{
				ID:          "slice-vacate",
				Title:       "Starting on a specific tab & external controls",
				Description: "Bind a shared store.Slice[int] to open on Published by default and let outside buttons jump to any tab. VacateHidden keeps inactive panels out of the live DOM until first opened.",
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
		Symbols: []string{"Sidebar", "SidebarConfig", "SidebarItem", "SidebarVariant", "SidebarCollapse", "MountSidebar"},
		Related: []string{"sidebardrawertrigger", "sidebarbrand", "section-menu"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Collapsible rail with brand, open group, active link, and counts",
				Description: "SectionLabels, RaisedCurrent, Prepend brand, an initially open group, Collapse toggle on desktop, and a slide-over drawer with close button on phones.",
				RenderCtx:   exampleSidebarActiveAndOpenGroup,
				Fullscreen:  true,
				Source:      []string{"guideSidebarConfig", "exampleSidebarActiveAndOpenGroup"},
			},
			{
				ID:          "compact-docs",
				Title:       "Compact documentation rail",
				Description: "Compact tightens link rows, switches to a thin current-page marker, and turns the phone trigger into a labelled pill.",
				Demo:        exampleSidebarCompactDocs,
				Source:      []string{"guideSidebarCompactConfig", "exampleSidebarCompactDocs"},
			},
		},
	},
	"sidebardrawertrigger": {
		Use:     "Place a sidebar's drawer toggle in a separate top header bar while setting SuppressDrawerTrigger: true on the Sidebar itself.",
		Notes:   "Pass the same SidebarConfig (especially DrawerName, Variant, Compact, and DrawerBreakpoint) to Sidebar, SidebarDrawerTrigger, and MountSidebar. The trigger hides at or above md (48rem), or lg (64rem) when DrawerBreakpoint is StackBelowLG; Variant SidebarOffCanvas keeps it visible at all widths. Set Compact to show a labelled pill using NavLabel instead of an icon-only hamburger.",
		Symbols: []string{"SidebarDrawerTrigger", "SidebarConfig", "SidebarVariant", "MountSidebar"},
		Related: []string{"sidebar", "sidebarbrand", "drawer"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Always-visible off-canvas trigger paired with a brand",
				Description: "SidebarOffCanvas keeps the icon-only hamburger visible on desktop and opens the mounted ui-sidebar-drawer widget.",
				Demo:        exampleSidebarDrawerTriggerOffCanvas,
				Source:      []string{"exampleSidebarDrawerTriggerOffCanvas"},
			},
			{
				ID:          "labelled-pill",
				Title:       "Compact labelled trigger pill",
				Description: "Set Compact: true to render a labelled pill using NavLabel instead of an icon-only hamburger.",
				Demo:        exampleSidebarDrawerTriggerLabelled,
				Source:      []string{"exampleSidebarDrawerTriggerLabelled"},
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
				Description: "With SidebarCollapseCollapsed, the tile centers automatically at 64px on desktop (toggle Expand at the bottom to reveal the full brand) and keeps the brand name for assistive tech.",
				RenderCtx:   exampleSidebarBrandCollapsedRail,
				Source:      []string{"guideSidebarBrandRailConfig", "exampleSidebarBrandCollapsedRail"},
			},
		},
	},
	"section-menu": {
		Use:     "Render grouped section navigation as a sticky filterable rail on wide viewports and a current-page trigger pill plus bottom sheet below SwapAt (900px by default).",
		Notes:   "Lives in core-ui/interactive. Mount the matching sheet once at startup with widget.MountBuilder(r, interactive.SectionMenuDrawer(cfg)) (or SectionMenuDrawerFunc for per-request items) using the same DrawerName. Set Filter for client-side substring filtering with highlighted matches and an empty status announcement, Active on the current SectionItem to mark aria-current=\"page\" and label the mobile pill, and Collapsed on SectionGroup to start groups closed in the sheet unless they contain the active link. Groups with Href link directly while keeping an independent disclosure toggle in the sheet.",
		Symbols: []string{"interactive.SectionMenu", "interactive.SectionMenuConfig", "interactive.SectionGroup", "interactive.SectionItem", "interactive.SectionMenuDrawer", "widget.MountBuilder"},
		Related: []string{"sidebar", "anchoredrail", "bottomsheet"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Filtered rail with linked group headers and matching mobile sheet",
				Description: "Type in the filter box on desktop, or tap the trigger pill below 900px to open the matching bottom sheet with live search and collapsible groups.",
				Demo:        exampleSectionMenuFilteredRail,
				Source:      []string{"guideSectionMenuConfig", "exampleSectionMenuFilteredRail"},
				Setup:       []string{"guideMountSectionMenu"},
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
		Use:     "Show a sticky numbered jump list beside a single-page tutorial or setup guide. Use ProgressSteps for multi-step forms or TableOfContents for nested document headings.",
		Notes:   "Requires at least one StepRailItem; ActiveIndex selects the initial highlighted step (0-based, or -1 for none) and panics if out of range. Set ObserveSelector (and optional TargetSelector, default .fui-section[id]) to arm headless-rail so clicking any rail entry or scrolling through sections updates the active step live. Each Anchor becomes href=\"#<Anchor>\" with fragment-unsafe characters percent-encoded. Meta and MetaHref append a supplemental text or link line below the list. Renders as a sticky complementary aside that drops stickiness automatically inside containers <= 720px.",
		Symbols: []string{"StepRail", "StepRailConfig", "StepRailItem"},
		Related: []string{"anchoredrail", "toc", "progresssteps", "stepwizard"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "4-step deployment guide with active-step tracking",
				Description: "Click any step in the rail to jump to that section and move the active highlight, or scroll the guide to update it live.",
				RenderCtx:   exampleStepRailLinked,
				Source:      []string{"exampleStepRailLinked"},
			},
		},
	},
	"backtotop": {
		Use:     "Show a floating jump-to-top link once the page scrolls past a threshold.",
		Notes:   "Renders a plain <a> with href=\"#top\" (or href=\"#<ScrollTarget>\") so it still jumps without JavaScript. Configure placement via Position (BackToTopBottomRight, BackToTopBottomLeft, BackToTopBottomCenter, BackToTopTopRight, BackToTopTopLeft), style via Variant (BackToTopPrimary, BackToTopSecondary, BackToTopGhost) and Size (BackToTopSM, BackToTopMD, BackToTopLG), pill mode via ShowLabel, custom icons via Icon (ui.Icon or inline SVG), edge spacing via Offset (BackToTopOffsetNone, BackToTopOffsetSM, BackToTopOffsetMD, BackToTopOffsetLG, BackToTopOffsetXL), or override --ui-back-to-top-* tokens from your own Class.",
		Symbols: []string{"BackToTop", "BackToTopConfig", "BackToTopPosition", "BackToTopVariant", "BackToTopSize", "BackToTopOffset"},
		Related: []string{"skiplink", "toc", "anchoredrail"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Position, style, label, and icon",
				Description: "Pick a position, variant, size, pill label, and icon, then scroll past 250px (or click Jump down to test) to see the floating button.",
				RenderCtx:   exampleBackToTopConfigured,
				Source:      []string{"exampleBackToTopConfigured"},
			},
		},
	},
	"skiplink": {
		Use:     "Let keyboard and screen-reader users jump to a part of the page you name, such as a long article (WCAG 2.4.1). Every page already starts with a skip link to the main content, so do not add another.",
		Notes:   "Target defaults to \"main-content\" (leading '#' optional, fragment-escaped). Give the destination a matching id and tabindex=\"-1\" if it is not natively focusable. Text defaults to the localized 'Skip to main content' from Ctx. The link stays off-screen until focused.",
		Symbols: []string{"SkipLink", "SkipLinkConfig"},
		Related: []string{"backtotop", "breadcrumbs", "sidebar"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Skip past navigation links",
				Description: "Click Focus here, press Tab to reveal the skip link in the top-left corner, then press Enter to jump past the nav bar to the content below.",
				Demo:        exampleSkipLinkWithTarget,
				Source:      []string{"exampleSkipLinkWithTarget"},
			},
		},
	},
	"tree": {
		Use:     "Display nested folders, files, or categories with keyboard navigation.",
		Notes:   "Set ID, Label, and at least one TreeItem with a unique ID and Label. Arrows move focus and expand or collapse branches, Home/End jump to the ends, and typing jumps by prefix. Pass ui.Icon or inline SVG to TreeItem.Icon or TreeConfig.ToggleIcon; fixed icon boxes clamp SVG and img size on first paint. Set Compact: true or tune --ui-tree-row-height, --ui-tree-row-padding-x, --ui-tree-row-padding-y, --ui-tree-indent, --ui-tree-gap, --ui-tree-icon-size, --ui-tree-toggle-size, and --ui-tree-guide-color. Set LazyPath with LazySignalPrefix to fetch children on first expand.",
		Symbols: []string{"Tree", "TreeConfig", "TreeItem"},
		Related: []string{"collapsible", "sidebar", "section-menu"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "File tree with icons, density, and selection",
				Description: "Expand or collapse folders, switch density or icon style, and select a file to inspect it.",
				RenderCtx:   exampleTreeNestedSelection,
				Source:      []string{"exampleTreeNestedSelection"},
			},
		},
	},
	"languagemenu": {
		Use:     "Switch between path-prefixed locales mounted with framework.WithLocalePrefixes while keeping the current route and query string.",
		Notes:   "Pass the request context in Ctx. When no path locales are configured, LanguageMenu returns empty HTML so headers can render it unconditionally. Each item emits rel=\"alternate\", hreflang, and lang, labels each locale with its autonym by default (override per tag with Names), and marks the active locale with aria-checked=\"true\". Use MenuBottomEnd in top-right headers.",
		Symbols: []string{"LanguageMenu", "LanguageMenuConfig"},
		Related: []string{"menu", "dropdown", "themetoggle"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Header language switcher",
				Description: "Pick a language from the top-right menu to switch the preview card's locale in place. This docs site does not serve /es/ or /fr/ routes, so the preview uses a query parameter instead of dead locale prefixes.",
				RenderCtx:   exampleLanguageMenuInteractivePreview,
				Source:      []string{"exampleLanguageMenuInteractivePreview"},
			},
			{
				ID:          "no-locale-fallback",
				Title:       "Empty render without locale prefixes",
				Description: "Calling LanguageMenu on a request context with no PathLocales returns empty HTML so callers need no guard.",
				Demo:        exampleLanguageMenuNoLocaleFallback,
				Source:      []string{"exampleLanguageMenuNoLocaleFallback"},
			},
		},
	},
	"menu": {
		Use:     "Show a dropdown list of commands, links, radio or checkbox options, or nested submenus with role=\"menu\" keyboard navigation. Use ActionList for non-menu panels or Dropdown for free-form popover content.",
		Notes:   "Built on <details>/<summary> with headless-disclosure and headless-menu: ArrowDown/ArrowUp move across enabled rows, Home/End jump to the ends, typing jumps by prefix, ArrowRight/ArrowLeft open and close Children submenus (nested submenus expand inline below md on phones), and Escape or an outside click closes the panel and returns focus to the trigger. Trigger modes: Label, Icon+Label, IconOnly, Avatar, TriggerHTML, or TriggerElement. Items support Href, RPC/Do, Action, Copy, Radio, Check, Disabled, Danger, Separator, and Children. Set LazyPanel to defer panel DOM until first open.",
		Symbols: []string{"Menu", "MenuConfig", "MenuItem", "MenuPosition", "MenuCopy"},
		Related: []string{"dropdown", "actionlist", "languagemenu", "columnpicker"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Icons, submenu, checkboxes, copy, and danger RPC",
				Description: "Open the menu to copy the invoice ID, toggle the density submenu or archived filter, or run the danger RPC action.",
				RenderCtx:   exampleMenuActionsAndStates,
				Source:      []string{"exampleMenuActionsAndStates"},
			},
			{
				ID:          "triggers",
				Title:       "IconOnly and Avatar triggers aligned to bottom-end",
				Description: "Row-actions and account-avatar triggers anchored to the right edge with MenuBottomEnd.",
				Demo:        exampleMenuTriggers,
				Source:      []string{"exampleMenuTriggers"},
			},
		},
	},
	"dropdown": {
		Use:     "Open an anchored panel for filter forms, status summaries, or mixed links and controls, with Escape and outside-click dismissal. Use ui.Menu when every row is a command in a role=\"menu\" list.",
		Notes:   "ui.Dropdown builds on headless.Disclosure (native <details> with Dismiss: true) so it opens without script, submits form fields inside the panel even when closed, and lifts into the top layer with CSS anchor positioning where supported. Set Icon, Count (active badge), Align (DropdownStart or DropdownEnd), or Avatar for an account panel; tune --ui-dropdown-min-width and --ui-dropdown-max-width. For a custom non-<summary> trigger element, core-ui/interactive.Dropdown wires any button and panel with data-cui-dropdown.",
		Symbols: []string{"Dropdown", "DropdownConfig", "DropdownAlign", "interactive.Dropdown"},
		Related: []string{"menu", "tooltip", "collapsible", "actionlist"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Filter form with count badge and right-aligned account panel",
				Description: "Open Filters to submit a GET query that updates the badge count, or open the right-aligned Avatar panel for mixed controls.",
				RenderCtx:   exampleDropdownFilterAndAccount,
				Source:      []string{"exampleDropdownFilterAndAccount"},
			},
			{
				ID:          "custom-trigger",
				Title:       "Custom trigger button with interactive.Dropdown",
				Description: "Pair any custom button and panel div when you need low-level data-cui-dropdown wiring outside <details>.",
				Demo:        exampleDropdownRichPanel,
				Source:      []string{"exampleDropdownRichPanel"},
			},
		},
	},
	"tooltip": {
		Use:     "Show a short hint or shortcut label on hover, keyboard focus, or tap for an already-focusable control. Keep required instructions and interactive elements out of tooltips.",
		Notes:   "Text is required and panics if empty. Tooltip wraps the trigger with a role=\"tooltip\" pop linked via aria-describedby. Placement accepts TooltipTop (default), TooltipBottom, TooltipLeft, or TooltipRight. The headless-tooltip module raises the pop into the top layer, keeps it open while hovering the pop, and dismisses it on Escape or an outside tap. Always wrap a natively focusable element such as Button or LinkButton.",
		Symbols: []string{"Tooltip", "TooltipConfig", "TooltipPlacement"},
		Related: []string{"popover", "dropdown", "shortcuthint", "button"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Four placements on focusable and icon-only buttons",
				Description: "Hover, focus, or tap each button to see top, bottom, left, and right placement; press Escape or tap outside to dismiss.",
				Demo:        exampleTooltipPlacements,
				Source:      []string{"exampleTooltipPlacements"},
			},
		},
	},
	"popover": {
		Use:     "Open an anchored card that stays open so readers can click buttons, copy values, or follow links inside, without dimming the page. Closes on Escape or an outside click. Use Tooltip for read-only hints.",
		Notes:   "Build the popover with preset.Popover(name), attach .Hidden(), .LabelledBy(headingID), and .Slot(\"body\", body) (plus optional .Pages(...)), and mount it once at startup with widget.MountBuilder. Trigger it from any button with data-cui-open=\"<name>\" and data-cui-popover-anchor=\"bottom|top|left|right\". Add data-cui-ctx=\"<key>\" on triggers and read widget.ChromeContext(ctx) in your slot to serve distinct popover bodies from a single mounted widget. The runtime opens it as a manual top-layer popover, draws a directional arrow, flips sides near viewport edges, and tracks the trigger on scroll. Add data-cui-action=\"close\" to any button inside for explicit dismissal. Use ui.Dropdown instead when you want a simpler inline <details> trigger without mounting a widget.",
		Symbols: []string{"preset.Popover", "widget.MountBuilder", "widget.ChromeContext"},
		Related: []string{"tooltip", "dropdown", "notificationbell", "modal"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Different popover cards from one mounted widget",
				Description: "Each button passes a different data-cui-ctx to the same preset.Popover: copy a share link, acknowledge a release status, or check keyboard shortcuts.",
				Demo:        examplePopoverContexts,
				Source:      []string{"examplePopoverContexts"},
				Setup:       []string{"guideRegisterPopover"},
			},
			{
				ID:          "placements",
				Title:       "Anchor sides and automatic viewport flip",
				Description: "Pick Bottom, Top, Left, or Right. When a preferred side has no room (such as Left or Right on a phone), the runtime flips the popover to stay on screen.",
				Demo:        examplePopoverPlacements,
				Source:      []string{"examplePopoverPlacements"},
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
		Notes:   "Build the modal with preset.Modal(name), attach .Hidden(), .LabelledBy(headingID), and .Slot(\"body\", body) (plus optional .Pages(...)), and mount it once at startup with widget.MountBuilder. Add .DeepLink(key, value) and .DeepLinkParam(param) to mirror open state into the URL query string so reloads and shared links reopen it. Trigger directly with interactive.OpenOnClick(btn, name), or after a 2xx server response via interactive.OnClick with interactive.Post(path) and OnSuccess(interactive.OpenWidget(name)). Dismissal returns focus to the trigger.",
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
		Notes:   "Build with preset.BottomSheet(name), which mounts at widget.Bottom with Backdrop, Dismissible (Escape and backdrop click), role=\"dialog\", and DragDismiss (~80px downward drag on the handle dismisses the sheet). Attach .Hidden(), .LabelledBy(headingID), and .Slot(\"body\", body), then mount once via widget.MountBuilder. Add data-cui-action=\"close\" to any button inside the sheet body for explicit button dismissal.",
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

type guideBreadcrumbLevel struct {
	key, title, status, summary, nextHref, nextLabel string
	crumbs                                           []ui.Crumb
}

func guideBreadcrumbHref(step, catalog string) string {
	href := "/components/breadcrumbs?guide-crumb=" + step
	if catalog == "catalog" || catalog == "coffee" || catalog == "kettle" {
		href += "&guide-catalog=" + catalog
	}
	return href
}

func guideBreadcrumbFor(step, catalog string) guideBreadcrumbLevel {
	h := func(s string) string { return guideBreadcrumbHref(s, catalog) }
	levels := map[string]guideBreadcrumbLevel{
		"workspace": {
			key: "workspace", title: "Meridian Workspace", status: "4 sections",
			summary:  "Top-level workspace directory. Open Billing & Invoices to step down the hierarchy.",
			nextHref: h("billing"), nextLabel: "Open Billing & Invoices",
			crumbs: []ui.Crumb{{Text: "Workspace"}},
		},
		"billing": {
			key: "billing", title: "Billing & Invoices", status: "3 groups",
			summary:  "Monthly statements, enterprise contracts, and tax receipts.",
			nextHref: h("renewals"), nextLabel: "Open Enterprise Renewals",
			crumbs: []ui.Crumb{
				{Text: "Workspace", Href: h("workspace")},
				{Text: "Billing & Invoices"},
			},
		},
		"renewals": {
			key: "renewals", title: "Enterprise Renewals", status: "12 invoices",
			summary:  "Annual contract renewals scheduled for Q4 settlement.",
			nextHref: h("invoice"), nextLabel: "Open INV-2026-0418",
			crumbs: []ui.Crumb{
				{Text: "Workspace", Href: h("workspace")},
				{Text: "Billing & Invoices", Href: h("billing")},
				{Text: "Enterprise Renewals"},
			},
		},
		"invoice": {
			key: "invoice", title: "INV-2026-0418 — Meridian Cloud", status: "Paid",
			summary: "Annual enterprise seat renewal settled on Dec 12 for $14,400.",
			crumbs: []ui.Crumb{
				{Text: "Workspace", Href: h("workspace")},
				{Text: "Billing & Invoices", Href: h("billing")},
				{Text: "Enterprise Renewals", Href: h("renewals")},
				{Text: "INV-2026-0418 — Meridian Cloud"},
			},
		},
	}
	if cur, ok := levels[step]; ok {
		return cur
	}
	return levels["invoice"]
}

func exampleBreadcrumbsCompactMobile(ctx context.Context) render.HTML {
	q := guideQuery(ctx)
	cur := guideBreadcrumbFor(q.Get("guide-crumb"), q.Get("guide-catalog"))
	body := []render.HTML{
		ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyBetween, Align: ui.AlignCenter, NoWrap: true, Gap: ui.GapMD},
			ui.Cluster(ui.ClusterConfig{NoWrap: true, Shrink: true, Gap: ui.GapSM},
				ui.Breadcrumbs(ui.BreadcrumbsConfig{
					ID:            "guide-breadcrumbs-compact",
					Label:         "Invoice location",
					CompactMobile: true,
					Items:         cur.crumbs,
				}),
			),
			ui.StatusBadge(ui.StatusBadgeConfig{Label: cur.status, Variant: ui.StatusSuccess}),
		),
		ui.Divider(ui.DividerConfig{}),
		html.Paragraph(html.TextConfig{ExtraAttrs: html.Attrs{"data-guide-crumb-level": cur.key}},
			html.Strong(html.TextConfig{}, render.Text(cur.title+": ")),
			render.Text(cur.summary),
		),
	}
	if cur.nextHref != "" {
		body = append(body, ui.Link(ui.LinkConfig{Text: cur.nextLabel, Href: cur.nextHref}))
	}
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Outlined: true}, ui.Stack(ui.StackConfig{Gap: ui.GapSM}, body...))
}

func exampleBreadcrumbsItemsSlice(ctx context.Context) render.HTML {
	q := guideQuery(ctx)
	step := q.Get("guide-catalog")
	crumb := q.Get("guide-crumb")
	catalogHref := func(c string) string {
		href := "/components/breadcrumbs?guide-catalog=" + c
		if crumb == "workspace" || crumb == "billing" || crumb == "renewals" || crumb == "invoice" {
			href += "&guide-crumb=" + crumb
		}
		return href + "#items-slice"
	}
	full := []ui.Crumb{
		{Text: "Catalog", Href: catalogHref("catalog")},
		{Text: "Coffee gear", Href: catalogHref("coffee")},
		{Text: "Pour-over kettle", Href: catalogHref("kettle")},
	}
	depth := 2
	switch step {
	case "catalog":
		depth = 0
	case "coffee":
		depth = 1
	}
	items := make([]ui.Crumb, depth+1)
	copy(items, full[:depth+1])
	items[depth].Current = true

	kids := []render.HTML{
		ui.Breadcrumbs(ui.BreadcrumbsConfig{
			ID:    "guide-breadcrumbs-items",
			Label: "Catalog location",
			Items: items,
		}),
	}
	if depth < len(full)-1 {
		next := full[depth+1]
		kids = append(kids, ui.Link(ui.LinkConfig{Text: "Drill into " + next.Text, Href: next.Href}))
	}
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true}, ui.Stack(ui.StackConfig{Gap: ui.GapSM}, kids...))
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
			{
				Label:    "Audit",
				Disabled: true,
				Content:  html.Paragraph(html.TextConfig{}, render.Text("Audit export is enabled on Enterprise plans.")),
			},
		},
	})
}

func exampleTabsSliceVacate(ctx context.Context) render.HTML {
	jumpDraft := interactive.SetLocal(
		ui.Button(ui.ButtonConfig{
			ID:      "guide-tabs-jump-draft",
			Label:   "Review draft",
			Variant: ui.ButtonSecondary,
			Size:    ui.ButtonSizeSmall,
		}),
		guideTabsSlice.Name(),
		"0",
	)
	jumpPublished := interactive.SetLocal(
		ui.Button(ui.ButtonConfig{
			ID:      "guide-tabs-jump-published",
			Label:   "Back to live",
			Variant: ui.ButtonGhost,
			Size:    ui.ButtonSizeSmall,
		}),
		guideTabsSlice.Name(),
		"1",
	)
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapMD},
			ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyBetween, Align: ui.AlignCenter, Gap: ui.GapSM},
				html.Strong(html.TextConfig{}, render.Text("Release stages")),
				ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM}, jumpDraft, jumpPublished),
			),
			ui.Tabs(ui.TabsConfig{
				ID:           "guide-tabs-slice",
				Slice:        guideTabsSlice,
				VacateHidden: true,
				Ctx:          ctx,
				Tabs: []ui.TabItem{
					{
						Label: "Draft",
						Content: ui.Stack(ui.StackConfig{Gap: ui.GapSM},
							ui.StatusBadge(ui.StatusBadgeConfig{Label: "In review", Variant: ui.StatusWarning}),
							html.Paragraph(html.TextConfig{}, render.Text("v2.5.0-rc1 · Scheduled for Dec 22 with 4 pending rollout checks.")),
						),
					},
					{
						Label: "Published",
						Content: ui.Stack(ui.StackConfig{Gap: ui.GapSM},
							ui.StatusBadge(ui.StatusBadgeConfig{Label: "Live", Variant: ui.StatusSuccess}),
							html.Paragraph(html.TextConfig{}, render.Text("v2.4.1 · Deployed 14 minutes ago across 3 regions · 99.98% uptime.")),
						),
					},
					{
						Label: "Archived",
						Content: ui.Stack(ui.StackConfig{Gap: ui.GapSM},
							ui.StatusBadge(ui.StatusBadgeConfig{Label: "Sunset", Variant: ui.StatusNeutral}),
							html.Paragraph(html.TextConfig{}, render.Text("v2.3.0 · Retired Nov 30 and replaced by the v2.4.x series.")),
						),
					},
				},
			}),
		),
	)
}

func exampleTabNavWithEndAction(ctx context.Context) render.HTML {
	active := guideQuery(ctx).Get("guide-tab")
	if active != "deployments" && active != "audit" {
		active = "overview"
	}
	type view struct {
		badge   string
		variant ui.StatusVariant
		title   string
		detail  string
	}
	views := map[string]view{
		"overview":    {"Healthy", ui.StatusSuccess, "eu-west-1 cluster", "3 services running · p95 latency 18 ms · 0 open alerts."},
		"deployments": {"Live", ui.StatusInfo, "Release v2.4.1", "Promoted 14 minutes ago by @elena · 14 deploys this month."},
		"audit":       {"Signed", ui.StatusNeutral, "Admin activity", "12 signed admin actions recorded in the last 24 hours."},
	}
	cur := views[active]
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapMD},
			ui.TabNav(ui.TabNavConfig{
				ID:    "guide-tabnav-components",
				Label: "Service views",
				Items: []ui.TabNavItem{
					{Text: "Overview", Href: "/components/tabnav?guide-tab=overview", Current: active == "overview", Badge: "3"},
					{Text: "Deployments", Href: "/components/tabnav?guide-tab=deployments", Current: active == "deployments", Badge: "14"},
					{Text: "Audit log", Href: "/components/tabnav?guide-tab=audit", Current: active == "audit", Badge: "12"},
				},
				End: ui.LinkButton(ui.LinkButtonConfig{
					Label:   "Reset",
					Href:    "/components/tabnav?guide-tab=overview",
					Variant: ui.ButtonGhost,
					Size:    ui.ButtonSizeSmall,
				}),
			}),
			ui.Stack(ui.StackConfig{Gap: ui.GapSM, ExtraAttrs: html.Attrs{"data-guide-tabnav-view": active}},
				ui.Cluster(ui.ClusterConfig{Align: ui.AlignCenter, Gap: ui.GapSM},
					html.Strong(html.TextConfig{}, render.Text(cur.title)),
					ui.StatusBadge(ui.StatusBadgeConfig{Label: cur.badge, Variant: cur.variant}),
				),
				html.Paragraph(html.TextConfig{}, render.Text(cur.detail)),
			),
		),
	)
}

func exampleSegmentedLinksFilter(ctx context.Context) render.HTML {
	q := guideQuery(ctx)
	status := q.Get("guide-status")
	if status != "open" && status != "closed" {
		status = "all"
	}
	view := q.Get("guide-view")
	statusHref := func(s string) string {
		href := "/components/segmentedlinks?guide-status=" + s
		if view == "list" || view == "grid" || view == "table" {
			href += "&guide-view=" + view
		}
		return href
	}
	summary := map[string]string{
		"all":    "Showing all 24 issues (9 open, 15 resolved).",
		"open":   "Showing 9 open issues awaiting triage or review.",
		"closed": "Showing 15 closed issues merged in the last 30 days.",
	}[status]
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapMD},
			ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyBetween, Align: ui.AlignCenter, Gap: ui.GapSM},
				html.Strong(html.TextConfig{}, render.Text("Issues")),
				ui.SegmentedLinks(ui.SegmentedLinksConfig{
					Label: "Guide issue status",
					Items: []ui.SegmentLink{
						{Text: "All", Href: statusHref("all"), Count: "24", Current: status == "all"},
						{Text: "Open", Href: statusHref("open"), Count: "9", Current: status == "open"},
						{Text: "Closed", Href: statusHref("closed"), Count: "15", Current: status == "closed"},
					},
				}),
			),
			html.Paragraph(html.TextConfig{ExtraAttrs: html.Attrs{"data-guide-seglinks-status": status}},
				render.Text(summary),
			),
		),
	)
}

func exampleSegmentedLinksIconOnly(ctx context.Context) render.HTML {
	q := guideQuery(ctx)
	view := q.Get("guide-view")
	if view != "grid" && view != "table" {
		view = "list"
	}
	status := q.Get("guide-status")
	viewHref := func(v string) string {
		href := "/components/segmentedlinks?guide-view=" + v
		if status == "all" || status == "open" || status == "closed" {
			href += "&guide-status=" + status
		}
		return href
	}
	summary := map[string]string{
		"list":  "List layout: single-column rows with inline timestamps.",
		"grid":  "Grid layout: responsive 3-column media cards.",
		"table": "Table layout: sortable columns with dense numeric alignment.",
	}[view]
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapMD},
			ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyBetween, Align: ui.AlignCenter, Gap: ui.GapSM},
				html.Strong(html.TextConfig{}, render.Text("Catalog view")),
				ui.SegmentedLinks(ui.SegmentedLinksConfig{
					Label:    "Guide layout mode",
					IconOnly: true,
					Items: []ui.SegmentLink{
						{Text: "List view", Href: viewHref("list"), Icon: icons.List, Current: view == "list"},
						{Text: "Grid view", Href: viewHref("grid"), Icon: icons.Grid, Current: view == "grid"},
						{Text: "Table view", Href: viewHref("table"), Icon: icons.Table, Current: view == "table"},
					},
				}),
			),
			html.Paragraph(html.TextConfig{ExtraAttrs: html.Attrs{"data-guide-seglinks-view": view}},
				render.Text(summary),
			),
		),
	)
}

func guideSidebarConfig() ui.SidebarConfig {
	return ui.SidebarConfig{
		NavLabel:      "Guide workspace navigation",
		DrawerTitle:   "Acme Workspace",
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

func exampleSidebarActiveAndOpenGroup(ctx context.Context) render.HTML {
	workspace := ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG},
		ui.Stack(ui.StackConfig{Gap: ui.GapMD},
			ui.Cluster(ui.ClusterConfig{Align: ui.AlignCenter, Gap: ui.GapSM},
				html.Strong(html.TextConfig{}, render.Text("Acme Workspace")),
				ui.StatusBadge(ui.StatusBadgeConfig{Label: "Online", Variant: ui.StatusSuccess}),
			),
			html.Paragraph(html.TextConfig{}, render.Text("Use Collapse at the bottom of the rail on desktop, or open the slide-over drawer on mobile.")),
			ui.DetailList(ui.DetailListConfig{
				Items: []ui.DetailItem{
					{Label: "Active section", Value: render.Text("Navigation · 15 components")},
					{Label: "Drawer mount", Value: render.Text("guide-sidebar-drawer")},
				},
			}),
		),
	)
	return ui.Box(ui.BoxConfig{Outlined: true},
		ui.ContentRow(ui.ContentRowConfig{
			Ctx:      ctx,
			NavLabel: "Workspace shell",
			Sidebar:  ui.Sidebar(guideSidebarConfig()).Render(),
		}, workspace),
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
	return ui.Sidebar(guideSidebarCompactConfig()).Render()
}

func exampleSidebarDrawerTriggerOffCanvas() render.HTML {
	cfg := gallery.SidebarShowcaseConfig
	cfg.Variant = ui.SidebarOffCanvas
	return ui.Cluster(ui.ClusterConfig{Align: ui.AlignCenter, Justify: ui.JustifyBetween, Gap: ui.GapMD},
		ui.SidebarBrand(ui.SidebarBrandConfig{Name: "Docs", Sub: "Off-canvas shell"}),
		ui.SidebarDrawerTrigger(cfg),
	)
}

func exampleSidebarDrawerTriggerLabelled() render.HTML {
	cfg := gallery.SidebarShowcaseConfig
	cfg.Variant = ui.SidebarOffCanvas
	cfg.Compact = true
	cfg.NavLabel = "Browse docs"
	return ui.Cluster(ui.ClusterConfig{Align: ui.AlignCenter, Justify: ui.JustifyBetween, Gap: ui.GapMD},
		ui.SidebarBrand(ui.SidebarBrandConfig{Name: "Docs", Sub: "Labelled trigger"}),
		ui.SidebarDrawerTrigger(cfg),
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

func exampleSidebarBrandCollapsedRail(ctx context.Context) render.HTML {
	workspace := ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG},
		ui.Stack(ui.StackConfig{Gap: ui.GapSM},
			html.Strong(html.TextConfig{}, render.Text("Meridian Back Office")),
			html.Paragraph(html.TextConfig{}, render.Text("The rail starts collapsed with only the centered M tile visible on desktop; click Expand at the bottom of the rail or open the drawer on mobile to see the full brand.")),
		),
	)
	return ui.Box(ui.BoxConfig{Outlined: true},
		ui.ContentRow(ui.ContentRowConfig{
			Ctx:      ctx,
			NavLabel: "Collapsed brand shell",
			Sidebar:  ui.Sidebar(guideSidebarBrandRailConfig()).Render(),
		}, workspace),
	)
}

func guideSectionMenuConfig() interactive.SectionMenuConfig {
	return interactive.SectionMenuConfig{
		ID:                "guide-section-menu",
		AriaLabel:         "Guide component groups",
		TriggerLabel:      "Browse groups",
		DrawerName:        "guide-section-menu",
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
	}
}

func guideMountSectionMenu(r *router.Router) {
	widget.MountBuilder(r, interactive.SectionMenuDrawer(guideSectionMenuConfig()).Pages("/components/section-menu"))
}

func exampleSectionMenuFilteredRail() render.HTML {
	return interactive.SectionMenu(guideSectionMenuConfig())
}

func exampleTOCBoundedScroll() render.HTML {
	return ui.Grid(ui.GridConfig{Min: "15rem", Gap: ui.GapLG},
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
				html.Paragraph(html.TextConfig{}, render.Text("Each TOCItem maps a heading ID to a label so fragment links still work with JavaScript disabled.")),
				html.Heading(html.HeadingConfig{Level: 4, ID: "guide-toc-levels"}, render.Text("Heading levels")),
				html.Paragraph(html.TextConfig{}, render.Text("Levels 3 through 6 indent under their parent heading while staying in a single navigation list.")),
				html.Heading(html.HeadingConfig{Level: 5, ID: "guide-toc-deep"}, render.Text("Nested detail")),
				html.Paragraph(html.TextConfig{}, render.Text("Scroll this box to watch aria-current move to the visible heading.")),
				html.Heading(html.HeadingConfig{Level: 3, ID: "guide-toc-mobile"}, render.Text("Mobile phone sheet")),
				html.Paragraph(html.TextConfig{}, render.Text("Set PhoneSheet: true to fold the list into a bottom sheet below md or lg on narrow screens.")),
			),
		),
	)
}

func exampleAnchoredRailObserved() render.HTML {
	return ui.Grid(ui.GridConfig{Min: "15rem", Gap: ui.GapLG},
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
					html.Paragraph(html.TextConfig{}, render.Text("Check pending migrations, new indexes, and Scope.OwnerField on user-owned tables.")),
				),
				ui.Section(ui.SectionConfig{ID: "guide-rail-handlers", Heading: "Handlers", Compact: true},
					html.Paragraph(html.TextConfig{}, render.Text("Verify request validation, permission checks, and CSRF tokens on write routes.")),
				),
				ui.Section(ui.SectionConfig{ID: "guide-rail-deploy", Heading: "Deploy", Compact: true},
					html.Paragraph(html.TextConfig{}, render.Text("Check /healthz readiness and watch error rates for 10 minutes after rollout.")),
				),
			),
		),
	)
}

func exampleStepRailLinked(ctx context.Context) render.HTML {
	guideSteps := []struct {
		num, anchor, label, summary, cmd string
	}{
		{"01", "guide-step-scaffold", "Scaffold app", "Create a new workspace directory with starter routes and migrations.", "gofastr new acme-billing"},
		{"02", "guide-step-schema", "Define schema", "Declare entities in Go and generate the forward SQL migration.", "gofastr generate migrations"},
		{"03", "guide-step-migrate", "Run migrations", "Apply pending migrations to your local database.", "gofastr migrate up"},
		{"04", "guide-step-verify", "Verify readiness", "Start the server and check that /healthz returns 200 OK.", "curl -fsS http://localhost:8080/healthz"},
	}
	active := 0
	if n, err := strconv.Atoi(guideQuery(ctx).Get("guide-step")); err == nil && n >= 0 && n < len(guideSteps) {
		active = n
	}
	railItems := make([]ui.StepRailItem, len(guideSteps))
	sections := make([]render.HTML, len(guideSteps))
	for i, s := range guideSteps {
		railItems[i] = ui.StepRailItem{Number: s.num, Label: s.label, Anchor: s.anchor}
		sections[i] = ui.Section(ui.SectionConfig{ID: s.anchor, Heading: s.num + " · " + s.label, Compact: true},
			ui.Stack(ui.StackConfig{Gap: ui.GapSM},
				html.Paragraph(html.TextConfig{}, render.Text(s.summary)),
				html.Code(html.TextConfig{}, render.Text(s.cmd)),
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

func exampleBackToTopConfigured(ctx context.Context) render.HTML {
	q := guideQuery(ctx)
	pos := ui.BackToTopPosition(q.Get("guide-pos"))
	switch pos {
	case ui.BackToTopBottomLeft, ui.BackToTopBottomCenter, ui.BackToTopTopRight, ui.BackToTopTopLeft:
	default:
		pos = ui.BackToTopBottomRight
	}
	variant := ui.BackToTopVariant(q.Get("guide-variant"))
	switch variant {
	case ui.BackToTopSecondary, ui.BackToTopGhost:
	default:
		variant = ui.BackToTopPrimary
	}
	size := ui.BackToTopSize(q.Get("guide-size"))
	switch size {
	case ui.BackToTopSM, ui.BackToTopLG:
	default:
		size = ui.BackToTopMD
	}
	showLabel := q.Get("guide-label") == "1"
	iconChoice := q.Get("guide-icon")
	switch iconChoice {
	case "arrow", "double", "svg":
	default:
		iconChoice = "chevron"
	}
	var iconHTML render.HTML
	switch iconChoice {
	case "arrow":
		iconHTML = ui.Icon(icons.ArrowUp, ui.IconConfig{Size: "18"})
	case "double":
		iconHTML = ui.Icon(icons.ChevronsUp, ui.IconConfig{Size: "18"})
	case "svg":
		iconHTML = ui.Icon(icons.ArrowUpCircle, ui.IconConfig{Size: "18"})
	}
	href := func(p ui.BackToTopPosition, v ui.BackToTopVariant, s ui.BackToTopSize, lbl bool, ic string) string {
		params := make([]string, 0, 5)
		if p != ui.BackToTopBottomRight {
			params = append(params, "guide-pos="+string(p))
		}
		if v != ui.BackToTopPrimary {
			params = append(params, "guide-variant="+string(v))
		}
		if s != ui.BackToTopMD {
			params = append(params, "guide-size="+string(s))
		}
		if lbl {
			params = append(params, "guide-label=1")
		}
		if ic != "chevron" {
			params = append(params, "guide-icon="+ic)
		}
		if len(params) == 0 {
			return "/components/backtotop"
		}
		return "/components/backtotop?" + strings.Join(params, "&")
	}
	posLabel := map[ui.BackToTopPosition]string{
		ui.BackToTopBottomRight:  "bottom-right",
		ui.BackToTopBottomLeft:   "bottom-left",
		ui.BackToTopBottomCenter: "bottom-center",
		ui.BackToTopTopRight:     "top-right",
		ui.BackToTopTopLeft:      "top-left",
	}[pos]

	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true},
		ui.Section(ui.SectionConfig{
			ID:         "guide-btt-anchor",
			Heading:    "Jump target",
			Compact:    true,
			ExtraAttrs: html.Attrs{"tabindex": "-1"},
		},
			ui.Stack(ui.StackConfig{Gap: ui.GapMD},
				ui.Cluster(ui.ClusterConfig{Gap: ui.GapMD, Align: ui.AlignCenter},
					ui.SegmentedLinks(ui.SegmentedLinksConfig{
						Label: "Position",
						Items: []ui.SegmentLink{
							{Text: "Bottom R", Href: href(ui.BackToTopBottomRight, variant, size, showLabel, iconChoice), Current: pos == ui.BackToTopBottomRight},
							{Text: "Center", Href: href(ui.BackToTopBottomCenter, variant, size, showLabel, iconChoice), Current: pos == ui.BackToTopBottomCenter},
							{Text: "Bottom L", Href: href(ui.BackToTopBottomLeft, variant, size, showLabel, iconChoice), Current: pos == ui.BackToTopBottomLeft},
							{Text: "Top R", Href: href(ui.BackToTopTopRight, variant, size, showLabel, iconChoice), Current: pos == ui.BackToTopTopRight},
							{Text: "Top L", Href: href(ui.BackToTopTopLeft, variant, size, showLabel, iconChoice), Current: pos == ui.BackToTopTopLeft},
						},
					}),
					ui.SegmentedLinks(ui.SegmentedLinksConfig{
						Label: "Button variant",
						Items: []ui.SegmentLink{
							{Text: "Primary", Href: href(pos, ui.BackToTopPrimary, size, showLabel, iconChoice), Current: variant == ui.BackToTopPrimary},
							{Text: "Secondary", Href: href(pos, ui.BackToTopSecondary, size, showLabel, iconChoice), Current: variant == ui.BackToTopSecondary},
							{Text: "Ghost", Href: href(pos, ui.BackToTopGhost, size, showLabel, iconChoice), Current: variant == ui.BackToTopGhost},
						},
					}),
					ui.SegmentedLinks(ui.SegmentedLinksConfig{
						Label: "Button size",
						Items: []ui.SegmentLink{
							{Text: "SM", Href: href(pos, variant, ui.BackToTopSM, showLabel, iconChoice), Current: size == ui.BackToTopSM},
							{Text: "MD", Href: href(pos, variant, ui.BackToTopMD, showLabel, iconChoice), Current: size == ui.BackToTopMD},
							{Text: "LG", Href: href(pos, variant, ui.BackToTopLG, showLabel, iconChoice), Current: size == ui.BackToTopLG},
						},
					}),
					ui.SegmentedLinks(ui.SegmentedLinksConfig{
						Label: "Label mode",
						Items: []ui.SegmentLink{
							{Text: "Icon", Href: href(pos, variant, size, false, iconChoice), Current: !showLabel},
							{Text: "Pill", Href: href(pos, variant, size, true, iconChoice), Current: showLabel},
						},
					}),
					ui.SegmentedLinks(ui.SegmentedLinksConfig{
						Label: "Icon style",
						Items: []ui.SegmentLink{
							{Text: "Chevron", Href: href(pos, variant, size, showLabel, "chevron"), Current: iconChoice == "chevron"},
							{Text: "Arrow", Href: href(pos, variant, size, showLabel, "arrow"), Current: iconChoice == "arrow"},
							{Text: "Double", Href: href(pos, variant, size, showLabel, "double"), Current: iconChoice == "double"},
							{Text: "Circle", Href: href(pos, variant, size, showLabel, "svg"), Current: iconChoice == "svg"},
						},
					}),
				),
				ui.Cluster(ui.ClusterConfig{Gap: ui.GapMD, Align: ui.AlignCenter},
					ui.LinkButton(ui.LinkButtonConfig{
						Label:   "Jump down to test ↓",
						Href:    "#reference",
						Variant: ui.ButtonSecondary,
						Size:    ui.ButtonSizeSmall,
					}),
					html.Span(html.TextConfig{}, render.Text("Active: "+posLabel+" (reveals past 250px).")),
				),
			),
			ui.BackToTop(ui.BackToTopConfig{
				ID:           "guide-btt-secondary",
				Position:     pos,
				Variant:      variant,
				Size:         size,
				ShowLabel:    showLabel,
				Icon:         iconHTML,
				ThresholdPx:  250,
				ScrollTarget: "guide-btt-anchor",
				Label:        "Back to top",
			}),
		),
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
			ui.Link(ui.LinkConfig{Href: "#guide-skip-target", Text: "Overview"}),
			ui.Link(ui.LinkConfig{Href: "#guide-skip-target", Text: "Billing"}),
			ui.Link(ui.LinkConfig{Href: "#guide-skip-target", Text: "Settings"}),
		),
		ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Outlined: true},
			ui.Section(ui.SectionConfig{
				ID:         "guide-skip-target",
				Heading:    "Main content",
				Compact:    true,
				ExtraAttrs: html.Attrs{"tabindex": "-1"},
			},
				html.Paragraph(html.TextConfig{}, render.Text("Pressing Enter on the revealed skip link bypasses Overview, Billing, and Settings and lands keyboard focus here.")),
			),
		),
	)
}

func exampleTreeNestedSelection(ctx context.Context) render.HTML {
	q := guideQuery(ctx)
	selected := q.Get("guide-file")
	compact := q.Get("guide-density") == "compact"
	iconMode := q.Get("guide-icons")
	if iconMode != "svg" && iconMode != "none" {
		iconMode = "builtin"
	}
	files := map[string]struct {
		path, kind, summary string
	}{
		"home":       {"app/screens/home.go", "Screen", "Renders the signed-in dashboard layout and mounts the live metrics island."},
		"components": {"app/screens/components.go", "Screen", "Serves component guide pages and resolves query-driven preview state."},
		"icons":      {"app/assets/icons.go", "Icons", "Exports typed icon names from the embedded SVG sprite set."},
		"themes":     {"app/assets/themes.go", "Theme", "Declares the default surface, border, and focus ring design tokens."},
		"overview":   {"docs/overview.md", "Docs", "Architecture notes: SSR first, client SPA swaps, and signal islands."},
		"examples":   {"docs/examples.md", "Docs", "End-to-end runnable apps showing CRUD, auth, and live updates."},
	}
	cur, ok := files[selected]
	if !ok {
		selected = "home"
		cur = files[selected]
	}
	href := func(file string, isCompact bool, mode string) string {
		params := []string{"guide-file=" + file}
		if isCompact {
			params = append(params, "guide-density=compact")
		}
		if mode != "builtin" {
			params = append(params, "guide-icons="+mode)
		}
		return "/components/tree?" + strings.Join(params, "&")
	}

	var folderIcon, codeIcon, docIcon, toggleIcon render.HTML
	switch iconMode {
	case "builtin":
		folderIcon = ui.Icon(icons.Folder, ui.IconConfig{Size: "16"})
		codeIcon = ui.Icon(icons.Code, ui.IconConfig{Size: "16"})
		docIcon = ui.Icon(icons.FileText, ui.IconConfig{Size: "16"})
	case "svg":
		folderIcon = ui.Icon(icons.Archive, ui.IconConfig{Size: "16"})
		codeIcon = ui.Icon(icons.Terminal, ui.IconConfig{Size: "16"})
		docIcon = ui.Icon(icons.BookOpen, ui.IconConfig{Size: "16"})
		toggleIcon = ui.Icon(icons.ArrowRight, ui.IconConfig{Size: "14"})
	}

	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapMD},
			ui.Cluster(ui.ClusterConfig{Gap: ui.GapMD, Align: ui.AlignCenter},
				ui.SegmentedLinks(ui.SegmentedLinksConfig{
					Label: "Tree density",
					Items: []ui.SegmentLink{
						{Text: "Default", Href: href(selected, false, iconMode), Current: !compact},
						{Text: "Compact", Href: href(selected, true, iconMode), Current: compact},
					},
				}),
				ui.SegmentedLinks(ui.SegmentedLinksConfig{
					Label: "Tree icons",
					Items: []ui.SegmentLink{
						{Text: "Built-in", Href: href(selected, compact, "builtin"), Current: iconMode == "builtin"},
						{Text: "Alt icons", Href: href(selected, compact, "svg"), Current: iconMode == "svg"},
						{Text: "None", Href: href(selected, compact, "none"), Current: iconMode == "none"},
					},
				}),
			),
			ui.Grid(ui.GridConfig{Min: "15rem", Gap: ui.GapLG},
				ui.Tree(ui.TreeConfig{
					ID:         "guide-tree-routes",
					Label:      "Guide application structure",
					Compact:    compact,
					ToggleIcon: toggleIcon,
					Items: []ui.TreeItem{
						{
							ID:       "guide-tree-app",
							Label:    "app",
							Icon:     folderIcon,
							Expanded: true,
							Children: []ui.TreeItem{
								{
									ID:       "guide-tree-screens",
									Label:    "screens",
									Icon:     folderIcon,
									Expanded: true,
									Children: []ui.TreeItem{
										{ID: "guide-tree-home", Label: "home.go", Icon: codeIcon, Href: href("home", compact, iconMode), Selected: selected == "home"},
										{ID: "guide-tree-components", Label: "components.go", Icon: codeIcon, Href: href("components", compact, iconMode), Selected: selected == "components"},
									},
								},
								{
									ID:       "guide-tree-assets",
									Label:    "assets",
									Icon:     folderIcon,
									Expanded: selected == "icons" || selected == "themes",
									Children: []ui.TreeItem{
										{ID: "guide-tree-icons", Label: "icons.go", Icon: codeIcon, Href: href("icons", compact, iconMode), Selected: selected == "icons"},
										{ID: "guide-tree-themes", Label: "themes.go", Icon: codeIcon, Href: href("themes", compact, iconMode), Selected: selected == "themes"},
									},
								},
							},
						},
						{
							ID:       "guide-tree-docs",
							Label:    "docs",
							Icon:     folderIcon,
							Expanded: selected == "overview" || selected == "examples",
							Children: []ui.TreeItem{
								{ID: "guide-tree-arch", Label: "overview.md", Icon: docIcon, Href: href("overview", compact, iconMode), Selected: selected == "overview"},
								{ID: "guide-tree-examples", Label: "examples.md", Icon: docIcon, Href: href("examples", compact, iconMode), Selected: selected == "examples"},
							},
						},
					},
				}),
				ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Outlined: true, ExtraAttrs: html.Attrs{"data-guide-tree-file": selected}},
					ui.Stack(ui.StackConfig{Gap: ui.GapSM},
						ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter},
							html.Code(html.TextConfig{}, render.Text(cur.path)),
							ui.Tag(ui.TagConfig{Label: cur.kind}),
						),
						html.Paragraph(html.TextConfig{}, render.Text(cur.summary)),
					),
				),
			),
		),
	)
}

func exampleLanguageMenuInteractivePreview(ctx context.Context) render.HTML {
	lang := guideQuery(ctx).Get("guide-lang")
	locales := map[string]struct {
		label, heading, body string
	}{
		"en": {"English", "Northwind Billing", "Invoices, payout schedules, and tax receipts stay in your chosen language across routes."},
		"es": {"Castellano", "Facturación Northwind", "Las facturas, pagos y recibos fiscales mantienen tu idioma elegido al navegar."},
		"fr": {"Français", "Facturation Northwind", "Vos factures, versements et reçus fiscaux conservent la langue choisie sur chaque page."},
	}
	cur, ok := locales[lang]
	if !ok {
		lang = "en"
		cur = locales[lang]
	}
	href := func(tag string) string { return "/components/languagemenu?guide-lang=" + tag }

	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true, ExtraAttrs: html.Attrs{"data-guide-lang": lang}},
		ui.Stack(ui.StackConfig{Gap: ui.GapMD},
			ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyBetween, Align: ui.AlignCenter, Gap: ui.GapMD},
				html.Strong(html.TextConfig{ExtraAttrs: html.Attrs{"lang": lang}}, render.Text(cur.heading)),
				ui.Menu(ui.MenuConfig{
					ID:       "guide-lang-menu",
					Icon:     icons.Globe,
					Label:    cur.label,
					Position: ui.MenuBottomEnd,
					Items: []ui.MenuItem{
						{Label: "English", Href: href("en"), Radio: "guide-locale", Checked: lang == "en", ExtraAttrs: map[string]string{"lang": "en"}},
						{Label: "Castellano", Href: href("es"), Radio: "guide-locale", Checked: lang == "es", ExtraAttrs: map[string]string{"lang": "es"}},
						{Label: "Français", Href: href("fr"), Radio: "guide-locale", Checked: lang == "fr", ExtraAttrs: map[string]string{"lang": "fr"}},
					},
				}),
			),
			html.Paragraph(html.TextConfig{ExtraAttrs: html.Attrs{"lang": lang}}, render.Text(cur.body)),
		),
	)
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

func exampleMenuActionsAndStates(ctx context.Context) render.HTML {
	q := guideQuery(ctx)
	density := q.Get("guide-density")
	if density != "compact" {
		density = "comfortable"
	}
	archived := q.Get("guide-archived") == "1"
	href := func(d string, inc bool) string {
		params := []string{}
		if d == "compact" {
			params = append(params, "guide-density=compact")
		}
		if inc {
			params = append(params, "guide-archived=1")
		}
		if len(params) == 0 {
			return "/components/menu"
		}
		return "/components/menu?" + strings.Join(params, "&")
	}
	archiveAction := interactive.Post("/__site/toggle/noop").OnSuccessToast("Draft archived")
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true, ExtraAttrs: html.Attrs{"data-guide-menu-state": density}},
		ui.Stack(ui.StackConfig{Gap: ui.GapMD},
			ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter},
				ui.Muted(render.Text("Invoice ID:")),
				html.Code(html.TextConfig{ID: "guide-menu-invoice-id"}, render.Text("inv_2026_042")),
				ui.Tag(ui.TagConfig{Label: "Density: " + density}),
				ui.Tag(ui.TagConfig{Label: func() string {
					if archived {
						return "Archived: shown"
					}
					return "Archived: hidden"
				}()}),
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
							{Label: "Comfortable", Href: href("comfortable", archived), Radio: "guide-density", Checked: density == "comfortable"},
							{Label: "Compact", Href: href("compact", archived), Radio: "guide-density", Checked: density == "compact"},
						},
					},
					{Label: "Include archived", Href: href(density, !archived), Check: true, Checked: archived},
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
		),
	)
}

func exampleMenuTriggers() render.HTML {
	return ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyBetween, Align: ui.AlignCenter, Gap: ui.GapMD},
		ui.Stack(ui.StackConfig{Gap: ui.GapXS},
			html.Strong(html.TextConfig{}, render.Text("Q4 Billing Export")),
			ui.Muted(render.Text("Ada Lovelace · Owner")),
		),
		ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter},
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
		),
	)
}

func exampleDropdownFilterAndAccount(ctx context.Context) render.HTML {
	q := guideQuery(ctx)
	env := q.Get("guide-env")
	if env != "prod" && env != "staging" {
		env = "all"
	}
	alertsOnly := q.Get("guide-alerts") == "1"
	activeCount := 0
	if env != "all" {
		activeCount++
	}
	if alertsOnly {
		activeCount++
	}
	filterForm := html.Form(html.FormConfig{Method: "get", Action: "/components/dropdown"},
		ui.Stack(ui.StackConfig{Gap: ui.GapSM},
			ui.Select(ui.SelectConfig{
				ID:       "guide-dd-env",
				Name:     "guide-env",
				Label:    "Environment",
				Selected: env,
				Options: []ui.SelectOption{
					{Value: "all", Text: "All environments"},
					{Value: "prod", Text: "Production"},
					{Value: "staging", Text: "Staging"},
				},
			}),
			ui.Checkbox(ui.ToggleConfig{
				ID:      "guide-dd-alerts",
				Name:    "guide-alerts",
				Value:   "1",
				Label:   "Alerts only",
				Checked: alertsOnly,
			}),
			ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter},
				ui.Button(ui.ButtonConfig{Label: "Apply", Type: "submit", Size: ui.ButtonSizeSmall}),
				ui.LinkButton(ui.LinkButtonConfig{Label: "Reset", Href: "/components/dropdown", Variant: ui.ButtonGhost, Size: ui.ButtonSizeSmall}),
			),
		),
	)
	accountPanel := ui.Stack(ui.StackConfig{Gap: ui.GapSM},
		ui.Stack(ui.StackConfig{Gap: ui.GapXS},
			html.Strong(html.TextConfig{}, render.Text("Ada Lovelace")),
			ui.Muted(render.Text("ada@northwind.example")),
		),
		ui.ActionList(ui.ActionListConfig{
			Items: []ui.ActionListItem{
				{Label: "Compare with Menu", Href: "/components/menu", Icon: icons.Sliders},
				{Label: "Browse components", Href: "/components/", Icon: icons.Grid},
			},
		}),
	)
	summary := "Showing all environments"
	if env != "all" {
		summary = "Environment: " + env
	}
	if alertsOnly {
		summary += " · alerts only"
	}
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true, ExtraAttrs: html.Attrs{"data-guide-dd-count": strconv.Itoa(activeCount)}},
		ui.Stack(ui.StackConfig{Gap: ui.GapMD},
			ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyBetween, Align: ui.AlignCenter, Gap: ui.GapMD},
				ui.Dropdown(ui.DropdownConfig{
					ID:      "guide-ui-dropdown-filters",
					Ctx:     ctx,
					Label:   "Filters",
					Icon:    icons.Sliders,
					Count:   activeCount,
					Align:   ui.DropdownStart,
					Content: filterForm,
				}),
				ui.Dropdown(ui.DropdownConfig{
					ID:      "guide-ui-dropdown-account",
					Ctx:     ctx,
					Label:   "Account panel",
					Avatar:  &ui.AvatarConfig{Name: "Ada Lovelace"},
					Align:   ui.DropdownEnd,
					Content: accountPanel,
				}),
			),
			ui.Muted(render.Text(summary)),
		),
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
				html.Paragraph(html.TextConfig{}, render.Text("API, billing, and webhooks are healthy across 3 regions.")),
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
				ui.StatusBadge(ui.StatusBadgeConfig{Label: "v1.4.0", Variant: ui.StatusInfo}),
				html.Paragraph(html.TextConfig{}, render.Text("Added Popover placement flipping and compact Tree density.")),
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
		Name:          "opt-delete-fail-n1",
		TriggerLabel:  "Delete draft item",
		Title:         "Delete this note?",
		Body:          "The demo handler rejects this with 422: the list must stay unchanged.",
		ConfirmLabel:  "Delete it",
		RPCPath:       "/__site/optimistic/delete/fail?id=n1",
		SuccessSignal: "opt-delete-list",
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
				CopyURL: publicURL() + "/examples/catalog/kettle",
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

func examplePopoverContexts() render.HTML {
	return ui.Cluster(ui.ClusterConfig{Gap: ui.GapMD, Align: ui.AlignCenter},
		ui.Button(ui.ButtonConfig{
			ID:      "guide-pop-share",
			Label:   "Share link",
			Icon:    icons.Share2,
			Variant: ui.ButtonSecondary,
			ExtraAttrs: html.Attrs{
				"data-cui-open":           "site-demo-popover",
				"data-cui-ctx":            "share",
				"data-cui-popover-anchor": "bottom",
			},
		}),
		ui.Button(ui.ButtonConfig{
			ID:      "guide-pop-release",
			Label:   "Release v1.4.0",
			Icon:    icons.CheckCircle,
			Variant: ui.ButtonSecondary,
			ExtraAttrs: html.Attrs{
				"data-cui-open":           "site-demo-popover",
				"data-cui-ctx":            "release",
				"data-cui-popover-anchor": "top",
			},
		}),
		ui.Button(ui.ButtonConfig{
			ID:      "guide-pop-shortcuts",
			Label:   "Shortcuts",
			Icon:    icons.HelpCircle,
			Variant: ui.ButtonGhost,
			ExtraAttrs: html.Attrs{
				"data-cui-open":           "site-demo-popover",
				"data-cui-ctx":            "shortcuts",
				"data-cui-popover-anchor": "bottom",
			},
		}),
	)
}

func examplePopoverPlacements() render.HTML {
	trigger := func(id, label, side string) render.HTML {
		return ui.Button(ui.ButtonConfig{
			ID:      id,
			Label:   label,
			Variant: ui.ButtonSecondary,
			ExtraAttrs: html.Attrs{
				"data-cui-open":           "site-demo-popover",
				"data-cui-ctx":            "side-" + side,
				"data-cui-popover-anchor": side,
			},
		})
	}
	return ui.Cluster(ui.ClusterConfig{Gap: ui.GapMD, Align: ui.AlignCenter},
		trigger("guide-pop-bottom", "Bottom", "bottom"),
		trigger("guide-pop-top", "Top", "top"),
		trigger("guide-pop-left", "Left", "left"),
		trigger("guide-pop-right", "Right", "right"),
	)
}

func guideRegisterPopover(r *router.Router) {
	widget.MountBuilder(r, preset.Popover("site-demo-popover").
		LabelledBy("site-demo-popover-heading").
		Slot("body", app.NewContextComponent(func(ctx context.Context) render.HTML {
			header := func(title string) render.HTML {
				return ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyBetween, Align: ui.AlignCenter, Gap: ui.GapSM, NoWrap: true},
					html.Heading(html.HeadingConfig{Level: 3, ID: "site-demo-popover-heading"}, render.Text(title)),
					ui.Button(ui.ButtonConfig{
						Ctx: ctx, Label: "Close", Icon: icons.Close, IconOnly: true,
						Variant: ui.ButtonGhost, ExtraAttrs: html.Attrs{"data-cui-action": "close"},
					}),
				)
			}
			switch key := widget.ChromeContext(ctx); key {
			case "release":
				return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
					header("Release v1.4.0"),
					ui.StatusBadge(ui.StatusBadgeConfig{Label: "Healthy", Variant: ui.StatusSuccess, Dot: true}),
					ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyEnd, Gap: ui.GapSM},
						ui.Button(ui.ButtonConfig{Ctx: ctx, Label: "Close", Variant: ui.ButtonSecondary, Size: ui.ButtonSizeSmall, ExtraAttrs: html.Attrs{"data-cui-action": "close"}}),
						ui.Button(ui.ButtonConfig{Ctx: ctx, Label: "Acknowledge", Variant: ui.ButtonPrimary, Size: ui.ButtonSizeSmall, ExtraAttrs: html.Attrs{"data-cui-action": "close", "data-cui-toast": `{"variant":"success","title":"Release acknowledged"}`}}),
					),
				)
			case "shortcuts":
				return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
					header("Keyboard & dismiss"),
					ui.Muted(render.Text("Press Esc or click outside to close; Tab moves inside.")),
					ui.Button(ui.ButtonConfig{Ctx: ctx, Label: "Got it", Variant: ui.ButtonSecondary, Size: ui.ButtonSizeSmall, ExtraAttrs: html.Attrs{"data-cui-action": "close"}}),
				)
			case "side-bottom", "side-top", "side-left", "side-right":
				return ui.Stack(ui.StackConfig{Gap: ui.GapSM},
					header("Anchored: "+strings.TrimPrefix(key, "side-")),
					ui.Muted(render.Text("Flips automatically if the preferred side has no room.")),
					ui.Button(ui.ButtonConfig{Ctx: ctx, Label: "Close", Variant: ui.ButtonSecondary, Size: ui.ButtonSizeSmall, ExtraAttrs: html.Attrs{"data-cui-action": "close"}}),
				)
			default:
				return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
					header("Quick share"),
					ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyBetween, Align: ui.AlignCenter, Gap: ui.GapSM},
						html.Code(html.TextConfig{ID: "demo-popover-url"}, render.Text("https://example.com/docs")),
						ui.CopyButton(ui.CopyButtonConfig{Ctx: ctx, Target: "demo-popover-url", Label: "Copy", Icon: icons.Copy, ToastOnCopy: true}),
					),
					ui.Button(ui.ButtonConfig{Ctx: ctx, Label: "Done", Variant: ui.ButtonSecondary, Size: ui.ButtonSizeSmall, ExtraAttrs: html.Attrs{"data-cui-action": "close"}}),
				)
			}
		})).
		Hidden())
}
