# UI & Layout Audit (`gofastr audit ui`)

`gofastr audit ui` audits a running GoFastr app in real headless Chrome across
desktop (`1280x900`), tablet (`768x1024`), mobile (`390x844`), and narrow
(`320x568`) viewports using a 3-tier pipeline that catches real UX defects
standard DOM-presence tests miss:

- **Horizontal overflow**: detects document horizontal scroll (`scrollWidth > clientWidth`) and pinpoints the overflowing node while allowing explicit inner scroll strips.
- **Unexpected layout shifts on feedback** measures `PerformanceObserver("layout-shift")` CLS and scroll-adjusted element `DOMRect` jumps on GET submissions. The probe checks the clicked button’s method and encoding overrides and skips non-GET RPCs on the button or form. Use `--probe-mutations` only on a disposable development app. It allows writes and can bypass native validation on SPA and island forms to measure server-side feedback. Custom page scripts can still send requests independently of the probe.
- **Dashboard sidebar scroll-out**: scrolls long pages and verifies that sidebars stay sticky or independently scrollable instead of disappearing off the top of the viewport.
- **Visual hierarchy & wrap bloat**: detects stacked search/button/filter rows (including mobile-stacked filter `<aside>` blocks above card grids) consuming too much above-the-fold space before primary tables/lists/card grids, orphan inline button wraps, squeezed `<115px` toolbar search inputs, multi-line header nav/CTA wrapping or 3+ row mobile top bars (`header_wrap_bloat`), tiny mobile touch targets, and `<16px` mobile inputs that trigger iOS Safari auto-zoom, while exempting dedicated POST creation forms.
- **Text crush, occlusion, clipping & media integrity**: detects text columns crushed into narrow vertical ribbons (`crushed_text_column`), overlapping sibling card/header elements, `DetailList`/`MetricBand` Range text collisions, or stuck-open initial dropdown overlays (`element_occlusion`), desktop tables clipping row actions inside scroll wrappers (`desktop_table_clip`), horizontally clipped headings, breadcrumbs, or detail values (`text_truncation_clip`), focusable controls within `<2px` of an `overflow-x: hidden`/`clip` ancestor edge (`focus_ring_clipped`), fixed or sticky full-viewport overlays declaring `dvh` height (`viewport_dvh_overlay`), simulated HTTP 500 RPC/form failures under `--probe-mutations` that wedge buttons or block the body without an error alert (`error_recovery_wedge`), staggered sibling card cover-art baselines (`card_media_misaligned`), and broken visible `<img>` assets (`broken_media`). Lazy images below the fold are loaded first, for up to 3 seconds; one still loading then is listed as not checked.
- **Accessibility (`--a11y`)**: optionally includes axe-core scans on the same settled pages.

## Quick start

```sh
# Audit a running app (auto-discovers pages via MCP app_pages or /sitemap.xml)
gofastr audit ui --url http://127.0.0.1:8080

# Audit a running `gofastr dev` project with authenticated dev session
gofastr audit ui --dir . --as admin@example.com

# Authenticate via /login without putting passwords on argv
GOFASTR_AUDIT_PASSWORD="..." gofastr audit ui --url http://127.0.0.1:8080 --email admin@example.com --password -

# Also probe POST/non-GET form validation feedback (disposable local/dev app only; may mutate data)
gofastr audit ui --url http://127.0.0.1:8080 --probe-mutations

# Output machine-readable AuditGraph JSON and save screenshots
gofastr audit ui --url http://127.0.0.1:8080 --json --screenshots ./audit-shots
```

`--schemes` takes `light`, `dark` or both, and exits 2 on anything else.

### Which pages it checks

With `--pages` it checks the pages you name. Otherwise it asks the app over MCP,
and if that gives nothing it reads `/sitemap.xml`, following a sitemap index into
its parts; a page keeps the query string the sitemap gives it. An app that
answers 404 or 410 there has one known page, `/`. A sitemap
that redirects, fails, does not parse or lists no page stops the run. Pass
`--pages` to get past it.

### What counts as a failure

The run exits 1 when it finds a blocking defect, cannot reach a page, or checks no
page at all. The report lists what did not run under **Not checked**:

| Not checked | Fails the run |
|---|---|
| A `prompt` rule with no LLM set, a failed request, or a reply it could not use | When the rule is blocking |
| A sign-in page that sent the signed-in session elsewhere | Only when no other page was checked |
| A custom rule whose `routes`, `viewports` or `schemes` matched no checked page | No |
| An LLM layout review, taste review or vision score that failed | No, but a page left for review stays unsettled in the report |

`--json` has the same list in `not_checked`, on the run and on each page.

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
   Setting only one of the URL and the model exits 2.

## Local GGUF model management

