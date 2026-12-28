# WebAssembly builds: browser and Cloudflare

> **Experimental, not supported yet:** both targets are an experiment. Any release can change or break them, so do not depend on one for a live app. The build prints this too.

`gofastr build --target` compiles your app to WebAssembly with the standard Go toolchain and writes the files that run it in one of two places:

- **`--target=browser`** writes static files. The whole app, its HTTP server and SQLite included, runs in the visitor's browser. After the first visit no server is involved, and the app works offline.
- **`--target=cloudflare`** writes a Cloudflare Worker. One Durable Object runs the app for all visitors and stores its files.

The app's code stays the same. Pages, forms, islands, sign-in, entities, migrations, file uploads and live updates go through the same `net/http` server as in a native build.

The Cloudflare build has been tried with one app, `examples/teamwork`, in `workerd`, the runtime Cloudflare publishes, and on 2026-12-22 on a Cloudflare account on the Free plan.

## Options

| Flag | Default | What it does |
|---|---|---|
| `--target=browser` or `--target=cloudflare` | none | Where the app will run. Without it, `gofastr build` makes a native binary. |
| `-o`, `--output` | `dist/browser` or `dist/cloudflare` | The directory the files are written to. Not with `--check`. |
| `--pkg` | `.` | The app's `main` package. |
| `--check` | off | Only report the packages that cannot work there and an app over Cloudflare's size limit. |
| `--env-file` | none | The app's environment, which anyone can read. Only with `--target=browser`, and not with `--check`. |

The other flags of [`gofastr build`](cli.md) work as in a native build.

## Check your packages first

```bash
gofastr build --target=browser --check
```

`--check` compiles the app, reports every package that cannot work there and writes nothing. It does not generate code either, so run `gofastr generate` first if yours is out of date. A build without `--check` runs the same check after its other gates. With `--target`, `go vet` and the embed check look only at the packages in the build, as the build compiles them and without their tests, so files for `js` alone are fine.

Two kinds of package are reported:

- **A package that does not compile for WebAssembly** stops the build with exit code 1. The report has the compiler's error and the imports that brought the package in.
- **A package that compiles and calls something that is missing there** is a warning, and the build goes on. Those calls return an error when the app makes them. The report names the functions that make them:

```text
  - example.com/shop/thumbs starts other programs, which cannot run there
    in Render: exec.Command
    imported by example.com/shop
    fix: do that work in Go, or in a service the app calls over HTTP
```

The second kind covers starting programs, opening network connections (SMTP, Postgres, Redis, DNS lookups), running a second HTTP server, loading Go plugins, locking files, sending through the framework's address-checking HTTP transport, and packages partly written in C. The check reads the functions the linker kept, so a library that mentions `os/exec` in a function your app never calls is not reported. For Cloudflare, an app over the [size limit](#cloudflare) stops the build too.

What the check cannot see:

- It knows a call by the standard library function or method the code names. A call made through an interface, reflection or `//go:linkname` is not reported, and neither is one that another standard library package makes for you, such as `Dial` in `net/rpc`.
- It does not look inside the standard library or the framework's own packages. The [table below](#what-does-not-work) has what those cannot do. Batteries are checked.

Test the app in the browser or in `npx wrangler dev` as well.

The app must open its database through [`sqlite/stdlib`](sqlite-driver.md), which has a WebAssembly driver. `modernc.org/sqlite`, `mattn/go-sqlite3`, `lib/pq` and `pgx` do not work, and the report says so.

## Browser

```bash
gofastr build --target=browser
python3 -m http.server --directory dist/browser 8090   # then open http://localhost:8090
```

`dist/browser` holds `index.html`, `404.html`, `sw.js` and the two WebAssembly files. Upload them to any static host. A later build replaces them. With `-o` naming another directory, the build stops before it starts when one of those files is there and no build wrote it.

- **Origin:** serve the files from the root of their own `https` origin, or from `localhost`. A service worker answers every request of that origin, so a subpath such as `/shop/` does not work.
- **First visit:** the page says the app is starting while it downloads. `examples/teamwork` is a download of about 10 MB. Opening a deep link first needs a host that answers unknown paths with `404.html`, as GitHub Pages, Cloudflare Pages and Netlify do.
- **Content-Security-Policy:** most static hosts send none. If yours does, it has to allow the start page's inline script and style and the compiling of WebAssembly, or the page stays on "Starting the app". A GoFastr server's default policy blocks all three, so to serve the files from one, set this on it:

```go
framework.WithSecurityHeaders(middleware.SecurityHeadersConfig{
	ContentSecurityPolicy: "default-src 'self'; script-src 'self' 'unsafe-inline' 'wasm-unsafe-eval'; style-src 'self' 'unsafe-inline'",
})
```

- **Data:** the database and every file the app writes, except under `/tmp`, are kept in the browser's IndexedDB. Each visitor has their own copy, in that browser only. Clearing the site's data deletes it. When the browser refuses to save, because its storage is full for example, the app stops and says so, and the next visit starts it from what was saved.
- **Nothing is hidden from the visitor.** They can read the app's code, its data and its environment. Do not put a key or another person's data in a browser build. Permission checks in the app do not protect it from the person whose browser runs it.
- **Environment:** `--env-file=app.env` puts the variables of that file into `sw.js`, where anyone can read them. The build lists their names. Your `.env` is not used. `GOFASTR_SECRET` is generated in each browser when the file does not set it.
- **Updates:** upload the new files. A browser starts using them once every tab of the app is closed, and keeps its data. Migrations run as they do on any boot.

The browser stops an idle worker, Chrome after about 30 seconds, and the next request starts it again. An open live-update stream keeps it running.

### Cookies in a browser build

The browser does not show cookies to a service worker, so the app's cookies work a little differently:

- **`HttpOnly` cookies** are left out of `document.cookie`, but they and the app's `GOFASTR_SECRET` are stored in IndexedDB, which every script on the page can read. A script from another site that you add to a page can take the visitor's session. In a native build it cannot.
- **`SameSite=Strict` and `Sec-Fetch-Site`** follow the page a visit came from. A link on another site that hides its page, with `rel="noreferrer"`, counts as from another site. A few pages that have no origin, such as a sandboxed frame, look the same as an address the visitor typed.
- **`Referrer-Policy: no-referrer`** on the app's pages becomes `same-origin`, so the app can tell its own forms from another site's. Requests to the app's origin then name the page they come from. Other sites are still told nothing. With `<meta name="referrer" content="no-referrer">` in a page, its forms count as from another site.
- **A `Path` other than `/`** works for cookies the app sets. When a script on the page sets or changes such a cookie, the app does not see it.

### Let a server answer a request

The app in the browser answers every request of its origin. If the files come from a server you run, the app can have that server answer a request instead, such as a sign-in that has to happen there. The app's handler sets `X-Gofastr-Answer: network`:

```go
func signIn(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Gofastr-Answer", "network")
	http.Error(w, "You need a connection to sign in.", http.StatusServiceUnavailable)
}
```

- The browser sends the visitor's request to the server with its body and the cookies the server has set, and the visitor gets the server's answer. Its cookies are stored and its redirects are followed, to other sites too.
- The rest of the handler's answer, cookies included, is used only when the server cannot be reached.
- Middleware that refuses the request before the handler runs, such as an auth or CSRF check, answers it in the app.
- The server sees `Sec-Fetch-Dest: empty` on a page visit passed on this way. `Origin`, `Sec-Fetch-Site` and `SameSite` cookies are as without the app.
- A server answer with `Clear-Site-Data: "storage"` deletes the app's database and stops the app in that browser. `battery/auth` sends it on sign-out. Use `WithLogoutClearSiteData` on the server if the data has to stay. The app's own answers do not delete anything.

[Local-first apps](local-first.md) (experimental) are built on this: the person signs in on your server, their browser keeps a copy of their rows, and the two sync.

A Cloudflare build removes the header and sends the handler's own answer.

The app does not see what the server answered, a sign-in for example. To hear when that request is over, the handler also sets `X-Gofastr-Tell` to a path of the app:

```go
w.Header().Set("X-Gofastr-Tell", "/signed-in?id="+id)
```

The browser then posts to that path in the app, before the page gets the answer. The post has the header `X-Gofastr-Answered`:

- `no`: the server's answer did not arrive, so it set no cookie.
- `yes`: it arrived, or may have. A script's request that fails counts as `yes`, because the server can have set a cookie and redirected before the connection broke.

A page cannot set `X-Gofastr-Answered` in a browser build, so refuse a post without it. The post has no session and no CSRF token: answer it in a handler added with `App.WrapServer`, which runs before that middleware. If the browser stops the app before the request is over, no post comes. A Cloudflare build removes both headers.

A page the server answered has the server's CSRF token and signed state, which the app in the browser cannot check, so its later requests have to go to the server too. To tell them apart, the app reads `X-Gofastr-Page`: the browser's id for the page a request comes from, or for the one a visit opens. It is missing when the browser gives none. A page cannot set it in a browser build, and a Cloudflare build removes it. A native build passes on whatever the visitor sends, so read it only when `GOFASTR_WASM_HOST` is `browser`.

