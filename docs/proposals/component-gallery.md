# Components: find a control, try it, copy the Go

Proposal only · December 13, 2026 · Follow-up to [the website rework](gofastr-website.md).

## Baseline before the rework

The [index](../../examples/site/components.go) groups 168 text cards under 16 headings. The [sidebar](../../examples/site/components_sidebar.go) puts all 168 names in one alphabetical list. A reader comparing a native date field with a calendar has to know both names. Someone looking for a slider has to guess whether it belongs under Forms or Inputs.

I checked the rendered article for every index link on the live Go server. Of 168 pages, 24 have an **Example** section. Eight more embed a code sample inside a demo. Three display code or a diff as their *content*, not instructions for using the component. The remaining 133 have no preformatted block. Seven show **Note** instead of **Live**. Every API link goes to a package rather than the relevant symbol.

Chrome loaded the index and all 168 pages at 320×568 and 1280×900 without document-level horizontal overflow or uncaught page errors. The index is 44 viewport heights on the phone and 15.5 on desktop. At 320px the first screen shows one complete card, no picture of a control, and instructions to use a sidebar that isn't there.

I followed the Button card, toggled Ping, selected a Combobox suggestion, switched Tabs and tried Clear all on FilterChipBar at both sizes (emulated touch on the phone). Tabs shows Overview, Details and Settings; the example builds Overview and Pricing. Clear all returns 204 and leaves both chips in place, as the small print says. This is a structural audit with interaction spot checks, not a usability or accessibility sign-off on 168 demos.

## Gallery

- Keep **Components** as the link to `/components/`. The adjacent disclosure opens grouped links in the existing rail or phone sheet. Open the current group, show matches across groups when filtering, and restore expansion and scroll on return. Never list the gallery as its own child.
- Title the page **Components**. Use the available content width. Start with a labeled search field and a group selector, then previews. Search for `calendar`, `date picker` or `DatePicker` and get the same result. Use the existing search field and server GET query, not another custom input or client filter engine.
- Give each group a small visual sample and a link to its members. A group view shows the actual choices together: DateField, DatePicker, DateTimeField and TimePicker. Show the difference between typing a date and booking a range. Keep the query and selected group in the URL. Provide a clear reset and a useful no-results state.
- One link per tile. Use inert illustrations or static samples without form controls, event handlers, IDs or runtime markers. Never put a button inside an anchor. Load working examples on the detail page so browsing the gallery doesn't fetch every optional behavior module.
- Use one grouping for the gallery, breadcrumbs, rail and phone sheet. Preserve existing paths, category anchors and search aliases. Keep the [shared catalog](../../framework/gallery/gallery.go) usable by the theme editor; editorial groupings don't need to reorder its previews. Put recipes under **Building interfaces**, with links back from the relevant controls.

## Component pages

Use one reading column. Put the choice first: **Button** performs an action. For a destination, use **Link** or **LinkButton**. Follow with a working example and the smallest matching Go snippet, visible together. A plain submit button needs a form to do anything; show what submission did. Keep custom behavior registration as an advanced example, not the first thing after the preview.

1. **Default.** Show the result, matching source and Copy. For examples that need setup, distinguish registration, screen and handler. Never offer mixed HTML and Go as a single copyable Go block.
2. **Named examples.** Each shows one decision or state with its own source. For Button: four variants, sizes, disabled, icon-only and submit. For Combobox: local options versus an island. For DataTable: start with rows and a caption before adding GET sorting or an island. No empty sections for irrelevant states.
3. **Interaction.** Say what is native, local or server-driven when it affects implementation. Demonstrate keyboard behavior, focus and recovery where relevant. Offer a reset for mutable demos. Include loading, empty and failure states only where meaningful.
4. **Reference.** Required fields, types, defaults and dependencies, linked to the constructor and config, not just the package. End with useful alternatives. Link longer pages into the existing outline.

