# Background services (`battery/service`)

`battery/service` turns a GoFastr app into a local background daemon with a browser UI, managed by the OS service manager (`launchd` on macOS, `systemd --user` on Linux, Task Scheduler on Windows) — no root required. On Linux, run `service install` in a login of the user who will run it (SSH or the desktop): after `su` or `sudo` there is no systemd user session to install into.

## Quickstart

<!-- gofastr:compile
-->
```go
import (
	"context"
	"fmt"
	"os"

	"github.com/DonaldMurillo/gofastr/battery/service"
	"github.com/DonaldMurillo/gofastr/framework"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func main() {
	svc := service.New(service.Config{
		ID:   "dev.example.syncd",
		Name: "syncd", // executable base name: letters, digits, ., _, - (no spaces)
		Port: 47811,   // required: the loopback port the installed daemon listens on
	})

	// Dispatches `syncd service <verb>` or runs the app:
	err := svc.Run(context.Background(), os.Args[1:], func(rt service.Runtime) (*framework.App, error) {
		opts, err := rt.AppOptions()
		if err != nil {
			return nil, err
		}
		app := framework.NewApp(opts...)
		// Register entities, cron/queue jobs, and uihost screens...
		return app, nil
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
```

Like `battery/desktop`, `battery/service` opens an owner-only state directory (`app.db`, `secret`, `identity` via `framework/localapp`) and listens on loopback behind a local browser-auth gate so other local processes cannot freely call the daemon's UI or API. `svc.Run` closes the `app.db` that `rt.AppOptions()` opened before it returns, so don't use `app.DB` after `Run`.

The state directory is `<os.UserConfigDir>/<ID>` (`<ID>.dev` for a dev run), created `0700`. It holds `control.sock`, `secret`, `logs/service.log` and the app's files. Set `GOFASTR_SERVICE_DATA_DIR` to an absolute path to move the base directory. Tests should set it to a short temp path before `Run` or `AppOptions`: the control socket path is capped at 103 bytes (the AF_UNIX limit), and a long `t.TempDir()` path can pass it.

## Verbs

`svc.Run` adds a `service` subcommand to your binary:

| Command | Action |
| --- | --- |
| `<app> service install` | Copies the binary to its managed path, registers the user-level OS service, and starts it |
| `<app> service uninstall` | Stops the daemon, removes the OS service definition, and leaves user data intact |
| `<app> service start / stop / restart` | Controls the running daemon |
| `<app> service status` | Prints running state, PID, and listen address |
| `<app> service open` | Opens the authenticated browser UI (exchanges a short-lived local token for an HttpOnly session cookie) |
| `<app> service run` | Runs in the foreground (useful for local development and debugging) |
| `<app> service logs` | Tails the daemon's log. Use `-n 0 -f` to see only new entries. |
| `<app> service mcp` | Bridges stdio MCP to the running daemon with its local credential |

Distribute service binaries with `gofastr release --service` so the generated `install.sh` / `install.ps1` automatically run `<app> service install` (see [Release](release.md)).

## Listening beyond loopback

The daemon listens on `127.0.0.1` unless `Config` says otherwise:

| Field | Effect |
| --- | --- |
| `BindAddress` | The IP the daemon and the dev run listen on, such as `"0.0.0.0"` or `"192.168.1.20"`. A non-loopback address logs a warning at start. |
| `AllowHosts` | Extra `Host` header values the gate accepts, such as `"shop.local:8080"` or a reverse proxy's name. |
| `OpenPrefixes` | Paths (`"/api"`) a request without the session cookie may reach. The app authenticates those requests itself. `/__gofastr/` paths cannot be listed. |
| `InsecureTokenInURL` | Lets `service open --print` print a one-shot sign-in URL, for a headless machine reached over an SSH tunnel. |

A request gets `403` before anything else unless its `Host` is
`localhost:<port>` or `127.0.0.1:<port>` (and `[::1]:<port>` when
`BindAddress` is `"::"`), is in `AllowHosts`, or is a specific
`BindAddress` with the daemon's port (`192.168.1.20:47811` when
`BindAddress` is `"192.168.1.20"`). Other loopback names, such as
`127.0.0.2`, are refused too. Past that, other devices still get `401` on
every path outside `OpenPrefixes` except the sign-in endpoint,
`/__gofastr/service/login`, which trades the one-time token
`service open` makes for the session cookie. To serve
other people on the network, run the app as a normal server; see
[Local network](local-network.md).

## Agents over MCP

Because the daemon's HTTP `/mcp` route sits behind its browser session gate, dialing the loopback URL directly returns `401`. Instead, `battery/service` records `mcp_command` (`<exe> service mcp --state-dir <dir>`) in the local run registry (`framework/localrun`):

- Point Claude Code, Codex, or any stdio MCP host at `<app> service mcp`.
- The bridge reads the daemon's owner-only credential from its state directory and forwards JSON-RPC requests cleanly to the running daemon without weakening HTTP authentication.

## Common mistakes

- **Dialing the daemon's HTTP `/mcp` URL directly from an agent:** returns `401` by design. Use `<app> service mcp` (or read `mcp_command` from `localrun.List()`).
- **Running `service install` with `sudo`:** `battery/service` targets per-user OS service managers (`launchd` user agents, `systemd --user`), and `install` refuses to run as root.
- **Forgetting `rt.AppOptions()` inside the builder:** without it the app won't inherit the service's persistent state dir, SQLite DB, and session secret.
- **Expecting `service uninstall` to wipe `app.db`:** uninstall stops and removes the service registration while preserving user data.
