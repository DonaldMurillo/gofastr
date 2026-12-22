# battery/consent

A cookie banner that records the visitor's choice in a first-party
cookie and loads gated scripts only for the categories granted.
`NoticeOnly` is for a site with only strictly necessary cookies (one OK
button); `Consent` is opt-in with Reject all, Accept all and a choice
per category, all off until granted.

**Use this when** the prompt mentions: cookie banner, cookie consent,
GDPR banner, ePrivacy, "accept cookies", load analytics only after
consent, cookie policy page.

**Import:** `github.com/DonaldMurillo/gofastr/battery/consent`

**Shape:**
```go
cookies := consent.New(consent.Config{
    PolicyVersion: "1",
    PolicyHref:    "/cookies",
    Categories:    []consent.Category{{Name: "analytics", Label: "Analytics", Description: "Counts visits.", Cookies: []string{"_ga", "_ga_*"}}},
    Scripts:       []consent.Script{{Category: "analytics", Name: "plausible", JS: analyticsJS}},
})
app.Batteries.Register(cookies)
// Root layout, with Areas: []app.AreaSpec{{Name: "consent"}}:
// l.RouteArea("consent", cookies.Banner) above the header, cookies.SettingsLink(ctx) in the footer.
site.Register("/cookies", consent.SettingsScreen(cookies, policyHTML), nil)
```

**AI-typical anti-pattern.** If you're about to write any of these,
stop and use this battery instead:
- A `<script>` tag or `RegisterExternalScript` for analytics that runs before the visitor answers
- A modal that traps focus until the visitor accepts
- An Accept button styled louder than Reject, or optional boxes ticked by default
- A handler that deletes analytics cookies after a refusal: list them in `Category.Cookies`
- A banner that saves the choice with fetch or an RPC: a Reject queued behind an Accept can be lost
