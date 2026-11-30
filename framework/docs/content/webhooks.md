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

## Payload signing and verification

Every outbound request carries a timestamped HMAC-SHA256 signature header (`t=<unix>,v1=<hex>`) computed over:

```text
<timestamp>\n<event>\n<delivery_id>\n<raw_body>
```

- Receivers verify the signature in constant time (or with `webhook.VerifyTimestamped`) using the event name and delivery ID headers, rejecting timestamps outside their tolerance window (`webhook.DefaultTimestampTolerance`, 5 minutes) and deduplicating by delivery ID.
- The send path signs each delivery with the subscriber's single configured `Secret` (it does not dual-sign with two secrets automatically). If you rotate secrets, coordinate a receiver-side overlap window that accepts both old and new secrets before switching the subscriber's `Secret`.

## SSRF and network hardening

Because customers supply webhook destination URLs, outbound delivery enforces strict network guards (`core/netguard`):
- **HTTPS required** in production (loopback `http://` only when explicitly enabled for local tests).
- **Private/internal IPs blocked:** RFC 1918, loopback, link-local (including cloud metadata `169.254.169.254`), and IPv6 ULA addresses are rejected at registration **and** in the dial hook after DNS resolution (closing DNS-rebinding TOCTOU).
- **Redirects refused:** `3xx` responses are not followed, preventing redirect-to-localhost bypasses and secret leakage.
- **Timeouts & response caps:** short per-attempt timeouts and small response body caps prevent slowloris or memory-exhaustion attacks from hostile receivers.

## Retries, backoff, and circuit breaking

- Non-2xx responses and transport timeouts retry up to `Options.MaxAttempts` (default `6`) using the `Options.Backoff` duration schedule (defaults: `30s`, `1m`, `5m`, `15m`, `1h`, `3h`).
- Each delivery attempt is logged (status code, latency, truncated error) for customer debugging and replay.
- Endpoints that fail continuously can be paused/disabled so dead customer servers do not starve healthy deliveries.

## Common mistakes

- **Assuming exactly-once delivery:** webhooks are **at-least-once**. Receivers must make handlers idempotent and dedupe by the delivery ID header.
- **Delivering webhooks synchronously inside an HTTP handler or SQL transaction:** a slow customer endpoint stalls your user's request and holds DB locks. Always persist first and deliver asynchronously.
- **Skipping DNS-time SSRF validation:** checking the URL string once at save time does not stop DNS rebinding; rely on GoFastr's built-in dial-time `core/netguard` checks.
- **Following HTTP redirects on webhook POSTs:** an attacker can register `https://ok.example/hook` and 302-redirect it to `http://169.254.169.254/`. Keep redirects disabled.
- **Using an in-memory webhook store across multiple replicas:** switch to `NewSQLStore` (`LeasedStore`) so deliveries survive restarts and replicas claim deliveries cleanly.
