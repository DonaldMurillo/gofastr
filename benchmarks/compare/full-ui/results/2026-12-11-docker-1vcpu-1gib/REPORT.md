# PulseBench Full-UI Comparative Benchmark Report

- **Timestamp:** 2026-12-11T16:59:04Z
- **Runtime constraint:** 1 vCPU / 1 GiB RAM (no swap)
- **Runner:** docker (29.7.2 (linux/x86_64))
- **Host:** Windows/10.0.19045.0
- **Commit:** `6e6dc10b8`

## 1. Build, Code Footprint & Server Resources (1 vCPU / 1 GiB)

| Stack | Direct npm deps | App LOC | Clean build | Artifact size | Ready probe | Idle RSS | Peak RSS (VmHWM) | End Heap |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 0 | 917 | 42.2 s | 33.04 MiB | 8 ms | 31.75 MiB | 68.52 MiB | 4.97 MiB |
| **htmx** | 5 | 1161 | 19.6 s | 9.05 MiB | 3 ms | 9.38 MiB | 40.29 MiB | 9.39 MiB |
| **nextjs** | 15 | 1303 | 57.1 s | 58.98 MiB | 130 ms | 91.66 MiB | 141.13 MiB | 36.38 MiB |
| **astro** | 17 | 1241 | 44.7 s | 207.39 MiB | 23 ms | 84.75 MiB | 132.21 MiB | 21.20 MiB |

## 2. UI-Side First Load (`/`) — Loopback (Chromium CDP)

| Stack | Reqs | Total wire | HTML | CSS wire | JS wire | Unused CSS | Unused JS | FCP | Load | TBT | Script CPU | Layout CPU | Client JS Heap | DOM Nodes |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 13 | 62.1 KiB | 14.8 KiB | 8.1 KiB | 37.3 KiB | 41.8% | 58.9% | 116.0 ms | 125.0 ms | 0.0 ms | 17.6 ms | 37.2 ms | 1.18 MiB | 200 |
| **htmx** | 6 | 49.4 KiB | 3.4 KiB | 4.8 KiB | 41.3 KiB | 17.1% | 75.7% | 100.0 ms | 100.6 ms | 0.0 ms | 27.2 ms | 39.0 ms | 2.09 MiB | 862 |
| **nextjs** | 15 | 148.6 KiB | 6.7 KiB | 4.9 KiB | 135.5 KiB | 52.8% | 60.9% | 72.0 ms | 111.5 ms | 0.0 ms | 51.6 ms | 31.1 ms | 3.05 MiB | 161 |
| **astro** | 11 | 103.7 KiB | 4.3 KiB | 5.0 KiB | 94.3 KiB | 53.8% | 71.7% | 52.0 ms | 71.1 ms | 0.0 ms | 27.9 ms | 34.2 ms | 2.19 MiB | 203 |

## 3. UI-Side First Load (`/`) — Throttled 4G Mobile (1.6 Mbps / 150 ms RTT)

| Stack | Reqs | Total wire | HTML | CSS wire | JS wire | Unused CSS | Unused JS | FCP | Load | TBT | Script CPU | Layout CPU | Client JS Heap | DOM Nodes |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 13 | 62.1 KiB | 14.8 KiB | 8.1 KiB | 37.3 KiB | 41.8% | 58.9% | 292.0 ms | 949.4 ms | 0.0 ms | 14.1 ms | 39.4 ms | 1.18 MiB | 202 |
| **htmx** | 6 | 49.4 KiB | 3.4 KiB | 4.8 KiB | 41.3 KiB | 17.1% | 75.7% | 520.0 ms | 625.4 ms | 0.0 ms | 22.0 ms | 31.5 ms | 2.08 MiB | 862 |
| **nextjs** | 15 | 148.6 KiB | 6.7 KiB | 4.9 KiB | 135.5 KiB | 52.8% | 61.0% | 424.0 ms | 1237.6 ms | 0.0 ms | 56.5 ms | 28.2 ms | 3.04 MiB | 161 |
| **astro** | 11 | 103.7 KiB | 4.3 KiB | 5.0 KiB | 94.3 KiB | 53.8% | 71.7% | 384.0 ms | 534.4 ms | 0.0 ms | 24.5 ms | 26.6 ms | 2.20 MiB | 203 |

## 4. Rich UI Behaviors, Accessibility & Navigation Deltas (Loopback)

