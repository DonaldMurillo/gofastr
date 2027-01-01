package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"unicode"

	xnethtml "golang.org/x/net/html"

	"github.com/DonaldMurillo/gofastr/battery/sitesearch"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/examples/site/docpage"
	"github.com/DonaldMurillo/gofastr/examples/site/headlesspreview"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

type headlessGuide struct {
	Summary     string
	Description string
	Source      []string
	Notes       string
	StyledDemo  bool
	Demo        func() render.HTML
}

func hg(summary, desc, notes string, src ...string) headlessGuide {
	return headlessGuide{Summary: summary, Description: desc, Notes: notes, Source: src}
}

func (g headlessGuide) demo(fn func() render.HTML) headlessGuide { g.Demo = fn; return g }

func (g headlessGuide) styled(fn func() render.HTML) headlessGuide {
	g.Demo, g.StyledDemo = fn, true
	return g
}

var headlessGuides = map[string]headlessGuide{
	"Button":     hg("Renders a semantic <button> for actions or an <a> for destinations, with variant classes, icon slots, disabled link semantics, and typed RPC/signal Action wiring.", "Omit Href to emit a <button type=\"button\"> (preventing accidental form submits). Set Href to render an <a> that supports middle-click and client-side SPA navigation, and set External: true to emit target=\"_blank\" with rel=\"noopener noreferrer\".", "Variant classes resolve as \"root--<variant>\" (and sizes as \"root--<size>\") in headless.Classes. When Disabled is set alongside Href, headless.Button omits href and emits aria-disabled=\"true\" so the link cannot be activated.", "headlessButtonExample"),
	"CopyButton": hg("Copies the text of a target element by ID via headless-copy, announces success or clipboard refusal in a polite live region, and optionally fires a toast.", "By default headless-copy swaps the label text in place inside the PartLabel span so the control works with zero CSS. Set CSSStateLabels: true if your stylesheet prefers separate PartCopyCopied and PartCopyFailed spans.", "Target must be an element ID (a leading \"#\" is stripped). Keeping the target readable in the DOM guarantees copyable text even without JavaScript; password inputs are refused automatically.", "headlessCopyButtonExample"),
	"Field":      hg("Pairs a <label>, optional hint, control callback, and server error message with automatic aria-describedby (error before hint) and aria-invalid wiring.", "Field invokes your build callback with a headless.FieldControl holding ID, DescribedBy, Invalid, and Required, so any input, textarea, or select receives consistent accessibility wiring. Set ReserveError: true to emit an empty data-hui-field-error node that client scripts can populate without shifting markup.", "Label and For are required. Hint renders between the label and the control, while Error renders below the control and is listed first in aria-describedby so assistive technology announces errors ahead of help text.", "headlessFieldExample"),
	"Input":      hg("Renders a semantic <input> control carrying typed Name, Type, Value, Placeholder, Disabled, Required, Invalid, and aria-describedby wiring.", "Compose headless.Input inside headless.Field to receive ID, DescribedBy, Invalid, and Required from FieldControl, or render it standalone with AriaLabel where a visible label cannot appear. Pass standard HTML attributes such as autocomplete or minlength via Extra, and numeric/date bounds (min, max, step) via Owned.", "Name is required so every input submits a value. Type defaults to \"text\". Owned accepts only min, max, and step and takes precedence over Extra.", "headlessInputExample"),
	"Textarea": hg("Renders a semantic multiline <textarea> with HTML-escaped body text, optional data-cui-autogrow resizing, and live client-side JSON validation via data-hui-json.", "Compose headless.Textarea inside headless.Field to inherit ID, DescribedBy, Invalid, and Required from FieldControl. Enable Autogrow to delegate vertical resizing to the core textarea runtime module, and set JSON to a localized validation sentence to enable live JSON.parse checks via headless-controls.", "Name is required so the control submits a value. Value is escaped as the element body (with a leading newline preserved via html.TextAreaContent), not an attribute. Empty text is left to Required; the server remains the authority on JSON validity.", "headlessTextareaExample").demo(func() render.HTML {
		return headless.Field(headless.FieldProps{
			Label: "Incident notes",
			For:   "headless-demo-notes",
			Hint:  "Expands automatically as you type.",
		}, nil, func(c headless.FieldControl) render.HTML {
			return headless.Textarea(headless.TextareaProps{
				ID:          c.ID,
				Name:        "notes",
				Value:       "Restarted after the 4am alert.",
				Rows:        2,
				Autogrow:    true,
				DescribedBy: c.DescribedBy,
			}, nil)
		})
	}),
	"Password":          hg("Renders a password input and show/hide reveal button inside an affix shell, with spellcheck and autocapitalize disabled and clipboard protection.", "Compose headless.Password inside headless.Field so FieldControl wires ID, DescribedBy, Invalid, and Required. The headless behavior module handles clicks on data-hui-reveal, toggling the input between password and text while keeping focus and the caret at the end of the value.", "The reveal button is an action button without aria-pressed: clicking swaps both its visible label (Show / Hide) and accessible name (Show password / Hide password) via data-hui-reveal-hide and data-hui-reveal-hide-label. Setting Disabled disables both the input and the reveal button, and headless-copy refuses to copy inputs carrying data-hui-password even while revealed.", "headlessPasswordExample"),
	"OneTimeCode":       hg("Renders separate, tabbable, pasteable per-digit inputs backed by a canonical single text input carrying name, pattern, minlength, maxlength, and autocomplete=\"one-time-code\".", "Compose headless.OneTimeCode inside headless.Field so FieldControl wires ID, DescribedBy, Invalid, and Required. With JavaScript enabled, headless-otp wires auto-advance, full-code paste into any cell, SMS autofill on cell 0, Backspace-to-previous, arrow navigation, and aria-invalid mirroring into the single canonical input; without JavaScript, the canonical input submits directly.", "Name is required and only the canonical input carries it, so the form submits one combined value (preserving leading zeros). Set GroupSize (e.g. 3 for 123 – 456 or 4 for 1234 – 5678) to render aria-hidden visual separators between digit groups.", "headlessOneTimeCodeExample"),
	"NumberInput":       hg("Renders a labelled <input type=\"number\"> flanked by accessible − and + stepper buttons bound by headless-controls via native stepUp()/stepDown().", "Pass Min and Max pointers (nil for unbounded) and a positive Step (default 1). Clicking − or + invokes native stepUp()/stepDown() on the sibling input inside the same row, keeping values clamped to Min/Max, aligned to Step, and dispatching real input and change events.", "Name and Label are required (the button aria-labels derive from Label through Strings). Min above Max or a non-positive Step panics at render. Disabled disables the input and both stepper buttons together, and the control stays a plain named number input without JavaScript.", "headlessNumberInputExample"),
	"InputGroup":        hg("Groups an input or select alongside decorative prefix/suffix addons or adjacent controls inside a single container, with an optional role=\"group\" label.", "Place headless.InputGroup inside headless.Field's control builder so the inner input keeps its FieldControl ID, DescribedBy, Invalid, and Required attributes. Mark purely visual addons (currency symbols, domain suffixes) with aria-hidden=\"true\" and state the unit in the Field label or hint.", "When Label is set, InputGroup emits role=\"group\" and aria-label; leave Label empty when an enclosing headless.Field already names the single control. Only the inner input submits its value — addons are never posted.", "headlessInputGroupExample"),
	"Counter":           hg("Renders a signal-backed numeric stepper (+/− buttons wired with data-cui-signal-inc) or a Display-only animated arrival figure.", "Pass Signal (required) and an optional Value, Step (default 1), and Label. Leave Seeded false to emit data-hui-counter-value so headless-controls seeds the signal on arrival, or set Seeded: true when your page seeds a store.Slice[int] directly. Set Display: true alongside AnimateFrom to render an arrival figure with no step buttons or group role.", "Stepping uses the core kernel's data-cui-signal-inc contract so buttons work immediately without waiting for extra scripts. Set Name to emit a bound <input type=\"number\"> when the counter should submit inside a form; Display cannot be combined with Name.", "headlessCounterExample"),
	"Choice":            hg("Renders a semantic <label> wrapping a native checkbox or radio <input>, label text, and an optional inline hint with data-hui-choice.", "Type must be \"checkbox\" or \"radio\", and Name and Label are required (radios also require Value so sibling options submit distinct keys). Wrapping the input inside the label makes the entire row clickable without a fragile for/id pair, and data-hui-choice lets formerrors.js place server validation messages directly after a bare choice.", "An unchecked checkbox omits its key from form data unless preceded by a hidden false input. For grouped sets under a shared legend, compose Choice leaves inside headless.Group.", "headlessChoiceExample"),
	"Group":             hg("Renders a semantic <fieldset> with a required <legend> around Choice leaves, separating the visual data-required cue from leaf-level required constraints.", "Pass Legend (required) and child Choice nodes. When Required is true, Group marks the legend with data-required while the caller sets required on the leaf inputs so assistive technology and browser validation agree.", "Attach shared help or error messages at the end of the fieldset and point the fieldset's Extra[\"aria-describedby\"] at the message ID rather than repeating the same error text on every leaf.", "headlessGroupExample"),
	"Switch":            hg("Renders a semantic <input type=\"checkbox\" role=\"switch\"> wrapped in its <label> with data-hui-choice for native form submission and on/off announcements.", "Name and Label are required; Value defaults to \"on\" when omitted. Wrapping the checkbox inside the label expands the click target across the track and text, and role=\"switch\" tells assistive technology to announce on/off rather than checked/unchecked.", "Like a checkbox, an off switch omits its key from form data unless preceded by a hidden false input. Because the root carries data-hui-choice, formerrors.js can attach live server validation messages directly after a bare switch.", "headlessSwitchExample"),
	"Select":            hg("Renders a native <select> dropdown with optional disabled Placeholder option, Selected preservation (even for unlisted values), and FieldControl ARIA wiring.", "Compose headless.Select inside headless.Field to inherit ID, DescribedBy, Required, and Invalid. When Placeholder is non-empty, Select prepends a disabled <option value=\"\"> so native required validation refuses empty submission until a real option is picked.", "Name is required so the control submits a value. If Selected holds a value not present in Options, Select emits an option for it rather than silently dropping the server's value.", "headlessSelectExample").demo(headlessSelectExample),
	"MultiSelect":       hg("Renders a native checkbox group inside a Disclosure paired with a live chips strip rebuilt by headless-multiselect.", "Name, Label, and at least one Option are required. Because every choice is a real checkbox sharing Name, form submission works with zero JavaScript; when headless-multiselect loads, it mirrors checked options into removable chips above the disclosure and manages Escape and outside-click dismissal.", "Style module-generated chips through [data-hui-multiselect-chip] and [data-hui-multiselect-remove], and read attr(data-hui-multiselect-placeholder) on :empty::before so the placeholder stays localized via Strings.", "headlessMultiSelectExample"),
	"TagInput":          hg("Renders a free-form tag field where each committed tag is a real list item holding its remove button and hidden form input, enhanced by headless-collections.", "Name and Label are required. Users commit tags with Enter, comma, blur, or the Add button; duplicates are ignored, MaxLength truncates both server-rendered and typed tags in Unicode runes, and Backspace on an empty input removes the last chip.", "Style chips via [data-hui-tag-input-remove] so both server-rendered and client-added chips match. Setting Disabled disables the draft field, add button, and chip remove buttons together and prevents click removal.", "headlessTagInputExample"),
	"Slider":            hg("Renders a labelled native <input type=\"range\"> with optional live <output> (synchronized with aria-valuetext by headless-controls) and Min/Max edge labels.", "Name and Label are required; Min and Max default to 0 and 100, Step to 1, and Value clamps into Min..Max. Enable ShowValue to emit data-hui-slider-output so headless-controls keeps the readout and aria-valuetext live on input.", "Without JavaScript the control stays a native range input with full keyboard navigation (Arrow keys, PageUp/PageDown, Home/End). Min >= Max or Step <= 0 panics at render.", "headlessSliderExample"),
	"RangeSlider":       hg("Renders a dual-thumb range pair (Name-min and Name-max) inside a labelled group with cross-clamping and localized live \"low to high\" output via headless-controls.", "Name and Label are required; ValueLow and ValueHigh default to Min and Max when nil and clamp/order automatically. Both thumbs are native range inputs so keyboard users can Tab cleanly between them even when values sit close together.", "Give the overlay inputs pointer-events: none and enable pointer-events: auto on the ::-webkit-slider-thumb and ::-moz-range-thumb pseudo-elements so either thumb can be dragged independently.", "headlessRangeSliderExample"),
	"Rating":            hg("Renders a discrete 1..Max rating scale as a semantic radio group (role=\"radiogroup\") that submits cleanly with zero JavaScript.", "Name and Label are required; Max defaults to 5 and Value 0 leaves no radio checked. Each radio receives a localized \"n out of max\" aria-label while the visual glyph stays aria-hidden.", "Rating loads no behavior module: style filled stars and hover previews purely in CSS with :has(input:checked) and sibling combinators.", "headlessRatingExample"),
	"Color":             hg("Renders an unnamed native color swatch beside a named hex text input inside a synchronized affix shell enhanced by the headless behavior module.", "Compose headless.Color inside headless.Field so FieldControl wires ID, DescribedBy, Required, and Invalid onto the text input. The text input owns Name and is the submitted source of truth: valid #rgb and #rrggbb values sync both directions while non-hex text (such as CSS tokens) stays intact and marks data-invalid on the shell.", "The swatch carries tabindex=\"-1\" so Tab lands once on the text input; Disabled disables both inputs together.", "headlessColorExample"),
	"DatePicker":        hg("Renders a server-driven calendar grid beside synced native date input(s) for single dates or ranges, with refused days, per-day notes, and island month swaps via headless-datepicker.", "ID, Label, Island (Endpoint + Signal), and either Name or Range are required. Build both the page's DatePicker and the month endpoint's DatePickerMonth from one shared DatePickerProps builder so day availability and bounds always match.", "Month changes are island GETs (never history entries) backed by real Path links so navigation works without JavaScript. Refused days carry aria-disabled=\"true\" and stay reachable by arrow keys so screen readers announce why a date cannot be picked.", "headlessDatePickerExample"),
	"DatePickerMonth":   hg("Renders just the swappable month grid fragment returned by a DatePicker's Island endpoint when moving between months.", "Call headless.DatePickerMonth with the same DatePickerProps and headless.Classes as the initial DatePicker, substituting the requested Month from the query string.", "DatePickerMonth shares DatePickerProps directly (no separate Props struct). Always pass the page's constant Path rather than r.URL.Path so no-script month anchors continue targeting the page.", "headlessDatePickerMonthExample"),
	"Form":              hg("Renders a semantic <form> with an optional Errors summary slot (auto-focused on arrival), structured body/actions slots, LeaveGuard confirmation, and typed Island or Request RPC wiring.", "Action is required and checked against the URL anchor policy; Method defaults to \"post\". Pass a ValidationSummary in Errors to mark data-hui-form-errors so the runtime moves focus to the summary after a failed submit, and set LeaveGuard to warn before leaving dirty fields.", "Island and Request are mutually exclusive (both declare how the form submits over RPC). Pass Multipart: true for file uploads and NoValidate: true when delegating validation exclusively to the server.", "headlessFormExample"),
	"Fieldset":          hg("Groups related fields under a <legend> inside a <fieldset> (or a plain <div> when Legend is empty) with automatic aria-describedby wiring for group description and error text.", "Pass Legend to emit a semantic <fieldset> and <legend>; Description and Error derive <id>-desc and <id>-error and wire into the root's aria-describedby without replacing individual field errors.", "Setting Description or Error requires either ID or Legend so the group's description IDs are deterministic.", "headlessFieldsetExample"),
	"ValidationSummary": hg("Renders a focusable role=\"alert\" (tabindex=\"-1\") summary at the top of a failed form whose links jump focus directly to each invalid input by ID.", "ID is required (its heading derives <ID>-title and wires aria-labelledby); when Errors is empty, ValidationSummary renders nothing. Each FieldError with a non-empty For emits an anchor href=\"#<For>\" sanitized by the anchor policy.", "Pair with headless.Form's Errors prop so failed form submissions move focus straight to the summary for keyboard and screen-reader users.", "headlessValidationSummaryExample"),
	"ConditionalField":  hg("Conditionally shows and enables a dependent form region when another control in the same form matches Value or any entry in Values, driven by headless-when.", "When (the watched field's name) and exactly one of Value or Values are required. Regions render visible in SSR so no-script browsers stay usable; once headless-when loads, non-matching regions gain hidden and disable descendant controls with data-hui-when-off so hidden fields are omitted from submission and required checks.", "Always validate dependent fields on the server based on the controlling field's value rather than trusting client-side visibility alone.", "headlessConditionalFieldExample"),
	"OptimisticAction":  hg("One-shot optimistic button that paints SuccessLabel on click, sets aria-busy=\"true\" without dropping focus, commits on 2xx, or rolls back and announces FailedText on failure.", "Both IdleLabel and SuccessLabel ship in SSR (with data-hui-action-done hidden initially) so the optimistic flip needs zero round-trip. Map PartVisuallyHidden to your screen-reader-only class so data-hui-action-status announces failures without shifting button layout.", "Endpoint must be a same-origin path starting with \"/\". IdleLabel and SuccessLabel must differ so colour is never the sole state signal. Method defaults to POST (accepting PUT, PATCH, or DELETE), and the headless-controls behavior binds automatically via data-hui-action.", "headlessOptimisticActionExample"),
	"ToggleAction":      hg("Server-backed optimistic toggle button that mirrors state onto aria-pressed, supports reversible untoggling via UntoggleEndpoint or AllowUntoggle, and coordinates client-side mutex groups.", "IdleLabel stays the accessible name in both states (unless aria-label is overridden) while aria-pressed conveys on/off state. Map PartVisuallyHidden to your screen-reader-only class so failed toggle announcements stay off-screen, and read var(--cui-action-min-w, auto) on min-inline-size to keep widths stable during flips.", "Keep IdleLabel's core word in CommittedLabel so voice-control labels still match the accessible name (WCAG 2.5.3). Setting Group turns siblings sharing that key into a mutex where committing one member revokes its committed sibling with no second request and restores it if the server refuses.", "headlessToggleActionExample"),
	"Selection": hg("Tracks checked items in a form or list, drives an action bar, syncs an optional client signal, and dispatches bubbling selection:change events.", "Supply your own headless.Classes map to style the wrapper and action bar, or set Floating and CustomBar to render your own Bar while keeping the counter, SelectAll, signal sync, and Clear behavior.", "Pair with headless.SelectionItem for clickable custom visuals (avatars, cards, tiles), or regular checkboxes carrying form=\"invite-form\". Every change updates Signal and dispatches a bubbling selection:change CustomEvent with detail { count, values }.", "headlessSelectionExample").demo(func() render.HTML {
		items := headlesspreview.Stack(
			headless.Choice(headless.ChoiceProps{Type: "checkbox", Name: "ids", Value: "1", Label: "Order #1042", Extra: html.Attrs{"form": "headless-bulk"}}, nil),
			headless.Choice(headless.ChoiceProps{Type: "checkbox", Name: "ids", Value: "2", Label: "Order #1043", Extra: html.Attrs{"form": "headless-bulk"}}, nil),
		)
		bar := render.Tag("form", html.Attrs{"id": "headless-bulk", "action": "/headless/selection", "method": "GET"},
			render.Tag("button", html.Attrs{"type": "submit"}, render.Text("Archive selected")),
		)
		return headless.Selection(headless.SelectionProps{
			ID:   "headless-demo-selection",
			Form: "headless-bulk",
			Body: items,
			Bar:  bar,
		}, nil)
	}),
	"SelectionItem":  hg("Turns any custom visual (avatar, card, tile) into an accessible selectable checkbox inside a headless.Selection scope.", "Renders a <label> wrapping a real <input type=\"checkbox\"> and your Content, so clicking the visual or toggling via keyboard works natively and updates the enclosing Selection count, signal, and form payload.", "Hide the PartControl class visually (keep it accessible to screen readers and keyboard focus) and style checked and focus-visible rings on PartRoot with :has(input:checked) and :has(input:focus-visible).", "headlessSelectionItemExample"),
	"Toolbar":        hg("Renders a horizontal strip container for ToolbarGroup, ToolbarSpacer, and ToolbarSearch, with optional responsive overflow via headless-toolbar.", "Compose headless.Toolbar with ToolbarGroup, ToolbarSpacer, and ToolbarSearch in one shared headless.Classes map. Set Overflow: true to emit a hidden disclosure populated by headless-toolbar on narrow widths (keeping children marked with headless.ToolbarPinHooks() on the bar), and pass role=\"group\" and aria-label through ExtraAttrs when you want a labelled group in normal Tab order.", "By design, headless.Toolbar claims no role by itself so it never promises roving arrow-key navigation it does not implement. Without script, Overflow keeps the disclosure hidden so all children wrap and remain usable.", "headlessToolbarExample"),
	"ToolbarGroup":   hg("Clusters related toolbar controls under an optional visible label span.", "Pass a non-empty label to emit a PartToolbarLabel span before the group's children, or an empty string to omit the label span while keeping the PartToolbarGroup wrapper.", "ToolbarGroup takes (Classes, label, children...) directly without a Props struct. When styling separators between sibling groups in CSS, use :not(:last-child)::after so separators never enter the Tab order.", "headlessToolbarGroupExample"),
	"ToolbarSpacer":  hg("Renders an empty flex spacer element that pushes trailing toolbar controls to the far end of the row.", "Place headless.ToolbarSpacer between leading and trailing toolbar items and give PartToolbarSpacer flex: 1 in your stylesheet.", "ToolbarSpacer takes only headless.Classes and renders an empty div with no ARIA attributes.", "headlessToolbarSpacerExample"),
	"ToolbarSearch":  hg("Wraps a search control in a GET form wired to an in-page Island so toolbar filtering updates results without a full route change.", "ToolbarSearch requires an Island (Endpoint and Signal) and emits method=\"get\" alongside data-cui-rpc, data-cui-rpc-method=\"GET\", and data-cui-rpc-signal.", "ToolbarSearch panics at render when Island.Endpoint or Island.Signal is empty so in-page filtering cannot accidentally fall back to a full page navigation.", "headlessToolbarSearchExample"),
	"Repeater":       hg("Renders a dynamic group of repeated field rows with named Add and Remove submit controls, floor/ceiling disable rules, and optional Island swaps.", "Name is required and drives default submit names (<Name>_add=1 and <Name>_remove=<0-based index>) so adding and removing rows works with plain server forms. Set Action and Island together to upgrade Add and Remove to in-place POST swaps (?op=add and ?op=remove&index=<i>) while headless-collections restores focus to the new row or Add button.", "At MinItems every Remove button renders disabled rather than disappearing; at MaxItems (> 0) the Add button renders disabled. A hidden PartDefaultAction submit button precedes the rows so pressing Enter in a row submits the enclosing form instead of triggering Remove on row 0. Pass AddContent/RemoveContent to put icons or custom markup inside the built-in buttons, or set HideAdd/HideRemove with Header and standalone headless.RepeaterAdd / headless.RepeaterRemove controls to place Add and Remove anywhere inside the repeater while keeping full focus-restore and island behavior.", "headlessRepeaterExample", "headlessRepeaterCustomPlacementExample"),
	"RepeaterAdd":    hg("Renders a standalone Add submit button wired to headless-collections for custom placement inside a Repeater with HideAdd: true.", "Pass the enclosing Repeater's Name (defaulting the submit name to <Name>_add=1) and arbitrary child markup (text, icons, or both). Pass Action and Island matching the Repeater when using in-place island swaps.", "Place RepeaterAdd in RepeaterProps.Header or anywhere inside the Repeater root so headless-collections finds it for focus restoration after adding or removing rows.", "headlessRepeaterCustomPlacementExample"),
	"RepeaterRemove": hg("Renders a standalone per-row Remove submit button wired to headless-collections for custom placement inside a Repeater row with HideRemove: true.", "Pass the enclosing Repeater's Name and the 0-based row Index (submitting <Name>_remove=<Index>) plus arbitrary button content such as an icon. AriaLabel defaults to the localized 1-based row label so icon-only buttons stay accessible.", "Set Disabled when the row count is at MinItems, and pass Action and Island matching the Repeater when using in-place island swaps.", "headlessRepeaterCustomPlacementExample"),
	"FileUpload":     hg("Renders a drag-and-drop file picker built around a real <input type=\"file\"> and a <label> drop zone, paired with composable queue, preview, item-template, and XHR/direct/presigned/chunked transfer hooks.", "Name, ID, and Label are required. The root carries headless.DropHooks so headless and headless-upload handle dragover/drop, validation (MaxMB, Accept, MaxFiles, MaxTotalMB), multi-file queues (QueueDrop), custom <template data-hui-drop-item-template> rendering, CSP-safe FileReader data-URL previews with img.decode() state (DropPreviewHooks), and hui:upload-change events. Opt into demand-loaded XHR progress, cancel/abort, pause/resume, and retry with TransferDrop.", "Visually clip PartDropInput (never display: none) so keyboard users Tab directly to the file input and press Space or Enter to open the OS picker, and draw the focus ring on PartDropZone via :has(input:focus-visible). Any custom upload surface can compose headless.DropHooks, QueueDrop, TransferDrop, DropPreviewHooks, DropItemTemplateHooks, and FileTrigger directly to separate behavior from UI.", "headlessFileUploadExample", "headlessFileUploadCustomSurfaceExample"),
	"FileTrigger":    hg("Renders a standalone native <label for=\"...\"> file trigger that opens an <input type=\"file\"> with zero JavaScript and satisfies iOS Safari user-gesture rules.", "Pass For (the target file input's id) and either Label or arbitrary child markup (such as an icon and text). headless-upload mirrors the target input's disabled state onto aria-disabled.", "Pair FileTrigger with any hidden/clipped <input type=\"file\"> and composable DropHooks / DropPreviewHooks / TransferDrop containers to place triggers anywhere relative to previews or file lists.", "headlessFileTriggerExample"),
	"StepWizard":     hg("Renders a multi-step server-driven form with a step rail, hidden default-next submit, Back/Continue buttons, HiddenFields carry-over, and optional Island swaps.", "Steps (at least one with Heading), Action, and an in-range 0-based Current index are required; Method defaults to \"POST\". Back and Continue/Submit submit wizard_action=back or next, while a hidden PartDefaultAction submit button ensures pressing Enter inside a field advances instead of going back. When Errors is set (requiring ID), data-hui-form-errors focuses the summary on failure; headless-wizard focuses the new step heading on Island transitions.", "Pass prior steps' values in HiddenFields so going Back or failing validation never loses earlier answers. Style the rail states through [data-state=\"done\"], [data-state=\"current\"], and [data-state=\"todo\"].", "headlessStepWizardExample"),
	"Steps":          hg("Renders a semantic ordered progress list (<ol>) marking at most one step aria-current=\"step\" and turning linked steps into anchors.", "Pass Steps (at least one, each with Label) and either a 1-based Current index (0 for none started) or explicit per-step State values (\"done\", \"current\", \"todo\"). Steps emits data-state on each <li>, renders a checkmark or localized step number in PartMarker (aria-hidden), and turns any step carrying Href into an <a>.", "Wrap headless.Steps in a labelled <nav aria-label=\"...\"> when presenting a navigation landmark (as ui.ProgressSteps does). Marking more than one step current or passing an unsafe Href panics at render.", "headlessStepsExample"),
	"Container":      hg("Renders a width-capped page measure element whose Size modifier maps onto your stylesheet's named width steps.", "Set Size (\"sm\", \"md\", \"lg\", \"full\", or empty for default reading measure) and an optional semantic Tag (defaults to \"div\"). Variant keys like \"root--size-sm\" in headless.Classes append your stylesheet's modifier class onto PartRoot.", "Always preserve inline gutters even on \"full\" so text never touches the viewport edge on narrow phones.", "headlessContainerExample"),
	"Stack":          hg("Renders a vertical flow container whose Gap, Align, and Justify modifiers map onto named scale classes.", "Pass named scale steps (not raw pixel lengths) for Gap, Align, and Justify alongside an optional semantic Tag (defaults to \"div\"). Headless layout primitives keep spacing tokens in your stylesheet via variant keys like \"root--gap-lg\".", "A single-child Stack still emits the wrapper element so dynamically added siblings inherit the same gap without shifting layout.", "headlessStackExample"),
	"Cluster":        hg("Renders a wrapping horizontal flow container for tags, metadata, or inline actions with named Gap, Align, and Justify modifiers.", "Cluster wraps by default so rows never overflow a narrow phone. Use Justify: \"between\" or insert headless.Spacer to push trailing metadata to the end, and reserve NoWrap: true (variant \"root--wrap-none\") for rows guaranteed to fit.", "Cluster carries no ARIA role of its own; for toolbars with named groups or responsive overflow, use headless.Toolbar.", "headlessClusterExample"),
	"Grid":           hg("Renders an auto-fitting responsive grid container driven by named Min column-floor and Gap modifiers.", "Pass named scale keys for Min (e.g. \"sm\", \"md\", \"lg\") and Gap so your stylesheet's grid-template-columns repeat(auto-fit, minmax(min(var(--min), 100%), 1fr)) rules adapt without hand-written media queries.", "Capping each track with min(track, 100%) in CSS guarantees single-column stacking without horizontal overflow on narrow phones.", "headlessGridExample"),
	"Resizable": hg("Renders a horizontally or vertically resizable container (single-pane or two-pane split view) with a pointer/touch/keyboard role=\"separator\" handle, custom handle content, and optional width presets.", "headless-resizable writes --hui-resizable-size on PartResizablePane when the handle is dragged (mouse or touch with touch-action: none), stepped with Arrow keys (ArrowLeft/ArrowRight or ArrowUp/ArrowDown for Axis: \"vertical\"), double-clicked, or snapped via preset buttons. Passing Secondary turns the stage into a split view trading space between PartResizablePane and PartResizableSecondary.", "SSR renders with no inline style so panes start at full width (single) or 50/50 (split) until interacted with (or until Initial applies on arrival). Pass HandleContent to render custom grip icons or markup inside PartResizableHandle; Preset Width == 0 resets to default size.", "headlessResizableExample").styled(func() render.HTML {
		return headless.Resizable(headless.ResizableProps{
			ID:            "headless-demo-resizable",
			Min:           220,
			ShowSize:      true,
			HandleContent: html.Span(html.TextConfig{Class: headlesspreview.Style.ResGrip()}),
			Presets: []headless.ResizablePreset{
				{Label: "Phone (320px)", Width: 320},
				{Label: "Tablet (480px)", Width: 480},
				{Label: "Full", Width: 0},
			},
		}, headlesspreview.ResizableClasses(),
			html.Paragraph(html.TextConfig{}, render.Text("Drag the right handle, use Arrow keys on the separator, or click a width preset above to resize this pane live.")),
		)
	}),
	"Fullscreen": hg("Promotes a single live DOM subtree from its inline slot into a native full-viewport top-layer <dialog> on open and moves it back inline on close or Escape.", "Because headless-fullscreen moves the live PartFullscreenContent node into PartFullscreenBody instead of duplicating markup, IDs never collide and interactive state (open panes, form input values, scroll offset) survives entering and exiting fullscreen seamlessly on both desktop and iOS Safari.", "Set TriggerOnly: true to hide the inline slot and launch heavy shells directly in the fullscreen overlay. When nested overlays (such as PaneHost's mobile drawer or a Popover) are open inside the dialog, Escape closes the inner overlay first.", "headlessFullscreenExample").styled(func() render.HTML {
		return headless.Fullscreen(headless.FullscreenProps{
			ID:    "headless-demo-fullscreen",
			Title: "Live headless fullscreen",
		}, headlesspreview.FullscreenClasses(),
			html.Paragraph(html.TextConfig{}, render.Text("Open fullscreen to promote this exact live DOM node into a top-layer 100dvw × 100dvh dialog, then exit to return it inline.")),
		)
	}),
	"Overlay": hg("Renders an inline top-layer <dialog> overlay (centered modal, start/end side drawer, or drag-dismissible bottom sheet) backed by GoFastr's shared runtime overlay primitive.", "headless-overlay opens the native <dialog> via showModal(), locks viewport scroll via NS.doc.lockScroll, delegates Tab focus containment and focus handoff to the shared __gofastr._overlay primitive (also used by widgetfocus, intercept, PaneHost, and Disclosure), supports Escape, backdrop-click, close-button, and optional bottom-sheet DragDismiss gestures, and restores focus to the opening trigger on close.", "Choose Placement (OverlayCenter, OverlayEnd, OverlayStart, or OverlayBottom). Omit TriggerLabel to open only from external [data-hui-overlay-open=\"<id>\"] triggers or __gofastr.openOverlay(id); set DragDismiss: true on bottom sheets to wire into the shared dragdismiss gesture module.", "headlessOverlayExample").styled(func() render.HTML {
		span := func(s string) render.HTML { return html.Span(html.TextConfig{}, render.Text(s)) }
		return headlesspreview.Row(
			headless.Overlay(headless.OverlayProps{
				ID:             "headless-demo-drawer",
				Placement:      headless.OverlayEnd,
				Title:          "Release details",
				TriggerLabel:   "Open drawer",
				TriggerContent: span("Open drawer"),
				CloseContent:   span("Close"),
			}, headlesspreview.OverlayClasses(headless.OverlayEnd),
				html.Paragraph(html.TextConfig{}, render.Text("Trailing-edge drawer styled purely through headless.Classes. Press Tab to test focus containment, or tap the backdrop / Escape / Close to dismiss.")),
			),
			headless.Overlay(headless.OverlayProps{
				ID:             "headless-demo-sheet",
				Placement:      headless.OverlayBottom,
				Title:          "Quick actions",
				TriggerLabel:   "Open bottom sheet",
				TriggerContent: span("Open bottom sheet"),
				CloseContent:   span("Close"),
				DragDismiss:    true,
				HandleContent:  html.Span(html.TextConfig{Class: headlesspreview.Style.OvHandlePill()}),
			}, headlesspreview.OverlayClasses(headless.OverlayBottom),
				html.Paragraph(html.TextConfig{}, render.Text("Grab the top handle bar and swipe down to dismiss via GoFastr's shared dragdismiss module, or tap Close / backdrop.")),
			),
			headless.Overlay(headless.OverlayProps{
				ID:             "headless-demo-modal",
				Placement:      headless.OverlayCenter,
				Title:          "Confirm deploy",
				TriggerLabel:   "Open modal",
				TriggerContent: span("Open modal"),
				CloseContent:   span("Close"),
			}, headlesspreview.OverlayClasses(headless.OverlayCenter),
				html.Paragraph(html.TextConfig{}, render.Text("Centered top-layer modal dialog using headless.Overlay with OverlayCenter placement.")),
			),
		)
	}),
	"Section":    hg("Renders a titled <section> landmark linked by aria-labelledby to its heading, with optional aria-hidden Eyebrow, Description, and Actions.", "When Title is set, Section renders a heading (default <h2>, configurable via Level), derives or uses <ID>-title, and points <section aria-labelledby> at it. When Title is empty and Label is set, it emits <section aria-label>; with neither, it falls back to a plain <div>.", "Pass Ctx when omitting ID so derived heading IDs pass through the render-scoped ID generator and never collide across repeated sections.", "headlessSectionExample"),
	"Divider":    hg("Renders a semantic <hr>, a labelled role=\"separator\" break with flanking lines, a vertical separator, or an aria-hidden decorative rule.", "Leave Label empty for a native <hr>; set Label to emit a role=\"separator\" container with PartDividerLine spans flanking PartText; set Vertical: true for inline clusters (adds aria-orientation=\"vertical\" and \"root--orient-vertical\"); or set Decorative: true for a purely visual aria-hidden flourish.", "A labelled divider is never decorative; in forced-colors mode draw lines with border or CanvasText so separators stay visible.", "headlessDividerExample"),
	"Spacer":     hg("Renders an aria-hidden flexible <span> spacer carrying data-hui-grow (1..4) and optional min/max, dotted leader, or hairline rule modifiers.", "Place headless.Spacer inside a flex row such as Cluster to take remaining slack. Grow must be 1 through 4 (panics otherwise), and Leader and Rule are mutually exclusive (adding \"root--leader\" or \"root--rule\" variant classes).", "Spacer always sets aria-hidden=\"true\" so screen readers skip layout slack entirely.", "headlessSpacerExample"),
	"Card":       hg("Renders a structured surface with header, body, and footer slots supporting either whole-card Href or stretched TitleHref with independent controls.", "Set Href when the entire card is one link with no nested interactive controls, or set TitleHref (with Article: true) to link only the heading while stretching it visually in CSS so Action and Footer links remain independently focusable.", "Combining Href with Action, TitleHref, or Article panics at render so nested interactive elements are structurally impossible. PartCardHeader is fillable through Parts.", "headlessCardExample"),
	"PageHeader": hg("Renders a plain <header> with a required Title heading, optional aria-hidden Eyebrow, Badge outside the heading's accessible name, Subtitle, and Actions.", "Level defaults to 1 for page-top headers; pass Level: 2 or 3 for nested panes so the document keeps one <h1>. Badge renders beside the heading in PartPageTitleRow so assistive technology reads only the title text as the heading name.", "Title is required and panics when empty. Eyebrow is aria-hidden=\"true\" so breadcrumb/section kickers are not read redundantly before the heading.", "headlessPageHeaderExample"),
	"PaneHost": hg("Renders a multi-pane master/detail workspace with Primary, optional Secondary/Tertiary region panes, SSR open state, and optional URL deep linking.", "Primary is required; Secondary and Tertiary render as named role=\"region\" panes marked hidden until opened via data-hui-pane-open or interactive.*PaneOnClick controls. Set DeepLinkParam to persist open pane state in a query parameter.", "PaneHost pairs with the headless-panehost runtime module so mobile viewports promote open side panes into focus-trapped overlay drawers that return focus to the opening trigger on Escape or close.", "headlessPaneHostExample").styled(func() render.HTML {
		primary := headlesspreview.Stack(
			html.Strong(html.TextConfig{}, render.Text("Primary pane")),
			headlesspreview.Row(
				interactive.OpenPaneOnClick(render.Tag("button", map[string]string{"type": "button"}, render.Text("Open inspector")), "secondary"),
				interactive.OpenPaneOnClick(render.Tag("button", map[string]string{"type": "button"}, render.Text("Open activity")), "tertiary"),
			),
		)
		secondary := headlesspreview.Stack(
			html.Strong(html.TextConfig{}, render.Text("Inspector")),
			headlesspreview.Row(
				interactive.SwapPaneOnClick(render.Tag("button", map[string]string{"type": "button"}, render.Text("Swap to activity")), "tertiary"),
				interactive.ClosePaneOnClick(render.Tag("button", map[string]string{"type": "button"}, render.Text("Close")), "secondary"),
			),
		)
		tertiary := headlesspreview.Stack(
			html.Strong(html.TextConfig{}, render.Text("Activity")),
			interactive.ClosePaneOnClick(render.Tag("button", map[string]string{"type": "button"}, render.Text("Close")), ""),
		)
		return headless.PaneHost(headless.PaneHostProps{
			ID:             "headless-demo-panehost",
			Primary:        primary,
			Secondary:      secondary,
			Tertiary:       tertiary,
			SecondaryLabel: "Inspector",
			TertiaryLabel:  "Activity",
		}, headlesspreview.PaneHostClasses())
	}),
	"Breadcrumbs": hg("Renders a semantic <nav aria-label> breadcrumb trail with an ordered list, aria-current=\"page\" on the final step, and optional CSS-drawn separators.", "Items is required and must be non-empty. Mark the active step Current: true (or leave the final item's Href empty) so it renders as text with aria-current=\"page\". Set SeparatorsInCSS: true to omit PartBreadcrumbSeparator elements when your stylesheet draws separators via ::before.", "Any non-current item whose Href fails the anchor URL policy degrades safely to plain text rather than emitting an unsafe link.", "headlessBreadcrumbsExample"),
	"Tabs":        hg("Renders a WAI-ARIA tablist and tabpanel group wired to a client signal, with roving arrow-key navigation, fragment fallback, and optional VacateHidden JSON stashing.", "Name (the signal name) and at least one Tab (up to 24) are required. headless-tabs handles ArrowLeft/ArrowRight/Home/End roving focus and syncs aria-selected and panel visibility; set StateAttrs: true to mirror data-state=\"active\"/\"inactive\" and VacateHidden: true to defer inactive panel DOM until first selected.", "Use headless.Tabs for local in-page switching on one URL; for peer routes that belong in browser history, render a <nav> with aria-current=\"page\" links (such as ui.TabNav).", "headlessTabsExample"),
	"Tree": hg("Renders a WAI-ARIA role=\"tree\" hierarchy with roving tabindex, ArrowLeft/ArrowRight expand/collapse, type-ahead search, and optional lazy branches.", "ID, Label, and at least one TreeNode (unique fragment-safe ID + Label) are required. Static branches expand and collapse in place via headless-tree; set LazyPath with LazySignalPrefix to fetch children on first expand.", "Leaf nodes with safe Href URLs render plain links that work without JavaScript; Selected emits aria-selected=\"true\".", "headlessTreeExample").demo(func() render.HTML {
		return headless.Tree(headless.TreeProps{
			ID:    "headless-demo-tree",
			Label: "Example file tree",
			Nodes: []headless.TreeNode{
				{
					ID:       "ht-src",
					Label:    "src",
					Expanded: true,
					Children: []headless.TreeNode{
						{ID: "ht-main", Label: "main.go", Href: "#usage", Selected: true},
						{ID: "ht-routes", Label: "routes.go", Href: "#anatomy"},
					},
				},
				{
					ID:    "ht-docs",
					Label: "docs",
					Children: []headless.TreeNode{
						{ID: "ht-readme", Label: "readme.md", Href: "#reference"},
					},
				},
			},
		}, nil)
	}),
	"Rail": hg("Renders an in-page landmark navigation rail with optional Eyebrow and Count chips and scroll-spy active tracking via headless-rail.", "Label and at least one RailItem (Anchor without '#', plus Text) are required. Set ObserveSelector (and optional TargetSelector) to emit data-hui-rail so headless-rail tracks visible sections and mirrors aria-current=\"true\" and .is-active onto the active link.", "Omit ObserveSelector for a static anchor list with zero client script; duplicate Anchor IDs panic at render.", "headlessRailExample").demo(func() render.HTML {
		return headless.Rail(headless.RailProps{
			ID:              "headless-demo-rail",
			Label:           "On this page",
			ObserveSelector: "#docs-article",
			TargetSelector:  "h2[id]",
			Items: []headless.RailItem{
				{Anchor: "usage-title", Text: "Class map and usage", Eyebrow: "01"},
				{Anchor: "anatomy-title", Text: "Anatomy and hooks", Eyebrow: "02"},
				{Anchor: "markup-title", Text: "Rendered HTML", Eyebrow: "03", Count: "3"},
				{Anchor: "reference-title", Text: "API reference", Eyebrow: "04"},
			},
		}, nil)
	}),
	"TableOfContents": hg("Renders an in-page heading outline (<nav>) with level-based variant classes and scroll-spy tracking via headless-toc.", "Items (each with fragment ID and Label, plus Level 1..6 defaulting to 2) is required. TableOfContents applies \"toc-item--h<level>\" variants onto PartTOCItem for indentation and sets data-hui-toc-target when TargetSelector is provided so headless-toc marks the active heading aria-current=\"true\".", "Pass the headings your server rendered in document order so the outline works on first paint and without JavaScript.", "headlessTableOfContentsExample").demo(func() render.HTML {
		return headless.TableOfContents(headless.TableOfContentsProps{
			ID:             "headless-demo-toc",
			Label:          "Example table of contents",
			TargetSelector: "#docs-article",
			Items: []headless.TOCItem{
				{ID: "usage-title", Label: "Class map and usage", Level: 2},
				{ID: "anatomy-title", Label: "Anatomy and hooks", Level: 2},
				{ID: "markup-title", Label: "Rendered HTML", Level: 2},
				{ID: "heading-an-observed-contents-list", Label: "An observed contents list", Level: 3},
				{ID: "reference-title", Label: "API reference", Level: 2},
			},
		}, nil)
	}),
	"Sidebar": hg("Renders an application navigation sidebar shell with collapsible rail toggle, drawer trigger, active-link matching, and nested groups.", "NavLabel and non-empty Items are required. Variant accepts \"persistent\" (default), \"collapsible\", \"off-canvas\", or \"auto-hide\". In collapsible mode, choose either server-owned ServerCollapsed or client-persisted Collapse: \"auto\" with CollapseStorageKey (never both), and set HideDrawerTrigger: true when placing headless.SidebarDrawerTrigger in a separate top bar.", "Groups support native <details> (default) or button disclosure markup via GroupMarkup, and MatchPrefix delegates active-link highlighting on client navigations to the runtime active-link module.", "headlessSidebarExample").demo(func() render.HTML {
		return headless.Sidebar(headless.SidebarProps{
			ID:                "headless-demo-sidebar",
			Title:             "Workspace",
			NavLabel:          "Example sidebar navigation",
			Variant:           "collapsible",
			HideDrawerTrigger: true,
			Items: []headless.SidebarItem{
				{Label: "Overview", Href: "/headless/sidebar", Active: true},
				{
					Label: "Settings",
					Open:  true,
					Children: []headless.SidebarItem{
						{Label: "Team", Href: "/headless/sidebar#anatomy"},
						{Label: "API keys", Href: "/headless/sidebar#markup"},
					},
				},
			},
		}, nil)
	}),
	"SidebarRegion": hg("Renders a sidebar's navigation landmark and item tree without outer shell chrome or collapse toggles, ready to mount inside a mobile drawer widget.", "Pass the same SidebarProps (NavLabel, Items, GroupMarkup, GroupIDPrefix) you pass to headless.Sidebar so the drawer body stays identical to the inline rail.", "SidebarRegion shares headless.SidebarProps with Sidebar and carries no extra wrapper props.", "headlessSidebarRegionExample").demo(func() render.HTML {
		return headless.SidebarRegion(headless.SidebarProps{
			Title:         "Drawer nav",
			NavLabel:      "Example drawer navigation",
			GroupMarkup:   "button",
			GroupIDPrefix: "headless-demo-region",
			Items: []headless.SidebarItem{
				{Label: "Overview", Href: "/headless/sidebarregion", Active: true},
				{
					Label: "Billing",
					Children: []headless.SidebarItem{
						{Label: "Invoices", Href: "/headless/sidebarregion#anatomy"},
						{Label: "Usage", Href: "/headless/sidebarregion#usage"},
					},
				},
			},
		}, nil)
	}),
	"SidebarDrawerTrigger": hg("Renders the standalone drawer-open button (data-cui-open) for relocating a sidebar trigger into a top header bar.", "Pass the same SidebarProps carrying DrawerName and optional DrawerLabel while setting HideDrawerTrigger: true on headless.Sidebar so only one trigger opens the drawer.", "SidebarDrawerTrigger accepts headless.SidebarProps directly and returns empty HTML when DrawerName is empty.", "headlessSidebarDrawerTriggerExample").demo(func() render.HTML {
		return headless.SidebarDrawerTrigger(headless.SidebarProps{
			DrawerName:  "ui-sidebar-drawer",
			DrawerLabel: "Open docs navigation",
		}, nil)
	}),
	"BackToTop": hg("Renders a jump-to-top anchor (<a>) revealed by headless-navigation past Threshold, with keyboard focus return to Target.", "Href is required so the link works without script. Pass Target (an element ID without '#') to scroll to and focus a specific heading or landmark, Threshold in pixels, and Smooth: true (disabled automatically under prefers-reduced-motion).", "Hide PartLabel visually when styling an icon-only floating button while keeping its accessible name on aria-label.", "headlessBackToTopExample").demo(func() render.HTML {
		return headless.BackToTop(headless.BackToTopProps{
			ID:        "headless-demo-btt",
			Href:      "#docs-article",
			Target:    "docs-article",
			Label:     "Back to top",
			Threshold: 120,
			Smooth:    true,
		}, nil)
	}),
	"Menu":             hg("Renders a native <details> dropdown holding a WAI-ARIA role=\"menu\" list of links, RPC actions, clipboard commands, radio/check rows, and nested submenus.", "Provide Items (required) plus Label, TriggerHTML, or a caller-owned TriggerElement. headless-disclosure and headless-menu add ArrowUp/ArrowDown/Home/End roving focus, type-ahead, ArrowRight/ArrowLeft submenu traversal, and Escape/outside-click dismissal with focus return.", "Set LazyPanel: true to ship menu rows inside an inert <template> mounted on first open, keeping repeated row-action menus lightweight on large tables.", "headlessMenuExample"),
	"Disclosure":       hg("Renders a native <details>/<summary> disclosure supporting exclusive accordion groups (Name), Escape/outside-click light dismiss (Dismiss), focus trapping (Trap), and navigation persistence (PersistKey).", "Summary is required and non-blank. Because Disclosure builds on native <details>, toggling and browser find-in-page work with zero JavaScript; headless-disclosure mirrors aria-expanded and enables Escape, light dismiss, and PersistKey behavior.", "Both PartSummary and PartPanel are fillable via Parts. Share one Name across sibling Disclosures for a native mutually exclusive accordion.", "headlessDisclosureExample"),
	"Tooltip":          hg("Wraps a focusable trigger and links it via aria-describedby to a role=\"tooltip\" pop positioned in the top layer by headless-tooltip.", "Text, Trigger, and a fragment-safe ID are required; Placement accepts \"top\" (default), \"bottom\", \"left\", or \"right\". Tooltip injects ID into Trigger's aria-describedby so assistive technology reads the hint on focus while headless-tooltip elevates the pop as a manual popover and dismisses it on Escape.", "Always wrap an already-focusable control (button or link) and never place interactive elements or required instructions inside a tooltip.", "headlessTooltipExample"),
	"Alert":            hg("Renders a persistent inline message with optional ToneWord, Icon, Body markup, Actions, assertive/polite Live roles, autofocus after redirects, and Island-backed dismissal.", "At least one of Title, Text, or Body is required. Live defaults to LiveOff for standing messages (so they do not interrupt reading); choose LivePolite (role=\"status\") or LiveAssertive (role=\"alert\") for news, or Focus: true to announce post-redirect confirmations present on initial paint.", "Setting DismissHref requires an Island (Endpoint and Signal) so dismissal updates in place with script while staying a working link without script. Map PartToneWord to your visually-hidden class when the visual color needs a spoken prefix.", "headlessAlertExample"),
	"SystemBanner":     hg("Renders a shell-level announcement or built-in Offline banner with remembered ID dismissal (data-hui-system) and spoken tone prefixes.", "ID and Title are required; Tone accepts \"info\" (default), \"success\", \"warning\", or \"danger\". Regular banners use role=\"status\", ship hidden unless Shown: true, and remember dismissal by ID. Setting Offline: true emits role=\"alert\" and data-hui-system-offline (must ship hidden with Dismiss: false) so headless-behavior reveals it when connectivity drops.", "Mount an Offline SystemBanner once in your root layout shell. Because dismissal of regular banners persists by ID, rotate ID whenever a new maintenance window or release notice ships.", "headlessSystemBannerExample"),
	"Toast":            hg("Renders one server-painted notification row with tone word, optional TTL auto-dismiss (data-hui-toast-ttl-ms), polite/assertive live role, and Island-backed dismissal.", "At least one of Title or Body is required; Tone defaults to info (or \"success\", \"warning\", \"danger\"), Live defaults to polite (role=\"status\") or LiveAssertive (role=\"alert\"), and TTLMS: 0 stays open until dismissed.", "Place server-rendered Toast rows inside headless.ToastStack so headless-feedback manages auto-dismiss timers, hover/focus pause, and stacking limits alongside runtime-injected toasts.", "headlessToastExample"),
	"ToastStack":       hg("Renders the labelled viewport region (role=\"region\", data-cui-toast-stack) that holds server-rendered Toast rows and receives runtime toasts from X-Gofastr-Toast or ToastOnClick.", "Label is required and names both the landmark region and the kernel's toast stack target. Always render the stack even when Toasts is empty so runtime toasts have a live container ready on first action.", "Max sets the maximum simultaneous toasts retained by headless-feedback (default 4). Mount one ToastStack once in your application shell layout.", "headlessToastStackExample"),
	"ToastTemplate":    hg("Renders an inert <template data-hui-toast-template> encoding every part class, tone glyph, and localized string headless-feedback clones for runtime toasts.", "Place ToastTemplate inside your mounted ToastStack so the runtime clones your stylesheet's exact part classes and variant names without hard-coding kit styles in JavaScript. Use Variants and Glyphs to register custom status tones beyond info, success, warning, and danger.", "Set StyleName to emit data-cui-comp so cloned toast rows keep stylesheet registration intact when rendered on demand.", "headlessToastTemplateExample"),
	"NotificationBell": hg("Renders a header bell anchor whose accessible name always includes the unread count, paired with a live signal badge (UnreadBind) and optional popover widget trigger (Opens).", "Href (the no-script notifications destination) and Label are required. When UnreadCount is 0 and UnreadBind is nil, no badge renders; with UnreadBind set, headless-bell observes text changes, hides the badge when empty, and rewrites aria-label using data-hui-notification-count-fmt.", "Setting Opens attaches data-cui-open and data-cui-popover-anchor=\"bottom\" so the same anchor opens your mounted popover with script and navigates to Href without script.", "headlessNotificationBellExample"),
	"Progress":         hg("Renders a native <progress> bar clamped to 0..Max for determinate work or omitting value for indeterminate sweeps, with an optional visible label wired via aria-labelledby.", "Label is required; Max defaults to 100 when <= 0, and negative or non-finite Value renders an indeterminate bar. Set LabelVisible: true to render a visible PartLabel linked by aria-labelledby alongside Description.", "Using native <progress> preserves built-in browser semantics and forced-colors rendering without custom ARIA role bookkeeping.", "headlessProgressExample"),
	"Spinner":          hg("Renders a decorative aria-hidden busy shape (ring, dots, or 9-cell grid) paired with a required visually-hidden Label and optional role=\"status\" announcement.", "Label is required so assistive technology announces what is loading rather than silence. Variant accepts \"\" (ring), \"dots\", or \"grid\"; set Announce: true to emit role=\"status\" when a spinner replaces content after an action.", "Map PartVisuallyHidden to your screen-reader-only class, and stop or soften spin animations under prefers-reduced-motion: reduce.", "headlessSpinnerExample"),
	"Skeleton":         hg("Renders aria-hidden shimmer placeholder bars wrapped in one polite role=\"status\" container that announces a single Label while asynchronous content loads.", "Label is required; Lines defaults to 1 and emits data-hui-skeleton-last on the trailing bar when Lines > 1 so CSS can shorten the last line naturally. Shape appends a variant suffix (\"skeleton-line--<shape>\") for text, title, block, or circle silhouettes.", "Keep skeletons for asynchronous island or deferred-outlet loads rather than initial SSR renders, and halt shimmer motion under prefers-reduced-motion: reduce.", "headlessSkeletonExample"),
	"EmptyState":       hg("Renders a named role=\"region\" placeholder for zero-data lists or zero-match searches, linking its heading (default <h3>) through aria-labelledby and offering a recovery Action.", "Title is required and names the region (via aria-labelledby when ID is set, or aria-label otherwise). Adjust Level (1..6) so the empty-state heading nests properly beneath the enclosing section heading.", "Pair first-run emptiness with a primary creation action and filtered zero-match states with a reset link so the user is never stranded at a dead end.", "headlessEmptyStateExample"),
	"DetailList":       hg("Renders a semantic <dl> description list grouping each DetailRow's <dt> term and <dd> value inside a PartDetailRow wrapper.", "At least one DetailRow is required, and every row requires both Label and Value so missing data renders an explicit placeholder (such as \"—\") rather than an empty <dd>.", "Because the term/value relationship lives in <dl>/<dt>/<dd>, switching between two-column, spread, and stacked CSS layouts never breaks screen-reader associations.", "headlessDetailListExample"),
	"Badge":            hg("Renders an inline non-interactive status chip with a required visible Label and optional decorative aria-hidden Icon.", "Label is both the visible text and the accessible name so status meaning never depends solely on color. Pass tone modifier classes through headless.Classes.", "Use Badge for read-only state chips; switch to headless.Tag when a chip needs an anchor Href or Island-backed dismissal.", "headlessBadgeExample"),
	"Tag":              hg("Renders a compact label, linked filter chip (Href), or removable chip (DismissHref + Island) with localized \"Remove <Label>\" aria-label defaults.", "Label is required. Setting DismissHref emits a real anchor × control backed by Island (Endpoint and Signal) so dismissal works over RPC with script and via link navigation without script; DismissMethod accepts GET (default), POST, PUT, PATCH, or DELETE.", "DismissBody requires a non-GET DismissMethod and valid JSON. Always pass safe relative or http(s) URLs to Href and DismissHref.", "headlessTagExample"),
	"Timeline":         hg("Renders an ordered vertical event history (<ol>) with toned rail markers, optional icons, attribution metadata, and <time datetime> timestamps.", "Events is required (at least one Event with Title or Lead). Machine timestamps must be valid RFC 3339 strings so <time datetime> stays machine-readable; Tone colors PartTimelineMark while keeping event text self-explanatory.", "Using an ordered list lets screen readers announce item counts and positions (for example \"2 of 4\") without needing the visual rail line.", "headlessTimelineExample"),
	"JSONTree":         hg("Renders any JSON-marshalable Go value as a zero-JS collapsible tree built from native <details>/<summary> elements with deterministically sorted object keys.", "Value must marshal to JSON (unmarshalable values panic). OpenDepth controls initial expansion (0 opens only the root, -1 expands all levels), and MaxStringLen truncates long strings by rune count using localized Strings.", "Every JSON scalar type (string, number, boolean, null, empty collection) has its own part constant so stylesheets can syntax-highlight each kind independently.", "headlessJSONTreeExample"),
	"StatCard":         hg("Renders a labelled metric tile in label → value → trend reading order, with an optional linked label (Href), decorative Icon, independent header Action, and trend direction variant.", "Label and Value are required. Direction accepts \"up\", \"down\", or \"flat\" and maps onto PartStatTrend's variant class (\"stat-trend--up\") plus data-direction while keeping the movement written in Trend words.", "Action sits in PartHeader outside the label's PartStatLink anchor so interactive buttons never nest inside links.", "headlessStatCardExample"),
	"Gallery":          hg("Renders a labelled list of linked images (<ul>/<li>/<figure>) where every item keeps a real full-image href for no-script browsing and optionally opens a mounted Lightbox.", "Label and at least one GalleryItem (each with Src and Alt) are required. Set Lightbox (Name and optional Group) to emit data-cui-open, data-cui-deeplink, and group stepping metadata without losing the plain href fallback.", "Thumb defaults to Src and Width/Height default to 200x150; unsafe image or link URLs degrade safely rather than shipping broken or executable attributes.", "headlessGalleryExample"),
	"LightboxViewer":   hg("Renders the signal-bound figure, image, caption, and navigation/download toolbar mounted inside a modal Lightbox widget.", "Name is required and builds the viewer's visually-hidden <Name>-title label bound to the alt signal while PartImage binds src and PartCaption binds caption. Enable Nav and Download for prev/next buttons and a download anchor.", "Leave Wiring unset to emit data-hui-lightbox* hooks for a custom script, or set Wiring to bind the framework lightbox module's zoomable scroll viewport and keyboard stepping.", "headlessLightboxViewerExample"),
	"Carousel":         hg("Renders a natively scrollable slide track paired with Previous/Next buttons, pagination dots, live slide status, and an optional AutoRotateMS pause toggle wired by headless-carousel.", "Label and at least one CarouselSlide with Content are required. Without Loop, Previous starts aria-disabled=\"true\" at the first slide; AutoRotateMS > 0 renders a pause/play button (aria-pressed) that pauses on hover, focus, hidden tabs, and prefers-reduced-motion: reduce.", "The track scrolls cleanly with touch and keyboard even without script; hide script-only controls when JS has not enhanced the carousel.", "headlessCarouselExample"),
	"FieldRow":         hg("Groups two or more headless.Field elements side by side inside a horizontal PartFieldRow container.", "Pass your headless.Classes map (mapping PartFieldRow to a responsive flex or grid row class) followed by the child Field nodes. FieldRow takes (Classes, fields...) directly without a separate Props struct.", "Give PartFieldRow flex-wrap or a responsive minmax grid track so paired fields stack cleanly on narrow phones.", "headlessFieldRowExample"),
	"Combobox":         hg("Renders an ARIA 1.2 combobox input paired with a role=\"listbox\" popup, customizable non-clickable empty state, keyboard navigation, live status announcements, and either static client filtering, server Island search, or form-embedded Pick mode.", "ID, Name, Label, and either Options or Island (plus NoScriptAction outside Pick mode) are required. headless-combobox drives ArrowUp/ArrowDown active-descendant tracking, Enter activation, Escape dismissal, debounced Island fetches, hidden Pick value syncing, and reveals PartComboboxEmpty (data-hui-combobox-empty, customizable via EmptyText and defaulting to Strings.ComboboxNoResults) while hiding the empty listbox when a query matches zero options.", "Set Inline: true inside a command palette dialog so Escape bubbles out to close the enclosing modal rather than stopping at the listbox. Style PartComboboxEmpty with [hidden]{display:none} so the empty message only paints when zero options match.", "headlessComboboxExample"),
	"ComboboxRows":     hg("Renders just the role=\"option\" list items returned by an Island search endpoint to swap into a Combobox listbox.", "Pass the target listbox ID (<ComboboxID>-listbox), the matching ComboboxOption slice, and the same headless.Classes map used by headless.Combobox so option IDs, links, and labels stay in sync.", "ComboboxRows takes (listboxID, options, Classes) directly without a separate Props struct.", "headlessComboboxRowsExample"),
	"Table":            hg("Renders a keyboard-scrollable semantic <table> inside a named region with server-driven sort links, RowHeader cells, SelectAll column wiring, Footer, and live status announcements.", "Columns (at least one, each with a unique Key) is required. Sortable columns emit real links preserving Query parameters (or Island RPC attributes when Island is set), while SelectAll emits a header checkbox wired by headless-table to toggle matching row checkboxes.", "PartScroll receives tabindex=\"0\" and role=\"region\" linked to the table's <caption> so wide tables remain keyboard-scrollable and accessible.", "headlessTableExample"),
	"Pagination":       hg("Renders Previous, windowed page links, ellipsis gaps, and Next inside a <nav aria-label> landmark while preserving active query parameters.", "AriaLabel, Pages >= 1, and an in-range 1-based Page are required. Pass existing search or filter params via Query (never embedded in Path) so page turns preserve every active filter; set Island to upgrade page links to in-place GET swaps.", "The active page carries aria-current=\"page\", while boundary Previous/Next links omit href and carry aria-disabled=\"true\" with tabindex=\"-1\".", "headlessPaginationExample"),
	"SortableList":     hg("Renders an ordered drag-and-drop and keyboard-reorderable list (role=\"listbox\") backed either by a form hidden-input draft (Name) or a server reorder endpoint (RPCPath) with optimistic concurrency (Version + ConflictRPC).", "Label is required; choose either Name (submits ordered hidden inputs inside a form) or RPCPath (POSTs the reordered key array on drop). Share Group across sibling lists for multi-column boards, and handle 409 conflicts by returning fresh rows from ConflictRPC with headless.RenewSortableVersion.", "Empty lists still render the <ol> container so empty kanban columns remain valid drop targets; keyboard users grab, move, and drop rows with Space/Enter and Arrow keys.", "headlessSortableListExample"),
	"SortableItems":    hg("Renders just the <li> row fragment (without the outer <ol>) returned by a SortableList's ConflictRPC endpoint when reconciling a 409 version conflict.", "Pass the same SortableListProps (Label and updated Items) and headless.Classes map used by headless.SortableList, and call headless.RenewSortableVersion(w, newVersion) on the HTTP response.", "SortableItems shares headless.SortableListProps with SortableList rather than defining its own Props struct.", "headlessSortableItemsExample"),
}

