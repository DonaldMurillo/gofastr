# Form module

GoFastr ships accessible, server-first form primitives in `core-ui/html` and `framework/ui`. All components pass axe-core 4.10 with zero violations and work without client-side JavaScript for core submission.

## Component inventory

### Containers & typed fields (`framework/ui`)

| Component | Purpose |
|---|---|
| `ui.Form` | `<form>` wrapper with `Action`, `Method`, `ID`, optional `Errors` (`FieldErrors`), `SubmitFullWidth`, `Multipart` (`multipart/form-data`), and `LeaveGuard` |
| `ui.FormFrame` | Container-query two-column record form (`Main` ≤45rem + `Side` rail with `SideWidth` and sticky `SidePanel`, stacking below 48rem) |
| `ui.FormField` / `ui.FormFieldFor` | Label + control builder (`headless.FieldControl`) + help/error wiring (`for`/`id`, `aria-describedby`, `aria-invalid`) |
| `ui.TextField` / `ui.NumberField` | Self-labeled native text and number inputs |
| `ui.DateField` / `ui.DateTimeField` | Self-labeled native `<input type="date">` / `datetime-local` pickers (locale-aware, zero JS) |
| `ui.DatePicker` | Inline WAI-ARIA calendar beside a native date input (only for ranges, disabled days, or day notes) |
| `ui.ValidationSummary` | `<div role="alert">` error list with anchor links to each invalid field |

### Specialized inputs & patterns (`framework/ui` & `core-ui/html`)

| Component | Self-labeled | Runtime JS | Notes |
|---|:---:|:---:|---|
| `ui.Checkbox` / `ui.Radio` / `ui.Switch` | ✓ | — | One labelled choice. `html.Checkbox` / `html.Radio` are the bare `<input>` with no label |
| `ui.PasswordInput` | ✗ (use `FormField`) | ✓ (`headless`) | Show/hide toggle, no spellcheck/autocapitalize |
| `ui.OneTimeCode` | ✗ (use `FormField`) | optional (`headless-otp`) | Segmented per-digit cells backed by a canonical `autocomplete="one-time-code"` text input (works without JS) |
| `ui.SearchInput` | ✓ | ✓ (`searchinput`) | Renders its own `<label>`; clear button; `<form>` in a `<search>` landmark when `Action` is set |
| `ui.InputGroup` | ✗ (use `FormField`) | — | Prefix/suffix adornments |
| `ui.NumberInput` | ✓ | ✓ (`headless-controls`) | Stepper +/− controls |
| `ui.ColorPicker` / `ui.RatingInput` | ✓ | — | Native color input; star rating built on radios |
| `ui.ColorField` | ✗ (use `FormField`; `SwatchLabel` is always required) | ✓ (`headless`) | Swatch beside a hex text input; `SwatchLabel` is the text input's `aria-label` unless `TextLabel` or `TextAttrs` names it, and wins over the `FormField` label; an empty one panics. The swatch is named by the localized `PickColor` string with `Name` filled in ("Pick" plus `Name` in English) |
| `ui.TextArea` | ✓ | ✓ (`textarea`) | Optional `Autogrow: true` |
| `ui.RadioGroup` / `ui.CheckboxGroup` | ✓ (`<fieldset>`) | — | Group-level legend and error |
| `ui.ConditionalField` | — | ✓ (`headless-when`) | Show/hide + disable by `WhenValue` or `WhenValues` |
| `ui.StepWizard` | — | optional (`headless-wizard`) | Server-driven multi-step form with error summary, default `data-cui-spa` on `GET`, and auto `_csrf` on `POST` |
| `ui.FormRepeater` / `ui.Repeater` | — | optional (`headless-collections`) | Repeating rows via `name_add` / `name_remove` (or `RPCPath` island on `Repeater`) |
| `ui.FileUpload` / `ui.FileDropzone` | ✓ | optional (`headless`, `headless-upload`, `headless-upload-preview`, `headless-upload-transfer`, `headless-upload-chunked`, `headless-upload-form`, `filedropzone`) | Native `<input type="file">` pickers supporting dropzone, compact button (`FileUploadButton`), avatar (`FileUploadAvatar`), cover (`FileUploadCover`), and strip (`FilePreviewStrip`) previews via CSP-safe `FileReader.readAsDataURL` + `img.decode()`, `CurrentPreviewURL`, multi-file queues (`Append`, `MaxFiles`, `MaxTotalMB`, `Paste`, `Removable`), and opt-in XHR/direct/presigned/chunked `Upload` transfers |
| `ui.FileTrigger` | — | optional (`headless-upload`) | Standalone native `<label for="...">` styled as a button (zero JS, iOS Safari user-gesture reliable) for placing custom file-picker triggers anywhere |

