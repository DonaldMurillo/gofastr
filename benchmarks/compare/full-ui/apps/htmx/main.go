package main

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

//go:embed static/app.js static/theme-init.js
var embeddedJS embed.FS

type crumb struct {
	Text    string
	Href    string
	Current bool
}

type paletteCmd struct {
	Label string `json:"label"`
	Href  string `json:"href"`
	Meta  string `json:"meta"`
}

type pageData struct {
	Title        string
	Path         string
	Crumbs       []crumb
	CSSHash      string
	JSHash       string
	HTMXHash     string
	FocusHash    string
	AlpineHash   string
	CommandsJSON template.JS
	IsHTMX       bool
	Stats        OverviewStats
	Items        []ServiceItem
	Item         ServiceItem
	ChartSVG     template.HTML
	Settings     WorkspaceSettings
	Query        string
	Category     string
	Page         int
	TotalPages   int
	Total        int
	StartIdx     int
	EndIdx       int
	PageNumbers  []int
}

func main() {
	store := NewStore()

	staticDir := os.Getenv("STATIC_DIR")
	if staticDir == "" {
		staticDir = "static"
	}
	cssBytes := mustRead(filepath.Join(staticDir, "app.css"))
	htmxBytes := mustRead(filepath.Join(staticDir, "htmx.min.js"))
	focusBytes := mustRead(filepath.Join(staticDir, "alpine-focus.min.js"))
	alpineBytes := mustRead(filepath.Join(staticDir, "alpine.min.js"))
	jsBytes, err := embeddedJS.ReadFile("static/app.js")
	if err != nil {
		log.Fatal(err)
	}
	themeInitBytes, err := embeddedJS.ReadFile("static/theme-init.js")
	if err != nil {
		log.Fatal(err)
	}

	app := &htmxServer{
		store:      store,
		tmpls:      parseTemplates(),
		cssHash:    shortHash(cssBytes),
		jsHash:     shortHash(jsBytes),
		htmxHash:   shortHash(htmxBytes),
		focusHash:  shortHash(focusBytes),
		alpineHash: shortHash(alpineBytes),
		cmdsRaw:    buildCommandsJSON(store),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("GET /static/app.css", serveImmutable("text/css; charset=utf-8", cssBytes))
	mux.HandleFunc("GET /static/app.js", serveImmutable("application/javascript; charset=utf-8", jsBytes))
	mux.HandleFunc("GET /static/theme-init.js", serveImmutable("application/javascript; charset=utf-8", themeInitBytes))
	mux.HandleFunc("GET /static/htmx.min.js", serveImmutable("application/javascript; charset=utf-8", htmxBytes))
	mux.HandleFunc("GET /static/alpine-focus.min.js", serveImmutable("application/javascript; charset=utf-8", focusBytes))
	mux.HandleFunc("GET /static/alpine.min.js", serveImmutable("application/javascript; charset=utf-8", alpineBytes))
	mux.HandleFunc("GET /{$}", app.handleOverview)
	mux.HandleFunc("GET /catalog", app.handleCatalog)
	mux.HandleFunc("GET /items/{id}", app.handleItem)
	mux.HandleFunc("GET /settings", app.handleSettingsPage)
	mux.HandleFunc("POST /api/items/{id}/favorite", app.handleFavorite)
	mux.HandleFunc("POST /api/items/{id}/archive", app.handleArchive)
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

func buildCommandsJSON(store *Store) []byte {
	paletteItems := store.PaletteCommands()
	cmds := make([]paletteCmd, 0, len(paletteItems)+3)
	cmds = append(cmds,
		paletteCmd{Label: "Overview", Href: "/", Meta: "Route"},
		paletteCmd{Label: "Service Catalog", Href: "/catalog", Meta: "Route"},
		paletteCmd{Label: "Workspace Settings", Href: "/settings", Meta: "Route"},
	)
	for _, it := range paletteItems {
		cmds = append(cmds, paletteCmd{
			Label: it.Name,
			Href:  fmt.Sprintf("/items/%d", it.ID),
			Meta:  it.Category + " · " + it.Region,
		})
	}
	raw, _ := json.Marshal(cmds)
	return raw
}

type htmxServer struct {
	store      *Store
	tmpls      map[string]*template.Template
	cssHash    string
	jsHash     string
	htmxHash   string
	focusHash  string
	alpineHash string
	cmdsRaw    []byte
}

func (s *htmxServer) renderPage(w http.ResponseWriter, r *http.Request, tmplName string, data pageData) {
	data.CSSHash = s.cssHash
	data.JSHash = s.jsHash
	data.HTMXHash = s.htmxHash
	data.FocusHash = s.focusHash
	data.AlpineHash = s.alpineHash
	data.CommandsJSON = template.JS(s.cmdsRaw)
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
		Item:     it,
		ChartSVG: renderLineChartSVG(it.LatencyHistory),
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
	cls := "inline-flex items-center rounded-md border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 px-2.5 py-1 text-xs font-medium text-slate-700 dark:text-slate-200 hover:bg-slate-50"
	if it.Favorited {
		label, pressed = "Starred", "true"
		cls = "inline-flex items-center rounded-md border border-teal-700 bg-teal-700 px-2.5 py-1 text-xs font-medium text-white"
	}
	fmt.Fprintf(w, `<button type="button" class="%s" data-bench-fav="%d" aria-pressed="%s" hx-post="/api/items/%d/favorite" hx-target="this" hx-swap="outerHTML">%s</button>`, cls, it.ID, pressed, it.ID, label)
}

func (s *htmxServer) handleArchive(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePositiveIntID(r.PathValue("id"))
	if !ok {
		http.Error(w, "invalid id", http.StatusBadRequest)
		return
	}
	it, ok := s.store.Archive(id)
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"id": it.ID, "archived": true})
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
	vals, err := parseSettingsFormBody(w, r, mediaType, []string{"workspace_name", "region", "alerts_email", "api_key", "maintenance_date"})
	if err != nil {
		status := http.StatusBadRequest
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			status = http.StatusRequestEntityTooLarge
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`<p class="text-sm text-red-600 dark:text-red-400 mt-2" role="alert" data-bench-form-error="1">Invalid form submission.</p>`))
		return
	}
	name := trimSettingsField(vals.Get("workspace_name"))
	region := vals.Get("region")
	email := trimSettingsField(vals.Get("alerts_email"))
	apiKey := vals.Get("api_key")
	maint := vals.Get("maintenance_date")

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if utf8.RuneCountInString(name) < 3 {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`<p class="text-sm text-red-600 dark:text-red-400 mt-2" role="alert" data-bench-form-error="1">Workspace name must be at least 3 characters.</p>`))
		return
	}
	if region != "us-east" && region != "eu-west" && region != "ap-south" {
		region = "us-east"
	}
	s.store.UpdateSettings(WorkspaceSettings{
		WorkspaceName:   name,
		Region:          region,
		AlertsEmail:     email,
		APIKey:          apiKey,
		MaintenanceDate: maint,
	})
	fmt.Fprintf(w, `<p class="text-sm font-medium text-emerald-700 dark:text-emerald-400 mt-2" role="status" data-bench-form-status="1">Settings saved for %s</p>`, template.HTMLEscapeString(name))
}

