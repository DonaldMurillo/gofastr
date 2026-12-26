# Semantic search (`battery/semantic`)

`battery/semantic` adds vector/embedding-based semantic search to your app and CLI — chunking documents, calling a pluggable embedding provider, storing vectors in memory, local files or PostgreSQL, and serving authenticated search routes.

## Quickstart

```go
import (
	"os"

	"github.com/DonaldMurillo/gofastr/battery/semantic"
)

app.RegisterPlugin(semantic.NewPlugin(idx).
	WithPrefix("/semantic").
	WithAuthToken(os.Getenv("SEMANTIC_TOKEN")))
```

Or mount the bare `http.Handler` directly onto a `core/router.Router` or stdlib `http.ServeMux`:

```go
mux.Handle("/semantic/", http.StripPrefix("/semantic",
	semantic.Handler(idx, semantic.WithAuthToken(os.Getenv("SEMANTIC_TOKEN")))))
```

## Building the index

`semantic.Open(semantic.Options{...})` returns the `Index`. `Embedder` is required; the rest have defaults.

```go
emb := semantic.NewOllamaEmbedder(semantic.OllamaConfig{
	Model: "nomic-embed-text", // default; BaseURL defaults to http://localhost:11434
	Dim:   768,
})
store, err := semantic.NewPgVector(db, semantic.PgVectorConfig{Dim: emb.Dim(), Model: emb.Name()})
if err != nil {
	return err
}
if err := store.EnsureSchema(ctx); err != nil {
	return err
}
idx, err := semantic.Open(semantic.Options{Embedder: emb, Store: store, Keyword: store.Keyword()})
```

- **Embedders:** `semantic.OllamaEmbedder` (`NewOllamaEmbedder`) calls a local Ollama server and makes no network call until the first `Embed`. With `Dim` zero, the first response sets the dimension. `semantic.StubEmbedder` (`NewStubEmbedder(dim)`, 128 when `dim <= 0`) is a deterministic hashed bag-of-words embedder for tests and offline development.
- **Stores:** the default is an in-memory `FlatStore`; set `Options.Path` to keep a snapshot and WAL on disk. `semantic.PgVectorStore` (`NewPgVector(db, cfg)`) stores vectors in PostgreSQL in the `embed_chunks` table (`PgVectorConfig.Table`). `PgVectorConfig.Dim` is required. Call `store.EnsureSchema(ctx)` before `semantic.Open`: it runs `CREATE EXTENSION IF NOT EXISTS vector` (so the database user may need an admin to install `pgvector` first) and creates the table and indexes. Its `Keyword()` method returns a full-text `KeywordBackend` over the same table; pass it as `Options.Keyword` for hybrid (vector plus keyword) queries instead of writing retrieval SQL.
- **Changing the model:** vectors from one embedder model or dimension cannot be compared with another's. An index whose stored vectors came from a different model or dimension returns a `*semantic.ModelMismatchError` (`SnapshotModel`, `StoreModel`, `SnapshotDim`, `StoreDim`). Re-index after a model change.

## HTTP routes and authentication

**Every HTTP route requires a bearer token.** The handler fails closed: if no token is configured, every request returns `401 Unauthorized` so an unconfigured mount can never expose your index.

- Configure a token with `WithAuthToken` (or `Plugin.WithAuthToken`) and send `Authorization: Bearer <token>` (compared in constant time).
- Failed bearer attempts are rate-limited per client IP (10 failures in 15 minutes trigger a 30-minute lockout, collapsing IPv6 to `/64` and reading `X-Forwarded-For` only from a peer in `AppConfig.TrustedProxies`). The bare `Handler` mounted on your own `ServeMux` gets no `AppConfig`, so behind a proxy every client shares the proxy's key and one client's failures lock out the rest; when callers arrive through a proxy, mount it through a `framework.App` (as `NewPlugin`) with `TrustedProxies` set. Locked peers receive `429 Too Many Requests` with `Retry-After` and `Cache-Control: no-store` before credentials are checked; valid requests from unblocked peers are not throttled.
- `WithInsecureDisabledAuth()` disables auth for local development only — never use it on an exposed listener.
- `POST /index` and `POST /query` accept `application/json` and `+json` media types (`415` otherwise), cap request bodies at 1 MiB (`413` past the cap), and return all error responses in the standard `core/handler.ErrorBody` envelope (`success`, `code`, `error`, `reason`). Authentication runs before media-type and body-size checks so unauthenticated callers always receive `401`.

## CLI integration

Run local indexing or query a remote server through `gofastr semantic`:
- `index`, `watch`, and `clear` operate locally so concurrent writers do not fight over a local index file.
- `stats` and `clear` take no path: they work on the index of the current directory, and an argument exits 2. `stats` always prints JSON and accepts `--json`.
- When `GOFASTR_URL` is set, `query` and `stats` talk to the server's `/semantic/*` endpoints using `GOFASTR_SEMANTIC_TOKEN` as `Authorization: Bearer <token>`. Redirects are refused so the bearer token is never forwarded to another host.

## Metadata filtering (`Filter.MetaMatch`)

Scope semantic search results to a tenant, user, or document type via `Filter.MetaMatch` (`filter.meta_match` over JSON):
- Every key in `MetaMatch` must exist in the chunk's metadata with an equal JSON value (`5` matches `5.0`).
- Always enforce caller tenant/owner filters server-side before returning hits from multi-user indexes.

An index on a store no replica shares (the default flat store) warns on a declared [deploy shape](deploy.md#deploy-shape-check-the-setup-against-the-host) of more than 1 replica, on an ephemeral disk with `Options.Path`, on more than 1 replica on a `shared` disk with `Options.Path` (if the path is on it, the second replica gets `ErrIndexLocked`), and on a host that scales to zero without one. `semantic.NewPgVector` is shared by every replica.

## Common mistakes

- **Mounting the semantic plugin without `WithAuthToken`:** every request fails closed with `401`. Always pass a secret token from the environment.
- **Using `WithInsecureDisabledAuth()` in production:** exposes the full index and stats to anyone who can reach the server.
- **Pointing `GOFASTR_URL` at a redirecting hostname:** the CLI refuses redirects on bearer-authenticated requests. Point directly at the canonical origin.
- **Skipping metadata scoping in multi-tenant apps:** vector similarity searches the whole index unless filtered by `Filter.MetaMatch`.
