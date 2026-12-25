# UI & Layout Audit (`gofastr audit ui`)

`gofastr audit ui` audits a running GoFastr app in real headless Chrome across
desktop (`1280x900`), tablet (`768x1024`), mobile (`390x844`), and narrow
(`320x568`) viewports using a 3-tier pipeline that catches real UX defects
standard DOM-presence tests miss:

- **Horizontal overflow**: detects document horizontal scroll (`scrollWidth > clientWidth`) and pinpoints the overflowing node while allowing explicit inner scroll strips.
- **Unexpected layout shifts on feedback**: measures `PerformanceObserver("layout-shift")` CLS and scroll-adjusted element `DOMRect` jumps when submitting forms (bypassing native constraint tooltips on SPA/island POST forms with required fields so server-side validation shifts are caught).
- **Dashboard sidebar scroll-out**: scrolls long pages and verifies that sidebars stay sticky or independently scrollable instead of disappearing off the top of the viewport.
- **Visual hierarchy & wrap bloat**: detects stacked search/button/filter rows (including mobile-stacked filter `<aside>` blocks above card grids) consuming too much above-the-fold space before primary tables/lists/card grids, orphan inline button wraps, squeezed `<115px` toolbar search inputs, multi-line header nav/CTA wrapping or 3+ row mobile top bars (`header_wrap_bloat`), tiny mobile touch targets, and `<16px` mobile inputs that trigger iOS Safari auto-zoom, while exempting dedicated POST creation forms.
- **Text crush, occlusion, clipping & media integrity**: detects text columns crushed into narrow vertical ribbons (`crushed_text_column`), overlapping sibling card/header elements, `DetailList`/`MetricBand` Range text collisions, or stuck-open initial dropdown overlays (`element_occlusion`), desktop tables clipping row actions inside scroll wrappers (`desktop_table_clip`), horizontally clipped headings, breadcrumbs, or detail values (`text_truncation_clip`), staggered sibling card cover-art baselines (`card_media_misaligned`), and broken visible `<img>` assets (`broken_media`).
- **Accessibility (`--a11y`)**: optionally includes axe-core scans on the same settled pages.

## Quick start

```sh
# Audit a running app (auto-discovers pages via MCP app_pages or /sitemap.xml)
gofastr audit ui --url http://127.0.0.1:8080

# Audit a running `gofastr dev` project with authenticated dev session
gofastr audit ui --dir . --as admin@example.com

# Authenticate via /login without putting passwords on argv
GOFASTR_AUDIT_PASSWORD="..." gofastr audit ui --url http://127.0.0.1:8080 --email admin@example.com --password -

# Output machine-readable AuditGraph JSON and save screenshots
gofastr audit ui --url http://127.0.0.1:8080 --json --screenshots ./audit-shots
```

## 3-tier execution model

1. **Tier 0 — Introspection & Geometry Invariants (`0 ms` model overhead)**:
   Reads `app_pages` and `app_entities` over `/mcp` when available (falling back
   to `/sitemap.xml`), drives headless Chrome probes, and produces a masked
   `audit-prompt-v1` snapshot with `$NODEk` slots.
2. **Tier 1 — Offline Local S1 (Zero external API keys)**:
   Borderline hierarchy and shift cases run through a built-in zero-download
   calibrated System One scorer (`<1 ms`), or an optional lazy-loaded pure-Go
   GGUF model (`Q4_0`/`Q8_0`, zero CGo) installed via `gofastr audit model`.
   Every candidate output is gated by Go's deterministic verifier against live
   DOM geometry so models cannot hallucinate selectors or metrics.
3. **Tier 2 — Optional BYO-LLM escalation**:
   Pass `--llm-url`, `--llm-model` (or `GOFASTR_AUDIT_LLM_URL` /
   `GOFASTR_AUDIT_LLM_MODEL` / `GOFASTR_AUDIT_LLM_API_KEY`) to escalate only
   ambiguous (`ESCALATE:`) pages to your own OpenAI-compatible or Anthropic
   endpoint, optionally attaching viewport screenshots (`--llm-images`).

## Local GGUF model management

```sh
gofastr audit model status
gofastr audit model install --file ./gofastr-audit-s1-q4_0.gguf [--sha256 <hex>]
gofastr audit model verify
```

## Baseline waivers for CI

Lock intentionally accepted exceptions by route, viewport, rule, and layout hash:

```sh
gofastr audit ui --url http://127.0.0.1:8080 --write-baseline .gofastr/audit-ui-baseline.json
gofastr audit ui --url http://127.0.0.1:8080 --baseline .gofastr/audit-ui-baseline.json
```

## Custom UI rules (`ui_audit` in `gofastr.settings.yml`)