```sh
gofastr audit model status
gofastr audit model install          # UI audit model (~219 MB Q4_0, SHA-256 verified)
gofastr audit model install --code   # Code audit model (~369 MB Q8_0, SHA-256 verified)
gofastr audit model verify
gofastr audit model verify --code
```

Without flags, `install` downloads the pinned `audit-s1-v1` release artifact and
verifies its SHA-256 digest, GGUF headers, tensors, and tokenizer before placing
it in the user cache. Pass `--file <path>` or `--url <https://...>` (with
optional `--sha256 <hex>`) to install a custom GGUF instead. Both audits still
work offline without installing a model.

### Checking the UI audit benchmark

From the repository root, run `go run ./cmd/auditeval -validate-gold -eval-local-s1`
to verify all 80 cases and score the local pipeline. The scores measure tag and
rule agreement. They do not measure whether a model chose the exact DOM node.
A `-gold` file with no cases is refused: the command prints
`load gold <file>: the file holds no benchmark cases` and exits 1.

`go run ./cmd/auditdatagen -write-gold` regenerates the benchmark along with
the training and validation sets. The benchmark keeps its original desktop,
mobile, and narrow viewports because predictions are matched by case ID.
Give a changed prompt a new ID before scoring saved predictions. The generator
excludes exact benchmark prompts from training and validation, but the sets
share synthetic templates. Test on real pages to assess generalization.

## Baseline waivers for CI

Accept the findings you have today, and fail on new ones:

```sh
gofastr audit ui --url http://127.0.0.1:8080 --write-baseline .gofastr/audit-ui-baseline.json
gofastr audit ui --url http://127.0.0.1:8080 --baseline .gofastr/audit-ui-baseline.json
```

A waiver covers one rule on one element, on one route, viewport and color scheme,
while the page's layout hash stays the same. It also records how bad the defect
was. The same rule on another element is reported, and so is the same element when
the defect grows by a whole unit (a pixel, for most rules) or more elements break
the rule. A smaller defect stays waived. Write the baseline again to accept a new
finding.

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
      prompt: "Flag if the recommended tier does not visually stand out."  # needs --llm-url and --llm-model
