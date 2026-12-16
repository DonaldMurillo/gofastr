package main

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log"
	"mime"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

//go:embed static/app.css static/app.js
var staticFS embed.FS

type crumb struct {
	Text    string
	Href    string
	Current bool
}

type pageData struct {
	Title       string
	Path        string
	Crumbs      []crumb
	CSSHash     string
	JSHash      string
	HTMXHash    string
	IsHTMX      bool
	Stats       OverviewStats
	Items       []ServiceItem
	Item        ServiceItem
	Settings    WorkspaceSettings
	Query       string
	Category    string
	Page        int
	TotalPages  int
	Total       int
	StartIdx    int
	EndIdx      int
	PageNumbers []int
}

func main() {
	store := NewStore()

	cssBytes, err := staticFS.ReadFile("static/app.css")
	if err != nil {
		log.Fatal(err)
	}
	jsBytes, err := staticFS.ReadFile("static/app.js")
	if err != nil {
		log.Fatal(err)
	}
	htmxPath := os.Getenv("HTMX_JS_PATH")
	if htmxPath == "" {
		htmxPath = "static/htmx.min.js"
	}
	htmxBytes, err := os.ReadFile(htmxPath)
	if err != nil {
		log.Fatalf("read htmx.min.js from %s: %v (run fetch-htmx.sh or build via Docker/Lima)", htmxPath, err)
	}

	app := &htmxServer{
		store:    store,
		tmpls:    parseTemplates(),
		cssHash:  shortHash(cssBytes),
		jsHash:   shortHash(jsBytes),
		htmxHash: shortHash(htmxBytes),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("GET /static/app.css", serveImmutable("text/css; charset=utf-8", cssBytes))
	mux.HandleFunc("GET /static/app.js", serveImmutable("application/javascript; charset=utf-8", jsBytes))
	mux.HandleFunc("GET /static/htmx.min.js", serveImmutable("application/javascript; charset=utf-8", htmxBytes))
	mux.HandleFunc("GET /{$}", app.handleOverview)
	mux.HandleFunc("GET /catalog", app.handleCatalog)
	mux.HandleFunc("GET /items/{id}", app.handleItem)
	mux.HandleFunc("GET /settings", app.handleSettingsPage)
	mux.HandleFunc("POST /api/items/{id}/favorite", app.handleFavorite)
	mux.HandleFunc("POST /api/settings", app.handleSettingsPost)

	if os.Getenv("BENCH_STATS") == "1" {
		mux.HandleFunc("GET /__bench/stats", handleBenchStats("htmx"))
		mux.HandleFunc("POST /__bench/reset", func(w http.ResponseWriter, r *http.Request) {
			store.Reset()
			w.WriteHeader(http.StatusNoContent)
		})
	}

	log.Fatal(http.ListenAndServe(listenAddr(), gzipMiddleware(mux)))
}

func listenAddr() string {
	port := os.Getenv("PORT")
	if port == "" {
		port = "18080"
	}
	if !strings.HasPrefix(port, ":") {
		port = ":" + port
	}
	return port
}

type htmxServer struct {
	store    *Store
	tmpls    map[string]*template.Template
	cssHash  string
	jsHash   string
	htmxHash string
}

func (s *htmxServer) renderPage(w http.ResponseWriter, r *http.Request, tmplName string, data pageData) {
	data.CSSHash = s.cssHash
	data.JSHash = s.jsHash
	data.HTMXHash = s.htmxHash
	data.IsHTMX = r.Header.Get("HX-Request") == "true"

	target := "layout"
	if data.IsHTMX {
		target = "fragment"
	}
	var buf bytes.Buffer
	if err := s.tmpls[tmplName].ExecuteTemplate(&buf, target, data); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(buf.Bytes())
}

func (s *htmxServer) handleOverview(w http.ResponseWriter, r *http.Request) {
	s.renderPage(w, r, "overview", pageData{
		Title:  "Overview — PulseBench",
		Path:   "/",
		Crumbs: []crumb{{Text: "Overview", Current: true}},
		Stats:  s.store.Stats(),
	})
}

func (s *htmxServer) handleCatalog(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	search := strings.TrimSpace(q.Get("q"))
	category := strings.TrimSpace(q.Get("category"))
	page, _ := strconv.Atoi(q.Get("page"))
	if page < 1 {
		page = 1
	}
	const pageSize = 20
	items, total, totalPages := s.store.List(search, category, page, pageSize)
	if page > totalPages {
		page = totalPages
	}
	startIdx, endIdx := 0, 0
	if total > 0 {
		startIdx = (page-1)*pageSize + 1
		endIdx = startIdx + len(items) - 1
	}
	nums := make([]int, totalPages)
	for i := range nums {
		nums[i] = i + 1
	}
	s.renderPage(w, r, "catalog", pageData{
		Title: "Catalog — PulseBench",
		Path:  "/catalog",
		Crumbs: []crumb{
			{Text: "Overview", Href: "/"},
			{Text: "Catalog", Current: true},
		},
		Items:       items,
		Query:       search,
		Category:    category,
		Page:        page,
		TotalPages:  totalPages,
		Total:       total,
		StartIdx:    startIdx,
		EndIdx:      endIdx,
		PageNumbers: nums,
	})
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

func (s *htmxServer) handleItem(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePositiveIntID(r.PathValue("id"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	it, ok := s.store.Get(id)
	if !ok {
		http.NotFound(w, r)
		return
	}
	s.renderPage(w, r, "item", pageData{
		Title: it.Name + " — PulseBench",
		Path:  fmt.Sprintf("/items/%d", it.ID),
		Crumbs: []crumb{
			{Text: "Overview", Href: "/"},
			{Text: "Catalog", Href: "/catalog"},
			{Text: it.Name, Current: true},
		},
		Item: it,
	})
}

func (s *htmxServer) handleSettingsPage(w http.ResponseWriter, r *http.Request) {
	s.renderPage(w, r, "settings", pageData{
		Title: "Settings — PulseBench",
		Path:  "/settings",
		Crumbs: []crumb{
			{Text: "Overview", Href: "/"},
			{Text: "Settings", Current: true},
		},
		Settings: s.store.Settings(),
	})
}

func (s *htmxServer) handleFavorite(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePositiveIntID(r.PathValue("id"))
	if !ok {
		http.Error(w, "invalid id", http.StatusBadRequest)
		return
	}
	it, ok := s.store.ToggleFavorite(id)
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	label, pressed := "Star", "false"
	if it.Favorited {
		label, pressed = "Starred", "true"
	}
	fmt.Fprintf(w, `<button type="button" class="btn btn--sm" data-bench-fav="%d" aria-pressed="%s" hx-post="/api/items/%d/favorite" hx-target="this" hx-swap="outerHTML">%s</button>`, it.ID, pressed, it.ID, label)
}

func trimSettingsField(s string) string {
	return strings.TrimFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || r == '\uFEFF'
	})
}

var errNonStringFormField = errors.New("form field must be a string")

func parseSettingsFormBody(w http.ResponseWriter, r *http.Request, mediaType string, allowedFields []string) (url.Values, error) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if mediaType == "application/x-www-form-urlencoded" {
		if err := r.ParseForm(); err != nil {
			return nil, err
		}
		return r.PostForm, nil
	}
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		return nil, err
	}
	if r.MultipartForm != nil {
		defer func() { _ = r.MultipartForm.RemoveAll() }()
		for _, k := range allowedFields {
			if len(r.MultipartForm.File[k]) > 0 {
				return nil, errNonStringFormField
			}
		}
		return url.Values(r.MultipartForm.Value), nil
	}
	return url.Values{}, nil
}

