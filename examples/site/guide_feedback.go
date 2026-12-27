package main

import (
	"context"
	"net/http"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core-ui/widget/preset"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

var feedbackGuides = map[string]componentGuide{
	"banner": {
		Use:     "Persistent page-level status announcements with an optional action and session-remembered dismissal. Use Callout for inline prose notes or Toast for transient action feedback.",
		Notes:   "Title is required. Variant defaults to BannerInfo (BannerInfo, BannerSuccess, BannerWarn, BannerDanger); every variant renders role=\"status\". Dismissible adds a 44px dismiss control; with DismissID set, dismissal writes sessionStorage and a gofastr.banner-dismiss.<id> cookie so requests carrying Ctx skip rendering it server-side. Strip renders a full-width announcement bar with inline copy and no icon.",
		Symbols: []string{"Banner", "BannerConfig", "BannerVariant"},
		Related: []string{"callout", "notification", "toast", "networkretrybanner"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Action and dismissal",
				Description: "Pair a real destination link with session-remembered dismissal so readers can act on or clear the notice.",
				Demo:        exampleBannerActionAndDismiss,
				Source:      []string{"exampleBannerActionAndDismiss"},
			},
			{
				ID:          "variants",
				Title:       "Variants and strip mode",
				Description: "Semantic tones for status banners plus Strip: true for a compact top announcement.",
				Demo:        exampleBannerVariants,
				Source:      []string{"exampleBannerVariants"},
			},
		},
	},
	"consentbanner": {
		Use:     "Cookie banner for a site's root layout. battery/consent renders it, saves the choice in a cookie, and loads your analytics only after the visitor allows them. Call ConsentBanner directly only when you store the choice yourself.",
		Notes:   "Title, Action and PolicyHref are required. Reject all and Accept all use the same variant and size, with Reject all first. Every category starts unticked unless Checked or Locked is set. The form posts choice=reject|accept|save and grant.<Name>=1 as a page load; answer with a redirect to Return. Set Policy to post the policy version the visitor saw, and refuse a grant made for another. Notice renders one OK button (choice=ack) for a site with only necessary cookies. The banner takes no focus and traps none. ui.ConsentSettings renders the same choices for the cookie policy page.",
		Symbols: []string{"ConsentBanner", "ConsentSettings", "ConsentBannerConfig", "ConsentCategory"},
		Related: []string{"banner", "callout", "checkbox", "form"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Ask before optional cookies",
				Description: "Reject, accept, or open Choose cookies. The demo saves nothing and comes back to this page.",
				Demo:        exampleConsentBannerAsk,
				Source:      []string{"exampleConsentBannerAsk"},
			},
			{
				ID:          "notice",
				Title:       "Notice only",
				Description: "For a site that sets only the cookies it needs: say so and link the policy.",
				Demo:        exampleConsentBannerNotice,
				Source:      []string{"exampleConsentBannerNotice"},
			},
			{
				ID:          "settings",
				Title:       "Settings on the policy page",
				Description: "Where a visitor changes or withdraws a choice, with the current one ticked.",
				Demo:        exampleConsentSettings,
				Source:      []string{"exampleConsentSettings"},
			},
		},
	},
	"callout": {
		Use:     "Persistent inline advice, notes, and warnings inside reading flow. Use Banner for page-wide status announcements or Notification for a toast-styled status row.",
		Notes:   "Variant defaults to StatusInfo (StatusInfo, StatusSuccess, StatusWarning, StatusDanger, StatusNeutral). StatusWarning and StatusDanger emit role=\"alert\" by default; set Standing: true to keep the warning or danger styling without asserting role=\"alert\" when the notice is standing documentation rather than breaking news.",
		Symbols: []string{"Callout", "CalloutConfig"},
		Related: []string{"banner", "notification", "toast"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Inline advice and standing warning",
				Description: "Compare an info note with a Standing warning that keeps its visual tone without interrupting reading.",
				Demo:        exampleCalloutAdviceAndWarning,
				Source:      []string{"exampleCalloutAdviceAndWarning"},
			},
			{
				ID:          "tones",
				Title:       "Semantic tones",
				Description: "Success, standing danger, and neutral callouts in reading flow.",
				Demo:        exampleCalloutTones,
				Source:      []string{"exampleCalloutTones"},
			},
		},
	},
	"notification": {
		Use:     "Stateless, persistent status rows rendered inline in document flow. Use Toast (preset.ToastStack) when feedback should stack transiently and auto-dismiss.",
		Notes:   "Title is required. Variant defaults to StatusInfo; StatusWarning and StatusDanger render role=\"alert\" (assertive), while other tones render role=\"status\" (polite). Position defaults to NotificationInline; corner positions pin floating chrome. DismissHref requires Island (Endpoint and Signal) so dismissal works with and without script.",
		Symbols: []string{"Notification", "NotificationConfig", "NotificationPosition"},
		Related: []string{"toast", "banner", "callout", "notificationbell"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Persistent row beside a transient toast",
				Description: "Keep an inline Notification on screen while contrasting it with a Toast that stacks and auto-dismisses.",
				Demo:        exampleNotificationPersistentVsToast,
				Source:      []string{"exampleNotificationPersistentVsToast"},
			},
			{
				ID:          "variants",
				Title:       "Status variants",
				Description: "Inline notifications across info, success, warning, and danger tones.",
				Demo:        exampleNotificationVariants,
				Source:      []string{"exampleNotificationVariants"},
			},
		},
	},
	"notificationbell": {
		Use:     "Header bell trigger paired with a mounted popover list of notifications and a live unread badge. Use Notification or Toast for immediate action results.",
		Notes:   "Requires Name (matching the mounted preset.Popover widget), Label, and a real Href (never \"#\") for no-script navigation. Mount the popover once at startup with _, pop := ui.NotificationBell(cfg); widget.MountBuilder(router, pop), and render ui.NotificationBellTrigger(ctx, cfg) per request. When SignalUnread is set, headless-bell observes badge text changes, hides the badge when empty, and updates the anchor's spoken aria-label. SignalList binds the popover list HTML; EmptyText defaults to \"No new notifications\".",
		Symbols: []string{"NotificationBell", "NotificationBellTrigger", "NotificationBellConfig", "NotificationItem"},
		Related: []string{"notification", "toast", "dropdown"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Popover trigger and live unread count",
				Description: "Open the mounted popover and update both the visible badge and spoken aria-label through SignalUnread.",
				Demo:        exampleNotificationBellLiveCount,
				Source:      []string{"exampleNotificationBellLiveCount"},
				Setup:       []string{"guideSetupNotificationBell"},
			},
		},
	},
	"toast": {
		Use:     "Transient, stacked notifications anchored to a viewport corner via preset.ToastStack. Use Notification or Banner when a message must stay in document flow.",
		Notes:   "Mount one preset.ToastStack(\"toasts\").Mount(widget.TopRight) at app startup. Client triggers wrap elements with interactive.ToastOnClick(el, interactive.Toast{...}); server handlers call ui.AddToast, ui.AddToastSuccess, ui.AddToastWarning, or ui.AddToastError on any data-cui-rpc 2xx response (setting the X-Gofastr-Toast header). TTLMs: 0 keeps a toast open until dismissed; toasts with an action stay up at least 10 seconds and pause on hover or focus. Warning and danger toasts assert role=\"alert\"; info and success use role=\"status\".",
		Symbols: []string{"AddToast", "AddToastSuccess", "AddToastWarning", "AddToastError", "ToastTrigger", "ToastSlot"},
		Related: []string{"notification", "banner", "callout"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Client toasts and stacking",
				Description: "Click triggers in sequence to stack info, warning, and persistent danger toasts.",
				Demo:        exampleToastClientStacking,
				Source:      []string{"exampleToastClientStacking"},
				Setup:       []string{"guideSetupToastStack"},
			},
			{
				ID:          "server-rpc",
				Title:       "Server header and RPC toast hooks",
				Description: "Push a toast from Go with X-Gofastr-Toast or attach OnSuccessToast and OnErrorToast to an RPC action.",
				Demo:        exampleToastServerRPC,
				Source:      []string{"exampleToastServerRPC"},
				Setup:       []string{"guideServeToastPush"},
			},
		},
	},
	"emptystate": {
		Use:     "Zero-data placeholder explaining why a list or view has no records and offering the next action. Use Skeleton while data is still loading.",
		Notes:   "Title is required. HeadingLevel defaults to 3 (1-6) so it nests cleanly under a section heading. Compact: true draws a quiet single-line empty state for secondary lists or sub-panels. Pair first-run emptiness with a primary creation action and zero search matches with a secondary filter reset.",
		Symbols: []string{"EmptyState", "EmptyStateConfig"},
		Related: []string{"skeleton", "callout", "banner"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "No records vs no search matches",
				Description: "Contrast a first-run creation prompt with a filtered search reset.",
				Demo:        exampleEmptyStateNoRecordsVsNoMatches,
				Source:      []string{"exampleEmptyStateNoRecordsVsNoMatches"},
			},
			{
				ID:          "compact",
				Title:       "Compact empty state",
				Description: "Quiet inline placeholder for a nested panel or secondary list.",
				Demo:        exampleEmptyStateCompact,
				Source:      []string{"exampleEmptyStateCompact"},
			},
		},
	},
	"spinner": {
		Use:     "Indeterminate busy indicator when an operation's completion percentage is unknown. Use Progress for determinate work or Skeleton to hold content geometry.",
		Notes:   "Label defaults to localized \"Loading…\" and is announced with role=\"status\". Size supports SpinnerSm, SpinnerMd (default), and SpinnerLg; Variant supports SpinnerRing (default), SpinnerDots, and SpinnerGrid. Set Inline: true to align a spinner beside text. Mark the loading container aria-busy=\"true\" and replace it with the settled state once complete.",
		Symbols: []string{"Spinner", "SpinnerConfig", "SpinnerSize", "SpinnerVariant"},
		Related: []string{"progress", "skeleton", "pollingindicator"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Busy region and completion state",
				Description: "Switch between an aria-busy region and its completed result, or trigger a live 500ms RPC round-trip.",
				Demo:        exampleSpinnerBusyRegion,
				Source:      []string{"exampleSpinnerBusyRegion"},
			},
			{
				ID:          "variants",
				Title:       "Variants, sizes, and inline alignment",
				Description: "Ring, dots, and grid spinners across sizes plus an inline status row.",
				Demo:        exampleSpinnerVariantsAndSizes,
				Source:      []string{"exampleSpinnerVariantsAndSizes"},
			},
		},
	},
	"progress": {
		Use:     "Native <progress> bar for determinate completion (Value >= 0) or indeterminate ongoing work (Value < 0). Use Spinner for compact inline indicators or ProgressSteps for discrete wizard stages.",
		Notes:   "Label is required; it sets aria-label by default and renders visibly when ShowLabel: true. Max defaults to 100 when 0, and Value is clamped to Max. Negative Value renders an indeterminate sweeping track that degrades to a slow opacity pulse under prefers-reduced-motion: reduce. Use Description for human counts beside the bar.",
		Symbols: []string{"Progress", "ProgressConfig"},
		Related: []string{"spinner", "progresssteps", "gauge"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Determinate and indeterminate bars",
				Description: "Visible labels and counts for determinate progress alongside an indeterminate negative Value.",
				Demo:        exampleProgressDeterminateAndIndeterminate,
				Source:      []string{"exampleProgressDeterminateAndIndeterminate"},
			},
		},
	},
	"skeleton": {
		Use:     "Shimmer placeholders (SkeletonAvatar, SkeletonRow, SkeletonCard) that match incoming layout geometry during asynchronous island or deferred-outlet loads. Never render skeletons on initial SSR page loads.",
		Notes:   "Each preset emits one visually-hidden polite Label announcement (default \"Loading…\") and stops animation under prefers-reduced-motion: reduce. SkeletonCardConfig.BodyLines defaults to 2 (ShowFooter: true adds a separated footer bar); SkeletonRowConfig.HideChevron removes the trailing chevron; SkeletonAvatarConfig.HideSubline collapses the text stack to one line.",
		Symbols: []string{"SkeletonAvatar", "SkeletonAvatarConfig", "SkeletonRow", "SkeletonRowConfig", "SkeletonCard", "SkeletonCardConfig"},
		Related: []string{"skeletontimeline", "skeletonline", "spinner", "emptystate"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Replace placeholders with loaded content",
				Description: "Toggle between avatar, row, and card skeletons and the real components they reserve space for.",
				Demo:        exampleSkeletonReplaceWithContent,
				Source:      []string{"exampleSkeletonReplaceWithContent"},
			},
		},
	},
	"skeletontimeline": {
		Use:     "Timeline-shaped loading placeholder matching ui.Timeline's 16px dot rail and text rhythm while an activity feed arrives.",
		Notes:   "Rows defaults to 3; each row draws a dot and three shimmer bars aligned to ui.Timeline's column grid. Provide a specific Label (such as \"Loading release history\") for screen readers.",
		Symbols: []string{"SkeletonTimeline", "SkeletonTimelineConfig"},
		Related: []string{"timeline", "skeleton", "skeletonline"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Load a timeline in place",
				Description: "Swap SkeletonTimeline for a matching ui.Timeline between fixed neighboring elements.",
				Demo:        exampleSkeletonTimelineSwap,
				Source:      []string{"exampleSkeletonTimelineSwap"},
			},
		},
	},
	"skeletonline": {
		Use:     "Single short shimmer bar capped at 12rem for one-line labels or breadcrumb trails where multi-line presets would misrepresent the incoming shape.",
		Notes:   "Renders one bar with a polite Label announcement (default \"Loading…\"). Tune the cap with --ui-skeleton-line-max-width in theme tokens if needed.",
		Symbols: []string{"SkeletonLine", "SkeletonLineConfig"},
		Related: []string{"breadcrumbs", "skeleton", "skeletontimeline"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Breadcrumb placeholder and loaded trail",
				Description: "Toggle between SkeletonLine and the ui.Breadcrumbs trail it reserves space for.",
				Demo:        exampleSkeletonLineBreadcrumb,
				Source:      []string{"exampleSkeletonLineBreadcrumb"},
			},
		},
	},
	"pollingindicator": {
		Use:     "Compact heartbeat badge indicating whether a data-cui-poll region or SSE stream is actively refreshing, paused, or stale.",
		Notes:   "Renders role=\"status\" with aria-live=\"polite\". Label defaults to \"Live\". Set Paused: true to dim the dot and stop the pulse when polling is stopped or stale; motion also stops automatically under prefers-reduced-motion: reduce.",
		Symbols: []string{"PollingIndicator", "PollingIndicatorConfig"},
		Related: []string{"networkretrybanner", "statusbadge", "spinner"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Active refresh, paused, and stale states",
				Description: "Compare live refresh timestamps with stopped and stale polling indicators.",
				Demo:        examplePollingIndicatorStates,
				Source:      []string{"examplePollingIndicatorStates"},
			},
		},
	},
	"networkretrybanner": {
		Use:     "Persistent shell banner that stays hidden until the connection drops and offers a Retry link against a health endpoint. Mount once in the app's root layout shell.",
		Notes:   "HealthEndpoint is required and must be a safe relative or http(s) URL returning 2xx when healthy. Title defaults to \"Connection lost\" and RetryLabel to \"Retry now\". Ships hidden with role=\"alert\" and data-hui-system-offline; headless-behavior reveals it when gofastr:sse-status schedules a retry or window.__gofastr.networkStatus.reportFailure() runs. Selecting Retry probes HealthEndpoint in place (setting aria-busy=\"true\" and data-state=\"checking\") and hides the banner on 2xx; without script, the link navigates directly to HealthEndpoint.",
		Symbols: []string{"NetworkRetryBanner", "NetworkRetryBannerConfig"},
		Related: []string{"banner", "pollingindicator", "toast"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Simulate outage and retry health check",
				Description: "Contrast a single failed RPC toast with revealing the offline banner and recovering via /__site/livedash/health.",
				Demo:        exampleNetworkRetryBannerRecovery,
				Source:      []string{"exampleNetworkRetryBannerRecovery"},
			},
		},
	},
	"recordsummary": {
		Use:     "Dominant header summary for a single record, incident, or release with optional status, highlight callout, MetricBand, aside, actions, and footer. Use PageHeader for simpler page titles or DetailList for flat key/value fields.",
		Notes:   "Title is required. HeadingLevel defaults to 1; pass 2 or 3 when rendered below a page h1. Tone accepts RecordSummaryToneNeutral (default), RecordSummaryToneInfo, RecordSummaryToneSuccess, RecordSummaryToneWarning, and RecordSummaryToneDanger. Below 720px, the support column stacks underneath the copy with actions promoted first.",
		Symbols: []string{"RecordSummary", "RecordSummaryConfig", "RecordSummaryTone"},
		Related: []string{"detaillist", "factbox", "metricband", "pageheader"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Minimal record vs full metadata",
				Description: "Compare the same release record with only core fields against the full summary with tone, metrics, aside, actions, and footer.",
				Demo:        exampleRecordSummaryMinimalVsFull,
				Source:      []string{"exampleRecordSummaryMinimalVsFull"},
			},
		},
	},
	"detaillist": {
		Use:     "Semantic <dl> of label/value rows for record detail pages, sidebars, and read-only form views. Use FactBox for a single standalone tile or ChangeList for field diffs.",
		Notes:   "Empty Items renders nothing. Any DetailItem with an empty Value renders ui.EmptyValue() (—). Inline, Stacked, and Spread are mutually exclusive layout flags: default collapses to one column at <= 30rem, Inline keeps narrow pairs on one row with wrapping values, Spread aligns label start and value end for sidebars, and Stacked boxes each value like a read-only control.",
		Symbols: []string{"DetailList", "DetailListConfig", "DetailItem", "EmptyValue"},
		Related: []string{"factbox", "recordsummary", "changelist"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Short, long, and missing values",
				Description: "Default two-column description list with short text, a status badge, a wrapping URL, and an empty value.",
				Demo:        exampleDetailListValues,
				Source:      []string{"exampleDetailListValues"},
			},
			{
				ID:          "layouts",
				Title:       "Spread and stacked layouts",
				Description: "Compare Spread for compact side columns with Stacked for read-only form-style rows.",
				Demo:        exampleDetailListLayouts,
				Source:      []string{"exampleDetailListLayouts"},
			},
		},
	},
	"factbox": {
		Use:     "Single labelled fact tile for secondary metadata beside or below main content, or large KPI numbers with FactStyleValueFirst. Use DetailList for multi-row descriptions or StatCard for trends.",
		Notes:   "Requires Label and either Value or ValueHTML (ValueHTML takes precedence for inline components). Style defaults to FactStyleLabelFirst (bordered tile with muted label over value); FactStyleValueFirst removes the border and puts a large tabular-nums value above its caption. FullWidth: true spans an entire CSS grid row.",
		Symbols: []string{"FactBox", "FactBoxConfig", "FactStyle"},
		Related: []string{"detaillist", "statcard", "metricband", "recordsummary"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Secondary facts beside and below main content",
				Description: "Pair a main summary card with side tiles, a FullWidth note, and a value-first KPI strip underneath.",
				Demo:        exampleFactBoxBesideAndBelow,
				Source:      []string{"exampleFactBoxBesideAndBelow"},
			},
		},
	},
	"entrylist": {
		Use:     "Dense, scannable feed of linked items — like Hacker News, Lobsters, a forum index, or a release directory — where each row pairs a title link with an optional inline source/domain tag and a compact metadata line (points, author, comments, date). Use ActionList for interactive command panels or DataTable for multi-column records.",
		Notes:   "Label is required and sets aria-label on the list. Ranked: true renders an ordered <ol> numbered from Start (minimum 1, suited to paginated feeds like page 2 starting at 11); Ranked: false renders an unnumbered <ul role=\"list\"> for directories or changelogs. Each Entry requires Title and Href; Source and Meta are optional, and long titles wrap cleanly with overflow-wrap: anywhere.",
		Symbols: []string{"EntryList", "EntryListConfig", "Entry"},
		Related: []string{"actionlist", "timeline", "commentthread", "pagination"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Ranked news or forum feed (page 2, starting at 11)",
				Description: "Hacker News / Lobsters-style ranked list: Start: 11 continues numbering on page two, Source appends the domain inline, and Meta holds points, author, and comment links (tap mina or the topic to test live query filtering).",
				RenderCtx:   exampleEntryListRankedAndWrapping,
				Source:      []string{"exampleEntryListRankedAndWrapping"},
			},
			{
				ID:          "unranked",
				Title:       "Unranked changelog and reading directory",
				Description: "Omit Ranked to render a clean unnumbered directory of release notes, RFCs, or bookmarks with source tags and dates.",
				Demo:        exampleEntryListUnrankedDirectory,
				Source:      []string{"exampleEntryListUnrankedDirectory"},
			},
		},
	},
	"timeline": {
		Use:     "Vertical chronological list of events on a rail with optional icons, variant dots, and machine-readable timestamps. Use SkeletonTimeline while loading or CommentThread for nested replies.",
		Notes:   "Requires at least one TimelineEvent; each event must set exactly one of Title (plain text) or Lead (caller HTML). Variant supports TimelineNeutral (default), TimelineSuccess, TimelineWarn, TimelineDanger, and TimelineInfo. Pairing When with an RFC 3339 Machine timestamp renders <time datetime>; invalid Machine values panic. Setting Icon to a registered icon name widens the rail marker into a bordered badge.",
		Symbols: []string{"Timeline", "TimelineConfig", "TimelineEvent", "TimelineEventVariant"},
		Related: []string{"skeletontimeline", "changelist", "commentthread", "entrylist"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Dated events with icons and long descriptions",
				Description: "Combine RFC 3339 timestamps, registered icons, rich Lead markup, and a multi-sentence incident note. Clicking the actor link filters the preview over GET.",
				RenderCtx:   exampleTimelineDatedAndDetailed,
				Source:      []string{"exampleTimelineDatedAndDetailed"},
			},
		},
	},
	"commentthread": {
		Use:     "Nested discussion tree where replies indent under their parent comment. Use Timeline for flat chronological activity logs.",
		Notes:   "Label is required and sets aria-label on the root <ul role=\"list\">. Each Comment renders an <article> with optional ID, Byline, Body, and recursive Replies. The root declares container-type: inline-size so reply indentation automatically tightens from 16px to 12px below 30rem on narrow screens.",
		Symbols: []string{"CommentThread", "CommentThreadConfig", "Comment"},
		Related: []string{"timeline", "entrylist", "changelist"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Nested replies and narrow-container indentation",
				Description: "Multi-level replies with distinct comment IDs and multi-paragraph bodies. Clicking any author handle highlights that participant via ?user=.",
				RenderCtx:   exampleCommentThreadNested,
				Source:      []string{"exampleCommentThreadNested"},
			},
		},
	},
	"changelist": {
		Use:     "Field-by-field audit diff showing added, removed, and modified values for a single edit. Use DiffViewer for multi-line source or text diffs.",
		Notes:   "Requires at least one Change. Each row renders <del> (struck through with a visually-hidden localized \"from\" label) and <ins> (with a visually-hidden \"to\" label) around an aria-hidden arrow, so additions, removals, and edits never depend on color alone. Empty From or To renders ui.EmptyValue() (—); pass Ctx to localize the screen-reader words.",
		Symbols: []string{"ChangeList", "ChangeListConfig", "Change"},
		Related: []string{"diffviewer", "timeline", "detaillist"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Added, removed, and modified fields",
				Description: "Express edits, additions, and deletions structurally with <del>, <ins>, and the empty-value mark.",
				Demo:        exampleChangeListAddedRemovedChanged,
				Source:      []string{"exampleChangeListAddedRemovedChanged"},
			},
		},
	},
	"shortid": {
		Use:     "Truncates long UUIDs, hashes, or tokens to a compact prefix while copying the complete identifier in one click. Use CopyButton directly for arbitrary text blocks.",
		Notes:   "Value is required. Length defaults to 8 runes; longer values display a truncated prefix with title set to the full string and keep the complete value in a visually-hidden span for CopyButton and assistive tech. Values at or under Length render in full with no ellipsis. Because the internal copy target ID hashes Value, avoid repeating the exact same Value twice on one page.",
		Symbols: []string{"ShortID", "ShortIDConfig"},
		Related: []string{"copybutton", "detaillist", "factbox"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Default length, custom length, and short identifiers",
				Description: "Copy the complete UUID, 12-character digest prefix, or short code without ellipsis.",
				Demo:        exampleShortIDLengths,
				Source:      []string{"exampleShortIDLengths"},
			},
		},
	},
	"tag": {
		Use:     "Compact labels, filter links, or removable chips. Use StatusBadge for non-interactive states or FilterChipBar for an active-filter bar with Clear all.",
		Notes:   "Label is required. Variant defaults to StatusNeutral (StatusNeutral, StatusInfo, StatusSuccess, StatusWarning, StatusDanger). Href turns the tag into a link. Dismiss adds a × removal anchor and requires Island (Endpoint and Signal); DismissMethod defaults to GET (use POST for mutations; DismissBody requires a non-GET method) and DismissLabel defaults to localized \"Remove <Label>\".",
		Symbols: []string{"Tag", "TagConfig"},
		Related: []string{"statusbadge", "statuspill", "filterchipbar"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Static, linked, and dismissible tags",
				Description: "Compare plain labels and filter links with a server-backed dismissible tag bound to its own island signal.",
				RenderCtx:   exampleTagStaticLinkedAndDismissible,
				Source:      []string{"exampleTagStaticLinkedAndDismissible"},
				Setup:       []string{"exampleTagDismissibleRegion", "guideServeTagDismiss"},
			},
		},
	},
	"statusbadge": {
		Use:     "Inline semantic status indicator where visible text always pairs with tone color and an optional leading dot. Use StatusPill for neutral or accent version kickers, or Tag for clickable and removable chips.",
		Notes:   "Label is required. Variant defaults to StatusNeutral (StatusNeutral, StatusInfo, StatusSuccess, StatusWarning, StatusDanger). Set Dot: true to add a decorative tone circle before the label while keeping the text self-explanatory without color.",
		Symbols: []string{"StatusBadge", "StatusBadgeConfig"},
		Related: []string{"statuspill", "tag", "pollingindicator"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Semantic tones with dots vs StatusPill",
				Description: "Show every StatusBadge variant with text and optional dot alongside StatusPill kickers.",
				Demo:        exampleStatusBadgeVsPill,
				Source:      []string{"exampleStatusBadgeVsPill"},
			},
		},
	},
	"statuspill": {
		Use:     "Presentational kicker pill for versions, release channels, or environment labels with an optional leading dot. Use StatusBadge when semantic success, warning, or danger colors are needed.",
		Notes:   "Label is required unless Slice is set. Tone defaults to StatusPillNeutral (muted text on surface); StatusPillAccent uses full-strength text on a soft surface with a primary dot. Dot: true prepends an aria-hidden dot indicator. Slice (a *store.Slice[string], with Ctx) binds the label to a client signal or a store.Computed slice: the server paints the request's value and the runtime replaces the text when the signal changes.",
		Symbols: []string{"StatusPill", "StatusPillConfig", "StatusPillTone"},
		Related: []string{"statusbadge", "tag", "pollingindicator"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "With and without the leading dot",
				Description: "Compare the same neutral and accent pills with Dot false and Dot true.",
				Demo:        exampleStatusPillDotComparison,
				Source:      []string{"exampleStatusPillDotComparison"},
			},
		},
	},
	"rating-display": {
		Use:     "Read-only score display rendered as a single role=\"img\" element with an accessible name. Use RatingInput (/components/rating) to collect a user rating in a form.",
		Notes:   "Max defaults to 5 and Value is a float64 within 0..Max: whole numbers render full/empty glyphs and fractional scores (such as 4.8 or 3.3) partially fill the boundary glyph without inline CSS or JavaScript. Label defaults to localized \"<Value> out of <Max>\". Supports Shape (star, heart, thumb, fire, diamond, circle, square), custom Icon (currentColor SVG), and Size (RatingSizeSmall, RatingSizeDefault, RatingSizeLarge).",
		Symbols: []string{"Rating", "RatingDisplayConfig"},
		Related: []string{"rating", "statcard", "factbox"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Read-only average vs editable RatingInput",
				Description: "Contrast read-only Rating glyphs and shapes with an interactive RatingInput radio group.",
				Demo:        exampleRatingDisplayVsInput,
				Source:      []string{"exampleRatingDisplayVsInput"},
			},
		},
	},
}

