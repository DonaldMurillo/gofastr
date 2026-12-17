# battery/ai

Use this experimental battery for foreground, provider-selected inference
in a trusted Go process. Consult `gofastr docs ai` and
`examples/ai-desktop` before wiring credentials or ticket operations.

**Use this when** the prompt mentions: AI, LLM, inference, OpenAI,
ChatGPT plan, "draft with a model", structured output, streaming
model text.

- Build an `ai.Registry` for one authorized app principal. List models
  with `Models`, then call `Run` with a context, an explicit provider,
  an `ai.Request` and an optional progress callback. Never switch billing
  sources on failure. Use `ai.Fake` for offline tests.
- Keep consent, identity checks and protected storage local. Check current
  eligibility before enabling ChatGPT plan use. Linking a plan never
  signs the user into your app or grants access to records.
- Allow only named, permission-checked Desktop actions. Resolve records in
  Go. Send text deltas to the initiating window. Use `ai.Decode` with a
  concrete result and validator on completed output. Require review and
  a separate permission before writing.
