package main

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core-ui/store"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/gallery"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

var choiceGuides = map[string]componentGuide{
	"checkbox": {
		Use:     "Use Checkbox for a single opt-in or boolean form field submitted with its enclosing form. For several choices under one field name use CheckboxGroup; for an immediate client-only toggle outside a form use SignalToggle.",
		Notes:   "Name and Label are required. An unchecked HTML checkbox omits its key from form data; a checked box submits Value or \"on\" when Value is empty. Place a hidden false input before the checkbox when a POST JSON form or Go decoder expects an explicit false scalar. Error replaces Help outside the label and sets aria-invalid; LabelHidden keeps the accessible name for compact table rows.",
		Symbols: []string{"Checkbox", "ToggleConfig"},
		Related: []string{"checkboxgroup", "switch", "toggle"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Checked and unchecked payloads",
				Description: "Submit the GET form to compare a checkbox backed by a hidden false fallback against a standalone checkbox omitted when unchecked. Checked, the first sends both values, [false true], and the last one is the answer; unchecked, it sends [false].",
				RenderCtx:   exampleCheckboxPayloads,
				Source:      []string{"exampleCheckboxPayloads"},
			},
			{
				ID:          "states",
				Title:       "Server validation error and disabled state",
				Description: "Check the box and submit to clear the server validation error via formerrors.js, or uncheck and re-submit to trigger it again; Disabled keeps the current value read-only.",
				Demo:        exampleCheckboxStates,
				Source:      []string{"exampleCheckboxStates"},
			},
		},
	},
	"checkboxgroup": {
		Use:     "Use CheckboxGroup when a reader selects zero, one, or many options under one shared field name inside a fieldset. For a single exclusive choice use RadioGroup; for a collapsible list with removable chips use MultiSelect.",
		Notes:   "Name and Legend are required; leaf inputs receive IDs <group-id>-0, <group-id>-1, and so on. Each checked box submits as a repeated key under Name (read with r.Form[\"name\"] in Go). Help and Error render at the end of the fieldset and bind to its aria-describedby, with Error replacing Help. Required marks both the legend and every leaf checkbox.",
		Symbols: []string{"CheckboxGroup", "CheckboxGroupConfig", "CheckboxGroupOption"},
		Related: []string{"checkbox", "multiselect", "radio"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Several submitted values under one name",
				Description: "Submit the GET form to see each checked option repeated under guide-channels, while the disabled option stays excluded.",
				RenderCtx:   exampleCheckboxGroupSubmit,
				Source:      []string{"exampleCheckboxGroupSubmit"},
			},
			{
				ID:          "error",
				Title:       "Group validation error",
				Description: "Errors attach to the fieldset and its aria-describedby rather than repeating on each checkbox. Pick one or more regions and save to clear the error.",
				RenderCtx:   exampleCheckboxGroupError,
				Source:      []string{"exampleCheckboxGroupError"},
			},
		},
	},
	"radio": {
		Use:     "Use RadioGroup (or standalone Radio controls sharing a Name) when the reader picks exactly one visible option from a short set. For longer lists use Select; for a compact horizontal bar use SegmentedControl.",
		Notes:   "RadioGroup requires Name and Legend; standalone Radio requires Name, Label, and a non-empty Value (deriving ID Name-slug(Value)). Tab focuses the checked radio (or first option), and ArrowUp/ArrowDown or ArrowLeft/ArrowRight move and check the next enabled option natively. Required marks the legend and every radio leaf; Error replaces Help.",
		Symbols: []string{"RadioGroup", "RadioGroupConfig", "RadioGroupOption", "Radio", "ToggleConfig"},
		Related: []string{"segmented", "select", "checkboxgroup"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Labeled group with default and arrow-key navigation",
				Description: "Focus the checked option and press Arrow keys to move selection while skipping disabled items, then submit to inspect the chosen value.",
				RenderCtx:   exampleRadioGroupDefault,
				Source:      []string{"exampleRadioGroupDefault"},
			},
			{
				ID:          "standalone",
				Title:       "Standalone Radio options with per-option help and error",
				Description: "Compose individual ui.Radio calls with a shared Name when each choice needs its own hint or error message.",
				Demo:        exampleRadioStandalone,
				Source:      []string{"exampleRadioStandalone"},
			},
		},
	},
	"switch": {
		Use:     "Use Switch for an on/off boolean setting inside a form that submits on save. For an immediate client-only toggle that flips a local signal without a form use SignalToggle; for a server RPC toggle button use ToggleAction.",
		Notes:   "Switch renders an <input type=\"checkbox\" role=\"switch\"> wrapped in its label, so Space toggles it and assistive tech announces on or off. Name and Label are required; an off switch omits its key unless preceded by a hidden false input. Help sets aria-describedby to <id>-hint; Error replaces Help and sets aria-invalid.",
		Symbols: []string{"Switch", "ToggleConfig"},
		Related: []string{"toggle", "checkbox", "toggleaction"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Boolean form settings",
				Description: "Submit the GET form to see on switches sent as key=value pairs while off switches are omitted.",
				RenderCtx:   exampleSwitchFormSetting,
				Source:      []string{"exampleSwitchFormSetting"},
			},
			{
				ID:          "states",
				Title:       "Server validation error and disabled state",
				Description: "Turn the switch on and save to clear the server validation error via formerrors.js, or turn it off and save to trigger it again; disabled switches stay read-only.",
				Demo:        exampleSwitchErrorAndDisabled,
				Source:      []string{"exampleSwitchErrorAndDisabled"},
			},
		},
	},
	"toggle": {
		Use:     "Use SignalToggle (Toggle Switch) for an immediate client-side boolean switch that updates bound DOM nodes through a signal without submitting a form or making an RPC. For form settings use Switch; for server-backed toggles use ToggleAction.",
		Notes:   "SignalToggle renders a <button type=\"button\" role=\"switch\"> wired with data-cui-signal-toggle and an aria-checked signal binding. Set SignalName (starts false) or Slice (*store.Slice[bool], which supplies both the signal name and SSR seed and takes precedence over SignalName). Label sets aria-label and defaults to the signal name. Bind consumers with interactive.BindText, interactive.BindAttr, or Slice.Bind.",
		Symbols: []string{"SignalToggle", "SignalToggleConfig"},
		Related: []string{"switch", "toggleaction", "counter"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Local signal controlling text and visibility",
				Description: "Flipping SignalToggle updates both a BindText readout and a BindAttr(\"hidden\") panel client-side with zero RPC.",
				Demo:        exampleSignalToggleConsumer,
				Source:      []string{"exampleSignalToggleConsumer"},
			},
			{
				ID:          "slice",
				Title:       "Typed store.Slice seeded true",
				Description: "Declare a package-level *store.Slice[bool] and pass Ctx so SSR paints and seeds the initial true state and keeps consumers synchronized.",
				RenderCtx:   exampleSignalToggleSlice,
				Source:      []string{"guideCompactSlice", "exampleSignalToggleSlice"},
			},
		},
	},
	"select": {
		Use:     "Use Select for choosing one option from a known list using the browser's native <select> control (zero JS, native mobile picker). For fewer than five always-visible choices use RadioGroup; for a custom styled dropdown panel, rich rows, type-ahead filtering, or remote options use Combobox; for custom action/choice popovers outside a form use Dropdown or Menu.",
		Notes:   "Name and Label are required. Placeholder adds a disabled first <option value=\"\"> so Required blocks submission until a real option is picked. Selected overrides per-option Selected flags; if neither is set and Placeholder is empty, an option with an empty Value defaults to the first option. Help and Error wire through FormField; Action places a companion control on the same row.",
		Symbols: []string{"Select", "SelectConfig", "SelectOption"},
		Related: []string{"combobox", "dropdown", "menu", "radio", "multiselect"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Placeholder and required selection",
				Description: "Submit without choosing to see native required validation hold on the disabled empty placeholder option, then choose a role and apply. The placeholder cannot be picked again, so use Start over to retry the empty state.",
				RenderCtx:   exampleSelectPlaceholder,
				Source:      []string{"exampleSelectPlaceholder"},
			},
			{
				ID:          "states",
				Title:       "Preselected, server validation error, and disabled",
				Description: "Selected picks the initial value by key; pick a primary region and save to clear the server validation error via formerrors.js.",
				Demo:        exampleSelectStates,
				Source:      []string{"exampleSelectStates"},
			},
		},
	},
	"combobox": {
		Use:     "Use Combobox when someone types part of a name to narrow a list and choose one match, or when you need a styled dropdown panel with descriptions, links, or server-backed search. For a simple native single choice without filtering use Select; for multiple choices with chips use MultiSelect.",
		Notes:   "Supply ID, Name, and Label. Pass Options for a static list filtered in the browser, or Island plus a GET NoScriptAction route for server-backed search. Long lists scroll automatically inside the popup (max-block-size: 18rem) while ArrowUp/ArrowDown/Home/End keep the active option in view. Set EmptyText to customize the non-clickable no-results panel shown when a query matches zero options (defaults to localized \"No matches\"). Press Escape once to close the popup and a second time to clear the query.",
		Symbols: []string{"Combobox", "ComboboxConfig", "ComboboxOption"},
		Related: []string{"select", "multiselect", "picker", "searchinput"},
		Examples: []componentExample{
			{ID: "example", Title: "Local options", Description: "Type “car” to find Card and Carousel, or “zzz” to see the default “No matches” panel. Use Arrow keys to move and Enter to choose.", Demo: pickComponent, Source: []string{"pickComponent"}},
			{ID: "links", Title: "Link results and custom empty text", Description: "Each option carries metadata and navigates to its page, disabled rows are skipped, and typing “zzz” shows the custom EmptyText message.", Demo: exampleComboboxStaticRich, Source: []string{"exampleComboboxStaticRich"}},
			{ID: "scrolling", Title: "Scrollable long list", Description: "Open the field to scroll through 24 time zones by mouse, touch, or ArrowDown/End keys while typing filters the list in place.", Demo: exampleComboboxScrolling, Source: []string{"exampleComboboxScrolling"}},
		},
	},
	"multiselect": {
		Use:     "Use MultiSelect when a reader picks multiple items from a fixed list and wants removable summary chips above a collapsible checkbox panel. For free-text user-entered items use TagInput; for a flat always-open list use CheckboxGroup.",
		Notes:   "Name, Label, and Options are required; Placeholder defaults to localized \"Choose…\" when nothing is checked. Every option renders a native checkbox sharing Name, so submission works without JavaScript and sends each checked Value while chips display the human-readable Label. Set Open: true to start expanded. Removing a chip unchecks its checkbox and moves focus to the next chip or the disclosure summary; Escape or an outside click closes the panel.",
		Symbols: []string{"MultiSelect", "MultiSelectConfig", "MultiSelectOption"},
		Related: []string{"checkboxgroup", "taginput", "combobox"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Human labels with machine submit values",
				Description: "Check or remove region chips and submit the GET form to compare the human chip labels against the machine values received by Go.",
				RenderCtx:   exampleMultiSelectDistinctValues,
				Source:      []string{"exampleMultiSelectDistinctValues"},
			},
		},
	},
	"taginput": {
		Use:     "Use TagInput when readers enter arbitrary free-form tags rather than selecting from a predefined list. When valid choices are known ahead of time, use MultiSelect instead.",
		Notes:   "Name and Label are required. Each committed tag renders a chip with a remove button and a hidden <input name=Name value=...> so all tags submit together. Enter, comma, blur, or the Add button commits the trimmed draft; duplicates are cleared without adding a second chip; MaxLength truncates in Unicode runes before duplicate checks (0 means uncapped). Backspace on an empty input removes the last chip, removing a chip returns focus to the field, and Enter commits without triggering implicit form submission.",
		Symbols: []string{"TagInput", "TagInputConfig"},
		Related: []string{"multiselect", "tag", "combobox"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Free-form entry, duplicates, and removal",
				Description: "Type a new tag and press Enter or comma, try typing \"go\" to see duplicate suppression, press Backspace on empty to remove the last chip, then submit.",
				RenderCtx:   exampleTagInputForm,
				Source:      []string{"exampleTagInputForm"},
			},
			{
				ID:          "disabled",
				Title:       "Disabled tag list",
				Description: "Disabled locks the draft field, add control, and chip remove buttons so existing tags stay read-only.",
				Demo:        exampleTagInputDisabled,
				Source:      []string{"exampleTagInputDisabled"},
			},
		},
	},
	"segmented": {
		Use:     "Use SegmentedControl for a single in-page choice (inside a form or wired to an RPC) rendered as a compact pill bar. When each segment navigates to a distinct URL or filter query, use SegmentedLinks instead.",
		Notes:   "Name and at least two Options (each with non-empty Label and Value) are required; empty Selected checks the first option. Renders native radios inside a role=\"radiogroup\" with arrow-key navigation and a CSS anchor-positioned sliding indicator. Setting RPCPath POSTs the enclosing form on change (and optionally broadcasts to RPCSignal), so always place an RPCPath control inside a <form>.",
		Symbols: []string{"SegmentedControl", "SegmentedControlConfig", "SegmentedOption", "SegmentedLinks"},
		Related: []string{"segmentedlinks", "radio", "tabs"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Form choice and RPC change dispatch",
				Description: "Pick Compact or Comfortable and submit the form (Spacious is intentionally disabled to show per-segment locking); the billing toggle below POSTs its enclosing form to /__site/toggle/noop immediately on change without changing the URL.",
				RenderCtx:   exampleSegmentedFormAndRPC,
				Source:      []string{"exampleSegmentedFormAndRPC"},
			},
			{
				ID:          "links",
				Title:       "Compare with SegmentedLinks (URL-driven view switch)",
				Description: "Unlike SegmentedControl (form/RPC state on one URL), SegmentedLinks renders real <a> links: click Table, Cards, or Timeline to update ?guide-view= in the address bar and step back through browser history.",
				RenderCtx:   exampleSegmentedVsLinks,
				Source:      []string{"exampleSegmentedVsLinks"},
			},
		},
	},
	"slider": {
		Use:     "Use Slider for choosing one approximate numeric value within known bounds. When exact numeric typing matters more than visual proportion use NumberField or NumberInput; for a low/high band use RangeSlider.",
		Notes:   "Name and Label are required. Min defaults to 0, Max to 100, Step to 1, and Value is clamped into Min..Max. ShowValue renders an <output> beside the label and keeps aria-valuetext synchronized as the thumb moves; ShowEdgeLabels displays Min and Max under the track. Native keyboard controls: ArrowLeft/ArrowDown step down, ArrowRight/ArrowUp step up, PageUp/PageDown jump by larger steps, and Home/End jump to Min and Max.",
		Symbols: []string{"Slider", "SliderConfig"},
		Related: []string{"rangeslider", "numberinput", "numberfield"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Bounds, step, live output, and edge labels",
				Description: "Drag or use Arrow, PageUp/PageDown, and Home/End keys to step by 2 between 2 and 32, then submit to inspect the received value.",
				RenderCtx:   exampleSliderSteps,
				Source:      []string{"exampleSliderSteps"},
			},
			{
				ID:          "disabled",
				Title:       "Disabled slider",
				Description: "Disabled freezes the range input while keeping its current value and bounds readable.",
				Demo:        exampleSliderDisabled,
				Source:      []string{"exampleSliderDisabled"},
			},
		},
	},
	"rangeslider": {
		Use:     "Use RangeSlider when the reader sets both a lower and an upper numeric bound on one scale, such as price or latency filters. For a single value use Slider.",
		Notes:   "Name and Label are required; the two native range inputs submit as Name+\"-min\" and Name+\"-max\" and derive accessible thumb names from Label. Min defaults to 0, Max to 100, Step to 1; nil ValueLow or ValueHigh defaults to Min or Max, and set values are clamped and ordered. The headless-controls module prevents thumbs from crossing and mirrors the live \"low to high\" readout when ShowValue is true. Use Tab to reach either thumb cleanly when values sit close together.",
		Symbols: []string{"RangeSlider", "RangeSliderConfig"},
		Related: []string{"slider", "numberfield", "filtertoolbar"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Close bounds with stepped cross-clamping",
				Description: "Both thumbs start near each other (85 and 100) to show cross-clamping and independent Tab/touch focus; submit to inspect -min and -max.",
				RenderCtx:   exampleRangeSliderCloseValues,
				Source:      []string{"exampleRangeSliderCloseValues"},
			},
			{
				ID:          "disabled",
				Title:       "Disabled range",
				Description: "Disabled locks both thumbs while preserving the visible range summary.",
				Demo:        exampleRangeSliderDisabled,
				Source:      []string{"exampleRangeSliderDisabled"},
			},
		},
	},
	"rating": {
		Use:     "Use RatingInput to collect a discrete score from 1 to Max inside a form. To display a fixed score or average without form inputs, use the read-only Rating component.",
		Notes:   "Name and Label are required; Max defaults to 5 and Value 0 leaves no radio checked. Renders a radio group submitting Name=<1..Max> with CSS-only fill and hover preview. Shape selects star (default), heart, thumb, fire, diamond, circle, or square (or supply a currentColor SVG via Icon). Size sets glyph size (16px small, 24px default, 32px large); Gap defaults to 44px touch targets per star while RatingGapTight relaxes inline width to at least 24px.",
		Symbols: []string{"RatingInput", "RatingConfig", "RatingShape", "RatingSize", "RatingGap", "Rating"},
		Related: []string{"rating-display", "radio", "slider"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Form submission with radio value",
				Description: "Pick a star by pointer or arrow keys and submit the GET form to inspect guide-score=1..5.",
				RenderCtx:   exampleRatingFormSubmit,
				Source:      []string{"exampleRatingFormSubmit"},
			},
			{
				ID:          "variants",
				Title:       "Shapes, disabled state, and read-only Rating",
				Description: "Compare editable RatingInput shapes and disabled mode beside read-only ui.Rating.",
				Demo:        exampleRatingVariants,
				Source:      []string{"exampleRatingVariants"},
			},
		},
	},
	"colorpicker": {
		Use:     "Use ColorPicker when the reader only needs the browser's native #rrggbb color swatch. When readers must also type hex codes or preserve CSS tokens such as var(--color-accent), use ColorField instead.",
		Notes:   "Name and Label are required; ID defaults to Name and wraps in <ID>-wrap. Value must be a 7-character #rrggbb hex string (empty falls back to #000000 in the browser) and always submits lowercase #rrggbb. Native <input type=\"color\"> provides keyboard activation and OS color dialogs with zero JavaScript.",
		Symbols: []string{"ColorPicker", "ColorPickerConfig"},
		Related: []string{"colorfield", "textfield", "themepicker"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Native swatch in a form",
				Description: "Choose a color in the OS swatch and submit the GET form to inspect the encoded #rrggbb value.",
				RenderCtx:   exampleColorPickerSubmit,
				Source:      []string{"exampleColorPickerSubmit"},
			},
			{
				ID:          "disabled",
				Title:       "Disabled color picker",
				Description: "Disabled keeps the current swatch visible without opening the color dialog.",
				Demo:        exampleColorPickerDisabled,
				Source:      []string{"exampleColorPickerDisabled"},
			},
		},
	},
	"colorfield": {
		Use:     "Use ColorField when a color input needs both swatch picking and typed values, including shorthand hex or CSS custom properties. For a swatch-only #rrggbb input without text entry use ColorPicker.",
		Notes:   "Name and SwatchLabel are required; the text input owns Name and is the submitted source of truth. Picking from the swatch writes uppercase #RRGGBB into the text input; typing #rgb or #rrggbb expands and updates the swatch. Any other non-empty text stays intact in the text input, leaves the swatch at its fallback, and sets data-invalid on the shell without erasing the value. Set Disabled: true to disable both inputs, and wrap in ui.FormField with Field: c for visible labels, help, and server errors.",
		Symbols: []string{"ColorField", "ColorFieldConfig"},
		Related: []string{"colorpicker", "formfield", "textfield"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Synchronized swatch and hex text in a form",
				Description: "Edit either the swatch or text input to watch them synchronize, then submit to see the text value sent under Name.",
				RenderCtx:   exampleColorFieldInFormField,
				Source:      []string{"exampleColorFieldInFormField"},
			},
			{
				ID:          "invalid",
				Title:       "Invalid text, shorthand #rgb, and disabled state",
				Description: "Unparseable text marks the shell invalid without clearing what was typed; three-digit #rgb expands onto the swatch on input; Disabled locks both inputs.",
				Demo:        exampleColorFieldInvalidText,
				Source:      []string{"exampleColorFieldInvalidText"},
			},
		},
	},
	"datefield": {
		Use:     "Use DateField for a single date using the browser's native date input with YYYY-MM-DD bounds and zero JavaScript. When you need date ranges, server-refused days, or per-day notes, use DatePicker instead.",
		Notes:   "Name and Label are required; Value, Min, and Max use ISO YYYY-MM-DD strings. Renders a FormField around <input type=\"date\"> with native constraint validation. Always re-validate bounds on the server in Go with time.Parse(time.DateOnly, v).",
		Symbols: []string{"DateField", "DateFieldConfig"},
		Related: []string{"datepicker", "datetimefield", "timepicker"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Native min and max constraints",
				Description: "Restrict selection to September 2026 and submit the GET form to inspect the ISO YYYY-MM-DD payload.",
				RenderCtx:   exampleDateFieldBounds,
				Source:      []string{"exampleDateFieldBounds"},
			},
			{
				ID:          "error",
				Title:       "Validation error and calendar alternative",
				Description: "Starts with a 2025 date that fails server validation. Pick a 2026 date and submit to clear the error in place, or open DatePicker for ranges and blocked days.",
				RenderCtx:   exampleDateFieldErrorAndAlternative,
				Source:      []string{"exampleDateFieldErrorAndAlternative"},
			},
		},
	},
	"datepicker": {
		Use:     "Use DatePicker when a native date input is not enough: date ranges, server-refused days, or per-day availability notes beside synced native date inputs. For a simple single date without blocked days or notes, use DateField.",
		Notes:   "ID, Label, Endpoint, and either Name (single date) or Range (&ui.DatePickerRange{StartName, EndName}) are required; Today, Min, and Max must be YYYY-MM-DD. Build the page and the GET Endpoint from one config function and return ui.DatePickerMonth(cfg) so both agree on days and notes; set Path to the page's constant path for no-script month links. Keyboard inside the grid: Arrow keys move by day or week (mirrored in RTL), Home/End jump to week edges, PageUp/PageDown switch months, Shift+PageUp/PageDown switch years, and Enter or Space picks the focused day.",
		Symbols: []string{"DatePicker", "DatePickerConfig", "DatePickerMonth", "DatePickerRange", "DatePickerDay"},
		Related: []string{"datefield", "datetimefield", "timepicker"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Single date selection with month navigation",
				Description: "Pick a day on the calendar or enter a date in the synced input, step between November and January via the month island, and submit to inspect the ISO YYYY-MM-DD value.",
				RenderCtx:   exampleDatePickerSingle,
				Source:      []string{"exampleDatePickerSingle"},
				Setup:       []string{"guideSingleDateConfig", "serveGuideSingleDateMonth"},
			},
			{
				ID:          "range",
				Title:       "Range with refused days, notes, and month handler",
				Description: "Pick a start and end date across available days; Full days stay keyboard-reachable and announce as unavailable while Next/Previous swap months via the server endpoint.",
				RenderCtx:   exampleDatePickerRangeAndRefused,
				Source:      []string{"exampleDatePickerRangeAndRefused"},
			},
		},
	},
	"datetimefield": {
		Use:     "Use DateTimeField to collect a wall-clock date and time with native <input type=\"datetime-local\">. When date and time are independent or you need a calendar with blocked days, pair DateField or DatePicker with TimePicker.",
		Notes:   "Name and Label are required; Value, Min, and Max use YYYY-MM-DDTHH:MM (or with seconds when Step > 0 and < 60, in seconds). Browsers submit a wall-clock value with no timezone offset, so Go handlers should parse with time.ParseInLocation(\"2006-01-02T15:04\", v, loc) using an explicit user or organization IANA timezone before converting to UTC.",
		Symbols: []string{"DateTimeField", "DateTimeFieldConfig"},
		Related: []string{"datefield", "timepicker", "select"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Local wall-clock value with explicit timezone",
				Description: "Submit the GET form to see the offset-free datetime-local string received by Go and converted to UTC via time.ParseInLocation.",
				RenderCtx:   exampleDateTimeWithTimezone,
				Source:      []string{"exampleDateTimeWithTimezone"},
			},
			{
				ID:          "seconds",
				Title:       "Seconds precision and validation error",
				Description: "Step: 1 exposes seconds in the native control. Starts before the 02:30:00 window start — pick a later cutoff and submit to clear the error in place.",
				RenderCtx:   exampleDateTimeSecondsAndError,
				Source:      []string{"exampleDateTimeSecondsAndError"},
			},
		},
	},
	"timepicker": {
		Use:     "Use TimePicker for selecting a time of day with the browser's native <input type=\"time\"> control. For a combined date and time in one control use DateTimeField.",
		Notes:   "Name and Label are required; ID defaults to Name. Value, Min, and Max use 24-hour HH:MM strings (or HH:MM:SS when Step < 60), and browsers always submit 24-hour format regardless of locale 12-hour display. Step is in seconds (default 60; use 900 for 15-minute intervals or 1 for seconds). Keyboard: type digits directly or press ArrowUp/ArrowDown on each segment. TimePicker keeps Help visible alongside Error and lists the error ID first in aria-describedby.",
		Symbols: []string{"TimePicker", "TimePickerConfig"},
		Related: []string{"datetimefield", "datefield", "datepicker"},
		Examples: []componentExample{
			{
				ID:          "example",
				Title:       "Keyboard entry, 15-minute step, and 24-hour payload",
				Description: "Edit the time with digits or Arrow keys and submit the GET form to verify the 24-hour HH:MM query value.",
				RenderCtx:   exampleTimePickerSubmit,
				Source:      []string{"exampleTimePickerSubmit"},
			},
			{
				ID:          "states",
				Title:       "Seconds precision, error with help, and disabled",
				Description: "Step: 1 reveals seconds; Same-day cutoff starts at 19:00 and clears its server error in place when you submit 17:00 or earlier; Disabled mutes the locked control.",
				RenderCtx:   exampleTimePickerStates,
				Source:      []string{"exampleTimePickerStates"},
			},
		},
	},
}