func exampleBannerActionAndDismiss() render.HTML {
	return ui.Banner(ui.BannerConfig{
		ID:          "guide-banner-maintenance",
		Title:       "Scheduled maintenance",
		Body:        "Primary database failover testing runs Sunday 02:00 UTC for 10 minutes.",
		Variant:     ui.BannerWarn,
		Dismissible: true,
		DismissID:   "guide-banner-maintenance",
		Action: ui.LinkButton(ui.LinkButtonConfig{
			Label:   "Read reactivity guide",
			Href:    "/docs/reactivity",
			Variant: ui.ButtonSecondary,
		}),
	})
}

func exampleBannerVariants() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		ui.Banner(ui.BannerConfig{
			ID:      "guide-banner-info",
			Title:   "New region available",
			Body:    "Deployments can now target eu-central-1 from workspace settings.",
			Variant: ui.BannerInfo,
		}),
		ui.Banner(ui.BannerConfig{
			ID:      "guide-banner-success",
			Title:   "Certificate renewed",
			Body:    "TLS certificates for api.example.com are valid through December 2027.",
			Variant: ui.BannerSuccess,
		}),
		ui.Banner(ui.BannerConfig{
			ID:      "guide-banner-danger",
			Title:   "Webhook deliveries paused",
			Body:    "Endpoint returned 503 for 15 consecutive attempts.",
			Variant: ui.BannerDanger,
		}),
		ui.Banner(ui.BannerConfig{
			ID:      "guide-banner-strip",
			Title:   "Release notes",
			Body:    "v1.4 adds drag-dismiss drawers, container-aware layouts, and improved keyboard navigation.",
			Variant: ui.BannerInfo,
			Strip:   true,
			Action: ui.Link(ui.LinkConfig{
				Text: "Browse docs",
				Href: "/docs/",
			}),
		}),
	)
}

