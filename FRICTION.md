# Friction log

Elapsed times are minutes since `go install` started. Framework: v0.102.0 (CLI and module).

## Time per level

| Level | Finished at | What was proved |
|---|---|---|
| 1 | 7 min | `e2e/level1.mjs`: logged-out redirects and 401s, create/read/update/delete through a real browser |
| 2 | 10 min | `TestCompaniesAreIsolated`: list, search, export, read, write, delete, batch, transitions, foreign keys and MCP across two companies over HTTPS |
| 3 | 14 min | `TestRoles`, `TestTeamChanges` over HTTPS; `e2e/level3.mjs` invites a technician and works as them in a browser |
| 4 | 16 min | `e2e/level4.mjs`: a move in one browser shows on another open board in about 100 ms with no reload; a technician sees only their own cards, another company none |
| 5 | 17 min | `TestCompletionEmail`: a local SMTP catcher refuses the first two tries, the queue retries, one message arrives; a refused completion stores no email |
| 6 | 18 min | `TestFilesArePrivate` and `e2e/level6.mjs`: upload and download as members, 404 for another company and for another technician, a stolen storage key is refused |
| 7 | 19 min | `TestAuditLog`: create, edits, moves and deletes of jobs are recorded with actor and company; dispatcher and technician get 403; another company sees none of it |
| 8 | 20 min | `TestSearch`: finds by customer name and by note text; other technicians and other companies find nothing |
| 9 | 22 min | **Blocked by the environment**: no server and no domain. Local part done, see below |
| 10 | 25 min | `TestAgentAccess` over HTTPS and `e2e/level10.mjs` with the official MCP SDK client: a technician's agent cannot see or change another technician's job |

## Stuck points and surprises

### 6 min, level 1: an optional field with a `Pattern` rejects the empty form value
- Trying: create a customer with no email. `email` is optional and has a `Pattern`.
- Happened: the generated form posts `email=""`, and the API answered 400 `must match pattern`. The user also sees the raw regular expression as the error text.
- Worked: allow the empty string in the pattern (`^$|...`).
- Docs: `entity-declarations` lists `Pattern` without saying it applies to an empty optional value.

### 6 min, level 1: `Related(...)` plus `RelatedAt(...)` draws the list twice
- Trying: link related lists to my own screen paths.
- Happened: the page showed one list and an error slot; the server log said `list key "sites" is already taken by another list on this page`.
- Worked: call only `RelatedAt`. The log line was clear, `gofastr docs entityui` does not mention `RelatedAt`, and `go doc` does not say it replaces `Related`.

### 7 min, level 1: the first commit was refused
- Trying: commit after deleting the empty `migrations/` folder (this app uses boot auto-migrate).
- Happened: the scaffolded pre-commit hook failed with `primitives/app/primitive.yml:12: code "migrations/" matches no file`.
- Worked: replace that entry with my new `e2e/` folder. The message named the exact line.

### 9 min, level 2: no friction worth a stuck point
- `Scope.MultiTenant` plus `tenant.ResolveMiddleware` covered REST, CSV export, screens, foreign keys and MCP with one flag per entity. My test passed on its first full run.
- The company sign-up, the membership table and the lookup from user to company are mine: the framework ships no organization or membership battery.

### 11 min, level 3: `CreateOne` refuses a Go `time.Time` for a Timestamp field
- Trying: create an invite with `"expiresAt": time.Now().Add(...)` from server code.
- Happened: `validation failed`, with no field in the error text. I had to unwrap `crud.ValidationError` to see `expires_at: must be a valid RFC 3339 timestamp`.
- Worked: pass `.Format(time.RFC3339)`.
- Docs: `hooks-and-transactions` shows `errors.As` and `Fields()`; nothing says in-process writes take wire values, not Go values.

### 12 min, level 3: a hook cannot answer 403
- Trying: a technician may PATCH a job's description but gets 403 for changing its technician.
- Tried: returning `handler.Fail(403, ...)`, then an error wrapping `crud.ErrForbidden`. Both came back as 400. `ErrForbidden` does mean 403 in live mutations, so I expected it here.
- Worked: a 40-line middleware (`forbidden.go`) that turns a refusal the hook marked into a 403.
- Docs: `hooks-and-transactions` does say every `Before*` refusal is 400. I found no per-field write permission.

### 13 min, level 3: `BeforeUpdate` receives form keys that are not fields
- Trying: let the hook refuse every key except `description`.
- Happened: saving from the generated form failed with my own 403, because the hook's map also holds `_csrf`. JSON writes pass unknown keys the same way.
- Worked: list the fields to refuse instead of the ones to allow. An allow list would have been the safer shape.
- Docs: not mentioned; found by printing the map.

