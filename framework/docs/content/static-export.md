# Static-site export

`gofastr export` (and `App.ExportStatic`) renders a GoFastr UI app into a self-contained directory of static HTML, versioned CSS, minimal runtime JS, icons, sitemap, robots.txt, PWA files, and optional client-side site search — ready for GitHub Pages, Cloudflare Pages, Netlify, or S3.

```bash
gofastr export _site
gofastr export --base /docs _site    # deploy under a subpath (e.g. GitHub Pages)
```

## What gets exported

- **Every registered static screen** (for example `/`, `/pricing`, `/about`), rendered through the exact same SSR pipeline and layouts as the live server.
- **Dynamic screens** (`/docs/:slug`, `/posts/:slug`) whose component implements `StaticPathsProvider` (`StaticPaths(ctx context.Context) []map[string]string`). Dynamic routes without `StaticPathsProvider` are skipped with a warning.
- **Locale-prefixed trees** when `framework.WithLocalePrefixes` is enabled (`/es/...` alongside the default locale).
- **Exact redirects** write a stub at the file the old URL maps to (for example, `/caf%C3%A9` uses `café/index.html`), plus a 308 rule in `_redirects` for hosts that support it. The target is the one the live server sends, so a chain stops before a hop the server refuses, and a redirect the resolver refuses (such as a cycle) is skipped with a warning.
- **Widget files:** `/__gofastr/widgets.json`, and for each widget offered to anonymous callers its chrome, its style sheet and, when it declares signals, its `/state` JSON as read at export time (`widget.RenderState`), so opening it fetches no missing file. A gated widget gets its style sheet only.
- **Assets & metadata:** `/__gofastr/app.css`, per-component CSS, runtime JS, icons from `WithAppIcons`, `/sitemap.xml`, `/robots.txt`, `/llm-pages.md` and per-page `llm.md`, static files from `WithStaticDir`, PWA files (`WithPWA`), and `battery/sitesearch` shards.
- **The Content-Security-Policy:** every page carries the app's policy as a `<meta>` tag and `_headers` carries it whole, including `media-src` and `connect-src` from `SecurityHeadersConfig.MediaSources` and `ConnectSources` (see [Security defaults](security.md#static-exports)).
- **Custom contributors:** any battery implementing `static.Contributor` (`ExportStart`, `ExportPage`, `ExportFiles`) can write additional files alongside exported pages. A contributor file takes precedence over a static source file at the same path. A `404.html` in the static source replaces the generated not-found page.

## What gets skipped

- **Auth-gated, redirected, or excluded screens:** every page is evaluated as an anonymous `GET` (`PagePolicy`). Screens that block, redirect, return non-200 (such as `app.SetStatus(ctx, 404)`), or match `ExcludeRoutes` are skipped: the export writes neither their HTML nor their `llm.md`, removes them (and their loading markup) from the inline `gofastr-routes` script in exported pages and `404.html`, and leaves them out of `Result.Assets` and the PWA precache list. Rebuilding into the same output directory prunes stale pages and `llm.md` files once a route becomes gated. Screens that answer `DecisionRenderAlt` still export their alternate HTML and a withheld `llm.md`.
- **Widgets scoped to unexported pages:** a widget scoped with `.Pages`, `.PagesPrefix`, or `.PagesMatch` that matches no exported page is left out of `/__gofastr/widgets.json`, writes no chrome or CSS files, and stays out of `Result.Assets` and the PWA precache list. Rebuilding into the same output directory prunes previously exported widget chrome (including locale copies) and styles once a widget becomes gated or its pages leave the export.
- **Server-only features:** API CRUD routes, SSE (`/__gofastr/sse`), server-action RPCs, and live form POSTs do not run on a static host. Polling regions start no timer, and an optimistic action shows a "Needs the Go server" notice instead of sending its request. Static exports support client-side navigation, theme switching, headless disclosure/tabs/modals, `core-ui/localdb` / `localentity`, and `battery/sitesearch`.

## Subpath hosting (`--base`)

Pass `--base /my-project` (or pass `"/my-project"` as the third argument to `app.ExportStatic(ctx, dir, "/my-project")`) when hosting below a domain root:
- Rewrites internal links, asset URLs, `data-cui-poll-src` and `data-hui-action-endpoint` values, route-graph paths with each intercepting route's `from` and `also` paths, sitemap `<loc>` URLs, robots `Sitemap:`, PWA manifest `start_url`/`scope`/icons, and site-search shard paths cleanly without double-prefixing.
- Adds the base path before any locale prefix in `llm-pages.md` links to exported page documents, and in the root-relative links inside each page's `llm.md`.
- Preserves trailing-slash compatibility for static hosts (`dir/index.html`).

`App.ExportStatic` and `static.Builder.BasePath` accept either `""` or `"/"` for a root deploy and remove one trailing slash from a subpath. Use a clean absolute URL path such as `/my-project/v1`, not a full URL or a path with empty, `.`, or `..` segments. Percent-encode spaces and punctuation that would be read as URL, HTML, script, srcset, or redirect-rule syntax. The export rejects malformed escapes, encoded slashes, backslashes, control characters, and invalid UTF-8. The CLI's `--base` flag still takes a subpath without a trailing slash; omit it for a root deploy.

## Rebuilding locally

Use `static.Builder.Watch` to rebuild when files change under the watch roots. It ignores the export directory and its page manifest, including when the export directory or a watch root is a symlink.

## PWA and offline behavior

When `WithPWA` is enabled, a static export emits a full-site service worker that precaches the exported pages and assets at install time, so the pages open offline after one visit (widget overlays still need a connection), using a separate `gofastr-pwa-static-…` cache prefix (see [PWA](pwa.md)).

