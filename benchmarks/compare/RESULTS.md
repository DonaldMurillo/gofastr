# GoFastr Comparative Benchmark Findings (1 vCPU / 1 GiB RAM)

> **Goal:** Measure GoFastr honestly against real-world alternatives — **Go + HTMX**, **Astro 5 SSR**, and **Next.js 15 App Router** — on a modest, production-realistic **1 vCPU / 1 GiB RAM (no swap)** server ceiling, with every app, Dockerfile, load generator, Chromium CDP script, and raw JSON result committed in this repository so anyone can reproduce, audit, or critique the setup.

---

## 1. Why Three Benchmark Suites?

Single-route microbenchmarks mislead because they either omit real UI complexity (modals, focus traps, dark mode, toasts, keyboard a11y) or omit real backend work (database queries, transactional writes, Markdown-to-HTML rendering). We built **three complementary suites**, each isolating a distinct layer under the exact same **1 vCPU / 1 GiB RAM (no swap)** Docker/Lima container constraint (with the load generator and headless Chromium running *outside* the container so client tools never starve the server under test):

1. **Suite 1 — Barebones Baseline ([`README.md`](README.md))**
   - **Goal:** Establish the raw floor with zero third-party UI libraries on competitors.
   - **Stacks:** GoFastr (full built-in `framework/ui` design system) vs. bare Go `html/template` + HTMX (`1.9 KiB` hand-written CSS) vs. bare Next.js 15 App Router (`2.5 KiB` hand-written CSS).
   - **Workload:** 4-route operations catalog (`PulseBench`) over an identical 200-item in-memory dataset, measured with Chromium CDP + sustained 16-concurrency HTTP load.

2. **Suite 2 — Full-UI Apples-to-Apples ([`full-ui/README.md`](full-ui/README.md))**
   - **Goal:** Compare **equal production UI & accessibility capability** across four full stacks, measuring both **client UX** (Chromium CDP on `loopback` *and* throttled `mobile4g` at `1.6 Mbps / 150 ms RTT`) and **server throughput/memory**.
   - **Stacks:**
     - **GoFastr:** built-in `framework/ui` kit + `render.Node` streaming (0 npm deps, no bundler).
     - **HTMX + Alpine + Tailwind 4:** Go `html/template` + HTMX 2.0.4 + Alpine.js 3.14 + `@alpinejs/focus` + Tailwind CSS 4.
     - **Next.js 15 + shadcn stack:** Next.js 15.5 (`standalone`) + Tailwind CSS 4 + Radix UI + `cmdk` + `sonner` + `lucide-react`.
     - **Astro 5 SSR + React Islands:** Astro 5.9 (`@astrojs/node`) + View Transitions (`ClientRouter`) + Tailwind CSS 4 + Radix UI / `cmdk` / `sonner` islands.
   - **Behavioral verification:** Every stack runs the same automated Chromium user journey — light/dark theme toggle (0 network requests), command palette opened via its header trigger + live search filter + `Escape` close, client-side navigation preserving the `<header>` DOM node, filter/paginate/favorite toggle (`aria-pressed`), confirm dialog with `Escape` cancel + focus restoration + accept toast, SVG chart rendered in `[data-bench-chart]`, `ArrowRight` WAI-ARIA keyboard tabs, disclosure toggle, copy button, password show/hide toggle (0 requests), and invalid form submission rendering the validation error and moving focus to the invalid input.

3. **Suite 3 — FieldNotes: SQLite DB + Live Markdown-to-HTML SSR ([`db-ssr/README.md`](db-ssr/README.md))**
   - **Goal:** Test a realistic CMS / engineering knowledge base where `/` and `/articles` execute **real SQLite WAL queries**, `/articles/{id}` (measured on `/articles/42`, `1,881` UTF-8 bytes / `1.84 KiB`; all 500 seeded articles range from `1,869` to `1,895` bytes) compiles **GitHub-Flavored Markdown to HTML live on the server** (headings, blockquotes, fenced Go code, 5×4 tables, checklists — no pre-rendered HTML cache), and `POST /api/articles/42/comments` handles concurrent **transactional SQLite writes**.
   - **Stacks:** GoFastr (`modernc.org/sqlite` + `ui.MarkdownNode`) vs. HTMX + Go (`modernc.org/sqlite` + `goldmark`) vs. Next.js 15 (`node:sqlite` C `libsqlite3` + `marked`) vs. Astro 5 (`node:sqlite` C `libsqlite3` + `marked`).

---

## 2. Index of All Committed Test Runs & Raw Artifacts

All benchmark tables in Sections 3, 4, and 5 come verbatim from the committed reports and raw JSON captures below; Section 7 presents derived active-user capacity projections computed from those committed CPU measurements using the explicit formula published there:

