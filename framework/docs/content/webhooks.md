# Outbound webhooks (`battery/webhook`)

`battery/webhook` delivers signed JSON event payloads to customer-registered HTTP endpoints with durable retries, configurable backoff, SSRF protection, and multi-replica lease claiming.

## Quickstart

```go
import "github.com/DonaldMurillo/gofastr/battery/webhook"

// Seal subscriber secrets at rest; key is 16, 24 or 32 bytes from your secret store.
codec, err := webhook.NewAESGCMSecretCodec(key)
if err != nil {
	return err
}
store, err := webhook.NewSQLStore(db, webhook.WithSQLSecretCodec(codec))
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

`webhook.NewSQLStore` errors without a `SecretCodec`. `webhook.NewAESGCMSecretCodec(key)` seals each subscriber secret and credential with AES-GCM (stored with a `wbenc:v1:` prefix; an unprefixed value reads back as itself, so an older plaintext table keeps working). Keep the key out of the database. `webhook.WithSQLAllowPlaintext()` stores secrets in clear instead, for development only.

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
scope, err := webhook.OwnerScope(userID, tenantID) // refuses an empty userID
sub, err := mgr.SubscribeIn(ctx, scope, webhook.Subscriber{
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
| Owner (`Scope{Owner: u}`) | Events about records `u` owns that carry no tenant. |
| Owner in a tenant (`Scope{Owner: u, Tenant: t}`) | Events about records `u` owns in tenant `t`, and no other tenant. |

The owner and the tenant must both match exactly. In a multi-tenant app
whose user ids are unique only inside a tenant, always give a user's
scope its tenant: a subscriber made with no tenant hears only events that
carry none, never the same user id's records in other tenants.

A tenant scope is admin-grade: it receives every owner's records in the
tenant. Give one only to the tenant's admins.

An event about no one (`Publish`, or a CRUD event with no owner or tenant)
reaches only global subscribers. `Bridge` publishes each CRUD event under
the `ownerId` and `tenantId` it carries (`event.DataKeyOwnerID`,
`event.DataKeyTenantID`).

### What a user's subscriber receives from the bridge

A CRUD event carries the stored record: Hidden fields are already gone, but
Mask fields are not masked. Your own global subscribers get it as stored.
Owner and tenant subscribers get a bridged event only through a projector,
which shows the record the way a GET by the subscriber's reader would:

```go
cancel := webhook.BridgeWithOptions(app.Events(), mgr, nil,
	webhook.WithBridgeProjector(app.ProjectEvent),
	webhook.WithBridgeViewer(func(ctx context.Context, s webhook.Scope) context.Context {
		// ctx already carries s.Tenant.
		if s.Owner == "" {
			// A tenant scope: stay anonymous, so only Public entities reach it.
			return ctx
		}
		// Sign in the subscriber's owner the way your auth middleware would,
		// with the roles their live session has.
		return signInAs(ctx, s.Owner)
	}),
)
```

`App.ProjectEvent` applies the read gates a GET of the record applies:
the entity must have mounted CRUD routes (not `Exposure.CRUD` off, not
an app with no database), an entity
that is not `Public` needs a signed-in reader, the reader needs the
`Access.Read` permission on that record (a Decider is asked about it),
an `OwnerField` entity shows only the reader's own records unless the
reader holds `Scope.CrossOwnerRead`, and a `MultiTenant` entity only the
reader's tenant's. Then it withholds a row the entity's ReadScope or
BeforeList/BeforeGet hooks hide, masks Mask fields and runs AfterGet. A
versioned entity's event names its version (`event.DataKeyVersion`), and
the record is read with that version's config; an event naming a version
that is not registered is refused.

The reader is the context `WithBridgeViewer` builds for the subscriber's
scope, from a context that carries only the subscriber's tenant. Without a
viewer it is that anonymous context, so a non-public entity's records
reach no user subscriber: the bridge fails closed.

For a tenant scope `s.Owner` is `""`, so there is no user to sign in.
Either return the context unchanged, which keeps the anonymous reader and
fails closed (only `Public` entities reach tenant subscribers), or sign in
a reader with the roles of the tenant's admins and
`Scope.CrossOwnerRead`, since a tenant subscriber receives every owner's
records. Never sign in a user with an empty id.

The viewer decides what every user webhook can read. A viewer that grants
more than the owner's live session would (extra roles, `CrossOwnerRead`,
or a user whose account is gone or locked) widens every user webhook to
what that reader sees. The projector runs
once per distinct subscriber scope, and only when a subscriber of that
scope matches the event. A redactor (`WithBridgeRedactor`) runs after the
projector. A view the projector refuses, or that does not marshal, skips
only that scope's subscribers; global subscribers still get the event.
Without a projector, owner and tenant subscribers receive no bridged
events (the bridge logs this once).

An event that is not a CRUD lifecycle event (one you added to the
bridge's event list) passes `App.ProjectEvent` unchanged, whatever
`ownerId` it carries: it reaches the owner's subscribers as emitted, so
emit only what that owner may read.

Publishing yourself, `PublishScoped` sends the same payload, nil
included, to every subscriber the event reaches. `PublishScopedFunc(ctx,
scope, event, appPayload, scoped)` sends `appPayload` to global
subscribers and asks `scoped` for each owner or tenant subscriber's
payload; a false answer, or a payload that is not JSON or too large,
skips only that subscriber.

The scoped methods (`SubscribeIn`, `SubscribersIn`, `SubscriberIn`,
`UnsubscribeIn`, `DeliveriesIn`, `DeliveryIn`, `ReplayIn`) take the
caller's scope and answer `webhook.ErrNotFound` for anything outside it,
the same answer as a missing id. They refuse the global scope
(`Scope{}`) with `webhook.ErrGlobalScope`: a session with no user or
tenant must not reach the app's own subscribers. Build the scope with
`webhook.OwnerScope(userID, tenantID)` or `webhook.TenantScope(tenantID)`,
which refuse an empty user or tenant. Take it from the signed-in session,
never from the request body.

A `Subscriber.ID` is unique across every scope. A subscriber never moves
to another scope: storing a different scope under an existing id is
`webhook.ErrScopeChange` from the store (`ErrNotFound` from `SubscribeIn`).

Owner and tenant subscribers always keep the SSRF guard, at `Subscribe`
and when a delivery dials, even with `Options.AllowPrivateNetworks`:
that option is for the app's own integrations, never for a URL a user
typed.

Once a table has the scope columns, every later `NewSQLStore` reads them,
with or without `WithSQLScoping`, so turning the option off cannot make a
user's subscriber global. Erasing a user (`App.EraseUserData`) deletes the
subscribers they own. The data export of the subscriber table carries
every column, the secret and credential as the store holds them: sealed
by the codec (as the auth export carries password hashes), or in clear
for a plaintext store (`WithSQLAllowPlaintext`, no codec). `App.ImportData`
restores working subscribers given the same codec key.

**Rolling it out.** Create no owner or tenant subscriber until every
replica runs a version with scoping, and do not roll back past it while
any exist: an older binary does not read the scope columns and treats
every subscriber as global, so it would send each user's subscriber every
event.

## Self-service routes (`webhookapi`)

`battery/webhook/webhookapi` serves the routes a signed-in user manages
their own webhooks through. It needs a Manager with `Options.Scoped` and
`Options.AuthorizeScoped` (see below for going without).

```go
import "github.com/DonaldMurillo/gofastr/battery/webhook/webhookapi"

