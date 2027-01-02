# PulseBench Full-UI Comparative Benchmark Report

- **Timestamp:** 2027-01-02T15:21:59Z
- **Runtime constraint:** 1 vCPU / 1 GiB RAM (no swap)
- **Runner:** docker
- **Host:** Linux 6.18.65 x86_64
- **Commit:** `03431edc5`

## 1. Build, Code Footprint & Server Resources (1 vCPU / 1 GiB)

| Stack | Direct npm deps | App LOC | Clean build | Artifact size | Ready probe | Idle RSS | Peak RSS (VmHWM) | End Heap |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 0 | 1311 | 38.3 s | 17.30 MiB | 3 ms | 20.09 MiB | 38.68 MiB | 5.16 MiB |
| **htmx** | 5 | 1271 | 17.2 s | 9.07 MiB | 2 ms | 9.34 MiB | 36.09 MiB | 5.29 MiB |
| **nextjs** | 15 | 1459 | 56.9 s | 59.00 MiB | 159 ms | 92.56 MiB | 141.62 MiB | 37.09 MiB |
| **astro** | 17 | 1492 | 50.7 s | 220.92 MiB | 23 ms | 93.36 MiB | 138.83 MiB | 31.28 MiB |

## 2. UI-Side First Load (`/`) — Loopback (Chromium CDP)

| Stack | Reqs | Total wire | HTML | CSS wire | JS wire | Unused CSS | Unused JS | FCP | Load | TBT | Script CPU | Layout CPU | Client JS Heap | DOM Nodes |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 13 | 67.6 KiB | 15.0 KiB | 8.8 KiB | 41.8 KiB | 40.4% | 58.7% | 88.0 ms | 116.8 ms | 0.0 ms | 18.9 ms | 14.6 ms | 1.23 MiB | 184 |
| **htmx** | 7 | 49.9 KiB | 3.3 KiB | 4.8 KiB | 41.8 KiB | 17.1% | 75.8% | 80.0 ms | 89.3 ms | 0.0 ms | 30.1 ms | 14.3 ms | 2.08 MiB | 861 |
| **nextjs** | 15 | 148.6 KiB | 6.7 KiB | 4.9 KiB | 135.5 KiB | 52.8% | 60.9% | 120.0 ms | 149.5 ms | 0.0 ms | 64.0 ms | 12.2 ms | 3.05 MiB | 161 |
| **astro** | 11 | 101.7 KiB | 4.8 KiB | 5.3 KiB | 91.6 KiB | 53.8% | 72.4% | 56.0 ms | 65.7 ms | 0.0 ms | 36.3 ms | 14.9 ms | 2.26 MiB | 129 |

## 3. UI-Side First Load (`/`) — Throttled 4G Mobile (1.6 Mbps / 150 ms RTT)

| Stack | Reqs | Total wire | HTML | CSS wire | JS wire | Unused CSS | Unused JS | FCP | Load | TBT | Script CPU | Layout CPU | Client JS Heap | DOM Nodes |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 13 | 67.6 KiB | 15.0 KiB | 8.8 KiB | 41.8 KiB | 40.4% | 58.7% | 256.0 ms | 895.6 ms | 0.0 ms | 22.4 ms | 13.4 ms | 1.23 MiB | 187 |
| **htmx** | 7 | 49.9 KiB | 3.3 KiB | 4.8 KiB | 41.8 KiB | 17.1% | 75.8% | 404.0 ms | 727.7 ms | 0.0 ms | 27.5 ms | 13.2 ms | 2.08 MiB | 861 |
| **nextjs** | 15 | 148.6 KiB | 6.7 KiB | 4.9 KiB | 135.5 KiB | 52.8% | 61.0% | 412.0 ms | 1237.7 ms | 2.0 ms | 66.0 ms | 12.0 ms | 3.05 MiB | 161 |
| **astro** | 11 | 101.7 KiB | 4.8 KiB | 5.3 KiB | 91.6 KiB | 53.8% | 72.4% | 400.0 ms | 534.8 ms | 0.0 ms | 33.9 ms | 11.9 ms | 2.26 MiB | 129 |

## 4. Rich UI Behaviors, Accessibility & Navigation Deltas (Loopback)

