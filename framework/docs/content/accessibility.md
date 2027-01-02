# Accessibility

GoFastr enforces accessibility in three layers: accessible semantics built into `framework/ui`, a static lint gate built into `gofastr dev` and `gofastr build`, and a headless-Chrome axe-core runtime audit (`gofastr audit a11y --url`) plus Go test harness (`framework/testkit/axetest`).

## Built-in component guarantees

- **Semantic defaults:** `framework/ui` components handle landmarks, `aria-expanded`, `aria-selected`, native `<dialog>` modals, live regions, and keyboard navigation out of the box.
- **Form validation & focus:** fields show errors only after blur or submit (`:user-invalid` mirrored to `aria-invalid` by `headless-validity`), refused submits announce once through a polite live region (`#cui-form-errors`) and move focus to the first invalid field, and hints sit between label and input.
- **Document language & text scaling:** every page emits `<meta name="text-scale" content="scale">` and defaults `<html lang="en">` (override with `app.WithLang(...)` or `uihost.WithLang(...)`).
- **Typed HTML requirements:** `core-ui/html` surfaces required accessibility fields directly on config structs (`html.Image` `Alt`, `html.Button` `Label`/`AriaLabel`, `html.ButtonHTML` `Content` plus visible text or `AriaLabel`/`ExtraAttrs["aria-label"]`/`ExtraAttrs["aria-labelledby"]`, `html.Nav` `Label`/`LabelledBy`, `html.FieldSet` `Legend`). `html.ButtonHTML(html.ButtonHTMLConfig)` mirrors `html.LinkHTML` for composite `<button>` elements (such as icon + label, badges, or `<kbd>` shortcuts) with unescaped `render.HTML` `Content`, panicking at render time when `Content` is empty or lacks a visible/ARIA accessible name (hidden subtrees such as `aria-hidden="true"`, `hidden`, `<style>`, `<script>`, and whitespace-only entities do not count as visible text).

## Static lint and build gate (`gofastr audit a11y`)

```bash
gofastr audit a11y
```

Scans non-test, non-generated `.go` files for missing required accessibility fields on `core-ui/html` configs (`Image`, `Button`, `ButtonHTML`, `Link`, `LinkHTML`, `Nav`, `Section`, `Aside`, `Group`, `Label`, `Input`, `Select`, `TextArea`, `FieldSet`, `Heading`, `Form`, `Abbr`, `Time`, `Source`), printing concrete fix hints and exiting `1` on findings.

Both `gofastr dev` and `gofastr build` run this lint automatically and block builds on findings (`--no-a11y` is an emergency escape hatch, not a project setting).

## Runtime audit (`gofastr audit a11y --url`)

```bash
gofastr audit a11y --url http://localhost:8080

# Authenticated pages (submits the /login form first; set GOFASTR_AUDIT_PASSWORD in your environment or pipe on stdin so the password never appears in process arguments):
gofastr audit a11y \
  --url http://localhost:8080 \
  --email admin@example.com --password - \
  --pages /admin,/admin/entities/products
```

Drives headless Chromium with vendored axe-core (zero CDN calls) across **both light and dark color schemes**, discovering routes from `/sitemap.xml` (falling back to `/` when no sitemap exists) or `--pages`. A page that redirects elsewhere or answers a 4xx or 5xx is listed as unreachable and fails the run, so a silent `/login` redirect or an error page never reports a false pass.

It also reports `duplicate-skip-link` when a page has a second link to the main content ahead of it. Every page already starts with one, so remove the one your layout adds.

## Pinning axe in `go test` (`framework/testkit/axetest`)

```go
import "github.com/DonaldMurillo/gofastr/framework/testkit/axetest"

func TestAxeAllPagesClean(t *testing.T) {
	browser := axetest.NewBrowser(t)
	for _, page := range pages {
		tab, done := axetest.NewTab(t, browser)
		if err := chromedp.Do(tab, chromedp.Navigate(base+page), axetest.WaitReady()); err != nil {
			done()
			t.Fatalf("load %s: %v", page, err)
		}
		violations, err := axetest.ScanSchemes(tab, axetest.Schemes, allowlist)
		done()
		if err != nil {
			t.Fatalf("scan %s: %v", page, err)
		}
		if len(violations) > 0 {
			t.Errorf("%s: %s", page, axetest.FormatViolations(violations))
		}
	}
}
```

Outside a test, `axetest.NewBrowserContext(ctx)` starts the same browser. `axetest.NewBrowserContextWith` also takes chromedp allocator options, such as `chromedp.UserDataDir(dir)`, which win over the defaults.

Use `axetest.ScanSchemes` to scan both schemes on one loaded page. Every successful `Scan` records the final resolved path in `.gofastr/axe-coverage.json` (`framework/axecov`), which `uihost.WithStrict()` checks in dev mode so new screens cannot skip axe coverage (see [Strict mode](strict-mode.md)).

For multi-page browser sweeps, avoid rewriting the manifest on every page by creating a batch with `axetest.NewCoverageBatch(dir)` (pass `""` to target `axecov.DefaultDir()`), passing `axetest.WithCoverageBatch(batch)` to each `Scan`/`ScanSchemes` call, and calling `batch.Flush()` once after all scans complete. When `WithCoverageBatch` is set, coverage entries buffer in memory under the batch's `dir` (taking precedence over `WithCoverageDir`) and do not reach `.gofastr/axe-coverage.json` until `Flush()` succeeds via `axecov.RecordBatch`; check the error returned by `Flush()` (it is a no-op when `GOFASTR_AXE_COVERAGE=0` or no entries were recorded). Harnesses that reuse a tab across many pages can also register `axetest.PreloadScript()` via `Page.addScriptToEvaluateOnNewDocument` so `axe-core` loads once per document instead of being injected on every `Scan`.

## Common mistakes

- **Omitting `Alt` instead of setting `Alt: ""` on decorative images:** explicit `""` tells screen readers to skip the image; omitting `Alt` fails the static lint.
- **Using `--no-a11y` as a permanent flag:** fix the underlying primitive instead (for example use `Div` when a container is not a landmark `Section`).
- **Adding your own "Skip to content" link to a layout:** every page already starts with one that jumps to `#main-content`, so keyboard users tab through two. Change its words with `App.WithSkipLabel("…")`, or per route with `App.WithSkipLabelFunc`. Use `ui.SkipLink` only for another target, such as a long article. `gofastr audit a11y --url` reports the extra link.
- **Auditing only one color scheme:** contrast regressions hide in dark mode; always run both schemes.
- **Auditing protected routes without `--email` / `--password`:** redirects to `/login` fail the run as unreachable pages.
- **Patching contrast findings with ad-hoc CSS:** fix the theme token (`--color-text-subtle`, `--color-surface`) so every component inherits the fix.
