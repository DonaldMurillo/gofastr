package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log"
	"mime"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
)

var mdParser = goldmark.New(goldmark.WithExtensions(extension.GFM))

var gzipPool = sync.Pool{
	New: func() any {
		w, _ := gzip.NewWriterLevel(nil, gzip.BestSpeed)
		return w
	},
}

var tpl = template.Must(template.New("base").Parse(`
{{define "shell"}}<!DOCTYPE html><html lang="en"><head><meta charset="UTF-8"><meta name="viewport" content="width=device-width, initial-scale=1.0"><title>{{.Title}} — FieldNotes</title><style>body{font-family:system-ui,sans-serif;margin:0;color:#0f172a;background:#f8fafc}.wrap{max-width:1080px;margin:0 auto;padding:1.5rem}header{background:#fff;border-bottom:1px solid #e2e8f0;padding:1rem 0}nav a{margin-right:1rem;color:#0f172a;text-decoration:none;font-weight:600}.grid{display:grid;grid-template-columns:repeat(auto-fit,minmax(260px,1fr));gap:1rem}.card{background:#fff;border:1px solid #e2e8f0;border-radius:10px;padding:1rem}.stats{display:grid;grid-template-columns:repeat(4,1fr);gap:.75rem;margin:1rem 0}table{width:100%;border-collapse:collapse;background:#fff;border:1px solid #e2e8f0}th,td{padding:.65rem .8rem;border-bottom:1px solid #e2e8f0;text-align:left}.badge{display:inline-block;padding:.15rem .5rem;border-radius:999px;background:#e0f2fe;font-size:.8rem}.prose pre{background:#0f172a;color:#e2e8f0;padding:1rem;border-radius:8px;overflow:auto}.discussion{margin-top:1rem}.comment{border-top:1px solid #e2e8f0;padding:.75rem 0}</style></head><body><header><div class="wrap"><nav><a href="/">FieldNotes</a><a href="/articles">Articles</a><a href="/articles/42">Featured Note</a></nav></div></header><main class="wrap">{{.Content}}</main></body></html>{{end}}

{{define "home"}}
<section class="card"><h1>FieldNotes Knowledge Base</h1><p>500 indexed engineering articles queried live from SQLite and rendered server-side under 1 vCPU / 1 GiB.</p><p><a href="/articles">Browse Articles</a> · <a href="/articles/42">Read Note #42</a></p></section>
<section class="stats">{{range .Counts}}<div class="card"><div>{{.Category}}</div><strong>{{.Count}}</strong></div>{{end}}</section>
<section class="grid">{{range .Featured}}<article class="card"><h3><a href="/articles/{{.ID}}">{{.Title}}</a></h3><p>{{.AuthorName}} · {{.Category}} · {{.Views}} views</p><p>{{.Summary}}</p></article>{{end}}</section>
<h2>Latest field notes</h2>
<table><thead><tr><th>Article</th><th>Category</th><th>Author</th><th>Status</th><th>Views</th><th>Read</th></tr></thead><tbody>
{{range .Recent}}<tr><td><a href="/articles/{{.ID}}">{{.Title}}</a></td><td>{{.Category}}</td><td>{{.AuthorName}}</td><td><span class="badge">{{.Status}}</span></td><td>{{.Views}}</td><td>{{.ReadingMin}} min</td></tr>{{end}}
</tbody></table>
{{end}}

{{define "articles"}}
<h1>Engineering Field Notes</h1>
<form method="GET" action="/articles" class="card"><input name="q" value="{{.Search}}" placeholder="Search title or summary"><select name="category"><option value="">All categories</option><option value="databases" {{if eq .Category "databases"}}selected{{end}}>Databases</option><option value="architecture" {{if eq .Category "architecture"}}selected{{end}}>Architecture</option><option value="frontend" {{if eq .Category "frontend"}}selected{{end}}>Frontend</option><option value="operations" {{if eq .Category "operations"}}selected{{end}}>Operations</option></select><button type="submit">Search</button></form>
<p>{{.Total}} matching articles (page {{.Page}} of {{.TotalPages}})</p>
<table><thead><tr><th>Article</th><th>Category</th><th>Author</th><th>Status</th><th>Views</th><th>Read</th></tr></thead><tbody>
{{range .Items}}<tr><td><a href="/articles/{{.ID}}">{{.Title}}</a></td><td>{{.Category}}</td><td>{{.AuthorName}}</td><td><span class="badge">{{.Status}}</span></td><td>{{.Views}}</td><td>{{.ReadingMin}} min</td></tr>{{end}}
</tbody></table>
{{end}}

{{define "article"}}
<article class="card">
<h1>{{.Article.Title}}</h1>
<p>{{.Article.AuthorName}} ({{.Article.AuthorRole}}) · {{.Article.PublishedAt}} · {{.Article.ReadingMin}} min read · <span class="badge">{{.Article.Category}}</span> · {{.Article.Views}} views</p>
<div class="prose">{{.BodyHTML}}</div>
</article>
<section class="card discussion"><h2>Discussion ({{len .Comments}})</h2>
{{range .Comments}}<div class="comment"><strong>{{.AuthorName}}</strong> <small>{{.CreatedAt}}</small><p>{{.Body}}</p></div>{{end}}
</section>
{{end}}
`))

func renderPage(w http.ResponseWriter, r *http.Request, title, name string, data any) {
	var inner bytes.Buffer
	if err := tpl.ExecuteTemplate(&inner, name, data); err != nil {
		http.Error(w, "render error", http.StatusInternalServerError)
		return
	}
	var doc bytes.Buffer
	if err := tpl.ExecuteTemplate(&doc, "shell", map[string]any{
		"Title":   title,
		"Content": template.HTML(inner.String()),
	}); err != nil {
		http.Error(w, "shell error", http.StatusInternalServerError)
		return
	}
	writeGzipHTML(w, r, doc.Bytes())
}

