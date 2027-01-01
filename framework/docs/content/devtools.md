# Browser DevTools panel

`gofastr devtools` writes a browser extension that adds a **GoFastr** tab to the browser's DevTools. The tab shows the open page's islands, polls, widgets, signals, requests and events. When the app runs under `gofastr dev`, it also follows the server's log and shows the Go type and source file behind the page and the app's pages.

It works in Chrome, Edge and other Chromium browsers, on any page that loads the GoFastr runtime, in development or deployed.

## Install it

```bash
gofastr devtools
```

The command prints the directory it wrote, `$XDG_DATA_HOME/gofastr/devtools` or `~/.local/share/gofastr/devtools`. To choose another one, name it: `gofastr devtools ~/gofastr-devtools`.

1. Open `chrome://extensions` and turn on **Developer mode**.
2. Choose **Load unpacked** and pick that directory.
3. Open a page of your app, open DevTools, and pick the **GoFastr** tab. It is under `»` when the tab bar is full.

After `gofastr upgrade`, run `gofastr devtools` again and press the reload button on the extension's card.

### Without the CLI

Each GoFastr release has the extension as a file: [gofastr-devtools.zip](https://github.com/DonaldMurillo/gofastr/releases/latest/download/gofastr-devtools.zip). Unpack it, then follow the steps above with the unpacked directory. For a newer version, unpack the new file over the old one and press the reload button.

To make that file yourself, for example to hand your team one version:

```bash
gofastr devtools --zip=gofastr-devtools.zip
```

`--version=v1.2.3` sets the version it carries. The default is the version of `gofastr` itself, so a build from a checkout has to name one.

## What each tab shows

| Tab | Shows |
| --- | --- |
| Page | The path, the state of the push stream (`/__gofastr/sse`), the loaded runtime modules, and each island, poll, widget and component. Point at a row to highlight its element. **Inspect** opens it in the Elements panel. |
| Signals | Each signal's name, value, scope (`page` or `app`) and how many elements show it. `untrusted` marks a value that is never rendered as HTML. |
| Requests | Each page load, `fetch` and XHR, with what made it, the status, the time it took, and the `X-Gofastr-*` response headers. A request to another origin shows its whole address. |
| Events | The events the runtime and the UI kit fire (`gofastr:*`, `action:*`, `overlay:*`, `pane-host:*`, `fui:widget-*`, `selection:change`, `hui:upload-*`), signal writes, and each message pushed over the stream, newest first. Tabs of one viewer can share a stream, so a message may be for another of them. |
| Logs | The server's log, newest first. Under `gofastr dev` new lines arrive about once a second. |
| Server | The Go type and source file of the open page, the build state, and every page of the app. |

The **Kind** of a request is one of:

| Kind | The request |
| --- | --- |
| `page load` | loaded a whole document |
| `navigation` | fetched a page for a link the runtime followed |
| `prefetch` | fetched a page before its link was followed |
| `pane` | fetched a page to open in a pane over the current one |
| `part` | fetched one part of a page |
| `poll` | came from `data-cui-poll` |
| `widget` | asked which widgets the new page has |
| `rpc` | came from another part of the runtime, such as `data-cui-rpc` |
| `style` | fetched component CSS |
| `live reload` | came from the `gofastr dev` live reload script |
| `fetch` | came from your own script |

The Logs and Server tabs call four read-only tools of the app's `/mcp` endpoint: `log_filter`, `app_find_route`, `app_pages` and `dev_status`. `gofastr dev` turns them on for an app on a loopback address ([dev MCP tools](dev-livereload.md#dev-loop-and-agents)).

## Server logs

The Logs tab shows what the app writes through [`battery/log`](log.md): `app.Logger()` lines, requests, panics and errors. It opens with up to 500 lines from before you opened it.

An app generated from a `gofastr.yml` registers `battery/log`. An app from `gofastr init` does not, so add it in `main.go`, after `framework.NewApp`, and run `go mod tidy`:

```go
fwApp.RegisterPlugin(log.New(log.Config{})) // github.com/DonaldMurillo/gofastr/battery/log
```

While the app rebuilds, the badge says `waiting for the server`. The lines you have stay, and the new process's lines follow. The panel stops asking while another DevTools tab is in front, and reads what it missed, up to the last 500 lines, when you come back.

The panel's reads of the log do not appear in it under `gofastr dev`. The three calls the Server tab makes do. An app with [`battery/telemetry`](telemetry.md) still counts them as requests to `/mcp`, and an app on GoFastr v0.102.0 or older logs them too.

An app that turned the log tools on itself (`EnableMCP: true`) gives its lines only to callers its gate lets in, an admin by default. Outside `gofastr dev` the tab reads the log when you open it, reload the page or press **Refresh**.

## What it can read

The extension's manifest asks for no permission and no site access. Chrome still lists "Read and change all your data on all websites" on its page, as it does for every extension that adds a DevTools panel. This one reads only the tab whose DevTools are open. Until you open the GoFastr tab, it only checks whether the page has the GoFastr runtime. It sends nothing to any server except those four calls to your own app, which it makes while the Logs or the Server tab is open. They carry the page's own CSRF token, as the app's own requests do.

From the first time you open the GoFastr tab until DevTools closes, a script in the page records its events. It wraps `__gofastr.setSignal` and `MessageEvent.data`. It undoes both 75 seconds after you close DevTools, or when the page reloads.

## Common mistakes

- **Looking for earlier events.** The panel records from the moment you first open the GoFastr tab, and requests from the moment you open DevTools. Open the tab, then reload the page.
- **The GoFastr tab is missing.** The page has no GoFastr runtime, or it loaded more than ten seconds after DevTools opened. Reload the page with DevTools open.
- **The file picker does not show the directory.** `~/.local` is hidden. Press **Ctrl+H** on Linux or **Cmd+Shift+.** on macOS, or write the extension to a visible directory.
- **Chromium from snap cannot load the directory.** It cannot read hidden directories in your home. Use `gofastr devtools ~/gofastr-devtools`.
- **The Server tab says the tools do not answer.** The app does not run under `gofastr dev`, it listens on a non-loopback address, or `GOFASTR_DEV_MCP=0` or `--no-mcp` turned them off.
- **The Logs tab says the server gives out no log lines.** The app does not register `battery/log`, it does not run under `gofastr dev`, or its log tools refuse you.
- **A line you printed is not in the Logs tab.** `fmt.Println` writes to the terminal, not to the log. Use `app.Logger()`. A panic's stack is in the terminal too.
- **Two GoFastr tabs share the events.** Two copies of the extension are on, one from a store or a release and one you wrote with the command. Remove one of them.
- **The command says the directory is not empty.** It writes only to an empty directory or over its own files. Name another directory.
