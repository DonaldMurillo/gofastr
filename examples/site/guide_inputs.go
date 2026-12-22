package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core-ui/store"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

var inputGuides = map[string]componentGuide{
	"button": {
		Use:     "A button performs an action. To take someone to another page, use a link instead.",
		Notes:   "The default type is button, even inside a form. Use submit to send the form or reset to restore its initial values.",
		Related: []string{"link", "optimisticaction", "toggleaction", "toolbar"},
		Examples: []componentExample{
			{ID: "example", Title: "Local action", Description: "Add a seat. The count changes without a request to the server.", Demo: addSeat, Source: []string{"addSeat"}},
			{ID: "variants", Title: "Variants", Description: "Try each button to see which variant it uses.", Demo: exampleButtonVariants, Source: []string{"exampleButtonVariants"}},
			{ID: "sizes", Title: "Sizes and disabled state", Description: "Only the first three buttons update the count.", Demo: exampleButtonSizesAndDisabled, Source: []string{"exampleButtonSizesAndDisabled"}},
			{ID: "icons", Title: "Icons and shortcuts", Description: "The trash icon still needs a label for screen readers.", Demo: exampleButtonIconsAndShortcut, Source: []string{"exampleButtonIconsAndShortcut"}},
			{ID: "submit", Title: "Submitting a form", Description: "Enter a note. Compare Check locally with Send, which waits for a reply from Go.", Demo: exampleButtonSubmit, Source: []string{"exampleButtonSubmit"}},
		},
	},
	"link": {
		Use:     "Use Link for text navigation and LinkButton when a destination needs button prominence. Both render native <a> elements with client-side SPA navigation.",
		Notes:   "Link requires Href and Text; unsafe URL schemes degrade to \"#\". Variants are LinkInline (default, underlined in prose), LinkAction (44px tap target beside buttons), LinkMuted, and LinkTitle. Set External: true on either Link or LinkButton to open off-site destinations in a new tab with rel=\"noopener noreferrer\". LinkButton requires Label and Href and panics on unsafe or protocol-relative URLs.",
		Symbols: []string{"Link", "LinkConfig", "LinkVariant", "LinkButton", "LinkButtonConfig"},
		Related: []string{"button", "actionlist", "breadcrumbs", "tabnav"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Internal link variants",
				Description: "Inline links stay underlined in prose; title, action, and muted variants drop the resting underline for structured chrome.",
				Demo:        exampleLinkVariants,
				Source:      []string{"exampleLinkVariants"},
			},
			{
				ID:          "external",
				Title:       "External links and LinkButton",
				Description: "Set External: true on Link for off-site text links, or use LinkButton when a destination calls for button emphasis.",
				Demo:        exampleLinkExternalAndButton,
				Source:      []string{"exampleLinkExternalAndButton"},
			},
		},
	},
	"copybutton": {
		Use:     "Use CopyButton beside tokens, commands, or URLs that readers need on their clipboard without manual text selection.",
		Notes:   "Target is required and must be an element ID (a leading \"#\" is stripped), not a CSS selector. The headless-copy module waits for navigator.clipboard.writeText to resolve before switching to CopiedLabel (1.2s) and firing an optional toast (ToastOnCopy); if clipboard access is denied or unavailable, it shows FailedLabel (default \"Not copied\", 3s) and announces the failure in a polite live region. Password inputs are never copied, and Tile cannot be combined with IconOnly, Inline, or Ghost.",
		Related: []string{"shortid", "codeblock", "terminalblock", "button"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Copied value with toast and status feedback",
				Description: "Keep the copied text visible and selectable, customize CopiedLabel and FailedLabel for clipboard refusal, and confirm success with a toast.",
				Demo:        exampleCopyButtonWithFeedback,
				Source:      []string{"exampleCopyButtonWithFeedback"},
			},
			{
				ID:          "variants",
				Title:       "Inline icon-only, ghost, and tile styles",
				Description: "Use Inline with IconOnly inside dense lines (supplying a specific AriaLabel), Ghost beside links, or Tile for copyable cards.",
				Demo:        exampleCopyButtonVariants,
				Source:      []string{"exampleCopyButtonVariants"},
			},
		},
	},
	"toolbar": {
		Use:     "Use Toolbar to organize related controls—toggles, menus, copy actions, and buttons—into a single horizontal strip with automatic separators and optional responsive overflow.",
		Notes:   "Label (aria-label) and at least one non-empty ToolbarGroup are required; empty groups are skipped. Each group with a Label gets its own role=\"group\", and CSS draws a divider between adjacent sibling groups (suppressed under Align: \"between\", where whitespace separates groups) so separators never take focus. The root uses role=\"group\" so every control stays in normal Tab order, which lets ui.Menu, ui.Dropdown, ui.CopyButton, and toggle buttons compose directly inside any group. Set Collapsible: true to collapse trailing unpinned groups into an anchored overflow disclosure popover on narrow widths via headless-toolbar (without script, groups wrap normally), and set Pin: true on any ToolbarGroup that should stay on the bar. Align accepts \"start\" (default), \"center\", \"end\", or \"between\"; set Plain: true inside existing chrome.",
		Related: []string{"button", "menu", "actionlist", "filtertoolbar", "cluster"},
		Symbols: []string{"Toolbar", "ToolbarConfig", "ToolbarGroup"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Rich text toolbar with toggles, menus, and responsive collapse",
				Description: "Pair pressed-state toggle buttons (interactive.ToggleLocal + BindAttr on aria-pressed) with an Insert menu, a copy button and an Export menu. Collapsible: true moves whole groups, last first, into an overflow popover when the bar is too narrow, so keep a control that should stay in a small group of its own, as Insert is here.",
				Demo:        exampleToolbarGrouped,
				Source:      []string{"exampleToolbarGrouped", "toolbarToggleButton", "toolbarDone"},
			},
			{
				ID:          "plain-between",
				Title:       "Plain bar with split alignment and pinned publish actions",
				Description: "Combine Plain: true, Align: \"between\", and Collapsible: true with Pin: true on the Publish group so Save draft and Publish stay visible while the other groups collapse into overflow on phones. The pinned group comes first, so the bar keeps the same order at every width.",
				Demo:        exampleToolbarPlainBetween,
				Source:      []string{"exampleToolbarPlainBetween", "toolbarDone"},
			},
		},
	},
	"actionlist": {
		Use:     "Use ActionList inside a card, drawer, or account popover that mixes links and action buttons alongside other controls. Use Menu instead when you want a popup with roving arrow-key navigation that closes on activation.",
		Notes:   "Items is required, and each ActionListItem is either Separator: true or sets a non-empty Label and exactly one of Href (renders <a>, with optional External: true for target=\"_blank\" rel=\"noopener noreferrer\") or Action (*interactive.Action, renders <button type=\"button\">). Optional Icon (registered icon name), Description (muted secondary line), Disabled, and Danger style individual rows. ActionList renders a plain <ul> rather than role=\"menu\", so Tab moves naturally across its rows and any neighboring controls.",
		Related: []string{"menu", "dropdown", "link", "button"},
		Symbols: []string{"ActionList", "ActionListConfig", "ActionListItem"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Mixed destinations, descriptions, and RPC actions",
				Description: "Combine navigation links, descriptions, a live toast RPC, a separator, a disabled row, and a confirmed danger action in one Tab-traversable list.",
				Demo:        exampleActionListMixed,
				Source:      []string{"exampleActionListMixed"},
			},
			{
				ID:          "account-panel",
				Title:       "Account popover beside theme controls",
				Description: "Pair ui.ActionList with ui.ThemeTogglePill inside a ui.Dropdown panel—a mixed control surface that role=\"menu\" forbids.",
				Demo:        exampleActionListAccountPanel,
				Source:      []string{"exampleActionListAccountPanel"},
			},
		},
	},
	"shortcuthint": {
		Use:     "Use ShortcutHint to render keyboard chords as platform-aware keycaps and optionally bind the chord to click a control on the page.",
		Notes:   "Chord is required (for example \"Mod+K\", \"Alt+R\", \"Esc\", \"Space\", \"Up\", or \"?\"). Mod renders ⌘ on macOS and Ctrl elsewhere, and Alt renders ⌥ on macOS and Alt elsewhere, purely in CSS via html[data-cui-os]. Hints hide on coarse-pointer touch-only devices unless AlwaysShow: true is set (used by ShortcutList and docs). Setting BindTarget to a CSS selector wires headless-navigation to click that element on keydown; unmodified keys are ignored inside text fields, while Mod and Alt chords still fire (including macOS Option-composed keys via e.code). For a single button, ButtonConfig.Shortcut with ID wires both the hint and aria-keyshortcuts automatically. A chord another program has claimed never reaches the page: the NVIDIA app, for one, takes Alt+R on Windows.",
		Related: []string{"kbd", "button", "commandpalette", "globalsearch"},
		Symbols: []string{"ShortcutHint", "ShortcutHintConfig", "ShortcutList", "ShortcutItem"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Bound shortcut firing a control",
				Description: "Point BindTarget at a button selector so pressing Mod+Shift+K increments the counter; Mod adapts between ⌘ and Ctrl by OS, and AlwaysShow keeps the hint visible on touch devices.",
				Demo:        exampleShortcutHintBound,
				Source:      []string{"exampleShortcutHintBound"},
			},
			{
				ID:          "on-button",
				Title:       "Inline shortcut on a Button",
				Description: "Pass Shortcut and ID directly on ButtonConfig to render the platform hint inside the button (⌥ L on macOS, Alt L on Windows/Linux) with aria-keyshortcuts; touch-only devices hide inline button hints automatically.",
				Demo:        exampleShortcutHintOnButton,
				Source:      []string{"exampleShortcutHintOnButton"},
			},
			{
				ID:          "chord-reference",
				Title:       "Chord reference with ShortcutList",
				Description: "Pair ui.ShortcutList with ShortcutItem rows for a cheat sheet. The rows only describe chords and bind none of them; a chord works only where a control on the page binds it. ShortcutList sets AlwaysShow: true so keycaps stay visible on phones and tablets.",
				Demo:        exampleShortcutHintChords,
				Source:      []string{"exampleShortcutHintChords"},
			},
		},
	},
	"kbd": {
		Use:     "Use html.Kbd for semantic <kbd> key names inside prose when documenting keys without binding a listener. Use ui.ShortcutHint when you need OS-aware Mod/Alt symbols or a bound keyboard listener.",
		Notes:   "html.Kbd lives in core-ui/html, takes html.TextConfig and child render.HTML, and emits a plain <kbd> element with no runtime module. The built-in app.css floor gives leaf <kbd> elements zero-specificity keycap styling (nested <kbd> chord wrappers box only their inner keys), so prose key names read clearly while ShortcutHint and app stylesheets override freely. Switch to ui.ShortcutHint whenever a chord should swap ⌘/Ctrl and ⌥/Alt per platform or trigger a control via BindTarget.",
		Related: []string{"shortcuthint", "button", "commandpalette"},
		Symbols: []string{"html.Kbd", "html.TextConfig", "ShortcutHint", "ShortcutHintConfig"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Key names in prose vs. a bound ShortcutHint",
				Description: "Keep documentation references in html.Kbd, and pair live shortcuts with ui.ShortcutHint and BindTarget.",
				Demo:        exampleKbdVsShortcutHint,
				Source:      []string{"exampleKbdVsShortcutHint"},
			},
			{
				ID:          "chords-and-sequences",
				Title:       "Nested chords and menu paths",
				Description: "Nest html.Kbd elements for chords, key sequences, and menu paths: the built-in floor boxes only leaf <kbd> tags so wrappers never double-border.",
				Demo:        exampleKbdNested,
				Source:      []string{"exampleKbdNested"},
			},
		},
	},
	"optimisticaction": {
		Use:     "Use OptimisticAction for one-way mutations (such as approving, acknowledging, or marking read) that flip immediately on click and roll back if the server rejects the request.",
		Notes:   "Endpoint, IdleLabel, and SuccessLabel are required (IdleLabel and SuccessLabel must differ so colour is never the sole state signal); Method defaults to \"POST\" (POST, DELETE, PATCH, PUT). Clicking enters data-state=\"pending\" with aria-busy=\"true\" (preserving keyboard focus while ignoring duplicate clicks), commits to data-state=\"committed\" on 2xx, or shakes (data-state=\"error\", respecting prefers-reduced-motion), restores IdleLabel, and announces FailedText in a visually-hidden polite live region on non-2xx. Set Disabled: true for initially unavailable actions. For reversible on/off actions, use ToggleAction instead.",
		Related: []string{"toggleaction", "button", "optimisticslow", "optimisticinlineedit"},
		Symbols: []string{"OptimisticAction", "OptimisticActionConfig"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Commit, slow commit and rollback",
				Description: "Exercise each server outcome independently: an immediate 204 commit, a 500ms pending window before commit, and a 422 rejection that shakes, announces FailedText to screen readers, and reverts.",
				Demo:        exampleOptimisticActionOutcomes,
				Source:      []string{"exampleOptimisticActionOutcomes"},
			},
			{
				ID:          "variants-and-disabled",
				Title:       "Methods, sizes, and disabled state",
				Description: "Set Method for DELETE/PATCH/PUT endpoints, mix button variants and sizes, or pass Disabled: true when an action is locked at render time.",
				Demo:        exampleOptimisticActionVariants,
				Source:      []string{"exampleOptimisticActionVariants"},
			},
		},
	},
	"toggleaction": {
		Use:     "Use ToggleAction for server-backed toggles whose pressed state flips immediately and rolls back on failure. Use Switch or Checkbox inside forms, and SignalToggle for purely client-side toggles.",
		Notes:   "Endpoint, IdleLabel, and CommittedLabel are required; keep IdleLabel's core word in CommittedLabel because IdleLabel stays the accessible name while aria-pressed conveys state (WCAG 2.5.3). Clicking sets aria-busy=\"true\" without disabling focus and locks button width via --cui-action-min-w until idle. Set UntoggleEndpoint (or AllowUntoggle: true for a local revert) to make a committed button reversible. Set Group to create a client-side mutex where committing one sibling reverts the previously committed one and restores it on server refusal. Pass Committed: true to match server-rendered state, or Disabled: true when locked.",
		Related: []string{"optimisticaction", "toggle", "switch", "segmented"},
		Symbols: []string{"ToggleAction", "ToggleActionConfig"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Reversible toggles",
				Description: "UntoggleEndpoint allows toggling on and off repeatedly, sending a POST in both directions and updating aria-pressed.",
				Demo:        exampleToggleActionReversible,
				Source:      []string{"exampleToggleActionReversible"},
			},
			{
				ID:          "mutex-group",
				Title:       "Mutually exclusive group",
				Description: "Sharing a Group name turns sibling ToggleActions into a mutex so committing one option automatically reverts the previous choice.",
				Demo:        exampleToggleActionMutex,
				Source:      []string{"exampleToggleActionMutex"},
			},
			{
				ID:          "rollback-and-disabled",
				Title:       "Rollback on server refusal and disabled state",
				Description: "A 422 refusal shakes the button, announces FailedText in a visually-hidden live region, and reverts aria-pressed to false; pass Disabled: true for locked toggles.",
				Demo:        exampleToggleActionRollbackAndDisabled,
				Source:      []string{"exampleToggleActionRollbackAndDisabled"},
			},
		},
	},
	"textfield": {
		Use:     "Use TextField for single-line text entry with built-in label, help text, required marker, and server error wiring. For other input types like email or URL, compose ui.FormField with ui.Control.",
		Notes:   "Name and Label are required. When ID is omitted, it derives from Name via Ctx's ID scope; set explicit IDs when two fields share a name on one page. Setting Error marks aria-invalid=\"true\" and lists the error ID before the help ID in aria-describedby so assistive tech announces the error first. Supports AutoComplete, MinLength, MaxLength, Disabled, and LabelHidden.",
		Related: []string{"formfield", "textarea", "passwordinput", "form"},
		Symbols: []string{"TextField", "TextFieldConfig", "FormField", "Control"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Help, required, server-error and disabled states",
				Description: "Compare a valid required field, a field carrying a server validation error, and a disabled field in one form. The browser checks the slug and the domain against their patterns, and the runtime's POST has the server check both again.",
				Demo:        exampleTextFieldStates,
				Source:      []string{"exampleTextFieldStates"},
			},
			{
				ID:          "label-hidden",
				Title:       "Visually hidden label with live submit",
				Description: "Set LabelHidden: true for compact inline inputs where the <label> stays available to screen readers while the field submits over RPC.",
				Demo:        exampleTextFieldLabelHidden,
				Source:      []string{"exampleTextFieldLabelHidden"},
			},
		},
	},
	"textarea": {
		Use:     "Use TextArea for multi-line prose, notes, or structured payloads such as JSON. Enable Autogrow when the box should expand and shrink with its content.",
		Notes:   "Name and Label are required; ID derives from Name via Ctx's ID scope and Rows defaults to 3. Autogrow: true disables manual drag-resizing and tracks line count automatically. Monospace: true applies the monospace font token, LabelHidden hides the label visually while preserving it for assistive tech, and JSON: true adds browser JSON syntax checks (setCustomValidity and aria-invalid) while leaving authoritative validation to the server.",
		Symbols: []string{"TextArea", "TextAreaConfig", "FormField"},
		Related: []string{"textfield", "form", "formfield", "jsonviewer"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Autogrow field with live submission",
				Description: "Add or remove lines to see the height grow and shrink, then submit to display the exact multiline text received by the server.",
				Demo:        exampleTextAreaAutogrowSubmit,
				Source:      []string{"exampleTextAreaAutogrowSubmit"},
			},
			{
				ID:          "scrolling",
				Title:       "Fixed height with vertical scrolling",
				Description: "Leave Autogrow off when a field should stay bounded by Rows. Longer text scrolls inside the box and keeps the vertical resize handle.",
				Demo:        exampleTextAreaScrolling,
				Source:      []string{"exampleTextAreaScrolling"},
			},
			{
				ID:          "json",
				Title:       "Monospace JSON validation",
				Description: "Combine Monospace and JSON for fixed-width editing with immediate browser validity feedback on malformed JSON.",
				Demo:        exampleTextAreaJSON,
				Source:      []string{"exampleTextAreaJSON"},
			},
			{
				ID:          "states",
				Title:       "Server validation and disabled state",
				Description: "Server errors stay visible until the next submit settles. Enter at least 20 characters and click Save summary to clear the error via the validation envelope, or shorten it and submit again to re-trigger it.",
				Demo:        exampleTextAreaErrorAndDisabled,
				Source:      []string{"exampleTextAreaErrorAndDisabled"},
			},
		},
	},
	"searchinput": {
		Use:     "Use SearchInput for search and filter fields that need a leading search icon, an inline clear button, and Escape-to-clear behavior. Pass Action to wrap it in a <search> landmark and GET form automatically.",
		Notes:   "Name and ID are required; Value prefills the field (e.g. from the URL query), Label sets its accessible aria-label (defaulting to the localized \"Search\"), Placeholder defaults to \"Search...\", and Method defaults to \"GET\" (GET or POST). The searchinput module reveals the clear button whenever the field is non-empty, clears and refocuses the input on click, clears on Escape (outside IME composition), and re-submits a plain GET form when clearing a query already present in the URL.",
		Symbols: []string{"SearchInput", "SearchInputConfig"},
		Related: []string{"searchresults", "globalsearch", "filtertoolbar", "textfield"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "GET form inside a <search> landmark",
				Description: "Setting Action wraps the field in <search><form method=\"GET\"> and restores Value from the URL query. Press Enter to filter on the server, then click Clear or press Escape to resubmit and reset.",
				RenderCtx:   exampleSearchInputGETForm,
				Source:      []string{"exampleSearchInputGETForm", "filterSearchGuideItems"},
			},
			{
				ID:          "standalone",
				Title:       "Standalone field with clear and refocus",
				Description: "Omit Action to place SearchInput inside an existing layout; click the clear button or press Escape to clear Value and keep focus in the input without navigating.",
				Demo:        exampleSearchInputStandalone,
				Source:      []string{"exampleSearchInputStandalone"},
			},
		},
	},
	"passwordinput": {
		Use:     "Use PasswordInput inside a FormField for sign-in, sign-up, and password-change forms that need a show/hide reveal toggle.",
		Notes:   "Name and either ID or Field.ID are required; pass Field from ui.FormField so labels, hints, required markers, and server errors stay wired. Always set Autocomplete to match the task: \"current-password\" for sign-in and \"new-password\" for registration or resets. Clicking Show/Hide switches type between password and text, swaps the button label and aria-label between Show password and Hide password, and keeps focus in the input while keeping spellcheck and autocapitalize disabled. Disabled disables both the input and its reveal button. CopyButton refuses to copy password inputs even while revealed.",
		Symbols: []string{"PasswordInput", "PasswordInputConfig", "FormField"},
		Related: []string{"onetimecode", "textfield", "formfield", "authcard"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Reveal toggle and autofill purpose",
				Description: "Pair current-password for existing credentials with new-password and MinLength for password updates; click Show on either field to toggle visibility without losing focus.",
				Demo:        examplePasswordInputAutofill,
				Source:      []string{"examplePasswordInputAutofill"},
			},
			{
				ID:          "states",
				Title:       "Server validation and disabled state",
				Description: "FormField owns the error message and flows Invalid onto the PasswordInput shell. Enter at least 12 characters and click Verify passphrase to clear the server error, or submit a shorter value to re-trigger it.",
				Demo:        examplePasswordInputStates,
				Source:      []string{"examplePasswordInputStates"},
			},
		},
	},
	"onetimecode": {
		Use:     "Use OneTimeCode inside a FormField for authenticator TOTP codes or SMS/email verification codes instead of a numeric input.",
		Notes:   "Field from ui.FormField is required. Defaults: Name \"code\", Digits 6, EnterKeyHint \"done\". Renders separate, tabbable, pasteable per-digit inputs backed by a canonical <input type=\"text\"> carrying autocomplete=\"one-time-code\", inputmode=\"numeric\", pattern=\"[0-9]{N}\", matching minlength/maxlength, and spellcheck=\"false\" — preserving leading zeros like 042819 and submitting natively even without JavaScript. Set GroupSize (e.g. 3 for 123 – 456 or 4 for 1234 – 5678) for visual grouping, or pass Value, Placeholder, and Disabled.",
		Symbols: []string{"OneTimeCode", "OneTimeCodeConfig", "FormField"},
		Related: []string{"passwordinput", "textfield", "formfield", "authcard"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "6-digit segmented code preserving leading zeros",
				Description: "Type digits (auto-advances across cells), Tab or arrow between cells, Backspace to step back, or paste 042819 (or 042-819) into any cell and submit — all cells sync into one code field with leading zeros intact.",
				Demo:        exampleOneTimeCodeVerify,
				Source:      []string{"exampleOneTimeCodeVerify"},
			},
			{
				ID:          "grouped-and-states",
				Title:       "Grouped digits, 8-digit recovery code, and disabled state",
				Description: "Set GroupSize to insert visual separators between digit groups (3–3 for TOTP, 4–4 for 8-digit recovery codes), or set Disabled when verification is locked.",
				Demo:        exampleOneTimeCodeEightDigits,
				Source:      []string{"exampleOneTimeCodeEightDigits"},
			},
		},
	},
	"numberfield": {
		Use:     "Use NumberField for typed numeric inputs that accept decimals, wide ranges, or direct keyboard entry with native constraint validation. Use NumberInput when touch-friendly steppers matter more than free-form decimals.",
		Notes:   "Name and Label are required; ID derives from Name via Ctx's ID scope. Min, Max, and Step are *float64 pointers so a zero bound (0.0) is emitted while nil omits the attribute. Non-negative fields (Min >= 0) automatically emit inputmode=\"numeric\" for integer steps or inputmode=\"decimal\" for fractional steps so mobile keyboards open on the numeric keypad (negative-capable fields leave inputmode unset so iOS keeps the minus key, unless set via ExtraAttrs). Native form submission blocks out-of-range or off-step values; pass Error to display server-side rejections with aria-invalid and aria-describedby. Supports Disabled and LabelHidden.",
		Symbols: []string{"NumberField", "NumberFieldConfig", "FormField", "Control"},
		Related: []string{"numberinput", "slider", "inputgroup", "form"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Native bounds and out-of-range submission",
				Description: "Enter a number above 100 or off the 0.5 step and submit to see native constraint validation block the request.",
				Demo:        exampleNumberFieldBounds,
				Source:      []string{"exampleNumberFieldBounds"},
			},
			{
				ID:          "states",
				Title:       "Server range validation and disabled state",
				Description: "Starts with a server-side range error. Enter a number between 1 and 50 and click Save seat limit to clear the error, or submit an out-of-range value to re-trigger it.",
				Demo:        exampleNumberFieldError,
				Source:      []string{"exampleNumberFieldError"},
			},
		},
	},
	"numberinput": {
		Use:     "Use NumberInput for small integer quantities adjusted with − and + buttons. Use NumberField for decimals or wide ranges, and Counter when the value lives only in a client signal rather than a form input.",
		Notes:   "Name and Label are required; Step defaults to 1. Both Min and Max are ints: leaving both 0 makes the field unbounded, otherwise Min applies even at 0 and Max applies when non-zero. Non-negative steppers (Min >= 0) automatically emit inputmode=\"numeric\" so mobile keyboards open on the digit keypad. The headless-controls module invokes native stepUp()/stepDown() so values clamp at both limits, stay aligned to Step, and emit real input and change events. Each stepper button keeps a 44px touch target.",
		Symbols: []string{"NumberInput", "NumberInputConfig"},
		Related: []string{"numberfield", "counter", "slider", "form"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Stepper behavior at both limits",
				Description: "Click − at 1 or step up to 5 and click + to verify both bounds clamp cleanly without producing an invalid value.",
				Demo:        exampleNumberInputBounds,
				Source:      []string{"exampleNumberInputBounds"},
			},
			{
				ID:          "step-and-states",
				Title:       "Custom step size, error state, and disabled stepper",
				Description: "Set Step: 5 to move in five-second increments from Min, pass Error to highlight the whole stepper control, or set Disabled to lock the input and both buttons.",
				Demo:        exampleNumberInputStepAndError,
				Source:      []string{"exampleNumberInputStepAndError"},
			},
		},
	},
	"inputgroup": {
		Use:     "Use InputGroup inside a FormField to attach decorative prefixes or suffixes (currency symbols, units, URL hosts) inside the input border.",
		Notes:   "Input is required; build it with ui.Control inside ui.FormField so label, hint, and error wiring stay intact. Prepend and Append render with aria-hidden=\"true\" and are never submitted — only the inner control's name=value reaches the server, so include the unit in the label or help text for screen-reader users.",
		Symbols: []string{"InputGroup", "InputGroupConfig", "FormField", "Control"},
		Related: []string{"formfield", "numberfield", "textfield", "form"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Labeled currency amount showing submitted payload",
				Description: "Submit the amount to confirm only the raw number is posted while the $ prefix and USD suffix remain purely visual.",
				Demo:        exampleInputGroupAmount,
				Source:      []string{"exampleInputGroupAmount"},
			},
			{
				ID:          "domain",
				Title:       "Fixed URL prefix, suffix, and disabled state",
				Description: "Wrap a text Control with Prepend and Append to capture only the editable subdomain segment, or disable the inner Control to mute the whole group.",
				Demo:        exampleInputGroupDomain,
				Source:      []string{"subdomainPattern", "exampleInputGroupDomain"},
			},
		},
	},
	"counter": {
		Use:     "Use Counter for client-side numeric adjustments stored in a signal with no server round-trip. Use NumberInput when the value must submit inside a form.",
		Notes:   "Either SignalName or Slice (*store.Slice[int]) is required; Slice wins and supplies both the signal name and the SSR initial value (seeded by the page via store.SeedFor when the slice is declared at package scope). Step defaults to 1 and must be positive, and Label sets the group's accessible aria-label. Pressing − or + emits data-cui-signal-inc, updating the counter and any sibling bound with interactive.BindText or Slice.Bind.",
		Related: []string{"numberinput", "animatedcounter", "toggle"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Named local signal with a live consumer",
				Description: "Use SignalName for a lightweight local counter starting at 0; any sibling bound with interactive.BindText mirrors changes immediately.",
				Demo:        exampleCounterLocalSignal,
				Source:      []string{"exampleCounterLocalSignal"},
			},
			{
				ID:          "seeded-store",
				Title:       "Seeded store slice with custom step",
				Description: "Declare a package-level store.Slice[int] and pass it with Ctx so SSR paints and seeds the starting count (4) and each press steps by Step: 2.",
				RenderCtx:   exampleCounterSeededStore,
				Source:      []string{"guideCounterSeats", "exampleCounterSeededStore"},
			},
		},
	},
}

