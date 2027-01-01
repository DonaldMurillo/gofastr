package main

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/icons"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
)

var (
	guideForestTheme = style.RegisterThemeOverride(theme.Default(theme.Overrides{
		Primary:   "#15803D",
		PrimaryFg: "#FFFFFF",
		Dark: &theme.Overrides{
			Primary:   "#4ADE80",
			PrimaryFg: "#052E16",
		},
	}))
	guideForestLabel = i18n.Define("site.guide.theme.forest", "Forest")
)

var formGuides = map[string]componentGuide{
	"form": cg(
		"Use Form for server-validated submissions, CSRF-protected POST forms, or forms that render a top-of-form validation summary. Use Method \"GET\" for non-mutating filter forms that reflect state in the URL.",
		"Action is required and panics if empty or unsafe; Method defaults to \"POST\" (\"GET\" or \"POST\" only). GET forms emit data-cui-spa by default so filter and query forms swap in place without a full reload (set NativeSubmit: true to force a native browser navigation); POST forms stay native by default and accept SPA: true to opt into data-cui-spa. Pass Ctx on POST forms so Form emits the masked _csrf hidden input automatically. Setting Errors or Summary requires ID (the summary derives <ID>-errors) and pairs with ui.FormFieldFor per field. For JSON RPC forms, return handler.ValidationError so formerrors.js populates [data-hui-field-error] inline without a page reload. SubmitLabel defaults to \"Save\"; set HideSubmit for custom action rows, Wide to lift the readable-measure cap around FormFrame, Multipart for file uploads, and LeaveGuard to warn before discarding unsaved edits.",
		"Form FormConfig FormFieldFor FieldErrors", "formfield validationsummary formsection formframe",
		exCtx("example", "Server-rendered validation summary and recovery", "Submit with invalid values to see ValidationSummary and FormFieldFor errors, click a summary link to jump straight to that field, then correct both inputs and submit to succeed.", exampleFormValidation, "exampleFormValidation"),
		ex("rpc-validation", "Zero-reload RPC validation with formerrors.js", "Post JSON with interactive.Post to a handler returning handler.ValidationError; formerrors.js maps each field violation into its reserved [data-hui-field-error] slot and clears every error on success.", exampleFormRPCValidation, "exampleFormRPCValidation"),
		ex("leave-guard", "Full-width submit and leave guard", "SubmitFullWidth stretches the primary submit button across narrow shells, and LeaveGuard prompts before navigating away from edited fields.", exampleFormLeaveGuard, "exampleFormLeaveGuard"),
	),
	"formfield": cg(
		"Use FormField to wrap custom controls such as PasswordInput, InputGroup, or ui.Control with consistent label, help text, required state, and error wiring. For standard inputs, prefer TextField, NumberField, or DateField.",
		"Label, For, and Input are required and panic when omitted. FormField passes a headless.FieldControl into Input carrying id, aria-describedby (error id before help id), aria-invalid, and required so the label and descriptions stay synchronized. Set ReserveError: true when an RPC form populates errors into the reserved [data-hui-field-error] slot without vertical layout shift.",
		"FormField FormFieldConfig FormFieldFor Control ControlConfig", "form textfield validationsummary passwordinput",
		exCtx("example", "Live FormFieldFor error recovery", "Submit a different workspace handle to clear the FormFieldFor error in place; ReserveError holds the error line so the button stays put.", exampleFormFieldStates, "exampleFormFieldStates"),
		ex("custom-control", "Wrapping composite controls with ReserveError", "Pass a builder callback into FormField to wire headless.FieldControl onto composite controls like PasswordInput without duplicating id, aria-describedby, or reserved error markup.", exampleFormFieldCustomControl, "exampleFormFieldCustomControl"),
	),
	"formsection": cg(
		"Use FormSection inside a single Form to group related fields under one heading and description without nesting <form> elements.",
		"When Heading is set, FormSection renders a semantic <fieldset> and <legend> and links Description through aria-describedby (<ID>-desc, or derived from Heading when ID is empty). Without Heading, it renders a plain <div>.",
		"FormSection FormSectionConfig", "form formframe formfield conditionalfield",
		exCtx("example", "Grouped sections in one outer form", "Two FormSection fieldsets share one outer GET form so Tab order, validation, and submission stay unified.", exampleFormSectionGrouped, "exampleFormSectionGrouped"),
	),
	"formframe": cg(
		"Use FormFrame for record editors that pair primary fields in a wide main column with metadata or status controls in a narrower side rail. For short vertical forms, Form and FormSection are simpler.",
		"When FormFrame has less than 48rem of space, Main stacks above Side, even in a drawer on a wide screen. Wrap it in ui.Form with Wide: true so the outer form does not cap width below 48rem. SideWidth accepts FormFrameSideDefault (16rem), FormFrameSideNarrow (12rem), or FormFrameSideWide (22rem); SidePanel: true draws the side rail as a sticky bordered surface in two-column mode.",
		"FormFrame FormFrameConfig FormFrameSideWidth", "form formsection container factbox",
		exCtx("example", "Wide form with sticky side panel", "On a wide screen, open fullscreen and choose 820px for two columns. Choose 640px to stack them. The frame needs 48rem to split, and presets stop at the available width.", exampleFormFrameWidePanel, "exampleFormFrameWidePanel").fullscreen(true),
		ex("narrow", "Phone reading order in a narrow container", "Inside a narrow Container below 48rem, the same two-column structure stacks Main before Side in source order.", exampleFormFrameNarrow, "exampleFormFrameNarrow"),
	),
	"validationsummary": cg(
		"Use ValidationSummary at the top of a form to list every error in one focusable alert whose links move focus straight to each affected input. Supports server-driven errors, instant client-side HTML constraint validation (Live: true), or both together.",
		"ID is required and panics if empty because its heading id derives from <ID>-title. When Errors and General are empty, ValidationSummary renders nothing unless Live: true is set, which renders the summary shell hidden with data-hui-validation-live so headless-validity populates native client-side errors (required, pattern + title, min/max, type) immediately on blur or submit without a server round-trip while keeping server-rendered errors authoritative. Links point to #<field> by default or #<FieldIDs[field]> when input ids differ from field names; FieldOrder sets link order (unlisted keys sort alphabetically).",
		"ValidationSummary ValidationSummaryConfig FieldErrors", "form formfield stepwizard callout",
		exCtx("example", "Server-driven summary links wired to form fields", "Activate any error link with click or Enter to move focus directly to the matching input via FieldIDs; fix both inputs and re-validate to clear the summary.", exampleValidationSummaryWired, "exampleValidationSummaryWired"),
		exCtx("live-hybrid", "Client + server hybrid (instant regex check + server rule)", "Live: true pops up client-side errors immediately when you type an invalid slug (try \"My Space!\") or submit empty with zero round-trip; once the regex passes, submitting \"admin\" still hits the server and shows the authoritative server error.", exampleValidationSummaryLiveHybrid, "exampleValidationSummaryLiveHybrid"),
	),
	"conditionalfield": cg(
		"Use ConditionalField to reveal dependent inputs only when another control in the same form matches one value (WhenValue) or any value in a list (WhenValues).",
		"WhenName and exactly one of WhenValue or WhenValues are required; setting neither or both panics. Regions render visible on first paint so no-script clients can still complete them. After headless-when hydrates, non-matching regions gain hidden and their descendant controls are disabled (marked data-hui-when-off), omitting them from form submission and native required checks. Always validate the controlling field on the server as well.",
		"ConditionalField ConditionalFieldConfig", "form radio select formsection",
		exCtx("example", "Single-value and multi-value rules with GET inspection", "Switch deployment targets and submit to see hidden controls disabled and omitted from the submitted query payload.", exampleConditionalFieldRules, "exampleConditionalFieldRules"),
	),
	"formrepeater": cg(
		"Use FormRepeater inside a server-handled Form when each repeated row contains multiple pre-rendered fields in Items. Use Repeater when you want a visible group label, a Template callback, or in-place island updates via RPCPath.",
		"Name is required and panics if empty; MinItems > MaxItems (when MaxItems > 0) also panics. Add submits <Name>_add=1 and each Remove button submits <Name>_remove=<0-based index> to the enclosing form. Remove disables automatically at MinItems and Add disables at MaxItems (0 means unlimited). Pass AddIcon / RemoveIcon (and AddIconOnly / RemoveIconOnly) to put icons on the built-in buttons, or set HideAdd / HideRemove with Header + RepeaterAddButton / RepeaterRemoveButton to place your own buttons anywhere inside the repeater while keeping focus-restore and Enter-key behavior.",
		"FormRepeater FormRepeaterConfig RepeaterAddButton RepeaterRemoveButton", "repeater form formsection formfield",
		exCtx("example", "Multi-field rows with add and remove submit names", "Click Add header or Remove to watch the server add or drop rows via guide-headers_add=1 and guide-headers_remove=<index> while re-indexing every input name.", exampleFormRepeaterRows, "exampleFormRepeaterRows"),
		exCtx("icons-and-placement", "Icon buttons and custom placement (behavior-only mode)", "Set HideAdd and HideRemove with Header, RepeaterAddButton, and RepeaterRemoveButton to place an icon Add button in the header and icon-only Remove buttons inside each row while keeping full repeater behavior (or set AddIcon / RemoveIcon / RemoveIconOnly on the built-in buttons).", exampleFormRepeaterIconsAndCustomPlacement, "exampleFormRepeaterIconsAndCustomPlacement"),
		ex("bounds", "Floor and ceiling disabled states", "When len(Items) matches both MinItems and MaxItems, both Remove and Add render disabled.", exampleFormRepeaterBounds, "exampleFormRepeaterBounds"),
	),
	"repeater": cg(
		"Use Repeater for a labelled repeatable list backed by Template (when Items is empty) or in-place island updates via RPCPath. Use FormRepeater when the server renders multi-field [][]render.HTML rows inside a plain form.",
		"Name is required; ID auto-scopes when omitted. When Items is empty and Template is set, Repeater renders max(MinItems, 1) rows from Template(i). Setting RPCPath wires Add and Remove to POST <RPCPath>?op=add and <RPCPath>?op=remove&index=<i> targeting the <ID>-items HTML signal, while falling back to <Name>_add and <Name>_remove submit controls without script. Built-in buttons accept AddIcon, AddIconOnly, RemoveIcon, and RemoveIconOnly. For full layout control (behavior-only mode), set HideAdd and/or HideRemove and place ui.RepeaterAddButton (e.g. in Header) and ui.RepeaterRemoveButton anywhere inside each row — passing RPCPath and Signal (<ID>-items) if using island swaps.",
		"Repeater RepeaterConfig RepeaterAddButton RepeaterAddButtonConfig RepeaterRemoveButton RepeaterRemoveButtonConfig", "formrepeater form formsection",
		exCtx("example", "Template-seeded list with visible label", "Leaves Items empty on initial render so Repeater seeds MinItems rows from Template(i) under a visible group label; Add and Remove update the list over GET.", exampleRepeaterTemplate, "exampleRepeaterTemplate"),
		exCtx("explicit-items", "Explicit Items list with icon buttons", "Passes pre-rendered row controls directly in Items and customizes the built-in buttons with AddIcon, RemoveIcon, and RemoveIconOnly while keeping accessible labels.", exampleRepeaterItems, "exampleRepeaterItems"),
		exCtx("icons-and-placement", "Custom placement (behavior-only mode)", "Sets HideAdd and HideRemove with Header, RepeaterAddButton, and RepeaterRemoveButton to place an icon Add button in the header and icon-only Remove buttons inside each row while preserving repeater behavior.", exampleRepeaterCustomPlacement, "exampleRepeaterCustomPlacement"),
	),
	"fileupload": cg(
		"Use FileUpload for flexible file picking over a native <input type=\"file\"> — from a compact dashed drop zone to a button trigger (\"Add CV\"), circular/square avatar frame, full-bleed cover preview, multi-file queue, or live XHR/direct/presigned/chunked upload with progress, pause/resume, cancel, and retry.",
		"Name and Label are required and panic if empty; ID defaults to Name. Set Variant to FileUploadButton (or compose standalone ui.FileTrigger), FileUploadAvatar (with optional Square and CurrentPreviewURL), or FileUploadCover. Image previews and custom cards demand-load headless-upload-preview (CSP-safe FileReader data URLs with img.decode() loading states). Enable Append, MaxFiles, MaxTotalMB, Paste, and Removable for multi-file queues, and opt into Upload (&FileUploadTransfer{Mode: \"form\"|\"direct\"|\"presigned\"|\"chunked\", URL: ...}) to demand-load headless-upload-transfer and headless-upload-chunked for byte-level <progress>, Cancel, Pause/Resume, and Retry while keeping native multipart submission as the zero-JS fallback.",
		"FileUpload FileUploadConfig FileUploadVariant FilePreviewMode FileUploadTransfer FileTrigger FileTriggerConfig", "dropzone form formfield validationsummary",
		ex("example", "Multiple selection with size hint", "Multiple and MaxSizeMB update the prompt and hint; picked filenames list below and announce in role=status locally without uploading.", exampleFileUploadMultiple, "exampleFileUploadMultiple"),
		ex("button-trigger", "Compact button trigger (\"Add CV\") and standalone FileTrigger", "Variant: FileUploadButton renders a compact button trigger beside the file list; standalone ui.FileTrigger renders a native <label for=\"...\"> styled as a button so you can place triggers anywhere with zero JS.", exampleFileUploadButtonTrigger, "exampleFileUploadButtonTrigger"),
		ex("avatar-cover", "Avatar and Cover in-place preview modes", "FileUploadAvatar and FileUploadCover render CurrentPreviewURL on SSR and swap to local CSP-safe data-URL previews on pick or drop with a hover/tap replace overlay.", exampleFileUploadAvatarAndCover, "exampleFileUploadAvatarAndCover"),
		ex("queue", "Multi-file queue (append, per-file remove, paste, limits)", "Append keeps prior picks across selections, Removable adds per-file remove buttons, Paste accepts pasted screenshots, and MaxFiles / MaxTotalMB pre-check before upload.", exampleFileUploadQueue, "exampleFileUploadQueue"),
		ex("progress", "Live XHR progress, direct, presigned PUT, and resumable chunked uploads", "Demand-loads headless-upload-transfer and headless-upload-chunked to stream FormData progress, direct async uploads, presigned PUTs, or resumable chunked uploads with Pause/Resume, Cancel, and Retry.", exampleFileUploadTransfers, "exampleFileUploadTransfers"),
		ex("states", "Server-rejected and disabled states", "Error marks the picker invalid and describes it with the rejection sentence; Disabled blocks both clicks and drops.", exampleFileUploadStates, "exampleFileUploadStates"),
	),
	"dropzone": cg(
		"Use FileDropzone as a prominent upload surface for images or batches where local data-URL previews, multi-file queue controls, and optional upload progress help confirm chosen files.",
		"Name and Label are required; ID defaults to Name. Keyboard users do not need drag-and-drop: Tab focuses the native <input type=\"file\"> inside the label and Space or Enter opens the file dialog. ShowPreview: true (or PreviewMode: FilePreviewStrip / FilePreviewCover / FilePreviewAvatar) demand-loads filedropzone to draw local previews via CSP-safe FileReader data URLs with img.decode() loading state, and restores CurrentPreviewURL when cleared. Append, MaxFiles, MaxTotalMB, Paste, Removable, and Upload share the same headless hooks as FileUpload.",
		"FileDropzone FileDropzoneConfig", "fileupload form image thumbnail",
		ex("example", "Custom prompt with keyboard picker and data-URL preview strip", "Focus with Tab and press Space or Enter to choose an image without dragging; ShowPreview renders a local data-URL thumbnail without uploading and replaces the strip when you pick again.", exampleDropzoneCustomPrompt, "exampleDropzoneCustomPrompt"),
		ex("cover-queue", "Cover preview with append queue and removable cards", "Combines PreviewMode: FilePreviewCover and CurrentPreviewURL with Append, Removable, and clipboard Paste.", exampleDropzoneCoverAndQueue, "exampleDropzoneCoverAndQueue"),
		ex("states", "Error and disabled states", "Error highlights the drop surface while preserving Help text; Disabled prevents both file selection and drops.", exampleDropzoneStates, "exampleDropzoneStates"),
	),
	"stepwizard": cg(
		"Use StepWizard for multi-step server-driven forms where each step validates on submit and earlier answers travel forward in HiddenFields. For a non-form progress indicator, use ProgressSteps.",
		"Steps (at least one, each with Heading), Action, and an in-range 0-based CurrentStep are required and panic otherwise. Method defaults to \"POST\" (\"GET\" or \"POST\"). GET wizards emit data-cui-spa by default when Island is unset (set NativeSubmit: true for a full browser navigation); POST wizards stay native unless SPA: true or Island is set and stamp _csrf automatically when Ctx is provided. Back and Continue/Submit send wizard_action=back or next alongside your step fields; pressing Enter in an input triggers the hidden default next submit. Pass prior answers in HiddenFields so going back preserves data. Setting Errors or Summary requires ID and renders a focusable ValidationSummary; setting Island turns step transitions into in-place swaps where headless-wizard focuses the summary on failure or the new step <h2> on advance.",
		"StepWizard StepWizardConfig StepWizardStep", "progresssteps form validationsummary steprail",
		exCtx("example", "Interactive three-step flow with validation and Back preservation", "Advance from Plan to Workspace, submit an invalid slug to trigger ValidationSummary, click Back to confirm your Plan choice survives via HiddenFields, then enter a valid slug and finish.", exampleStepWizardInteractive, "exampleStepWizardInteractive"),
		exCtx("final-review", "Final review step and live POST wizard", "On the final step the primary action becomes Submit while earlier answers stay in HiddenFields; try Submit or Back independently here, or open the full POST + Island wizard at /forms/wizard when the site is served live (go run ./examples/site).", exampleStepWizardFinal, "exampleStepWizardFinal"),
	),
	"progresssteps": cg(
		"Use ProgressSteps to show linear progress across ordered milestones outside or alongside a form. When you need built-in Back/Continue submission and step validation, use StepWizard.",
		"Steps requires at least one entry and every step requires Label; unknown Status or Orientation values panic. Status defaults to ProgressStepUpcoming (\"\"), with ProgressStepCurrent and ProgressStepComplete (check icon). Href links ProgressStepComplete steps back and links the immediate next ProgressStepUpcoming step after ProgressStepCurrent forward; current steps and farther-ahead upcoming steps ignore Href so users cannot skip steps. Label sets <nav aria-label> (default \"Progress\").",
		"ProgressSteps ProgressStepsConfig ProgressStep ProgressStepStatus ProgressStepsOrientation", "stepwizard steprail progress timeline",
		exCtx("example", "Horizontal milestones with back and next-step links", "Click any completed stage to step back or click the immediate next stage to advance; farther-ahead stages stay locked until you reach the step before them.", exampleProgressStepsHorizontal, "exampleProgressStepsHorizontal"),
		exCtx("vertical", "Vertical progress with hints", "ProgressStepsVertical stacks stages with Hint lines while keeping completed steps and the next stage clickable.", exampleProgressStepsVertical, "exampleProgressStepsVertical"),
	),
	"hero": cg(
		"Use Hero for the opening section of a landing or product page with a headline, lede, and primary call to action. Use HeroSplit when you need arbitrary two-column markup or explicit track ratios.",
		"Title renders as <h1> by default for top-of-page heroes; pass HeadingLevel (1-6) when embedding a Hero preview beneath an existing page <h1>. By default Hero is left-aligned; setting Media switches to a 1.2fr / 1fr split grid that collapses below 980px via a container query, while Centered: true stacks Media above centered copy. Lede accepts inline render.HTML and takes precedence over Subtitle; AriaLabel names the <section> and defaults to Title. Use LinkButton for navigation actions.",
		"Hero HeroConfig", "herosplit pageheader pricingcard link",
		ex("example", "Centered hero with one action", "Centered stacks Eyebrow, Title, Subtitle, and a single LinkButton call to action.", exampleHeroCentered, "exampleHeroCentered"),
		ex("split-media", "Split hero with secondary action, footer, and media", "Adding Media without Centered places copy beside media above 980px and stacks media underneath on narrow screens. Use Fullscreen to inspect the wide two-column layout.", exampleHeroSplitMedia, "exampleHeroSplitMedia").fullscreen(false),
	),
	"herosplit": cg(
		"Use HeroSplit for two-column heroes where you supply both Copy and Media slots, choose your own heading level, and pick a column ratio. Use Hero when the standard eyebrow, title, lede, and action row fit.",
		"HeroSplit emits no <h1> of its own; put an appropriate heading level inside Copy. Set AriaLabel or HeadingID (matching the heading id in Copy) so the <section> is a named landmark (AriaLabel wins). Ratio accepts HeroSplitEqual (1:1 default), HeroSplitCopyWide (1.4:1), or HeroSplitMediaWide (1:1.2); unknown values panic. Below 980px container width, the grid collapses to one column with Copy above Media.",
		"HeroSplit HeroSplitConfig HeroSplitRatio", "hero grid card codeblock",
		ex("example", "Media-wide split with HeadingID", "HeroSplitMediaWide gives code or screenshots a 1:1.2 track while keeping Copy above Media when stacked on phones. Use Fullscreen to inspect the wide split.", exampleHeroSplitMediaWide, "exampleHeroSplitMediaWide").fullscreen(false),
		ex("copy-wide", "Copy-wide split", "HeroSplitCopyWide gives longer copy a 1.4:1 track beside a compact summary card.", exampleHeroSplitCopyWide, "exampleHeroSplitCopyWide"),
	),
	"pricingcard": cg(
		"Use PricingCard to compare subscription tiers with a headline price, feature checklist, and destination link. Place cards directly inside ui.Grid so CSS subgrid aligns headings, prices, features, and CTAs.",
		"Featured: true adds a localized \"Recommended\" badge beside the plan name, draws a primary border ring, and switches the CTA from ButtonSecondary to ButtonPrimary. CTALabel defaults to \"Choose <Name>\" whenever CTAHref is set; omit both to omit the CTA. HeadingLevel defaults to 3 (valid range 1 to 6). Subgrid alignment applies automatically when a ui.Grid contains only PricingCard children.",
		"PricingCard PricingCardConfig", "grid card link hero",
		exCtx("example", "Three-tier aligned grid", "Standard and featured plans inside ui.Grid align prices and working GET destinations even with uneven feature lists.", examplePricingCardGrid, "examplePricingCardGrid"),
	),
	"authcard": cg(
		"Use AuthCard as the centered outer frame for sign-in, registration, or password-reset screens. Keep the form element, CSRF context, validation, and action URL in ui.Form inside Body.",
		"AuthCard renders a centered 24rem-max panel with optional Title, Alert (role=\"alert\"), Notice (role=\"status\"), Body, and Footer slots. Title renders as an <h1> for dedicated auth routes (omitted in the embedded examples below to avoid a duplicate page <h1>; pass Title: \"Sign in\" on standalone screens). Pair with ui.Form using SubmitFullWidth: true and Ctx on POST handlers.",
		"AuthCard AuthCardConfig", "form passwordinput formfield validationsummary",
		exCtx("example", "Shell with Alert and wired Form", "AuthCard owns the panel, Alert banner, and Footer link while ui.Form inside Body owns the field and full-width submit. Enter any code and submit to clear the alert.", exampleAuthCardAlert, "exampleAuthCardAlert"),
		ex("notice", "Shell with Notice confirmation", "Notice renders a calm role=status confirmation above Body without interrupting screen readers as an error alert.", exampleAuthCardNotice, "exampleAuthCardNotice"),
	),
	"themetoggle": cg(
		"Use ThemeToggle to let readers switch between light, dark, and system color schemes directly in the browser. To switch between distinct registered palettes or component option sets, use ThemePicker.",
		"Variant defaults to ThemeToggleIcon; ThemeToggleLabel renders a text cycle button and ThemeTogglePill renders a three-way role=\"radiogroup\" (Light, Auto, Dark, customizable via LightLabel, AutoLabel, DarkLabel, plus Fill: true). Icon and label variants cycle dark -> light -> auto, skipping any step that matches the rendered OS scheme so every click changes appearance; selecting Auto restores the OS preference. Choices persist in localStorage[\"gofastr.colorScheme\"] and synchronize across all ThemeToggle instances on the page. In pill mode, Arrow keys, Home, and End move focus and select immediately.",
		"ThemeToggle ThemeToggleConfig ThemeToggleVariant", "themepicker segmented toggle toolbar",
		ex("example", "Three-way pill with system reset", "ThemeTogglePill exposes Light, System, and Dark directly so readers can pick any mode or return to OS auto in one step.", exampleThemeTogglePill, "exampleThemeTogglePill"),
		ex("buttons", "Icon and custom-label cycle buttons", "Icon and Label variants cycle modes on click and stay synchronized with the pill above.", exampleThemeToggleButtons, "exampleThemeToggleButtons"),
	),
	"themepicker": cg(
		"Use ThemePicker to switch the entire page between the app's default theme and registered style.ThemeRef overrides. For light/dark/system color scheme switching, use ThemeToggle.",
		"Register each override once at package init with style.RegisterThemeOverride and its label with i18n.Define so /__gofastr/app.css emits the .cui-theme-<hash> rules before serving. ThemePicker always prepends the reset option (named by DefaultLabel, default \"Default\"), which removes the override class from <html> and clears localStorage[\"gofastr.theme\"]. Fill: true stretches the pill across its container; Arrow keys, Home, and End navigate the role=\"radiogroup\" and synchronize all pickers on the page.",
		"ThemePicker ThemePickerConfig ThemeChoice", "themetoggle segmented radio toolbar",
		ex("example", "Registered theme override with reset option", "Selecting Forest applies the package-registered override class to <html>; selecting App default restores the base theme.", exampleThemePickerOverride, "exampleThemePickerOverride").withSetup("guideForestTheme"),
		ex("fill", "Full-width picker in a settings block", "Fill: true stretches the segmented control across its container while staying synchronized with other pickers on the page.", exampleThemePickerFill, "exampleThemePickerFill"),
	),
}

