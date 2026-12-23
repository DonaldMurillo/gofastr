# Publishing the DevTools extension

Every GoFastr release carries `gofastr-devtools.zip`. The stores take that file as it is. A maintainer uploads it by hand from the project's own publisher account.

## Before the first upload

- **Chrome Web Store:** [register a developer account](https://developer.chrome.com/docs/webstore/register). It costs a one-time fee and needs 2-Step Verification. The account's email address cannot be changed later, so use one the project keeps.
- **Edge Add-ons:** [register in Partner Center](https://learn.microsoft.com/en-us/microsoft-edge/extensions/publish/create-dev-account). It is free and needs a personal Microsoft or GitHub account.

## For each release

1. Download `gofastr-devtools.zip` from the GitHub release. Upload final releases only: a store takes each version number once, and `v1.2.0-rc.1` and `v1.2.0` are both `1.2.0` in the manifest.
2. Load it unpacked and open its tab on a GoFastr app and on a page that is not one.
3. Upload it to each store, check the listing and the privacy answers below, and submit it for review.

A release that did not touch `cmd/gofastr/internal/devtoolscmd/` or the look of the UI kit needs no upload.

## Listing

**Name:** GoFastr DevTools (from the manifest)

**Summary:** from the manifest

**Category:** Developer Tools

**Language:** English

**Description:**

> Adds a GoFastr tab to DevTools for apps built with GoFastr, the Go web framework.
>
> - Page: the islands, polls, widgets and components on the page. Point at one to highlight it, or open it in the Elements panel.
> - Signals: each signal's value, its scope, and how many elements show it.
> - Requests: what made each request (a navigation, a poll, an RPC), its status and its time.
> - Events: the runtime's events, signal writes and server pushes, newest first.
> - Logs: the server's log, live, for an app running under gofastr dev.
> - Server: the Go type and source file behind the page, and the app's pages, under gofastr dev.
>
> It works on any page that loads the GoFastr runtime. On other sites it adds nothing.
>
> It asks for no permission and sends nothing to its publisher.
>
> Docs: https://gofastr.dev/docs/devtools

**Images:** at least one screenshot of 1280 × 800 pixels. The 128-pixel store icon is `icon-128.png` in the zip.

## Privacy answers

These are true of the extension today. Check them against the code before you certify them.

- **Single purpose:** Shows developers what the GoFastr runtime is doing on the page they are inspecting.
- **Permissions:** none, so none to justify.
- **Remote code:** no. Every script is in the package. The panel passes its own `page.js` to the inspected page through `chrome.devtools.inspectedWindow.eval`.
- **Data collected:** none. The panel shows the inspected page's state inside DevTools and keeps it in memory, never on disk. The recorder it puts in the page stops 75 seconds after DevTools closes. Its only requests go to the inspected app's own `/mcp`.
- **Privacy policy, if a store asks for one:** https://gofastr.dev/docs/devtools, under "What it can read".