func addSeat() render.HTML {
	button := ui.Button(ui.ButtonConfig{Label: "Add a seat"})
	count := html.Span(html.TextConfig{}, render.Text("0"))
	return ui.Cluster(ui.ClusterConfig{Align: ui.AlignCenter},
		interactive.IncLocal(button, "seats", 1),
		render.Text("Seats:"), interactive.BindText(count, "seats"),
	)
}

func exampleButtonVariants() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapSM},
		ui.Cluster(ui.ClusterConfig{},
			interactive.SetLocal(ui.Button(ui.ButtonConfig{Label: "Save draft", Variant: ui.ButtonPrimary}), "guide-btn-variant", "Primary (Save draft)"),
			interactive.SetLocal(ui.Button(ui.ButtonConfig{Label: "Duplicate", Variant: ui.ButtonSecondary}), "guide-btn-variant", "Secondary (Duplicate)"),
			interactive.SetLocal(ui.Button(ui.ButtonConfig{Label: "Preview", Variant: ui.ButtonGhost}), "guide-btn-variant", "Ghost (Preview)"),
			interactive.SetLocal(ui.Button(ui.ButtonConfig{Label: "Delete", Variant: ui.ButtonDanger}), "guide-btn-variant", "Danger (Delete)"),
		),
		html.Paragraph(html.TextConfig{},
			render.Text("Last clicked: "),
			interactive.BindText(html.Strong(html.TextConfig{}, render.Text("None yet")), "guide-btn-variant"),
		),
	)
}

