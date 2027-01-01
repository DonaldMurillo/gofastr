# Desktop apps (`battery/desktop`, experimental)

> **Experimental:** `battery/desktop` targets macOS (arm64/amd64), Windows (amd64), and Linux (amd64/arm64) with pure-Go (`CGO_ENABLED=0`) native webview shells. APIs may still change before v1.

`battery/desktop` wraps a normal GoFastr web app in a native desktop window (WKWebView on macOS, WebView2 on Windows, WebKitGTK on Linux) over an authenticated loopback server — no Electron, no Node, no CGO.

## Quickstart

```go
import (
	"log"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
	"github.com/DonaldMurillo/gofastr/battery/desktop/native"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func main() {
	opts, err := desktop.AppOptions("dev.gofastr.notes")
	if err != nil {
		log.Fatal(err)
	}
	site := app.NewApp("Notes")
	site.Register("/", &HomeScreen{}, nil)

	fwApp := framework.NewUIHostApp(uihost.New(site), opts...)
	// Register entities and routes BEFORE RegisterBattery.
	d := native.New(desktop.Config{
		ID:              "dev.gofastr.notes",
		Title:           "Notes",
		RememberWindows: true,
	})
	fwApp.RegisterBattery(d)
	log.Fatal(d.Run(fwApp)) // Run owns app.Start and graceful Shutdown
}
```

Use `desktop.AppOptions(id)` to wire the per-app data directory (`app.db`, `secret`, `identity` via `framework/localapp`). The directory is `<os.UserConfigDir>/<id>`, created `0700`; set `GOFASTR_DESKTOP_DATA_DIR` (`desktop.DataDirEnv`) to an absolute path to move the base, for example in tests. Never call both `app.Start` and `d.Run` (`d.Run` owns the full lifecycle).

`desktop.Config` fields to know:

- `Shell` is the native layer. `native.New(cfg)` fills it with the shell for the current GOOS. `desktop.New` with a nil `Shell` uses `desktop.NewUnsupportedShell()`, which answers `unsupported` on every platform; nothing registers a shell through `init`.
- `KeepIsolation` stops `Run` from setting `GOFASTR_ISOLATION=off` for the whole process. Leave it false unless the app runs its own process isolation.
- `Settings` is a `*desktop.WindowSpec` that turns on the app menu's Settings item and `windows.openSettings`. `New` panics on an invalid `Settings.Path`, menu or `Preferences` entry.

The main window's ID is `desktop.MainWindowID` (`"main"`).

The package layout: `battery/desktop` is the contract (`Shell`, `Window`, `NativeDriver`) plus capabilities, grants, app state and updates. `battery/desktop/macos`, `.../windows` and `.../linux` are the native shells, and `battery/desktop/native` picks one by GOOS. The contract never imports a platform package; a platform needs something from the contract exported from `battery/desktop` instead (`desktop.MenuPlan` and `desktop.PlanMenuBar` resolve the menu bar for native rendering).

For a server-only Linux image (Alpine / `scratch`) that shares code with a desktop app, build with `-tags gofastr_nodesktop` so no GTK dynamic loader dependency is linked.

## How the window authenticates

The native bootstrap and typed bridge (`window.__gofastr_desktop`) inject only into the top frame of main and secondary windows — never iframes.

Any local process can discover a loopback port, so every request must carry a credential only the launched window holds:

1. `New` mints a 32-byte random boot token (never logged).
2. `Run` navigates the new window to `/__gofastr/desktop/enter?t=<token>` (single-use, constant-time compared).
3. The handler sets the `__gofastr_desktop_<session value>` cookie (`HttpOnly`, `SameSite=Strict`, session lifetime) and redirects to `/`. Using a unique cookie name per running instance prevents two WebView2 instances sharing loopback cookies from overwriting each other. With `RememberWindows`, it redirects to the main window's last path instead.
4. An app-wide gate middleware armed by `Run` requires both the pinned `Host` header (blocking DNS rebinding from browser tabs) and that session cookie on every route, including pages and `/__gofastr/sse`.