mgr := webhook.New(store, webhook.Options{
	Scoped: true,
	// Asked at publish and before each send: false stops a user who was
	// suspended or demoted. accountActive is your own check.
	AuthorizeScoped: func(ctx context.Context, sub webhook.Subscriber, event string) bool {
		return accountActive(ctx, sub.CreatedBy)
	},
})
api, err := webhookapi.New(webhookapi.Config{
	Manager: mgr,
	Events: []webhookapi.Event{ // the only names users may subscribe to
		{Name: "order.created", Description: "An order was placed."},
		{Name: "order.paid"},
	},
})
if err != nil {
	return err
}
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
to exact catalog names only, never patterns. A URL must be `https://`
(`400` otherwise, unless `AllowHTTP`), and one that `Subscribe` refuses
(userinfo, a host that is or resolves to a private or internal address)
is a `400` naming why; an address refusal says only "the URL points to a
private or internal address", never the address the host resolved to.
A delivery the dial-time guard refuses (the host resolved to a private
address after the webhook was saved) stores the same fixed text as its
last error, so the deliveries list never shows the address either.

Every answer is `Cache-Control: no-store`. The routes read only a JSON
body of at most 64 KiB (`415` for any other content type, `413` past the
limit, `400` with reason `body_unreadable` when the body fails to
arrive), and a forgeable cross-site write — including a sandboxed-iframe
`Origin: null` post with no `Sec-Fetch-Site` header — is refused (`403`)
before `Config.Middleware` (rate limiters) or any route runs, the
bodyless `test`, `replay` and `rotate-secret` posts included.

