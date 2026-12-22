# Friction log: cold-start run 3

Elapsed times are minutes since the clock started, just before `go install`.
"go doc" means `go doc <package>.<Name>` signatures and comments, which `gofastr docs ui-new-components`
tells users to run. No framework source file was opened.

| When | Trying to | What happened and what I tried | What worked | Doc or command that helped, or was missing |
|---|---|---|---|---|
| 3 min | Learn the generated wiring by running `gofastr generate app` on a scratch spec | `app.admin.roles`, shown in the docs' top-level example, is refused: `unknown key "roles" in app.admin` | Dropped the key | `gofastr docs app-spec` contradicts the CLI |
| 3 min | Find the shape of `Exposure.ReadScope` for "technicians see their own jobs" | Eight topics mention it and `access-control` links to `entity-declarations` for it, which never shows its fields. Guessing `field`/`equals` in a spec was refused | `BeforeList` and `BeforeGet` hooks | Missing: any `ReadScope` example |
| 5 min | Show a customer's sites and jobs on its page | `entityui` docs say a record page has a Related tab, but nothing appeared | `.RelatedAt("sites", "/sites")`; app pages show none unless named | Only go doc says so; `gofastr docs entityui` does not |
| 8 min | Pass `gofastr verify` on a POST route wrapped in `auth.RequireSession` | GOFASTR1902 warns that the route is unguarded although the handler itself is wrapped | Moved the guard to `Router().Group(prefix, mw...)` | `gofastr verify` output names groups; go doc shows the signature |
| 10 min | Answer 403 when a technician tries to reassign a job in a `BeforeUpdate` hook | The hook refuses the write, but the answer is always 400: `handler.Errorf(403, ...)` and an error wrapping `crud.ErrForbidden` both came out as 400 | **Hand-rolled:** middleware that rewrites that refusal to 403 (`roles.go`, `forbiddenWrites`) | `hooks-and-transactions` documents 400 and offers no way to choose the status |
| 10 min | Allow-list the fields a technician may patch in that hook | Saves from the generated record form failed: the hook's patch also holds the form's `_csrf` token | Ignored that key by name | Missing: nothing says the hook map holds non-column keys |
| 15 min | Link uploaded files from the generated list and record pages | `uploads` says EntityUI shows previews, and shows how to mount a download route, but not how the screens learn its path | `entityui.Extensions{FilesURL: "/files/"}` | No `gofastr docs` topic mentions `FilesURL`; go doc does |
| 17 min | Give company admins the framework's audit page (`battery/admin`, `/admin/audit`) | It is tenant-scoped, but showed raw user ids for actors (even with `WithActorName`) and `-` for changes unless the entities are also exposed for full admin editing | **Hand-rolled:** `/audit` (`audit.go`), drawn with `ui.DataTable`, `UI.Changes` and `UI.SnapshotTitle`. Writing the log is still `WithAuditLog` | `gofastr docs admin` does not say the audit page depends on `Entities` |
| 17 min | Delete a completed job | My own bug: the email row's foreign key blocked the delete. A race hid it until a test waited for the row | `SoftDelete` on jobs | `gofastr docs entity-declarations` |
| 18 min | Write UI code without an editor | Field names are not guessable (`SelectOption.Text`, `Column.Header`, `SegmentLink`, `TimeConfig.Datetime`), and the terminal docs list components without their fields | go doc plus compile errors | `ui-new-components` points to go doc |
| 21 min | Prove level 9 | No VPS or domain here. Checked a production build with HTTPS from a local test CA, Secure cookies, and data, session and certificate surviving a restart on a new build | Marked blocked by the environment | `gofastr deploy --help`, `gofastr docs deploy` |
| 23 min | Call the MCP tools from a test | `job_notes_create` with `jobId` failed: tool arguments are snake_case (`job_id`) while the API and the tool's own results use camelCase (`jobId`) | Read the tool's input schema from `tools/list` | Missing from `gofastr docs mcp` |
| 24 min | List my own hand-rolled code with `gofastr verify --report`, which the README on `main` describes | `unknown flag --report` in v0.102.0 | Wrote the list below by hand | README is ahead of the released CLI |
| 25 min | Clear GOFASTR1101 "route never reached by a test" | It still says no test reached `GET /` and the other screens, although `TestAnonymousRoutes` requests them with `TestHarness` and passes | Left the warnings | `gofastr docs testkit` |

## Shipped docs that point at source files

`AGENTS.md` and the host skill tell users to `cat` each package's `agents.md` out of the Go module cache,
which this run's rules put off limits. No level needed it.

## Hand-rolled where the framework seemed to offer something

- `/audit` page (`audit.go`) instead of `battery/admin`'s audit page. The framework still writes the log.
- 403 for a role refusal made in a hook (`roles.go`, `forbiddenWrites`).
- Companies, memberships, invitations and the team page (`tenancy.go`, `team.go`). `multi-tenant` leaves these to the app.
- Agent token page (`agents.go`) on top of `auth.IssueToken`; `TokensPlugin` has JSON routes only.
- Search (`search.go`) uses `App.Reader` with `SearchFields`, not `battery/search`. It is a substring match with no ranking, but the company and role filters apply on their own.

## `//gofastr:allow` suppressions

None.

## Known limits

- A technician's 403 for changing a protected job field is rewritten from the framework's 400 (see above).
- `gofastr verify` ends clean but warns that routes and permissions were not exercised by Go tests; the checks in `e2e/` exercise them against the built binary.
- One company per user, and an invitation link is shown once to the admin rather than emailed.
