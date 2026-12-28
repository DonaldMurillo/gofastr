# FieldNotes DB + Markdown SSR Comparative Benchmark Report

- **Timestamp:** 2026-12-28T20:34:23Z
- **Runtime constraint:** 1 vCPU / 1 GiB RAM (no swap)
- **Database:** SQLite WAL (`synchronous=NORMAL`, `busy_timeout=5000`, 500 articles + 1,500 comments, indexed)
- **Markdown rendering:** Live server-side Markdown-to-HTML on every `/articles/42` request (1.84 KiB / 1,881 UTF-8 bytes GFM doc with headings, fenced Go code, 5x4 table, blockquote, checklist)
- **Runner:** docker (29.9.3 (linux/arm64))
- **Commit:** `e751a9165`

## Server footprint

| Stack | Idle RSS | Peak RSS (VmHWM) | End Heap |
|---|---:|---:|---:|
| **gofastr** | 30.71 MiB | 87.54 MiB | 4.39 MiB |
| **htmx** | 21.76 MiB | 75.10 MiB | 2.49 MiB |
| **nextjs** | 94.81 MiB | 149.93 MiB | 47.89 MiB |
| **astro** | 94.97 MiB | 122.98 MiB | 23.76 MiB |

## Workload: `ssr_home`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 2472.7 | 2.82 ms | 51.28 ms | 61.40 ms | 17.8 KiB | 400.0 ms | 147.9 KiB | 1,234 | 46.07 MiB | 0 |
| **htmx** | 5106.5 | 1.38 ms | 4.56 ms | 55.35 ms | 1.8 KiB | 194.8 ms | 66.2 KiB | 1,160 | 32.27 MiB | 0 |
| **nextjs** | 270.8 | 56.31 ms | 95.41 ms | 103.16 ms | 5.4 KiB | 3680.8 ms | — | — | 142.62 MiB | 0 |
| **astro** | 3350.8 | 3.23 ms | 12.59 ms | 34.55 ms | 1.7 KiB | 297.2 ms | — | — | 117.84 MiB | 0 |

## Workload: `ssr_catalog_db`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 1672.0 | 4.25 ms | 56.70 ms | 67.58 ms | 18.0 KiB | 591.8 ms | 201.8 KiB | 1,599 | 62.88 MiB | 0 |
| **htmx** | 3323.6 | 2.19 ms | 8.71 ms | 59.48 ms | 1.6 KiB | 300.4 ms | 81.8 KiB | 1,425 | 45.92 MiB | 0 |
| **nextjs** | 261.8 | 61.62 ms | 97.95 ms | 112.11 ms | 5.3 KiB | 3792.9 ms | — | — | 145.05 MiB | 0 |
| **astro** | 2887.6 | 3.83 ms | 20.03 ms | 35.62 ms | 1.5 KiB | 345.6 ms | — | — | 118.97 MiB | 0 |

## Workload: `ssr_article_md`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 2413.2 | 2.71 ms | 50.91 ms | 63.94 ms | 17.1 KiB | 408.0 ms | 195.6 KiB | 1,418 | 64.65 MiB | 0 |
| **htmx** | 7098.6 | 0.89 ms | 3.63 ms | 52.26 ms | 2.3 KiB | 138.2 ms | 87.3 KiB | 657 | 48.93 MiB | 0 |
| **nextjs** | 339.0 | 36.57 ms | 80.65 ms | 90.02 ms | 6.3 KiB | 2951.4 ms | — | — | 149.93 MiB | 0 |
| **astro** | 3415.1 | 3.48 ms | 10.65 ms | 27.42 ms | 2.2 KiB | 291.2 ms | — | — | 118.97 MiB | 0 |

## Workload: `db_comment_write`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 14380.3 | 0.64 ms | 4.17 ms | 17.24 ms | 59 B | 69.5 ms | 13.3 KiB | 184 | 87.54 MiB | 0 |
| **htmx** | 19905.3 | 0.63 ms | 3.40 ms | 4.61 ms | 60 B | 50.2 ms | 6.3 KiB | 92 | 75.10 MiB | 0 |
| **nextjs** | 2120.4 | 5.49 ms | 14.64 ms | 47.41 ms | 58 B | 470.7 ms | — | — | 149.93 MiB | 0 |
| **astro** | 6262.4 | 1.79 ms | 6.76 ms | 19.65 ms | 58 B | 158.8 ms | — | — | 122.98 MiB | 0 |