func exampleButtonSizesAndDisabled() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapSM},
		ui.Cluster(ui.ClusterConfig{Align: ui.AlignCenter},
			interactive.IncLocal(ui.Button(ui.ButtonConfig{Label: "Small", Variant: ui.ButtonSecondary, Size: ui.ButtonSizeSmall}), "guide-btn-size-clicks", 1),
			interactive.IncLocal(ui.Button(ui.ButtonConfig{Label: "Default", Variant: ui.ButtonSecondary, Size: ui.ButtonSizeDefault}), "guide-btn-size-clicks", 1),
			interactive.IncLocal(ui.Button(ui.ButtonConfig{Label: "Large", Variant: ui.ButtonSecondary, Size: ui.ButtonSizeLarge}), "guide-btn-size-clicks", 1),
			ui.Button(ui.ButtonConfig{Label: "Disabled", Variant: ui.ButtonPrimary, Disabled: true}),
		),
		html.Paragraph(html.TextConfig{},
			render.Text("Active clicks: "),
			interactive.BindText(html.Strong(html.TextConfig{}, render.Text("0")), "guide-btn-size-clicks"),
		),
	)
}

func exampleButtonIconsAndShortcut() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapSM},
		ui.Cluster(ui.ClusterConfig{Align: ui.AlignCenter},
			interactive.SetLocal(ui.Button(ui.ButtonConfig{
				Label:   "New note",
				Icon:    "plus",
				Variant: ui.ButtonPrimary,
			}), "guide-btn-icon-state", "Created new note"),
			interactive.SetLocal(ui.Button(ui.ButtonConfig{
				Label:    "Delete item",
				Icon:     "trash",
				IconOnly: true,
				Variant:  ui.ButtonGhost,
			}), "guide-btn-icon-state", "Triggered icon-only Delete item"),
			interactive.SetLocal(ui.Button(ui.ButtonConfig{
				ID:       "guide-btn-shortcut-save",
				Label:    "Save",
				Icon:     "save",
				Shortcut: "Mod+Shift+S",
				Variant:  ui.ButtonSecondary,
			}), "guide-btn-icon-state", "Saved with shortcut"),
		),
		html.Paragraph(html.TextConfig{},
			render.Text("Action: "),
			interactive.BindText(html.Strong(html.TextConfig{}, render.Text("Waiting")), "guide-btn-icon-state"),
		),
	)
}

