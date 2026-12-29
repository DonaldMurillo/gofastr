# Get started

You'll create a GoFastr application, change its home screen, add a second page and give both pages a shared layout.

You'll need Go 1.27.5 or newer, Git and a browser for verification. Install Chrome, Chromium or Edge. If GoFastr can't find it, set `GOFASTR_BROWSER_PATH` to the browser executable.

Already have a Go service? The [adoption example](https://github.com/DonaldMurillo/gofastr/tree/main/examples/adoption) starts with an existing `http.ServeMux`, database and sign-in. Run `go test -v ./examples/adoption` from a GoFastr checkout to try a typed handler, a single owner-scoped read and an [embedded API](application-hosts.md#using-an-existing-http-server). You can skip scaffolding.

## Install GoFastr

```shell terminal
go install github.com/DonaldMurillo/gofastr/cmd/gofastr@latest
```

Run `gofastr --version` to check the installation. If your shell can't find the command, add Go's binary directory to your PATH.

## Create an application

```shell terminal
gofastr init myapp --no-entity
cd myapp
go mod tidy
gofastr dev
```

Open the address printed by the development server.

The `--no-entity` option (alias for `--template=minimal`) leaves out the sample entity, database, authentication screens and starter layout so you can add each piece yourself. Run plain `gofastr init myapp` when you want the full-stack starter with a shared layout, progressive hydration, SQLite, authentication and a sample entity already wired, `--template=ui` for the same UI starter without a database, or `--template=barebones` for standalone `core/` packages in a single `main.go`.

If you already ran `gofastr init myapp` for the full-stack starter, run this tutorial in a new directory (for example `gofastr init writing-room --no-entity`) so you don't overwrite the full-stack starter's `screens.go` and `layout.go`.

## Edit the home screen

Open `screens.go`. The `HomeScreen` type describes the page you're looking at.

Find `ui.PageHeaderConfig`, change its title and save the file. The development server rebuilds the application and refreshes your browser.

```go screens.go
Title: "Writing room",
```

You should see Writing room where the page used to say myapp.

## Add a second screen

Give writers a place to plan a session. Replace the contents of `screens.go` with these two screens. Each `Render` method returns the HTML for one page.

```go screens.go
package main

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

type HomeScreen struct{}

func (*HomeScreen) Render() render.HTML {
	return ui.Stack(ui.StackConfig{},
		ui.PageHeader(ui.PageHeaderConfig{Title: "Writing room"}),
		ui.Link(ui.LinkConfig{Href: "/session", Text: "Start writing"}),
	)
}

type SessionScreen struct{}

func (*SessionScreen) Render() render.HTML {
	return ui.Stack(ui.StackConfig{},
		ui.PageHeader(ui.PageHeaderConfig{Title: "Writing session"}),
	)
}
```

In `main.go`, add this line immediately after the existing `site.Register` call for the home screen:

```go main.go
site.Register("/session", &SessionScreen{}, nil)
```

Click Start writing. The link takes you to `/session`, where you should see Writing session. Open that address directly and GoFastr serves the same page.

## Share a layout

Add navigation once so you can get back home from either screen. Create `layout.go` beside `screens.go`:

```go layout.go
package main

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func writingLayout(_ context.Context, layout *app.LayoutTree) render.HTML {
	nav := html.Nav(html.NavConfig{Label: "Main"},
		ui.Cluster(ui.ClusterConfig{},
			ui.Link(ui.LinkConfig{Href: "/", Text: "Home"}),
			ui.Link(ui.LinkConfig{Href: "/session", Text: "Session"}),
		),
	)
	return ui.Container(ui.ContainerConfig{Width: ui.ContainerNarrow},
		ui.Stack(ui.StackConfig{Gap: ui.GapXL}, nav, layout.Primary()),
	)
}
```

In `main.go`, put this before the first `site.Register` call:

```go main.go
site.SetDefaultLayout(app.NewLayout("writing", app.LayoutSpec{}, writingLayout))
```

Follow the Home and Session links. The navigation stays in place. GoFastr replaces the content at `layout.Primary()` with the screen for the new address.

## Add a slider

In `screens.go`, add this as the next child of `ui.Stack` after the Writing session header in `SessionScreen.Render`:

```go screens.go
ui.Slider(ui.SliderConfig{
	Name: "minutes", Label: "Minutes per round",
	Min: 5, Max: 60, Step: 5, Value: 15, ShowValue: true,
}),
```

Open your browser's Network panel and reload the home page. Filter for `headless-controls`, then click Session. The browser loads that module when the slider appears. Drag the thumb and watch the number change.

That's progressive hydration: Go renders the slider and its initial value. The browser adds the behavior to that HTML.

## Count with a signal

A signal is a value the browser can update without asking the server. Add a counter after the slider in the same stack:

```go screens.go
ui.Section(ui.SectionConfig{Heading: "Rounds completed"},
	ui.Counter(ui.CounterConfig{SignalName: "rounds"}),
),
```

Clear the Network filter and press + twice. The counter displays 2. Both clicks changed the `rounds` signal without sending a request. A full reload resets it to 0.

## Update an island

Now let the server suggest what to write. An island is a region of the page that can receive new HTML without replacing the rest of the screen. Create `prompt.go`:

```go prompt.go
package main

import (
	"math/rand/v2"
	"net/http"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

const promptPath = "/islands/prompt"

var nextPrompt = render.HTMLHandler(func(_ *http.Request) render.HTML {
	prompts := []string{
		"A stranger returns a key you lost years ago.",
		"The last train arrives with no passengers.",
		"A postcard arrives from your future self.",
	}
	return render.Text(prompts[rand.IntN(len(prompts))])
})

func writingPrompt() render.HTML {
	return ui.Stack(ui.StackConfig{},
		interactive.BindHTML(
			html.Paragraph(html.TextConfig{}, render.Text("The power goes out at noon.")),
			"prompt",
		),
		ui.Button(ui.ButtonConfig{
			Label: "New prompt",
			ExtraAttrs: interactive.Get(promptPath).
				OnSuccess(interactive.SetSignal("prompt")).Attrs(),
		}),
	)
}
```

In `main.go`, register the handler immediately before the call to `fwApp.Mount`:

```go main.go
fwApp.Router().Get(promptPath, nextPrompt)
```

In `screens.go`, add one more child after the counter section in `SessionScreen.Render`:

```go screens.go
writingPrompt(),
```

Move the slider, change the count and click New prompt. Look for `GET /islands/prompt` in Network. The response replaces only the text bound to `prompt`. Your minutes and round count stay put.

## Save data (optional)

To keep a history of writing sessions, continue in your tutorial project directory. Follow the [SQLite driver guide](sqlite-driver.md) to open a database in `buildApp`. Pass `framework.WithDB(db)` to the existing `framework.NewApp` call.

Follow the [entity guide](entity-declarations.md) to declare a `writing_sessions` entity with minutes and rounds using `fwApp.Entity`. Use [migrations](migrations.md) to create its table. You'll need a save action, too: the slider and counter don't write to the database on their own.

## Verify and build

Stop the development server with Ctrl+C. From your project directory, check the project and build the application:

```shell terminal
export APP_BASE_URL=https://writing.example
gofastr verify
gofastr build
```

Replace `https://writing.example` with your public origin. Set the same `APP_BASE_URL` when running the deployed server. Verification runs tests and checks public pages in Chrome for accessibility, SEO and Core Web Vitals. Record any [deferred test or SEO decisions](contracts.md#deferring-work-until-production) in `gofastr.settings.yml`. The build produces a deployable binary once all required checks pass. Run `./bin/server` and open the address it prints to try both screens without the development server.

## Where next

- [Building with agents](building-with-agents.md): ask a coding agent to fix repeating prompts in your writing room.
- [Component starters](ui-new-components.md#component-starters): scaffold a typed table, form or picker into your package with `gofastr new component`.
- [Project structure](project-structure.md): decide when to move code out of the main package.
- [Deployment](deploy.md): run the binary on a server and check its health.
