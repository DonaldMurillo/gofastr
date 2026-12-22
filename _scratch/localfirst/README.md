# Local-first spike

A GoFastr app that keeps working when its server is gone. The same Go app is
compiled twice: once for the server and once to WebAssembly, where it runs in
the browser's service worker with its own SQLite database. The worker answers
every page load and API call, so screens, validation, hooks and owner scoping
are the same code in both places.

This is a proof, not a package. Nothing outside this directory changed.

## Run it

`./run.sh` tests the sync rules, builds both halves and checks them with two
browsers and a server that is killed twice. `./run.sh serve` serves the app on
http://localhost:8099; reload once and the page says "your browser" rendered it.

## What is here

| Path | What it does |
|---|---|
| `notes/` | The app: one entity and its screens. Both halves build it. |
| `cmd/server` | The ordinary server, plus the sync route. |
| `cmd/worker` | The app in the service worker: `App.Serve` on an in-memory listener. |
| `idbvfs/` | SQLite file storage on IndexedDB. One commit is one IndexedDB transaction. |
| `sync/` | Sends changed fields, takes back the caller's changed rows. |
| `overlay/` | Stand-ins for three Unix-only files, applied with `go build -overlay`. |

## Measured (headless Chromium on a 4-core Linux box, 2026-12-22)

| | |
|---|---|
| Page from a running worker | usually 55 to 110 ms, 255 ms at worst |
| First page after the browser stopped the worker | 1.0 to 1.8 s |
| Create through the API, saved to IndexedDB | 11 ms average over 300 |
| Memory after boot | 45 MB |
| Download | 77.6 MB, 14.4 MB with Brotli |

## Open problems

- **Download size.** The binary links code a browser never uses, such as the
  analyzers, MCP, A2A and the Postgres driver.
- **Everything compiled in is public.** Any string or rule in the worker binary
  can be read by the visitor.
- **One user is hard-coded.** Sign-in, sign-out and clearing the local copy are
  not built. Neither is hiding one user's rows from another in the sync log.
- **Postgres.** The sync log relies on SQLite's single writer for its order. On
  Postgres a slow transaction could be skipped.
- **Refused edits.** The server's refusal comes back, but the edit is dropped
  and no screen shows it. The refusal is also raw error text, which the
  framework never sends to a browser.
- **Schema changes.** An old worker talking to a new server is not handled.
- **Two database drivers.** `modernc.org/sqlite` does not build for the
  browser, so the worker uses `ncruces/go-sqlite3`.
- **Untested:** Firefox, Safari, phones, uploads, relations between entities,
  live updates and more than one entity.
