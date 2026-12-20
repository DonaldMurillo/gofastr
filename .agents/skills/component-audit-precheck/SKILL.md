---
name: component-audit-precheck
description: >-
  Temporary pre-audit checklist abstracted from Donald's 69-component live review
  in the GoFastr website rework session. Run this on upcoming component guides
  (both styled `/components/{slug}` and paired `/headless/{primitive}`) BEFORE
  handing Tailscale preview URLs to the user. Kept in-repo until the
  159-component audit finishes; delete once complete.
---

# Component Audit Pre-Check (Temporary)

> **Temporary skill** — distilled from every recurring complaint, bug catch, and
> UX/API bar raised across the first 69 user-checked components in
> `docs/proposals/component-gallery.md`. Delete `.agents/skills/component-audit-precheck/`
> once the audit wraps up (do not stage or commit it).

## Goal

Catch and fix (or clearly surface for decision) the exact classes of issues the
user hits on an iPhone and desktop **before** sending a component link.

Never hand over a component based on Go tests or DOM assertions alone. Always
exercise the live rendered page in a real browser at desktop and phone widths,
interact with every example, and inspect screenshots.

---

## 1. Mobile & iOS Safari / WebKit Checks (Chrome 320px/390px + Real iOS Simulator)

Run every component at **390×844** (light + dark) and **320×568** in Chrome
plus **1280×900** desktop, AND spot-check real WebKit rendering and interaction
in **iOS Simulator Safari** (using the T3 `device_list` → `device_open` →
`agent-device` → `device_screenshot` tools so real iOS Safari quirks are caught
live — never rely on Chromium emulation alone for Safari inputs, keyboards,
selects, scroll, or zoom!):

- **Real iOS Safari checks (via `device_open` + Safari)**:
  - Open the component URL in Simulator Safari (using `http://127.0.0.1:<port>`
    or the Tailscale HTTPS URL) and inspect with `device_screenshot`.
  - Tap inputs/selects/textareas to verify **no iOS Safari auto-zoom**,
    **correct on-screen keyboard** (`inputmode="numeric"` / `"decimal"` / text),
    and **clean native control rendering** (date/time/select width & alignment).
  - Tap interactive buttons/forms/steppers/links to confirm touch target feel,
    zero layout bounce, and SPA scroll stability on real WebKit.

- **Zero horizontal overflow** on `document.documentElement` and inside preview
  cards. Watch specifically for `<input type="date|datetime-local|time">`,
  `<select>`, `<pre>`, long filenames/URLs, and grid tracks missing
  `minmax(0, 1fr)`.
- **Touch targets & visual sizing**: Interactive controls (chips, switches,
  toggles, icon buttons, steppers, close buttons, links) must not feel tiny on
  mobile — target `>= 44px` hit area on coarse pointers and readable visual scale
  (e.g., `Switch` scaled to 48×28px).
- **No iOS Safari auto-zoom**: Every text/number/select/textarea/temporal input
  must stay `>= 16px` font-size on touch devices (`@media (pointer: coarse)` as
  well as narrow width — not width-only).
- **Correct mobile keyboard (`inputmode`)**: Non-negative numeric inputs emit
  `inputmode="numeric"` / `inputmode="decimal"`, email/url/tel inputs use proper
  types/modes.
- **No wrapping regressions or row jumps**:
  - Flex/inline input+button combos (like `TagInput` `+` button) must NOT wrap
    onto an orphan second line at 390px (`min-inline-size: 0` on text fields).
  - Buttons whose label changes during pending/success/error/toggle states
    (like `OptimisticAction`, `Show`/`Hide`) must preserve `min-inline-size` so
    they never collapse width and jump flex rows.
  - Triggers (especially avatar/dropdown buttons) must NOT change size on tap or
    when their popover opens.
- **No focus-ring clipping**: Tab through controls inside preview cards and
  bounded scroll containers — `:focus-visible` outlines must not be clipped at
  container edges.
- **No stacked touch traps**: Overlapping thumbs or stacked handles (e.g.
  `RangeSlider` at max/min) must remain individually grabbable on touch.

---

## 2. Layout Stability, Zero-Bounce, & SPA Polish

- **Zero layout bounce on validation / RPC / submit**:
  - Click Submit with empty/invalid inputs repeatedly (e.g. 2–3×) and measure
    element bounding rects (`ResizeObserver` / before-during-after rects).
  - Form errors must reserve vertical space (`ReserveError: true` / steady
    error line) and in-flight RPC retries must NOT blank out existing errors
    before the response returns (no white flash + button bounce).
- **Zero-reload GET demos**: Interactive GET forms should use `data-cui-spa`
  (default on `ui.Form`) so interacting does not trigger a full 2000s-style page
  reload, and does NOT jump the left sidebar scroll position or flash the TOC.