func exampleButtonSubmit() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapSM},
		ui.Form(ui.FormConfig{
			ID:         "guide-btn-submit-form",
			Action:     "/__gallery/demo-form?demo=button",
			HideSubmit: true,
			ExtraAttrs: interactive.Post("/__site/interactive/submit").
				OnSuccess(
					interactive.SetSignal("guide-btn-submit-result"),
					interactive.ResetForm(),
				).Attrs(),
		},
			ui.TextField(ui.TextFieldConfig{
				ID:          "guide-btn-submit-message",
				Name:        "message",
				Label:       "Status note",
				Placeholder: "Deploying v2.4",
				Required:    true,
			}),
			ui.Cluster(ui.ClusterConfig{},
				ui.Button(ui.ButtonConfig{Label: "Send", Type: "submit", Variant: ui.ButtonPrimary}),
				interactive.SetLocal(
					ui.Button(ui.ButtonConfig{Label: "Check locally", Variant: ui.ButtonSecondary}),
					"guide-btn-submit-result",
					"The Check locally button ran in the browser. Nothing was posted.",
				),
				ui.Button(ui.ButtonConfig{Label: "Reset", Type: "reset", Variant: ui.ButtonGhost}),
			),
		),
		html.Paragraph(html.TextConfig{},
			render.Text("Result: "),
			interactive.BindText(html.Span(html.TextConfig{}, render.Text("Not submitted yet")), "guide-btn-submit-result"),
		),
	)
}

func exampleLinkVariants() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapSM},
		html.Paragraph(html.TextConfig{},
			render.Text("Read the "),
			ui.Link(ui.LinkConfig{Href: "/docs/", Text: "framework documentation"}),
			render.Text(" for server-rendered routing and reactivity."),
		),
		ui.Cluster(ui.ClusterConfig{Align: ui.AlignCenter},
			ui.Link(ui.LinkConfig{Href: "/components/button", Text: "Button", Variant: ui.LinkTitle}),
			ui.Link(ui.LinkConfig{Href: "/components/form", Text: "Inspect form", Variant: ui.LinkAction}),
			ui.Link(ui.LinkConfig{Href: "/components/", Text: "View all components", Variant: ui.LinkMuted}),
		),
	)
}

func exampleLinkExternalAndButton() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		html.Paragraph(html.TextConfig{},
			render.Text("See the "),
			ui.Link(ui.LinkConfig{
				Href:     "https://pkg.go.dev/github.com/DonaldMurillo/gofastr/framework/ui#Link",
				Text:     "framework/ui Link reference",
				External: true,
			}),
			render.Text(" on pkg.go.dev (opens in a new tab with noopener noreferrer)."),
		),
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
				Icon:    "book-open",
			}),
			ui.LinkButton(ui.LinkButtonConfig{
				Label:    "Go package reference",
				Href:     "https://pkg.go.dev/github.com/DonaldMurillo/gofastr/framework/ui",
				Variant:  ui.ButtonGhost,
				Icon:     "external-link",
				External: true,
			}),
		),
	)
}

func exampleCopyButtonWithFeedback() render.HTML {
	return ui.Cluster(ui.ClusterConfig{Align: ui.AlignCenter},
		html.Code(html.TextConfig{ID: "guide-copy-cmd"}, render.Text("go run ./cmd/gofastr dev")),
		ui.CopyButton(ui.CopyButtonConfig{
			ID:           "guide-copy-cmd-btn",
			Target:       "guide-copy-cmd",
			Label:        "Copy command",
			CopiedLabel:  "Copied",
			FailedLabel:  "Clipboard blocked",
			AnnounceText: "Copied command to clipboard",
			ToastOnCopy:  true,
			ToastTitle:   "Copied command",
			ToastBody:    "go run ./cmd/gofastr dev",
		}),
	)
}

func exampleCopyButtonVariants() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		ui.Cluster(ui.ClusterConfig{Align: ui.AlignCenter},
			html.Code(html.TextConfig{ID: "guide-copy-token"}, render.Text("gfr_live_9f4c2a")),
			ui.CopyButton(ui.CopyButtonConfig{
				ID:        "guide-copy-inline-btn",
				Target:    "guide-copy-token",
				IconOnly:  true,
				Icon:      "copy",
				Inline:    true,
				AriaLabel: "Copy API key prefix",
			}),
		),
		ui.Cluster(ui.ClusterConfig{Align: ui.AlignCenter},
			html.Code(html.TextConfig{ID: "guide-copy-url"}, render.Text("https://example.com/share/8f3a")),
			ui.CopyButton(ui.CopyButtonConfig{
				ID:          "guide-copy-ghost-btn",
				Target:      "guide-copy-url",
				Label:       "Copy link",
				Icon:        "link",
				Ghost:       true,
				FailedLabel: "Copy denied",
			}),
		),
		ui.Grid(ui.GridConfig{Min: "10rem", Gap: ui.GapSM, Fill: true},
			ui.CopyButton(ui.CopyButtonConfig{
				ID:        "guide-copy-tile-btn",
				Target:    "guide-copy-token",
				Label:     "gfr_live_9f4c2a",
				Icon:      "key",
				Tile:      true,
				AriaLabel: "Copy API key tile",
			}),
		),
	)
}

func toolbarToggleButton(label, icon, signal string) render.HTML {
	btn := ui.Button(ui.ButtonConfig{
		Label:      label,
		Icon:       icon,
		IconOnly:   true,
		Variant:    ui.ButtonGhost,
		ExtraAttrs: html.Attrs{"aria-pressed": "false"},
	})
	return interactive.ToggleLocal(interactive.BindAttr(btn, signal, "aria-pressed"), signal)
}

// toolbarDone stands in for a server action: the row posts and a toast
// reports it, so trying a menu never leaves the page.
func toolbarDone(toast string) *interactive.Action {
	action := interactive.Post("/__site/toggle/noop").OnSuccessToast(toast)
	return &action
}

func exampleToolbarGrouped() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapSM},
		ui.Toolbar(ui.ToolbarConfig{
			ID:          "guide-toolbar-editor",
			Label:       "Formatting actions",
			Collapsible: true,
			Groups: []ui.ToolbarGroup{
				{
					Label: "Text style",
					Pin:   true,
					Children: []render.HTML{
						toolbarToggleButton("Bold", "bold", "guide-toolbar-bold"),
						toolbarToggleButton("Italic", "italic", "guide-toolbar-italic"),
						toolbarToggleButton("Underline", "underline", "guide-toolbar-underline"),
					},
				},
				{
					Label: "Insert",
					Children: []render.HTML{
						ui.Menu(ui.MenuConfig{
							ID:    "guide-toolbar-insert",
							Label: "Insert",
							// The glyph alone, named by its Label, so Insert fits beside
							// Text style on a phone.
							TriggerHTML: ui.Icon("plus", ui.IconConfig{Size: "18", AriaLabel: "Insert"}),
							Items: []ui.MenuItem{
								{Label: "Copy Markdown snippet", Icon: ui.Icon("code", ui.IconConfig{Size: "16"}), Copy: &ui.MenuCopy{Target: "guide-toolbar-snippet", Toast: "Copied Markdown"}},
								{Separator: true},
								{Label: "Code block", Icon: ui.Icon("code", ui.IconConfig{Size: "16"}), Do: toolbarDone("Code block added")},
								{Label: "Link", Icon: ui.Icon("link", ui.IconConfig{Size: "16"}), Do: toolbarDone("Link added")},
							},
						}),
					},
				},
				{
					Label: "Copy and export",
					Children: []render.HTML{
						ui.CopyButton(ui.CopyButtonConfig{
							Target:      "guide-toolbar-snippet",
							Label:       "Copy snippet",
							Icon:        "copy",
							Ghost:       true,
							ToastOnCopy: true,
							ToastTitle:  "Copied snippet",
						}),
						ui.Menu(ui.MenuConfig{
							ID:       "guide-toolbar-more",
							Label:    "Export",
							Position: ui.MenuBottomEnd,
							Items: []ui.MenuItem{
								{Label: "Formats", Children: []ui.MenuItem{
									{Label: "Copy Markdown", Copy: &ui.MenuCopy{Target: "guide-toolbar-snippet", Toast: "Copied Markdown"}},
									{Separator: true},
									{Label: "HTML", Do: toolbarDone("Exported as HTML")},
								}},
								{Separator: true},
								{Label: "Export every page", Do: toolbarDone("Exported every page")},
							},
						}),
					},
				},
			},
		}),
		ui.Cluster(ui.ClusterConfig{Gap: ui.GapMD},
			ui.Muted(render.Text("Bold: "), interactive.BindText(html.Strong(html.TextConfig{}, render.Text("false")), "guide-toolbar-bold")),
			ui.Muted(render.Text("Italic: "), interactive.BindText(html.Strong(html.TextConfig{}, render.Text("false")), "guide-toolbar-italic")),
			ui.Muted(render.Text("Underline: "), interactive.BindText(html.Strong(html.TextConfig{}, render.Text("false")), "guide-toolbar-underline")),
		),
		ui.Muted(render.Text("Snippet: "), html.Code(html.TextConfig{ID: "guide-toolbar-snippet"}, render.Text("**GoFastr** _toolbar_"))),
	)
}

