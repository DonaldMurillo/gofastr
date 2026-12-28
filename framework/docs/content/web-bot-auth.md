# Web Bot Auth (experimental)

Web Bot Auth lets automated HTTP clients prove their identity with cryptographic signatures (RFC 9421) instead of spoofable `User-Agent` strings or brittle IP allowlists.

GoFastr supports both halves independently via `framework.WithWebBotAuth`:
- **Publishing (stable):** serves your public Ed25519 JWK Set at `/.well-known/http-message-signatures-directory` so other origins can verify requests your bots send.
- **Verification (experimental):** tracks IETF draft `draft-meunier-webbotauth-httpsig-protocol-02` to verify inbound Ed25519 signatures and expose the verified agent identity to handlers. (Generated SDKs, CLIs, and `battery/webhook` do not sign outbound requests while the draft evolves.)

## Publishing your keys

```go
app := framework.NewApp(
	framework.WithWebBotAuth(framework.WebBotAuthConfig{
		Keys: []map[string]any{
			{
				"kty": "OKP", "crv": "Ed25519", "use": "sig",
				"kid": "<base64url JWK thumbprint>",
				"x":   "<base64url public key>",
			},
		},
	}),
)
```

Use the RFC 7638 / RFC 8037 JWK thumbprint as `kid`. Rotate keys by publishing the new key beside the old one, then removing the old key after clients refresh.

## Verifying inbound requests

```go
app := framework.NewApp(
	framework.WithWebBotAuth(framework.WebBotAuthConfig{
		Verify: &framework.WebBotAuthVerifyConfig{
			Require: false, // observe mode (default); true returns 403 on unverified
		},
	}),
)

app.Router().Get("/api/agent-feed", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	if agent := framework.VerifiedAgent(r.Context()); agent != nil {
		// agent.URL: resolved key directory URL
		// agent.KeyID: verified JWK thumbprint
	}
}))
```

Signature rules:
- Ed25519 (`alg="ed25519"`), `tag="web-bot-auth"`, valid `created`/`expires` window with `expires > created` bounded by `MaxValidity` (default 5 minutes), `keyid` matching the JWK thumbprint, covering `@authority` or `@target-uri` on a request with a non-empty `Host` plus `Signature-Agent`. Duplicate RFC 9651 dictionary keys and parameters follow last-wins. A field covered with `;sf` whose text is valid both as a List and as a Dictionary, such as `a, b`, is read as a List; `Priority` and `CDN-Cache-Control` are always read as Dictionaries. A covered `@query-param` gives the parameter's name percent-encoded, as RFC 9421 section 2.2.8 asks: `name="a%20b"` for `?a%20b=x`. A covered `@target-uri` or `@scheme` uses the scheme the caller used: behind a proxy that ends TLS, list the proxy in `AppConfig.TrustedProxies` and have it send `X-Forwarded-Proto`, or `https` signatures over them are refused.
- **Observe mode (`Require: false`, default):** never blocks traffic; populates `VerifiedAgent(ctx)` when valid and logs invalid signatures.
- **Require mode (`Require: true`):** `framework.WithWebBotAuth` installs verification middleware on the **root router** (app-wide, not per-route). Enabling `Require: true` on a mixed browser/agent app blocks unsigned browser traffic with `403` and an `Accept-Signature` header — use `Require: true` only on dedicated agent-only apps (or check `framework.VerifiedAgent(ctx)` on specific routes in observe mode). The key directory (`/.well-known/http-message-signatures-directory`) stays exempt, and retryable key-fetch verification failures return `503` rather than `403`.

## Per-agent rate limits

Pair `framework.AgentRateLimitKey` with `framework/ratelimit` behind an outer IP-keyed ceiling so verified agents on shared egress IPs get fair budgets without letting one sender mint unlimited identities:

```go
app.Router().Use(perIP.MiddlewareByKey(nil))
app.Router().Use(agentBudget.MiddlewareByKey(framework.AgentRateLimitKey()))
```

An unverified caller is keyed by `ratelimit.ClientIP`: the TCP peer, or the `X-Forwarded-For` client when the peer is listed in `AppConfig.TrustedProxies`. A peer outside that list cannot pick its own key with a made-up header. The outer `perIP` limiter does not read `AppConfig.TrustedProxies`: `MiddlewareByKey(nil)` keys on its own `Config.TrustForwardedFor` and `Config.TrustedProxies`, so behind a proxy set those too, or every client shares the proxy's bucket and can get `429` before the agent key is checked.

Key directory fetches are checked by `core/netguard`: HTTPS-only, non-empty hostname (port-only hosts like `https://:443` are refused), no redirects, `netguard.CheckHostLiteral` before DNS lookups (refusing trailing-dot and Unicode IDNA internal names, ambiguous leading-zero IPv4 hosts, internal IPv6 zone IDs, and legacy internal IPv4 spellings, while skipping DNS only for canonical public IP literals so non-canonical public spellings still resolve through DNS), dial-time IP checks against SSRF, 256 KiB cap, 5s timeout, 32-key cap, bounded positive/negative LRU caches, and global plus per-registrable-domain fetch caps (with trailing dots stripped and IP literals canonicalized). When a directory's cache time has run out and the refetch fails, the keys already held keep verifying. When the refetch could not start because every fetch slot was taken, that signature is not verified: with no other verified signature on the request, Require mode answers `503` with `Retry-After: 1` (`403` when another signature is invalid).

## Common mistakes

- **Treating `VerifiedAgent(ctx) == nil` as malicious:** normal browsers and unsigned clients are unverified; apply your own policy.
- **Enabling `Require: true` on human-facing routes:** every browser request will receive `403`.
- **Equating a verified signature with authorization:** Web Bot Auth proves *who signed the request*, not what they are permitted to do.
- **Setting an arbitrary string as `kid`:** conformant verifiers match `keyid` against the computed JWK thumbprint.
