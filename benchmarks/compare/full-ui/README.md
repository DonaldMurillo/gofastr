# PulseBench Full-UI: Apples-to-Apples Rich UI Benchmark

While the parent [`benchmarks/compare/`](../README.md) suite measures a minimal barebones 4-route baseline, **this `full-ui` suite compares equal, production-grade UI capability** across four real-world stacks inside a constrained **1 vCPU / 1 GiB RAM (no swap)** environment:

| Stack | How it delivers the UI & behaviors |
|---|---|
| **`gofastr`** | Built-in `framework/ui` kit + `app.NewLayout` / `RouteArea` + `ThemeToggle` + `CommandPalette` + `FilterToolbar` + `DataTable` + `Pagination` + `ToggleAction` + `WithConfirmDialog` + Toasts + `LineChart` + `Tabs` + `Collapsible` + `CopyButton` + `PasswordInput` + `Form` validation/focus management. **Zero npm dependencies, zero bundler.** |
| **`htmx`** | Go `net/http` + `html/template` + **HTMX 2.0.4** + **Alpine.js 3.14** + **`@alpinejs/focus`** + **Tailwind CSS 4** (compiled & minified) + pooled gzip. The real stack teams assemble when an HTMX app needs dark mode, focus-trapped modals, command palette, toasts, keyboard tabs, and a design system. |
| **`nextjs`** | **Next.js 15.5** App Router (`output: "standalone"`) + **Tailwind CSS 4** + **Radix UI** (`AlertDialog`, `Tabs`, `Collapsible`) + **cmdk** (Command Palette) + **sonner** (Toasts) + **lucide-react** — the standard shadcn/Next.js stack. |
| **`astro`** | **Astro 7.4 (Node.js 22.23.4 or newer)** SSR (`@astrojs/node`) + **View Transitions (`ClientRouter` + `transition:persist`)** + **Tailwind CSS 4** + **React Islands** (`Radix UI`, `cmdk`, `sonner`, `lucide-react`) + gzip wrapper. |

## Shared Rich-UI Behavioral Contract (Verified in Chromium)

Every stack must pass the same automated Chromium assertions (not just return HTTP 200):

1. **Theme Toggle:** Light → Dark toggle on `/` with zero network requests.
2. **Command Palette (header trigger):** Opens modal dialog, filters visible options live (`"Gamma"`), closes on `Escape`.
3. **Client-side Navigation (`/` → `/catalog` → `/items/{id}` → `/settings`):** Preserves the `<header>` DOM node (`header === prevHeader`) and updates the `[aria-current="page"]` breadcrumb to the exact current route/item.
4. **Filter + Paginate + Favorite Toggle:** Query filtering (`q=alpha`), pagination (`page=2`), and per-row favorite server mutation (`aria-pressed` flip).
5. **Confirm Dialog + Toast:** Clicking `Archive` opens a modal dialog; pressing `Escape` closes it **and restores focus to the trigger**; confirming sends `POST /api/items/{id}/archive` (`2xx`) and displays a newly visible Toast notification.
6. **Chart + WAI-ARIA Keyboard Tabs + Disclosure + Copy Button:** `/items/{id}` renders an SVG chart inside `[data-bench-chart]`, switches tabs on keyboard **`ArrowRight`**, expands the disclosure, and copies the exact `#service-slug` value to the clipboard — all with `0` network requests.
7. **Validated Form:** `/settings` toggles password visibility (`password` → `text`, `0` requests), rejects empty `workspace_name` with HTTP `400` **and moves focus to the invalid input**, and saves valid input (`2xx` POST) with confirmation status and a newly visible Toast notification.

## Both UI-Side and Server-Side Metrics

- **UI-side Chromium CDP (both `loopback` AND `mobile4g` 1.6 Mbps / 150 ms RTT):** TTFB, FCP, Load, Total Blocking Time (TBT), main-thread `ScriptDuration` & `LayoutDuration`, client tab `JSHeapUsedSize`, DOM node count, wire bytes (HTML / CSS / JS), unused CSS %, unused JS %, and full interactive journey totals.
- **Server-side constrained load (1 vCPU / 1 GiB, no swap):** Clean build time, deployable artifact size, direct npm deps, app LOC, ready probe (`ready_ms`), idle/peak `VmRSS`/`VmHWM`, RPS, p50/p95/p99, CPU ms per 1k requests, and Go allocs/mallocs/GC.

