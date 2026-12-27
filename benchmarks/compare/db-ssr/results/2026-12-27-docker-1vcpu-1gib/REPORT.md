# FieldNotes DB + Markdown SSR Comparative Benchmark Report

- **Timestamp:** 2026-12-27T02:00:41Z
- **Runtime constraint:** 1 vCPU / 1 GiB RAM (no swap)
- **Database:** SQLite WAL (`synchronous=NORMAL`, `busy_timeout=5000`, 500 articles + 1,500 comments, indexed)
- **Markdown rendering:** Live server-side Markdown-to-HTML on every `/articles/42` request (1.84 KiB / 1,881 UTF-8 bytes GFM doc with headings, fenced Go code, 5x4 table, blockquote, checklist)
- **Runner:** docker (29.10.0 (linux/amd64))
- **Commit:** `0feb2922a`

## Footprint Summary

| Stack | Ready probe | Idle RSS | Peak RSS (VmHWM) | End Heap |
|---|---:|---:|---:|---:|
| **gofastr** | 2 ms | 24.75 MiB | 69.08 MiB | 4.42 MiB |
| **htmx** | 2 ms | 21.26 MiB | 60.23 MiB | 3.47 MiB |
| **nextjs** | 158 ms | 93.56 MiB | 140.35 MiB | 36.42 MiB |
| **astro** | 49 ms | 93.20 MiB | 117.73 MiB | 26.28 MiB |

## Workload: `ssr_home`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 774.6 | 9.20 ms | 72.89 ms | 90.52 ms | 17.8 KiB | 1289.3 ms | 149.5 KiB | 1,237 | 45.76 MiB | 0 |
| **htmx** | 2036.4 | 3.42 ms | 54.29 ms | 61.38 ms | 1.8 KiB | 490.2 ms | 68.2 KiB | 1,160 | 32.62 MiB | 0 |
| **nextjs** | 93.9 | 169.79 ms | 230.82 ms | 288.69 ms | 5.4 KiB | 10664.0 ms | — | — | 129.82 MiB | 0 |
| **astro** | 647.7 | 19.76 ms | 52.46 ms | 76.30 ms | 1.7 KiB | 1546.0 ms | — | — | 116.41 MiB | 0 |

## Workload: `ssr_catalog_db`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 585.6 | 13.32 ms | 81.22 ms | 94.21 ms | 18.0 KiB | 1709.3 ms | 206.1 KiB | 1,599 | 62.30 MiB | 0 |
| **htmx** | 1200.9 | 6.30 ms | 60.80 ms | 67.03 ms | 1.6 KiB | 829.2 ms | 82.2 KiB | 1,425 | 46.61 MiB | 0 |
| **nextjs** | 91.5 | 164.43 ms | 244.03 ms | 271.70 ms | 5.3 KiB | 10920.2 ms | — | — | 136.15 MiB | 0 |
| **astro** | 678.2 | 19.90 ms | 47.72 ms | 64.60 ms | 1.5 KiB | 1474.9 ms | — | — | 117.73 MiB | 0 |

## Workload: `ssr_article_md`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 729.8 | 9.94 ms | 75.28 ms | 90.32 ms | 17.1 KiB | 1370.4 ms | 197.6 KiB | 1,416 | 64.64 MiB | 0 |
| **htmx** | 2029.7 | 3.25 ms | 53.97 ms | 63.35 ms | 2.3 KiB | 492.5 ms | 87.3 KiB | 657 | 48.54 MiB | 0 |
| **nextjs** | 106.7 | 140.88 ms | 212.96 ms | 238.95 ms | 6.3 KiB | 9368.4 ms | — | — | 140.02 MiB | 0 |
| **astro** | 705.3 | 19.45 ms | 44.74 ms | 56.61 ms | 2.2 KiB | 1418.2 ms | — | — | 117.73 MiB | 0 |

## Workload: `db_comment_write`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 4817.5 | 1.66 ms | 23.17 ms | 28.16 ms | 59 B | 203.4 ms | 13.3 KiB | 184 | 69.08 MiB | 0 |
| **htmx** | 6501.9 | 1.41 ms | 16.35 ms | 21.86 ms | 59 B | 135.2 ms | 6.3 KiB | 92 | 60.23 MiB | 0 |
| **nextjs** | 414.4 | 31.79 ms | 77.48 ms | 95.94 ms | 57 B | 2397.0 ms | — | — | 140.35 MiB | 0 |
| **astro** | 1191.4 | 10.73 ms | 31.01 ms | 45.64 ms | 57 B | 812.0 ms | — | — | 117.73 MiB | 0 |

