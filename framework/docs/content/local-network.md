# Apps on a local network

This page covers an app that runs on a machine in a home or office and
is opened from other devices on the same network: phones, laptops, a
tablet on the wall. It needs three things. The app must listen on the
network, devices need a name to type, and some browser features need
HTTPS.

## Pick where it runs

| Machine | Use | Starts on boot |
|---|---|---|
| A spare Linux box: Raspberry Pi, NAS, mini PC | `gofastr deploy user@192.168.1.50` ([Deployment](deploy.md#one-server-over-ssh-gofastr-deploy)); with HTTPS, the box needs `curl` for the health check | yes, as a systemd service |
| Your own computer, for yourself | `battery/service` ([Services](service.md)) | at login |
| A quick try from a phone | `go run .` with the app listening on `0.0.0.0` | no |

`gofastr deploy` builds for the server's CPU: 64-bit x86 and ARM, and
32-bit ARM (`armv6l`, `armv7l`, `armv8l`), which covers every Raspberry
Pi. It needs only SSH, systemd and sudo on the box.

## Listen on the network

`app.Start(":8080")` and `app.Start("0.0.0.0:8080")` listen on every
interface. `app.Start("127.0.0.1:8080")` answers only the machine
itself. `gofastr deploy` listens on every interface.

Open the port in the machine's firewall: `sudo ufw allow 8080/tcp` on
Ubuntu or Raspberry Pi OS. macOS and Windows ask the first time the app
listens.

`gofastr dev` on `0.0.0.0` turns live reload and the dev MCP endpoint
off, because both would be open to the network
([dev live reload](dev-livereload.md)).

## Development previews

Run from your app's project root. Sharing is off by default. Both modes
keep rebuilding on save and disable dev MCP, live reload and the dev
layout overlay for the app. Refresh the browser manually.

### Preview on your LAN

Set up app authentication with `battery/auth` or an equivalent mechanism
before opening the listener to other devices.

```sh
gofastr dev --share=lan --addr=0.0.0.0:8080
```

Use a specific private IP in `--addr` to limit the listener to that
interface. The CLI prints private IP URLs once the GoFastr app is
listening. It uses the app's HTTP or HTTPS scheme and the bound port.
If the app registers `battery/mdns`, its startup log also reports the
configured `.local` URL. Try the IP URL if the name fails to resolve.
If neither opens from a phone on the same Wi-Fi, check the app port in
the host firewall and whether the Wi-Fi network isolates clients.
For HTTPS with `LocalCA`, follow the per-device trust steps below.
LAN access uses your app's normal authentication.

### Preview remotely with Cloudflare

Install [cloudflared](https://developers.cloudflare.com/cloudflare-one/networks/connectors/cloudflare-tunnel/downloads/)
and put it on `PATH`. Running this command opts in to a temporary
[Quick Tunnel](https://developers.cloudflare.com/tunnel/get-started/quick-tunnels/)
without an account or domain.

```sh
gofastr dev --share=cloudflare --share-routes='/login,/assets/*'
```

Use an HTTP GoFastr app on loopback with initial setup complete. If
the app opens its first-run setup, the preview stays closed until setup
finishes. The command exits if the app is not ready within 45 seconds;
finish setup under plain `gofastr dev`, then restart with `--share`.
Cloudflare terminates HTTPS and carries traffic to a separate local
preview gateway. GoFastr prints the public URL after an HTTPS probe
reaches that gateway. Visitors open the URL and enter the pairing code
from the private file named in the terminal. Share the code privately.
The code and browser access expire after one hour. Stop the command to
revoke access immediately. Rebuilds keep the URL and sessions and
temporarily return an unavailable response while the app is down.
If `cloudflared` exits, restart the command for a new URL and code.

The gateway permits `/`, the core GoFastr JavaScript and CSS assets
(including `/__gofastr/visitor.js` for shared pages),
and the runtime modules components load on demand
(`/__gofastr/runtime/<name>.js`, GET and HEAD only).
Add the specific app routes and asset directories visitors need with
`--share-routes`. Review each path, especially custom admin or credential
handlers, before adding it. The gateway blocks framework dev routes,
MCP, setup, debug routes and common administrative paths. It checks
same-origin writes and preserves app login, cookies and middleware.
For HTML served through the preview, the gateway maps a single
`no-referrer` policy to `same-origin` so native forms keep working
in Chromium without sending referrers to other sites.
Relative redirects and host-only app cookies work with the preview
hostname. Configure app host and origin allowlists for that hostname
where required. External auth callbacks, cookies bound to another
domain and localhost-specific checks may require app changes.

Quick Tunnels have no uptime guarantee, allow up to 200 in-flight
requests, and do not support SSE. The preview gateway also rejects
WebSocket upgrades and service workers. Framework runtime endpoints
such as server actions and island sessions are outside the allowed
assets, so use this mode for pages and routes that work without them. Cloud sandboxes need outbound
HTTPS and DNS plus TCP port 7844 to
[Cloudflare Tunnel endpoints](https://developers.cloudflare.com/cloudflare-one/networks/connectors/cloudflare-tunnel/configure-tunnels/tunnel-with-firewall/).
Named tunnels have a separate setup in Cloudflare.

Add `--share-qr` in either mode to render a URL-only QR using an
installed `qrencode`. Add `--json` for one readiness document on
stdout with `status`, `mode`, `urls` and, for Cloudflare, `expires_at`.
If the command fails before that, for example because `cloudflared` is
missing, stdout gets one `{"error": "..."}` document instead and the
command exits non-zero. A failure after readiness writes nothing more
to stdout.
Logs and pairing-file instructions go to stderr in JSON mode. Both
modes run without prompts.

## A name instead of an IP address: `battery/mdns`

`battery/mdns` answers multicast DNS for one `.local` name, so devices
open `http://shop.local:8080`:

<!-- gofastr:compile
import "log"
import "github.com/DonaldMurillo/gofastr/framework"
-->
```go
import (
	"github.com/DonaldMurillo/gofastr/battery/mdns"
)

app := framework.NewApp()
names, err := mdns.New(mdns.Config{Name: "shop"}) // answers shop.local
if err != nil {
	log.Fatal(err)
}
app.RegisterBattery(names)
log.Fatal(app.Start("0.0.0.0:8080"))
```

- The battery starts once the app listens. On a loopback address it
  logs a warning and announces nothing.
- Before it answers, it asks the network three times whether another
  device holds the name. If one does, or one starts claiming it later,
  it logs an error and stops answering for it. Pick another `Name`; the
  battery does not rename itself.
- It answers A and AAAA queries for the name with the addresses of the
  interface the query came in on, or with the one address the app
  listens on. When the app shuts down it tells the network to forget
  the name.
- It shares UDP port 5353 with the OS's own responder (Avahi,
  mDNSResponder). A firewall that drops UDP 5353 hides the name.
- It ignores packets from senders that are not on the same network as
  the interface they came in on, so a machine with a public address
  does not answer the internet.

| `mdns.Config` field | Meaning |
|---|---|
| `Name` | Required. One label of letters, digits and hyphens, up to 63 characters, with or without `.local`. `"shop"` answers `shop.local`. |

macOS, iOS, Windows 10 and later, and Linux desktops with Avahi resolve
`.local` names. Some Android versions and some guest Wi-Fi networks do
not; there, use the IP address (`hostname -I` on Linux prints it).

## HTTPS on the network: `TLSConfig.LocalCA`

Browsers hold back some features from plain HTTP on any address other
than `localhost`: service workers (so no [PWA](pwa.md) install or offline
mode), the camera and microphone, the clipboard API, and `Secure`
cookies. No public authority will issue a certificate for `shop.local`
or `192.168.1.20`, so `LocalCA` keeps a private certificate authority on
the machine and issues the app's certificate from it:

<!-- gofastr:compile
import "github.com/DonaldMurillo/gofastr/framework"
stmt: _ = app
-->
```go
app := framework.NewApp(framework.WithTLS(framework.TLSConfig{
	// Relative to the working directory: ./ca under go run, and
	// /var/lib/<name>/ca under gofastr deploy.
	LocalCA: &framework.LocalCAConfig{Dir: "ca"},
}))
```

| `LocalCAConfig` field | Meaning |
|---|---|
| `Dir` | Required. Where the authority lives; created owner-only if missing. Keep it between restarts, and writable only by the app's user: whoever can write there can swap in an authority of their own. |
| `Hosts` | Extra names and addresses for the app's certificate, such as `nas.home.arpa`. Each must be under a permitted suffix or in a permitted range (below), or `Start` fails. |

What it does:

- On first start it creates `Dir` (owner-only) and writes `ca.pem`, the
  authority's certificate and private key (owner-only), and `ca.crt`,
  the certificate alone.
- The app's certificate covers `localhost`, `127.0.0.1`, `::1`, the
  machine's name under `.local` (`nas.local` for a machine named
  `nas.home.arpa`), and every private address of the machine. Add more with `Hosts`, such as `nas.home.arpa`. A
  `battery/mdns` name is added for you.
- The certificate lasts 90 days and lives only in memory. The app
  issues a new one at start and after 60 days. It looks at the
  machine's addresses at most once a minute, on a connection, so in the
  minute after the machine gets a new address a device may still get
  the old certificate; it gets the new one if it tries again after that
  minute. If the app cannot read the network interfaces, it keeps the
  certificate it has.
- The authority can only vouch for names under `localhost`, `local`,
  `lan`, `home`, `home.arpa` and `internal`, and for loopback, private
  (`10/8`, `172.16/12`, `192.168/16`, `fc00::/7`), shared (`100.64/10`)
  and link-local addresses, and only for HTTPS servers: never for email,
  client sign-in or code signing. These limits are written into
  `ca.crt`. A device that trusts `ca.crt` still refuses a certificate
  for `bank.example.com`, a signed email or a signed program made with a
  stolen `ca.pem`. Inside those limits it can still sign for any local
  name or private address, such as `router.local` or `192.168.1.1`, so
  guard `Dir` like a password, and remove the CA from every device if
  `ca.pem` leaks. The app refuses a `ca.pem` without these limits, or
  with wider ones, so it never serves such a `ca.crt` to devices.
  `Hosts` entries outside the list fail `Start`. The list is fixed when
  the authority is made: a later GoFastr release that changes it
  changes only authorities made after it.
- The authority lasts ten years. After that `Start` fails and says to
  delete `ca.pem` and `ca.crt` so a new one is made.
- HTTPS takes over the app's port. A plain `http://` request to it gets
  `400`.

Keep `Dir` between restarts and back it up. If you delete it, the app
makes a new authority, and every device must install the new `ca.crt`.

### Trust the authority on each device

Each device installs `ca.crt` once. Copy it from `Dir`, or download it
from the app at `https://shop.local:8080/__gofastr/local-ca.crt`. The
browser warns on that first visit because it does not trust the
authority yet. Before you install the file, check that its SHA-256
fingerprint matches the `sha256` field in the app's startup log.

| Device | Steps |
|---|---|
| iPhone, iPad | Open the file, then Settings → General → VPN & Device Management → install the profile. Then Settings → General → About → Certificate Trust Settings → turn the authority on. |
| Android | Settings → Security → Encryption & credentials → Install a certificate → CA certificate (the menu names vary by maker). Chrome trusts it. Firefox needs "Use third party CA certificates" turned on in its secret settings. |
| macOS | Double-click `ca.crt`, add it to the System keychain, open it in Keychain Access and set "When using this certificate" to Always Trust. |
| Windows | Double-click `ca.crt` → Install Certificate → Local Machine → "Trusted Root Certification Authorities". |
| Debian, Ubuntu, Raspberry Pi OS | `sudo cp ca.crt /usr/local/share/ca-certificates/shop-local-ca.crt && sudo update-ca-certificates`. Chrome and Firefox on Linux keep their own lists: import it under Settings → Certificates → Authorities. |

For a certificate from somewhere else (your router, an internal
authority, a public name pointed at a LAN address), use
`TLSConfig.CertFile` and `KeyFile` instead ([Deployment](deploy.md#serving-https-from-the-app)).

## Sign-in for other devices

An app other people open needs accounts: use `battery/auth`
([Authentication](auth.md)) as on any server.

`battery/service` is different. Its pages are for the person signed in
on that computer: the session cookie comes from `<app> service open` on
that machine. `Config.BindAddress` (such as `"0.0.0.0"`) makes the
daemon listen beyond loopback, `Config.AllowHosts` accepts extra `Host`
names (such as `"shop.local:8080"`; besides those, only `localhost`,
`127.0.0.1`, `[::1]` when `BindAddress` is `"::"`, and a specific
`BindAddress`, each with the daemon's port, pass, and any other `Host`
gets `403`), and `Config.OpenPrefixes` lets
requests without that cookie reach the paths it lists, which the app
must then authenticate itself. Everything else, `/__gofastr/` included,
still answers `401` to other devices, except the sign-in endpoint
`/__gofastr/service/login`, which takes only the one-time token
`service open` makes. To serve a household or an
office, run the app as a normal server instead.

## Common mistakes

- **Binding `127.0.0.1` and wondering why the phone cannot connect.**
  Listen on `0.0.0.0` or the machine's LAN address.
- **Guest Wi-Fi or "AP isolation".** Many routers stop devices on the
  guest network from reaching each other. Put both on the main network.
- **Running a deployed app's `Dir` from a path the app cannot write.**
  An absolute `Dir` such as `/var/lib/shop/ca` is created if missing, so
  the app's user must be able to write the nearest folder on that path
  that exists (under `/var/lib`, usually only root can). A relative `Dir`
  such as `ca` lands in `/var/lib/<name>/ca` under `gofastr deploy`,
  which the app can write.
- **Moving `Dir` to a temporary directory.** A new authority on every
  boot means reinstalling `ca.crt` on every device.
- **Using `LocalCA` for a name the internet can reach.** It refuses
  public names. Use `AutoCert` for those.
