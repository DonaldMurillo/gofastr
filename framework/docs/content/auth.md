# Auth

GoFastr's authentication lives in `battery/auth`. An `AuthManager` holds shared configuration (user store, session store, JWT secret, rate limits), and opt-in plugins add individual auth methods so unused flows stay out of your binary.

## Quickstart

```go
mgr := auth.New(auth.AuthConfig{
    JWTSecret:    os.Getenv("JWT_SECRET"),
    UserStore:    myUserStore,    // required; auth.NewEntityUserStore(db, "auth_users")
    SessionStore: mySessionStore, // required in prod; auth.NewEntitySessionStore(db, "auth_sessions")
    LoginRateLimit: &auth.RateLimiterConfig{
        MaxAttempts:   10,
        Window:        15 * time.Minute,
        BlockDuration: 30 * time.Minute,
    },
})

mgr.Use(auth.NewCorePlugin().WithTwoFactorURL("/login/2fa")) // register first
mgr.Use(auth.NewMagicLinkPlugin(auth.MagicLinkConfig{
    BaseURL:      "https://app.example.com",
    EmailSender:  mySender,
    TwoFactorURL: "/login/2fa",
}))
mgr.Use(auth.NewTwoFAPlugin(auth.TwoFAConfig{Store: twofaStore}))
mgr.Use(auth.NewAccountsPlugin())
mgr.Use(auth.NewEmailVerificationPlugin(auth.EmailVerificationConfig{
    BaseURL:     "https://app.example.com",
    EmailSender: mySender,
}))
mgr.Use(auth.NewPasswordResetPlugin(auth.PasswordResetConfig{
    BaseURL:     "https://app.example.com",
    EmailSender: mySender,
}))

if err := mgr.Init(nil); err != nil {
    return err
}
mgr.RegisterRoutes(app.Router())
```

### Production defaults vs. `DevMode`

- **Production (`DevMode: false`, default):**
  - `JWTSecret` is **mandatory**—`Init` fails closed if empty.
  - Durable stores are **mandatory**—in-memory session, 2FA, passkey, and token stores fail `Init` unless `AuthConfig.AllowInMemoryStores: true` is explicitly set.
  - With a declared deploy shape of more than one replica (`GOFASTR_REPLICAS=2`, see [deploy](deploy.md)), the boot refuses every in-memory auth store even with `AllowInMemoryStores`: the session store, and the 2FA, passkey, magic-link, email-code, verification and reset stores. A session, enrollment or link made on one replica is unknown on the others. `Init(app)` or `app.RegisterBattery(mgr)` adds the manager to the check. With `Init(nil)`, as in the quickstart above, call `app.AddDeployShapeChecker(mgr)`. The same check refuses an `OAuth2Plugin` with no `StateSecret` on more than 1 replica, since a sign-in started on one replica would fail its callback on another, and warns about it on a host that scales to zero. It logs one warning for more than 1 replica and one for a host that scales to zero, each naming every rate limiter that has no `Store`. `MailAddressRateLimit` is left out on purpose: keep it in memory, as described under rate limits below. The email-code plugin counts per-code guesses in `VerifyRateLimit.Store`.
  - Session cookie defaults to `__Host-session` (`Secure`, `HttpOnly`, `SameSite=Strict`, `Path=/`, 7-day `SessionTTL`).
- **Development (`DevMode: true`):**
  - Empty `JWTSecret` auto-mints an ephemeral per-process key with a warning.
  - Session cookie defaults to `session_id` (`Secure=false`) so plain-HTTP localhost works.

### Rotating `JWTSecret`

Sign with the new secret while verifying tokens signed by the retiring secret for one `JWTExpiry` window (default 1h):

```go
mgr := auth.New(auth.AuthConfig{
    JWTSecret:          newSecret,
    JWTPreviousSecrets: []string{oldSecret},
})
```

Once the drain window passes, remove `JWTPreviousSecrets` and redeploy.

## Plugins at a glance

All plugins mount under `AuthConfig.BasePath` (default `/auth`). Built-in auth routes return `403` for in-process `App.InProcessHandler()` calls (those carry no browser session) and reserve `BasePath` against embedded pages. Every session-authenticated auth route (`/auth/me`, `/auth/logout`, `/auth/password`, `/auth/tokens`, `/auth/accounts`, `/auth/unlink/{provider}`, `/auth/2fa/*`, `/auth/passkey/*`, `/auth/oauth/{provider}/link`, `/auth/send-verification`, `/auth/verify-email`) requires an interactive browser session for a live user and refuses API tokens and embed grants with `401` even when a session cookie rides along.

