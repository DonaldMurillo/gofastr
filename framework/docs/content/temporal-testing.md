# Temporal property testing

`framework/testkit/temporal` is a pure-Go linear temporal logic (LTL) property-testing engine with seeded exploration, weighted action generator trees, deterministic JSON trace replay, and delta-debugging trace shrinking. Instead of scripting fixed click sequences, you declare invariants that must hold across every reachable state or transition and let the runner drive your system under test until it breaks one—then shrink the failing run to a minimal reproducer.

The core `framework/testkit/temporal` package uses only the Go standard library so backend state machines, queues, protocols, and TUIs can adopt it with zero browser dependencies. For web apps, the opt-in `framework/testkit/temporal/browser` subpackage plugs a headless Chrome driver into the same engine through `internal/chromedptest`, adding hit-tested DOM action discovery, form filling and submission, responsive media-query viewport fuzzing, and GoFastr's built-in frontend property pack.

## Quick start: testing a GoFastr web app

Point `browser.NewTestDriver` at a running test server, combine `browser.GoFastrDefaults()` with shell-level SPA rules or custom DB/DOM invariants, and call `temporal.Check`:

```go
import (
	"context"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/testkit/temporal"
	"github.com/DonaldMurillo/gofastr/framework/testkit/temporal/browser"
)

func TestAppTemporalProperties(t *testing.T) {
	drv := browser.NewTestDriver(t, browser.Config{
		Origin:      baseURL + "/app",
		SettleDelay: 35 * time.Millisecond,
		Cookies:     sessionCookies,
		Extractors: map[string]string{
			"rowCount": `document.querySelectorAll('tbody tr').length`,
		},
	})
	props := append(
		browser.GoFastrDefaults(),
		browser.NoHardNavigationPrefix("/app"),
	)
	temporal.Check(t, context.Background(), temporal.Config[browser.State, browser.Action]{
		Driver:          drv,
		Properties:      props,
		Actions:         browser.DefaultActionsWithForms(),
		Seed:            23,
		MaxSteps:        60,
		ExitOnViolation: true,
	})
}
```

When a property fails, `temporal.Check` fails the test with the seed, step index, elapsed time, and violation reason.

## Built-in GoFastr browser properties

`browser.GoFastrDefaults()` bundles the baseline frontend invariants every GoFastr web surface should satisfy:

| Helper | What it enforces |
|---|---|
| `NoUncaughtExceptions()` | Zero uncaught JavaScript exceptions across every step. |
| `NoConsoleErrors()` | Zero `console.error` calls. |
| `NoHTTPErrors()` | Zero same-origin HTTP 4xx/5xx responses. |
| `HasDocumentTitle()` | Every `text/html` document has a non-empty `<title>`. |
| `NoDoubleAssertiveAriaAlert()` | No element combines both `role="alert"` and `aria-live="assertive"` (prevents double screen-reader announcements). |
| `RuntimeHydrated()` | Whenever `/__gofastr/runtime.js` is present, it finishes hydrating (`window.__gofastr`). |
| `NoHorizontalOverflow(2)` | No horizontal overflow past 2px on `text/html` pages across all fuzzed viewports. |
| `BoundedEventListeners(3000)` | JS event listener count stays below the ceiling (catches listener leaks on navigation). |
| `BoundedLiveDOMNodes(10000)` | Live DOM node count (`document.querySelectorAll('*').length`) stays bounded independently of GC timing. |

Add SPA shell navigation checks with:

- `browser.NoHardNavigation("/pricing", "/about", ...)` for an explicit list of routes in one shell.
- `browser.NoHardNavigationPrefix("/app")` for every transition within routes sharing a prefix (such as `/app` or `/admin`).

Both check `performance.timeOrigin` across non-exempt actions (including delayed clicks that finish during a later `WaitOnce`, same-path query-string reloads, and `data-cui-spa` / `data-cui-rpc` form submissions), while exempting explicit `Back`, `Forward`, `Reload`, non-SPA native form submissions, and driver off-origin recovery.

