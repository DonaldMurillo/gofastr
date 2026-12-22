# Friction log

GoFastr v0.102.0, installed with `go install …@latest` (78 s). Times are minutes since the clock started.

| # | At | Trying to | What happened and what I tried | What worked | Doc or command that helped, or was missing |
|---|---|---|---|---|---|
| 1 | 2 | Learn the framework before coding | 133 doc topics; `gofastr docs <topic>` prints 30 to 60 KB for auth and live-data, with no way to print one section | Read in slices with `head -c` | Helped: `backend-capability-map`. Missing: `gofastr docs <topic> <section>` |
| 2 | 4 | Look up struct fields | Docs show examples, not full field lists (`EntityForm`, `FieldDisplay`, `StatesConfig`) | `go doc` on the pinned module, as `ui-getting-started` suggests | `go doc` |
| 3 | 4 | Follow `AGENTS.md` for package detail | It says to `cat` each package's `agents.md` out of the Go module cache, which this run is not allowed to read | Skipped them | The same text through `gofastr docs` would help |
| 4 | 6 | Run a browser test | Every page answered 503 for a few seconds: `gofastr dev` also watches `.js`, so saving a test script restarted the app | Wait for `/healthz` after each save | `AGENTS.md` explains the 503; a watch exclude was not found |
| 5 | 9 | Give each user a company at sign-up | `/auth/register` ignores extra fields, and `multi-tenant` stops at `verifiedTenantForUser(ctx)`: no membership table, no "create company" flow | Hand-rolled `companies`, `memberships`, an onboarding screen and a middleware that loads the membership | Helped: `multi-tenant`, `hooks-and-transactions` (`InTx`). Missing: a sign-up-creates-a-tenant recipe |
| 6 | 11 | `POST /api/jobs/{id}/transitions/start` | 415 with no body | Send `{}` as JSON | `states` does not say the route needs a JSON body |
| 7 | 13 | List the team in a table | Guessed `ui.ColumnOf{Column, Cell}`; the fields are unexported. Then a panic: `ResponsiveRows needs one Column with Phone: PhoneTitle` | `ui.TextColumn` with phone slots | Helped: `gofastr new component datatable --dry-run`, and the panic text itself |
| 8 | 13 | Show related lists on a record page | Called `Related(names…)` and then `RelatedAt(name, base)`; each list was added twice and the log said the list key was taken. The page still rendered | Call only `RelatedAt` | Missing: `entityui` does not say `RelatedAt` adds the list |
| 9 | 14 | Let a technician change only some fields of their own job, with a 403 | A `BeforeUpdate` hook refusal is always 400, even when it returns `handler.Errorf(403, …)` or wraps `crud.ErrForbidden` | Accepted 400 for this field rule. Role and row rules answer 403 and 404 | `hooks-and-transactions` states the 400. No per-field write permission was found |
| 10 | 15 | Same hook, from the UI form | Save answered 400 "not _csrf": a form post passes `_csrf` into the hook's data map | Allow `_csrf` in the hook | Not documented |
| 11 | 17 | Queue an email exactly when a job completes | `queue` and `hooks-and-transactions` say to use "an outbox" but show no example; `events` names `WithOutbox` only | `go doc framework/outbox`: append in the hook's transaction, consume into `battery/queue` | `go doc`. Missing: one worked outbox-to-queue example |
| 12 | 18 | Mark an email as sent | `UpdateOne` failed with only "validation failed": a `Timestamp` field refuses a Go `time.Time`. The mail had gone out, so the retry would have sent it twice | Pass an RFC 3339 string, and end the job when only the bookkeeping fails | The error names no field unless you unwrap `*crud.ValidationError` |
