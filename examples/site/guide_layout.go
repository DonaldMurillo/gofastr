package main

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/icons"
)

var layoutGuides = map[string]componentGuide{
	"container": {
		Use:     "Cap line length and align content to a consistent measure. Use ContainerNarrow for reading or forms, ContainerDefault or ContainerWide for denser layouts, and ContainerPage to align with site header and footer bands.",
		Notes:   "Width defaults to ContainerDefault (~1080px); ContainerNarrow (~640px), ContainerPage (66rem content plus --size-page-gutter), ContainerWide (~1280px), and ContainerFull are the other valid tokens (unknown values panic). Pad adds vertical page spacing (ContainerPadPage or ContainerPadEnd) and drops its inline gutter inside a Sidebar app frame. Set Start: true when an outer shell already pads the gutter, Query: true to opt the container into CSS container queries (container-type: inline-size), and As to emit a semantic landmark such as \"section\" or \"main\".",
		Symbols: []string{"Container", "ContainerConfig", "ContainerWidth", "ContainerPad"},
		Related: []string{"box", "stack", "grid", "center"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Reading width vs application width",
				Description: "Compare ContainerNarrow for focused prose against ContainerWide for dense application views.",
				Demo:        exampleContainerWidths,
				Source:      []string{"exampleContainerWidths"},
			},
			{
				ID:          "start-aligned",
				Title:       "Start-aligned semantic container",
				Description: "Set Start: true inside a shell that already provides gutters, and As to choose the wrapper element.",
				Demo:        exampleContainerStart,
				Source:      []string{"exampleContainerStart"},
			},
			{
				ID:          "container-query",
				Title:       "Opt-in container query context",
				Description: "Set Query: true to declare container-type: inline-size (.fui-container--query) so descendants can query this wrapper with @container rules without enabling containment everywhere by default.",
				Demo:        exampleContainerQuery,
				Source:      []string{"exampleContainerQuery"},
			},
		},
	},
	"stack": {
		Use:     "Arrange children vertically with a spacing token instead of ad-hoc margins so vertical rhythm stays uniform across themes and densities.",
		Notes:   "Gap defaults to ui.GapMD (--spacing-md); other tokens are GapNone, GapXS, GapSM, GapLG, GapXL, and Gap2XL. Set TrimMargins: true to zero direct children's block margins so Gap owns vertical spacing. Screen: true builds a 100dvh page column with the last child pinned to the bottom, and StickyHeader: true pins a direct <header> child while publishing --ui-sticky-top for Sticky regions below it.",
		Symbols: []string{"Stack", "StackConfig", "Gap", "Align"},
		Related: []string{"cluster", "grid", "box", "divider"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Compact vs roomy gap tokens",
				Description: "The same three items stacked with GapSM for dense lists and GapXL for separated sections.",
				Demo:        exampleStackSpacing,
				Source:      []string{"exampleStackSpacing"},
			},
			{
				ID:          "align-trim",
				Title:       "Cross-axis alignment with trimmed margins",
				Description: "AlignStart stops children from stretching full width while TrimMargins hands paragraph rhythm to Gap.",
				Demo:        exampleStackAlign,
				Source:      []string{"exampleStackAlign"},
			},
		},
	},
	"cluster": {
		Use:     "Place inline actions, tags, or metadata in a horizontal row that wraps naturally on narrow screens. Use Grid instead when items should align in columns.",
		Notes:   "Defaults to GapMD, horizontal flex wrapping, and center cross-axis alignment. Use Justify: ui.JustifyBetween or insert ui.Spacer() to separate leading and trailing items. Reserve NoWrap: true for chrome that always fits, and pair Shrink: true with NoWrap: true so the last child absorbs narrow widths.",
		Symbols: []string{"Cluster", "ClusterConfig", "Spacer", "Justify"},
		Related: []string{"stack", "grid", "toolbar", "pageheader"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Wrapping action row",
				Description: "Multiple actions share a single line on wide viewports and wrap cleanly on narrow phones.",
				Demo:        exampleClusterActions,
				Source:      []string{"exampleClusterActions"},
			},
			{
				ID:          "spacer",
				Title:       "Split header row with Spacer",
				Description: "Insert ui.Spacer() to push secondary metadata or links to the trailing edge.",
				Demo:        exampleClusterSpacer,
				Source:      []string{"exampleClusterSpacer"},
			},
		},
	},
	"grid": {
		Use:     "Lay out equal-weight cards or panels in responsive columns without hand-written media queries. Use Cluster when children have uneven natural widths.",
		Notes:   "Min defaults to \"16rem\" and caps each track with min(Min, 100%) so narrow viewports never overflow. Whole-rem values from 1rem through 64rem work across every browser under strict CSP via data-min rules. Set Fill: true to switch from auto-fit to auto-fill so a short last row keeps the same column width as a full row.",
		Symbols: []string{"Grid", "GridConfig"},
		Related: []string{"resizable", "cluster", "stack", "card", "container"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Minimum track width changes column count",
				Description: "Drag the right handle or tap width presets to watch four tiles pack into more columns at Min 10rem than at Min 20rem.",
				Demo:        exampleGridMinWidth,
				Source:      []string{"exampleGridMinWidth"},
			},
			{
				ID:          "auto-fill",
				Title:       "Auto-fill reserves empty columns",
				Description: "Each column has a 14rem minimum. With Fill: true, empty columns keep their share of the row. Narrow the pane to fit only two columns, then one.",
				Demo:        exampleGridAutoFill,
				Source:      []string{"exampleGridAutoFill"},
			},
		},
	},
	"resizable": {
		Use:     "Wrap responsive content in an interactive drag-resizable container-query stage, an up-and-down vertical height box, or a two-pane split view.",
		Notes:   "Each pane declares container-type: inline-size so descendants respond to @container queries as sizes change. Axis defaults to ResizableHorizontal (left/right width); set Axis: ResizableVertical for up/down height dragging (with ArrowUp/ArrowDown keyboard stepping). Set Secondary to turn Resizable into a two-pane split view (left/right or top/bottom) with optional MinSecondary floor. Customize the drag separator with HandleIcon (e.g. icons.MoreVertical / icons.MoreHorizontal) or arbitrary Handle markup, and reset to default/full size by double-clicking the handle or pressing End/Enter.",
		Symbols: []string{"Resizable", "ResizableConfig", "ResizableAxis", "ResizablePreset"},
		Related: []string{"container", "grid", "cluster", "formframe"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Horizontal drag handle, presets, and container-query reflow",
				Description: "Drag the right edge handle (or use keyboard arrows / preset pills) to watch Grid columns and Cluster chips reflow inside the pane.",
				Demo:        exampleResizablePresets,
				Source:      []string{"exampleResizablePresets"},
			},
			{
				ID:               "split-view",
				Title:            "Horizontal split view with custom icon handle",
				Description:      "Set Secondary to split into two panes separated by the draggable handle, and HandleIcon to swap the default grip bar for a registered icon.",
				Demo:             exampleResizableSplit,
				Fullscreen:       true,
				FullscreenPadded: true,
				Source:           []string{"exampleResizableSplit"},
			},
			{
				ID:          "vertical",
				Title:       "Vertical up-and-down resize",
				Description: "Set Axis: ResizableVertical to drag the bottom handle up and down (or press ArrowUp / ArrowDown) with a live height readout.",
				Demo:        exampleResizableVertical,
				Source:      []string{"exampleResizableVertical"},
			},
			{
				ID:          "vertical-split",
				Title:       "Vertical split view (top and bottom panes)",
				Description: "Combine Axis: ResizableVertical with Secondary and custom Handle markup to trade height between an upper pane and a lower console pane.",
				Demo:        exampleResizableVerticalSplit,
				Source:      []string{"exampleResizableVerticalSplit"},
			},
		},
	},
	"center": {
		Use:     "Center children on both axes inside a region that has explicit height, such as an empty canvas, media frame, or full-screen sign-in layout.",
		Notes:   "MinHeight defaults to \"\" (fits its parent's height); the only non-empty values are \"viewport\" (100vh with 100dvh override) and \"screen\" (100dvh), and any other value panics. When MinHeight is empty, place Center inside a height-bearing parent such as AspectRatioComponent so vertical centering is visible.",
		Symbols: []string{"Center", "CenterConfig"},
		Related: []string{"aspectratio", "box", "container", "authcard"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Centered inside a height-bearing frame",
				Description: "AspectRatioComponent gives the parent visible block height so vertical and horizontal centering are clear.",
				Demo:        exampleCenterFramed,
				Source:      []string{"exampleCenterFramed"},
			},
		},
	},
	"box": {
		Use:     "Wrap arbitrary content with token-scaled padding, an optional surface background or border, or a bounded scroll region. Choose Card when you want heading, description, footer, or whole-card link slots.",
		Notes:   "Pad defaults to BoxPadNone (\"\"); valid tokens are BoxPadSM, BoxPadMD, BoxPadLG, and BoxPadXL (unknown values panic). Surface and Outlined combine freely. Bounded: true caps block size at --ui-box-bounded-size (20rem), enables contained overflow scrolling, and resets --ui-sticky-top to 0px so Sticky children pin to the box top.",
		Symbols: []string{"Box", "BoxConfig", "BoxPad"},
		Related: []string{"card", "container", "stack", "sticky"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Padding and surface token combinations",
				Description: "Compare Outlined with BoxPadSM, Surface with BoxPadMD, and Surface plus Outlined with BoxPadXL on identical copy.",
				Demo:        exampleBoxTokens,
				Source:      []string{"exampleBoxTokens"},
			},
			{
				ID:          "bounded",
				Title:       "Bounded scroll container",
				Description: "Bounded caps the height at 20rem and keeps long content scrolling inside its own frame.",
				Demo:        exampleBoxBounded,
				Source:      []string{"exampleBoxBounded"},
			},
		},
	},
	"divider": {
		Use:     "Separate sibling groups horizontally between sections or vertically inside an inline metadata bar. Omit dividers when Stack spacing already communicates the boundary.",
		Notes:   "Orientation defaults to DividerHorizontal, rendering a semantic <hr>. Setting Label switches to a div with role=\"separator\" and flanking lines. DividerVertical renders an inline 1em rule with aria-orientation=\"vertical\" for horizontal Cluster rows; forced-colors mode keeps the rule visible with CanvasText.",
		Symbols: []string{"Divider", "DividerConfig", "DividerOrientation"},
		Related: []string{"stack", "cluster", "box", "toolbar"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Labelled horizontal separator",
				Description: "Set Label to split alternative paths with a centered caption between flanking lines.",
				Demo:        exampleDividerLabelled,
				Source:      []string{"exampleDividerLabelled"},
			},
			{
				ID:          "vertical",
				Title:       "Vertical divider in inline metadata",
				Description: "Place DividerVertical between short labels and links inside a Cluster.",
				Demo:        exampleDividerVertical,
				Source:      []string{"exampleDividerVertical"},
			},
		},
	},
	"aspectratio": {
		Use:     "Reserve a fixed width-to-height frame for images, embeds, or preview canvases so surrounding layout never shifts as media loads.",
		Notes:   "The constructor is ui.AspectRatioComponent and Ratio is required (empty or unknown values panic). Valid tokens are AspectRatio1_1, 4_3, 16_9, 21_9, 3_4, 3_2, 2_3, and AspectRatioAuto. Non-auto ratios position the single direct child at inset: 0 (100% width and height) and style a direct <iframe> with the theme border and radius.",
		Symbols: []string{"AspectRatioComponent", "AspectRatioConfig", "AspectRatio"},
		Related: []string{"image", "thumbnail", "center", "grid"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Widescreen vs square frames",
				Description: "Compare AspectRatio16_9 and AspectRatio1_1 side by side with stable reserved space.",
				Demo:        exampleAspectRatioComparison,
				Source:      []string{"exampleAspectRatioComparison"},
			},
		},
	},
	"sticky": {
		Use:     "Keep a section bar, status strip, or bottom action bar pinned while its scrolling ancestor moves past.",
		Notes:   "Edge defaults to StickyTop, Offset to StickyOffsetNone (\"0\"), and ZIndexTier to \"sticky\" (dropdown, modal, popover, and toast are the other valid tiers; unknown values panic). Top offsets add to --ui-sticky-top, which Stack{StickyHeader: true} sets to the site header height and Box{Bounded: true} resets to 0px. Browsers supporting CSS scroll-state queries add a bottom hairline while a top bar is stuck.",
		Symbols: []string{"Sticky", "StickyConfig", "StickyEdge", "StickyOffset"},
		Related: []string{"box", "stack", "workbench", "anchoredrail"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Sticky bar with offset in a bounded region",
				Description: "Scroll inside the bordered 20rem box to watch the header stay pinned at StickyOffsetSm.",
				Demo:        exampleStickyBounded,
				Source:      []string{"exampleStickyBounded"},
			},
		},
	},
	"card": {
		Use:     "Group related summary text, metadata, and actions on a themed surface. Prefer HeadingHref over whole-card Href for rich cards so screen readers hear a concise link name and users can select text or trigger nested buttons; reserve Href for short, link-only nav tiles or CardRow items.",
		Notes:   "Variant defaults to CardElevated; CardOutlined, CardFlat, and CardRow are built in (register more with ui.RegisterCardVariant; unknown names panic). HeadingLevel defaults to 3. Action, body, and Footer accept any non-link controls (buttons, menus, copy buttons, forms) on both plain cards and HeadingHref stretched-link cards. Never nest interactive controls inside a whole-card Href—combining Href with Action, HeadingHref, or Article panics.",
		Symbols: []string{"Card", "CardConfig", "CardVariant"},
		Related: []string{"box", "grid", "link", "recordsummary"},
		Examples: []componentExample{
			{
				ID:          "actions",
				Title:       "Non-link actions (buttons and copy controls)",
				Description: "Place real buttons, menus, or CopyButton controls in Action and Footer—both on plain cards and over HeadingHref stretched links without triggering navigation.",
				Demo:        exampleCardActions,
				Source:      []string{"exampleCardActions"},
			},
			{
				ID:          "example",
				Title:       "Stretched heading link vs compact whole-card link",
				Description: "Prefer HeadingHref for cards with descriptions or controls (concise accessible name, selectable text); reserve whole-card Href for brief link-only nav tiles.",
				Demo:        exampleCardLinkPatterns,
				Source:      []string{"exampleCardLinkPatterns"},
			},
			{
				ID:          "variants",
				Title:       "Surface chrome variants",
				Description: "Compare CardElevated, CardOutlined, CardFlat, and dense linked CardRow treatments.",
				Demo:        exampleCardVariants,
				Source:      []string{"exampleCardVariants"},
			},
		},
	},
	"pageheader": {
		Use:     "Place PageHeader at the very top of a screen (below navigation/breadcrumbs and above the screen's content) to give every page a uniform title, status badge, subtitle, and right-aligned actions. Unlike Section, PageHeader takes no body children; for a single record's identity + metadata strip, use RecordSummary.",
		Notes:   "Title is required and HeadingLevel defaults to 1 (set 2 or 3 inside a nested pane or drawer so the document keeps one <h1>). Compact: true drops outer vertical padding for cards and side panes. Title balances lines and breaks long words with overflow-wrap: anywhere, while Actions sit on the right on wide screens and wrap beneath the title on narrow viewports.",
		Symbols: []string{"PageHeader", "PageHeaderConfig"},
		Related: []string{"recordsummary", "breadcrumbs", "section", "card"},
		Examples: []componentExample{
			{
				ID:               "example",
				Title:            "Full app screen (breadcrumbs → PageHeader → page content)",
				Description:      "PageHeader is the highlighted title band between breadcrumbs and the main screen content. Click Open fullscreen to experience it across the whole viewport, or drag the resize handle to watch actions wrap on phones.",
				Demo:             examplePageHeaderScreen,
				Fullscreen:       true,
				FullscreenPadded: true,
				Source:           []string{"examplePageHeaderScreen"},
			},
			{
				ID:          "compact-pane",
				Title:       "Compact sub-header inside a drawer or card",
				Description: "Pass Compact: true and HeadingLevel: 3 when reusing PageHeader as the header of a side pane, drawer, or card without introducing a second <h1>.",
				Demo:        examplePageHeaderCompact,
				Source:      []string{"examplePageHeaderCompact"},
			},
		},
	},
	"listdetail": {
		Use:     "Pair a scrollable master list beside a routed detail slot. Mount ListDetail in a shared group layout so navigating to another record replaces only Detail while keeping list DOM and scroll position intact.",
		Notes:   "ListLabel is required and names the scrollable <nav> landmark (tabindex=\"0\" for keyboard scrolling). Below 38rem container width, panes stack by default; set MobileSinglePane: true to show only the list when Detail renders ui.ListDetailPlaceholder(...) and only the detail with a phone-only BackHref link when a record is selected. BackHref panics unless MobileSinglePane is true.",
		Symbols: []string{"ListDetail", "ListDetailConfig", "ListDetailPlaceholder"},
		Related: []string{"panehost", "workbench", "card", "sidebar"},
		Examples: []componentExample{
			{
				ID:               "example",
				Title:            "Interactive record selection with MobileSinglePane back link",
				Description:      "Click another topic in the list to route Detail via ?guide-topic=; open fullscreen to try the full-viewport split on desktop or phone.",
				RenderCtx:        exampleListDetailSelected,
				Fullscreen:       true,
				FullscreenPadded: true,
				Source:           []string{"exampleListDetailSelected"},
			},
			{
				ID:          "placeholder",
				Title:       "Index placeholder for narrow screens",
				Description: "Starts unselected with ui.ListDetailPlaceholder so phones show the list first; click Theming or Accessibility to load its detail in place, then Clear selection to return to the placeholder.",
				RenderCtx:   exampleListDetailPlaceholder,
				Source:      []string{"exampleListDetailPlaceholder"},
			},
		},
	},
	"workbench": {
		Use:     "Full-screen studio / inspector shell: a tall scrolling controls rail on the left beside a pinned live preview or <iframe> canvas on the right (like a theme editor, Storybook, or report builder). Prefer ListDetail for routed master/detail record lists and PaneHost when side panes open on demand.",
		Notes:   "RailWidth accepts WorkbenchRailNarrow (240px), WorkbenchRailDefault (320px), or WorkbenchRailWide (480px); unknown values panic. Workbench is a 100dvh viewport shell whose rail scrolls independently so the preview pane never scrolls off-screen, and a direct <iframe> in Pane fills edge to edge; below 720px the rail stacks above the pane. Inside Box{Bounded: true}, Workbench caps to --ui-box-bounded-size (20rem) so inline previews keep independent rail scrolling.",
		Symbols: []string{"Workbench", "WorkbenchConfig", "WorkbenchRailWidth"},
		Related: []string{"listdetail", "panehost", "resizable", "box"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Interactive inspector rail beside a pinned live preview",
				Description: "Scroll the left rail and click controls to update the preview card on the right. Click Open fullscreen to expand Workbench into its full-viewport studio shell.",
				Demo:        exampleWorkbenchInspector,
				Fullscreen:  true,
				Source:      []string{"exampleWorkbenchInspector"},
			},
		},
	},
	"panehost": {
		Use:     "Compose a master-detail workspace where secondary and tertiary panes open beside the primary view on desktop and adapt into overlay drawers on phones.",
		Notes:   "Primary is required (empty panics). Wire buttons with interactive.OpenPaneOnClick, interactive.SwapPaneOnClick, and interactive.ClosePaneOnClick (pass \"\" to close the topmost pane). At or below 768px, open side panes switch to fixed overlay drawers with a Tab focus trap, scroll lock, Escape and backdrop dismissal, and focus restoration to the opening trigger. Add DeepLinkParam with interactive.PaneKey and ui.PaneDeepLink on the server to sync open panes with the URL.",
		Symbols: []string{"PaneHost", "PaneHostConfig", "PaneDeepLink"},
		Related: []string{"fullscreen", "listdetail", "workbench", "drawer", "modal"},
		Examples: []componentExample{
			{
				ID:               "example",
				Title:            "Release queue with inspector and activity panes",
				Description:      "Inspect any release to open the side inspector beside the queue on desktop, or as a slide-over drawer with a frosted backdrop on phones. Swap between Inspector and Activity, or click Open fullscreen to try the full-viewport workspace.",
				Demo:             examplePaneHostWorkspace,
				Fullscreen:       true,
				FullscreenPadded: true,
				Source:           []string{"examplePaneHostWorkspace"},
			},
		},
	},
	"fullscreen": {
		Use:     "Promote any live workspace, chart, table, or full-viewport shell into a top-layer 100dvw × 100dvh overlay dialog so users can experience it edge to edge on both desktop and iOS Safari, then return it inline on close or Escape.",
		Notes:   "headless-fullscreen moves the single live content node into the native <dialog> on open and moves it straight back inline on close—preventing duplicate IDs and preserving open panes, scroll offsets, and typed inputs. Set Padded: true for padded document content (leave false for edge-to-edge shells like Workbench), or TriggerOnly: true to hide the inline preview and launch directly into fullscreen.",
		Symbols: []string{"Fullscreen", "FullscreenConfig"},
		Related: []string{"panehost", "workbench", "resizable", "modal"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Inline workspace promoted to fullscreen with live state preserved",
				Description: "Click controls inline, then click Open fullscreen—the exact same live DOM node moves into the top-layer overlay with your state intact, and returns inline on Exit fullscreen or Escape.",
				Demo:        exampleFullscreenInline,
				Source:      []string{"exampleFullscreenInline"},
			},
			{
				ID:          "trigger-only",
				Title:       "Trigger-only launcher for full-viewport shells",
				Description: "Set TriggerOnly: true when a heavy full-screen shell should launch directly into the fullscreen overlay without occupying inline vertical space.",
				Demo:        exampleFullscreenTriggerOnly,
				Source:      []string{"exampleFullscreenTriggerOnly"},
			},
		},
	},
	"codeblock": {
		Use:     "Render copyable source code, configuration files, or inline diffs with optional syntax highlighting, line numbers, and line or word emphasis. Use TerminalBlock for CLI transcripts and DiffViewer for multi-hunk patches.",
		Notes:   "Code alone produces a bare scrollable <pre>; setting Filename, ShowCopy, LineNumbers, Scroll, or Lines switches to the framed header layout. Pass ui.HighlightLines(src, lang) to Lines for server-side syntax highlighting (Lines wins over Code). HighlightLines accepts 1-based inclusive ui.LineRange values (To: 0 highlights From alone), Diff: true styles leading + and - lines, and Wrap: true soft-wraps long lines.",
		Symbols: []string{"CodeBlock", "CodeBlockConfig", "HighlightLines", "LineRange"},
		Related: []string{"codetabs", "diffviewer", "terminalblock", "copybutton"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Framed block with highlighting and line emphasis",
				Description: "Highlight Go source on the server with ui.HighlightLines, show line numbers, and band key lines.",
				Demo:        exampleCodeBlockFramed,
				Source:      []string{"exampleCodeBlockFramed"},
			},
			{
				ID:          "diff",
				Title:       "Wrapped inline diff block",
				Description: "Combine Diff: true and Wrap: true for concise before-and-after configuration snippets.",
				Demo:        exampleCodeBlockDiff,
				Source:      []string{"exampleCodeBlockDiff"},
			},
		},
	},
	"codetabs": {
		Use:     "Show the same operation across multiple languages, SDKs, or shell commands behind one tab strip. Use CodeBlock when there is only one sample.",
		Notes:   "Name is required and must be unique on the page so switching one group never affects another; missing Name, zero samples, or a sample without Label or Code panics. Each tab automatically runs ui.HighlightLines and enables ShowCopy. The tab strip supports ArrowLeft, ArrowRight, Home, and End keyboard navigation and takes an accessible tablist name via Label.",
		Symbols: []string{"CodeTabs", "CodeTabsConfig", "CodeSample"},
		Related: []string{"codeblock", "tabs", "terminalblock", "copybutton"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Multi-language tabs with filenames and line numbers",
				Description: "Define Name, Label, LineNumbers, and per-sample Filename values so every tab renders a framed, copyable CodeBlock.",
				Demo:        exampleCodeTabsMulti,
				Source:      []string{"exampleCodeTabsMulti"},
			},
		},
	},
	"diffviewer": {
		Use:     "Display a unified patch with file headers, hunk bars, and added or removed lines in either a single-column or side-by-side layout. Use CodeBlock with Diff: true for short inline snippets without patch headers.",
		Notes:   "Patch is required and Mode defaults to DiffUnified (\"\"); Mode: ui.DiffSplit renders two columns headed by LeftLabel (\"Old\") and RightLabel (\"New\"), and unknown modes panic. Lines starting with --- or +++ outside a hunk render as file headers, and each code line has tabindex=\"0\" for horizontal keyboard scrolling.",
		Symbols: []string{"DiffViewer", "DiffViewerConfig", "DiffMode"},
		Related: []string{"codeblock", "changelist", "codetabs"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Unified patch layout",
				Description: "Default DiffUnified renders file headers, hunk coordinates, and +/− gutters in one column.",
				Demo:        exampleDiffViewerUnified,
				Source:      []string{"exampleDiffViewerUnified"},
			},
			{
				ID:          "split",
				Title:       "Split mode with custom labels",
				Description: "Render the same patch side by side with Mode: ui.DiffSplit, LeftLabel, and RightLabel.",
				Demo:        exampleDiffViewerSplit,
				Source:      []string{"exampleDiffViewerSplit"},
			},
		},
	},
	"jsonviewer": {
		Use:     "Inspect structured Go maps, slices, structs, or decoded JSON payloads in a collapsible tree with deterministically sorted keys.",
		Notes:   "Built on native <details> and <summary>, so expanding and collapsing nodes works with zero JavaScript via click, Enter, or Space. OpenDepth sets initial expansion (0 opens only the root, 1 opens one level, -1 expands everything). Use MaxStringLen to truncate bytes on the server, or EllipsizeStrings: true to clip long strings visually with CSS while keeping the full text searchable and copyable.",
		Symbols: []string{"JSONViewer", "JSONViewerConfig"},
		Related: []string{"codeblock", "detaillist", "collapsible"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Nested payload with OpenDepth",
				Description: "OpenDepth: 1 expands the outer object and its first-level sections while keeping deeper children collapsed.",
				Demo:        exampleJSONViewerNested,
				Source:      []string{"exampleJSONViewerNested"},
			},
			{
				ID:          "ellipsis",
				Title:       "Single-line ellipsized strings",
				Description: "EllipsizeStrings: true keeps long URLs or tokens on one line without discarding the underlying DOM text.",
				Demo:        exampleJSONViewerEllipsis,
				Source:      []string{"exampleJSONViewerEllipsis"},
			},
		},
	},
	"markdown": {
		Use:     "Render Markdown prose with theme typography, lists, links, horizontally scrolling tables, and automatically highlighted fenced code blocks.",
		Notes:   "Source is required (empty panics). Start embedded snippets at ## or ### so the page keeps a single <h1>. Measure: true caps line length at 72ch (--ui-markdown-measure), and Compact: true tightens spacing for cards or panes. Fenced blocks automatically upgrade to framed ui.CodeBlock instances with copy buttons and support fence metadata such as title=\"file.go\", showLineNumbers, and {2-3}. ui.MarkdownHTML gives HTML you already hold, such as a saved article, the same typography and leaves Source empty; Continues: true keeps the space above a heading that opens a later piece of the same article.",
		Symbols: []string{"Markdown", "MarkdownConfig", "MarkdownHTML"},
		Related: []string{"codeblock", "container", "callout"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Markdown source paired with rendered prose",
				Description: "Display headings, links, lists, and a fenced code block rendered with Measure: true alongside its source.",
				Demo:        exampleMarkdownProse,
				Source:      []string{"exampleMarkdownProse"},
			},
			{
				ID:          "compact",
				Title:       "Compact preview rhythm",
				Description: "Compact: true tightens margins and heading sizes for notes embedded inside cards or panels.",
				Demo:        exampleMarkdownCompact,
				Source:      []string{"exampleMarkdownCompact"},
			},
		},
	},
	"terminalblock": {
		Use:     "Show a CLI session transcript with a labelled header and toned output lines (TerminalOut, TerminalOK, TerminalErr). Pair with ui.CopyButton targeting only the command text so readers never copy prompts or output.",
		Notes:   "Label is required (empty panics) and renders the header chrome. TerminalBlock preserves spaces and wraps long lines; mix plain render.Text or an ID-tagged html.Span for the command with ui.TerminalOut (dim), ui.TerminalOK (success), and ui.TerminalErr (danger) lines.",
		Symbols: []string{"TerminalBlock", "TerminalBlockConfig", "TerminalOut", "TerminalOK", "TerminalErr"},
		Related: []string{"codeblock", "codetabs", "copybutton"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Copyable command separated from output",
				Description: "Give the command span its own ID and target it with ui.CopyButton so copying excludes the prompt and transcript output.",
				Demo:        exampleTerminalBlockCopyable,
				Source:      []string{"exampleTerminalBlockCopyable"},
			},
			{
				ID:          "error",
				Title:       "Failure transcript with TerminalErr",
				Description: "Combine TerminalOut and TerminalErr to highlight non-zero command diagnostics.",
				Demo:        exampleTerminalBlockError,
				Source:      []string{"exampleTerminalBlockError"},
			},
		},
	},
}

