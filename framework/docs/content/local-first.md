# Local-first apps (`battery/localfirst`, experimental)

> **Experimental:** the API of `battery/localfirst`, the tables it keeps and what the browser and the server send each other may change in any release. Pin the version you build with.

`battery/localfirst` keeps a copy of your app and of the signed-in person's rows in their browser. Pages open and edits save there, with or without a connection. The copy sends its changes to your server and fetches everybody else's.

Your server is the ordinary build of the app. The copy is the same `main.go`, built with [`gofastr build --target=browser`](wasm.md), so pages, forms, validation, hooks and access rules are written once.

The browser build it needs is [experimental and not supported yet](wasm.md), so do not depend on a local-first app for live use.

## A whole app

```go
package main

import (
	"context"
	"database/sql"
	"os"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/battery/localfirst"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/entityui"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

type page struct {
	component.ContextOnly
	draw func(ctx context.Context, id string) render.HTML
	id   string
}

func (p *page) SetParams(params map[string]string)        { p.id = params["id"] }
func (p *page) RenderCtx(ctx context.Context) render.HTML { return p.draw(ctx, p.id) }

func signIn(ctx context.Context, _ string) render.HTML {
	form := func(label, action string) render.HTML {
		return ui.Form(ui.FormConfig{Ctx: ctx, Action: action, SubmitLabel: label},
			ui.TextField(ui.TextFieldConfig{Ctx: ctx, Name: "email", Label: "Email", Required: true}),
			ui.FormField(ui.FormFieldConfig{Label: "Password", For: action, Input: func(c headless.FieldControl) render.HTML {
				return ui.Control(ui.ControlConfig{Field: c, Type: "password", Name: "password"})
			}}))
	}
	return ui.Stack(ui.StackConfig{}, form("Sign in", "/auth/login"), form("Create an account", "/auth/register"))
}

func main() {
	framework.MainFunc(func() (*framework.App, string, error) {
		db, err := sql.Open("sqlite3", "file:notes.db")
		if err != nil {
			return nil, "", err
		}
		a := framework.NewApp(framework.WithDB(db),
			framework.WithConfig(framework.AppConfig{Name: "Notes", APIPrefix: "/api"}))
		a.Entity("notes", framework.EntityConfig{
			Scope: &entity.ScopeConfig{OwnerField: "user_id"},
			Fields: []schema.Field{
				{Name: "user_id", Type: schema.String},
				{Name: "title", Type: schema.String, Required: true},
			},
			Display: &entity.DisplayConfig{Columns: []string{"title"}},
		})

		mgr := auth.New(auth.AuthConfig{
			DevMode:      true,
			UserStore:    auth.NewEntityUserStore(db, "auth_users"),
			SessionStore: auth.NewEntitySessionStore(db, "auth_sessions"),
		})
		mgr.Use(auth.NewCorePlugin())
		if err := mgr.Init(a); err != nil {
			return nil, "", err
		}
		a.Use(auth.SessionMiddleware(mgr))
		a.Use(auth.CSRF(auth.WithCSRFAuthRoutes(mgr)))

		cfg := localfirst.Config{Entities: []string{"notes"}, Auth: mgr, SignInPath: "/sign-in", ChangesPath: "/changes"}
		if _, err := os.Stat("dist/browser/sw.js"); err == nil {
			cfg.Build = os.DirFS("dist/browser")
		}
		offline := localfirst.New(cfg)

		site := app.NewApp("Notes")
		records := a.EntityUI(entityui.Extensions{})
		site.Register("/sign-in", &page{draw: signIn}, nil)
		signedIn := app.NewScreenGroup("/", nil, auth.SessionPolicy(auth.WithRedirect("/sign-in")))
		add := func(path string, draw func(context.Context, string) render.HTML) {
			signedIn.Screen(app.NewScreen(path, &page{draw: draw}), nil)
		}
		add("/", func(ctx context.Context, _ string) render.HTML {
			return render.Join(offline.Status(ctx), ui.SignOut(ui.SignOutConfig{Ctx: ctx}),
				records.List("notes").Base("/notes").RenderCtx(ctx))
		})
		add("/notes/create", func(ctx context.Context, _ string) render.HTML {
			return records.Create("notes").Base("/notes").RenderCtx(ctx)
		})
		add("/notes/{id}", func(ctx context.Context, id string) render.HTML {
			return records.Record("notes", id).Base("/notes").Delete().RenderCtx(ctx)
		})
		signedIn.Screen(app.NewScreen("/changes", localfirst.ChangesScreen(offline)), nil)
		site.Router.ScreenGroup(signedIn)
		a.Mount(uihost.New(site))
		a.RegisterBattery(offline)
		return a, "localhost:8080", nil
	})
}
```