| Stack | Theme toggle | Cmd Palette | `/` → `/catalog` | Confirm Modal + Toast | `/catalog` → `/items/{id}` | Tabs (ArrowRight) + Disclosure + Copy | Settings Invalid Focus | Shell kept? | Journey Total (Loopback) | Journey Total (4G Load) |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 0r (52ms) | 15.8 KiB (244ms) | 39.8 KiB (10r, 246ms) | escFocus=✓, toast=✓ | 15.1 KiB (5r, 225ms) | 0r (247ms) | ✓ | yes | 161.2 KiB (47r) | 161.2 KiB (nav 1941ms) |
| **htmx** | 0r (64ms) | — (228ms) | 2.6 KiB (1r, 205ms) | escFocus=✓, toast=✓ | 1.6 KiB (1r, 196ms) | 0r (239ms) | ✓ | yes | 64.0 KiB (17r) | 64.0 KiB (nav 1037ms) |
| **nextjs** | 0r (65ms) | — (200ms) | 19.7 KiB (15r, 277ms) | escFocus=✓, toast=✓ | 10.7 KiB (5r, 221ms) | 0r (249ms) | ✓ | yes | 230.7 KiB (78r) | 230.7 KiB (nav 2548ms) |
| **astro** | 0r (67ms) | — (192ms) | 8.6 KiB (2r, 210ms) | escFocus=✓, toast=✓ | 10.0 KiB (2r, 335ms) | 0r (338ms) | ✓ | yes | 146.7 KiB (24r) | 146.7 KiB (nav 1702ms) |

## 4a. Navigation Phases (Painted / Behaviours / Quiet) — Loopback

| Stack | Step | Painted | Behaviours | Quiet | Reqs (pre-paint / total) | CSS reqs | Wire |
|---|---|---:|---:|---:|---:|---:|---:|
| **gofastr** | `/` → `/catalog` | 112 ms | 117 ms | 246 ms | 8 / 10 | 0 | 39.8 KiB |
| **gofastr** | `/catalog` → `/items/{id}` | 93 ms | 95 ms | 225 ms | 5 / 5 | 0 | 15.1 KiB |
| **gofastr** | `→ /settings` | 77 ms | 80 ms | 209 ms | 2 / 2 | 0 | 3.5 KiB |
| **htmx** | `/` → `/catalog` | 72 ms | 75 ms | 205 ms | 1 / 1 | 0 | 2.6 KiB |
| **htmx** | `/catalog` → `/items/{id}` | 64 ms | 65 ms | 196 ms | 1 / 1 | 0 | 1.6 KiB |
| **htmx** | `→ /settings` | 49 ms | 51 ms | 181 ms | 1 / 1 | 0 | 1.2 KiB |
| **nextjs** | `/` → `/catalog` | 90 ms | 95 ms | 277 ms | 2 / 15 | 0 | 19.7 KiB |
| **nextjs** | `/catalog` → `/items/{id}` | 90 ms | 92 ms | 221 ms | 4 / 5 | 0 | 10.7 KiB |
| **nextjs** | `→ /settings` | 94 ms | 95 ms | 226 ms | 3 / 3 | 0 | 4.8 KiB |
| **astro** | `/` → `/catalog` | 77 ms | 80 ms | 210 ms | 2 / 2 | 0 | 8.6 KiB |
| **astro** | `/catalog` → `/items/{id}` | 203 ms | 204 ms | 335 ms | 2 / 2 | 0 | 10.0 KiB |
| **astro** | `→ /settings` | 61 ms | 63 ms | 192 ms | 2 / 2 | 0 | 6.8 KiB |

## 4b. Navigation Phases (Painted / Behaviours / Quiet) — Throttled 4G

| Stack | Step | Painted | Behaviours | Quiet | Reqs (pre-paint / total) | CSS reqs | Wire |
|---|---|---:|---:|---:|---:|---:|---:|
| **gofastr** | `/` → `/catalog` | 493 ms | 731 ms | 967 ms | 3 / 10 | 0 | 39.8 KiB |
| **gofastr** | `/catalog` → `/items/{id}` | 266 ms | 463 ms | 594 ms | 2 / 5 | 0 | 15.1 KiB |
| **gofastr** | `→ /settings` | 241 ms | 244 ms | 373 ms | 2 / 2 | 0 | 3.5 KiB |
| **htmx** | `/` → `/catalog` | 221 ms | 223 ms | 354 ms | 1 / 1 | 0 | 2.6 KiB |
| **htmx** | `/catalog` → `/items/{id}` | 214 ms | 216 ms | 346 ms | 1 / 1 | 0 | 1.6 KiB |
| **htmx** | `→ /settings` | 204 ms | 206 ms | 337 ms | 1 / 1 | 0 | 1.2 KiB |
| **nextjs** | `/` → `/catalog` | 403 ms | 406 ms | 1004 ms | 2 / 15 | 0 | 19.7 KiB |
| **nextjs** | `/catalog` → `/items/{id}` | 566 ms | 567 ms | 852 ms | 4 / 5 | 0 | 10.6 KiB |
| **nextjs** | `→ /settings` | 559 ms | 561 ms | 691 ms | 3 / 3 | 0 | 4.8 KiB |
| **astro** | `/` → `/catalog` | 253 ms | 401 ms | 530 ms | 2 / 3 | 0 | 8.6 KiB |
| **astro** | `/catalog` → `/items/{id}` | 370 ms | 534 ms | 661 ms | 2 / 3 | 0 | 10.0 KiB |
| **astro** | `→ /settings` | 245 ms | 379 ms | 509 ms | 2 / 3 | 0 | 6.8 KiB |