var sharedPartSymbols = map[headless.Part]string{
	headless.PartRoot: "headless.PartRoot", headless.PartLabel: "headless.PartLabel",
	headless.PartControl: "headless.PartControl", headless.PartHint: "headless.PartHint",
	headless.PartError: "headless.PartError", headless.PartIcon: "headless.PartIcon",
	headless.PartText: "headless.PartText", headless.PartFooter: "headless.PartFooter",
	headless.PartHeader: "headless.PartHeader", headless.PartTitle: "headless.PartTitle",
	headless.PartDesc: "headless.PartDesc", headless.PartBody: "headless.PartBody",
	headless.PartMarker: "headless.PartMarker", headless.PartActions: "headless.PartActions",
	headless.PartStatus: "headless.PartStatus", headless.PartVisuallyHidden: "headless.PartVisuallyHidden",
	headless.PartDefaultAction: "headless.PartDefaultAction", headless.PartActionIdle: "headless.PartActionIdle",
	headless.PartActionDone: "headless.PartActionDone",
}

var styledWrappersBySpec = func() map[string][]componentEntry {
	out := make(map[string][]componentEntry)
	for _, entry := range componentCatalog {
		for _, spec := range headlessSpecsFor(entry.Slug, entry.Name) {
			out[spec.Name] = append(out[spec.Name], entry)
		}
	}
	return out
}()

