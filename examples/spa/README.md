# GoFastr SPA example

A single-page application demo with **Vue 3 + Vue Router 4** (served locally, zero build step) backed by a GoFastr JSON API.

## Architecture

- **Backend**: GoFastr entities auto-generate JSON CRUD endpoints under `/api/articles`, `/api/projects`
- **Frontend**: Vue 3 + Vue Router 4 served from the same origin, with no npm and no build step
- **Routing**: Vue Router with `createWebHistory()`, so URLs are real paths, not hash fragments
- **Serving**: Static files with **SPA mode**, where unmatched paths fall back to `index.html`

## How it works

Entity CRUD routes are mounted under `/api/` so they don't conflict with Vue Router's client-side routes:

| Server Route | Type | Handler |
|---|---|---|
| `/` | SPA | Serves `index.html` |
| `/articles` | SPA | Serves `index.html` → Vue Router renders `ArticleList` |
| `/articles/:id` | SPA | Serves `index.html` → Vue Router renders `ArticleDetail` |
| `/projects` | SPA | Serves `index.html` → Vue Router renders `ProjectList` |
| `/about` | SPA | Serves `index.html` → Vue Router renders `About` |
| `/api/articles` | API | JSON: list articles |
| `/api/articles/:id` | API | JSON: get article |
| `/api/projects` | API | JSON: list projects |
| `/api/site` | API | JSON: site metadata |
| `/style.css`, `/app.js` | Static | Served from `static/` dir |

## Running

```bash
cd examples/spa
gofastr dev          # or: go run .
# Open http://localhost:3090 (or the address the banner prints)
```

## Tech

- **Vue 3**: `static/lib/vue-3.5.30.min.js`
- **Vue Router 4**: `static/lib/vue-router-4.6.4.min.js`
- **GoFastr**: entity CRUD, auto-migration, SPA static serving

The files in `static/lib` are the MIT-licensed production builds from the
`vue@3.5.30` and `vue-router@4.6.4` npm packages, with their licenses. The
example uses Vue render functions so it can run with the default content
security policy and no connection to a CDN.

## Verify before pushing

Run `gofastr verify examples/spa` from the repository root. See
[the example checks](../README.md#check-an-example) for coverage and production requirements.