func validateProjectForm(slug, seatsRaw string) ui.FieldErrors {
	errs := ui.FieldErrors{}
	if !isSlugToken(slug) {
		errs["guide-slug"] = "use lowercase letters, numbers, and hyphens only (3+ chars)"
	}
	seats, err := strconv.Atoi(strings.TrimSpace(seatsRaw))
	if err != nil || seats < 1 {
		errs["guide-seat-limit"] = "must be at least 1"
	}
	return errs
}

func exampleFormValidation(ctx context.Context) render.HTML {
	q := guideQuery(ctx)
	submitted := q.Get("guide-form-submitted") == "1"
	slug := "My Project!"
	seats := "0"
	if submitted {
		slug = q.Get("guide-slug")
		seats = q.Get("guide-seat-limit")
	}
	errs := validateProjectForm(slug, seats)
	summary := ""
	if len(errs) > 0 {
		summary = "Fix the highlighted fields and submit again."
	}
	blocks := []render.HTML{}
	if submitted && len(errs) == 0 {
		blocks = append(blocks, ui.Callout(ui.CalloutConfig{
			Variant: ui.StatusSuccess,
			Title:   "Project saved",
		}, render.Text(fmt.Sprintf("Validated %q with %s seats.", slug, seats))))
	}
	blocks = append(blocks, ui.Form(ui.FormConfig{
		ID:          "guide-form-errors",
		Action:      "/components/form",
		Method:      "GET",
		NoValidate:  true,
		SubmitLabel: "Save project",
		Errors:      errs,
		Summary:     summary,
		FieldLabels: map[string]string{
			"guide-slug":       "Project slug",
			"guide-seat-limit": "Seat limit",
		},
		FieldIDs: map[string]string{
			"guide-slug":       "guide-form-slug",
			"guide-seat-limit": "guide-form-seats",
		},
		FieldOrder: []string{"guide-slug", "guide-seat-limit"},
	},
		render.VoidTag("input", map[string]string{"type": "hidden", "name": "guide-form-submitted", "value": "1"}),
		ui.FormFieldFor(errs, "guide-slug", ui.FormFieldConfig{
			Label:    "Project slug",
			For:      "guide-form-slug",
			Required: true,
			Help:     "Lowercase letters, digits, and hyphens (e.g. meridian-web).",
			Input: func(c headless.FieldControl) render.HTML {
				return ui.Control(ui.ControlConfig{
					Field:        c,
					Type:         "text",
					Name:         "guide-slug",
					Value:        slug,
					NoSpellCheck: true,
				})
			},
		}),
		ui.FormFieldFor(errs, "guide-seat-limit", ui.FormFieldConfig{
			Label:    "Seat limit",
			For:      "guide-form-seats",
			Required: true,
			Input: func(c headless.FieldControl) render.HTML {
				return ui.Control(ui.ControlConfig{
					Field: c,
					Type:  "number",
					Name:  "guide-seat-limit",
					Value: seats,
					Min:   "1",
				})
			},
		}),
	))
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapMD}, blocks...),
	)
}

