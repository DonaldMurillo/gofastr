# PulseBench: Transparent Comparative UI Benchmark

This directory contains **three** reproducible, auditable benchmark suites running inside a **constrained 1 vCPU / 1 GiB RAM (no swap)** environment — see **[`RESULTS.md`](RESULTS.md)** for the unified summary, active-user translations, optimization progression, and links to every committed test run:

1. **Barebones baseline (this directory):** GoFastr vs bare Go `html/template` + HTMX (minimal 1.9 KiB CSS) vs bare Next.js App Router (minimal 2.5 KiB CSS). Measures the raw floor without a third-party UI library.
2. **[Full-UI apples-to-apples suite (`full-ui/`)](full-ui/README.md):** GoFastr vs **Go + HTMX + Alpine.js + Tailwind 4** vs **Next.js 15 + Radix UI + cmdk + sonner + Tailwind 4** vs **Astro 5 SSR + React Islands + Tailwind 4** — all implementing the exact same rich design system, dark mode, command palette, focus-trapped confirm dialog, toasts, SVG chart, WAI-ARIA keyboard tabs, copy button, password toggle, and validated form, measured on both **loopback** and **throttled 4G mobile**.
3. **[FieldNotes SQLite DB + Live Markdown-to-HTML SSR suite (`db-ssr/`)](db-ssr/README.md):** GoFastr vs **HTMX + Go (`goldmark`)** vs **Next.js 15 (`node:sqlite` + `marked`)** vs **Astro 5 (`node:sqlite` + `marked`)** over an identical seeded SQLite WAL database (500 articles with `1,869`–`1,895`-byte GFM Markdown bodies — measured `/articles/42` is `1,881` bytes / `1.84 KiB`, with live Markdown-to-HTML compilation on `/articles/{id}` detail requests — plus 1,500 comments, indexed queries, and real transactional writes).

Every line of every app, VM/container config, load generator, and Chromium CDP harness is committed here so anyone can inspect, reproduce, critique, or open a PR to tune any competitor stack.

## The App Spec ("PulseBench")

All three stacks implement the same 4-route operations catalog backed by an identical deterministic 200-item in-memory dataset (reset between phases via `POST /__bench/reset`):

| Route | Components & behaviors exercised |
|---|---|
| `GET /` | Lightweight overview: hero, 4-cell stat strip, 2 summary cards with status badges. Deliberately omits tables, pagination, tabs, disclosures, and forms so first-load CSS/JS pruning is visible. |
| `GET /catalog?q=&category=&page=` | Filter form (`GET`), 20-row data table, pagination links, and per-row interactive favorite toggle (`POST /api/items/{id}/favorite`). |
| `GET /items/{id}` | Dynamic detail route with updated breadcrumb, favorite toggle, client-only 3-tab panel (0 network requests), and native `<details>` disclosure (0 network requests). |
| `GET /settings` + `POST /api/settings` | Server-validated form: empty/short `workspace_name` returns HTTP `400` with an inline validation error; valid input saves and renders confirmation. |

All three stacks share a persistent layout shell (`<header data-bench-header="1">` + nav + route-dependent breadcrumbs `[data-bench-crumbs]`), serve **gzip-compressed responses**, use content-hashed immutable static assets, and run in **production mode**.

## Isolation & Resource Ceiling

**Only the Server Under Test (SUT) runs inside the 1 vCPU / 1 GiB RAM ceiling.** The HTTP load generator (`harness/loadgen`) and headless Chromium browser (`harness/browser`) run on the host so Chrome's RAM and CPU never starve the server under test.

Two equivalent constrained runners are provided:

- **Lima VM (`lima/bench.yaml`):** Ubuntu 24.04 LTS VM pinned to `cpus: 1`, `memory: "1GiB"`, swap disabled, Go `1.27.5`, Node `22` LTS, HTMX `2.0.4`.
- **Docker container (`docker/Dockerfile.*`):** Debian Bookworm slim images pinned to `--cpus=1 --memory=1g --memory-swap=1g` (no swap), same Go `1.27`, Node `22`, HTMX `2.0.4`.

## Running

### macOS with Lima (1 vCPU / 1 GiB VM, `vmType: "vz"`)

```bash
./benchmarks/compare/run.sh --runtime lima
```

*(Linux hosts should use `--runtime docker` below, or override `vmType: "qemu"` in `lima/bench.yaml`.)*

### macOS / Linux with Docker (1 vCPU / 1 GiB container)

```bash
./benchmarks/compare/run.sh --runtime docker
```

### Windows with Docker (1 vCPU / 1 GiB container)

```powershell
.\benchmarks\compare\run.ps1
```

Each run writes raw JSON artifacts (`*.build.json`, `*.load.json`, `*.browser.json`, `env.json`) plus a Markdown summary (`REPORT.md`) into `benchmarks/compare/results/<timestamp>-<runtime>/`.

## What Is Measured

1. **Build & artifact footprint:** clean build wall time, deployable artifact size, ready probe (`ready_ms`, post-launch `/healthz` poll latency to `200 OK`).
2. **Browser first load (`/`) via Chromium CDP:** requests, wire-transferred bytes (gzipped) split by HTML / CSS / JS, FCP, Load, **CSS rule coverage** (`CSS.startRuleUsageTracking` -> unused CSS %), and **JS coverage** (`Profiler.startPreciseCoverage` -> unused JS %).
3. **Browser navigation & interactivity via Chromium CDP:**
   - `/` → `/catalog` delta requests, delta wire bytes, wall time, and DOM identity check (`header === prevHeader`) verifying the shared layout shell was not torn down.
   - `/catalog` search filter + page 2 pagination.
   - Favorite button server mutation (`aria-pressed` flip).
   - `/catalog` → `/items/{id}` navigation delta + client-only Tabs & Disclosure (verifying `0` network requests).
   - `/settings` navigation delta + invalid `400` validation round-trip + valid `200` save.
