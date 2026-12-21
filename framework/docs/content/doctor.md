# Doctor: `gofastr doctor`

`gofastr doctor` reads your project and reports three things: what it uses from GoFastr, what it writes by hand that GoFastr already has, and which protections it turned off. For each choice it asks why. If the code already says why, doctor prints that answer instead of asking.

```bash
gofastr doctor
```

```text
GoFastr doctor: example.com/shop on gofastr v0.97.0

What the project uses
  Entities    2 declared · 1 serve CRUD · 1 with CRUD off · 1 public
  Routes      0 screens · 3 hand-written · 3 of them write · 3 of those outside a guarded group
  Sign-in     battery/auth, configured but not mounted
  ...

Entities and endpoints
  ? Why not use the entity's own endpoints? GOFASTR2004, 1 place
      main.go:20  POST/PUT on /posts is written by hand for entity "posts", whose CRUD is turned off
      Instead: leave the verb to auto-CRUD and put the custom part in a hook, or name the operation in the entity's Endpoints

Answered in the code
  ✓ Why a second router? GOFASTR1007, main.go:24
      the vendor SDK insists on the default mux
```

Doctor reads source files only. It does not build or start the app, so it works on a project that does not compile yet, as long as each file parses.

## Topics

| Topic | What it asks about |
|---|---|
| `entities` | Create, update and delete routes written by hand for an entity, resources that could be entities, raw SQL on an entity's table, a second router, page or sort state with a route of its own |
| `access` | Public entities, CRUD with no sign-in, auth built but never mounted, rows every user can see, unguarded writes, protections turned off, forms with no CSRF token, cookies missing their flags, secrets in the source |
| `batteries` | A mailer, queue, cache or similar written by hand when a battery does it |
| `components` | Tables, dialogs, tabs, forms and other elements written by hand when `framework/ui` has the component |
| `styles` | CSS outside an owned `*.style.css`, inline styles, kit classes restyled from outside, `!important` |
| `scripts` | JavaScript files the runtime does not manage, inline scripts, full page reloads, an `EventSource` of your own |

## Answer a question

Change the code, or write the reason on the line:

```go
//gofastr:allow(GOFASTR2004) the importer posts 10,000 rows in one transaction
r.Post("/posts", http.HandlerFunc(importPosts))
```

The question then moves to "Answered in the code" with your reason beside it. This is the same directive `gofastr verify` reads, so one answer covers both commands. [Contracts](contracts.md#per-site-suppression) has its full rules, including the CSS and JavaScript spellings.

Rules relaxed for the whole project in `gofastr.settings.yml` are listed under "Turned down in gofastr.settings.yml".

## Flags

| Flag | What it does |
|---|---|
| `[dir]` | Read this directory instead of the current one |
| `--topic <name>` | Ask about one topic, or several with commas: `--topic entities,access` |
| `--all` | Print every place. Without it, each question prints its first 5 |
| `--json` | Print the report as JSON |
| `--strict` | Exit 1 while a question is open |
| `--help` | Print usage |

| Exit code | Meaning |
|---|---|
| `0` | The report was printed. Open questions do not change this without `--strict` |
| `1` | A file or a check could not be read or run, or `--strict` is set and a question is open |
| `2` | An unknown flag or topic, a path that is not a directory, or a settings file that does not decode |

## JSON

`gofastr doctor --json` prints one object:

| Field | What it holds |
|---|---|
| `schema` | `1` |
| `project`, `framework` | Module path, and the GoFastr version in `go.mod` |
| `usage` | The counts from "What the project uses" |
| `open` | How many places the questions cover |
| `questions` | `topic`, `rule`, `ask`, `instead` and `places` (`file`, `line`, `severity`, `message`, `evidence`) |
| `answered` | `topic`, `ask`, `rule`, `file`, `line`, `message` and the `reason` |
| `settings` | Rules relaxed in `gofastr.settings.yml` |
| `other` | How many `gofastr verify` findings doctor has no question for |
| `errors` | Files and checks that could not be read or run |

## Doctor or verify?

Both run the same rules. [`gofastr verify`](contracts.md) also runs `go vet` and fails on errors, so use it in CI. Doctor covers the rules that are about a choice, sorts them by topic and shows the reasons on record, so use it to review a project.

## Common mistakes

- **Reading an open question as a bug.** Many are choices with a good reason. Write the reason down and the question closes.
- **Using doctor as the CI check.** It exits 0 with questions open, errors included. Use `gofastr verify`.
- **Trusting a count doctor says it cannot read.** Doctor reads the source without running it. It reads `CRUD: &noCRUD` when `noCRUD` only ever holds one literal value. When the variable changes, or a function returns the value or the whole `Exposure`, doctor says "set CRUD in a way doctor cannot read" and does not guess.
- **Deleting the reason with the code it covered.** An `allow` that no longer matches anything is reported by `gofastr verify` as `GOFASTR0002`.