func exampleCalloutAdviceAndWarning() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		ui.Callout(ui.CalloutConfig{
			ID:      "guide-callout-advice",
			Title:   "Start with server HTML",
			Variant: ui.StatusInfo,
		},
			html.Paragraph(html.TextConfig{},
				render.Text("Render the initial state on the server, then layer signals or islands only where the screen mutates in place.")),
		),
		ui.Callout(ui.CalloutConfig{
			ID:       "guide-callout-standing-warning",
			Title:    "Standing migration caveat",
			Variant:  ui.StatusWarning,
			Standing: true,
		},
			html.Paragraph(html.TextConfig{},
				render.Text("Setting Standing keeps the warning frame without emitting role=\"alert\", so screen readers reach it in normal document order.")),
		),
	)
}

func exampleCalloutTones() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		ui.Callout(ui.CalloutConfig{
			ID:      "guide-callout-success",
			Title:   "Checksums verified",
			Variant: ui.StatusSuccess,
		}, render.Text("All release artifacts match the published manifest.")),
		ui.Callout(ui.CalloutConfig{
			ID:       "guide-callout-danger",
			Title:    "Irreversible deletion",
			Variant:  ui.StatusDanger,
			Standing: true,
		}, render.Text("Deleting an organization permanently removes its API keys and audit log.")),
		ui.Callout(ui.CalloutConfig{
			ID:      "guide-callout-neutral",
			Title:   "Reference note",
			Variant: ui.StatusNeutral,
		}, render.Text("Default timeouts apply when no per-route deadline is configured.")),
	)
}

