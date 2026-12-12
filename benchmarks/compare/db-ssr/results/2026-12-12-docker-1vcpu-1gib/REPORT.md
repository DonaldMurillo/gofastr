# FieldNotes DB + Markdown SSR Comparative Benchmark Report

- **Timestamp:** 2026-12-12T03:14:31Z
- **Runtime constraint:** 1 vCPU / 1 GiB RAM (no swap)
- **Database:** SQLite WAL (`synchronous=NORMAL`, `busy_timeout=5000`, 500 articles + 1,500 comments, indexed)
- **Markdown rendering:** Live server-side Markdown-to-HTML on every `/articles/42` request (1.84 KiB / 1,881-byte GFM doc with headings, fenced Go code, 5x4 table, blockquote, checklist)
- **Runner:** docker (29.7.2 (linux/amd64))
- **Commit:** `58b58b3a2`

## Workload: `ssr_home`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 541.1 | 13.54 ms | 88.92 ms | 121.63 ms | 17.5 KiB | 1849.2 ms | 123.2 KiB | 1,055 | 68.35 MiB | 0 |
| **htmx** | 1554.0 | 4.22 ms | 55.99 ms | 66.37 ms | 1.7 KiB | 644.0 ms | 79.8 KiB | 1,161 | 31.88 MiB | 0 |
| **nextjs** | 82.9 | 183.52 ms | 312.62 ms | 388.32 ms | 5.4 KiB | 12054.0 ms | — | — | 128.22 MiB | 0 |
| **astro** | 696.1 | 17.19 ms | 49.57 ms | 70.14 ms | 1.7 KiB | 1433.7 ms | — | — | 108.65 MiB | 0 |

## Workload: `ssr_catalog_db`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 501.0 | 14.30 ms | 92.17 ms | 121.99 ms | 17.6 KiB | 1989.1 ms | 198.7 KiB | 1,397 | 89.18 MiB | 0 |
| **htmx** | 1163.3 | 6.14 ms | 61.16 ms | 71.13 ms | 1.5 KiB | 859.5 ms | 82.3 KiB | 1,425 | 46.47 MiB | 0 |
| **nextjs** | 79.2 | 179.51 ms | 358.93 ms | 397.73 ms | 5.3 KiB | 12645.7 ms | — | — | 136.74 MiB | 0 |
| **astro** | 896.9 | 13.72 ms | 37.69 ms | 48.14 ms | 1.5 KiB | 1114.0 ms | — | — | 112.13 MiB | 0 |

## Workload: `ssr_article_md`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 913.8 | 7.30 ms | 67.93 ms | 86.58 ms | 17.0 KiB | 1092.9 ms | 168.3 KiB | 1,316 | 89.18 MiB | 0 |
| **htmx** | 2393.0 | 2.79 ms | 51.04 ms | 58.36 ms | 2.3 KiB | 416.7 ms | 109.7 KiB | 701 | 49.54 MiB | 0 |
| **nextjs** | 99.9 | 147.52 ms | 255.10 ms | 324.62 ms | 6.3 KiB | 9987.5 ms | — | — | 141.49 MiB | 0 |
| **astro** | 575.6 | 24.25 ms | 59.52 ms | 88.73 ms | 2.2 KiB | 1737.1 ms | — | — | 113.36 MiB | 0 |

## Workload: `db_comment_write`

| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | Peak RSS | Errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| **gofastr** | 4197.8 | 1.27 ms | 21.89 ms | 48.78 ms | 59 B | 195.6 ms | 13.1 KiB | 172 | 89.18 MiB | 0 |
| **htmx** | 4060.7 | 1.28 ms | 22.58 ms | 88.91 ms | 59 B | 131.6 ms | 4.3 KiB | 64 | 54.16 MiB | 0 |
| **nextjs** | 596.9 | 20.12 ms | 58.86 ms | 115.25 ms | 57 B | 1560.4 ms | — | — | 141.49 MiB | 0 |
| **astro** | 1022.6 | 10.40 ms | 42.77 ms | 79.84 ms | 57 B | 888.2 ms | — | — | 113.77 MiB | 0 |

