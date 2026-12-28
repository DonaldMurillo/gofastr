# GoFastr examples

Four reference apps, `meridian`, `site`, `teamwork` and `localfirst`, plus a
desktop example and one probe. Each is kept deliberately: if a framework change
breaks one of the reference apps, the change is wrong.

| Example | What it is |
|---|---|
| [`meridian`](meridian) | The flagship SaaS app: a billing and revenue console with a marketing site, sign-in, owner-scoped CRUD, roles, an admin back office, scoped API tokens, and a generated customer CLI under `meridian/cmd/meridian` (`go install ./examples/meridian/cmd/meridian`; docs at `gofastr docs app-cli`). It was seeded from [`meridian/gofastr.yml`](meridian/gofastr.yml) and has been hand-evolved since. It is also the design-system screenshot reference (AGENTS.md hard rule 9). |
| [`site`](site) | The framework's docs site and component gallery: every UI component on its own page, the reference docs, and the gofastr-plugins registry rendered from a vendored `plugins.json` (`scripts/vendor-plugins-json.sh` refreshes it). It also hosts in-site demo apps, such as the support workspace, the catalog and the live dashboard under `/examples`. It is what gofastr.dev serves. |
| [`teamwork`](teamwork) | Data that belongs to a team: headless entities read only through `App.Reader` under per-team read gates, version-checked transactional commands, and an issue list, board and drawer kept current by `framework/live` across browsers. No generated CRUD, no app JavaScript. |
| [`localfirst`](localfirst) | Lists and tasks that go on working without a connection: one `main` built twice, as an ordinary server and with `gofastr build --target=browser`, with `battery/localfirst` (experimental) syncing each person's rows. `app_test.go` runs it in Chromium with the server cut off. |
| [`ai-desktop`](ai-desktop) | Not a reference app: a ticket desk in a desktop window (`battery/desktop`) that summarizes a ticket through `battery/ai`, both experimental. With no flags the connection and its output are simulated. Its [README](ai-desktop/README.md) has the flags. |
| [`extension-lab`](extension-lab) | Not a reference app: a probe for issue #1029 (OpenAI MCP Extensions). A bare `core/mcp` server on `127.0.0.1:8089/mcp` with one MCP Apps widget, used to record by hand how ChatGPT and other chat hosts handle global and thread entrypoints. It does not run under `gofastr dev` and ignores `$PORT`. Its [README](extension-lab/README.md) has the test matrix. |

Run one under the dev server for rebuild-on-save, livereload, and the dev
MCP tools your coding agent reads:

```bash
cd examples/meridian && gofastr dev      # or: go run ./examples/meridian
cd examples/site && gofastr dev
```

`$PORT` (injected by `gofastr dev` and by PaaS runtimes) wins over each
app's default port. `TestE2E_DevLoop_Examples` in `cmd/gofastr/internal/devcmd` boots `meridian`
and `site` under `gofastr dev`, and `TestExamplesAreHMRReady` here checks that
both carry the livereload client.

## Check an example

From the repository root, give `gofastr verify` the directory containing the app's Go code.

```sh
gofastr verify examples/site
```

Inside any of the six directories above, run `gofastr verify`.
Site and Meridian have public pages. Teamwork and Localfirst keep
their sign-in pages out of search. The desktop and extension examples
have no public website.

| Check | What to look for |
|---|---|
| Vet and tests | Compile errors, failed tests and missing coverage of routes, permissions and entity operations |
| Accessibility | Static checks and axe in light and dark mode on rendered public pages |
| SEO | A title, a description and a canonical URL for each indexable page |
| Technical SEO | Public HTTP responses, sitemap coverage and robots directives |
| Core Web Vitals | Lab LCP up to 2.5 s, CLS up to 0.1 and a keyboard INP sample up to 200 ms. Missing samples fail too |

A full run executes the app's tests. For web screens it uses Chrome and
reuses a matching local dev server or runs a temporary copy. Large sites
can take time because Chrome visits every discovered page. A decision that needs to wait goes in `gofastr.settings.yml` under
[`contracts.defer`](../framework/docs/content/contracts.md#deferring-work-until-production).
Unresolved entries block production builds.

## Where the other apps went

Apps that exist to be driven by the framework's own tests (the app
generator's specs, the process-module gate, the layout and desktop
suites, the eval targets) live in [`internal/testapps`](../internal/testapps).
They are fixtures, not starting points.
