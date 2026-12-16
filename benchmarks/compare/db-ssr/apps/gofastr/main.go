package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"mime"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"

	uiapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/bodylimit"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

func main() {
	dbPath := os.Getenv("DB_PATH")
	if dbPath == "" {
		dbPath = "/tmp/fieldnotes-gofastr.db"
	}
	store, err := OpenArticleDB(dbPath)
	if err != nil {
		log.Fatalf("open sqlite db: %v", err)
	}

	fw := newApp(store, os.Getenv("BENCH_STATS") == "1")
	log.Fatal(fw.Start(listenAddr()))
}

func newApp(store *ArticleDB, benchStats bool) *framework.App {
	pages := uiapp.NewApp("FieldNotes")
	pages.WithTheme(theme.Default(theme.Overrides{}))

	shell := uiapp.NewNodeLayout("shell", uiapp.LayoutSpec{
		Areas: []uiapp.AreaSpec{{Name: "crumbs"}},
	}, func(ctx context.Context, l *uiapp.LayoutTree) render.Node {
		return html.DivNode(html.DivConfig{ExtraAttrs: html.Attrs{"data-bench-shell": "main"}},
			renderHeaderNode(ctx),
			ui.ContainerNode(ui.ContainerConfig{},
				ui.StackNode(ui.StackConfig{Gap: "md"},
					l.RouteAreaNode("crumbs", func(ctx context.Context, m uiapp.Match) render.Node {
						return renderBreadcrumbs(ctx, m)
					}),
					l.PrimaryNode(),
				),
			),
		)
	})
	pages.SetDefaultLayout(shell)

	pages.RegisterScreen(uiapp.NewScreen("/", &homeScreen{store: store}).WithTitle("Home"), nil)
	pages.RegisterScreen(uiapp.NewScreen("/articles", &articlesScreen{store: store}).WithTitle("Articles"), nil)
	pages.RegisterScreen(uiapp.NewScreen("/articles/{id}", &articleDetailScreen{store: store}).WithTitle("Article"), nil)

	host := uihost.New(pages,
		uihost.WithDescription("FieldNotes SQLite DB + Markdown SSR comparative benchmark on GoFastr."),
	)

	fw := framework.NewUIHostApp(host,
		framework.WithConfig(framework.AppConfig{
			Name:        "FieldNotes",
			Compression: true,
		}),
	)

	//gofastr:allow(GOFASTR1902) public benchmark fixture comment write endpoint
	fw.Router().Post("/api/articles/{id}/comments", handleAddComment(store))

	if benchStats {
		//gofastr:allow(GOFASTR1003) benchmark telemetry route exercised by harness/loadgen
		fw.Router().Get("/__bench/stats", handleBenchStats("gofastr"))
		//gofastr:allow(GOFASTR1902) benchmark reset route gated by BENCH_STATS=1
		fw.Router().Post("/__bench/reset", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := store.ResetComments(r.Context()); err != nil {
				log.Printf("bench reset failed: %v", err)
				http.Error(w, "reset failed", http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		}))
	}
	return fw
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

func handleAddComment(store *ArticleDB) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := parsePositiveIntID(router.Param(r, "id"))
		if !ok {
			http.Error(w, "invalid id", http.StatusBadRequest)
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
		if err := handler.DecodeStrict(http.MaxBytesReader(w, r.Body, bodylimit.MaxJSONBodyBytes), &payload); err != nil {
			status, _ := bodylimit.DecodeRefusal(err)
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
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":          cid,
			"article_id":  id,
			"author_name": author,
		})
	})
}

func renderHeaderNode(ctx context.Context) render.Node {
	return html.HeaderNode(html.HeaderConfig{ExtraAttrs: html.Attrs{"data-bench-header": "1"}},
		ui.ContainerNode(ui.ContainerConfig{},
			ui.ClusterNode(ui.ClusterConfig{Gap: "md", Justify: "between", Align: "center"},
				ui.ClusterNode(ui.ClusterConfig{Gap: "md", Align: "center"},
					html.LinkNode(html.LinkConfig{Href: "/", Text: "FieldNotes"}),
					render.El("nav", html.Attrs{"aria-label": "Primary"},
						ui.ClusterNode(ui.ClusterConfig{Gap: "md"},
							html.LinkNode(html.LinkConfig{Href: "/", Text: "Home"}),
							html.LinkNode(html.LinkConfig{Href: "/articles", Text: "Articles"}),
							html.LinkNode(html.LinkConfig{Href: "/articles/42", Text: "Featured Note"}),
						),
					),
				),
				ui.ThemeToggle(ui.ThemeToggleConfig{Ctx: ctx, Variant: ui.ThemeToggleIcon}),
			),
		),
	)
}

