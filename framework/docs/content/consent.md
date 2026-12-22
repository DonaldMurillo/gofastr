# Cookie consent (`battery/consent`)

`battery/consent` shows a cookie banner, saves the visitor's choice in a cookie set by your site, and loads gated scripts only for the categories the visitor granted. It has two modes:

- **`consent.NoticeOnly`** is for a site that sets only strictly necessary cookies (a session or CSRF cookie, no analytics, no ads). The banner says so, links the cookie policy and has one OK button. There is nothing to grant.
- **`consent.Consent`** is real opt-in for a site with optional cookies or scripts. The banner has Reject all and Accept all side by side, a "Choose cookies" disclosure with one box per category, and Save choices. Every optional category starts off.

The banner is a named region (`<section aria-labelledby>`), not a dialog: it takes no focus and traps nothing. Reject all comes first and looks the same as Accept all.

## Wiring

<!-- gofastr:compile
-->
```go
package main

import (
	"context"
	"log"

	"github.com/DonaldMurillo/gofastr/battery/consent"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

func main() {
	cookies := consent.New(consent.Config{
		PolicyVersion: "2026-01",
		PolicyHref:    "/cookies",
		Categories: []consent.Category{{
			Name:        "analytics",
			Label:       "Analytics",
			Description: "Counts visits so we can see which pages help.",
			Cookies:     []string{"visits"},
		}},
		Scripts: []consent.Script{{
			Category: "analytics",
			Name:     "visits",
			JS:       []byte(`document.cookie = "visits=1; path=/; max-age=86400";`),
		}},
	})

	site := app.NewApp("Shop")
	site.SetDefaultLayout(app.NewLayout("main", app.LayoutSpec{
		Areas: []app.AreaSpec{{Name: "consent"}},
	}, func(ctx context.Context, l *app.LayoutTree) render.HTML {
		return render.Join(l.RouteArea("consent", cookies.Banner), l.Primary(), cookies.SettingsLink(ctx))
	}))
	home := ui.PageHeader(ui.PageHeaderConfig{Title: "Shop"})
	policy := render.Tag("p", nil, render.Text("We set one cookie that counts visits."))
	site.Register("/", app.NewStaticComponent(home), nil)
	site.Register("/cookies", consent.SettingsScreen(cookies, policy), nil)

	fw := framework.NewApp().Mount(uihost.New(site))
	if err := fw.Batteries.Register(cookies); err != nil {
		log.Fatal(err)
	}
	log.Fatal(fw.Start(":8080"))
}
```

