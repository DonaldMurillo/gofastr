# PulseBench Comparative Benchmark Report

- **Timestamp:** 2026-12-27T01:36:17Z
- **Runtime constraint:** 1 vCPU / 1 GiB RAM (no swap)
- **Runner:** docker
- **Host:** Linux 6.18.65 x86_64
- **Commit:** `0feb2922a`

## 1. Build, Artifact & Server Footprint (1 vCPU / 1 GiB)

| Stack | Clean build | Artifact size | Ready probe | Idle RSS | Peak RSS (VmHWM) | End Heap |
|---|---:|---:|---:|---:|---:|---:|
| **gofastr** | 35.4 s | 16.84 MiB | 4 ms | 16.87 MiB | 37.35 MiB | 3.85 MiB |
| **htmx** | 16.0 s | 8.96 MiB | 2 ms | 9.12 MiB | 37.60 MiB | 4.42 MiB |
| **nextjs** | 49.3 s | 58.72 MiB | 122 ms | 93.28 MiB | 138.93 MiB | 36.01 MiB |

## 2. Browser First Load (`/`) & Runtime Tree-Shaking (Chromium CDP)

Medians across cold browser contexts (empty cache, gzip enabled).

| Stack | Reqs | Total wire | HTML | CSS wire | JS wire | Unused CSS | Unused JS | FCP | Load |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 12 | 62.6 KiB | 14.5 KiB | 8.8 KiB | 37.7 KiB | 38.3% | 57.8% | 112.0 ms | 116.4 ms |
| **htmx** | 4 | 20.6 KiB | 1.3 KiB | 2.0 KiB | 17.4 KiB | 48.7% | 84.9% | 64.0 ms | 49.4 ms |
| **nextjs** | 13 | 116.7 KiB | 4.4 KiB | 2.5 KiB | 108.3 KiB | 13.3% | 60.8% | 88.0 ms | 126.9 ms |

## 3. Browser Navigation Deltas & Interactive Journey (Chromium CDP)

| Stack | `/` → `/catalog` | Filter + Page 2 | Favorite toggle | `/catalog` → `/items/{id}` | Tabs + Disclosure (client) | → `/settings` | Settings valid submit | Shell preserved? | Journey total |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 37.0 KiB (10r, 252ms) | 7.7 KiB (4r, 414ms) | 689 B (1r, 230ms) | 12.2 KiB (5r, 197ms) | 0r (208ms) | 2.2 KiB (2r, 200ms) | 708 B (1r, 185ms) | yes | 126.9 KiB (37r) |
| **htmx** | 1.7 KiB (1r, 219ms) | 3.3 KiB (2r, 370ms) | 317 B (1r, 160ms) | 929 B (1r, 170ms) | 0r (188ms) | 784 B (1r, 166ms) | 295 B (1r, 175ms) | yes | 28.2 KiB (12r) |
| **nextjs** | 13.1 KiB (14r, 265ms) | 23.3 KiB (32r, 488ms) | 288 B (1r, 169ms) | 4.2 KiB (3r, 197ms) | 0r (201ms) | 3.7 KiB (3r, 196ms) | 328 B (1r, 177ms) | yes | 162.0 KiB (68r) |

## 4. Sustained Constrained Load (1 vCPU / 1 GiB)

### Workload: `ssr_overview`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | ΔGC | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 1133.5 | 5.90 ms | 63.12 ms | 75.36 ms | 13.4 KiB | 881.0 ms | 164.2 KiB | 669 | 799 | 35.36 MiB | 0 |
| **htmx** | 9696.7 | 0.75 ms | 2.96 ms | 41.07 ms | 1.1 KiB | 103.1 ms | 17.2 KiB | 126 | 363 | 37.60 MiB | 0 |
| **nextjs** | 113.1 | 129.65 ms | 202.72 ms | 221.64 ms | 4.0 KiB | 8835.0 ms | — | — | — | 125.52 MiB | 0 |

### Workload: `ssr_catalog_filter`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | ΔGC | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 395.0 | 21.99 ms | 99.55 ms | 149.37 ms | 17.6 KiB | 2500.6 ms | 920.5 KiB | 2008 | 1176 | 37.35 MiB | 0 |
| **htmx** | 1770.6 | 4.21 ms | 55.07 ms | 62.01 ms | 1.8 KiB | 563.5 ms | 130.4 KiB | 2046 | 511 | 37.60 MiB | 0 |
| **nextjs** | 79.0 | 191.88 ms | 285.96 ms | 339.65 ms | 6.8 KiB | 12654.9 ms | — | — | — | 136.71 MiB | 0 |

### Workload: `ssr_item_detail`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | ΔGC | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 948.2 | 7.37 ms | 67.37 ms | 79.52 ms | 13.5 KiB | 1052.2 ms | 197.4 KiB | 729 | 706 | 37.35 MiB | 0 |
| **htmx** | 7746.6 | 0.94 ms | 3.85 ms | 44.08 ms | 1.1 KiB | 128.9 ms | 20.0 KiB | 232 | 324 | 37.60 MiB | 0 |
| **nextjs** | 118.4 | 122.15 ms | 197.71 ms | 238.04 ms | 3.8 KiB | 8431.7 ms | — | — | — | 138.13 MiB | 0 |

### Workload: `interactive_favorite`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | ΔGC | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 16359.9 | 0.35 ms | 2.26 ms | 6.71 ms | 28 B | 60.9 ms | 8.6 KiB | 90 | 819 | 37.35 MiB | 0 |
| **htmx** | 30456.1 | 0.28 ms | 1.23 ms | 3.47 ms | 153 B | 32.7 ms | 2.9 KiB | 26 | 250 | 37.60 MiB | 0 |
| **nextjs** | 507.3 | 26.47 ms | 61.49 ms | 87.56 ms | 27 B | 1969.0 ms | — | — | — | 138.13 MiB | 0 |

### Workload: `interactive_settings`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | ΔGC | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 13450.6 | 0.43 ms | 2.61 ms | 36.11 ms | 34 B | 73.9 ms | 11.3 KiB | 140 | 901 | 37.35 MiB | 0 |
| **htmx** | 30314.0 | 0.29 ms | 1.41 ms | 3.11 ms | 127 B | 32.9 ms | 5.4 KiB | 46 | 485 | 37.60 MiB | 0 |
| **nextjs** | 551.1 | 24.61 ms | 56.96 ms | 88.51 ms | 63 B | 1820.2 ms | — | — | — | 138.93 MiB | 0 |

