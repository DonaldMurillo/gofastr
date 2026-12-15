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

Use `battery/ai/openai.New(key, allowed...)` for a separately funded API
account. Supply a private key and a nonempty allowlist of Responses models
with known capabilities. Discovery intersects this list with the account
catalog. Requests go to api.openai.com, stream with storage disabled and
never follow redirects. A canceled context, usage limit, permission failure
or interrupted stream yields no final text. Show an explicit API billing
choice before sending data. Never put the key in a renderer or app database.

**Common mistake** — treating schema enforcement as permission to write.
Use `ai.Decode[T](text, validate)` on successful output with a concrete
struct and a required validator for field lengths, required values and
business rules. Review the draft, recheck ownership and authorize the write
separately. Treat every delta as untrusted text. Keep model output out of HTML,
commands, destination URLs and access decisions.
