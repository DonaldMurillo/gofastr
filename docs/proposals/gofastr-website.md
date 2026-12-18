# GoFastr website: one place to learn the framework

**Implemented locally · December 13, 2026.** The rework lives in `examples/site`,
the existing GitHub Pages target. The design brief below records the original
navigation problem and the proposed reading paths. It has not been published.

## One navigation tree

Today the desktop header offers seven subjects but no direct Docs link.
Someone looking for agent support has to choose between **Agents** in the
header and **Agents & MCP** in the docs. Someone looking for interactivity
has to know that the reactivity guide lives under **Building UI**. The phone
menu adds **Docs** and **Get started**, then offers a second menu for sections.

Give each part of the page one job:

- **Homepage header:** GoFastr logo, Docs, Search, GitHub, theme. The logo goes home. Docs opens **Why GoFastr?** at `/philosophy`.
- **Docs header:** GoFastr logo, release label, Search, GitHub, theme. No topic links, dropdowns or second row of tabs.
- **Left sidebar:** the entire documentation tree, including conceptual articles, guides, components and reference. Keep the current branch open and its scroll position intact as readers move between pages.
- **Article:** a short breadcrumb, title, text, then named Previous and Next links within the current reading path. End a path with relevant further reading rather than the next item in a flat catalog.
- **Right margin:** “On this page” links to headings in this article only. Omit it for short articles.
- **Phone homepage:** a menu button at the right edge of the header opens the filterable docs tree. No bottom bar covers the hero actions.
- **Phone docs:** keep the same menu button at the right edge of the header. **On this page** sits directly below it and tracks the current heading. Omit that row when there’s no outline. Leave the bottom of the screen clear for reading.

Desktop uses the framework’s expanded, filterable rail. The phone drawer
opens the current topic and lets readers expand others. Browsing the
component gallery keeps **Components** in the same tree as the guides.

```text
▾ Start here
    Why GoFastr?
    Hydration and navigation
    Get started
    Building with agents
    Project structure
▸ Building interfaces
▸ Components
▸ Routing and handlers
▸ Data and entities
▸ Application services
▸ Working with agents
▸ Generators and tooling
▸ Testing and deployment
▸ Examples
▸ Plugins
▸ Reference
▸ Experimental
  All docs
```

Group articles by the question the reader is asking. Each topic has one
home; link to it from related articles instead of listing it twice.

Keep the searchable **All docs** index for readers who know the topic name.
It’s an alternative to the guided path, not a prerequisite.

## What to borrow

- [Fresh](https://usefresh.dev/docs/introduction) starts with Introduction and Getting Started, then groups concepts, advanced topics and deployment. Borrow that progression and the short explanation of who the framework is for.
- [Astro](https://docs.astro.build/en/concepts/why-astro/) puts *Why Astro?* and *Islands architecture* together near the beginning of its guide. Use the same proximity for the motivation and the runtime. Borrow the local outline, not another set of navigation tabs.
- [Fiber](https://docs.gofiber.io/) lets readers install the framework and grow a first program directly from the welcome article. Borrow that quick path and the distinction between guides and API reference. Leave the ecosystem links out of the header.

## Homepage and opening guides

The audience is a developer maintaining a full-stack app with coding agents.
Keep the [homepage](../../examples/site/screen_home.go) about the work that
developer can do in Go. Use the site itself to demonstrate the runtime.
Keep domain-specific workflows in their reference guides.

- [Why GoFastr?](../../examples/site/screens_pages.go) opens the docs with the motivation for the framework, including ownership, built-in capabilities and running on small hardware. Link straight to **Get started** in the first phone viewport.
- [Hydration and navigation](../../framework/docs/content/browser-runtime.md) follows the docs layout and component gallery. The live site can send a delta; the static export serves prebuilt files.
- [Get started](../../examples/site/screens_pages.go) takes one scaffold from installation to a working binary. Keep the installation steps here.
- [Building with agents](../../framework/docs/content/building-with-agents.md) hands the tutorial app to a fresh coding agent. Keep tool setup and production MCP in the reference guides.
- [Signals and islands](../../framework/docs/content/overview.md) explains the tutorial’s counter and prompt under **Building interfaces**, keeping the former Introduction URL.

## Notes for implementation

- Keep existing article URLs, search results and inbound links working. Give the existing `/philosophy` and `/get-started` content a home in **Start here**. Keep one canonical article per subject, including the current standalone hubs. Preserve the catalog’s existing fragment links when changing the Docs entry point.
- Derive the sidebar, mobile tree and reading order from the same [catalog](../../examples/site/docs_catalog.go). The [docs layout](../../examples/site/layout.go) keeps the left rail across live sibling navigations.
- Use the [runtime model](../../core-ui/ARCHITECTURE.md#the-six-scenarios) for the technical pages. Distinguish the shared core from optional behavior, and a region replacement from a DOM diff. [GitHub Pages](../../.github/workflows/pages.yml) serves a static export. Label any server response trace as a live-server capture, not a measurement of the static site.
- Check that a first-time reader can start immediately, a returning reader can find a component without leaving the tree, and a phone deep link reveals the active topic in one tap. Keep server and static-export checks separate.
