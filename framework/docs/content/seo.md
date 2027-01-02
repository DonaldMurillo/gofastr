# SEO: meta tags, Open Graph, JSON-LD, sitemap, robots, icons

GoFastr emits `<head>` metadata, Open Graph, Twitter cards, JSON-LD, `/sitemap.xml`, `/robots.txt`, and app icons from typed Go options and screen interfaces — HTML-escaped and URL-scheme-validated automatically.

## Sitewide defaults

```go
host := uihost.New(site,
	uihost.WithDescription("Freight visibility for mid-market shippers."),
	uihost.WithOpenGraph(uihost.OG{Title: "Freightline", Image: "https://freightline.example/og.png", Type: "website"}),
	uihost.WithTwitterCard(uihost.TwitterCard{Card: "summary_large_image", Site: "@freightline"}),
	uihost.WithSitemap(uihost.SitemapConfig{BaseURL: "https://freightline.example", AutoCanonical: true}),
	uihost.WithRobots(uihost.RobotsConfig{Disallow: []string{"/__gofastr/"}}),
	uihost.WithAppIcons(image.AppIcons(logoPNG)), // serves 32/180/192/512px PNGs, /favicon.ico, and PWA icons
)
```

`WithOpenGraph` and `WithTwitterCard` set defaults for every page, and each page fills in its own. `og:` and `twitter:` tags written through `WithHeadHTML` are defaults too, and win over the typed options. When a page carries any `og:` tag but sets no `og:title`, its `og:title` is its `<title>` ("Security — Freightline"), so a shared link names the page it points at, error pages included; the site-wide title is left for untitled pages, which show the app's name when there is none. An `og:title` from the page's own `ScreenSEO` wins, over one in its own `HeadHTML` too, and either beats the title an article takes from its headline. Likewise, when a page carries any `og:` tag but sets no `og:description`, its own `<meta name="description">` becomes its `og:description` and the site-wide one stays out. A page with no description keeps the site-wide `og:description`, or a copy of the `WithDescription` default when there is none. Discord and Slack read only `og:description` once a page has Open Graph tags, so without it a shared link unfurls with a title and no text. X reads the `og:` tag when there is no `twitter:` one, so a page with its own title, description or image also drops the site-wide `twitter:` value for it. The reverse does not hold: a page that sets only a `twitter:image` keeps the site-wide `og:image`. A host with `twitter:` tags and no `og:` tags gets no `og:` tag; each page's own title and description go into `twitter:title` and `twitter:description` by the same rules. Size the `og:image` at 1200×630, the ratio link previews crop to.

