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

## Add reads to an existing service

From the repository root, run `go test -v ./examples/adoption`. The
[test](adoption/adoption_test.go) uses an in-memory SQLite database and
sends requests straight to an `http.ServeMux`. The [original service](adoption/service.go)
creates drafts at `POST /notes`. The test puts a verified account ID in
the request context where your authentication middleware would put it.

Choose a step in [adoption.go](adoption/adoption.go) and register its
routes before your server starts.

1. **Count your notes.** `addCount` wraps a typed function with
   `handler.HandlerAdapter`. Your SQL still decides which rows to count.
2. **Read one note.** `addNote` installs only `GET /notes/{id}`.
   `owner.WithExtractor` selects the lookup that reads the account ID
   from the request context. `Scope.OwnerField` limits reads to that
   account. The test checks 401 for a missing session and 404 for
   someone else's note.
3. **Offer a read API.** `addReadAPI` boots an embedded app with
   `WithOwnerExtractor` and mounts the notes collection and its GET
   routes under `/v2`. The host passes the verified ID to
   `handler.SetUser` or clears it when signed out. This keeps an unrelated
   outer identity from granting access to `GET /openapi.json`.
   `Read: entity.Anyone` requires no extra read permission. The owner
   check still applies. Leaving the three write permissions blank in
   that access block keeps writes out of the caller's spec. The test
   shuts down GoFastr, rebuilds the original mux over the same database
   and checks that an earlier note survived and the service still accepts writes.

The last step works independently. Pass `Prepare` a context that lasts
for the life of the service and call `Shutdown` with a fresh deadline
before closing the database. The example declares the existing table
unmanaged and configures no seeds.

**Database changes.** The first two steps leave only the original `notes`
table. The third step uses `WithDB`. Even with `WithoutAutoMigrate`,
`NewApp` runs `CREATE TABLE IF NOT EXISTS` for `gofastr_modules` to
persist module settings. The table remains after shutdown. Include it in
your migration and rollback plan. Dropping a shared module table can lose
disabled-module settings. If your service cannot issue DDL, use the first
two steps. See [application hosts](../framework/docs/content/application-hosts.md)
for the lifecycle and routing rules.

An operation can call the owner extractor several times. For a given
context, always return the same verified identity. For sessions that can
expire during an [event stream](../framework/docs/content/events.md),
install `handler.WithPrincipalCheck` **after** `handler.SetUser`, which
clears earlier checks. Derive the refreshed context from the one the
check receives and update both the host session and the GoFastr user.
Direct SQL writes do not emit framework events.

## Check an example

From the repository root, give `gofastr verify` the directory containing the app's Go code.

```sh
gofastr verify examples/site
```

Inside any app directory in the table above, run `gofastr verify`.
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
runs a fresh copy unless you set `GOFASTR_SEO_URL`. Large sites
can take time because Chrome visits every discovered page. A decision that needs to wait goes in `gofastr.settings.yml` under
[`contracts.defer`](../framework/docs/content/contracts.md#deferring-work-until-production).
Unresolved entries block production builds.

## Where the other apps went

Apps that exist to be driven by the framework's own tests (the app
generator's specs, the process-module gate, the layout and desktop
suites, the eval targets) live in [`internal/testapps`](../internal/testapps).
They are fixtures, not starting points.