### 16 min, level 4: `gofastr verify` read my handlers better than I wrote them, with one false alarm
- Useful: it stops at `go vet` analyzers that flagged request text reaching SQL unchecked, uncapped form bodies and a response wrapper missing `ReadFrom`. All were right; `forms.go` is the fix.
- False alarm: `GOFASTR1902` calls a route unguarded when the guard wraps the handler (`router.Post(path, RequirePermission(p)(h))`), the form `gofastr docs access-control` shows in its quickstart, and also when the guarded group is passed to a helper function.
- Worked: create the group and register its routes in the same function.
- Wrong pointer: the `GOFASTR1003` fix text says `testkit.NewApp`; `go doc` finds no such symbol.

### 15 min, level 4: the live board needed no workaround
- `framework/live` with a channel, `From("jobs")` and a region did the whole job. My only error was guessing `filter.OpNeq` (it is `OpNe`).

### 17 min, level 5: outbox plus queue worked, one key was a guess
- Trying: read the created row in a `WithOutboxConsumer` handler.
- `gofastr docs events` names the constants for the entity, owner and tenant keys but not the key that holds the record. I guessed `"record"` and it was right.
- `DBQueue` has no way to enqueue inside a caller's transaction. The docs say so and point at the outbox, which is what I used.

### 19 min, level 7: the admin audit page shows user ids, not people
- `UI.WithActorName` puts emails on a job's Activity tab, but `/admin/audit` still prints the raw actor id although it gets the same `UI`. I found no option for it in `gofastr docs admin` or `go doc`, so the admin page keeps ids and the Activity tab is the readable view.
- A job with notes, files or emails cannot be deleted (409, foreign keys). That suits an audit trail, so I kept it.

### 22 min, level 9: blocked, and what was checked instead
- Done: `gofastr build`, a static `CGO_ENABLED=0` binary, `.env.example`, a production start in an empty folder, and `e2e/level9.mjs`: after stopping one process and starting another on the same data folder, the session, the data, an uploaded file and an unsent email all survive.
- Done: with `GOFASTR_TLS_DOMAINS` set (what `gofastr deploy --domain` sets) the app listens in TLS mode, answers plain HTTP with 400 and refuses a host that is not listed.
- Not done: `gofastr deploy` itself (the sandbox has no `ssh`), a Let's Encrypt certificate, a public address, and a redeploy on a server. Nobody has proved these for this app.
- Cosmetic: in TLS mode the scaffold's own `OnReady` line still prints `Server running at http://...`.

### 23 min, level 10: MCP and HTTP spell the same field differently
- Trying: call `job_notes_create` with `jobId`, the key the HTTP API takes and every MCP answer returns.
- Happened: `missing required argument(s) job_id`. `jobs_update` accepts both spellings and answers in camelCase.
- Worked: use snake_case in tool arguments. The tool's schema says so; the mismatch is only visible when you compare it with the answers.

### 23 min, level 10: my own MCP checks from level 2 were empty
- My test helper sent `"arguments": null`. The server refuses that before any permission runs, so "company B's list leaks nothing" passed without testing anything.
- Worked: send `{}`, add a positive control to each check, and assert the refusal is a 403, a 404 or a hidden tool. Everything still passed. Documented in `gofastr docs mcp`; the mistake was mine.

### Small ones
- `gofastr init` writes `screens_auth.go` in a form `gofmt` changes.
- `AGENTS.md` says to `cat .../agents.md` out of the module cache. This run was not allowed to read the module cache, so I used `gofastr docs` and `go doc` instead.
- Cancelled page loads log `WARN session: user-store lookup failed ... context canceled`, which looks like a fault and is not one.

## Final check

All ten levels were checked again on the last commit: `go test ./...`, `e2e/run.sh` and `gofastr verify`. Levels 1 to 8 and 10 pass; level 9 stays blocked.

I never opened the framework's source. `gofastr docs`, `go doc` (which `gofastr docs ui-getting-started` recommends) and the error messages were enough.

## Hand-rolled replacements

- Companies, memberships and "which company is this user in" (`company.go`, `identity.go`). `gofastr docs multi-tenant` starts from `verifiedTenantForUser(ctx)` and leaves that part to the app.
- Invites, joining and the team page (`team.go`, `screens_team.go`). `battery/admin` has role assignment, but for global roles, not a role per company.
- 403 from a hook (`forbidden.go`), see above.
- Combined search (`search.go`). `battery/search` indexes one tenant value per document, but a technician's rows change with each assignment. `App.Reader` with `SearchFields` applies every rule at query time, so I merged four Reader queries instead. It is a substring search with no ranking.
- The token page (`agents.go`). `auth.TokensPlugin` has the JSON API; I found no screen for it, and wanted fixed scopes.
- The mail catcher in `mail_test.go` and `e2e/level9.mjs`. The framework has a log sender but no local SMTP catcher.

## `//gofastr:allow` suppressions

(none)