func (s *htmxServer) handleSettingsPost(w http.ResponseWriter, r *http.Request) {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || (mediaType != "application/x-www-form-urlencoded" && mediaType != "multipart/form-data") {
		http.Error(w, "unsupported media type", http.StatusUnsupportedMediaType)
		return
	}
	vals, err := parseSettingsFormBody(w, r, mediaType, []string{"workspace_name", "region", "alerts_email"})
	if err != nil {
		status := http.StatusBadRequest
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			status = http.StatusRequestEntityTooLarge
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`<p class="field-error" role="alert" data-bench-form-error="1">Invalid form submission.</p>`))
		return
	}
	name := trimSettingsField(vals.Get("workspace_name"))
	region := vals.Get("region")
	email := trimSettingsField(vals.Get("alerts_email"))

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if utf8.RuneCountInString(name) < 3 {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`<p class="field-error" role="alert" data-bench-form-error="1">Workspace name must be at least 3 characters.</p>`))
		return
	}
	if region != "us-east" && region != "eu-west" && region != "ap-south" {
		region = "us-east"
	}
	s.store.UpdateSettings(WorkspaceSettings{
		WorkspaceName: name,
		Region:        region,
		AlertsEmail:   email,
	})
	fmt.Fprintf(w, `<p class="form-status" role="status" data-bench-form-status="1">Settings saved for %s</p>`, template.HTMLEscapeString(name))
}