Projects can declare app-specific geometry invariants, advisory taste rules, and
built-in threshold overrides under `ui_audit:` in `gofastr.settings.yml` (loaded
automatically by both `gofastr audit ui` and MCP `browser_audit_ui`), or pass a
standalone file with `--rules <file>`:

```yaml
version: 1

ui_audit:
  thresholds:
    table_clip_min_viewport_px: 768   # default 1024; catch tablet scroll-table clips too
    max_controls_fold_ratio: 0.35     # default 0.42
  rules:
    - id: custom.hero_cta_limit
      routes: ["/"]
      viewports: [desktop, mobile, narrow]
      selector: ".fui-hero-split__copy .fui-button"
      severity: medium
      assert:
        max_count: 2
      fix: "Keep hero CTAs to at most 1 primary + 1 secondary action."

    - id: custom.card_title_lines
      kind: taste                     # advisory by default (does not fail CI unless blocking: true)
      routes: ["/catalog/*"]
      selector: "[data-cui-comp='ui-card'] .fui-card__heading"
      severity: low
      assert:
        max_lines: 2

    - id: custom.pricing_emphasis
      kind: taste
      routes: ["/pricing"]
      prompt: "Flag if the recommended tier does not visually stand out."  # Tier 2 BYO-LLM only; skipped offline
```

Supported declarative assertions (`assert:`): `must_exist`, `forbid`,
`min_count`, `max_count`, `above_fold`, `max_y_px`, `min_width_px`,
`max_height_px`, `max_lines`, `min_font_px`, `min_touch_target_px`, and
`aligned_top_delta_px`. All custom rule findings flow through the same
`AuditGraph`, `--json` output, and `--baseline` waiver locks. In Go tests or
custom runners, implement `uiaudit.CustomRule` (or `uiaudit.CustomRuleFunc`) and
pass it via `uiaudit.RunConfig.CustomRules`.

## Taste Profiles & Codified Taste Engine (Tier 0.5 / Tier 1a / Tier 2)

Alongside blocking structural defects, `gofastr audit ui` runs a zero-dependency
**advisory Taste Engine** (`kind: taste`, `advisory: true` by default — surfaced
in reports without failing CI exit codes unless `taste_blocking: true` is set):

- **Tier 0.5 deterministic DOM + pure-Go PNG telemetry**: measures typography
  scale and monotonicity, prose measure (`ch`), nested card depth, near-miss
  X-axis alignment (`5–18px`), sibling card footer stagger, above-fold primary
  CTA competition, badge/pill clutter, GoFastr template-tell fingerprints,
  OKLab *effective* surface separation (never penalizing `DefaultTheme()` light
  bordered cards), rendered APCA (`Lc`) contrast, media-masked figure-ground
  whitespace ratio, 4×4 Sobel focal-asymmetry Gini, chrome chroma/hue clusters,
  and dark-mode bright islands.
- **Built-in Taste Profiles**: `default-product`, `swiss-editorial`,
  `dense-terminal`, `warm-tactile`, and `brutal` (aligned with `theme.Brutal()`).
  Configure via `ui_audit:` in `gofastr.settings.yml`, `.gofastr/taste-profile.yml`,
  or `--taste-profile <preset|file>` (`--no-taste` disables taste scoring).
- **Tier 1a pure-Go Bradley-Terry preference scorer & trainer**: an embedded
  ~5 KB pairwise preference model (`<1 ms`) with a 5-fold bootstrap ensemble for
  uncertainty `ESCALATE`. Teams can calibrate local weights in pure Go:

```bash
gofastr audit taste profile --list
gofastr audit taste label --better after.png --worse before.png --app myapp
gofastr audit taste train --pairs .gofastr/taste/pairs.jsonl --out .gofastr/taste/weights.json
```

- **Tier 1b / Tier 2 visual escalation**: optionally attach a local frozen
  vision embedding server (`--vision-url` / `GOFASTR_AUDIT_VISION_URL`) for
  late fusion, or configure `--llm-url` / `--llm-model` so escalated routes
  receive a single pure-Go **composite contact sheet**
  (`desktop-light | desktop-dark | mobile-light` + optional `anchors.golden` /
  `anchors.anti_golden` PNGs). Measurable `TASTE:` claims are verified against
  `TasteVector`, while qualitative notes land in non-blocking `critique_notes`
  tagged `stage=byo_llm_unverified`.

## MCP integration (`gofastr dev mcp`)

Coding agents connected to `gofastr dev mcp` can call:

- **`browser_taste_profile`**: read-only pre-build guidance returning the
  project's active Taste Profile (density, preferred recipes, patterns to avoid,
  and metric bands) before writing UI code.
- **`browser_audit_ui`**: run the full 3-tier structural + advisory taste audit
  with optional `path`, `as`, `a11y`, and `taste_profile` parameters,
  automatically applying `ui_audit:` rules and Taste Profile settings from
  `gofastr.settings.yml`.

