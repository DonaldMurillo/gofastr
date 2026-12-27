# PulseBench Full-UI Comparative Benchmark Report

- **Timestamp:** 2026-12-27T01:46:23Z
- **Runtime constraint:** 1 vCPU / 1 GiB RAM (no swap)
- **Runner:** docker
- **Host:** Linux 6.18.65 x86_64
- **Commit:** `0feb2922a`

## 1. Build, Code Footprint & Server Resources (1 vCPU / 1 GiB)

| Stack | Direct npm deps | App LOC | Clean build | Artifact size | Ready probe | Idle RSS | Peak RSS (VmHWM) | End Heap |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 0 | 1311 | 40.5 s | 17.27 MiB | 2 ms | 20.44 MiB | 38.74 MiB | 4.00 MiB |
| **htmx** | 5 | 1271 | 17.2 s | 9.07 MiB | 2 ms | 9.49 MiB | 33.14 MiB | 8.24 MiB |
| **nextjs** | 15 | 1459 | 55.7 s | 58.99 MiB | 70 ms | 90.99 MiB | 143.68 MiB | 42.80 MiB |
| **astro** | 17 | 1492 | 50.2 s | 220.96 MiB | 278 ms | 93.76 MiB | 136.95 MiB | 29.55 MiB |

## 2. UI-Side First Load (`/`) — Loopback (Chromium CDP)

| Stack | Reqs | Total wire | HTML | CSS wire | JS wire | Unused CSS | Unused JS | FCP | Load | TBT | Script CPU | Layout CPU | Client JS Heap | DOM Nodes |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 13 | 67.2 KiB | 15.0 KiB | 8.8 KiB | 41.4 KiB | 40.4% | 59.1% | 88.0 ms | 102.8 ms | 0.0 ms | 20.9 ms | 14.5 ms | 1.23 MiB | 184 |
| **htmx** | 7 | 49.9 KiB | 3.3 KiB | 4.8 KiB | 41.8 KiB | 17.1% | 75.8% | 96.0 ms | 92.8 ms | 0.0 ms | 27.3 ms | 11.7 ms | 2.10 MiB | 861 |
| **nextjs** | 15 | 148.6 KiB | 6.7 KiB | 4.9 KiB | 135.5 KiB | 52.8% | 60.9% | 96.0 ms | 135.8 ms | 0.0 ms | 64.0 ms | 22.7 ms | 3.05 MiB | 161 |
| **astro** | 11 | 101.7 KiB | 4.8 KiB | 5.3 KiB | 91.6 KiB | 53.8% | 72.4% | 88.0 ms | 65.5 ms | 0.0 ms | 35.6 ms | 14.3 ms | 2.26 MiB | 129 |

## 3. UI-Side First Load (`/`) — Throttled 4G Mobile (1.6 Mbps / 150 ms RTT)

| Stack | Reqs | Total wire | HTML | CSS wire | JS wire | Unused CSS | Unused JS | FCP | Load | TBT | Script CPU | Layout CPU | Client JS Heap | DOM Nodes |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 13 | 67.2 KiB | 15.0 KiB | 8.8 KiB | 41.4 KiB | 40.4% | 59.1% | 260.0 ms | 894.8 ms | 0.0 ms | 18.6 ms | 15.0 ms | 1.23 MiB | 187 |
| **htmx** | 7 | 49.9 KiB | 3.3 KiB | 4.8 KiB | 41.8 KiB | 17.1% | 75.8% | 408.0 ms | 725.4 ms | 0.0 ms | 28.9 ms | 13.0 ms | 2.09 MiB | 861 |
| **nextjs** | 15 | 148.6 KiB | 6.7 KiB | 4.9 KiB | 135.5 KiB | 52.8% | 61.0% | 408.0 ms | 1248.1 ms | 2.0 ms | 67.7 ms | 11.2 ms | 3.05 MiB | 161 |
| **astro** | 11 | 101.7 KiB | 4.8 KiB | 5.3 KiB | 91.6 KiB | 53.8% | 72.4% | 384.0 ms | 533.8 ms | 0.0 ms | 36.1 ms | 12.0 ms | 2.26 MiB | 129 |

## 4. Rich UI Behaviors, Accessibility & Navigation Deltas (Loopback)

