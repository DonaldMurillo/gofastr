# battery/cdn

Cloudflare and Fastly for shared pages: tags every page and purges it by
tag when the data it shows changes.

**Use this when** the prompt mentions: CDN, edge cache, Cloudflare,
Fastly, "purge the cache", "publish to a CDN", ISR, `revalidateTag`.

**Import:** `github.com/DonaldMurillo/gofastr/battery/cdn`

**Shape:**
```go
host := uihost.New(site, uihost.WithPageCDN(uihost.PageCDNConfig{
    CDN: cdn.Cloudflare(os.Getenv("CLOUDFLARE_ZONE_ID"), os.Getenv("CLOUDFLARE_API_TOKEN")),
}))
```

**Gotchas:**
- Only pages of `app.Shared` screens reach the CDN. Every other page is
  private.
- Cloudflare caches no HTML until a cache rule makes it eligible and
  tells it to use the origin's Cache-Control.
- Another CDN is any type with `TagHeader` and `Purge`
  (`uihost.PageCDN`).

**Docs:** `gofastr docs shared-pages`
