# Dev-mode livereload and inspector

When you run `gofastr dev`, GoFastr watches your source files, rebuilds and restarts on save, swaps the new build into open browser tabs without reloading them, enables the visual layout inspector (`Alt+Shift+L`), and activates dev-mode MCP tools automatically — zero app code required.

## Environment gates

| Variable | Default | Effect |
| --- | --- | --- |
| `GOFASTR_DEV` | unset | Set to `1` by `gofastr dev`; activates livereload, dev MCP, and uncached static assets |
| `GOFASTR_ENV` | unset | `production`, `prod`, `live`, or `staging` acts as a hard kill switch disabling dev features even if `GOFASTR_DEV=1` |
| `GOFASTR_DEV_LIVERELOAD` | unset (on) | Set to `0` to leave open tabs alone while keeping rebuild-on-save |
| `GOFASTR_DEV_SWAP` | unset (on) | Set to `0` to reload open tabs on every rebuild instead of swapping the new build in |
| `GOFASTR_DEV_LAYOUT` | unset (on) | Set to `0` to disable the layout overlay script |
| `GOFASTR_DEV_MCP` | unset (on) | Set to `0` to disable dev-mode `/mcp` auto-mount and the build and output record; `gofastr dev --no-mcp` does the same |

## How livereload works

- `framework.NewApp()` registers `GET /__livereload` (SSE stream sending a build ID on connect) and `GET /__livereload.js` (CSP-safe external script injected automatically into `uihost` and full HTML responses).
- Open tabs change only when a reconnect reports a **new** build ID; a dropped connection alone changes nothing. A tab asks again every 150 ms for the first three seconds, then less and less often, up to every two seconds. After an error answer it waits two seconds, and after 20 in a row it stops and says so in the console. If the server refuses the very first request for the stream, the tab does not ask again.
- Every response carries the build ID in a `Server-Timing: gofastr-build` header, so a tab knows which build rendered it. A handler that replaces that header with `Header().Set` hides the build ID, and its page reloads on every build. Use `Header().Add`.
- **Hold page while building/failing:** during builds or compile/a11y failures, `gofastr dev` holds the port and answers `503` with compiler/lint output (localhost only; the output and the hold's `/__livereload` stream answer only the bind's own loopback host names, so under another name, such as `app.localhost`, a tab stops asking when a build takes longer than 40 seconds). A tab that was open before the failure keeps its page and shows the output in a panel at the bottom, above any open dialog. **Tab** reaches the panel, **Escape** or **Hide** closes it, and it goes away when your fix compiles. A page without the GoFastr runtime, or any page with `GOFASTR_DEV_SWAP=0`, reloads into the hold page instead. A tab opened during the failure shows the hold page and reloads once the app is back.
- **Loopback-only by default:** if you bind a non-loopback address (`0.0.0.0:8080`), livereload and dev MCP turn off unless you opt in with `GOFASTR_DEV_LIVERELOAD_EXPOSE=1` or `GOFASTR_DEV_MCP_EXPOSE=1` (exposing dev MCP grants unauthenticated remote access). `dev.LiveReloadKept(loopback)` is that rule for livereload, and the `gofastr dev` hold page applies it too.
- **One connection per tab:** each open tab holds its `/__livereload` stream. Over HTTP/1.1 a browser opens six connections to one host, and a page that listens on `/__gofastr/sse` takes a second one. When the streams take all six, no tab loads anything, so keep at most five tabs open, or two of such a page.
- **Uncached project assets:** static files serve with `Cache-Control: no-store` in dev mode so CSS/JS edits never stick in browser cache.

## Hot swap

On a new build the tab asks for its own address again, compares that HTML with what the last build rendered, and changes only what differs. Typed text, focus, scroll position, signals and open dialogs stay. An edit inside an open modal or panel shows up in it. Changed stylesheets load before the old ones are dropped, and if you save again while they load, the tab keeps the old ones until the next build is up.

When an edit replaces a form field, for example because you wrapped its form in a `<div>`, what you typed moves to the field that took its place: the same kind of field, with the same `name` and `id`, in the row of the same record. If the new build has no such field, the console names the field whose text it dropped.

What you typed stays only where you typed it for. Without this, a reply typed for record 7 could be sent to record 8. The tab does a full reload, and the console names the field, when the edit changes:

- an address in the form (`action`, `formaction`, `data-cui-rpc`), its method, or a `data-param-*` value
- the value of a hidden field, a `readonly` field or a button with a `name`. A hidden field with a new value on every render, such as a CSRF token, does not count.
- the value the server puts in another field of the same form, such as the person selected in a **To** list
- the text the server puts in the field itself, unless it is what you typed. An option you picked or a box you ticked stays.
- the field's label or name, to one that another field had
- a number in a heading above the field, in its label or in its own `name` or `id`, as from `Ticket 12` to `Ticket 13`
- an `id` or a `data-` attribute of your own on something the field is in

What you write in a `contenteditable` element reloads the page for the same changes to its form, its headings and what it is in.

The tab cannot always tell another record from an edit. The text stays when an edit changes:

- only the words of a heading, or the words and links of a card that stands alone
- the name of a field whose label stays, as from `billing_zip` to `shipping_zip`

In a row, a card or any other repeated part, the text stays with its record. The tab knows a record by what the parts beside it do not have: words, links, ids, pictures, `data-` attributes of your own, and the names and values of fields. A class does not count. A table row that says nothing of its own belongs to the row above it. When the new build shows the record in another place, the text goes there. When the record is gone, the text is cleared and the console names the field. The text is cleared as well when the tab cannot tell whether it is the same record:

- the list has one row, and its words changed
- the name of the field has its place in the list, such as `lines[1].qty`, and that place changed
- the row was renamed, also by one word more or less, as from `Lamp XL` to `Lamp`

A row that shows another record in the new build is a new element. So is one of several buttons or cards side by side whose `data-id` changes. A listener that your script added to each row when the page loaded is not on it. Add the listener to the list instead. When an edit changes more than 500 rows of one list, only the rows with the same text in the same place keep their element.

```bash
gofastr dev                      # swap, with a full reload as the fallback
GOFASTR_DEV_SWAP=0 gofastr dev   # always a full reload
```

The browser console says which one happened, and why:

```text
[gofastr] swapped the new build in, 48 ms
[gofastr] reloaded the page: the routes, actions or runtime modules changed
```

A tab does a full reload when:

- a script changed: the runtime, one of its modules, a file you serve from `WithExtraScripts` or the file of a worker, or an attribute on its tag such as `type="module"`
- an image, a font or a file behind a CSS `@import` changed at the same address, or the page got it just before the restart and the tab could not check it in time. A file the tab can never read, such as a redirect to a file store on another host, does not count.
- a security header of the page changed (`Content-Security-Policy`, `Permissions-Policy`, `Referrer-Policy`, `Cross-Origin-Opener-Policy`, `Cross-Origin-Embedder-Policy`), or a `<meta http-equiv>`
- a screen, server action or runtime module was added, renamed or removed
- the page has changed the text or attribute your edit touches since it loaded, or [something around it](#what-counts-as-around-an-edit)
- the server's data changed between the page load and the tab's second request for it
- your edit replaces or removes an element, and the page has changed or added something inside it, or a dialog or popover inside it is open
- CSS changed for a component the page only got through a client navigation, or a `<style>` block changed
- the page links another stylesheet than before
- an inline event handler (`onclick`), the `srcdoc` of a frame or a shadow root changed
- the `<base>` address changed
- a field that shows or hides a part of the page (`ui.ConditionalField`) starts with another value
- an open widget's own configuration changed, or it is gone from the new build
- a page is open over another one (`app.InterceptFrom`)
- a changed stylesheet fails to load, or takes more than 10 seconds
- the new build redirects the page or answers it with an error
- the page does not run the GoFastr runtime, such as a static HTML file

`gofastr dev` rebuilds when a `.go`, `.js`, `.css`, `.html` or `.md` file changes. An edited image shows with the next rebuild.

### What counts as around an edit

An edit is made for the record the server rendered there. If your script, a server action or a poll has put another record in its place, a new Delete link would point at the wrong one. So the tab checks everything in the same `<main>`, or everything outside `<main>` for an edit to the layout, and reloads if any of this differs from what the server sent:

- the text, and the order of the elements
- an element the page added that has text, or that took the place of another
- an `id`, `href`, `src`, `srcset`, `poster`, `data`, `alt`, `title`, `action`, `method`, `data-cui-rpc` or `data-param-*` attribute, or a picture in a `style` attribute
- a `data-` attribute of your own whose last word is `id`, `key` or `slug`, such as `data-id` or `data-user-id`. `data-userid` does not count.

A part the page removed does not count, unless your edit adds an element or text right beside it. A class or any other attribute does not count either. Three kinds of element may show something else, as long as your edit is not inside them:

- **A region that changes on its own:** `data-cui-poll`, `data-island`, `data-cui-live`, an outlet or area of a layout, a widget, and an element that shows a signal's value.
- **A readout:** `<output>`, and an element with `aria-live` or `role="status"`, `"alert"`, `"log"` or `"timer"`.
- **What you entered:** the files and tags that `ui.FileUpload`, `ui.FileDropzone` and `ui.TagInput` list, and a `contenteditable` element.

A clock that your own script writes into a plain `<p>` makes every edit to that page a full reload. Give it `role="timer"`, or write it through a signal. The console names the element:

```text
[gofastr] reloaded the page: the page has changed p#clock
```

An edit inside a polled region that has polled since takes the new build's content for the whole region, as the next poll would. If a script of yours changed the region and you typed in it, the page reloads instead. An edit inside a region that a server action or a push has filled since reloads the page.

When the page has drawn a region again, it may be about another record and look the same. An edit inside it then also reloads the page if another region of the same `<main>` shows something else than the server sent.

### What the tab does not swap

A region that a server action filled after the page loaded is not part of the page's own render. The tab leaves it as the last build rendered it and names it in the console:

```text
[gofastr] still from the last build, until the server sends it again: div#results
```

An image or a PDF in an `<iframe>` stays as it is until you reload the page.

Only HTML and CSS are swapped. Your Go process restarts on every build, so anything it held in memory is gone. Keep state in the database or in signals ([reactivity](reactivity.md)).

### Extra requests in dev

To have something to compare with, the tab requests each page a second time, right after it loads and after each client navigation. If the two answers differ, it asks a third time about a second later, to tell what every render changes, such as a clock, from data that changed on the server. In dev, a screen's `Load` therefore runs two or three times per visit. After a rebuild it requests the new page once, or twice when the page has hidden form fields. The images, scripts and stylesheets that the page loads from your app are requested again too, once after a visit and once after each rebuild. Nothing is requested twice with `GOFASTR_DEV_SWAP=0` or in production.

These requests are in the [`dev_requests`](#dev-loop-and-agents) list too, so an agent sees one visit to a page as two or three requests, and each of its files as two.

## Layout inspector (`Alt+Shift+L` / `Option+Shift+L`)

Press **Alt+Shift+L** on any dev page to toggle an overlay outlining `data-cui-layout` (purple), `data-cui-layout-slot` (blue), outlets/areas (teal), style scopes (amber), islands/widgets (green/pink), scroll boxes (grey), and **horizontal viewport overflows** (red, with pixel count). Resize to mobile widths to spot layout overflow instantly. Programmatic API: `window.__gofastrDevLayout` (`show()`, `hide()`, `toggle()`, `findings`).

`framework.NewApp` and `uihost` wire both dev scripts for you. On a bare `core/router.Router` with no uihost, call `dev.MaybeRegisterLiveReload(router)` and `dev.MaybeRegisterLayoutLayer(router)` (`framework/dev`): both check `dev.Enabled()` so nothing is mounted in production, are idempotent, and step aside when the router already has a route at their URL. (The unconditional `dev.RegisterLiveReload` and `dev.RegisterLayoutLayer` helpers assume the caller already checked `dev.Enabled()`.)

## Dev loop and agents

`gofastr dev` gives a coding agent the running app: its build, its pages in a real browser, its requests with their SQL, its database and its users. This is on by default, through MCP.

**Always there,** even while the app is down:

| Tool | Answers |
| --- | --- |
| `dev_status` | The phase (`building`, `build-failed`, `starting`, `running`, `exited` or `stopped`), the build number and the URL. After a failed build it has the compiler error. After a crash it has the app's last output. |
| `dev_output` | The last lines of the build and the app, with request panics and their stacks. Covers the current build. Arguments: `lines` (default 100, at most 1000), `contains`, `all_builds`. |
| `dev_restart` | Rebuilds and restarts the app, waits, and answers as `dev_status` does. A save already does this. |
| `dev_call` | Calls a tool of the app by its name, for a client that does not list it yet, or lists them all with their arguments. |
| `browser_open` | Opens a page in a headless browser. Returns the status, console output, failed requests, sideways overflow, and an outline of the page with a reference on every element. `as` signs in as a user. `phone`, `width`, `height` and `scheme` set the window. |
| `browser_act` | Clicks, fills, presses keys, selects, hovers and scrolls, in one list of steps, and returns the page after them. |
| `browser_screenshot` | A PNG of the window, one element, or the full page. |
| `browser_page` | The open page's outline or HTML, every console line, or every request. |
| `browser_eval` | Runs JavaScript in the page. |
| `browser_audit` | Runs axe on the page in light and dark mode. |

**While the app runs:**

| Tool | Answers |
| --- | --- |
| `dev_request` | Sends one request through the app and returns the response, the route, the SQL grouped with a count (a count of 50 is an N+1), the panic with its stack, and what the app printed. `as` sends it as a user. |
| `dev_requests` | The newest 200 requests, the browser's and yours included, or one in full by `id`. |
| `app_find_route` | The route or page that answers a URL, with its handler and source file, or where a redirect leads. |
| `app_pages` | Every page, with the Go type and file that render it. |
| `app_entities` | Every entity, or one in full: fields, scope, access and relations. |
| `dev_db_schema`, `dev_db_query` | The tables as they are, and the rows of one read-only statement. |
| `dev_users`, `dev_user_create` | The accounts, and a new one with any roles. They need `battery/auth`, or accounts of your own passed to `app.SetDevPeople`. |
| `dev_cron` | The cron jobs, or one run now. |

New apps are set up for Claude Code. `gofastr init` writes this `.mcp.json` (every template except barebones):

```json
{
  "mcpServers": {
    "gofastr-dev": {
      "command": "gofastr",
      "args": ["dev", "mcp"]
    }
  }
}
```

**To use it in an app you already have,** add that file, or add the `gofastr-dev` entry to the one you have. Claude Code asks once before it starts a project's MCP server. For another client, register the command `gofastr dev mcp` as a stdio server, with `--dir <path>` when the client does not start in the project.

The client runs `gofastr dev mcp`; you never type it. It stays connected while the app builds, fails, crashes and restarts, and works before you start `gofastr dev`. While the app is up it also offers the app's own MCP tools. The browser tools need Chrome, Chromium or Edge on the machine, or `GOFASTR_BROWSER_PATH`. A call made during a build waits up to 30 seconds for the app. If the app is down, the call returns the reason. The browser tools wait up to five more seconds for the open page to show the new build. If it still shows the last one then, the page's outline comes with a `note` that says so. They leave the tab's own `/__livereload` stream out of what they report. After a save, `dev_status` with `after_build` set to the last build number waits for the rebuild. The app's tools need an app on a loopback address.

**To turn it off,** run `gofastr dev --no-mcp`, or set `GOFASTR_DEV_MCP=0`. The app then starts with no dev tools and nothing is recorded. An app that calls `framework.WithMCP` keeps its own `/mcp`. Shared previews (`--share`) and an address on port 0 record nothing either.

**SQL in `dev_request`** needs a database opened with `tracing.OpenDB`, as new apps do. In an app you already have, change `sql.Open` to `tracing.OpenDB` (`core/tracing`), with the same arguments.

**Who can call what.** `dev_output`, `dev_request`, `dev_requests`, the `dev_db_` and `dev_user` tools and `dev_cron` read data or act as a user. The app answers them only to `gofastr dev mcp`, which proves that it can read the key each `gofastr dev` writes to `.gofastr/dev/key`. The key itself is never sent. Another client of `/mcp` does not see these tools. The agent never receives a session cookie, but it can act as any user of the dev database, except one with a second factor. `battery/auth` makes that exception; a `framework.DevPeople` of your own has to make it too.

**What to know before you connect an agent:**

- **Use a database of its own for development.** A session that `as` starts is a real one. If the dev app shares its database with a deployed app, that app accepts the session too, and the agent can read the shared data.
- **`dev_db_query` can do what the app's database role can do in a read-only transaction.** On Postgres, a superuser role can also read files on the server, and an installed extension such as `dblink` can write through a connection of its own. Give the dev app an ordinary role. A query stops after 15 seconds.
- **`hidden` is a guard against accidents.** A column named like a password or token comes back as `hidden`. A query that renames such a column still returns its value.
- **The browser's profile is temporary.** It can hold a sign-in cookie for your dev app, so `gofastr dev mcp` deletes it on exit. If the command is force-killed, the next `gofastr dev mcp` you start deletes it. If the old browser is still closing at that moment, a later start does.
- **The browser's tab stays on this app.** A link, script or redirect to another site is stopped and shows up in the console output. So does a new window, whatever it opens: it is closed before it loads anything. `browser_eval` runs any script in the page, and that script can send requests to other sites as any page can. The browser runs without Chrome's own sandbox, because many containers do not allow it.
- **Errors and panics reach the agent with their full text.** This covers the database's own errors too. Control characters are removed from a panic and long texts are cut, but nothing looks for secrets, so a password inside an error message reaches the agent.
- **Text in the app can try to steer the agent.** Pages, rows, requests and logs can hold text that somebody else wrote, such as a comment with instructions in it. `gofastr dev mcp` tells the agent to treat it as data, but that is no guarantee. Keep your client's approval prompts on when the dev database holds other people's text.

The record is in `.gofastr/dev/`: `key`, `state.json`, `output.log` and `output.old.log`, about 2 MiB at most. `dev_restart` keeps its request there too, in `restart` and `restart.lock`. Git ignores them. On Linux and macOS only you can read them. On Windows they have the permissions of your project folder. They hold whatever the app prints, so an app that prints a secret puts it there too. With the record on, the app's stdout and stderr are pipes. The [log battery](log.md) still prints its colored console, but a program that checks for a terminal itself will not find one.

The app's `/mcp` serves `dev_status`, `app_pages`, `app_entities` and `app_find_route` too, while the app is up. Under `gofastr dev`, GoFastr mounts `/mcp` automatically with introspection tools (`app_routes`, `app_readiness`, `app_config`), module toggles, all CRUD entity data tools, and—when `battery/log` is mounted—debug log tools (`log_recent`, `log_filter`, `log_metrics`, `log_set_level`). See [Agent-ready](agent-ready.md).

### Add your own tools

Give the agent a tool for a step your project repeats, such as filling the database with test data. Add it before the app starts:

<!-- gofastr:compile
import "context"
import "github.com/DonaldMurillo/gofastr/framework"
import "github.com/DonaldMurillo/gofastr/core/schema"
var app = framework.NewApp()
func seedOrders(ctx context.Context, count any) error { return nil }
-->
```go
app.AddDevTool(framework.DevTool{
	Name:        "seed_orders",
	Description: "Add test orders for ada@example.com. count is how many.",
	Input:       []schema.Field{{Name: "count", Type: schema.Int, Required: true}},
	Run: func(ctx context.Context, args map[string]any) (any, error) {
		return "seeded", seedOrders(ctx, args["count"])
	},
})
```

- **`Input`** is checked before `Run`: types, required fields, `Min`, `Max` and `Pattern`.
- **`Run`** has 25 seconds, after which its `ctx` is done. Pass `ctx` on: a `Run` that ignores it keeps the agent waiting. It returns text, a value to send as JSON, or an `mcp.ToolResult`. The agent also gets its error, its panic with the stack, and what it printed.
- **`ReadOnly: true`** says that the tool changes nothing. Without it, a client may ask you before each call.
- **To replace a GoFastr tool,** use its name. A `dev_user_create` of yours can also create the user's workspace. The names `dev_status`, `dev_output`, `dev_restart`, `dev_call`, `dev_session` and those that start with `browser_` are taken.
- **To change who `as` signs in and how,** pass your own `framework.DevPeople` to `app.SetDevPeople`. `battery/auth` then leaves it in place. Your `DevSession` decides who can be signed in, so refuse the users an agent must not become. To change only a part, wrap the one `app.DevPeople()` returns once auth is attached.

Only `gofastr dev mcp` can call these tools. Outside `gofastr dev` both calls do nothing, so a deployed app never has them. An agent can write one too: it is there after the rebuild. An MCP client that does not refresh its tool list can call it through `dev_call`.

## Common mistakes

- **Counting visits, writing to the database or using up a one-time token in a screen's `Load`:** the [extra requests](#extra-requests-in-dev) of the hot swap do it two or three times in dev, and they count against a rate limit. Set `GOFASTR_DEV_SWAP=0` when you need one request per visit.
- **Expecting an edit to an initial signal value to leave the page's value alone:** when the value the server seeds changes, the swap sets the signal to the new one.
- **Setting `GOFASTR_ENV=production` (or `prod`/`live`/`staging`) locally and wondering why livereload stopped:** those values override `GOFASTR_DEV=1`.
- **Registering `/__livereload` or adding `/__livereload.js` to `WithExtraScripts` manually:** already wired automatically in dev mode; doing it by hand causes route collisions or duplicate script tags.
- **Using `GOFASTR_DEV_MCP_EXPOSE=1` on a shared network:** exposes unauthenticated dev MCP tools to anyone who can reach the port.