func mustRead(p string) []byte {
	b, err := os.ReadFile(p)
	if err != nil {
		log.Fatalf("read %s: %v", p, err)
	}
	return b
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

func renderLineChartSVG(values []float64) template.HTML {
	if len(values) < 2 {
		return ""
	}
	maxVal := 1.0
	for _, v := range values {
		if v > maxVal {
			maxVal = v
		}
	}
	const w, h, pad = 640.0, 200.0, 24.0
	var pts strings.Builder
	var area strings.Builder
	area.WriteString(fmt.Sprintf("%.1f,%.1f ", pad, h-pad))
	for i, v := range values {
		x := pad + (float64(i)/float64(len(values)-1))*(w-2*pad)
		y := (h - pad) - (v/maxVal)*(h-2*pad)
		pts.WriteString(fmt.Sprintf("%.1f,%.1f ", x, y))
		area.WriteString(fmt.Sprintf("%.1f,%.1f ", x, y))
	}
	area.WriteString(fmt.Sprintf("%.1f,%.1f", w-pad, h-pad))
	svg := fmt.Sprintf(
		`<svg viewBox="0 0 640 200" class="w-full h-48 text-teal-600 dark:text-teal-400" role="img" aria-label="24h latency chart">`+
			`<polygon points="%s" fill="currentColor" fill-opacity="0.12"/>`+
			`<polyline points="%s" fill="none" stroke="currentColor" stroke-width="2.5" stroke-linejoin="round" stroke-linecap="round"/>`+
			`</svg>`,
		area.String(), pts.String(),
	)
	return template.HTML(svg)
}

func parseTemplates() map[string]*template.Template {
	funcs := template.FuncMap{
		"statusClass": func(s string) string {
			switch s {
			case "healthy":
				return "bg-emerald-100 text-emerald-800 dark:bg-emerald-950 dark:text-emerald-300"
			case "degraded":
				return "bg-amber-100 text-amber-800 dark:bg-amber-950 dark:text-amber-300"
			default:
				return "bg-slate-100 text-slate-700 dark:bg-slate-800 dark:text-slate-300"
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
  <script src="/static/theme-init.js"></script>
  <link rel="stylesheet" href="/static/app.css?v={{.CSSHash}}">
  <script src="/static/htmx.min.js?v={{.HTMXHash}}" defer></script>
  <script src="/static/app.js?v={{.JSHash}}" defer></script>
  <script src="/static/alpine-focus.min.js?v={{.FocusHash}}" defer></script>
  <script src="/static/alpine.min.js?v={{.AlpineHash}}" defer></script>
</head>
<body class="min-h-screen bg-white text-slate-900 dark:bg-slate-950 dark:text-slate-100 antialiased" hx-boost="true" hx-target="#main-content" hx-swap="innerHTML" x-data='pulseShell({{.CommandsJSON}})'>
  <div data-bench-shell="main">
    <header class="border-b border-slate-200 dark:border-slate-800 bg-white/90 dark:bg-slate-950/90 backdrop-blur" data-bench-header="1">
      <div class="mx-auto max-w-5xl px-5 py-3 flex items-center justify-between gap-4">
        <div class="flex items-center gap-6">
          <a class="font-bold tracking-tight text-slate-900 dark:text-white" href="/">PulseBench</a>
          <nav class="flex items-center gap-4 text-sm font-medium text-slate-600 dark:text-slate-300" aria-label="Primary" data-bench-nav="1">
            <a class="hover:text-slate-900 dark:hover:text-white" href="/">Overview</a>
            <a class="hover:text-slate-900 dark:hover:text-white" href="/catalog">Catalog</a>
            <a class="hover:text-slate-900 dark:hover:text-white" href="/items/1">Featured Item</a>
            <a class="hover:text-slate-900 dark:hover:text-white" href="/settings">Settings</a>
          </nav>
        </div>
        <div class="flex items-center gap-2">
          <button type="button" class="inline-flex items-center gap-2 rounded-md border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-900 px-3 py-1.5 text-xs text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800" data-bench-cmd-trigger="1" @click="openPalette()">
            <span>Search…</span><kbd class="rounded border border-slate-300 dark:border-slate-700 px-1 text-[10px]">Ctrl K</kbd>
          </button>
          <button type="button" class="inline-flex items-center rounded-md border border-slate-300 dark:border-slate-700 px-2.5 py-1.5 text-xs font-medium text-slate-700 dark:text-slate-200 hover:bg-slate-100 dark:hover:bg-slate-800" data-bench-theme-toggle="1" @click="toggleTheme()" :aria-label="dark ? 'Switch to light mode' : 'Switch to dark mode'" x-text="dark ? 'Light' : 'Dark'">Dark</button>
        </div>
      </div>
    </header>
    <div class="mx-auto max-w-5xl px-5 py-4">
      {{template "crumbs" .}}
      <main id="main-content" class="mt-4">{{template "content" .}}</main>
    </div>

    <!-- Command Palette Modal -->
    <div x-show="paletteOpen" x-cloak class="fixed inset-0 z-50 flex items-start justify-center bg-slate-950/50 pt-20 p-4" @keydown.escape.window="if (paletteOpen) closePalette()" @click.self="closePalette()">
      <div role="dialog" aria-modal="true" aria-label="Command palette" x-trap.noscroll="paletteOpen" data-bench-cmd-panel="1" class="w-full max-w-lg rounded-xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900 shadow-2xl overflow-hidden">
        <div class="border-b border-slate-200 dark:border-slate-800 p-3">
          <input type="text" x-model="paletteQuery" @keydown="paletteKey($event)" placeholder="Jump to service or route…" data-bench-cmd-input="1" class="w-full bg-transparent text-sm text-slate-900 dark:text-white outline-none">
        </div>
        <ul role="listbox" class="max-h-72 overflow-y-auto divide-y divide-slate-100 dark:divide-slate-800">
          <template x-for="(cmd, idx) in filteredCommands()" :key="cmd.href">
            <li role="option" :aria-selected="idx === paletteIdx ? 'true' : 'false'" :class="idx === paletteIdx ? 'bg-teal-50 dark:bg-teal-950/40' : ''" class="flex items-center justify-between px-4 py-2.5 text-sm cursor-pointer" @click="paletteIdx = idx; paletteKey({key:'Enter', preventDefault(){}})">
              <span x-text="cmd.label" class="font-medium"></span>
              <span x-text="cmd.meta" class="text-xs text-slate-500"></span>
            </li>
          </template>
        </ul>
      </div>
    </div>

    <!-- Accessible Confirm Dialog -->
    <div x-show="confirmOpen" x-cloak class="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/50 p-4" @keydown.escape.window="if (confirmOpen) cancelConfirm()" @click.self="cancelConfirm()">
      <div role="alertdialog" aria-modal="true" x-trap.noscroll="confirmOpen" data-bench-confirm-dialog="1" class="w-full max-w-md rounded-xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900 p-6 shadow-2xl">
        <h2 class="text-base font-semibold text-slate-900 dark:text-white" x-text="confirmTitle"></h2>
        <p class="mt-2 text-sm text-slate-600 dark:text-slate-300" x-text="confirmMessage"></p>
        <div class="mt-5 flex justify-end gap-2">
          <button type="button" class="rounded-md border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-sm font-medium" @click="cancelConfirm()">Cancel</button>
          <button type="button" data-bench-confirm-accept="1" class="rounded-md bg-red-600 px-3 py-1.5 text-sm font-medium text-white hover:bg-red-700" @click="acceptConfirm()">Archive</button>
        </div>
      </div>
    </div>

    <!-- Toast Region -->
    <div aria-live="polite" class="fixed bottom-4 right-4 z-50 flex flex-col gap-2">
      <template x-for="t in toasts" :key="t.id">
        <div role="status" data-bench-toast="1" class="rounded-lg border border-slate-200 dark:border-slate-700 bg-slate-900 text-white dark:bg-slate-100 dark:text-slate-900 px-4 py-2.5 text-sm font-medium shadow-lg" x-text="t.title"></div>
      </template>
    </div>
  </div>
</body>
</html>{{end}}
{{define "crumbs"}}<nav id="bench-crumbs" aria-label="Breadcrumb" data-bench-crumbs="1"{{if .IsHTMX}} hx-swap-oob="true"{{end}}>
  <ol class="flex items-center gap-2 text-sm text-slate-500 dark:text-slate-400">{{range $i, $c := .Crumbs}}{{if $i}}<li aria-hidden="true">/</li>{{end}}<li>{{if $c.Href}}<a class="hover:text-slate-900 dark:hover:text-white" href="{{$c.Href}}">{{$c.Text}}</a>{{else}}<span aria-current="page" class="text-slate-900 dark:text-white font-medium">{{$c.Text}}</span>{{end}}</li>{{end}}</ol>
</nav>{{end}}
{{define "fragment"}}{{template "crumbs" .}}{{template "content" .}}{{end}}`

	pages := map[string]string{
		"overview": `{{define "content"}}
<div class="flex flex-col gap-6">
  <section class="rounded-xl border border-slate-200 dark:border-slate-800 bg-slate-50 dark:bg-slate-900 p-8" aria-label="PulseBench Operations">
    <span class="inline-block text-xs font-semibold uppercase tracking-wider text-teal-700 dark:text-teal-400">PulseBench Full-UI</span>
    <h1 class="mt-2 text-3xl font-bold tracking-tight">PulseBench Operations</h1>
    <p class="mt-2 max-w-2xl text-slate-600 dark:text-slate-300">Apples-to-apples rich UI benchmark comparing design systems, modals, command palettes, charts, keyboard a11y, and runtime tree-shaking under 1 vCPU / 1 GiB.</p>
    <div class="mt-5 flex flex-wrap gap-3">
      <a class="inline-flex items-center rounded-md bg-teal-700 px-4 py-2 text-sm font-medium text-white hover:bg-teal-800" href="/catalog">Browse Catalog</a>
      <a class="inline-flex items-center rounded-md border border-slate-300 dark:border-slate-700 px-4 py-2 text-sm font-medium hover:bg-slate-100 dark:hover:bg-slate-800" href="/settings">Workspace Settings</a>
    </div>
  </section>
  <section class="grid grid-cols-2 md:grid-cols-4 gap-4 rounded-xl border border-slate-200 dark:border-slate-800 p-5" aria-label="Fleet summary">
    <div><div class="text-xs text-slate-500">Active Services</div><div class="mt-1 text-2xl font-bold">{{.Stats.Total}}</div></div>
    <div><div class="text-xs text-slate-500">Healthy</div><div class="mt-1 text-2xl font-bold">{{.Stats.Healthy}}</div></div>
    <div><div class="text-xs text-slate-500">Favorited</div><div class="mt-1 text-2xl font-bold">{{.Stats.Favorited}}</div></div>
    <div><div class="text-xs text-slate-500">Avg Latency</div><div class="mt-1 text-2xl font-bold">{{.Stats.AvgLatency}} ms</div></div>
  </section>
  <div class="grid md:grid-cols-2 gap-4">
    <div class="rounded-xl border border-slate-200 dark:border-slate-800 p-5">
      <h3 class="font-semibold">Cluster Health</h3>
      <p class="text-sm text-slate-500 mt-1">Live status summary across regions.</p>
      <div class="mt-3 flex flex-wrap gap-2">
        <span class="inline-flex items-center gap-1.5 rounded-full px-2.5 py-0.5 text-xs font-semibold bg-emerald-100 text-emerald-800 dark:bg-emerald-950 dark:text-emerald-300">{{.Stats.Healthy}} healthy</span>
        <span class="inline-flex items-center gap-1.5 rounded-full px-2.5 py-0.5 text-xs font-semibold bg-amber-100 text-amber-800 dark:bg-amber-950 dark:text-amber-300">{{.Stats.Degraded}} degraded</span>
        <span class="inline-flex items-center gap-1.5 rounded-full px-2.5 py-0.5 text-xs font-semibold bg-slate-100 text-slate-700 dark:bg-slate-800 dark:text-slate-300">{{.Stats.Maintenance}} maintenance</span>
      </div>
    </div>
    <div class="rounded-xl border border-slate-200 dark:border-slate-800 p-5">
      <h3 class="font-semibold">On-Demand Components</h3>
      <p class="text-sm text-slate-500 mt-1">Tables, confirm modals, charts, tabs, copy buttons, password inputs, and form validation stay off this initial route.</p>
      <p class="mt-3 text-sm text-slate-600 dark:text-slate-300">Use the top nav or press Ctrl+K to jump directly to any service.</p>
    </div>
  </div>
</div>
{{end}}`,
		"catalog": `{{define "content"}}
<div class="flex flex-col gap-5">
  <h1 class="text-2xl font-bold">Service Catalog</h1>
  <form class="flex flex-wrap items-end gap-3 rounded-xl border border-slate-200 dark:border-slate-800 bg-slate-50 dark:bg-slate-900 p-4" action="/catalog" method="GET" data-bench-filter-form="1">
    <div class="flex flex-col gap-1 min-w-56">
      <label for="f-q" class="text-xs font-medium">Search</label>
      <input id="f-q" name="q" type="text" value="{{.Query}}" placeholder="Filter by name, category, or region" data-bench-search="1" class="rounded-md border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-950 px-3 py-1.5 text-sm">
    </div>
    <div class="flex flex-col gap-1 min-w-44">
      <label for="f-category" class="text-xs font-medium">Category</label>
      <select id="f-category" name="category" class="rounded-md border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-950 px-3 py-1.5 text-sm">
        <option value=""{{if eq .Category ""}} selected{{end}}>All categories</option>
        <option value="compute"{{if eq .Category "compute"}} selected{{end}}>Compute</option>
        <option value="storage"{{if eq .Category "storage"}} selected{{end}}>Storage</option>
        <option value="network"{{if eq .Category "network"}} selected{{end}}>Network</option>
        <option value="security"{{if eq .Category "security"}} selected{{end}}>Security</option>
      </select>
    </div>
    <button type="submit" class="rounded-md bg-teal-700 px-4 py-1.5 text-sm font-medium text-white hover:bg-teal-800">Apply Filters</button>
  </form>
  <div class="overflow-x-auto rounded-xl border border-slate-200 dark:border-slate-800" data-bench-table="1">
    <table class="w-full text-left text-sm">
      <caption class="border-b border-slate-200 dark:border-slate-800 px-4 py-3 text-left font-semibold">Registered services</caption>
      <thead class="bg-slate-50 dark:bg-slate-900 text-xs uppercase text-slate-500">
        <tr><th class="px-4 py-2.5">Service</th><th class="px-4 py-2.5">Category</th><th class="px-4 py-2.5">Region</th><th class="px-4 py-2.5">Status</th><th class="px-4 py-2.5 text-right">Latency</th><th class="px-4 py-2.5">Actions</th></tr>
      </thead>
      <tbody class="divide-y divide-slate-200 dark:divide-slate-800">
        {{range .Items}}
        <tr id="{{.Slug}}">
          <th class="px-4 py-2.5 font-medium"><a class="text-teal-700 dark:text-teal-400 hover:underline" href="/items/{{.ID}}" data-bench-item-link="{{.ID}}">{{.Name}}</a></th>
          <td class="px-4 py-2.5">{{.Category}}</td>
          <td class="px-4 py-2.5">{{.Region}}</td>
          <td class="px-4 py-2.5"><span class="inline-flex items-center rounded-full px-2.5 py-0.5 text-xs font-semibold {{statusClass .Status}}">{{.Status}}</span></td>
          <td class="px-4 py-2.5 text-right tabular-nums">{{.LatencyMs}} ms</td>
          <td class="px-4 py-2.5">
            <div class="flex items-center gap-1.5">
              <button type="button" class="{{if .Favorited}}inline-flex items-center rounded-md border border-teal-700 bg-teal-700 px-2.5 py-1 text-xs font-medium text-white{{else}}inline-flex items-center rounded-md border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 px-2.5 py-1 text-xs font-medium text-slate-700 dark:text-slate-200 hover:bg-slate-50{{end}}" data-bench-fav="{{.ID}}" aria-pressed="{{if .Favorited}}true{{else}}false{{end}}" hx-post="/api/items/{{.ID}}/favorite" hx-target="this" hx-swap="outerHTML">{{if .Favorited}}Starred{{else}}Star{{end}}</button>
              <button type="button" class="inline-flex items-center rounded-md bg-red-600 px-2.5 py-1 text-xs font-medium text-white hover:bg-red-700" data-bench-archive="{{.ID}}" data-confirm-title="Archive {{.Name}}?" data-endpoint="/api/items/{{.ID}}/archive">Archive</button>
            </div>
          </td>
        </tr>
        {{end}}
      </tbody>
    </table>
    <div class="border-t border-slate-200 dark:border-slate-800 px-4 py-2.5 text-xs text-slate-500">{{.StartIdx}}–{{.EndIdx}} of {{.Total}} services</div>
  </div>
  <nav class="flex items-center gap-1.5" aria-label="Pagination" data-bench-pagination="1">
    {{if gt .Page 1}}<a class="rounded-md border border-slate-300 dark:border-slate-700 px-2.5 py-1 text-xs" href="{{pageURL .Query .Category (sub .Page 1)}}">Previous</a>{{end}}
    {{range .PageNumbers}}
      {{if eq . $.Page}}<span class="rounded-md bg-teal-700 px-2.5 py-1 text-xs font-medium text-white" aria-current="page">{{.}}</span>{{else}}<a class="rounded-md border border-slate-300 dark:border-slate-700 px-2.5 py-1 text-xs" href="{{pageURL $.Query $.Category .}}">{{.}}</a>{{end}}
    {{end}}
    {{if lt .Page .TotalPages}}<a class="rounded-md border border-slate-300 dark:border-slate-700 px-2.5 py-1 text-xs" href="{{pageURL .Query .Category (add .Page 1)}}">Next</a>{{end}}
  </nav>
</div>
{{end}}`,
		"item": `{{define "content"}}
<div class="flex flex-col gap-6">
  <div class="rounded-xl border border-slate-200 dark:border-slate-800 p-6">
    <div class="flex flex-wrap items-start justify-between gap-4">
      <div>
        <h1 class="text-2xl font-bold">{{.Item.Name}}</h1>
        <p class="mt-1 text-sm text-slate-500">{{.Item.Category}} · {{.Item.Region}} · {{.Item.Version}}</p>
      </div>
      <div class="flex items-center gap-2">
        <button type="button" class="rounded-md border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium" data-bench-copy="1" data-copy-target="service-slug">Copy slug</button>
        <button type="button" class="{{if .Item.Favorited}}rounded-md border border-teal-700 bg-teal-700 px-3 py-1.5 text-xs font-medium text-white{{else}}rounded-md border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium{{end}}" data-bench-fav="{{.Item.ID}}" aria-pressed="{{if .Item.Favorited}}true{{else}}false{{end}}" hx-post="/api/items/{{.Item.ID}}/favorite" hx-target="this" hx-swap="outerHTML">{{if .Item.Favorited}}Starred{{else}}Star{{end}}</button>
      </div>
    </div>
    <div class="mt-4 flex flex-wrap items-center gap-2">
      <span class="rounded-full px-2.5 py-0.5 text-xs font-semibold {{statusClass .Item.Status}}">{{.Item.Status}}</span>
      <span class="rounded-full bg-sky-100 text-sky-800 dark:bg-sky-950 dark:text-sky-300 px-2.5 py-0.5 text-xs font-semibold">{{.Item.LatencyMs}} ms p50</span>
      <span class="rounded-full bg-slate-100 text-slate-700 dark:bg-slate-800 dark:text-slate-300 px-2.5 py-0.5 text-xs font-semibold">Owner: {{.Item.Owner}}</span>
      <code id="service-slug" class="rounded bg-slate-100 dark:bg-slate-800 px-2 py-0.5 text-xs">{{.Item.Slug}}</code>
    </div>
  </div>
  <div class="rounded-xl border border-slate-200 dark:border-slate-800 p-6">
    <h2 class="text-base font-semibold mb-3">24h Latency (ms)</h2>
    <div data-bench-chart="1">{{.ChartSVG}}</div>
  </div>
  <div class="rounded-xl border border-slate-200 dark:border-slate-800 overflow-hidden" data-bench-tabs="1">
    <div class="flex border-b border-slate-200 dark:border-slate-800 bg-slate-50 dark:bg-slate-900" role="tablist">
      <button type="button" class="px-4 py-2.5 text-sm font-medium border-b-2 border-transparent aria-selected:border-teal-700 aria-selected:bg-white dark:aria-selected:bg-slate-950" role="tab" aria-selected="true" tabindex="0" data-tab-index="0">Overview</button>
      <button type="button" class="px-4 py-2.5 text-sm font-medium border-b-2 border-transparent aria-selected:border-teal-700 aria-selected:bg-white dark:aria-selected:bg-slate-950" role="tab" aria-selected="false" tabindex="-1" data-tab-index="1">Metrics</button>
      <button type="button" class="px-4 py-2.5 text-sm font-medium border-b-2 border-transparent aria-selected:border-teal-700 aria-selected:bg-white dark:aria-selected:bg-slate-950" role="tab" aria-selected="false" tabindex="-1" data-tab-index="2">Audit</button>
    </div>
    <div class="p-4 text-sm" role="tabpanel" data-tab-panel="0"><p>{{.Item.Name}} serves traffic in {{.Item.Region}} under the {{.Item.Owner}} team.</p></div>
    <div class="p-4 text-sm" role="tabpanel" data-tab-panel="1" hidden><p>Steady-state p50 latency is {{.Item.LatencyMs}} ms across 1 vCPU / 1 GiB nodes.</p></div>
    <div class="p-4 text-sm" role="tabpanel" data-tab-panel="2" hidden><p>Release {{.Item.Version}} verified with zero failing health checks.</p></div>
  </div>
  <details class="rounded-xl border border-slate-200 dark:border-slate-800 bg-slate-50 dark:bg-slate-900 p-4" data-bench-disclosure="1">
    <summary class="cursor-pointer font-semibold text-sm">Technical specifications</summary>
    <p class="mt-3 text-sm text-slate-600 dark:text-slate-300">Slug: {{.Item.Slug}} | Category: {{.Item.Category}} | Region: {{.Item.Region}} | Version: {{.Item.Version}}</p>
  </details>
</div>
{{end}}`,
		"settings": `{{define "content"}}
<div class="flex flex-col gap-5">
  <h1 class="text-2xl font-bold">Workspace Settings</h1>
  <div class="rounded-xl border border-slate-200 dark:border-slate-800 p-6">
    <h3 class="font-semibold">General</h3>
    <p class="text-sm text-slate-500 mt-1">Server-validated workspace configuration with accessible focus management and toast feedback.</p>
    <form class="mt-5 flex flex-col gap-4 max-w-lg" action="/api/settings" method="POST" novalidate hx-post="/api/settings" hx-target="#settings-feedback" hx-swap="innerHTML" data-bench-form="1">
      <div class="flex flex-col gap-1">
        <label for="f-ws" class="text-sm font-medium">Workspace name</label>
        <input id="f-ws" name="workspace_name" type="text" value="{{.Settings.WorkspaceName}}" required data-bench-input="workspace_name" class="rounded-md border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-950 px-3 py-2 text-sm aria-[invalid=true]:border-red-600">
      </div>
      <div class="flex flex-col gap-1">
        <label for="f-reg" class="text-sm font-medium">Default region</label>
        <select id="f-reg" name="region" class="rounded-md border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-950 px-3 py-2 text-sm">
          <option value="us-east"{{if eq .Settings.Region "us-east"}} selected{{end}}>US East</option>
          <option value="eu-west"{{if eq .Settings.Region "eu-west"}} selected{{end}}>EU West</option>
          <option value="ap-south"{{if eq .Settings.Region "ap-south"}} selected{{end}}>AP South</option>
        </select>
      </div>
      <div class="flex flex-col gap-1">
        <label for="f-email" class="text-sm font-medium">Alerts email</label>
        <input id="f-email" name="alerts_email" type="text" value="{{.Settings.AlertsEmail}}" data-bench-input="alerts_email" class="rounded-md border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-950 px-3 py-2 text-sm">
      </div>
      <div class="flex flex-col gap-1" data-bench-pw-wrap="1">
        <label for="f-api-key" class="text-sm font-medium">Webhook API key</label>
        <div class="flex gap-2">
          <input id="f-api-key" name="api_key" type="password" value="{{.Settings.APIKey}}" data-bench-pw-input="1" class="flex-1 rounded-md border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-950 px-3 py-2 text-sm">
          <button type="button" data-bench-pw-toggle="1" aria-pressed="false" class="rounded-md border border-slate-300 dark:border-slate-700 px-3 py-2 text-xs font-medium">Show</button>
        </div>
      </div>
      <div class="flex flex-col gap-1">
        <label for="f-maint" class="text-sm font-medium">Next maintenance window</label>
        <input id="f-maint" name="maintenance_date" type="date" value="{{.Settings.MaintenanceDate}}" class="rounded-md border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-950 px-3 py-2 text-sm">
      </div>
      <div><button type="submit" class="rounded-md bg-teal-700 px-4 py-2 text-sm font-medium text-white hover:bg-teal-800">Save Settings</button></div>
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
