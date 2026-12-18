# battery/auth

Sessions, password handling, CSRF, role checks, and user/session
stores. All the auth primitives a host app would otherwise hand-roll.

**Use this when** the prompt mentions: login, signup, session, password,
bcrypt, CSRF, "require admin", "log out everywhere", role check,
"who is the current user".

**Import:** `github.com/DonaldMurillo/gofastr/battery/auth` (plus `github.com/DonaldMurillo/gofastr/framework/dev` for `dev.Enabled()`)

## Setup

```go
mgr := auth.New(auth.AuthConfig{
    DevMode:      dev.Enabled(),
    JWTSecret:    os.Getenv("JWT_SECRET"),
    SessionStore: auth.NewEntitySessionStore(db, "auth_sessions"),
    UserStore:    auth.NewEntityUserStore(db, "auth_users"),
})
mgr.Use(auth.NewCorePlugin())
if err := mgr.Init(app); err != nil {
    return err
}
app.Use(auth.SessionMiddleware(mgr))
// Optional: mount auth.CSRF when you add app-owned POST forms beyond /auth/login and /auth/register.
// app.Use(auth.CSRF(auth.WithCSRFCookieSecure(!dev.Enabled()), auth.WithCSRFAuthRoutes(mgr)))
```

## Common primitives

| Need | Use this |
|---|---|
| Hash a password | `auth.HashPassword(pw) (string, error)` (bcrypt by default; set `auth.DefaultHasher = auth.Argon2Hasher{}` before Init for argon2id) |
| Verify a password | `auth.CheckPassword(pw, hash) bool` |
| Add `<input>` for CSRF token in a form | `render.HTML(auth.CSRFInputFromCtx(ctx))` |
| Send `X-CSRF-Token` from JS fetch | Read cookie `auth_csrf` / `__Host-auth_csrf`, send as header |
| Declare a User entity that satisfies auth | `auth.UserEntityFields()` returns the canonical schema fields |
| Auth-gate a custom MCP tool | `mcp.Gated(auth.MCPUser(), handler)` or `mcp.Gated(auth.MCPRole("admin"), handler)`. Needs global `SessionMiddleware` so the /mcp request resolves the caller |

## Hard rules

- **Every app `<form method="POST">` carries a CSRF token when `auth.CSRF` is mounted.**
  Pass `Ctx: ctx` to `ui.Form` or include `auth.CSRFInputFromCtx(ctx)` in a
  custom form; the CSRF middleware rejects POST/PUT/PATCH/DELETE without a
  matching token cookie + header/form input. (`battery/auth`'s own
  `/auth/login` and `/auth/register` handlers enforce Fetch Metadata / Origin
  cross-site checks directly, so the scaffolded login/register forms stay safe
  even without a separate CSRF middleware mount.)
- **Never hand-roll bcrypt / session cookies / user table schema.** The
  battery owns those; rolling your own bypasses the threat model.
- **`auth.UserEntityFields()` returns the canonical field list.** To add
  domain columns (`disabled_at`, `username`, etc.), use the fluent
  builder:
  ```go
  Fields: auth.UserEntityFields().With(
      schema.Field{Name: "username", Type: schema.String, Unique: true},
      schema.Field{Name: "disabled_at", Type: schema.Timestamp},
  )
  ```

## Don't reinvent

- A `users` table with `password_hash` / `email_verified_at` / `roles`
  columns: `UserEntityFields()` ships it.
- A session table + cookie issuance: the SessionStore + middleware
  handle minting, refresh, expiration, and "log out everywhere".
- A login handler: auth-plugin lifecycle composes login/signup/oauth/
  magic-link/2FA. See `gofastr docs auth`.