func exampleFormRPCValidation() render.HTML {
	return ui.Form(ui.FormConfig{
		ID:          "guide-form-rpc",
		Action:      "/__gallery/demo-form?demo=form",
		NoValidate:  true,
		SubmitLabel: "Validate over RPC",
		ExtraAttrs: interactive.Post("/__site/form/project").
			OnSuccessToast("Project validated over RPC").Attrs(),
	},
		ui.FormField(ui.FormFieldConfig{
			Label:        "Project slug",
			For:          "guide-rpc-slug",
			Required:     true,
			Help:         "Lowercase letters, digits, and hyphens (3+ chars).",
			ReserveError: true,
			Input: func(c headless.FieldControl) render.HTML {
				return ui.Control(ui.ControlConfig{
					Field:        c,
					Type:         "text",
					Name:         "project_slug",
					Value:        "Bad Slug!",
					NoSpellCheck: true,
				})
			},
		}),
		ui.FormField(ui.FormFieldConfig{
			Label:        "Seat limit",
			For:          "guide-rpc-seats",
			Required:     true,
			Help:         "At least 1 seat.",
			ReserveError: true,
			Input: func(c headless.FieldControl) render.HTML {
				return ui.Control(ui.ControlConfig{
					Field: c,
					Type:  "number",
					Name:  "seat_limit",
					Value: "0",
					Min:   "1",
				})
			},
		}),
	)
}

func exampleFormLeaveGuard() render.HTML {
	return ui.Form(ui.FormConfig{
		ID:              "guide-form-guarded",
		Action:          "/components/form",
		Method:          "GET",
		SubmitLabel:     "Save draft",
		SubmitFullWidth: true,
		LeaveGuard:      "Discard unsaved draft changes?",
	},
		ui.TextField(ui.TextFieldConfig{
			Name:        "guide-draft-title",
			ID:          "guide-form-draft-title",
			Label:       "Draft title",
			Placeholder: "Release checklist",
		}),
	)
}

func exampleFormFieldStates(ctx context.Context) render.HTML {
	q := guideQuery(ctx)
	handle := "meridian"
	if q.Has("guide-handle") {
		handle = strings.TrimSpace(q.Get("guide-handle"))
	}
	errs := ui.FieldErrors{}
	switch {
	case handle == "":
		errs["guide-handle"] = "Workspace handle is required."
	case handle == "meridian":
		errs["guide-handle"] = "Handle is already taken."
	case !isSlugToken(handle):
		errs["guide-handle"] = "Use lowercase letters, digits, and hyphens (3+ chars)."
	}
	status := "Taken (try another handle)"
	if len(errs) == 0 {
		status = "Available: " + handle
	}
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapSM},
			ui.Form(ui.FormConfig{
				ID:          "guide-ff-form",
				Action:      "/components/formfield",
				Method:      "GET",
				NoValidate:  true,
				SubmitLabel: "Check handle",
			},
				ui.FormFieldFor(errs, "guide-handle", ui.FormFieldConfig{
					Label:        "Workspace handle",
					For:          "guide-ff-handle",
					Required:     true,
					Help:         "Lowercase letters, digits, and hyphens (3+ chars).",
					ReserveError: true,
					Input: func(c headless.FieldControl) render.HTML {
						return ui.Control(ui.ControlConfig{
							Field:        c,
							Type:         "text",
							Name:         "guide-handle",
							Value:        handle,
							NoSpellCheck: true,
						})
					},
				}),
			),
			html.Paragraph(html.TextConfig{ExtraAttrs: html.Attrs{"data-guide-ff-status": ""}},
				render.Text("Handle status: "),
				html.Strong(html.TextConfig{}, render.Text(status)),
			),
		),
	)
}

func exampleFormFieldCustomControl() render.HTML {
	return ui.FormField(ui.FormFieldConfig{
		Label:        "Webhook secret",
		For:          "guide-ff-secret",
		Help:         "ReserveError keeps an empty error slot so RPC feedback avoids layout shift.",
		ReserveError: true,
		Input: func(c headless.FieldControl) render.HTML {
			return ui.PasswordInput(ui.PasswordInputConfig{
				Field:        c,
				Name:         "guide-secret",
				Autocomplete: "off",
			})
		},
	})
}

