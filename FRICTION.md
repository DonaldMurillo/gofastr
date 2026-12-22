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