func pickComponent() render.HTML {
	return ui.Combobox(ui.ComboboxConfig{
		ID: "demo-combobox", Name: "component",
		Label: "Component", Placeholder: "Type a name…",
		Options: []ui.ComboboxOption{
			{Label: "Accordion", Value: "accordion"},
			{Label: "Card", Value: "card"},
			{Label: "Carousel", Value: "carousel"},
			{Label: "Tabs", Value: "tabs"},
		},
	})
}

func guideQuery(ctx context.Context) url.Values {
	if req := app.RequestFromContext(ctx); req != nil {
		return req.URL.Query()
	}
	return url.Values{}
}

func exampleCheckboxPayloads(ctx context.Context) render.HTML {
	q := guideQuery(ctx)
	submitted := q.Has("guide-digest")
	digestChecked := !submitted || q["guide-digest"][len(q["guide-digest"])-1] == "true"
	marketingChecked := q.Has("guide-marketing")
	readout := "Not submitted yet"
	if submitted {
		marketing := "(omitted)"
		if marketingChecked {
			marketing = fmt.Sprintf("%v", q["guide-marketing"])
		}
		readout = fmt.Sprintf("guide-digest=%v, guide-marketing=%s", q["guide-digest"], marketing)
	}
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapSM},
			ui.Form(ui.FormConfig{
				ID:          "guide-checkbox-form",
				Action:      "/components/checkbox",
				Method:      "GET",
				SubmitLabel: "Inspect query",
			},
				render.VoidTag("input", map[string]string{
					"type":  "hidden",
					"name":  "guide-digest",
					"value": "false",
				}),
				ui.Checkbox(ui.ToggleConfig{
					ID:      "guide-digest",
					Name:    "guide-digest",
					Value:   "true",
					Label:   "Weekly digest",
					Checked: digestChecked,
					Help:    "A hidden false input comes first: checked sends [false true], unchecked sends [false].",
				}),
				ui.Checkbox(ui.ToggleConfig{
					ID:      "guide-marketing",
					Name:    "guide-marketing",
					Value:   "yes",
					Label:   "Product announcements",
					Checked: marketingChecked,
					Help:    "Omitted from the query string when unchecked.",
				}),
			),
			html.Paragraph(html.TextConfig{ExtraAttrs: html.Attrs{"data-guide-checkbox-payload": ""}},
				render.Text("Query received by Go: "),
				html.Strong(html.TextConfig{}, render.Text(readout)),
			),
		),
	)
}