For a single-user app, `battery/desktop` adds the `localapp` owner with the `admin` role to authenticated window requests. It skips that fallback if another owner extractor is installed, including by importing `battery/auth` or setting [`framework.WithOwnerExtractor`](auth.md#use-an-existing-login-for-row-ownership).

### Local callers with no window: `OpenPrefixes`

Other local processes (a CLI or helper script) have no window cookie and receive `403`. List paths that should bypass the window gate in `Config.OpenPrefixes` and protect them with your own auth (API key, bearer token, or `battery/auth`):

```go
d := desktop.New(desktop.Config{
	ID:           "dev.gofastr.notes",
	OpenPrefixes: []string{"/api"},
})
```

## Capabilities and permissions

Pages call native capabilities over the authenticated bridge (`__gofastr.desktop.<cap>.<method>(...)`). Sensitive capabilities prompt the user via a native OS dialog once and persist grants in `desktop_grants`.

| Capability | Methods | Permission |
| --- | --- | --- |
| `window` | `title`, `setTitle`, `snapshot`, `startDrag` *(WebView-only helper; not an HTTP bridge route)*, `setChrome`, `setPath` | none |
| `windows` | `open`, `openSettings`, `focus`, `close`, `list`, `post`, `broadcast`, `self` | none (`close` refuses `"main"`) |
| `dialogs` | `openFile`, `saveFile`, `openFolder` | none (user-mediated) |
| `clipboard` | `readText`, `writeText` | `clipboard:read`, `clipboard:write` |
| `notifications` | `show` | `notifications:show` |
| `fs` | `readText`, `writeText`, `stat`, `list`, `reveal`, `showFolder` | `fs:read`, `fs:write` |
| `tray` | `setTitle` | none |
| `state` | `get`, `set`, `delete`, `keys` | none (`page.` prefix only) |
| `preferences` | `get`, `set` | none (declared keys only) |
| `updates` | `check`, `install` | none / `updates:install` |

### File picker grants

`fs` can only touch paths returned by a `dialogs` call during the current session (or explicitly granted in Go via `Battery.AllowPath` / `Battery.AllowFolder`):
- `openFile` and `saveFile` grant only the exact returned file paths for `fs.stat`, `fs.readText`, and `fs.writeText` — never siblings or parent directories.
- `openFolder` grants `fs.stat`, `fs.readText` and `fs.list` on the picked folder and everything under it, and never `fs.writeText` (saving requires a `saveFile` dialog). Reads inside an allowed folder go through an `os.Root` opened on the path the folder resolved to when it was picked, so symlinks and `..` cannot escape, and a folder later replaced by a symlink elsewhere is refused.
- `fs.reveal` and `fs.showFolder` take any path `fs.stat` accepts, under the same `fs:read` permission.

### Showing a file in Finder, Explorer or the Linux file manager

After an export, show the user where the file went:

```go
fm := d.Shell().FileManager()
err := fm.Reveal(ctx, exportedFile)   // opens its folder with the file selected
err = fm.ShowFolder(ctx, exportsDir)  // opens the folder itself
```

Both take an absolute path that exists. They answer `invalid_input` for a relative path or a `ShowFolder` target that is not a folder, `not_found` for a missing one and `cancelled` when the context ends. Go code needs no grant; a page calls `fs.reveal` or `fs.showFolder` with a granted path. Neither ever opens the file or starts an app bundle.

When the folder is an `.app` or another package, Finder opens it with the first item inside selected. A package with nothing visible inside is selected in its parent folder instead.

> **Not tested yet:** Explorer on a real Windows computer ([#1210](https://github.com/DonaldMurillo/gofastr/issues/1210)). Finder on macOS and Linux are tested.

On Linux the shell asks the file manager over the session bus (`org.freedesktop.FileManager1`: GNOME Files, Dolphin, Nemo, Caja and others). When none answers, both calls open the folder in the default folder app, without selecting the file, and answer `unsupported` when there is no such app.

### Notifications and what a click opens

Give a notification a `Path` and a click opens it in the main window:

```go
err := d.Notify(ctx, desktop.Notification{
	Title: "Report ready",
	Body:  "Click to read it",
	Path:  "/reports/42",
})
```

A page does the same with `__gofastr.desktop.notifications.show({title, body, path})`.

- A click shows the main window if it is hidden or minimised, brings it to the front and opens the path once. Without a path it only brings the window to the front.
- `Path` follows the rules for deep links: a path inside the app, at most 2048 bytes. Another origin, a script address or a `..` segment answers `invalid_input`.
- Clicks wait until the page has loaded, in order with deep links. At most 16 wait; past that the oldest is dropped.

macOS asks the person once whether the app may show notifications. The first `Notify` waits for the answer, for at most ten minutes, and later ones wait behind it. So call it with a context you can cancel, or from a goroutine of its own. If the person refuses, `Notify` answers `unsupported`.

To decide yourself, set `Config.OnNotificationClick`. Return a path to open, `""` to only show the window, or `false` to leave the window alone. Return quickly: later clicks and deep links wait.

```go
OnNotificationClick: func(n desktop.Notification) (string, bool) {
	if n.Title == "Sync finished" {
		return "/activity", true
	}
	return n.Path, true
},
```

| System | Needs | A click after the app has quit |
| --- | --- | --- |
| macOS | An app bundle with at least an ad-hoc signature | macOS starts the app, which then opens the path |
| Windows | `Config.Tray` | Nothing: the notification belongs to the running app |
| Linux | libnotify, and a notification service that supports actions | Nothing: the notification belongs to the running app |

Windows does not say which notification was clicked. The app takes the one Windows last put on screen. If that is not clear, for example for an older one in the notification centre, a click only shows the window. A Linux notification service without actions still shows notifications, but a click does nothing.

> **Not tested yet:** clicking a notification on a real Windows computer. macOS is tested with a packaged app, and Linux on X11 and on GNOME with Wayland. On Wayland the desktop decides whether the window may come to the front.

A shell of your own reports a click by calling `WindowConfig.OnNotificationClick` with the notification it showed. One that never calls it keeps working as before.

Register custom Go capabilities before `Run` with `Register(Capability)` (the registry freezes when the window opens). A plugin does it from its `Init`: `desktop.FromApp(app)` returns the battery (and an error when none is registered), then call `Register` on it.

Every HTTP bridge call goes through one POST route (`/__gofastr/desktop/call/{cap}/{method}`)—except `window.startDrag`, which posts directly over the WebView native message channel (calling `/__gofastr/desktop/call/window/startDrag` returns `404`)—and fails with one of a closed set of error codes: `denied` (`desktop.CodeDenied`), `unsupported`, `invalid_input`, `cancelled`, `not_found`, or `internal`. A 5xx body never carries internal error text.

`state` keys a page can reach start with `page.`; the battery's own `windows` and `settings` entries are never page-reachable. Every `state.set` and `state.delete` broadcasts a `state_changed` event with the key, so other windows can listen with `__gofastr.desktop.on('state_changed', fn)`.

## Chrome, menus, widgets, and deep links

- **Native chrome & `desktopui`:** set `WindowStyle.Chrome` (`ChromeUnified`, `ChromeHiddenTitle`, `ChromeNone`) and `Material` (`MaterialSidebar`, `MaterialWindow`, `MaterialGlass` on macOS/Windows 11). Mark borderless drag regions with `data-cui-window-drag` (and clickable controls inside them with `data-cui-window-no-drag`). Pair with `battery/desktop/ui` (`desktopui.ThemeFor`, `desktopui.Layout`, `WindowLayout`, `WidgetLayout`).
- **Menus & tray:** declare native menu bars and tray menus in `Config`. Use `Role: "quit"` for Quit rather than writing a custom quit handler. `Checked: true` on a `MenuItem` draws a check mark beside it on macOS; it is fixed when `desktop.New` runs, and the other shells ignore it. A row with `Navigate` opens its page in the main window and shows that window if it was hidden.
- **Standard macOS menus:** the app menu has Hide (⌘H), Hide Others (⌥⌘H) and Show All, and a Window menu has Minimize (⌘M) and Close (⌘W). The page no longer sees those keys. Give one of your own menu items the same `Key` to take it over; a menu you title `Window` replaces the standard one. Closing the main window quits the app unless `Tray.CloseHidesWindow` is set.
- **Dock icon (macOS):** a click on the Dock icon shows a hidden main window and restores a minimised one. It changes nothing while the main window or another window is visible; floating widgets (`Style.Panel`) do not count. An app with `Tray.HideDock` has no icon to click.
- **Cross-window events:** `Battery.Emit(name, payload)` broadcasts to every open window (guarded to the app's own origin); `Battery.EmitTo(id, name, payload)` targets one window. Pages listen with `__gofastr.desktop.on(name, fn)` and know their own ID via `__gofastr.desktop.windowID`.
- **Deep links:** set `Config.DeepLink` (`Scheme: "my-app"`, optional `OnDeepLink`) and pass `--scheme=my-app` to `gofastr desktop build` to route custom URL schemes into client-side navigation and `deep_link` events. A link waits until the page's runtime and desktop module have loaded, then navigates and emits `deep_link` once; the event is not replayed, so register `__gofastr.desktop.on('deep_link', ...)` as soon as the page loads.
- **App state & preferences:** `Battery.State()` (`battery/desktop/appstate`) stores debounced JSON key-value data in `state.json` (`0600`). Declare typed settings in `Config.Preferences`, read them via `d.Preferences()`, and mount `desktop.PreferencesScreen` at `/settings`.
- **Auto-update (macOS, Windows & Linux):** configure `Config.Update` (`FeedURL`, ed25519 `PublicKey`). Updates verify feed signature, expiry, SHA-256 and bundle version/ID, and on macOS and Windows the code signature, before swapping and relaunching. An unsigned Windows app, and a macOS app with no signing identity that sets `Config.Update.MacOSAllowAdHoc`, rely on the feed signature alone. One install runs at a time across every open instance of the app; an instance that started before another one updated the app answers that it must restart.
- **Auto-update on Linux:** only an app installed with `gofastr desktop install` updates; a plain executable or an extracted archive answers `unsupported`. Publish the `--format=tar.gz` archive with `gofastr desktop feed --platform linux-amd64` (or `linux-arm64`). The update replaces the whole installed directory, verifies every file against the archive's `manifest.json`, writes a fresh install receipt, and relaunches, so `gofastr desktop uninstall` still removes it. ELF binaries carry no signature: the feed's ed25519 signature, which pins the archive's SHA-256, is the publisher check. An update that changes `--name` or `--scheme` is refused, because the installed desktop entry carries both; reinstall to change them. The previous version stays beside the installation as `<id>~old` until the next launch, and `gofastr desktop uninstall` removes it too. The download is capped at 256 MiB and the executable inside at 1 GiB. Linux versions are `--version` numbers such as `1.4.2`, so a pre-release such as `1.5.0-beta.1` cannot ship on Linux. A damaged installation turns updates off and logs why; reinstall it to turn them back on.

## Running on Linux desktops

- **Camera and microphone:** the app's own pages may use them and nobody is asked. Screen capture is refused, and so are pages from any other site. The page also needs `camera=(self)` or `microphone=(self)` in its `Permissions-Policy`, which GoFastr closes by default.
- **Window position:** Wayland does not let an app place its window. `Window.SetFrame` applies the size and, when a position was asked for, answers `unsupported`; `Window.Frame` reports `X` and `Y` as 0. X11 applies both.
- **Tray icon:** a PNG of up to 1024x1024. One larger than 256 pixels on a side is scaled down before it is sent.
- **GNOME has no tray of its own.** The icon shows when the AppIndicator extension is on, as it is in Ubuntu. Without a tray, `CloseHidesWindow` does nothing, so closing the window quits the app.
- **If the session bus goes away,** the app keeps running without its tray and notifications.

### The page sandbox

WebKitGTK can run pages in a sandbox made of user namespaces, with `bwrap` and `xdg-dbus-proxy`. The shell turns it on wherever it can start. Where it cannot, the app still runs and logs `pages run without WebKit's sandbox` with the reason.

Ubuntu 23.10 and later keep user namespaces from programs that have no AppArmor profile, so the sandbox is off there until you add one. Save this as `/etc/apparmor.d/field-notes`, with your app's name and the real path of its executable, not of the launcher script:

```
abi <abi/4.0>,
include <tunables/global>

profile field-notes /usr/lib/field-notes/field-notes flags=(unconfined) {
  userns,
}
```

Then load it with `sudo apparmor_parser -r /etc/apparmor.d/field-notes` and start the app again. The profile limits nothing else: it only lets this one program make user namespaces. Keep the executable in a folder only the administrator can write, as a `.deb` does, or any program the user runs could take its place and the permission with it.

> **Not tested yet:** a real camera or microphone on Linux (tests use WebKit's mock devices), and this profile on an installed app.

## Links, downloads, uploads and the camera on macOS

The macOS window answers what a browser tab would, within the app's own origin:

| The page does | The window does |
| --- | --- |
| Follows a link to another site in the same tab | Refuses it, as before |
| Opens another `http` or `https` site in a new window (`target="_blank"`, or `window.open` from a click) | Opens it in the default browser |
| Opens one of its own pages in a new window | Loads it in the same window. A response that is not HTML, such as a PDF, is downloaded instead |
| Opens a new window with a form post, a blank URL or another scheme such as `mailto:` | Refuses it |
| Links to its own file or `blob:` URL with `download`, or gets a response marked as an attachment or of a type WebKit cannot show | Asks where to save it, then downloads it |
| Has an `<input type="file">`, with or without `multiple` or `webkitdirectory` | Opens the file panel |
| Asks for the camera or microphone | Allows its own pages; macOS still asks the person the first time |

A download from another site or a `data:` URL is refused; use a `blob:` URL for a file made in the page. A download that replaces a file is written to a hidden folder beside it first, so the old file stays until the new one is complete. The Tab key also stops on links.

A bundle that uses the microphone or camera needs the sentence macOS shows with its question, or macOS ends the app when it asks:

```sh
gofastr desktop build --id dev.example.notes --name Notes \
  --mic-usage "Record voice notes" --camera-usage "Scan labels"
```

With `--notarize`, also pass `--entitlements` with a plist that sets `com.apple.security.device.audio-input` or `com.apple.security.device.camera` to true. The build warns when they are missing.

## The `gofastr desktop` verbs

| Verb | Purpose |
| --- | --- |
| `gofastr desktop run` | Build and launch the desktop app in dev mode |
| `gofastr desktop build --id <rev.dns> --name <Name>` | Package a `.app` bundle (macOS, ad-hoc signed by default; `--sign`, `--notarize`, `--zip`, `--scheme`, `--mic-usage`, `--camera-usage`), `.exe` + `WebView2Loader.dll` (Windows; `--sign`, `--zip`), or ELF / `--format=deb` / `--format=tar.gz` (Linux). See [what a person can install without a terminal](#files-a-person-can-install-without-a-terminal). `--resources=<dir>` packages [files and helper programs](#shipping-files-and-helper-programs-with-the-app). Use `--launch-args` + `desktop.LaunchArgs` when desktop mode is a subcommand. |
| `gofastr desktop install / uninstall` | Per-user Linux install/uninstall of an extracted `tar.gz` bundle; an installed app can auto-update. It refuses a folder on the way that other people can write to. A group-writable one, which Ubuntu makes by default, is fine when the group is your own and has nobody else in it |
| `gofastr desktop types` | Generate `desktop.d.ts` TypeScript definitions for registered capabilities |
| `gofastr desktop keygen -o <path>` | Mint an ed25519 keypair for signed update feeds |
| `gofastr desktop feed --key ... --version ... --platform ... --archive ... --url ...` | Build and sign `manifest.json` + `manifest.json.sig`; `--archive` is the `.app` zip (macOS), the `--zip` output (Windows) or the `--format=tar.gz` archive (Linux) |

### Files a person can install without a terminal

| System | Build with | What the person does |
| --- | --- | --- |
| macOS | `--sign=<Developer ID> --notarize` | Opens `<Name>.zip` and moves the app to Applications |
| macOS, not notarized | `--zip`, on a Mac, where the app gets at least an ad-hoc signature | The same, then allows the app in System Settings, Privacy & Security, because macOS blocks it the first time |
| Windows | `--zip` | Extracts the `.zip` in Explorer and opens `<Name>.exe`. Without a signature SmartScreen may warn first |
| Debian, Ubuntu and systems built on them | `--format=deb --maintainer="Name <email>"` | Opens the `.deb`, which starts the system's software installer |

The `.deb` is written in Go, so it can be built on any Linux machine without `dpkg`. It installs for every user of the computer: the app under `/usr/lib/<package>`, a command `/usr/bin/<app id>`, a menu entry, an icon and, with `--scheme`, the link handler. It runs no install scripts. The package name is the app id in lower case, `--maintainer` is public inside it, and it asks the system for GTK 3 and WebKitGTK 4.1 (Debian 12, Ubuntu 22.04 or later). It is not signed: people trust it for where they got it, unless you serve it from a signed apt repository.

**An app installed from a `.deb` does not update itself.** Its files belong to the administrator, so `InstallUpdate` answers `unsupported`. Publish a new `.deb` with a higher `--version`; opening it replaces the installed one. For self-updating apps, and for other Linux distributions, use `--format=tar.gz` with `gofastr desktop install`. Install an app one way only: with both, the menu shows the per-user copy.

### Shipping files and helper programs with the app

`gofastr desktop build --resources=<dir>` copies a folder into the packaged app: data files, command-line tools, anything too large or not suited to `go:embed`. `desktop.ResourceDir` finds it at run time:

```go
dir, err := desktop.ResourceDir()
if err != nil {
	return err
}
out, err := exec.CommandContext(ctx, filepath.Join(dir, "bin", "converter"), input).Output()
```

> **Not tested yet:** any packaged app with this folder on a real Windows computer ([#1210](https://github.com/DonaldMurillo/gofastr/issues/1210)), its signing and its updates included. macOS (including notarization on a second Mac) and Linux are tested.

- **Where it goes:** `Contents/Resources/resources` in a macOS bundle, `<Name>.resources` beside `<Name>.exe`, `resources/` in a Linux archive. A `.deb` keeps the Linux layout under `/usr/lib/<package>`. Linux needs `--format=deb` or `--format=tar.gz`: a plain executable carries no folder.
- **While developing:** `gofastr desktop run` packages nothing. Set `GOFASTR_DESKTOP_RESOURCES` to the absolute path of the folder. A packaged app ignores the variable, so nothing in a user's environment can point it at other programs.
- **What it can hold:** regular files with printable UTF-8 names without a backslash, up to 20,000 of them, each up to 1 GiB. A link is refused; package a copy of its target. An empty folder is left out. A macOS build also refuses an `.app`, `.framework`, `.xpc` or `.bundle` inside, which codesign must sign as a whole.
- **Executable files:** a macOS or Linux build keeps each file's execute bit, so set it on your helper programs. `gofastr desktop build` packages for the system it runs on; build each helper for that system and the architecture you package for.
- **Signing on macOS:** every program and library in the folder is signed before the bundle, with the same identity, hardened runtime and `--entitlements`. If one fails to sign, the build reports it as it does for the app.
- **Signing on Windows:** `--sign` also signs each `.exe` and `.dll` in the folder that has no signature. The app's executable carries a digest of the folder, and an update whose folder does not match it is refused.
- **On Linux:** `manifest.json` in the `tar.gz` lists every file, so install, update and uninstall check, replace and remove them with the app. The package manager does this for a `.deb`.
- **Read only:** an update replaces the folder, and a changed file breaks the macOS signature and makes a Linux uninstall refuse. Write to the app's data directory instead.
- **Updates:** the folder counts towards the 256 MiB download limit. In a `.zip`, which macOS and Windows updates use, no single file may be over 256 MiB either, even when it compresses well: `gofastr desktop feed` refuses such an archive. On Windows, stop helpers that are still running before the user installs an update, because Windows does not replace a folder in use; the update is then undone. Apps already released with a GoFastr older than this flag cannot update to a build that has the folder on Windows or Linux. Release one version without `--resources` first, or ask those users to install again.

## Testing

Use `battery/desktop/desktoptest` (`desktoptest.Run(t, app, d)` with `desktop.Config{Shell: desktoptest.NewShell()}`) to test the real boot handshake, cookie gate, Host pin, menus, tray, permissions, and capabilities in pure Go on any OS with no native window. Set `GOFASTR_DESKTOP_DATA_DIR` (for example `t.Setenv(desktop.DataDirEnv, t.TempDir())`) before calling `desktop.AppOptions`.

The harness plays three roles:

- the page: `h.Get`, `h.Post`, `h.Call(cap, method, input)` (then `AssertOK(t)` or `AssertCode(t, desktop.CodeDenied)`), and `h.Stranger()` for a local caller with no window cookie;
- the user: `h.ClickMenu`, `h.ClickTray`, `h.PressKey`, `h.OpenSettings`, `h.CloseWindow`, `h.MinimizeWindow`, `h.ClickNotification(title)`, `h.ClickDock`, and `h.Answer` for the next permission prompts;
- the record: `h.Shell.Notifications()`, `h.Shell.FileManagerCalls()`, `h.Events()`, `h.Navigations()`.

For full WebView e2e runs on macOS, use `desktoptest.NativeMain` and `desktoptest.Native(t)` with `-tags desktop_e2e`; the native shell exposes a `desktop.NativeDriver` that fires menus and tray rows by title.

## Common mistakes

- **Calling both `app.Start` and `d.Run`:** `d.Run` owns startup and shutdown; calling both starts two servers.
- **Mounting `uihost` after `app.RegisterBattery(d)`:** register entities and mount `uihost` before registering the desktop battery.
- **Registering capabilities after `Run`:** the capability registry freezes when the window opens; register inside `Init` or before `Run`.
- **Widening `fs` access instead of using `dialogs`:** the session allow-list is the core sandbox boundary between the webview and the user's disk.
- **Declaring a custom Quit menu handler instead of `Role: "quit"`:** let the shell own quit so menus and shutdown hooks run once cleanly.
- **Linking `battery/desktop/native` into a static Alpine/scratch server image:** pass `-tags gofastr_nodesktop` for headless Linux server builds.

### Local ticket assistant example

Run `go run ./examples/ai-desktop` to exercise a simulated provider by default behind
the Desktop permission gate. The example serves its script at `/panel.js`.
The `tickets` capability requires the installation owner. Inference requires
`tickets:assist`. Owners can cancel and disconnect after denying inference.
A `problem` value indicates catalog, reconnect or revocation trouble.
Pass `provider` (demo, plan or api) to `connect` to obtain identity and
models. Only demo is enabled by default. The example flags `-chatgpt`
and `-api-model` opt into plan and API billing respectively. See the AI
providers guide before connecting a real account. The `usage` method calls
`aivault.ManageUsage(ctx)` for the fixed ChatGPT usage URL in the system
browser. The `summarize` method takes the connected provider and model
and returns text,
`cancel` stops the active operation and `disconnect` ends the selected connection.
The main window receives provisional text deltas on `ticket_delta`. These methods
exist only in the example. No AI authorization is granted by app sign-in.

In Ticket desk, pass `tickets` as a list of visible ticket IDs with
`provider` and `model`. The `draft` method returns a review ID and a
validated title and body. The `confirm` method takes the same provider
and the review ID in `review`. It requires `tickets:create` and consumes
the draft once. The optional `-serve` mode exposes authenticated GET
and POST on `/field-guide/tickets` at 127.0.0.1:17861. Use `-shared`
with the same random TICKET_DESK_SESSION in the desktop process to
read and write the project. The example README includes a macOS
subscription trial and describes the single-project security boundary.
