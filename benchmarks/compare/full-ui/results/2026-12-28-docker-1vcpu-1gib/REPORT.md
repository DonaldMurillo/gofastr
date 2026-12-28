# PulseBench Full-UI Comparative Benchmark Report

- **Timestamp:** 2026-12-28T20:21:16Z
- **Runtime constraint:** 1 vCPU / 1 GiB RAM (no swap)
- **Runner:** docker
- **Host:** Darwin 27.2.0 arm64
- **Commit:** `e751a9165`

## 1. Build, Code Footprint & Server Resources (1 vCPU / 1 GiB)

| Stack | Direct npm deps | App LOC | Clean build | Artifact size | Ready probe | Idle RSS | Peak RSS (VmHWM) | End Heap |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 0 | 1311 | 10.4 s | 15.81 MiB | 1 ms | 18.91 MiB | 36.90 MiB | 3.64 MiB |
| **htmx** | 5 | 1271 | 4.8 s | 8.50 MiB | 1 ms | 12.13 MiB | 35.52 MiB | 9.25 MiB |
| **nextjs** | 15 | 1459 | 24.9 s | 58.74 MiB | 71 ms | 90.82 MiB | 156.01 MiB | 43.81 MiB |
| **astro** | 17 | 1492 | 29.4 s | 215.83 MiB | 60 ms | 95.38 MiB | 154.61 MiB | 30.05 MiB |

## 2. UI-Side First Load (`/`) — Loopback (Chromium CDP)

| Stack | Reqs | Total wire | HTML | CSS wire | JS wire | Unused CSS | Unused JS | FCP | Load | TBT | Script CPU | Layout CPU | Client JS Heap | DOM Nodes |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 13 | 67.1 KiB | 15.0 KiB | 8.8 KiB | 41.3 KiB | 40.4% | 58.8% | 40.0 ms | 39.8 ms | 0.0 ms | 7.2 ms | 10.6 ms | 1.23 MiB | 184 |
| **htmx** | 7 | 49.9 KiB | 3.3 KiB | 4.8 KiB | 41.8 KiB | 17.1% | 75.8% | 44.0 ms | 29.3 ms | 0.0 ms | 8.3 ms | 8.3 ms | 2.09 MiB | 861 |
| **nextjs** | 15 | 148.6 KiB | 6.7 KiB | 4.9 KiB | 135.5 KiB | 52.8% | 61.0% | 48.0 ms | 54.7 ms | 0.0 ms | 26.6 ms | 8.9 ms | 3.06 MiB | 161 |
| **astro** | 11 | 101.7 KiB | 4.8 KiB | 5.3 KiB | 91.6 KiB | 53.8% | 72.4% | 32.0 ms | 25.5 ms | 0.0 ms | 13.2 ms | 8.5 ms | 2.25 MiB | 129 |

## 3. UI-Side First Load (`/`) — Throttled 4G Mobile (1.6 Mbps / 150 ms RTT)

| Stack | Reqs | Total wire | HTML | CSS wire | JS wire | Unused CSS | Unused JS | FCP | Load | TBT | Script CPU | Layout CPU | Client JS Heap | DOM Nodes |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 13 | 67.1 KiB | 15.0 KiB | 8.8 KiB | 41.3 KiB | 40.4% | 58.8% | 256.0 ms | 902.0 ms | 0.0 ms | 6.8 ms | 10.2 ms | 1.23 MiB | 188 |
| **htmx** | 7 | 49.9 KiB | 3.3 KiB | 4.8 KiB | 41.8 KiB | 17.1% | 75.8% | 388.0 ms | 710.5 ms | 0.0 ms | 8.2 ms | 8.5 ms | 2.09 MiB | 861 |
| **nextjs** | 15 | 148.6 KiB | 6.7 KiB | 4.9 KiB | 135.5 KiB | 52.8% | 61.0% | 388.0 ms | 1210.1 ms | 0.0 ms | 26.4 ms | 9.2 ms | 3.05 MiB | 161 |
| **astro** | 11 | 101.7 KiB | 4.8 KiB | 5.3 KiB | 91.6 KiB | 53.8% | 72.4% | 388.0 ms | 537.1 ms | 0.0 ms | 13.0 ms | 8.7 ms | 2.25 MiB | 129 |

## 4. Rich UI Behaviors, Accessibility & Navigation Deltas (Loopback)

