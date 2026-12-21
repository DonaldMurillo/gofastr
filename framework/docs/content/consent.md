# Cookie consent (`battery/consent`)

`battery/consent` shows a cookie banner, saves the visitor's choice in a cookie set by your site, and loads gated scripts only for the categories the visitor granted. It has two modes:

- **`consent.NoticeOnly`** is for a site that sets only strictly necessary cookies (a session or CSRF cookie, no analytics, no ads). The banner says so, links the cookie policy and has one OK button. There is nothing to grant.
- **`consent.Consent`** is real opt-in for a site with optional cookies or scripts. The banner has Reject all and Accept all side by side, a "Choose cookies" disclosure with one box per category, and Save choices. Every optional category starts off.

The banner is a named region (`<section aria-labelledby>`), not a dialog: it takes no focus and traps nothing. Reject all comes first and looks the same as Accept all.

## Wiring

<!-- gofastr:compile
import (
	"context"

	coreapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)
var site = coreapp.NewApp("shop")
var policyHTML render.HTML
var analyticsJS = []byte("/* your analytics.js */")
-->
```go
import (
	"github.com/DonaldMurillo/gofastr/battery/consent"
	"github.com/DonaldMurillo/gofastr/framework"
)

func main() {
	cookies := consent.New(consent.Config{
		Mode:          consent.Consent,
		PolicyVersion: "2026-01",
		PolicyHref:    "/cookies",
		Categories: []consent.Category{
			{Name: "analytics", Label: "Analytics", Description: "Counts visits so we can see which pages help."},
		},
		Scripts: []consent.Script{{Category: "analytics", Name: "plausible", JS: analyticsJS}},
	})
	site.SetDefaultLayout(coreapp.NewLayout("main", coreapp.LayoutSpec{
		Areas: []coreapp.AreaSpec{{Name: "consent"}},
	}, func(ctx context.Context, l *coreapp.LayoutTree) render.HTML {
		return render.Join(l.RouteArea("consent", cookies.Banner), l.Primary(), cookies.SettingsLink(ctx))
	}))
	site.Register("/cookies", consent.SettingsScreen(cookies, policyHTML), nil)
	app := framework.NewApp().Mount(uihost.New(site))
	if err := app.Batteries.Register(cookies); err != nil {
		panic(err)
	}
}
```

