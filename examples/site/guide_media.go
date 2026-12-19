package main

import (
	"context"
	"strconv"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/gallery"
	fwimage "github.com/DonaldMurillo/gofastr/framework/image"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/icons"
)

var mediaGuides = map[string]componentGuide{
	"statcard": {
		Use:     "Highlight a single key metric with a label, formatted value, and optional trend comparison. For two to six headline numbers in one shared hairline frame, use StatStrip; for dense key-value readings without card chrome, use MetricBand.",
		Notes:   "Label and Value are required and panic when empty. Direction defaults to TrendFlat and colors Trend with TrendUp, TrendDown, or TrendFlat tokens; omit Trend when there is no comparison period. Set Href to link the label, Icon for a registered icon (with Tile for a tinted badge), Action for a header control outside the link, and Plain when embedding inside StatStrip.",
		Symbols: []string{"StatCard", "StatCardConfig", "TrendDirection"},
		Related: []string{"statstrip", "metricband", "sparkline", "animatedcounter"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Increase, decrease, and baseline figure",
				Description: "Pair TrendUp and TrendDown with explicit period text, and omit Trend when a figure has no comparison.",
				Demo:        exampleStatCardTrends,
				Source:      []string{"exampleStatCardTrends"},
			},
			{
				ID:          "linked",
				Title:       "Linked card with icon tile and action",
				Description: "Link the label with Href while keeping a Tile icon and an independent header Action outside the anchor.",
				Demo:        exampleStatCardLinkedAction,
				Source:      []string{"exampleStatCardLinkedAction"},
			},
		},
	},
	"statstrip": {
		Use:     "Group one to six headline numbers in one hairline-divided frame across the top of a dashboard. Use standalone StatCards when each metric needs its own card boundary, or MetricBand for a flat description-list band.",
		Notes:   "Requires 1 to 6 Cells (fewer or more panics). Uses a CSS container query (<= 45rem) to fold multi-cell strips into two columns with an odd final cell spanning the full row. Pass Plain: true on child StatCards to avoid doubled borders, and set Label to name the role=\"group\" container.",
		Symbols: []string{"StatStrip", "StatStripConfig"},
		Related: []string{"statcard", "metricband", "grid"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Four-figure strip",
				Description: "Four plain StatCards share one frame and wrap into two columns at narrow widths.",
				Demo:        exampleStatStripFour,
				Source:      []string{"exampleStatStripFour"},
			},
			{
				ID:          "single",
				Title:       "Single-figure strip",
				Description: "A single-cell strip renders one full-width reading in the same frame grammar.",
				Demo:        exampleStatStripSingle,
				Source:      []string{"exampleStatStripSingle"},
			},
		},
	},
	"metricband": {
		Use:     "Render one to six compact, related measurements as a flat <dl> band with top and bottom hairlines, such as inside RecordSummary. Use StatStrip when figures need card weight, trend pills, icons, or actions.",
		Notes:   "Requires 1 to 6 Items and each item requires Label and Value (empty panics). Emits semantic <dl>/<dt>/<dd> markup with tabular numerals and optional Hint text; below 720px multi-item bands wrap to two columns with an odd last item spanning the full row.",
		Symbols: []string{"MetricBand", "MetricBandConfig", "MetricBandItem"},
		Related: []string{"statstrip", "statcard", "recordsummary", "detaillist"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Same measurements in MetricBand and StatStrip",
				Description: "Contrast a flat description-list band against framed StatStrip cells carrying the same three readings.",
				Demo:        exampleMetricBandVsStatStrip,
				Source:      []string{"exampleMetricBandVsStatStrip"},
			},
		},
	},
	"animatedcounter": {
		Use:     "Emphasize a headline number that eases up to its final value on first appearance while still delivering the settled figure in SSR HTML. Use StatCard or plain text for dense tables and frequently changing values.",
		Notes:   "To is rendered immediately in server HTML so no-script visitors and prefers-reduced-motion: reduce see the settled value without motion. From defaults to 0 and DurationMs defaults to 1200; Prefix and Suffix stay static outside the animated digits. Pass Ctx for locale-formatted numerals. The internal signal name derives from To, so distinct live counters on one page should use distinct values or Counter with an explicit signal.",
		Symbols: []string{"AnimatedCounter", "AnimatedCounterConfig"},
		Related: []string{"counter", "statcard", "signal-animate"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Formatted counters with starting offset",
				Description: "Start near the target with From, tune DurationMs, and add static Prefix or Suffix text.",
				Demo:        exampleAnimatedCounterFormatted,
				Source:      []string{"exampleAnimatedCounterFormatted"},
			},
			{
				ID:          "settled",
				Title:       "Settled value without motion",
				Description: "Matching From and To (or enabling prefers-reduced-motion) keeps the server-rendered value still on load.",
				Demo:        exampleAnimatedCounterSettled,
				Source:      []string{"exampleAnimatedCounterSettled"},
			},
		},
	},
	"gauge": {
		Use:     "Show a single bounded reading against a known range, such as saturation or latency budget, as an ARIA meter semicircle. Use Progress for task completion or StatCard when there is no fixed ceiling.",
		Notes:   "Label is required (empty panics). Min and Max default to 0–100 when both are zero and must be finite with Min < Max. Bands choose the tone whose highest From <= Value (default GaugePrimary); include threshold status in ValueText so color and aria-valuetext convey the same state. Non-finite Value (NaN/Inf) renders the chart empty state; Size defaults to 160px.",
		Symbols: []string{"Gauge", "GaugeConfig", "GaugeBand", "GaugeTone"},
		Related: []string{"progress", "statcard", "sparkline"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Thresholds mapped to text and tone",
				Description: "State the threshold level in ValueText alongside GaugeSuccess, GaugeWarning, and GaugeDanger bands.",
				Demo:        exampleGaugeThresholds,
				Source:      []string{"exampleGaugeThresholds"},
			},
			{
				ID:          "custom-range",
				Title:       "Custom numeric bounds",
				Description: "Set Min and Max for non-percentage readings such as millisecond latency budgets.",
				Demo:        exampleGaugeCustomRange,
				Source:      []string{"exampleGaugeCustomRange"},
			},
		},
	},
	"barchart": {
		Use:     "Compare discrete categories on a zero-based vertical scale. Use LineChart for continuous trends over time or Waterfall for sequential timed spans.",
		Notes:   "Set LabelledBy to a visible heading ID so the SVG gets role=\"img\" and an accessible name; without it the SVG is aria-hidden. Defaults to 320x200 with values above bars unless HideValues is true. ShowAxis draws gridlines, ShowLabels wraps category labels up to two lines, Max pins the scale ceiling, FitHeight sizes height to a 96px tallest bar, and empty Bars render the built-in empty state. Negative Bar.Value panics.",
		Symbols: []string{"BarChart", "BarChartConfig", "BarChartBar"},
		Related: []string{"linechart", "piechart", "waterfall", "sparkline"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Small dataset including zero",
				Description: "Keep a zero-value category visible on the axis, fix the top scale with Max, and size vertically with FitHeight.",
				Demo:        exampleBarChartZero,
				Source:      []string{"exampleBarChartZero"},
			},
			{
				ID:          "empty",
				Title:       "Empty dataset fallback",
				Description: "An empty Bars slice renders the standard chart empty placeholder without panicking.",
				Demo:        exampleBarChartEmpty,
				Source:      []string{"exampleBarChartEmpty"},
			},
		},
	},
	"linechart": {
		Use:     "Plot one or more continuous series over shared x positions. Use Sparkline for compact inline trends without axes, or ScatterChart when both axes are numeric measurements.",
		Notes:   "Every LineSeries requires Name (empty panics) and at least two finite Values; fewer than two renders the empty placeholder. Set Area: true per series to fill under the line, Labels for x-axis ticks, ShowLegend to display series names below the plot, and LabelledBy for role=\"img\". Defaults to 360x200 and cycles palette tokens (primary, info, success, warning, danger) when Color is omitted.",
		Symbols: []string{"LineChart", "LineChartConfig", "LineSeries"},
		Related: []string{"sparkline", "barchart", "scatterchart"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Line vs area on the same series",
				Description: "Render identical multi-series data with Area off and Area on, paired with x-axis Labels and ShowLegend.",
				Demo:        exampleLineChartLineVsArea,
				Source:      []string{"exampleLineChartLineVsArea"},
			},
		},
	},
	"piechart": {
		Use:     "Show part-to-whole shares for two to five categories. Pair the graphic with a readable breakdown such as DetailList because SVG <title> tooltips are not visible at rest; prefer BarChart when precise bar comparisons matter.",
		Notes:   "Size defaults to 160px. Set InnerRadius (0 to 0.95) for a donut hole with optional CenterLabel and CenterSubtext. Zero-value slices are skipped, negative values panic, and empty Slices or a zero total render the empty placeholder. Set LabelledBy to expose the SVG as role=\"img\".",
		Symbols: []string{"PieChart", "PieChartConfig", "PieSlice"},
		Related: []string{"barchart", "detaillist", "gauge"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Pie and donut with readable slice values",
				Description: "Compare solid pie and donut treatments on the same slices alongside a DetailList of exact values.",
				Demo:        examplePieChartComparison,
				Source:      []string{"examplePieChartComparison"},
			},
		},
	},
	"scatterchart": {
		Use:     "Plot paired numeric measurements to expose correlation, clusters, or outliers across series. Use LineChart for ordered time-series sequences.",
		Notes:   "Both numeric axes are always drawn and auto-ticked. Every ScatterSeries requires Name (empty panics) and prefixes each point's <title>; set Point.Label so every datum is named in text as well as color. Set XLabel, YLabel, ShowLegend, and LabelledBy. Defaults to 360x220; NaN/Inf points are skipped, and no finite points render the empty placeholder.",
		Symbols: []string{"ScatterChart", "ScatterChartConfig", "ScatterSeries", "ScatterPoint"},
		Related: []string{"linechart", "heatmap", "barchart"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Labeled axes and non-color series identification",
				Description: "Label both axes, enable ShowLegend, name individual points, and pair a text summary of each series.",
				Demo:        exampleScatterChartLabeled,
				Source:      []string{"exampleScatterChartLabeled"},
			},
		},
	},
	"heatmap": {
		Use:     "Show intensity across two categorical dimensions, such as region by time window. Use BarChart or DataTable when readers need every exact number visible at once.",
		Notes:   "len(Values) must match len(Rows) and every row must match len(Cols) (mismatch panics). Supply Format for cell <title> units, ShowLegend for the Less…More scale, Color for a palette token (primary, info, success, warning, danger), and LabelledBy for role=\"img\". Row labels past 17 runes truncate visually while keeping the full label in cell <title> tooltips; NaN/Inf cells draw blank. Width defaults to 360px.",
		Symbols: []string{"Heatmap", "HeatmapConfig"},
		Related: []string{"scatterchart", "barchart", "datatable"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Scale legend paired with readable cell values",
				Description: "Format cell tooltips with percentages, show the Less…More scale, and list key cell readings below.",
				Demo:        exampleHeatmapFormatted,
				Source:      []string{"exampleHeatmapFormatted"},
			},
		},
	},
	"sparkline": {
		Use:     "Place a compact inline trend directly beside a numeric summary or table cell. Use LineChart when axes, legends, or multiple series are required.",
		Notes:   "Defaults to 120x32, SparklineLine, and SparklinePrimary. Shape accepts SparklineLine or SparklineArea; Color accepts SparklinePrimary, SparklineSuccess, SparklineWarning, SparklineDanger, or SparklineInfo (unknown values panic). FullWidth stretches horizontally with non-scaling-stroke. Fewer than two finite values render an em-dash with a localized no-data aria-label. Omit LabelledBy when adjacent text already names the metric.",
		Symbols: []string{"Sparkline", "SparklineConfig", "SparklineShape", "SparklineColor"},
		Related: []string{"linechart", "statcard", "metricband"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Inline trends beside numeric summaries",
				Description: "Pair area, line, and single-point no-data sparklines with their corresponding numbers.",
				Demo:        exampleSparklineWithSummary,
				Source:      []string{"exampleSparklineWithSummary"},
			},
		},
	},
	"waterfall": {
		Use:     "Inspect the start offset, duration, nesting depth, and concurrent overlap of steps inside one request or job. Use Timeline for dated milestones without a shared time axis.",
		Notes:   "Label is required (renders as the visually hidden <table> caption) and every WaterfallStep requires Label (empty panics). Total defaults to the latest Start + Dur across steps; Depth indents nested rows from 0 to 6. Pair Tone (WaterfallNeutral, WaterfallWarning, WaterfallDanger) with Note so slow or failed spans read clearly without relying on color. Empty Steps render the chart empty state; DurationText formats timings per Ctx locale.",
		Symbols: []string{"Waterfall", "WaterfallConfig", "WaterfallStep", "WaterfallTone"},
		Related: []string{"timeline", "barchart", "progress"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Overlapping request spans with budget and notes",
				Description: "Show parallel sub-calls sharing the same Start offset, a fixed Total axis, and text Notes on slow or failed steps.",
				Demo:        exampleWaterfallOverlap,
				Source:      []string{"exampleWaterfallOverlap"},
			},
		},
	},
	"icon": {
		Wide:    true,
		Use:     "Render crisp 24x24 inline SVG icons from Feather and Lucide using typed constants in framework/ui/icons. Leave AriaLabel empty beside visible text; set AriaLabel when the icon stands alone and carries meaning.",
		Notes:   "Import framework/ui/icons for compile-checked names (for example icons.CheckCircle, icons.Bell). Size defaults to \"20\" (any CSS length) and stroke inherits currentColor. Without AriaLabel the icon emits aria-hidden=\"true\"; with AriaLabel it emits role=\"img\" and aria-label. Unknown names render empty markup; call ui.RegisterIcon to register custom trusted SVG bodies.",
		Symbols: []string{"Icon", "IconConfig", "IconRegistered", "RegisterIcon"},
		Related: []string{"button", "copybutton", "image"},
		Examples: []componentExample{
			{
				ID:          "catalog",
				Title:       "Searchable icon catalog",
				Description: "Filter the built-in Feather and Lucide catalog by keyword or category and click any icon tile to copy its name.",
				RenderCtx:   exampleIconCatalog,
				Source:      []string{"exampleIconCatalog"},
			},
			{
				ID:          "example",
				Title:       "Decorative vs accessible named icons",
				Description: "Omit AriaLabel when visible text already names the status; supply AriaLabel on standalone status icons across sizes.",
				Demo:        exampleIconNaming,
				Source:      []string{"exampleIconNaming"},
			},
		},
	},
	"image": {
		Use:     "Render known-dimension content images with CLS-preventing width and height attributes, lazy loading, and responsive srcset candidates. Use PipelineImage for multi-format <picture> variants, Thumbnail for square previews, or Avatar for people.",
		Notes:   "Src, Width > 0, Height > 0, and Alt are required (missing any panics unless Class includes fui-image--decorative for intentional alt=\"\"). Defaults to loading=\"lazy\", decoding=\"async\", ImageFitCover, and Sizes=\"100vw\". Set Eager or HighPriority (implies eager) for above-the-fold media, LowPriority for deferred slides, and Fit, Aspect, or Rounded for framing.",
		Symbols: []string{"OptimizedImage", "OptimizedImageConfig", "ImageSource", "ImageFit"},
		Related: []string{"pipelineimage", "thumbnail", "aspectratio", "gallery"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Responsive srcset with intrinsic dimensions",
				Description: "Provide Width, Height, Sources, and Sizes so the browser picks the closest local raster without layout shift.",
				Demo:        exampleImageResponsive,
				Source:      []string{"exampleImageResponsive"},
			},
			{
				ID:          "wide",
				Title:       "Wide artwork with eager loading",
				Description: "Reserve a 1200x200 aspect box with ImageFitContain and Eager loading for prominent artwork.",
				Demo:        exampleImageWide,
				Source:      []string{"exampleImageWide"},
			},
		},
	},
	"pipelineimage": {
		Use:     "Render multi-format <picture> images from framework/image with typed MIME <source> elements and an optional server-decoded BlurHash placeholder. Use OptimizedImage for a single-format asset with guaranteed dimensions.",
		Notes:   "Fallback and Alt are required (unless Class includes fui-image--decorative); zero Width or Height omits those attributes instead of panicking so legacy rows degrade safely. Sources group by MIME Type in order of first appearance; adapt framework/image.VariantHeader slices with ui.PipelineSourcesFromHeaders. Placeholder only accepts an inline raster data: URI produced by fwimage.BlurHashDataURL.",
		Symbols: []string{"PipelineImage", "PipelineImageConfig", "PipelineSource", "PipelineSourcesFromHeaders"},
		Related: []string{"image", "thumbnail", "gallery"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Source, BlurHash placeholder, and PipelineImage result",
				Description: "Compare the source asset, its server-decoded BlurHash placeholder, and PipelineImage combining typed Sources with the placeholder.",
				Demo:        examplePipelineImageComparison,
				Source:      []string{"examplePipelineImageComparison"},
			},
		},
	},
	"thumbnail": {
		Use:     "Display a compact square preview inside a table row, search hit, or record header. Use Avatar for people and OptimizedImage when preserving original image proportions.",
		Notes:   "Sizes are ThumbnailSM (2rem), ThumbnailMD (default, 4rem), and ThumbnailLG (8rem), cropped with object-fit: cover and lazy-loaded. When Src is empty or refused by urlsafe.ImageSource, Thumbnail returns empty render.HTML(\"\") so callers can render an explicit missing-image state instead of a broken <img>.",
		Symbols: []string{"Thumbnail", "ThumbnailConfig", "ThumbnailSize"},
		Related: []string{"image", "avatar", "recordsummary", "detaillist"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Record preview with missing-image state",
				Description: "Render Thumbnail when Src is present and fall back to a labeled Icon box when Thumbnail returns empty HTML.",
				Demo:        exampleThumbnailRecordFallback,
				Source:      []string{"exampleThumbnailRecordFallback"},
			},
		},
	},
	"avatar": {
		Use:     "Identify a person or workspace with a photo or derived initials and an optional presence dot. Use AvatarGroup for stacked rosters and Thumbnail for non-person media.",
		Notes:   "Name is required (empty panics) and provides the image alt text or visually hidden label behind initials. Sizes are AvatarSm (24px), AvatarMd (default, 40px), AvatarLg (48px), and AvatarXl (64px). Set Square: true for logos or workspaces, and Status (AvatarOnline, AvatarAway, AvatarBusy, AvatarOffline) with optional StatusLabel for presence.",
		Symbols: []string{"Avatar", "AvatarConfig", "AvatarSize", "AvatarStatus"},
		Related: []string{"avatargroup", "thumbnail", "statuspill"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Photo, initials fallback, square tile, and presence",
				Description: "Combine photo avatars, initials fallback, a Square workspace tile, and explicit presence dots across sizes.",
				Demo:        exampleAvatarVariants,
				Source:      []string{"exampleAvatarVariants"},
			},
		},
	},
	"avatargroup": {
		Use:     "Show an overlapping stack of collaborators or active viewers in compact chrome. Use Avatar directly for a single person.",
		Notes:   "Requires at least one AvatarConfig (empty panics). Max defaults to 5; extra entries collapse into a \"+N\" pill with role=\"img\" and a localized aria-label (\"N more\"). Set ShowNames to wrap each visible avatar in a Tooltip, and provide a nearby disclosure or list so readers can identify people beyond Max. Size cascades to children with unset Size.",
		Symbols: []string{"AvatarGroup", "AvatarGroupConfig"},
		Related: []string{"avatar", "tooltip", "collapsible"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Named tooltips and overflow disclosure",
				Description: "Cap visible avatars with Max, enable ShowNames tooltips, and list overflow members in a Collapsible.",
				Demo:        exampleAvatarGroupOverflow,
				Source:      []string{"exampleAvatarGroupOverflow"},
			},
		},
	},
	"gallery": {
		Use:     "Arrange a set of images as a responsive grid, horizontal scroll-snap strip, or CSS masonry layout, optionally opening each item in a paired Lightbox. Use Carousel for slide decks of arbitrary cards or OptimizedImage for one image.",
		Notes:   "Requires at least one GalleryItem, and every item requires Src and Alt (empty panics). Variant defaults to GalleryGrid (also GalleryStrip, GalleryMasonry); Columns caps tracks (1–12, default 3); CaptionMode supports GalleryCaptionBelow (default), GalleryCaptionOverlay, and GalleryCaptionOff. Set Lightbox to the Name of a mounted ui.Lightbox widget while keeping each anchor's full-image href for no-script navigation.",
		Symbols: []string{"Gallery", "GalleryConfig", "GalleryItem", "GalleryVariant", "GalleryCaptionMode"},
		Related: []string{"lightbox", "carousel", "image", "thumbnail"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Grid gallery wired to a Lightbox",
				Description: "Render local assets in a responsive grid where each item opens the named Lightbox and falls back to its direct URL without script.",
				Demo:        exampleGalleryLightbox,
				Source:      []string{"exampleGalleryLightbox"},
				Setup:       []string{"registerGuideLightbox"},
			},
			{
				ID:          "strip",
				Title:       "Scroll-snap strip with overlay captions",
				Description: "Switch to GalleryStrip and GalleryCaptionOverlay for horizontal media strips.",
				Demo:        exampleGalleryStripOverlay,
				Source:      []string{"exampleGalleryStripOverlay"},
			},
		},
	},
	"lightbox": {
		Use:     "Inspect full-resolution images in an accessible modal overlay with next/previous stepping, captions, download links, and zoomable panning. Pair with Gallery for thumbnail sets or open directly from a button or link trigger.",
		Notes:   "Mount once at app startup with widget.MountBuilder(r, ui.Lightbox(cfg)). Name is required (empty panics). Triggers pass data-cui-open=\"<Name>\", data-cui-deeplink=\"src=...&alt=...&caption=...&group=...\" (percent-encode spaces as %20), and data-fui-lightbox-group=\"<group>\" for group navigation. Keyboard and gestures: ArrowLeft/ArrowRight step through the group (RTL-aware, ignoring modified arrows), Enter on the focused scroll viewport toggles zoom, arrow keys or native touch/drag pan while zoomed, and Escape or backdrop click closes and returns focus to the trigger.",
		Symbols: []string{"Lightbox", "LightboxConfig"},
		Related: []string{"gallery", "modal", "image", "carousel"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Grouped thumbnails opening one viewer",
				Description: "Use Gallery with Lightbox set to mount a navigable group with Prev/Next arrows, captions, zoom, and download.",
				Demo:        exampleLightboxGroup,
				Source:      []string{"exampleLightboxGroup"},
				Setup:       []string{"registerGuideLightbox"},
			},
			{
				ID:          "single-trigger",
				Title:       "Standalone button trigger",
				Description: "Open a mounted Lightbox for a single asset from any ui.Button with data-cui-open and data-cui-deeplink.",
				Demo:        exampleLightboxSingleTrigger,
				Source:      []string{"exampleLightboxSingleTrigger"},
			},
		},
	},
	"carousel": {
		Use:     "Present a horizontal sequence of cards or media slides with native scroll-snap, labeled arrows, pagination dots, and optional auto-rotation. Use Gallery when readers should scan a multi-row grid at once.",
		Notes:   "Label and at least one CarouselSlide with non-empty Content are required (empty panics). VisiblePerView (1–8, default 1) narrows to at most 2 below 40rem and 1 below 26rem; below 26rem with dots enabled, arrows hide so touch swipe and dots keep full width. Without Loop, Previous at the start and Next at the end remain focusable with aria-disabled=\"true\". Focus the track to step with ArrowLeft/ArrowRight (RTL-aware). AutoRotateMs > 0 adds a pause/play button that pauses on hover, focus, hidden tabs, and prefers-reduced-motion: reduce. Without script, the track still scrolls natively and script-only controls hide.",
		Symbols: []string{"Carousel", "CarouselConfig", "CarouselSlide"},
		Related: []string{"gallery", "image", "card"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Bounded multi-slide media carousel",
				Description: "Show two slides per view with explicit slide labels, touch scroll-snap, and disabled first/last arrows when Loop is off.",
				Demo:        exampleCarouselBounded,
				Source:      []string{"exampleCarouselBounded"},
			},
			{
				ID:          "loop",
				Title:       "Looping carousel with auto-rotation pause control",
				Description: "Enable Loop for wrap-around stepping and AutoRotateMs to provide a reduced-motion-safe pause toggle.",
				Demo:        exampleCarouselLoop,
				Source:      []string{"exampleCarouselLoop"},
			},
		},
	},
}

