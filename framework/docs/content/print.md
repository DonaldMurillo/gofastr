# Printable documents (`battery/print`)

`battery/print` renders named GoFastr components on dedicated print routes with `@page` rules, theme tokens, and inlined component CSS. Component styles take precedence over the default print table styles, so a DataTable retains its column alignment. The print shell omits `runtime.js`. The separate `battery/print/chromepdf` module adds optional PDF rendering through headless Chromium.

## Quickstart

```go
import "github.com/DonaldMurillo/gofastr/battery/print"

pb := print.New(print.Config{
	PathPrefix:    "/print",
	DefaultPage:   print.A4Portrait(print.MM(12)),
	DefaultAccess: print.RequireAuth,
	AppCSSURL:     "/__gofastr/app.css",
})

pb.Document(print.Document{
	Name:  "invoice",
	Path:  "/invoice/{id}",
	Title: "Invoice",
	Build: func(r *http.Request) (component.Component, error) {
		inv, err := invoices.Load(r.Context(), router.Param(r, "id"))
		if err != nil {
			return nil, print.ErrNotFound
		}
		return &InvoiceDoc{Inv: inv}, nil
	},
})

app.RegisterBattery(pb)
```

`Build` runs after the access check. Return `print.ErrNotFound` for a missing record and `print.ErrForbidden` when the caller may not see it: the battery answers a plain 404 or 403 page, never a stack trace. Set `Config.Refuse` to answer a 401, 403 or 404 yourself, for example with `uihost.ServeNotFound`, so a dead link shows the app's own page. It is unset by default. `File` never calls it and returns the error.

This mounts `GET /print/invoice/{id}` (HTML) and `GET /print/invoice/{id}/pdf` (`501` for admitted callers until a `PDFRenderer` is wired). Link to printable pages in a new tab with `pb.PrintLink(ctx, "invoice", map[string]string{"id": inv.ID}, "Print invoice")` (set `Document.AutoPrint: true` to open the browser print dialog via a CSP-safe external script).

`pb.File(ctx, "invoice", map[string]string{"id": inv.ID})` answers the same document as one HTML page that opens without the app, for a ZIP or a mail attachment. Its styles are inside and it does not open the print dialog. The reader is the user in `ctx`, and the access policy decides as it does for the page: `print.ErrForbidden` or `print.ErrNotFound`.

## Page setup and access control

- **Paper sizes & margins:** `print.A4Portrait(m)`, `print.LetterPortrait(m)`, or `print.Custom` (e.g. `80mm` × `auto` thermal receipts); built-in helpers `.page-break`, `.avoid-break`, `.print-only`, `.screen-only`.
- **Safe-by-default access:** defaults to `print.RequireAuth` (use `print.RequireOwner(...)` for per-user records, or `print.Public` for brochures). Scoped API tokens/embed grants also require `print.Scope` (`"print:read"`). Access checks run *before* checking `PDFRenderer`, taking a render slot, or calling `Build`, and apply to both HTML and PDF routes.

## Optional PDF rendering (`battery/print/chromepdf`)

```go
import "github.com/DonaldMurillo/gofastr/battery/print/chromepdf"

pb := print.New(print.Config{
	BaseURL:     "https://app.example.com",
	AppCSSURL:   "/__gofastr/app.css",
	PDFRenderer: chromepdf.New(chromepdf.Options{
		AllowedHosts: []string{"app.example.com"},
	}),
})
```

- `chromepdf` lives in its own Go module so apps that don't need PDF never pull in `chromedp`.
- Renders over DevTools directly from memory (document bytes never touch disk) with a concurrency cap (`MaxConcurrentRenders`, default `4`, returning `503` + `Retry-After: 1` when saturated).
- Set `Config.BaseURL` (never derived from `Host`, preventing SSRF) and list its host in `chromepdf.Options.AllowedHosts` so headless Chromium can load `/__gofastr/app.css` tokens. An empty `AllowedHosts` means no network at all. It does not widen the document's CSP: images and fonts stay blocked, and only the `BaseURL` stylesheet is fetched.
- Page size comes from the shell's CSS `@page` rule: the renderer prints with Chromium's `PreferCSSPageSize` option, so `print.A4Portrait` or `print.Custom` sets the PDF's paper.
- Containers usually need `chromepdf.Options{ExtraFlags: []string{"no-sandbox"}}`. So does a Chromium on Ubuntu 23.10 or later that did not come from a package, such as one downloaded by Playwright: Ubuntu keeps the sandbox from programs with no AppArmor profile. Prefer the packaged Chrome there, which brings its own.

## Common mistakes

- **Mounting `PathPrefix: "/"`:** rejected at startup so print routes stay cleanly isolated from app routes and embed grants.
- **Using `print.Public` on invoices or receipts:** leaves private documents world-readable. Use `RequireOwner`.
- **Expecting interactive islands or sorting inside a print view:** print pages inline component CSS for faithful layout but omit `runtime.js` by design.
- **Opening print views inside a SPA swap or island:** link to them as separate resources (`PrintLink` / `target="_blank"`).
