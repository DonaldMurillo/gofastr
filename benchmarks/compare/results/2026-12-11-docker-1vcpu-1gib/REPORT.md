# PulseBench Comparative Benchmark Report

- **Timestamp:** 2026-12-11T16:12:26Z
- **Runtime constraint:** 1 vCPU / 1 GiB RAM (no swap)
- **Runner:** docker (29.7.2 (linux/x86_64))
- **Host:** Windows/10.0.19045.0
- **Commit:** `6e6dc10b8`

## 1. Build, Artifact & Server Footprint (1 vCPU / 1 GiB)

| Stack | Clean build | Artifact size | Ready probe | Idle RSS | Peak RSS (VmHWM) | End Heap |
|---|---:|---:|---:|---:|---:|---:|
| **gofastr** | 75.5 s | 32.98 MiB | 10 ms | 31.63 MiB | 67.15 MiB | 9.41 MiB |
| **htmx** | 20.2 s | 8.94 MiB | 2 ms | 8.75 MiB | 30.06 MiB | 7.03 MiB |
| **nextjs** | 54.7 s | 58.72 MiB | 177 ms | 90.03 MiB | 139.84 MiB | 38.86 MiB |

## 2. Browser First Load (`/`) & Runtime Tree-Shaking (Chromium CDP)

Medians across cold browser contexts (empty cache, gzip enabled).

| Stack | Reqs | Total wire | HTML | CSS wire | JS wire | Unused CSS | Unused JS | FCP | Load |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 12 | 56.5 KiB | 13.2 KiB | 8.1 KiB | 33.7 KiB | 45.3% | 57.3% | 132.0 ms | 146.9 ms |
| **htmx** | 4 | 20.6 KiB | 1.3 KiB | 1.9 KiB | 17.4 KiB | 48.7% | 84.9% | 68.0 ms | 57.6 ms |
| **nextjs** | 13 | 116.7 KiB | 4.4 KiB | 2.5 KiB | 108.3 KiB | 13.3% | 60.8% | 80.0 ms | 111.9 ms |

## 3. Browser Navigation Deltas & Interactive Journey (Chromium CDP)

| Stack | `/` → `/catalog` | Filter + Page 2 | Favorite toggle | `/catalog` → `/items/{id}` | Tabs + Disclosure (client) | → `/settings` | Settings valid submit | Shell preserved? | Journey total |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 35.0 KiB (16r, 288ms) | 14.7 KiB (7r, 416ms) | 689 B (1r, 164ms) | 13.5 KiB (7r, 217ms) | 0r (167ms) | 4.6 KiB (4r, 203ms) | 708 B (1r, 164ms) | yes | 129.0 KiB (50r) |
| **htmx** | 1.7 KiB (1r, 229ms) | 3.3 KiB (2r, 388ms) | 317 B (1r, 148ms) | 926 B (1r, 169ms) | 0r (153ms) | 796 B (1r, 170ms) | 295 B (1r, 177ms) | yes | 28.2 KiB (12r) |
| **nextjs** | 13.1 KiB (14r, 237ms) | 23.3 KiB (32r, 383ms) | 288 B (1r, 183ms) | 4.2 KiB (3r, 171ms) | 0r (140ms) | 3.7 KiB (3r, 186ms) | 328 B (1r, 196ms) | yes | 162.0 KiB (68r) |

## 4. Sustained Constrained Load (1 vCPU / 1 GiB)

### Workload: `ssr_overview`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | ΔGC | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 328.4 | 25.82 ms | 129.07 ms | 202.63 ms | 12.1 KiB | 3034.3 ms | 1002.8 KiB | 3568 | 256 | 62.84 MiB | 0 |
| **htmx** | 8392.3 | 0.90 ms | 3.53 ms | 40.49 ms | 1.1 KiB | 119.3 ms | 16.4 KiB | 126 | 274 | 26.96 MiB | 0 |
| **nextjs** | 100.0 | 157.30 ms | 235.50 ms | 304.12 ms | 4.0 KiB | 10024.9 ms | — | — | — | 123.38 MiB | 0 |

### Workload: `ssr_catalog_filter`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | ΔGC | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 125.2 | 101.60 ms | 314.90 ms | 499.63 ms | 15.6 KiB | 7990.1 ms | 2.63 MiB | 14589 | 255 | 65.33 MiB | 0 |
| **htmx** | 1442.2 | 4.65 ms | 57.19 ms | 67.86 ms | 1.8 KiB | 692.9 ms | 130.1 KiB | 2046 | 346 | 28.71 MiB | 0 |
| **nextjs** | 71.8 | 208.09 ms | 317.27 ms | 368.27 ms | 6.8 KiB | 13923.6 ms | — | — | — | 137.18 MiB | 0 |

### Workload: `ssr_item_detail`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | ΔGC | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 265.1 | 55.31 ms | 179.37 ms | 229.55 ms | 12.0 KiB | 3776.4 ms | 1.13 MiB | 3988 | 222 | 67.15 MiB | 0 |
| **htmx** | 5688.3 | 1.24 ms | 6.49 ms | 46.32 ms | 1.1 KiB | 175.5 ms | 19.2 KiB | 232 | 206 | 28.71 MiB | 0 |
| **nextjs** | 115.2 | 129.35 ms | 204.78 ms | 233.63 ms | 3.8 KiB | 8679.7 ms | — | — | — | 139.84 MiB | 0 |

### Workload: `interactive_favorite`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | ΔGC | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 13968.3 | 0.51 ms | 2.58 ms | 22.93 ms | 28 B | 71.3 ms | 8.8 KiB | 96 | 182 | 67.15 MiB | 0 |
| **htmx** | 22880.4 | 0.34 ms | 1.45 ms | 6.36 ms | 153 B | 43.4 ms | 3.0 KiB | 26 | 150 | 30.06 MiB | 0 |
| **nextjs** | 659.8 | 18.40 ms | 58.54 ms | 82.45 ms | 27 B | 1515.0 ms | — | — | — | 139.84 MiB | 0 |

### Workload: `interactive_settings`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | ΔGC | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 10878.9 | 0.59 ms | 4.08 ms | 30.44 ms | 34 B | 91.4 ms | 9.2 KiB | 94 | 147 | 67.15 MiB | 0 |
| **htmx** | 24554.4 | 0.33 ms | 1.47 ms | 4.80 ms | 127 B | 40.4 ms | 4.8 KiB | 45 | 294 | 30.06 MiB | 0 |
| **nextjs** | 607.2 | 19.54 ms | 62.89 ms | 90.31 ms | 63 B | 1641.5 ms | — | — | — | 139.84 MiB | 0 |