func exampleCheckboxStates() render.HTML {
	return ui.Form(ui.FormConfig{
		ID:          "guide-checkbox-terms-form",
		Action:      "/__gallery/demo-form?demo=checkbox",
		SubmitLabel: "Continue",
		ExtraAttrs: interactive.Post("/__site/checkbox/terms").
			OnSuccessToast("Terms accepted").Attrs(),
	},
		ui.Checkbox(ui.ToggleConfig{
			ID:    "guide-terms",
			Name:  "terms",
			Value: "accepted",
			Label: "Accept terms of service",
			Error: "Accept the terms before continuing.",
		}),
		ui.Checkbox(ui.ToggleConfig{
			ID:       "guide-audit",
			Name:     "guide-audit",
			Value:    "on",
			Label:    "Audit logging (managed by organization)",
			Checked:  true,
			Disabled: true,
		}),
	)
}

func exampleCheckboxGroupSubmit(ctx context.Context) render.HTML {
	q := guideQuery(ctx)
	submitted := q.Get("guide-channels-submitted") == "1"
	selected := []string{"email", "slack"}
	if submitted {
		selected = q["guide-channels"]
	}
	readout := "Not submitted yet"
	if submitted {
		readout = "(none)"
		if len(selected) > 0 {
			readout = strings.Join(selected, ", ")
		}
	}
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapSM},
			ui.Form(ui.FormConfig{
				ID:          "guide-channels-form",
				Action:      "/components/checkboxgroup",
				Method:      "GET",
				SubmitLabel: "Inspect query",
			},
				render.VoidTag("input", map[string]string{
					"type":  "hidden",
					"name":  "guide-channels-submitted",
					"value": "1",
				}),
				ui.CheckboxGroup(ui.CheckboxGroupConfig{
					ID:     "guide-channels",
					Name:   "guide-channels",
					Legend: "Alert channels",
					Help:   "Each checked option appends guide-channels=<value>.",
					Options: []ui.CheckboxGroupOption{
						{Label: "Email", Value: "email", Checked: slices.Contains(selected, "email")},
						{Label: "Slack", Value: "slack", Checked: slices.Contains(selected, "slack")},
						{Label: "Webhook", Value: "webhook", Checked: slices.Contains(selected, "webhook")},
						{Label: "SMS (upgrade required)", Value: "sms", Disabled: true},
					},
				}),
			),
			html.Paragraph(html.TextConfig{ExtraAttrs: html.Attrs{"data-guide-channels-payload": ""}},
				render.Text("Received values (guide-channels): "),
				html.Strong(html.TextConfig{}, render.Text(readout)),
			),
		),
	)
}