4. **Sustained constrained HTTP load (`harness/loadgen`):** concurrent workers (`-concurrency 16`, `-duration 10s`, `-warmup 2s`) across 5 workloads (`ssr_overview`, `ssr_catalog_filter`, `ssr_item_detail`, `interactive_favorite`, `interactive_settings`) measuring RPS, p50/p95/p99 latency, average gzipped wire bytes, server `VmRSS` & peak `VmHWM` (`/proc/self/status`), user+sys CPU ms per 1,000 requests (`/proc/self/stat`), and Go heap/allocations/GC (`runtime.ReadMemStats`) or V8 heap (`process.memoryUsage()`).

## Threats to Validity & How to Critique

Benchmarks are easy to skew unintentionally. Please scrutinize these points and open an issue or PR if you see a fairer way to write any stack:

1. **Styling parity:** GoFastr uses its full design-system component kit (`framework/ui`, including tokens, dark-mode variables, focus/accessibility rules, and component states), whereas `htmx` and `nextjs` use hand-written minimal CSS tailored only to these 4 routes. That actually makes `htmx` and `nextjs` CSS *smaller* than a full production design system (like Tailwind/shadcn/MUI), so CSS comparisons are conservative against GoFastr.
2. **In-memory deterministic store:** All three stacks hold the 200 items in memory rather than querying Postgres/SQLite. That isolates UI rendering, asset delivery, routing, and runtime overhead from database driver differences, but does not measure DB-bound latency.
3. **Single-machine loopback network:** Running the host browser/loadgen over loopback eliminates WAN RTT, where smaller wire payloads and first-paint inlining matter even more. Testing under throttled mobile/3G profiles in CDP is a good next step.
4. **Next.js App Router dynamic SSR:** Every Next.js page sets `export const dynamic = "force-dynamic"` so all three stacks perform true per-request SSR on dynamic data. Static marketing routes would favor static pre-rendering (`next build` SSG or `gofastr export`).
5. **HTMX client-side tabs:** HTMX has no built-in client signal store, so `apps/htmx/static/app.js` adds a 15-line vanilla JS click delegate for tabs (plus the 5-line `htmx:beforeSwap` hook for HTTP 400 validation swaps). That reflects how real HTMX apps avoid pulling in Alpine.js for simple tabs.
6. **Memory & GC reporting:** Go reports cumulative `TotalAlloc`/`Mallocs`/`NumGC` via `runtime.ReadMemStats`; Node/V8 does not expose an exact allocation counter equivalent without profiler overhead, so `Alloc/req`, `Mallocs/req`, and `ΔGC` show `—` for `nextjs`, while OS-level `VmRSS`, `VmHWM`, `CPU ms / 1k req`, and V8 `heapUsed` are reported directly for all three stacks.

## Latest Results & Findings

- **Unified results & methodology summary:** [`RESULTS.md`](RESULTS.md)
- **Suite 1 — Barebones (3 stacks, latest `2026-12-28`):** [`RESULTS.md` section 3.6](RESULTS.md#36-current-main-2026-12-28-docker-linuxarm64), report in [`results/2026-12-28-docker-1vcpu-1gib/REPORT.md`](results/2026-12-28-docker-1vcpu-1gib/REPORT.md) *(earlier: [`2026-12-27`](results/2026-12-27-docker-1vcpu-1gib/), baseline `2026-12-11`: [`REPORT.md`](results/2026-12-11-docker-1vcpu-1gib/REPORT.md))*
- **Suite 2 — Full-UI (4 stacks, latest `2026-12-28`):** [`RESULTS.md` section 3.6](RESULTS.md#36-current-main-2026-12-28-docker-linuxarm64), report in [`full-ui/results/2026-12-28-docker-1vcpu-1gib/REPORT.md`](full-ui/results/2026-12-28-docker-1vcpu-1gib/REPORT.md) *(earlier: [`2026-12-27`](full-ui/results/2026-12-27-docker-1vcpu-1gib/), earlier captures: [`2026-12-11`](full-ui/results/2026-12-11-docker-1vcpu-1gib/REPORT.md), [`2026-12-12`](full-ui/results/2026-12-12-docker-1vcpu-1gib-gofastr-node/REPORT.md), [`2026-12-19`](full-ui/results/2026-12-19-docker-1vcpu-1gib/))*
- **Suite 3 — FieldNotes SQLite DB + Live Markdown-to-HTML SSR (4 stacks, latest `2026-12-28`):** [`RESULTS.md` section 3.6](RESULTS.md#36-current-main-2026-12-28-docker-linuxarm64), report in [`db-ssr/results/2026-12-28-docker-1vcpu-1gib/REPORT.md`](db-ssr/results/2026-12-28-docker-1vcpu-1gib/REPORT.md) *(earlier: [`2026-12-27`](db-ssr/results/2026-12-27-docker-1vcpu-1gib/), baseline `2026-12-12`: [`REPORT.md`](db-ssr/results/2026-12-12-docker-1vcpu-1gib/REPORT.md))*
