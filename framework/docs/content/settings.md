# Project settings

`gofastr.settings.yml` is the one committed file that configures the
`gofastr` tools for a project. It sits at the project root, beside `go.mod`,
and holds one top-level section per reader:

```yaml
version: 1

codegen:        # gofastr generate and gofastr build
  output: gen
  generators:
    - name: sdk
      output: sdk

endpoints:      # custom entity routes with typed handlers
  - name: refund_order
    entity: orders
    method: POST
    path: "{id}/refund"
    handler: entities/refunds.go#RefundOrder

contracts:      # gofastr verify
  performance: warn
  complexity:
    max: 15
    include_tests: true
  duplication:
    tokens: 80
    include_tests: true
  rules:
    GOFASTR1003:
      exempt: ["cmd/**"]

isolation:      # the running app and gofastr dev
  enabled: true
  mode: worktree

plugins:        # expected global CLI plugins or repo-local CLI extensions
  - name: native
    description: "Build and run iOS/Android apps"
    install: "go install github.com/DonaldMurillo/gofastr-native/cmd/gofastr-native@latest"

primitives:     # gofastr primitives and the project hooks
  strict: true

unmounted:      # written by gofastr unmount and gofastr remount
  - source: "github.com/DonaldMurillo/gofastr/battery/auth"
    version: "v0.92.0"
    path: "unmounted/battery/auth"
    date: "2026-10-19"
```

