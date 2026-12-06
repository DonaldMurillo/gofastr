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
  device holds the name. If one does, it logs an error and announces
  nothing. Pick another `Name`; the battery does not rename itself.
- It answers A and AAAA queries for the name with the addresses of the
  interface the query came in on, or with the one address the app
  listens on. When the app shuts down it tells the network to forget
  the name.
- It shares UDP port 5353 with the OS's own responder (Avahi,
  mDNSResponder). A firewall that drops UDP 5353 hides the name.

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
	LocalCA: &framework.LocalCAConfig{Dir: "/var/lib/shop/ca"},
}))
```

What it does:

- On first start it creates `Dir` (owner-only) and writes `ca.pem`, the
  authority's certificate and private key (owner-only), and `ca.crt`,
  the certificate alone.
- The app's certificate covers `localhost`, `127.0.0.1`, `::1`, the
  machine's name under `.local`, and every private address of the
  machine. Add more with `Hosts`, such as `nas.home.arpa`. A
  `battery/mdns` name is added for you.
- The certificate lasts 90 days and lives only in memory. The app
  issues a new one at start, after 60 days, and on the first connection
  after the machine gets a new address (it looks at most once a
  minute).
- The authority can only vouch for names under `localhost`, `local`,
  `lan`, `home`, `home.arpa` and `internal`, and for loopback, private
  (`10/8`, `172.16/12`, `192.168/16`, `fc00::/7`), shared (`100.64/10`)
  and link-local addresses. These limits are written into `ca.crt` as
  X.509 name constraints. A device that trusts `ca.crt` still refuses a
  certificate for `bank.example.com` signed with a stolen `ca.pem`.
  `Hosts` entries outside the list fail `Start`. The list is fixed when
  the authority is made: a later GoFastr release that changes it
  changes only authorities made after it.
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
names (such as `"shop.local:8080"`), and `Config.OpenPrefixes` lets
requests without that cookie reach the paths it lists, which the app
must then authenticate itself. Everything else, `/__gofastr/` included,
still answers `401` to other devices. To serve a household or an
office, run the app as a normal server instead.

## Common mistakes

- **Binding `127.0.0.1` and wondering why the phone cannot connect.**
  Listen on `0.0.0.0` or the machine's LAN address.
- **Guest Wi-Fi or "AP isolation".** Many routers stop devices on the
  guest network from reaching each other. Put both on the main network.
- **Moving `Dir` to a temporary directory.** A new authority on every
  boot means reinstalling `ca.crt` on every device.
- **Using `LocalCA` for a name the internet can reach.** It refuses
  public names. Use `AutoCert` for those.