func exampleNotificationPersistentVsToast() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		ui.Notification(ui.NotificationConfig{
			ID:      "guide-notification-persistent",
			Title:   "Export ready to download",
			Body:    "Persistent inline notifications stay visible in document flow while the reader reviews the page.",
			Variant: ui.StatusInfo,
		}),
		ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter},
			interactive.ToastOnClick(
				ui.Button(ui.ButtonConfig{
					ID:      "guide-notification-toast-btn",
					Label:   "Fire transient toast instead",
					Variant: ui.ButtonSecondary,
				}),
				interactive.Toast{
					Variant: "success",
					Title:   "Export link copied",
					Body:    "Transient toasts appear in the viewport stack and dismiss automatically.",
					TTLMs:   4000,
				},
			),
			ui.Link(ui.LinkConfig{
				Text: "Compare with Toast",
				Href: "/components/toast",
			}),
		),
	)
}

func exampleNotificationVariants() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapSM},
		ui.Notification(ui.NotificationConfig{
			ID:      "guide-notification-info",
			Title:   "Indexing queued",
			Body:    "Search results update within a few seconds.",
			Variant: ui.StatusInfo,
		}),
		ui.Notification(ui.NotificationConfig{
			ID:      "guide-notification-success",
			Title:   "API key rotated",
			Body:    "Previous credentials remain valid for 15 minutes.",
			Variant: ui.StatusSuccess,
		}),
		ui.Notification(ui.NotificationConfig{
			ID:      "guide-notification-warning",
			Title:   "Approaching quota",
			Body:    "85% of monthly webhook volume has been used.",
			Variant: ui.StatusWarning,
		}),
		ui.Notification(ui.NotificationConfig{
			ID:      "guide-notification-danger",
			Title:   "Billing payment failed",
			Body:    "Update the card on file before the next renewal.",
			Variant: ui.StatusDanger,
		}),
	)
}

func exampleNotificationBellLiveCount() render.HTML {
	trigger := ui.NotificationBellTrigger(context.Background(), ui.NotificationBellConfig{
		ID:           "guide-bell-trigger",
		Name:         "guide-bell",
		Label:        "Inbox",
		Href:         "/components/notificationbell",
		UnreadCount:  3,
		SignalUnread: "guide-bell-unread",
	})
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter},
			trigger,
			interactive.SetLocal(
				ui.Button(ui.ButtonConfig{
					ID:      "guide-bell-set-five",
					Label:   "Set 5 unread",
					Variant: ui.ButtonSecondary,
				}),
				"guide-bell-unread",
				"5",
			),
			interactive.SetLocal(
				ui.Button(ui.ButtonConfig{
					ID:      "guide-bell-set-one",
					Label:   "Set 1 unread",
					Variant: ui.ButtonSecondary,
				}),
				"guide-bell-unread",
				"1",
			),
			interactive.SetLocal(
				ui.Button(ui.ButtonConfig{
					ID:      "guide-bell-mark-read",
					Label:   "Mark all read",
					Variant: ui.ButtonGhost,
				}),
				"guide-bell-unread",
				"",
			),
		),
		ui.Muted(render.Text("Select the bell to open the mounted popover; the buttons update both the visible badge and the anchor's spoken aria-label.")),
	)
}

func exampleToastClientStacking() render.HTML {
	return ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM},
		interactive.ToastOnClick(
			ui.Button(ui.ButtonConfig{
				ID:      "guide-toast-info",
				Label:   "Info (4s)",
				Variant: ui.ButtonPrimary,
			}),
			interactive.Toast{
				Variant: "info",
				Title:   "Draft saved",
				Body:    "Auto-dismisses after 4 seconds.",
				TTLMs:   4000,
			},
		),
		interactive.ToastOnClick(
			ui.Button(ui.ButtonConfig{
				ID:      "guide-toast-warning",
				Label:   "Warning (6s)",
				Variant: ui.ButtonSecondary,
			}),
			interactive.Toast{
				Variant: "warning",
				Title:   "Rate limit at 90%",
				Body:    "Stacks alongside active toasts without replacing them.",
				TTLMs:   6000,
			},
		),
		interactive.ToastOnClick(
			ui.Button(ui.ButtonConfig{
				ID:      "guide-toast-danger",
				Label:   "Persistent error",
				Variant: ui.ButtonDanger,
			}),
			interactive.Toast{
				Variant: "danger",
				Title:   "Sync rejected",
				Body:    "TTLMs: 0 stays open until dismissed.",
				TTLMs:   0,
			},
		),
	)
}

