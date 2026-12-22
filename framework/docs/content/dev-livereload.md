# Dev-mode livereload and inspector

When you run `gofastr dev`, GoFastr watches your source files, rebuilds and restarts on save, refreshes open browser tabs over SSE, enables the visual layout inspector (`Alt+Shift+L`), and activates dev-mode MCP tools automatically — zero app code required.

## Environment gates

| Variable | Default | Effect |
| --- | --- | --- |
| `GOFASTR_DEV` | unset | Set to `1` by `gofastr dev`; activates livereload, dev MCP, and uncached static assets |
| `GOFASTR_ENV` | unset | `production`, `prod`, `live`, or `staging` acts as a hard kill switch disabling dev features even if `GOFASTR_DEV=1` |
| `GOFASTR_DEV_LIVERELOAD` | unset (on) | Set to `0` to disable browser auto-reload while keeping rebuild-on-save |
| `GOFASTR_DEV_LAYOUT` | unset (on) | Set to `0` to disable the layout overlay script |
| `GOFASTR_DEV_MCP` | unset (on) | Set to `0` to disable dev-mode `/mcp` auto-mount and the build and output record; `gofastr dev --no-mcp` does the same |

## How livereload works

- `framework.NewApp()` registers `GET /__livereload` (SSE stream sending a build ID on connect) and `GET /__livereload.js` (CSP-safe external script injected automatically into `uihost` and full HTML responses).
- Open tabs reload only when a reconnect reports a **new** build ID; transient disconnects preserve unsaved form state.
- **Hold page while building/failing:** during builds or compile/a11y failures, `gofastr dev` holds the port and answers `503` with compiler/lint output (localhost only; the output and the hold's `/__livereload` stream answer only the bind's own loopback host names) so tabs show the error and reload automatically once your fix compiles.
- **Loopback-only by default:** if you bind a non-loopback address (`0.0.0.0:8080`), livereload and dev MCP turn off unless you opt in with `GOFASTR_DEV_LIVERELOAD_EXPOSE=1` or `GOFASTR_DEV_MCP_EXPOSE=1` (exposing dev MCP grants unauthenticated remote access). `dev.LiveReloadKept(loopback)` is that rule for livereload, and the `gofastr dev` hold page applies it too.
- **Uncached project assets:** static files serve with `Cache-Control: no-store` in dev mode so CSS/JS edits never stick in browser cache.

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

The client runs `gofastr dev mcp`; you never type it. It stays connected while the app builds, fails, crashes and restarts, and works before you start `gofastr dev`. While the app is up it also offers the app's own MCP tools. The browser tools need Chrome, Chromium or Edge on the machine, or `GOFASTR_BROWSER_PATH`. A call made during a build waits up to 30 seconds for the app. If the app is down, the call returns the reason. After a save, `dev_status` with `after_build` set to the last build number waits for the rebuild. The app's tools need an app on a loopback address.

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

The record is in `.gofastr/dev/`: `key`, `state.json`, `output.log` and `output.old.log`, about 2 MiB at most. Git ignores them. On Linux and macOS only you can read them. On Windows they have the permissions of your project folder. They hold whatever the app prints, so an app that prints a secret puts it there too. With the record on, the app's stdout and stderr are pipes. The [log battery](log.md) still prints its colored console, but a program that checks for a terminal itself will not find one.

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

- **Setting `GOFASTR_ENV=production` (or `prod`/`live`/`staging`) locally and wondering why livereload stopped:** those values override `GOFASTR_DEV=1`.
- **Registering `/__livereload` or adding `/__livereload.js` to `WithExtraScripts` manually:** already wired automatically in dev mode; doing it by hand causes route collisions or duplicate script tags.
- **Using `GOFASTR_DEV_MCP_EXPOSE=1` on a shared network:** exposes unauthenticated dev MCP tools to anyone who can reach the port.
