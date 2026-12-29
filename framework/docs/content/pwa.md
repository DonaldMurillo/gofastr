# PWA: installable app & offline shell

`uihost.WithPWA` makes any GoFastr UI app an installable Progressive Web App in one option: it mounts `/manifest.webmanifest`, a versioned `/service-worker.js`, a CSP-safe registration script (`/__gofastr/pwa/register.js`), and an offline fallback screen (`/__gofastr/pwa/offline`).

## Quickstart

```go
fwApp.Mount(uihost.New(site,
	uihost.WithAppIcons(image.AppIcons(logoPNG)), // automatically populates 192px + 512px PWA icons when Icons is empty
	uihost.WithPWA(uihost.PWAConfig{
		ShortName:  "Meridian",
		ThemeColor: "#4f46e5",
	}),
))
```

Key `PWAConfig` fields: `Name`, `ShortName`, `Description`, `StartURL`, `Scope`, `ID`, `Display` (default `PWADisplayStandalone`), `ThemeColor`, `BackgroundColor`, `Icons`, `Precache`, `OfflineScreen`, and `DenyPaths`.

## Caching and security model

- **Live apps (conservative):** navigation requests are **network-first and never cached at runtime** (so personalized or authenticated pages aren't written to cache during browsing); an offline page load renders the precached `/__gofastr/pwa/offline` page, while an offline click on a link inside the app keeps the current page and shows a "check your connection" toast. However, `Precache` fetches any listed same-origin path outside the deny list at install time and writes successful responses into Cache Storage without inspecting `Content-Type` or `Cache-Control` — **list only public static assets in `Precache`**, never authenticated or personalized routes, and add any custom sensitive prefixes to `DenyPaths`. Only content-addressed assets (`?v=<hash>`) serve cache-first; everything else in the precache set serves network-first with offline fallback.
- **Hard deny list:** `/api/*`, `/auth/*`, `/__gofastr/sse`, `/__gofastr/session`, `/__gofastr/visitor`, `/__gofastr/action`, `/__gofastr/widget`, `/__gofastr/widgets`, and `/core-ui/widget/*` (plus your `DenyPaths`) are never intercepted or precached.
- **Static exports (full-site offline):** `gofastr export` emits a full-site service worker under a separate `gofastr-pwa-static-…` cache prefix that precaches every exported page and asset outside the deny list at install time, so the pages open offline after one visit. Widget overlays (modals, drawers, palettes) load from `/core-ui/widget/`, which is on the deny list, so they need a connection. (It also rewrites paths for `--base` and `WithLocalePrefixes`).
  Changing a manifest, registration script, or offline page supplied by the static source rotates the generated worker's cache version.
  `App.ExportStatic` also copies document scripts scoped to the offline route. Serve those scripts from the app router so the worker can precache them.
  An exact redirect whose stub would be a generated PWA file, such as the offline page at `/__gofastr/pwa/offline`, fails the export and names both paths. Use another redirect source.
- **Graceful updates:** new workers install in the background without calling `skipWaiting`, activating cleanly when old tabs close. Listen for `window.addEventListener("gofastr:pwa-update", ...)` in an external script (`WithExtraScripts`) if you want to show a "Reload for update" banner.

## Common mistakes

- **Declaring `Icons` paths that 404:** the precache fails on the first answer that is not a 2xx, and the service worker does not install. Use `uihost.WithAppIcons` (for example with `image.AppIcons`) or verify icon files exist in your static dir.
- **Adding `/api/...` to `Precache`:** stripped automatically by the deny list; add custom API prefixes to `DenyPaths` too.
- **Putting per-user content into a custom `OfflineScreen`:** precached at install time; keep it generic and layout-free.
- **Calling `skipWaiting()` unconditionally:** yanks open tabs onto a new asset graph mid-session; prompt the user via `gofastr:pwa-update` instead.