func exampleToastServerRPC() render.HTML {
	return ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM},
		ui.Button(ui.ButtonConfig{
			ID:         "guide-toast-server-header",
			Label:      "Server X-Gofastr-Toast",
			Variant:    ui.ButtonPrimary,
			ExtraAttrs: interactive.Post("/__site/toast/push").WithBody("{}").Attrs(),
		}),
		ui.Button(ui.ButtonConfig{
			ID:      "guide-toast-rpc-success",
			Label:   "RPC OnSuccessToast",
			Variant: ui.ButtonSecondary,
			ExtraAttrs: interactive.Post("/__site/toggle/noop").
				WithBody("{}").
				OnSuccessToast("Settings saved").
				Attrs(),
		}),
		ui.Button(ui.ButtonConfig{
			ID:      "guide-toast-rpc-error",
			Label:   "RPC OnErrorToast",
			Variant: ui.ButtonSecondary,
			ExtraAttrs: interactive.Post("/__site/interactive/error").
				WithBody("{}").
				OnErrorToast("Save failed").
				Attrs(),
		}),
	)
}

func exampleEmptyStateNoRecordsVsNoMatches() render.HTML {
	return ui.Grid(ui.GridConfig{Min: "16rem", Gap: ui.GapMD},
		ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Outlined: true},
			ui.EmptyState(ui.EmptyStateConfig{
				ID:           "guide-empty-first-run",
				HeadingLevel: 3,
				Title:        "No webhooks configured",
				Description:  "Add an endpoint to receive delivery events when records change.",
				Action: ui.LinkButton(ui.LinkButtonConfig{
					Label:   "Read webhook guide",
					Href:    "/docs/",
					Variant: ui.ButtonPrimary,
				}),
			}),
		),
		ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Outlined: true},
			ui.EmptyState(ui.EmptyStateConfig{
				ID:           "guide-empty-no-matches",
				HeadingLevel: 3,
				Title:        "No matching invoices",
				Description:  "No records match status=overdue and currency=EUR.",
				Action: ui.LinkButton(ui.LinkButtonConfig{
					Label:   "Clear filters",
					Href:    "/components/emptystate",
					Variant: ui.ButtonSecondary,
				}),
			}),
		),
	)
}

func exampleEmptyStateCompact() render.HTML {
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Outlined: true},
		ui.EmptyState(ui.EmptyStateConfig{
			ID:           "guide-empty-compact",
			HeadingLevel: 3,
			Compact:      true,
			Title:        "No notes yet",
			Description:  "Notes added to this account will appear in this panel.",
		}),
	)
}

func exampleSpinnerBusyRegion() render.HTML {
	busy := ui.Box(ui.BoxConfig{
		ID:         "guide-spinner-busy-box",
		Pad:        ui.BoxPadMD,
		Outlined:   true,
		ExtraAttrs: html.Attrs{"aria-busy": "true"},
	},
		ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter},
			ui.Spinner(ui.SpinnerConfig{
				ID:     "guide-spinner-busy-indicator",
				Size:   ui.SpinnerSm,
				Inline: true,
				Label:  "Syncing workspace records",
			}),
			render.Text("Syncing 42 workspace records…"),
		),
	)
	done := ui.Notification(ui.NotificationConfig{
		ID:      "guide-spinner-complete",
		Title:   "Sync complete",
		Body:    "All 42 workspace records are up to date.",
		Variant: ui.StatusSuccess,
	})
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		ui.Tabs(ui.TabsConfig{
			ID:         "guide-spinner-tabs",
			SignalName: "guide-spinner-region",
			Tabs: []ui.TabItem{
				{Label: "Busy region", Content: busy},
				{Label: "Completed", Content: done},
			},
		}),
		ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter},
			ui.Button(ui.ButtonConfig{
				ID:      "guide-spinner-live-rpc",
				Label:   "Run 500ms sync",
				Variant: ui.ButtonPrimary,
				ExtraAttrs: interactive.Post("/__site/optimistic/slow").
					WithBody("{}").
					OnSuccessToast("Sync complete").
					OnSuccess(interactive.AfterText("Synced")).
					Attrs(),
			}),
			ui.Muted(render.Text("Posts to /__site/optimistic/slow and sets aria-busy while in flight.")),
		),
	)
}

func exampleSpinnerVariantsAndSizes() render.HTML {
	return ui.Cluster(ui.ClusterConfig{Gap: ui.GapLG, Align: ui.AlignCenter},
		ui.Spinner(ui.SpinnerConfig{ID: "guide-spinner-sm", Size: ui.SpinnerSm, Label: "Loading small ring"}),
		ui.Spinner(ui.SpinnerConfig{ID: "guide-spinner-md", Size: ui.SpinnerMd, Label: "Loading medium ring"}),
		ui.Spinner(ui.SpinnerConfig{ID: "guide-spinner-lg", Size: ui.SpinnerLg, Label: "Loading large ring"}),
		ui.Spinner(ui.SpinnerConfig{ID: "guide-spinner-dots", Variant: ui.SpinnerDots, Label: "Loading dots"}),
		ui.Spinner(ui.SpinnerConfig{ID: "guide-spinner-grid", Variant: ui.SpinnerGrid, Label: "Loading grid"}),
	)
}

func exampleProgressDeterminateAndIndeterminate() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		ui.Progress(ui.ProgressConfig{
			ID:          "guide-progress-upload",
			Value:       48,
			Max:         120,
			Label:       "Media upload",
			ShowLabel:   true,
			Description: "48 of 120 files uploaded",
		}),
		ui.Progress(ui.ProgressConfig{
			ID:          "guide-progress-quota",
			Value:       92,
			Max:         100,
			Label:       "Storage quota",
			ShowLabel:   true,
			Description: "46 GB of 50 GB used",
		}),
		ui.Progress(ui.ProgressConfig{
			ID:          "guide-progress-indeterminate",
			Value:       -1,
			Label:       "Rebuilding search index",
			ShowLabel:   true,
			Description: "Negative Value renders an indeterminate sweep.",
		}),
	)
}

func exampleSkeletonReplaceWithContent() render.HTML {
	loading := ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		ui.SkeletonAvatar(ui.SkeletonAvatarConfig{ID: "guide-skel-avatar", Label: "Loading assignee"}),
		ui.SkeletonRow(ui.SkeletonRowConfig{ID: "guide-skel-row-link", Label: "Loading linked row"}),
		ui.SkeletonRow(ui.SkeletonRowConfig{ID: "guide-skel-row-plain", HideChevron: true, Label: "Loading static row"}),
		ui.SkeletonCard(ui.SkeletonCardConfig{ID: "guide-skel-card", BodyLines: 2, ShowFooter: true, Label: "Loading summary card"}),
	)
	loaded := ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter},
			ui.Avatar(ui.AvatarConfig{Name: "Mina Chen", Status: ui.AvatarOnline}),
			ui.Stack(ui.StackConfig{Gap: ui.GapNone},
				html.Span(html.TextConfig{}, render.Text("Mina Chen")),
				ui.Muted(render.Text("Payments on-call")),
			),
		),
		ui.DetailList(ui.DetailListConfig{
			Spread: true,
			Items: []ui.DetailItem{
				{Label: "Region", Value: render.Text("us-east-1")},
				{Label: "Plan", Value: render.Text("Enterprise")},
			},
		}),
		ui.Card(ui.CardConfig{
			ID:           "guide-skel-loaded-card",
			Heading:      "Monthly summary",
			HeadingLevel: 3,
			Footer:       ui.Muted(render.Text("Updated 2 minutes ago")),
		},
			html.Paragraph(html.TextConfig{}, render.Text("All 14 scheduled jobs finished within target latency.")),
		),
	)
	return ui.Tabs(ui.TabsConfig{
		ID:         "guide-skeleton-tabs",
		SignalName: "guide-skeleton-state",
		Tabs: []ui.TabItem{
			{Label: "Loading", Content: loading},
			{Label: "Loaded", Content: loaded},
		},
	})
}

func exampleSkeletonTimelineSwap() render.HTML {
	placeholder := ui.SkeletonTimeline(ui.SkeletonTimelineConfig{
		ID:    "guide-skel-timeline-placeholder",
		Rows:  3,
		Label: "Loading release history",
	})
	loaded := ui.Timeline(ui.TimelineConfig{
		ID: "guide-skel-timeline-loaded",
		Events: []ui.TimelineEvent{
			{Title: "Promoted to production", When: "2m ago", Machine: "2026-12-13T14:30:00Z", Body: render.Text("100% traffic serving v2.14.0."), Variant: ui.TimelineSuccess},
			{Title: "Canary verified", When: "12m ago", Machine: "2026-12-13T14:20:00Z", Body: render.Text("Error rate stayed below 0.02%."), Variant: ui.TimelineInfo},
			{Title: "Build packaged", When: "18m ago", Machine: "2026-12-13T14:14:00Z", Body: render.Text("Artifact digest recorded in release log.")},
		},
	})
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		ui.Muted(render.Text("Activity feed region")),
		ui.Tabs(ui.TabsConfig{
			ID:         "guide-skel-timeline-tabs",
			SignalName: "guide-skel-timeline-state",
			Tabs: []ui.TabItem{
				{Label: "Loading", Content: placeholder},
				{Label: "Loaded", Content: loaded},
			},
		}),
		ui.Muted(render.Text("Footer stays aligned underneath the region.")),
	)
}