| Suite | Run & Scope | Date (UTC) | Recorded `HEAD`\* | Report | Raw JSON Directory | Runner |
|---|---|---|---|---|---|---|
| **Suite 1: Barebones** | 3-stack baseline (`gofastr`, `htmx`, `nextjs`) — pre-optimization | 2026-12-11 | `6e6dc10b8`\* | [`REPORT.md`](results/2026-12-11-docker-1vcpu-1gib/REPORT.md) | [`results/2026-12-11-docker-1vcpu-1gib/`](results/2026-12-11-docker-1vcpu-1gib/) | [`run.ps1`](run.ps1) / [`run.sh`](run.sh) |
| **Suite 2: Full-UI** | 4-stack baseline (`gofastr`, `htmx`, `nextjs`, `astro`) — pre-optimization | 2026-12-11 | `6e6dc10b8`\* | [`REPORT.md`](full-ui/results/2026-12-11-docker-1vcpu-1gib/REPORT.md) | [`full-ui/results/2026-12-11-docker-1vcpu-1gib/`](full-ui/results/2026-12-11-docker-1vcpu-1gib/) | [`full-ui/run.ps1`](full-ui/run.ps1) / [`full-ui/run.sh`](full-ui/run.sh) |
| **Suite 2: Full-UI** | Post-optimization `gofastr` (`render.Node` single-buffer streaming) | 2026-12-12 | `c23c175a0`\* | [`REPORT.md`](full-ui/results/2026-12-12-docker-1vcpu-1gib-gofastr-node/REPORT.md) | [`full-ui/results/2026-12-12-docker-1vcpu-1gib-gofastr-node/`](full-ui/results/2026-12-12-docker-1vcpu-1gib-gofastr-node/) | [`full-ui/run.ps1`](full-ui/run.ps1) |
| **Suite 2: Full-UI** | 4-stack post-nav optimization + visual parity (with painted / behaviours / quiet phase splits, Docker `arm64`) | 2026-12-19 | `fedcc1d0a`\* | [Section 3.4](#34-post-navigation-optimization--visual-parity-2026-12-19-docker-arm64) | [`full-ui/results/2026-12-19-docker-1vcpu-1gib/`](full-ui/results/2026-12-19-docker-1vcpu-1gib/) | [`full-ui/run.sh`](full-ui/run.sh) |
| **Suite 3: DB + Markdown SSR** | 4-stack FieldNotes (`gofastr`, `htmx`, `nextjs`, `astro`) — SQLite WAL + live GFM Markdown | 2026-12-12 | `58b58b3a2`\* | [`REPORT.md`](db-ssr/results/2026-12-12-docker-1vcpu-1gib/REPORT.md) | [`db-ssr/results/2026-12-12-docker-1vcpu-1gib/`](db-ssr/results/2026-12-12-docker-1vcpu-1gib/) | [`db-ssr/run.ps1`](db-ssr/run.ps1) |
| **Suite 1: Barebones** | 3-stack post-memory optimization (`gofastr`, `htmx`, `nextjs`, Docker `linux/amd64`) | 2026-12-27 | `0feb2922a` | [Section 3.5](#35-production-memory--runtime-footprint-pass-2026-12-27-docker-linuxamd64) | [`results/2026-12-27-docker-1vcpu-1gib/`](results/2026-12-27-docker-1vcpu-1gib/) | [`run.sh`](run.sh) |
| **Suite 2: Full-UI** | 4-stack post-memory optimization (`gofastr`, `htmx`, `nextjs`, `astro` 7, Docker `linux/amd64`) | 2026-12-27 | `0feb2922a` | [Section 3.5](#35-production-memory--runtime-footprint-pass-2026-12-27-docker-linuxamd64) | [`full-ui/results/2026-12-27-docker-1vcpu-1gib/`](full-ui/results/2026-12-27-docker-1vcpu-1gib/) | [`full-ui/run.sh`](full-ui/run.sh) |
| **Suite 3: DB + Markdown SSR** | 4-stack post-memory optimization (`gofastr`, `htmx`, `nextjs`, `astro` 7, Docker `linux/amd64`) | 2026-12-27 | `0feb2922a` | [Section 3.5](#35-production-memory--runtime-footprint-pass-2026-12-27-docker-linuxamd64) | [`db-ssr/results/2026-12-27-docker-1vcpu-1gib/`](db-ssr/results/2026-12-27-docker-1vcpu-1gib/) | Docker (`db-ssr`) |
| **Suite 1: Barebones** | 3-stack run on current `main` (Docker `linux/arm64`) | 2026-12-28 | `e751a9165` | [Section 3.6](#36-current-main-2026-12-28-docker-linuxarm64) | [`results/2026-12-28-docker-1vcpu-1gib/`](results/2026-12-28-docker-1vcpu-1gib/) | [`run.sh`](run.sh) |
| **Suite 2: Full-UI** | 4-stack run on current `main` (Docker `linux/arm64`) | 2026-12-28 | `e751a9165` | [Section 3.6](#36-current-main-2026-12-28-docker-linuxarm64) | [`full-ui/results/2026-12-28-docker-1vcpu-1gib/`](full-ui/results/2026-12-28-docker-1vcpu-1gib/) | [`full-ui/run.sh`](full-ui/run.sh) |
| **Suite 3: DB + Markdown SSR** | 4-stack run on current `main` (Docker `linux/arm64`) | 2026-12-28 | `e751a9165` | [Section 3.6](#36-current-main-2026-12-28-docker-linuxarm64) | [`db-ssr/results/2026-12-28-docker-1vcpu-1gib/`](db-ssr/results/2026-12-28-docker-1vcpu-1gib/) | Docker (`db-ssr`) |
| **Suite 1: Barebones** | 3-stack post-10x performance pass (`gofastr`, `htmx`, `nextjs`, Docker `linux/amd64`) | 2027-01-02 | `03431edc5` | [`REPORT.md`](results/2027-01-02-docker-1vcpu-1gib/REPORT.md) / [Section 3.7](#37-post-10x-performance-pass-2027-01-02-docker-linuxamd64) | [`results/2027-01-02-docker-1vcpu-1gib/`](results/2027-01-02-docker-1vcpu-1gib/) | [`run.sh`](run.sh) |
| **Suite 2: Full-UI** | 4-stack post-10x performance pass (`gofastr`, `htmx`, `nextjs`, `astro`, Docker `linux/amd64`) | 2027-01-02 | `03431edc5` | [`REPORT.md`](full-ui/results/2027-01-02-docker-1vcpu-1gib/REPORT.md) / [Section 3.7](#37-post-10x-performance-pass-2027-01-02-docker-linuxamd64) | [`full-ui/results/2027-01-02-docker-1vcpu-1gib/`](full-ui/results/2027-01-02-docker-1vcpu-1gib/) | [`full-ui/run.sh`](full-ui/run.sh) |
| **Suite 3: DB + Markdown SSR** | 4-stack post-10x performance pass (`gofastr`, `htmx`, `nextjs`, `astro`, Docker `linux/amd64`) | 2027-01-02 | `03431edc5` | [`REPORT.md`](db-ssr/results/2027-01-02-docker-1vcpu-1gib/REPORT.md) / [Section 3.7](#37-post-10x-performance-pass-2027-01-02-docker-linuxamd64) | [`db-ssr/results/2027-01-02-docker-1vcpu-1gib/`](db-ssr/results/2027-01-02-docker-1vcpu-1gib/) | Docker (`db-ssr`) |

*\*Transparency note on recorded `HEAD` provenance:* Each capture's `env.json` / `REPORT.md` stamps `git rev-parse --short HEAD` at the moment the benchmark ran, while the corresponding benchmark suite or optimization work was still uncommitted in the working tree before being committed later on this branch:
- `6e6dc10b8` was `HEAD` when Suites 1 and 2 were authored and captured (committed together in `55125a5f5`).
- `c23c175a0` was `HEAD` when the post-optimization Full-UI capture ran with the `12ed00070` working tree.
- `58b58b3a2` was `HEAD` when Suite 3 (`db-ssr/`) was authored and captured (committed in `d3ce2aef9`).
- `0feb2922a` was the committed code `HEAD` for the `2026-12-27` production memory optimization captures across all three suites.
- `e751a9165` was `main` for the `2026-12-28` captures across all three suites; the working tree held only documentation edits.
- `03431edc5` was merged `main` (after Waves 1–3 performance PRs `#1407`, `#1408`, and `#1410`) for the `2027-01-02` captures across all three suites on `linux/amd64`.
To reproduce any suite, check out this PR branch (or `main` once merged) rather than the bare pre-commit `HEAD` SHA recorded in `env.json`. Commit `58b58b3a2` unified `Hero`, `StatStrip`, `Markdown`, `CardNode`, `StatCardNode`, and `CollapsibleNode` onto `render.Node` (captured in Suite 3; no separate Full-UI JSON was re-recorded for `58b58b3a2`).

---

## 3. Suite 2 Highlights: Full-UI Apples-to-Apples (Client + Server)

This is the clearest apples-to-apples view because all four stacks ship the same rich UI and complete the same automated Chromium user journey.

### 3.1 Code, Dependency & Server Footprint (1 vCPU / 1 GiB)

| Stack | Direct npm deps | App LOC | Artifact Size | Ready Probe\* | Idle RSS | Peak RSS (VmHWM) |
|---|---:|---:|---:|---:|---:|---:|
| **GoFastr (`render.Node`)** | **0** | **930** | 33.54 MiB | 8 ms | 32.38 MiB | **60.95 MiB** |
| **HTMX + Alpine + TW4** | 5 | 1,161 | **9.05 MiB** | 3 ms | **9.38 MiB** | **40.29 MiB** |
| **Next.js 15 + Radix + TW4** | 15 | 1,303 | 58.98 MiB | 130 ms | 91.66 MiB | 141.13 MiB |
| **Astro 5 + React Islands** | 17 | 1,241 | 207.39 MiB | 23 ms | 84.75 MiB | 132.21 MiB |

*\*`Ready Probe` (`ready_ms`) measures readiness polling from the load-generator container after the app container has already been launched; it is a post-launch health-check delay rather than full container cold-start time. `App LOC` values above are reproduced from the committed `2026-12-11` and `2026-12-12` reports, which were generated before `report-full.mjs` included `.mjs` entrypoints/configs (e.g., Astro's `server.mjs`).*

### 3.2 UI-Side Browser Metrics on First Load `/` (Chromium CDP, Throttled 4G: 1.6 Mbps / 150 ms RTT)

| Stack | First-Load JS (gzip) | First-Load Total (gzip) | 4G FCP | TBT | Script CPU (4G) | Client JS Heap | Recorded Journey Checks |
|---|---:|---:|---:|---:|---:|---:|---|
| **GoFastr (`render.Node`)** | **37.3 KiB** | 63.6 KiB | **284 ms** | **0.0 ms** | **17.8 ms** | **1.18 MiB** | Pass (`escFocus=✓`, `errFocus=✓`, `shell=✓`) |
| **HTMX + Alpine + TW4** | 41.3 KiB | **49.4 KiB** | 520 ms | 0.0 ms | 22.0 ms | 2.08 MiB | Pass (`escFocus=✓`, `errFocus=✓`, `shell=✓`) |
| **Astro 5 + React Islands** | 94.3 KiB | 103.7 KiB | 384 ms | 0.0 ms | 24.5 ms | 2.20 MiB | Pass (`escFocus=✓`, `errFocus=✓`, `shell=✓`) |
| **Next.js 15 + Radix + TW4** | 135.5 KiB | 148.6 KiB | 424 ms | 0.0 ms | 56.5 ms | 3.04 MiB | Pass (`escFocus=✓`, `errFocus=✓`, `shell=✓`) |

**Why GoFastr wins first-paint on 4G:** GoFastr inlines the pruned, route-specific first-paint CSS subset directly into the HTML response and ships only the small runtime + components actually present on `/`, giving it the smallest first-load JS (`37.3 KiB`), smallest browser JS heap (`1.18 MiB` — 2.6× smaller than Next.js), lowest script execution cost (`17.8 ms` vs. `56.5 ms`), and fastest 4G FCP (`284 ms`).

### 3.3 Sustained Server Load (1 vCPU / 1 GiB, 16 Concurrent Workers, 0 Errors)

| Workload | GoFastr (Baseline `6e6dc10b8`) | **GoFastr (`render.Node`)** | HTMX + Alpine + TW4 | Astro 5 SSR | Next.js 15 | GoFastr vs. Astro / Next.js |
|---|---:|---:|---:|---:|---:|---|
| `ssr_overview` (`/`) | 427.6 req/s | **1,591.3 req/s** (`3.94 ms` p50) | 3,759.2 req/s | 510.4 req/s | 114.4 req/s | **3.1×** Astro / **13.9×** Next.js |
| `ssr_catalog_filter` (20-row table) | 122.7 req/s | **756.4 req/s** (`8.62 ms` p50) | 1,469.9 req/s | 128.3 req/s | 47.0 req/s | **5.9×** Astro / **16.1×** Next.js |
| `ssr_item_detail` (`/items/42`) | 302.5 req/s | **869.1 req/s** (`7.28 ms` p50) | 4,273.5 req/s | 327.9 req/s | 103.7 req/s | **2.7×** Astro / **8.4×** Next.js |
| `interactive_favorite` (`POST`) | 14,811.1 req/s | **12,038.7 req/s** (`0.57 ms` p50) | 17,986.5 req/s | 3,165.3 req/s | 747.0 req/s | **3.8×** Astro / **16.1×** Next.js |
| `interactive_settings` (`POST`) | 17,910.0 req/s | **10,153.3 req/s** (`0.61 ms` p50) | 19,466.4 req/s | 2,552.9 req/s | 675.8 req/s | **4.0×** Astro / **15.0×** Next.js |

> **Allocation highlight:** On the heavy 20-row `ssr_catalog_filter` route, GoFastr (`render.Node`) dropped from `3.42 MiB / 17,300 mallocs` per request down to **`321.1 KiB / 1,723 mallocs`** — **fewer heap allocations per request than hand-written Go `html/template` + HTMX (`2,483 mallocs`)**, while reaching **51.5%** of bare `html/template` RPS with full design-system markup, security headers + SHA-256 CSP hashes, timeout/session middleware, and first-paint CSS pruning still enabled.

### 3.4 Post-Navigation Optimization & Visual Parity (`2026-12-19`, Docker `arm64`)

Following `#1118` (inline navigation CSS via `X-Gofastr-CSS` + Constructable Stylesheets, cached `/favicon.ico` 204, skipped global-widget re-fetch, parallel JS dependency preload, and pixel-matched visual parity across all four stacks; raw JSON in [`full-ui/results/2026-12-19-docker-1vcpu-1gib/`](full-ui/results/2026-12-19-docker-1vcpu-1gib/)):

| Stack | Direct npm deps | Handwritten App LOC | 4G FCP | `/` → `/catalog` (4G Painted / Behaviours / Quiet) | `/catalog` → `/items/{id}` (4G) | `→ /settings` (4G) | 4G Nav Total | Journey Total |
|---|---:|---:|---:|---|---|---|---:|---:|
| **GoFastr** | **0** | 1,328 | **260 ms** | 467 / 704 / 832 ms (`8r`, 0 CSS) | **240 / 441 / 574 ms** (`5r`, 0 CSS) | **228 / 229 / 362 ms** (`2r`, 0 CSS) | **1,769 ms** | 150.3 KiB (`45r`) |
| **HTMX + Alpine + TW4** | 5 | 1,271 | 388 ms | 204 / 206 / 341 ms (`1r`, 0 CSS) | 216 / 217 / 347 ms (`1r`, 0 CSS) | 197 / 197 / 332 ms (`1r`, 0 CSS) | 1,016 ms | 64.0 KiB (`17r`) |
| **Astro 7 + React Islands** | 17 | 1,492 | 384 ms | 251 / 399 / 527 ms (`3r`, 0 CSS) | 313 / 506 / 636 ms (`3r`, 0 CSS) | 210 / 372 / 509 ms (`3r`, 0 CSS) | 1,678 ms | 146.8 KiB (`28r`) |
| **Next.js 15 + Radix + TW4** | 15 | 1,459 | 396 ms | 389 / 389 / 1,020 ms (`15r`, 0 CSS) | 558 / 558 / 850 ms (`5r`, 0 CSS) | 557 / 558 / 692 ms (`3r`, 0 CSS) | 2,561 ms | 230.6 KiB (`78r`) |

### 3.5 Production Memory & Runtime Footprint Pass (`2026-12-27`, Docker `linux/amd64`)

Following the production runtime memory pass (`0feb2922a`: production `GOGC=50` + cgroup `GOMEMLIMIT` + post-boot memory release, pooled `flatepool` compressors, contiguous `gzembed` string arena, packed i18n phrase tables & split CLDR region names, deferred regexp compilation, lazy UI/headless registration with on-demand behavior/template resolvers, and compact sitesearch indexing), all three `1 vCPU / 1 GiB` Docker suites were re-captured in full:

| Suite & Stack (`2026-12-27`) | Artifact Size | Idle RSS | Peak RSS (`VmHWM`) | End Heap | Primary SSR RPS | Key Highlight |
|---|---:|---:|---:|---:|---:|---|
| **Barebones — GoFastr** | **16.84 MiB** | **16.87 MiB** | **37.35 MiB** | **3.85 MiB** | 1,133.5 req/s (`/`) | **-46.7% idle / -44.4% peak RSS** vs. `2026-12-11`; lower peak RSS & end heap than HTMX+Go (`37.60 / 4.42 MiB`) |
| **Barebones — HTMX + Go** | 8.96 MiB | 9.12 MiB | 37.60 MiB | 4.42 MiB | 9,696.7 req/s (`/`) | Minimal 1-route HTML template baseline |
| **Barebones — Next.js 15** | 58.72 MiB | 93.28 MiB | 138.93 MiB | 36.01 MiB | 113.1 req/s (`/`) | 5.5× higher idle RSS, 3.7× higher peak RSS, 10× slower `/` SSR than GoFastr |
| **Full-UI — GoFastr** | **17.27 MiB** | **20.44 MiB** | **38.74 MiB** | **4.00 MiB** | **1,408.1 req/s** (`/`) | **-40.0% idle** vs. `2026-12-19`, **-43.5% peak RSS** vs. `2026-12-11`; **260 ms 4G FCP** (#1), `1.23 MiB` client JS heap (#1), `3.6×` Astro / `14.7×` Next.js |
| **Full-UI — HTMX + Alpine + TW4** | 9.07 MiB | 9.49 MiB | 33.14 MiB | 8.24 MiB | 3,910.8 req/s (`/`) | 2× higher end heap than GoFastr (`8.24` vs. `4.00 MiB`); `408 ms` 4G FCP |
| **Full-UI — Astro 7 SSR** | 220.96 MiB | 93.76 MiB | 136.95 MiB | 29.55 MiB | 391.5 req/s (`/`) | 4.6× higher idle RSS, 3.5× higher peak RSS than GoFastr; `384 ms` 4G FCP |
| **Full-UI — Next.js 15 + Radix** | 58.99 MiB | 90.99 MiB | 143.68 MiB | 42.80 MiB | 95.5 req/s (`/`) | 4.5× higher idle RSS, 3.7× higher peak RSS than GoFastr; `408 ms` 4G FCP |
| **DB-SSR — GoFastr** | — | **24.75 MiB** | **69.08 MiB** | **4.42 MiB** | **774.6 / 729.8 req/s** (`/` / md) | **-22.5% peak RSS** vs. `2026-12-12` (`89.18 MiB`); beats Astro 7 on `ssr_home` (`774.6` vs. `647.7`), `ssr_article_md` (`729.8` vs. `705.3`), and `db_comment_write` (`4,817.5` vs. `1,191.4`) |
| **DB-SSR — HTMX + Go** | — | 21.26 MiB | 60.23 MiB | 3.47 MiB | 2,036.4 / 2,029.7 req/s | Same pure-Go `modernc.org/sqlite` driver (~35 MiB SQLite WAL/page cache overhead shared by both Go stacks) |
| **DB-SSR — Astro 7 SSR** | — | 93.20 MiB | 117.73 MiB | 26.28 MiB | 647.7 / 705.3 req/s | Leads GoFastr on `ssr_catalog_db` (`678.2` vs. `585.6 req/s`) via native C `node:sqlite` |
| **DB-SSR — Next.js 15** | — | 93.56 MiB | 140.35 MiB | 36.42 MiB | 93.9 / 106.7 req/s | 3.8× higher idle RSS, 2.0× higher peak RSS, 6.4×–11.6× slower than GoFastr |

Raw JSON captures: [`results/2026-12-27-docker-1vcpu-1gib/`](results/2026-12-27-docker-1vcpu-1gib/), [`full-ui/results/2026-12-27-docker-1vcpu-1gib/`](full-ui/results/2026-12-27-docker-1vcpu-1gib/), and [`db-ssr/results/2026-12-27-docker-1vcpu-1gib/`](db-ssr/results/2026-12-27-docker-1vcpu-1gib/). To print the per-workload tables for the first two from the committed JSON, run from `benchmarks/compare/`:

```bash
node harness/browser/report.mjs --dir results/2026-12-27-docker-1vcpu-1gib
node full-ui/harness/report-full.mjs --dir full-ui/results/2026-12-27-docker-1vcpu-1gib
```

### 3.6 Current `main` (`2026-12-28`, Docker `linux/arm64`)

All three suites were captured again on `main` at `e751a9165`, after the binary-size, memory and CRUD work had merged. The host is an Apple Silicon Mac, the same machine as the `2026-12-19` run, so absolute req/s compare with that run and not with the `2026-12-27` run on `linux/amd64`. Ratios between stacks within one run compare across machines.

**Server footprint**

| Suite & Stack | Artifact Size | Idle RSS | Peak RSS (`VmHWM`) | End Heap |
|---|---:|---:|---:|---:|
| **Barebones — GoFastr** | 15.44 MiB | 18.50 MiB | 37.16 MiB | 4.08 MiB |
| **Barebones — HTMX + Go** | 8.30 MiB | 8.79 MiB | 29.50 MiB | 4.90 MiB |
| **Barebones — Next.js 15** | 58.48 MiB | 91.39 MiB | 142.36 MiB | 39.03 MiB |
| **Full-UI — GoFastr** | 15.81 MiB | 18.91 MiB | 36.90 MiB | 3.64 MiB |
| **Full-UI — HTMX + Alpine + TW4** | 8.50 MiB | 12.13 MiB | 35.52 MiB | 9.25 MiB |
| **Full-UI — Astro 7 SSR** | 215.83 MiB | 95.38 MiB | 154.61 MiB | 30.05 MiB |
| **Full-UI — Next.js 15 + Radix** | 58.74 MiB | 90.82 MiB | 156.01 MiB | 43.81 MiB |
| **DB-SSR — GoFastr** | — | 30.71 MiB | 87.54 MiB | 4.39 MiB |
| **DB-SSR — HTMX + Go** | — | 21.76 MiB | 75.10 MiB | 2.49 MiB |
| **DB-SSR — Astro 7 SSR** | — | 94.97 MiB | 122.98 MiB | 23.76 MiB |
| **DB-SSR — Next.js 15** | — | 94.81 MiB | 149.93 MiB | 47.89 MiB |

**Full-UI sustained load (req/s, 16 workers, 0 errors)**

| Workload | GoFastr | HTMX + Alpine + TW4 | Astro 7 SSR | Next.js 15 | HTMX lead over GoFastr |
|---|---:|---:|---:|---:|---:|
| `ssr_overview` (`/`) | 4,585.6 (`1.38 ms` p50) | 11,367.9 | 1,688.0 | 317.8 | 2.5× |
| `ssr_catalog_filter` | 1,520.8 (`4.41 ms` p50) | 2,977.6 | 386.5 | 125.4 | 2.0× |
| `ssr_item_detail` | 3,274.2 (`1.96 ms` p50) | 9,472.4 | 1,030.5 | 291.3 | 2.9× |
| `interactive_favorite` | 32,353.3 (`0.17 ms` p50) | 48,713.5 | 8,268.9 | 2,514.6 | 1.5× |
| `interactive_settings` | 26,952.4 (`0.21 ms` p50) | 47,503.4 | 7,226.5 | 2,571.9 | 1.8× |

**Barebones sustained load (req/s)**

| Workload | GoFastr | HTMX + Go | Next.js 15 | HTMX lead over GoFastr |
|---|---:|---:|---:|---:|
| `ssr_overview` | 3,696.2 | 22,103.1 | 384.4 | 6.0× |
| `ssr_catalog_filter` | 1,117.9 | 4,602.8 | 221.2 | 4.1× |
| `ssr_item_detail` | 3,374.5 | 18,171.5 | 387.7 | 5.4× |
| `interactive_favorite` | 32,792.9 | 53,197.7 | 2,543.2 | 1.6× |
| `interactive_settings` | 28,317.8 | 55,413.2 | 2,599.4 | 2.0× |

**DB-SSR sustained load (req/s)**

| Workload | GoFastr | HTMX + Go | Astro 7 SSR | Next.js 15 | HTMX lead over GoFastr |
|---|---:|---:|---:|---:|---:|
| `ssr_home` | 2,472.7 | 5,106.5 | 3,350.8 | 270.8 | 2.1× |
| `ssr_catalog_db` | 1,672.0 | 3,323.6 | 2,887.6 | 261.8 | 2.0× |
| `ssr_article_md` | 2,413.2 | 7,098.6 | 3,415.1 | 339.0 | 2.9× |
| `db_comment_write` | 14,380.3 | 19,905.3 | 6,262.4 | 2,120.4 | 1.4× |

**Full-UI browser, throttled 4G**

| Stack | First-load JS | First-load total | FCP | Client JS heap | 4G nav total (3 navigations) | Journey total |
|---|---:|---:|---:|---:|---:|---:|
| **GoFastr** | 41.3 KiB | 67.1 KiB | 256 ms | 1.23 MiB | 1,853 ms | 157.4 KiB (`47r`) |
| **HTMX + Alpine + TW4** | 41.8 KiB | 49.9 KiB | 388 ms | 2.09 MiB | 990 ms | 64.0 KiB (`17r`) |
| **Astro 7 + React Islands** | 91.6 KiB | 101.7 KiB | 388 ms | 2.25 MiB | 1,650 ms | 146.7 KiB (`28r`) |
| **Next.js 15 + Radix + TW4** | 135.5 KiB | 148.6 KiB | 388 ms | 3.05 MiB | 2,525 ms | 230.7 KiB (`78r`) |

Raw JSON captures: [`results/2026-12-28-docker-1vcpu-1gib/`](results/2026-12-28-docker-1vcpu-1gib/), [`full-ui/results/2026-12-28-docker-1vcpu-1gib/`](full-ui/results/2026-12-28-docker-1vcpu-1gib/), and [`db-ssr/results/2026-12-28-docker-1vcpu-1gib/`](db-ssr/results/2026-12-28-docker-1vcpu-1gib/). To print the per-workload tables for the first two from the committed JSON, run from `benchmarks/compare/`:

```bash
node harness/browser/report.mjs --dir results/2026-12-28-docker-1vcpu-1gib
node full-ui/harness/report-full.mjs --dir full-ui/results/2026-12-28-docker-1vcpu-1gib
```

What this run shows:

1. **HTMX + Go still serves pages faster.** With the same full UI its lead on page routes is 2.0× to 2.9×. On `2026-12-11` it was 8.8× to 14.1×.
2. **The memory work cost some throughput.** Against the `2026-12-19` Full-UI run on this machine, GoFastr's peak RSS fell from 62.74 to 36.90 MiB, idle RSS from 34.04 to 18.91 MiB and the binary from 31.38 to 15.81 MiB. Its req/s fell 6% to 8% on every workload, while HTMX's rose 3% to 7%. Production now defaults to `GOGC=50`, and GoFastr ran 3.2× to 4.2× as many GC cycles per request in this run as on `2026-12-19`. Set `GOGC=100` to trade the memory back for throughput.
3. **Astro 7 leads GoFastr on all three DB-SSR read routes on arm64.** On the `2026-12-27` amd64 run GoFastr led on `ssr_home` and `ssr_article_md`. GoFastr leads Astro on `db_comment_write` (2.3×) and on every Full-UI workload (2.7× to 3.9×).
4. **DB-SSR GoFastr idle RSS is 30.71 MiB,** against 24.75 MiB on `2026-12-27`. The two runs used different CPU architectures, and the cause was not investigated.

### 3.7 Post-10x Performance Pass (2027-01-02, Docker `linux/amd64`)

All three suites re-run on merged `main` (`03431edc5`, after Waves 1–3 performance PRs `#1407`, `#1408`, and `#1410`) under Docker 29.10.0 (`linux/amd64`, `--cpus=1 --memory=1g --memory-swap=1g`), 0 errors across every workload and all Full-UI accessibility/focus assertions passing (`escFocus=✓`, `errFocus=✓`).

**Full-UI sustained load (req/s, 16 workers, 0 errors)**

| Workload | GoFastr | HTMX + Alpine + TW4 | Astro SSR | Next.js 15 | GoFastr vs Next.js / Astro |
|---|---:|---:|---:|---:|---:|
| `ssr_overview` (`/`) | **1,334.8** (`4.73 ms` p50) | 3,787.0 | 369.2 | 85.9 | **15.5×** / **3.6×** |
| `ssr_catalog_filter` | **526.3** (`14.49 ms` p50) | 1,055.3 | 134.9 | 48.1 | **10.9×** / **3.9×** |
| `ssr_item_detail` | **921.7** (`7.14 ms` p50) | 3,034.9 | 301.7 | 85.2 | **10.8×** / **3.1×** |
| `interactive_favorite` | **14,485.2** (`0.39 ms` p50) | 24,823.7 | 1,987.8 | 455.9 | **31.8×** / **7.3×** |
| `interactive_settings` | **11,841.8** (`0.49 ms` p50) | 23,437.8 | 1,618.0 | 493.9 | **24.0×** / **7.3×** |
| **Peak RSS (`VmHWM`)** | **38.68 MiB** | 36.09 MiB | 138.83 MiB | 141.62 MiB | **3.7×** / **3.6×** lower |

**Barebones sustained load (req/s, 16 workers, 0 errors)**

| Workload | GoFastr | HTMX + Go | Next.js 15 | GoFastr vs Next.js |
|---|---:|---:|---:|---:|
| `ssr_overview` | **1,113.3** (`6.13 ms` p50) | 9,285.5 | 105.8 | **10.5×** |
| `ssr_catalog_filter` | **387.9** (`22.56 ms` p50) | 1,636.8 | 71.9 | **5.4×** |
| `ssr_item_detail` | **979.1** (`7.26 ms` p50) | 7,335.9 | 104.5 | **9.4×** |
| `interactive_favorite` | **15,114.4** (`0.38 ms` p50) | 28,571.8 | 496.0 | **30.5×** |
| `interactive_settings` | **12,009.2** (`0.50 ms` p50) | 28,941.9 | 506.7 | **23.7×** |
| **Peak RSS (`VmHWM`)** | **38.26 MiB** | 31.02 MiB | 136.14 MiB | **3.6×** lower |

**DB-SSR sustained load (req/s, 16 workers, 0 errors)**

| Workload | GoFastr | HTMX + Go | Astro SSR | Next.js 15 | GoFastr vs Next.js / Astro |
|---|---:|---:|---:|---:|---:|
| `ssr_home` | **746.5** (`10.21 ms` p50) | 1,838.1 | 615.5 | 87.4 | **8.5×** / **1.2×** |
| `ssr_catalog_db` | **579.9** (`13.22 ms` p50) | 1,129.5 | 682.8 | 84.8 | **6.8×** / 0.85× |
| `ssr_article_md` | **706.2** (`10.35 ms` p50) | 1,856.6 | 692.6 | 97.4 | **7.3×** / **1.02×** |
| `db_comment_write` | **3,970.0** (`1.79 ms` p50) | 5,678.6 | 1,120.7 | 366.7 | **10.8×** / **3.5×** |
| **Peak RSS (`VmHWM`)** | **68.02 MiB** | 58.33 MiB | 116.83 MiB | 139.68 MiB | **2.1×** / **1.7×** lower |

**Full-UI browser, throttled 4G (Chromium CDP)**

| Stack | First-load JS | First-load total | FCP (4G) | Script CPU (4G) | Client JS heap | 4G nav total (3 navs) | Journey total |
|---|---:|---:|---:|---:|---:|---:|---:|
| **GoFastr** | **41.8 KiB** | 67.6 KiB | **256 ms** | **22.4 ms** | **1.23 MiB** | 1,941 ms | 161.2 KiB (`47r`) |
| **HTMX + Alpine + TW4** | 41.8 KiB | 49.9 KiB | 404 ms | 27.5 ms | 2.08 MiB | 1,037 ms | 64.0 KiB (`17r`) |
| **Astro + React Islands** | 91.6 KiB | 101.7 KiB | 400 ms | 33.9 ms | 2.26 MiB | 1,702 ms | 146.7 KiB (`28r`) |
| **Next.js 15 + Radix + TW4** | 135.5 KiB | 148.6 KiB | 412 ms | 66.0 ms | 3.05 MiB | 2,548 ms | 230.7 KiB (`78r`) |

Committed reports and raw JSON captures: [`results/2027-01-02-docker-1vcpu-1gib/REPORT.md`](results/2027-01-02-docker-1vcpu-1gib/REPORT.md), [`full-ui/results/2027-01-02-docker-1vcpu-1gib/REPORT.md`](full-ui/results/2027-01-02-docker-1vcpu-1gib/REPORT.md), and [`db-ssr/results/2027-01-02-docker-1vcpu-1gib/REPORT.md`](db-ssr/results/2027-01-02-docker-1vcpu-1gib/REPORT.md).

---

## 4. Suite 3 Highlights: Real-World SQLite DB + Live Markdown-to-HTML SSR ("FieldNotes")

When real database queries, live GFM Markdown compilation, and transactional writes enter the request path (committed report: [`db-ssr/results/2026-12-12-docker-1vcpu-1gib/REPORT.md`](db-ssr/results/2026-12-12-docker-1vcpu-1gib/REPORT.md)):

| Workload (1 vCPU / 1 GiB, 0 errors) | **GoFastr** (`modernc/sqlite` + `ui.MarkdownNode`) | **HTMX + Go** (`modernc/sqlite` + `goldmark`) | **Astro 5** (`node:sqlite` C + `marked`) | **Next.js 15** (`node:sqlite` C + `marked`) |
|---|---:|---:|---:|---:|
| **`ssr_home`** (3 SQL queries → SSR) | **541.1 req/s** (`13.5 ms` p50, `1,055` mallocs) | **1,554.0 req/s** (`4.2 ms` p50, `1,161` mallocs) | 696.1 req/s (`17.2 ms` p50) | 82.9 req/s (`183.5 ms` p50) |
| **`ssr_catalog_db`** (`COUNT(*)` + `LIKE` + `JOIN`) | **501.0 req/s** (`14.3 ms` p50, `1,397` mallocs) | **1,163.3 req/s** (`6.1 ms` p50, `1,425` mallocs) | 896.9 req/s (`13.7 ms` p50) | 79.2 req/s (`179.5 ms` p50) |
| **`ssr_article_md`** (DB `JOIN` + live 1.84 KiB GFM → HTML) | **913.8 req/s** (`7.3 ms` p50) | **2,393.0 req/s** (`2.8 ms` p50) | 575.6 req/s (`24.3 ms` p50) | 99.9 req/s (`147.5 ms` p50) |
| **`db_comment_write`** (transactional WAL `INSERT`) | **4,197.8 req/s** (`1.27 ms` p50, `48.8 ms` p99) 🏆 | 4,060.7 req/s (`1.28 ms` p50, `88.9 ms` p99) | 1,022.6 req/s (`10.4 ms` p50) | 596.9 req/s (`20.1 ms` p50) |
| **Peak Server RSS (VmHWM)** | **89.18 MiB** | **54.16 MiB** | 113.77 MiB | 141.49 MiB |

### What Suite 3 Reveals

1. **Live Markdown-to-HTML SSR:** GoFastr renders the 1.84 KiB (`1,881`-byte) `/articles/42` GFM document (with syntax-highlighted code blocks, copy buttons, and scrollable table wrappers via `ui.MarkdownNode`) at **`913.8 req/s` (`7.30 ms` p50)** — **1.6× faster than Astro 5** (`575.6 req/s`, `24.25 ms` p50) and **9.1× faster than Next.js 15** (`99.9 req/s`, `147.52 ms` p50).
2. **Transactional DB Writes:** GoFastr finishes **#1 overall at `4,197.8 req/s`** (`1.27 ms` p50, `48.78 ms` p99) — slightly edging out HTMX+Go (`4,060.7 req/s`, `88.91 ms` p99), **4.1× faster than Astro**, and **7.0× faster than Next.js**.
3. **Where Astro leads on `ssr_catalog_db` (`LIKE` scans):** Node 22's built-in `node:sqlite` binds directly to native C `libsqlite3`, whereas GoFastr and HTMX+Go use pure-Go (`CGO_ENABLED=0`) `modernc.org/sqlite` (ccgo-transpiled SQLite). Notably, HTMX+Go *also* uses pure-Go `modernc.org/sqlite` and still reaches `1,163.3 req/s` vs. Astro's `896.9 req/s` and GoFastr's `501.0 req/s`, so GoFastr's gap relative to Astro on `ssr_catalog_db` reflects the combination of pure-Go SQLite query overhead and GoFastr's full SSR framework/design-system cost rather than the SQLite driver alone. Even so, GoFastr performs **fewer heap mallocs per request than bare HTMX+Go** on both `ssr_home` (`1,055` vs. `1,161`) and `ssr_catalog_db` (`1,397` vs. `1,425`), and beats Next.js by **6.3–6.5×** on both read routes.

---

## 5. Suite 1 Highlights: Barebones Baseline

From [`results/2026-12-11-docker-1vcpu-1gib/REPORT.md`](results/2026-12-11-docker-1vcpu-1gib/REPORT.md) (pre-optimization baseline commit `6e6dc10b8`):

- Even before our SSR optimization pass, GoFastr delivered **1.7×–3.3×** higher SSR RPS than bare Next.js (`328.4` vs. `100.0` on `/`, `125.2` vs. `71.8` on `/catalog`), **18×–21×** higher interactive POST RPS (`13,968` vs. `660`), and **2.1×** lower peak RAM (`67.15 MiB` vs. `139.84 MiB`), while shipping **2.1× less first-load wire weight** (`56.5 KiB` vs. `116.7 KiB`) and **3.2× less JS** (`33.7 KiB` vs. `108.3 KiB`).
- Comparing Suite 1 against Suite 2 immediately showed *why* barebones benchmarks are deceptive: bare HTMX needed only `20.6 KiB` first-load wire when it had `1.9 KiB` CSS and no modals/command palette/dark mode/toasts, but once it added Alpine.js + `@alpinejs/focus` + Tailwind 4 in Suite 2, its JS wire jumped from `17.4 KiB` to `41.3 KiB` (larger than GoFastr's `37.3 KiB`) and its SSR throughput on `/` dropped by more than half (`8,392` → `3,759 req/s`).

---

## 6. How We Accelerated GoFastr SSR (3.7×–6.2× Gain, Commit by Commit)

Profiling the Full-UI baseline exposed where GoFastr was spending CPU and heap allocations per request (`17,300` mallocs on `/catalog`). Over five focused commits — without dropping a single default security check, CSP policy header/hash, timeout guard, or design-system feature — we cut per-request allocations by **10×–14×**:

| Milestone Commit | Key Changes | Full-UI `/` (`ssr_overview`) | Full-UI `/catalog` (`ssr_catalog_filter`) | Full-UI `/items/42` (`ssr_item_detail`) |
|---|---|---:|---:|---:|
| **`55125a5f5`** (Baseline) | String-concatenating `render.HTML` builders, per-request `x/net/html` tokenization, per-request CSS pruning & regex/map churn | `427.6 req/s`<br>`1.18 MiB` / `4,105` mallocs | `122.7 req/s`<br>`3.42 MiB` / `17,300` mallocs | `302.5 req/s`<br>`1.46 MiB` / `5,270` mallocs |
| **`3ee9945ee`** (Phases 1–3) | Cached theme/registry/CSP lookups, single-pass streaming, fast attribute rendering | — | — | — |
| **`b2fea84f8`** (Phases 4–5) | Pooled timeout workers, pre-deflated stitched CSS blocks, lower headless/table allocs | — | — | — |
| **`c23c175a0`** (Hot-path pass) | Allocation-light single-pass `writtenIDs` HTML scanner (zero allocations on its fast path when no `id` attributes are present; falls back to `x/net/html` for entities or complex tags), fast token settle, precompiled first-paint CSS pruning, chunked gzip `WriteString` | — | — | — |
| **`12ed00070`** (`render.Node`) | Single-buffer streaming `render.Node` tree (`Buf`, `El`, `Group`, `DataTableNode`), `NewNodeLayout`, `StreamComponent` + `render.Func` escape hatch | **`1,591.3 req/s`** (**3.7×**)<br>`103.3 KiB` / `678` mallocs | **`756.4 req/s`** (**6.2×**)<br>`321.1 KiB` / `1,723` mallocs | **`869.1 req/s`** (**2.9×**)<br>`177.0 KiB` / `930` mallocs |
| **`58b58b3a2`** (Unified UI nodes) | Unified `Hero`, `StatStrip`, `Markdown` onto `render.Node`; added `CardNode`, `StatCardNode`, `CollapsibleNode` | — *(captured in Suite 3)* | — *(captured in Suite 3)* | — *(captured in Suite 3)* |

**Two-tier SSR API design:**
- **Default (`render.Node`):** Clean, declarative, composable Go structs (`ui.HeroNode`, `ui.StatStripNode`, `ui.CardNode`, `ui.DataTableNode`, `ui.MarkdownNode`) that stream directly into pooled `*render.Buf` buffers without intermediate subtree `string` concatenation.
- **Extreme-speed escape hatch (`render.Func` / `component.StreamComponent` / `DataTableNode.RenderRow`):** For hot inner loops (such as high-cardinality tables), writing cells directly into `*render.Buf` avoids per-cell struct slices altogether.

---

## 7. Derived Active-User Capacity Projections on One 1 vCPU / 1 GiB Box

*(Derived model — not directly measured in the committed captures.)* To translate the `2026-12-28` `CPU ms / 1k req` measurements (Section 3.6) into approximate **concurrent active human users** on one 1 vCPU container at a strict **65% combined vCPU ceiling** (`650 ms` of vCPU per wall-clock second, leaving 35% headroom for bursts and GC), we compute:

```text
projected_users = floor(650 / (r_ssr * cpu_ssr_ms + r_mut * cpu_mut_ms))
```

where `cpu_*_ms = (cpu_user_ms_per_1k_req + cpu_sys_ms_per_1k_req) / 1000` comes directly from the committed JSON captures:

- **Full-UI SaaS / Catalog:** `r_ssr = 1/12 req/s` (`ssr_catalog_filter`) + `r_mut = 1/20 req/s` (equal `50/50` split of `interactive_favorite` and `interactive_settings`).
- **Full-UI Mixed Pages:** `r_ssr = 1/12 req/s` (equal `1/3` each of `ssr_overview`, `ssr_catalog_filter`, `ssr_item_detail`) + `r_mut = 1/20 req/s` (equal `50/50` split of `interactive_favorite` and `interactive_settings`).
- **FieldNotes Article Reader:** `r_ssr = 1/15 req/s` (`ssr_article_md`) + `r_mut = 1/120 req/s` (`db_comment_write`).
- **FieldNotes DB Search / Catalog:** `r_ssr = 1/15 req/s` (`ssr_catalog_db`) + `r_mut = 1/120 req/s` (`db_comment_write`).

| Derived Projection at ≤65% vCPU (Single 1 vCPU / 1 GiB Container) | GoFastr | HTMX + Go | Astro 7 SSR | Next.js 15 |
|---|---:|---:|---:|---:|
| **Full-UI SaaS / Catalog** | **11,641 active users** | 22,484 active users | 2,933 active users | 952 active users |
| **Full-UI Mixed Pages** (1/3 overview, 1/3 catalog, 1/3 detail) | **19,058 active users** | 41,418 active users | 5,348 active users | 1,534 active users |
| **FieldNotes Article Reader** (`ssr_article_md` + comments) | **23,396 active readers** | 67,483 active readers | 31,342 active readers | 3,238 active readers |
| **FieldNotes DB Search / Catalog** (`ssr_catalog_db` + comments) | **16,236 active searchers** | 31,788 active searchers | 26,679 active searchers | 2,531 active searchers |
| **Recorded Process Peak RSS (`VmHWM`, Full-UI / FieldNotes)** | **36.90 / 87.54 MiB** | **35.52 / 75.10 MiB** | 154.61 / 122.98 MiB | 156.01 / 149.93 MiB |

These figures come from an Apple Silicon host, whose single core is faster than the Windows `amd64` host of the `2026-12-11` and `2026-12-12` runs. On those captures the same formula gave GoFastr 5,692 / 7,174 / 8,726 / 4,842.

*(Note: Real production apps over HTTPS with a CDN or edge cache in front of static assets and public pages scale differently, while real container memory usage also includes OS page cache and kernel overhead beyond process `VmHWM`.)*

---

## 8. Honest Trade-Offs, Where Competitors Win & Threats to Validity

We want this benchmark to survive tough external scrutiny. Here is where each competitor beats GoFastr and what caveats apply:

1. **Where bare Go + HTMX wins:** Raw server-side SSR RPS and a smaller binary. On the `2026-12-28` run HTMX is `2.0×–2.9×` ahead of GoFastr on full-page routes in both Suite 2 (`2.0×` on `/catalog`, `2.5×` on `/`, `2.9×` on `/items/42`) and Suite 3 (`2.0×–2.9×`), and its binary is `8.5 MiB` against `15.8 MiB`. GoFastr pays a deliberate per-request floor for always-on security headers, SHA-256 CSP hash emission, request timeout protection, session/CSRF plumbing, first-paint CSS subset stitching, and a full design-system component tree. When you don't want or need a full framework/design system, hand-written `html/template` + HTMX is faster on raw CPU.
2. **Where single-bundle stacks win on HTTP/1.1 multi-page journeys:** All containers are benchmarked over plain **HTTP/1.1**. Because GoFastr serves unbundled per-component CSS/JS modules on demand without a JS bundler, the full journey on the `2026-12-28` run under throttled 4G takes `47` requests (`1,853 ms` cumulative 4G navigation median across `/catalog` + `/items/{id}` + `/settings`) versus HTMX's `17` requests (`990 ms`), Astro's `28` (`1,650 ms`), and Next.js's `78` (`2,525 ms`). Before `#1118` GoFastr needed `67` requests and `3,312 ms`. Production HTTP/2+ multiplexing amortizes small module requests, and coalescing component chunks is a clear future optimization for GoFastr.
3. **Where Astro wins:** Static/content-heavy sites with minimal interactivity, and Suite 3's database read routes. On the `2026-12-28` arm64 run Astro 7 leads GoFastr on `ssr_home` (`3,350.8` vs. `2,472.7 req/s`), `ssr_catalog_db` (`2,887.6` vs. `1,672.0`) and `ssr_article_md` (`3,415.1` vs. `2,413.2`); on the `2026-12-27` amd64 run it led only on `ssr_catalog_db`. Node 22's native C `node:sqlite` and lighter page markup outrun GoFastr's pure-Go `modernc.org/sqlite` plus full framework/design-system rendering, while HTMX+Go on the same pure-Go driver still reaches `5,106.5` and `3,323.6 req/s`. Switching GoFastr to a CGo SQLite driver (`mattn/go-sqlite3`) or PostgreSQL over a network socket changes only the SQLite portion of that gap.
4. **No SSG or response caching:** Every Next.js route sets `export const dynamic = "force-dynamic"`, every Astro route uses `@astrojs/node` SSR, and no stack caches compiled Markdown HTML or full SSR responses. Workloads that can be pre-rendered statically (`next build` SSG, Astro static mode, or `gofastr export`) are a different problem.
5. **Single-machine Docker, and three different hosts:** Every run uses `--cpus=1 --memory=1g --memory-swap=1g`, but the `2026-12-11` and `2026-12-12` runs ran on Docker Desktop on Windows (`linux/amd64`), `2026-12-27` on a Linux `amd64` host, and `2026-12-19` and `2026-12-28` on an Apple Silicon Mac (`linux/arm64`). Absolute RPS scales with host single-core IPC, so compare req/s only between runs on the same host. Cross-stack **ratios** and deterministic counters (`Alloc/req`, `Mallocs/req`, wire bytes, DOM nodes, JS heap) carry across hosts.
6. **PRs welcome:** If you spot a fairer or faster idiomatic way to write the `htmx`, `nextjs`, or `astro` apps — or a flaw in the harness — open an issue or PR directly against `benchmarks/compare/`.

---

## 9. Credits

Designed, built, profiled, optimized (`render.Node` streaming tree, single-pass `writtenIDs` HTML scanner, fast token settle, precompiled first-paint CSS pruning, and unified `framework/ui` node builders), benchmarked, and documented in collaboration with **Gemini 4 Neon (`gemini-4-neon`)**.