func exampleToolbarPlainBetween() render.HTML {
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Outlined: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapSM},
			ui.Toolbar(ui.ToolbarConfig{
				ID:          "guide-toolbar-plain",
				Label:       "Document actions",
				Plain:       true,
				Align:       "between",
				Collapsible: true,
				Groups: []ui.ToolbarGroup{
					{
						Label: "Publish",
						Pin:   true,
						Children: []render.HTML{
							interactive.SetLocal(ui.Button(ui.ButtonConfig{Label: "Save draft", Variant: ui.ButtonSecondary, Size: ui.ButtonSizeSmall}), "guide-toolbar-doc", "Draft saved"),
							interactive.SetLocal(ui.Button(ui.ButtonConfig{Label: "Publish", Variant: ui.ButtonPrimary, Size: ui.ButtonSizeSmall}), "guide-toolbar-doc", "Published"),
						},
					},
					{
						Label: "Destinations",
						Children: []render.HTML{
							ui.LinkButton(ui.LinkButtonConfig{Label: "Components", Href: "/components/", Variant: ui.ButtonGhost, Size: ui.ButtonSizeSmall}),
							ui.LinkButton(ui.LinkButtonConfig{Label: "Docs", Href: "/docs/", Variant: ui.ButtonGhost, Size: ui.ButtonSizeSmall}),
						},
					},
					{
						Label: "Options",
						Children: []render.HTML{
							ui.Menu(ui.MenuConfig{
								ID:       "guide-toolbar-doc-menu",
								Label:    "Options",
								Position: ui.MenuBottomEnd,
								Items: []ui.MenuItem{
									{Label: "Copy document slug", Copy: &ui.MenuCopy{Target: "guide-toolbar-doc-slug", Toast: "Copied slug"}},
									{Label: "Duplicate document", Do: toolbarDone("Document duplicated")},
									{Separator: true},
									{Label: "Archive document", Danger: true, Disabled: true},
								},
							}),
						},
					},
				},
			}),
			ui.Cluster(ui.ClusterConfig{Gap: ui.GapMD},
				html.Paragraph(html.TextConfig{},
					render.Text("Document: "),
					interactive.BindText(html.Strong(html.TextConfig{}, render.Text("Unpublished")), "guide-toolbar-doc"),
				),
				ui.Muted(html.Code(html.TextConfig{ID: "guide-toolbar-doc-slug"}, render.Text("/components/toolbar"))),
			),
		),
	)
}

func exampleActionListMixed() render.HTML {
	notify := interactive.Post("/__site/toast/push")
	archive := interactive.Post("/__site/toggle/noop").
		WithConfirmDialog(interactive.Confirm{
			Title:   "Archive draft?",
			Message: "This demo sends a 204 POST and shows a confirmation toast.",
			Accept:  "Archive",
			Danger:  true,
		}).
		OnSuccessToast("Draft archived")

	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadSM, Outlined: true},
		ui.ActionList(ui.ActionListConfig{
			ID:    "guide-actionlist-panel",
			Label: "Workspace actions",
			Items: []ui.ActionListItem{
				{Label: "Component catalog", Description: "Browse all styled framework/ui components", Href: "/components/", Icon: "grid"},
				{Label: "Documentation", Description: "Architecture guides and runtime contracts", Href: "/docs/", Icon: "book-open"},
				{Label: "Send test notification", Icon: "bell", Action: &notify},
				{Separator: true},
				{Label: "Export audit CSV", Description: "Requires workspace owner role", Href: "/export", Icon: "download", Disabled: true},
				{Label: "Archive draft", Icon: "archive", Danger: true, Action: &archive},
			},
		}),
	)
}

func exampleActionListAccountPanel() render.HTML {
	signOut := interactive.Post("/__site/toggle/noop").
		WithConfirmDialog(interactive.Confirm{
			Title:   "Sign out?",
			Message: "Demo confirmation: sends a 204 POST and shows a toast.",
			Accept:  "Sign out",
			Danger:  true,
		}).
		OnSuccessToast("Signed out")

	panel := ui.Stack(ui.StackConfig{Gap: ui.GapSM},
		ui.Stack(ui.StackConfig{Gap: ui.GapXS},
			html.Strong(html.TextConfig{}, render.Text("Ada Lovelace")),
			ui.Muted(render.Text("ada@gofastr.dev")),
		),
		ui.ThemeToggle(ui.ThemeToggleConfig{Variant: ui.ThemeTogglePill, Fill: true}),
		ui.Divider(ui.DividerConfig{}),
		ui.ActionList(ui.ActionListConfig{
			ID:    "guide-actionlist-account",
			Label: "Account",
			Items: []ui.ActionListItem{
				{Label: "Button guide", Href: "/components/button", Icon: "settings"},
				{Label: "pkg.go.dev", Href: "https://pkg.go.dev/github.com/DonaldMurillo/gofastr/framework/ui#ActionList", External: true, Icon: "external-link"},
				{Separator: true},
				{Label: "Sign out", Icon: "log-out", Danger: true, Action: &signOut},
			},
		}),
	)

	return ui.Dropdown(ui.DropdownConfig{
		ID:      "guide-actionlist-dropdown",
		Label:   "Account menu",
		Avatar:  &ui.AvatarConfig{Name: "Ada Lovelace"},
		Content: panel,
	})
}

func exampleShortcutHintBound() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapSM},
		ui.Cluster(ui.ClusterConfig{Align: ui.AlignCenter},
			interactive.IncLocal(ui.Button(ui.ButtonConfig{
				ID:      "guide-shortcut-ping",
				Label:   "Ping counter",
				Variant: ui.ButtonSecondary,
			}), "guide-shortcut-hits", 1),
			ui.ShortcutHint(ui.ShortcutHintConfig{
				ID:          "guide-shortcut-hint",
				Chord:       "Mod+Shift+K",
				BindTarget:  "#guide-shortcut-ping",
				SROnlyLabel: "Mod Shift K to ping counter",
				AlwaysShow:  true,
			}),
		),
		html.Paragraph(html.TextConfig{},
			render.Text("Triggered count: "),
			interactive.BindText(html.Strong(html.TextConfig{}, render.Text("0")), "guide-shortcut-hits"),
		),
	)
}

func exampleShortcutHintOnButton() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapSM},
		ui.Cluster(ui.ClusterConfig{Align: ui.AlignCenter},
			interactive.SetLocal(ui.Button(ui.ButtonConfig{
				ID:       "guide-shortcut-refresh",
				Label:    "Load latest",
				Icon:     "refresh-cw",
				Shortcut: "Alt+L",
				Variant:  ui.ButtonPrimary,
			}), "guide-shortcut-status", "Latest loaded"),
			interactive.SetLocal(ui.Button(ui.ButtonConfig{
				ID:      "guide-shortcut-reset",
				Label:   "Reset",
				Variant: ui.ButtonGhost,
			}), "guide-shortcut-status", "Idle"),
		),
		html.Paragraph(html.TextConfig{},
			render.Text("Status: "),
			interactive.BindText(html.Strong(html.TextConfig{}, render.Text("Idle")), "guide-shortcut-status"),
		),
	)
}

func exampleShortcutHintChords() render.HTML {
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Outlined: true},
		ui.ShortcutList(context.Background(), []ui.ShortcutItem{
			{Chord: "Mod+K", Label: "Open command search"},
			{Chord: "Alt+L", Label: "Load latest"},
			{Chord: "Mod+Shift+Enter", Label: "Publish and close"},
			{Chord: "Esc", Label: "Dismiss active dialog"},
			{Chord: "Up", Label: "Previous result"},
			{Chord: "?", Label: "Open keyboard shortcuts"},
		}),
	)
}

func exampleKbdVsShortcutHint() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		html.Paragraph(html.TextConfig{},
			render.Text("In prose, name keys with html.Kbd: press "),
			html.Kbd(html.TextConfig{}, render.Text("Tab")),
			render.Text(" to move focus, "),
			html.Kbd(html.TextConfig{}, render.Text("Enter")),
			render.Text(" to activate the focused control, or "),
			html.Kbd(html.TextConfig{}, render.Text("Esc")),
			render.Text(" to close an open dialog."),
		),
		ui.Cluster(ui.ClusterConfig{Align: ui.AlignCenter},
			interactive.ToggleLocal(ui.Button(ui.ButtonConfig{
				ID:      "guide-kbd-toggle",
				Label:   "Toggle preview flag",
				Variant: ui.ButtonSecondary,
			}), "guide-kbd-flag"),
			ui.ShortcutHint(ui.ShortcutHintConfig{
				ID:         "guide-kbd-hint",
				Chord:      "Alt+T",
				BindTarget: "#guide-kbd-toggle",
				AlwaysShow: true,
			}),
			html.Span(html.TextConfig{},
				render.Text("Flag: "),
				interactive.BindText(html.Strong(html.TextConfig{}, render.Text("false")), "guide-kbd-flag"),
			),
		),
	)
}