func exampleCheckboxGroupError(ctx context.Context) render.HTML {
	q := guideQuery(ctx)
	selected := q["guide-regions"]
	errText := "Select at least one region."
	status := ""
	if len(selected) > 0 {
		errText = ""
		status = "Saved regions: " + strings.Join(selected, ", ")
	}
	items := []render.HTML{
		ui.Form(ui.FormConfig{
			ID:          "guide-regions-form",
			Action:      "/components/checkboxgroup#error",
			Method:      "GET",
			SubmitLabel: "Save regions",
		},
			render.VoidTag("input", map[string]string{
				"type":  "hidden",
				"name":  "guide-regions-check",
				"value": "1",
			}),
			ui.CheckboxGroup(ui.CheckboxGroupConfig{
				ID:     "guide-regions",
				Name:   "guide-regions",
				Legend: "Deployment regions",
				Help:   "Choose at least one active region.",
				Error:  errText,
				Options: []ui.CheckboxGroupOption{
					{Label: "US East", Value: "us-east", Checked: slices.Contains(selected, "us-east")},
					{Label: "EU West", Value: "eu-west", Checked: slices.Contains(selected, "eu-west")},
					{Label: "AP South", Value: "ap-south", Checked: slices.Contains(selected, "ap-south")},
				},
			}),
		),
	}
	if status != "" {
		items = append(items, html.Paragraph(html.TextConfig{ExtraAttrs: html.Attrs{"data-guide-regions-status": ""}},
			html.Strong(html.TextConfig{}, render.Text(status)),
		))
	}
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapSM}, items...),
	)
}

func exampleRadioGroupDefault(ctx context.Context) render.HTML {
	q := guideQuery(ctx)
	plan := q.Get("guide-plan")
	submitted := plan != ""
	if plan != "monthly" && plan != "annual" {
		plan = "monthly"
	}
	readout := "Not submitted yet"
	if submitted {
		readout = plan
	}
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapSM},
			ui.Form(ui.FormConfig{
				ID:          "guide-plan-form",
				Action:      "/components/radio",
				Method:      "GET",
				SubmitLabel: "Submit choice",
			},
				ui.RadioGroup(ui.RadioGroupConfig{
					ID:       "guide-plan",
					Name:     "guide-plan",
					Legend:   "Billing cycle",
					Help:     "Use Arrow keys to move selection inside the group.",
					Required: true,
					Options: []ui.RadioGroupOption{
						{Label: "Monthly", Value: "monthly", Checked: plan == "monthly"},
						{Label: "Annual (save 20%)", Value: "annual", Checked: plan == "annual"},
						{Label: "Invoice (enterprise only)", Value: "invoice", Disabled: true},
					},
				}),
			),
			html.Paragraph(html.TextConfig{ExtraAttrs: html.Attrs{"data-guide-radio-payload": ""}},
				render.Text("Submitted billing cycle: "),
				html.Strong(html.TextConfig{}, render.Text(readout)),
			),
		),
	)
}

func exampleRadioStandalone() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapSM},
		ui.Radio(ui.ToggleConfig{
			ID:    "guide-deploy-rolling",
			Name:  "guide-deploy",
			Value: "rolling",
			Label: "Rolling deploy",
			Help:  "Replaces instances one at a time.",
		}),
		ui.Radio(ui.ToggleConfig{
			ID:    "guide-deploy-bluegreen",
			Name:  "guide-deploy",
			Value: "blue-green",
			Label: "Blue-green deploy",
			Help:  "Cuts traffic over after health checks pass.",
		}),
		ui.Radio(ui.ToggleConfig{
			ID:      "guide-deploy-canary",
			Name:    "guide-deploy",
			Value:   "canary",
			Label:   "Canary deploy",
			Checked: true,
			Error:   "Canary routing requires a health-check probe. Pick another strategy or add a probe.",
		}),
	)
}

func exampleSwitchFormSetting(ctx context.Context) render.HTML {
	q := guideQuery(ctx)
	submitted := q.Get("guide-switch-submitted") == "1"
	autoDeploy := !submitted || q.Has("guide-auto-deploy")
	maintenance := q.Has("guide-maintenance")
	readout := "Not submitted yet"
	if submitted {
		format := func(on bool) string {
			if on {
				return "true"
			}
			return "(omitted)"
		}
		readout = fmt.Sprintf("guide-auto-deploy=%s, guide-maintenance=%s", format(autoDeploy), format(maintenance))
	}
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapSM},
			ui.Form(ui.FormConfig{
				ID:          "guide-switch-form",
				Action:      "/components/switch",
				Method:      "GET",
				SubmitLabel: "Save setting",
			},
				render.VoidTag("input", map[string]string{
					"type":  "hidden",
					"name":  "guide-switch-submitted",
					"value": "1",
				}),
				ui.Switch(ui.ToggleConfig{
					ID:      "guide-auto-deploy",
					Name:    "guide-auto-deploy",
					Value:   "true",
					Label:   "Deploy on merge to main",
					Checked: autoDeploy,
					Help:    "Submits guide-auto-deploy=true when on.",
				}),
				ui.Switch(ui.ToggleConfig{
					ID:      "guide-maintenance",
					Name:    "guide-maintenance",
					Value:   "true",
					Label:   "Maintenance mode",
					Checked: maintenance,
					Help:    "Omitted from the query string while off.",
				}),
			),
			html.Paragraph(html.TextConfig{ExtraAttrs: html.Attrs{"data-guide-switch-payload": ""}},
				render.Text("Query received by Go: "),
				html.Strong(html.TextConfig{}, render.Text(readout)),
			),
		),
	)
}

