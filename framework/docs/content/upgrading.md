# Upgrading GoFastr

Your app's **Go module dependency** (`go.mod`) and the **`gofastr` CLI binary** version independently — keep both on the same release when upgrading.

## Guided upgrades (`gofastr upgrade`)

The CLI embeds a release-by-release migration registry that scans your codebase, YAML configs, stylesheets, and HTML attributes for breaking changes and prints exact `file:line` fix instructions:

```bash
# 1. Install the TARGET release's CLI first (older CLIs don't know newer notes):
go install github.com/DonaldMurillo/gofastr/cmd/gofastr@vX.Y.Z

# 2. Plan the upgrade against your current go.mod:
gofastr upgrade                 # newest tagged release
gofastr upgrade --to vX.Y.Z     # specific target release
gofastr upgrade --apply         # also run go get / tidy / vendor / build / test
gofastr upgrade --from vA.B.C   # if go.mod was already bumped before scanning
```

Notes on `gofastr upgrade`:
- Exits `1` while any **BREAKING** edit note still matches your code (`2` under `--apply` for a refused downgrade without `--allow-downgrade`, or for unknown/incomplete flags).
- Lists any unreadable, oversized (>8 MiB), symlink-escaping, or complex build-tag files in a note at the top of the report (`could not be scanned`) so you can review them manually.
- Reports any [unmounted](unmount.md) framework packages with links to their upstream diffs (never overwrites unmounted copies).

## Manual upgrade checklist

1. List releases: `go list -m -versions github.com/DonaldMurillo/gofastr`
2. Read `CHANGELOG.md` / release notes for every release between your current and target versions.
3. Update both module and CLI:
   ```bash
   go get github.com/DonaldMurillo/gofastr@vX.Y.Z
   go install github.com/DonaldMurillo/gofastr/cmd/gofastr@vX.Y.Z
   go mod tidy
   ```
4. Verify the resolved version (MVS may select a higher version): `go list -m github.com/DonaldMurillo/gofastr`
5. Refresh coding-agent onboarding if your project uses it: `gofastr agents sync` updates only the battery table in `AGENTS.md`, while `gofastr init . --reinit` also refreshes the host skill and `CLAUDE.md` (preserving an edited `CLAUDE.md` or header-less skill unless `--force` is passed). To replace an older `AGENTS.md` preamble from a prior layout, delete `AGENTS.md`, run `gofastr agents init` and `gofastr init . --reinit`, and remove any old `DESIGN.md` or `.agents/` folder by hand.
6. Build, test, and review `go.mod` / `go.sum`: `go build -o /dev/null ./... && go test ./...` (without `-o`, an app whose only package is `main` gets a compiled program in its folder)

## Locale calendars

`i18n.Date`, the date in `i18n.DateTime`, and the date picker now use the
request locale's calendar. Thai locales default to Buddhist dates, and
Iranian and Afghan locales default to Persian dates. Check date display in
your templates, reports, and admin pages if you use these locales.

If your app needs Gregorian display, pass a locale such as
`th-TH-u-ca-gregory` through the request's locale resolver. Stored dates
and date-picker form values still use Gregorian `YYYY-MM-DD`. See
[Localization](i18n.md) for calendar overrides.

## Times in the admin and telemetry pages

From v0.104.0 these pages write times in the reader's browser zone instead of
UTC. Set `Time: browserzone.Display{Zone: time.UTC}` on `admin.Config` and
`telemetryui.Config` to keep UTC as the default. A reader who picks another zone
on the account page still sees that one.

If you translate the framework's text, change two catalog keys. A catalog file
is not scanned, so `gofastr upgrade` does not find them:

- `ui.telemetry.utc` is gone. Add `ui.telemetry.zoned`, `{{time}} {{zone}}`.
- `ui.telemetry.chartPeak` now takes `{{zone}}`. Write it where your text says UTC.

## Tests that drive Chrome

GoFastr's `go.mod` pins chromedp, and Go's minimal version selection gives your module at least that version. Tests that call chromedp directly, such as a generated `axe_test.go`, must compile against it. When a release moves chromedp, `gofastr upgrade` lists every file that imports it, and a fresh `gofastr generate app` into an empty directory shows the generated tests in the current API.

## Common mistakes

- **Running `go get` without updating the `gofastr` CLI:** generators, `gofastr build` gates, and embedded docs fall out of sync with your module version.
- **Running `gofastr upgrade` with the old CLI binary:** install the target CLI first so it carries the target release's migration notes.
- **Bumping `go.mod` before running `gofastr upgrade` without `--from`:** `gofastr upgrade` sees you're already on the target version and skips intermediate notes. Pass `--from vOld`.
- **Ignoring the `could not be scanned` note:** review unscanned files before assuming zero matches means a clean migration.