```

A route ending in `/*` or `/**` matches that path and everything under it, so
`/admin/**` covers `/admin` and `/admin/users/1`. The report names a rule that
matched no checked page.

A `prompt` rule needs an LLM. One that blocks, which is the default for every
`kind` but `taste`, fails the run when it could not be asked. Set
`blocking: false` on a rule you want skipped when no LLM is set.

For each matching `prompt` rule the provider receives a separate request. It
can return `PASS:` or a single `ISSUE:` with that rule's exact ID and a
provided node slot or `none`. The auditor rejects a different rule ID or
an unknown slot. Providers can implement `AuditCustomRule` to handle these
requests separately. Providers with only `AuditLayout` receive the complete
custom instructions and masked layout together.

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
  uncertainty `ESCALATE`. If the page has no usable surface samples, scoring
  and training use the bundled mean separation (0.08). A measured zero
  stays zero. Teams can calibrate local weights in pure Go:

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

## Code, Recipe & App Hygiene Audit (`gofastr audit code`)

`gofastr audit code` runs the contract errors `gofastr verify` enforces and an
**optional best-practices and recipe-nudge lane**. A blocking error
or an analyzer that did not run exits 1, and a nudge exits 0. Both lanes use the
same shared `framework/contracts` AST engine plus a Tier 1 zero-download Local S1 semantic
evaluator for borderline route/tenant/UI-kit cases (and optional Tier 2 BYO-LLM escalation
on `ESCALATE` items).

The local SQL checks report each affected source line. A file-level model
response for the same rule leaves those call locations intact, so a file
with several matching calls on different lines shows each line once.

### Move any rule cleanly between `audit code` (advisory) and `verify` (error)

```yaml
version: 1

contracts:
  rules:
    GOFASTR2007: error      # promote hand-rolled HTML page check into blocking `gofastr verify`
    GOFASTR1111: error      # promote static missing-test hygiene into blocking `gofastr verify`
    GOFASTR1906: advisory   # demote unguarded sensitive GET into advisory `gofastr audit code`

code_audit:
  protected_route_prefixes: ["/partner", "/internal"]
  require_tests_for: ["handlers/", "screens/"]
  rules:
    - id: team.no_fmt_println
      kind: recipe
      files: ["handlers/**"]
      forbid_pattern: 'fmt\.Println\('
      recipe: batteries
      summary: "Use structured logging instead of fmt.Println"
```

Run `gofastr audit code recipes [topic]` before building a feature to print canonical
GoFastr packages and wiring snippets (`screens-layout`, `auth`, `multi-tenant`,
`entities-crud`, `middleware`, `ui-components`, `testing-hygiene`, `background-jobs`,
`webhooks`, `email`, `uploads-storage`, `realtime-polling`, `raw-sql-hygiene`,
`batteries`).

- **One-shot verify + audit**: run `gofastr verify --audit` to execute both blocking
  contracts and optional recipe/hygiene nudges together. A blocking finding from
  either one exits 1, and a `code_audit:` section that cannot be read exits 2.
  `--json` adds a `code_audit` field, and `passed` covers both.
- **Post-edit agent hook**: scaffolded `.codex/hooks.json` and `.claude/settings.json`
  run `gofastr audit code hook` alongside `gofastr primitives hook` on Go edits,
  emitting compact non-blocking recipe nudges with zero noise on clean files.

**Optional local code model.** `gofastr audit code`, `gofastr verify --audit`,
the post-edit hook and MCP `dev_verify` all look for the same GGUF model.
Install the pinned one with `gofastr audit model install --code`, add
`--file <path.gguf>` to install your own, or set `GOFASTR_CODE_AUDIT_MODEL` to
a model's absolute path. The environment setting takes precedence over the
cache. Set it to `off` to keep the built-in Local S1 checks without loading a
model. For one run, `gofastr audit code --model <path>`
overrides the environment. Its `--model off` and `--no-s1` flags disable both stages.

Weights load only when there are candidates. The audit checks model decisions
against the source and recipe catalog. Local S1 handles unresolved cases and
model errors. The hook gives inference a shared five-second deadline across
edited modules. MCP reuses the model across calls, so restart `gofastr dev mcp`
after installing or replacing it. Verification, hooks and `dev_verify` stay
local even when an external LLM is configured for `gofastr audit code`.

If a contract analyzer fails, or is refused because it runs a command nobody
allowed, the report lists it with the reason, under `errors` in the JSON, and
the command exits 1: the findings of that analyzer are unknown.

To see what ran, inspect `traces` in `gofastr audit code --json` or
`code_audit.traces` in `gofastr verify --audit --json`. The `neural_gguf`
decision shows whether the model verified a result, skipped a clean project
or fell back. The `calibrated_s1` stage records the built-in checks.

## MCP integration (`gofastr dev mcp`)

Coding agents connected to `gofastr dev mcp` can call:

- **`dev_recipes`**: read-only pre-build recipe lookup returning canonical GoFastr
  packages, snippets, and pitfalls before writing code.
- **`dev_verify`** returns blocking contract errors and advisory recipe and hygiene
  findings, with optional local GGUF inference and Local S1 fallback.
- **`browser_taste_profile`**: read-only pre-build guidance returning the
  project's active Taste Profile (density, preferred recipes, patterns to avoid,
  and metric bands) before writing UI code.
- **`browser_audit_ui`**: run the local structural + advisory taste audit
  (Tier 0/0.5 geometry & taste probes plus Tier 1 local S1) with optional
  `path`, `as`, `a11y`, and `taste_profile` parameters, automatically applying
  `ui_audit:` rules and Taste Profile settings from `gofastr.settings.yml`. The
  tool takes no LLM parameters: a `prompt:` rule and Tier 2 escalation run on
  the LLM that `GOFASTR_AUDIT_LLM_URL` and `GOFASTR_AUDIT_LLM_MODEL` name in
  the dev server's environment, and without them a `prompt:` rule does not
  run, which fails the audit when the rule is blocking.

## Common mistakes

- **Skipping `--dir` when running against a local dev server**: passing only `--url`
  disables GoFastr MCP introspection (`app_pages`, `app_entities`, `dev_session`),
  falling back to `/sitemap.xml` and `/` instead of auditing authenticated routes.
  Pass `--dir .` (or both `--dir . --url ...`) when auditing a GoFastr app.
- **Treating advisory `audit code` or taste findings as hard CI blockers**:
  optional best-practice recipes (`GOFASTR2007`–`2013`) and taste scores default to
  advisory (exit `0`). Promote individual rules to blocking errors explicitly via
  `contracts.rules` or `code_audit.promote` in `gofastr.settings.yml` rather than
  turning every suggestion into a build break.
- **Hand-rolling HTML/CSS or auth instead of checking recipes first**: run
  `gofastr audit code recipes [topic]` (or MCP `dev_recipes`) before adding a new
  feature so screens, auth, tenant isolation, and middleware stay on GoFastr's
  first-class surfaces.
- **Supplying `--vision-url` without `--vision-head`**: image embeddings require a
  trained linear probe JSON (`--vision-head` or `GOFASTR_AUDIT_VISION_HEAD`) to
  produce calibrated visual taste scores; omitting it exits with status `2` instead
  of silently ignoring the flag.


