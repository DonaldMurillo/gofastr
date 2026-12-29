# Shared pages and CDNs

A page that looks the same to everyone, such as a blog post, a product or a
docs page, can be rendered once and kept. Mark its screen with `app.Shared`.
The server renders it the first time someone asks, answers everyone else from
memory, and drops the copy when the data it shows changes. Add a CDN and the
CDN keeps the page too, until the server tells it to drop it.

```go
site.Register("/blog/:slug", &PostScreen{}, layout,
	app.Shared(app.SharedPage{Entities: []string{"posts"}}))
```

Saving a post through its CRUD routes, the admin or `CrudHandler` drops the
pages that show posts before the save is answered. The person who saved sees the
new page on their next request, and so does everyone else on that server.

These writes do the same:

- the repositories `gofastr generate app` writes
- `UpdateAll` and `DeleteAll` on a typed query, which drop every page that shows the
  entity
- a delete that the database carries on to other rows. With `CASCADE` or `SET NULL`,
  every page that shows the child entity goes as well. For an entity with soft delete
  that happens at the purge, since the delete before it leaves the row in place.
- `App.EraseUserData` and `App.ImportData`, which drop every shared page and have the
  CDN drop them all

## A shared page is public

One copy goes to every visitor, signed in or not. Nothing on it may depend on
who asks:

- `Load` and `Render` see no user, session, cookie, header or CSRF token. They
  see the path, the locale, the query parameters you list, and the app's own
  database (`framework.DBFromContext`) and [feature flags](feature-flags.md), which
  are evaluated for nobody in particular.
- A screen with a policy cannot be shared. `Mount` panics.
- The page itself sets no cookie. A script on it, `/__gofastr/visitor.js`, asks
  `GET /__gofastr/visitor` for the session, the CSRF token and the stream address
  the first time the page needs one: before an RPC, before a form posts, or at
  once when the page takes pushes. A page someone only reads never asks, and its
  toasts still work.

Load what belongs to one visitor, such as a name in the header or a cart count,
into the page afterwards. Use an RPC or a [poll](reactivity.md).

Nothing else a middleware puts on the request is there. Give the screen what it
needs in a field, or add a value that is the same for everyone:

<!-- gofastr:compile
import "context"
import "github.com/DonaldMurillo/gofastr/framework/uihost"
type regionKey struct{}
var host *uihost.UIHost
-->
```go
host.AddSharedContext(func(ctx context.Context) context.Context {
	return context.WithValue(ctx, regionKey{}, "eu")
})
```

A screen that fails without its visitor is not shared. The server logs why, once,
and renders the page for each visitor. `Load` then sees that visitor, on a full
load and after a click on a link alike.

If your app turns visitors away in a middleware instead of a policy, do not share
the pages behind it. The CDN never runs your middleware.

## Options

`app.SharedPage`:

| Field | What it does | Default |
|---|---|---|
| `Entities` | Entities whose rows the page shows. A write to one drops the page. The app does not start when a name is not a registered entity. | none |
| `Tags` | Names for everything else the page shows. You drop them with `BustPages`. | none |
| `Query` | Query parameters the page reads. Each set of values is a copy of its own. The render sees no other parameter, so `?utm_source=` adds no copies. | none |
| `MaxAge` | How long a server answers with a copy that nothing dropped. | 5 minutes |

`uihost.PageCDNConfig`, for `uihost.WithPageCDN`:

| Field | What it does | Default |
|---|---|---|
| `CDN` | The CDN to tag pages for and purge. | required |
| `MaxAge` | How long the CDN keeps a page when no purge reaches it (`s-maxage`). At least a second. | 1 hour |

A `MaxAge` you set on the `SharedPage` limits the CDN too: it keeps the page for the
shorter of the two times.

Each server keeps up to 64 MiB of pages and drops the least recently used first.
Each locale, host name and scheme gets a copy of its own.

## Drop only the page that changed

A page that lists `posts` goes when any post changes. That suits a list. For the
page of one post, name the row in `Load`:

```go
func (s *PostScreen) Load(ctx context.Context) error {
	post, err := s.Posts.BySlug(ctx, s.slug)
	if err != nil {
		return app.ErrNotFound
	}
	app.TagPage(ctx, "posts:"+post.ID)
	s.post = post
	return nil
}
```

Now a write to another post leaves this page alone. The part before the colon must
be a name from `Entities` or `Tags`, and the part after it is the row's id. A page
with more than 1000 tags is dropped by any write to the entities it names.

## Data written another way

Raw SQL, an import job of your own or a value from another service changes nothing
the CRUD layer can see. Neither does a write through a handler you build with
`framework.NewCrudHandler`, which knows no app: get one from `app.CrudHandler`
instead. For the rest, say so yourself:

```go
if err := host.BustPages(ctx, "posts"); err != nil { // every page that shows posts
	return err
}
_ = host.BustPages(ctx, "posts:42") // only what shows row 42, and the lists
_ = host.BustAllPages(ctx)          // every shared page
```

Called inside `App.InTx`, it runs after the commit, and not at all after a
rollback. A savepoint that rolls back drops nothing either. `BustPages` returns an
error for a name no shared screen lists. A feature flag that changes drops no page
either, so call `BustAllPages` when one does.

### In a transaction of your own