func exampleFormSectionGrouped(ctx context.Context) render.HTML {
	q := guideQuery(ctx)
	submitted := q.Get("guide-fs-submitted") == "1"
	ws := "Meridian"
	tz := "UTC"
	deploys := true
	digest := false
	readout := "Not submitted yet"
	if submitted {
		ws = q.Get("guide-ws-name")
		tz = q.Get("guide-ws-tz")
		deploys = q.Has("guide-notify-deploys")
		digest = q.Has("guide-notify-digest")
		readout = fmt.Sprintf("workspace=%q, tz=%s, deploys=%v, digest=%v", ws, tz, deploys, digest)
	}
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapSM},
			ui.Form(ui.FormConfig{
				ID:          "guide-formsection-form",
				Action:      "/components/formsection",
				Method:      "GET",
				SubmitLabel: "Save settings",
			},
				render.VoidTag("input", map[string]string{"type": "hidden", "name": "guide-fs-submitted", "value": "1"}),
				ui.FormSection(ui.FormSectionConfig{
					ID:          "guide-section-general",
					Heading:     "Workspace",
					Description: "Shown in navigation and exported reports.",
				},
					ui.TextField(ui.TextFieldConfig{
						Name:  "guide-ws-name",
						ID:    "guide-fs-ws-name",
						Label: "Workspace name",
						Value: ws,
					}),
					ui.Select(ui.SelectConfig{
						Name:     "guide-ws-tz",
						ID:       "guide-fs-ws-tz",
						Label:    "Timezone",
						Selected: tz,
						Options: []ui.SelectOption{
							{Value: "UTC", Text: "UTC"},
							{Value: "America/New_York", Text: "America/New_York"},
							{Value: "Europe/Berlin", Text: "Europe/Berlin"},
						},
					}),
				),
				ui.FormSection(ui.FormSectionConfig{
					ID:          "guide-section-alerts",
					Heading:     "Notifications",
					Description: "Choose which events trigger summaries.",
				},
					ui.Checkbox(ui.ToggleConfig{
						Name:    "guide-notify-deploys",
						ID:      "guide-fs-notify-deploys",
						Label:   "Deployment failures",
						Checked: deploys,
					}),
					ui.Checkbox(ui.ToggleConfig{
						Name:    "guide-notify-digest",
						ID:      "guide-fs-notify-digest",
						Label:   "Weekly usage digest",
						Checked: digest,
					}),
				),
			),
			html.Paragraph(html.TextConfig{ExtraAttrs: html.Attrs{"data-guide-fs-payload": ""}},
				render.Text("Submitted settings: "),
				html.Strong(html.TextConfig{}, render.Text(readout)),
			),
		),
	)
}

func exampleFormFrameWidePanel(ctx context.Context) render.HTML {
	q := guideQuery(ctx)
	submitted := q.Get("guide-ff-submitted") == "1"
	tag := "v1.4.0"
	notes := "Improves form validation focus and narrow-container stacking."
	channel := "stable"
	pinned := true
	readout := "Not submitted yet"
	if submitted {
		tag = strings.TrimSpace(q.Get("guide-release-tag"))
		notes = strings.TrimSpace(q.Get("guide-release-notes"))
		if ch := q.Get("guide-channel"); ch == "stable" || ch == "canary" {
			channel = ch
		}
		pinned = q.Has("guide-pin")
		readout = fmt.Sprintf("tag=%q, channel=%s, pin=%v", tag, channel, pinned)
	}
	return ui.Resizable(ui.ResizableConfig{
		ID:       "guide-formframe-resizable",
		Min:      300,
		ShowSize: true,
		Presets: []ui.ResizablePreset{
			{Label: "360px", Width: 360},
			{Label: "640px", Width: 640},
			{Label: "820px", Width: 820},
			{Width: 0},
		},
	},
		ui.Stack(ui.StackConfig{Gap: ui.GapSM},
			ui.Form(ui.FormConfig{
				ID:          "guide-formframe-wide",
				Action:      "/components/formframe",
				Method:      "GET",
				Wide:        true,
				SubmitLabel: "Update release",
			},
				render.VoidTag("input", map[string]string{"type": "hidden", "name": "guide-ff-submitted", "value": "1"}),
				ui.FormFrame(ui.FormFrameConfig{
					ID:        "guide-ff-panel",
					SidePanel: true,
					SideWidth: ui.FormFrameSideDefault,
					Main: []render.HTML{
						ui.TextField(ui.TextFieldConfig{
							Name:  "guide-release-tag",
							ID:    "guide-ff-tag",
							Label: "Release tag",
							Value: tag,
						}),
						ui.TextArea(ui.TextAreaConfig{
							Name:  "guide-release-notes",
							ID:    "guide-ff-notes",
							Label: "Release summary",
							Value: notes,
							Rows:  3,
						}),
					},
					Side: []render.HTML{
						ui.Select(ui.SelectConfig{
							Name:     "guide-channel",
							ID:       "guide-ff-channel",
							Label:    "Channel",
							Selected: channel,
							Options: []ui.SelectOption{
								{Value: "stable", Text: "Stable"},
								{Value: "canary", Text: "Canary"},
							},
						}),
						ui.Checkbox(ui.ToggleConfig{
							Name:    "guide-pin",
							ID:      "guide-ff-pin",
							Label:   "Pin on changelog",
							Checked: pinned,
						}),
					},
				}),
			),
			html.Paragraph(html.TextConfig{ExtraAttrs: html.Attrs{"data-guide-ff-payload": ""}},
				render.Text("Submitted release: "),
				html.Strong(html.TextConfig{}, render.Text(readout)),
			),
		),
	)
}

func exampleFormFrameNarrow() render.HTML {
	return ui.Container(ui.ContainerConfig{Width: ui.ContainerNarrow, Start: true},
		ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Outlined: true},
			ui.FormFrame(ui.FormFrameConfig{
				ID:        "guide-ff-stacked",
				SideWidth: ui.FormFrameSideNarrow,
				SidePanel: true,
				Main: []render.HTML{
					ui.TextField(ui.TextFieldConfig{
						Name:  "guide-order-ref",
						ID:    "guide-ff-ref",
						Label: "Reference",
						Value: "ORD-204",
					}),
				},
				Side: []render.HTML{
					ui.Select(ui.SelectConfig{
						Name:  "guide-priority",
						ID:    "guide-ff-priority",
						Label: "Priority",
						Options: []ui.SelectOption{
							{Value: "normal", Text: "Normal"},
							{Value: "urgent", Text: "Urgent"},
						},
					}),
				},
			}),
		),
	)
}

func validateCampaignForm(title, budgetRaw string) ui.FieldErrors {
	errs := ui.FieldErrors{}
	if utf8.RuneCountInString(strings.TrimSpace(title)) < 3 {
		errs["guide-title"] = "must be at least 3 characters"
	}
	budget, err := strconv.ParseFloat(strings.TrimSpace(budgetRaw), 64)
	if err != nil || math.IsNaN(budget) || math.IsInf(budget, 0) || budget <= 0 {
		errs["guide-budget"] = "must be greater than zero"
	}
	return errs
}

func exampleValidationSummaryWired(ctx context.Context) render.HTML {
	q := guideQuery(ctx)
	submitted := q.Get("guide-vs-submitted") == "1"
	title, budget := "Q4", "0"
	if submitted {
		title = q.Get("guide-title")
		budget = q.Get("guide-budget")
	}
	errs := validateCampaignForm(title, budget)
	minBudget := 1.0
	blocks := []render.HTML{}
	if len(errs) > 0 {
		blocks = append(blocks, ui.ValidationSummary(ui.ValidationSummaryConfig{
			ID:      "guide-vs-summary",
			Errors:  errs,
			General: "Check the highlighted fields below before publishing.",
			FieldLabels: map[string]string{
				"guide-title":  "Campaign title",
				"guide-budget": "Monthly budget",
			},
			FieldIDs: map[string]string{
				"guide-title":  "guide-vs-title",
				"guide-budget": "guide-vs-budget",
			},
			FieldOrder: []string{"guide-title", "guide-budget"},
		}))
	} else {
		blocks = append(blocks, ui.Callout(ui.CalloutConfig{
			Variant: ui.StatusSuccess,
			Title:   "All fields valid",
		}, render.Text(fmt.Sprintf("Campaign %q with budget %s is ready to publish.", title, budget))))
	}
	blocks = append(blocks, ui.Form(ui.FormConfig{
		ID:          "guide-vs-form",
		Action:      "/components/validationsummary",
		Method:      "GET",
		NoValidate:  true,
		SubmitLabel: "Re-validate",
	},
		render.VoidTag("input", map[string]string{"type": "hidden", "name": "guide-vs-submitted", "value": "1"}),
		ui.TextField(ui.TextFieldConfig{
			Name:  "guide-title",
			ID:    "guide-vs-title",
			Label: "Campaign title",
			Value: title,
			Error: errs["guide-title"],
		}),
		ui.NumberField(ui.NumberFieldConfig{
			Name:  "guide-budget",
			ID:    "guide-vs-budget",
			Label: "Monthly budget",
			Value: budget,
			Min:   &minBudget,
			Error: errs["guide-budget"],
		}),
	))
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapLG}, blocks...),
	)
}

func exampleConditionalFieldRules(ctx context.Context) render.HTML {
	q := guideQuery(ctx)
	target := q.Get("guide-target")
	submitted := target != ""
	if target != "cloud" && target != "self" && target != "airgap" {
		target = "cloud"
	}
	readout := "Not submitted yet"
	if submitted {
		host := "(omitted)"
		if q.Has("guide-host") {
			host = q.Get("guide-host")
		}
		bundle := "(omitted)"
		if q.Has("guide-bundle-id") {
			bundle = q.Get("guide-bundle-id")
		}
		readout = fmt.Sprintf("target=%s, host=%s, bundle=%s", target, host, bundle)
	}
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapSM},
			ui.Form(ui.FormConfig{
				ID:          "guide-cf-form",
				Action:      "/components/conditionalfield",
				Method:      "GET",
				SubmitLabel: "Inspect query",
			},
				ui.RadioGroup(ui.RadioGroupConfig{
					ID:     "guide-cf-target",
					Legend: "Deployment target",
					Name:   "guide-target",
					Options: []ui.RadioGroupOption{
						{Label: "Managed cloud", Value: "cloud", Checked: target == "cloud"},
						{Label: "Self-hosted", Value: "self", Checked: target == "self"},
						{Label: "Air-gapped", Value: "airgap", Checked: target == "airgap"},
					},
				}),
				ui.ConditionalField(ui.ConditionalFieldConfig{
					WhenName:  "guide-target",
					WhenValue: "self",
					Children: []render.HTML{
						ui.TextField(ui.TextFieldConfig{
							Name:  "guide-host",
							ID:    "guide-cf-host",
							Label: "Registry host",
							Value: "registry.internal",
							Help:  "Disabled and omitted from submission unless Self-hosted is selected.",
						}),
					},
				}),
				ui.ConditionalField(ui.ConditionalFieldConfig{
					WhenName:   "guide-target",
					WhenValues: []string{"self", "airgap"},
					Children: []render.HTML{
						ui.TextField(ui.TextFieldConfig{
							Name:  "guide-bundle-id",
							ID:    "guide-cf-bundle",
							Label: "License bundle ID",
							Value: "LIC-2026",
							Help:  "Shown and submitted for both Self-hosted and Air-gapped targets.",
						}),
					},
				}),
			),
			html.Paragraph(html.TextConfig{ExtraAttrs: html.Attrs{"data-guide-cf-payload": ""}},
				render.Text("Submitted query: "),
				html.Strong(html.TextConfig{}, render.Text(readout)),
			),
		),
	)
}

type guideHeaderPair struct {
	Key   string
	Value string
}

