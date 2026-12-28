package devcmd

import (
	"fmt"
)

func printDevUsage() {
	fmt.Println(`Usage: gofastr dev [--addr=<host:port>] [--dir=<path>] [--pkg=<path>] [--no-a11y] [--no-mcp] [-p <port>] [--share=lan|cloudflare]
       gofastr dev mcp [--dir=<path>]

Builds and runs the server, rebuilding and hot-reloading on file changes.
GOFASTR_DEV=1 is injected so the app wires livereload.

--addr=<host:port>  listen address (default localhost:8080); -p <port> is a short form
--dir=<path>        project root: watch root and server cwd (default .)
--pkg=<path>        package to build, relative to --dir (default .)
--no-a11y           skip the accessibility gate (.ui.go sandbox gate still runs)
--no-mcp            turn off the dev MCP tools and the build and output record behind them
--share=lan         print LAN preview URLs from an explicit non-loopback --addr
--share=cloudflare  opt in to a paired Cloudflare Quick Tunnel on a loopback app
--share-routes=<paths>  comma-separated Cloudflare app paths or /directory/* entries
--share-qr          render the first ready URL using qrencode on PATH
--json              emit one preview readiness (or startup error) document on stdout

gofastr dev mcp is the command an MCP client runs (new apps, except barebones,
ship it in .mcp.json). It connects the client to the gofastr dev of the same project and
stays connected while the app builds, fails or restarts. It gives an agent the
build state, a browser, requests with their SQL, the database and the app's
users. See gofastr docs dev-livereload.

See gofastr docs local-network for preview access and limits.`)
}
