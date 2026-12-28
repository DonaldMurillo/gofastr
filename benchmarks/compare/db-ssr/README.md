# FieldNotes — SQLite DB + Markdown-to-HTML SSR Comparative Benchmark

This third comparative suite measures a realistic database-backed content and engineering knowledge base across **GoFastr**, **HTMX + Go (`html/template`)**, **Next.js 15**, and **Astro 7.4** under the same **1 vCPU / 1 GiB RAM (no swap)** Docker constraint.

## Why this suite exists

The `barebones` and `full-ui` suites use an in-memory Go/JS slice so framework rendering overhead is isolated. Real SSR apps — especially the CMS, documentation, and editorial apps that Astro and Next.js target — query a real database and compile Markdown to HTML on the server.

## Identical dataset & SQLite configuration

Every stack seeds an identical SQLite database at startup (`WAL` mode, `synchronous=NORMAL`, `busy_timeout=5000`, `cache_size=-16000`, identical indexes):

- `authors` (6 rows)
- `articles` (500 rows across 4 categories with `1,869`–`1,895`-byte GFM Markdown bodies — measured article `/articles/42` is `1,881` UTF-8 bytes / `1.84 KiB` — containing `##`/`###` headings, blockquote, fenced Go code block, 5×4 Markdown table, and operational checklist; live Markdown-to-HTML compilation runs on `/articles/{id}` detail requests, while `/` and `/articles` run SQLite queries without rendering full article bodies)
- `comments` (1,500 initial rows, reset after each workload via `/__bench/reset`)

| Stack | SQLite Driver | Markdown-to-HTML Engine | SSR Layer |
|---|---|---|---|
| **GoFastr** | `modernc.org/sqlite` (pure Go) | `ui.MarkdownNode` (`core/markdown` + syntax-highlighted `CodeBlock` + scrollable table wrappers) | `render.Node` + full default security/CSP/timeout/session middleware |
| **HTMX + Go** | `modernc.org/sqlite` (pure Go) | `github.com/yuin/goldmark` (GFM) | Go `html/template` + gzip |
| **Next.js 15** | Node 22 built-in `node:sqlite` (`DatabaseSync`, C `libsqlite3`) | `marked` (GFM) | React 19 Server Components (`force-dynamic`, standalone) |
| **Astro 7.4** | Node 22 built-in `node:sqlite` (`DatabaseSync`, C `libsqlite3`) | `marked` (GFM) | Astro Node SSR adapter + gzip |

## Workloads

1. **`ssr_home` (`GET /`):** 3 live SQL queries (`GROUP BY category`, top 6 featured articles `JOIN authors`, 10 latest articles `JOIN authors`) → full SSR HTML.
2. **`ssr_catalog_db` (`GET /articles?q=replication&category=databases&page=2`):** filtered `COUNT(*)` + paginated `JOIN` (`LIMIT 20 OFFSET 20`) → full SSR table HTML.
3. **`ssr_article_md` (`GET /articles/42`):** article + author `JOIN` + latest 20 comments + **live server-side Markdown-to-HTML compilation** on every request (no pre-rendered HTML cache).
4. **`db_comment_write` (`POST /api/articles/42/comments`):** JSON decode + transactional SQLite `INSERT` in WAL mode (`201 Created`).

## Committed Results

- Latest 4-stack run on current `main` (1 vCPU / 1 GiB RAM, no swap, Docker `linux/arm64`, Astro 7.4.7): [`results/2026-12-28-docker-1vcpu-1gib/REPORT.md`](results/2026-12-28-docker-1vcpu-1gib/REPORT.md), summarized in [`../RESULTS.md` section 3.6](../RESULTS.md#36-current-main-2026-12-28-docker-linuxarm64).
- Memory-pass run (1 vCPU / 1 GiB RAM, no swap, Docker `linux/amd64`, Astro 7.4.7): [`../RESULTS.md` section 3.5](../RESULTS.md#35-production-memory--runtime-footprint-pass-2026-12-27-docker-linuxamd64) (raw `*.load.json` captures in [`results/2026-12-27-docker-1vcpu-1gib/`](results/2026-12-27-docker-1vcpu-1gib/)).
- Earlier baseline run (Astro 5.9.3 / `@astrojs/node` 9.2.2): [`results/2026-12-12-docker-1vcpu-1gib/REPORT.md`](results/2026-12-12-docker-1vcpu-1gib/REPORT.md).
- Unified results across all three suites: [`../RESULTS.md`](../RESULTS.md).

## Reproducing

```powershell
.\benchmarks\compare\db-ssr\run.ps1
```
