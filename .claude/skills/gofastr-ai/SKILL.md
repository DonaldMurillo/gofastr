---
name: gofastr-ai
description: Build or review foreground GoFastr Desktop inference operations, model selection and typed result validation.
---

Read framework/docs/content/ai.md and examples/ai-desktop/README.md.
Check the current official eligibility and preview contract before any
SIWC change. Keep real-account trials on a personal machine.

1. Bind a registry to the authenticated app user. Keep billing selection
   explicit. Define one operation with fixed instructions and bounded input.
2. Register only permission-gated operation methods. Resolve records with
   the current app principal. Never accept endpoint URLs, tokens, ownership
   or arbitrary instructions from the renderer.
3. Run locally with the caller context. Render deltas as untrusted text.
   Accept only completed output and validate typed results in Go. Review
   before any separately authorized write.
4. Exercise missing permissions, denied consent, stale credentials,
   cross-profile access, unsupported features, redirect refusal, cancellation
   and partial output. Run the race suite in the example README.
5. Report simulated coverage separately from native and live checks.
   Never merge automatically or put credentials in tests or CI.