func exampleStatCardTrends() render.HTML {
	return ui.Grid(ui.GridConfig{Min: "14rem", Gap: ui.GapMD},
		ui.StatCard(ui.StatCardConfig{
			ID:        "guide-statcard-mrr",
			Label:     "Monthly recurring revenue",
			Value:     "$48,210",
			Trend:     "+8.4% vs last month",
			Direction: ui.TrendUp,
		}),
		ui.StatCard(ui.StatCardConfig{
			ID:        "guide-statcard-refunds",
			Label:     "Refund rate",
			Value:     "1.2%",
			Trend:     "-0.6% vs last month",
			Direction: ui.TrendDown,
		}),
		ui.StatCard(ui.StatCardConfig{
			ID:    "guide-statcard-tickets",
			Label: "Open tickets",
			Value: "14",
		}),
	)
}

func exampleStatCardLinkedAction() render.HTML {
	return ui.StatCard(ui.StatCardConfig{
		ID:        "guide-statcard-deployments",
		Label:     "Deployments this week",
		Value:     "128",
		Trend:     "All checks passing",
		Direction: ui.TrendFlat,
		Href:      "#guide-statcard-deployments",
		Icon:      icons.Activity,
		Tile:      true,
		Action:    ui.StatusPill(ui.StatusPillConfig{Label: "Live", Tone: ui.StatusPillAccent, Dot: true}),
	})
}

