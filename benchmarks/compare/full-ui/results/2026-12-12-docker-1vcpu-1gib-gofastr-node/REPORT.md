# PulseBench Full-UI Comparative Benchmark Report

- **Timestamp:** 2026-12-12T02:17:24Z
- **Runtime constraint:** 1 vCPU / 1 GiB RAM (no swap)
- **Runner:** docker (29.7.2 (linux/x86_64))
- **Host:** Windows/10.0.19045.0
- **Commit:** `c23c175a0`

## 1. Build, Code Footprint & Server Resources (1 vCPU / 1 GiB)

| Stack | Direct npm deps | App LOC | Clean build | Artifact size | Ready probe | Idle RSS | Peak RSS (VmHWM) | End Heap |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 0 | 930 | 58.2 s | 33.54 MiB | 8 ms | 32.38 MiB | 60.95 MiB | 8.83 MiB |

## 2. UI-Side First Load (`/`) — Loopback (Chromium CDP)

| Stack | Reqs | Total wire | HTML | CSS wire | JS wire | Unused CSS | Unused JS | FCP | Load | TBT | Script CPU | Layout CPU | Client JS Heap | DOM Nodes |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 13 | 63.6 KiB | 16.1 KiB | 8.3 KiB | 37.3 KiB | 41.8% | 58.9% | 124.0 ms | 131.5 ms | 0.0 ms | 14.2 ms | 39.8 ms | 1.18 MiB | 200 |

## 3. UI-Side First Load (`/`) — Throttled 4G Mobile (1.6 Mbps / 150 ms RTT)

| Stack | Reqs | Total wire | HTML | CSS wire | JS wire | Unused CSS | Unused JS | FCP | Load | TBT | Script CPU | Layout CPU | Client JS Heap | DOM Nodes |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 13 | 63.6 KiB | 16.1 KiB | 8.3 KiB | 37.3 KiB | 41.8% | 58.9% | 284.0 ms | 941.6 ms | 0.0 ms | 17.8 ms | 43.9 ms | 1.18 MiB | 202 |

## 4. Rich UI Behaviors, Accessibility & Navigation Deltas (Loopback)

| Stack | Theme toggle | Cmd Palette | `/` → `/catalog` | Confirm Modal + Toast | `/catalog` → `/items/{id}` | Tabs (ArrowRight) + Disclosure + Copy | Settings Invalid Focus | Shell kept? | Journey Total (Loopback) | Journey Total (4G Load) |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 0r (47ms) | 11.7 KiB (252ms) | 41.1 KiB (17r, 261ms) | escFocus=✓, toast=✓ | 19.6 KiB (10r, 198ms) | 0r (179ms) | ✓ | yes | 168.4 KiB (67r) | 168.4 KiB (nav 3312ms) |

## 5. Sustained Constrained Server Load (1 vCPU / 1 GiB)

### Workload: `ssr_overview`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | ΔGC | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 1591.3 | 3.94 ms | 56.53 ms | 68.35 ms | 15.0 KiB | 628.8 ms | 103.3 KiB | 678 | 167 | 55.41 MiB | 0 |

### Workload: `ssr_catalog_filter`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | ΔGC | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 756.4 | 8.62 ms | 75.88 ms | 97.24 ms | 19.0 KiB | 1315.8 ms | 321.1 KiB | 1723 | 213 | 60.95 MiB | 0 |

### Workload: `ssr_item_detail`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | ΔGC | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 869.1 | 7.28 ms | 70.50 ms | 93.46 ms | 16.6 KiB | 1153.9 ms | 177.0 KiB | 930 | 143 | 60.95 MiB | 0 |

### Workload: `interactive_favorite`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | ΔGC | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 12038.7 | 0.57 ms | 3.18 ms | 29.15 ms | 28 B | 83.0 ms | 8.9 KiB | 94 | 154 | 60.95 MiB | 0 |

### Workload: `interactive_settings`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | ΔGC | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 10153.3 | 0.61 ms | 4.17 ms | 32.22 ms | 34 B | 98.2 ms | 12.1 KiB | 147 | 170 | 60.95 MiB | 0 |

