package main

import (
	"database/sql"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/core/static"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/isolation"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

// databaseURL is DATABASE_URL when set, so a test or a deploy keeps the
// database out of the source tree, and ./spa.db otherwise.
func databaseURL() string {
	if dsn := os.Getenv("DATABASE_URL"); dsn != "" {
		return dsn
	}
	return "./spa.db"
}

func main() {
	db, err := sql.Open("sqlite3", databaseURL())
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()

	app := buildApp(db)

	// --- Seed data (must run after tables exist) ---
	if err := framework.AutoMigrate(db, app.Registry); err != nil {
		log.Fatal(err)
	}
	if err := seed(db); err != nil {
		log.Fatal(err)
	}

	mountSPA(app, db)

	// --- Start ---

	addr, err := isolation.ListenAddr(".", ":3090")
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("SPA example starting on %s", addr)
	if err := app.Start(addr); err != nil {
		log.Fatal(err)
	}
}

func mountSPA(app *framework.App, db *sql.DB) {
	// Custom API endpoint, site metadata. Entity CRUD already mounts under
	// /api via APIPrefix; this just adds one more route alongside it.
	app.Router().Get("/api/site", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"name":   "GoFastr SPA Demo",
			"nav":    []string{"home", "articles", "projects", "about"},
			"footer": "Built with GoFastr",
		})
	}))

	// --- SPA static file serving ---
	// Vue Router uses History API, real URLs like /articles, /about.
	// The server must serve index.html for all non-API, non-static routes.

	staticDir := resolveStaticDir()

	spaHandler := static.Handler(static.Config{
		FS:     os.DirFS(staticDir),
		Prefix: "/",
		SPA:    true,
	})

	// Include the same article URLs that Vue Router can open directly.
	app.Router().Get("/sitemap.xml", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rows, err := db.QueryContext(r.Context(), "SELECT id FROM articles ORDER BY id")
		if err != nil {
			http.Error(w, "articles unavailable", http.StatusInternalServerError)
			return
		}
		defer rows.Close()
		type entry struct {
			Loc string `xml:"loc"`
		}
		doc := struct {
			XMLName xml.Name `xml:"http://www.sitemaps.org/schemas/sitemap/0.9 urlset"`
			Pages   []entry  `xml:"url"`
		}{}
		const base = "https://spa.example"
		for _, path := range []string{"/", "/about", "/articles", "/projects"} {
			doc.Pages = append(doc.Pages, entry{base + path})
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				http.Error(w, "article unavailable", http.StatusInternalServerError)
				return
			}
			doc.Pages = append(doc.Pages, entry{base + "/articles/" + url.PathEscape(id)})
		}
		if rows.Err() != nil {
			http.Error(w, "articles unavailable", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		_ = xml.NewEncoder(w).Encode(doc)
	}))

	// Catch-all: serves static files, falls back to index.html for SPA routes
	app.Router().Get("/{path...}", spaHandler)
}

// buildApp declares the entities exactly as main serves them. Split from
// main so tests drive the real declarations (not a copy) in-process.
func buildApp(db *sql.DB) *framework.App {
	app := framework.NewApp(
		framework.WithDB(db),
		// Auto-CRUD mounts under /api (GET /api/articles, …) so Vue Router
		// owns the bare paths (/articles, /projects) for client-side routes.
		framework.WithConfig(framework.AppConfig{Name: "spa-example", APIPrefix: "/api"}),
	)

	// --- Entities, auto-CRUD is on (DB set); APIPrefix puts the routes under /api. ---

	app.Entity("articles", framework.EntityConfig{Scope:
	// public demo content. See "Default CRUD authentication" in the security docs.
	&framework.ScopeConfig{}, Exposure: &framework.ExposureConfig{Public: true}, Fields: []schema.Field{
		{Name: "title", Type: schema.String, Required: true},
		{Name: "summary", Type: schema.Text},
		{Name: "body", Type: schema.Text},
		{Name: "category", Type: schema.String},
	},
	})

	// projects.url is rendered client-side into an <a :href> (app.js), so a
	// stored "javascript:" URL is stored XSS on the projects page. The
	// Pattern allow-list admits http(s) and protocol-relative absolute URLs
	// plus any colon-free relative href; every other scheme (javascript:,
	// data:, vbscript:, mailto:) is refused at the write on create AND
	// partial update.
	app.Entity("projects", framework.EntityConfig{Scope:
	// public demo content. See "Default CRUD authentication" in the security docs.
	&framework.ScopeConfig{}, Exposure: &framework.ExposureConfig{Public: true}, Fields: []schema.Field{
		{Name: "name", Type: schema.String, Required: true},
		{Name: "description", Type: schema.Text},
		{Name: "url", Type: schema.String, Pattern: `^(?:https?://.*|//.*|[^:]*)$`},
	},
	})
	return app
}

func resolveStaticDir() string {
	candidates := []string{
		"static",
		filepath.Join("examples", "spa", "static"),
	}
	for _, dir := range candidates {
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			abs, _ := filepath.Abs(dir)
			return abs
		}
	}
	log.Fatal("Could not find static/ directory. Run from examples/spa/")
	return ""
}

func seed(db *sql.DB) error {
	for _, stmt := range []string{
		`INSERT OR IGNORE INTO articles (id, title, summary, body, category) VALUES ('a1', 'Getting Started with Go', 'A beginner''s guide to Go.', 'Go is a statically typed, compiled language designed at Google. It is simple, fast, and has excellent concurrency support. In this article we cover the basics: installation, hello world, and your first HTTP server.', 'tutorial')`,
		`INSERT OR IGNORE INTO articles (id, title, summary, body, category) VALUES ('a2', 'Why We Built GoFastr', 'The story behind the framework.', 'Every framework we tried assumed humans write every route by hand. We wanted something designed for AI coding agents as the primary author. GoFastr is a two-layer framework: core primitives for control, entity system for speed.', 'story')`,
		`INSERT OR IGNORE INTO articles (id, title, summary, body, category) VALUES ('a3', 'MCP-Native Apps', 'Making your app an MCP server.', 'The Model Context Protocol lets AI tools interact with your app directly. With GoFastr, every entity can auto-generate MCP tools for list, get, create, update, and delete, so any MCP client can work with your data out of the box.', 'tutorial')`,
		`INSERT OR IGNORE INTO projects (id, name, description, url) VALUES ('p1', 'GoFastr', 'Go fullstack framework for the AI era', 'https://github.com/DonaldMurillo/gofastr')`,
		`INSERT OR IGNORE INTO projects (id, name, description, url) VALUES ('p2', 'GoFastr CLI', 'Command-line tools for scaffolding and dev', 'https://github.com/DonaldMurillo/gofastr')`,
		`INSERT OR IGNORE INTO projects (id, name, description, url) VALUES ('p3', 'Example Apps', 'Reference applications built with GoFastr', 'https://github.com/DonaldMurillo/gofastr/tree/main/examples')`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			return fmt.Errorf("seed: %w", err)
		}
	}
	return nil
}
