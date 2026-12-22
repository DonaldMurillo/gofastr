# Friction log

GoFastr v0.102.0, installed with `go install …@latest` (78 s). Times are minutes since the clock started, rounded, taken from commit and server log timestamps.

| # | At | Trying to | What happened and what I tried | What worked | Doc or command that helped, or was missing |
|---|---|---|---|---|---|
| 1 | 1 | Learn the framework before coding | 133 doc topics; `gofastr docs <topic>` prints 30 to 60 KB for auth and live-data, with no way to print one section | Read in slices with `head -c` | Helped: `backend-capability-map`. Missing: `gofastr docs <topic> <section>` |
| 2 | 2 | Look up struct fields | Docs show examples, not full field lists (`EntityForm`, `FieldDisplay`, `StatesConfig`) | `go doc` on the pinned module, as `ui-getting-started` suggests | `go doc` |
| 3 | 2 | Follow `AGENTS.md` for package detail | It says to `cat` each package's `agents.md` out of the Go module cache, which this run is not allowed to read | Skipped them | The same text through `gofastr docs` would help |
| 4 | 5 | Run a browser test | Every page answered 503 for a few seconds: `gofastr dev` also watches `.js`, so saving a test script restarted the app | Wait for `/healthz` after each save | `AGENTS.md` explains the 503; a watch exclude was not found |
| 5 | 8 | Give each user a company at sign-up | `/auth/register` ignores extra fields, and `multi-tenant` stops at `verifiedTenantForUser(ctx)`: no membership table, no "create company" flow | Hand-rolled `companies`, `memberships`, an onboarding screen and a middleware that loads the membership | Helped: `multi-tenant`, `hooks-and-transactions` (`InTx`). Missing: a sign-up-creates-a-tenant recipe |
| 6 | 10 | `POST /api/jobs/{id}/transitions/start` | 415 with no body | Send `{}` as JSON | `states` does not say the route needs a JSON body |
| 7 | 11 | List the team in a table | Guessed `ui.ColumnOf{Column, Cell}`; the fields are unexported. Then a panic: `ResponsiveRows needs one Column with Phone: PhoneTitle` | `ui.TextColumn` with phone slots | Helped: `gofastr new component datatable --dry-run`, and the panic text itself |
| 8 | 12 | Show related lists on a record page | Called `Related(names…)` and then `RelatedAt(name, base)`; each list was added twice and the log said the list key was taken. The page still rendered | Call only `RelatedAt` | Missing: `entityui` does not say `RelatedAt` adds the list |
| 9 | 12 | Let a technician change only some fields of their own job, with a 403 | A `BeforeUpdate` hook refusal is always 400, even when it returns `handler.Errorf(403, …)` or wraps `crud.ErrForbidden` | Accepted 400 for this field rule. Role and row rules answer 403 and 404 | `hooks-and-transactions` states the 400. No per-field write permission was found |
| 10 | 12 | Same hook, from the UI form | Save answered 400 "not _csrf": a form post passes `_csrf` into the hook's data map | Allow `_csrf` in the hook | Not documented |
| 11 | 15 | Queue an email exactly when a job completes | `queue` and `hooks-and-transactions` say to use "an outbox" but show no example; `events` names `WithOutbox` only | `go doc framework/outbox`: append in the hook's transaction, consume into `battery/queue` | `go doc`. Missing: one worked outbox-to-queue example |
| 12 | 16 | Mark an email as sent | `UpdateOne` failed with only "validation failed": a `Timestamp` field refuses a Go `time.Time`. The mail had gone out, so the retry would have sent it twice | Pass an RFC 3339 string, and end the job when only the bookkeeping fails | The error names no field unless you unwrap `*crud.ValidationError` |
| 13 | 17 | Serve private uploads | No built-in download route follows the entity's read rules | Hand-rolled a handler: `App.Reader(...).Exists` on the storage key, then `upload.ServeHandler` | `uploads` shows this shape but leaves `callerCanReadFile` to you. `Extensions.FilesURL` is not in the docs, only in `go doc` |
| 14 | 18 | Delete a job with files | A database cascade on `job_files` would leave the stored objects behind | A `BeforeDelete` hook deletes each file through its CRUD handler | `uploads` says deleting a record removes its objects, but not that a cascade skips it |
| 15 | 18 | See who made a change | The audit page prints the raw user id. `admin.Config.Auth` might resolve names, but it also opens the user-roles page, which lists every company's users | Store "name (email)" from `AuditConfig.Actor`. Cost: user erasure by id will not find these rows | Missing: a way to turn an actor id into a name |
| 16 | 20 | Pass `gofastr verify` | Good findings in my own handlers: no form size cap, unstorable text, map-order errors. The storable-text rule reads one function only, so a shared helper did not satisfy it; an inline `RequirePermission` on a route was reported as unguarded | Check each value where it is used; mount the posts on guarded groups | `gofastr verify` |
| 17 | 21 | Let a person create an agent token in the UI | `TokensPlugin` has JSON routes only and no screen | Hand-rolled the Agents page on `auth.IssueToken`, `List` and `Revoke` | Helped: `auth`. Missing: a token screen, and a doc that joins tokens, scopes and `/mcp` |
| 18 | 22 | Read an MCP refusal as the agent | Another technician's job answers `-32603 entity mcp request failed: status 404`, an internal-error code | Nothing to fix in the app; the row stays hidden | `mcp` says a 4xx becomes `-32602` |
| 19 | 27 | Guard `POST /team` with a route group, as `verify` asks | The group's guard also answered `GET /team`, a screen, so a signed-out visitor got a JSON 403 instead of the sign-in page. A Go test caught it | Put form posts under `/actions/…` | Not documented |
| 20 | 26 | Run all browser checks on the production build | Sign-in and sign-up limits refused many made-up users from one address. The limits are right | A fresh instance per level, limits left on | `auth` |
| 21 | 23 | Put the app on the internet with HTTPS | No server, domain or systemd host in this sandbox, so `gofastr deploy` was read but never run | `e2e/level9.sh`: production build, HTTPS with a verified private-CA certificate, and a redeploy that keeps data, files, sessions and tokens | `deploy` is clear and complete |

## Hand-rolled where the framework seemed to offer something

- Companies, memberships and onboarding (row 5): `MultiTenant` scopes rows but ships no tenant sign-up.
- Team page: `battery/admin` has a user-roles page, but it is not scoped to a company.
- Private file download route (row 13).
- Agent token page (row 17).
- Search page: `App.Reader` plus `SearchFields` instead of `battery/search`, because every read scope then holds without an index to keep in step.
- The technician's row rule is SQL in `BeforeList` and `BeforeGet` hooks. `Scope.OwnerField` did not fit: a job belongs to a technician record, not to a user id.

## Suppressions

No `//gofastr:allow` was added. `gofastr verify` ends with five test-coverage warnings: those routes are covered by the browser checks, which it does not count.

## Framework source

None was read. Looked at: `gofastr docs`, `go doc`, the README, the files from `gofastr init`, `gofastr verify` and `gofastr new component --dry-run`. Panic stack traces in the dev log did show framework file names and line numbers.
