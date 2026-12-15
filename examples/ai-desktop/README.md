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
protect inference. Owner-only cancel and disconnect remain available after denial. The WebView supplies a model choice, never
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

Linux tests use desktoptest with a real loopback server and Chromium
with the Desktop bootstrap. They do not exercise WebKitGTK, WKWebView,
WebView2, protected storage or an actual account. Run
`go test ./examples/ai-desktop` with Chrome installed.