## Running

```bash
# macOS with 1 vCPU / 1 GiB Lima VM (bench.yaml uses macOS vmType: "vz")
./benchmarks/compare/full-ui/run.sh --runtime lima

# macOS / Linux with 1 vCPU / 1 GiB Docker containers
./benchmarks/compare/full-ui/run.sh --runtime docker
```

```powershell
# Windows with 1 vCPU / 1 GiB Docker containers
.\benchmarks\compare\full-ui\run.ps1
```

Both Astro Docker stages use Node.js 22.23.4. For an existing Lima VM, check
`limactl shell pulsebench node -v`. If it predates 22.23.4, upgrade `nodejs` in
that VM or pass `--vm pulsebench-astro7` to provision a fresh VM. Stop the old
VM first if it is forwarding port 18080.

## Committed Results & Transparency Notes

- Unified results across all three suites: [`../RESULTS.md`](../RESULTS.md).
- 4-stack baseline run (1 vCPU / 1 GiB RAM, no swap, Docker `linux/x86_64`): [`results/2026-12-11-docker-1vcpu-1gib/REPORT.md`](results/2026-12-11-docker-1vcpu-1gib/REPORT.md) (with raw JSON captures alongside it).
- Post-optimization `gofastr` (`render.Node`) run: [`results/2026-12-12-docker-1vcpu-1gib-gofastr-node/REPORT.md`](results/2026-12-12-docker-1vcpu-1gib-gofastr-node/REPORT.md).
- Post-navigation optimization & visual-parity 4-stack run (1 vCPU / 1 GiB RAM, no swap, Docker `linux/arm64`, with painted / behaviours / quiet phase splits): [`../RESULTS.md#34-post-navigation-optimization--visual-parity-2026-12-19-docker-arm64`](../RESULTS.md#34-post-navigation-optimization--visual-parity-2026-12-19-docker-arm64) (raw JSON captures in [`results/2026-12-19-docker-1vcpu-1gib/`](results/2026-12-19-docker-1vcpu-1gib/)).
- Post-memory optimization 4-stack run (1 vCPU / 1 GiB RAM, no swap, Docker `linux/amd64`, Astro 7): [`../RESULTS.md` section 3.5](../RESULTS.md#35-production-memory--runtime-footprint-pass-2026-12-27-docker-linuxamd64) (raw JSON captures in [`results/2026-12-27-docker-1vcpu-1gib/`](results/2026-12-27-docker-1vcpu-1gib/)).
- Latest 4-stack run on current `main` (1 vCPU / 1 GiB RAM, no swap, Docker `linux/arm64`, Astro 7): [`results/2026-12-28-docker-1vcpu-1gib/REPORT.md`](results/2026-12-28-docker-1vcpu-1gib/REPORT.md), summarized in [`../RESULTS.md` section 3.6](../RESULTS.md#36-current-main-2026-12-28-docker-linuxarm64).
- **Methodological notes for reviewers:**
  - **Astro `security.checkOrigin: false`:** Disabled in `apps/astro/astro.config.mjs` solely so the headless HTTP `loadgen` client (which does not send browser `Origin` headers on `POST /api/items/1/favorite`) can test the same endpoint as `gofastr`, `htmx`, and `nextjs` without false 403s.
  - **Plain HTTP/1.1 transport:** All four stacks run over unencrypted HTTP/1.1 inside the benchmark container. Missing layered component CSS rides inline with GoFastr soft-navigation responses (`0` post-nav CSS requests), while on-demand behaviour JS modules still fetch individually without a bundler; HTTP/2+ multiplexing in production amortizes those small module requests further.
  - **Balanced comparison:** The goal is to show GoFastr is comparable on everyday UI, navigation, and code-footprint metrics to Next.js, Astro, and Pure Go + HTMX while shipping zero npm dependencies, a typed design system, and strict CSP / Trusted Types. The tables include areas where GoFastr is competitive or ahead (zero npm deps, comparable handwritten LOC, lowest client JS heap and Script CPU, fast 4G FCP and navigation phases alongside Astro and ahead of Next.js, low peak server RSS, and multi-thousand-RPS SSR on 1 vCPU) alongside areas where Pure Go `html/template` + HTMX leads (raw SSR req/s, memory, and single-bundle journey request count and wire bytes).