func exampleKbdNested() render.HTML {
	chord := html.Kbd(html.TextConfig{ID: "guide-kbd-chord"},
		html.Kbd(html.TextConfig{}, render.Text("Ctrl")),
		render.Text(" + "),
		html.Kbd(html.TextConfig{}, render.Text("Shift")),
		render.Text(" + "),
		html.Kbd(html.TextConfig{}, render.Text("R")),
	)
	seq := html.Kbd(html.TextConfig{},
		html.Kbd(html.TextConfig{}, render.Text("g")),
		render.Text(" "),
		html.Kbd(html.TextConfig{}, render.Text("i")),
	)
	menu := html.Kbd(html.TextConfig{},
		html.Kbd(html.TextConfig{}, render.Text("File")),
		render.Text(" → "),
		html.Kbd(html.TextConfig{}, render.Text("Export")),
		render.Text(" → "),
		html.Kbd(html.TextConfig{}, render.Text("CSV")),
	)
	return ui.Stack(ui.StackConfig{Gap: ui.GapSM, TrimMargins: true},
		html.Paragraph(html.TextConfig{}, render.Text("Hard reload chord: "), chord),
		html.Paragraph(html.TextConfig{}, render.Text("Two-key sequence (go to inbox): "), seq),
		html.Paragraph(html.TextConfig{}, render.Text("Menu navigation path: "), menu),
	)
}

func exampleOptimisticActionOutcomes() render.HTML {
	return ui.Cluster(ui.ClusterConfig{},
		ui.OptimisticAction(ui.OptimisticActionConfig{
			ID:           "guide-opt-ok",
			Endpoint:     "/__site/optimistic/edit/ok",
			IdleLabel:    "Approve",
			SuccessLabel: "Approved",
			IdleIcon:     ui.Icon("check", ui.IconConfig{Size: "16"}),
			SuccessIcon:  ui.Icon("check-circle", ui.IconConfig{Size: "16"}),
			Variant:      ui.ButtonPrimary,
		}),
		ui.OptimisticAction(ui.OptimisticActionConfig{
			ID:           "guide-opt-slow",
			Endpoint:     "/__site/optimistic/slow",
			IdleLabel:    "Publish (slow)",
			SuccessLabel: "Published",
			IdleIcon:     ui.Icon("upload", ui.IconConfig{Size: "16"}),
			SuccessIcon:  ui.Icon("check", ui.IconConfig{Size: "16"}),
			Variant:      ui.ButtonSecondary,
		}),
		ui.OptimisticAction(ui.OptimisticActionConfig{
			ID:           "guide-opt-fail",
			Endpoint:     "/__site/optimistic/fail",
			IdleLabel:    "Sync (fails 422)",
			SuccessLabel: "Synced",
			IdleIcon:     ui.Icon("refresh-cw", ui.IconConfig{Size: "16"}),
			SuccessIcon:  ui.Icon("check", ui.IconConfig{Size: "16"}),
			FailedText:   "Sync failed and was reverted.",
			Variant:      ui.ButtonDanger,
		}),
	)
}

func exampleOptimisticActionVariants() render.HTML {
	return ui.Cluster(ui.ClusterConfig{Align: ui.AlignCenter},
		ui.OptimisticAction(ui.OptimisticActionConfig{
			ID:           "guide-opt-ack",
			Endpoint:     "/__site/optimistic/edit/ok",
			IdleLabel:    "Acknowledge",
			SuccessLabel: "Acknowledged",
			Variant:      ui.ButtonSecondary,
			Size:         ui.ButtonSizeSmall,
		}),
		ui.OptimisticAction(ui.OptimisticActionConfig{
			ID:           "guide-opt-delete",
			Endpoint:     "/__site/optimistic/edit/ok",
			Method:       "DELETE",
			IdleLabel:    "Dismiss alert",
			SuccessLabel: "Dismissed",
			Variant:      ui.ButtonGhost,
		}),
		ui.OptimisticAction(ui.OptimisticActionConfig{
			ID:           "guide-opt-disabled",
			Endpoint:     "/__site/optimistic/edit/ok",
			IdleLabel:    "Archive (locked)",
			SuccessLabel: "Archived",
			Variant:      ui.ButtonSecondary,
			Disabled:     true,
		}),
	)
}

func exampleToggleActionReversible() render.HTML {
	return ui.Cluster(ui.ClusterConfig{},
		ui.ToggleAction(ui.ToggleActionConfig{
			ID:               "guide-toggle-bookmark",
			Endpoint:         "/__site/toggle/noop",
			UntoggleEndpoint: "/__site/toggle/noop",
			IdleLabel:        "Bookmark",
			CommittedLabel:   "Bookmarked",
			IdleIcon:         ui.Icon("bookmark", ui.IconConfig{Size: "16"}),
			CommittedIcon:    ui.Icon("check", ui.IconConfig{Size: "16"}),
			Variant:          ui.ButtonSecondary,
		}),
		ui.ToggleAction(ui.ToggleActionConfig{
			ID:               "guide-toggle-star",
			Endpoint:         "/__site/toggle/noop",
			UntoggleEndpoint: "/__site/toggle/noop",
			IdleLabel:        "Star",
			CommittedLabel:   "Starred",
			IdleIcon:         ui.Icon("star", ui.IconConfig{Size: "16"}),
			CommittedIcon:    ui.Icon("check", ui.IconConfig{Size: "16"}),
			Committed:        true,
			Variant:          ui.ButtonSecondary,
		}),
	)
}

func exampleToggleActionMutex() render.HTML {
	return ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM},
		ui.ToggleAction(ui.ToggleActionConfig{
			ID:             "guide-toggle-digest-daily",
			Endpoint:       "/__site/toggle/noop",
			IdleLabel:      "Daily",
			CommittedLabel: "Daily (active)",
			Group:          "guide-digest-freq",
			Committed:      true,
			Variant:        ui.ButtonSecondary,
		}),
		ui.ToggleAction(ui.ToggleActionConfig{
			ID:             "guide-toggle-digest-weekly",
			Endpoint:       "/__site/toggle/noop",
			IdleLabel:      "Weekly",
			CommittedLabel: "Weekly (active)",
			Group:          "guide-digest-freq",
			Variant:        ui.ButtonSecondary,
		}),
		ui.ToggleAction(ui.ToggleActionConfig{
			ID:             "guide-toggle-digest-paused",
			Endpoint:       "/__site/toggle/noop",
			IdleLabel:      "Paused",
			CommittedLabel: "Paused (active)",
			Group:          "guide-digest-freq",
			Variant:        ui.ButtonSecondary,
		}),
	)
}

func exampleToggleActionRollbackAndDisabled() render.HTML {
	return ui.Cluster(ui.ClusterConfig{},
		ui.ToggleAction(ui.ToggleActionConfig{
			ID:             "guide-toggle-fail",
			Endpoint:       "/__site/optimistic/fail",
			IdleLabel:      "Watch (fails 422)",
			CommittedLabel: "Watching",
			IdleIcon:       ui.Icon("bell", ui.IconConfig{Size: "16"}),
			CommittedIcon:  ui.Icon("check", ui.IconConfig{Size: "16"}),
			FailedText:     "Could not update watch preference.",
			Variant:        ui.ButtonSecondary,
		}),
		ui.ToggleAction(ui.ToggleActionConfig{
			ID:             "guide-toggle-disabled",
			Endpoint:       "/__site/toggle/noop",
			IdleLabel:      "Pin (locked)",
			CommittedLabel: "Pinned",
			Variant:        ui.ButtonSecondary,
			Disabled:       true,
		}),
	)
}

func exampleTextFieldStates() render.HTML {
	return ui.Form(ui.FormConfig{
		ID:          "guide-tf-form",
		Action:      "/__gallery/demo-form?demo=textfield",
		SubmitLabel: "Validate and save",
		ExtraAttrs: interactive.Post("/__site/textfield/workspace").
			OnSuccessToast("Workspace fields accepted").Attrs(),
	},
		ui.TextField(ui.TextFieldConfig{
			ID:           "guide-tf-slug",
			Name:         "workspace_slug",
			Label:        "Workspace slug",
			Value:        "acme-ops",
			Help:         "Lowercase letters and hyphens only (3 to 32 characters).",
			Required:     true,
			MinLength:    3,
			MaxLength:    32,
			AutoComplete: "off",
			ExtraAttrs: html.Attrs{
				"pattern": "[a-z]+(?:-[a-z]+)*",
				"title":   "Use lowercase letters, with single hyphens between words",
			},
		}),
		ui.TextField(ui.TextFieldConfig{
			ID:       "guide-tf-domain",
			Name:     "custom_domain",
			Label:    "Custom domain",
			Value:    "bad domain",
			Help:     "Point a CNAME record before verifying.",
			Error:    "Must be a valid hostname without spaces.",
			Required: true,
			ExtraAttrs: html.Attrs{
				"pattern": "(?:[a-z0-9]+(?:-+[a-z0-9]+)*[.])+[a-z]{2,}",
				"title":   "Use a hostname such as app.example.com",
			},
		}),
		ui.TextField(ui.TextFieldConfig{
			ID:       "guide-tf-region",
			Name:     "region",
			Label:    "Region",
			Value:    "us-east-1",
			Help:     "Assigned when the workspace is created.",
			Disabled: true,
		}),
	)
}

func exampleTextFieldLabelHidden() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapSM},
		ui.Form(ui.FormConfig{
			ID:          "guide-tf-quick-form",
			Action:      "/__gallery/demo-form?demo=textfield",
			SubmitLabel: "Send note",
			ExtraAttrs: interactive.Post("/__site/interactive/submit").
				OnSuccess(interactive.SetSignal("guide-tf-reply")).Attrs(),
		},
			ui.TextField(ui.TextFieldConfig{
				ID:          "guide-tf-note",
				Name:        "message",
				Label:       "Quick status note",
				Placeholder: "Type a short status note...",
				Required:    true,
				MaxLength:   80,
				LabelHidden: true,
			}),
		),
		html.Paragraph(html.TextConfig{},
			render.Text("Server reply: "),
			interactive.BindText(html.Strong(html.TextConfig{}, render.Text("Waiting for submit")), "guide-tf-reply"),
		),
	)
}