Other options: `WithRobotsMeta("noindex")` (staging), `WithFavicon`, `WithThemeColor`, `WithPreconnect`, `WithFontPreload` (see [Theming](theming.md#self-hosting-web-fonts)).

## Per-screen metadata and Reader Mode

Implement individual interfaces (`ScreenTitle`, `ScreenDescription`, `ScreenCanonical`, `ScreenRobots`, `ScreenHreflangs`, `ScreenSchema`) or the combined `ScreenSEO(ctx) uihost.SEO` bundle on any screen component. Per-screen tags precede sitewide tags and replace the sitewide `<meta name="description">`, and each sitewide `og:` or `twitter:` tag whose property the page sets itself (an article's `og:type`, say) is left out, so a crawler reads one value. A page's `og:image` also drops the sitewide `og:image:width` and the like; an `og:image:alt` in the page's own `HeadHTML` stays beside the `og:image` its `ScreenSEO` sets. `ScreenTitle`, `ScreenDescription`, `ScreenSEO` and `ScreenSchema` can read the route's [resolvers](layouts.md) with `Key.Get(ctx)`, in the page and in its `llm.md`.

- **Open Graph (`uihost.OG`):** supports `Title`, `Description`, `Image`, `URL`, `Type`, `SiteName` (`og:site_name`), `Locale` (`og:locale`), and `Article *OGArticle` (`article:published_time`, `article:modified_time`, `article:author`, and repeatable `article:tag`), HTML-escaped and participating in per-page override and deduplication.
- **Typed JSON-LD (`core-ui/seo`):** `NewArticle`, `NewBlogPosting`, `NewBreadcrumbList`, `NewFAQPage`, `NewOrganization`, `NewPerson` (including `JobTitle`, `Email`, `Description`, `Image`, `SameAs`), `NewService`, `NewProfessionalService`, `NewSoftwareApplication`, `NewWebSite`, `NewWebPage`, `NewCollectionPage`, `NewAboutPage`, `NewContactPage`, `NewWebApplication`, `NewProduct`/`Offer` — rendered as `<script type="application/ld+json">` with URL scrubbing (including `SameAs` slices) and `</` neutralization. `seo.Render` skips nil `Thing` entries, including typed-nil pointers.
- **Browser Reader Mode:** register a screen with `app.AsArticle()` (or implement `ScreenArticle() app.ArticleMeta` for author, date, and cover image) to wrap content in `<article>`, emit `Article` JSON-LD (skipped when the screen already supplies `seo.Article` or `seo.BlogPosting`), and set `og:type=article`.
- **Page titles:** `<title>` appends ` — <AppName>` automatically unless already suffixed.
- **Per-screen `llm.md`:** when `uihost.WithPublicLLMMD` is on, each route's `/llm.md` mirrors the exact same resolved SEO metadata as YAML front-matter.

## Sitemap, robots, and icons

- **`WithSitemap`:** lists every registered route (expanding dynamic routes via `StaticPathsProvider` and per-locale routes under `WithLocalePrefixes`), skips screens blocked/redirected for anonymous visitors, splits automatically into `/sitemap/<n>.xml` indexes past 50,000 URLs / 50 MiB, and writes directly to static exports (`gofastr export`).
- **`WithRobots`:** serves `/robots.txt` with `Sitemap:` derived from `SitemapConfig.BaseURL` (and AI crawler rules when `WithAgentReady` is enabled). With `framework.WithARD` or `framework.WithRSL` it also gets an `Agentmap:` or `License:` line (see [Agent-ready](agent-ready.md)); set `RobotsConfig.AgentmapURL` or `LicenseURL` to write a different address.
- **`WithAppIcons(icons)`:** serves pre-rendered 32/180/192/512px PNGs, `/favicon.ico`, and default PWA icons without linking `framework/image`. To derive all four sizes from one PNG/JPEG (respecting JPEG EXIF orientation and center-cropping to square), pass `image.AppIcons(source)` directly, or call `icons, err := image.DeriveAppIcons(source)`, check `err`, and pass `icons` to `uihost.WithAppIcons(icons)`. Need a quick placeholder? Generate one with `image.NewGradient(512, 512, "#4338CA", "#0E7C86")`.

Turn missing SEO metadata into boot failures with `uihost.WithStrict()` (see [Strict mode](strict-mode.md)).

Set `SitemapConfig.AutoCanonical` to generate a different canonical for
each route from its concrete path and `BaseURL`, including any static
deployment prefix. An explicit screen canonical takes precedence.
Excluded prefixes get no automatic canonical. Use a single canonical
source on each page.

## Browser audit

Run the full check from your app directory with Chrome installed.

```sh
gofastr verify
```

The command builds a fresh preview unless you set `GOFASTR_SEO_URL`.
When you set that variable, verify the server runs your latest code.
It runs axe after measuring each page so the scan cannot inflate the
timings. The focused `gofastr audit seo --url <origin>` command is
available for inspecting a specific server. It also runs axe in both color schemes
so the shared audit keeps current accessibility results.

The audit uses signed-out Chrome. It waits for the page to render and
checks its head, HTTP response and crawl policy. Each finding identifies
one page. Deferring it leaves other pages and checks in force.

| Rule | Evidence |
|---|---|
| `GOFASTR2101` · `seo/missing-title` | One non-empty title |
| `GOFASTR2102` · `seo/missing-description` | A non-empty meta description |
| `GOFASTR2103` · `seo/missing-canonical` | One absolute HTTP(S) canonical matching the page path and sitemap origin when available |
| `GOFASTR2104` · `seo/missing-sitemap` | The page appears in a URL set, including parts of a sitemap index |
| `GOFASTR2105` · `seo/missing-robots` | Readable robots.txt with a crawler group and allow or disallow rule. Each Sitemap directive is an absolute `http` or `https` URL. One on the site's own host at `/sitemap.xml` uses the site's exact origin with no query. A sitemap on another host is accepted, but not one on `localhost` or a loopback address unless that is the site's origin |
| `GOFASTR2106` · `seo/indexing-conflict` | Listed URLs allow crawling and have no noindex directive in robots or googlebot meta tags or the X-Robots-Tag header |
| `GOFASTR2107` · `seo/unreachable` | Advertised URLs serve HTML directly to an anonymous visitor |
| `GOFASTR2108` · `seo/audit-required` | A current audit exists for a detected screen app |

A page that does not load, never becomes ready or cannot be scanned is
reported as `GOFASTR2107` and the other pages are still checked. The audit
stops only when Chrome itself is lost. An audit that was interrupted counts
as missing (`GOFASTR2108`) until the next full run.

The first six checks and the Core Web Vitals below support
[deferrals](contracts.md#deferring-work-until-production).
A redirect, failed visit or missing audit cannot resolve a deferral.
An unlisted page explicitly excluded from indexing does not need a
description, canonical or sitemap entry. Exclusion leaves any existing
deferrals for those checks unverified.

### Core Web Vitals

Every public HTML page, including a `noindex` page, gets one lab visit in
a foreground Chrome tab with the HTTP cache disabled. A value above the
limit or a missing measurement is an **error**. A value exactly at the
limit passes.

| Rule | Metric | Maximum |
|---|---|---|
| `GOFASTR2109` · `seo/slow-lcp` | Largest Contentful Paint (LCP) | 2,500 ms |
| `GOFASTR2110` · `seo/high-cls` | Cumulative Layout Shift (CLS) | 0.1 |
| `GOFASTR2111` · `seo/slow-inp` | Interaction to Next Paint (INP) keyboard sample | 200 ms |

Chrome observes the main document from navigation until at least three
seconds after navigation and half a second after the page is ready. The
audit measures the largest paint before input and the highest layout
shift session score, excluding recent input. It sends one Tab keypress
and reads the keyboard interaction duration from Chrome's Event Timing
API. `gofastr audit seo --json` includes `pages[].vitals` with `lcpMs`, `cls` and `inpMs`.

These lab checks catch regressions on the audit machine. Real-user Core
Web Vitals use the 75th percentile across visits. Device speed, networks,
later layout changes and interactions beyond the Tab key can give
different results.

```sh
gofastr defer seo/slow-lcp --route /pricing --reason "Smaller hero image pending"
```

Only that page's LCP is deferred. Production still blocks until a new
audit measures a passing value. Rerun audits saved before these checks
were added to collect the required timings.

Each navigation starts in a fresh browser context. A login cookie or
local storage from another page cannot make a protected page appear
public. The audit checks both the default crawler policy and rules for
Googlebot. Links to file attachments do not add public HTML pages.

### How pages are discovered

The local dev server lists public screen paths to loopback clients,
including locales and concrete dynamic pages from `StaticPaths`. It
applies the anonymous page policy independently of sitemap exclusions.
Other servers use the sitemap, root, detected screen registrations
and browser route manifest. The audit also follows same-origin page
links, adds deferred URLs and accepts extra paths with
`--pages /posts/first,/posts/second`. Sitemap URLs are visited on the
supplied origin even when they name the production domain. Query variants
are outside the path-based audit. Supply `StaticPaths` or extra paths for
unlinked dynamic pages that cannot be discovered. The local inventory
reports a count of dynamic routes without concrete instances.

### Verification and production

Set `APP_BASE_URL` to the public origin (for example, `https://writing.example`)
before running `gofastr verify` with the starter app. Use the same value
when serving production. If you supply your own canonical URLs, use the
public origin there too. An automatic local preview can use a loopback
canonical while you work. That URL cannot resolve a canonical deferral
or pass an explicit audit or production contract check.

The latest scan replaces `.gofastr/seo-coverage.json`. Version 4 records page
paths, check results and whether the canonical points to loopback.
When GoFastr selects a main package, the optional `package` field records
its directory relative to the project root. A build for a different package
requires a fresh audit. Nested builds also reject scans without a package.
Use the same `--pkg` for verification and build. The browser audit and
deferrals use `contracts.SEOPagePath` to preserve escaped path separators.
Run `gofastr verify` to refresh older results. The fingerprint follows HTML file links inside the project.
For linked assets that the temporary preview cannot copy, run the app
and supply its URL with `GOFASTR_SEO_URL`. Changes to discovered non-test Go, CSS, HTML,
JavaScript, sitemap.xml or robots.txt files invalidate the scan. Content stored in a database,
deployment settings and external templates can change independently.
For CI, run the current app with its public origin configured and set `GOFASTR_SEO_URL` to refresh the
evidence on each verification or build.

```sh
export GOFASTR_SEO_URL=http://localhost:8080
gofastr verify
gofastr build
```

Without the variable, full app verification refreshes the results automatically.
Source-only runs and builds read saved results. Explicit SEO verification and the production contract
gate require current evidence. API-only projects with no screens,
audit or SEO deferrals need no browser. A resolved entry allows the
build immediately. `--clean` removes verified entries from settings.
These checks leave `uihost.WithStrict()` boot validation in force.

## Common mistakes

- **Setting sitewide `WithCanonicalURL`:** declares the homepage canonical for every page; use per-screen `ScreenCanonical` instead.
- **Setting a sitewide `OG.URL`:** names the homepage as every page's `og:url`, so a shared link to any page unfurls as the homepage. Leave it empty, or set `og:url` per screen through `ScreenSEO`.
- **Forgetting `StaticPathsProvider` on dynamic routes (`/posts/:slug`):** dynamic screens disappear from `/sitemap.xml` and static exports without it.
- **Expecting per-screen `SEO.Robots` to override sitewide `WithRobotsMeta("noindex")`:** both emit and crawlers apply the stricter directive; drop `WithRobotsMeta` in production.
- **Injecting `<script>` / JSON-LD via `WithHeadHTML`:** `WithHeadHTML` scrubs active tags (`<script>`, `<style>`, `<iframe>`, `on*=`); use `core-ui/seo` and `ScreenSchema`.
- **Declaring `PWAConfig.Icons` and expecting `WithAppIcons` to merge:** explicit manifest icons win wholesale.