| Stack | Theme toggle | Cmd Palette | `/` → `/catalog` | Confirm Modal + Toast | `/catalog` → `/items/{id}` | Tabs (ArrowRight) + Disclosure + Copy | Settings Invalid Focus | Shell kept? | Journey Total (Loopback) | Journey Total (4G Load) |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 0r (39ms) | 13.7 KiB (195ms) | 38.9 KiB (10r, 201ms) | escFocus=✓, toast=✓ | 14.9 KiB (5r, 199ms) | 0r (203ms) | ✓ | yes | 157.4 KiB (47r) | 157.4 KiB (nav 1853ms) |
| **htmx** | 0r (31ms) | — (190ms) | 2.6 KiB (1r, 160ms) | escFocus=✓, toast=✓ | 1.6 KiB (1r, 159ms) | 0r (202ms) | ✓ | yes | 64.0 KiB (17r) | 64.0 KiB (nav 990ms) |
| **nextjs** | 0r (30ms) | — (156ms) | 19.6 KiB (15r, 173ms) | escFocus=✓, toast=✓ | 10.6 KiB (5r, 188ms) | 0r (203ms) | ✓ | yes | 227.1 KiB (71r) | 230.7 KiB (nav 2525ms) |
| **astro** | 0r (37ms) | — (155ms) | 8.6 KiB (2r, 187ms) | escFocus=✓, toast=✓ | 10.0 KiB (2r, 278ms) | 0r (283ms) | ✓ | yes | 146.7 KiB (24r) | 146.7 KiB (nav 1650ms) |

## 4a. Navigation Phases (Painted / Behaviours / Quiet) — Loopback

| Stack | Step | Painted | Behaviours | Quiet | Reqs (pre-paint / total) | CSS reqs | Wire |
|---|---|---:|---:|---:|---:|---:|---:|
| **gofastr** | `/` → `/catalog` | 66 ms | 67 ms | 201 ms | 10 / 10 | 0 | 38.9 KiB |
| **gofastr** | `/catalog` → `/items/{id}` | 65 ms | 66 ms | 199 ms | 5 / 5 | 0 | 14.9 KiB |
| **gofastr** | `→ /settings` | 60 ms | 61 ms | 193 ms | 2 / 2 | 0 | 3.5 KiB |
| **htmx** | `/` → `/catalog` | 24 ms | 25 ms | 160 ms | 1 / 1 | 0 | 2.6 KiB |
| **htmx** | `/catalog` → `/items/{id}` | 28 ms | 29 ms | 159 ms | 1 / 1 | 0 | 1.6 KiB |
| **htmx** | `→ /settings` | 28 ms | 28 ms | 159 ms | 1 / 1 | 0 | 1.2 KiB |
| **nextjs** | `/` → `/catalog` | 38 ms | 39 ms | 173 ms | 7 / 15 | 0 | 19.6 KiB |
| **nextjs** | `/catalog` → `/items/{id}` | 52 ms | 53 ms | 188 ms | 5 / 5 | 0 | 10.6 KiB |
| **nextjs** | `→ /settings` | 60 ms | 61 ms | 193 ms | 3 / 3 | 0 | 4.8 KiB |
| **astro** | `/` → `/catalog` | 52 ms | 53 ms | 187 ms | 2 / 2 | 0 | 8.6 KiB |
| **astro** | `/catalog` → `/items/{id}` | 144 ms | 145 ms | 278 ms | 2 / 2 | 0 | 10.0 KiB |
| **astro** | `→ /settings` | 45 ms | 46 ms | 179 ms | 2 / 2 | 0 | 6.8 KiB |

## 4b. Navigation Phases (Painted / Behaviours / Quiet) — Throttled 4G

| Stack | Step | Painted | Behaviours | Quiet | Reqs (pre-paint / total) | CSS reqs | Wire |
|---|---|---:|---:|---:|---:|---:|---:|
| **gofastr** | `/` → `/catalog` | 444 ms | 708 ms | 933 ms | 3 / 10 | 0 | 38.9 KiB |
| **gofastr** | `/catalog` → `/items/{id}` | 242 ms | 435 ms | 566 ms | 2 / 5 | 0 | 14.9 KiB |
| **gofastr** | `→ /settings` | 227 ms | 228 ms | 362 ms | 2 / 2 | 0 | 3.5 KiB |
| **htmx** | `/` → `/catalog` | 192 ms | 192 ms | 326 ms | 1 / 1 | 0 | 2.6 KiB |
| **htmx** | `/catalog` → `/items/{id}` | 191 ms | 191 ms | 327 ms | 1 / 1 | 0 | 1.6 KiB |
| **htmx** | `→ /settings` | 194 ms | 195 ms | 329 ms | 1 / 1 | 0 | 1.2 KiB |
| **nextjs** | `/` → `/catalog` | 371 ms | 372 ms | 1006 ms | 2 / 15 | 0 | 19.6 KiB |
| **nextjs** | `/catalog` → `/items/{id}` | 569 ms | 569 ms | 839 ms | 4 / 5 | 0 | 10.6 KiB |
| **nextjs** | `→ /settings` | 547 ms | 548 ms | 682 ms | 3 / 3 | 0 | 4.8 KiB |
| **astro** | `/` → `/catalog` | 208 ms | 379 ms | 514 ms | 2 / 3 | 0 | 8.6 KiB |
| **astro** | `/catalog` → `/items/{id}` | 310 ms | 500 ms | 634 ms | 2 / 3 | 0 | 10.0 KiB |
| **astro** | `→ /settings` | 227 ms | 378 ms | 511 ms | 2 / 3 | 0 | 6.8 KiB |