func exampleSkeletonLineBreadcrumb() render.HTML {
	placeholder := ui.SkeletonLine(ui.SkeletonLineConfig{
		ID:    "guide-skel-line-placeholder",
		Label: "Loading breadcrumb trail",
	})
	loaded := ui.Breadcrumbs(ui.BreadcrumbsConfig{
		ID:    "guide-skel-line-crumbs",
		Label: "Loaded location",
	},
		ui.Crumb{Text: "Components", Href: "/components/"},
		ui.Crumb{Text: "Feedback", Href: "/components/skeletonline"},
		ui.Crumb{Text: "Invoice #1042", Current: true},
	)
	return ui.Tabs(ui.TabsConfig{
		ID:         "guide-skel-line-tabs",
		SignalName: "guide-skel-line-state",
		Tabs: []ui.TabItem{
			{Label: "Loading", Content: placeholder},
			{Label: "Loaded", Content: loaded},
		},
	})
}

func examplePollingIndicatorStates() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		ui.Cluster(ui.ClusterConfig{Gap: ui.GapLG, Align: ui.AlignCenter},
			ui.PollingIndicator(ui.PollingIndicatorConfig{
				ID:    "guide-poll-active",
				Label: "Live · updated 5s ago",
			}),
			ui.PollingIndicator(ui.PollingIndicatorConfig{
				ID:     "guide-poll-paused",
				Label:  "Paused · last sync 14:20 UTC",
				Paused: true,
			}),
			ui.PollingIndicator(ui.PollingIndicatorConfig{
				ID:     "guide-poll-stale",
				Label:  "Stale · retrying in 30s",
				Paused: true,
			}),
		),
		ui.Tabs(ui.TabsConfig{
			ID:         "guide-poll-tabs",
			SignalName: "guide-poll-mode",
			Tabs: []ui.TabItem{
				{
					Label:   "Polling",
					Content: ui.PollingIndicator(ui.PollingIndicatorConfig{ID: "guide-poll-tab-live", Label: "Live · every 5s"}),
				},
				{
					Label:   "Paused",
					Content: ui.PollingIndicator(ui.PollingIndicatorConfig{ID: "guide-poll-tab-paused", Label: "Stopped · manual refresh only", Paused: true}),
				},
			},
		}),
	)
}

func exampleConsentBannerAsk() render.HTML {
	return ui.ConsentBanner(ui.ConsentBannerConfig{
		Title:      "Acme uses cookies",
		Body:       "Some cookies are needed for the shop to work. The others stay off unless you allow them.",
		PolicyHref: "/cookies",
		Action:     "/__gallery/demo-form?demo=consentbanner",
		Categories: []ui.ConsentCategory{
			{Name: "necessary", Label: "Strictly necessary", Help: "Your cart and sign-in.", Locked: true},
			{Name: "analytics", Label: "Analytics", Help: "Counts visits so we can see which pages help."},
			{Name: "ads", Label: "Advertising", Help: "Shows Acme ads on other sites."},
		},
	})
}

func exampleConsentBannerNotice() render.HTML {
	return ui.ConsentBanner(ui.ConsentBannerConfig{
		Title:      "Cookies",
		Body:       "Acme sets only the cookies it needs to work.",
		PolicyHref: "/cookies",
		Action:     "/__gallery/demo-form?demo=consentbanner",
		Notice:     true,
	})
}

func exampleConsentSettings() render.HTML {
	return ui.ConsentSettings(ui.ConsentBannerConfig{
		Title:      "Your cookie choices",
		Body:       "Change your choice at any time.",
		PolicyHref: "/cookies",
		Action:     "/__gallery/demo-form?demo=consentbanner",
		Categories: []ui.ConsentCategory{
			{Name: "necessary", Label: "Strictly necessary", Locked: true},
			{Name: "analytics", Label: "Analytics", Checked: true},
			{Name: "ads", Label: "Advertising"},
		},
	})
}

func exampleNetworkRetryBannerRecovery() render.HTML {
	banner := interactive.BindAttr(
		ui.NetworkRetryBanner(ui.NetworkRetryBannerConfig{
			ID:             "guide-network-retry",
			HealthEndpoint: "/__site/livedash/health",
			Title:          "Connection lost",
			Description:    "Live updates are paused. Select Retry now to probe /__site/livedash/health.",
			RetryLabel:     "Retry now",
		}),
		"guide-network-retry-hidden",
		"hidden",
	)
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM},
			interactive.SetLocal(
				ui.Button(ui.ButtonConfig{
					ID:      "guide-network-show-offline",
					Label:   "Simulate connection loss",
					Variant: ui.ButtonPrimary,
				}),
				"guide-network-retry-hidden",
				"false",
			),
			ui.Button(ui.ButtonConfig{
				ID:      "guide-network-trigger-500",
				Label:   "Trigger 500 RPC",
				Variant: ui.ButtonSecondary,
				ExtraAttrs: interactive.Post("/__site/interactive/error").
					WithBody("{}").
					OnErrorToast("Request failed").
					Attrs(),
			}),
		),
		banner,
		ui.Muted(render.Text("Simulate connection loss reveals the offline banner; selecting Retry now probes /__site/livedash/health (204) and hides it on recovery.")),
	)
}

func exampleRecordSummaryMinimalVsFull() render.HTML {
	full := ui.RecordSummary(ui.RecordSummaryConfig{
		ID:           "guide-record-full",
		HeadingLevel: 3,
		Eyebrow:      "REL-412 · Billing API",
		Title:        "Release v2.14.0 (with metadata)",
		Description:  "Adds idempotency keys to webhook retries and lowers p95 checkout latency.",
		Tone:         ui.RecordSummaryToneSuccess,
		Status:       ui.StatusBadge(ui.StatusBadgeConfig{Label: "Deployed", Variant: ui.StatusSuccess, Dot: true}),
		Highlight: ui.Callout(ui.CalloutConfig{
			Title:   "Next check · 14:30 UTC",
			Variant: ui.StatusInfo,
		}, render.Text("Auto-rollback triggers if p95 latency stays above 250 ms.")),
		Metrics: ui.MetricBand(ui.MetricBandConfig{
			Label: "Release metrics",
			Items: []ui.MetricBandItem{
				{Label: "Error rate", Value: "0.01%", Hint: "24h window"},
				{Label: "Latency p95", Value: "118 ms", Hint: "down 24 ms"},
				{Label: "Regions", Value: "4 / 4", Hint: "all healthy"},
				{Label: "Throughput", Value: "18.2k", Hint: "req / min"},
				{Label: "Canary", Value: "100%", Hint: "promoted"},
			},
		}),
		Aside: ui.Stack(ui.StackConfig{Gap: ui.GapSM},
			ui.AvatarGroup(ui.AvatarGroupConfig{
				Avatars: []ui.AvatarConfig{
					{Name: "Mina Chen", Status: ui.AvatarOnline},
					{Name: "Devon Park", Status: ui.AvatarOnline},
					{Name: "Aiko Tan", Status: ui.AvatarAway},
					{Name: "Luis Ortega", Status: ui.AvatarOnline},
				},
				Max: 3, Label: "Release responders", ShowNames: true,
			}),
			ui.DetailList(ui.DetailListConfig{
				Spread: true,
				Items: []ui.DetailItem{
					{Label: "Owner", Value: render.Text("Mina Chen")},
					{Label: "Window", Value: render.Text("14:10 UTC")},
				},
			}),
		),
		Actions: ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM},
			ui.LinkButton(ui.LinkButtonConfig{
				Label:   "View docs",
				Href:    "/docs/",
				Variant: ui.ButtonPrimary,
			}),
			ui.ToggleAction(ui.ToggleActionConfig{
				ID:               "guide-record-ack",
				Endpoint:         "/__site/toggle/noop",
				UntoggleEndpoint: "/__site/toggle/noop",
				IdleLabel:        "Acknowledge",
				CommittedLabel:   "Acknowledged",
				Variant:          ui.ButtonSecondary,
			}),
		),
		Footer: ui.Muted(render.Text("Verified by automated canary · Zero rollbacks")),
	})
	minimal := ui.RecordSummary(ui.RecordSummaryConfig{
		ID:           "guide-record-minimal",
		HeadingLevel: 3,
		Title:        "Release v2.14.0 (minimal)",
		Description:  "Adds idempotency keys to webhook retries and lowers p95 checkout latency.",
		Status:       ui.StatusBadge(ui.StatusBadgeConfig{Label: "Deployed", Variant: ui.StatusSuccess, Dot: true}),
	})
	return ui.Stack(ui.StackConfig{Gap: ui.GapLG}, full, minimal)
}

func exampleDetailListValues() render.HTML {
	return ui.DetailList(ui.DetailListConfig{
		Items: []ui.DetailItem{
			{Label: "Region", Value: render.Text("us-east-1")},
			{Label: "Status", Value: ui.StatusBadge(ui.StatusBadgeConfig{Label: "Healthy", Variant: ui.StatusSuccess, Dot: true})},
			{Label: "Webhook endpoint", Value: render.Text("https://hooks.payments.internal.example.com/v2/events/invoices-and-settlements")},
			{Label: "Notes", Value: render.HTML("")},
		},
	})
}

func exampleDetailListLayouts() render.HTML {
	return ui.Grid(ui.GridConfig{Min: "16rem", Gap: ui.GapLG},
		ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Outlined: true},
			ui.DetailList(ui.DetailListConfig{
				Spread: true,
				Items: []ui.DetailItem{
					{Label: "Plan", Value: render.Text("Pro")},
					{Label: "Seats", Value: render.Text("14 of 20")},
					{Label: "Renewal", Value: render.Text("Jan 1, 2027")},
				},
			}),
		),
		ui.DetailList(ui.DetailListConfig{
			Stacked: true,
			Items: []ui.DetailItem{
				{Label: "Account ID", Value: render.Text("acct_01J9M4Q2W7")},
				{Label: "Backup email", Value: render.HTML("")},
			},
		}),
	)
}