func exampleStatStripFour() render.HTML {
	return ui.StatStrip(ui.StatStripConfig{
		ID:    "guide-statstrip-four",
		Label: "Quarter overview",
		Cells: []render.HTML{
			ui.StatCard(ui.StatCardConfig{Label: "Revenue", Value: "$142,800", Trend: "+11.2%", Direction: ui.TrendUp, Plain: true}),
			ui.StatCard(ui.StatCardConfig{Label: "Active workspaces", Value: "1,284", Trend: "+48", Direction: ui.TrendUp, Plain: true}),
			ui.StatCard(ui.StatCardConfig{Label: "Median response", Value: "94 ms", Trend: "Within SLA", Direction: ui.TrendFlat, Plain: true}),
			ui.StatCard(ui.StatCardConfig{Label: "Failed webhooks", Value: "3", Trend: "-5 vs yesterday", Direction: ui.TrendDown, Plain: true}),
		},
	})
}

func exampleStatStripSingle() render.HTML {
	return ui.StatStrip(ui.StatStripConfig{
		ID:    "guide-statstrip-single",
		Label: "Headline revenue",
		Cells: []render.HTML{
			ui.StatCard(ui.StatCardConfig{
				Label:     "Net annual run rate",
				Value:     "$578,520",
				Trend:     "+14.8% YoY",
				Direction: ui.TrendUp,
				Plain:     true,
			}),
		},
	})
}

