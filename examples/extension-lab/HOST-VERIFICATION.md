# Extension Lab release and verification checklist

Tracking: #1029. OAuth and production authentication remain coordinated with #832.

## Package and connect

1. Run the repository's pinned Go toolchain and the normal CI, analyzer, primitive and browser checks. Build and run the lab as described in README.md.
2. For a real integration, implement an authenticated HTTPS MCP endpoint using the application's existing role=agent host, caller gates and origin/host restrictions. Do not publish the loopback demo, real data or unauthenticated tools.
3. Register MCP App resources, tools and capability metadata through the opt-in helpers. Keep identifiers stable. For a normal MCP host, preserve ordinary tool listing and widget behavior; do not require OpenAI extensions.
4. Use the current OpenAI app/plugin development and packaging flow for the target host, providing only the endpoint and the scopes required by the application. A hosted endpoint, a development connection and an installed plugin are distinct verification paths. This example deliberately ships no production endpoint, OAuth credentials, installation manifest or marketplace submission.
5. Test with synthetic data and an account authorized to access the integration. Record host version, connection path, feature, expected and observed behavior, screenshot/log (redacted), date and result.

Reference: https://github.com/openai/mcp-extensions/blob/main/docs/spec.md (platform support and capability contracts).

## Documented platform support versus observed results

The following is a test-planning matrix based on upstream documentation, not a certification of GoFastr. Web means Work browser, not classic ChatGPT. All actual-host cells remain unverified until evidence is captured.

| Feature | Desktop | Work web | iOS | Android |
|---|---|---|---|---|
| Global and thread entrypoints | Documented | Documented | Documented | Documented |
| Deep links | Documented | Documented | Documented | Not documented as supported |
| Display modes / structured settings | Documented | Documented | Documented | Documented |
| Model context / extended messages | Documented | Documented with limitations | Documented with limitations | Documented |
| Composer mentions | Documented | Documented | Unsupported | Unsupported |
| File entrypoints / resources / opening | Documented | Unsupported | Unsupported | Unsupported |
| WebMCP | Documented | Unsupported | Unsupported | Unsupported |
| Extended forms | Documented | Documented with limitations | Unsupported | Unsupported |

Codex conversation/cloud support: **unverified**; test separately rather than inferring from desktop ChatGPT.
Browser shim tests and CI are not actual-host observations. The file adapter does not yet expose a separate raw-file opening helper. The form adapter supports modern tools/call only; old server-initiated requests and URL forms are not implemented. The example is not a production CRUD app.

## Required smoke tests

- Open normal MCP widget, global entrypoint and thread entrypoint separately. Check keyboard, theme, dimensions, accessibility and action status announcements.
- Exercise draft creation without submission; absent capabilities must refuse. Explicit model-context replacement/removal and deep-link allowlisting must match the current host protocol.
- Test settings read/update as two authorized users and a denied user, invalid values, missing gates and durable storage integration. Check mention query bounds, app-only visibility and resource authorization.
- In desktop, open a synthetic file, read and write only the opaque URI, exercise version conflicts, denied writes, unsubscribe and dispose WebMCP registration. Never map a host URI to the server filesystem.
- Exercise standard and extended forms, both capabilities required for extended form, cancellation/decline, expired or tampered state, changed caller/arguments, and normal HTML fallback for unsupported hosts.
- Repeat all supported behaviors using real installation rather than development connection before claiming packaged support.

## Release gates and upgrade notes

- Keep all feature PRs in native stack #1034, bases in order, all ordinary CI and reviewer threads checked. Do not merge automatically.
- APIs are opt-in. Existing MCP servers do not need extension capabilities, resource metadata, widget adapters or form handlers.
- Do not share form-state secrets across trust domains; rotate them deliberately (outstanding requests then expire). Validate all values independently of the host; signed continuation tokens are not single-use.
- Production authentication and authorization are application responsibilities; #832 is a dependency for OAuth-backed public integration, not solved by this example.
- Record remaining unsupported features and actual host outcomes before closing #1029.
