# FAQ

## Is GoFastr ready for production?

Three GoFastr apps run in production: Barcode & QR Code Maker, gofastr.dev, and GoFastr FM. GoFastr's maintainer built all three. No outside team runs it in production yet. GoFastr is pre-1.0, so a minor release can change an API. Each breaking change gets a **BREAKING** entry in the [changelog](/changelog) and a `gofastr upgrade` note that finds the code to change. Pin a version and read [API stability](/docs/stability) before you start.

## Who maintains it?

One person. There is no company behind it and no support contract. Report bugs in [GitHub issues](https://github.com/DonaldMurillo/gofastr/issues), ask questions [with the question template](https://github.com/DonaldMurillo/gofastr/issues/new?template=question.md), and send security reports through the private channel on the [security page](/security).

## What does it cost?

Nothing. GoFastr is MIT licensed. See the [license](/license).

## Do I need Node.js or a frontend build?

No. You write pages in Go and the server renders the HTML. The runtime script that adds interactivity ships inside the binary. `go build` produces one file you can copy to a server.

## Which databases does it support?

SQLite and Postgres. There is no MySQL or MongoDB support.

## Is there a hosted version?

No. You run the binary on your own machine or server. See [Deploy](/docs/deploy).

## How do I upgrade between versions?

Run `gofastr upgrade` before you change the version in `go.mod`. It scans your app for the code each breaking change is known to affect, prints the file and line, and says what to write instead. Files it could not read are listed as unscanned. See [Upgrading](/docs/upgrading).

## How is it different from Next.js, HTMX, or PocketBase?

[Comparison](/docs/comparison) covers Next.js, HTMX, PocketBase, Encore, Wasp, and plain Go with Gin or Echo, including where each one is the better pick.

## What does "working with coding agents" mean here?

The docs ship inside the binary. Run `gofastr docs` to read them. A running app can expose its routes and logs to an agent over MCP, and `gofastr verify` checks the app against the framework's contracts. See [Building with agents](/docs/building-with-agents).

## How do I contribute?

Read the [contributing guide](/contributing) for how to build, test, and send a pull request.
