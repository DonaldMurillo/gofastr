# Testing toolkit (`framework/testkit`)

GoFastr ships a suite of testing helpers covering in-memory HTTP dispatch, render-panic detection, retired-markup detection, no-JS verification, CSS weight budgets, isolated Postgres databases, and isolated style registries.

## In-memory request harness (`framework.TestHarness`)

Drive your app's full router, middleware, and hooks with zero open sockets, chaining `.AsUser(...)` and `.AsTenant(...)`:

```go
ta := framework.TestHarness(t, app).
	AsUser(struct{ ID string }{ID: "u1"}).
	AsTenant("acme")
ta.Post("/invoices", body).AssertStatus(t, http.StatusCreated)
```

Every API route and screen a harness request reaches, a refused request included, is written to `.gofastr/semantic-coverage.json`, which `gofastr verify` reads for its route checks (`GOFASTR1101`); see [Semantic coverage](contracts.md#semantic-coverage).

Callers that need lifecycle batteries (`OnStart` / `OnStop`, such as `battery/sitesearch` building its index in `OnStart`) or finalized framework routes (`/.well-known/*`, `/healthz`, `/readyz`, `/openapi.json`, `/mcp`, `/a2a`, `/api/llm.md`) must use `framework.TestHandler(t, app)` instead of `app.Router()` directly. It runs `InitPlugins()`, finalizes framework routes, starts `Batteries.StartAll(t.Context())`, registers `t.Cleanup` to call `Batteries.StopAll`, wires `RecordSemanticCoverage`, and returns the test-wrapped `http.Handler`:

```go
srv := httptest.NewServer(framework.TestHandler(t, app))
defer srv.Close()
```

To read the wrapped `http.Handler` off an existing `*TestApp`, call `ta.Handler()`. It only returns the handler already built by `TestHarness` and performs no additional initialization, battery startup, or route finalization.

Built-in test guards active automatically in Go test binaries:
- **Render panics fail tests loudly:** any component or layout panic fails `t` (and plain UI host requests return `500` in test binaries) even if a production error boundary would fall back gracefully. For tests deliberately asserting production recovery, wrap the handler with `testkit.AllowRenderPanics(t, handler)`.
- **Retired markup scanner:** flags any rendered HTML/JSON response containing deprecated classes or `data-cui-*` attributes from the upgrade registry (never runs in production).

## Browser-free and headless-Chrome quality gates

- **Accessibility (`framework/testkit/axetest`):** headless Chromium + vendored axe-core across light and dark schemes (`axetest.ScanSchemes`); see [Accessibility](accessibility.md).
- **Works without JavaScript (`framework/testkit/nojstest`):** loads pages in Chrome with script disabled to catch empty `<main>`, dead `#`/`javascript:` links, forms with no enabled submit button, and 4xx/5xx responses:
  ```go
  tab, done := nojstest.NewTab(t, browser)
  defer done()
  problems, err := nojstest.Check(tab, baseURL+"/pricing")
  ```
- **CSS weight budget (`framework/testkit/cssweight`):** measures total and gzipped `<style>` + linked stylesheet bytes per page over plain HTTP (no browser required) so CSS bloat fails CI:
  ```go
  w, err := cssweight.Measure(srv.Client(), srv.URL+"/")
  if err != nil {
  	t.Fatal(err)
  }
  if got := w.Gzip(); got > 12<<10 {
  	t.Errorf("home page ships %d gzipped CSS bytes, cap 12 KiB", got)
  }
  ```
  `Weight.Bytes()` is the raw total and `Weight.Gzip()` the total with each sheet gzipped on its own; `Weight.Sheets` lists them. `Measure` errors on a non-200 answer or a redirect.
- **Temporal property testing (`framework/testkit/temporal` & `framework/testkit/temporal/browser`):** pure-Go linear temporal logic (`Always`, `Eventually`, `Next`, `Until`, `Within`, `Observe`), weighted action generator trees, deterministic JSON `Replay` / `ReplayWithClock`, and delta-debugging `Shrink` over any `Driver[S, A]`. The core `temporal` package is pure stdlib (for backend state machines, protocols, or TUIs); the opt-in `temporal/browser` subpackage drives headless Chrome through `chromedptest` with hit-tested DOM actions, form filling and submission (`browser.SubmitForms`, `browser.DefaultActionsWithForms`), media-query viewport fuzzing, and GoFastr's default property pack (`browser.GoFastrDefaults()`, `browser.BoundedLiveDOMNodes`, `browser.NoHardNavigation`, `browser.NoHardNavigationPrefix`). See [Temporal property testing](temporal-testing.md) for the full guide:
  ```go
  drv := browser.NewTestDriver(t, browser.Config{Origin: baseURL + "/"})
  props := append(browser.GoFastrDefaults(), browser.NoHardNavigationPrefix("/app"))
  temporal.Check(t, t.Context(), temporal.Config[browser.State, browser.Action]{
  	Driver:          drv,
  	Properties:      props,
  	Actions:         browser.DefaultActionsWithForms(),
  	Seed:            17,
  	MaxSteps:        60,
  	ExitOnViolation: true,
  })
  ```

## Isolated Postgres databases (`testkit.NewIsolatedDB`)

Carve a fresh per-test Postgres database from an admin DSN (`postgres://...`), run your migration callback, and drop the database automatically on `t.Cleanup`:

```go
import (
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/testkit"
)

func TestMyFeature(t *testing.T) {
	adminDSN := os.Getenv("GOFASTR_TEST_POSTGRES_DSN")
	if adminDSN == "" {
		t.Skip("GOFASTR_TEST_POSTGRES_DSN unset")
	}
	db := testkit.NewIsolatedDB(t, adminDSN, migrateFn)
	// Use db with framework.NewApp(framework.WithDB(db)) + framework/factory
}
```

Helpers: `NewIsolatedDB`, `NewIsolatedDBWithName`, `ValidateAdminDSN`, and white-box `RewriteDBNameForTest`:

<!-- gofastr:compile
stmt: _ = out
stmt: _ = err
import "github.com/DonaldMurillo/gofastr/framework/testkit"
-->
```go
out, err := testkit.RewriteDBNameForTest("postgres://u:p@host/db", "new_db")
```

## Isolating the global style registry (`registry.IsolateForTest`)

Because `core-ui/registry` is process-global, call `registry.IsolateForTest(t)` in sequential (non-`t.Parallel()`) unit tests that assert exact registered stylesheets so imports like `framework/ui` don't pollute assertions.

## Common mistakes

- **Passing a libpq key-value string (`host=localhost ...`) to `NewIsolatedDB`:** must be a `postgres://` or `postgresql://` URL.
- **Blank-importing a second driver for `NewIsolatedDB`:** `testkit` already registers `lib/pq` as `postgres`.
- **Calling `t.Parallel()` alongside `registry.IsolateForTest(t)`:** silently swaps the global registry out from under sibling parallel tests.
- **Opening extra `*sql.DB` pools to the carved DB without closing them before cleanup:** races with `DROP DATABASE`.

## Verification from an app directory

`gofastr verify` enables semantic coverage in Go tests, including tests
serving `app.Router()` through `httptest`. Each full run collects fresh
evidence and publishes it after the tests pass. When several apps
share a module, `axetest.WithCoverageDir(dir)` sends a browser scan's
coverage to the selected app. Verification sets this automatically.
Multi-page sweeps can instead pass `axetest.WithCoverageBatch(axetest.NewCoverageBatch(dir))`
and call `Flush()` once at the end (using the batch's `dir` instead of
`WithCoverageDir`, writing once via `axecov.RecordBatch`, and returning any
manifest write error); harnesses reusing tabs can register
`axetest.PreloadScript()` on new documents (see [Accessibility](accessibility.md)).

In a Go workspace, ordinary tests and dev servers keep sharing the
workspace manifest. Full verification writes an app-specific snapshot
to `.gofastr/verified-semantic-coverage.json` under the app directory.
Checks prefer that snapshot once it exists, including when it contains
no hits. Rerun `gofastr verify` to refresh it. An explicit coverage
directory override still takes precedence.

The barebones starter uses `r.SetServeHook(semcov.RecordRoute)` with the
core router and calls `semcov.Flush()` after its requests. Framework apps
record the evaluated permissions and roles automatically.

Full verification replaces previous axe coverage even when no pages
were scanned. Version 2 identifies pages by escaped path, so scanning
`/a/b` cannot satisfy a deferral for `/a%2Fb`. Rerun verification to refresh
older manifests.