func exampleTextAreaAutogrowSubmit() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapSM},
		ui.Form(ui.FormConfig{
			ID:          "guide-ta-form",
			Action:      "/__gallery/demo-form?demo=textarea",
			SubmitLabel: "Post note",
			ExtraAttrs: interactive.Post("/__site/interactive/submit").
				OnSuccess(interactive.SetSignal("guide-ta-result")).Attrs(),
		},
			ui.TextArea(ui.TextAreaConfig{
				ID:       "guide-ta-message",
				Name:     "message",
				Label:    "Release note",
				Value:    "First line of notes.\nAdd more lines to grow the box.",
				Rows:     2,
				Autogrow: true,
				Required: true,
				Help:     "Height expands and shrinks automatically as you type or delete lines.",
			}),
		),
		html.Paragraph(html.TextConfig{},
			render.Text("Submitted: "),
			interactive.BindText(html.Span(html.TextConfig{}, render.Text("Nothing submitted yet")), "guide-ta-result"),
		),
	)
}

func exampleTextAreaScrolling() render.HTML {
	const logExcerpt = "09:14:02 UTC  build: compiled 14 packages in 1.8s\n" +
		"09:14:04 UTC  migrate: 0 pending migrations\n" +
		"09:14:05 UTC  health: /healthz returned 200 OK\n" +
		"09:14:06 UTC  canary: routed 10% traffic to rev-482\n" +
		"09:14:18 UTC  metrics: p95 latency 18ms, error rate 0.00%\n" +
		"09:14:32 UTC  canary: routed 50% traffic to rev-482\n" +
		"09:14:49 UTC  metrics: p95 latency 19ms, error rate 0.00%\n" +
		"09:15:01 UTC  promote: 100% traffic on rev-482\n" +
		"09:15:03 UTC  cleanup: drained rev-481 in 1.4s\n" +
		"09:15:04 UTC  done: deploy rev-482 complete"
	return ui.TextArea(ui.TextAreaConfig{
		ID:        "guide-ta-scroll",
		Name:      "deploy_log",
		Label:     "Deploy log excerpt",
		Value:     logExcerpt,
		Rows:      4,
		Monospace: true,
		Help:      "Bounded to 4 rows with internal vertical scrolling and manual drag-resize.",
	})
}

func exampleTextAreaJSON() render.HTML {
	return ui.Form(ui.FormConfig{
		ID:          "guide-ta-json-form",
		Action:      "/__gallery/demo-form?demo=textarea",
		SubmitLabel: "Check JSON",
		ExtraAttrs: interactive.Post("/__site/toggle/noop").
			OnSuccessToast("Valid JSON payload").Attrs(),
	},
		ui.TextArea(ui.TextAreaConfig{
			ID:        "guide-ta-json",
			Name:      "webhook_payload",
			Label:     "Webhook payload",
			Value:     "{\n  \"event\": \"invoice.paid\"\n}",
			Rows:      4,
			Monospace: true,
			JSON:      true,
			Help:      "Break a brace or quote to trigger browser JSON validity.",
		}),
	)
}

func exampleTextAreaErrorAndDisabled() render.HTML {
	return ui.Form(ui.FormConfig{
		ID:          "guide-ta-states-form",
		Action:      "/__gallery/demo-form?demo=textarea",
		SubmitLabel: "Save summary",
		ExtraAttrs: interactive.Post("/__site/textarea/summary").
			OnSuccessToast("Incident summary saved").Attrs(),
	},
		ui.TextArea(ui.TextAreaConfig{
			ID:       "guide-ta-error",
			Name:     "incident_summary",
			Label:    "Incident summary",
			Value:    "Too brief.",
			Rows:     3,
			Required: true,
			Help:     "Include impact, root cause, and mitigation steps (at least 20 characters).",
			Error:    "Must be at least 20 characters.",
		}),
		ui.TextArea(ui.TextAreaConfig{
			ID:       "guide-ta-disabled",
			Name:     "audit_snapshot",
			Label:    "Signed audit note",
			Value:    "Locked after Q4 compliance sign-off.",
			Rows:     2,
			Help:     "Archived notes cannot be edited.",
			Disabled: true,
		}),
	)
}

func exampleSearchInputStandalone() render.HTML {
	return ui.SearchInput(ui.SearchInputConfig{
		ID:          "guide-search-standalone",
		Name:        "filter",
		Value:       "button",
		Label:       "Quick filter",
		Placeholder: "Filter items…",
	})
}

func exampleSearchInputGETForm(ctx context.Context) render.HTML {
	q := strings.TrimSpace(app.QueryFromContext(ctx).Get("q"))
	matches := filterSearchGuideItems(q)
	summary := fmt.Sprintf("Showing all %d inputs", len(matches))
	if q != "" {
		summary = fmt.Sprintf("Showing %d matches for %q", len(matches), q)
	}
	chips := make([]render.HTML, 0, len(matches))
	for _, name := range matches {
		chips = append(chips, ui.Tag(ui.TagConfig{Label: name}))
	}
	if len(chips) == 0 {
		chips = append(chips, html.Span(html.TextConfig{}, render.Text("No matching inputs. Clear the search box to reset.")))
	}
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapSM},
			ui.SearchInput(ui.SearchInputConfig{
				ID:          "guide-search-get",
				Name:        "q",
				Value:       q,
				Label:       "Search input components",
				Action:      "/components/searchinput",
				Placeholder: "Filter inputs (e.g. text, password, number)…",
			}),
			html.Paragraph(html.TextConfig{ExtraAttrs: html.Attrs{"id": "guide-search-summary"}}, render.Text(summary)),
			ui.Cluster(ui.ClusterConfig{}, chips...),
		),
	)
}

func filterSearchGuideItems(query string) []string {
	all := []string{"TextField", "Textarea", "SearchInput", "PasswordInput", "OneTimeCode", "NumberInput"}
	if query == "" {
		return all
	}
	needle := strings.ToLower(query)
	var out []string
	for _, name := range all {
		if strings.Contains(strings.ToLower(name), needle) {
			out = append(out, name)
		}
	}
	return out
}

func examplePasswordInputAutofill() render.HTML {
	return ui.Form(ui.FormConfig{
		ID:          "guide-pw-form",
		Action:      "/__gallery/demo-form?demo=passwordinput",
		SubmitLabel: "Update password",
		ExtraAttrs: interactive.Post("/__site/toggle/noop").
			OnSuccessToast("Password form submitted").Attrs(),
	},
		ui.FormField(ui.FormFieldConfig{
			Label:    "Current password",
			For:      "guide-pw-current",
			Required: true,
			Help:     "Sets autocomplete=\"current-password\" for sign-in autofill.",
			Input: func(c headless.FieldControl) render.HTML {
				return ui.PasswordInput(ui.PasswordInputConfig{
					Name:         "current_password",
					Field:        c,
					Autocomplete: "current-password",
					EnterKeyHint: "next",
				})
			},
		}),
		ui.FormField(ui.FormFieldConfig{
			Label:    "New password",
			For:      "guide-pw-new",
			Required: true,
			Help:     "Sets autocomplete=\"new-password\" and MinLength: 12 for password generation.",
			Input: func(c headless.FieldControl) render.HTML {
				return ui.PasswordInput(ui.PasswordInputConfig{
					Name:         "new_password",
					Field:        c,
					Autocomplete: "new-password",
					MinLength:    12,
					EnterKeyHint: "done",
				})
			},
		}),
	)
}

func examplePasswordInputStates() render.HTML {
	return ui.Form(ui.FormConfig{
		ID:          "guide-pw-states-form",
		Action:      "/__gallery/demo-form?demo=passwordinput",
		SubmitLabel: "Verify passphrase",
		ExtraAttrs: interactive.Post("/__site/password/check").
			OnSuccessToast("Passphrase accepted").Attrs(),
	},
		ui.FormField(ui.FormFieldConfig{
			Label:    "Vault passphrase",
			For:      "guide-pw-vault",
			Required: true,
			Help:     "Use at least 12 characters.",
			Error:    "Must be at least 12 characters.",
			Input: func(c headless.FieldControl) render.HTML {
				return ui.PasswordInput(ui.PasswordInputConfig{
					Name:         "passphrase",
					Field:        c,
					Autocomplete: "new-password",
					Placeholder:  "Enter at least 12 characters…",
				})
			},
		}),
		ui.FormField(ui.FormFieldConfig{
			Label: "Recovery key (locked)",
			For:   "guide-pw-disabled",
			Help:  "Managed by your workspace hardware key policy.",
			Input: func(c headless.FieldControl) render.HTML {
				return ui.PasswordInput(ui.PasswordInputConfig{
					Name:        "recovery_key",
					Field:       c,
					Placeholder: "Managed by SSO policy",
					Disabled:    true,
				})
			},
		}),
	)
}

func exampleOneTimeCodeVerify() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapSM},
		ui.Form(ui.FormConfig{
			ID:          "guide-otp-form",
			Action:      "/__gallery/demo-form?demo=onetimecode",
			SubmitLabel: "Verify code",
			ExtraAttrs: interactive.Post("/__site/onetimecode/verify").
				OnSuccess(interactive.SetSignal("guide-otp-result")).Attrs(),
		},
			ui.FormField(ui.FormFieldConfig{
				Label:    "Verification code",
				For:      "guide-otp-code",
				Required: true,
				Help:     "Try pasting 042819 — leading zeros stay intact and non-digits fail validation.",
				Input: func(c headless.FieldControl) render.HTML {
					return ui.OneTimeCode(ui.OneTimeCodeConfig{
						Field:        c,
						Digits:       6,
						Placeholder:  "042819",
						EnterKeyHint: "done",
					})
				},
			}),
		),
		html.Paragraph(html.TextConfig{},
			render.Text("Server received: "),
			interactive.BindText(html.Strong(html.TextConfig{}, render.Text("Not submitted yet")), "guide-otp-result"),
		),
	)
}