func guideResizablePresets() []ui.ResizablePreset {
	return []ui.ResizablePreset{
		{Label: "320px", Width: 320},
		{Label: "480px", Width: 480},
		{Label: "720px", Width: 720},
		{Width: 0},
	}
}

func exampleContainerWidths() render.HTML {
	return ui.Resizable(ui.ResizableConfig{
		Min:      260,
		ShowSize: true,
		Presets:  guideResizablePresets(),
	},
		ui.Stack(ui.StackConfig{Gap: ui.GapMD},
			ui.Container(ui.ContainerConfig{Width: ui.ContainerNarrow},
				ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Surface: true, Outlined: true},
					html.Strong(html.TextConfig{}, render.Text("ContainerNarrow (~640px)")),
					html.Paragraph(html.TextConfig{}, render.Text("Keeps long-form reading and forms at a comfortable line length.")),
				),
			),
			ui.Container(ui.ContainerConfig{Width: ui.ContainerWide},
				ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Surface: true, Outlined: true},
					html.Strong(html.TextConfig{}, render.Text("ContainerWide (~1280px)")),
					html.Paragraph(html.TextConfig{}, render.Text("Opens up horizontal room for multi-column dashboards and tables.")),
				),
			),
		),
	)
}

func exampleContainerStart() render.HTML {
	return ui.Container(ui.ContainerConfig{
		Width: ui.ContainerNarrow,
		Start: true,
		As:    "section",
	},
		ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Outlined: true},
			html.Paragraph(html.TextConfig{}, render.Text("Start: true aligns this column to the inline start with zero extra gutter.")),
		),
	)
}

