# FieldNotes DB + Markdown SSR Comparative Benchmark Report

- **Timestamp:** 2027-01-02T15:36:45Z
- **Runtime constraint:** 1 vCPU / 1 GiB RAM (no swap)
- **Database:** SQLite WAL (`synchronous=NORMAL`, `busy_timeout=5000`, 500 articles + 1,500 comments, indexed)
- **Markdown rendering:** Live server-side Markdown-to-HTML on every `/articles/42` request (1.84 KiB / 1,881 UTF-8 bytes GFM doc with headings, fenced Go code, 5x4 table, blockquote, checklist)
- **Runner:** docker (29.10.0 (linux/amd64))
- **Commit:** `03431edc5`

## Workload: `ssr_home`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 746.5 | 10.21 ms | 73.25 ms | 87.70 ms | 17.9 KiB | 1333.7 ms | 148.4 KiB | 1,209 | 45.66 MiB | 0 |
| **htmx** | 1838.1 | 3.76 ms | 55.38 ms | 63.02 ms | 1.8 KiB | 543.1 ms | 68.1 KiB | 1,160 | 32.62 MiB | 0 |
| **nextjs** | 87.4 | 174.50 ms | 266.18 ms | 283.26 ms | 5.4 KiB | 11444.8 ms | — | — | 129.88 MiB | 0 |
| **astro** | 615.5 | 20.41 ms | 55.58 ms | 72.21 ms | 1.7 KiB | 1618.7 ms | — | — | 116.53 MiB | 0 |

## Workload: `ssr_catalog_db`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 579.9 | 13.22 ms | 81.50 ms | 97.52 ms | 18.0 KiB | 1721.9 ms | 198.2 KiB | 1,574 | 61.90 MiB | 0 |
| **htmx** | 1129.5 | 6.84 ms | 61.04 ms | 68.75 ms | 1.6 KiB | 884.8 ms | 82.8 KiB | 1,425 | 46.25 MiB | 0 |
| **nextjs** | 84.8 | 186.15 ms | 251.84 ms | 277.80 ms | 5.3 KiB | 11808.8 ms | — | — | 135.32 MiB | 0 |
| **astro** | 682.8 | 19.26 ms | 48.24 ms | 62.90 ms | 1.5 KiB | 1463.3 ms | — | — | 116.53 MiB | 0 |

## Workload: `ssr_article_md`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 706.2 | 10.35 ms | 75.85 ms | 91.27 ms | 17.3 KiB | 1418.2 ms | 191.5 KiB | 1,399 | 64.24 MiB | 0 |
| **htmx** | 1856.6 | 3.53 ms | 55.06 ms | 64.30 ms | 2.3 KiB | 537.7 ms | 87.7 KiB | 657 | 48.58 MiB | 0 |
| **nextjs** | 97.4 | 159.93 ms | 236.03 ms | 260.32 ms | 6.3 KiB | 10256.4 ms | — | — | 139.68 MiB | 0 |
| **astro** | 692.6 | 19.64 ms | 47.27 ms | 59.76 ms | 2.2 KiB | 1435.3 ms | — | — | 116.83 MiB | 0 |

## Workload: `db_comment_write`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 3970.0 | 1.79 ms | 22.72 ms | 53.41 ms | 59 B | 224.0 ms | 13.4 KiB | 184 | 68.02 MiB | 0 |
| **htmx** | 5678.6 | 1.56 ms | 19.44 ms | 24.47 ms | 59 B | 152.5 ms | 6.3 KiB | 92 | 58.33 MiB | 0 |
| **nextjs** | 366.7 | 35.05 ms | 85.25 ms | 122.39 ms | 57 B | 2639.3 ms | — | — | 139.68 MiB | 0 |
| **astro** | 1120.7 | 11.15 ms | 34.14 ms | 51.38 ms | 57 B | 855.4 ms | — | — | 116.83 MiB | 0 |