func styledWrappersFor(specName string) []componentEntry { return styledWrappersBySpec[specName] }

type HeadlessPrimitiveScreen struct{ Spec headless.Spec }

func (s *HeadlessPrimitiveScreen) ScreenTitle(context.Context) string {
	return "headless." + s.Spec.Name
}
func (s *HeadlessPrimitiveScreen) ScreenDescription(context.Context) string {
	return headlessSpecSummary(s.Spec)
}
func (*HeadlessPrimitiveScreen) ScreenType() app.ScreenType { return app.ScreenPage }
func (s *HeadlessPrimitiveScreen) Render() render.HTML      { return s.RenderCtx(context.Background()) }

func (s *HeadlessPrimitiveScreen) crumbs(ctx context.Context) render.HTML {
	group := groupForHeadless(s.Spec.Name)
	return docpage.Crumbs(ctx, "Headless", []ui.Crumb{
		{Text: "Headless", Href: "/headless/"},
		{Text: group.Name, Href: "/headless/?group=" + group.ID},
		{Text: s.Spec.Name, Current: true},
	})
}

var headlessNoInlinePreview = strings.Fields("ComboboxRows DatePickerMonth FieldRow LightboxViewer PageHeader RepeaterAdd RepeaterRemove SelectionItem SortableItems SystemBanner ToastStack ToastTemplate ToolbarGroup ToolbarSpacer")