func exampleMetricBandVsStatStrip() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapLG},
		ui.Stack(ui.StackConfig{Gap: ui.GapXS},
			ui.Muted(render.Text("MetricBand")),
			ui.MetricBand(ui.MetricBandConfig{
				ID:    "guide-metricband-compare",
				Label: "Service telemetry",
				Items: []ui.MetricBandItem{
					{Label: "Availability", Value: "99.98%", Hint: "30-day rolling"},
					{Label: "P95 latency", Value: "142 ms", Hint: "API edge"},
					{Label: "Active workers", Value: "24", Hint: "3 regions"},
				},
			}),
		),
		ui.Stack(ui.StackConfig{Gap: ui.GapXS},
			ui.Muted(render.Text("StatStrip")),
			ui.StatStrip(ui.StatStripConfig{
				ID:    "guide-metricband-strip",
				Label: "Service telemetry strip",
				Cells: []render.HTML{
					ui.StatCard(ui.StatCardConfig{Label: "Availability", Value: "99.98%", Trend: "30-day rolling", Plain: true}),
					ui.StatCard(ui.StatCardConfig{Label: "P95 latency", Value: "142 ms", Trend: "API edge", Plain: true}),
					ui.StatCard(ui.StatCardConfig{Label: "Active workers", Value: "24", Trend: "3 regions", Plain: true}),
				},
			}),
		),
	)
}

func exampleAnimatedCounterFormatted() render.HTML {
	return ui.Cluster(ui.ClusterConfig{Gap: ui.GapXL, Align: ui.AlignBaseline},
		ui.AnimatedCounter(ui.AnimatedCounterConfig{
			ID:         "guide-counter-revenue",
			From:       42000,
			To:         48210,
			DurationMs: 900,
			Prefix:     "$",
		}),
		ui.AnimatedCounter(ui.AnimatedCounterConfig{
			ID:         "guide-counter-teams",
			From:       120,
			To:         184,
			DurationMs: 700,
			Suffix:     " teams",
		}),
	)
}

