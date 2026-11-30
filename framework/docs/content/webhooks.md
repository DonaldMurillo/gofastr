# Outbound webhooks (`battery/webhook`)

`battery/webhook` delivers signed JSON event payloads to customer-registered HTTP endpoints with durable retries, configurable backoff, SSRF protection, and multi-replica lease claiming.

## Quickstart

```go
import "github.com/DonaldMurillo/gofastr/battery/webhook"

store, err := webhook.NewSQLStore(db)
if err != nil {
	return err
}
mgr := webhook.New(store, webhook.Options{
	MaxAttempts: 6,
})

// Register a customer subscriber for specific event types:
_, err = mgr.Subscribe(ctx, webhook.Subscriber{
	URL:    "https://partner.example.com/hooks",
	Secret: signingSecret, // 32-byte random secret for HMAC-SHA256
	Events: []string{"order.created", "order.paid"},
})

// Start background delivery workers (call mgr.Stop(ctx) on shutdown):
mgr.Start()

// Emit an event (persisted and delivered asynchronously; use PublishFor when scoped to a user):
_, err = mgr.Publish(ctx, "order.paid", []byte(`{"order_id":"ord_123"}`))
```

Use a SQL-backed `LeasedStore` in production so multiple replicas share a single durable queue and claim deliveries with leases (see [Horizontal scaling](scaling.md)). Delivery is **at-least-once**: a crash or lease expiry after an endpoint receives a request can cause a retry, so receivers must deduplicate by the delivery ID header.

## Owner and tenant subscribers (opt-in)

By default every subscriber is global: it is yours, and it receives every
event it matches. A SaaS that lets its own users register webhooks turns
on scoping, so a user's subscriber only hears about that user's records:

```go
store, err := webhook.NewSQLStore(db,
	webhook.WithSQLSecretCodec(codec),
	webhook.WithSQLScoping(), // adds subscriber owner and tenant columns
)
mgr := webhook.New(store, webhook.Options{Scoped: true})

// A user's subscriber: hears only about records that user owns.
sub, err := mgr.SubscribeIn(ctx, webhook.Scope{Owner: userID, Tenant: tenantID}, webhook.Subscriber{
	URL:    "https://customer.example/hooks",
	Secret: secret,
	Events: []string{"order.*"},
})

// Publish about a record; only subscribers whose scope admits it get a delivery.
_, err = mgr.PublishScoped(ctx, webhook.Scope{Owner: order.UserID, Tenant: order.TenantID}, "order.paid", payload)
```

Without `Options.Scoped`, `Subscribe` refuses an `Owner` or `Tenant` and
the scoped methods return an error. Without `WithSQLScoping`, a new table
gets no scope columns. `New` panics when `Scoped` is set on a store that
cannot keep the scope (`MemoryStore` always can).

Who receives what (`Scope.Admits`):

| Subscriber scope | Receives |
|---|---|
| Global (`Scope{}`) | Every matching event, as before. |
| Tenant (`Scope{Tenant: t}`) | Events about records in tenant `t`, whoever owns them. |
| Owner (`Scope{Owner: u}`) | Events about records `u` owns. |
| Owner in a tenant (`Scope{Owner: u, Tenant: t}`) | Events about records `u` owns in tenant `t`. |

An event about no one (`Publish`, or a CRUD event with no owner or tenant)
reaches only global subscribers. `Bridge` publishes each CRUD event under
the `ownerId` and `tenantId` it carries (`event.DataKeyOwnerID`,
`event.DataKeyTenantID`).

### What a user's subscriber receives from the bridge

A CRUD event carries the stored record: Hidden fields are already gone, but
Mask fields are not masked. Your own global subscribers get it as stored.
Owner and tenant subscribers get a bridged event only through a projector,
which shows the record the way a GET would:

```go
cancel := webhook.BridgeWithOptions(app.Events(), mgr, nil,
	webhook.WithBridgeProjector(app.ProjectEvent),
)
```

`App.ProjectEvent` runs the same checks as the entity's live event stream:
it withholds a row the entity's ReadScope or BeforeList/BeforeGet hooks
hide, masks Mask fields and runs AfterGet. The bridge views the record as a
caller with no user in the event's tenant, so a mask or hook that keys on
the reader's role takes its most restrictive branch. A redactor
(`WithBridgeRedactor`) runs after the projector. Without a projector, owner
and tenant subscribers receive no bridged events (the bridge logs this once).

Publishing yourself, `PublishScopedViews(ctx, scope, event, appPayload,
scopedPayload)` sends one payload to global subscribers and another to
owner and tenant subscribers; a nil `scopedPayload` skips them.
`PublishScoped` sends the same payload to both.

The scoped methods (`SubscribeIn`, `SubscribersIn`, `SubscriberIn`,
`UnsubscribeIn`, `DeliveriesIn`, `DeliveryIn`, `ReplayIn`) take the
caller's scope and answer `webhook.ErrNotFound` for anything outside it,
the same answer as a missing id. A subscriber never moves to another
scope: storing a different scope under an existing id is
`webhook.ErrScopeChange` from the store (`ErrNotFound` from `SubscribeIn`).
Take the scope from the signed-in session, never from the request body.