func (s *HeadlessPrimitiveScreen) previewHTML() render.HTML {
	if guide, ok := headlessGuides[s.Spec.Name]; ok && guide.Demo != nil {
		return guide.Demo()
	}
	if slices.Contains(headlessNoInlinePreview, s.Spec.Name) || s.Spec.Cases == nil {
		return ""
	}
	cases := s.Spec.Cases(headless.Kit{})
	if len(cases) == 0 {
		return ""
	}
	if raw := string(cases[0].HTML); strings.Contains(raw, "<h1") || strings.Contains(raw, "<template") {
		return ""
	}
	return cases[0].HTML
}

func (s *HeadlessPrimitiveScreen) previewHeadingAndDesc(live render.HTML) (string, string) {
	name := s.Spec.Name
	switch {
	case headlessGuides[name].StyledDemo:
		return "Live preview", "Live interactive preview of headless." + name + " styled via headless.Classes with its real behavior module wired."
	case len(s.Spec.Hooks) > 0 || strings.Contains(string(live), "data-cui-open"):
		return "Unstyled live preview", "Raw HTML from headless." + name + " (headless.Classes is nil) with its live behavior wired."
	case strings.Contains(string(live), `class="`):
		return "Unstyled HTML preview", "Raw HTML from headless." + name + " with example class hooks and no attached stylesheet."
	default:
		return "Unstyled HTML preview", "Raw HTML from headless." + name + " (headless.Classes is nil, no JS behavior) before attaching your own stylesheet."
	}
}