A page the app drew has the app's CSRF token, which the server cannot check. When a request from such a page has to go to the server, name the token the server gave this browser in `X-Gofastr-Csrf`:

```go
w.Header().Set("X-Gofastr-Answer", "network")
w.Header().Set("X-Gofastr-Csrf", token)
```

The browser then sends the request on with `X-CSRF-Token: <token>`. The page does not get to see the header, and a Cloudflare build removes it. Have a route of your server answer with `auth.CSRFToken(r)` to get the token. Do not set the header on a request from another site, or that site can post in the visitor's name.

## Cloudflare

```bash
gofastr build --target=cloudflare
cd dist/cloudflare
npx wrangler deploy
```

- **First deploy:** a new account needs a `workers.dev` address. `wrangler` asks for one, but when a coding agent runs it, it tries to register the name in `package.json`, or else the folder's, without asking (seen with 4.176.0 on 2026-12-22). The address is part of every Worker's URL in the account, so register your own in the dashboard first.
- **`wrangler.jsonc`** is written once and is then yours to edit: name, routes, variables. Later builds replace the other files and keep it. Commit it.
- **Environment:** the app's environment is the Worker's variables and secrets. Set a secret with `npx wrangler secret put STRIPE_KEY`. `GOFASTR_SECRET` is generated and stored on the first start when you do not set it.
- **Data:** the database and the app's files are stored in the Durable Object and survive restarts and deploys.
- **Deploys:** an app in use can keep running the old version for up to 5 minutes, Cloudflare's default. To switch at once, use `npx wrangler deploy --durable-objects-code-update-mode immediate` ([code updates](https://developers.cloudflare.com/durable-objects/deployments/durable-objects-code-updates/)).
- **Logs:** how a line on stderr starts decides its level. A line that starts the way `slog`'s JSON or text handler writes a record, or its default handler with `log`'s standard flags, gets the level it names. Any other line is logged as an error, such as a panic, the later lines of a message with line breaks, or a record whose time or first fields `ReplaceAttr` writes in another form.
- **One object runs the app.** Every request goes to one place in Cloudflare's network, and one process answers it. It does not run a copy near each visitor.
- **Size:** Cloudflare accepts a Worker of up to 64 MiB before compression and gives it 128 MB of memory ([limits](https://developers.cloudflare.com/workers/platform/limits/)). The build stops when the app is larger. The Worker for `examples/teamwork` is 40 MiB, of which the app is 39.
- **Sleep:** Cloudflare drops an idle object from memory and the next request starts the app again. [Cron](cron.md) jobs and [queue](queue.md) workers stop while it sleeps. To keep a schedule, add a cron trigger to `wrangler.jsonc`; each run wakes the app:

```jsonc
"triggers": {"crons": ["*/5 * * * *"]}
```

An open live-update stream keeps the object awake, and Cloudflare bills for that time.

## What does not work

| Feature | Why |
|---|---|
| WebSockets | Neither target passes them to the app. Live updates over SSE work. |
| [Webhooks](webhooks.md) and A2A push notifications | They check the address they connect to, which a `fetch` does not show. Sending is refused. |
| SMTP email | There are no raw network connections. Use an email service's HTTP API. |
| Postgres and Redis | There are no raw network connections. |
| [Process modules](process-modules.md) and `os/exec` | There are no processes. |
| `Config.TLS` | The browser or Cloudflare ends TLS. `Start` returns an error when it is set. |
| File locks | They return an error, because the files have no locks to take. |
| More than one replica | One worker or object holds the files. |

Other differences:

- `GOFASTR_WASM_HOST` is `browser` or `cloudflare` in the app's environment, whatever your own settings say. A native build does not set it.
- Requests made with Go's default HTTP transport go through `fetch`. In a browser, the other site must allow them with CORS headers, and a request to the app's own origin goes to the server the files came from, not back to the app.
- Goroutines share one thread, so a long calculation delays every other request.
- The browser build holds the whole database in memory. Keep it to tens of megabytes.
- A single SQL statement that has started cannot be cancelled. A cancelled context stops the query between rows.

## Common mistakes

- **Registering another service worker in a browser build:** the app itself is the origin's service worker. [PWA](pwa.md) registration is switched off in the build for that reason.
- **Expecting two visitors of a browser build to see the same data:** each browser has its own database. Use the Cloudflare target or a [server](deploy.md) for shared data.
- **Copying `dist/cloudflare` without `wrangler.jsonc`:** the next build writes a new one and your settings are gone.