func exampleContainerQuery() render.HTML {
	return ui.Container(ui.ContainerConfig{
		Width: ui.ContainerNarrow,
		Query: true,
		As:    "section",
	},
		ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Surface: true, Outlined: true},
			ui.Stack(ui.StackConfig{Gap: ui.GapXS},
				html.Strong(html.TextConfig{}, render.Text("Query: true (container-type: inline-size)")),
				html.Paragraph(html.TextConfig{}, render.Text("Descendants inside this Container can match @container (min-width: ...) rules against its inline width, and you can layer container-name in your app stylesheet via Class.")),
			),
		),
	)
}

func exampleStackSpacing() render.HTML {
	return ui.Grid(ui.GridConfig{Min: "14rem", Gap: ui.GapLG},
		ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Outlined: true},
			ui.Stack(ui.StackConfig{Gap: ui.GapSM},
				ui.Muted(render.Text("GapSM")),
				ui.Box(ui.BoxConfig{Pad: ui.BoxPadSM, Surface: true, Outlined: true}, render.Text("Account")),
				ui.Box(ui.BoxConfig{Pad: ui.BoxPadSM, Surface: true, Outlined: true}, render.Text("Billing")),
				ui.Box(ui.BoxConfig{Pad: ui.BoxPadSM, Surface: true, Outlined: true}, render.Text("Security")),
			),
		),
		ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Outlined: true},
			ui.Stack(ui.StackConfig{Gap: ui.GapXL},
				ui.Muted(render.Text("GapXL")),
				ui.Box(ui.BoxConfig{Pad: ui.BoxPadSM, Surface: true, Outlined: true}, render.Text("Account")),
				ui.Box(ui.BoxConfig{Pad: ui.BoxPadSM, Surface: true, Outlined: true}, render.Text("Billing")),
				ui.Box(ui.BoxConfig{Pad: ui.BoxPadSM, Surface: true, Outlined: true}, render.Text("Security")),
			),
		),
	)
}