- Mount `Banner` as a route area of the root layout, so it is on every page. Before a choice, it renders the banner. After one, it renders a `<script defer src>` for each script of a granted category, or nothing. The form names the page to come back to, and a [route area](layouts.md#route-areas-lroutearea) re-renders with every navigation, so that page is the one the visitor answered on.
- Mount `SettingsScreen(b, policy)` at `PolicyHref`. It shows your policy text and, in Consent mode, a settings form. `SettingsLink(ctx)` links it; put it in your footer.
- Read the choice on the server with `Choice(r)` or `Granted(r, "analytics")`. `Granted` panics on a category you did not declare.
- `OnChoice` runs on every saved choice, if you keep a consent log. The browser gets its answer first, so a slow log does not hold up the page.

`New` panics on an invalid config: NoticeOnly with categories or scripts, Consent with no categories, more than 32 categories, a script naming an undeclared category or declared twice, a category name outside `^[a-z][a-z0-9]{0,23}$` (or `necessary` / `none`), a `PolicyVersion` outside `^[a-z0-9-]{1,16}$`, a missing or unsafe `PolicyHref`, or a `MaxAge` outside 24 hours to 395 days.

## Storage

The choice lives in one cookie, `__Host-gofastr-consent` over HTTPS and `gofastr-consent` over plain HTTP (local development). Over HTTPS only the `__Host-` name is read. Behind a proxy that ends TLS, list the proxy in `AppConfig.TrustedProxies`, as for the CSRF cookie: without it the request counts as plain HTTP and the cookie is the unprefixed one without `Secure`. The cookie is `Path=/`, `HttpOnly`, `SameSite=Lax`, `Secure` over HTTPS, and lasts `MaxAge` (182 days by default).

The value is `1.<policy>.<issued unix time>.<grants>`: the format version, your `PolicyVersion`, when the choice was made, and the granted categories joined by `_` (or `none`). Notice mode stores `none`. `Choice(r)` reads no choice when the format or policy version differs, the choice is older than `MaxAge`, or it was issued more than five minutes in the future. Unknown categories in the cookie are dropped. If a browser sends several cookies with the name, the newest valid one counts, and of two saved in the same second the one that grants less.

The cookie is not signed. Editing it changes only the editor's own consent.

Change `PolicyVersion` when your cookies change. Every visitor is asked again.

## How a choice is saved

The banner is a plain form that posts to `consent.Path` (`/__gofastr/consent`) as a page load, with or without script: `choice=reject|accept|save|ack`, `grant.<category>=1` per ticked box and a hidden `return` path. The endpoint sets the cookie and redirects (`303`) to `return` if it is a safe same-origin path, or to `/` otherwise.

The page reloads once on purpose. If a visitor clicks Accept all and then Reject all, the browser drops the first request and the second one counts. A choice sent in the background could queue the Reject and lose it when the visitor moved to another page.

The endpoint is wrapped in `handler.RefuseCrossSite`, so a form post that names another site in `Sec-Fetch-Site` or `Origin` gets `403` and no cookie. Under `middleware.CSRF` the form also carries the masked `_csrf` field. Without that middleware, a browser too old to send `Sec-Fetch-Site` can post `Origin: null` from another site and be let through, because its own same-site forms look the same under the default `Referrer-Policy`.

A choice the mode does not offer (`ack` in Consent mode, `accept` in notice mode, anything else) is a `400`, a body over 16 KiB a `413` and a body that is not a urlencoded form a `415`. None of them sets a cookie.

## Gated scripts

Each `Script` is served same-origin from `/__gofastr/consent/<category>/<name>.js` with its content hash in the URL, so browsers cache it for good. Only the pages of a visitor who granted the category carry its tag. The default CSP allows it: same-origin, no inline script, no extra policy. The file itself is public, so keep secrets out of it.

A script runs once per page load. In-app navigation keeps the document, so a script that counts page views listens for [`gofastr:navigate`](runtime-contract.md) as well.

Write the script as a plain same-origin file. If it loads a vendor SDK, load the SDK through [`battery/relay`](relay.md) and follow the Trusted Types notes in [Analytics recipes](analytics-recipes.md).

## Withdrawing consent

The settings page is where a visitor changes or withdraws a choice. It posts the same fields and comes back to the settings page with `?saved=1`, which shows "Your choice is saved."

The form also posts `from`, the saved choice its boxes show. If the visitor changed the choice in another tab since, Save choices keeps nothing: the page comes back with `?saved=stale`, says so and shows the current choice. Otherwise a tab left open could bring back a grant the visitor had withdrawn. Reject all and Accept all are always kept, and so is a save from the banner: its boxes start off, so a ticked box is the visitor's own. The check covers choices the browser had already stored when it sent the save. If two tabs submit at the same moment, the answer that arrives last counts.

A script that already ran cannot be unloaded from the current page, so withdrawing consent takes effect on the next page load. The settings form's `303` redirect triggers that load. A second tab that is already open keeps its scripts until it loads a page.

## Static export

A static export has no endpoint to post to. `Banner` renders nothing during a static export (`uihost.IsStaticExport(ctx)`), and the settings screen renders the policy text without its form.

## Common mistakes

- **Loading analytics in a `<script>` tag or `RegisterExternalScript` "for now":** it runs before the visitor answers. Declare it as a `consent.Script` so it loads only after a grant.
- **Using Consent mode for a site with only necessary cookies:** `New` refuses Consent with no categories. Use `NoticeOnly`.
- **Changing what you track without bumping `PolicyVersion`:** old choices keep applying to the new cookies. Bump it to ask again.
- **Mounting `Banner` in a nested layout:** it only shows on that section's pages. Mount it in the root layout.
- **Calling `Banner` in static layout chrome instead of a route area:** in-app navigation does not re-render it, so the form returns to the first page the visitor opened.
- **Pre-ticking optional boxes or styling Accept all as the only primary button:** the components keep Reject all as easy to press as Accept all; don't style them differently.