Once a table has the scope columns, every later `NewSQLStore` reads them,
with or without `WithSQLScoping`, so turning the option off cannot make a
user's subscriber global. Erasing a user (`App.EraseUserData`) deletes the
subscribers they own; the data export of the subscriber table leaves out
the secret and credential.

## Self-service routes (`webhookapi`)

`battery/webhook/webhookapi` serves the routes a signed-in user manages
their own webhooks through. It needs a Manager with `Options.Scoped`.

```go
import "github.com/DonaldMurillo/gofastr/battery/webhook/webhookapi"

api, err := webhookapi.New(webhookapi.Config{
	Manager: mgr,
	Events: []webhookapi.Event{ // the only names users may subscribe to
		{Name: "order.created", Description: "An order was placed."},
		{Name: "order.paid"},
	},
})
app.RegisterPlugin(api) // or api.RegisterRoutes(router)
```

| Route | Does |
|---|---|
| `GET /webhooks/events` | The catalog. |
| `GET /webhooks` | The caller's webhooks (never their secrets). |
| `POST /webhooks` | `{"url","events","paused"}`; answers `201` with the generated `secret` (`whsec_...`), shown this once. |
| `GET /webhooks/{id}` | One webhook. |
| `PATCH /webhooks/{id}` | Any of `url`, `events`, `paused`; the secret stays. |
| `DELETE /webhooks/{id}` | `204`. |
| `POST /webhooks/{id}/rotate-secret` | Optional `{"overlapSeconds": n}` (0 to 604800, default 86400). Answers the new `secret`, shown this once, and `oldSecretUntil`. |
| `POST /webhooks/{id}/test` | Queues one `webhook.test` delivery (`202`). `409` while paused, `429` within 10s of the last test. |
| `GET /webhooks/{id}/deliveries?limit=` | Newest first, up to 100: status, attempts, last error, response code and body (credential redacted), payload. |
| `POST /webhooks/{id}/deliveries/{delivery}/replay` | Re-queues a dead delivery (`202`); `409` for any other. |

The owner comes from `owner.Get` (what your auth battery installs) and the
tenant from `tenant.GetTenantID`; a body field the route does not read,
such as `owner`, `tenant`, `id` or `secret`, is a `400`. Another user's
webhook, or the same user's in another tenant, is a `404`. Users subscribe
to exact catalog names only, never patterns. A URL that `Subscribe`
refuses (internal address, userinfo, not HTTPS) is a `400` naming why.

Config:

- `MaxPerOwner` (default 10) and `MaxPerTenant` (default 25) cap webhooks
  per scope (`409` past them; concurrent creates can pass a cap by a few).
- `Authorize` runs on every request. The default, `SessionsOnly`, refuses
  API-token and embed callers (`403`). `AllowTokenScopes("webhooks:read",
  "webhooks:write")` lets a token through with the scope the action needs;
  any `func(*http.Request, webhookapi.Request) bool` works.
- `TenantRoutes` mounts the same routes at `TenantPrefix` (default
  `/tenant-webhooks`) for tenant-wide webhooks; they need a tenant and
  `TenantPermission` (default `webhooks:manage_tenant`, an RBAC permission
  checked with `access.Can`).
- `Middleware` wraps every route: put your rate limiter here.

### The same operations from Go

A settings page of your own (server-rendered forms, not the JSON routes)
calls the operations the routes are built on, so both apply one set of
rules. Take the scope from the request with `OwnerScope`, never from the
form:

```go
func createWebhook(w http.ResponseWriter, r *http.Request) {
	s, err := api.OwnerScope(r, webhookapi.ActionWrite) // ErrSignIn, ErrForbidden
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	sub, secret, err := api.Create(r.Context(), s, r.FormValue("url"), r.Form["events"], false)
	switch {
	case errors.Is(err, webhookapi.ErrBadEvents), errors.Is(err, webhookapi.ErrLimit):
		// refuse: not catalog names, or the scope holds api.Limit(s) already
	case errors.Is(err, webhook.ErrRefused):
		// the URL was refused; webhookapi.RefusalDetail(err) says why
	}
	_ = sub
	_ = secret // show it in this answer only: no redirect, no URL, Cache-Control: no-store
}
```

| Method | Does | Refuses with |
|---|---|---|
| `OwnerScope(r, act)` | The signed-in caller's scope in their tenant, after `Authorize`. | `ErrSignIn`, `ErrForbidden` |
| `Create(ctx, s, url, events, paused)` | A webhook with a generated secret, returned this once. | `ErrBadEvents`, `ErrLimit`, `webhook.ErrRefused` |
| `SetPaused(ctx, s, id, paused)` | Pause or resume; resuming zeroes `ConsecutiveFailures`. | `webhook.ErrNotFound` |
| `RotateSecret(ctx, s, id, overlap)` | A new secret, returned this once; the old one signs for `overlap` (0 to `MaxOverlap`). | `ErrBadOverlap`, `webhook.ErrNotFound` |
| `Replay(ctx, s, webhookID, deliveryID)` | Re-queues a dead delivery of that webhook. | `ErrNotDead`, `webhook.ErrNotFound` |
| `Events()`, `Limit(s)` | The catalog, and how many webhooks `s` may hold. | |