func (s *HeadlessPrimitiveScreen) previewSection(ctx context.Context) render.HTML {
	guide := headlessGuides[s.Spec.Name]
	if sitesearch.Indexing(ctx) && guide.Demo != nil && guide.StyledDemo {
		heading, desc := s.previewHeadingAndDesc("")
		return ui.Section(ui.SectionConfig{ID: "preview", Heading: heading, Description: desc, Compact: true})
	}
	live := s.previewHTML()
	if live == "" {
		return ""
	}
	heading, desc := s.previewHeadingAndDesc(live)
	if sitesearch.Indexing(ctx) {
		return ui.Section(ui.SectionConfig{ID: "preview", Heading: heading, Description: desc, Compact: true})
	}
	content := live
	if headlessGuides[s.Spec.Name].Demo != nil {
		content = headlesspreview.Wrap(live)
	}
	return ui.Section(ui.SectionConfig{ID: "preview", Heading: heading, Description: desc, Compact: true},
		ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Outlined: true, ExtraAttrs: html.Attrs{sitesearch.IgnoreAttr: "true"}}, content))
}

func (s *HeadlessPrimitiveScreen) outline() render.HTML {
	var items []ui.TOCItem
	if live := s.previewHTML(); live != "" {
		label, _ := s.previewHeadingAndDesc(live)
		items = append(items, ui.TOCItem{ID: "preview", Label: label})
	}
	items = append(items, ui.TOCItem{ID: "usage", Label: "Class map and usage"}, ui.TOCItem{ID: "anatomy", Label: "Anatomy and hooks"})
	if s.Spec.Cases != nil && len(s.Spec.Cases(headless.Kit{})) > 0 {
		items = append(items, ui.TOCItem{ID: "markup", Label: "Rendered HTML"})
	}
	if len(styledWrappersFor(s.Spec.Name)) > 0 {
		items = append(items, ui.TOCItem{ID: "styled", Label: "Styled wrapper"})
	}
	return contentsRail(append(items, ui.TOCItem{ID: "reference", Label: "API reference"}))
}