| Stack | Theme toggle | Cmd Palette | `/` → `/catalog` | Confirm Modal + Toast | `/catalog` → `/items/{id}` | Tabs (ArrowRight) + Disclosure + Copy | Settings Invalid Focus | Shell kept? | Journey Total (Loopback) | Journey Total (4G Load) |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 0r (64ms) | 13.7 KiB (249ms) | 40.0 KiB (10r, 216ms) | escFocus=✓, toast=✓ | 14.9 KiB (5r, 229ms) | 0r (244ms) | ✓ | yes | 158.6 KiB (47r) | 158.6 KiB (nav 1926ms) |
| **htmx** | 0r (60ms) | — (220ms) | 2.6 KiB (1r, 194ms) | escFocus=✓, toast=✓ | 1.6 KiB (1r, 183ms) | 0r (244ms) | ✓ | yes | 64.0 KiB (17r) | 64.0 KiB (nav 1042ms) |
| **nextjs** | 0r (58ms) | — (200ms) | 19.6 KiB (15r, 244ms) | escFocus=✓, toast=✓ | 10.6 KiB (5r, 222ms) | 0r (247ms) | ✓ | yes | 230.7 KiB (78r) | 230.7 KiB (nav 2551ms) |
| **astro** | 0r (59ms) | — (191ms) | 8.6 KiB (2r, 223ms) | escFocus=✓, toast=✓ | 10.0 KiB (2r, 316ms) | 0r (331ms) | ✓ | yes | 146.7 KiB (24r) | 146.7 KiB (nav 1703ms) |

## 4a. Navigation Phases (Painted / Behaviours / Quiet) — Loopback

| Stack | Step | Painted | Behaviours | Quiet | Reqs (pre-paint / total) | CSS reqs | Wire |
|---|---|---:|---:|---:|---:|---:|---:|
| **gofastr** | `/` → `/catalog` | 82 ms | 87 ms | 216 ms | 8 / 10 | 0 | 40.0 KiB |
| **gofastr** | `/catalog` → `/items/{id}` | 99 ms | 100 ms | 229 ms | 5 / 5 | 0 | 14.9 KiB |
| **gofastr** | `→ /settings` | 78 ms | 81 ms | 209 ms | 2 / 2 | 0 | 3.5 KiB |
| **htmx** | `/` → `/catalog` | 63 ms | 66 ms | 194 ms | 1 / 1 | 0 | 2.6 KiB |
| **htmx** | `/catalog` → `/items/{id}` | 52 ms | 53 ms | 183 ms | 1 / 1 | 0 | 1.6 KiB |
| **htmx** | `→ /settings` | 50 ms | 51 ms | 181 ms | 1 / 1 | 0 | 1.2 KiB |
| **nextjs** | `/` → `/catalog` | 82 ms | 89 ms | 244 ms | 2 / 15 | 0 | 19.6 KiB |
| **nextjs** | `/catalog` → `/items/{id}` | 88 ms | 92 ms | 222 ms | 4 / 5 | 0 | 10.6 KiB |
| **nextjs** | `→ /settings` | 81 ms | 84 ms | 213 ms | 3 / 3 | 0 | 4.8 KiB |
| **astro** | `/` → `/catalog` | 89 ms | 93 ms | 223 ms | 2 / 2 | 0 | 8.6 KiB |
| **astro** | `/catalog` → `/items/{id}` | 187 ms | 190 ms | 316 ms | 2 / 2 | 0 | 10.0 KiB |
| **astro** | `→ /settings` | 63 ms | 66 ms | 195 ms | 2 / 2 | 0 | 6.8 KiB |

## 4b. Navigation Phases (Painted / Behaviours / Quiet) — Throttled 4G

| Stack | Step | Painted | Behaviours | Quiet | Reqs (pre-paint / total) | CSS reqs | Wire |
|---|---|---:|---:|---:|---:|---:|---:|
| **gofastr** | `/` → `/catalog` | 476 ms | 708 ms | 963 ms | 3 / 10 | 0 | 40.0 KiB |
| **gofastr** | `/catalog` → `/items/{id}` | 269 ms | 461 ms | 591 ms | 2 / 5 | 0 | 14.9 KiB |
| **gofastr** | `→ /settings` | 249 ms | 250 ms | 378 ms | 2 / 2 | 0 | 3.5 KiB |
| **htmx** | `/` → `/catalog` | 222 ms | 224 ms | 354 ms | 1 / 1 | 0 | 2.6 KiB |
| **htmx** | `/catalog` → `/items/{id}` | 212 ms | 213 ms | 343 ms | 1 / 1 | 0 | 1.6 KiB |
| **htmx** | `→ /settings` | 216 ms | 218 ms | 347 ms | 1 / 1 | 0 | 1.2 KiB |
| **nextjs** | `/` → `/catalog` | 404 ms | 406 ms | 1016 ms | 2 / 15 | 0 | 19.6 KiB |
| **nextjs** | `/catalog` → `/items/{id}` | 566 ms | 568 ms | 848 ms | 4 / 5 | 0 | 10.6 KiB |
| **nextjs** | `→ /settings` | 549 ms | 551 ms | 677 ms | 3 / 3 | 0 | 4.8 KiB |
| **astro** | `/` → `/catalog` | 242 ms | 400 ms | 530 ms | 2 / 3 | 0 | 8.6 KiB |
| **astro** | `/catalog` → `/items/{id}` | 383 ms | 536 ms | 666 ms | 2 / 3 | 0 | 10.0 KiB |
| **astro** | `→ /settings` | 242 ms | 381 ms | 510 ms | 2 / 3 | 0 | 6.8 KiB |