- **Browser Back / history preservation**: For stateful controls (popovers,
  overflow menus like `Toolbar` `...`, URL-driven tabs/filters/selection),
  navigate away and click **Back** — controls and active states must restore
  cleanly.
- **Visual alignment & spacing**:
  - Check badges, numbers, hints, labels, and live `<output>` values for
    baseline alignment (e.g. `Checkbox` hints flush with label text, `Slider`
    `<output>` beside label rather than wrapping underneath).
  - Adjacent action buttons (dialogs, toolbars, form footers) must have visible
    default spacing (`gap`) and stay configurable.

---

## 3. Real Interactive Examples (No Dead, Fake, or Confusing Demos)

Test EVERY example on the page by actually clicking, typing, submitting, and
recovering:

- **Every claim in the description must work live**:
  - If an example mentions a character limit, range, required field, or
    validation error, test BOTH failing input and valid recovery — errors must
    appear AND clear cleanly.
  - Cancel / Close / Reset / Remove / Dismiss buttons must actually work (not
    dead `data-cui-*` attributes like `ConfirmAction`'s old `data-cui-rpc-close`).
- **States must be visually distinct and truthful**:
  - **Disabled** controls must look visibly disabled (muted surface/text,
    `cursor: not-allowed`, NO hover highlight leak) and actually reject clicks/edits.
  - **Checked + invalid** (or selected + invalid) CSS specificity must keep the
    error ring/color visible — selecting an invalid option must NOT turn off red
    error styling.
  - **Empty / no-results state**: Typing a non-matching query (e.g. `"zzz"`)
    must show a styled, non-clickable, customizable empty state — never a broken
    empty sliver.
  - **Scrollable / realistic density**: Lists, textareas, and menus should show
    how they behave with realistic content (scrolling, long wrapping titles,
    multi-item states) when relevant.
- **Clarity of examples & UI-library polish (NO "plumbing mode")**:
  - This is a UI library — examples MUST look like real, polished product UI
    (realistic domain data, clear hierarchy, badges, timestamps, actions), NOT
    bare buttons with meta-prose describing internal wiring (`"ClosePaneOnClick
    with an empty pane closes..."`).
  - An example must make the component's purpose immediately obvious at a glance
    (like `PageHeader` shown inside a miniature app screen, or `PaneHost` shown
    as a real Releases queue + Inspector + Activity timeline).
  - Copy must match real browser behavior (e.g., never tell users to `"type
    YYYY-MM-DD"` on a locale-formatted `<input type="date">`).
- **De-AI-slop copy (terse, concrete, human voice)**:
  - Cut LLM filler, throat-clearing, em-dash chains, and robotic meta-prose
    (`"Enable X on long documentation pages to..."`, `"Confirm server-side
    validation, ownership scope checks, idempotency keys..."`, `"seamlessly"`,
    `"effortlessly"`, `"elevate"`, `"delve"`).
  - Write guide titles, `Use`, `Notes`, and example copy like a terse senior
    engineer writing real product copy: concrete, scannable, plain words,
    short sentences, zero fluff.
  - Question awkward or jargon-y labels/terminology honestly (e.g., flag if a
    term feels unnatural or stretched in context).
- **Keep in-page demo state on the route (Hard Rule 1)**:
  - Interactive examples must NOT jump to unrelated off-page docs URLs when the
    user expects an in-place swap (e.g., `ListDetail`, `TabNav`, `SegmentedLinks`,
    `Tree`, `Menu` should drive `?guide-*=` query params or local signals in place,
    mark active items with `aria-current="page"`, and provide a Back/Clear path).
- **Use `ui.Resizable` and `ui.Fullscreen` for responsive & full-viewport demos**:
  - Wrap responsive layout/grid/header demos in `ui.Resizable` so desktop users
    can drag-test narrow widths live.
  - Enable `Fullscreen: true` (`ui.Fullscreen`) on full-viewport shells
    (`PaneHost`, `Workbench`, `ListDetail`, `PageHeader`, `Sidebar`, etc.) so
    users can experience them edge-to-edge on desktop and iPhone Safari.
- **Unified overlay / drawer quality bar**:
  - Every drawer, bottom sheet, modal, and backdrop must consume
    `core-ui/style/overlay.go` (frosted `backdrop-filter: blur(4px)`, `oklab`
    scrim, rounded leading/top corners, elevation shadow + highlight ring, smooth
    enter/exit animation, safe-area insets) and `core-ui/runtime/src/overlay.js`
    (`__gofastr._overlay` Tab trap).
  - Verify comfortable inner slot padding on drawers/sheets (no flush-to-edge
    text) and real grabbable drag handles (`>= 24px` height, `touch-action: none`)
    on bottom sheets.
- **Industry-standard UX, not thin wrappers**:
  - Ask honestly: *"Would a user expect richer standard behavior here?"*
    Examples from the first 69: `OneTimeCode` needed separate tabbable/pasteable
    digit cells; `PasswordInput` toggle needed `"Show"` / `"Hide"`; read-only
    `Rating` needed fractional star fills; `Repeater` needed icon buttons AND
    behavior-only custom-placement helpers; `Container` needed `Query: true`
    container-query opt-in; `PaneHost` needed mobile slide animation + frosted
    overlay depth; overlays needed a unified CSS + runtime + `headless.Overlay`
    primitive.
  - If a component intentionally defers a richer pattern to another component
    (e.g. native `Select` vs `Combobox`/`Menu`), verify `Use` and `Related`
    explicitly point there.

---

## 4. Go API Ergonomics, Escape Hatches, & Headless Parity

Read the actual `framework/ui/<comp>.go`, `framework/headless/<comp>.go` (if
any), `examples/site/guide_*.go`, and `internal/componentstarter/templates/<slug>.go`:

- **Idiomatic Go API**: Flag non-idiomatic field names (like `Do:` instead of
  `Action:`), awkward repeated string keys, or `ExtraAttrs` hacks where a typed
  field belongs (`Value`, `Label`, `Disabled`, `External`, `Ctx`). Remember:
  the user prefers clean breaking renames + repo-wide migration over shims —
  flag API changes for quick user approval before changing exported symbols.
- **Customization & escape hatches**: Verify callers can customize slots/markup
  (`Icon`, `HandleContent`, `TriggerContent`, `CloseContent`), behavior/events,
  spacing, or labels without forking the component. Check whether a local/client
  mode makes sense alongside RPC/server mode.
- **Headless primitive & `/headless/{slug}` parity (LIVE & TESTED)**:
  - Does this component have (or need) a `framework/headless` primitive?
  - Does the paired `/headless/{primitive}` page exist, cross-link both ways,
    and show a **working live preview** (`#preview`)?
  - Verify the preview's **actual behavior and geometry in Chromium** (never
    assume `Classes: nil` works visually — complex interactive primitives like
    `Overlay`, `Resizable`, `PaneHost`, `Fullscreen` should have a scoped
    `headlesspreview` showcase `Demo` wired via `headless.Classes`, and pure
    unstyled previews must honestly label themselves *"Unstyled HTML preview"*
    or *"Unstyled live preview"* so browser-default `<ol>`/`<button>` styling
    is never misrepresented as styled!).
  - Remember `ownstyle` `@scope` stops at `[data-cui-internal]` — never wrap
    a `headlesspreview` demo inside a `ui.*` layout component, and pass caller
    slot markup (`HandleContent`, `TriggerContent`, `CloseContent`) when an
    owned stylesheet needs to style those slots.