func exampleStackAlign() render.HTML {
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Outlined: true},
		ui.Stack(ui.StackConfig{
			Gap:         ui.GapSM,
			Align:       ui.AlignStart,
			TrimMargins: true,
		},
			ui.StatusBadge(ui.StatusBadgeConfig{Label: "Draft", Variant: ui.StatusInfo}),
			html.Paragraph(html.TextConfig{}, render.Text("TrimMargins clears default paragraph margins so GapSM owns every vertical step.")),
			ui.LinkButton(ui.LinkButtonConfig{
				Label:   "Read layout guide",
				Href:    "/docs/layouts",
				Variant: ui.ButtonSecondary,
			}),
		),
	)
}

func exampleClusterActions() render.HTML {
	return ui.Resizable(ui.ResizableConfig{
		Min:      240,
		ShowSize: true,
		Presets:  guideResizablePresets(),
	},
		ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM},
			ui.LinkButton(ui.LinkButtonConfig{Label: "Layouts", Href: "/docs/layouts", Variant: ui.ButtonPrimary}),
			ui.LinkButton(ui.LinkButtonConfig{Label: "Theming", Href: "/docs/theming", Variant: ui.ButtonSecondary}),
			ui.LinkButton(ui.LinkButtonConfig{Label: "Reactivity", Href: "/docs/reactivity", Variant: ui.ButtonSecondary}),
			ui.LinkButton(ui.LinkButtonConfig{Label: "All components", Href: "/components/", Variant: ui.ButtonGhost}),
			ui.StatusBadge(ui.StatusBadgeConfig{Label: "Wraps cleanly", Variant: ui.StatusNeutral}),
		),
	)
}

func exampleClusterSpacer() render.HTML {
	return ui.Resizable(ui.ResizableConfig{
		Min:      240,
		ShowSize: true,
		Presets:  guideResizablePresets(),
	},
		ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Outlined: true},
			ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM},
				ui.StatusBadge(ui.StatusBadgeConfig{Label: "Healthy", Variant: ui.StatusSuccess, Dot: true}),
				html.Span(html.TextConfig{}, render.Text("eu-west-1")),
				ui.Spacer(),
				ui.Link(ui.LinkConfig{Href: "/docs/layouts", Text: "View layout docs"}),
			),
		),
	)
}

func exampleGridMinWidth() render.HTML {
	return ui.Resizable(ui.ResizableConfig{
		ID:       "guide-grid-resizable",
		Min:      240,
		ShowSize: true,
		Presets:  guideResizablePresets(),
	},
		ui.Stack(ui.StackConfig{Gap: ui.GapLG},
			ui.Stack(ui.StackConfig{Gap: ui.GapSM},
				ui.Muted(render.Text("Min: 10rem")),
				ui.Grid(ui.GridConfig{Min: "10rem", Gap: ui.GapSM},
					ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Surface: true, Outlined: true}, render.Text("Track A")),
					ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Surface: true, Outlined: true}, render.Text("Track B")),
					ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Surface: true, Outlined: true}, render.Text("Track C")),
					ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Surface: true, Outlined: true}, render.Text("Track D")),
				),
			),
			ui.Stack(ui.StackConfig{Gap: ui.GapSM},
				ui.Muted(render.Text("Min: 20rem")),
				ui.Grid(ui.GridConfig{Min: "20rem", Gap: ui.GapSM},
					ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Surface: true, Outlined: true}, render.Text("Track A")),
					ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Surface: true, Outlined: true}, render.Text("Track B")),
					ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Surface: true, Outlined: true}, render.Text("Track C")),
					ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Surface: true, Outlined: true}, render.Text("Track D")),
				),
			),
		),
	)
}

func exampleGridAutoFill() render.HTML {
	return ui.Resizable(ui.ResizableConfig{
		Min:      240,
		ShowSize: true,
		Presets:  guideResizablePresets(),
	},
		ui.Grid(ui.GridConfig{Min: "14rem", Gap: ui.GapMD, Fill: true},
			ui.Card(ui.CardConfig{
				Heading:     "Starter",
				Description: "Shares the row with every column that fits.",
				Variant:     ui.CardOutlined,
			}),
			ui.Card(ui.CardConfig{
				Heading:     "Team",
				Description: "Matches the column width a full row would produce.",
				Variant:     ui.CardOutlined,
			}),
		),
	)
}

func exampleResizablePresets() render.HTML {
	return ui.Resizable(ui.ResizableConfig{
		ID:       "guide-resizable-main",
		Min:      240,
		ShowSize: true,
		Presets:  guideResizablePresets(),
	},
		ui.Stack(ui.StackConfig{Gap: ui.GapMD},
			ui.Cluster(ui.ClusterConfig{Gap: ui.GapXS},
				ui.Tag(ui.TagConfig{Label: "Container query"}),
				ui.Tag(ui.TagConfig{Label: "Pointer & touch drag"}),
				ui.Tag(ui.TagConfig{Label: "Arrow keys"}),
			),
			ui.Grid(ui.GridConfig{Min: "10rem", Gap: ui.GapSM},
				ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Surface: true, Outlined: true}, render.Text("Panel 1")),
				ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Surface: true, Outlined: true}, render.Text("Panel 2")),
				ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Surface: true, Outlined: true}, render.Text("Panel 3")),
			),
		),
	)
}

func exampleResizableSplit() render.HTML {
	return ui.Resizable(ui.ResizableConfig{
		ID:           "guide-resizable-split",
		Min:          140,
		MinSecondary: 140,
		HandleIcon:   icons.MoreVertical,
		ShowSize:     true,
		Secondary: ui.Stack(ui.StackConfig{Gap: ui.GapSM},
			html.Strong(html.TextConfig{}, render.Text("Inspector")),
			ui.DetailList(ui.DetailListConfig{
				Items: []ui.DetailItem{
					{Label: "Region", Value: render.Text("eu-west-1")},
					{Label: "Replicas", Value: render.Text("3 healthy")},
					{Label: "Latency", Value: render.Text("18 ms p95")},
				},
			}),
		),
	},
		ui.Stack(ui.StackConfig{Gap: ui.GapSM},
			html.Strong(html.TextConfig{}, render.Text("Workspace")),
			html.Paragraph(html.TextConfig{}, render.Text("Drag the dotted grip handle left or right to trade width between Workspace and Inspector. Double-click the handle to reset to 50/50.")),
			ui.Cluster(ui.ClusterConfig{Gap: ui.GapXS},
				ui.StatusBadge(ui.StatusBadgeConfig{Label: "Live", Variant: ui.StatusSuccess, Dot: true}),
				ui.Tag(ui.TagConfig{Label: "Split view"}),
			),
		),
	)
}

func exampleResizableVertical() render.HTML {
	return ui.Resizable(ui.ResizableConfig{
		ID:         "guide-resizable-vertical",
		Axis:       ui.ResizableVertical,
		Min:        120,
		Max:        440,
		Initial:    180,
		HandleIcon: icons.MoreHorizontal,
		ShowSize:   true,
	},
		ui.Stack(ui.StackConfig{Gap: ui.GapSM},
			html.Strong(html.TextConfig{}, render.Text("Release notes preview")),
			html.Paragraph(html.TextConfig{}, render.Text("Drag the bottom handle up or down (or focus it and press ArrowUp / ArrowDown) to resize this box vertically. Overflow scrolls cleanly when shrunk.")),
			ui.Box(ui.BoxConfig{Pad: ui.BoxPadSM, Surface: true, Outlined: true}, render.Text("v1.4.0 — Added vertical and split-view resizing with custom handle icons.")),
			ui.Box(ui.BoxConfig{Pad: ui.BoxPadSM, Surface: true, Outlined: true}, render.Text("v1.3.0 — Added opt-in container query mode on ui.Container.")),
		),
	)
}

func exampleResizableVerticalSplit() render.HTML {
	return ui.Resizable(ui.ResizableConfig{
		ID:           "guide-resizable-vsplit",
		Axis:         ui.ResizableVertical,
		Min:          110,
		MinSecondary: 110,
		ShowSize:     true,
		Handle: ui.Cluster(ui.ClusterConfig{Gap: ui.GapXS, Align: ui.AlignCenter},
			ui.Icon(icons.ChevronsUpDown, ui.IconConfig{Size: "14"}),
		),
		Secondary: ui.Stack(ui.StackConfig{Gap: ui.GapXS},
			ui.Muted(render.Text("Build output")),
			ui.TerminalBlock(ui.TerminalBlockConfig{
				Label: "$ go test ./framework/ui",
			},
				ui.TerminalOut("running resizable tests...\n"),
				ui.TerminalOK("ok  github.com/DonaldMurillo/gofastr/framework/ui 0.36s"),
			),
		),
	},
		ui.Stack(ui.StackConfig{Gap: ui.GapXS},
			ui.Muted(render.Text("Source buffer")),
			html.Paragraph(html.TextConfig{}, render.Text("Drag the horizontal divider between the upper buffer and the lower build output pane.")),
			ui.Tag(ui.TagConfig{Label: "Vertical split"}),
		),
	)
}

