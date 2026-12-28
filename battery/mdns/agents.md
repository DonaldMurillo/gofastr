# battery/mdns

Answers multicast DNS (RFC 6762) for one `.local` name while the app
runs, so phones and laptops on the same network open
`http://shop.local:8080` instead of an IP address.

**Use this when** the prompt mentions: local network, LAN, home server,
Raspberry Pi, homelab, office network, `.local` name, Bonjour,
zeroconf, Avahi, "reach the app from my phone".

**Import:** `github.com/DonaldMurillo/gofastr/battery/mdns`

**Shape:**
```go
names, err := mdns.New(mdns.Config{Name: "shop"}) // answers shop.local
if err != nil {
    log.Fatal(err)
}
app.RegisterBattery(names)
if err := app.Start("0.0.0.0:8080"); err != nil { // a loopback bind announces nothing
    log.Fatal(err)
}
```

**Rules that will bite you if ignored:**
- The app must listen on `0.0.0.0` or a LAN address. On loopback the
  battery logs a warning and stays silent.
- It probes before claiming the name. If another device answers for it,
  then or later, the battery logs an error and stops answering: pick
  another `Name`. It never renames itself.
- With `framework.TLSConfig.LocalCA`, the battery adds its name to the
  certificate's hosts; do not list it twice.
- It answers A and AAAA only (no DNS-SD service records), on UDP 5353
  beside the OS's own responder (Avahi, mDNSResponder). A firewall that
  drops UDP 5353 hides the name.
- Its start is an `OnReady` hook, so `App.Run` under a host with no HTTP
  listener refuses an app that registers it.