- Mount `Banner` as a route area of the root layout, so it is on every page. Before a choice, it renders the banner. After one, it renders a `<script defer src>` for each script of a granted category, or nothing. The form names the page to come back to, and a [route area](layouts.md#route-areas-lroutearea) re-renders with every navigation, so that page is the one the visitor answered on.
- Mount `SettingsScreen(b, policy)` at `PolicyHref`. It shows your policy text and, in Consent mode, a settings form. In Consent mode the banner stays off that page, so there is one set of buttons. A `NoticeOnly` notice still shows there until the visitor presses OK. `SettingsLink(ctx)` links it; put it in your footer.
- Read the choice on the server with `Choice(r)` or `Granted(r, "analytics")`. `Granted` panics on a category you did not declare.
- `OnChoice` runs on every saved choice, if you keep a consent log. The answer is sent first, so a slow log does not hold up the page. It says what the visitor asked for, not what the browser kept: the connection can drop, or the browser can refuse the cookie. Its context ends after 30 seconds, so pass it to your store. If the process stops between the answer and `OnChoice`, that choice is missing from the log. Decide what to load from `Choice(r)`, never from the log.

## Options

`consent.Config`:

| Field | Required | Default | What it does |
|---|---|---|---|
| `Mode` | no | `Consent` | `Consent` asks before optional cookies. `NoticeOnly` shows a notice and takes no categories or scripts. |
| `PolicyVersion` | yes | | Matches `^[a-z0-9-]{1,16}$`. Change it to ask every visitor again. |
| `PolicyHref` | yes | | The cookie policy page: a path starting with `/`, or a full `http(s)` address. |
| `NecessaryDescription` | no | none | The help text under the locked "Strictly necessary" box. |
| `Categories` | in Consent mode | none | What a visitor grants or refuses. At most 32. |
| `Scripts` | no | none | Scripts that load only after a grant. |
| `MaxAge` | no | 182 days | How long a choice lasts, from 24 hours to 395 days. |
| `OnChoice` | no | none | `func(context.Context, consent.Choice)`, called after each saved choice. |

`consent.Category`:

| Field | Required | What it does |
|---|---|---|
| `Name` | yes | Matches `^[a-z][a-z0-9]{0,23}$`, unique, and not `necessary` or `none`. |
| `Label` | yes | The name beside the box. |
| `Description` | no | The help text under it. |
| `Cookies` | no | Names of the cookies the category's scripts set. A `*` at the end matches any ending, as in `_ga_*`; a `*` anywhere else is refused. [Withdrawing consent](#withdrawing-consent) deletes them. |

`consent.Script`:

| Field | Required | What it does |
|---|---|---|
| `Category` | yes | A declared category name. |
| `Name` | yes | Matches `^[a-z][a-z0-9-]{0,31}$`, unique in its category. Part of the URL. |
| `JS` | yes | The script's source. |

`New` panics on an invalid config: NoticeOnly with categories or scripts, Consent with no categories, more than 32 categories, a script naming an undeclared category or declared twice, a category name outside `^[a-z][a-z0-9]{0,23}$` (or `necessary` / `none`), a `PolicyVersion` outside `^[a-z0-9-]{1,16}$`, a missing, unsafe or relative `PolicyHref`, a `MaxAge` outside 24 hours to 395 days, or a `Cookies` entry that is not a cookie name or would match a cookie GoFastr sets: names starting `gofastr`, `__gofastr` or `__Host-`, and `session_id`, `auth_csrf` and `csrf_token`. If you renamed the session or CSRF cookie, `New` cannot know its name, so keep it out of `Cookies`.

## Storage

The choice lives in one cookie, `__Host-gofastr-consent` over HTTPS and `gofastr-consent` over plain HTTP (local development). Over HTTPS only the `__Host-` name is read. Behind a proxy that ends TLS, list the proxy in `AppConfig.TrustedProxies`, as for the CSRF cookie: without it the request counts as plain HTTP and the cookie is the unprefixed one without `Secure`. The cookie is `Path=/`, `HttpOnly`, `SameSite=Lax`, `Secure` over HTTPS, and lasts `MaxAge` (182 days by default).

The value is `1.<policy>.<issued unix time>.<grants>`: the format version, your `PolicyVersion`, when the choice was made, and the granted categories joined by `_` (or `none`). Notice mode stores `none`. `Choice(r)` reads no choice when the format or policy version differs, the choice is older than `MaxAge`, or it was issued more than five minutes in the future. Unknown categories in the cookie are dropped. If a browser sends several cookies with the name, the newest valid one counts, and of two saved in the same second the one that grants less.

The cookie is not signed. Editing it changes only the editor's own consent.

Change `PolicyVersion` when your cookies change. Every visitor is asked again.

## How a choice is saved

The banner is a plain form that posts to `consent.Path` (`/__gofastr/consent`) as a page load, with or without script: `choice=reject|accept|save|ack`, `grant.<category>=1` per ticked box, a hidden `return` path and the `policy` version the form shows. The endpoint sets the cookie and redirects (`303`) to `return` if it is a safe same-origin path, or to `/` otherwise.

A form grants only what it showed. If you change `PolicyVersion` while a visitor has the page open, their Accept all, or a save with a box ticked, is not kept: the page comes back and asks again under the new policy. A refusal is always kept. If you build a form of your own for this endpoint, post `policy` too.

Pressing Enter on a category's box presses Save choices.

The page reloads once on purpose. If a visitor clicks Accept all and then Reject all, the browser drops the first request and the second one counts. A choice sent in the background could queue the Reject and lose it when the visitor moved to another page.

The endpoint is wrapped in `handler.RefuseCrossSite`, so a form post that names another site in `Sec-Fetch-Site` or `Origin` gets `403` and no cookie. Under `middleware.CSRF` the form also carries the masked `_csrf` field. Without that middleware, a browser too old to send `Sec-Fetch-Site` can post `Origin: null` from another site and be let through, because its own same-site forms look the same under the default `Referrer-Policy`.

A choice the mode does not offer (`ack` in Consent mode, `accept` in notice mode, anything else) is a `400`, a body over 16 KiB a `413` and a body that is not a urlencoded form a `415`. None of them sets a cookie.

## Gated scripts

Each `Script` is served same-origin from `/__gofastr/consent/<category>/<name>.js` with its content hash in the URL, so browsers cache it for good. Only the pages of a visitor who granted the category carry its tag. The default CSP allows it: same-origin, no inline script, no extra policy. The file itself is public, so keep secrets out of it.

A script runs once per page load. In-app navigation keeps the document, so a script that counts page views listens for [`gofastr:navigate`](runtime-contract.md) as well.

The script's URL carries a hash of its content. A server answers only the hash it holds and sends a `404` for any other, so during a deploy a page never runs a version of the script its visitor was not asked about. That page goes without the script until the next full page load.

Write the script as a plain same-origin file. If it loads a vendor SDK, load the SDK through [`battery/relay`](relay.md) and follow the Trusted Types notes in [Analytics recipes](analytics-recipes.md).

## Withdrawing consent

The settings page is where a visitor changes or withdraws a choice. It posts the same fields and comes back to the settings page with `?saved=1`. The page then says "Your choice is saved.", or that it was not when the request carries no choice, as when the browser blocks cookies.

The form also posts `from`, the saved choice its boxes show. If the visitor changed the choice in another tab since, under the same policy, Save choices keeps nothing: the page comes back with `?saved=stale`, says it was out of date and shows the current choice. Otherwise a tab left open could bring back a grant the visitor had withdrawn. Reject all and Accept all are kept whatever was chosen since, and so is a save from the banner: its boxes start off, so a ticked box is the visitor's own. The check covers choices the browser had already stored when it sent the save. If two tabs submit at the same moment, the answer that arrives last counts.

Refusing a category deletes the cookies it lists in `Cookies`, unless a granted category lists them too. The answer expires each one for the current host and its parent domains, partitioned (`Partitioned`) or not, because the request does not say how the script set it. It cannot reach a cookie set with a `Path` other than `/`, one on another company's domain, or anything in `localStorage`. List every cookie your scripts set: without `Cookies`, refusing stops the script but leaves its old cookies in the browser.

These deletions take at most 8 KiB of the answer. At `www.example.com` over HTTPS that is about 14 to 19 cookies, fewer when their names or the host are long. The rest are deleted when the visitor saves a choice again, apart from one whose own deletions do not fit, because its name is very long or the host has more than about 20 labels. A proxy may allow less for all response headers: nginx starts at 4 or 8 KiB, set by `proxy_buffer_size`, and answers `502` when they do not fit. If your categories name many cookies, raise that limit.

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