func exampleFormRepeaterRows(ctx context.Context) render.HTML {
	q := guideQuery(ctx)
	submitted := q.Has("guide-headers[0].key") || q.Has("guide-headers_add") || q.Has("guide-headers_remove")
	rows := []guideHeaderPair{
		{Key: "X-Region", Value: "us-east"},
		{Key: "X-Tier", Value: "standard"},
	}
	action := "Initial state (2 rows)"
	if submitted {
		rows = nil
		for i := range 3 {
			kName := fmt.Sprintf("guide-headers[%d].key", i)
			vName := fmt.Sprintf("guide-headers[%d].value", i)
			if !q.Has(kName) && !q.Has(vName) {
				break
			}
			rows = append(rows, guideHeaderPair{Key: q.Get(kName), Value: q.Get(vName)})
		}
		if len(rows) == 0 {
			rows = append(rows, guideHeaderPair{Key: "X-Region", Value: "us-east"})
		}
		switch {
		case q.Get("guide-headers_add") == "1" && len(rows) < 3:
			rows = append(rows, guideHeaderPair{Key: "X-Env", Value: "staging"})
			action = fmt.Sprintf("guide-headers_add=1 (%d rows)", len(rows))
		case q.Has("guide-headers_remove"):
			idx, err := strconv.Atoi(q.Get("guide-headers_remove"))
			if err == nil && idx >= 0 && idx < len(rows) && len(rows) > 1 {
				rows = append(rows[:idx], rows[idx+1:]...)
				action = fmt.Sprintf("guide-headers_remove=%d (%d rows)", idx, len(rows))
			}
		default:
			action = fmt.Sprintf("Submitted %d header rows", len(rows))
		}
	}
	items := make([][]render.HTML, len(rows))
	parts := make([]string, len(rows))
	for i, row := range rows {
		kName := fmt.Sprintf("guide-headers[%d].key", i)
		vName := fmt.Sprintf("guide-headers[%d].value", i)
		parts[i] = fmt.Sprintf("%s=%q, %s=%q", kName, row.Key, vName, row.Value)
		items[i] = []render.HTML{
			ui.TextField(ui.TextFieldConfig{
				Name:  kName,
				ID:    fmt.Sprintf("guide-fr-k%d", i),
				Label: "Header name",
				Value: row.Key,
			}),
			ui.TextField(ui.TextFieldConfig{
				Name:  vName,
				ID:    fmt.Sprintf("guide-fr-v%d", i),
				Label: "Header value",
				Value: row.Value,
			}),
		}
	}
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		ui.Form(ui.FormConfig{
			ID:          "guide-fr-form",
			Action:      "/components/formrepeater",
			Method:      "GET",
			SubmitLabel: "Inspect headers",
		},
			ui.FormRepeater(ui.FormRepeaterConfig{
				ID:          "guide-fr-headers",
				Name:        "guide-headers",
				MinItems:    1,
				MaxItems:    3,
				AddLabel:    "Add header",
				RemoveLabel: "Remove",
				Items:       items,
			}),
		),
		html.Paragraph(html.TextConfig{ExtraAttrs: html.Attrs{"data-guide-fr-payload": ""}},
			render.Text("Server state: "),
			html.Strong(html.TextConfig{}, render.Text(action)),
			render.Text(" · "+strings.Join(parts, " | ")),
		),
	)
}

func exampleFormRepeaterIconsAndCustomPlacement(ctx context.Context) render.HTML {
	q := guideQuery(ctx)
	submitted := q.Has("guide-urls[0]") || q.Has("guide-urls_add") || q.Has("guide-urls_remove")
	urls := []string{"https://hooks.example.com/billing", "https://hooks.example.com/audit"}
	if submitted {
		urls = nil
		for i := 0; i < 4; i++ {
			k := fmt.Sprintf("guide-urls[%d]", i)
			if !q.Has(k) {
				break
			}
			urls = append(urls, q.Get(k))
		}
		if len(urls) == 0 {
			urls = []string{"https://hooks.example.com/billing"}
		}
		switch {
		case q.Get("guide-urls_add") == "1" && len(urls) < 4:
			urls = append(urls, fmt.Sprintf("https://hooks.example.com/hook-%d", len(urls)+1))
		case q.Has("guide-urls_remove"):
			if idx, err := strconv.Atoi(q.Get("guide-urls_remove")); err == nil && idx >= 0 && idx < len(urls) && len(urls) > 1 {
				urls = append(urls[:idx], urls[idx+1:]...)
			}
		}
	}
	items := make([][]render.HTML, len(urls))
	for i, u := range urls {
		items[i] = []render.HTML{
			ui.Cluster(ui.ClusterConfig{Align: ui.AlignCenter, Gap: ui.GapSM},
				html.Strong(html.TextConfig{}, render.Text(fmt.Sprintf("Endpoint %d", i+1))),
				ui.Spacer(),
				ui.RepeaterRemoveButton(ui.RepeaterRemoveButtonConfig{
					Name:     "guide-urls",
					Index:    i,
					Label:    fmt.Sprintf("Remove endpoint %d", i+1),
					Icon:     icons.Trash2,
					IconOnly: true,
					Variant:  ui.ButtonGhost,
					Size:     ui.ButtonSizeSmall,
					Disabled: len(urls) <= 1,
				}),
			),
			ui.TextField(ui.TextFieldConfig{
				Name:        fmt.Sprintf("guide-urls[%d]", i),
				ID:          fmt.Sprintf("guide-fr-url-%d", i),
				Label:       fmt.Sprintf("Webhook URL %d", i+1),
				LabelHidden: true,
				Value:       u,
				Placeholder: "https://hooks.example.com/events",
			}),
		}
	}
	return ui.Form(ui.FormConfig{
		ID:         "guide-fr-custom-form",
		Action:     "/components/formrepeater#icons-and-placement",
		Method:     "GET",
		HideSubmit: true,
	},
		ui.FormRepeater(ui.FormRepeaterConfig{
			ID:         "guide-fr-urls",
			Name:       "guide-urls",
			MinItems:   1,
			MaxItems:   4,
			HideAdd:    true,
			HideRemove: true,
			Header: ui.Cluster(ui.ClusterConfig{Align: ui.AlignCenter, Gap: ui.GapSM},
				html.Strong(html.TextConfig{}, render.Text("Webhook endpoints")),
				ui.Spacer(),
				ui.RepeaterAddButton(ui.RepeaterAddButtonConfig{
					Name:     "guide-urls",
					Label:    "Add endpoint",
					Icon:     icons.Plus,
					Variant:  ui.ButtonSecondary,
					Size:     ui.ButtonSizeSmall,
					Disabled: len(urls) >= 4,
				}),
			),
			Items: items,
		}),
	)
}

func exampleFormRepeaterBounds() render.HTML {
	return ui.Form(ui.FormConfig{
		ID:         "guide-fr-capped-form",
		Action:     "/components/formrepeater",
		Method:     "GET",
		HideSubmit: true,
	},
		ui.FormRepeater(ui.FormRepeaterConfig{
			ID:          "guide-fr-capped",
			Name:        "guide-primary",
			MinItems:    1,
			MaxItems:    1,
			AddLabel:    "Add endpoint",
			RemoveLabel: "Remove",
			Items: [][]render.HTML{
				{
					ui.TextField(ui.TextFieldConfig{
						Name:  "guide-primary[0].url",
						ID:    "guide-fr-u0",
						Label: "Primary endpoint",
						Value: "https://hooks.example.com/v1",
					}),
				},
			},
		}),
	)
}

func exampleRepeaterTemplate(ctx context.Context) render.HTML {
	q := guideQuery(ctx)
	submitted := q.Has("guide-reviewers[0]") || q.Has("guide-reviewers_add") || q.Has("guide-reviewers_remove")
	var items []render.HTML
	readout := "Template seeded 2 initial rows (MinItems: 2)"
	if submitted {
		values := []string{}
		for i := range 4 {
			key := fmt.Sprintf("guide-reviewers[%d]", i)
			if !q.Has(key) {
				break
			}
			values = append(values, q.Get(key))
		}
		for len(values) < 2 {
			values = append(values, "")
		}
		switch {
		case q.Get("guide-reviewers_add") == "1" && len(values) < 4:
			values = append(values, "")
		case q.Has("guide-reviewers_remove"):
			idx, err := strconv.Atoi(q.Get("guide-reviewers_remove"))
			if err == nil && idx >= 0 && idx < len(values) && len(values) > 2 {
				values = append(values[:idx], values[idx+1:]...)
			}
		}
		items = make([]render.HTML, len(values))
		for i, v := range values {
			items[i] = ui.TextField(ui.TextFieldConfig{
				Name:        fmt.Sprintf("guide-reviewers[%d]", i),
				ID:          fmt.Sprintf("guide-rep-rev-%d", i),
				Label:       fmt.Sprintf("Reviewer %d", i+1),
				Value:       v,
				Placeholder: "team-handle",
			})
		}
		readout = fmt.Sprintf("%d reviewer rows (%s)", len(values), strings.Join(values, ", "))
	}
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		ui.Form(ui.FormConfig{
			ID:         "guide-rep-template-form",
			Action:     "/components/repeater",
			Method:     "GET",
			HideSubmit: true,
		},
			ui.Repeater(ui.RepeaterConfig{
				ID:          "guide-rep-reviewers",
				Name:        "guide-reviewers",
				Label:       "Required reviewers",
				MinItems:    2,
				MaxItems:    4,
				AddLabel:    "Add reviewer",
				RemoveLabel: "Remove",
				Items:       items,
				Template: func(i int) render.HTML {
					return ui.TextField(ui.TextFieldConfig{
						Name:        fmt.Sprintf("guide-reviewers[%d]", i),
						ID:          fmt.Sprintf("guide-rep-rev-%d", i),
						Label:       fmt.Sprintf("Reviewer %d", i+1),
						Placeholder: "team-handle",
					})
				},
			}),
		),
		html.Paragraph(html.TextConfig{ExtraAttrs: html.Attrs{"data-guide-rep-payload": ""}},
			render.Text("Repeater state: "),
			html.Strong(html.TextConfig{}, render.Text(readout)),
		),
	)
}

func exampleRepeaterItems(ctx context.Context) render.HTML {
	q := guideQuery(ctx)
	values := []string{"Run smoke suite", "Verify database backup"}
	if q.Has("guide-checks[0]") || q.Has("guide-checks_add") || q.Has("guide-checks_remove") {
		values = nil
		for i := range 3 {
			key := fmt.Sprintf("guide-checks[%d]", i)
			if !q.Has(key) {
				break
			}
			values = append(values, q.Get(key))
		}
		if len(values) == 0 {
			values = []string{"Run smoke suite"}
		}
		switch {
		case q.Get("guide-checks_add") == "1" && len(values) < 3:
			values = append(values, "Notify #releases")
		case q.Has("guide-checks_remove"):
			idx, err := strconv.Atoi(q.Get("guide-checks_remove"))
			if err == nil && idx >= 0 && idx < len(values) && len(values) > 1 {
				values = append(values[:idx], values[idx+1:]...)
			}
		}
	}
	items := make([]render.HTML, len(values))
	for i, v := range values {
		items[i] = ui.TextField(ui.TextFieldConfig{
			Name:  fmt.Sprintf("guide-checks[%d]", i),
			ID:    fmt.Sprintf("guide-rep-chk-%d", i),
			Label: fmt.Sprintf("Check %d", i+1),
			Value: v,
		})
	}
	return ui.Form(ui.FormConfig{
		ID:         "guide-rep-items-form",
		Action:     "/components/repeater#explicit-items",
		Method:     "GET",
		HideSubmit: true,
	},
		ui.Repeater(ui.RepeaterConfig{
			ID:             "guide-rep-checks",
			Name:           "guide-checks",
			Label:          "Pre-deploy checks",
			MinItems:       1,
			MaxItems:       3,
			AddLabel:       "Add check",
			AddIcon:        icons.Plus,
			RemoveLabel:    "Remove check",
			RemoveIcon:     icons.Trash2,
			RemoveIconOnly: true,
			Items:          items,
		}),
	)
}