**Self-labeled** components render their own `<label>` or `<fieldset>`—do not wrap them in `ui.FormField`. For input types without a dedicated wrapper (`email`, `tel`, `url`, `file`), render `ui.Control` inside a `ui.FormField` builder.

## Dates, times & `ui.DatePicker`

Prefer `ui.DateField` and `ui.DateTimeField` for ordinary dates—they use the platform's accessible native picker and submit standard HTML formats (`2026-07-22`, `2026-07-22T09:30`). Always validate bounds on the server.

Reach for `ui.DatePicker` only when you need date ranges, blocked/booked dates, or per-day notes ("2 left"). It keeps the native `<input type="date">` for form submission and swaps months via an island endpoint returning `ui.DatePickerMonth` (with plain `?month=` fallback links when JS is off):

<!-- gofastr:compile
import "net/http"
import "github.com/DonaldMurillo/gofastr/framework/ui"
func today(*http.Request) string { return "2026-11-02" }
-->
```go
func stay(r *http.Request) ui.DatePickerConfig {
	return ui.DatePickerConfig{
		ID: "stay", Label: "Your stay", Endpoint: "/book/month",
		Range: &ui.DatePickerRange{StartName: "check_in", EndName: "check_out"},
		Month: r.URL.Query().Get("month"),
		Today: today(r), Min: today(r),
		Days: map[string]ui.DatePickerDay{
			"2026-11-13": {Disabled: true, Note: "Full"},
			"2026-11-14": {Note: "2 left"},
		},
		Ctx: r.Context(),
	}
}

func bookMonth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(ui.DatePickerMonth(stay(r))))
}
```

Pass the page's constant `Path` (never `r.URL.Path`), read `?month=` in both the page and month endpoint, validate submitted dates/ranges server-side, and parse untrusted input before passing to `Today`/`Min`/`Max` (invalid config dates panic at render).

Pass the same request locale to the page and month endpoint. The grid, caption, day labels, and month navigation follow that locale's calendar. Pass `Month` through from the query as shown above. Calendars with Gregorian month boundaries use `YYYY-MM` links. Calendars with different month boundaries use a `YYYY-MM-DD` reference date for the displayed month. Form values, bounds, and keys in `Days` all use Gregorian `YYYY-MM-DD`.

An empty or invalid `Month` uses `Value`, `Range.Start`, `Today`, or the current date, in that order. For an example of generating `Days` across a locale's month boundaries, see `gallery.DatePickerDemoFor(ctx, month)`, which the component gallery uses for its booking demo.

## Validation

Use `ui.FieldErrors` (`map[string]string` keyed by HTML `name`) with `ui.Form` (set `ID` so focus jumps to the summary on failed submit) and `ui.FormFieldFor`:

```go
errs := ui.FieldErrors{
    "email": "Please enter a valid email address.",
    "name":  "Name is required.",
}

ui.Form(ui.FormConfig{Action: "/submit", Method: "POST", ID: "signup", Errors: errs},
    ui.FormFieldFor(errs, "email", ui.FormFieldConfig{
        Label: "Email", For: "f-email",
        Input: func(c headless.FieldControl) render.HTML {
            return ui.Control(ui.ControlConfig{Field: c, Type: "email", Name: "email"})
        },
    }),
)
```

