# PulseBench Comparative Benchmark Report

- **Timestamp:** 2026-12-28T20:16:15Z
- **Runtime constraint:** 1 vCPU / 1 GiB RAM (no swap)
- **Runner:** docker
- **Host:** Darwin 27.2.0 arm64
- **Commit:** `e751a9165`

## 1. Build, Artifact & Server Footprint (1 vCPU / 1 GiB)

| Stack | Clean build | Artifact size | Ready probe | Idle RSS | Peak RSS (VmHWM) | End Heap |
|---|---:|---:|---:|---:|---:|---:|
| **gofastr** | 11.7 s | 15.44 MiB | 1 ms | 18.50 MiB | 37.16 MiB | 4.08 MiB |
| **htmx** | 4.5 s | 8.30 MiB | 0 ms | 8.79 MiB | 29.50 MiB | 4.90 MiB |
| **nextjs** | 24.6 s | 58.48 MiB | 68 ms | 91.39 MiB | 142.36 MiB | 39.03 MiB |

## 2. Browser First Load (`/`) & Runtime Tree-Shaking (Chromium CDP)

Medians across cold browser contexts (empty cache, gzip enabled).

| Stack | Reqs | Total wire | HTML | CSS wire | JS wire | Unused CSS | Unused JS | FCP | Load |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 12 | 62.5 KiB | 14.5 KiB | 8.8 KiB | 37.6 KiB | 38.3% | 57.5% | 48.0 ms | 36.1 ms |
| **htmx** | 4 | 20.6 KiB | 1.3 KiB | 2.0 KiB | 17.4 KiB | 48.7% | 84.9% | 28.0 ms | 16.8 ms |
| **nextjs** | 13 | 116.7 KiB | 4.4 KiB | 2.5 KiB | 108.3 KiB | 13.3% | 60.8% | 40.0 ms | 45.2 ms |

## 3. Browser Navigation Deltas & Interactive Journey (Chromium CDP)

| Stack | `/` → `/catalog` | Filter + Page 2 | Favorite toggle | `/catalog` → `/items/{id}` | Tabs + Disclosure (client) | → `/settings` | Settings valid submit | Shell preserved? | Journey total |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 36.0 KiB (10r, 201ms) | 7.7 KiB (4r, 363ms) | 689 B (1r, 215ms) | 12.2 KiB (5r, 174ms) | 0r (181ms) | 2.2 KiB (2r, 174ms) | 708 B (1r, 164ms) | yes | 125.7 KiB (37r) |
| **htmx** | 1.7 KiB (1r, 183ms) | 3.3 KiB (2r, 355ms) | 317 B (1r, 145ms) | 929 B (1r, 152ms) | 0r (175ms) | 784 B (1r, 155ms) | 295 B (1r, 164ms) | yes | 28.2 KiB (12r) |
| **nextjs** | 13.1 KiB (14r, 244ms) | 18.7 KiB (23r, 374ms) | 288 B (1r, 160ms) | 4.7 KiB (4r, 169ms) | 0r (177ms) | 3.7 KiB (3r, 174ms) | 328 B (1r, 163ms) | yes | 157.9 KiB (60r) |

## 4. Sustained Constrained Load (1 vCPU / 1 GiB)

### Workload: `ssr_overview`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | ΔGC | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 3696.2 | 1.70 ms | 9.45 ms | 59.27 ms | 13.4 KiB | 266.8 ms | 141.1 KiB | 674 | 2359 | 33.53 MiB | 0 |
| **htmx** | 22103.1 | 0.31 ms | 0.92 ms | 1.50 ms | 1.1 KiB | 45.1 ms | 16.2 KiB | 126 | 872 | 26.57 MiB | 0 |
| **nextjs** | 384.4 | 29.08 ms | 77.91 ms | 93.69 ms | 4.0 KiB | 2597.5 ms | — | — | — | 139.11 MiB | 0 |

### Workload: `ssr_catalog_filter`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | ΔGC | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 1117.9 | 6.27 ms | 64.25 ms | 74.87 ms | 17.6 KiB | 886.1 ms | 814.1 KiB | 2088 | 3111 | 35.41 MiB | 0 |
| **htmx** | 4602.8 | 1.65 ms | 4.22 ms | 54.82 ms | 1.8 KiB | 216.3 ms | 126.3 KiB | 2046 | 1294 | 26.57 MiB | 0 |
| **nextjs** | 221.2 | 74.06 ms | 106.12 ms | 117.28 ms | 6.8 KiB | 4509.7 ms | — | — | — | 141.35 MiB | 0 |

### Workload: `ssr_item_detail`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | ΔGC | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 3374.5 | 1.90 ms | 11.21 ms | 59.20 ms | 13.6 KiB | 291.9 ms | 169.0 KiB | 744 | 2159 | 37.16 MiB | 0 |
| **htmx** | 18171.5 | 0.39 ms | 1.06 ms | 2.11 ms | 1.1 KiB | 54.9 ms | 18.8 KiB | 232 | 758 | 29.50 MiB | 0 |
| **nextjs** | 387.7 | 31.12 ms | 75.20 ms | 83.69 ms | 3.8 KiB | 2577.3 ms | — | — | — | 142.36 MiB | 0 |

### Workload: `interactive_favorite`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | ΔGC | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 32792.9 | 0.17 ms | 0.92 ms | 1.62 ms | 28 B | 30.3 ms | 8.6 KiB | 90 | 1902 | 37.16 MiB | 0 |
| **htmx** | 53197.7 | 0.13 ms | 0.47 ms | 0.83 ms | 153 B | 18.7 ms | 2.8 KiB | 26 | 449 | 29.50 MiB | 0 |
| **nextjs** | 2543.2 | 4.56 ms | 12.42 ms | 45.64 ms | 27 B | 393.0 ms | — | — | — | 142.36 MiB | 0 |

### Workload: `interactive_settings`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | ΔGC | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 28317.8 | 0.19 ms | 1.01 ms | 1.93 ms | 34 B | 35.0 ms | 11.3 KiB | 140 | 2212 | 37.16 MiB | 0 |
| **htmx** | 55413.2 | 0.13 ms | 0.59 ms | 0.93 ms | 127 B | 18.0 ms | 4.8 KiB | 46 | 854 | 29.50 MiB | 0 |
| **nextjs** | 2599.4 | 4.48 ms | 12.00 ms | 45.29 ms | 63 B | 385.7 ms | — | — | — | 142.36 MiB | 0 |