func exampleFactBoxBesideAndBelow() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapLG},
		ui.Grid(ui.GridConfig{Min: "16rem", Gap: ui.GapMD},
			ui.Card(ui.CardConfig{
				ID:           "guide-factbox-main",
				Heading:      "Primary cluster",
				HeadingLevel: 3,
				Description:  "Serving production reads and writes with automatic failover.",
			}),
			ui.Grid(ui.GridConfig{Min: "8rem", Gap: ui.GapSM},
				ui.FactBox(ui.FactBoxConfig{ID: "guide-fact-region", Label: "Region", Value: "us-east-1"}),
				ui.FactBox(ui.FactBoxConfig{
					ID:        "guide-fact-state",
					Label:     "State",
					ValueHTML: ui.StatusBadge(ui.StatusBadgeConfig{Label: "Healthy", Variant: ui.StatusSuccess, Dot: true}),
				}),
				ui.FactBox(ui.FactBoxConfig{
					ID:        "guide-fact-note",
					Label:     "Maintenance window",
					Value:     "Sundays 02:00-03:00 UTC · Zero-downtime minor upgrades",
					FullWidth: true,
				}),
			),
		),
		ui.Cluster(ui.ClusterConfig{Gap: ui.GapXL},
			ui.FactBox(ui.FactBoxConfig{ID: "guide-fact-kpi-uptime", Label: "30-day uptime", Value: "99.99%", Style: ui.FactStyleValueFirst}),
			ui.FactBox(ui.FactBoxConfig{ID: "guide-fact-kpi-p95", Label: "Median latency", Value: "18 ms", Style: ui.FactStyleValueFirst}),
		),
	)
}

func exampleEntryListRankedAndWrapping(ctx context.Context) render.HTML {
	q := guideQuery(ctx)
	author, topic := q.Get("author"), q.Get("topic")
	type taggedEntry struct {
		author string
		topic  string
		entry  ui.Entry
	}
	all := []taggedEntry{
		{
			author: "mina",
			entry: ui.Entry{
				ID:     "guide-entry-11",
				Title:  "Designing server-first interfaces with islands and query strings",
				Href:   "/docs/reactivity",
				Source: "gofastr.dev",
				Meta: render.Join(
					render.Text("184 points by "),
					ui.Link(ui.LinkConfig{Href: "/components/entrylist?author=mina", Text: "mina"}),
					render.Text(" · 2 hours ago"),
				),
			},
		},
		{
			entry: ui.Entry{
				ID:     "guide-entry-12",
				Title:  "Long wrapping title: lessons from running deterministic end-to-end accessibility and layout overflow checks across every route at 320px and desktop viewports",
				Href:   "/docs/",
				Source: "engineering.example.org",
			},
		},
		{
			topic: "audit",
			entry: ui.Entry{
				ID:    "guide-entry-13",
				Title: "Ask: how do you structure audit trails for multi-tenant billing updates?",
				Href:  "/components/entrylist?topic=audit",
				Meta:  render.Text("42 comments · 5 hours ago"),
			},
		},
	}
	entries := make([]ui.Entry, 0, len(all))
	for _, item := range all {
		if (author != "" && item.author != author) || (topic != "" && item.topic != topic) {
			continue
		}
		entries = append(entries, item.entry)
	}
	list := ui.EntryList(ui.EntryListConfig{
		ID:      "guide-entry-list-ranked",
		Label:   "Engineering reading list",
		Ranked:  true,
		Start:   11,
		Entries: entries,
	})
	if author == "" && topic == "" {
		return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true}, list)
	}
	filterParts := make([]string, 0, 2)
	if author != "" {
		filterParts = append(filterParts, "author="+author)
	}
	if topic != "" {
		filterParts = append(filterParts, "topic="+topic)
	}
	filterLabel := strings.Join(filterParts, "&")
	banner := ui.Callout(ui.CalloutConfig{Variant: ui.StatusInfo, Title: "Active query filter: " + filterLabel},
		render.Join(
			render.Text("Showing matching entries for ?"+filterLabel+". "),
			ui.Link(ui.LinkConfig{Href: "/components/entrylist", Text: "Clear filter"}),
		),
	)
	if len(entries) == 0 {
		return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true}, banner)
	}
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapMD}, banner, list),
	)
}

func exampleEntryListUnrankedDirectory() render.HTML {
	return ui.EntryList(ui.EntryListConfig{
		ID:    "guide-entry-list-directory",
		Label: "Release notes and architecture reading list",
		Entries: []ui.Entry{
			{
				Title:  "Reactivity ladder: when to use query strings, islands, polling, or SSE",
				Href:   "/docs/reactivity",
				Source: "docs",
				Meta:   render.Text("Architecture guide · updated Dec 2026"),
			},
			{
				Title:  "Intercepting routes: opening detail screens as drawers over lists",
				Href:   "/examples/catalog",
				Source: "example",
				Meta:   render.Text("Live catalog demo · canonical URL + slide-over drawer"),
			},
			{
				Title:  "Headless primitives: accessible behavior without opinionated CSS",
				Href:   "/headless/",
				Source: "reference",
				Meta:   render.Text("86 primitives · WAI-ARIA + keyboard contracts"),
			},
		},
	})
}

func exampleTimelineDatedAndDetailed(ctx context.Context) render.HTML {
	actor := guideQuery(ctx).Get("actor")
	type actorEvent struct {
		actor string
		event ui.TimelineEvent
	}
	all := []actorEvent{
		{
			event: ui.TimelineEvent{
				Title:   "Production rollout completed",
				When:    "Dec 13, 14:32 UTC",
				Machine: "2026-12-13T14:32:00Z",
				Variant: ui.TimelineSuccess,
				Icon:    "check",
				Body:    render.Text("All regions serving release v2.14.0 with nominal latency."),
			},
		},
		{
			event: ui.TimelineEvent{
				Title:   "Canary paused for inspection",
				When:    "Dec 13, 14:18 UTC",
				Machine: "2026-12-13T14:18:00Z",
				Variant: ui.TimelineWarn,
				Icon:    "warning",
				Body:    render.Text("Authorization p95 rose to 620 ms during initial 10% traffic shift. Traffic held automatically while connection pools warmed and read replicas caught up before resuming the rollout."),
			},
		},
		{
			actor: "mina",
			event: ui.TimelineEvent{
				Lead: render.Join(
					ui.Link(ui.LinkConfig{Href: "/components/timeline?actor=mina", Text: "Mina Chen"}),
					render.Text(" promoted build "),
					html.Code(html.TextConfig{}, render.Text("v2.14.0")),
					render.Text(" to staging"),
				),
				When:    "Dec 13, 13:55 UTC",
				Machine: "2026-12-13T13:55:00Z",
				Variant: ui.TimelineInfo,
			},
		},
		{
			event: ui.TimelineEvent{
				Title:   "Prior attempt aborted",
				When:    "Dec 12, 22:05 UTC",
				Machine: "2026-12-12T22:05:00Z",
				Variant: ui.TimelineDanger,
				Icon:    "danger",
				Body:    render.Text("Schema migration dry-run detected a missing index; rolled back cleanly."),
			},
		},
	}
	events := make([]ui.TimelineEvent, 0, len(all))
	for _, item := range all {
		if actor != "" && item.actor != actor {
			continue
		}
		events = append(events, item.event)
	}
	if actor == "" {
		return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true},
			ui.Timeline(ui.TimelineConfig{ID: "guide-timeline-deploy", Events: events}),
		)
	}
	banner := ui.Callout(ui.CalloutConfig{Variant: ui.StatusInfo, Title: "Filtering events by actor: " + actor},
		render.Join(
			render.Text("Showing matching events for ?actor="+actor+". "),
			ui.Link(ui.LinkConfig{Href: "/components/timeline", Text: "Show all actors"}),
		),
	)
	if len(events) == 0 {
		return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true}, banner)
	}
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapMD},
			banner,
			ui.Timeline(ui.TimelineConfig{ID: "guide-timeline-deploy", Events: events}),
		),
	)
}

func commentByline(handle, when, selected string) render.HTML {
	parts := []render.HTML{
		ui.Link(ui.LinkConfig{Href: "/components/commentthread?user=" + handle, Text: handle}),
		render.Text(" · " + when),
	}
	if selected == handle {
		parts = append(parts, render.Text(" "), ui.StatusBadge(ui.StatusBadgeConfig{Label: "Selected", Variant: ui.StatusInfo, Dot: true}))
	}
	return render.Join(parts...)
}