A replay re-queues one dead delivery for a fresh run of the retry
schedule, so each replay costs at most `MaxAttempts` sends; only a dead
delivery can be replayed. The test cooldown, like the caps, is checked
before the write: parallel tests can pass it by a few. The Manager finds
the last test with the store's `LastDeliveryForEvent(ctx, subscriberID,
event)`, which `MemoryStore` and `SQLStore` have: the newest delivery by
`CreatedAt` for that exact event, or `(nil, nil)` when there is none. A
custom store without it still works, but each test then calls
`ListDeliveries(ctx, subscriberID, 0)`, where a limit of 0 must return every
delivery. A store that returns none for 0 lets tests skip the cooldown.

A user can resume (`PATCH {"paused":false}`) a webhook an admin paused: pausing is not a
suspension. To suspend a user, have `Options.AuthorizeScoped` refuse them,
or delete their webhooks.

`New` refuses a Manager built without `Options.AuthorizeScoped`: without
it a user's webhooks keep receiving after the user is suspended or
demoted. Set `Config.SkipReauthorization` to go without. Each create
records the signed-in user as the webhook's `Subscriber.CreatedBy`, so the
hook can re-check whoever made a tenant webhook.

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
- `AllowHTTP` accepts `http://` URLs, for local development only.
- `Prefix` (default `/webhooks`) and `TenantPrefix` must not be `/`, and
  must not equal or contain each other; `New` refuses them otherwise.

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
	case errors.Is(err, webhookapi.ErrBadEvents), errors.Is(err, webhookapi.ErrLimit),
		errors.Is(err, webhookapi.ErrNeedHTTPS):
		// refuse: not catalog names, the scope holds api.Limit(s) already,
		// or the URL is not https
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
| `Create(ctx, s, url, events, paused)` | A webhook with a generated secret, returned this once; the signed-in caller in `ctx` becomes its `CreatedBy`. | `ErrBadEvents`, `ErrLimit`, `ErrNeedHTTPS`, `webhook.ErrRefused` |
| `SetPaused(ctx, s, id, paused)` | Pause or resume; resuming zeroes `ConsecutiveFailures`. It rereads and reapplies when another write lands first, so it never reverts a rotation or an auto-pause it did not see. | `webhook.ErrNotFound`, `webhook.ErrConflict` (if it keeps losing) |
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
post gets a page rendered with `UIHost.RenderScreen`, and a refused
script-off create shows a field's refusal on the field and any other
(a store failure) as the form's summary. Its `webhooks.go` wires the
Manager the way an app with users should: `AuthorizeScoped` stops a
webhook once the account behind it (its owner, or for a tenant webhook
its `CreatedBy`) is gone, and the bridge's `WithBridgeViewer` signs the
subscriber's owner in with their roles, so each owner's webhook gets
their own records as their GET shows them and nobody else's.

## Payload signing and verification

Every outbound request carries a timestamped HMAC-SHA256 signature header (`t=<unix>,v1=<hex>`) computed over:

```text
<timestamp>\n<event>\n<delivery_id>\n<raw_body>
```