func exampleAnimatedCounterSettled() render.HTML {
	return ui.AnimatedCounter(ui.AnimatedCounterConfig{
		ID:     "guide-counter-settled",
		From:   9998,
		To:     9998,
		Suffix: " req/s",
	})
}

func exampleGaugeThresholds() render.HTML {
	bands := []ui.GaugeBand{
		{From: 0, Tone: ui.GaugeSuccess},
		{From: 70, Tone: ui.GaugeWarning},
		{From: 90, Tone: ui.GaugeDanger},
	}
	return ui.Cluster(ui.ClusterConfig{Gap: ui.GapLG, Align: ui.AlignCenter},
		ui.Gauge(ui.GaugeConfig{
			ID:        "guide-gauge-healthy",
			Label:     "Worker pool",
			Value:     38,
			ValueText: "38% · Healthy",
			Bands:     bands,
			Size:      180,
		}),
		ui.Gauge(ui.GaugeConfig{
			ID:        "guide-gauge-elevated",
			Label:     "Queue depth",
			Value:     76,
			ValueText: "76% · Elevated",
			Bands:     bands,
			Size:      180,
		}),
		ui.Gauge(ui.GaugeConfig{
			ID:        "guide-gauge-critical",
			Label:     "Disk quota",
			Value:     94,
			ValueText: "94% · Critical",
			Bands:     bands,
			Size:      180,
		}),
	)
}

func exampleGaugeCustomRange() render.HTML {
	return ui.Gauge(ui.GaugeConfig{
		ID:        "guide-gauge-latency",
		Label:     "P95 latency budget",
		Min:       0,
		Max:       500,
		Value:     185,
		ValueText: "185 ms · Target",
		Bands: []ui.GaugeBand{
			{From: 0, Tone: ui.GaugeSuccess},
			{From: 250, Tone: ui.GaugeWarning},
			{From: 400, Tone: ui.GaugeDanger},
		},
		Size: 180,
	})
}

func exampleBarChartZero() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapSM},
		html.Heading(html.HeadingConfig{Level: 4, ID: "guide-barchart-zero-title"}, render.Text("Open incidents by severity")),
		ui.BarChart(ui.BarChartConfig{
			ID:         "guide-barchart-zero",
			LabelledBy: "guide-barchart-zero-title",
			Width:      360,
			Max:        10,
			ShowAxis:   true,
			ShowLabels: true,
			FitHeight:  true,
			Bars: []ui.BarChartBar{
				{Label: "Critical", Value: 0, Color: "danger"},
				{Label: "High", Value: 2, Color: "warning"},
				{Label: "Medium", Value: 6, Color: "primary"},
				{Label: "Low", Value: 4, Color: "info"},
			},
		}),
	)
}

func exampleBarChartEmpty() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapSM},
		html.Heading(html.HeadingConfig{Level: 4, ID: "guide-barchart-empty-title"}, render.Text("Pending escalations")),
		ui.BarChart(ui.BarChartConfig{
			ID:         "guide-barchart-empty",
			LabelledBy: "guide-barchart-empty-title",
			Width:      360,
		}),
	)
}

func exampleLineChartLineVsArea() render.HTML {
	labels := []string{"Mon", "Tue", "Wed", "Thu", "Fri", "Sat"}
	apiValues := []float64{140, 185, 162, 224, 210, 248}
	ssrValues := []float64{92, 118, 104, 140, 136, 155}
	return ui.Grid(ui.GridConfig{Min: "18rem", Gap: ui.GapLG},
		ui.Stack(ui.StackConfig{Gap: ui.GapSM},
			html.Heading(html.HeadingConfig{Level: 4, ID: "guide-linechart-lines-title"}, render.Text("Line series")),
			ui.LineChart(ui.LineChartConfig{
				ID:         "guide-linechart-lines",
				LabelledBy: "guide-linechart-lines-title",
				Labels:     labels,
				ShowLegend: true,
				Series: []ui.LineSeries{
					{Name: "API requests", Values: apiValues, Color: "primary"},
					{Name: "SSR pages", Values: ssrValues, Color: "info"},
				},
			}),
		),
		ui.Stack(ui.StackConfig{Gap: ui.GapSM},
			html.Heading(html.HeadingConfig{Level: 4, ID: "guide-linechart-area-title"}, render.Text("Area series")),
			ui.LineChart(ui.LineChartConfig{
				ID:         "guide-linechart-area",
				LabelledBy: "guide-linechart-area-title",
				Labels:     labels,
				ShowLegend: true,
				Series: []ui.LineSeries{
					{Name: "API requests", Values: apiValues, Color: "primary", Area: true},
					{Name: "SSR pages", Values: ssrValues, Color: "info", Area: true},
				},
			}),
		),
	)
}

func examplePieChartComparison() render.HTML {
	slices := []ui.PieSlice{
		{Label: "Database (54 GB)", Value: 54, Color: "primary"},
		{Label: "Media (28 GB)", Value: 28, Color: "info"},
		{Label: "Logs (18 GB)", Value: 18, Color: "warning"},
	}
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		ui.Cluster(ui.ClusterConfig{Gap: ui.GapXL, Align: ui.AlignCenter},
			ui.Stack(ui.StackConfig{Gap: ui.GapXS, Align: ui.AlignCenter},
				html.Heading(html.HeadingConfig{Level: 4, ID: "guide-piechart-solid-title"}, render.Text("Pie")),
				ui.PieChart(ui.PieChartConfig{
					ID:         "guide-piechart-solid",
					LabelledBy: "guide-piechart-solid-title",
					Slices:     slices,
					Size:       168,
				}),
			),
			ui.Stack(ui.StackConfig{Gap: ui.GapXS, Align: ui.AlignCenter},
				html.Heading(html.HeadingConfig{Level: 4, ID: "guide-piechart-donut-title"}, render.Text("Donut")),
				ui.PieChart(ui.PieChartConfig{
					ID:            "guide-piechart-donut",
					LabelledBy:    "guide-piechart-donut-title",
					Slices:        slices,
					Size:          168,
					InnerRadius:   0.62,
					CenterLabel:   "100 GB",
					CenterSubtext: "Used",
				}),
			),
		),
		ui.DetailList(ui.DetailListConfig{
			Inline: true,
			Items: []ui.DetailItem{
				{Label: "Database", Value: render.Text("54 GB (54%)")},
				{Label: "Media", Value: render.Text("28 GB (28%)")},
				{Label: "Logs", Value: render.Text("18 GB (18%)")},
			},
		}),
	)
}

func exampleScatterChartLabeled() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		html.Heading(html.HeadingConfig{Level: 4, ID: "guide-scatter-title"}, render.Text("Build time vs binary size")),
		ui.ScatterChart(ui.ScatterChartConfig{
			ID:         "guide-scatter-builds",
			LabelledBy: "guide-scatter-title",
			XLabel:     "Binary size (MB)",
			YLabel:     "Build time (s)",
			Width:      400,
			Height:     240,
			ShowLegend: true,
			Series: []ui.ScatterSeries{
				{
					Name:  "Web server",
					Color: "primary",
					Points: []ui.ScatterPoint{
						{X: 14, Y: 4.2, Label: "site"},
						{X: 19, Y: 5.8, Label: "meridian"},
						{X: 24, Y: 7.4, Label: "admin"},
					},
				},
				{
					Name:  "CLI worker",
					Color: "info",
					Points: []ui.ScatterPoint{
						{X: 9, Y: 2.6, Label: "migrator"},
						{X: 12, Y: 3.4, Label: "exporter"},
						{X: 16, Y: 4.9, Label: "indexer"},
					},
				},
			},
		}),
		ui.DetailList(ui.DetailListConfig{
			Inline: true,
			Items: []ui.DetailItem{
				{Label: "Web server", Value: render.Text("14–24 MB, 4.2–7.4 s")},
				{Label: "CLI worker", Value: render.Text("9–16 MB, 2.6–4.9 s")},
			},
		}),
	)
}