const headlessDocsBase = "https://pkg.go.dev/github.com/DonaldMurillo/gofastr/framework/headless#"

func (s *HeadlessPrimitiveScreen) RenderCtx(ctx context.Context) render.HTML {
	head := ui.PageHeader(ui.PageHeaderConfig{
		Eyebrow: "framework/headless", Title: "headless." + s.Spec.Name, Subtitle: headlessSpecSummary(s.Spec),
		Actions: ui.Link(ui.LinkConfig{Href: headlessDocsBase + s.Spec.Name, Text: "pkg.go.dev ↗", External: true}),
	})
	blocks := []render.HTML{head}
	for _, b := range []render.HTML{s.previewSection(ctx), s.usageSection(ctx), s.anatomySection(), s.markupSection(ctx), s.styledSection(), s.referenceSection()} {
		if b != "" {
			blocks = append(blocks, b)
		}
	}
	return ui.Stack(ui.StackConfig{Gap: ui.Gap2XL, Class: docpage.Style.Catalog()}, blocks...)
}

func (s *HeadlessPrimitiveScreen) usageSection(ctx context.Context) render.HTML {
	guide := headlessGuides[s.Spec.Name]
	desc := guide.Description
	if len(guide.Source) == 0 {
		desc = "Pass a headless.Classes map to attach your stylesheet classes to each part, or pass nil to render pure semantic HTML with zero class attributes."
	}
	if sitesearch.Indexing(ctx) {
		return ui.Section(ui.SectionConfig{ID: "usage", Heading: "Class map and usage", Description: desc, Compact: true})
	}
	var code string
	if len(guide.Source) > 0 {
		chunks := make([]string, len(guide.Source))
		for i, name := range guide.Source {
			src, ok := guideSources()[name]
			if !ok {
				panic("missing headless example: " + name)
			}
			chunks[i] = src
		}
		code = strings.Join(chunks, "\n\n")
	} else {
		code = starterClassesCode(s.Spec)
	}
	parts := []render.HTML{ui.CodeBlock(ui.CodeBlockConfig{
		Filename: headlessSlug(s.Spec.Name) + ".go", Language: "go", ShowCopy: true, Scroll: true,
		Lines: ui.HighlightLines(code, "go"),
	})}
	if guide.Notes != "" {
		parts = append(parts, html.Paragraph(html.TextConfig{}, render.Text(guide.Notes)))
	}
	return ui.Section(ui.SectionConfig{ID: "usage", Heading: "Class map and usage", Description: desc, Compact: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapMD, ExtraAttrs: html.Attrs{sitesearch.IgnoreAttr: "true"}}, parts...))
}