func exampleCommentThreadNested(ctx context.Context) render.HTML {
	user := guideQuery(ctx).Get("user")
	thread := ui.CommentThread(ui.CommentThreadConfig{
		ID:    "guide-comment-thread",
		Label: "Architecture review comments",
		Comments: []ui.Comment{
			{
				ID:     "guide-comment-1",
				Byline: commentByline("mina", "2 hours ago", user),
				Body: render.Join(
					html.Paragraph(html.TextConfig{}, render.Text("Keeping filter state in the URL made sharing views and Back navigation work without extra client code.")),
					html.Paragraph(html.TextConfig{}, render.Text("Should we also preserve sort order on reset?")),
				),
				Replies: []ui.Comment{
					{
						ID:     "guide-comment-2",
						Byline: commentByline("devon", "1 hour ago", user),
						Body:   html.Paragraph(html.TextConfig{}, render.Text("Reset should clear filters back to the default view, including sort.")),
						Replies: []ui.Comment{
							{
								ID:     "guide-comment-3",
								Byline: commentByline("aiko", "35 minutes ago", user),
								Body:   html.Paragraph(html.TextConfig{}, render.Text("Agreed. Below 30rem container width, reply indentation tightens automatically so nested levels stay readable.")),
							},
						},
					},
				},
			},
			{
				ID:     "guide-comment-4",
				Byline: commentByline("luis", "3 hours ago", user),
				Body:   html.Paragraph(html.TextConfig{}, render.Text("Tested on a 320px phone viewport with zero horizontal overflow.")),
			},
		},
	})
	if user == "" {
		return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true}, thread)
	}
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapMD},
			ui.Callout(ui.CalloutConfig{Variant: ui.StatusInfo, Title: "Viewing participant: @" + user},
				render.Join(
					render.Text("Highlighted matching comments for ?user="+user+". "),
					ui.Link(ui.LinkConfig{Href: "/components/commentthread", Text: "Clear participant"}),
				),
			),
			thread,
		),
	)
}

func exampleChangeListAddedRemovedChanged() render.HTML {
	return ui.ChangeList(ui.ChangeListConfig{
		ID:  "guide-changelist-audit",
		Ctx: context.Background(),
		Changes: []ui.Change{
			{Label: "Status", From: render.Text("Draft"), To: render.Text("Published")},
			{Label: "Rate limit", From: render.Text("60 req/min"), To: render.Text("300 req/min")},
			{Label: "Webhook URL", To: render.Text("https://hooks.example.com/events")},
			{Label: "Legacy token", From: render.Text("tok_old_9f2a")},
		},
	})
}

func exampleShortIDLengths() render.HTML {
	return ui.DetailList(ui.DetailListConfig{
		Items: []ui.DetailItem{
			{
				Label: "Default (8 chars)",
				Value: ui.ShortID(ui.ShortIDConfig{
					ID:    "guide-shortid-uuid",
					Value: "9f8b2d41-6c3e-4a7b-91d2-5e8a1c3f7b04",
				}),
			},
			{
				Label: "Custom length (12)",
				Value: ui.ShortID(ui.ShortIDConfig{
					ID:     "guide-shortid-sha",
					Value:  "e3b0c44298fc1c149afbf4c8996fb92427ae41e4",
					Length: 12,
				}),
			},
			{
				Label: "Short value (no ellipsis)",
				Value: ui.ShortID(ui.ShortIDConfig{
					ID:     "guide-shortid-short",
					Value:  "INV-42",
					Length: 8,
				}),
			},
		},
	})
}

func exampleTagDismissibleRegion(dismissed bool) render.HTML {
	if dismissed {
		return ui.Muted(render.Text("Removed beta tag."))
	}
	return ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM},
		ui.Tag(ui.TagConfig{
			ID:            "guide-tag-dismiss-beta",
			Label:         "beta",
			Variant:       ui.StatusInfo,
			Dismiss:       "/components/tag?dismissed=beta",
			DismissLabel:  "Remove beta tag",
			DismissMethod: "POST",
			Island:        headless.Island{Endpoint: "/components/tag", Signal: "guide-tag-dismiss"},
		}),
	)
}

func exampleTagStaticLinkedAndDismissible(ctx context.Context) render.HTML {
	q := guideQuery(ctx)
	dismissed := q.Get("dismissed") == "beta"
	filter := strings.TrimSpace(q.Get("filter"))
	dismissible := interactive.BindHTML(
		ui.Box(ui.BoxConfig{}, exampleTagDismissibleRegion(dismissed)),
		"guide-tag-dismiss",
	)
	items := []render.HTML{
		ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM},
			ui.Tag(ui.TagConfig{ID: "guide-tag-plain", Label: "go", Icon: ui.Icon("tag", ui.IconConfig{Size: "14"})}),
			ui.Tag(ui.TagConfig{ID: "guide-tag-link", Label: "filter: ssr", Variant: ui.StatusInfo, Href: "/components/tag?filter=ssr"}),
			ui.Tag(ui.TagConfig{ID: "guide-tag-warn", Label: "deprecated", Variant: ui.StatusWarning}),
		),
		dismissible,
	}
	if filter != "" {
		items = append(items, ui.Muted(render.Join(
			render.Text("Active tag filter: "+filter+" · "),
			ui.Link(ui.LinkConfig{Href: "/components/tag", Text: "Clear"}),
		)))
	}
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapMD}, items...),
	)
}

func exampleStatusBadgeVsPill() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM},
			ui.StatusBadge(ui.StatusBadgeConfig{ID: "guide-badge-neutral", Label: "Queued", Variant: ui.StatusNeutral, Dot: true}),
			ui.StatusBadge(ui.StatusBadgeConfig{ID: "guide-badge-info", Label: "Syncing", Variant: ui.StatusInfo, Dot: true}),
			ui.StatusBadge(ui.StatusBadgeConfig{ID: "guide-badge-success", Label: "Healthy", Variant: ui.StatusSuccess, Dot: true}),
			ui.StatusBadge(ui.StatusBadgeConfig{ID: "guide-badge-warning", Label: "Degraded", Variant: ui.StatusWarning, Dot: true}),
			ui.StatusBadge(ui.StatusBadgeConfig{ID: "guide-badge-danger", Label: "Outage", Variant: ui.StatusDanger, Dot: true}),
		),
		ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter},
			ui.StatusPill(ui.StatusPillConfig{ID: "guide-badge-compare-pill-neutral", Label: "v2.14.0", Dot: true}),
			ui.StatusPill(ui.StatusPillConfig{ID: "guide-badge-compare-pill-accent", Label: "Canary", Tone: ui.StatusPillAccent, Dot: true}),
			ui.Link(ui.LinkConfig{Text: "See StatusPill", Href: "/components/statuspill"}),
		),
	)
}

func exampleStatusPillDotComparison() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapSM},
		ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM},
			ui.StatusPill(ui.StatusPillConfig{ID: "guide-pill-neutral-plain", Label: "v1.4.0"}),
			ui.StatusPill(ui.StatusPillConfig{ID: "guide-pill-neutral-dot", Label: "v1.4.0", Dot: true}),
		),
		ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM},
			ui.StatusPill(ui.StatusPillConfig{ID: "guide-pill-accent-plain", Label: "Preview", Tone: ui.StatusPillAccent}),
			ui.StatusPill(ui.StatusPillConfig{ID: "guide-pill-accent-dot", Label: "Preview", Tone: ui.StatusPillAccent, Dot: true}),
		),
	)
}

func exampleRatingDisplayVsInput() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter},
			ui.Rating(ui.RatingDisplayConfig{
				ID:    "guide-rating-avg",
				Value: 4.8,
				Max:   5,
				Label: "4.8 out of 5 from 128 reviews",
				Size:  ui.RatingSizeLarge,
			}),
			ui.Muted(render.Text("4.8 (128 reviews)")),
		),
		ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter},
			ui.Rating(ui.RatingDisplayConfig{
				ID:    "guide-rating-mid",
				Value: 3.3,
				Max:   5,
				Label: "3.3 out of 5 from 42 reviews",
				Size:  ui.RatingSizeLarge,
			}),
			ui.Muted(render.Text("3.3 (42 reviews)")),
		),
		ui.Cluster(ui.ClusterConfig{Gap: ui.GapMD, Align: ui.AlignCenter},
			ui.Rating(ui.RatingDisplayConfig{ID: "guide-rating-sm", Value: 5, Size: ui.RatingSizeSmall}),
			ui.Rating(ui.RatingDisplayConfig{ID: "guide-rating-heart", Value: 3.5, Shape: ui.RatingShapeHeart, Size: ui.RatingSizeLarge}),
		),
		ui.RatingInput(ui.RatingConfig{
			ID:    "guide-rating-input",
			Name:  "guide-rating-score",
			Label: "Rate this component",
			Max:   5,
			Value: 4,
		}),
	)
}

func guideSetupNotificationBell(r *router.Router) {
	_, pop := ui.NotificationBell(ui.NotificationBellConfig{
		Name:         "guide-bell",
		Label:        "Inbox",
		Href:         "/components/notificationbell",
		SignalUnread: "guide-bell-unread",
		Items: []ui.NotificationItem{
			{Title: "Deploy finished", Body: "v2.14.0 serving 100% traffic", Time: "2m ago", Unread: true},
		},
	})
	widget.MountBuilder(r, pop)
}

func guideSetupToastStack(r *router.Router) {
	widget.MountBuilder(r, preset.ToastStack("site-toasts").Mount(widget.TopRight))
}

func guideServeToastPush(w http.ResponseWriter, _ *http.Request) {
	ui.AddToastSuccess(w, "Saved", "Pushed from the server via the X-Gofastr-Toast header.", 5000)
	w.WriteHeader(http.StatusNoContent)
}

func guideServeTagDismiss(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(exampleTagDismissibleRegion(r.URL.Query().Get("dismissed") == "beta")))
}
