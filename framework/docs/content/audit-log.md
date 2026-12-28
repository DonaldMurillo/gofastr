# Audit log

`App.WithAuditLog` records an audit row in `audit_log` for every entity create, update, delete, restore, purge, state transition, and state override — written **inside the same SQL transaction** as the mutation so rollbacks never leave phantom audit entries.

## Quickstart

Register entities **first**, then enable the audit log (otherwise hooks have no entities to attach to):

```go
app := framework.NewApp(framework.WithDB(db))
app.Entity("posts", framework.EntityConfig{ /* ... */ })

app.WithAuditLog(framework.AuditConfig{
	Table: "audit_log", // default
	Actor: func(ctx context.Context) string {
		return currentUserID(ctx) // nil falls back to handler.GetUser(ctx)
	},
	Entities: []string{"posts"}, // empty = audit all registered entities
})
```

## Schema and row format

`EnsureAuditTable` creates `audit_log` (`id`, `entity`, `op`, `record_id`, `actor_id`, `tenant_id`, `created_at`, `diff`, `reason`):
- `id` is a non-enumerable random ID (`aud_<32 hex>`).
- `op` is `create`, `update`, `delete`, `restore`, `purge`, `transition:<key>`, or `state_override` (carrying `reason`).
- `diff` stores `{"new": ...}` on create, `{"old": ..., "new": ...}` on update/transition, and `{"old": ...}` on delete. A write made by an HTTP request also stores `meta.client_ip` and `meta.user_agent`, which are personal data: count them in your retention policy.
- `tenant_id` captures `tenant.GetTenantID(ctx)` automatically (`battery/admin`'s `/admin/audit` scopes queries strictly to `WHERE tenant_id = $1` when a tenant is in context).
- Sensitive record IDs (keys named `api_key`, `token`, `secret`, etc.) are stored as `sha256:<hex>` by default (`framework.AuditDigestID` detects hashed IDs).
- If a custom `Redact` callback panics or returns a row that cannot be encoded as JSON, each value in that row becomes `"[redaction failed]"`. An update keeps the other row if it was successfully redacted.

## Auth security events

`battery/auth` writes security events (login, failed login, 2FA enrollment/challenge/lockout, password reset, OAuth link/conflict, magic links, email codes, passkeys, session revocation, account claims) into the **same `audit_log` table** (`entity = "auth"`) via `auth.NewSQLAuditSink(db, "")`:

```go
sink, err := auth.NewSQLAuditSink(db, "")
mgr := auth.New(auth.AuthConfig{
	AuditSink: sink,
	UserStore: myUserStore,
})
```

The event is the row's `op`. These are all of them:

| Area | Events |
|---|---|
| Sign-in | `login.succeeded`, `login.pending_2fa` (password accepted, second factor still due), `login.failed`, `session.revoked` |
| Accounts | `register.succeeded`, `register.duplicate`, `email.verified`, `account.claimed`, `roles.updated` |
| Password | `password.changed`, `password.change_failed`, `password.reset_requested`, `password.reset_completed`, `reset_tokens.purged` |
| Two-factor | `2fa.enrolled`, `2fa.disabled`, `2fa.challenge_succeeded`, `2fa.challenge_failed`, `2fa.challenge_locked`, `2fa.backup_codes_regenerated` |
| OAuth | `oauth.login`, `oauth.linked`, `oauth.unlinked`, `oauth.refused` |
| Agent consent | `agent.allow`, `agent.deny` |
| Magic links | `magiclink.requested`, `magiclink.consumed`, `magiclink_tokens.purged` |
| Email codes | `emailcode.requested`, `emailcode.consumed`, `emailcode.failed`, `emailcode.locked`, `emailcode_tokens.purged` |
| Passkeys | `passkey.registered`, `passkey.renamed`, `passkey.deleted`, `passkey.reauthenticated`, `passkey.refused`, `passkey.clone_suspected` |
| API tokens | `token.created`, `token.revoked`, `token.auth_failed` |

Security posture of auth audit rows:
- Never records credentials (passwords, hashes, tokens, TOTP secrets, backup codes).
- Rows without a known user (`record_id = "-"`, `actor_id = NULL`) store a 12-char SHA-256 `email_hash` instead of the raw email so user erasure cannot leave raw addresses behind.
- Emits under a detached 5-second timeout after the state change commits, and recovers sink panics so a broken audit sink never blocks login.

## Custom non-CRUD audit events

Record domain actions outside CRUD (like "suspend user" or "export report") with `framework.AppendAuditEvent`:

```go
framework.AppendAuditEvent(ctx, db, "", "billing", "export.run", userID, userID,
	map[string]any{"format": "csv", "rows": 1280})
```

## Common mistakes

- **Calling `WithAuditLog` before `app.Entity(...)`:** hooks bind only to entities registered at call time.
- **Passing SQL table names instead of entity names in `AuditConfig.Entities`:** pass the key given to `app.Entity`.
- **Querying `audit_log` in a multi-tenant app without `WHERE tenant_id = $1`:** mixes audit trails across tenants.
- **Relying on `UpsertOne` for exact create-vs-update audit classification under concurrent writes:** use explicit create/update calls when exact lifecycle semantics matter.