func (s *HeadlessPrimitiveScreen) anatomySection() render.HTML {
	var details []ui.DetailItem
	add := func(label string, items []string) {
		if len(items) > 0 {
			details = append(details, ui.DetailItem{Label: label, Value: codeList(items)})
		}
	}
	add("Parts (headless.Classes)", partNames(s.Spec.Anatomy))
	add("Fillable slots (Parts.Slots)", partNames(s.Spec.Fillable))
	add("Behavior hooks", s.Spec.Hooks)
	if len(details) == 0 {
		return ""
	}
	return ui.Section(ui.SectionConfig{
		ID: "anatomy", Heading: "Anatomy and hooks", Compact: true,
		Description: "Generated directly from the compiled headless.Spec registry. Behavior modules bind only to data-hui-* attributes, never to class names.",
	}, ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Outlined: true}, ui.DetailList(ui.DetailListConfig{Items: details})))
}

func (s *HeadlessPrimitiveScreen) markupSection(ctx context.Context) render.HTML {
	if s.Spec.Cases == nil {
		return ""
	}
	cases := s.Spec.Cases(headless.Kit{})
	if len(cases) == 0 {
		return ""
	}
	const desc = "Exact unstyled HTML emitted when headless.Classes is nil, showing the tags, ARIA attributes, and data-hui-* hooks your CSS and scripts can target."
	if sitesearch.Indexing(ctx) {
		return ui.Section(ui.SectionConfig{
			ID:          "markup",
			Heading:     "Rendered HTML",
			Description: desc,
			Compact:     true,
		})
	}
	nodes := make([]render.HTML, 0, len(cases))
	for i, c := range cases {
		block := ui.CodeBlock(ui.CodeBlockConfig{
			Filename: caseFileName(c.Name) + ".html", Language: "html", ShowCopy: true, Scroll: true,
			Lines: ui.HighlightLines(formatHeadlessHTML(string(c.HTML)), "html"),
		})
		title, why := formatCaseTitle(c.Name), formatSentence(c.Why)
		if i == 0 {
			header := []render.HTML{html.Heading(html.HeadingConfig{Level: 3}, render.Text(title))}
			if why != "" {
				header = append(header, ui.Muted(render.Text(why)))
			}
			nodes = append(nodes, ui.Stack(ui.StackConfig{Gap: ui.GapXS, TrimMargins: true}, append(header, block)...))
			continue
		}
		body := block
		if why != "" {
			body = ui.Stack(ui.StackConfig{Gap: ui.GapSM, TrimMargins: true}, ui.Muted(render.Text(why)), block)
		}
		nodes = append(nodes, ui.Collapsible(ui.CollapsibleConfig{Summary: title}, body))
	}
	return ui.Section(ui.SectionConfig{
		ID: "markup", Heading: "Rendered HTML", Description: desc, Compact: true,
	}, ui.Stack(ui.StackConfig{Gap: ui.GapMD, ExtraAttrs: html.Attrs{sitesearch.IgnoreAttr: "true"}}, nodes...))
}

