# Friction log

Elapsed times are minutes since `go install` started. Framework: v0.102.0 (CLI and module).

## Time per level

| Level | Finished at | What was proved |
|---|---|---|
| 1 | 7 min | `e2e/level1.mjs`: logged-out redirects and 401s, create/read/update/delete through a real browser |
| 2 | 10 min | `TestCompaniesAreIsolated`: list, search, export, read, write, delete, batch, transitions, foreign keys and MCP across two companies over HTTPS |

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

### Small ones
- `gofastr init` writes `screens_auth.go` in a form `gofmt` changes.
- `AGENTS.md` says to `cat .../agents.md` out of the module cache. This run was not allowed to read the module cache, so I used `gofastr docs` and `go doc` instead.
- Cancelled page loads log `WARN session: user-store lookup failed ... context canceled`, which looks like a fault and is not one.

## Hand-rolled replacements

- Companies, memberships and "which company is this user in" (`company.go`, `identity.go`). `gofastr docs multi-tenant` starts from `verifiedTenantForUser(ctx)` and leaves that part to the app.

## `//gofastr:allow` suppressions

(none)
