# Signals and islands

In the tutorial app, the browser counts your writing rounds. A Go handler supplies the next writing prompt.

**[Get started → Run your first application](get-started.md)**

## Counting rounds

Here’s the counter from `screens.go`:

<!-- gofastr:compile
import "github.com/DonaldMurillo/gofastr/framework/ui"
-->
```go
ui.Counter(ui.CounterConfig{
	SignalName: "rounds",
})
```

Go renders the buttons and the initial count. Press **+** twice and the count reads **2**. GoFastr’s JavaScript updates a local [signal](signal-store.md) called `rounds` without making a request.

## Getting a new prompt

Press **New prompt** and the browser sends `GET /islands/prompt`. The handler in `prompt.go` picks a line at random and returns it as HTML:

> The last train arrives with no passengers.

Only the prompt changes. Your counter still reads **2**.

See [the handler and button together](get-started.md#update-an-island), or follow [Hydration and navigation](browser-runtime.md) to see how GoFastr adds behavior to the HTML.