func renderBreadcrumbs(ctx context.Context, m uiapp.Match) render.HTML {
	path := m.Path()
	crumbs := []ui.Crumb{{Text: "Home", Href: "/"}}
	switch {
	case path == "/articles":
		crumbs = append(crumbs, ui.Crumb{Text: "Articles", Current: true})
	case strings.HasPrefix(path, "/articles/"):
		crumbs = append(crumbs, ui.Crumb{Text: "Articles", Href: "/articles"}, ui.Crumb{Text: "Note #" + m.Param("id"), Current: true})
	default:
		crumbs[0].Current = true
		crumbs[0].Href = ""
	}
	return ui.Breadcrumbs(ui.BreadcrumbsConfig{Ctx: ctx, Items: crumbs})
}

var articleColumns = []ui.Column{
	{Key: "title", Header: "Article", RowHeader: true},
	{Key: "category", Header: "Category"},
	{Key: "author", Header: "Author"},
	{Key: "status", Header: "Status"},
	{Key: "views", Header: "Views", Align: "end"},
	{Key: "read", Header: "Read", Align: "end"},
}

func articleRows(items []Article) []ui.NodeRow {
	rows := make([]ui.NodeRow, len(items))
	for i, it := range items {
		idStr := strconv.Itoa(it.ID)
		variant := ui.StatusSuccess
		if it.Status == "updated" {
			variant = ui.StatusInfo
		}
		rows[i] = ui.NodeRow{
			ID: it.Slug,
			Cells: []render.Node{
				html.LinkNode(html.LinkConfig{Href: "/articles/" + idStr, Text: it.Title}),
				render.TextNode(it.Category),
				render.TextNode(it.AuthorName),
				ui.StatusBadgeNode(ui.StatusBadgeConfig{Label: it.Status, Variant: variant, Dot: true}),
				render.IntNode(it.Views),
				render.Group(render.IntNode(it.ReadingMin), render.TextNode(" min")),
			},
		}
	}
	return rows
}

type homeScreen struct {
	component.ContextOnly
	store *ArticleDB
}

func (s *homeScreen) RenderNode(ctx context.Context) render.Node {
	counts, featured, recent, err := s.store.HomeData(ctx)
	if err != nil {
		log.Printf("home query failed: %v", err)
		uiapp.SetStatus(ctx, http.StatusInternalServerError)
		return ui.EmptyState(ui.EmptyStateConfig{Title: "Database error", Description: "Unable to load articles."})
	}
	statCells := make([]render.Node, 0, len(counts))
	for _, c := range counts {
		statCells = append(statCells, ui.StatCardNode(ui.StatCardConfig{
			Label: strings.ToUpper(c.Category[:1]) + c.Category[1:],
			Value: strconv.Itoa(c.Count),
			Plain: true,
		}))
	}
	featCards := make([]render.Node, 0, len(featured))
	for _, ar := range featured {
		idStr := strconv.Itoa(ar.ID)
		featCards = append(featCards, ui.CardNode(ui.CardNodeConfig{
			Heading:     ar.Title,
			Description: ar.AuthorName + " · " + ar.Category + " · " + strconv.Itoa(ar.Views) + " views",
		},
			html.ParagraphNode(html.TextConfig{}, render.TextNode(ar.Summary)),
			html.LinkNode(html.LinkConfig{Href: "/articles/" + idStr, Text: "Read field note"}),
		))
	}
	return ui.StackNode(ui.StackConfig{Gap: "lg"},
		ui.HeroNode(ui.HeroNodeConfig{
			Eyebrow:  "SQLite WAL + Markdown SSR",
			Title:    "FieldNotes Knowledge Base",
			Subtitle: "500 indexed engineering articles queried live from SQLite and rendered server-side under 1 vCPU / 1 GiB.",
			Actions: []render.Node{
				ui.LinkButton(ui.LinkButtonConfig{Label: "Browse Articles", Href: "/articles", Variant: ui.ButtonPrimary}),
				ui.LinkButton(ui.LinkButtonConfig{Label: "Read Note #42", Href: "/articles/42", Variant: ui.ButtonSecondary}),
			},
		}),
		ui.StatStripNode(ui.StatStripNodeConfig{Label: "Articles by category", Cells: statCells}),
		ui.GridNode(ui.GridConfig{Gap: "md"}, featCards...),
		ui.DataTableNode(ui.DataTableNodeConfig{
			Ctx:     ctx,
			Caption: "Latest field notes",
			Columns: articleColumns,
			Rows:    articleRows(recent),
		}),
	)
}

type articlesScreen struct {
	component.ContextOnly
	store *ArticleDB
}

