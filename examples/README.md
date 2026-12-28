# GoFastr examples

## Check an example

From the repository root, give `gofastr verify` the directory containing the app's Go code.

```sh
gofastr verify examples/site
```

Use the same command for any row below. For ShopFront the directory is
`examples/ecommerce/app`. Inside the app directory, just run `gofastr verify`.

| Check | What to look for |
|---|---|
| Vet and tests | Compile errors, failed tests and missing coverage of routes, permissions and entity operations |
| Accessibility | Static checks and axe in light and dark mode on rendered public pages |
| SEO | A title, a description and a canonical URL for each indexable page |
| Technical SEO | Public HTTP responses, sitemap coverage and robots directives |
| Core Web Vitals | Lab LCP up to 2.5 s, CLS up to 0.1 and a keyboard INP sample up to 200 ms. Missing samples fail too |

A full run executes the app's tests. For web screens it uses Chrome and
reuses a matching local dev server or runs a temporary copy. Large sites
can take time because Chrome visits every discovered page. API and stdio
examples have no browser stage. Layout lab deliberately serves broken
pages to demonstrate error recovery, so expect findings there.

If the launch domain for one page is still undecided, add the specific
finding to the app's `gofastr.settings.yml`. For example, this keeps
a missing canonical on `/pricing` visible locally. Production builds
block until a new check proves the issue is fixed.

```yaml
contracts:
  defer:
    - rule: seo/missing-canonical
      route: /pricing
      reason: Waiting for the launch domain
```

Replace example domains with your own public origin before deployment.
See [verification](../framework/docs/content/contracts.md) and the
[public page checks](../framework/docs/content/seo.md#browser-audit).

## Go examples (runnable)

Self-contained Go programs. Run one under the dev server for
rebuild-on-save, livereload, and the dev MCP tools your coding agent
reads:

```bash
cd examples/<name> && gofastr dev        # or: go run ./examples/<name>
```

Every server example binds through `isolation.ListenAddr`, so `$PORT`
(injected by `gofastr dev` and by PaaS runtimes) wins over the example's
default port. `TestE2E_DevLoop_Examples` in `cmd/gofastr` boots each one
under `gofastr dev` and checks it answers on the address the banner
prints. The process module is the exception: it is a stdio child, not a
server, so `go run` it.

| Example | What it shows |
|---|---|
| `blog` | Entities in Go + custom endpoints + full-text search; the canonical starter. |
| `meridian` | The flagship SaaS app (generated, then owned): auth + owner-scoped CRUD, scoped API tokens, and a generated customer CLI under `meridian/cmd/meridian`. Install it with `go install ./examples/meridian/cmd/meridian`; docs at `gofastr docs app-cli`. |
| `api-tour` | The v2 REST API: includes, cursor pagination, batch, SSE. |
| `backoffice` | The entity admin (`battery/admin`) behind a demo login. |
| `spa` | Client-side navigation over server-rendered islands. |
| `static-site` | Static page serving with the file server. |
| `desktop-notes` | The same app as a desktop window (`battery/desktop`, experimental, macOS today) or over HTTP with `--serve`: owner-scoped notes, native menu, clipboard and file dialogs through the typed bridge, a plugin capability. |
| `desktop-focus` | The whole desktop surface in one app (`battery/desktop`, experimental, macOS today): hidden-title window, floating timer widget, settings window, tray countdown, notifications, deep links, cross-window messages, a `focus` plugin capability; also over HTTP with `--serve`. |
| `gofastr-runs` | A per-user OS service (`battery/service`, experimental) that tracks every gofastr app running on the machine from the local run registry: a polled web list, a page per run, and MCP tools (`runs_list`, `run_get`) that agents reach through `gofastr-runs service mcp`. |
| `semantic-demo` | Semantic search with `battery/semantic`. |
| `embed-demo` | Embeddable surfaces: an app and a customer's site on two origins. |
| `processmodule-demo` | A process-isolated third-party module speaking the `moduleproto` protocol over stdio. The canonical [process-module](../framework/docs/content/process-modules.md) example and the child the go/no-go gate suite drives end to end. |
| `webmcp-remote-assist` | Authenticated WebMCP + WebRTC remote support: support-only tool discovery, one typed command behind the manual button and the AI tools, role-filtered realtime state, peer-to-peer camera with server-side signaling only. |
| `rtc-call` | WebRTC rooms the packaged way: `battery/rtc` signaling (zero hand-rolled relay), anonymous cookie identity through `Authorize`, the `rtc` runtime module with one peer connection per peer, peer-to-peer camera plus chat on a negotiated data channel. |
| `site` | The framework's live component gallery and reference docs site: every UI component rendered one per page, the hosted examples, and the gofastr-plugins registry rendered from a vendored `plugins.json` (`scripts/vendor-plugins-json.sh` refreshes it). Run with `cd examples/site && gofastr dev`. |
| `team-builder` | Records kept in the visitor's browser: a Pokémon team saved to IndexedDB through `framework/localentity` (a `ui.Form` saves, a `ui.Grid` of cards lists, every tab stays in step), no database and no app JavaScript. |
| `hn` | A Hacker News reader in the [HNPWA](https://hnpwa.com/) shape, for comparing first loads with other frameworks: five ranked lists, story pages with full comment threads, user pages. Synthetic seeded data in SQLite through the entity layer, `ui.EntryList` and `ui.CommentThread`, no app CSS beyond its top bar. See [`hn/README.md`](hn/README.md). |
| `acme-site` | Product site and help center with one sitemap entry per article. |
| `tracker` | Project and issue routes, reports and nested layouts. |
| `layoutlab` | Tree-layout outlets prototype a shell layout with outlets, a route area, and per-screen/group fills. |

## App spec examples (declarative)

These are **`gofastr.yml` app specs**, no Go. They describe a whole app
(entities, screens, nav, seed) declaratively. Generate a runnable project
from one with:

```bash
cd examples/lms
gofastr generate app gofastr.yml
gofastr verify
```

| App spec | Domain |
|---|---|
| `ecommerce` | **The flagship.** A complete storefront: 5 related entities, themed UI, custom endpoints, and seed data, declared once in `gofastr.yml` and emitted as runnable Go. Ships secure-by-default: auth enabled plus owner-scoped `orders` / `order_items`. See [`ecommerce/README.md`](ecommerce/README.md); `flagship_test.go` regenerates and boots it end-to-end. |
| `lms` | Courses, lessons, enrollments. |
| `portfolio` | Projects + case studies. |
| `project-manager` | Projects, tasks, teams. |
| `real-estate` | Listings, agents, inquiries. |

Every app spec here is validated by `TestExampleAppSpecsLoad`
(`cmd/gofastr`), so a broken one fails CI.