## Example: site radio player and upstream asset cache (`examples/site/siteradio`)

The optional player in `examples/site` keeps playing as you navigate. On a fresh page, opening it revalidates `/radio/manifest.json` with the server. The public playlist points to GoFastr Media. With `siteradio.Mount` or `siteradio.MountWithCache`, the playlist points to `/radio/{file}` on the site itself. The public server keeps the three demo URLs available for tabs that loaded the old playlist. For static builds, `siteradio.StaticExport` writes the playlist and audio files under the export base path.

- **Public docs site.** Build with `go build -ldflags="-X main.siteOrigin=https://gofastr.dev" -o dist/site ./examples/site` and leave `GOFASTR_RADIO_BASE_URL` unset. The live server uses `siteradio.MountMedia` to serve a snapshot of the [GoFastr FM playlist](https://media.gofastr.dev/radio/manifest.json). When you open the radio, your browser streams audio directly from `https://media.gofastr.dev/radio/tracks/`. The site lists `siteradio.MediaSource` in `SecurityHeadersConfig.MediaSources`, so its policy carries `media-src 'self' https://media.gofastr.dev/radio/tracks/` and lets audio load from that path only. Visit [GoFastr Media](https://media.gofastr.dev/) for lyrics, downloads and device-local playback of saved songs.
- **Runtime playlist configuration and private admin (`siteradio.MediaStore`, `examples/site/siteradio/radioadmin`).** To reorder or hide tracks at runtime without redeploying, create a persistent store with `siteradio.NewMediaStore(path)` (for example under `$XDG_STATE_HOME/site/radio-playlist.json`) and register it on `fwApp.Batteries` **before** `siteradio.MountMedia(fwApp)` runs. `MountMedia` looks up the registered `siteradio.MediaStoreName` battery (`siteradio.MediaStoreFromApp`) and serves `/radio/manifest.json` from its live atomic snapshot, falling back to the compiled `siteradio.MediaCatalog()` when no store is registered or when the file is missing or invalid. Persisted JSON stores only allowlisted catalog track IDs (`order` and `hidden`) written atomically (`0600`) through `os.OpenRoot`; track titles, audio URLs, and metadata (`Tags`, `Lang`) stay compiled in code, newly shipped tracks append automatically across releases, and hiding all tracks omits the site header's radio trigger and manifest `<template>`. To manage the playlist from a private `battery/admin` host without linking `battery/admin` into the public site binary, append `radioadmin.Page(store, "/admin")` to `admin.Config.Pages`. That mounts `/admin/radio` and `POST /admin/_action/radio` (drag/keyboard ordering, per-track switches, and tag bulk actions such as seasonal `"christmas"` / `"holiday"` toggles) behind platform-only access, `application/x-www-form-urlencoded` validation, and a 16 KiB body cap; allow same-origin `POST` requests to `/admin/_action/radio` on the private listener.
- **Local builds and static exports.** With no upstream configured, local builds using the default origin and all static exports include the three bundled demos in `examples/site/siteradio/tracks/`. They work without access to the public station.
- **Upstream release cache mode:** set `GOFASTR_RADIO_BASE_URL` (for example a GitHub Release download URL) to fetch allowlisted `Catalog()` tracks once through `core/netguard`, deduplicate concurrent misses via `singleflight`, and serve cached files from a symlink-confined `os.Root` (`http.ServeFileFS`, supporting HTTP `206` Range seeking and stale-on-error fallback):
  - `GOFASTR_RADIO_BASE_URL`: upstream base URL holding each `Catalog()` track filename (`CacheConfig.BaseURL`).
  - `GOFASTR_RADIO_CACHE_DIR`: local disk cache directory (`CacheConfig.Dir`; defaults to a mode `0700` `os.MkdirTemp` directory).
  - `GOFASTR_RADIO_CACHE_TTL`: Go duration before a cached track refreshes (`CacheConfig.TTL`; default `24h`, `0` caches indefinitely).
  - `GOFASTR_RADIO_TOKEN`: optional bearer token (`CacheConfig.Token`), sent only to the initial upstream host and stripped on cross-host redirects.

## Common mistakes

- **Using a file path for an exact redirect:** static export fails and names both paths if a copied or generated file would occupy the redirect stub's directory or any of its parent directories, or if a generated PWA file, such as the offline page at `/__gofastr/pwa/offline`, would replace the stub itself. Changing only the case or Unicode spelling of a path does not avoid the conflict. Move the file or change the redirect source. The live UI host can still serve a static file at the redirect's source.
- **Calling `App.ExportStatic` before `App.InitPlugins` with `WithARD` and `WithMCP`:** the export fails when `AppConfig.BaseURL` is set, because the ARD catalog lists MCP tools that `InitPlugins` registers. Call `InitPlugins` first (see [Agent-ready](agent-ready.md)).
- **Forgetting `StaticPathsProvider` on dynamic routes:** `/docs/:slug` produces zero files unless the screen tells the exporter which slugs exist.
- To publish `/llms.txt` on a static site, add an `llms.txt` file to the static source configured with `WithStaticDir`. `WithLLMsTxt` configures the live server's discovery document.
- **Exporting an interactive server-RPC island and expecting it to work on GitHub Pages:** static hosts have no Go backend. Use `core-ui/localdb` / `localentity` for browser-local persistence, or deploy the Go binary when you need server mutations.
- **Hardcoding `/assets/...` without honoring `--base`:** use framework helpers and `WithStaticDir` so subpath deploys rewrite paths automatically.
- **Using `app.SetStatus(ctx, 404)` and wondering why the page is missing from `_site`:** static export skips non-200 responses by design.