Build the browser copy first, then run the server, which offers it to signed-in visitors:

```bash
gofastr build --target=browser
go run .
```

Create an account, sign in and wait until the header says "All changes saved": pages now come from the browser. Stop the server and add a note. It is there after a reload, and is sent once the server runs again.

`examples/localfirst` is a fuller app: lists with tasks, a state a task moves through, and lists that redraw themselves after a sync.

## What happens

1. **First visit:** the server draws every page. A small script on it installs the service worker once somebody is signed in, also when they sign in without a full page load. The app stays usable during the download, which was 15 MB for `examples/localfirst` on 2026-12-23.
2. **First copy:** the worker asks the server for every row of `Config.Entities` that the person's list route would show them. From the next page on, the browser's copy answers.
3. **A change:** a form, an API call or raw SQL in the copy changes its own SQLite database, through the same validation, hooks and access rules as on the server. The changed fields are then sent. A new record is sent after the ones it points at, and its [transitions](states.md) after that. When two new records point at each other, the server first gets one without that field, then an update that sets it. Deletes are sent last, in the order they were made.
4. **On the server:** each change is checked again as a request by that person to the entity's own create, update, delete or transition route: access rules, validation and hooks. The copy cannot save anything those routes would refuse. Middleware you put on one of those paths does not run for a sync, so keep checks in access rules and hooks.
5. **Other people's changes:** each sync compares the copy with what the person may read now, and fetches or deletes the difference. Open pages redraw their [live regions](live-data.md).

A sync runs after each change and every `Every` while a page is visible. One also runs when a page opens and when the connection comes back, unless everything is sent and the last sync was less than half of `Every` ago. Nothing syncs while no page is open: browsers stop an idle worker.

When the connection drops before the server's answer arrives, the browser sends the same change again and the server applies it once. The same goes for a change whose database commit fails without a word on whether it was made. For that the server notes each change in its table `localfirst_applied`. It deletes the note an hour after the browser has moved on, and after 90 days when the browser does not come back.

## Config

| Field | Default | What it does |
|---|---|---|
| `Entities` | required | Names of the entities to copy. |
| `Auth` | nil | The `*auth.AuthManager` you gave `auth.SessionMiddleware`. Set it whenever you use that middleware. Without it the server logs an error and answers no sync, so browsers get no copy. |
| `SignInPath` | required | Your sign-in screen. The server always answers it. |
| `ChangesPath` | required | Where you mount `ChangesScreen`. |
| `SignOutPath` | `/auth/logout` | The route a sign-out posts to. The `/auth` here and below is the `BasePath` of `Auth` when you set one. |
| `Online` | none | More paths only the server answers: `/billing` is that path, `/admin/` everything under it. `/auth/` always is one. |
| `Build` | nil | The browser build's folder, `os.DirFS("dist/browser")`. With nil the server logs a warning and offers no copy. |
| `Every` | 30 seconds | How often a visible page syncs, 5 seconds or more. |
| `MaxRows` | 20,000 | The most rows of one entity a browser holds. A person who may read more gets no copy, and the server logs the entity. If that happens once they have a copy, its changes are still sent, and only this entity's rows stay as they were. |
| `MaxBytes` | 64 MiB | The same for the size of those rows as JSON. |
| `Forget` | none | Runs in the browser after a person's rows are deleted there. Delete what else the app stored about them, outside the database for example. An error makes it run again, and nobody else gets the browser before it returns nil. |