func writeGzipHTML(w http.ResponseWriter, r *http.Request, body []byte) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") && len(body) >= 256 {
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Add("Vary", "Accept-Encoding")
		gz := gzipPool.Get().(*gzip.Writer)
		gz.Reset(w)
		_, _ = gz.Write(body)
		_ = gz.Close()
		gzipPool.Put(gz)
		return
	}
	_, _ = w.Write(body)
}

func handleHome(store *ArticleDB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		counts, featured, recent, err := store.HomeData(r.Context())
		if err != nil {
			log.Printf("home query failed: %v", err)
			http.Error(w, "database error", http.StatusInternalServerError)
			return
		}
		renderPage(w, r, "Home", "home", map[string]any{
			"Counts":   counts,
			"Featured": featured,
			"Recent":   recent,
		})
	}
}

func handleArticles(store *ArticleDB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		search := strings.TrimSpace(q.Get("q"))
		cat := strings.TrimSpace(q.Get("category"))
		page, _ := strconv.Atoi(q.Get("page"))
		if page < 1 {
			page = 1
		}
		items, total, totalPages, err := store.SearchArticles(r.Context(), search, cat, page, 20)
		if err != nil {
			log.Printf("search articles failed: %v", err)
			http.Error(w, "database error", http.StatusInternalServerError)
			return
		}
		if page > totalPages {
			page = totalPages
		}
		renderPage(w, r, "Articles", "articles", map[string]any{
			"Search":     search,
			"Category":   cat,
			"Page":       page,
			"Total":      total,
			"TotalPages": totalPages,
			"Items":      items,
		})
	}
}

func parsePositiveIntID(raw string) (int, bool) {
	if len(raw) == 0 || raw[0] < '1' || raw[0] > '9' {
		return 0, false
	}
	for i := 1; i < len(raw); i++ {
		if raw[i] < '0' || raw[i] > '9' {
			return 0, false
		}
	}
	id, err := strconv.Atoi(raw)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

func handleArticleDetail(store *ArticleDB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := parsePositiveIntID(r.PathValue("id"))
		if !ok {
			http.Error(w, "bad id", http.StatusBadRequest)
			return
		}
		ar, comments, ok, err := store.GetArticle(r.Context(), id)
		if err != nil {
			log.Printf("get article %d failed: %v", id, err)
			http.Error(w, "database error", http.StatusInternalServerError)
			return
		}
		if !ok {
			http.NotFound(w, r)
			return
		}
		var mdBuf bytes.Buffer
		if err := mdParser.Convert([]byte(ar.BodyMD), &mdBuf); err != nil {
			http.Error(w, "markdown error", http.StatusInternalServerError)
			return
		}
		renderPage(w, r, ar.Title, "article", map[string]any{
			"Article":  ar,
			"BodyHTML": template.HTML(mdBuf.String()),
			"Comments": comments,
		})
	}
}

func decodeStrictJSONBody(w http.ResponseWriter, r *http.Request, dst any) int {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return http.StatusRequestEntityTooLarge
		}
		return http.StatusBadRequest
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return http.StatusBadRequest
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return http.StatusBadRequest
	}
	return 0
}

func handleAddComment(store *ArticleDB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := parsePositiveIntID(r.PathValue("id"))
		if !ok {
			http.Error(w, "bad id", http.StatusBadRequest)
			return
		}
		mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || mediaType != "application/json" {
			http.Error(w, "unsupported media type", http.StatusUnsupportedMediaType)
			return
		}
		var payload struct {
			AuthorName string `json:"author_name"`
			Body       string `json:"body"`
		}
		if status := decodeStrictJSONBody(w, r, &payload); status != 0 {
			http.Error(w, http.StatusText(status), status)
			return
		}
		author := strings.TrimSpace(payload.AuthorName)
		body := strings.TrimSpace(payload.Body)
		if author == "" || body == "" {
			http.Error(w, "author_name and body required", http.StatusBadRequest)
			return
		}
		cid, err := store.AddComment(r.Context(), id, author, body)
		if errors.Is(err, ErrArticleNotFound) {
			http.Error(w, "article not found", http.StatusNotFound)
			return
		}
		if err != nil {
			log.Printf("add comment for article %d failed: %v", id, err)
			http.Error(w, "write failed", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": cid, "article_id": id, "author_name": author})
	}
}

func newMux(store *ArticleDB, benchStats bool) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("GET /{$}", handleHome(store))
	mux.HandleFunc("GET /articles", handleArticles(store))
	mux.HandleFunc("GET /articles/{id}", handleArticleDetail(store))
	mux.HandleFunc("POST /api/articles/{id}/comments", handleAddComment(store))
	if benchStats {
		mux.HandleFunc("GET /__bench/stats", handleBenchStats("htmx"))
		mux.HandleFunc("POST /__bench/reset", func(w http.ResponseWriter, r *http.Request) {
			if err := store.ResetComments(r.Context()); err != nil {
				log.Printf("bench reset failed: %v", err)
				http.Error(w, "reset failed", http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		})
	}
	return mux
}

func main() {
	dbPath := os.Getenv("DB_PATH")
	if dbPath == "" {
		dbPath = "/tmp/fieldnotes-htmx.db"
	}
	store, err := OpenArticleDB(dbPath)
	if err != nil {
		log.Fatalf("open sqlite db: %v", err)
	}

	mux := newMux(store, os.Getenv("BENCH_STATS") == "1")

	port := os.Getenv("PORT")
	if port == "" {
		port = "18080"
	}
	fmt.Printf("FieldNotes HTMX listening on :%s\n", port)
	log.Fatal(http.ListenAndServe(":"+port, mux))
}