List, read, delete, test and deliveries need no extra rule: call the
Manager's `SubscribersIn`, `SubscriberIn`, `UnsubscribeIn`, `TestIn` and
`DeliveriesIn` with the same scope. A form post to a cookie session is
forgeable from another site: wrap the handlers in
`handler.RefuseCrossSite` (or mount `auth.CSRF`). Meridian's Webhooks
screen (`examples/meridian/webhooks_screen.go`) is a full example: an
RPC form gets the secret as HTML for a signal-bound region, a script-off
post gets a page rendered with `UIHost.RenderScreen`.

## Payload signing and verification

Every outbound request carries a timestamped HMAC-SHA256 signature header (`t=<unix>,v1=<hex>`) computed over:

```text
<timestamp>\n<event>\n<delivery_id>\n<raw_body>
```

- Receivers verify the signature in constant time (or with `webhook.VerifyTimestamped`) using the event name and delivery ID headers, rejecting timestamps outside their tolerance window (`webhook.DefaultTimestampTolerance`, 5 minutes) and deduplicating by delivery ID.
- Rotate a secret with `mgr.RotateSecret(ctx, id, newSecret, overlap)` (or `RotateSecretIn` with the caller's scope). For `overlap`, up to `webhook.MaxRotationOverlap` (30 days), deliveries keep signing `X-GoFastr-Signature` with the **old** secret, so a receiver that has not switched keeps working, and add `X-GoFastr-Signature-Next` signed with the new one. A receiver that already holds the new secret verifies with `webhook.VerifyRequest(secret, r.Header, event, deliveryID, body, tolerance)`, which accepts either header (as do `TimestampedVerifier` and `SignatureFormat.Verify`). When the overlap ends only the new secret signs. A zero overlap switches at once. A custom `SignatureFormat` gets the overlap only if it sets `NextHeader`; otherwise rotation switches at once.

## SSRF and network hardening

Because customers supply webhook destination URLs, outbound delivery enforces strict network guards (`core/netguard`):
- **HTTPS required** in production (loopback `http://` only when explicitly enabled for local tests).
- **Private/internal IPs blocked:** RFC 1918, loopback, link-local (including cloud metadata `169.254.169.254`), and IPv6 ULA addresses are rejected at registration **and** in the dial hook after DNS resolution (closing DNS-rebinding TOCTOU).
- **Redirects refused:** `3xx` responses are not followed, preventing redirect-to-localhost bypasses and secret leakage.
- **Timeouts & response caps:** short per-attempt timeouts and small response body caps prevent slowloris or memory-exhaustion attacks from hostile receivers.

## Retries, backoff, and circuit breaking

- Non-2xx responses and transport timeouts retry up to `Options.MaxAttempts` (default `6`) using the `Options.Backoff` duration schedule (defaults: `30s`, `1m`, `5m`, `15m`, `1h`, `3h`).
- Each delivery attempt is logged (status code, latency, truncated error) for customer debugging and replay.
- Endpoints that fail continuously can be paused automatically: set `Options.AutoPauseAfter` to N and a subscriber is paused once N of its deliveries in a row died after their retries (a success resets the count). `Options.OnAutoPause` runs once per pause, on the worker; tell the owner from there:

  ```go
  webhook.Options{
  	AutoPauseAfter: 20,
  	OnAutoPause: func(ctx context.Context, s webhook.Subscriber) {
  		_ = notifier.Send(ctx, notify.Notification{
  			Type: "webhook.paused",
  			To:   notify.Recipient{UserID: s.Owner},
  			Data: map[string]any{"url": s.URL},
  		})
  	},
  }
  ```

  `Subscriber.ConsecutiveFailures` holds the run; resume with `Paused: false` and the run zeroed (the `webhookapi` PATCH does both). Deliveries queued while paused are dead-lettered; replay them after resuming.
- `Options.AuthorizeScoped(ctx, sub, event) bool` re-checks owner and tenant subscribers (never global ones) at publish and again before each send, so a suspended user or a downgraded plan stops receiving at once. `false` at publish queues nothing; `false` before a send dead-letters the delivery unsent. A panic counts as `false`.

## Common mistakes

- **Assuming exactly-once delivery:** webhooks are **at-least-once**. Receivers must make handlers idempotent and dedupe by the delivery ID header.
- **Delivering webhooks synchronously inside an HTTP handler or SQL transaction:** a slow customer endpoint stalls your user's request and holds DB locks. Always persist first and deliver asynchronously.
- **Skipping DNS-time SSRF validation:** checking the URL string once at save time does not stop DNS rebinding; rely on GoFastr's built-in dial-time `core/netguard` checks.
- **Following HTTP redirects on webhook POSTs:** an attacker can register `https://ok.example/hook` and 302-redirect it to `http://169.254.169.254/`. Keep redirects disabled.
- **Using an in-memory webhook store across multiple replicas:** switch to `NewSQLStore` (`LeasedStore`) so deliveries survive restarts and replicas claim deliveries cleanly.