`New` panics on a config it cannot use.

## The battery's methods

| Call | What it does |
|---|---|
| `Status(ctx)` | A line for your header: saved, unsent changes, offline, refused changes, or a link to sign in. It keeps itself current. Empty on a page the server drew. |
| `ChangesScreen(b)` | The screen for `ChangesPath`: each refused change with the server's reason, and buttons to try again or undo it. |
| `InBrowser()` | Whether this process is the copy in a browser. |
| `Sync(ctx)` | Syncs now. Does nothing on a server. In a handler, it cancels `ctx` if it finds that another person has signed in, so return when it does. |

Mount the `UIHost` before you register the battery. Remove `uihost.WithPWA`: its service worker would replace this one, so the server refuses to start with both. A browser that has the old worker installs this one at the person's next visit, and starts using it once every tab of the app is closed.

## Which entities can be copied

The app refuses to start when an entity in `Entities`:

- has its CRUD routes off, is registered in a route group, is a database view or is `Unmanaged`;
- has a table name with a schema, such as `main.notes`. The browser has one database file and no schemas;
- has a key of several columns, or one the database numbers. Two browsers offline would number two rows the same;
- points with a `BelongsTo` relation or a relation field at an entity that is not copied. Only the owner column may;
- has a `ManyToMany` relation. Its links are in a table no sync reads. Make that table an entity with a relation to each side, and copy it;
- has a unique field that is masked, or both hidden and required. Every row in the browser would hold the same value there, so a second one would collide with the first.

Rows are copied as the entity's list route shows them, with its read hooks and field masks. A hidden field stays on the server, and holds its type's empty value in the browser. A key that a read hook adds to a row is not copied when no field has that name.

A [soft-deleted](entity-declarations.md) record leaves the browser once the server has the delete. In the browser, restoring or purging a record the server has returns an error. List a trash page, and the pages that restore or purge, in `Online`.

### Entities of a module

When a [module](modules.md) registers one of the `Entities`, name the module as a dependency, so that it starts first:

```go
a.RegisterModule(Memos{})
a.RegisterBattery(offline, "memos")
```

While that module is off on the server, a sync answers as the module's routes do. Its rows leave each browser at the next sync, and a change made there is refused and listed on `ChangesPath`. When the module is on again, the rows come back as the server has them, and the person can send a new record with "Try again". An edit or a delete made while the module was off is not sent any more: the page only shows what it was. The browser does not know that the module is off, so its pages still open there, without rows.

## Two people change one record

Changes are kept per field. If Ana changes a title while Ben changes the due date, both stay. If both change the title, the one that reaches the server last stays.

For a [state](states.md) field, the browser sends the transitions the person ran, and the server runs the same ones with their stamps and hooks. It skips those its record is already past. If the rest does not lead to the person's state, or one is not allowed any more, the change is refused. The server never runs a `System` transition for a sync. On an `Advisory` entity it writes the person's state directly when the transitions do not lead there. Fields edited in the same change are written before the transitions, or after them if the server refuses that order.

A change the server does not save is sent once more at the end of the sync if others were saved, because it may depend on one of them. If it is refused again, for a taken unique value or a record somebody deleted, it stays in the browser and is listed on `ChangesPath` until the person sends it again or drops it. One reaching a deleted record keeps the edited fields, not the record. A change to one record that is over 1 MiB as JSON, or has a JSON value nested too deep, is listed there too, because the server refuses such a request.

A change the server fails to save, with a `500` for example, is sent again with each sync. After the third failure it is listed on `ChangesPath` as well.

Each record is sent on its own. Two records changed in one transaction offline can end up with one accepted and one refused.

## Signing in and out