func exampleSwitchErrorAndDisabled() render.HTML {
	return ui.Form(ui.FormConfig{
		ID:          "guide-switch-mfa-form",
		Action:      "/__gallery/demo-form?demo=switch",
		SubmitLabel: "Save policy",
		ExtraAttrs: interactive.Post("/__site/switch/mfa").
			OnSuccessToast("MFA policy saved").Attrs(),
	},
		ui.Switch(ui.ToggleConfig{
			ID:    "guide-enforce-mfa",
			Name:  "enforce_mfa",
			Value: "true",
			Label: "Require MFA for all members",
			Error: "Enable MFA before saving the workspace policy.",
		}),
		ui.Switch(ui.ToggleConfig{
			ID:       "guide-sso",
			Name:     "guide-sso",
			Value:    "true",
			Label:    "SAML single sign-on",
			Disabled: true,
			Help:     "Managed by your identity provider.",
		}),
	)
}

func exampleSignalToggleConsumer() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapSM},
		ui.Cluster(ui.ClusterConfig{},
			ui.SignalToggle(ui.SignalToggleConfig{
				SignalName: "guide-hide-note",
				Label:      "Hide helper note",
			}),
			html.Span(html.TextConfig{},
				render.Text("Signal value: "),
				interactive.BindText(html.Strong(html.TextConfig{}, render.Text("false")), "guide-hide-note"),
			),
		),
		interactive.BindAttr(
			ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD, Outlined: true, ExtraAttrs: html.Attrs{"data-guide-toggle-panel": ""}},
				html.Paragraph(html.TextConfig{}, render.Text("Visible while guide-hide-note is false; hidden when toggled true.")),
			),
			"guide-hide-note",
			"hidden",
		),
	)
}

var guideCompactSlice = store.New("guide").Bool("compact", true)

func exampleSignalToggleSlice(ctx context.Context) render.HTML {
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true},
		ui.Cluster(ui.ClusterConfig{},
			ui.SignalToggle(ui.SignalToggleConfig{
				Slice: guideCompactSlice,
				Label: "Compact density",
				Ctx:   ctx,
			}),
			html.Span(html.TextConfig{},
				render.Text("Store slice (guide.compact): "),
				guideCompactSlice.Bind(ctx, "strong", nil),
			),
		),
	)
}

func exampleSelectPlaceholder(ctx context.Context) render.HTML {
	role := guideQuery(ctx).Get("guide-role")
	readout := "Not submitted yet"
	// Before a submit a reset empties the select. After one the page itself
	// was rendered with the role, so starting over is a fresh page.
	startOver := ui.Button(ui.ButtonConfig{Label: "Start over", Type: "reset", Variant: ui.ButtonGhost})
	if role != "" {
		readout = role
		startOver = ui.LinkButton(ui.LinkButtonConfig{Label: "Start over", Href: "/components/select", Variant: ui.ButtonGhost})
	}
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapSM},
			ui.Form(ui.FormConfig{
				ID:          "guide-role-form",
				Action:      "/components/select",
				Method:      "GET",
				SubmitLabel: "Apply role",
			},
				ui.Select(ui.SelectConfig{
					ID:          "guide-role",
					Name:        "guide-role",
					Label:       "Team role",
					Placeholder: "Choose a role…",
					Selected:    role,
					Required:    true,
					Help:        "Required native select stays invalid until a non-empty option is chosen.",
					Options: []ui.SelectOption{
						{Value: "viewer", Text: "Viewer"},
						{Value: "editor", Text: "Editor"},
						{Value: "admin", Text: "Administrator"},
					},
				}),
				startOver,
			),
			html.Paragraph(html.TextConfig{ExtraAttrs: html.Attrs{"data-guide-select-payload": ""}},
				render.Text("Applied role: "),
				html.Strong(html.TextConfig{}, render.Text(readout)),
			),
		),
	)
}

func exampleSelectStates() render.HTML {
	return ui.Form(ui.FormConfig{
		ID:          "guide-select-states-form",
		Action:      "/__gallery/demo-form?demo=select",
		SubmitLabel: "Save workspace",
		ExtraAttrs: interactive.Post("/__site/select/region").
			OnSuccessToast("Workspace region saved").Attrs(),
	},
		ui.Select(ui.SelectConfig{
			ID:       "guide-tz",
			Name:     "guide-tz",
			Label:    "Time zone",
			Selected: "America/Chicago",
			Options: []ui.SelectOption{
				{Value: "UTC", Text: "UTC"},
				{Value: "America/New_York", Text: "Eastern (New York)"},
				{Value: "America/Chicago", Text: "Central (Chicago)"},
				{Value: "Europe/London", Text: "London"},
			},
		}),
		ui.Select(ui.SelectConfig{
			ID:          "guide-region",
			Name:        "region",
			Label:       "Primary region",
			Placeholder: "Select a region…",
			Help:        "Choose where customer data is stored.",
			Error:       "Choose a region before provisioning.",
			Options: []ui.SelectOption{
				{Value: "us", Text: "United States"},
				{Value: "eu", Text: "European Union"},
			},
		}),
		ui.Select(ui.SelectConfig{
			ID:       "guide-env",
			Name:     "guide-env",
			Label:    "Environment",
			Selected: "prod",
			Disabled: true,
			Options: []ui.SelectOption{
				{Value: "prod", Text: "Production"},
				{Value: "stage", Text: "Staging"},
			},
		}),
	)
}

func exampleComboboxStaticRich() render.HTML {
	return ui.Combobox(ui.ComboboxConfig{
		ID:          "guide-combobox-nav",
		Name:        "guide-component",
		Label:       "Jump to a choice control",
		Placeholder: "Type \"color\" or \"zzz\"…",
		EmptyText:   "No matching choice controls.",
		Options: []ui.ComboboxOption{
			{Label: "Select", Value: "select", Meta: "Native single choice", Href: "/components/select"},
			{Label: "MultiSelect", Value: "multiselect", Meta: "Multiple choices with chips", Href: "/components/multiselect"},
			{Label: "ColorField", Value: "colorfield", Meta: "Hex text and swatch sync", Href: "/components/colorfield"},
			{Label: "DatePicker", Value: "datepicker", Meta: "Calendar grid and ranges", Href: "/components/datepicker"},
			{Label: "Legacy Picker (deprecated)", Value: "legacy", Disabled: true},
		},
	})
}

func exampleComboboxScrolling() render.HTML {
	return ui.Combobox(ui.ComboboxConfig{
		ID:          "guide-combobox-timezone",
		Name:        "guide-timezone",
		Label:       "Deployment time zone",
		Placeholder: "Filter 24 time zones…",
		EmptyText:   "No time zones match your search.",
		Options: []ui.ComboboxOption{
			{Label: "UTC", Value: "UTC", Meta: "UTC+00:00"},
			{Label: "Pacific/Honolulu", Value: "Pacific/Honolulu", Meta: "UTC-10:00"},
			{Label: "America/Anchorage", Value: "America/Anchorage", Meta: "UTC-09:00"},
			{Label: "America/Los_Angeles", Value: "America/Los_Angeles", Meta: "UTC-08:00"},
			{Label: "America/Denver", Value: "America/Denver", Meta: "UTC-07:00"},
			{Label: "America/Chicago", Value: "America/Chicago", Meta: "UTC-06:00"},
			{Label: "America/New_York", Value: "America/New_York", Meta: "UTC-05:00"},
			{Label: "America/Toronto", Value: "America/Toronto", Meta: "UTC-05:00"},
			{Label: "America/Sao_Paulo", Value: "America/Sao_Paulo", Meta: "UTC-03:00"},
			{Label: "Atlantic/Reykjavik", Value: "Atlantic/Reykjavik", Meta: "UTC+00:00"},
			{Label: "Europe/London", Value: "Europe/London", Meta: "UTC+00:00"},
			{Label: "Europe/Dublin", Value: "Europe/Dublin", Meta: "UTC+00:00"},
			{Label: "Europe/Paris", Value: "Europe/Paris", Meta: "UTC+01:00"},
			{Label: "Europe/Berlin", Value: "Europe/Berlin", Meta: "UTC+01:00"},
			{Label: "Europe/Warsaw", Value: "Europe/Warsaw", Meta: "UTC+01:00"},
			{Label: "Europe/Athens", Value: "Europe/Athens", Meta: "UTC+02:00"},
			{Label: "Africa/Johannesburg", Value: "Africa/Johannesburg", Meta: "UTC+02:00"},
			{Label: "Asia/Dubai", Value: "Asia/Dubai", Meta: "UTC+04:00"},
			{Label: "Asia/Kolkata", Value: "Asia/Kolkata", Meta: "UTC+05:30"},
			{Label: "Asia/Bangkok", Value: "Asia/Bangkok", Meta: "UTC+07:00"},
			{Label: "Asia/Singapore", Value: "Asia/Singapore", Meta: "UTC+08:00"},
			{Label: "Asia/Tokyo", Value: "Asia/Tokyo", Meta: "UTC+09:00"},
			{Label: "Australia/Sydney", Value: "Australia/Sydney", Meta: "UTC+10:00"},
			{Label: "Pacific/Auckland", Value: "Pacific/Auckland", Meta: "UTC+12:00"},
		},
	})
}