## Autonomous action generators

Action generators return a weighted `temporal.Tree[A]` valid for the current observed state `S`. Empty subtrees and non-positive weights are pruned automatically so the runner never wastes steps on disabled controls.

Built-in browser generators:

- `browser.DefaultActions()` combines `Clicks`, `Inputs` (typing and keys), `Scroll`, `Hovers`, `Viewports`, `Navigation` (Back/Forward/Reload), and `WaitOnce`.
- `browser.DefaultActionsWithForms()` adds `browser.SubmitForms()`, which discovers visible HTML forms with enabled submit buttons, fills text/email/number/date/time/color/range/checkbox/radio/select inputs plus GoFastr `ui.Picker` (`headless.Combobox`) relation pickers (including edge-case payloads to exercise escaping and validation), and submits them.
- `browser.Viewports()` inspects stylesheets—including nested `@layer` and `@supports` grouping rules, `px`/`rem`/`em` lengths, and CSS range syntax such as `(width >= 920px)`—and resizes the viewport around every discovered breakpoint to catch responsive overflow regressions.

You can compose domain-specific action trees with `temporal.Weighted`, `temporal.When`, `temporal.FilterGenerator`, and `temporal.MapTree`:

<!-- gofastr:compile
import (
	"math/rand"
	"github.com/DonaldMurillo/gofastr/framework/testkit/temporal"
)
stmt: _, _ = gen(5).Pick(rand.New(rand.NewSource(1)))
-->
```go
gen := temporal.Weighted(
	temporal.WeightedEntry[int, string]{
		Weight: 3,
		Generator: func(int) temporal.Tree[string] {
			return temporal.Leaf("inc")
		},
	},
	temporal.WeightedEntry[int, string]{
		Weight: 1,
		Generator: temporal.When(
			func(v int) bool { return v > 0 },
			func(int) temporal.Tree[string] { return temporal.Leaf("dec") },
		),
	},
)
```

## Linear temporal logic (LTL) formulas

Formulas evaluate incrementally step-by-step on every state observation and resolve remaining obligations at trace end (`Finish`):