func exampleCenterFramed() render.HTML {
	return ui.Box(ui.BoxConfig{Surface: true, Outlined: true},
		ui.AspectRatioComponent(ui.AspectRatioConfig{Ratio: ui.AspectRatio21_9},
			ui.Center(ui.CenterConfig{},
				ui.Stack(ui.StackConfig{Gap: ui.GapXS, Align: ui.AlignCenter, TrimMargins: true},
					html.Strong(html.TextConfig{}, render.Text("Centered vertically and horizontally")),
					ui.Muted(render.Text("AspectRatioComponent supplies the visible block height.")),
				),
			),
		),
	)
}

func exampleBoxTokens() render.HTML {
	return ui.Grid(ui.GridConfig{Min: "14rem", Gap: ui.GapMD},
		ui.Box(ui.BoxConfig{Pad: ui.BoxPadSM, Outlined: true},
			ui.Stack(ui.StackConfig{Gap: ui.GapXS, TrimMargins: true},
				html.Strong(html.TextConfig{}, render.Text("Outlined · BoxPadSM")),
				ui.Muted(render.Text("Tight border without a surface fill.")),
			),
		),
		ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Surface: true},
			ui.Stack(ui.StackConfig{Gap: ui.GapXS, TrimMargins: true},
				html.Strong(html.TextConfig{}, render.Text("Surface · BoxPadMD")),
				ui.Muted(render.Text("Surface fill with medium padding.")),
			),
		),
		ui.Box(ui.BoxConfig{Pad: ui.BoxPadXL, Surface: true, Outlined: true},
			ui.Stack(ui.StackConfig{Gap: ui.GapXS, TrimMargins: true},
				html.Strong(html.TextConfig{}, render.Text("Surface + Outlined · BoxPadXL")),
				ui.Muted(render.Text("Roomy container with both border and surface.")),
			),
		),
	)
}

func exampleBoxBounded() render.HTML {
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Outlined: true, Bounded: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapSM},
			ui.Box(ui.BoxConfig{Pad: ui.BoxPadSM, Surface: true, Outlined: true}, render.Text("01 · Migrations applied")),
			ui.Box(ui.BoxConfig{Pad: ui.BoxPadSM, Surface: true, Outlined: true}, render.Text("02 · Assets fingerprinted")),
			ui.Box(ui.BoxConfig{Pad: ui.BoxPadSM, Surface: true, Outlined: true}, render.Text("03 · Health check listening")),
			ui.Box(ui.BoxConfig{Pad: ui.BoxPadSM, Surface: true, Outlined: true}, render.Text("04 · TLS certificate verified")),
			ui.Box(ui.BoxConfig{Pad: ui.BoxPadSM, Surface: true, Outlined: true}, render.Text("05 · Search index warmed")),
			ui.Box(ui.BoxConfig{Pad: ui.BoxPadSM, Surface: true, Outlined: true}, render.Text("06 · Session store ready")),
			ui.Box(ui.BoxConfig{Pad: ui.BoxPadSM, Surface: true, Outlined: true}, render.Text("07 · Workers attached")),
			ui.Box(ui.BoxConfig{Pad: ui.BoxPadSM, Surface: true, Outlined: true}, render.Text("08 · Cron schedules loaded")),
			ui.Box(ui.BoxConfig{Pad: ui.BoxPadSM, Surface: true, Outlined: true}, render.Text("09 · Metrics endpoint mounted")),
			ui.Box(ui.BoxConfig{Pad: ui.BoxPadSM, Surface: true, Outlined: true}, render.Text("10 · Traffic shifted to release")),
		),
	)
}

func exampleDividerLabelled() render.HTML {
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Outlined: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapSM, TrimMargins: true},
			html.Paragraph(html.TextConfig{}, render.Text("Sign in with a passkey on this device.")),
			ui.Divider(ui.DividerConfig{Label: "Or"}),
			html.Paragraph(html.TextConfig{}, render.Text("Request a one-time sign-in link by email.")),
		),
	)
}

func exampleDividerVertical() render.HTML {
	return ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM},
		html.Span(html.TextConfig{}, render.Text("v2.4.0")),
		ui.Divider(ui.DividerConfig{Orientation: ui.DividerVertical}),
		html.Span(html.TextConfig{}, render.Text("Go 1.24")),
		ui.Divider(ui.DividerConfig{Orientation: ui.DividerVertical}),
		ui.Link(ui.LinkConfig{Href: "/docs/layouts", Text: "Layout docs"}),
	)
}

func exampleAspectRatioComparison() render.HTML {
	return ui.Grid(ui.GridConfig{Min: "14rem", Gap: ui.GapLG},
		ui.Stack(ui.StackConfig{Gap: ui.GapSM},
			ui.Muted(render.Text("AspectRatio16_9")),
			ui.Box(ui.BoxConfig{Surface: true, Outlined: true},
				ui.AspectRatioComponent(ui.AspectRatioConfig{Ratio: ui.AspectRatio16_9},
					ui.Center(ui.CenterConfig{}, render.Text("16:9 widescreen frame")),
				),
			),
		),
		ui.Stack(ui.StackConfig{Gap: ui.GapSM},
			ui.Muted(render.Text("AspectRatio1_1")),
			ui.Box(ui.BoxConfig{Surface: true, Outlined: true},
				ui.AspectRatioComponent(ui.AspectRatioConfig{Ratio: ui.AspectRatio1_1},
					ui.Center(ui.CenterConfig{}, render.Text("1:1 square frame")),
				),
			),
		),
	)
}

func exampleStickyBounded() render.HTML {
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Outlined: true, Bounded: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapSM},
			ui.Sticky(ui.StickyConfig{Edge: ui.StickyTop, Offset: ui.StickyOffsetSm},
				ui.Box(ui.BoxConfig{Pad: ui.BoxPadSM, Surface: true, Outlined: true},
					ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyBetween, Gap: ui.GapSM},
						html.Strong(html.TextConfig{}, render.Text("Deployment checklist")),
						ui.StatusBadge(ui.StatusBadgeConfig{Label: "StickyOffsetSm", Variant: ui.StatusInfo}),
					),
				),
			),
			ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Outlined: true}, render.Text("Step 1 · Verify database backup")),
			ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Outlined: true}, render.Text("Step 2 · Run schema migrations")),
			ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Outlined: true}, render.Text("Step 3 · Warm asset cache")),
			ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Outlined: true}, render.Text("Step 4 · Smoke-test primary routes")),
			ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Outlined: true}, render.Text("Step 5 · Check error rate and p95")),
			ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Outlined: true}, render.Text("Step 6 · Shift canary traffic")),
			ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Outlined: true}, render.Text("Step 7 · Promote full traffic")),
			ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Outlined: true}, render.Text("Step 8 · Archive previous build")),
			ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Outlined: true}, render.Text("Step 9 · Verify webhook delivery")),
			ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Outlined: true}, render.Text("Step 10 · Rotate staging tokens")),
			ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Outlined: true}, render.Text("Step 11 · Snapshot search index")),
			ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Outlined: true}, render.Text("Step 12 · Publish release notes")),
		),
	)
}

func exampleCardActions() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapSM},
		ui.Grid(ui.GridConfig{Min: "16rem", Gap: ui.GapMD},
			ui.Card(ui.CardConfig{
				Heading:     "Production webhook",
				Description: "Delivers invoice.paid events to billing.example.com.",
				Article:     true,
				Variant:     ui.CardOutlined,
				Action: ui.CopyButton(ui.CopyButtonConfig{
					Target: "guide-card-webhook-url",
					Label:  "Copy URL",
					Ghost:  true,
				}),
				Footer: ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM},
					interactive.SetLocal(ui.Button(ui.ButtonConfig{
						Label:   "Send test",
						Variant: ui.ButtonPrimary,
						Size:    ui.ButtonSizeSmall,
					}), "guide-card-action", "Queued test webhook"),
					interactive.SetLocal(ui.Button(ui.ButtonConfig{
						Label:   "Pause",
						Variant: ui.ButtonSecondary,
						Size:    ui.ButtonSizeSmall,
					}), "guide-card-action", "Paused Production webhook"),
				),
			},
				ui.Stack(ui.StackConfig{Gap: ui.GapXS},
					html.Code(html.TextConfig{ID: "guide-card-webhook-url"}, render.Text("https://billing.example.com/hooks/invoices")),
					ui.Cluster(ui.ClusterConfig{Gap: ui.GapXS},
						ui.StatusBadge(ui.StatusBadgeConfig{Label: "Active", Variant: ui.StatusSuccess, Dot: true}),
						ui.Tag(ui.TagConfig{Label: "99.98% delivered"}),
					),
				),
			),
			ui.Card(ui.CardConfig{
				Heading:     "Deploy pipeline",
				HeadingHref: "/docs/layouts",
				Description: "Click the card to open docs, or use the action buttons without navigating.",
				Article:     true,
				Variant:     ui.CardOutlined,
				Action: ui.CopyButton(ui.CopyButtonConfig{
					Target: "guide-card-deploy-cmd",
					Label:  "Copy CLI",
					Ghost:  true,
				}),
				Footer: ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM},
					interactive.SetLocal(ui.Button(ui.ButtonConfig{
						Label:   "Pin to dashboard",
						Variant: ui.ButtonSecondary,
						Size:    ui.ButtonSizeSmall,
					}), "guide-card-action", "Pinned Deploy pipeline"),
				),
			},
				html.Code(html.TextConfig{ID: "guide-card-deploy-cmd"}, render.Text("gofastr deploy --env prod")),
			),
		),
		html.Paragraph(html.TextConfig{},
			render.Text("Last card action: "),
			interactive.BindText(html.Strong(html.TextConfig{}, render.Text("None yet")), "guide-card-action"),
		),
	)
}