func exampleMultiSelectDistinctValues(ctx context.Context) render.HTML {
	q := guideQuery(ctx)
	submitted := q.Get("guide-regions-submitted") == "1"
	selected := []string{"us-east-1"}
	if submitted {
		selected = q["guide-regions"]
	}
	readout := "Not submitted yet"
	if submitted {
		readout = "(none)"
		if len(selected) > 0 {
			readout = strings.Join(selected, ", ")
		}
	}
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapSM},
			ui.Form(ui.FormConfig{
				ID:          "guide-regions-form",
				Action:      "/components/multiselect",
				Method:      "GET",
				SubmitLabel: "Inspect query",
			},
				render.VoidTag("input", map[string]string{
					"type":  "hidden",
					"name":  "guide-regions-submitted",
					"value": "1",
				}),
				ui.MultiSelect(ui.MultiSelectConfig{
					ID:          "guide-regions",
					Name:        "guide-regions",
					Label:       "Target regions",
					Placeholder: "No regions chosen",
					Open:        true,
					Options: []ui.MultiSelectOption{
						{Value: "us-east-1", Label: "US East (Virginia)", Selected: slices.Contains(selected, "us-east-1")},
						{Value: "eu-central-1", Label: "EU Central (Frankfurt)", Selected: slices.Contains(selected, "eu-central-1")},
						{Value: "ap-northeast-1", Label: "Asia Pacific (Tokyo)", Selected: slices.Contains(selected, "ap-northeast-1")},
						{Value: "sa-east-1", Label: "South America (São Paulo)", Selected: slices.Contains(selected, "sa-east-1")},
					},
				}),
			),
			html.Paragraph(html.TextConfig{ExtraAttrs: html.Attrs{"data-guide-ms-payload": ""}},
				render.Text("Submitted machine values (guide-regions): "),
				html.Strong(html.TextConfig{}, render.Text(readout)),
			),
		),
	)
}

func exampleTagInputForm(ctx context.Context) render.HTML {
	q := guideQuery(ctx)
	submitted := q.Get("guide-keywords-submitted") == "1"
	values := []string{"ssr", "go"}
	if submitted {
		values = q["guide-keywords"]
	}
	readout := "Not submitted yet"
	if submitted {
		readout = "(none)"
		if len(values) > 0 {
			readout = strings.Join(values, ", ")
		}
	}
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapSM},
			ui.Form(ui.FormConfig{
				ID:          "guide-keywords-form",
				Action:      "/components/taginput",
				Method:      "GET",
				SubmitLabel: "Inspect query",
			},
				render.VoidTag("input", map[string]string{
					"type":  "hidden",
					"name":  "guide-keywords-submitted",
					"value": "1",
				}),
				ui.TagInput(ui.TagInputConfig{
					ID:          "guide-keywords",
					Name:        "guide-keywords",
					Label:       "Release keywords",
					Values:      values,
					Placeholder: "Type a keyword and press Enter or comma…",
					MaxLength:   24,
					Help:        "Duplicates are ignored; Backspace on an empty input removes the last chip.",
				}),
			),
			html.Paragraph(html.TextConfig{ExtraAttrs: html.Attrs{"data-guide-tags-payload": ""}},
				render.Text("Submitted tags (guide-keywords): "),
				html.Strong(html.TextConfig{}, render.Text(readout)),
			),
		),
	)
}

func exampleTagInputDisabled() render.HTML {
	return ui.TagInput(ui.TagInputConfig{
		ID:       "guide-locked-tags",
		Name:     "guide-locked-tags",
		Label:    "Inherited labels",
		Values:   []string{"production", "eu-west"},
		Disabled: true,
		Help:     "Disabled prevents adding or removing chips.",
	})
}

func queryInt(q url.Values, key string, fallback int) int {
	if raw := q.Get(key); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil {
			return v
		}
	}
	return fallback
}

func exampleSegmentedFormAndRPC(ctx context.Context) render.HTML {
	density := guideQuery(ctx).Get("guide-density")
	submitted := density != ""
	if density != "compact" && density != "comfortable" {
		density = "comfortable"
	}
	readout := "Not submitted yet"
	if submitted {
		readout = density
	}
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapMD},
			ui.Form(ui.FormConfig{
				ID:          "guide-density-form",
				Action:      "/components/segmented",
				Method:      "GET",
				SubmitLabel: "Apply density",
			},
				ui.Stack(ui.StackConfig{Gap: ui.GapXS},
					html.Paragraph(html.TextConfig{},
						html.Strong(html.TextConfig{}, render.Text("Layout density")),
						render.Text(" — submits with the form; Spacious is disabled."),
					),
					ui.SegmentedControl(ui.SegmentedControlConfig{
						ID:       "guide-density",
						Name:     "guide-density",
						Label:    "Density",
						Selected: density,
						Options: []ui.SegmentedOption{
							{Label: "Compact", Value: "compact"},
							{Label: "Comfortable", Value: "comfortable"},
							{Label: "Spacious", Value: "spacious", Disabled: true},
						},
					}),
				),
			),
			html.Paragraph(html.TextConfig{ExtraAttrs: html.Attrs{"data-guide-segmented-payload": ""}},
				render.Text("Submitted density: "),
				html.Strong(html.TextConfig{}, render.Text(readout)),
			),
			ui.Form(ui.FormConfig{
				ID:          "guide-billing-rpc",
				Action:      "/__site/toggle/noop",
				SubmitLabel: "Save interval",
			},
				ui.Stack(ui.StackConfig{Gap: ui.GapXS},
					html.Paragraph(html.TextConfig{},
						html.Strong(html.TextConfig{}, render.Text("Billing interval")),
						render.Text(" — POSTs on change via RPCPath without changing the URL."),
					),
					ui.SegmentedControl(ui.SegmentedControlConfig{
						ID:       "guide-billing",
						Name:     "guide-billing",
						Label:    "Billing interval",
						Selected: "monthly",
						RPCPath:  "/__site/toggle/noop",
						Options: []ui.SegmentedOption{
							{Label: "Monthly", Value: "monthly"},
							{Label: "Annual", Value: "annual"},
						},
					}),
				),
			),
		),
	)
}

func exampleSegmentedVsLinks(ctx context.Context) render.HTML {
	view := guideQuery(ctx).Get("guide-view")
	if view != "cards" && view != "timeline" {
		view = "table"
	}
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapSM},
			ui.SegmentedLinks(ui.SegmentedLinksConfig{
				Label: "Project list view",
				Items: []ui.SegmentLink{
					{Text: "Table", Href: "/components/segmented?guide-view=table#links", Current: view == "table"},
					{Text: "Cards", Href: "/components/segmented?guide-view=cards#links", Current: view == "cards"},
					{Text: "Timeline", Href: "/components/segmented?guide-view=timeline#links", Current: view == "timeline"},
				},
			}),
			html.Paragraph(html.TextConfig{ExtraAttrs: html.Attrs{"data-guide-segmented-view": ""}},
				render.Text("Active URL view (?guide-view="),
				html.Strong(html.TextConfig{}, render.Text(view)),
				render.Text(") — try browser Back after switching."),
			),
		),
	)
}

func exampleSliderSteps(ctx context.Context) render.HTML {
	q := guideQuery(ctx)
	val := queryInt(q, "guide-concurrency", 8)
	readout := "Not submitted yet"
	if q.Has("guide-concurrency") {
		readout = strconv.Itoa(val)
	}
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapSM},
			ui.Form(ui.FormConfig{
				ID:          "guide-slider-form",
				Action:      "/components/slider",
				Method:      "GET",
				SubmitLabel: "Submit value",
			},
				ui.Slider(ui.SliderConfig{
					ID:             "guide-concurrency",
					Name:           "guide-concurrency",
					Label:          "Worker concurrency",
					Min:            2,
					Max:            32,
					Step:           2,
					Value:          val,
					ShowValue:      true,
					ShowEdgeLabels: true,
				}),
			),
			html.Paragraph(html.TextConfig{ExtraAttrs: html.Attrs{"data-guide-slider-payload": ""}},
				render.Text("Submitted concurrency: "),
				html.Strong(html.TextConfig{}, render.Text(readout)),
			),
		),
	)
}

func exampleSliderDisabled() render.HTML {
	return ui.Slider(ui.SliderConfig{
		ID:             "guide-rate-limit",
		Name:           "guide-rate-limit",
		Label:          "Quota ceiling (locked)",
		Min:            0,
		Max:            500,
		Step:           25,
		Value:          250,
		ShowValue:      true,
		ShowEdgeLabels: true,
		Disabled:       true,
	})
}

func exampleRangeSliderCloseValues(ctx context.Context) render.HTML {
	q := guideQuery(ctx)
	lo := queryInt(q, "guide-latency-min", 85)
	hi := queryInt(q, "guide-latency-max", 100)
	readout := "Not submitted yet"
	if q.Has("guide-latency-min") || q.Has("guide-latency-max") {
		readout = fmt.Sprintf("guide-latency-min=%d, guide-latency-max=%d", lo, hi)
	}
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapSM},
			ui.Form(ui.FormConfig{
				ID:          "guide-range-form",
				Action:      "/components/rangeslider",
				Method:      "GET",
				SubmitLabel: "Apply range",
			},
				ui.RangeSlider(ui.RangeSliderConfig{
					ID:        "guide-latency",
					Name:      "guide-latency",
					Label:     "Target latency (ms)",
					Min:       0,
					Max:       200,
					Step:      5,
					ValueLow:  &lo,
					ValueHigh: &hi,
					ShowValue: true,
				}),
			),
			html.Paragraph(html.TextConfig{ExtraAttrs: html.Attrs{"data-guide-range-payload": ""}},
				render.Text("Submitted bounds: "),
				html.Strong(html.TextConfig{}, render.Text(readout)),
			),
		),
	)
}