| Stack | Theme toggle | Cmd Palette | `/` → `/catalog` | Confirm Modal + Toast | `/catalog` → `/items/{id}` | Tabs (ArrowRight) + Disclosure + Copy | Settings Invalid Focus | Shell kept? | Journey Total (Loopback) | Journey Total (4G Load) |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 0r (47ms) | 11.3 KiB (236ms) | 40.8 KiB (17r, 263ms) | escFocus=✓, toast=✓ | 19.3 KiB (10r, 216ms) | 0r (181ms) | ✓ | yes | 164.7 KiB (67r) | 164.7 KiB (nav 3305ms) |
| **htmx** | 0r (47ms) | — (213ms) | 2.6 KiB (1r, 217ms) | escFocus=✓, toast=✓ | 1.6 KiB (1r, 186ms) | 0r (183ms) | ✓ | yes | 63.7 KiB (17r) | 63.7 KiB (nav 1069ms) |
| **nextjs** | 0r (40ms) | — (193ms) | 19.6 KiB (15r, 263ms) | escFocus=✓, toast=✓ | 10.6 KiB (5r, 231ms) | 0r (168ms) | ✓ | yes | 230.7 KiB (79r) | 230.7 KiB (nav 3008ms) |
| **astro** | 0r (41ms) | — (196ms) | 8.2 KiB (2r, 215ms) | escFocus=✓, toast=✓ | 9.8 KiB (2r, 386ms) | 0r (278ms) | ✓ | yes | 146.2 KiB (25r) | 146.2 KiB (nav 1774ms) |

## 5. Sustained Constrained Server Load (1 vCPU / 1 GiB)

### Workload: `ssr_overview`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | ΔGC | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 427.6 | 17.88 ms | 101.27 ms | 168.93 ms | 13.7 KiB | 2342.5 ms | 1.18 MiB | 4105 | 383 | 68.48 MiB | 0 |
| **htmx** | 3759.2 | 1.91 ms | 9.20 ms | 53.33 ms | 3.2 KiB | 265.6 ms | 53.3 KiB | 162 | 334 | 40.29 MiB | 0 |
| **nextjs** | 114.4 | 131.49 ms | 189.29 ms | 209.27 ms | 6.3 KiB | 8736.4 ms | — | — | — | 130.79 MiB | 0 |
| **astro** | 510.4 | 23.91 ms | 70.22 ms | 103.45 ms | 4.1 KiB | 1953.1 ms | — | — | — | 122.37 MiB | 0 |

### Workload: `ssr_catalog_filter`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | ΔGC | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 122.7 | 102.93 ms | 307.56 ms | 479.50 ms | 17.6 KiB | 8152.6 ms | 3.42 MiB | 17300 | 300 | 68.52 MiB | 0 |
| **htmx** | 1469.9 | 5.39 ms | 56.93 ms | 63.12 ms | 4.4 KiB | 679.9 ms | 258.9 KiB | 2483 | 609 | 40.29 MiB | 0 |
| **nextjs** | 47.0 | 295.42 ms | 622.39 ms | 805.33 ms | 15.0 KiB | 21296.3 ms | — | — | — | 138.29 MiB | 0 |
| **astro** | 128.3 | 120.41 ms | 175.19 ms | 193.23 ms | 5.6 KiB | 7776.7 ms | — | — | — | 130.63 MiB | 0 |

### Workload: `ssr_item_detail`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | ΔGC | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 302.5 | 36.10 ms | 123.82 ms | 192.87 ms | 15.1 KiB | 3289.6 ms | 1.46 MiB | 5270 | 328 | 68.52 MiB | 0 |
| **htmx** | 4273.5 | 1.76 ms | 5.72 ms | 53.10 ms | 3.5 KiB | 233.9 ms | 58.4 KiB | 364 | 422 | 40.29 MiB | 0 |
| **nextjs** | 103.7 | 147.88 ms | 211.45 ms | 244.86 ms | 7.0 KiB | 9639.0 ms | — | — | — | 140.70 MiB | 0 |
| **astro** | 327.9 | 42.27 ms | 87.90 ms | 117.20 ms | 4.9 KiB | 3050.9 ms | — | — | — | 132.21 MiB | 0 |

### Workload: `interactive_favorite`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | ΔGC | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 14811.1 | 0.49 ms | 2.00 ms | 21.05 ms | 28 B | 67.4 ms | 8.8 KiB | 96 | 187 | 68.52 MiB | 0 |
| **htmx** | 17986.5 | 0.42 ms | 1.86 ms | 9.78 ms | 230 B | 54.9 ms | 2.9 KiB | 27 | 98 | 40.29 MiB | 0 |
| **nextjs** | 747.0 | 15.80 ms | 50.53 ms | 72.78 ms | 27 B | 1338.3 ms | — | — | — | 140.70 MiB | 0 |
| **astro** | 3165.3 | 3.69 ms | 11.13 ms | 31.01 ms | 27 B | 316.2 ms | — | — | — | 132.21 MiB | 0 |

### Workload: `interactive_settings`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | ΔGC | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 17910.0 | 0.42 ms | 1.77 ms | 7.94 ms | 34 B | 55.7 ms | 9.2 KiB | 94 | 238 | 68.52 MiB | 0 |
| **htmx** | 19466.4 | 0.39 ms | 1.66 ms | 8.35 ms | 141 B | 50.4 ms | 5.0 KiB | 45 | 207 | 40.29 MiB | 0 |
| **nextjs** | 675.8 | 17.15 ms | 55.47 ms | 77.44 ms | 63 B | 1481.1 ms | — | — | — | 141.13 MiB | 0 |
| **astro** | 2552.9 | 4.46 ms | 15.71 ms | 35.63 ms | 63 B | 391.2 ms | — | — | — | 132.21 MiB | 0 |

