# AI providers (experimental)

Import `battery/ai` in a trusted process. There is no app registration,
default provider, automatic retry or billing fallback. Construct a registry
per principal and keep it private. This example runs offline.

```go
package main

import (
    "context"
    "fmt"
    "github.com/DonaldMurillo/gofastr/battery/ai"
)

func main() {
    providers := ai.Registry{"demo": ai.Fake{
        Model: ai.Model{ID: "fixture"}, Chunks: []string{"One ", "ticket."},
    }}
    text, err := providers.Run(context.Background(), "demo",
        ai.Request{Model: "fixture", Input: "Count tickets"}, nil)
    fmt.Println(text, err)
}
```

| Argument | Contract |
| --- | --- |
| Registry key | Explicit provider choice. Use Models(ctx, key) to populate the selector. |
| Request.Model | Exact discovered ID. |
| Input | Nonempty UTF-8 user text up to 1 MiB. Include necessary context on each call. |
| Instructions | Optional trusted guidance up to 64 KiB. |
| Schema | Optional Name and JSON Definition for strict structured output. Requires Model.JSONSchema. |
| Yield | Optional synchronous callback for provisional text deltas. Return an error to abort. |
| Fake | One Model, ordered Chunks and an optional terminal Failure. |

Run checks the request with `Request.Validate` before any provider call.
The OpenAI and ChatGPT adapters run the same check when you call their
`Stream` directly, so an invalid request never reaches the network. Only
Run checks that the account lists the model.

Use `battery/ai/openai.New(key, allowed...)` for a separately funded API
account. Supply a private key and a nonempty allowlist of Responses models
with known capabilities. Discovery intersects this list with the account
catalog. Requests go to api.openai.com, stream with storage disabled and
never follow redirects. A canceled context, usage limit, permission failure
or interrupted stream yields no final text. Show an explicit API billing
choice before sending data. Never put the key in a renderer or app database.

## Common mistakes

Schema enforcement does not authorize a write.
Use `ai.Decode[T](text, validate)` on successful output with a concrete
struct and a required validator for field lengths, required values and
business rules. Review the draft, recheck ownership and authorize the write
separately. Treat every delta as untrusted text. Keep model output out of HTML,
commands, destination URLs and access decisions.

## Experimental local ChatGPT plan adapter

For an eligible local open-source application only, review the current
[terms](https://openai.com/policies/sign-in-with-chatgpt-terms/) and
[preview limitations](https://developers.openai.com/siwc/token-sharing-open-source/preview-limitations)
before enabling access. The implementation follows the October 2026
[local DevKit protocol](https://github.com/openai/sign-in-with-chatgpt-devkit/tree/0a36fefeb913055c8c7a1a29b63d82b96b2e841a).
The ticket desk example ran its smoke test with a real plan on macOS arm64;
its README lists the steps still unchecked.
Windows and Linux remain untested with a real account, and eligibility is
OpenAI's decision for each app. No paid gate, pooling,
hosted inference, unattended use or browser-only deployment is supported.

1. In the trusted desktop process open `aivault.Open(appID, owner, workspace)`
   from `battery/desktop/aivault`. Supply stable IDs from authorized app
   state. Keep a single instance for that profile and close it on shutdown.
   The workspace names an app-local slot. The browser consent flow selects
   the ChatGPT account. The adapter pins its subject, including across unlink.
2. Call `chatgpt.New(appName, vault)` from `battery/ai/chatgpt`. A custom
   Host must open the system browser, exclusively own a protected slot,
   implement atomic Write, provide a stable installation HostID and return nil from Read only for a missing record.
   Never expose these methods to the renderer.
3. Call Connect(ctx) from a foreground action. Allow up to three minutes
   for browser consent. Status(ctx) reports the last known Connected state
   and email. Use the session as an ai.Provider. It supports streamed text
   with local context. Native JSON schema requests are rejected. Keep
   progress callbacks short and never reenter a session from a callback.
4. Cancel generation before Disconnect(ctx). Local deletion precedes
   best-effort remote revocation. Check Status on error. When remote
   revocation is uncertain, review linked apps in ChatGPT. If rotation
   fails, reconnect interactively. The previous grant is retired before
   refresh to prevent replay after a crash.

macOS uses Keychain via /usr/bin/security and Linux uses an unlocked
Secret Service via /usr/bin/secret-tool. Both protect an AES-GCM key.
On Linux, install secret-tool with the libsecret-tools package (libsecret
on Fedora and Arch). When it is missing, or no keyring answers, New and
Read fail with an error that says which.
Windows uses user DPAPI. No plaintext fallback exists. These protections
do not cover arbitrary code running as the same OS user. Never sync the
sealed profile or include it in backups, diagnostics or exports.