func exampleRangeSliderDisabled() render.HTML {
	return ui.RangeSlider(ui.RangeSliderConfig{
		ID:        "guide-budget",
		Name:      "guide-budget",
		Label:     "Locked budget band",
		Min:       0,
		Max:       500,
		Step:      50,
		ValueLow:  new(150),
		ValueHigh: new(350),
		ShowValue: true,
		Disabled:  true,
	})
}

func exampleRatingFormSubmit(ctx context.Context) render.HTML {
	q := guideQuery(ctx)
	score := queryInt(q, "guide-score", 3)
	readout := "Not submitted yet"
	if q.Has("guide-score") {
		readout = fmt.Sprintf("%d / 5", score)
	}
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapSM},
			ui.Form(ui.FormConfig{
				ID:          "guide-rating-form",
				Action:      "/components/rating",
				Method:      "GET",
				SubmitLabel: "Submit rating",
			},
				ui.RatingInput(ui.RatingConfig{
					ID:    "guide-score",
					Name:  "guide-score",
					Label: "Support experience",
					Max:   5,
					Value: score,
				}),
			),
			html.Paragraph(html.TextConfig{ExtraAttrs: html.Attrs{"data-guide-rating-payload": ""}},
				render.Text("Submitted score: "),
				html.Strong(html.TextConfig{}, render.Text(readout)),
			),
		),
	)
}

func exampleRatingVariants() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		ui.RatingInput(ui.RatingConfig{
			ID:    "guide-hearts",
			Name:  "guide-hearts",
			Label: "Favorite score",
			Max:   5,
			Value: 4,
			Shape: ui.RatingShapeHeart,
			Size:  ui.RatingSizeLarge,
		}),
		ui.RatingInput(ui.RatingConfig{
			ID:       "guide-locked-rating",
			Name:     "guide-locked-rating",
			Label:    "Closed poll rating",
			Max:      5,
			Value:    5,
			Disabled: true,
		}),
		ui.Cluster(ui.ClusterConfig{Gap: ui.GapMD, Align: ui.AlignCenter},
			ui.Cluster(ui.ClusterConfig{Gap: ui.GapXS, Align: ui.AlignCenter},
				ui.Rating(ui.RatingDisplayConfig{
					ID:    "guide-readonly-avg",
					Value: 4.8,
					Max:   5,
					Size:  ui.RatingSizeLarge,
				}),
				ui.Muted(render.Text("4.8")),
			),
			ui.Cluster(ui.ClusterConfig{Gap: ui.GapXS, Align: ui.AlignCenter},
				ui.Rating(ui.RatingDisplayConfig{
					ID:    "guide-readonly-mid",
					Value: 3.3,
					Max:   5,
					Size:  ui.RatingSizeLarge,
				}),
				ui.Muted(render.Text("3.3")),
			),
			ui.Link(ui.LinkConfig{
				Href: "/components/rating-display",
				Text: "Read-only Rating guide",
			}),
		),
	)
}

func exampleColorPickerSubmit(ctx context.Context) render.HTML {
	q := guideQuery(ctx)
	hex := q.Get("guide-brand-hex")
	readout := "Not submitted yet"
	if hex != "" {
		readout = hex
	} else {
		hex = "#1d4ed8"
	}
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapSM},
			ui.Form(ui.FormConfig{
				ID:          "guide-color-form",
				Action:      "/components/colorpicker",
				Method:      "GET",
				SubmitLabel: "Submit color",
			},
				ui.ColorPicker(ui.ColorPickerConfig{
					ID:    "guide-brand-hex",
					Name:  "guide-brand-hex",
					Label: "Brand color",
					Value: hex,
				}),
			),
			html.Paragraph(html.TextConfig{ExtraAttrs: html.Attrs{"data-guide-colorpicker-payload": ""}},
				render.Text("Submitted hex: "),
				html.Strong(html.TextConfig{}, render.Text(readout)),
			),
		),
	)
}

func exampleColorPickerDisabled() render.HTML {
	return ui.ColorPicker(ui.ColorPickerConfig{
		ID:       "guide-locked-hex",
		Name:     "guide-locked-hex",
		Label:    "System accent (locked)",
		Value:    "#0f766e",
		Disabled: true,
	})
}

func exampleColorFieldInFormField(ctx context.Context) render.HTML {
	q := guideQuery(ctx)
	val := q.Get("guide-primary-color")
	readout := "Not submitted yet"
	if val != "" {
		readout = val
	} else {
		val = "#2563EB"
	}
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapSM},
			ui.Form(ui.FormConfig{
				ID:          "guide-colorfield-form",
				Action:      "/components/colorfield",
				Method:      "GET",
				SubmitLabel: "Inspect query",
			},
				ui.FormField(ui.FormFieldConfig{
					Label: "Primary color",
					For:   "guide-primary-color",
					Help:  "Pick from the swatch or type #rgb / #rrggbb.",
					Input: func(c headless.FieldControl) render.HTML {
						return ui.ColorField(ui.ColorFieldConfig{
							Name:        "guide-primary-color",
							Value:       val,
							SwatchLabel: "Primary color",
							Field:       c,
						})
					},
				}),
			),
			html.Paragraph(html.TextConfig{ExtraAttrs: html.Attrs{"data-guide-colorfield-payload": ""}},
				render.Text("Submitted color text: "),
				html.Strong(html.TextConfig{}, render.Text(readout)),
			),
		),
	)
}

func exampleColorFieldInvalidText() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		ui.FormField(ui.FormFieldConfig{
			Label: "Invalid hex input",
			For:   "guide-bad-color",
			Help:  "Non-hex text marks the shell invalid without erasing what was typed.",
			Input: func(c headless.FieldControl) render.HTML {
				return ui.ColorField(ui.ColorFieldConfig{
					Name:        "guide-bad-color",
					Value:       "not-a-color",
					SwatchLabel: "Invalid hex input",
					Field:       c,
				})
			},
		}),
		ui.FormField(ui.FormFieldConfig{
			Label: "Shorthand hex",
			For:   "guide-short-color",
			Help:  "Three-digit #rgb expands onto the swatch on input.",
			Input: func(c headless.FieldControl) render.HTML {
				return ui.ColorField(ui.ColorFieldConfig{
					Name:        "guide-short-color",
					Value:       "#0af",
					SwatchLabel: "Shorthand hex",
					Field:       c,
				})
			},
		}),
		ui.FormField(ui.FormFieldConfig{
			Label: "Locked token color",
			For:   "guide-disabled-color",
			Help:  "Disabled locks both the swatch and the hex text input.",
			Input: func(c headless.FieldControl) render.HTML {
				return ui.ColorField(ui.ColorFieldConfig{
					Name:        "guide-disabled-color",
					Value:       "#0F766E",
					SwatchLabel: "Locked token color",
					Disabled:    true,
					Field:       c,
				})
			},
		}),
	)
}

func exampleDateFieldBounds(ctx context.Context) render.HTML {
	q := guideQuery(ctx)
	val := q.Get("guide-release-date")
	readout := "Not submitted yet"
	if val != "" {
		readout = val
	} else {
		val = "2026-09-15"
	}
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapSM},
			ui.Form(ui.FormConfig{
				ID:          "guide-datefield-form",
				Action:      "/components/datefield",
				Method:      "GET",
				SubmitLabel: "Submit date",
			},
				ui.DateField(ui.DateFieldConfig{
					ID:       "guide-release-date",
					Name:     "guide-release-date",
					Label:    "Target release date",
					Value:    val,
					Min:      "2026-09-01",
					Max:      "2026-09-30",
					Required: true,
					Help:     "Restricted to September 2026.",
				}),
			),
			html.Paragraph(html.TextConfig{ExtraAttrs: html.Attrs{"data-guide-datefield-payload": ""}},
				render.Text("Submitted ISO date: "),
				html.Strong(html.TextConfig{}, render.Text(readout)),
			),
		),
	)
}

func exampleDateFieldErrorAndAlternative(ctx context.Context) render.HTML {
	q := guideQuery(ctx)
	val := q.Get("guide-expiry-date")
	if val == "" {
		val = "2025-12-31"
	}
	var errMsg, status string
	if parsed, err := time.Parse(time.DateOnly, val); err != nil {
		errMsg = "Enter a valid YYYY-MM-DD date."
	} else if parsed.Year() < 2026 {
		errMsg = "Renewal date must be in 2026 or later."
	} else {
		status = "Renewal scheduled for " + val + "."
	}
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		ui.Form(ui.FormConfig{
			ID:          "guide-datefield-renewal-form",
			Action:      "/components/datefield",
			Method:      "GET",
			NoValidate:  true,
			SubmitLabel: "Save renewal",
		},
			ui.DateField(ui.DateFieldConfig{
				ID:    "guide-expiry-date",
				Name:  "guide-expiry-date",
				Label: "Certificate renewal",
				Value: val,
				Min:   "2026-01-01",
				Error: errMsg,
			}),
		),
		func() render.HTML {
			if status == "" {
				return ""
			}
			return html.Paragraph(html.TextConfig{ExtraAttrs: html.Attrs{"data-guide-datefield-renewal": ""}},
				html.Strong(html.TextConfig{}, render.Text(status)),
			)
		}(),
		ui.Cluster(ui.ClusterConfig{},
			ui.LinkButton(ui.LinkButtonConfig{
				Label:   "Need ranges or blocked days? See DatePicker",
				Href:    "/components/datepicker",
				Variant: ui.ButtonSecondary,
			}),
		),
	)
}