func exampleOneTimeCodeEightDigits() render.HTML {
	return ui.Form(ui.FormConfig{
		ID:          "guide-otp-eight-form",
		Action:      "/__gallery/demo-form?demo=onetimecode",
		SubmitLabel: "Verify codes",
		ExtraAttrs: interactive.Post("/__site/toggle/noop").
			OnSuccessToast("Recovery code accepted").Attrs(),
	},
		ui.FormField(ui.FormFieldConfig{
			Label: "Authenticator code (3–3 grouped)",
			For:   "guide-otp-grouped",
			Help:  "GroupSize: 3 adds a visual separator between halves while submitting one 6-digit value.",
			Input: func(c headless.FieldControl) render.HTML {
				return ui.OneTimeCode(ui.OneTimeCodeConfig{
					Field:       c,
					Name:        "totp_code",
					Digits:      6,
					GroupSize:   3,
					Placeholder: "042819",
				})
			},
		}),
		ui.FormField(ui.FormFieldConfig{
			Label:    "Email recovery code (4–4 grouped)",
			For:      "guide-otp-eight",
			Required: true,
			Help:     "Expects 8 digits, such as 0081-4290.",
			Input: func(c headless.FieldControl) render.HTML {
				return ui.OneTimeCode(ui.OneTimeCodeConfig{
					Field:       c,
					Name:        "email_code",
					Digits:      8,
					GroupSize:   4,
					Placeholder: "00814290",
				})
			},
		}),
		ui.FormField(ui.FormFieldConfig{
			Label: "Hardware backup code (locked)",
			For:   "guide-otp-disabled",
			Help:  "Available after too many failed SMS attempts.",
			Input: func(c headless.FieldControl) render.HTML {
				return ui.OneTimeCode(ui.OneTimeCodeConfig{
					Field:       c,
					Name:        "backup_code",
					Digits:      6,
					GroupSize:   3,
					Placeholder: "Locked",
					Disabled:    true,
				})
			},
		}),
	)
}

func exampleNumberFieldBounds() render.HTML {
	min, max, step := 0.0, 100.0, 0.5
	return ui.Form(ui.FormConfig{
		ID:          "guide-nf-form",
		Action:      "/__gallery/demo-form?demo=numberfield",
		SubmitLabel: "Save discount",
		ExtraAttrs: interactive.Post("/__site/toggle/noop").
			OnSuccessToast("Discount saved").Attrs(),
	},
		ui.NumberField(ui.NumberFieldConfig{
			ID:       "guide-nf-discount",
			Name:     "discount_pct",
			Label:    "Discount percentage",
			Value:    "12.5",
			Min:      &min,
			Max:      &max,
			Step:     &step,
			Required: true,
			Help:     "Between 0 and 100 in 0.5 increments. Try submitting 150 to trigger range validation.",
		}),
	)
}

func exampleNumberFieldError() render.HTML {
	return ui.Form(ui.FormConfig{
		ID:          "guide-nf-seats-form",
		Action:      "/__gallery/demo-form?demo=numberfield",
		SubmitLabel: "Save seat limit",
		ExtraAttrs: interactive.Post("/__site/numberfield/seats").
			OnSuccessToast("Seat limit updated").Attrs(),
	},
		ui.NumberField(ui.NumberFieldConfig{
			ID:         "guide-nf-seats",
			Name:       "max_seats",
			Label:      "Seat limit",
			Value:      "75",
			Required:   true,
			Help:       "Your current plan allows between 1 and 50 seats.",
			Error:      "Must be at most 50.",
			ExtraAttrs: html.Attrs{"inputmode": "numeric"},
		}),
		ui.NumberField(ui.NumberFieldConfig{
			ID:       "guide-nf-included",
			Name:     "included_seats",
			Label:    "Included seats",
			Value:    "5",
			Help:     "Base seats included with your plan tier.",
			Disabled: true,
		}),
	)
}

func exampleNumberInputBounds() render.HTML {
	return ui.Form(ui.FormConfig{
		ID:          "guide-ni-form",
		Action:      "/__gallery/demo-form?demo=numberinput",
		SubmitLabel: "Save retries",
		ExtraAttrs: interactive.Post("/__site/toggle/noop").
			OnSuccessToast("Retry limit saved").Attrs(),
	},
		ui.NumberInput(ui.NumberInputConfig{
			ID:    "guide-ni-retries",
			Name:  "retries",
			Label: "Retry attempts",
			Min:   1,
			Max:   5,
			Step:  1,
			Value: 1,
			Help:  "Clamped from 1 to 5. Click − at 1 or + at 5 to verify both limits.",
		}),
	)
}

func exampleNumberInputStepAndError() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		ui.NumberInput(ui.NumberInputConfig{
			ID:    "guide-ni-timeout",
			Name:  "timeout_sec",
			Label: "Timeout (seconds)",
			Min:   5,
			Max:   30,
			Step:  5,
			Value: 10,
			Help:  "Steps by 5 between 5 and 30.",
		}),
		ui.NumberInput(ui.NumberInputConfig{
			ID:    "guide-ni-error",
			Name:  "batch_size",
			Label: "Webhook batch size",
			Min:   1,
			Max:   20,
			Step:  1,
			Value: 25,
			Error: "Choose 20 events or fewer per synchronous webhook.",
		}),
		ui.NumberInput(ui.NumberInputConfig{
			ID:       "guide-ni-disabled",
			Name:     "worker_pool",
			Label:    "Worker pool (locked)",
			Min:      1,
			Max:      16,
			Value:    4,
			Help:     "Managed by autoscaling policy.",
			Disabled: true,
		}),
	)
}

func exampleInputGroupAmount() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapSM},
		ui.Form(ui.FormConfig{
			ID:          "guide-ig-amount-form",
			Action:      "/__gallery/demo-form?demo=inputgroup",
			SubmitLabel: "Submit amount",
			ExtraAttrs: interactive.Post("/__site/interactive/submit").
				OnSuccess(interactive.SetSignal("guide-ig-amount-result")).Attrs(),
		},
			ui.FormField(ui.FormFieldConfig{
				Label:    "Monthly budget (USD)",
				For:      "guide-ig-amount",
				Required: true,
				Help:     "The $ and USD addons are decorative; only the numeric value posts.",
				Input: func(c headless.FieldControl) render.HTML {
					return ui.InputGroup(ui.InputGroupConfig{
						Prepend: render.Text("$"),
						Input: ui.Control(ui.ControlConfig{
							Field:       c,
							Type:        "number",
							Name:        "message",
							Value:       "250.00",
							Step:        "0.01",
							Min:         "0",
							Placeholder: "0.00",
						}),
						Append: render.Text("USD"),
					})
				},
			}),
		),
		html.Paragraph(html.TextConfig{},
			render.Text("Server received: "),
			interactive.BindText(html.Span(html.TextConfig{}, render.Text("Not submitted yet")), "guide-ig-amount-result"),
		),
	)
}

// subdomainPattern holds for the whole value: the browser anchors both ends.
const subdomainPattern = "[a-z0-9]+(?:-+[a-z0-9]+)*"

func exampleInputGroupDomain() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapSM},
		ui.Form(ui.FormConfig{
			ID:          "guide-ig-domain-form",
			Action:      "/__gallery/demo-form?demo=inputgroup",
			SubmitLabel: "Check subdomain",
			ExtraAttrs: interactive.Post("/__site/inputgroup/subdomain").
				OnSuccess(interactive.SetSignal("guide-ig-domain-result")).Attrs(),
		},
			ui.FormField(ui.FormFieldConfig{
				Label:    "Workspace URL",
				For:      "guide-ig-subdomain",
				Required: true,
				Help:     "Enter only the subdomain segment: lowercase letters, numbers, and hyphens.",
				Input: func(c headless.FieldControl) render.HTML {
					return ui.InputGroup(ui.InputGroupConfig{
						Prepend: render.Text("https://"),
						Input: ui.Control(ui.ControlConfig{
							Field:        c,
							Type:         "text",
							Name:         "subdomain",
							Value:        "acme",
							MaxLength:    63,
							NoSpellCheck: true,
							ExtraAttrs: html.Attrs{
								"pattern": subdomainPattern,
								"title":   "Use lowercase letters, numbers, and hyphens, starting and ending with a letter or number",
							},
						}),
						Append: render.Text(".gofastr.app"),
					})
				},
			}),
			ui.FormField(ui.FormFieldConfig{
				Label: "Reserved webhook host",
				For:   "guide-ig-disabled",
				Help:  "Assigned automatically per workspace.",
				Input: func(c headless.FieldControl) render.HTML {
					return ui.InputGroup(ui.InputGroupConfig{
						Prepend: render.Text("https://"),
						Input: ui.Control(ui.ControlConfig{
							Field:    c,
							Type:     "text",
							Name:     "webhook_host",
							Value:    "hooks-us1",
							Disabled: true,
						}),
						Append: render.Text(".gofastr.app"),
					})
				},
			}),
		),
		html.Paragraph(html.TextConfig{},
			render.Text("Submitted segment: "),
			interactive.BindText(html.Span(html.TextConfig{}, render.Text("Not submitted yet")), "guide-ig-domain-result"),
		),
	)
}

func exampleCounterLocalSignal() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapSM},
		ui.Counter(ui.CounterConfig{
			SignalName: "guide-counter-local",
			Label:      "Local clicks",
		}),
		html.Paragraph(html.TextConfig{},
			render.Text("Mirrored value: "),
			interactive.BindText(html.Strong(html.TextConfig{}, render.Text("0")), "guide-counter-local"),
		),
	)
}

var guideCounterSeats = store.New("guidecounter").Int("seats", 4)

func exampleCounterSeededStore(ctx context.Context) render.HTML {
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapSM},
			ui.Counter(ui.CounterConfig{
				Slice: guideCounterSeats,
				Step:  2,
				Label: "Seat count",
				Ctx:   ctx,
			}),
			html.Paragraph(html.TextConfig{},
				render.Text("Seeded slice (guidecounter.seats): "),
				guideCounterSeats.Bind(ctx, "strong", nil),
			),
		),
	)
}