| Plugin | Routes | Purpose |
|---|---|---|
| `CorePlugin` | `POST /auth/{login,register,logout,password}`, `GET /auth/me` | Base password login/register/logout, `/me`, and self-service password change. Always register first. Requires `WithTwoFactorURL` when `TwoFAPlugin` is present. `/auth/me` and `/auth/logout` refuse API tokens and embed grants (`401`) and act only on the context principal's sessions when one is set. Logout sends `Clear-Site-Data: "cache", "storage"` (customize via `WithLogoutClearSiteData`). |
| [`agentpermissions.Plugin`](agent-permissions.md) | `GET/POST /auth/agents/policy`, `GET/POST /auth/agents/{id}/permissions`, activity feeds | Company limits, owner consent and an audit trail for user-controlled agents. |
| `MagicLinkPlugin` | `POST /auth/magic-link/send`, `GET/POST /auth/magic-link/verify` | Passwordless email links with a confirmation screen (`POST` redeems, `GET` never does). Auto-creates verified users or claims unverified ones. Requires `EmailSender` (unless `MagicLinkConfig.DevMode` is set) and `TwoFactorURL` next to 2FA. |
| `EmailCodePlugin` | `POST /auth/email-code/{send,verify}` | 8-digit emailed sign-in code bound to an `HttpOnly` challenge cookie in the requesting browser. |
| `OAuth2Plugin` | `GET /auth/oauth/{provider}`, `GET/POST /auth/oauth/{provider}/callback`, `GET /auth/oauth/{provider}/link` | Google, GitHub, Apple, and generic `OIDCProvider`. Requires `OAuthLinker` in prod and `TwoFactorURL` next to 2FA. |
| `TwoFAPlugin` | `POST /auth/2fa/{enroll,verify,challenge,disable,backup-codes}` | TOTP (6 digits, 30s default `Period`) + 8-char backup codes + `RequireTwoFA` middleware. |
| `AccountsPlugin` | `GET /auth/accounts`, `DELETE /auth/unlink/{provider}` | Lists and unlinks OAuth providers for an interactive browser session (refuses API tokens and embed grants with `401`, requires completed 2FA when enrolled, and refuses to remove the user's last login method). |
| `EmailVerificationPlugin` | `POST /auth/send-verification`, `GET /auth/verify-email` | Mails a verification token; redemption requires an active session of the requesting account. |
| `PasswordResetPlugin` | `POST /auth/forgot-password`, `POST /auth/reset-password` | Anti-enumeration async mail queue (200 for any address). Reset revokes all sessions, passkeys (unless [required](#requiring-a-passkey)), OAuth links/tokens, API tokens, magic links, and email codes, then emails a security notice. |
| `PasskeyPlugin` | `POST /auth/passkey/{login,register,reauth}/options`, `POST /auth/passkey/{login,register,rename,delete,reauth}`, `GET /auth/passkey/list` | WebAuthn passkeys, conditional autofill, silent upgrade, step-up reauth, and [accounts that must use one](#requiring-a-passkey). |
| `AgentPlugin` | `/auth/agent/*` | [Delegated agent access](#delegated-agent-access) through authorization code with PKCE or device authorization. |
| `TokensPlugin` | `POST/GET /auth/tokens`, `DELETE /auth/tokens/{id}` | Self-service scoped personal API tokens (`gfsk_...`) for logged-in browser sessions. |

Link-minting plugins (`MagicLinkPlugin`, `EmailVerificationPlugin`, `PasswordResetPlugin`) validate `BaseURL` at `Init` (must be absolute `http`/`https` or empty). Their `BodyTemplate` callbacks and `EmailSender.Send` receive the requester's locale context.

## Stores, entities & passwords

`auth.UserStore` (`FindByEmail`, `FindByID`, `CreateUser`, `UpdateRoles`) is the only required interface; return `auth.ErrUserNotFound` and `auth.ErrEmailTaken` for miss/conflict so DB transport errors fail loudly.

Use the built-in SQL stores—they implement the full optional extension matrix (`OAuthLinker`, `OAuthEnrichedLinker`, `OAuthProfileRefresher`, `OAuthUserCreator`, `AccountLister`, `AccountUnlinker`, `AtomicUnlinker`, `PasswordChecker`, `PasswordSetter`, `PasswordSwapper`, `PasswordClearer`, `EmailVerifier`, `EmailVerifiedChecker`, `NameStore`, `UserLister`):

```go
app.Entity("users",    auth.UserEntityConfig())    // CRUD=false, MCP=false
app.Entity("sessions", auth.SessionEntityConfig()) // CRUD=false, MCP=false
mgr.SetUserStore(auth.NewEntityUserStore(db, "users"))
mgr.SetSessionStore(auth.NewEntitySessionStore(db, "sessions"))
```

- **Auth entities are private by default:** `*EntityConfig()` keeps user/session tables off auto-CRUD and MCP. Soft-deleting a user (`Scope.SoftDelete`) immediately signs out all of their sessions, JWTs, and API tokens, blocks session-authenticated account routes, 2FA challenges, pre-delete password-reset links, and lasting-credential mints, and causes `EntityUserStore` lookups and mutations (`SetPassword`, `SwapPassword`, `ClearPassword`, `HasPassword`, `IsEmailVerified`, `MarkEmailVerified`, `UpdateRoles`, `UserName`, `SetUserName`) to skip soft-deleted rows and reject unstorable IDs with `auth.ErrUserNotFound`.
- **Durable 2FA store:** Seal TOTP secrets at rest with AES-GCM via `auth.NewEntityTwoFAStore(db, "auth_twofa", auth.EntityTwoFAStoreConfig{EncryptionKey: key, PreviousEncryptionKeys: oldKeys})`. Retired keys auto-re-seal on read.
- **Changing the 2FA store:** `(*auth.TwoFAPlugin).SetStore(store)` replaces it, before `Init` or after, but before the app serves requests, as `SetUserStore` and `SetSessionStore` do for theirs.
- **Default roles:** New accounts receive `AuthConfig.DefaultRoles` (default `["user"]`). Client-supplied `roles` fields on registration are ignored. When your own code calls `EntityUserStore.CreateUser`, nil roles store `["user"]` and an empty list stores no roles.
- **Listing users:** Use `mgr.ListUsers(ctx, auth.ListUsersOptions{Limit: 50, Offset: 0})` from trusted admin code instead of raw SQL; returns `id`/`email`/`roles` (never `password_hash`).
- **Data erasure:** `AuthManager.Init` binds `App.EraseUserData` to your configured user, session, OAuth, passkey, token, and rate-limit tables.
- **DB vs. wire JSON casing:** Auth columns use `snake_case` in SQL; auto-CRUD converts to `camelCase` JSON by default (override via `AppConfig.JSONCase`).
- **Extra user columns:** `auth.UserEntityFields()` returns the standard users fields (`email`, `password_hash`, `roles`, `password_set`, `email_verified`). Add domain columns with `With`, never a second users table:
  ```go
  Fields: auth.UserEntityFields().With(
      schema.Field{Name: "username", Type: schema.String, Unique: true},
      schema.Field{Name: "disabled_at", Type: schema.Timestamp},
  ),
  ```
- **Bootstrap admin seeds:** When creating a user programmatically (e.g., via `App.WithSeed`), call `MarkEmailVerified` immediately if your store implements `auth.EmailVerifier` so a future magic link doesn't claim and clear the seeded password.

### Password hashing & password changes

- `auth.HashPassword(pw)` returns a hash from `auth.DefaultHasher` (`auth.ErrPasswordEmpty` on an empty password); `auth.CheckPassword(pw, hash)` returns a bool. Use them for seeds and custom stores instead of calling bcrypt.
- `auth.DefaultHasher` defaults to `auth.BcryptHasher{}`. Switch to `auth.Argon2Hasher{}` (64 MiB, t=3, p=2) before `Init`; `CheckPassword` checks the `$argon2id$` prefix so legacy bcrypt rows continue working.
- `ValidatePasswordStrength` enforces at least `RecommendedMinPasswordBytes` (8) characters. `POST /auth/password` and `POST /auth/reset-password` also refuse passwords over 128 bytes; `/auth/register`, `/auth/login`, and `ValidatePasswordStrength` itself enforce no upper limit.
- `POST /auth/password` (`{"current_password", "password"}`, optional `"confirm_password"`) requires an interactive non-pending cookie session (never API tokens or embed grants) and refuses cross-site requests, missing sessions, and non-JSON content types (`415`) before counting against the shared per-IP login limiter. On success it rotates the caller's session cookie, revokes all other sessions, purges reset/magic-link tokens, and invalidates older JWTs (JWTs embed a tag derived from the password hash). API tokens stay active.

### Canonical emails

All auth flows canonicalize emails via `auth.CanonicalEmail` (strip invisible/bidi/C1 controls, Unicode NFC normalize, trim, lowercase) and reject NULs, invalid UTF-8, or non-`local@domain` strings with `400 invalid_email`. Override via `AuthConfig.CanonicalizeEmail` (must be idempotent, verified at `Init`) and call `mgr.CanonicalEmail(addr)` in host code.

## HTML forms & password reset

`/auth/login`, `/auth/register`, and `/auth/logout` branch on `Content-Type`:
- `application/json`: JSON response (`200` with `{user, token}` on login; `202 {"accepted": true}` on register—uniform for free or taken emails, never auto-logs in, burns the same hash work either way; optional `AuthConfig.RegisterEmailSender` notifies existing holders async).
- `application/x-www-form-urlencoded` or `multipart/form-data` (1 MiB cap, no file parts): `303` redirect to `?next=` (validated same-origin path starting with `/`) or `/`. Failed form posts redirect `303` back to same-origin `Referer` or configured fallbacks (`auth.SetDefaultLoginErrorPath("/login")`, `auth.SetDefaultRegisterErrorPath("/register")`) with `?error=<code>`. Standard codes include `invalid_credentials`, `credentials_required`, `weak_password`, and `rate_limit`.

Duplicate, case-folded and unknown JSON keys, and repeated form fields, are refused with `400`. A form field spelled in another case is ignored.

Build login forms with `ui.Form`, `ui.Control` (`AutoComplete: "username"`, `NoSpellCheck: true`), and `ui.PasswordInput` (`Autocomplete: "current-password"` or `"new-password"`).

### Password reset from HTML forms

| Route | Fields | Form response |
|---|---|---|
| `POST /auth/forgot-password` | `email`, `next` | `303` to `next` (or `/`) for **every** address |
| `POST /auth/reset-password` | `token`, `password`, `next` | `303` to `next` (or `/`) on success; `303` back with `?error=` on failure (query stripped so token isn't echoed) |

Set `PasswordResetConfig.LinkPath` (same-origin path, e.g., `"/reset-password"`) to point emailed links at your reset screen (`?token=...` is appended).

## Session middleware, SSR policies & BFF posture

Mount `auth.SessionMiddleware(mgr)` globally to resolve the session cookie into `auth.GetCurrentUser(ctx)` and populate `framework/owner` automatically. Importing `battery/auth` installs the process-wide owner extractor. Invalid, expired, or pending-2FA cookies clear any outer context user and 2FA assurance.

- **Route middleware:** `auth.RequireSession()` (or `auth.RequireSession(auth.WithRedirectOnFail("/login"))`) requires a browser session (refuses scoped API tokens). `auth.RequireAuth(mgr.JWT())` accepts Bearer JWTs (re-resolved against `UserStore` on every request so deletions and role downgrades take effect immediately) and clears any outer `SessionMiddleware` 2FA assurance when it binds a JWT.
- **Custom tenant-partitioned stores:** Resolve the tenant before `SessionMiddleware`, or set `AuthConfig.GlobalSessionLookup: true` if your custom stores ignore tenant context (the built-in `EntityUserStore` + `EntitySessionStore` / `MemorySessionStore` are recognized as global automatically).

### Use an existing login for row ownership

If your middleware already authenticates callers, pass the verified user to
`handler.SetUser` and tell GoFastr how to read that user's ID. For example,
if the user value is a string ID, pass `framework.WithOwnerExtractor(handler.GetUser)`
to `framework.NewApp`. For a richer user value, supply a function that returns
the ID and whether the caller is signed in. Read only trusted server-side
identity. Never take the owner ID from a request field or header.
The extractor can run several times during a single operation. Read the
same verified identity each time. Perform live session checks in the
authentication middleware or principal refresh callback.

The option applies to requests through that app's router, including with
`WithoutDefaultMiddleware`. The desktop and service batteries skip their local
user fallback when `app.HasOwnerExtractorOverride()` reports an explicit
option. An extractor does not authenticate requests or grant permissions.

For a standalone handler or a direct Go call outside the router, use
`ctx = owner.WithExtractor(ctx, lookup)` from `framework/owner`.
`owner.Get(ctx)` uses the most recent extractor on the context and calls it
with the current context on every lookup. When refreshing a session with
`handler.WithPrincipalCheck`, derive the refreshed context from the supplied
one so it retains the extractor and reads the refreshed user.

A nil extractor, a refused lookup, or a nil or blank string ID gives no owner.
There is no retry with the process-wide extractor. Requests and calls without
an override keep using the process default. Change that default only at
startup with `owner.SetExtractor`.

### Keep sessions with your identity provider

Use `auth.ExternalSessionMiddleware` on routes where the host owns the
session. Install it before `RequireSession`, role checks and the app
handler. Use one session authority per route. Keep sign-in, sign-out,
MFA, cookie policy and CSRF protection with the host. GoFastr installs
no login endpoints and mints no local session in this setup.

The source identifies a single sign-in. Its resolver checks the session
and loads the current user and roles, both for the initial request and
when a stream rechecks its principal. Capture an immutable session
reference in the closure. Verify the provider credentials using your
existing integration. Never trust a client-supplied user ID or roles.

<!-- gofastr:compile
-->
```go
package example

import (
	"context"
	"net/http"

	"github.com/DonaldMurillo/gofastr/battery/auth"
)

type HostSessions interface {
	VerifiedSessionID(*http.Request) (string, error)
	CurrentUser(context.Context, string) (auth.User, error)
}

func members(s HostSessions, next http.Handler) http.Handler {
	sessions := auth.ExternalSessionMiddleware(func(r *http.Request) (auth.ExternalSession, error) {
		id, err := s.VerifiedSessionID(r)
		if err != nil || id == "" {
			return auth.ExternalSession{}, err
		}
		return auth.ExternalSession{
			ID: id,
			Resolve: func(ctx context.Context) (auth.User, error) {
				return s.CurrentUser(ctx, id)
			},
		}, nil
	})
	return sessions(auth.RequireSession()(next))
}
```

Use a stable issuer-specific sign-in ID. Map the account to the same
user ID as your owner columns. Return an empty session for absent or
invalid credentials and `(nil, nil)` from the resolver for expired or
revoked sessions. A provider error or incomplete session returns HTTP 503.
A stream stops on revocation, lookup failure or a change of user.
Use `auth.WithSessionLogger(logger)` to direct warnings to your logger.
Warnings identify the failed step and omit session IDs and raw provider
errors. Pass `auth.WithSessionLogger(nil)` to disable them.
GoFastr does not infer two-factor assurance from the external session.

### Accept Clerk, WorkOS or another service's token

When the service signs its session tokens (JWT) and publishes the keys
(JWKS), GoFastr checks them itself, without the service's SDK.
`auth.NewJWTSessions` returns an `auth.ExternalSessionProvider`, the one
interface the rest of the app sees, so changing the service changes this
function alone:

<!-- gofastr:compile
-->
```go
package example

import (
	"os"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework"
)

func identity() (auth.ExternalSessionProvider, error) {
	if os.Getenv("IDENTITY_PROVIDER") == "workos" {
		return auth.NewJWTSessions(auth.WorkOSSessions(os.Getenv("WORKOS_CLIENT_ID")))
	}
	return auth.NewJWTSessions(auth.ClerkSessions(
		os.Getenv("CLERK_FRONTEND_API_URL"), // https://clerk.example.com
		os.Getenv("APP_ORIGIN"),             // https://app.example.com
	))
}

func setup(app *framework.App) error {
	sessions, err := identity()
	if err != nil {
		return err
	}
	app.Use(router.Middleware(auth.ExternalSessionMiddleware(sessions.Session)))
	return nil
}
```

`RequireSession`, `RequireRole`, owner-scoped entities and `auth.MCPUser`
then work as they do with GoFastr's own sessions. `auth.GetCurrentUser(ctx)`
returns an `*auth.ExternalUser`:

| Field | Clerk | WorkOS |
|---|---|---|
| `Subject`, also `GetID()` | `sub` | `sub` |
| `SessionID` | `sid` | `sid` |
| `OrganizationID` | `o.id`, or `org_id` in a version 1 token | `org_id` |
| `Roles` | `o.rol`, or `org_role` | `role` and `roles` |
| `Email`, `EmailVerified` | `email`, `email_verified` | `email`, `email_verified` |
| `Claims` | every claim | every claim |

- **Email is in neither service's token by default.** In Clerk, add
  `"email": "{{user.primary_email_address}}"` and
  `"email_verified": "{{user.email_verified}}"` to the session token's custom
  claims. In WorkOS, add them to the JWT template from the `user` object.
- **An organization role is named `org:<role>`,** as in
  `RequireRole("org:admin")`. Anyone who creates an organization is its admin,
  so a plain `admin` would open the [admin panel](admin.md) to them.
- **The role says nothing about which organization.** Limit rows and actions
  to `OrganizationID` as well.
- **Clerk** tokens are read from the `Authorization: Bearer` header and the
  `__session` cookie. List every origin the app is served from, since the
  token's `azp` must be one of them. A session that still has to choose an
  organization (`sts: pending`) counts as signed out.
- **WorkOS** access tokens are read from the `Authorization: Bearer` header.
  The cookie its AuthKit SDKs set is encrypted and cannot be read here. If your
  callback stores the access token in a cookie of its own, name it in
  `Cookies`. Set `Issuer` to the `issuer` in
  `https://api.workos.com/user_management/<client ID>/.well-known/openid-configuration`
  when that differs, as it does with a custom domain.
- **A session in a cookie needs CSRF protection** for unsafe methods, such as
  `auth.CSRF`.

For a service without a preset, fill in the config. To use your own accounts,
return them from `MapUser`. Look them up by issuer and subject, never by an
email that is not verified:

<!-- gofastr:compile
-->
```go
package example

import (
	"context"

	"github.com/DonaldMurillo/gofastr/battery/auth"
)

type Accounts interface {
	ByIdentity(ctx context.Context, issuer, subject string) (auth.User, error)
}

func ownService(accounts Accounts) (auth.ExternalSessionProvider, error) {
	return auth.NewJWTSessions(auth.JWTSessionConfig{
		Provider:  "example",
		Issuer:    "https://id.example.com",
		JWKSURL:   "https://id.example.com/.well-known/jwks.json",
		Audiences: []string{"https://app.example.com"},
		Header:    "Authorization",
		Cookies:   []string{"id_session"},
		ReadClaims: func(claims map[string]any, user *auth.ExternalUser) {
			user.OrganizationID, _ = claims["team"].(string)
		},
		MapUser: func(ctx context.Context, user *auth.ExternalUser) (auth.User, error) {
			return accounts.ByIdentity(ctx, user.Issuer, user.Subject)
		},
	})
}
```

`MapUser` runs on every request. A nil user means signed out, and an error
answers 503. Subjects belong to one service, so moving to another means
matching accounts again. A service with no signed token gets a type of its own
with a `Session` method.

To trade the token for a session of your own, such as one `MintSession` makes,
check it with `Verify(ctx, token)`. It is a method of the `*auth.JWTSessions`
that `NewJWTSessions` returns, so keep that value: the interface does not have
it. `auth.ErrSessionTokenRefused` means the token proves nothing, and any other
error that nobody can tell now.

**What is refused.** `NewJWTSessions` returns an error, in development too,
without an issuer, a JWKS URL, a cookie or header, and `Audiences` or
`AuthorizedParties`, or when one of their values is empty. URLs must be
`https`, unless the issuer itself is `http` on localhost. A token needs an
RS256 or ES256 signature by a published key, the exact `iss`, `exp`, `sub` and
`sid`, and has to match each of `Audiences` and `AuthorizedParties` that is
set. A token with an `aud` is refused while `Audiences` is empty, and so is
one over 16 KiB. Clocks may differ by `ClockSkew`, 5 seconds by default. A
refused token counts as signed out, so a guarded route answers 401. The reason
is logged at debug level, or as a warning when the service signed the token
for another app.

**Key rotation** needs no restart. The keys are fetched again after
`JWKSCacheTTL` (5 minutes), and when a token names an unknown key, at most
every 10 seconds. A request with a known key waits for that at most a second.
A failed fetch is logged as a warning, and the next one waits a minute.
Meanwhile known keys work for up to one more hour. Without a usable key
requests get 503, and a fetch is tried at most every 5 seconds.

**Signing out.** The token is proof until it expires: one minute with Clerk,
and as set in the dashboard with WorkOS. A session revoked at the service lasts
until then, unless `MapUser` asks the service. An open stream ends with its
token, and reconnects with the refreshed one.

### A link from another site into a guarded page

Because session cookies use `SameSite=Strict`, top-level links from email or chat omit the cookie. When a cross-site `GET`/`HEAD` document navigation arrives with no session cookie and would hit a `401` or a login redirect, `SessionMiddleware` responds with a `200` (`Cache-Control: no-store`) same-origin hop page (`Refresh: 0;url=<path>` + Continue link, customizable via `AuthConfig.Pages.Hop`). The browser reloads same-site with the cookie attached. A navigation that a service worker passes on, which arrives with `Sec-Fetch-Dest: empty`, gets the hop too. Non-navigation requests (`fetch`, islands, `POST`, `curl`) are untouched.

Built-in gates (`RequireSession`, `SessionPolicy`, `RolePolicy`, `battery/admin`) mark login redirects automatically. Custom redirect guards should call `handler.NoteSessionRefusal(ctx)` before redirecting:

<!-- gofastr:compile
import "net/http"
import "github.com/DonaldMurillo/gofastr/battery/auth"
import "github.com/DonaldMurillo/gofastr/core/handler"
-->
```go
func guard(next http.Handler) http.Handler {
    return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
        if auth.GetCurrentUser(r.Context()) == nil {
            handler.NoteSessionRefusal(r.Context())
            http.Redirect(w, r, "/login", http.StatusSeeOther)
            return
        }
        next.ServeHTTP(w, r)
    })
}
```

<!-- gofastr:compile
import "context"
import "github.com/DonaldMurillo/gofastr/battery/auth"
import "github.com/DonaldMurillo/gofastr/core-ui/app"
import "github.com/DonaldMurillo/gofastr/core-ui/app/decide"
import "github.com/DonaldMurillo/gofastr/core/handler"
-->
```go
// Attach with screen.WithPolicy(app.PolicyFunc(membersOnly)).
func membersOnly(ctx context.Context) app.Decision {
    if _, ok := auth.SessionFrom(ctx); ok {
        return decide.Allow()
    }
    handler.NoteSessionRefusal(ctx)
    return decide.Redirect("/login")
}
```

### Per-SSR-screen policies

Gate `uihost` screens before `Load()` runs using `auth.SessionPolicy` (defaults to `Redirect("/login?next=...")`) and `auth.RolePolicy` (defaults to `Block(403)`, also consults any `access.Decider`):

```go
dash := app.NewScreenGroup("/dashboard", dashLayout, auth.SessionPolicy())
dash.Screen(app.NewScreen("billing", &Billing{}).
    WithPolicy(auth.RolePolicy(auth.Roles("admin"))), nil)

// Serve Landing to anonymous visitors and Dashboard to signed-in users on "/":
application.RegisterScreen(
    app.NewScreen("/", &Dashboard{}).WithPolicy(
        auth.SessionPolicy(auth.WithRenderAlt(func() component.Component { return &Landing{} })),
    ),
    nil,
)
```

Options are last-write-wins (`WithRedirect`, `WithBlock`, `WithBlockReason`, `WithRenderAlt`). `WithRedirect` sets `next` in the query before any `#fragment` (replacing any existing `next` param); suppress it with `auth.NoNext()`:

<!-- gofastr:compile
import "github.com/DonaldMurillo/gofastr/battery/auth"
-->
```go
auth.SessionPolicy(auth.WithRedirect("/marketing", auth.NoNext()))
```

When a screen policy returns `decide.Redirect("/search?q=a b")`, the host
sends `/search?q=a%20b` in `Location` for HTML and negotiated Markdown,
or in `X-Gofastr-Location` for an in-app navigation to a safe relative URL.
For an in-app navigation to an absolute `https://` URL, the host sends the
URL in `X-Gofastr-Document` with its spaces encoded the same way.

Inside a component's `RenderCtx`, call `auth.SessionFrom(ctx)` for conditional UI elements.

### CSRF & Browser-Backend (BFF) posture

`auth.CSRF(opts ...auth.CSRFOption)` returns signed double-submit-cookie middleware that checks every unsafe method (POST, PUT, PATCH, DELETE). Mount it once:

```go
app.Use(auth.CSRF(
	auth.WithCSRFSecret(secret),          // []byte HMAC key; without it each process picks a random one
	auth.WithCSRFCookieSecure(!devMode),  // Secure cookie; on HTTPS the name gains the __Host- prefix
	auth.WithCSRFAuthRoutes(mgr),         // exempt POST {BasePath}/logout and form-post OAuth callbacks
))
```

The options, all `auth.CSRFOption`:

| Option | Effect |
|---|---|
| `WithCSRFSecret(key []byte)` | HMAC key for the token. Set it in production so tokens survive restarts and match across replicas. |
| `WithDevCSRFKey(path string)` | Loads or creates a stable dev key at `path`. Development only. |
| `WithCSRFCookieSecure(secure bool)` | Marks the cookie `Secure`. |
| `WithCSRFCookieName(name string)` | Renames the cookie (default `auth_csrf`). |
| `WithCSRFSkipPaths(prefixes ...string)` | Exempts path prefixes, keeping the built-in skips. |
| `WithCSRFAuthRoutes(mgr *auth.AuthManager)` | Exempts the logout POST and form-post OAuth callbacks, which check origin themselves. Panics on a nil manager. |

Every POST form must then carry the token:

- `ui.Form(ui.FormConfig{Ctx: ctx, ...})` stamps it for you when `Ctx` is the render context.
- In a hand-written form inside a screen's `RenderCtx`, add `render.HTML(auth.CSRFInputFromCtx(ctx))`; `auth.CSRFTokenFromCtx(ctx)` returns the bare token.
- In a plain handler, use `auth.CSRFInputHTML(r)` or `auth.CSRFToken(r)`.
- JavaScript sends the token in the `X-CSRF-Token` header (`auth.CSRFHeaderName`). Read it from the cookie, which is not HttpOnly: on HTTPS the middleware names it `__Host-auth_csrf`, on plain HTTP `auth_csrf` (`auth.CSRFCookieName`). Check the `__Host-` name first.

In a [browser build](wasm.md) `auth.CSRF` puts `auth.BrowserCSRFPrefix` in front of the cookie's name, as in `gofastr_auth_csrf`, so the app in the browser and a server at the same address keep a cookie each. Without a key of yours it makes one from the `GOFASTR_SECRET` of that browser, so an open page can still save after the browser restarted the app. Have a script in a page of such an app read the token from `<meta name="csrf-token">`, not from a cookie: the server's cookie is there too.

Bearer tokens (`Authorization: Bearer`, `X-API-Key`), verified embed exchanges, and `App.InProcessHandler()` calls skip CSRF; Basic/Digest/Negotiate do not.

**Login/register/logout carry their own cross-site guard.** Because login CSRF requires no pre-existing cookie, those endpoints (and bodyless 2FA endpoints `/2fa/{enroll,disable,backup-codes}`) refuse cross-site POSTs for all preflight-free content types (`application/x-www-form-urlencoded`, `multipart/form-data`, `text/plain`, and missing `Content-Type`) whenever `Origin` or `Sec-Fetch-Site: cross-site` indicates another site. JSON POSTs stay exempt because browsers preflight cross-site JSON.

For same-backend browser apps behind HTTPS, use the all-in-one BFF preset instead of wiring session, CSRF, and origin checks separately:

```go
app := framework.NewApp(
    framework.WithAPIPrefix("/api"),
    auth.WithBFFPosture(mgr, auth.BFFPostureConfig{
        AllowedOrigins: []string{"https://app.example.com"},
    }),
)
app.RegisterBattery(mgr)
```

`WithBFFPosture` forces cookie-only login (omits JWT from login JSON), enforces `Secure` session and CSRF cookies (so run behind HTTPS even if `DevMode` is true), mounts `SessionMiddleware` + CSRF, rejects non-allowlisted origins and Bearer JWTs under `APIPrefix`, and still permits `gfsk_` API tokens (customize via `BFFPostureConfig.TokenPrefix`).

`AllowedOrigins` requires exact `http://` or `https://` origins (no wildcards). When `APIPrefix` is unset, CRUD mounts at the root and the origin guard covers the whole app—include the app's own origin in `AllowedOrigins` for Origin-carrying browser requests. `framework/ui.SignOut` stays compatible: the logout path and form-POST OAuth callbacks are exempt from the generic CSRF token check (they verify origin themselves).

## Service accounts & scoped API tokens

Non-human clients (CI, scripts, customer CLIs) authenticate with `gfsk_`-prefixed API tokens (`gfsk_` + 40 random hex chars; only `sha256` + display prefix are stored, plaintext shown once). Tokens belong to a human user or a programmatic-only **service account** (`auth.NewServiceAccount`):

```go
ts, _ := auth.NewSQLAPITokenStore(db)
ss, _ := auth.NewSQLServiceAccountStore(db)

// Service account (no login path; manage from server code, disable via SetDisabled):
sa := auth.NewServiceAccount("ci-runner", []string{"deploy", "reader"})
_ = ss.Create(ctx, sa)

plaintext, rec, err := auth.IssueToken(ctx, ts, auth.TokenSpec{
    Name:      "ci-deploy",
    OwnerKind: "service", // "user" | "service"
    OwnerID:   sa.ID,
    Scopes:    []string{"posts:read", "role:deploy"},
    TTL:       30 * 24 * time.Hour, // 0 = no expiry
})

// Middleware wiring alongside SessionMiddleware:
app.Use(auth.SessionMiddleware(mgr))
app.Use(auth.TokenMiddleware(mgr.UserStore(), ss, ts, auth.WithTokenAudit(auditSink)))
app.Use(auth.RequireAPIScopes("/api")) // enforces <resource>:read / <resource>:write across /api; the prefix is cleaned like WithAPIPrefix's
```

- **Scopes narrow capabilities:** Scopes follow `resource:verb` with `*` wildcards (`posts:*`, `*:read`, `*:*`; max 32 scopes). Sessions and JWTs pass `auth.RequireScope` / `auth.RequireAPIScopes` unscoped; API tokens must hold the required scope on the route, on any `?include=` / `?rel.field=` / cascade target, and `"role:<name>"` for role gates (`RequireRole`, `MCPRole`). Without `RequireAPIScopes` or `RequireScope`, scopes still limit what declared `Access` permissions, role gates and relation reads allow, but a route with no permission of its own does not check them.
- **Self-service (`TokensPlugin`):** `POST/GET /auth/tokens` and `DELETE /auth/tokens/{id}` require an interactive browser session (and completed 2FA if enrolled)—an API token or embed grant cannot mint or list tokens (`401`). Omitted `ttl_seconds` mints a non-expiring token.
- **Generated clients:** Set `client.Token = plaintext`; Bearer requests skip CSRF automatically.

## Delegated agent access

Use `auth.AgentPlugin` to let a person approve a registered client for one HTTPS resource, such as an MCP endpoint. The person remains the owner of their data. A public client ID identifies a software registration. It cannot prove the identity of an individual agent or device. Use a [service account](#service-accounts--scoped-api-tokens) for a job that needs its own permissions.

This example adds delegation to an existing manager before initialization. It uses a SQL database, an existing UI host, and a dedicated secret of at least 32 random bytes shared by all replicas.

```go
tokens, err := auth.NewSQLAPITokenStore(db)
if err != nil {
    return err
}
agents := &auth.AgentPlugin{
    DB: db, Key: agentKey,
    Resource:  "https://app.example.com/mcp",
    LoginPath: "/login",
    MaxTTL:    time.Hour,
    Render:    authui.AgentPages(host),
    Clients: map[string]auth.AgentClient{
        "notebook": {
            Name:         "Notebook",
            RedirectURIs: []string{"https://notebook.example.org/callback"},
            Device:       true,
            Scopes:       []string{"notes:read", "notes:write"},
        },
    },
}
mgr.Use(auth.NewTokensPlugin(tokens)).Use(agents)
if err := mgr.Init(nil); err != nil {
    return err
}
opts := append(agents.Discovery(), framework.WithDB(db),
    framework.WithAPIPrefix("/api"), framework.WithMCP())
app := framework.NewUIHostApp(host, opts...)
app.AddDeployShapeChecker(mgr)
app.Use(auth.SessionMiddleware(mgr), agents.Protect("notes:read"),
    auth.CSRF(agents.CSRFOption()), auth.RequireAPIScopes("/api"))
mgr.RegisterRoutes(app.Router())
```

Import `github.com/DonaldMurillo/gofastr/battery/auth/authui` for the built-in pages. Add `authui.ConnectAgent(ctx, mgr)` to an account screen for device code entry. For browser authorization the client opens the authorization endpoint itself. An optional same-origin `LoginPath` receives a relative `next` query parameter. Without it an unauthenticated request gets 401. Validate the return path when completing sign-in.

The middleware order matters. `Protect` reserves the exact resource path for agent tokens with the named scope. It returns a Bearer challenge with the resource metadata URL. Install it after session resolution and before CSRF so a client can discover the authorization server on its first POST. `CSRFOption()` exempts the two machine POST endpoints. Approval and code entry require the CSRF middleware, a live browser session, and completed two-factor authentication when enrolled. Serve the configured origin over HTTPS and preserve its Host header at the proxy.

Check every tool's permissions. In this example even a writer needs `notes:read` to enter MCP. `RequireAPIScopes` checks the underlying entity routes, including MCP calls that dispatch to those routes. A custom tool must check its own scope with `auth.HasScope` and enforce its ownership policy. A token for `/mcp` cannot be used directly on `/api/notes`.

To enforce [company and owner permissions](agent-permissions.md), check the current policy in each tool before acting. The OAuth plugin handles the user’s delegation to a registered client. It does not map a client ID to a specific agent or company. The [audit log](audit-log.md) records `agent.allow` and `agent.deny` with the client ID, resource and requested scope when an audit sink is configured.

### Client requests

All routes below use the default `BasePath`. Send POST bodies as `application/x-www-form-urlencoded`. Scopes are space-separated, explicit permissions from that client's list. Wildcards and role scopes are refused. The default grant window is ten minutes. The access token lifetime starts at approval and defaults to one hour. Set `MaxTTL` in whole seconds up to 24 hours.

| Route | Client or browser action |
|---|---|
| `GET /auth/agent/authorize` | Send `response_type=code`, `client_id`, an exact registered HTTPS `redirect_uri` without query or fragment, `resource`, `scope`, `state`, `code_challenge`, and `code_challenge_method=S256` (RFC 7636). Check the returned state. Denial returns `error=access_denied`. |
| `POST /auth/agent/device` | For a client with `Device: true`, send `client_id` and `scope`. Show the returned `user_code` and `verification_uri` to the user. Keep the `device_code` private (RFC 8628). |
| `GET/POST /auth/agent/activate` | The person enters `user_code` from their own device and reviews the client, account, permissions and lifetime. |
| `POST /auth/agent/decision` | The consent form submits the session-bound `ticket` and `decision=allow` or `decision=deny` once. A custom `Render` function receives `auth.AgentPage`. Include the CSRF field in both browser forms. |
| `POST /auth/agent/token` | For `grant_type=authorization_code`, send `client_id`, `code`, `code_verifier`, `redirect_uri` and the same `resource`. For `grant_type=urn:ietf:params:oauth:grant-type:device_code`, send `client_id` and `device_code`. Device requests default to the single configured resource. |

Poll at the returned interval. On `authorization_pending` keep waiting. On `slow_down` add five seconds to subsequent intervals. Stop on denial or expiry. A successful exchange returns `access_token`, `token_type`, `scope` and `expires_in`. Send the token as an Authorization Bearer header. Repeat authorization after expiry. Clients must be pre-registered and cannot request refresh tokens.

Direct calls to `SQLAPITokenStore.Create` return `ErrInvalidTokenSpec` for a name containing NUL or invalid UTF-8, just like `IssueToken`.

Users can list and revoke approvals through `GET /auth/tokens` and `DELETE /auth/tokens/{id}`. Approval creates a token even if the client never finishes the exchange. The SQL grant table temporarily holds encrypted delivery data. Exchange deletes the row. A token digest recorded before creation lets the server revoke an interrupted issuance after its one-minute deadline. Startup, new grants and polling an expired issuance trigger cleanup. If a timed-out write is still missing, cleanup retries on later runs until the token expires. Replicas serving the same resource must share both grant and token stores. The server emits `token.created` after the grant is ready. Use shared PostgreSQL for multiple replicas. `RateLimit` configures the per-IP limiter across agent endpoints (60 requests per minute by default). Configure a shared limiter store for multiple replicas.

## The 2FA flow

```
POST /auth/login         → 200, Set-Cookie (PendingTwoFactor=true), {"two_factor_required": true} (no JWT)
GET  /auth/me            → 403 "two-factor verification required"
POST /auth/2fa/challenge → 200, Set-Cookie: fresh TwoFactorVerified session (pending session deleted)
GET  /auth/me            → 200
```

- HTML form logins redirect `303` to `WithTwoFactorURL`; render the 6-digit TOTP input with `ui.OneTimeCode` (or `ui.Control` for 8-char backup codes) posting `code` + `next` to `/auth/2fa/challenge`.
- **Every login path must mint via `AuthManager.MintSession(ctx, userID, ttl)`** so pending 2FA is enforced uniformly and fails closed (`ErrTwoFactorEnforcement`) if 2FA state cannot be read.
- **Reading it in a handler:** `mgr, twoFactor := auth.SessionManager(ctx)` returns the manager whose session named the request's user, and whether that session passed the second factor. `mgr` is nil for a request that no session signed in, such as one with an API token.
- **Positive step-up:** Self-service 2FA routes (`enroll`, `verify`, `disable`, `backup-codes`) and `RequireTwoFA()` verify `Session.TwoFactorVerified` (so a session minted *before* 2FA enrollment cannot disable 2FA), and all 2FA routes (including `/auth/2fa/challenge`) refuse API tokens, embed grants, and soft-deleted users with `401`. `RequireTwoFA` also binds to the same user's stepped-up cookie session on network requests (or outer recorded assurance on marked in-process calls).
- **Challenge limit:** `TwoFAConfig.ChallengeAttemptsPerSession` (default 10) deletes the pending session after too many failed guesses across any IP.

## Emailed sign-in codes

`EmailCodePlugin` signs users in with an 8-digit code emailed to their address—ideal on mobile or native apps where magic links open the wrong browser:

```go
tokens, _ := auth.NewSQLMagicLinkTokenStore(db)
mgr.Use(auth.NewEmailCodePlugin(auth.EmailCodeConfig{
    EmailSender:  mailer, // SendSignInCode(ctx, email, code string) error
    TokenStore:   tokens,
    OnSuccessURL: "/app",
    TwoFactorURL: "/login/2fa",
}))
```

- `POST /auth/email-code/send` (`email`) sets an `HttpOnly`, `SameSite=Strict` challenge cookie (`__Host-gofastr_email_code`) and returns uniform success.
- `POST /auth/email-code/verify` (`code`, ignoring spaces/hyphens) only succeeds in the browser holding that cookie. Capped at 5 guesses per challenge, `AddressGuessLimit` (default 10/hr) per address, and `CodeTTL` (default 10m). Codes are derived via HMAC from `JWTSecret` (nothing reusable stored). Account auto-creation, unverified-account claiming, and 2FA work identically to magic links.

A form post's `next` (a same-origin path) wins over `OnSuccessURL` on `verify`, and a wrong code sends the form back to its page with `?error=` and the same `next`. Set `EmailCodeConfig.OnFailureURL` to that page: without it the way back is the `Referer`, which GoFastr's default `Referrer-Policy: no-referrer` leaves out, so the form falls back to the login error path. That page can say where the code went: keep the plugin and call `plugin.SentTo(r)`, which is empty in a browser that holds no live challenge.

## Invite-only apps

By default a mailed or OAuth sign-in creates an account for an address it has not seen. Set `AuthConfig.InviteOnly` when only people you add may sign in:

```go
links := auth.NewMagicLinkPlugin(auth.MagicLinkConfig{BaseURL: origin, EmailSender: mailer, TokenStore: tokens})
mgr := auth.New(auth.AuthConfig{InviteOnly: true /* stores, secret */})
mgr.Use(links)
```

- `/auth/register` is not mounted, and a magic link, an emailed code or a new OAuth identity never creates an account.
- `send` answers a stranger exactly as it answers a member, and mails only the member. The mail goes through a queue after the answer, so timing tells nothing either; a failed send is logged, not returned.
- An OAuth newcomer gets `403` with the reason `not_invited`.
- An invited person's first sign-in is the mailed link or code, which proves the address. Google and the like answer `409` until then, and can be used afterwards.

To invite someone, create the account, then put a link of your own in your invitation mail. `CreateLink` skips the send limits, so call it only from code that has checked who is asking:

```go
user, err := store.CreateUserNoPassword(ctx, email, []string{"client"})
// ...
link, err := links.CreateLink(ctx, email, auth.MagicLinkOptions{TTL: 7 * 24 * time.Hour, Next: "/welcome"})
```

Inside `App.InTx`, use `store.CreateUserNoPasswordTx(ctx, tx, email, roles)`, so the account commits with your own row for the person. Mint the link after the commit, in the job that sends the mail (see [Enqueue with a write](queue.md#enqueue-with-a-write)).

Both store the address in the manager's canonical form (`mgr.CanonicalEmail`), the one every sign-in looks up, and refuse an empty one.

The link works once and lands on `Next`. Treat it as a password: put it in the mail and nowhere else.

To take someone's access away and keep the record of what they did, call `store.DeleteUserTx(ctx, tx, userID)`. The account and its provider links go, so its sessions and API tokens stop working, and the address can be invited again. A code or link already mailed names the address, not the account, so after the commit call `manager.WithdrawMailedSignIns(ctx, userID, email)` to end those too. A sign-in already under way then reaches only the account that held the address when it began; if there was none and anyone may register, it finishes as a first sign-in, so call it before the address is given to someone else. Your own rows and the audit log keep the id. When the person asks to be forgotten, call `App.EraseUserData` instead.

To let someone change their address, mail a one-time token to the new one, redeem it, then call `store.ChangeEmailTx(ctx, tx, userID, email)`. It marks the address verified, so call it only after that proof. The id and open sessions stay, and the old address no longer signs in; call `manager.WithdrawMailedSignIns(ctx, userID, oldEmail)` after the commit, which also ends a password-reset link mailed there. Another account's address answers `auth.ErrEmailTaken`.

## Magic links, unverified-account claiming & custom pages

### Following a magic link does not sign you in; confirming does

`GET /auth/magic-link/verify?token=...` renders a confirmation page ("Continue to sign in as …?") and redeems nothing—blocking mail scanners and login-CSRF links. A same-origin `POST` from that page redeems the token and redirects `302` to `OnSuccessURL` (or `TwoFactorURL` when 2FA is enabled).

Set `MagicLinkConfig.OnFailureURL` to a page of your app, such as `/sign-in`. A used or expired link then lands there with the reason in `?error=` (`invalid_token`) instead of answering `401` JSON.

### Proving the mailbox claims an unverified account

When a magic link, emailed code, or completed password reset proves ownership of an **unverified** account (blocking pre-registration squatting), GoFastr claims the account before minting a session: it revokes all sessions, removes all OAuth links and stored provider tokens, clears the squatter's password (for magic link/code), deletes all passkeys, revokes all API tokens, revokes sessions a second time, and finally marks `email_verified = true` (retaining any enrolled 2FA). Already-verified accounts are never claimed.

### Styling confirmation & hop pages

Pass `authui.Pages(host)` from `battery/auth/authui` to render confirmation and same-site hop pages with your app's `ui.AuthCard` and theme:

```go
mgr := auth.New(auth.AuthConfig{
    Pages: authui.Pages(host),
})
```

To draw them some other way, implement `auth.Pages`. Its two methods get the response writer, the request and the page data; the battery has already set `Cache-Control: no-store` and `Referrer-Policy: no-referrer`:

```go
type myPages struct{ host *uihost.UIHost }

func (p myPages) MagicLinkConfirm(w http.ResponseWriter, r *http.Request, d auth.ConfirmPageData) {
    p.host.RenderScreen(w, r, confirmScreen{d: d}, uihost.ScreenResponse{})
}

func (p myPages) Hop(w http.ResponseWriter, r *http.Request, d auth.HopPageData) {
    p.host.RenderScreen(w, r, hopScreen{d: d}, uihost.ScreenResponse{})
}

func (s confirmScreen) RenderCtx(ctx context.Context) render.HTML {
    return ui.AuthCard(ui.AuthCardConfig{
        Title: s.d.Words.Title,
        Body: ui.Form(ui.FormConfig{
            Action:      s.d.Action,
            SubmitLabel: s.d.Words.Submit,
        },
            // Words.Ask is escaped already. Any other dynamic value (d.Email, d.Token)
            // must go through an escaping builder, never raw into render.HTML.
            html.Paragraph(html.TextConfig{}, render.HTML(s.d.Words.Ask)),
            html.Paragraph(html.TextConfig{}, render.Text(s.d.Words.Warning)),
            html.Input(html.InputConfig{Type: "hidden", Name: "token", Value: s.d.Token}),
            // CSRFField is required under auth.CSRF() / WithBFFPosture.
            render.HTML(s.d.CSRFField)),
    })
}
```

## Passkeys (WebAuthn)

`PasskeyPlugin` implements stdlib WebAuthn (ES256, EdDSA, RS256 2048–8192 bits, attestation `none`, clone-counter detection, immutable backup-eligibility check) with lazy-loaded browser modules (`passkey` for login/autofill, `passkey-manage` for settings/step-up):

```go
passkeys, _ := auth.NewSQLPasskeyStore(db)
challenges, _ := auth.NewSQLMagicLinkTokenStore(db)

mgr.Use(auth.NewPasskeyPlugin(auth.PasskeyConfig{
    RPID:           "example.com",
    Origins:        []string{"https://example.com"},
    Store:          passkeys,
    ChallengeStore: challenges,
    OnSuccessURL:   "/app",
    TwoFactorURL:   "/login/2fa", // required next to 2FA
    NoticeSender:   mailer,       // emails verified owner on add (or set NoAddedNotice: true)
}))
```

Key options: `RPName`, `ChallengeTTL` (5m), `MaxPerUser` (20, enforced atomically), `ReauthTTL` (5m), `ReauthMinAge` (1h), `RateLimit` (30/min), `RequiredFor` ([below](#requiring-a-passkey)).

- **Buttons & attributes:** Add `ExtraAttrs` from `PasskeyLoginAttrs(base)`, `PasskeyRegisterAttrs(base)`, `PasskeyRenameAttrs(base, id)`, `PasskeyDeleteAttrs(base, id)`, `PasskeyReauthAttrs(base)`, `PasskeyNameAttrs()`, `PasskeyListAttrs(base)` (syncs removals to password managers via the WebAuthn Signal API), or `PasskeyUpgradeAttrs(base)` (silent conditional create after password login). Buttons render `hidden` and appear only when WebAuthn is available; include `<meta name="csrf-token">` behind `auth.CSRF`.
- **Autofill sign-in:** Combine `auth.PasskeyAutocomplete` (`"username webauthn"`) and `auth.PasskeyAutofillAttrs`:

<!-- gofastr:compile
import "github.com/DonaldMurillo/gofastr/battery/auth"
import "github.com/DonaldMurillo/gofastr/framework/headless"
import "github.com/DonaldMurillo/gofastr/core/render"
import "github.com/DonaldMurillo/gofastr/framework/ui"
stmt: _ = field
-->
```go
field := func(c headless.FieldControl) render.HTML {
	return ui.Control(ui.ControlConfig{
		Field: c, Type: "email", Name: "email",
		AutoComplete: auth.PasskeyAutocomplete,
		ExtraAttrs:   auth.PasskeyAutofillAttrs("/auth"),
	})
}
```

- **Step-up confirmation:** Put `PasskeyReauthAttrs(base)` on a form button; the module writes a single-use proof into `auth.PasskeyReauthField` (`passkey_reauth`), and your handler redeems it:

<!-- gofastr:compile
import "net/http"
import "github.com/DonaldMurillo/gofastr/battery/auth"
var passkeys *auth.PasskeyPlugin
var w http.ResponseWriter
var r *http.Request
-->
```go
if err := passkeys.RedeemReauthProof(r, r.FormValue(auth.PasskeyReauthField)); err != nil {
	http.Error(w, "Confirm with your passkey first.", http.StatusForbidden)
	return
}
```

Only passkeys registered *before* the current session began and at least `ReauthMinAge` old qualify for step-up. Once an account has a qualifying passkey, adding or deleting passkeys requires a step-up proof too. Password resets delete all passkeys, except on an account `RequiredFor` names; password changes keep them.

### Requiring a passkey

`RequiredFor` names the accounts whose every sign-in includes a passkey, such as your staff:

```go
RequiredFor: func(ctx context.Context, userID string) (bool, error) {
    return people.IsStaff(ctx, userID)
},
TwoFactorURL: "/sign-in/passkey",
```

- A password, magic link, emailed code or OAuth sign-in of such an account is pending, so the app still treats the request as signed out, and goes to `TwoFactorURL`. Magic links and emailed codes add the page the reader was after as `?next=`. Set the same page on every sign-in plugin; `Init` refuses a missing one.
- That page shows a `PasskeyLoginAttrs(base)` button and, while the account has no passkey, a `PasskeyRegisterAttrs(base)` one. `auth.PasskeyNextAttrs(path)` on either sets where it goes afterwards. `(*PasskeyPlugin).Waiting(r)` says whose sign-in waits and whether it is the first; a screen reads `r` with `app.RequestFromContext(ctx)`.
- A sign-in held back this way may add the account's first passkey, and nothing more. Whoever reaches the mailbox first can do that, so have people set theirs up as soon as you turn this on.
- The last passkey cannot be removed (`409`, `passkey_last`), and a password reset keeps them. For a lost device, let an administrator call `DeletePasskeysForUser` and end that person's sessions.
- Sessions from before `RequiredFor` named the account keep working. End them, or refuse them with `auth.SessionManager(ctx)`, whose second result says whether the session passed its second step.
- It cannot run beside `TwoFAPlugin`: a session records that a second step passed, not which. An error from `RequiredFor` refuses the sign-in.
- A passkey store of your own also needs `PasskeyLastKeeper`: a delete that counts and refuses the last one.

## OAuth 2.0, OIDC & Sign in with Apple

### Identity linking & security guarantees

- **Durable link required:** `OAuth2Plugin` binds `(provider, provider_id)` via `OAuthLinker` (`EntityUserStore` creates `<users>_oauth_links`) and fails closed at `Init` without it (unless `DevMode` or `AllowInMemoryStores`).
- **Browser-bound state + PKCE:** Starting a flow sets an `HttpOnly`, `SameSite=Lax` state cookie (`__Host-gofastr_oauth_state` in prod) matched at callback, with single-use nonces and S256 PKCE enabled by default (`DisablePKCE` opts out). `StateSecret` must be ≥16 bytes (panics otherwise). Provider keys must match `[A-Za-z0-9_-]{1,64}`.
- **Durable replay protection:** `EntityUserStore` automatically supplies a SQL replay table alongside its users table. Production configurations without an `EntityUserStore` at initialization must set `OAuth2Config.StateStore`, for example to `auth.NewSQLOAuthStateStore(db)` (which returns a store and an error). Use keyed fields in `OAuth2Config` literals when upgrading. Omit `StateStore` for automatic storage; explicitly passing a typed nil pointer fails initialization. For an existing replay table, initialization checks that the insert can use a unique `nonce_hash` key and rejects extra required columns without defaults. Retrying initialization after replacing the user store derives the automatic replay table from the replacement database. Share that database and `StateSecret` across replicas. The `OAuthStateStore` interface atomically consumes a nonce through `Consume(ctx, nonce, expiry)` and checks link-flow hops through `Used(ctx, nonce)`; errors refuse the callback. Consumed nonce digests remain until their signed expiry even when the bounded local cache evicts them, so replicas and restarts cannot revive consumed state. Replay operations have a 10-second deadline. The SQL store checks expiry against the database clock on insertion and cleanup. The state must also be live on the application clock when the store responds. `SQLOAuthStateStore.CheckDeployShape` checks the replay database independently of the app database: SQLite requires one replica, a file requires non-ephemeral disk, and in-memory SQLite warns on scale to zero. `DevMode` or `AllowInMemoryStores` permits a single-node memory fallback, which refuses callbacks at capacity until the next sweep reclaims expired entries (up to one minute after expiry); it is refused on multi-replica deployments and loses replay records on restart.
  When upgrading from memory-only replay protection, rotate `StateSecret` on every replica together to invalidate previously consumed states whose replay records were never persisted. Sign-ins already in progress restart once.
- **Callback resolution:**
  1. Existing `(provider, provider_id)` link → sign in (and refresh profile).
  2. No link, verified email matches existing account → `409` if the account has a password or an unverified address (prevents takeover; user must log in and link via `GET /auth/oauth/{provider}/link`); auto-links only onto a passwordless account whose email is already verified.
  3. Otherwise (including any unverified email) → create a new passwordless account and link it. Empty provider emails answer `400`.
- **Authenticated link & unlink:** `GET /auth/oauth/{provider}/link`, `GET /auth/accounts`, and `DELETE /auth/unlink/{provider}` require an interactive browser session (refusing API tokens and embed grants with `401`) that has passed 2FA when enrolled (link uses a same-site hop if the callback arrives cross-site without the `SameSite=Strict` cookie). `DELETE /auth/unlink/{provider}` refuses (`409`) to remove the user's last login method, deletes any stored provider tokens, and sends `Cache-Control: no-store`.

### OAuth token store & refresh

Opt in to storing and refreshing provider access/refresh tokens (sealed with AES-GCM; `EncryptionKey` required):

```go
tokStore, _ := auth.NewSQLOAuthTokenStore(db, auth.SQLOAuthTokenStoreConfig{
    EncryptionKey: []byte(os.Getenv("OAUTH_TOKEN_KEY")),
})
oauth := auth.NewOAuth2Plugin(auth.OAuth2Config{
    Providers:   map[string]auth.OAuth2Provider{"google": google},
    StateSecret: os.Getenv("OAUTH_STATE_SECRET"),
    TokenStore:  tokStore,
})

// Always pass the authenticated session userID, never request input:
accessToken, err := oauth.ValidOAuthToken(ctx, "google", userID)
```

`ValidOAuthToken` refreshes transparently within ~60s of expiry (`GoogleProvider` and `GitHubProvider` implement `OAuthTokenRefresher`), serializing refreshes both in-process and across replicas via a row lease (`OAuthTokenLeaser`) so rotating refresh tokens are never double-spent. Prefer `oauth.ValidOAuthToken` / `oauth.RefreshOAuthToken` (keyed by registry name) over the package-level helpers when registering custom OIDC names.

### OIDC (Keycloak, Okta, Entra ID, Authentik, etc.)

<!-- gofastr:compile
stmt: _ = err
import "github.com/DonaldMurillo/gofastr/battery/auth"
import "os"
stmt: _ = oauth
-->
```go
provider, err := auth.NewOIDCProvider(auth.OIDCConfig{
    Issuer:       "https://keycloak.example/realms/myrealm",
    ClientID:     "my-client",
    ClientSecret: os.Getenv("OIDC_CLIENT_SECRET"),
    RedirectURL:  "https://app.example.com/auth/oauth/keycloak/callback",
    ProviderName: "keycloak",
})

oauth := auth.NewOAuth2Plugin(auth.OAuth2Config{
    Providers:   map[string]auth.OAuth2Provider{"keycloak": provider},
    StateSecret: os.Getenv("OAUTH_STATE_SECRET"),
})
```

Discovery is cached lazily, enforces exact `issuer` matching and HTTPS endpoints (loopback `http://` only for local dev), disables redirects on all IdP fetches, pins `alg` to `RS256`/`ES256` (RSA 2048–8192 bits), validates `iss`/`aud`/`azp`/`exp`/`nbf`/`iat`/`sub`, and maps claims via `OIDCClaimsMapping` (remapped email claims only count as verified if they match the verified `email` claim). Set `TokenAuthMethod` (`OIDCAuthClientSecretPost` or `OIDCAuthClientSecretBasic`) only if discovery misreports it.

**Multi-tenant Microsoft Entra ID:** Set `Tenants` (explicit tenant IDs or `"*"`) when using `/organizations/v2.0` or `/common/v2.0`. Accounts are keyed by `<tid>/<sub>`, never auto-link by email, and only mark email verified when the signed `id_token` carries both `xms_edov: true` and `email_verified: true`:

<!-- gofastr:compile
stmt: _ = err
stmt: _ = microsoft
import "github.com/DonaldMurillo/gofastr/battery/auth"
import "os"
-->
```go
microsoft, err := auth.NewOIDCProvider(auth.OIDCConfig{
    Issuer:       "https://login.microsoftonline.com/organizations/v2.0",
    ClientID:     os.Getenv("MS_CLIENT_ID"),
    ClientSecret: os.Getenv("MS_CLIENT_SECRET"),
    RedirectURL:  "https://app.example.com/auth/oauth/microsoft/callback",
    ProviderName: "microsoft",
    Tenants:      []string{"72f988bf-86f1-41af-91ab-2d7cd011db47"}, // or "*"
})
```

### Sign in with Apple

<!-- gofastr:compile
stmt: _ = err
import "github.com/DonaldMurillo/gofastr/battery/auth"
import "os"
stmt: _ = oauth
-->
```go
provider, err := auth.NewAppleProvider(auth.AppleConfig{
    ClientID:    "com.example.web", // Services ID
    TeamID:      "ABCDE12345",
    KeyID:       "FGHIJ67890",
    PrivateKey:  []byte(os.Getenv("APPLE_PRIVATE_KEY")), // P-256 PKCS #8 .p8
    RedirectURL: "https://app.example.com/auth/oauth/apple/callback",
})

oauth := auth.NewOAuth2Plugin(auth.OAuth2Config{
    Providers:   map[string]auth.OAuth2Provider{"apple": provider},
    StateSecret: os.Getenv("OAUTH_STATE_SECRET"),
})
```

`AppleProvider` signs a fresh 5-minute ES256 client-secret JWT on each exchange and handles Apple's cross-site `form_post` callback via a same-origin hop to the `GET` callback (automatically exempted by `WithBFFPosture` and `WithCSRFAuthRoutes(mgr)`).

## Rate limiting & security audit trail

Endpoints that take a credential, send mail or finish a sign-in ship with built-in per-IP rate-limit floors. `/auth/me`, `/auth/logout`, `/auth/tokens`, `/auth/accounts`, `/auth/unlink`, the OAuth start and link routes, the magic-link confirm page, and 2FA enroll, disable and backup-codes have none, so add your own [rate limit](rate-limit.md) if you need one there. Login is also limited per account, and the magic-link and password-reset endpoints share a per-address mail cooldown (`MailAddressRateLimit`). `X-Forwarded-For` is ignored unless `TrustForwardedFor: true` (and `TrustedProxies` for multi-hop proxies) is set.

Limits are in-memory per replica by default. Share them across replicas with a SQL store (fails closed on store errors):

```go
shared := auth.NewSQLRateLimitStore(db, "auth_rate_limits")
auth.AuthConfig{
    LoginRateLimit:           &auth.RateLimiterConfig{Store: shared},
    LoginRateLimitPerAccount: &auth.RateLimiterConfig{Store: shared},
}
```

Note: keep `MailAddressRateLimit` in memory unless a fleet-wide cap matters more than preventing concurrent bursts from temporarily locking out a target address.

Each limiter-bearing route refuses a request it refuses anyway (a cross-site post, a media type it does not decode, a missing session) before its limiter counts it, so a page on another site cannot spend a visitor's budget. Two more routes carry a default per-IP floor: the OAuth callback (`OAuth2Config.CallbackRateLimit`, 30 a minute with a 5-minute block) and `GET /auth/verify-email` (`EmailVerificationConfig.VerifyRateLimit`, same floor). A verification link is bound to the address it was mailed to: once the account's address changes, the link is refused, and so is a link mailed before this binding existed (ask for a new one). Linking or unlinking an OAuth identity needs a session that passed the account's second factor, like every other credential change.

Wire security audit logging (`login.succeeded`, `2fa.enrolled`, `password.reset_requested`, `oauth.linked`, `token.created`, `roles.updated`, etc.—never logging raw credentials) in one line:

```go
sink, _ := auth.NewSQLAuditSink(db, "")
mgr := auth.New(auth.AuthConfig{AuditSink: sink})
```

See [audit-log.md](audit-log.md#auth-security-events) for the full event taxonomy.

## Common mistakes

- **Replacing the token store on only one plugin.** `MagicLinkPlugin`, `EmailVerificationPlugin`, and `PasswordResetPlugin` each default to an independent in-memory store (which fails `Init` in production). Wire a shared durable store (e.g., `NewSQLMagicLinkTokenStore`) on every link/code plugin you use.
- **Forgetting `DevMode: true` over non-localhost plain HTTP.** Production defaults to `__Host-session` (`Secure=true`), which browsers reject over non-localhost plain HTTP—login returns 200, then `/auth/me` returns 401. (`gofastr dev` sets `dev.Enabled()` automatically; Chrome and Firefox treat `localhost` as a secure context, while Safari or plain-HTTP LAN hosts need `DevMode: true` or HTTPS.)
- **Leaving `EmailSender` nil in production.** `MagicLinkPlugin`, `EmailCodePlugin`, and `EmailVerificationPlugin` return 503 unless their own plugin `DevMode` is set; `PasswordResetPlugin` still returns 200 to prevent enumeration, silently dropping reset emails. Note that `MagicLinkConfig.DevMode`, `EmailCodeConfig.DevMode`, `EmailVerificationConfig.DevMode`, and `PasswordResetConfig.DevMode` are checked per plugin (independent of `AuthConfig.DevMode`)—never set `DevMode: true` in production to work around a missing sender.
- **Trusting `X-Forwarded-For` without a controlled proxy.** Clients can spoof headers and bypass every per-IP rate limit.
- **Treating `/auth/login` 200 as fully authenticated.** Users with 2FA enabled hold a `PendingTwoFactor` session until `/auth/2fa/challenge` succeeds.
- **Losing or leaking the 2FA encryption key.** `NewEntityTwoFAStore` seals TOTP secrets with AES-GCM under `EncryptionKey`. Unsealed legacy plaintext rows only verify if encoded as **unpadded uppercase base32**; Lowercase-base32 seeds and other legacy encodings fail closed. Migrate offline by decoding with the original encoding, re-encoding as unpadded uppercase base32, and rewriting through the store (if the original encoding is unknown, require re-enrollment). Rotate keys with `PreviousEncryptionKeys` and store keys outside the database.
