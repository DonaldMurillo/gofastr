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

For each platform, record app version, connection method and evidence: ChatGPT desktop, Work web, iOS, Android, and Codex conversation/cloud where applicable. All results initially **unverified**.

- Open lab_open as a normal MCP App. Confirm light/dark theme, form labels, 16px inputs, keyboard focus.
- Verify global sidebar discovery and thread entrypoint discovery separately; open each without model invocation.
- Save a synthetic note, edit it, clear it. Confirm each action calls lab_validate_note and updates the displayed result.
- Confirm long/invalid notes fail without replacing the last accepted result.
- Disconnect the host and confirm errors are visible.
- Record whether the plugin is discoverable using local development, hosted MCP, or packaged installation; do not infer equivalence.

The upstream entrypoint specification is https://github.com/openai/mcp-extensions/blob/main/docs/spec.md#mcp-app-entrypoints.

## Draft gates

Before ready-for-review: run the repository's primitives lookup, UI survey/host-style review, gofmt, affected test/analyzer gates, and real host smoke test. This draft was prepared through GitHub's API; the required Go toolchain and full checkout were unavailable. No claims of passing checks or real-client support.

For packaging, upgrade guidance and the actual-host release checklist, see [HOST-VERIFICATION.md](HOST-VERIFICATION.md).