func (s *articlesScreen) RenderNode(ctx context.Context) render.Node {
	q := uiapp.QueryFromContext(ctx)
	search := strings.TrimSpace(q.Get("q"))
	category := strings.TrimSpace(q.Get("category"))
	page, _ := strconv.Atoi(q.Get("page"))
	if page < 1 {
		page = 1
	}
	const pageSize = 20
	items, total, totalPages, err := s.store.SearchArticles(ctx, search, category, page, pageSize)
	if err != nil {
		log.Printf("search articles failed: %v", err)
		uiapp.SetStatus(ctx, http.StatusInternalServerError)
		return ui.EmptyState(ui.EmptyStateConfig{Title: "Query failed", Description: "Unable to search articles."})
	}
	if page > totalPages {
		page = totalPages
	}
	baseQuery := url.Values{}
	if search != "" {
		baseQuery.Set("q", search)
	}
	if category != "" && category != "all" {
		baseQuery.Set("category", category)
	}
	return ui.StackNode(ui.StackConfig{Gap: "md"},
		html.HeadingNode(html.HeadingConfig{Level: 1}, "Engineering Field Notes"),
		ui.FilterToolbar(ui.FilterToolbarConfig{
			Ctx:              ctx,
			Action:           "/articles",
			ClientNavigation: true,
			ApplyLabel:       "Search",
			HideReset:        true,
			Search:           &ui.FilterSearch{Name: "q", Label: "Query", Value: search, Placeholder: "Search title or summary"},
			Facets: []ui.Facet{{
				Name: "category", Label: "Category", Value: category, AllLabel: "All categories",
				Options: []ui.FacetOption{
					{Value: "databases", Label: "Databases"},
					{Value: "architecture", Label: "Architecture"},
					{Value: "frontend", Label: "Frontend"},
					{Value: "operations", Label: "Operations"},
				},
			}},
		}),
		ui.DataTableNode(ui.DataTableNodeConfig{
			Ctx:     ctx,
			Caption: "Matching field notes",
			Summary: fmt.Sprintf("%d matching articles", total),
			Path:    "/articles",
			Query:   baseQuery,
			Columns: articleColumns,
			Rows:    articleRows(items),
			Pagination: &ui.PaginationConfig{
				Ctx:       ctx,
				Page:      page,
				Pages:     totalPages,
				Path:      "/articles",
				Query:     baseQuery,
				PageParam: "page",
			},
		}),
	)
}

type articleDetailScreen struct {
	component.ContextOnly
	store *ArticleDB
}

func (s *articleDetailScreen) SetParams(map[string]string) {}

func (s *articleDetailScreen) RenderNode(ctx context.Context) render.Node {
	m, _ := uiapp.MatchFromContext(ctx)
	id, valid := parsePositiveIntID(m.Param("id"))
	if !valid {
		uiapp.SetStatus(ctx, http.StatusNotFound)
		return ui.EmptyState(ui.EmptyStateConfig{
			Title:       "Article not found",
			Description: "No field note matched that ID.",
			Action:      ui.LinkButton(ui.LinkButtonConfig{Label: "All Articles", Href: "/articles"}),
		})
	}
	ar, comments, ok, err := s.store.GetArticle(ctx, id)
	if err != nil {
		log.Printf("get article %d failed: %v", id, err)
		uiapp.SetStatus(ctx, http.StatusInternalServerError)
		return ui.EmptyState(ui.EmptyStateConfig{Title: "Query failed", Description: "Unable to load article."})
	}
	if !ok {
		uiapp.SetStatus(ctx, http.StatusNotFound)
		return ui.EmptyState(ui.EmptyStateConfig{
			Title:       "Article not found",
			Description: "No field note matched that ID.",
			Action:      ui.LinkButton(ui.LinkButtonConfig{Label: "All Articles", Href: "/articles"}),
		})
	}
	cmtNodes := make([]render.Node, 0, len(comments))
	for _, c := range comments {
		cmtNodes = append(cmtNodes, ui.CardNode(ui.CardNodeConfig{
			Heading:     c.AuthorName,
			Description: c.CreatedAt,
		}, html.ParagraphNode(html.TextConfig{}, render.TextNode(c.Body))))
	}
	return ui.StackNode(ui.StackConfig{Gap: "lg"},
		ui.CardNode(ui.CardNodeConfig{
			Heading:      ar.Title,
			HeadingLevel: 1,
			Description:  ar.AuthorName + " (" + ar.AuthorRole + ") · " + ar.PublishedAt + " · " + strconv.Itoa(ar.ReadingMin) + " min read",
		},
			ui.ClusterNode(ui.ClusterConfig{Gap: "sm"},
				ui.StatusBadgeNode(ui.StatusBadgeConfig{Label: ar.Category, Variant: ui.StatusInfo}),
				ui.StatusBadgeNode(ui.StatusBadgeConfig{Label: ar.Status, Variant: ui.StatusSuccess, Dot: true}),
				ui.StatusBadgeNode(ui.StatusBadgeConfig{Label: strconv.Itoa(ar.Views) + " views", Variant: ui.StatusNeutral}),
			),
		),
		ui.CardNode(ui.CardNodeConfig{Heading: "Article"},
			ui.MarkdownNode(ui.MarkdownConfig{Ctx: ctx, Source: ar.BodyMD, Measure: true}),
		),
		ui.CardNode(ui.CardNodeConfig{Heading: "Discussion (" + strconv.Itoa(len(comments)) + ")"},
			ui.StackNode(ui.StackConfig{Gap: "sm"}, cmtNodes...),
		),
	)
}