func exampleRepeaterCustomPlacement(ctx context.Context) render.HTML {
	q := guideQuery(ctx)
	targets := []string{"staging.meridian.internal", "prod-eu.meridian.internal"}
	if q.Has("guide-targets[0]") || q.Has("guide-targets_add") || q.Has("guide-targets_remove") {
		targets = nil
		for i := range 4 {
			key := fmt.Sprintf("guide-targets[%d]", i)
			if !q.Has(key) {
				break
			}
			targets = append(targets, q.Get(key))
		}
		if len(targets) == 0 {
			targets = []string{"staging.meridian.internal"}
		}
		switch {
		case q.Get("guide-targets_add") == "1" && len(targets) < 4:
			targets = append(targets, fmt.Sprintf("edge-%d.meridian.internal", len(targets)+1))
		case q.Has("guide-targets_remove"):
			if idx, err := strconv.Atoi(q.Get("guide-targets_remove")); err == nil && idx >= 0 && idx < len(targets) && len(targets) > 1 {
				targets = append(targets[:idx], targets[idx+1:]...)
			}
		}
	}
	items := make([]render.HTML, len(targets))
	for i, host := range targets {
		items[i] = ui.Stack(ui.StackConfig{Gap: ui.GapXS},
			ui.Cluster(ui.ClusterConfig{Align: ui.AlignCenter, Gap: ui.GapSM},
				html.Strong(html.TextConfig{}, render.Text(fmt.Sprintf("Target %d", i+1))),
				ui.Spacer(),
				ui.RepeaterRemoveButton(ui.RepeaterRemoveButtonConfig{
					Name:     "guide-targets",
					Index:    i,
					Label:    fmt.Sprintf("Remove target %d", i+1),
					Icon:     icons.Trash2,
					IconOnly: true,
					Variant:  ui.ButtonGhost,
					Size:     ui.ButtonSizeSmall,
					Disabled: len(targets) <= 1,
				}),
			),
			ui.TextField(ui.TextFieldConfig{
				Name:        fmt.Sprintf("guide-targets[%d]", i),
				ID:          fmt.Sprintf("guide-rep-target-%d", i),
				Label:       fmt.Sprintf("Deploy host %d", i+1),
				LabelHidden: true,
				Value:       host,
				Placeholder: "edge.example.com",
			}),
		)
	}
	return ui.Form(ui.FormConfig{
		ID:         "guide-rep-custom-form",
		Action:     "/components/repeater#icons-and-placement",
		Method:     "GET",
		HideSubmit: true,
	},
		ui.Repeater(ui.RepeaterConfig{
			ID:         "guide-rep-targets",
			Name:       "guide-targets",
			MinItems:   1,
			MaxItems:   4,
			HideAdd:    true,
			HideRemove: true,
			Header: ui.Cluster(ui.ClusterConfig{Align: ui.AlignCenter, Gap: ui.GapSM},
				html.Strong(html.TextConfig{}, render.Text("Deploy targets")),
				ui.Spacer(),
				ui.RepeaterAddButton(ui.RepeaterAddButtonConfig{
					Name:     "guide-targets",
					Label:    "Add target",
					Icon:     icons.Plus,
					Variant:  ui.ButtonSecondary,
					Size:     ui.ButtonSizeSmall,
					Disabled: len(targets) >= 4,
				}),
			),
			Items: items,
		}),
	)
}

func exampleFileUploadMultiple() render.HTML {
	return ui.FileUpload(ui.FileUploadConfig{
		Name:      "guide-attachments",
		ID:        "guide-upload-multi",
		Label:     "Attach build logs",
		Accept:    ".log,.txt,.json",
		Multiple:  true,
		MaxSizeMB: 5,
		Help:      "Plain text or JSON logs",
	})
}

func exampleFileUploadButtonTrigger() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapLG},
		ui.FileUpload(ui.FileUploadConfig{
			Name:        "guide-cv",
			ID:          "guide-upload-cv",
			Label:       "Resume or CV",
			Variant:     ui.FileUploadButton,
			ButtonLabel: "Add CV",
			Icon:        "file-plus",
			Accept:      ".pdf,.doc,.docx",
			MaxSizeMB:   5,
			Removable:   true,
			Help:        "PDF or Word document",
		}),
		ui.Cluster(ui.ClusterConfig{Gap: ui.GapMD, Align: ui.AlignCenter},
			ui.FileTrigger(ui.FileTriggerConfig{
				For:     "guide-standalone-input",
				Label:   "Choose cover letter",
				Variant: ui.ButtonPrimary,
				Icon:    "upload",
			}),
			ui.Muted("Standalone native <label for> trigger"),
			headless.Input(headless.InputProps{ID: "guide-standalone-input", Name: "cover_letter", Type: "file", Extra: html.Attrs{"accept": ".pdf"}}, headless.Classes{headless.PartRoot: "cui-visually-hidden"}),
		),
	)
}

func exampleFileUploadAvatarAndCover() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapXL},
		ui.Cluster(ui.ClusterConfig{Gap: ui.GapXL, Align: ui.AlignStart},
			ui.FileUpload(ui.FileUploadConfig{
				Name:              "guide-avatar",
				ID:                "guide-upload-avatar",
				Label:             "Profile photo",
				Variant:           ui.FileUploadAvatar,
				ButtonLabel:       "Change photo",
				Accept:            "image/*",
				MaxSizeMB:         4,
				CurrentPreviewURL: demoUploadAvatarImgPath,
				Help:              "Square PNG or JPEG",
			}),
			ui.FileUpload(ui.FileUploadConfig{
				Name:        "guide-logo",
				ID:          "guide-upload-logo",
				Label:       "Workspace icon",
				Variant:     ui.FileUploadAvatar,
				Square:      true,
				ButtonLabel: "Change icon",
				Accept:      "image/*",
				MaxSizeMB:   2,
			}),
		),
		ui.FileUpload(ui.FileUploadConfig{
			Name:              "guide-banner",
			ID:                "guide-upload-cover",
			Label:             "Cover image",
			Variant:           ui.FileUploadCover,
			ButtonLabel:       "Replace cover",
			Accept:            "image/*",
			MaxSizeMB:         6,
			CurrentPreviewURL: demoUploadCoverImgPath,
			Help:              "16:9 hero banner",
		}),
	)
}

func exampleFileUploadQueue() render.HTML {
	return ui.FileUpload(ui.FileUploadConfig{
		Name:       "guide-gallery",
		ID:         "guide-upload-queue",
		Label:      "Project screenshots",
		Accept:     "image/*,.pdf",
		Multiple:   true,
		Append:     true,
		MaxFiles:   5,
		MaxTotalMB: 15,
		MaxSizeMB:  5,
		Paste:      true,
		Removable:  true,
		Preview:    ui.FilePreviewStrip,
		Help:       "Append multiple picks, paste screenshots, or remove individual cards (max 5 files, 15 MB total)",
	})
}

func exampleFileUploadTransfers() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapXL},
		ui.Form(ui.FormConfig{
			Action:      demoUploadDirectPath,
			Method:      "POST",
			Multipart:   true,
			SubmitLabel: "Submit with XHR progress",
			ID:          "guide-form-progress",
		},
			ui.FileUpload(ui.FileUploadConfig{
				Name:      "guide-form-file",
				ID:        "guide-upload-form-xhr",
				Label:     "Multipart form with XHR progress",
				MaxSizeMB: demoUploadMaxSizeMB,
				Upload:    &ui.FileUploadTransfer{Mode: "form"},
				Help:      "Submits via XHR with live <progress>, Cancel, and Retry.",
			}),
		),
		ui.FileUpload(ui.FileUploadConfig{
			Name:      "guide-direct-file",
			ID:        "guide-upload-direct",
			Label:     "Direct async upload (returns storage key)",
			MaxSizeMB: demoUploadMaxSizeMB,
			Removable: true,
			Upload: &ui.FileUploadTransfer{
				Mode:       "direct",
				URL:        demoUploadDirectPath,
				AutoUpload: true,
				FieldName:  "file",
				ValueName:  "uploaded_key",
			},
			Help: "Uploads immediately on pick and populates a hidden uploaded_key input.",
		}),
		ui.FileUpload(ui.FileUploadConfig{
			Name:      "guide-presigned-file",
			ID:        "guide-upload-presigned",
			Label:     "Presigned PUT upload",
			MaxSizeMB: demoUploadMaxSizeMB,
			Removable: true,
			Upload: &ui.FileUploadTransfer{
				Mode:      "presigned",
				URL:       demoUploadPresignPath,
				ValueName: "presigned_key",
			},
			Help: "Negotiates a presigned PUT URL via JSON POST, then streams bytes directly.",
		}),
		ui.FileUpload(ui.FileUploadConfig{
			Name:      "guide-chunked-file",
			ID:        "guide-upload-chunked",
			Label:     "Resumable chunked upload (Pause / Resume)",
			MaxSizeMB: demoUploadMaxSizeMB,
			Removable: true,
			Upload: &ui.FileUploadTransfer{
				Mode:        "chunked",
				URL:         demoUploadChunkedPath,
				ValueName:   "chunked_key",
				ChunkSizeKB: 64,
			},
			Help: "Uploads 64 KiB chunks with Pause/Resume via HEAD Upload-Offset and Cancel cleanup.",
		}),
	)
}

func exampleFileUploadStates() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapLG},
		ui.FileUpload(ui.FileUploadConfig{
			Name:      "guide-cert",
			ID:        "guide-upload-err",
			Label:     "Upload TLS certificate",
			Accept:    ".pem,.crt",
			MaxSizeMB: 2,
			Error:     "Rejected: expected a .pem or .crt file under 2 MB.",
		}),
		ui.FileUpload(ui.FileUploadConfig{
			Name:     "guide-locked",
			ID:       "guide-upload-disabled",
			Label:    "Archived bundle",
			Disabled: true,
			Help:     "Uploads are locked while a release is frozen.",
		}),
	)
}

func exampleDropzoneCustomPrompt() render.HTML {
	return ui.FileDropzone(ui.FileDropzoneConfig{
		Name:        "guide-cover",
		ID:          "guide-dz-cover",
		Label:       "Cover image",
		Prompt:      "Drop a PNG or WebP image here, or press Enter to browse",
		Accept:      "image/png,image/webp",
		ShowPreview: true,
		MaxSizeMB:   4,
		Help:        "16:9 images look best.",
	})
}

func exampleDropzoneCoverAndQueue() render.HTML {
	return ui.FileDropzone(ui.FileDropzoneConfig{
		Name:              "guide-dz-media",
		ID:                "guide-dz-cover-queue",
		Label:             "Hero media with append queue",
		Accept:            "image/*",
		Multiple:          true,
		Append:            true,
		Paste:             true,
		Removable:         true,
		MaxFiles:          4,
		PreviewMode:       ui.FilePreviewCover,
		CurrentPreviewURL: demoUploadCoverImgPath,
		MaxSizeMB:         6,
		Help:              "Drop, pick, or paste images; clear restores the saved cover.",
	})
}

func exampleDropzoneStates() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapLG},
		ui.FileDropzone(ui.FileDropzoneConfig{
			Name:      "guide-batch",
			ID:        "guide-dz-err",
			Label:     "Screenshot batch",
			Accept:    "image/*",
			Multiple:  true,
			MaxSizeMB: 5,
			Help:      "PNG, JPEG, or WebP images",
			Error:     "File exceeds the 5 MB limit; pick a smaller image.",
		}),
		ui.FileDropzone(ui.FileDropzoneConfig{
			Name:     "guide-dz-off",
			ID:       "guide-dz-disabled",
			Label:    "Read-only media slot",
			Disabled: true,
			Help:     "Editing is disabled for published drafts.",
		}),
	)
}