func exampleCardLinkPatterns() render.HTML {
	return ui.Grid(ui.GridConfig{Min: "16rem", Gap: ui.GapMD},
		ui.Card(ui.CardConfig{
			Heading:     "Whole-card link (Href)",
			Description: "Use Href when the entire card has one destination and no nested controls.",
			Href:        "/docs/layouts",
			Variant:     ui.CardOutlined,
		}),
		ui.Card(ui.CardConfig{
			Heading:     "Stretched heading (HeadingHref)",
			HeadingHref: "/docs/ui-getting-started",
			Description: "HeadingHref makes the card clickable while footer links stay independently focusable.",
			Action:      ui.StatusBadge(ui.StatusBadgeConfig{Label: "Guide", Variant: ui.StatusInfo}),
			Article:     true,
			Variant:     ui.CardOutlined,
			Footer: ui.Cluster(ui.ClusterConfig{Gap: ui.GapMD},
				ui.Link(ui.LinkConfig{Href: "/docs/theming", Text: "Theming"}),
				ui.Link(ui.LinkConfig{Href: "/components/box", Text: "Compare Box"}),
			),
		}),
	)
}

func exampleCardVariants() render.HTML {
	return ui.Grid(ui.GridConfig{Min: "14rem", Gap: ui.GapMD},
		ui.Card(ui.CardConfig{
			Heading:     "CardElevated",
			Description: "Default surface, shadow, and radius.",
			Variant:     ui.CardElevated,
		}),
		ui.Card(ui.CardConfig{
			Heading:     "CardOutlined",
			Description: "Hairline border in place of a shadow.",
			Variant:     ui.CardOutlined,
		}),
		ui.Card(ui.CardConfig{
			Heading:     "CardFlat",
			Description: "Quiet surface with neither border nor shadow.",
			Variant:     ui.CardFlat,
		}),
		ui.Card(ui.CardConfig{
			Heading:     "CardRow →",
			Description: "Dense linked record treatment.",
			Href:        "/docs/reactivity",
			Variant:     ui.CardRow,
		}),
	)
}

func examplePageHeaderScreen() render.HTML {
	return ui.Resizable(ui.ResizableConfig{
		Min:      300,
		ShowSize: true,
		Presets:  guideResizablePresets(),
	},
		ui.Stack(ui.StackConfig{Gap: ui.GapMD},
			ui.Breadcrumbs(ui.BreadcrumbsConfig{
				Items: []ui.Crumb{
					{Text: "Acme Corp", Href: "/components/pageheader"},
					{Text: "Billing", Href: "/components/pageheader"},
					{Text: "Invoices", Current: true},
				},
			}),
			ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Surface: true, Outlined: true},
				ui.PageHeader(ui.PageHeaderConfig{
					Eyebrow:      "Billing · Q4 2026",
					Title:        "Invoices",
					Badge:        ui.StatusBadge(ui.StatusBadgeConfig{Label: "3 overdue", Variant: ui.StatusWarning, Dot: true}),
					Subtitle:     "Monthly statements and payment receipts for Acme Corp.",
					HeadingLevel: 2,
					Compact:      true,
					Actions: ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM},
						interactive.SetLocal(ui.Button(ui.ButtonConfig{Label: "Export CSV", Variant: ui.ButtonSecondary}), "guide-ph-action", "Exported 24 invoices"),
						interactive.SetLocal(ui.Button(ui.ButtonConfig{Label: "New invoice", Variant: ui.ButtonPrimary}), "guide-ph-action", "Opened new invoice draft"),
					),
				}),
			),
			ui.Grid(ui.GridConfig{Min: "11rem", Gap: ui.GapSM},
				ui.StatCard(ui.StatCardConfig{Label: "Collected", Value: "$48,200", Trend: "+12%", Direction: ui.TrendUp}),
				ui.StatCard(ui.StatCardConfig{Label: "Outstanding", Value: "$6,450"}),
				ui.StatCard(ui.StatCardConfig{Label: "Paid this month", Value: "24"}),
			),
			html.Paragraph(html.TextConfig{},
				render.Text("Action feedback: "),
				interactive.BindText(html.Strong(html.TextConfig{}, render.Text("Click Export CSV or New invoice above")), "guide-ph-action"),
			),
		),
	)
}

func examplePageHeaderCompact() render.HTML {
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Outlined: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapSM},
			ui.PageHeader(ui.PageHeaderConfig{
				Eyebrow:      "Workspaces · EU-West",
				Title:        "Database backup policy",
				Subtitle:     "Applies to every production cluster.",
				Badge:        ui.StatusBadge(ui.StatusBadgeConfig{Label: "Active", Variant: ui.StatusSuccess, Dot: true}),
				HeadingLevel: 3,
				Compact:      true,
				Actions: ui.Button(ui.ButtonConfig{
					Label:   "Edit",
					Variant: ui.ButtonSecondary,
					Size:    ui.ButtonSizeSmall,
				}),
			}),
			ui.DetailList(ui.DetailListConfig{
				Items: []ui.DetailItem{
					{Label: "Retention", Value: render.Text("30 days point-in-time")},
					{Label: "Last snapshot", Value: render.Text("12 minutes ago")},
				},
			}),
		),
	)
}

func exampleListDetailSelected(ctx context.Context) render.HTML {
	type topic struct {
		Slug, Title, Summary, DocHref, Detail string
	}
	topics := []topic{
		{"layouts", "Screens and layouts", "Shared shells and kept navigation layers.", "/docs/layouts", "Kept group layout layers preserve this list's scroll offset while Detail swaps on navigation."},
		{"reactivity", "Reactivity model", "Signals, RPC, polling, and SSE push.", "/docs/reactivity", "Server state stays in the database or query string; in-page updates hydrate islands without a full reload."},
		{"panehost", "Pane host", "Openable side panes and mobile drawers.", "/docs/pane-host", "Desktop opens secondary and tertiary panes side by side while phones promote active panes to overlay drawers."},
	}
	selected := topics[0]
	want := guideQuery(ctx).Get("guide-topic")
	for _, t := range topics {
		if t.Slug == want {
			selected = t
			break
		}
	}
	cards := make([]render.HTML, len(topics))
	for i, t := range topics {
		var extra html.Attrs
		if t.Slug == selected.Slug {
			extra = html.Attrs{"aria-current": "page"}
		}
		cards[i] = ui.Card(ui.CardConfig{
			Heading:     t.Title,
			Description: t.Summary,
			Href:        "/components/listdetail?guide-topic=" + t.Slug,
			Variant:     ui.CardRow,
			ExtraAttrs:  extra,
		})
	}
	return ui.ListDetail(ui.ListDetailConfig{
		ListLabel:        "Guide layout topics",
		MobileSinglePane: true,
		BackHref:         "/components/listdetail",
		BackLabel:        "All topics",
		List:             ui.Stack(ui.StackConfig{Gap: ui.GapSM}, cards...),
		Detail: ui.Card(ui.CardConfig{
			Heading:     selected.Title,
			Description: selected.Detail,
			Variant:     ui.CardOutlined,
			ExtraAttrs:  html.Attrs{"data-guide-ld-detail": selected.Slug},
			Footer:      ui.Link(ui.LinkConfig{Href: selected.DocHref, Text: "Open full guide"}),
		}, html.Paragraph(html.TextConfig{}, render.Text("Narrow the container below 38rem to see Detail take the full width with the BackHref link above it."))),
	})
}

func exampleListDetailPlaceholder(ctx context.Context) render.HTML {
	type topic struct {
		Slug, Title, Summary, DocHref string
	}
	topics := []topic{
		{"theming", "Theming", "Design tokens, color schemes, and scoped theme overrides.", "/docs/theming"},
		{"accessibility", "Accessibility", "Keyboard navigation, focus management, and semantic landmarks.", "/docs/accessibility"},
	}
	want := guideQuery(ctx).Get("guide-ph")
	var selected *topic
	cards := make([]render.HTML, len(topics))
	for i := range topics {
		t := topics[i]
		var extra html.Attrs
		if t.Slug == want {
			selected = &topics[i]
			extra = html.Attrs{"aria-current": "page"}
		}
		cards[i] = ui.Card(ui.CardConfig{
			Heading:    t.Title,
			Href:       "/components/listdetail?guide-ph=" + t.Slug + "#placeholder",
			Variant:    ui.CardRow,
			ExtraAttrs: extra,
		})
	}
	detail := ui.ListDetailPlaceholder(
		ui.EmptyState(ui.EmptyStateConfig{
			Title:       "Select a topic",
			Description: "On phones, MobileSinglePane hides this placeholder and shows the list first.",
			Compact:     true,
		}),
	)
	if selected != nil {
		detail = ui.Card(ui.CardConfig{
			Heading:     selected.Title,
			Description: selected.Summary,
			Variant:     ui.CardOutlined,
			ExtraAttrs:  html.Attrs{"data-guide-ld-ph-detail": selected.Slug},
			Footer: ui.Cluster(ui.ClusterConfig{Gap: ui.GapMD},
				ui.Link(ui.LinkConfig{Href: "/components/listdetail#placeholder", Text: "Clear selection"}),
				ui.Link(ui.LinkConfig{Href: selected.DocHref, Text: "Open full guide"}),
			),
		})
	}
	return ui.ListDetail(ui.ListDetailConfig{
		ListLabel:        "Guide release topics",
		MobileSinglePane: true,
		BackHref:         "/components/listdetail#placeholder",
		BackLabel:        "All topics",
		List:             ui.Stack(ui.StackConfig{Gap: ui.GapSM}, cards...),
		Detail:           detail,
	})
}