## 5. Sustained Constrained Server Load (1 vCPU / 1 GiB)

### Workload: `ssr_overview`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | ΔGC | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 4585.6 | 1.38 ms | 6.24 ms | 56.56 ms | 13.9 KiB | 216.4 ms | 90.7 KiB | 682 | 1480 | 33.36 MiB | 0 |
| **htmx** | 11367.9 | 0.63 ms | 1.67 ms | 45.17 ms | 3.1 KiB | 87.8 ms | 52.1 KiB | 162 | 921 | 35.52 MiB | 0 |
| **nextjs** | 317.8 | 44.23 ms | 85.75 ms | 92.77 ms | 6.3 KiB | 3163.1 ms | — | — | — | 142.81 MiB | 0 |
| **astro** | 1688.0 | 5.66 ms | 36.26 ms | 48.58 ms | 4.6 KiB | 591.8 ms | — | — | — | 142.39 MiB | 0 |

### Workload: `ssr_catalog_filter`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | ΔGC | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 1520.8 | 4.41 ms | 58.88 ms | 69.52 ms | 20.1 KiB | 649.7 ms | 379.3 KiB | 2307 | 1542 | 36.90 MiB | 0 |
| **htmx** | 2977.6 | 2.60 ms | 42.41 ms | 60.02 ms | 4.3 KiB | 334.4 ms | 253.5 KiB | 2483 | 1148 | 35.52 MiB | 0 |
| **nextjs** | 125.4 | 119.01 ms | 195.23 ms | 215.99 ms | 15.0 KiB | 7950.2 ms | — | — | — | 149.02 MiB | 0 |
| **astro** | 386.5 | 28.54 ms | 72.31 ms | 87.45 ms | 6.1 KiB | 2581.4 ms | — | — | — | 154.00 MiB | 0 |

### Workload: `ssr_item_detail`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | ΔGC | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 3274.2 | 1.96 ms | 12.97 ms | 60.09 ms | 16.3 KiB | 300.8 ms | 137.0 KiB | 938 | 1396 | 36.90 MiB | 0 |
| **htmx** | 9472.4 | 0.76 ms | 1.98 ms | 48.63 ms | 3.4 KiB | 105.3 ms | 57.3 KiB | 364 | 836 | 35.52 MiB | 0 |
| **nextjs** | 291.3 | 52.31 ms | 91.53 ms | 111.75 ms | 7.0 KiB | 3426.2 ms | — | — | — | 156.01 MiB | 0 |
| **astro** | 1030.5 | 10.25 ms | 41.13 ms | 49.29 ms | 5.4 KiB | 968.8 ms | — | — | — | 155.20 MiB | 0 |

### Workload: `interactive_favorite`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | ΔGC | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 32353.3 | 0.17 ms | 0.92 ms | 1.60 ms | 28 B | 30.7 ms | 8.6 KiB | 90 | 1496 | 36.90 MiB | 0 |
| **htmx** | 48713.5 | 0.15 ms | 0.56 ms | 0.91 ms | 230 B | 20.5 ms | 2.8 KiB | 27 | 307 | 35.52 MiB | 0 |
| **nextjs** | 2514.6 | 4.51 ms | 15.33 ms | 46.35 ms | 27 B | 397.0 ms | — | — | — | 156.01 MiB | 0 |
| **astro** | 8268.9 | 1.14 ms | 2.51 ms | 31.29 ms | 27 B | 120.6 ms | — | — | — | 155.32 MiB | 0 |

### Workload: `interactive_settings`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | ΔGC | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 26952.4 | 0.21 ms | 1.07 ms | 1.97 ms | 34 B | 36.9 ms | 11.4 KiB | 140 | 1642 | 36.90 MiB | 0 |
| **htmx** | 47503.4 | 0.15 ms | 0.67 ms | 1.03 ms | 141 B | 21.1 ms | 4.8 KiB | 46 | 541 | 35.52 MiB | 0 |
| **nextjs** | 2571.9 | 4.47 ms | 15.21 ms | 46.24 ms | 63 B | 388.1 ms | — | — | — | 156.01 MiB | 0 |
| **astro** | 7226.5 | 1.46 ms | 2.84 ms | 31.34 ms | 63 B | 138.0 ms | — | — | — | 154.61 MiB | 0 |