## 5. Sustained Constrained Server Load (1 vCPU / 1 GiB)

### Workload: `ssr_overview`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | ΔGC | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 1408.1 | 4.59 ms | 59.07 ms | 70.02 ms | 13.9 KiB | 709.7 ms | 93.2 KiB | 686 | 446 | 33.76 MiB | 0 |
| **htmx** | 3910.8 | 1.80 ms | 8.12 ms | 53.95 ms | 3.1 KiB | 255.2 ms | 53.1 KiB | 162 | 332 | 32.34 MiB | 0 |
| **nextjs** | 95.5 | 157.50 ms | 252.94 ms | 326.50 ms | 6.3 KiB | 10444.4 ms | — | — | — | 131.64 MiB | 0 |
| **astro** | 391.5 | 32.45 ms | 81.01 ms | 95.32 ms | 4.6 KiB | 2550.1 ms | — | — | — | 134.35 MiB | 0 |

### Workload: `ssr_catalog_filter`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | ΔGC | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 571.0 | 13.08 ms | 83.93 ms | 100.10 ms | 20.0 KiB | 1750.8 ms | 383.0 KiB | 2230 | 564 | 38.74 MiB | 0 |
| **htmx** | 1066.2 | 7.25 ms | 63.04 ms | 71.88 ms | 4.3 KiB | 936.1 ms | 260.5 KiB | 2483 | 419 | 32.34 MiB | 0 |
| **nextjs** | 51.3 | 303.62 ms | 437.74 ms | 509.01 ms | 15.0 KiB | 19490.3 ms | — | — | — | 140.44 MiB | 0 |
| **astro** | 144.9 | 102.93 ms | 154.63 ms | 166.01 ms | 6.1 KiB | 6878.7 ms | — | — | — | 135.02 MiB | 0 |

### Workload: `ssr_item_detail`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | ΔGC | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 1010.4 | 7.12 ms | 65.68 ms | 77.57 ms | 16.3 KiB | 990.2 ms | 140.5 KiB | 939 | 438 | 38.74 MiB | 0 |
| **htmx** | 3385.8 | 2.11 ms | 10.52 ms | 55.16 ms | 3.4 KiB | 295.2 ms | 57.2 KiB | 364 | 300 | 33.14 MiB | 0 |
| **nextjs** | 93.1 | 163.79 ms | 248.69 ms | 263.46 ms | 7.0 KiB | 10749.7 ms | — | — | — | 143.68 MiB | 0 |
| **astro** | 297.8 | 46.39 ms | 89.54 ms | 107.07 ms | 5.4 KiB | 3363.9 ms | — | — | — | 136.95 MiB | 0 |

### Workload: `interactive_favorite`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | ΔGC | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 16188.3 | 0.35 ms | 2.21 ms | 15.27 ms | 28 B | 61.6 ms | 8.6 KiB | 90 | 643 | 38.74 MiB | 0 |
| **htmx** | 26398.1 | 0.30 ms | 1.27 ms | 3.43 ms | 230 B | 37.7 ms | 2.9 KiB | 27 | 152 | 33.14 MiB | 0 |
| **nextjs** | 481.2 | 27.68 ms | 70.03 ms | 93.35 ms | 27 B | 2077.2 ms | — | — | — | 143.68 MiB | 0 |
| **astro** | 2074.5 | 5.65 ms | 19.15 ms | 48.26 ms | 27 B | 479.3 ms | — | — | — | 136.95 MiB | 0 |

### Workload: `interactive_settings`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | ΔGC | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 13526.7 | 0.43 ms | 2.56 ms | 36.44 ms | 34 B | 73.6 ms | 11.4 KiB | 140 | 717 | 38.74 MiB | 0 |
| **htmx** | 25511.3 | 0.33 ms | 1.50 ms | 4.02 ms | 141 B | 39.0 ms | 5.1 KiB | 46 | 284 | 33.14 MiB | 0 |
| **nextjs** | 518.6 | 26.17 ms | 61.25 ms | 91.52 ms | 63 B | 1930.3 ms | — | — | — | 143.68 MiB | 0 |
| **astro** | 1845.3 | 6.28 ms | 22.12 ms | 52.13 ms | 63 B | 537.4 ms | — | — | — | 136.95 MiB | 0 |

