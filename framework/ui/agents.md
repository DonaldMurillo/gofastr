# framework/ui — the component catalog

The design system ships 160+ ready-made components — layout
(Hero, Grid, Stack, Sidebar, PageHeader, RecordSummary), forms (Form, FormField,
Select, TagInput, step wizards), data (DataTable, MetricBand, StatCard, charts,
DetailList), chrome (AuthCard, ThemeToggle, Card, Banner) —
plus the layout primitive that owns page shells (`core-ui/app`:
`app.NewLayout` with outlets and fills — `gofastr docs layouts`),
the headless primitives every component is built on (`framework/headless`),
overlay widgets (`core-ui/widget/preset`), copyable CLI starters
(`gofastr new component [slug]`), and theme tokens (`framework/ui/theme`).
All styling and structural markup lives in this system; apps bringing their own
design system pair `framework/headless` with an app-owned stylesheet
(`<name>.style.css` + `gofastr generate styles`).

**Use this when** the prompt mentions: page, screen, layout, form,
table, list, card, button, modal, drawer, dropdown, toast, chart,
navigation, sidebar, hero, badge, avatar, theme, dark mode, styling,
CSS, "make it look …", or any other UI surface.

**Import:** `github.com/DonaldMurillo/gofastr/framework/ui` (theme
tokens: `github.com/DonaldMurillo/gofastr/framework/ui/theme`)

## Composition before component selection

For any new page or material redesign, decide the primary user task,
intended density, dominant element, composition model, mobile priority order,
and two familiar patterns to avoid before choosing components. Then read:

```text
gofastr docs ui-composition-recipes
```

Choose the closest full-page grammar and adapt its information hierarchy. The
recipes compose existing framework surfaces such as `RecordSummary`,
`MetricBand`, `HeroSplit`, `PaneHost`,
`Responsive`, `AnchoredRail`, `FilterToolbar`, `Gallery`, `Timeline`,
`DetailList`, `Container`, `Stack`, and `Grid`; they are not permission to add
app CSS.

Composition requirements:

- Give every route one dominant element or decision.
- For a dominant record, incident, or operational state, use `RecordSummary`
  with `MetricBand`; do not repeat the same state in a separate Banner. Keep
  its description to one or two sentences and its highlight to one decision
  plus one short condition. Put compact owner/presence context in `Aside`, use
  `MetricBandItem.Hint` for trends or qualifiers, and move full narrative or
  rosters later.
- Put CTAs in a component `Actions` slot or `Cluster`. A direct child of the
  default `Stack` stretches, so it is not an action row. `RecordSummary`
  deliberately places `Actions` in its lead region so the primary path stays
  in the first useful phone viewport. `Cluster` wraps whole controls by
  default; reserve `ClusterConfig.NoWrap` for compact chrome known to fit.
- On wide detail routes, pair related bounded modules such as `DetailList`s in
  `Grid` instead of stacking them in a half-width column with an accidental
  empty rail. Reflow that authored desktop composition to one column on phones.
- The site header, footer and docs page are the app's own packages, not
  kit components: scaffold them with `gofastr generate package siteheader`,
  `sitefooter`, or `docpage` (Go plus an owned `<name>.style.css`, tokens for every
  dimension). If the wordmark is long, give the phone row a shorter mark
  rather than squeezing status, identity, and navigation into one row.
- Keep the scaffold's `WithTheme(theme.Default())`: it supplies a complete
  adaptive palette for `ThemeToggle` and OS dark preference. App-owned themes
  must define every semantic `DarkColors` value before rendering a toggle.
- Use `ui.Link` for visible text links; never depend on browser-default
  anchor colors. Links inside the app's own header or footer take their
  look from that package's owned sheet.
- Group with typography, alignment, whitespace, and separators before adding
  another Card.
- Do not default to a stat-card row, three equal feature cards, a centered
  gradient hero, decorative pills, nested cards, or equal visual weight for
  every section.
- Use equal columns only for genuinely equal concepts. Vary width and density
  when the content has a clear priority.
- Design the 390px reading/action order explicitly. Mobile is not the desktop
  DOM mechanically stacked into one column.
- Keep desktop `DataTable` screens to 5–6 columns so row actions never clip off
  the right edge: combine related metadata into two-line `ui.Stack` cells, mark
  short ID/status/action columns `Fit: true`, and mark wide text columns
  `Truncate: true` or `Wrap: true`. Pair `ResponsiveRows` with `Phone*` slots
  and keep row action buttons at default size (not `ButtonSizeSmall`).
- On `FilterToolbar` with 2 or more filter facets (or facets + sort), set
  `Dropdown: true, Compact: true` so mobile keeps search + Filters on one
  compact row instead of stacking 4–6 vertical filter bands above the data.
- In multi-column `Card` grids with images (`OptimizedImage`), render the media
  first in the card body (or keep `CardConfig.Description` concise enough to
  stay single-line across sibling cards) so cover art aligns on one crisp
  horizontal baseline across every column.
- Keep hero action clusters to at most one primary and one secondary CTA (never
  three stacked buttons on mobile), and keep `SegmentedLinks` labels short (1–2
  words) so strips do not wrap into multi-row grids on phones.
- Use realistic domain content; placeholder copy prevents credible hierarchy.

Before finishing UI work, run `gofastr audit ui --dir .` (or MCP
`browser_audit_ui` while `gofastr dev` is running) and fix every finding
(horizontal overflow, desktop table clipping, mobile filter bloat, feedback
layout shifts, sidebar scroll-out, small touch targets). Then render the result
near 390px, 768px, and 1440px in light and dark schemes, inspect the actual
pixels, identify the three weakest visible decisions, and revise them.
Compilation and component compliance alone do not complete a UI task.

**Before hand-rolling any markup or CSS**, check the catalog — the
component you want almost certainly exists:

1. `gofastr new component` — list copyable Go starters; `gofastr new component <slug> [--dry-run]`
   writes a compiling starter directly into your current package.
2. `gofastr docs ui-new-components` — one-page index of every
   component, with its package and demo slug.
3. `go doc github.com/DonaldMurillo/gofastr/framework/ui` — the full
   inventory; `go doc .../framework/ui.<Name>` for one component's
   config and constructor.
4. Live interactive guides with Go source at
   `https://gofastr.dev/components/<slug>` (and
   `https://gofastr.dev/headless/` for unstyled primitives),
   or locally via `gofastr docs serve` (add `--full` for server-backed demos).

**Shape:**
```go
import "github.com/DonaldMurillo/gofastr/framework/ui"

header := ui.PageHeader(ui.PageHeaderConfig{
    Title:    "Customers",
    Subtitle: "1,283 active",
    Actions:  ui.Button(ui.ButtonConfig{Label: "New customer"}),
})
```

**Don't reinvent** a styled `<div>`, an unscoped stylesheet, or a
hand-rolled table/form/nav. When using `framework/ui`, theming goes through the
`framework/ui/theme` tokens (`--color-*`, `--font-*`), never direct CSS
properties. If you are building a custom design system instead of using the
kit's default styling, pair `framework/headless` with an app-owned stylesheet
(`<name>.style.css` + `gofastr generate styles`).