- `Now(label, pred)` — lifts a state predicate `func(S) bool` evaluated on the current state.
- `Always(f)` / `AlwaysPred(label, pred)` — `f` must hold on the current state and every subsequent state.
- `Eventually(f)` — `f` must hold on the current state or some future state before the trace ends.
- `Next(f)` — weak next: `f` must hold on the immediately following state (holds vacuously if the trace ends with no successor).
- `Until(a, b)` — `a` holds on every state until `b` holds, and `b` must eventually hold.
- `Within(f, d)` — attaches a non-negative inclusive duration bound (`<= d`) to `Eventually`, `Always`, or `Until` (including explicit zero bounds `Within(f, 0)`). Panics if passed any other formula kind or a negative duration.
- `Observe(fn)` — captures the current state `prev` to construct a context-dependent subformula (such as comparing `prev` to `Next`'s state, or cross-checking rendered UI against a live SQL query).
- `And`, `Or`, `Implies`, `Not`, `True`, `False` — standard boolean connectives with flattening, deduplication, Boolean contextual absorption, and `Within` deadline subsumption so long `Always` runs stay bounded in memory.

<!-- gofastr:compile
import (
	"time"
	"github.com/DonaldMurillo/gofastr/framework/testkit/temporal"
)
stmt: _ = monotonic
stmt: _ = settlesQuickly
-->
```go
// Value never decreases between consecutive observations.
monotonic := temporal.Always(temporal.Observe(func(prev int) temporal.Formula[int] {
	return temporal.Next(temporal.Now("non-decreasing", func(cur int) bool {
		return cur >= prev
	}))
}))

// Whenever value drops to 0, it recovers to > 0 within 2 seconds.
settlesQuickly := temporal.Always(temporal.Implies(
	temporal.Now("zero", func(v int) bool { return v == 0 }),
	temporal.Within(
		temporal.Eventually(temporal.Now("positive", func(v int) bool { return v > 0 })),
		2*time.Second,
	),
))
```

## Testing backends, queues, and TUIs

Any system that can initialize, apply an action, and return a snapshot implements `temporal.Driver[S, A]`:

```go
type Driver[S, A any] interface {
	Init(ctx context.Context) (S, error)
	Apply(ctx context.Context, action A) (S, error)
	Close() error
}
```

Use it to test state machines, background queues (such as `battery/queue.MemoryQueue`), workflow transitions, or terminal apps without pulling in `chromedp`. You can also pair a browser `Driver` with direct database queries inside `temporal.Observe` to verify end-to-end UI↔DB invariants (row-owner scoping, list counts matching SQLite/Postgres, and XSS escaping) on every step—see `examples/meridian/meridian_browser_e2e_test.go` for a full-stack example.

## Deterministic replay, saved traces, and shrinking

Every `temporal.Run` returns a JSON-serializable `Trace[S, A]`:

- `temporal.SaveTrace(path, res.Trace)` and `temporal.LoadTrace[S, A](path)` persist and reload failing traces atomically.
- `temporal.Replay(ctx, drv, props, actions)` re-executes a recorded action slice deterministically.
- `temporal.ReplayWithClock(ctx, drv, props, actions, nowFn)` replays with a controlled clock so `Within` time bounds evaluate identically to `Run`.
- `temporal.Shrink(ctx, cfg, actions)` reduces a failing action sequence via budget-bounded delta debugging (`ddmin`, bounded by `cfg.MaxAttempts`) to a smaller subsequence that still violates `cfg.TargetProperty`, without guaranteeing the globally shortest subsequence. Supply `cfg.NewClock` when shrinking time-bounded `Within` failures.

```go
shrunk, err := temporal.Shrink(ctx, temporal.ShrinkConfig[browser.State, browser.Action]{
	NewDriver: func() temporal.Driver[browser.State, browser.Action] {
		return browser.NewTestDriver(t, browser.Config{Origin: baseURL + "/"})
	},
	Properties:     props,
	TargetProperty: res.Violations[0].Property,
	MaxAttempts:    40,
}, res.Trace.Actions())
```

## Linking properties into `primitives/`

Temporal property tests plug directly into GoFastr's `primitives/` registry via `property:` entries under an invariant's `enforced_by` list:

```yaml
invariants:
  - id: gofastr-browser-pack-catches-violations
    rule: Built-in GoFastr browser properties detect JS errors, HTTP 4xx/5xx, overflow, and hard SPA reloads.
    enforced_by:
      - test: framework/testkit/temporal/browser.TestBrowserPropertiesDetectViolations
      - property: framework/uihost.TestPropertyUIHostRuntimeTemporal
      - property: examples/meridian.TestPropertyMeridianTemporal
```

`go run ./cmd/primitives check` validates that every referenced `property:` test symbol exists in the repository.

## Common mistakes

- **Passing `Config.TimeLimit` without a context deadline:** `TimeLimit` bounds the exploration loop between observations. To also bound slow or hanging `Driver.Init`/`Driver.Apply` calls, pass a deadline on `ctx`.
- **Reusing one `Driver` across `Shrink` attempts:** `ShrinkConfig.NewDriver` must return a fresh, clean driver per candidate replay so state from an earlier candidate cannot leak into the next.
- **Asserting raw Chrome `DOMNodes` without accounting for GC:** V8/Blink retains detached nodes until GC runs. Use `browser.BoundedLiveDOMNodes` (which reads `document.querySelectorAll('*').length`) for deterministic leak bounds.
- **Forgetting `AllowedOrigins` on multi-origin flows:** `browser.Driver` keeps exploration inside `Origin` and `AllowedOrigins`, recovering back to `Origin` (while preserving captured errors) if an action navigates off-origin.