func exampleStepWizardInteractive(ctx context.Context) render.HTML {
	q := guideQuery(ctx)
	step := 0
	if raw := q.Get("guide-wiz-step"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed >= 0 && parsed <= 2 {
			step = parsed
		}
	}
	plan := q.Get("guide-wiz-plan")
	if plan != "starter" && plan != "team" && plan != "enterprise" {
		plan = "team"
	}
	slug := strings.TrimSpace(q.Get("guide-wiz-slug"))
	action := q.Get("wizard_action")

	var errs ui.FieldErrors
	completed := false
	switch action {
	case "back":
		if step > 0 {
			step--
		}
	case "next":
		switch step {
		case 0:
			step = 1
		case 1:
			if !isSlugToken(slug) {
				errs = ui.FieldErrors{"guide-wiz-slug": "use lowercase letters, numbers, and hyphens only (3+ chars)"}
			} else {
				step = 2
			}
		case 2:
			if !isSlugToken(slug) {
				step = 1
				errs = ui.FieldErrors{"guide-wiz-slug": "use lowercase letters, numbers, and hyphens only (3+ chars)"}
			} else {
				completed = true
			}
		}
	}

	if completed {
		return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
			ui.Callout(ui.CalloutConfig{
				Variant: ui.StatusSuccess,
				Title:   "Workspace ready",
			}, render.Text(fmt.Sprintf("Created %q on the %s plan.", slug, plan))),
			ui.Cluster(ui.ClusterConfig{},
				ui.LinkButton(ui.LinkButtonConfig{
					Label:   "Start wizard over",
					Href:    "/components/stepwizard",
					Variant: ui.ButtonSecondary,
				}),
			),
		)
	}

	hidden := []render.HTML{
		render.VoidTag("input", html.Attrs{"type": "hidden", "name": "guide-wiz-step", "value": strconv.Itoa(step)}),
	}
	if step != 0 {
		hidden = append(hidden, render.VoidTag("input", html.Attrs{"type": "hidden", "name": "guide-wiz-plan", "value": plan}))
	}
	if step != 1 && slug != "" {
		hidden = append(hidden, render.VoidTag("input", html.Attrs{"type": "hidden", "name": "guide-wiz-slug", "value": slug}))
	}

	return ui.StepWizard(ui.StepWizardConfig{
		ID:           "guide-wiz-live",
		Action:       "/components/stepwizard",
		Method:       "GET",
		CurrentStep:  step,
		Errors:       errs,
		FieldLabels:  map[string]string{"guide-wiz-slug": "Workspace slug"},
		FieldIDs:     map[string]string{"guide-wiz-slug": "guide-wiz-live-slug"},
		HiddenFields: hidden,
		Steps: []ui.StepWizardStep{
			{
				Heading:     "Plan",
				Description: "Choose a workspace tier; the choice rides forward in HiddenFields.",
				Fields: []render.HTML{
					ui.RadioGroup(ui.RadioGroupConfig{
						ID:     "guide-wiz-plan",
						Legend: "Workspace plan",
						Name:   "guide-wiz-plan",
						Options: []ui.RadioGroupOption{
							{Label: "Starter", Value: "starter", Checked: plan == "starter"},
							{Label: "Team", Value: "team", Checked: plan == "team"},
							{Label: "Enterprise", Value: "enterprise", Checked: plan == "enterprise"},
						},
					}),
				},
			},
			{
				Heading:     "Workspace",
				Description: "Enter a lowercase slug (3+ characters), or click Back to verify Plan is preserved.",
				Fields: []render.HTML{
					ui.TextField(ui.TextFieldConfig{
						Name:        "guide-wiz-slug",
						ID:          "guide-wiz-live-slug",
						Label:       "Workspace slug",
						Value:       slug,
						Placeholder: "meridian-ops",
						Error:       errs["guide-wiz-slug"],
						Help:        fmt.Sprintf("Selected plan carried in HiddenFields: %s.", plan),
					}),
				},
			},
			{
				Heading:     "Confirm",
				Description: "Review carried answers before submitting.",
				Fields: []render.HTML{
					ui.DetailList(ui.DetailListConfig{
						Inline: true,
						Items: []ui.DetailItem{
							{Label: "Plan", Value: render.Text(plan)},
							{Label: "Workspace", Value: render.Text(slug)},
						},
					}),
				},
			},
		},
	})
}

func exampleStepWizardFinal(ctx context.Context) render.HTML {
	q := guideQuery(ctx)
	status := ""
	if q.Get("guide-wiz-final") == "1" {
		switch q.Get("wizard_action") {
		case "back":
			status = "Back submitted wizard_action=back with carried plan=team and slug=meridian."
		case "next":
			status = "Final step submitted wizard_action=next with carried plan=team and slug=meridian."
		}
	}
	blocks := []render.HTML{
		ui.StepWizard(ui.StepWizardConfig{
			ID:          "guide-wiz-final",
			Action:      "/components/stepwizard",
			Method:      "GET",
			CurrentStep: 2,
			HiddenFields: []render.HTML{
				render.VoidTag("input", html.Attrs{"type": "hidden", "name": "guide-wiz-final", "value": "1"}),
				render.VoidTag("input", html.Attrs{"type": "hidden", "name": "guide-wiz-final-plan", "value": "team"}),
				render.VoidTag("input", html.Attrs{"type": "hidden", "name": "guide-wiz-final-slug", "value": "meridian"}),
			},
			Steps: []ui.StepWizardStep{
				{Heading: "Plan"},
				{Heading: "Workspace"},
				{
					Heading:     "Confirm",
					Description: "Verify carried values before submitting.",
					Fields: []render.HTML{
						ui.DetailList(ui.DetailListConfig{
							Inline: true,
							Items: []ui.DetailItem{
								{Label: "Plan", Value: render.Text("team")},
								{Label: "Workspace", Value: render.Text("meridian")},
							},
						}),
					},
				},
			},
		}),
	}
	if status != "" {
		blocks = append(blocks, ui.Callout(ui.CalloutConfig{
			Variant: ui.StatusSuccess,
			Title:   "Final step action received",
		}, render.Text(status)))
	}
	blocks = append(blocks, ui.Cluster(ui.ClusterConfig{},
		ui.LinkButton(ui.LinkButtonConfig{
			Label:   "Try live POST + Island wizard",
			Href:    "/forms/wizard",
			Variant: ui.ButtonSecondary,
		}),
	))
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD}, blocks...)
}

func exampleValidationSummaryLiveHybrid(ctx context.Context) render.HTML {
	q := guideQuery(ctx)
	submitted := q.Get("guide-vsl-submitted") == "1"
	slug := strings.TrimSpace(q.Get("guide-slug"))
	email := strings.TrimSpace(q.Get("guide-email"))
	errs := ui.FieldErrors{}
	if submitted {
		if slug == "admin" || slug == "system" {
			errs["guide-slug"] = fmt.Sprintf("%q is reserved on the server — pick another slug", slug)
		} else if len(slug) < 3 {
			errs["guide-slug"] = "must be at least 3 characters"
		}
		if !strings.Contains(email, "@") {
			errs["guide-email"] = "enter a valid email address"
		}
	}
	var banner render.HTML
	if submitted && len(errs) == 0 {
		banner = ui.Callout(ui.CalloutConfig{
			Variant: ui.StatusSuccess,
			Title:   "Workspace slug accepted",
		}, render.Text(fmt.Sprintf("Client regex and server reservation check both passed for %q (%s).", slug, email)))
	}
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		banner,
		ui.Form(ui.FormConfig{
			ID:          "guide-vsl-form",
			Action:      "/components/validationsummary#live-hybrid",
			Method:      "GET",
			SubmitLabel: "Check workspace",
		},
			render.VoidTag("input", map[string]string{"type": "hidden", "name": "guide-vsl-submitted", "value": "1"}),
			ui.ValidationSummary(ui.ValidationSummaryConfig{
				ID:     "guide-vsl-summary",
				Live:   true,
				Errors: errs,
				FieldLabels: map[string]string{
					"guide-slug":  "Workspace slug",
					"guide-email": "Owner email",
				},
				FieldIDs: map[string]string{
					"guide-slug":  "guide-vsl-slug",
					"guide-email": "guide-vsl-email",
				},
				FieldOrder: []string{"guide-slug", "guide-email"},
			}),
			ui.TextField(ui.TextFieldConfig{
				Name:        "guide-slug",
				ID:          "guide-vsl-slug",
				Label:       "Workspace slug",
				Value:       slug,
				Placeholder: "acme-prod",
				Required:    true,
				MinLength:   3,
				Help:        `Lowercase letters, numbers, and hyphens only. Try "My Space!" (instant client regex) or "admin" (server check).`,
				Error:       errs["guide-slug"],
				ExtraAttrs: html.Attrs{
					"pattern": "[a-z0-9]+(?:-[a-z0-9]+)*",
					"title":   "Use lowercase letters, numbers, and hyphens only",
				},
			}),
			ui.FormField(ui.FormFieldConfig{
				For:      "guide-vsl-email",
				Label:    "Owner email",
				Required: true,
				Error:    errs["guide-email"],
				Input: func(c headless.FieldControl) render.HTML {
					return ui.Control(ui.ControlConfig{
						Field:       c,
						Type:        "email",
						Name:        "guide-email",
						Value:       email,
						Placeholder: "ops@example.com",
					})
				},
			}),
		),
	)
}

func exampleProgressStepsHorizontal(ctx context.Context) render.HTML {
	stages := []string{"plan", "configure", "verify", "launch"}
	labels := []string{"Plan", "Configure", "Verify", "Launch"}
	currentIdx := 2
	switch guideQuery(ctx).Get("guide-stage") {
	case "plan":
		currentIdx = 0
	case "configure":
		currentIdx = 1
	case "verify":
		currentIdx = 2
	case "launch":
		currentIdx = 3
	}
	steps := make([]ui.ProgressStep, len(stages))
	for i, key := range stages {
		status := ui.ProgressStepUpcoming
		switch {
		case i < currentIdx:
			status = ui.ProgressStepComplete
		case i == currentIdx:
			status = ui.ProgressStepCurrent
		}
		steps[i] = ui.ProgressStep{
			Label:  labels[i],
			Status: status,
			Href:   "/components/progresssteps?guide-stage=" + key,
		}
	}
	rows := []render.HTML{
		ui.ProgressSteps(ui.ProgressStepsConfig{
			ID:    "guide-progress-horizontal",
			Label: "Deployment progress",
			Steps: steps,
		}),
		html.Paragraph(html.TextConfig{ExtraAttrs: html.Attrs{"data-guide-progress-stage": ""}},
			render.Text("Active stage: "),
			html.Strong(html.TextConfig{}, render.Text(labels[currentIdx])),
		),
	}
	if currentIdx < len(stages)-1 {
		rows = append(rows, ui.Cluster(ui.ClusterConfig{},
			ui.LinkButton(ui.LinkButtonConfig{
				Label:   "Advance to " + labels[currentIdx+1],
				Href:    "/components/progresssteps?guide-stage=" + stages[currentIdx+1],
				Variant: ui.ButtonSecondary,
			}),
		))
	} else {
		rows = append(rows, ui.Cluster(ui.ClusterConfig{},
			ui.LinkButton(ui.LinkButtonConfig{
				Label:   "Reset to Verify",
				Href:    "/components/progresssteps?guide-stage=verify",
				Variant: ui.ButtonSecondary,
			}),
		))
	}
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD}, rows...)
}