func exampleHeatmapFormatted() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		html.Heading(html.HeadingConfig{Level: 4, ID: "guide-heatmap-title"}, render.Text("Cache hit rate by region and window")),
		ui.Heatmap(ui.HeatmapConfig{
			ID:         "guide-heatmap-cache",
			LabelledBy: "guide-heatmap-title",
			Color:      "success",
			ShowLegend: true,
			Rows:       []string{"us-east", "eu-central", "ap-south"},
			Cols:       []string{"00:00", "06:00", "12:00", "18:00"},
			Values: [][]float64{
				{91, 94, 98, 96},
				{88, 95, 97, 92},
				{84, 89, 93, 95},
			},
			Format: func(v float64) string {
				return strconv.FormatFloat(v, 'f', 0, 64) + "%"
			},
		}),
		ui.DetailList(ui.DetailListConfig{
			Inline: true,
			Items: []ui.DetailItem{
				{Label: "Peak cell", Value: render.Text("us-east at 12:00 (98%)")},
				{Label: "Lowest cell", Value: render.Text("ap-south at 00:00 (84%)")},
			},
		}),
	)
}

func exampleSparklineWithSummary() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapSM},
		ui.Box(ui.BoxConfig{Pad: ui.BoxPadSM, Outlined: true},
			ui.Cluster(ui.ClusterConfig{Align: ui.AlignCenter, Justify: ui.JustifyBetween},
				ui.Stack(ui.StackConfig{Gap: ui.GapNone},
					html.Strong(html.TextConfig{}, render.Text("1,420 req/s")),
					ui.Muted(render.Text("Throughput (24h)")),
				),
				ui.Sparkline(ui.SparklineConfig{
					ID:     "guide-sparkline-throughput",
					Values: []float64{980, 1040, 1120, 1090, 1260, 1340, 1420},
					Shape:  ui.SparklineArea,
					Color:  ui.SparklineSuccess,
				}),
			),
		),
		ui.Box(ui.BoxConfig{Pad: ui.BoxPadSM, Outlined: true},
			ui.Cluster(ui.ClusterConfig{Align: ui.AlignCenter, Justify: ui.JustifyBetween},
				ui.Stack(ui.StackConfig{Gap: ui.GapNone},
					html.Strong(html.TextConfig{}, render.Text("0.8%")),
					ui.Muted(render.Text("Error rate (24h)")),
				),
				ui.Sparkline(ui.SparklineConfig{
					ID:     "guide-sparkline-errors",
					Values: []float64{0.2, 0.3, 0.25, 0.5, 0.65, 0.72, 0.8},
					Shape:  ui.SparklineLine,
					Color:  ui.SparklineDanger,
				}),
			),
		),
		ui.Box(ui.BoxConfig{Pad: ui.BoxPadSM, Outlined: true},
			ui.Cluster(ui.ClusterConfig{Align: ui.AlignCenter, Justify: ui.JustifyBetween},
				ui.Stack(ui.StackConfig{Gap: ui.GapNone},
					html.Strong(html.TextConfig{}, render.Text("Pending")),
					ui.Muted(render.Text("New webhook endpoint")),
				),
				ui.Sparkline(ui.SparklineConfig{
					ID:     "guide-sparkline-nodata",
					Values: []float64{12},
				}),
			),
		),
	)
}

func exampleWaterfallOverlap() render.HTML {
	ms := time.Millisecond
	return ui.Waterfall(ui.WaterfallConfig{
		ID:    "guide-waterfall-checkout",
		Label: "POST /checkout request trace",
		Total: 250 * ms,
		Steps: []ui.WaterfallStep{
			{Label: "POST /checkout", Start: 0, Dur: 210 * ms, Depth: 0},
			{Label: "Verify session", Start: 2 * ms, Dur: 14 * ms, Depth: 1},
			{Label: "Load cart", Detail: "SELECT * FROM cart_items WHERE cart_id = ?", Start: 18 * ms, Dur: 38 * ms, Depth: 1},
			{Label: "Fetch shipping rates", Detail: "GET https://rates.example.com/quote", Start: 18 * ms, Dur: 142 * ms, Depth: 1, Tone: ui.WaterfallWarning, Note: "Slow"},
			{Label: "Reserve inventory", Detail: "UPDATE sku_stock SET reserved = reserved + 1", Start: 60 * ms, Dur: 44 * ms, Depth: 2},
			{Label: "Dispatch webhook", Detail: "POST https://hooks.example/orders", Start: 165 * ms, Dur: 40 * ms, Depth: 1, Tone: ui.WaterfallDanger, Note: "Timed out"},
		},
	})
}

func exampleIconNaming() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter},
			ui.Icon(icons.CheckCircle, ui.IconConfig{ID: "guide-icon-decorative", Size: "18"}),
			render.Text("Decorative icon beside visible status text"),
		),
		ui.Cluster(ui.ClusterConfig{Gap: ui.GapMD, Align: ui.AlignCenter},
			ui.Icon(icons.Bell, ui.IconConfig{ID: "guide-icon-bell", Size: "16", AriaLabel: "Notifications enabled"}),
			ui.Icon(icons.Calendar, ui.IconConfig{ID: "guide-icon-calendar", Size: "24", AriaLabel: "Scheduled event"}),
			ui.Icon(icons.Cloud, ui.IconConfig{ID: "guide-icon-cloud", Size: "32", AriaLabel: "Cloud sync active"}),
		),
	)
}

func exampleIconCatalog(ctx context.Context) render.HTML {
	query := app.QueryFromContext(ctx)
	return gallery.RenderIconCatalog(gallery.IconCatalogConfig{
		Action:   "/components/icon",
		Search:   query.Get("q"),
		Category: query.Get("category"),
	})
}

func registerGuideLightbox(fwApp *framework.App) {
	widget.MountBuilder(fwApp.Router(), ui.Lightbox(ui.LightboxConfig{
		Name:          "guide-lightbox",
		Label:         "Asset viewer",
		NavArrows:     true,
		ShowCaption:   true,
		AllowDownload: true,
		Pages:         []string{"/components/gallery", "/components/lightbox"},
	}))
}

func exampleImageResponsive() render.HTML {
	return ui.OptimizedImage(ui.OptimizedImageConfig{
		ID:      "guide-image-responsive",
		Src:     "/__gofastr/icons/icon-192.png",
		Alt:     "GoFastr emblem in blue and teal",
		Width:   192,
		Height:  192,
		Sizes:   "(max-width: 640px) 180px, 192px",
		Fit:     ui.ImageFitContain,
		Rounded: true,
		Sources: []ui.ImageSource{
			{URL: "/__gofastr/icons/icon-180.png", Width: 180},
			{URL: "/__gofastr/icons/icon-192.png", Width: 192},
			{URL: "/__gofastr/icons/icon-512.png", Width: 512},
		},
	})
}