- Signing in needs a connection. After that the copy goes on working when the session ends: it says "Sign in to sync" and keeps the changes.
- Signing out deletes the rows from the browser. With unsent changes it asks first. Without a connection it deletes them at once, or after ten seconds when the server takes the request and does not answer, and ends the session on the server when it can.
- After a request that may have signed somebody in or out, the copy asks the server who is here before it shows a page. If the server does not answer, pages say "Who is signed in is not known" until it does. Any `POST` that goes to the server counts, and so does opening a page in `Online` or under `/auth/`.
- When another person signs in, the copy is emptied for them. If it holds unsent changes, they see a page that says whose they are, and none of the rows. Unsent changes wait for the person who made them: they are never sent as somebody else's. The same goes for one person in another [tenant](multi-tenant.md).
- A request that is still running gets two seconds to end before the browser changes hands. Then its context is cancelled. If a goroutine it started goes on with that context, or with one made from it by `context.WithoutCancel`, its writes and its SQL return an error from then on, reads and `BeginTx` included. A transaction it has open can go on to its end, however it was begun, and so can what it reads or writes beside it meanwhile. The browser changes hands after that. A transaction it leaves open on a connection it gives back is rolled back. SQL without the request's context is not stopped: see [Known limits](#known-limits).
- In the copy, `auth.SessionMiddleware`, screen policies, `auth.CSRF` and `auth.RequireTwoFA` check a request as they do on the server. The copy has one session, its person's, which no other browser or server knows. It learns from the server whether the person has two-factor sign-in on and passed it.
- A request with an API key, a bearer token or an [embed grant](embed.md) goes to the server, because only the server can check it.
- Emptying a copy deletes the rows of `Entities`, of every other entity with an owner or a tenant, and of every table a battery registers for [data export](data-export.md), such as the audit log. Roles, feature flags and module settings stay.
- `Clear-Site-Data: "storage"`, which `battery/auth` sends on a sign-out, deletes a copy with everything unsent in it. Do not send it from a route of your own while people work offline.

A person can read everything their copy holds: the rows, the app's code and any constant in it. The rows are not encrypted on the disk.

## Hooks run on both sides

A hook runs in the browser when the person saves, and again on the server when the change arrives. Leave work that must happen once to the server:

```go
framework.OnAfterCreate(app, "orders", func(ctx context.Context, o *Order) error {
	if offline.InBrowser() {
		return nil
	}
	return tellWarehouse(ctx, o)
})
```

When a change arrives, the entity's `BeforeGet` hooks decide whether its record is there for the person, as they do for its routes.

Read hooks run on the server in every sync. `BeforeList` and `AfterList` decide what is copied. The request they get is the sync's: the person's headers, cookies and address, with `POST` and the path `/__gofastr/localfirst`. To give a person none of an entity's rows, return `crud.ErrForbidden` or a `handler.Fail` with status `403`. After any other error the browser keeps the rows it has and says that the sync is not complete.

An [`access.Decider`](access-control.md) is asked before the change is written, outside its transaction.

Seeds, cron jobs and calls to other services need the same check. Rows a seed puts into a copied table in the browser are not sent, and the next sync may delete them. Rows that arrive with a sync run no hook and emit no entity event in the browser.

## Releasing a new version

Run `gofastr build --target=browser` with each release and deploy both together. A browser uses the new build once every tab of the app is closed. Until then its older copy goes on syncing.

When the new build has other fields, the browser makes the changed tables again from the rows it holds. Unsent changes are kept:

- **A new field** arrives with the first sync.
- **A renamed field** keeps its unsent edits if the entity lists it in [`Renames`](migrations.md). Keep the old entries there: a browser can come back several releases later. Without them it is a field dropped and another one added.
- **A dropped field**, or one that only the server sets now, has its unsent edits listed on `ChangesPath`. An older copy that still sends the field has that change refused and listed there.
- **A change that does not fit any more**, such as a second row with a value that is now unique, is listed on `ChangesPath`. So are the unsent changes of an entity you take out of `Entities`.

An app started with `framework.WithoutAutoMigrate` changes its own tables in the browser too. Edits of a column its migration drops go with the column.

## What needs a connection