| Section | Read by | Reference |
| --- | --- | --- |
| `codegen` | `gofastr generate`, `gofastr build`, `gofastr generate --watch` | [Codegen](codegen.md) |
| `endpoints` | `gofastr generate`, `gofastr build`, `gofastr generate --watch`, `gofastr pack`; `gofastr generate app` writes it from an app spec | [Custom endpoints](endpoints.md) |
| `contracts` | `gofastr defer`, `gofastr verify`, `gofastr build`, `gofastr dev`, the MCP contracts tools | [Contracts](contracts.md) |
| `isolation` | `framework/isolation`: `App.Start`, `gofastr dev`, generated `main.go` | [Worktree isolation](isolation.md) |
| `plugins` | `gofastr plugin`, CLI plugin discovery and trust | [CLI plugins](cli-plugins.md) |
| `primitives` | `gofastr primitives`, Git and agent hooks, the Go registry package | [Project rules](building-with-agents.md#project-rules) |
| `code_audit` | `gofastr audit code`, MCP `dev_verify` | [Code & Recipe Audit](audit-ui.md) |
| `ui_audit` | `gofastr audit ui`, MCP `browser_audit_ui` | [UI & Layout Audit](audit-ui.md) |
| `unmounted` | `gofastr unmount`, `gofastr remount`, `gofastr verify`, `gofastr upgrade`, `gofastr audit deps` | [Unmounting a package](unmount.md) |

Every section is optional. The fullstack, ui and minimal templates write
`primitives`, `contracts` (complexity and duplication defaults) and `isolation`. The barebones template uses the defaults
without creating the file. Running `gofastr init . --force` keeps an
existing settings file.

`gofastr init` and commands that update individual sections hold the same
exclusive OS lock while reading and replacing this file. Concurrent updates
keep each other’s sections. The lock file is
`.gofastr/gofastr.settings.yml.lock` in the settings file's directory;
`.gofastr/` is local state that generated apps ignore.

## How the file is found

Readers that search for `gofastr.settings.yml` start in their working
directory and walk up to the project root, the first directory that
holds `go.work`, `go.mod` or `.git`. It never looks past that root. A
settings file can name a command that `gofastr generate` runs, so one
planted in a shared parent (a workspace directory, `/tmp`, `$HOME`) must
never apply to the project below it. With no root marker anywhere above
the start directory, only the start directory is searched.

Pack and endpoint rebuilds read endpoint declarations only from the
`gofastr.settings.yml` in the app directory.

`gofastr generate --config=<file>` and `gofastr verify --config <file>`
name a settings file directly instead.

## What is an error

- A top-level key other than `version`, `code_audit`, `codegen`, `endpoints`,
  `contracts`, `isolation`, `plugins`, `primitives`, `ui_audit` or `unmounted`.
- A `version` other than `1`.
- A file the settings file replaced, found where the reader looks for
  settings: `gofastr.codegen.yml`, `gofastr.contracts.yml` or
  `gofastr.isolation.yml` (or their `.yaml` spellings). The reader of that
  section refuses to run and names the section to move the content into,
  so a relaxation or a disabled setting never drops away unnoticed.
- A section or block that is not a mapping. Codegen and isolation use
  `core/yaml.ExpectMap`, which returns `<label> must be a map`.

The app spec (`gofastr.yml`) describes the app. Tool sections such as
`codegen`, `contracts`, `isolation` and `primitives` belong here.

## The primitives section

Strict checks run by default, even when the file or the `primitives`
section is absent. To turn them off, add this section to
`gofastr.settings.yml` in the directory that contains `primitives/`.
Use that exact lowercase filename. The checker rejects other capitalizations
so Git and the agent read the same settings on every platform.

```yaml
primitives:
  strict: false
```

Use a YAML boolean. A quoted `"false"` is an error. The setting applies
to `gofastr primitives lint`, `check`, the pre-commit hook and the agent
Stop hook. Add `--strict` to `lint` or `check` to require strict checks
for one run. The pre-commit hook reads the staged settings.

Strict checks require north-star coverage, resolved duplicates and an
agent guide that cites real rules. Declared limits and ownership checks
still run when strict mode is off. Keep rules in `primitives/`. If you
have `primitives/config.yml`, move its keys under `primitives` here and
remove the old file. Non-GoFastr or polyglot repositories without
`gofastr.settings.yml` can place the same keys in a root `primitives.yml`.
See [Choosing project paths](building-with-agents.md#choosing-project-paths)
for `owned_go`, `owned_source`, `analyzers`, `contracts`, `concepts`, `path_aliases`,
`docs_prefixes`, `directive_prefixes`, `tool_command`, and `import_check_pkg`.

## The unmounted section

`gofastr unmount` and `gofastr remount` own this section and rewrite it
whole; the rest of the file keeps its bytes and comments. Its generated
header is replaced with the section for both LF and CRLF line endings,
and removed with the last entry. Each entry has
exactly four string fields:

- `source`: the import path the copy came from.
- `version`: the gofastr release copied, or `dev` for a copy of a local
  checkout. Letters, digits, `.`, `-` and `+` only.
- `path`: the copy's directory, slash-separated and relative to the
  settings file. It may not climb out with `..` or sit inside a `vendor`
  directory.
- `date`: the day of the copy, `YYYY-MM-DD`.

An unknown key, a missing field, a value outside those shapes or a path
listed twice is an error. One source may have several entries, one per
copy (`generate package` copies a chrome package once per binary).
Removing the last entry removes the section, and the file too when
nothing else is left in it. The section's key must be a plain
`unmounted:` at the start of a line, and the file a real file, not a
symlink: the commands refuse to rewrite anything else.

## Moving from the separate files

Each old file already had the section shape, so the move is a copy:

1. Copy the `codegen:` block of `gofastr.codegen.yml`, the `contracts:` block
   of `gofastr.contracts.yml` and the `isolation:` block of
   `gofastr.isolation.yml` into `gofastr.settings.yml`. A contracts file
   written without the `contracts:` wrapper needs one added and its body
   indented under it.
2. Move any `codegen:`, `contracts:` or `isolation:` section out of
   `gofastr.yml`.
3. Delete the old files.

`gofastr upgrade` reports each old file it finds.

## Common mistakes

- Putting `gofastr.settings.yml` in a subdirectory of a module and running
  the tool from the module root. The lookup walks up from the start
  directory, never down: keep the file beside `go.mod`.
- Copying a contracts file that had no `contracts:` wrapper (its keys,
  such as `rules:`, at the top level) straight into the settings file.
  Those keys are unknown sections there; indent them under `contracts:`.
- Keeping a `codegen:` or `isolation:` section in `gofastr.yml`. The app
  spec refuses it; move it into the settings file.