func exampleImageWide() render.HTML {
	return ui.OptimizedImage(ui.OptimizedImageConfig{
		ID:      "guide-image-wide",
		Src:     "/flight.svg",
		Alt:     "GoFastr vector flight-path illustration",
		Width:   1200,
		Height:  200,
		Fit:     ui.ImageFitContain,
		Rounded: true,
		Eager:   true,
	})
}

func examplePipelineImageComparison() render.HTML {
	placeholder, _ := fwimage.BlurHashDataURL("LcD,4Ut7D*WBxuWBWBt600ayxuay", fwimage.BlurHashRenderConfig{})
	sources := ui.PipelineSourcesFromHeaders([]ui.HeaderInfo{
		{Name: "icon-180.png", Width: 180, Height: 180, MIME: "image/png"},
		{Name: "icon-192.png", Width: 192, Height: 192, MIME: "image/png"},
		{Name: "icon-512.png", Width: 512, Height: 512, MIME: "image/png"},
	}, func(name string) string {
		return "/__gofastr/icons/" + name
	})
	return ui.Grid(ui.GridConfig{Min: "12rem", Gap: ui.GapMD},
		ui.Stack(ui.StackConfig{Gap: ui.GapXS},
			ui.OptimizedImage(ui.OptimizedImageConfig{
				ID:      "guide-pipeline-source",
				Src:     "/__gofastr/icons/icon-192.png",
				Alt:     "Original GoFastr brand PNG",
				Width:   192,
				Height:  192,
				Aspect:  ui.ImageAspectSquare,
				Fit:     ui.ImageFitContain,
				Rounded: true,
			}),
			ui.Muted(render.Text("Source asset")),
		),
		ui.Stack(ui.StackConfig{Gap: ui.GapXS},
			ui.OptimizedImage(ui.OptimizedImageConfig{
				ID:      "guide-pipeline-placeholder",
				Src:     placeholder,
				Alt:     "BlurHash placeholder decoded on the server",
				Width:   192,
				Height:  192,
				Aspect:  ui.ImageAspectSquare,
				Rounded: true,
			}),
			ui.Muted(render.Text("BlurHash placeholder")),
		),
		ui.Stack(ui.StackConfig{Gap: ui.GapXS},
			ui.PipelineImage(ui.PipelineImageConfig{
				ID:          "guide-pipeline-result",
				Fallback:    "/__gofastr/icons/icon-192.png",
				Alt:         "Processed GoFastr emblem with BlurHash backdrop",
				Width:       192,
				Height:      192,
				Sources:     sources,
				Sizes:       "(max-width: 640px) 180px, 192px",
				Placeholder: placeholder,
				Aspect:      ui.ImageAspectSquare,
				Fit:         ui.ImageFitContain,
				Rounded:     true,
			}),
			ui.Muted(render.Text("PipelineImage with Sources + placeholder")),
		),
	)
}

func exampleThumbnailRecordFallback() render.HTML {
	missing := ui.Thumbnail(ui.ThumbnailConfig{
		Src:  "",
		Alt:  "Draft banner",
		Size: ui.ThumbnailMD,
	})
	if missing == "" {
		missing = ui.Box(ui.BoxConfig{Pad: ui.BoxPadSM, Outlined: true, Surface: true},
			ui.Icon(icons.Image, ui.IconConfig{Size: "24", AriaLabel: "No preview uploaded"}),
		)
	}
	return ui.Stack(ui.StackConfig{Gap: ui.GapSM},
		ui.Box(ui.BoxConfig{Pad: ui.BoxPadSM, Outlined: true},
			ui.Cluster(ui.ClusterConfig{Gap: ui.GapMD, Align: ui.AlignCenter},
				ui.Thumbnail(ui.ThumbnailConfig{
					ID:   "guide-thumb-emblem",
					Src:  "/__gofastr/icons/icon-192.png",
					Alt:  "Brand emblem preview",
					Size: ui.ThumbnailMD,
				}),
				ui.Stack(ui.StackConfig{Gap: ui.GapNone},
					html.Strong(html.TextConfig{}, render.Text("Brand emblem")),
					ui.Muted(render.Text("PNG · 192x192 · published")),
				),
			),
		),
		ui.Box(ui.BoxConfig{Pad: ui.BoxPadSM, Outlined: true},
			ui.Cluster(ui.ClusterConfig{Gap: ui.GapMD, Align: ui.AlignCenter},
				missing,
				ui.Stack(ui.StackConfig{Gap: ui.GapNone},
					html.Strong(html.TextConfig{}, render.Text("Draft hero banner")),
					ui.Muted(render.Text("Missing image · fallback rendered")),
				),
			),
		),
	)
}

func exampleAvatarVariants() render.HTML {
	return ui.Cluster(ui.ClusterConfig{Gap: ui.GapMD, Align: ui.AlignCenter},
		ui.Avatar(ui.AvatarConfig{
			ID:     "guide-avatar-photo",
			Name:   "Nadia Chen",
			Src:    "/__gofastr/icons/icon-180.png",
			Size:   ui.AvatarLg,
			Status: ui.AvatarOnline,
		}),
		ui.Avatar(ui.AvatarConfig{
			ID:          "guide-avatar-initials",
			Name:        "Tomasz Nowak",
			Size:        ui.AvatarLg,
			Status:      ui.AvatarAway,
			StatusLabel: "Away until 14:00",
		}),
		ui.Avatar(ui.AvatarConfig{
			ID:     "guide-avatar-workspace",
			Name:   "GoFastr Core",
			Src:    "/__gofastr/icons/icon-192.png",
			Size:   ui.AvatarLg,
			Square: true,
		}),
		ui.Avatar(ui.AvatarConfig{
			ID:     "guide-avatar-sm",
			Name:   "Priya Nair",
			Size:   ui.AvatarSm,
			Status: ui.AvatarBusy,
		}),
		ui.Avatar(ui.AvatarConfig{
			ID:     "guide-avatar-xl",
			Name:   "Jonas Lind",
			Size:   ui.AvatarXl,
			Status: ui.AvatarOffline,
		}),
	)
}

func exampleAvatarGroupOverflow() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapSM},
		ui.AvatarGroup(ui.AvatarGroupConfig{
			ID:        "guide-avatargroup-reviewers",
			Label:     "Pull request reviewers",
			Max:       3,
			Size:      ui.AvatarMd,
			ShowNames: true,
			Avatars: []ui.AvatarConfig{
				{Name: "Nadia Chen", Src: "/__gofastr/icons/icon-180.png", Status: ui.AvatarOnline},
				{Name: "Tomasz Nowak", Status: ui.AvatarAway},
				{Name: "Elena Ortiz", Status: ui.AvatarOnline},
				{Name: "Priya Nair"},
				{Name: "Jonas Lind"},
				{Name: "Mei-Ling Zhou"},
			},
		}),
		ui.Collapsible(ui.CollapsibleConfig{
			ID:      "guide-avatargroup-overflow-list",
			Summary: "All 6 reviewers (3 in overflow)",
		}, ui.Muted(render.Text("Also assigned: Priya Nair, Jonas Lind, Mei-Ling Zhou"))),
	)
}

