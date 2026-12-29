# Extension Lab (compatibility probe)

Tracks #1029. Uses the existing `core/mcp` package directly; no new frontend framework or dependencies. The host owns styling and each note operation returns a structured MCP result. This deliberately uses synthetic client-held state, not a shared in-memory server store or persisted CRUD.

## Run locally

From the repository root with its required Go toolchain:

```sh
go test ./examples/extension-lab
go run ./examples/extension-lab
```

The endpoint is http://127.0.0.1:8089/mcp. Connect a compatible local MCP host and inspect tools/list and resources/read. The program binds only loopback, has no OAuth, and is not intended for public deployment. For real mobile/web testing, first arrange an authorized HTTPS endpoint with appropriate origin/host checks and use only synthetic data. Do not expose a production app or private data.

## Manual test matrix

For each platform, record app version, connection method and evidence: ChatGPT desktop, Work web, iOS, Android, and Codex conversation/cloud where applicable. Write results in the [host results table](#host-results); every row is **unverified** today.

- Open lab_open as a normal MCP App. Confirm light/dark theme, form labels, 16px inputs, keyboard focus.
- Verify global sidebar discovery and thread entrypoint discovery separately; open each without model invocation.
- Save a synthetic note, edit it, clear it. Confirm each action calls lab_validate_note and updates the displayed result.
- Confirm long/invalid notes fail without replacing the last accepted result.
- Disconnect the host and confirm errors are visible.
- Record whether the plugin is discoverable using local development, hosted MCP, or packaged installation; do not infer equivalence.

The upstream entrypoint specification is https://github.com/openai/mcp-extensions/blob/main/docs/spec.md#mcp-app-entrypoints.

## Checks

`go test ./examples/extension-lab` passes in CI. No chat host has been checked yet.

The next section has curl commands that check the lab without a host, the host checklist, the results table, and the release and upgrade notes.

## Extension Lab: host checks and release notes

Tracking: #1029. OAuth for `/mcp` is #832.

### What the lab registers

`go run ./examples/extension-lab` serves one MCP server at `http://127.0.0.1:8089/mcp`:

- `lab_open`: an MCP App tool with `openai/ui` global and thread entrypoints. Its widget is `ui://gofastr-extension-lab/notes.html`, with `inline` and `fullscreen` display modes.
- `lab_validate_note`: trims a note of at most 240 characters and returns `{"note": ...}`. It writes nothing on the server.
- The widget loads `openai.BridgeJS()`. Its "Open sample draft", "Attach synthetic context" and "Clear context" buttons call `draft` and `context`, and its diagnostics line shows `deepLink()`.

The lab does not register settings, mentions, file entrypoints, WebMCP or forms. Those checks need an app that does (see [Checks that need another app](#checks-that-need-another-app)).

### Check the lab without a host

Start the lab, then, from a second shell:

```sh
U=http://127.0.0.1:8089/mcp
H='Content-Type: application/json'
V='MCP-Protocol-Version: 2025-06-18'
curl -s $U -H "$H" -d '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"curl","version":"0"}}}'
curl -s $U -H "$H" -H "$V" -d '{"jsonrpc":"2.0","id":2,"method":"tools/list"}'
curl -s $U -H "$H" -H "$V" -d '{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"lab_validate_note","arguments":{"note":"  hello  "}}}'
curl -s $U -H "$H" -H "$V" -d '{"jsonrpc":"2.0","id":4,"method":"resources/read","params":{"uri":"ui://gofastr-extension-lab/notes.html"}}'
curl -s -o /dev/null -w '%{http_code}\n' $U -H "$H" -H 'Host: example.com' -d '{"jsonrpc":"2.0","id":5,"method":"tools/list"}'
```

Expected:

1. `initialize` returns `serverInfo.name` `gofastr-extension-lab` and no `capabilities.extensions`.
2. `tools/list` returns `lab_open`, with `_meta["openai/ui"].entrypoints` `global` and `thread`, and `lab_validate_note`.
3. The call returns `structuredContent` `{"note":"hello"}`. A note over 240 characters returns error -32602.
4. The resource has `mimeType` `text/html;profile=mcp-app` and `_meta["openai/ui"]` with `availableDisplayModes` `inline` and `fullscreen`.
5. A request with a non-loopback `Host` gets `403`.

`go test ./examples/extension-lab` checks the same registration and the widget scripts.

### Platform support: upstream docs, not observed

This table copies the "Platform Support" table of the [upstream spec](https://github.com/openai/mcp-extensions/blob/main/docs/spec.md). It is a test plan, not a result. Work web is the Work browser client, not classic ChatGPT. "Documented, with limits" marks a cell that has a footnote upstream; read the footnote there.

| Feature | Desktop | Work web | iOS | Android |
|---|---|---|---|---|
| Global and thread entrypoints | Documented | Documented | Documented | Documented |
| Deep links | Documented | Documented | Documented | Not documented as supported |
| Display modes / structured settings | Documented | Documented | Documented | Documented |
| Model context / extended messages | Documented | Documented, with limits | Documented, with limits | Documented |
| Composer mentions | Documented | Documented | Unsupported | Unsupported |
| File entrypoints / resources / opening | Documented | Unsupported | Unsupported | Unsupported |
| WebMCP | Documented | Unsupported | Unsupported | Unsupported |
| Extended forms | Documented | Documented, with limits | Unsupported | Unsupported |

### Host results

No host has been checked. CI and the browser shim tests are not host results. Fill in a row only with the host version, the connection path (local development, hosted endpoint or installed plugin), the date, and a redacted screenshot or log.

| Host | Connection | Result |
|---|---|---|
| ChatGPT desktop | none yet | unverified |
| Work web | none yet | unverified |
| iOS | none yet | unverified |
| Android | none yet | unverified |
| Codex conversation and cloud | none yet | unverified |

The lab listens on `127.0.0.1` only. Testing from mobile or web needs an HTTPS endpoint with authentication, which the lab does not have (#832).

### Checks on a host, with the lab

- Open `lab_open` as a plain MCP App, from the global entrypoint and from the thread entrypoint. Check keyboard focus, light and dark theme, sizing, and that the status line is announced.
- Save, edit and clear a note. Each action calls `lab_validate_note`. A note over 240 characters shows an error and keeps the last accepted note.
- "Open sample draft" is enabled only when the host advertises `openai/message` and `message.text`. Check that the text lands in the composer and is not sent.
- "Attach synthetic context" and "Clear context" are enabled only when the host advertises `openai/modelContext` and `updateModelContext.text`. "Clear context" sends empty content.
- The diagnostics line shows an app-relative deep link, or "No deep link." for anything else.
- Switch between inline and fullscreen.
- Repeat on an installed plugin, not only a development connection, before you claim packaged support.

### Checks that need another app

Run these against an app that calls the helpers, with synthetic data.

- Settings (`openai.RegisterSettings`): read and update as two users and as a user the gate refuses. An empty patch or a value outside the schema returns an `isError` result. Values survive a restart because the app stores them. Registration accepts 1 to 100 fields of type boolean, string, number or integer, and an enum only on a string.
- Mentions (`openai.RegisterMentions`): the search tool is visible to the app only (`ui.visibility: ["app"]`). A query over 512 characters returns -32602. More than 100 results, a relative URI, or a URI with scheme `javascript:`, `vbscript:`, `data:`, `blob:`, `file:`, `search-ms:` or `ms-*:` fails the call. Each link returned is one the caller may read.
- File entrypoint (`openai.ParseFileInput`, `openai.FileBridgeJS()`), Desktop only upstream: a `file:` URI, a local or Windows path, a one-character URI scheme, and a name with `/` or `\` or equal to `.` or `..` are refused. `save` needs `true` as its second argument and a writable version from the last read. On a conflict, read again. Unsubscribe on teardown. Never read the URI as a server path.
- WebMCP (`window.__gofastrOpenAIWebMCP`): only tools with `readOnly: true` register, and the returned function removes them.
- Forms (`mcp.ElicitForm`): a 2026-07-28 client that declares `elicitation.form` gets `resultType: input_required`. An extended form also needs `extensions["openai/elicitation"].form`. Try accept, decline and cancel. A tampered or expired state, or a state sent with other arguments or by another caller, returns -32602. A client without the capability gets -32021, and the app shows its own form. A tool run through `CallTool` from another tool's handler gets -32603.

### Release notes and upgrading

- The CHANGELOG `[Unreleased]` entries from #1031, #1032, #1036, #1037 and #1038 list the new API. This change adds docs only.
- Every helper is opt-in. A server that calls none of them advertises no extensions and sends no new metadata.
- The form secret is one key. There is no key rotation. Changing the secret makes every open form fail with -32602 ("invalid or expired form request state"), and the user must start it again. Use a separate secret per app or environment, and the same secret on every replica.
- Form state can be replayed until it expires. Make side effects idempotent, and check every answer on the server.
- The lab binds `127.0.0.1`, refuses non-loopback `Host` headers and has no OAuth. Do not deploy it. A public integration needs its own authentication; OAuth for `/mcp` is #832.
- The stack is #1030 to #1032 and #1036 to #1039, each based on the one before. Merge it in order.
- Fill in the host results table before closing #1029.

## Verification

From the repository root, run `gofastr verify examples/extension-lab` to run tests and contract checks. This example has no public website.
