# Why GoFastr?

We built GoFastr because coding agents can now write more software than one person can afford to understand, verify, operate and maintain.

**[Get started → Build your first app](get-started.md)**

We wanted one developer to have the productivity of a low-code platform and the convenience of a managed backend, while still owning an ordinary Go application. Whether you write every line yourself or work with an agent, you should be able to come back months later and understand how to change it.

## Start small

We wanted the complexity and cost of an application to grow in proportion to the capabilities it uses. The browser is a good example.

Two people visiting the same URL can see different controls depending on their permissions and the data available to them. A bundler can’t know at build time which controls either person will see. By the time the server has rendered the HTML, we know exactly what’s on the page.

GoFastr’s shared JavaScript core looks for markers in that HTML, loads the corresponding behavior modules and attaches them to the existing elements. As new HTML arrives, the core discovers new behaviors and reuses the modules it’s already loaded.

We call this **render-driven progressive hydration**, with runtime tree shaking and no separate frontend build.

Through the [Layout API](layouts.md), GoFastr knows which parts of the interface two screens share. On a live server, delta navigation sends only the regions that change—for instance, keeping a navigation sidebar mounted as you move between articles. (A static export serves full HTML files instead.)

[Explore hydration and navigation →](browser-runtime.md)

## Building applications

One thing we liked about managed backends was how little work it took to go from describing a record to having a working API. We wanted that built into the framework.

With a database configured, a single [entity declaration](entity-declarations.md) in Go gives you a database schema, automatic additive migrations, a REST API and OpenAPI documentation. The [entity screen builders](entityui.md) use that same definition to build forms, record views and lists with filters and pagination.

You define relationships, validation and access control on the entity. For example, if you declare that each record belongs to an individual user, the generated HTTP endpoints enforce that restriction. Enable the corresponding MCP tools and they use the same handlers, with the same restriction.

## Owning the software you build

You shouldn’t need the conversation that produced an application to understand how to change it.

GoFastr writes ordinary Go files into your project. You and your [coding agents](building-with-agents.md) can inspect the running application’s routes, configuration and readiness (plus logs when `battery/log` is mounted) with `gofastr dev` and check changes against the [framework’s contracts](contracts.md) with `gofastr verify`.

If you need to change how a framework package works, [gofastr unmount](unmount.md) copies an eligible package into your project and rewrites the imports to use your copy. From then on, you’re responsible for maintaining it, including bringing over fixes from upstream.

## Running on small hardware

A personal application, an internal tool or a small business system might spend most of its life waiting for someone to use it. Its idle memory consumption matters, particularly when you want to run several applications on the same machine.

We wanted to be able to serve those apps from a spare computer, a Raspberry Pi or a small virtual machine. That’s a big part of why we chose Go. It gives us a small memory footprint, reasonable build times and a straightforward way to cross-compile on a laptop for the machine that will run the app.

With SQLite, the database, web interface, authentication and background jobs can all run in one process. You can [deploy a single executable](deploy.md) to a Linux server, including an [ARM machine on your local network](local-network.md).

On Apple Silicon (`darwin/arm64`, Go 1.27.5, `CGO_ENABLED=0 go build -ldflags="-s -w"`), the `--template=barebones` starter compiles to an 11 MiB binary and holds about 14 MiB of resident memory at idle after serving a request. The default `--template=fullstack` starter—which includes pure-Go SQLite, authentication, the UI host, and embedded docs—compiles to a 39 MiB binary and holds about 47 MiB at idle.

## The trade-offs

Writing interfaces in Go means you can’t drop in most components built for JavaScript frameworks. You can [register your own JavaScript behavior](runtime-contract.md#registered-behaviours) for a component—the same mechanism that loads the interactive slider, stepper and date picker modules on demand. For a larger client-side widget like a rich-text or diagram editor, you can [build a UI plugin](plugin-platform.md#building-a-custom-ui-plugin) (most run in opaque-origin sandboxed iframes, while a few like maps opt into trusted host-page mounting). The plugin platform is experimental.

If most of your application runs in the browser, a dedicated frontend framework may be a better fit.

GoFastr also has a substantial API surface. Making those capabilities optional doesn’t automatically make them easy to discover. That’s one of the reasons the framework includes searchable documentation, application introspection and automated contract checks.