- **Kit contract hygiene**:
  - Always run `TestKitMarksInternalSubtrees` (`internalIf(allOwn(...))` in
    `framework/headless`) and `TestKitRootPlacementRulesAreLowered` (lower
    cross-kit placement rules with `:where(...)`), plus `core-ui/check`,
    `framework/contracts/analyzers`, and `go run ./cmd/primitives lint`.
- **Semantic HTML, Reader Mode & Accessibility**:
  - Semantic elements (`<fieldset>`/`<legend>`, `<figure>` for code blocks,
    proper heading hierarchy with one `<h1>` per page).
  - Keyboard focusability on scrollable regions (`tabindex="0"` + focus ring)
    and full keyboard navigation (Tab, Arrows, Escape + focus return).
  - **0 axe-core violations** at desktop and mobile in both light and dark modes.
  - Check WCAG AA contrast in both light and dark modes (watch `--color-text-subtle`
    on `--color-surface-soft` and dark-mode unchecked control borders/thumbs).

---

## 5. Pre-Audit Output & Handoff Protocol

When pre-auditing a batch of components:

1. **Inspect code + live browser behavior + screenshots** for each component in
   the batch (desktop 1280px, phone 390px light & dark, narrow 320px).
2. **Triage findings honestly** (never agree blindly; distinguish real bugs,
   intentional native browser behavior, and API/design trade-offs):
   - **Auto-fixable clear bugs** (CSS/layout bugs, broken demo interactions,
     contrast/a11y bugs, missing cross-links, stale copy): fix, add regression
     tests, verify with `go test` + `primitives check`, and rebuild the live
     Tailscale preview.
   - **API changes / new features / invariant changes**: do NOT unilaterally
     change public APIs or weaken primitives — list them clearly with a concise
     recommendation so the user can approve/reject in one word.
3. **Keep the preview server alive** on Tailscale HTTPS
   (`https://donalds-macbook-pro.tail411c91.ts.net:8443`) and **always** provide
   clickable Tailscale HTTPS links for both `/components/{slug}` and its paired
   `/headless/{primitive}` when presenting the next component to check.
4. Once the user approves a component, update its line in
   `docs/proposals/component-gallery.md` from `Published (needs user check)` to
   `Published (user-checked)` and present the next one.
