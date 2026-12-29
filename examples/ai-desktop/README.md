# Ticket desk

From the repository root run `go run ./examples/ai-desktop` on a graphical
desktop with WKWebView, WebView2 or WebKitGTK. Choose **Simulator** and **Connect**,
allow the ticket permission, select demo, and summarize. Cancel while words
are arriving, run again, then disconnect. A saved denial persists. For a
fresh disposable profile on macOS run
`GOFASTR_DESKTOP_DATA_DIR="$(mktemp -d)" go run ./examples/ai-desktop`.

With no flags the app simulates a connection and output locally.
The experimental `-chatgpt` flag offers a separate plan choice.
Check eligibility before enabling it. The `-api-model MODEL` flag adds a
separately billed API choice when TICKET_DESK_API_KEY is set. Disconnect
before changing providers. Neither choice is a fallback. The application
identity comes from Desktop. Native use permissions and the local owner check
protect inference. Owner-only cancel and disconnect remain available after a denied Desktop permission. The WebView supplies selected ticket IDs and a model choice, never
instructions or a destination. Progress goes to the main window, and only
the completed bridge call supplies the final answer.

## Evidence for #1104

The [official local DevKit](https://github.com/openai/sign-in-with-chatgpt-devkit/tree/0a36fefeb913055c8c7a1a29b63d82b96b2e841a)
targets open-source apps running on the user's machine. Its noncommercial
code and assets are not bundled. Its local OAuth client uses issuer discovery
at auth.openai.com, dynamic_agent_client on first authorization, an issued
client ID on subsequent attempts, S256, state, nonce and a loopback callback.
The host ID parameter is optional in that revision. Sign-in alone conveys
no permission to infer. Check the granted chatgpt.tokens.use.direct scope.
The plan catalog at GET /v1/models uses listed model slugs, unlike the
standard API catalog. The example sends client history to the public
/v1/responses with streaming enabled and storage disabled. Treat partial
output as provisional even if valid JSON. Do not redirect requests or
retry against a different billing source.

GoFastr's OAuth plugin owns app login, with internal verification and PKCE
helpers. Its session/token store is inappropriate for a local subscription.
Desktop preferences and localapp files have no OS credential protection.
Plan connections need a separate protected vault, including rotated tokens,
and a single writer across processes. Evaluate Keychain on macOS, user DPAPI
on Windows and Secret Service on Linux. Refuse an unavailable or locked
vault. The CLI browser opener can print URLs and is unsuitable for OAuth.
core/stream serves downstream clients. A provider SSE reader is a different
direction and results belong on the existing desktop bridge.

Before any live trial confirm current [eligibility](https://developers.openai.com/siwc/quickstart),
[terms](https://openai.com/policies/sign-in-with-chatgpt-terms/) and
[preview restrictions](https://developers.openai.com/siwc/token-sharing-open-source/preview-limitations).
These pages were inaccessible in the build environment. No deployment
approval is implied for hosted, paid or shared products. Keep credentials
and inference in each user's local process. No background use or pooling.


## Review a draft

Check one or both tickets and select **Draft follow-up**. The provider
receives the selected ticket content and a fixed instruction. A completed
JSON object must contain only a title and body. The Go process validates
them and holds one provisional draft. Select **Create reviewed ticket** and
approve the separate create permission. Reopen the app to see the new row.
The list shows the latest 20 tickets. The simulator emits the same fixture
each time. A duplicate title/body pair is rejected. Start with a fresh
profile to repeat the sample write.

## Optional project service

The same binary can run a separate data-only process bound to
127.0.0.1:17861. It uses its own database and a random application bearer
for a single shared project. Run the following in one terminal from the
repository root with no subscription or API credentials configured.

```sh
mkdir -p dist
go build -o dist/ticketdesk ./examples/ai-desktop
export TICKET_DESK_SESSION="$(openssl rand -hex 32)"
dist/ticketdesk -serve &
service_pid=$!
for attempt in {1..50}; do
  kill -0 "$service_pid" 2>/dev/null || break
  if curl -s -o /dev/null http://127.0.0.1:17861/field-guide/tickets; then
    dist/ticketdesk -shared
    break
  fi
  sleep 0.1
done
kill "$service_pid"
unset TICKET_DESK_SESSION
```

Only reads and confirmed writes cross that boundary. The service never
connects to a provider. A second Desktop data directory with the same
application session sees the same project. Start the trusted service first
on a private development machine. This loopback demonstration assumes a
trusted local listener. For a real shared deployment replace the project
client with the app's authenticated HTTPS API, with per-user authorization
and tenant isolation on every read and write. Keep AI local and recheck
eligibility. Never share a plan session across app users.

## macOS subscription smoke test

1. Use a personal Mac, the repository's Go version and a normal logged-in
   graphical session with Keychain available. Check the current terms,
   [quickstart](https://developers.openai.com/siwc/quickstart),
   [registration](https://developers.openai.com/siwc/token-sharing-open-source/sign-in)
   and [inference limits](https://developers.openai.com/siwc/token-sharing-open-source/models-and-inference)
   first. Proceed only if the application, account, workspace and use
   qualify. These instructions do not establish eligibility.
2. From the repository root run the following in a local terminal.
   Keep this terminal open between trials.

```sh
unset TICKET_DESK_API_KEY TICKET_DESK_SESSION
export GOFASTR_DESKTOP_DATA_DIR="$(mktemp -d)"
mkdir -p dist
CGO_ENABLED=0 go build -o dist/ticketdesk ./examples/ai-desktop
dist/ticketdesk -chatgpt
```

3. Select **ChatGPT · Use subscription**, then **Connect**. Approve the
   Desktop request and Keychain prompt if shown. Only enter credentials
   at the official ChatGPT authorization page in the system browser.
   Select an eligible workspace and grant plan use. Never paste the
   callback URL into the app or a support ticket. Return to the window.
4. Check the identity and model list. Select a model and one ticket.
   Summarize, cancel mid-stream, repeat to completion, then try a draft.
   Malformed or incomplete output must not enable creation. Confirm a
   valid draft and approve the separate write. Check **Manage ChatGPT
   usage** in the system browser.
5. Quit and rerun `dist/ticketdesk -chatgpt` in the same terminal.
   Check the saved ticket, choose the plan and connect again. The protected
   slot should be reused without the browser. Select **Disconnect**. The
   status should read "Disconnected". "Disconnected locally" means remote
   revocation could not be confirmed, so review authorization in your
   ChatGPT account. Verify local tickets remain available.
6. Select **Connect** again. The system browser should open, because a new
   connection requires authorization. Deny consent there. The app should
   stop with a status asking you to reconnect and stay disconnected, with
   **Disconnect** unavailable because nothing is linked. No API provider
   should appear. Keep the test profile until any revocation question is
   resolved. The local Keychain item is under dev.gofastr.ai. Never attach
   profile files, tokens or browser history to reports.

## Compatibility and rollout

| Target | Evidence | Remaining manual checks |
| --- | --- | --- |
| Linux amd64 and arm64 | Both cross-built, amd64 Go tests, race checks and Chromium against desktoptest | WebKitGTK, unlocked Secret Service and secret-tool, live consent |
| macOS arm64 | With a real ChatGPT plan on macOS 27.2 on 2026-12-21: browser consent, model list, summary, cancel, draft, reviewed create, Keychain reuse after a restart, and disconnect with revocation confirmed | Denied consent (step 6) and **Manage ChatGPT usage**; recheck after a SIWC protocol or macOS change |
| macOS amd64 | Cross-build only | WKWebView, Keychain, system browser and real plan |
| Windows amd64 | Cross-build only | WebView2, user DPAPI and system browser |

Run `go test -race ./battery/ai/... ./battery/desktop/aivault ./examples/ai-desktop`.
Tests use generated RSA keys, in-memory HTTP transports, an actual loopback
callback and synthetic responses. CI never uses a real account. Existing
apps need no migration. To adopt, opt in per local principal and keep
the existing app login. Disconnect before changing app ID or replacing
the protected storage backend. Do not copy token files between versions.
A future Native host could implement the Host methods after OS testing.
No Native dependency or browser-only support is implied.

## Verification

From the repository root, run `gofastr verify examples/ai-desktop` to run tests and contract checks. This example has no public website.