func exampleProgressStepsVertical(ctx context.Context) render.HTML {
	stages := []struct{ key, label, hint string }{
		{"build", "Build artifact", "Completed in 42s"},
		{"staging", "Staging verification", "Smoke tests passed"},
		{"canary", "Production canary", "Serving 10% of traffic"},
		{"rollout", "Full rollout", "Waiting for approval"},
	}
	currentIdx := 2
	switch guideQuery(ctx).Get("guide-vstage") {
	case "build":
		currentIdx = 0
	case "staging":
		currentIdx = 1
	case "canary":
		currentIdx = 2
	case "rollout":
		currentIdx = 3
	}
	steps := make([]ui.ProgressStep, len(stages))
	for i, s := range stages {
		status := ui.ProgressStepUpcoming
		switch {
		case i < currentIdx:
			status = ui.ProgressStepComplete
		case i == currentIdx:
			status = ui.ProgressStepCurrent
		}
		steps[i] = ui.ProgressStep{
			Label:  s.label,
			Hint:   s.hint,
			Status: status,
			Href:   "/components/progresssteps?guide-vstage=" + s.key + "#vertical",
		}
	}
	rows := []render.HTML{
		ui.ProgressSteps(ui.ProgressStepsConfig{
			ID:          "guide-progress-vertical",
			Label:       "Release rollout",
			Orientation: ui.ProgressStepsVertical,
			Steps:       steps,
		}),
	}
	if currentIdx < len(stages)-1 {
		rows = append(rows, ui.Cluster(ui.ClusterConfig{},
			ui.LinkButton(ui.LinkButtonConfig{
				Label:   "Advance to " + stages[currentIdx+1].label,
				Href:    "/components/progresssteps?guide-vstage=" + stages[currentIdx+1].key + "#vertical",
				Variant: ui.ButtonSecondary,
			}),
		))
	}
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD}, rows...)
}

func exampleHeroCentered() render.HTML {
	return ui.Hero(ui.HeroConfig{
		Centered:     true,
		HeadingLevel: 3,
		Eyebrow:      "Release 1.0",
		Title:        "Typed Go pages with zero client build",
		Subtitle:     "Render HTML on the server and hydrate only the interactions each screen needs.",
		AriaLabel:    "Release announcement",
		Actions: []render.HTML{
			ui.LinkButton(ui.LinkButtonConfig{
				Label:   "Read the quickstart",
				Href:    "/get-started",
				Variant: ui.ButtonPrimary,
			}),
		},
	})
}

func exampleHeroSplitMedia() render.HTML {
	return ui.Hero(ui.HeroConfig{
		HeadingLevel: 3,
		Title:        "One binary from SQL to UI",
		Lede: render.Join(
			render.Text("Compose "),
			html.Code(html.TextConfig{}, render.Text("framework/ui")),
			render.Text(" screens alongside typed handlers and migrations."),
		),
		AriaLabel: "Product overview",
		Actions: []render.HTML{
			ui.LinkButton(ui.LinkButtonConfig{
				Label:   "Browse components",
				Href:    "/components/",
				Variant: ui.ButtonPrimary,
			}),
			ui.LinkButton(ui.LinkButtonConfig{
				Label:   "Explore docs",
				Href:    "/docs/",
				Variant: ui.ButtonSecondary,
			}),
		},
		Footer: html.Paragraph(html.TextConfig{}, render.Text("MIT licensed · Go standard library router")),
		Media: ui.Card(ui.CardConfig{
			Heading:      "cmd/app/main.go",
			HeadingLevel: 2,
			Description:  "Typed routes, database migrations, and UI components compiled into one binary.",
		}),
	})
}

func exampleHeroSplitMediaWide() render.HTML {
	return ui.HeroSplit(ui.HeroSplitConfig{
		HeadingID: "guide-hs-heading",
		Ratio:     ui.HeroSplitMediaWide,
		Copy: ui.Stack(ui.StackConfig{Gap: ui.GapMD},
			html.Heading(html.HeadingConfig{Level: 2, ID: "guide-hs-heading"}, render.Text("One binary from SQL to UI")),
			html.Paragraph(html.TextConfig{}, render.Text("Ship complete web applications with typed Go screens, migrations, and scoped styling in one executable.")),
			ui.Cluster(ui.ClusterConfig{},
				ui.LinkButton(ui.LinkButtonConfig{
					Label:   "Browse components",
					Href:    "/components/",
					Variant: ui.ButtonPrimary,
				}),
				ui.LinkButton(ui.LinkButtonConfig{
					Label:   "Read docs",
					Href:    "/docs/",
					Variant: ui.ButtonSecondary,
				}),
			),
		),
		Media: ui.CodeBlock(ui.CodeBlockConfig{
			Language: "go",
			Code:     "ui.HeroSplit(ui.HeroSplitConfig{\n\tHeadingID: \"hero-title\",\n\tRatio:     ui.HeroSplitMediaWide,\n\tCopy:      copyBlock,\n\tMedia:     preview,\n})",
		}),
	})
}

func exampleHeroSplitCopyWide() render.HTML {
	return ui.HeroSplit(ui.HeroSplitConfig{
		AriaLabel: "Architecture summary",
		Ratio:     ui.HeroSplitCopyWide,
		Copy: ui.Stack(ui.StackConfig{Gap: ui.GapSM},
			html.Heading(html.HeadingConfig{Level: 2, ID: "guide-hs-copy-heading"}, render.Text("Server truth, hydrated in place")),
			html.Paragraph(html.TextConfig{}, render.Text("Pages render complete HTML on the first request and upgrade links and forms without client re-renders.")),
			ui.Cluster(ui.ClusterConfig{},
				ui.LinkButton(ui.LinkButtonConfig{
					Label:   "See live examples",
					Href:    "/examples/catalog",
					Variant: ui.ButtonSecondary,
				}),
			),
		),
		Media: ui.Card(ui.CardConfig{
			Heading:      "Instant first paint",
			HeadingLevel: 3,
			Description:  "Pages arrive complete with scoped styles and interactive islands ready on load.",
		}),
	})
}

func examplePricingCardGrid(ctx context.Context) render.HTML {
	selected := guideQuery(ctx).Get("guide-plan")
	grid := ui.Grid(ui.GridConfig{Min: "15rem", Gap: ui.GapLG},
		ui.PricingCard(ui.PricingCardConfig{
			ID:          "guide-plan-hobby",
			Name:        "Hobby",
			Price:       "$0",
			Period:      "/mo",
			Description: "Personal prototypes and static docs.",
			Features:    []string{"1 workspace", "Community support"},
			CTALabel:    "Start with Hobby",
			CTAHref:     "/components/pricingcard?guide-plan=hobby",
		}),
		ui.PricingCard(ui.PricingCardConfig{
			ID:          "guide-plan-team",
			Name:        "Team",
			Price:       "$49",
			Period:      "/mo",
			Description: "Production apps with shared environments.",
			Features:    []string{"Unlimited workspaces", "Role-based access", "Audit log retention", "Email support"},
			CTAHref:     "/components/pricingcard?guide-plan=team",
			Featured:    true,
		}),
		ui.PricingCard(ui.PricingCardConfig{
			ID:          "guide-plan-enterprise",
			Name:        "Enterprise",
			Price:       "Custom",
			Description: "Dedicated infrastructure and SLAs.",
			Features:    []string{"SAML SSO and SCIM", "Custom retention windows", "Dedicated support channel"},
			CTALabel:    "Inspect Enterprise",
			CTAHref:     "/components/pricingcard?guide-plan=enterprise",
		}),
	)
	if selected == "" {
		return grid
	}
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		ui.Callout(ui.CalloutConfig{
			Variant: ui.StatusInfo,
			Title:   "Plan selected: " + selected,
		}, render.Text("Each card's CTA routes over SPA GET with ?guide-plan="+selected+".")),
		grid,
	)
}

func exampleAuthCardAlert(ctx context.Context) render.HTML {
	q := guideQuery(ctx)
	code := strings.TrimSpace(q.Get("guide-invite"))
	var alert, notice render.HTML
	switch {
	case q.Get("guide-view") == "reset":
		notice = render.Text("A fresh demo workspace code was issued. Enter meridian-2026 below to continue.")
	case code != "":
		notice = render.Text(fmt.Sprintf("Workspace code %q accepted over GET.", code))
	default:
		alert = render.Text("That invite code has expired. Request a fresh link or enter another code.")
	}
	return ui.AuthCard(ui.AuthCardConfig{
		Alert:  alert,
		Notice: notice,
		Body: ui.Stack(ui.StackConfig{Gap: ui.GapMD},
			html.Heading(html.HeadingConfig{Level: 2, ID: "guide-auth-alert-heading"}, render.Text("Workspace access")),
			ui.Form(ui.FormConfig{
				ID:              "guide-auth-form",
				Action:          "/components/authcard",
				Method:          "GET",
				SubmitLabel:     "Continue",
				SubmitFullWidth: true,
			},
				ui.TextField(ui.TextFieldConfig{
					Name:        "guide-invite",
					ID:          "guide-auth-invite",
					Label:       "Workspace code",
					Value:       code,
					Placeholder: "meridian-2026",
					Required:    true,
					Help:        "Non-personal demo code; submits via GET.",
				}),
			),
		),
		Footer: ui.Link(ui.LinkConfig{
			Href: "/components/authcard?guide-view=reset",
			Text: "Need a new workspace code?",
		}),
	})
}

func exampleAuthCardNotice() render.HTML {
	return ui.AuthCard(ui.AuthCardConfig{
		Notice: render.Text("If that workspace exists, instructions are ready in the next step."),
		Body: ui.Stack(ui.StackConfig{Gap: ui.GapMD},
			html.Heading(html.HeadingConfig{Level: 2, ID: "guide-auth-notice-heading"}, render.Text("Check your inbox")),
			html.Paragraph(html.TextConfig{}, render.Text("Return to the sign-in screen once your session is active.")),
		),
		Footer: ui.Link(ui.LinkConfig{
			Href: "/components/authcard?guide-view=signin",
			Text: "Back to sign in",
		}),
	})
}

func exampleThemeTogglePill() render.HTML {
	return ui.ThemeToggle(ui.ThemeToggleConfig{
		ID:         "guide-theme-pill",
		Variant:    ui.ThemeTogglePill,
		Fill:       true,
		LightLabel: "Light",
		AutoLabel:  "System",
		DarkLabel:  "Dark",
	})
}

func exampleThemeToggleButtons() render.HTML {
	return ui.Cluster(ui.ClusterConfig{Gap: ui.GapMD, Align: ui.AlignCenter},
		ui.ThemeToggle(ui.ThemeToggleConfig{
			ID:      "guide-theme-icon",
			Variant: ui.ThemeToggleIcon,
		}),
		ui.ThemeToggle(ui.ThemeToggleConfig{
			ID:         "guide-theme-label",
			Variant:    ui.ThemeToggleLabel,
			LightLabel: "Light mode",
			DarkLabel:  "Dark mode",
		}),
	)
}

func exampleThemePickerOverride() render.HTML {
	return ui.ThemePicker(ui.ThemePickerConfig{
		ID:           "guide-theme-picker",
		DefaultLabel: "App default",
		Themes: []ui.ThemeChoice{
			{Label: guideForestLabel, Theme: guideForestTheme},
		},
	})
}

func exampleThemePickerFill() render.HTML {
	return ui.ThemePicker(ui.ThemePickerConfig{
		ID:           "guide-theme-picker-fill",
		DefaultLabel: "Reset theme",
		Fill:         true,
		Themes: []ui.ThemeChoice{
			{Label: guideForestLabel, Theme: guideForestTheme},
		},
	})
}