References: [shadcn Button](https://ui.shadcn.com/docs/components/button) for small named examples, [Mantine Button](https://mantine.dev/core/button/) for states and variants, [Radix Dialog](https://www.radix-ui.com/primitives/docs/components/dialog) for anatomy and keyboard guidance. Borrow the organization, not their installation ceremony.

**Prove it on Button, Combobox and DataTable first.** Extract displayed Go from the same compiled examples that render each preview. Test the published example with its imports, setup and routes. At 320px and desktop, find it by task, try it, copy it, then go Back without losing the gallery position. Check touch, keyboard, light and dark themes. Only expand to the next group after reviewing those three pages.

## Review the API while writing each example

For each entry in the queue, record **the task, the shortest working call, the first awkward change, and a recommendation**. Link the code and say what was actually run. Keep the findings here, not in the public guide. A compiling starter alone doesn't count as a design review.

- **Build it twice.** Start from `gofastr new component <slug>`, then build the realistic example. Count what the developer has to coordinate: repeated keys, IDs, state, imports, handlers and setup outside the component. Separate app policy from plumbing.
- **Use it.** Check the result at 320px and desktop. Try touch, keyboard, long values and the relevant empty or error state. Can someone tell what will happen, complete the task and recover? Note what still needs a real device.
- **Change it.** Modify one thing a developer would reasonably change. List all the places that had to agree and what happens if one is missed. Rate the effort **low** (one edit), **medium** (multiple explicit steps) or **high** (hidden coupling or silent failure).
- **Decide.** Keep the API, improve the example, or propose a framework change. For a proposal, show the smaller call, what stays under app control, the existing primitive it builds on, and a regression check. Get agreement before changing the public API.

### DataTable: add a sortable amount to an invoice list

**Basic table: low with typed columns, formerly medium. Filtered, selectable list: high.** The original starter repeated `customer` and `amount` in the cell map and column definitions. Changing just the cell key from `customer` to `client` compiled, but `TestNewComponentStartersBuild` panicked on the first row. The [renderer](../../framework/headless/table.go) rejects an unknown key; omitting a cell entirely is allowed and leaves it blank.

The [full example](../../examples/site/guide_invoices.go) also formats money, filters records, follows invoice links and totals the selection. Those are app decisions. Three things make the UI harder to build than they need to be, in priority order:

1. **Define a column and its cell together (implemented).** The [starter](../../internal/componentstarter/templates/datatable.go) now takes 6 lines for the function instead of 17. `ui.TextColumn` escapes the field value. A deliberate `row.Client` typo failed at compile time. `ui.HTMLColumn` handles the checkbox, link and amount stack in the full list. [DataTable](../../framework/ui/datatable.go) renders typed records through `DataTableRows`; `TestDataTableMatchesPrebuiltRows` compares the complete output. The full example lost its row loop and five repeated cell keys, but callbacks and shared selection constants still cost space.
2. **Give sorting and paging one URL representation.** The toolbar sends `order=amount-desc`; the header sends `sort=amount&dir=desc`. `invoiceResults` reconciles them and `invoiceTable` copies the path and query into pagination. Look at [entity list queries](../../framework/entityui/list_query.go) before extracting a shared helper. Switching sort from either control should preserve the same filters and reset the page. The app still chooses valid sorts and runs the query on the server.
3. **Bind selection once (implemented).** `SelectionConfig` now accepts `Name` alongside `Form` and provides `SelectAll(header)`, `Checkbox(value, label)` and `RowCheckbox(value, label)`. Every checkbox binds `name=Name`, `form=Form` and a unique scoped ID automatically; the invoice and selection guides, gallery catalog and starter all drop manual `ExtraAttrs["form"]` wiring. The app still validates the submitted IDs.

`TestE2E_InvoiceGuide` exercises sorting, pagination, detail links, totals and clearing filters. At 320, 390 and 1280 CSS pixels in Chrome the filter and retry paths worked and axe reported no violations on initial load. This is not a real-device or screen-reader review. Keep the desktop table and phone rows from the same markup. A generator that copied the entire invoice app would hide these costs without removing any of them.

### Search and invoice guides: ten working examples

December 14, 2026. Start with **Selection** and **GlobalSearch** if we change the framework next. A caller can get a convincing preview of either while the submitted IDs or keyboard navigation are broken. The smaller calls in the last column are proposals, not shipped APIs.

| Task and working example | First awkward change | Recommendation and regression check |
| --- | --- | --- |
| [GlobalSearch](../../examples/site/guide_search.go) · `componentSearch(ctx)` + `guideGlobalSearch(ctx)` finds a component | Low (formerly high). One `GlobalSearchConfig` renders the input and its `Rows(options)` / `ui.GlobalSearchRows(id, options)` endpoint answer using `ui.ComboboxOption`, with no `framework/headless` import or internal class names. | Shipped `ui.ComboboxOption`, `ui.GlobalSearchRows` and `GlobalSearchConfig.Rows`. Verified ID pairing, option classes, keyboard ArrowDown/Enter navigation and starter compilation. |
| [CommandPalette](../../examples/site/guide_search.go) · `ui.CommandPaletteTrigger(ctx, searchPalette())` opens a jump list | Medium. A second palette needs a distinct name and shortcut at registration and render time. | Keep one config for both calls. Check the touch trigger and `Mod+/` open the example, not site search, and Escape dismisses it. |
| [SearchResults](../../examples/site/guide_search.go) · `guideSearchResults(ctx)` pages through catalog matches | Medium. Changing page size affects the server slice and `PerPage`; `Total` counts all matches. A live swap also dropped alternate rows, even with the correct total. | Keep the shared page-size constant. Fixed the swap in `battery/sitesearch`. Compare rendered counts on a full page, a partial page and after clearing an empty query. |
| [FilterToolbar](../../examples/site/guide_filters.go) · `filterInvoiceToolbar(id, path, query)` finds overdue invoices | Medium. A new sort needs an option and a matching server sort. Reset must drop the previous page. | Keep the GET form. Derive validation from the options, keep sorting in Go and check the selected values match the URL after navigation. |
| [FilterChipBar](../../examples/site/guide_filters.go) · `guideFilterChipBar(ctx)` removes one filter | High. Dismiss needs the remaining query, the POST signal, a matching GET and a history update. No query restores the preset; `?q=` clears it. | Propose `FilterChipLinks(path, query, labels)` for ordinary GET navigation. Keep explicit signal swaps for custom regions. Dismiss status, retain sort, clear and reopen the URL. |
| [FilterRows](../../examples/site/guide_filters.go) · `filterRowsControl(rows)` combines two conditions | High. Eight required strings precede the options. The server must zip three repeated parameters without pairing values from different rows. | Try `cfg.DecodeRows(query)` using the same names as the controls. Reject unequal lengths; leave allowed operators, limits and value parsing to the app. Test a blank middle row and invalid amount. |
| [Pagination](../../examples/site/guide_lists.go) · `guidePagination(ctx)` pages through paid invoices | Medium. The default key is `p`; this screen reads `page`. Forget `Query` and the next page loses the filter. | Keep `PageParam` explicit. Check the last paid page, then switch status and start at page one. |
| [Selection](../../examples/site/guide_lists.go) · `guideSelection(ctx)` marks invoices paid and restores them | Low (formerly high). One `SelectionConfig` holds `Form` and `Name`; `SelectAll`, `RowCheckbox` and `Checkbox` bind `form=`, `name=` and scoped IDs automatically and panic if `Form` or `Name` is missing. | Shipped `SelectionConfig.Name`, `SelectAll`, `Checkbox` and `RowCheckbox`. Verified cumulative selection, select-all, restore, starter compilation and E2E layout at 320–1280px. |
| [ColumnPicker](../../examples/site/guide_lists.go) · `columnMenu(shown)` changes the invoice columns | High. Each column needs toggle and move URLs, a known key and a label. Omitting `col` restores defaults; `?col=` hides all optional columns. | Propose `ColumnChoices(path, keys, shown)` over `ui.ColumnChoice`. Keep locked columns and phone slots explicit. Check order, duplicate keys, hide all and reset. |
| [SortableList](../../examples/site/guide_sortable.go) · `priorityForm` reorders release tasks | Low for a draft. A versioned board still coordinates writes across columns. | Local by default. `Name` submits repeated keys with a form and supports Reset. `RPCPath` saves on drop. Test keyboard drop, reload, reset and a failed save separately from a stale board move. |

`TestLiveGuides` checks the guide structure and CLI sections. Chrome ran `TestE2E_SearchGuides`, `TestE2E_FilterGuides`, `TestE2E_ListGuides` and `TestE2E_SortablePriorities`. Initial-load axe checks at 320, 390 (dark) and 1280 CSS pixels found no violations on these ten pages. Touch was emulated; the on-screen keyboard and screen-reader announcements still need a device pass.

### Other starters: first awkward change

These are API findings, not completed interaction reviews. `TestNewComponentStartersBuild` builds every starter in its own package, then renders Button, Combobox and DataTable together. The changes below are proposals, not names to use in the public guides.

| Task | Effort and evidence | Next check or proposal |
| --- | --- | --- |
| Change a [submit button](../../internal/componentstarter/templates/button.go) to a secondary action | Low. The variant is one field, but changing the visual style doesn't change the submit behavior. | Keep the API. Show `Type` beside `Variant` and check that Cancel does not submit. |
| Replace a select with a [Combobox](../../internal/componentstarter/templates/combobox.go) | Low for Combobox (formerly medium). `ui.ComboboxOption` now aliases `headless.ComboboxOption`, so the Combobox starter and guides import only `framework/ui` while staying compatible with existing `headless.ComboboxOption` callers. [FormField](../../internal/componentstarter/templates/formfield.go) still needs `headless.FieldControl`. | Shipped `ui.ComboboxOption`; verified both `headless.ComboboxOption` and `ui.ComboboxOption` callers compile against the same generated starter. Follow up with a `FieldControl` alias in `framework/ui` if FormField comes up next. |
| Restore the query in [SearchInput](../../internal/componentstarter/templates/searchinput.go) | Low (formerly medium). `SearchInputConfig` now carries typed `Value` and `Label` fields, replacing `ExtraAttrs["value"]` and `ExtraAttrs["aria-label"]` across the starter, `FilterToolbar`, and `SearchResults` while preserving backward compatibility. | Shipped `SearchInputConfig.Value` and `SearchInputConfig.Label`; verified prefilled text, GET submit/restore, clear-to-reset, and Escape refocus in `TestE2E_SearchInputGuide`. |
| Give a [modal](../../internal/componentstarter/templates/modal.go) an accessible name and a close button | High. Eight imports, a matching heading ID and `LabelledBy`, a header slot and a manual close action. [Drawer](../../internal/componentstarter/templates/drawer.go) repeats that work. | Try a shared `DialogHeader(title)` on the existing presets, with a localized close control. Keep custom slots. Check two dialogs on one page, keyboard dismissal and focus return. |
| Enhance a [form](../../internal/componentstarter/templates/rpc-form-signal.go) with an RPC | High. The same endpoint goes into `Action` and `interactive.Post`, so the normal and enhanced submissions can drift. | Try deriving the default form action from a typed request. Verify both paths submit to the same handler; keep explicit fallback URLs possible. |
| Add a [bar chart](../../internal/componentstarter/templates/barchart.go) without a visible heading | Medium. The starter builds a separate heading and passes its ID to `LabelledBy`, while Gauge accepts a label directly. | Try `Label` as a fallback when `LabelledBy` is absent. Check the accessible name and retain a decorative mode. |

## Page-by-page review queue

Each slug is the current `/components/{slug}` URL, grouped below by proposed destination. The marker describes the original audit: **E** = Example section, **I** = inline sample, **D** = code displayed as demo data, **N** = note only, **–** = Live without a preformatted block. The text is the next example or review task, not a claim that the feature already works. All pages need matching source, including E pages.

### Actions and shortcuts

- `button` – Published (user-checked). Pair each variant with Go; contrast button and submit defaults.
- `link` – Published (user-checked). Found `ui.LinkConfig` lacked `External: true` even though `LinkButtonConfig` and the docs advertised external-link affordances; shipped `LinkConfig.External` (emits `target="_blank"` + `rel="noopener noreferrer"` and owns both attributes), cross-linked with `/headless/button`, and polished `/headless/button` with compiled examples.
- `copybutton` – Published (user-checked). Added `headless.CopyButton` primitive (with zero-CSS JS label swap by default and `CSSStateLabels` for styled design systems), wired `ui.CopyButton` through it, fixed missing `.fui-copy-btn__failed` truncation on `Tile`, published `/headless/copybutton`, and added E2E coverage for clipboard success and refusal.
- `toolbar` – Published (user-checked). Delegated `ui.Toolbar`'s root to `headless.Toolbar`, added responsive priority+ collapse (`ToolbarConfig.Collapsible`, `ToolbarGroup.Pin`, `headless.ToolbarProps.Overflow`, `headless.ToolbarPinHooks()`, and the demand-loaded `headless-toolbar` module requiring `headless-disclosure` so overflowing live DOM nodes move into a top-layer popover without duplicating IDs or losing toggle state), bumped `.fui-toolbar__group` gap to `--spacing-md` (8px) with symmetric `:has(+ .fui-toolbar__group)` separators, fixed `.fui-toolbar--between` drawing a dangling vertical separator, switched the separator hairline to a `forced-colors`-safe logical `border-inline-start`, fixed `.fui-button--ghost:hover` clobbering `aria-pressed="true"` contrast in `styles_components.go`, showcased real `aria-pressed` toggles alongside `ui.Menu` and `ui.CopyButton`, fixed missing `ToolbarGroup`/`ToolbarSpacer` entries in `headlessNoPropsStruct`, and cross-linked `/components/toolbar` with `/headless/toolbar*`.
- `actionlist` – Published (user-checked). Renamed `ActionListItem.Do` → `ActionListItem.Action` across the repo, added `ActionListItem.Description`, `Separator`, `Disabled`, and `External` (`target="_blank" rel="noopener noreferrer"`), fixed danger row icon color (`currentColor`) and `oklab` danger hover tint to match `ui.Menu`, bumped icon-to-label gap to `--spacing-md` (8px), fixed confirm dialog action button gap and coarse-pointer avatar `Dropdown` size jump on tap, added mixed workspace and account-dropdown (beside `ThemeTogglePill`) live examples with compiled source, and added `TestE2E_ActionListGuide` + axe-core checks.
- `shortcuthint` – Published (user-checked). Fixed `headless-navigation` chord matching for `ShortcutHint` key aliases (`Esc`, `Return`, `Space`, `Up`/`Down`/`Left`/`Right`, `Opt`, `Control`) and macOS `Alt`+alphanumeric `e.code` fallback (so `Option+R` firing `e.key="®"` triggers `Alt+R`), made `Alt` keycaps platform-aware (`⌥` on macOS, `Alt` elsewhere via `html[data-cui-os]`), added `ShortcutHintConfig.AlwaysShow` (also enabled in `ui.ShortcutList`) so shortcut sheets and docs remain visible on touch devices, added bound, button-inline, and `ShortcutList` live examples with compiled source, and added `TestE2E_ShortcutHintGuide` + axe-core checks.
- `kbd` – Published (user-checked). Added a zero-specificity `:where(kbd:not(:has(kbd)))` inline keycap floor to `frameworkBuiltinCSS` (`framework/uihost/css.go`) so `html.Kbd` in prose and markdown renders as readable keycaps without double-boxing nested chord wrappers or fighting `ShortcutHint`, fixed `guideReference` in `examples/site/guide_live.go` to resolve package-qualified symbols (`html.Kbd` → `core-ui/html#Kbd`), published prose-vs-`ShortcutHint` and nested chord/sequence/menu-path examples with compiled source, and added `TestE2E_KbdGuide` + axe-core checks.
- `optimisticaction` – Published (user-checked). Fixed missing `PartVisuallyHidden: "fui-visually-hidden"` in `optimisticActionClasses` (which caused `FailedText` to render visibly inside the button on 422 rollback), published `--cui-action-min-w` across `pending`/`error` in `core-ui/runtime/src/action.js` read by `min-inline-size: var(--cui-action-min-w, auto)` in the kit sheet so shorter `SuccessLabel`s never collapse width and jump flex rows on phones, snapped `transition: none` on `[data-state="error"]` to prevent muddy color flashes during shake, added `fui-optimistic-action__label`/`__icon` flex alignment and icon gap, kept `[data-state="committed"]:hover` on the soft surface, added `OptimisticActionConfig.Disabled`, published `/components/optimisticaction` and `/headless/optimisticaction`, and added `TestActionPendingKeepsInlineSize` + `TestE2E_OptimisticActionGuide` + axe-core checks.
- `toggleaction` – Published (user-checked). Fixed missing `PartVisuallyHidden: "fui-visually-hidden"` in `toggleActionClasses` (preventing `FailedText` from rendering visibly inside the button on 422 rollback), added `fui-toggle-action__label`/`__icon` flex alignment and icon gap, read `min-inline-size: var(--cui-action-min-w, auto)` to prevent flex-wrap row jumps, kept `[data-state="committed"]:hover` on the soft surface, added reduced-motion-safe `[data-state="error"]` shake animation, published `/components/toggleaction` (reversible toggles, mutex group, 422 rollback + disabled) and `/headless/toggleaction` (with compiled `headlessToggleActionExample`), and added `TestE2E_ToggleActionGuide` + axe-core checks.

### Text and number inputs

- `textfield` – Published (user-checked). Added missing `.fui-input:disabled` styling in `framework/ui/styles_components.go` (`--color-surface-soft`, `--color-text-muted`, `--opacity-muted`, `cursor: not-allowed`) so disabled text inputs are visually distinct from enabled ones, published `/components/textfield` (help/required/error/disabled states + `LabelHidden` live RPC submit) and both `/headless/field` and `/headless/input` (with compiled `headlessFieldExample` and `headlessInputExample`), and added `TestE2E_TextFieldGuide` + axe-core checks.
- `textarea` – Published (user-checked). Wired `TextAreaConfig.Ctx` through `fieldID` for render-scoped IDs, added `TextAreaConfig.LabelHidden` matching sibling form fields, added `width: 100%` / `box-sizing: border-box` and disabled surface/color/`resize: none` styling in `framework/ui/textarea.go`, documented both in `framework/docs/content/ui-new-components.md`, published `/components/textarea` (autogrow + live RPC submit, fixed-height scrolling with vertical resize, monospace JSON validation, live server validation round-trip + disabled state) and `/headless/textarea` (with compiled `headlessTextareaExample`), and added `TestE2E_TextAreaGuide` + axe-core checks.
- `searchinput` – Published (user-checked). Added typed `Value` and `Label` fields to `SearchInputConfig` (winning over `ExtraAttrs` when set while staying backward-compatible), migrated `internal/componentstarter/templates/searchinput.go`, `framework/ui/filtertoolbar.go`, and `framework/ui/searchresults.go`, updated `framework/docs/content/ui-new-components.md`, published `/components/searchinput` (live GET `<search>` form filtering server-side with URL `?q=` restore and clear-to-reset + standalone field with clear/Escape/refocus, cross-linked with `/headless/field` and `/headless/input`), and added `TestE2E_SearchInputGuide` + axe-core checks.
- `passwordinput` – Published (user-checked). Added `PasswordInputConfig.Disabled` forwarding to `headless.PasswordProps.Disabled` (disabling both input and reveal toggle) plus disabled shell/input CSS in `framework/ui/passwordinput.go`, updated `framework/docs/content/ui-new-components.md`, published `/components/passwordinput` (reveal toggle + `current-password`/`new-password` autofill, live 12-char server validation round-trip + disabled state) and `/headless/password` (with compiled `headlessPasswordExample`), and added `TestPasswordInputDisabled`, `TestPasswordCheckDemoValidation`, `TestE2E_PasswordInputGuide`, and axe-core checks.
- `onetimecode` – Published (needs user check). Added `OneTimeCodeConfig.Placeholder` and `Disabled` forwarded to `ui.Control`, updated `framework/docs/content/ui-new-components.md`, wired `onetimecode` to `headless.Field`/`headless.Input` in `guide_headless.go`, published `/components/onetimecode` (6-digit leading-zero verbatim echo via `POST /__site/onetimecode/verify`, plus 8-digit recovery code and disabled state), and added `TestOneTimeCodePlaceholderAndDisabled`, `TestOneTimeCodeDemoVerify`, `TestE2E_OneTimeCodeGuide`, and axe-core checks.
- `numberfield` – Published (needs user check). Wired `numberfield` to `headless.Field`/`headless.Input` in `guide_headless.go`, published `/components/numberfield` (native `Min: 0.0` / `Max: 100.0` / `Step: 0.5` bounds + live server range validation round-trip via `POST /__site/numberfield/seats` and disabled state), and added `TestNumberFieldSeatsDemoValidation`, `TestE2E_NumberFieldGuide`, and axe-core checks.
- `numberinput` – Published (needs user check). Added `:has(> .fui-number-input__input:is(:user-invalid, [aria-invalid="true"]))` invalid styling and disabled row/input CSS in `framework/ui/numberinput.go`, published `/components/numberinput` (stepper clamping at Min/Max, custom `Step: 5`, error + disabled states) and `/headless/numberinput` (with compiled `headlessNumberInputExample`), and added `TestNumberInputCSSInvalidAndDisabled`, `TestE2E_NumberInputGuide`, and axe-core checks.
- `inputgroup` – Published (needs user check). Added disabled shell/control CSS in `framework/ui/inputgroup.go` matching `.fui-input:disabled`, published `/components/inputgroup` (currency `$` + `USD` and URL `https://` + `.gofastr.app` live RPC submit payloads proving addons stay decorative + disabled state) and `/headless/inputgroup` (with compiled `headlessInputGroupExample`), and added `TestInputGroupCSSDisabled`, `TestE2E_InputGroupGuide`, and axe-core checks.
- `counter` – Published (needs user check). Added `CounterConfig.Label` forwarded to `headless.CounterProps.Label` (so multiple counters on one page carry distinct group `aria-label`s), updated `framework/docs/content/ui-new-components.md`, wired `animatedcounter` → `headless.Counter` in `guide_headless.go`, fixed the draft `exampleCounterSeededStore` to use a package-level `store.Slice[int]` and request `ctx` so SSR actually seeds `guidecounter.seats=4` (`4 → 6 → 4`), published `/components/counter` and `/headless/counter` (with compiled `headlessCounterExample`), and added `TestCounterLabel`, `TestE2E_CounterGuide`, and axe-core checks.

### Choices and sliders

- `checkbox` – Published (needs user check). Fixed `Symbols` to reference `ToggleConfig`, added live GET payload readout (hidden false fallback vs omitted key) and live server validation round-trip (`POST /__site/checkbox/terms`) plus disabled state, published `/components/checkbox` and `/headless/choice` (with compiled `headlessChoiceExample`), and added `TestCheckboxTermsDemoValidation`, `TestE2E_CheckboxAndRadioGuides`, and axe-core checks.
- `checkboxgroup` – Published (needs user check). Fixed `Symbols` to include `CheckboxGroupOption`, added live GET repeated-values readout and live fieldset error clearing, published `/components/checkboxgroup` and `/headless/group` (with compiled `headlessGroupExample`), and added E2E + axe-core checks.
- `radio` – Published (needs user check). Fixed `Symbols` to reference `RadioGroup`/`Radio`/`ToggleConfig`, mapped `radio` to both `headless.Group` and `headless.Choice` in `guide_headless.go`, added live GET readout with native Arrow-key navigation plus standalone `ui.Radio` options, published `/components/radio`, and added E2E + axe-core checks.
- `switch` – Published (needs user check). Added missing `.fui-switch + [data-hui-field-error]` CSS in `framework/ui/styles_primitives.go` so live RPC errors on bare switches style identically to checkboxes, fixed `Symbols` to reference `ToggleConfig`, added live GET payload readout and live server validation round-trip (`POST /__site/switch/mfa`) plus disabled state, published `/components/switch` and `/headless/switch` (with compiled `headlessSwitchExample`), and added `TestSwitchStylesLiveFieldError`, `TestSwitchMFADemoValidation`, `TestE2E_SwitchAndToggleGuides`, and axe-core checks.
- `toggle` – Published (needs user check). Fixed `Symbols` to reference `SignalToggle`/`SignalToggleConfig`, fixed the draft `exampleSignalToggleSlice` to declare a package-level `*store.Slice[bool]` with request `ctx` so SSR seeds `guide.compact=true` (`true → false → true`), verified `SignalToggle` is indexed by `/search`, published `/components/toggle`, and added E2E + axe-core checks.
- `select` – Published (needs user check). Added `Symbols` (`SelectOption`), live GET role readout with native required placeholder validation, live server validation round-trip (`POST /__site/select/region`) plus preselected and disabled states, published `/components/select` and `/headless/select` (with compiled `headlessSelectExample`), and added `TestSelectRegionDemoValidation`, `TestE2E_SelectMultiSelectTagInputGuides`, and axe-core checks.
- `combobox` – Published (existing live guide with static options, links, Escape, and `/headless/combobox` cross-link).
- `multiselect` – Published (needs user check). Added `Symbols` (`MultiSelectOption`), live GET machine-value readout contrasting chip labels against submitted region codes with chip removal, published `/components/multiselect` and `/headless/multiselect` (with compiled `headlessMultiSelectExample`), and added E2E + axe-core checks.
- `taginput` – Published (needs user check). Fixed two real `TagInput` bugs in `framework/headless/collections.go` and `collections.js`: (1) disabled `TagInput` now marks chip remove buttons `disabled` and guards `removeChip`/add clicks so clicking a chip on a disabled control can no longer delete it (plus disabled surface/cursor CSS in `framework/ui/taginput.go`), and (2) `suppressSubmit` now clears on capture `pointerdown` and non-Enter/comma `keydown` so a real submit click immediately after Enter is never eaten while `setTimeout(0)` is pending. Published `/components/taginput` and `/headless/taginput` (with compiled `headlessTagInputExample`), and added `TestTagInputDisabledDisablesRemoveButtons`, `TestTagInputDisabledCSS`, E2E, and axe-core checks.
- `segmented` – Published (needs user check). Added `Symbols` (`SegmentedControl`/`SegmentedOption`/`SegmentedLinks`), live GET density readout + disabled option + RPC change dispatch + `SegmentedLinks` comparison, published `/components/segmented`, and added E2E + axe-core checks.
- `slider` – Published (needs user check). Added live GET concurrency readout with keyboard Arrow stepping (`Step: 2`), live `<output>`, edge labels, and disabled state, published `/components/slider` and `/headless/slider` (with compiled `headlessSliderExample`), and added E2E + axe-core checks.
- `rangeslider` – Published (needs user check). Added live GET `-min`/`-max` readout with close-value cross-clamping (`85..100`) and disabled state, published `/components/rangeslider` and `/headless/rangeslider` (with compiled `headlessRangeSliderExample`), and added E2E + axe-core checks.
- `rating` – Published (needs user check). Mapped `rating` → `headless.Rating` in `guide_headless.go`, fixed `Symbols` to reference `RatingInput`/`RatingConfig`/`RatingShape`/`RatingSize`/`RatingGap`/`Rating`, added live GET radio score readout + heart/disabled/read-only `ui.Rating` comparison, published `/components/rating` and `/headless/rating` (with compiled `headlessRatingExample`), and added E2E + axe-core checks.
- `colorpicker` – Published (needs user check). Removed false `headless.Color` mapping from `guide_headless.go` (since `ui.ColorPicker` renders a native `<input type="color">` directly), added live GET `#rrggbb` readout + disabled state, published `/components/colorpicker`, and added E2E + axe-core checks.
- `colorfield` – Published (needs user check). Added `ColorFieldConfig.Disabled` forwarded to `headless.ColorProps.Disabled` (disabling both swatch and hex input), updated `framework/docs/content/ui-new-components.md`, published `/components/colorfield` (live swatch↔hex sync GET readout, invalid text shell marker, shorthand `#rgb`, and disabled state) and `/headless/color` (with compiled `headlessColorExample`), and added `TestColorFieldDisabled`, `TestE2E_RemainingChoiceAndSliderGuides`, and axe-core checks.

### Dates and time

- `datefield` – Published (needs user check). Wired `datefield` → `headless.Field`/`headless.Input` in `guide_headless.go`, added live GET ISO `YYYY-MM-DD` readout + validation error and `DatePicker` alternative link, published `/components/datefield`, and added E2E + axe-core checks.
- `datepicker` – Published (needs user check). Added dedicated `GET /__site/datepicker/single-month` handler (`guideSingleDateConfig`/`serveGuideSingleDateMonth` shown in Setup) and wired the range example directly to `gallery.DatePickerDemoFor` + `/__site/datepicker/month` so island month navigation, refused `"Full"` days, and `"2 left"` notes work live on both examples, published `/components/datepicker`, `/headless/datepicker`, and `/headless/datepickermonth` (with compiled examples), and added E2E + axe-core checks.
- `datetimefield` – Published (needs user check). Wired `datetimefield` → `headless.Field`/`headless.Input` in `guide_headless.go`, added live GET wall-clock + IANA timezone → Go `time.ParseInLocation` UTC conversion readout plus seconds precision (`Step: 1`) and error state, published `/components/datetimefield`, and added E2E + axe-core checks.
- `timepicker` – Published (needs user check). Added missing `:is(:user-invalid, [aria-invalid="true"])` and `:disabled` CSS in `framework/ui/timepicker.go`, wired `timepicker` → `headless.Field`/`headless.Input` in `guide_headless.go`, added live GET 24-hour `HH:MM` readout + seconds precision/error/disabled states, published `/components/timepicker`, and added `TestTimePickerCSSInvalidAndDisabled`, `TestE2E_DateAndTimeGuides`, and axe-core checks.

### Forms and uploads

- `form` – Published (needs user check). Flagship general form validation showcase: live server-rendered `ValidationSummary` + `ui.FormFieldFor` recovery (clearing to a `CalloutSuccess` on valid submit), zero-reload JSON RPC validation (`POST /__site/form/project` returning `handler.ValidationError` mapped into reserved `[data-hui-field-error]` slots by `formerrors.js`), plus `SubmitFullWidth` and `LeaveGuard`; published `/components/form` and `/headless/form` (with compiled `headlessFormExample`), `TestFormProjectDemoValidation`, `TestE2E_FormValidationAndStructureGuides`, and axe-core checks.
- `formfield` – Published (needs user check). Embedded `guide_forms.go` in `guide_code.go`, published `/components/formfield` (help/required/error vs `ReserveError: true` with `PasswordInput`, cross-linked to `/headless/field`) and axe-core checks.
- `formsection` – Published (needs user check). Added live GET settings readout across two `FormSection` fieldsets inside one outer form, published `/components/formsection` and `/headless/fieldset` (with compiled `headlessFieldsetExample`), and added axe-core checks.
- `formframe` – Published (needs user check). Published `/components/formframe` (wide two-column form with sticky `SidePanel` + narrow container stacking Main before Side in source order) and axe-core checks.
- `validationsummary` – Published (needs user check). Added live `RenderCtx` validation round-trip where summary links jump focus straight to `#guide-vs-title`/`#guide-vs-budget` and correcting both clears the summary to a `CalloutSuccess`, published `/components/validationsummary` and `/headless/validationsummary` (with compiled `headlessValidationSummaryExample`), and added E2E + axe-core checks.
- `conditionalfield` – Published (needs user check). Added live GET readout proving `headless-when` disables (`data-hui-when-off`) and omits hidden inputs on submit while revealing and submitting them when matching `WhenValue`/`WhenValues`, published `/components/conditionalfield` and `/headless/conditionalfield` (with compiled `headlessConditionalFieldExample`), and added E2E + axe-core checks.
- `formrepeater` – Published (needs user check). Added live GET add/remove row handling with indexed `guide-headers[i].key`/`value` payload readout + floor/ceiling disabled state (`MinItems: 1, MaxItems: 1`), published `/components/formrepeater` and `/headless/repeater` (with compiled `headlessRepeaterExample`), and added `TestE2E_RepeaterUploadAndWizardGuides` + axe-core checks.
- `repeater` – Published (needs user check). Added live GET template-seeded reviewer list (`MinItems: 2, MaxItems: 4`) contrasting `Template` and `RPCPath` against `FormRepeater`'s multi-field `Items`, published `/components/repeater`, and added E2E + axe-core checks.
- `fileupload` – Published (needs user check). Fixed disabled `FileUpload` hover border and `cursor: not-allowed` CSS in `framework/ui/fileupload.go`, published `/components/fileupload` (multiple selection with live filename list & `role=status` announcement + server-rejected error & disabled states) and `/headless/fileupload` (with compiled `headlessFileUploadExample`), and added `TestUploadAndDropzoneDisabledCSS`, E2E, and axe-core checks.
- `dropzone` – Published (needs user check). Fixed disabled `FileDropzone` label-wrap `cursor: not-allowed` and hover-highlight suppression in `framework/ui/dropzone.go`, published `/components/dropzone` (custom prompt, keyboard-accessible picker, live PNG `ShowPreview` thumbnail strip via `filedropzone.js`, error keeping Help in `aria-describedby`, and disabled state), and added E2E + axe-core checks.
- `stepwizard` – Published (needs user check). Added live interactive 3-step `StepWizard` (`Plan → Workspace → Confirm`) over GET demonstrating `ValidationSummary` failure, `Back` data preservation via `HiddenFields`, and final submission callout alongside the failed-step snapshot and `/forms/wizard` live POST + Island link, published `/components/stepwizard` and `/headless/stepwizard` (with compiled `headlessStepWizardExample`), and added E2E + axe-core checks.
- `progresssteps` – Published (needs user check). Added live horizontal `ProgressSteps` contrasting clickable `ProgressStepComplete` links against read-only current/upcoming milestones plus `ProgressStepsVertical` with hints, published `/components/progresssteps` and `/headless/steps` (with compiled `headlessStepsExample`), and added E2E + axe-core checks.

### Layout and page structure

- `container` – Published (needs user check). Embedded `guide_layout.go` in `guide_code.go`, published `/components/container` (reading width vs wide + start-aligned semantic section) and `/headless/container` (with compiled `headlessContainerExample`), and added axe-core checks.
- `stack` – Published (needs user check). Published `/components/stack` (`GapSM` vs `GapXL` + `AlignStart` with `TrimMargins`) and `/headless/stack` (with compiled `headlessStackExample`), and added axe-core checks.
- `cluster` – Published (needs user check). Mapped `cluster` → `headless.Cluster` + `headless.Spacer` in `guide_headless.go`, published `/components/cluster` (wrapping actions + `Spacer` split row), `/headless/cluster`, and `/headless/spacer` (with compiled examples), and added axe-core checks.
- `grid` – Published (needs user check). Published `/components/grid` (`Min: 10rem` vs `20rem` + `Fill: true` auto-fill) and `/headless/grid` (with compiled `headlessGridExample`), and added axe-core checks.
- `center` – Published (needs user check). Published `/components/center` (framed inside `AspectRatioComponent` for visible vertical & horizontal centering) and axe-core checks.
- `box` – Published (needs user check). Fixed a real WCAG `scrollable-region-focusable` defect in `framework/ui/layout.go` + `styles_primitives.go`: `Box{Bounded: true}` now emits `tabindex="0"` (unless overridden in `ExtraAttrs`) with a `:focus-visible` outline so keyboard users can scroll bounded boxes; published `/components/box` (padding/surface/outlined matrix + `Bounded: true` 20rem scroll container), `TestBoxBoundedIsKeyboardFocusable`, and axe-core checks.
- `divider` – Published (needs user check). Published `/components/divider` (labelled horizontal separator + `DividerVertical` inside `Cluster`) and `/headless/divider` (with compiled `headlessDividerExample`), and added axe-core checks.
- `aspectratio` – Published (needs user check). Fixed `Symbols` to reference `AspectRatioComponent`/`AspectRatioConfig`/`AspectRatio`, published `/components/aspectratio` (`16:9` vs `1:1`), and added axe-core checks.
- `sticky` – Published (needs user check). Published `/components/sticky` (`StickyOffsetSm` inside a `Bounded` 20rem box) and verified scroll-pinning in `TestE2E_LayoutAndStructureGuides` + axe-core checks.
- `card` – Published (needs user check). Published `/components/card` (whole-card `Href` vs stretched `HeadingHref` with independent footer links + all 4 variants) and `/headless/card` (with compiled `headlessCardExample`), and added axe-core checks.
- `pageheader` – Published (needs user check). Published `/components/pageheader` (compact title-only `HeadingLevel: 3` + long wrapping title with badge and actions) and `/headless/pageheader` (with compiled `headlessPageHeaderExample`), and added axe-core checks.
- `listdetail` – Published (needs user check). Made `exampleListDetailSelected` live interactive via `?guide-topic=` routing + `MobileSinglePane` back link on phone viewports alongside `ListDetailPlaceholder`, published `/components/listdetail`, and verified both desktop switching and 390px phone back link in `TestE2E_LayoutAndStructureGuides` + axe-core checks.
- `workbench` – Published (needs user check). Published `/components/workbench` (overflowing narrow inspector rail with sticky header beside preview pane) and axe-core checks.
- `panehost` – Published (needs user check). Published `/components/panehost` (secondary & tertiary panes with swap, Escape dismissal, and mobile overlay focus return) and `/headless/panehost` (plus `/headless/section`), and verified desktop open/swap/close + 390px phone Escape focus return in `TestE2E_LayoutAndStructureGuides` + axe-core checks.

### Navigation

- `breadcrumbs` – Published (needs user check). Embedded `guide_navigation.go` in `guide_code.go`, published `/components/breadcrumbs` (`CompactMobile` narrow trail + `Items` slice with explicit `Current`) and `/headless/breadcrumbs` (with compiled `headlessBreadcrumbsExample`), and added axe-core checks.
- `tabs` – Published (needs user check). Fixed `exampleTabsSliceVacate` to declare `guideTabsSlice` at package scope with request `ctx` so SSR seeds index 1 (`Published`), published `/components/tabs` (three-panel signal + `VacateHidden` store slice) and `/headless/tabs` (with compiled `headlessTabsExample`), and verified switching, ArrowRight roving, and JSON stash restore in `TestE2E_NavigationGuides` + axe-core checks.
- `tabnav` – Published (needs user check). Upgraded `exampleTabNavWithEndAction` to live `?guide-tab=` query routing so clicking tabs updates server-selected `aria-current="page"` and browser `Back` restores the previous tab, published `/components/tabnav`, and added E2E + axe-core checks.
- `segmentedlinks` – Published (needs user check). Upgraded both filter-count and `IconOnly` examples to live `?guide-status=` and `?guide-view=` query routing with live readouts, published `/components/segmentedlinks`, and added E2E + axe-core checks.
- `sidebar` – Published (needs user check). Mapped `sidebar` → `headless.Sidebar` + `headless.SidebarRegion` in `guide_headless.go` (and added `SidebarRegion`/`SidebarDrawerTrigger` to `headlessNoPropsStruct`), published `/components/sidebar` (persistent rail with brand/open group/counts + compact docs rail), `/headless/sidebar`, and `/headless/sidebarregion`, and added axe-core checks.
- `sidebardrawertrigger` – Published (needs user check). Published `/components/sidebardrawertrigger` (off-canvas trigger wired to mounted `ui-sidebar-drawer`) and `/headless/sidebardrawertrigger`, and added axe-core checks.
- `sidebarbrand` – Published (needs user check). Published `/components/sidebarbrand` (initial fallback vs custom logo image + collapsed sidebar rail) and axe-core checks.
- `section-menu` – Published (needs user check). Published `/components/section-menu` (filtered rail + linked group headers + inline trigger for mounted `demo-section-menu` sheet), verified live substring filter & empty state in `TestE2E_NavigationGuides`, and added axe-core checks.
- `toc` – Published (needs user check). Published `/components/toc` (nested heading levels targeting a bounded scroll box) and `/headless/tableofcontents`, and added axe-core checks.
- `anchoredrail` – Published (needs user check). Published `/components/anchoredrail` (observed `ui.Section` blocks with eyebrows and counts) and `/headless/rail`, and added axe-core checks.
- `steprail` – Published (needs user check). Fixed a WCAG AA `color-contrast` defect in `framework/ui/step_rail.go`: `.fui-step-rail__num` sat on `--color-surface-soft` using `--color-text-subtle` (4.39:1 in light mode) and now uses `--color-text-muted` matching `.fui-step-rail__link`, guarded by `TestStepRailNumUsesMutedContrast`; published `/components/steprail` (numbered jump steps linked to real sections with `MetaHref`, cross-linked to `/headless/rail`) and axe-core checks.
- `backtotop` – Published (needs user check). Published `/components/backtotop` (bottom-left secondary variant targeting `#guide-btt-anchor` past 300px) and `/headless/backtotop`, verified scroll reveal in `TestE2E_NavigationGuides`, and added axe-core checks.
- `skiplink` – Published (needs user check). Published `/components/skiplink` (Tab from button → hidden skip link → Enter jumps to `#guide-skip-target`), verified keyboard flow in `TestE2E_NavigationGuides`, and added axe-core checks.
- `tree` – Published (needs user check). Published `/components/tree` (3-level hierarchy with roving tabindex, type-ahead, branch expansion, and leaf links) and `/headless/tree`, verified type-ahead + `ArrowRight` expand in `TestE2E_NavigationGuides`, and added axe-core checks.
- `languagemenu` – Published (needs user check). Published `/components/languagemenu` (interactive radio-menu preview + safe empty render fallback when no path locales are configured) and axe-core checks.

### Search, filters and tables

All eleven now have working examples. See [DataTable](#datatable-add-a-sortable-amount-to-an-invoice-list) and [the other ten reviews](#search-and-invoice-guides-ten-working-examples).

### Menus and dialogs

- `menu` – Published (needs user check). Published `/components/menu` (icons, copy, nested radio submenu, checkbox, disabled, separator, danger RPC + `IconOnly` and `Avatar` triggers) and `/headless/menu` (with compiled `headlessMenuExample`), verified open, ArrowDown roving, and Escape focus return in `TestE2E_MenusAndDialogsGuides` + axe-core checks.
- `dropdown` – Published (needs user check). Published `/components/dropdown` (rich status panel contrasting `interactive.Dropdown` against `ui.Menu`), verified open and Escape dismissal in `TestE2E_MenusAndDialogsGuides` + axe-core checks.
- `tooltip` – Published (needs user check). Published `/components/tooltip` (all four placements on buttons and icon-only trigger) and `/headless/tooltip` (with compiled `headlessTooltipExample`), verified `aria-describedby` + `role="tooltip"` in `TestE2E_MenusAndDialogsGuides` + axe-core checks.
- `collapsible` – Published (needs user check). Published `/components/collapsible` (native exclusive `Name` accordion + closed/open structured bodies) and `/headless/disclosure` (with compiled `headlessDisclosureExample`), verified exclusive accordion toggling in `TestE2E_MenusAndDialogsGuides` + axe-core checks.
- `disclosure` – Published (needs user check). Published `/components/disclosure` (independent FAQ disclosures via `ui.Collapsible`, cross-linked to `/headless/disclosure`), verified concurrent open panels in `TestE2E_MenusAndDialogsGuides` + axe-core checks.
- `modal` – Published (needs user check). Published `/components/modal` (deep-link trigger + RPC-backed trigger with separate `guideRegisterModal` Setup snippet), verified `:modal` open and Escape dismissal in `TestE2E_MenusAndDialogsGuides` + axe-core checks.
- `confirmaction` – Published (needs user check). Fixed a real bug in `framework/ui/confirmaction.go`: the Cancel button emitted `data-cui-rpc-close=""` (only read after an RPC on buttons with `data-cui-rpc`) instead of `data-cui-action="close"` (which `widgets.js` listens to), so clicking Cancel did nothing; fixed to `data-cui-action="close"` with `TestConfirmActionCancelUsesWidgetCloseAction`, published `/components/confirmaction` (wired to mounted `opt-delete-fail-n1` `alertdialog`), and verified open & Cancel close in `TestE2E_MenusAndDialogsGuides` + axe-core checks.
- `drawer` – Published (needs user check). Published `/components/drawer` (direct and RPC-backed triggers with separate `guideRegisterDrawer` filter-form Setup snippet), verified `:modal` open & Escape close in `TestE2E_MenusAndDialogsGuides` + axe-core checks.
- `drawerbar` – Published (needs user check). Published `/components/drawerbar` (full prev/next/copy/page controls + first-record disabled Previous boundary) and axe-core checks.
- `bottomsheet` – Published (needs user check). Published `/components/bottomsheet` (share trigger + RPC-backed trigger with separate `guideRegisterBottomSheet` Setup snippet), verified `:modal` open & Escape close in `TestE2E_MenusAndDialogsGuides` + axe-core checks.

### Feedback and loading

- `banner` – Offer a working action and dismissal, not just a warning.
- `callout` – Compare inline advice and a warning without interrupting reading.
- `notification` – Show a persistent message next to the transient Toast alternative.
- `notificationbell` N Open the popover and update the visible and spoken unread count.
- `toast` E Split client and server examples, label the languages and show stacking.
- `emptystate` – Contrast no records with no matches and give each a useful action.
- `spinner` – Put the indicator in a real busy region with a completion state.
- `progress` E Pair determinate and indeterminate values with their labels and source.
- `skeleton` – Replace row, avatar and card placeholders with their actual content.
- `skeletontimeline` – Load a timeline in place without shifting its neighbors.
- `skeletonline` – Replace a placeholder with the breadcrumb it reserves space for.
- `pollingindicator` – Show the last refresh and a stopped or stale state.
- `networkretrybanner` – Let the reader trigger a failed request and successfully retry it.

### Records and activity

- `recordsummary` E Show the same record with and without optional metadata.
- `detaillist` – Show short, long and missing values in a labeled record.
- `factbox` – Compare secondary facts beside and below the main content.
- `entrylist` – Show ranked links, optional metadata and a wrapping title.
- `timeline` – Use dated events and an event with a long description.
- `commentthread` – Show nested replies and narrow-screen indentation.
- `changelist` – Show added, removed and changed values without relying on color.
- `shortid` – Display an abbreviated ID and demonstrate copying the complete value.
- `tag` – Compare a label with a dismissible tag; include the dismiss handler.
- `statusbadge` – Pair each color with its text and compare StatusPill.
- `statuspill` – Show the same status with and without the dot.
- `rating-display` – Compare a read-only average with the editable RatingInput.

### Metrics and charts

- `statcard` – Show increase, decrease and a value without a comparison.
- `statstrip` – Compare one figure with several at a narrow width.
- `metricband` E Contrast the same measurements in MetricBand and StatStrip.
- `animatedcounter` – Show the settled value with reduced motion enabled.
- `gauge` – Map thresholds to text as well as tone.
- `barchart` – Show labels and values for a small dataset including zero.
- `linechart` – Compare line and area presentations of the same series.
- `piechart` – Compare pie and donut and provide readable slice values.
- `scatterchart` – Label both axes and identify series without relying on color.
- `heatmap` – Pair the scale with readable values for individual cells.
- `sparkline` – Place the tiny trend next to its numeric summary.
- `waterfall` – Explain start and duration using overlapping request steps.

### Images and icons

- `icon` E Keep the searchable picker; show the chosen icon's Go, including accessible naming.
- `image` – Show intrinsic dimensions, responsive sources and meaningful alt text.
- `pipelineimage` – Compare a source image, placeholder and processed result.
- `thumbnail` – Place the preview in a record with a missing-image state.
- `avatar` – Show photo, initials fallback and optional presence.
- `avatargroup` – Explain overflow and how to identify people beyond the limit.
- `gallery` N Provide a small image set and open the chosen item in Lightbox.
- `lightbox` N Mount the viewer; test next, previous, zoom, dismissal and return focus.
- `carousel` – Show touch scrolling, labeled controls and first/last behavior.

### Code and documents

- `codeblock` D Separate the sample being displayed from the Go that renders it.
- `codetabs` D Show the Go defining the tabs, not just the samples in each panel.
- `diffviewer` D Render one diff in unified and split modes with its constructor.
- `jsonviewer` – Expand a nested object and show the input data and constructor.
- `markdown` – Pair markdown source with rendered headings, links and lists.
- `terminalblock` – Distinguish copyable commands from their output.

### Page patterns and themes

- `hero` – Show a single call to action, then add secondary actions and media.
- `herosplit` – Compare with Hero using the same content; check phone order.
- `pricingcard` – Contrast standard and featured plans with working destinations.
- `authcard` – Show what belongs to the shell versus the sign-in form and handler.
- `themetoggle` – Cycle system, light and dark and restore the starting preference.
- `themepicker` – Show theme registration and how to reset the selection.

### Building interfaces → Interaction recipes

- `rpc-signal` I Show the returned value and the signal consuming it.
- `rpc-open-widget` I Show registration and the response that opens the dialog only on success.
- `rpc-form-signal` I Keep the form in place and demonstrate an invalid response.
- `rpc-navigate` I Contrast successful navigation with a failed action that stays on the page.
- `optimisticinlineedit` I Reject an edit and restore the prior value.
- `optimisticcreate` I Reconcile the pending row with the authoritative server list.
- `optimisticdelete` I Show cancel, confirm and recovery when deletion fails.
- `optimisticslow` I Contrast a delayed success and a failed save with retry.
- `signal-store` E Trace one producer, two consumers and a reset.
- `signal-animate` E Match the real signal and targets; include a reduced-motion path.
- `scroll-reveal` E Compare first appearance with reduced motion and content without script.