func guideSingleDateConfig(ctx context.Context, month, val string) ui.DatePickerConfig {
	if month == "" {
		month = "2026-12"
	}
	if val == "" {
		val = "2026-12-10"
	}
	return ui.DatePickerConfig{
		ID:         "guide-appointment",
		Name:       "guide-appointment",
		Label:      "Consultation day",
		Value:      val,
		Month:      month,
		MonthParam: "single_month",
		Today:      "2026-12-02",
		Min:        "2026-11-01",
		Max:        "2027-01-31",
		Endpoint:   "/__site/datepicker/single-month",
		Path:       "/components/datepicker",
		Help:       "Pick a day on the calendar or enter a date in the input (submits ISO YYYY-MM-DD).",
		Ctx:        ctx,
	}
}

func serveGuideSingleDateMonth(w http.ResponseWriter, r *http.Request) {
	cfg := guideSingleDateConfig(r.Context(), r.URL.Query().Get("single_month"), r.URL.Query().Get("guide-appointment"))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprint(w, string(ui.DatePickerMonth(cfg)))
}

func exampleDatePickerSingle(ctx context.Context) render.HTML {
	q := guideQuery(ctx)
	val := q.Get("guide-appointment")
	readout := "Not submitted yet"
	if val != "" {
		readout = val
	}
	cfg := guideSingleDateConfig(ctx, q.Get("single_month"), val)
	cfg.Query = q
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapSM},
			ui.Form(ui.FormConfig{
				ID:          "guide-appointment-form",
				Action:      "/components/datepicker",
				Method:      "GET",
				SubmitLabel: "Book day",
			},
				ui.DatePicker(cfg),
			),
			html.Paragraph(html.TextConfig{ExtraAttrs: html.Attrs{"data-guide-dp-single-payload": ""}},
				render.Text("Booked day: "),
				html.Strong(html.TextConfig{}, render.Text(readout)),
			),
		),
	)
}

func exampleDatePickerRangeAndRefused(ctx context.Context) render.HTML {
	q := guideQuery(ctx)
	cfg := gallery.DatePickerDemoFor(ctx, q.Get("month"))
	cfg.Path = "/components/datepicker"
	cfg.Query = q
	start, end := q.Get("check_in"), q.Get("check_out")
	readout := "Not submitted yet"
	if start != "" || end != "" {
		cfg.Range.Start = start
		cfg.Range.End = end
		readout = fmt.Sprintf("%s → %s", start, end)
	}
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapSM},
			ui.Form(ui.FormConfig{
				ID:          "guide-stay-form",
				Action:      "/components/datepicker#range",
				Method:      "GET",
				SubmitLabel: "Reserve range",
			},
				ui.DatePicker(cfg),
			),
			html.Paragraph(html.TextConfig{ExtraAttrs: html.Attrs{"data-guide-dp-range-payload": ""}},
				render.Text("Reserved range: "),
				html.Strong(html.TextConfig{}, render.Text(readout)),
			),
		),
	)
}

func formatLocalToUTC(wall, tz string) string {
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return wall + " (" + tz + ")"
	}
	parsed, err := time.ParseInLocation("2006-01-02T15:04", wall, loc)
	if err != nil {
		return wall + " (" + tz + ")"
	}
	return fmt.Sprintf("%s in %s → %s", wall, tz, parsed.UTC().Format(time.RFC3339))
}

func exampleDateTimeWithTimezone(ctx context.Context) render.HTML {
	q := guideQuery(ctx)
	wall := q.Get("guide-publish-at")
	tz := q.Get("guide-publish-tz")
	submitted := wall != ""
	if wall == "" {
		wall = "2026-10-15T14:30"
	}
	if tz == "" {
		tz = "America/New_York"
	}
	readout := "Not submitted yet"
	if submitted {
		readout = formatLocalToUTC(wall, tz)
	}
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapSM},
			ui.Form(ui.FormConfig{
				ID:          "guide-schedule-form",
				Action:      "/components/datetimefield",
				Method:      "GET",
				SubmitLabel: "Inspect query",
			},
				ui.DateTimeField(ui.DateTimeFieldConfig{
					ID:       "guide-publish-at",
					Name:     "guide-publish-at",
					Label:    "Publish at",
					Value:    wall,
					Min:      "2026-10-01T00:00",
					Max:      "2026-12-31T23:59",
					Required: true,
					Help:     "Submits YYYY-MM-DDTHH:MM without a timezone offset.",
				}),
				ui.Select(ui.SelectConfig{
					ID:       "guide-publish-tz",
					Name:     "guide-publish-tz",
					Label:    "Interpret in timezone",
					Selected: tz,
					Options: []ui.SelectOption{
						{Value: "UTC", Text: "UTC"},
						{Value: "America/New_York", Text: "America/New_York"},
						{Value: "Europe/Berlin", Text: "Europe/Berlin"},
						{Value: "Asia/Tokyo", Text: "Asia/Tokyo"},
					},
				}),
			),
			html.Paragraph(html.TextConfig{ExtraAttrs: html.Attrs{"data-guide-datetime-payload": ""}},
				render.Text("Interpreted by Go: "),
				html.Strong(html.TextConfig{}, render.Text(readout)),
			),
		),
	)
}

func exampleDateTimeSecondsAndError(ctx context.Context) render.HTML {
	q := guideQuery(ctx)
	val := q.Get("guide-window-end")
	if val == "" {
		val = "2026-10-15T02:00:00"
	}
	var errMsg, status string
	if val <= "2026-10-15T02:30:00" {
		errMsg = "Cutoff must be after the 02:30:00 start window."
	} else {
		status = "Maintenance cutoff saved: " + val
	}
	return ui.Stack(ui.StackConfig{Gap: ui.GapSM},
		ui.Form(ui.FormConfig{
			ID:          "guide-datetime-cutoff-form",
			Action:      "/components/datetimefield",
			Method:      "GET",
			NoValidate:  true,
			SubmitLabel: "Save cutoff",
		},
			ui.DateTimeField(ui.DateTimeFieldConfig{
				ID:    "guide-window-end",
				Name:  "guide-window-end",
				Label: "Maintenance cutoff",
				Value: val,
				Step:  1,
				Help:  "Start window is 2026-10-15 02:30:00.",
				Error: errMsg,
			}),
		),
		func() render.HTML {
			if status == "" {
				return ""
			}
			return html.Paragraph(html.TextConfig{ExtraAttrs: html.Attrs{"data-guide-datetime-cutoff": ""}},
				html.Strong(html.TextConfig{}, render.Text(status)),
			)
		}(),
	)
}

func exampleTimePickerSubmit(ctx context.Context) render.HTML {
	q := guideQuery(ctx)
	val := q.Get("guide-standup")
	readout := "Not submitted yet"
	if val != "" {
		readout = val
	} else {
		val = "09:30"
	}
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Outlined: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapSM},
			ui.Form(ui.FormConfig{
				ID:          "guide-time-form",
				Action:      "/components/timepicker",
				Method:      "GET",
				SubmitLabel: "Inspect query",
			},
				ui.TimePicker(ui.TimePickerConfig{
					ID:       "guide-standup",
					Name:     "guide-standup",
					Label:    "Daily stand-up",
					Value:    val,
					Min:      "08:00",
					Max:      "18:00",
					Step:     900,
					Required: true,
					Help:     "Type digits or use ArrowUp/ArrowDown; submits 24-hour HH:MM.",
				}),
			),
			html.Paragraph(html.TextConfig{ExtraAttrs: html.Attrs{"data-guide-time-payload": ""}},
				render.Text("Submitted 24-hour time: "),
				html.Strong(html.TextConfig{}, render.Text(readout)),
			),
		),
	)
}

func exampleTimePickerStates(ctx context.Context) render.HTML {
	q := guideQuery(ctx)
	cutoff := q.Get("guide-cutoff")
	if cutoff == "" {
		cutoff = "19:00"
	}
	var cutoffErr, cutoffStatus string
	if cutoff > "17:00" {
		cutoffErr = "Choose 17:00 or earlier."
	} else {
		cutoffStatus = "Same-day cutoff saved: " + cutoff
	}
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		ui.TimePicker(ui.TimePickerConfig{
			ID:    "guide-sync-time",
			Name:  "guide-sync-time",
			Label: "Exact snapshot time",
			Value: "04:15:30",
			Step:  1,
			Help:  "Step: 1 exposes the seconds segment.",
		}),
		ui.Form(ui.FormConfig{
			ID:          "guide-time-cutoff-form",
			Action:      "/components/timepicker",
			Method:      "GET",
			NoValidate:  true,
			SubmitLabel: "Save cutoff",
		},
			ui.TimePicker(ui.TimePickerConfig{
				ID:    "guide-cutoff",
				Name:  "guide-cutoff",
				Label: "Same-day cutoff",
				Value: cutoff,
				Max:   "17:00",
				Help:  "Orders after 17:00 ship the next business day.",
				Error: cutoffErr,
			}),
		),
		func() render.HTML {
			if cutoffStatus == "" {
				return ""
			}
			return html.Paragraph(html.TextConfig{ExtraAttrs: html.Attrs{"data-guide-time-cutoff": ""}},
				html.Strong(html.TextConfig{}, render.Text(cutoffStatus)),
			)
		}(),
		ui.TimePicker(ui.TimePickerConfig{
			ID:       "guide-quiet-start",
			Name:     "guide-quiet-start",
			Label:    "Quiet hours start (locked)",
			Value:    "22:00",
			Disabled: true,
		}),
	)
}