The drop has to wait for the commit, so the transaction needs a commit queue.
`App.InTx` has one. A `*sql.Tx` you put in the context with `db.WithTx` has none: a
CRUD write to an entity that a shared page shows then fails with
`uihost.ErrBustNeedsCommitQueue`, and so does `BustPages`. Use `App.InTx`, or
`db.WithTxQueue` and `RunAfterCommit` as in
[Hooks and transactions](hooks-and-transactions.md). Writes to other entities work as
before.

## Put a CDN in front

`battery/cdn` has Cloudflare and Fastly.

<!-- gofastr:compile
import "os"
import "github.com/DonaldMurillo/gofastr/battery/cdn"
import "github.com/DonaldMurillo/gofastr/core-ui/app"
import "github.com/DonaldMurillo/gofastr/framework/uihost"
var site *app.App
-->
```go
host := uihost.New(site, uihost.WithPageCDN(uihost.PageCDNConfig{
	CDN: cdn.Cloudflare(os.Getenv("CLOUDFLARE_ZONE_ID"), os.Getenv("CLOUDFLARE_API_TOKEN")),
}))
_ = host
```

Nothing is uploaded. The CDN asks your server for a page it does not have, keeps
the answer, and answers the next visitors itself. When a page changes, the server
calls the CDN's purge API with the page's tags. The save does not wait for that
call.

| CDN | Credentials | Tag header |
|---|---|---|
| `cdn.Cloudflare(zoneID, apiToken)` | an API token with the zone's Cache Purge permission | `Cache-Tag` |
| `cdn.Fastly(serviceID, apiToken)` | an API token with the `purge_select` scope | `Surrogate-Key` |

**Cloudflare caches no HTML until you tell it to.** Add a cache rule for the site
that makes requests eligible for cache and sets the edge TTL to use the origin's
`Cache-Control` header, and to bypass the cache when there is none. Pages that are
not shared answer `private` or `no-store`, so the rule can cover the whole site.

Both take `cdn.WithHTTPClient(client)` for a proxy or a transport of your own. The
battery works on a copy of that client. It never follows a redirect, because the
request carries the API token, and it gives up after 15 seconds unless the client has
a timeout.

**Put the tenant in the host name or the path.** A CDN looks a page up by its address.
If your app reads the [tenant](multi-tenant.md) from a cookie or a header, a visitor
without one fills the CDN with the page for no tenant, and it hands that page to every
tenant's visitors. An app that cannot change this can send `Vary: Cookie` from the
middleware that reads the tenant, which keeps those pages off the CDN.

For another CDN, write a type with two methods:

```go
type PageCDN interface {
	TagHeader(tags []string) (name, value string)
	Purge(ctx context.Context, tags []string) error // at most uihost.MaxPurgeTags
}
```

What the server does with it:

- It gathers purges for 50 ms, sends up to 100 tags in a call, and repeats a call
  until it succeeds. An error with a `RetryAfter() time.Duration` method sets the
  wait.
- It sends each purge again five seconds later. A page that was already on its way
  to the CDN can arrive after the first purge.
- While purges fail, new pages leave with an `s-maxage` of at most 60 seconds.
- It purges every page when the app starts and when it stops, because a new build
  can render them differently. The purge at the stop comes after the queues and crons
  have finished, so their last writes are in it.
- Purges wait in memory. If a server dies before it sends one, the CDN can keep the
  old page until the next start, or until `MaxAge`.

A page is not given to the CDN when it sets a cookie, names one origin in its CORS
headers, varies by a header such as `Cookie` or `Accept-Language`, or when a
middleware set `Cache-Control` to `private` or `no-store`. The server logs which
and why. It still answers that page from memory. Use
[locale paths](i18n.md) such as `/de/blog` when pages differ by language.

## More than one server

The servers tell each other through the app's fanout:

```go
app := framework.NewApp(framework.WithDB(db),
	framework.WithFanout(fanout.NewPostgres(dsn, db)))
```

The server that took the write is never behind. Another server drops its copy when
the message arrives. A lost message leaves the old page there until
`SharedPage.MaxAge`. Without a fanout, every other server is
behind by up to `MaxAge` after each write, and the app logs a warning when the
[deploy shape](deploy.md#deploy-shape-check-the-setup-against-the-host) says there
is more than one.

## When a shared screen is not shared

The server renders the page for each visitor instead, and logs the reason once,
when the page holds something made for one visitor:

- [live data](live-data.md), whose address is signed for one visitor
- presence topics
- a form value made anew for each render (`data-hui-carry="new"`)
- a tag from `TagPage` that the `SharedPage` does not list
- a Content-Security-Policy that takes no hash for the styles the page inlines

It also renders one page per visitor, with nothing in the log, for a request with
a [tenant](multi-tenant.md), for an [embed](embed.md), for a link that opens a
widget, and for an answer other than 200. A failed render is never kept.

Static export writes the same files as before. It does not use this.

## Common mistakes

- **Reading the user in a shared screen.** `handler.GetUser(ctx)` finds nobody, for
  signed-in readers too. Load that part with an RPC, or do not share the screen.
- **Writing with raw SQL and expecting the page to change.** Call `BustPages`. The
  same goes for rows a database trigger changes.
- **Leaving an entity out of `Entities`.** A post page that shows the author's name
  needs `authors` too, or a renamed author stays wrong until `MaxAge`.
- **Relying on a form without JavaScript.** With the CSRF middleware on, a form on a
  shared page gets its token from the visitor script. Without scripts the post
  answers 403. Put a form that has to work without them on a page that is not
  shared.
- **Caching HTML at the CDN by a rule that ignores `Cache-Control`.** That keeps
  private pages as well.
