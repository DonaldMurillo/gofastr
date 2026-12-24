# SEO: meta tags, Open Graph, JSON-LD, sitemap, robots, icons

GoFastr emits `<head>` metadata, Open Graph, Twitter cards, JSON-LD, `/sitemap.xml`, `/robots.txt`, and app icons from typed Go options and screen interfaces — HTML-escaped and URL-scheme-validated automatically.

## Sitewide defaults

```go
host := uihost.New(site,
	uihost.WithDescription("Freight visibility for mid-market shippers."),
	uihost.WithOpenGraph(uihost.OG{Title: "Freightline", Image: "https://freightline.example/og.png", Type: "website"}),
	uihost.WithTwitterCard(uihost.TwitterCard{Card: "summary_large_image", Site: "@freightline"}),
	uihost.WithSitemap(uihost.SitemapConfig{BaseURL: "https://freightline.example"}),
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
- **`WithRobots`:** serves `/robots.txt` with `Sitemap:` derived from `SitemapConfig.BaseURL` (and AI crawler rules when `WithAgentReady` is enabled).
- **`WithAppIcons(icons)`:** serves pre-rendered 32/180/192/512px PNGs, `/favicon.ico`, and default PWA icons without linking `framework/image`. To derive all four sizes from one PNG/JPEG (respecting JPEG EXIF orientation and center-cropping to square), pass `image.AppIcons(source)` directly, or call `icons, err := image.DeriveAppIcons(source)`, check `err`, and pass `icons` to `uihost.WithAppIcons(icons)`. Need a quick placeholder? Generate one with `image.NewGradient(512, 512, "#4338CA", "#0E7C86")`.

Turn missing SEO metadata into boot failures with `uihost.WithStrict()` (see [Strict mode](strict-mode.md)).

## Common mistakes

- **Setting sitewide `WithCanonicalURL`:** declares the homepage canonical for every page; use per-screen `ScreenCanonical` instead.
- **Setting a sitewide `OG.URL`:** names the homepage as every page's `og:url`, so a shared link to any page unfurls as the homepage. Leave it empty, or set `og:url` per screen through `ScreenSEO`.
- **Forgetting `StaticPathsProvider` on dynamic routes (`/posts/:slug`):** dynamic screens disappear from `/sitemap.xml` and static exports without it.
- **Expecting per-screen `SEO.Robots` to override sitewide `WithRobotsMeta("noindex")`:** both emit and crawlers apply the stricter directive; drop `WithRobotsMeta` in production.
- **Injecting `<script>` / JSON-LD via `WithHeadHTML`:** `WithHeadHTML` scrubs active tags (`<script>`, `<style>`, `<iframe>`, `on*=`); use `core-ui/seo` and `ScreenSchema`.
- **Declaring `PWAConfig.Icons` and expecting `WithAppIcons` to merge:** explicit manifest icons win wholesale.
