# Teamwork

A small issue tracker shared by three teams. It is the reference app for
data that belongs to a group: every read goes through `App.Reader` under
per-team read gates, every write is a transactional command with a
version check, and open pages stay current through `framework/live`.
There is no generated CRUD route, no admin and no app JavaScript.

## What it shows

- **Headless entities.** `users`, `teams`, `team_memberships`,
  `projects`, `issues` and `issue_links` are registered with
  `Exposure.CRUD` off. `entities.go` is the whole schema.
- **Read gates.** Each entity gets one SQL clause, installed as
  `BeforeList` and `BeforeGet` hooks: you read a project if you are on
  its team, an issue if you read its project, and a blocker link only if
  you read both ends. Lists, counts, `CountRelated`, includes and nested
  filters all apply it, so the "blocked by" badge never counts an issue
  you cannot open.
- **Identity from the session.** The sign-in page is a person picker
  ("Continue as Ana") that posts to the auth battery's login. The viewer
  comes from the session middleware; no query or body field names a user.
- **Screens.** A project's issue list (saved views, search and paging in
  the query string, filtered in SQL), a board grouped by status built on
  `ui.SortableList` with interactive cards, and the issue detail as a
  route drawer over either. All of it reflows to one column on a phone.
- **Commands.** Priority and status each go through a live mutation
  bound to their field, `issue-priority` and `issue-status`, which share
  one function. Board moves and team membership changes are plain
  routes. Each runs in `App.InTx`, reads its target as the caller, and
  claims an integer version with a compare-and-set `UPDATE`; losing the
  claim is a 409.
- **Live data.** A project page joins one channel, `project/{id}`,
  whose join admits a member of the project's team. The progress band,
  the list, the board and the detail are `live` regions that follow it;
  priority and status are `live` fields whose other values are
  `Field.Option` buttons. A change made in one browser shows in every
  other open page within a second, rendered for each viewer through
  their own gates. Removing someone from a team reruns that person's
  joins (`RecheckOn("team_memberships", "user_id")`), which empties
  their open pages of that team's project at once.

## Run it

```bash
cd examples/teamwork && gofastr dev     # or: go run ./examples/teamwork
```

It listens on `localhost:8090` (or `$PORT`) and keeps its SQLite file in
`teamwork.db` (`DATABASE_URL` overrides). The first start seeds three
people:

| Person | Platform (API) | Design (DS) | Growth (ONB) |
|---|---|---|---|
| Ana Alvarez | lead | member | |
| Ben Okafor | member | | lead |
| Cleo Park | | lead | member |

Open two browsers as two people to watch a change travel. API-3 is
blocked by API-1 and by ONB-2: Ana sees one blocker, Ben sees two.

## Tests

```bash
go test ./examples/teamwork/                       # everything
go test -short ./examples/teamwork/                # skip the browser tests
TEAMWORK_SHOTS=/some/dir go test -run Screenshots ./examples/teamwork/
```

- `entities_security_test.go`: no cross-team row in a list, a count, a
  detail page or a blocker badge; no generated CRUD route; identity
  ignores request parameters.
- `commands_test.go`: version conflicts for each command (a refused
  form post without script answers its status, not a redirect), cross-team
  writes answer 404, a member cannot change a team, a revoked person's
  regions answer gone.
- `e2e_test.go`: two people side by side in headless Chrome. A priority
  change reaches the other page without a reload; a revocation empties
  the revoked person's open list, and after the membership is restored
  the next page load shows it again; no response body or SSE frame Ana's
  browser receives names the Onboarding blocker she cannot read; a stale
  click shows its optimistic value, gets a 409 and settles on the stored
  value; list, board and drawer at 1280 and 375 pixels wide; axe on
  every screen in both schemes with nothing allowlisted.

## What the app had to write

About 2,100 lines of Go, no CSS and no JavaScript. Most of it is
screens. The parts a framework might one day absorb:

- **The gates are hand-written SQL** (`entities.go`, about 40 lines).
  "Readable if you are on the owning team" has no declarative form, so
  each entity repeats a membership subquery, and the `issue_links` gate
  spells out the issue gate twice.
- **The version check is two columns.** `live` compares versions built
  from `updated_at`; the command layer also keeps an integer `version`
  and claims it with raw SQL, because comparing `updated_at` in Go leaves
  a gap between the read and the write. `VersionColumn("issues",
  "version")` would version fields by that column, but only if every
  write raises it, and `UpdateOne` from a board move does not, so the
  app leaves fields on `updated_at`.
- **Blocker freshness is manual.** The channel maps each entity's column
  to the address it bumps. An issue's badge depends on issues in other
  projects through `issue_links`, which carries no project column, so
  closing a blocker calls `app.Live().Changed` for each issue it blocks
  (`touchBlocked` in `commands.go`), which bumps that issue's project.
- **The property control is a dropdown of buttons.** `ui.Menu` rows drop
  the `data-cui-live-*` attributes `Field.Option` returns, so priority
  and status use `ui.Dropdown` holding `ui.Button`s, next to the live
  badge, rather than a menu opened from the badge itself.