- Every path in `Online` and `/auth/`. Without a connection they show a page that says so.
- Pages of your own that change the account, such as a list of passkeys. The copy has no passwords, passkeys, tokens or two-factor codes, so list those pages in `Online`.
- Uploaded files. The copy holds the file's key, not its bytes.
- Rows of an entity that is not in `Entities`. In the browser its table is empty, so list the pages that show it in `Online`.

Each sync reads all of a person's copied rows on the server to compare them. On 2026-12-23, with headless Chromium and the server on one Linux machine with 4 cores, a first copy of 10,000 rows (4.8 MB of JSON) was ready 10 seconds after sign-in, and a sync with one change took 0.6 seconds.

## Known limits

- **SQL without the request's context is not stopped when the browser changes hands.** The copy tells whose a statement is by its context. Code that runs on after its request with `context.Background()` can read the next person's rows and write one person's data into the next person's copy. Queue jobs, cron jobs and outbox consumers never have a request's context. What happens to a row they write there:
  - A new row that names another person or tenant in its owner or tenant column is not sent. The next sync deletes it from the browser and logs an error.
  - Any other row is sent and saved on the server as the next person's own change. That is a new row with an empty owner column, a row of an entity without an owner, or an edit of a row the next person has.

  Pass the request's context on, to goroutines too. Write rows that a job makes for other people on the server only: return early when `InBrowser()` is true.
- **A change of person can fail for a few seconds while the app uses the database in two ways at once.** That is code that runs a statement outside a transaction it has open, or between two rows of a query it is still reading. The change of person waits for that code to end, and that code waits for the database. After five to seven seconds the change of person gives up and the code goes on. Nobody sees the other person's rows, no change is lost, and the next sync tries again. To avoid it, run every statement through the open transaction, and read a query to its end before the next statement. If you call `SetMaxOpenConns`, allow one connection more than your code uses at once.

## Common mistakes

- **The copy opens, but its pages say that nobody is signed in and saving answers `401`.** The app signs people in with middleware of its own, and that middleware clears the user when the request has no session cookie. The copy never has that cookie. It puts the person on the request's context before your middleware runs, so leave a user who is already there. An app that uses `auth.SessionMiddleware` sets `Auth` instead.
- **No browser gets a copy, and the server logs "not through Config.Auth".** Set `Config.Auth` to the manager you gave `auth.SessionMiddleware`.
- **Saving in an open page answers `403` now and then.** The app checks CSRF with `middleware.CSRF`, which picks a new key each time the browser starts the copy. Use [`auth.CSRF`](auth.md), which keeps one key in each browser.
- **Saving answers `403` in one tab after a sign-out in another.** The sign-out deleted the cookie that the open page's token is checked against. The next page the person opens has a new token.
- **No browser gets a copy, and every sync answers `403`.** The app gives `auth.CSRF` another `HeaderName` or `FormField`. The copy and the pages of the framework send the token in `X-CSRF-Token` and `_csrf`, so leave both names as they are.
- **Posts to a path in `Online` answer `403`.** The app checks CSRF on the server and not in the browser. A request gets the server's token only after the check in the browser let it through, so mount `auth.CSRF` for both and skip only the paths that need it.
- **A page is empty in the browser and full on the server.** It reads an entity that is not in `Entities`. Add the entity, or the page's path to `Online`.
- **Saving fails in the browser and works on the server.** A hook calls something only the server can reach, such as SMTP, and its error cancels the write. Return early when `InBrowser()` is true.
- **A new version does not show up.** The browser uses the new build once every tab of the app is closed.
- **A row written with `INSERT OR REPLACE` leaves one behind.** SQLite runs no trigger for the row it replaces through a unique column other than the key, so the server is not told that it is gone. Use `INSERT … ON CONFLICT DO UPDATE`.
- **An API key in the code.** The browser build holds every constant of your app. Read keys from the server's environment, and do the call on the server.
- **An API token for `/__gofastr/localfirst`.** A scoped token is refused with `403`. The route is for the copy, and its format can change.
