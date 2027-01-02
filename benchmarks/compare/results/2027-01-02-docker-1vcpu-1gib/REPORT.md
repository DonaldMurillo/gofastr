# PulseBench Comparative Benchmark Report

- **Timestamp:** 2027-01-02T15:16:03Z
- **Runtime constraint:** 1 vCPU / 1 GiB RAM (no swap)
- **Runner:** docker
- **Host:** Linux 6.18.65 x86_64
- **Commit:** `03431edc5`

## 1. Build, Artifact & Server Footprint (1 vCPU / 1 GiB)

| Stack | Clean build | Artifact size | Ready probe | Idle RSS | Peak RSS (VmHWM) | End Heap |
|---|---:|---:|---:|---:|---:|---:|
| **gofastr** | 39.0 s | 16.90 MiB | 2 ms | 19.48 MiB | 38.26 MiB | 4.72 MiB |
| **htmx** | 16.4 s | 8.96 MiB | 3 ms | 8.95 MiB | 31.02 MiB | 4.16 MiB |
| **nextjs** | 53.3 s | 58.73 MiB | 101 ms | 90.07 MiB | 136.14 MiB | 36.18 MiB |

## 2. Browser First Load (`/`) & Runtime Tree-Shaking (Chromium CDP)

Medians across cold browser contexts (empty cache, gzip enabled).

| Stack | Reqs | Total wire | HTML | CSS wire | JS wire | Unused CSS | Unused JS | FCP | Load |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 12 | 63.1 KiB | 14.5 KiB | 8.8 KiB | 38.1 KiB | 38.3% | 57.4% | 120.0 ms | 118.9 ms |
| **htmx** | 4 | 20.6 KiB | 1.3 KiB | 2.0 KiB | 17.4 KiB | 48.7% | 84.9% | 68.0 ms | 53.0 ms |
| **nextjs** | 13 | 116.7 KiB | 4.4 KiB | 2.5 KiB | 108.3 KiB | 13.3% | 60.8% | 92.0 ms | 132.7 ms |

## 3. Browser Navigation Deltas & Interactive Journey (Chromium CDP)

| Stack | `/` → `/catalog` | Filter + Page 2 | Favorite toggle | `/catalog` → `/items/{id}` | Tabs + Disclosure (client) | → `/settings` | Settings valid submit | Shell preserved? | Journey total |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 36.1 KiB (10r, 260ms) | 7.7 KiB (4r, 432ms) | 689 B (1r, 244ms) | 14.2 KiB (5r, 199ms) | 0r (219ms) | 2.2 KiB (2r, 205ms) | 708 B (1r, 184ms) | yes | 128.5 KiB (37r) |
| **htmx** | 1.7 KiB (1r, 225ms) | 3.3 KiB (2r, 392ms) | 317 B (1r, 161ms) | 929 B (1r, 173ms) | 0r (210ms) | 784 B (1r, 181ms) | 295 B (1r, 177ms) | yes | 28.2 KiB (12r) |
| **nextjs** | 13.1 KiB (14r, 274ms) | 23.3 KiB (32r, 524ms) | 288 B (1r, 165ms) | 4.2 KiB (3r, 195ms) | 0r (216ms) | 3.7 KiB (3r, 199ms) | 328 B (1r, 186ms) | yes | 162.0 KiB (68r) |

## 4. Sustained Constrained Load (1 vCPU / 1 GiB)

### Workload: `ssr_overview`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | ΔGC | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 1113.3 | 6.13 ms | 63.49 ms | 75.31 ms | 13.4 KiB | 894.2 ms | 143.3 KiB | 662 | 714 | 34.13 MiB | 0 |
| **htmx** | 9285.5 | 0.79 ms | 3.33 ms | 39.70 ms | 1.1 KiB | 107.5 ms | 17.1 KiB | 126 | 348 | 29.26 MiB | 0 |
| **nextjs** | 105.8 | 142.91 ms | 217.63 ms | 257.40 ms | 4.0 KiB | 9443.4 ms | — | — | — | 127.47 MiB | 0 |

### Workload: `ssr_catalog_filter`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | ΔGC | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 387.9 | 22.56 ms | 100.55 ms | 164.44 ms | 17.7 KiB | 2557.9 ms | 845.7 KiB | 2116 | 1072 | 38.26 MiB | 0 |
| **htmx** | 1636.8 | 4.58 ms | 56.86 ms | 63.45 ms | 1.8 KiB | 610.0 ms | 130.5 KiB | 2046 | 469 | 31.02 MiB | 0 |
| **nextjs** | 71.9 | 205.57 ms | 310.59 ms | 388.60 ms | 6.8 KiB | 13950.3 ms | — | — | — | 134.98 MiB | 0 |

### Workload: `ssr_item_detail`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | ΔGC | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 979.1 | 7.26 ms | 66.09 ms | 78.38 ms | 13.6 KiB | 1019.9 ms | 180.2 KiB | 734 | 675 | 38.26 MiB | 0 |
| **htmx** | 7335.9 | 0.99 ms | 4.12 ms | 44.60 ms | 1.1 KiB | 136.3 ms | 19.5 KiB | 232 | 305 | 31.02 MiB | 0 |
| **nextjs** | 104.5 | 140.50 ms | 233.01 ms | 270.86 ms | 3.8 KiB | 9542.4 ms | — | — | — | 135.64 MiB | 0 |

### Workload: `interactive_favorite`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | ΔGC | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 15114.4 | 0.38 ms | 2.53 ms | 30.51 ms | 28 B | 65.9 ms | 8.7 KiB | 90 | 800 | 38.26 MiB | 0 |
| **htmx** | 28571.8 | 0.29 ms | 1.28 ms | 3.33 ms | 153 B | 34.9 ms | 3.0 KiB | 26 | 226 | 31.02 MiB | 0 |
| **nextjs** | 496.0 | 27.14 ms | 66.31 ms | 90.14 ms | 27 B | 2018.9 ms | — | — | — | 135.64 MiB | 0 |

### Workload: `interactive_settings`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | ΔGC | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 12009.2 | 0.50 ms | 3.09 ms | 34.36 ms | 34 B | 82.9 ms | 11.4 KiB | 140 | 844 | 38.26 MiB | 0 |
| **htmx** | 28941.9 | 0.30 ms | 1.47 ms | 3.26 ms | 127 B | 34.4 ms | 5.3 KiB | 46 | 455 | 31.02 MiB | 0 |
| **nextjs** | 506.7 | 26.70 ms | 65.22 ms | 92.59 ms | 63 B | 1961.4 ms | — | — | — | 136.14 MiB | 0 |