## 5. Sustained Constrained Server Load (1 vCPU / 1 GiB)

### Workload: `ssr_overview`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | ΔGC | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 1334.8 | 4.73 ms | 59.82 ms | 73.52 ms | 13.9 KiB | 747.9 ms | 91.4 KiB | 657 | 425 | 33.40 MiB | 0 |
| **htmx** | 3787.0 | 1.87 ms | 8.54 ms | 53.68 ms | 3.1 KiB | 264.0 ms | 52.8 KiB | 162 | 306 | 36.09 MiB | 0 |
| **nextjs** | 85.9 | 180.68 ms | 271.46 ms | 289.13 ms | 6.3 KiB | 11640.1 ms | — | — | — | 127.26 MiB | 0 |
| **astro** | 369.2 | 34.44 ms | 79.16 ms | 99.33 ms | 4.6 KiB | 2709.2 ms | — | — | — | 130.33 MiB | 0 |

### Workload: `ssr_catalog_filter`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | ΔGC | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 526.3 | 14.49 ms | 88.31 ms | 106.18 ms | 20.1 KiB | 1894.3 ms | 386.0 KiB | 2283 | 531 | 38.68 MiB | 0 |
| **htmx** | 1055.3 | 7.44 ms | 62.50 ms | 70.25 ms | 4.3 KiB | 946.6 ms | 258.4 KiB | 2483 | 408 | 36.09 MiB | 0 |
| **nextjs** | 48.1 | 323.19 ms | 411.77 ms | 554.80 ms | 15.0 KiB | 20854.9 ms | — | — | — | 134.62 MiB | 0 |
| **astro** | 134.9 | 110.62 ms | 170.83 ms | 197.37 ms | 6.1 KiB | 7390.1 ms | — | — | — | 137.67 MiB | 0 |

### Workload: `ssr_item_detail`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | ΔGC | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 921.7 | 7.14 ms | 69.81 ms | 85.07 ms | 16.3 KiB | 1086.4 ms | 141.7 KiB | 916 | 398 | 38.68 MiB | 0 |
| **htmx** | 3034.9 | 2.33 ms | 45.59 ms | 56.49 ms | 3.4 KiB | 326.9 ms | 58.7 KiB | 364 | 272 | 36.09 MiB | 0 |
| **nextjs** | 85.2 | 183.04 ms | 262.82 ms | 291.01 ms | 7.0 KiB | 11713.0 ms | — | — | — | 141.62 MiB | 0 |
| **astro** | 301.7 | 45.55 ms | 92.51 ms | 101.02 ms | 5.4 KiB | 3308.6 ms | — | — | — | 138.43 MiB | 0 |

### Workload: `interactive_favorite`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | ΔGC | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 14485.2 | 0.39 ms | 2.65 ms | 31.67 ms | 28 B | 69.0 ms | 8.7 KiB | 90 | 603 | 38.68 MiB | 0 |
| **htmx** | 24823.7 | 0.32 ms | 1.41 ms | 4.53 ms | 230 B | 40.1 ms | 3.0 KiB | 27 | 150 | 36.09 MiB | 0 |
| **nextjs** | 455.9 | 28.53 ms | 72.66 ms | 101.04 ms | 27 B | 2187.0 ms | — | — | — | 141.62 MiB | 0 |
| **astro** | 1987.8 | 5.90 ms | 19.28 ms | 51.08 ms | 27 B | 502.6 ms | — | — | — | 138.62 MiB | 0 |

### Workload: `interactive_settings`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | ΔGC | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 11841.8 | 0.49 ms | 3.06 ms | 36.73 ms | 34 B | 84.2 ms | 11.4 KiB | 140 | 650 | 38.68 MiB | 0 |
| **htmx** | 23437.8 | 0.35 ms | 1.72 ms | 4.74 ms | 141 B | 42.5 ms | 5.0 KiB | 46 | 267 | 36.09 MiB | 0 |
| **nextjs** | 493.9 | 26.61 ms | 69.21 ms | 91.20 ms | 63 B | 2019.1 ms | — | — | — | 141.62 MiB | 0 |
| **astro** | 1618.0 | 7.31 ms | 23.55 ms | 52.70 ms | 63 B | 617.7 ms | — | — | — | 138.83 MiB | 0 |