- Receivers verify the signature in constant time (or with `webhook.VerifyTimestamped`) using the event name and delivery ID headers, rejecting timestamps outside their tolerance window (`webhook.DefaultTimestampTolerance`, 5 minutes) and deduplicating by delivery ID. All built-in verifiers (`VerifyRequest`, `TimestampedVerifier`, `SignatureFormat.Verify`, `HMACSHA256Verifier`) also reject repeated HTTP header lines for any header they inspect, and `VerifyRequest` / `TimestampedVerifier` reject a present `X-GoFastr-Timestamp` header that disagrees with `t=`.
- Rotate a secret with `mgr.RotateSecret(ctx, id, newSecret, overlap)` (or `RotateSecretIn` with the caller's scope). For `overlap`, up to `webhook.MaxRotationOverlap` (30 days), deliveries keep signing `X-GoFastr-Signature` with the **old** secret, so a receiver that has not switched keeps working, and add `X-GoFastr-Signature-Next` signed with the new one. A receiver that already holds the new secret verifies with `webhook.VerifyRequest(secret, r.Header, event, deliveryID, body, tolerance)`, which accepts either header (as do `TimestampedVerifier` and `SignatureFormat.Verify`). When the overlap ends only the new secret signs. A zero overlap switches at once. A custom `SignatureFormat` gets the overlap only if it sets `NextHeader`; otherwise rotation switches at once. A credential (`Subscriber.Auth`) may not use the `NextHeader` name. An expired previous secret is dropped when the subscriber is read, by either store and by the Manager's clock (the one signing uses), and the SQL store drops it without decoding it, so a codec key retired after the overlap does not break lookups; `Subscribe` refuses a `PreviousSecretUntil` further off than `MaxRotationOverlap`. The data export carries the previous secret sealed, like the current one.
- Subscribing again with the same `ID` replaces the subscriber, except its `Created` and `CreatedBy`, which stay as first stored. `Subscribe` answers the stored ones.
- Concurrent changes: every store write bumps `Subscriber.Revision`. `Subscribe` of a subscriber you read from the store writes only while the stored record is still at that revision, and answers `webhook.ErrConflict` otherwise, so a stale read-modify-write cannot revert a rotation; read it again and reapply, or wrap the read-modify-write in `webhook.RetryOnConflict`. `RotateSecret`, `RotateSecretIn` and the webhookapi `PATCH` and `rotate-secret` routes retry on their own (`409` if they keep losing). A subscriber you build yourself (`Revision` zero) is written unconditionally, as before. `Subscribe` answers the subscriber with the `Revision` the store now holds, so you can write the answer again without reading it back.

## SSRF and network hardening

Because customers supply webhook destination URLs, outbound delivery enforces strict network guards (`core/netguard`):
- **HTTPS:** the `webhookapi` routes refuse a URL that is not `https://` unless `AllowHTTP` is set. `Manager.Subscribe` called from Go also accepts `http://`, except for a subscriber with a stored credential (`Subscriber.Auth`), which needs `https://` unless `Options.AllowPlaintextAuth` is set.
- **Private/internal IPs blocked:** RFC 1918, loopback, link-local (including cloud metadata `169.254.169.254`), IPv6 ULA, NAT64 (`64:ff9b::/96`, `64:ff9b:1::/96`, and `64:ff9b:1::/48`), SIIT (`::ffff:0:0:0/96`), 6to4, and Teredo addresses are rejected at registration **and** in the dial hook after DNS resolution (closing DNS-rebinding TOCTOU). Registration and `ResolveGuard` run `netguard.CheckHostLiteral` before DNS (refusing trailing-dot and Unicode IDNA internal names, ambiguous leading-zero IPv4 hosts, internal IPv6 zone IDs, and legacy internal IPv4 spellings, while skipping DNS only for canonical public IP literals so non-canonical public spellings still resolve through the guarded lookup). A delivery refused in the dial hook stores the last error "refused: the URL points to a private or internal address", without the address.
- **Redirects refused:** `3xx` responses are not followed on the default client, on a caller-supplied `Options.HTTPClient` whose `CheckRedirect` is `nil`, on deliveries carrying `Subscriber.Auth`, or on any owner/tenant subscriber (even if the global client sets a custom `CheckRedirect`), preventing redirect-to-localhost bypasses and secret or signed-payload leakage.
- **Timeouts & response caps:** short per-attempt timeouts and small response body caps prevent slowloris or memory-exhaustion attacks from hostile receivers.

## Retries, backoff, and circuit breaking

- Non-2xx responses and transport timeouts retry up to `Options.MaxAttempts` (default `6`) using the `Options.Backoff` duration schedule (defaults: `30s`, `1m`, `5m`, `15m`, `1h`, `3h`). Six attempts leave five waits, so the default schedule stops after the `1h` wait, about 1h21m after the first attempt; the `3h` step, and its repeat for every later attempt, needs a `MaxAttempts` above 6.
- For subscriber lookup, request construction and transport failures, `Delivery.LastError` records a category such as `webhook request timed out`. These categories omit the subscriber URL and underlying error text from `LastError`. Receiver response bodies can still contain sensitive information.
- Endpoints that fail continuously can be paused automatically: set `Options.AutoPauseAfter` to N and a subscriber is paused once N of its deliveries in a row died after their retries (a success resets the count). What counts is a delivery that died on the endpoint's account: after its retries (an HTTP failure or a transport or address refusal), with a stored credential refused before sending, or with its attempt budget used up by crashed workers. A delivery dead-lettered because its subscriber was gone, paused, or refused by `AuthorizeScoped` does not count. A delivery counts only once its dead write lands: a settle fenced as stale (another worker already delivered it) or failed by the store does not count. Test sends (`TestIn`) neither count nor reset the run. `Options.OnAutoPause` runs once per pause, on the worker; tell the owner from there:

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

  `Subscriber.ConsecutiveFailures` holds the run (`Subscribe` refuses a negative one); resume with `Paused: false` and the run zeroed (the `webhookapi` PATCH does both). Every change to the run bumps `Subscriber.Revision`, so a write of a subscriber read before an auto-pause fails with `ErrConflict` instead of resuming it. A panic in `OnAutoPause` is recovered and logged. Deliveries queued while paused are dead-lettered; replay them after resuming.
- `Options.AuthorizeScoped(ctx, sub, event) bool` re-checks owner and tenant subscribers (never global ones) at publish and again before each send, so a suspended user or a downgraded plan stops receiving at once. `sub.CreatedBy` names who created it (`webhookapi` records the signed-in user), so a tenant webhook made by an admin who has since been demoted can be refused. `false` at publish queues nothing; `false` before a send dead-letters the delivery unsent, with last error `subscriber no longer authorized`. It runs on every publish and send, so keep it fast: it gets a 5s deadline (before a send, cut to what the delivery's claim can spare after the full HTTP client timeout), and a timeout or a panic counts as `false`. With the hook set, `New` raises a `LeasedStore`'s `LeasePeriod` to at least 5s plus the client timeout plus a slack for claiming, the larger of 2s and a fifth of those two (18s for the default 10s timeout; 14s with no timeout), and logs the raise; a hook that answers inside 5s is waited for and the delivery sent with the full client timeout left on its claim, however short the configured lease. A `Stop` while it runs, a hook that runs out a deadline the claim had to cut short, or a hook so slow the claim no longer leaves the full client timeout to send, hands the delivery back unsent with its attempt refunded.

A declared [deploy shape](deploy.md#deploy-shape-check-the-setup-against-the-host) refuses `NewMemoryStore` and `NewMemoryInboundStore` on more than 1 replica and on a host that scales to zero. The webhook API plugin asks its manager; a `Manager` started by hand is checked after `app.AddDeployShapeChecker(mgr)`.

## Common mistakes

- **Assuming exactly-once delivery:** webhooks are **at-least-once**. Receivers must make handlers idempotent and dedupe by the delivery ID header.
- **Delivering webhooks synchronously inside an HTTP handler or SQL transaction:** a slow customer endpoint stalls your user's request and holds DB locks. Always persist first and deliver asynchronously.
- **Skipping DNS-time SSRF validation:** checking the URL string once at save time does not stop DNS rebinding; rely on GoFastr's built-in dial-time `core/netguard` checks.
- **Following HTTP redirects on webhook POSTs:** an attacker can register `https://ok.example/hook` and 302-redirect it to `http://169.254.169.254/`. Keep redirects disabled.
- **Using an in-memory webhook store across multiple replicas:** switch to `NewSQLStore` (`LeasedStore`) so deliveries survive restarts and replicas claim deliveries cleanly.