func shortHash(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:6])
}

func serveImmutable(contentType string, body []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		_, _ = w.Write(body)
	}
}

type gzipResponseWriter struct {
	http.ResponseWriter
	gz *gzip.Writer
}

func (g *gzipResponseWriter) Write(p []byte) (int, error) {
	return g.gz.Write(p)
}

var gzipPool = sync.Pool{
	New: func() any {
		return gzip.NewWriter(io.Discard)
	},
}

func gzipMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Add("Vary", "Accept-Encoding")
		gz := gzipPool.Get().(*gzip.Writer)
		gz.Reset(w)
		defer func() {
			_ = gz.Close()
			gzipPool.Put(gz)
		}()
		next.ServeHTTP(&gzipResponseWriter{ResponseWriter: w, gz: gz}, r)
	})
}

func parseTemplates() map[string]*template.Template {
	funcs := template.FuncMap{
		"statusClass": func(s string) string {
			switch s {
			case "healthy":
				return "badge--success"
			case "degraded":
				return "badge--warning"
			default:
				return "badge--neutral"
			}
		},
		"pageURL": func(q, cat string, p int) string {
			v := url.Values{}
			if q != "" {
				v.Set("q", q)
			}
			if cat != "" {
				v.Set("category", cat)
			}
			v.Set("page", strconv.Itoa(p))
			return "/catalog?" + v.Encode()
		},
		"add": func(a, b int) int { return a + b },
		"sub": func(a, b int) int { return a - b },
	}

	const baseLayout = `{{define "layout"}}<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width,initial-scale=1">
  <title>{{.Title}}</title>
  <link rel="stylesheet" href="/static/app.css?v={{.CSSHash}}">
  <script src="/static/htmx.min.js?v={{.HTMXHash}}" defer></script>
  <script src="/static/app.js?v={{.JSHash}}" defer></script>
</head>
<body hx-boost="true" hx-target="#main-content" hx-swap="innerHTML">
  <div data-bench-shell="main">
    <header class="site-header" data-bench-header="1">
      <div class="container header-row">
        <a class="brand" href="/">PulseBench</a>
        <nav class="nav" aria-label="Primary" data-bench-nav="1">
          <a href="/">Overview</a>
          <a href="/catalog">Catalog</a>
          <a href="/items/1">Featured Item</a>
          <a href="/settings">Settings</a>
        </nav>
      </div>
    </header>
    <div class="container">
      {{template "crumbs" .}}
      <main id="main-content">{{template "content" .}}</main>
    </div>
  </div>
</body>
</html>{{end}}
{{define "crumbs"}}<nav id="bench-crumbs" aria-label="Breadcrumb" data-bench-crumbs="1"{{if .IsHTMX}} hx-swap-oob="true"{{end}}>
  <ol class="breadcrumbs">{{range .Crumbs}}<li>{{if .Href}}<a href="{{.Href}}">{{.Text}}</a>{{else}}<span aria-current="page">{{.Text}}</span>{{end}}</li>{{end}}</ol>
</nav>{{end}}
{{define "fragment"}}{{template "crumbs" .}}{{template "content" .}}{{end}}`

	pages := map[string]string{
		"overview": `{{define "content"}}
<div class="stack">
  <section class="hero" aria-label="PulseBench Operations">
    <span class="hero-eyebrow">PulseBench</span>
    <h1>PulseBench Operations</h1>
    <p>A multi-route service catalog benchmark comparing SSR, navigation deltas, and interactive updates under 1 vCPU / 1 GiB RAM.</p>
    <div class="cluster">
      <a class="btn btn--primary" href="/catalog">Browse Catalog</a>
      <a class="btn" href="/settings">Workspace Settings</a>
    </div>
  </section>
  <section class="stat-strip" aria-label="Fleet summary">
    <div class="stat-card"><span class="stat-label">Total Services</span><span class="stat-value">{{.Stats.Total}}</span></div>
    <div class="stat-card"><span class="stat-label">Healthy</span><span class="stat-value">{{.Stats.Healthy}}</span></div>
    <div class="stat-card"><span class="stat-label">Favorited</span><span class="stat-value">{{.Stats.Favorited}}</span></div>
    <div class="stat-card"><span class="stat-label">Avg Latency</span><span class="stat-value">{{.Stats.AvgLatency}} ms</span></div>
  </section>
  <div class="grid-2">
    <div class="card">
      <h3>Cluster Health</h3>
      <p class="card-desc">Live status summary across regions.</p>
      <div class="cluster mt-3">
        <span class="badge badge--success"><span class="badge-dot"></span>{{.Stats.Healthy}} healthy</span>
        <span class="badge badge--warning"><span class="badge-dot"></span>{{.Stats.Degraded}} degraded</span>
        <span class="badge badge--neutral"><span class="badge-dot"></span>{{.Stats.Maintenance}} maintenance</span>
      </div>
    </div>
    <div class="card">
      <h3>Runtime Delivery</h3>
      <p class="card-desc">This overview route intentionally omits tables, tabs, disclosures, and forms so first-load CSS and JS stay minimal.</p>
      <p>Navigate to Catalog, Item Detail, or Settings to observe on-demand asset loading.</p>
    </div>
  </div>
</div>
{{end}}`,
		"catalog": `{{define "content"}}
<div class="stack">
  <h1>Service Catalog</h1>
  <form class="filter-bar" action="/catalog" method="GET" data-bench-filter-form="1">
    <div class="field">
      <label for="f-q">Search</label>
      <input id="f-q" name="q" type="text" value="{{.Query}}" placeholder="Filter by name, category, or region" data-bench-search="1">
    </div>
    <div class="field">
      <label for="f-category">Category</label>
      <select id="f-category" name="category">
        <option value=""{{if eq .Category ""}} selected{{end}}>All categories</option>
        <option value="compute"{{if eq .Category "compute"}} selected{{end}}>Compute</option>
        <option value="storage"{{if eq .Category "storage"}} selected{{end}}>Storage</option>
        <option value="network"{{if eq .Category "network"}} selected{{end}}>Network</option>
        <option value="security"{{if eq .Category "security"}} selected{{end}}>Security</option>
      </select>
    </div>
    <button type="submit" class="btn btn--primary">Apply Filters</button>
  </form>
  <div class="table-wrap" data-bench-table="1">
    <table>
      <caption>Registered services</caption>
      <thead>
        <tr><th>Service</th><th>Category</th><th>Region</th><th>Status</th><th class="num">Latency</th><th>Favorite</th></tr>
      </thead>
      <tbody>
        {{range .Items}}
        <tr id="{{.Slug}}">
          <th><a href="/items/{{.ID}}" data-bench-item-link="{{.ID}}">{{.Name}}</a></th>
          <td>{{.Category}}</td>
          <td>{{.Region}}</td>
          <td><span class="badge {{statusClass .Status}}"><span class="badge-dot"></span>{{.Status}}</span></td>
          <td class="num">{{.LatencyMs}} ms</td>
          <td><button type="button" class="btn btn--sm" data-bench-fav="{{.ID}}" aria-pressed="{{if .Favorited}}true{{else}}false{{end}}" hx-post="/api/items/{{.ID}}/favorite" hx-target="this" hx-swap="outerHTML">{{if .Favorited}}Starred{{else}}Star{{end}}</button></td>
        </tr>
        {{end}}
      </tbody>
    </table>
    <div class="table-summary">{{.StartIdx}}–{{.EndIdx}} of {{.Total}} services</div>
  </div>
  <nav class="pagination" aria-label="Pagination" data-bench-pagination="1">
    {{if gt .Page 1}}<a href="{{pageURL .Query .Category (sub .Page 1)}}">Previous</a>{{end}}
    {{range .PageNumbers}}
      {{if eq . $.Page}}<span aria-current="page">{{.}}</span>{{else}}<a href="{{pageURL $.Query $.Category .}}">{{.}}</a>{{end}}
    {{end}}
    {{if lt .Page .TotalPages}}<a href="{{pageURL .Query .Category (add .Page 1)}}">Next</a>{{end}}
  </nav>
</div>
{{end}}`,
		"item": `{{define "content"}}
<div class="stack">
  <div class="card">
    <div class="card-header">
      <div>
        <h1>{{.Item.Name}}</h1>
        <p class="card-desc">{{.Item.Category}} · {{.Item.Region}} · {{.Item.Version}}</p>
      </div>
      <button type="button" class="btn" data-bench-fav="{{.Item.ID}}" aria-pressed="{{if .Item.Favorited}}true{{else}}false{{end}}" hx-post="/api/items/{{.Item.ID}}/favorite" hx-target="this" hx-swap="outerHTML">{{if .Item.Favorited}}Starred{{else}}Star{{end}}</button>
    </div>
    <div class="cluster">
      <span class="badge {{statusClass .Item.Status}}"><span class="badge-dot"></span>{{.Item.Status}}</span>
      <span class="badge badge--info">{{.Item.LatencyMs}} ms p50</span>
      <span class="badge badge--neutral">Owner: {{.Item.Owner}}</span>
    </div>
  </div>
  <div class="tabs" data-bench-tabs="1">
    <div class="tab-list" role="tablist">
      <button type="button" class="tab-btn" role="tab" aria-selected="true" data-tab-index="0">Overview</button>
      <button type="button" class="tab-btn" role="tab" aria-selected="false" data-tab-index="1">Metrics</button>
      <button type="button" class="tab-btn" role="tab" aria-selected="false" data-tab-index="2">Audit</button>
    </div>
    <div class="tab-panel" role="tabpanel" data-tab-panel="0"><p>{{.Item.Name}} serves traffic in {{.Item.Region}} under the {{.Item.Owner}} team.</p></div>
    <div class="tab-panel" role="tabpanel" data-tab-panel="1" hidden><p>Steady-state p50 latency is {{.Item.LatencyMs}} ms across 1 vCPU / 1 GiB nodes.</p></div>
    <div class="tab-panel" role="tabpanel" data-tab-panel="2" hidden><p>Release {{.Item.Version}} verified with zero failing health checks.</p></div>
  </div>
  <details class="disclosure" data-bench-disclosure="1">
    <summary>Technical specifications</summary>
    <p>Slug: {{.Item.Slug}} | Category: {{.Item.Category}} | Region: {{.Item.Region}} | Version: {{.Item.Version}}</p>
  </details>
</div>
{{end}}`,
		"settings": `{{define "content"}}
<div class="stack">
  <h1>Workspace Settings</h1>
  <div class="card">
    <h3>General</h3>
    <p class="card-desc">Server-validated workspace configuration.</p>
    <form class="stack mt-4" action="/api/settings" method="POST" novalidate hx-post="/api/settings" hx-target="#settings-feedback" hx-swap="innerHTML" data-bench-form="1">
      <div class="field">
        <label for="f-ws">Workspace name</label>
        <input id="f-ws" name="workspace_name" type="text" value="{{.Settings.WorkspaceName}}" required data-bench-input="workspace_name">
      </div>
      <div class="field">
        <label for="f-reg">Default region</label>
        <select id="f-reg" name="region">
          <option value="us-east"{{if eq .Settings.Region "us-east"}} selected{{end}}>US East</option>
          <option value="eu-west"{{if eq .Settings.Region "eu-west"}} selected{{end}}>EU West</option>
          <option value="ap-south"{{if eq .Settings.Region "ap-south"}} selected{{end}}>AP South</option>
        </select>
      </div>
      <div class="field">
        <label for="f-email">Alerts email</label>
        <input id="f-email" name="alerts_email" type="text" value="{{.Settings.AlertsEmail}}" data-bench-input="alerts_email">
      </div>
      <div><button type="submit" class="btn btn--primary">Save Settings</button></div>
    </form>
    <div id="settings-feedback"></div>
  </div>
</div>
{{end}}`,
	}

	out := make(map[string]*template.Template, len(pages))
	for name, body := range pages {
		t := template.Must(template.New(name).Funcs(funcs).Parse(baseLayout))
		t = template.Must(t.Parse(body))
		out[name] = t
	}
	return out
}

var _ = io.EOF