func exampleWorkbenchInspector() render.HTML {
	rail := ui.Stack(ui.StackConfig{Gap: ui.GapSM},
		ui.Sticky(ui.StickyConfig{Edge: ui.StickyTop},
			ui.Box(ui.BoxConfig{Pad: ui.BoxPadSM, Surface: true, Outlined: true},
				html.Strong(html.TextConfig{}, render.Text("Inspector controls (scroll)")),
			),
		),
		ui.Muted(render.Text("Preset scenario")),
		ui.Cluster(ui.ClusterConfig{Gap: ui.GapXS},
			interactive.SetLocal(ui.Button(ui.ButtonConfig{Label: "Deploy", Variant: ui.ButtonSecondary, Size: ui.ButtonSizeSmall}), "guide-wb-title", "Production deploy"),
			interactive.SetLocal(ui.Button(ui.ButtonConfig{Label: "Billing", Variant: ui.ButtonSecondary, Size: ui.ButtonSizeSmall}), "guide-wb-title", "Monthly invoicing"),
			interactive.SetLocal(ui.Button(ui.ButtonConfig{Label: "Backups", Variant: ui.ButtonSecondary, Size: ui.ButtonSizeSmall}), "guide-wb-title", "Snapshot restore"),
		),
		ui.Muted(render.Text("Status pill")),
		ui.Cluster(ui.ClusterConfig{Gap: ui.GapXS},
			interactive.SetLocal(ui.Button(ui.ButtonConfig{Label: "Healthy", Variant: ui.ButtonSecondary, Size: ui.ButtonSizeSmall}), "guide-wb-status", "Healthy · 99.98%"),
			interactive.SetLocal(ui.Button(ui.ButtonConfig{Label: "Degraded", Variant: ui.ButtonSecondary, Size: ui.ButtonSizeSmall}), "guide-wb-status", "Degraded · elevated p95"),
		),
		ui.Muted(render.Text("Primary CTA")),
		ui.Cluster(ui.ClusterConfig{Gap: ui.GapXS},
			interactive.SetLocal(ui.Button(ui.ButtonConfig{Label: "Run check", Variant: ui.ButtonSecondary, Size: ui.ButtonSizeSmall}), "guide-wb-cta", "Run readiness check"),
			interactive.SetLocal(ui.Button(ui.ButtonConfig{Label: "Rollback", Variant: ui.ButtonSecondary, Size: ui.ButtonSizeSmall}), "guide-wb-cta", "Rollback release"),
		),
		ui.Divider(ui.DividerConfig{Label: "Theme tokens"}),
		ui.Box(ui.BoxConfig{Pad: ui.BoxPadSM, Outlined: true}, render.Text("color.primary · #18181B")),
		ui.Box(ui.BoxConfig{Pad: ui.BoxPadSM, Outlined: true}, render.Text("color.surface · #FFFFFF")),
		ui.Box(ui.BoxConfig{Pad: ui.BoxPadSM, Outlined: true}, render.Text("spacing.md · 8px")),
		ui.Box(ui.BoxConfig{Pad: ui.BoxPadSM, Outlined: true}, render.Text("spacing.lg · 16px")),
		ui.Box(ui.BoxConfig{Pad: ui.BoxPadSM, Outlined: true}, render.Text("radii.md · 8px")),
	)
	pane := ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG},
		ui.Stack(ui.StackConfig{Gap: ui.GapMD, TrimMargins: true},
			ui.Muted(render.Text("Pinned live preview canvas")),
			ui.Card(ui.CardConfig{
				HeadingContent: interactive.BindText(html.Span(html.TextConfig{}, render.Text("Production deploy")), "guide-wb-title"),
				Description:    "Click controls in the scrolling left rail to update this pinned preview.",
				Variant:        ui.CardOutlined,
				Footer: ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter},
					ui.StatusBadge(ui.StatusBadgeConfig{
						Label:   "Live",
						Variant: ui.StatusSuccess,
						Dot:     true,
					}),
					interactive.BindText(html.Span(html.TextConfig{}, render.Text("Healthy · 99.98%")), "guide-wb-status"),
					ui.Spacer(),
					ui.Button(ui.ButtonConfig{
						Label:   "Action",
						Variant: ui.ButtonPrimary,
						Size:    ui.ButtonSizeSmall,
					}),
				),
			},
				html.Paragraph(html.TextConfig{},
					render.Text("Next action: "),
					interactive.BindText(html.Strong(html.TextConfig{}, render.Text("Run readiness check")), "guide-wb-cta"),
				),
			),
		),
	)
	return ui.Box(ui.BoxConfig{Bounded: true, Outlined: true},
		ui.Workbench(ui.WorkbenchConfig{
			ID:        "guide-workbench",
			RailWidth: ui.WorkbenchRailNarrow,
			Rail:      rail,
			Pane:      pane,
		}),
	)
}

func examplePaneHostWorkspace() render.HTML {
	type releaseItem struct {
		Name    string
		Status  string
		Tone    ui.StatusVariant
		Meta    string
		Primary bool
	}
	releases := []releaseItem{
		{
			Name:    "v2.14.0 · Checkout API",
			Status:  "Healthy",
			Tone:    ui.StatusSuccess,
			Meta:    "us-east-1 · 4m ago · Maya Lin",
			Primary: true,
		},
		{
			Name:   "v2.13.9 · Billing webhooks",
			Status: "Canary 25%",
			Tone:   ui.StatusWarning,
			Meta:   "eu-west-1 · 18m ago · Devon Park",
		},
		{
			Name:   "v2.13.8 · Search indexer",
			Status: "Queued",
			Tone:   ui.StatusNeutral,
			Meta:   "ap-south-1 · 42m ago · Priya Nair",
		},
	}

	rows := make([]render.HTML, 0, len(releases))
	for _, rel := range releases {
		variant := ui.ButtonSecondary
		if rel.Primary {
			variant = ui.ButtonPrimary
		}
		inspectBtn := interactive.OpenPaneOnClick(
			interactive.SetLocal(
				ui.Button(ui.ButtonConfig{
					Label:   "Inspect",
					Variant: variant,
					Size:    ui.ButtonSizeSmall,
				}),
				"guide-ph-release",
				rel.Name,
			),
			"secondary",
		)
		rows = append(rows, ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Surface: true, Outlined: true},
			ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyBetween, Align: ui.AlignCenter, Gap: ui.GapSM},
				ui.Stack(ui.StackConfig{Gap: ui.GapXS, TrimMargins: true},
					ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter},
						html.Strong(html.TextConfig{}, render.Text(rel.Name)),
						ui.StatusBadge(ui.StatusBadgeConfig{
							Label:   rel.Status,
							Variant: rel.Tone,
							Dot:     true,
						}),
					),
					ui.Muted(render.Text(rel.Meta)),
				),
				inspectBtn,
			),
		))
	}

	primary := ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Outlined: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapMD, TrimMargins: true},
			ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyBetween, Align: ui.AlignCenter, Gap: ui.GapSM},
				ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter},
					html.Strong(html.TextConfig{}, render.Text("Releases")),
					ui.StatusBadge(ui.StatusBadgeConfig{Label: "3 active", Variant: ui.StatusNeutral}),
				),
				interactive.OpenPaneOnClick(ui.Button(ui.ButtonConfig{
					Label:   "Activity",
					Icon:    icons.Activity,
					Variant: ui.ButtonSecondary,
					Size:    ui.ButtonSizeSmall,
				}), "tertiary"),
			),
			ui.Stack(ui.StackConfig{Gap: ui.GapSM}, rows...),
		),
	)

	secondary := ui.Stack(ui.StackConfig{Gap: ui.GapMD, TrimMargins: true},
		ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyBetween, Align: ui.AlignCenter, Gap: ui.GapSM},
			ui.Stack(ui.StackConfig{Gap: ui.GapXS, TrimMargins: true},
				ui.Muted(render.Text("Release inspector")),
				interactive.BindText(
					html.Heading(html.HeadingConfig{Level: 3, ID: "guide-pane-inspector-heading"}, render.Text("v2.14.0 · Checkout API")),
					"guide-ph-release",
				),
			),
			interactive.ClosePaneOnClick(ui.Button(ui.ButtonConfig{
				Label:    "Close inspector",
				Icon:     icons.X,
				IconOnly: true,
				Variant:  ui.ButtonGhost,
				Size:     ui.ButtonSizeSmall,
			}), "secondary"),
		),
		ui.Divider(ui.DividerConfig{}),
		ui.DetailList(ui.DetailListConfig{
			Spread: true,
			Items: []ui.DetailItem{
				{Label: "Status", Value: ui.StatusBadge(ui.StatusBadgeConfig{Label: "Healthy", Variant: ui.StatusSuccess, Dot: true})},
				{Label: "Region", Value: render.Text("us-east-1")},
				{Label: "Commit", Value: html.Code(html.TextConfig{}, render.Text("a4f9c21"))},
				{Label: "Latency p99", Value: render.Text("42 ms")},
				{Label: "Error rate", Value: render.Text("0.01%")},
			},
		}),
		ui.Box(ui.BoxConfig{Pad: ui.BoxPadSM, Outlined: true},
			ui.Muted(render.Text("All 6 smoke checks passed. Ready to promote to 100% traffic.")),
		),
		ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyBetween, Align: ui.AlignCenter, Gap: ui.GapSM},
			interactive.SwapPaneOnClick(ui.Button(ui.ButtonConfig{
				Label:   "Activity",
				Icon:    icons.Clock,
				Variant: ui.ButtonSecondary,
				Size:    ui.ButtonSizeSmall,
			}), "tertiary"),
			interactive.ClosePaneOnClick(ui.Button(ui.ButtonConfig{
				Label:   "Done",
				Variant: ui.ButtonPrimary,
				Size:    ui.ButtonSizeSmall,
			}), "secondary"),
		),
	)

	tertiary := ui.Stack(ui.StackConfig{Gap: ui.GapMD, TrimMargins: true},
		ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyBetween, Align: ui.AlignCenter, Gap: ui.GapSM},
			html.Heading(html.HeadingConfig{Level: 3, ID: "guide-pane-activity-heading"}, render.Text("Activity")),
			ui.Cluster(ui.ClusterConfig{Gap: ui.GapXS, Align: ui.AlignCenter},
				interactive.SwapPaneOnClick(ui.Button(ui.ButtonConfig{
					Label:   "Inspector",
					Variant: ui.ButtonGhost,
					Size:    ui.ButtonSizeSmall,
				}), "secondary"),
				interactive.ClosePaneOnClick(ui.Button(ui.ButtonConfig{
					Label:    "Close activity",
					Icon:     icons.X,
					IconOnly: true,
					Variant:  ui.ButtonGhost,
					Size:     ui.ButtonSizeSmall,
				}), ""),
			),
		),
		ui.Divider(ui.DividerConfig{}),
		ui.Timeline(ui.TimelineConfig{
			Events: []ui.TimelineEvent{
				{
					Title:   "Maya Lin promoted v2.14.0",
					Meta:    "us-east-1",
					When:    "4m ago",
					Variant: ui.TimelineSuccess,
				},
				{
					Title:   "Smoke suite passed (6/6)",
					Meta:    "Checkout API",
					When:    "6m ago",
					Variant: ui.TimelineInfo,
				},
				{
					Title:   "Devon Park paused v2.13.9",
					Meta:    "Canary 25% · eu-west-1",
					When:    "18m ago",
					Variant: ui.TimelineWarn,
				},
				{
					Title: "Priya Nair queued v2.13.8",
					Meta:  "ap-south-1",
					When:  "42m ago",
				},
			},
		}),
	)

	return ui.PaneHost(ui.PaneHostConfig{
		ID:             "guide-pane-host",
		Primary:        primary,
		Secondary:      secondary,
		Tertiary:       tertiary,
		SecondaryLabel: "Release inspector",
		TertiaryLabel:  "Activity",
	})
}

