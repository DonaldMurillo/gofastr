# CLAUDE.md: barebones GoFastr app

This app uses only GoFastr's standalone `core/` packages. Read
[AGENTS.md](AGENTS.md) for what it has and how to grow it.

- `go mod tidy`: resolve dependencies on a fresh scaffold.
- `go run .`: start the server on `PORT` from `.env`.
- `go test ./...`: run the tests.
- `gofastr docs core-packages`: the `core/` package reference.
- Once the app imports `framework/` or `battery/`: delete AGENTS.md, run
  `gofastr agents init`, then `gofastr init . --reinit`.