For standalone summaries, render `ui.ValidationSummary` with `FieldLabels` and `FieldIDs`. Invalid fields highlight client-side on `:user-invalid` once touched, and setting `Live: true` on `ValidationSummaryConfig` (or `headless.ValidationSummaryProps`) renders a hidden summary shell (`data-hui-validation-live`) that `headless-validity` populates immediately from native HTML constraints (`required`, `pattern` + `title`, `min`/`max`, `type`) on blur or submit without a round-trip while keeping server-rendered errors authoritative.

## Form patterns

- **Client-side GET forms by default (`ui.Form`) and opt-in `SPA` (`ui.Form`, `headless.Form`):** `ui.Form` with `Method: "GET"` emits `data-cui-spa` automatically so filters, search forms, and query-driven controls swap the page in place without a full reload or losing scroll position. Set `NativeSubmit: true` to force a full document GET navigation, or set `SPA: true` on a `ui.Form` `POST` form (or `headless.FormProps.SPA` for GET or POST) to opt in to `data-cui-spa` (plain `POST` stays native by default for auth/redirect flows, while mutations use `interactive.Post` / `data-cui-rpc`).
- **Conditional fields (`ui.ConditionalField`):** Renders visible on SSR (accessible without JS); `headless-when` hides and disables non-matching regions (`WhenValue` or `WhenValues`, mutually exclusive, non-empty) so hidden controls don't submit. Still validate on the server.
- **Record form frame (`ui.FormFrame`):** Two-column layout switching via container query at 48rem (`SideWidth`: `FormFrameSideNarrow` 12rem, default 16rem, `FormFrameSideWide` 22rem; `SidePanel: true` for a sticky bordered rail). Set `Wide: true` on `ui.Form` (which otherwise caps width at `--ui-form-max`, 42rem) so `FormFrame` has room to split.
- **Step wizard (`ui.StepWizard`):** Server-driven multi-step form (`POST` default, or `GET`); pass `ID`, `CurrentStep`, and `Errors` to focus the validation summary on failure. `GET` wizards emit `data-cui-spa` automatically when `Island` is unset (`NativeSubmit: true` opts out); `POST` wizards stay native unless `SPA: true` or `Island` is set and auto-stamp masked `_csrf` when `Ctx` carries a CSRF token (setting both `SPA` and `NativeSubmit` panics).
- **Repeaters (`ui.FormRepeater`, `ui.Repeater`):** Server-driven dynamic rows (`MinItems`, `MaxItems`, `AddLabel`, `RemoveLabel`, `AddIcon`/`RemoveIcon`/`AddIconOnly`/`RemoveIconOnly`) backed by `name_add`/`name_remove` submit fields; `ui.Repeater` also supports `Template`, `Class`, and in-place island updates via `RPCPath`. For custom button placement (behavior-only mode), set `HideAdd` / `HideRemove` and place `ui.RepeaterAddButton` (e.g. in `Header`) and `ui.RepeaterRemoveButton` (inside each row) while keeping focus-restore and Enter-key forwarding.

Live demos of all form components are served at `/components/?group=forms` in `examples/site`.

## Common mistakes

- **Wrapping self-labeled components in `ui.FormField`.** `SearchInput`, `NumberInput`, `TextArea`, `RadioGroup`, `CheckboxGroup`, `ColorPicker`, and `RatingInput` render their own label/fieldset—wrapping them produces duplicate labels and axe failures.
- **Mismatching `FormFieldConfig.For` and the input `ID`.** Use the `headless.FieldControl` handed to `FormField`'s `Input` builder so `id`, `aria-describedby`, and `aria-invalid` always match.
- **Using camelCase keys in `ui.FieldErrors`.** Keys must match the HTML `name` attribute (typically `snake_case`) or errors won't attach to the field.
- **Assuming `ConditionalField` skips server validation.** Hidden regions are disabled in JS, not omitted from the server's POST handler—validate all submitted fields on the server.
- **Rebuilding a custom calendar popup.** Use `ui.DateField` / `ui.DateTimeField` for ordinary dates and `ui.DatePicker` only for ranges, blocked days, or day notes.