func exampleGalleryLightbox() render.HTML {
	return ui.Gallery(ui.GalleryConfig{
		ID:          "guide-gallery-grid",
		Label:       "GoFastr local assets",
		Columns:     3,
		Lightbox:    "guide-lightbox",
		CaptionMode: ui.GalleryCaptionBelow,
		Items: []ui.GalleryItem{
			{
				Src:     "/flight.svg",
				Alt:     "GoFastr flight-path vector banner",
				Caption: "Flight banner (SVG)",
				Width:   600,
				Height:  100,
			},
			{
				Src:     "/__gofastr/icons/icon-512.png",
				Thumb:   "/__gofastr/icons/icon-192.png",
				Alt:     "GoFastr 512px app icon",
				Caption: "App icon (512px)",
				Width:   192,
				Height:  192,
			},
			{
				Src:     "/__gofastr/icons/icon-180.png",
				Alt:     "GoFastr Apple touch icon",
				Caption: "Touch icon (180px)",
				Width:   180,
				Height:  180,
			},
		},
	})
}

func exampleGalleryStripOverlay() render.HTML {
	return ui.Gallery(ui.GalleryConfig{
		ID:          "guide-gallery-strip",
		Label:       "Brand asset strip",
		Variant:     ui.GalleryStrip,
		Gap:         ui.GapLG,
		Lightbox:    "guide-lightbox",
		CaptionMode: ui.GalleryCaptionOverlay,
		Items: []ui.GalleryItem{
			{
				Src:     "/flight.svg",
				Alt:     "GoFastr flight-path vector banner",
				Caption: "Flight banner",
				Width:   600,
				Height:  100,
			},
			{
				Src:     "/__gofastr/icons/icon-512.png",
				Thumb:   "/__gofastr/icons/icon-192.png",
				Alt:     "GoFastr 512px emblem",
				Caption: "512px emblem",
				Width:   192,
				Height:  192,
			},
			{
				Src:     "/__gofastr/icons/icon-180.png",
				Alt:     "GoFastr 180px emblem",
				Caption: "180px touch icon",
				Width:   180,
				Height:  180,
			},
		},
	})
}

func exampleLightboxGroup() render.HTML {
	return ui.Gallery(ui.GalleryConfig{
		ID:          "guide-lightbox-group",
		Label:       "Lightbox viewer samples",
		Columns:     3,
		Lightbox:    "guide-lightbox",
		CaptionMode: ui.GalleryCaptionBelow,
		Items: []ui.GalleryItem{
			{
				Src:     "/flight.svg",
				Alt:     "GoFastr flight-path vector banner",
				Caption: "Wide flight banner (arrow keys step next/previous)",
				Width:   600,
				Height:  100,
			},
			{
				Src:     "/__gofastr/icons/icon-512.png",
				Thumb:   "/__gofastr/icons/icon-192.png",
				Alt:     "GoFastr 512px PNG icon",
				Caption: "High-resolution 512px icon (Enter toggles zoom)",
				Width:   192,
				Height:  192,
			},
			{
				Src:     "/__gofastr/icons/icon-180.png",
				Alt:     "GoFastr 180px touch icon",
				Caption: "Apple touch icon (Escape closes and returns focus)",
				Width:   180,
				Height:  180,
			},
		},
	})
}

func exampleLightboxSingleTrigger() render.HTML {
	return ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter},
		ui.Button(ui.ButtonConfig{
			ID:      "guide-lightbox-open-btn",
			Label:   "Inspect 512px emblem",
			Variant: ui.ButtonPrimary,
			ExtraAttrs: html.Attrs{
				"data-cui-open":     "guide-lightbox",
				"data-cui-deeplink": "src=%2F__gofastr%2Ficons%2Ficon-512.png&alt=GoFastr%20512px%20emblem&caption=Single%20asset%20opened%20from%20a%20button%20trigger&group=",
			},
		}),
		ui.Button(ui.ButtonConfig{
			ID:      "guide-lightbox-open-banner",
			Label:   "Inspect flight banner",
			Variant: ui.ButtonSecondary,
			ExtraAttrs: html.Attrs{
				"data-cui-open":     "guide-lightbox",
				"data-cui-deeplink": "src=%2Fflight.svg&alt=GoFastr%20flight-path%20vector%20banner&caption=Vector%20flight%20banner%20in%20the%20lightbox&group=",
			},
		}),
	)
}

func exampleCarouselBounded() render.HTML {
	return ui.Carousel(ui.CarouselConfig{
		ID:             "guide-carousel-bounded",
		Label:          "Local media showcase",
		VisiblePerView: 2,
		Slides: []ui.CarouselSlide{
			{
				Label: "Flight banner artwork",
				Content: ui.Card(ui.CardConfig{
					Heading:      "Flight banner",
					HeadingLevel: 4,
					Description:  "1200x200 local vector asset.",
				}, ui.OptimizedImage(ui.OptimizedImageConfig{
					Src:    "/flight.svg",
					Alt:    "GoFastr flight-path vector illustration",
					Width:  1200,
					Height: 200,
					Fit:    ui.ImageFitContain,
				})),
			},
			{
				Label: "512px app icon",
				Content: ui.Card(ui.CardConfig{
					Heading:      "512px app icon",
					HeadingLevel: 4,
					Description:  "High-resolution PNG icon served by WithAppIcons.",
				}, ui.OptimizedImage(ui.OptimizedImageConfig{
					Src:    "/__gofastr/icons/icon-512.png",
					Alt:    "GoFastr 512px app icon",
					Width:  512,
					Height: 512,
					Aspect: ui.ImageAspect16x9,
					Fit:    ui.ImageFitContain,
				})),
			},
			{
				Label: "192px manifest icon",
				Content: ui.Card(ui.CardConfig{
					Heading:      "192px icon",
					HeadingLevel: 4,
					Description:  "Standard icon size for PWA manifests.",
				}, ui.OptimizedImage(ui.OptimizedImageConfig{
					Src:    "/__gofastr/icons/icon-192.png",
					Alt:    "GoFastr 192px icon",
					Width:  192,
					Height: 192,
					Aspect: ui.ImageAspect16x9,
					Fit:    ui.ImageFitContain,
				})),
			},
			{
				Label: "180px touch icon",
				Content: ui.Card(ui.CardConfig{
					Heading:      "180px touch icon",
					HeadingLevel: 4,
					Description:  "Apple touch icon asset.",
				}, ui.OptimizedImage(ui.OptimizedImageConfig{
					Src:    "/__gofastr/icons/icon-180.png",
					Alt:    "GoFastr 180px touch icon",
					Width:  180,
					Height: 180,
					Aspect: ui.ImageAspect16x9,
					Fit:    ui.ImageFitContain,
				})),
			},
		},
	})
}

func exampleCarouselLoop() render.HTML {
	return ui.Carousel(ui.CarouselConfig{
		ID:           "guide-carousel-loop",
		Label:        "Release highlights",
		Loop:         true,
		AutoRotateMs: 6000,
		Slides: []ui.CarouselSlide{
			{
				Label: "Fast first paint",
				Content: ui.Card(ui.CardConfig{
					Heading:      "Instant first paint",
					HeadingLevel: 4,
					Description:  "Every slide arrives ready to scroll smoothly with native snap points.",
				}),
			},
			{
				Label: "Keyboard and touch navigation",
				Content: ui.Card(ui.CardConfig{
					Heading:      "Swipe, arrows, and dots",
					HeadingLevel: 4,
					Description:  "Focus the track to step with ArrowLeft and ArrowRight.",
				}),
			},
			{
				Label: "Reduced motion safe",
				Content: ui.Card(ui.CardConfig{
					Heading:      "Pause control included",
					HeadingLevel: 4,
					Description:  "Auto-rotation pauses on hover, focus, hidden tabs, and prefers-reduced-motion.",
				}),
			},
		},
	})
}