func exampleFullscreenInline() render.HTML {
	return ui.Fullscreen(ui.FullscreenConfig{
		ID:     "guide-fullscreen-inline",
		Title:  "Live deployment studio",
		Padded: true,
	},
		ui.Stack(ui.StackConfig{Gap: ui.GapMD},
			ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter},
				html.Strong(html.TextConfig{}, render.Text("Active environment:")),
				interactive.BindText(ui.StatusBadge(ui.StatusBadgeConfig{Label: "Staging", Variant: ui.StatusInfo}), "guide-fs-env"),
				ui.Spacer(),
				interactive.SetLocal(ui.Button(ui.ButtonConfig{Label: "Staging", Variant: ui.ButtonSecondary, Size: ui.ButtonSizeSmall}), "guide-fs-env", "Staging"),
				interactive.SetLocal(ui.Button(ui.ButtonConfig{Label: "Production", Variant: ui.ButtonPrimary, Size: ui.ButtonSizeSmall}), "guide-fs-env", "Production"),
			),
			ui.Grid(ui.GridConfig{Min: "12rem", Gap: ui.GapSM},
				ui.StatCard(ui.StatCardConfig{Label: "Requests / min", Value: "14,820", Trend: "+8%", Direction: ui.TrendUp}),
				ui.StatCard(ui.StatCardConfig{Label: "Error rate", Value: "0.02%"}),
				ui.StatCard(ui.StatCardConfig{Label: "p95 latency", Value: "24 ms"}),
			),
		),
	)
}

func exampleFullscreenTriggerOnly() render.HTML {
	return ui.Fullscreen(ui.FullscreenConfig{
		ID:           "guide-fullscreen-launcher",
		Title:        "Full-screen studio shell",
		TriggerLabel: "Launch full-screen studio",
		TriggerOnly:  true,
	},
		ui.Workbench(ui.WorkbenchConfig{
			RailWidth: ui.WorkbenchRailNarrow,
			Rail: ui.Stack(ui.StackConfig{Gap: ui.GapSM},
				html.Strong(html.TextConfig{}, render.Text("Studio tools")),
				ui.Box(ui.BoxConfig{Pad: ui.BoxPadSM, Outlined: true}, render.Text("Layout grid")),
				ui.Box(ui.BoxConfig{Pad: ui.BoxPadSM, Outlined: true}, render.Text("Color tokens")),
				ui.Box(ui.BoxConfig{Pad: ui.BoxPadSM, Outlined: true}, render.Text("Typography scale")),
			),
			Pane: ui.Box(ui.BoxConfig{Pad: ui.BoxPadXL},
				ui.Stack(ui.StackConfig{Gap: ui.GapMD},
					ui.PageHeader(ui.PageHeaderConfig{
						Eyebrow:      "Fullscreen shell",
						Title:        "Edge-to-edge workspace",
						Subtitle:     "TriggerOnly keeps the inline page compact until you launch the full-viewport overlay.",
						HeadingLevel: 2,
						Compact:      true,
					}),
					ui.Grid(ui.GridConfig{Min: "14rem", Gap: ui.GapMD},
						ui.Card(ui.CardConfig{Heading: "Canvas A", Description: "Fills the full viewport width.", Variant: ui.CardOutlined}),
						ui.Card(ui.CardConfig{Heading: "Canvas B", Description: "Press Escape or Exit fullscreen to return.", Variant: ui.CardOutlined}),
					),
				),
			),
		}),
	)
}

func exampleCodeBlockFramed() render.HTML {
	sample := "func healthHandler(w http.ResponseWriter, r *http.Request) {\n" +
		"\tw.Header().Set(\"Content-Type\", \"application/json\")\n" +
		"\tw.WriteHeader(http.StatusOK)\n" +
		"\t_, _ = w.Write([]byte(`{\"ok\":true}`))\n" +
		"}"
	return ui.CodeBlock(ui.CodeBlockConfig{
		ID:             "guide-codeblock-framed",
		Filename:       "health.go",
		Language:       "go",
		Lines:          ui.HighlightLines(sample, "go"),
		ShowCopy:       true,
		LineNumbers:    true,
		HighlightLines: []ui.LineRange{{From: 2, To: 3}},
	})
}

func exampleCodeBlockDiff() render.HTML {
	return ui.CodeBlock(ui.CodeBlockConfig{
		ID:       "guide-codeblock-diff",
		Filename: "server.env",
		Diff:     true,
		Wrap:     true,
		ShowCopy: true,
		Code:     "PORT=8080\n-LOG_LEVEL=debug\n+LOG_LEVEL=info\n+READ_TIMEOUT=5s\n",
	})
}

func exampleCodeTabsMulti() render.HTML {
	return ui.CodeTabs(ui.CodeTabsConfig{
		Name:        "guide-codetabs-sdk",
		Label:       "Fetch user examples",
		LineNumbers: true,
	},
		ui.CodeSample{
			Label:    "Go",
			Language: "go",
			Filename: "client.go",
			Code:     "user, err := api.GetUser(ctx, \"usr_01J7\")\nif err != nil {\n\treturn err\n}",
		},
		ui.CodeSample{
			Label:    "SQL",
			Language: "sql",
			Filename: "users.sql",
			Code:     "SELECT id, email, role\nFROM users\nWHERE id = $1;",
		},
		ui.CodeSample{
			Label:    "Shell",
			Language: "shell",
			Filename: "fetch.sh",
			Code:     "curl -H \"Authorization: Bearer $TOKEN\" \\\n  \"$BASE_URL/api/users/usr_01J7\"",
		},
	)
}

func exampleDiffViewerUnified() render.HTML {
	patch := "--- a/server.go\n" +
		"+++ b/server.go\n" +
		"@@ -12,4 +12,5 @@\n" +
		" mux := http.NewServeMux()\n" +
		"-mux.HandleFunc(\"/health\", healthOld)\n" +
		"+mux.HandleFunc(\"GET /health\", healthCheck)\n" +
		"+mux.HandleFunc(\"GET /ready\", readyCheck)\n" +
		" return mux\n"
	return ui.DiffViewer(ui.DiffViewerConfig{
		ID:    "guide-diff-unified",
		Patch: patch,
	})
}

func exampleDiffViewerSplit() render.HTML {
	patch := "--- a/server.go\n" +
		"+++ b/server.go\n" +
		"@@ -12,4 +12,5 @@\n" +
		" mux := http.NewServeMux()\n" +
		"-mux.HandleFunc(\"/health\", healthOld)\n" +
		"+mux.HandleFunc(\"GET /health\", healthCheck)\n" +
		"+mux.HandleFunc(\"GET /ready\", readyCheck)\n" +
		" return mux\n"
	return ui.DiffViewer(ui.DiffViewerConfig{
		ID:         "guide-diff-split",
		Mode:       ui.DiffSplit,
		LeftLabel:  "Before",
		RightLabel: "After",
		Patch:      patch,
	})
}

func exampleJSONViewerNested() render.HTML {
	payload := map[string]any{
		"service": "billing-api",
		"healthy": true,
		"limits": map[string]any{
			"burst":     40,
			"perMinute": 600,
			"retry": map[string]any{
				"attempts": 3,
				"backoff":  "exponential",
			},
		},
		"regions": []string{"us-east-1", "eu-west-1"},
	}
	return ui.JSONViewer(ui.JSONViewerConfig{
		ID:        "guide-json-nested",
		Value:     payload,
		OpenDepth: 1,
	})
}

func exampleJSONViewerEllipsis() render.HTML {
	payload := map[string]any{
		"webhook": "https://hooks.example.com/v1/workspaces/ws_01J7K8M9N0P1Q2R3/events/invoice-paid",
		"status":  "delivered",
	}
	return ui.JSONViewer(ui.JSONViewerConfig{
		ID:               "guide-json-ellipsis",
		Value:            payload,
		OpenDepth:        -1,
		EllipsizeStrings: true,
	})
}

func exampleMarkdownProse() render.HTML {
	source := "## Markdown preview checklist\n\n" +
		"Read the [layout guide](/docs/layouts) before shipping:\n\n" +
		"- Keep one `<h1>` per page\n" +
		"- Set `Measure: true` for long-form prose\n" +
		"- Use fenced blocks for highlighted code\n\n" +
		"```go title=\"check.go\"\n" +
		"fmt.Println(\"ready\")\n" +
		"```"
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		ui.CodeBlock(ui.CodeBlockConfig{
			ID:       "guide-markdown-source",
			Filename: "notes.md",
			Language: "markdown",
			Code:     source,
			Wrap:     true,
			ShowCopy: true,
		}),
		ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Outlined: true},
			ui.Markdown(ui.MarkdownConfig{
				ID:      "guide-markdown-rendered",
				Source:  source,
				Measure: true,
			}),
		),
	)
}

func exampleMarkdownCompact() render.HTML {
	source := "### Compact markdown summary\n\n" +
		"Supports **bold**, *italic*, and links to [theming](/docs/theming).\n\n" +
		"1. Tighter vertical rhythm\n" +
		"2. Smaller heading scale for cards and side panes"
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Surface: true, Outlined: true},
		ui.Markdown(ui.MarkdownConfig{
			ID:      "guide-markdown-compact",
			Source:  source,
			Compact: true,
		}),
	)
}

func exampleTerminalBlockCopyable() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapSM},
		ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyBetween, Gap: ui.GapSM},
			ui.Muted(render.Text("Copy targets only the command text, omitting the prompt and output lines.")),
			ui.CopyButton(ui.CopyButtonConfig{
				ID:     "guide-terminal-copy",
				Target: "guide-terminal-cmd",
				Label:  "Copy command",
			}),
		),
		ui.TerminalBlock(ui.TerminalBlockConfig{
			ID:    "guide-terminal-output",
			Label: "$ verify ui package",
		},
			ui.TerminalOut("$ "),
			html.Span(html.TextConfig{ID: "guide-terminal-cmd"}, render.Text("go test ./framework/ui/...")),
			render.Text("\n"),
			ui.TerminalOut("running 48 layout tests...\n"),
			ui.TerminalOK("ok  github.com/DonaldMurillo/gofastr/framework/ui 0.42s"),
		),
	)
}

func exampleTerminalBlockError() render.HTML {
	return ui.TerminalBlock(ui.TerminalBlockConfig{
		ID:    "guide-terminal-error",
		Label: "$ go run ./cmd/primitives check",
	},
		ui.TerminalOut("checking changed files...\n"),
		ui.TerminalErr("✗ ui.styling/one-styling-surface: inline style attribute found"),
	)
}