func (s *HeadlessPrimitiveScreen) styledSection() render.HTML {
	wrappers := styledWrappersFor(s.Spec.Name)
	if len(wrappers) == 0 {
		return ""
	}
	links := make([]render.HTML, len(wrappers))
	for i, entry := range wrappers {
		pkg := componentPkg(entry.Slug)
		name := entry.Name
		if entry.Slug == "toast" {
			name = "ToastStack"
		}
		links[i] = tourLink(pkg[strings.LastIndex(pkg, "/")+1:]+"."+name, "/components/"+entry.Slug)
	}
	return ui.Section(ui.SectionConfig{
		ID: "styled", Heading: "Styled wrapper", Compact: true,
		Description: "Want GoFastr's theme tokens and default stylesheet instead of styling every part yourself? Use the styled component built on this primitive.",
	}, ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM}, links...))
}

func (s *HeadlessPrimitiveScreen) referenceSection() render.HTML {
	syms := []string{s.Spec.Name}
	if !slices.Contains(headlessNoPropsStruct, s.Spec.Name) {
		syms = append(syms, s.Spec.Name+"Props")
	}
	syms = append(syms, "Classes", "Parts")
	links := make([]render.HTML, len(syms))
	for i, sym := range syms {
		links[i] = ui.Link(ui.LinkConfig{Text: "headless." + sym, Href: headlessDocsBase + sym})
	}
	return ui.Section(ui.SectionConfig{ID: "reference", Heading: "API reference", Compact: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapMD},
			ui.Cluster(ui.ClusterConfig{Gap: ui.GapMD}, links...),
			ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM},
				tourLink("All headless primitives", "/headless/"),
				tourLink("Headless components guide", "/docs/ui-headless"),
				tourLink("Live headless theme demo", dashboardRoutePath("default")),
			),
		))
}

func starterClassesCode(spec headless.Spec) string {
	prefix := "my-" + headlessSlug(spec.Name)
	type entry struct {
		key string
		cls string
	}
	entries := make([]entry, 0, len(spec.Anatomy))
	maxKey := 0
	for _, part := range spec.Anatomy {
		key := fmt.Sprintf("%q", string(part))
		if sym, ok := sharedPartSymbols[part]; ok {
			key = sym
		}
		cls := prefix
		if part != headless.PartRoot {
			cls = prefix + "__" + string(part)
		}
		entries = append(entries, entry{key: key, cls: cls})
		if len(key) > maxKey {
			maxKey = len(key)
		}
	}
	var b strings.Builder
	if len(entries) == 0 {
		b.WriteString("classes := headless.Classes{}")
	} else {
		b.WriteString("classes := headless.Classes{\n")
		for _, e := range entries {
			b.WriteByte('\t')
			b.WriteString(e.key)
			b.WriteByte(':')
			for i := 0; i <= maxKey-len(e.key); i++ {
				b.WriteByte(' ')
			}
			fmt.Fprintf(&b, "%q,\n", e.cls)
		}
		b.WriteByte('}')
	}
	if !slices.Contains(headlessNoPropsStruct, spec.Name) {
		fmt.Fprintf(&b, "\n\n// Pass classes (or nil for unstyled HTML) to headless.%s:\n// headless.%s(headless.%sProps{...}, classes)", spec.Name, spec.Name, spec.Name)
	}
	return b.String()
}

type htmlFragToken struct {
	kind     xnethtml.TokenType
	raw, tag string
	void     bool
}

func tokenizeHeadlessHTML(raw string) []htmlFragToken {
	z := xnethtml.NewTokenizer(strings.NewReader(raw))
	var out []htmlFragToken
	for {
		tt := z.Next()
		if tt == xnethtml.ErrorToken {
			return out
		}
		chunk := string(z.Raw())
		if tt == xnethtml.TextToken {
			if trimmed := strings.TrimSpace(chunk); trimmed != "" {
				out = append(out, htmlFragToken{kind: tt, raw: trimmed})
			}
			continue
		}
		nameBytes, _ := z.TagName()
		tag := strings.ToLower(string(nameBytes))
		out = append(out, htmlFragToken{kind: tt, raw: chunk, tag: tag, void: tt == xnethtml.SelfClosingTagToken || headless.IsVoidTag(tag)})
	}
}

func formatHeadlessHTML(raw string) string {
	toks := tokenizeHeadlessHTML(raw)
	var lines []string
	depth := 0
	for i := 0; i < len(toks); i++ {
		tok := toks[i]
		if tok.kind == xnethtml.StartTagToken && !tok.void {
			if inline, advance := inlineTagSpan(toks, i); advance > 0 {
				lines = append(lines, strings.Repeat("  ", depth)+inline)
				i += advance
				continue
			}
			lines = append(lines, strings.Repeat("  ", depth)+tok.raw)
			depth++
			continue
		}
		if tok.kind == xnethtml.EndTagToken {
			depth = max(0, depth-1)
		}
		lines = append(lines, strings.Repeat("  ", depth)+tok.raw)
	}
	return strings.Join(lines, "\n")
}

func inlineTagSpan(toks []htmlFragToken, i int) (string, int) {
	open := toks[i]
	if i+1 < len(toks) && toks[i+1].kind == xnethtml.EndTagToken && toks[i+1].tag == open.tag {
		return open.raw + toks[i+1].raw, 1
	}
	if i+2 < len(toks) && toks[i+1].kind == xnethtml.TextToken && toks[i+2].kind == xnethtml.EndTagToken && toks[i+2].tag == open.tag {
		if len(toks[i+1].raw) <= 80 && !strings.Contains(toks[i+1].raw, "\n") {
			return open.raw + toks[i+1].raw + toks[i+2].raw, 2
		}
	}
	return "", 0
}

func capitalizeFirst(s string) string {
	r := []rune(s)
	r[0] = unicode.ToUpper(r[0])
	return string(r)
}

func formatCaseTitle(name string) string {
	s := strings.TrimSpace(strings.NewReplacer("-", " ", "_", " ").Replace(name))
	if s == "" {
		return "Example"
	}
	return capitalizeFirst(s)
}

func formatSentence(text string) string {
	s := strings.TrimSpace(text)
	if s == "" {
		return ""
	}
	s = capitalizeFirst(s)
	if !strings.HasSuffix(s, ".") && !strings.HasSuffix(s, "!") && !strings.HasSuffix(s, "?") {
		s += "."
	}
	return s
}

func caseFileName(name string) string {
	slug := strings.Trim(strings.Map(func(r rune) rune {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			return unicode.ToLower(r)
		case r == ' ' || r == '-' || r == '_':
			return '-'
		default:
			return -1
		}
	}, name), "-")
	if slug == "" {
		return "example"
	}
	return slug
}
