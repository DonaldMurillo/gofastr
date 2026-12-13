package main

import (
	"bytes"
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
	"unicode"
	"unicode/utf8"

	uiapp "github.com/DonaldMurillo/gofastr/core-ui/app"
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
	store := NewStore()

	pages := uiapp.NewApp("PulseBench")
	pages.WithTheme(theme.Default(theme.Overrides{}))

	shell := uiapp.NewLayout("shell", uiapp.LayoutSpec{
		Areas: []uiapp.AreaSpec{{Name: "crumbs"}},
	}, func(ctx context.Context, l *uiapp.LayoutTree) render.HTML {
		return html.Div(html.DivConfig{ExtraAttrs: html.Attrs{"data-bench-shell": "main"}},
			renderHeader(),
			ui.Container(ui.ContainerConfig{},
				ui.Stack(ui.StackConfig{Gap: "md"},
					l.RouteArea("crumbs", func(ctx context.Context, m uiapp.Match) render.HTML {
						return renderBreadcrumbs(ctx, store, m)
					}),
					l.Primary(),
				),
			),
		)
	})
	pages.SetDefaultLayout(shell)

	pages.RegisterScreen(uiapp.NewScreen("/", &overviewScreen{store: store}).WithTitle("Overview"), nil)
	pages.RegisterScreen(uiapp.NewScreen("/catalog", &catalogScreen{store: store}).WithTitle("Catalog"), nil)
	pages.RegisterScreen(uiapp.NewScreen("/items/{id}", &itemDetailScreen{store: store}).WithTitle("Item Detail"), nil)
	pages.RegisterScreen(uiapp.NewScreen("/settings", &settingsScreen{store: store}).WithTitle("Settings"), nil)

	host := uihost.New(pages,
		uihost.WithDescription("PulseBench comparative UI benchmark on GoFastr."),
	)

	fw := framework.NewUIHostApp(host,
		framework.WithConfig(framework.AppConfig{
			Name:        "PulseBench",
			Compression: true,
		}),
	)

	//gofastr:allow(GOFASTR1902) public benchmark fixture mutation endpoint
	fw.Router().Post("/api/items/{id}/favorite", handleFavorite(store))

	//gofastr:allow(GOFASTR1902) public benchmark fixture mutation endpoint
	fw.Router().Post("/api/settings", handleSettings(store))

	if os.Getenv("BENCH_STATS") == "1" {
		//gofastr:allow(GOFASTR1003) benchmark telemetry route exercised by harness/loadgen
		fw.Router().Get("/__bench/stats", handleBenchStats("gofastr"))
		//gofastr:allow(GOFASTR1902) benchmark reset route gated by BENCH_STATS=1
		fw.Router().Post("/__bench/reset", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			store.Reset()
			w.WriteHeader(http.StatusNoContent)
		}))
	}

	log.Fatal(fw.Start(listenAddr()))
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

func handleFavorite(store *Store) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := parsePositiveIntID(router.Param(r, "id"))
		if !ok {
			http.Error(w, "invalid id", http.StatusBadRequest)
			return
		}
		item, ok := store.ToggleFavorite(id)
		if !ok {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":        item.ID,
			"favorited": item.Favorited,
		})
	})
}

type nonNullString string

func (s *nonNullString) UnmarshalJSON(data []byte) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return errors.New("null is not a valid string")
	}
	var v string
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	*s = nonNullString(v)
	return nil
}

func trimSettingsField(s string) string {
	return strings.TrimFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || r == '\uFEFF'
	})
}

var errNonStringFormField = errors.New("form field must be a string")

func parseSettingsFormBody(w http.ResponseWriter, r *http.Request, mediaType string, allowedFields []string) (url.Values, error) {
	r.Body = http.MaxBytesReader(w, r.Body, bodylimit.MaxJSONBodyBytes)
	if mediaType == "application/x-www-form-urlencoded" {
		if err := r.ParseForm(); err != nil {
			return nil, err
		}
		return r.PostForm, nil
	}
	if err := r.ParseMultipartForm(bodylimit.MaxJSONBodyBytes); err != nil {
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

func handleSettings(store *Store) http.Handler {
	allowedFields := []string{"workspace_name", "region", "alerts_email"}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil {
			http.Error(w, "unsupported media type", http.StatusUnsupportedMediaType)
			return
		}
		var payload struct {
			WorkspaceName nonNullString `json:"workspace_name"`
			Region        nonNullString `json:"region"`
			AlertsEmail   nonNullString `json:"alerts_email"`
		}
		switch mediaType {
		case "application/json":
			if err := handler.DecodeStrict(http.MaxBytesReader(w, r.Body, bodylimit.MaxJSONBodyBytes), &payload); err != nil {
				status, _ := bodylimit.DecodeRefusal(err)
				writeValidationErrorStatus(w, status, map[string][]string{"workspace_name": {"Invalid JSON body."}}, http.StatusText(status))
				return
			}
		case "application/x-www-form-urlencoded", "multipart/form-data":
			vals, err := parseSettingsFormBody(w, r, mediaType, allowedFields)
			if err != nil {
				status, _ := bodylimit.FormRefusal(err)
				writeValidationErrorStatus(w, status, map[string][]string{"workspace_name": {"Invalid form submission."}}, http.StatusText(status))
				return
			}
			payload.WorkspaceName = nonNullString(vals.Get("workspace_name"))
			payload.Region = nonNullString(vals.Get("region"))
			payload.AlertsEmail = nonNullString(vals.Get("alerts_email"))
		default:
			http.Error(w, "unsupported media type", http.StatusUnsupportedMediaType)
			return
		}

		name := trimSettingsField(string(payload.WorkspaceName))
		if utf8.RuneCountInString(name) < 3 {
			writeValidationError(w, map[string][]string{
				"workspace_name": {"Workspace name must be at least 3 characters."},
			}, "Workspace name must be at least 3 characters.")
			return
		}
		region := string(payload.Region)
		if region != "us-east" && region != "eu-west" && region != "ap-south" {
			region = "us-east"
		}
		store.UpdateSettings(WorkspaceSettings{
			WorkspaceName: name,
			Region:        region,
			AlertsEmail:   trimSettingsField(string(payload.AlertsEmail)),
		})
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("Settings saved for " + name))
	})
}

func writeValidationError(w http.ResponseWriter, fields map[string][]string, msg string) {
	writeValidationErrorStatus(w, http.StatusBadRequest, fields, msg)
}

func writeValidationErrorStatus(w http.ResponseWriter, status int, fields map[string][]string, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"success": false,
		"error":   msg,
		"fields":  fields,
	})
}

func renderHeader() render.HTML {
	return render.Tag("header", html.Attrs{"data-bench-header": "1"},
		ui.Container(ui.ContainerConfig{},
			ui.Cluster(ui.ClusterConfig{Gap: "md", Justify: "between", Align: "center"},
				html.Link(html.LinkConfig{Href: "/", Text: "PulseBench"}),
				render.Tag("nav", html.Attrs{"aria-label": "Primary", "data-bench-nav": "1"},
					ui.Cluster(ui.ClusterConfig{Gap: "md"},
						html.Link(html.LinkConfig{Href: "/", Text: "Overview"}),
						html.Link(html.LinkConfig{Href: "/catalog", Text: "Catalog"}),
						html.Link(html.LinkConfig{Href: "/items/1", Text: "Featured Item"}),
						html.Link(html.LinkConfig{Href: "/settings", Text: "Settings"}),
					),
				),
			),
		),
	)
}

func renderBreadcrumbs(ctx context.Context, store *Store, m uiapp.Match) render.HTML {
	path := m.Path()
	crumbs := []ui.Crumb{{Text: "Overview", Href: "/"}}
	switch {
	case path == "/catalog":
		crumbs = append(crumbs, ui.Crumb{Text: "Catalog", Current: true})
	case strings.HasPrefix(path, "/items/"):
		crumbs = append(crumbs, ui.Crumb{Text: "Catalog", Href: "/catalog"})
		label := "Item"
		if id, ok := parsePositiveIntID(m.Param("id")); ok {
			if it, ok := store.Get(id); ok {
				label = it.Name
			}
		}
		crumbs = append(crumbs, ui.Crumb{Text: label, Current: true})
	case path == "/settings":
		crumbs = append(crumbs, ui.Crumb{Text: "Settings", Current: true})
	default:
		crumbs[0].Current = true
		crumbs[0].Href = ""
	}
	return ui.Breadcrumbs(ui.BreadcrumbsConfig{
		Ctx:        ctx,
		Items:      crumbs,
		ExtraAttrs: html.Attrs{"data-bench-crumbs": "1"},
	})
}

// --- Route 1: Overview (/) ---

type overviewScreen struct {
	store *Store
}

func (s *overviewScreen) Render() render.HTML {
	return s.RenderCtx(context.Background())
}

func (s *overviewScreen) RenderCtx(ctx context.Context) render.HTML {
	st := s.store.Stats()
	return ui.Stack(ui.StackConfig{Gap: "lg"},
		ui.Hero(ui.HeroConfig{
			Eyebrow:  "PulseBench",
			Title:    "PulseBench Operations",
			Subtitle: "A multi-route service catalog benchmark comparing SSR, navigation deltas, and interactive updates under 1 vCPU / 1 GiB RAM.",
			Actions: []render.HTML{
				ui.LinkButton(ui.LinkButtonConfig{Label: "Browse Catalog", Href: "/catalog", Variant: ui.ButtonPrimary}),
				ui.LinkButton(ui.LinkButtonConfig{Label: "Workspace Settings", Href: "/settings", Variant: ui.ButtonSecondary}),
			},
		}),
		ui.StatStrip(ui.StatStripConfig{
			Label: "Fleet summary",
			Cells: []render.HTML{
				ui.StatCard(ui.StatCardConfig{Label: "Total Services", Value: strconv.Itoa(st.Total), Plain: true}),
				ui.StatCard(ui.StatCardConfig{Label: "Healthy", Value: strconv.Itoa(st.Healthy), Plain: true}),
				ui.StatCard(ui.StatCardConfig{Label: "Favorited", Value: strconv.Itoa(st.Favorited), Plain: true}),
				ui.StatCard(ui.StatCardConfig{Label: "Avg Latency", Value: fmt.Sprintf("%d ms", st.AvgLatency), Plain: true}),
			},
		}),
		ui.Grid(ui.GridConfig{Gap: "md"},
			ui.Card(ui.CardConfig{Heading: "Cluster Health", Description: "Live status summary across regions."},
				ui.Cluster(ui.ClusterConfig{Gap: "sm"},
					ui.StatusBadge(ui.StatusBadgeConfig{Label: fmt.Sprintf("%d healthy", st.Healthy), Variant: ui.StatusSuccess, Dot: true}),
					ui.StatusBadge(ui.StatusBadgeConfig{Label: fmt.Sprintf("%d degraded", st.Degraded), Variant: ui.StatusWarning, Dot: true}),
					ui.StatusBadge(ui.StatusBadgeConfig{Label: fmt.Sprintf("%d maintenance", st.Maintenance), Variant: ui.StatusNeutral, Dot: true}),
				),
			),
			ui.Card(ui.CardConfig{Heading: "Runtime Delivery", Description: "This overview route intentionally omits tables, tabs, disclosures, and forms so first-load CSS and JS stay minimal."},
				html.Paragraph(html.TextConfig{}, render.Text("Navigate to Catalog, Item Detail, or Settings to observe on-demand asset loading.")),
			),
		),
	)
}

// --- Route 2: Catalog (/catalog) ---

type catalogScreen struct {
	store *Store
}

func (s *catalogScreen) Render() render.HTML {
	return s.RenderCtx(context.Background())
}

func (s *catalogScreen) RenderCtx(ctx context.Context) render.HTML {
	q := uiapp.QueryFromContext(ctx)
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

	rows := make([]ui.Row, 0, len(items))
	for _, it := range items {
		idStr := strconv.Itoa(it.ID)
		rows = append(rows, ui.Row{
			ID: it.Slug,
			Cells: map[string]render.HTML{
				"name": html.Link(html.LinkConfig{
					Href:       "/items/" + idStr,
					Text:       it.Name,
					ExtraAttrs: html.Attrs{"data-bench-item-link": idStr},
				}),
				"category": render.Text(it.Category),
				"region":   render.Text(it.Region),
				"status":   ui.StatusBadge(ui.StatusBadgeConfig{Label: it.Status, Variant: statusVariant(it.Status), Dot: true}),
				"latency":  render.Text(fmt.Sprintf("%d ms", it.LatencyMs)),
				"fav": ui.ToggleAction(ui.ToggleActionConfig{
					Ctx:              ctx,
					Endpoint:         "/api/items/" + idStr + "/favorite",
					UntoggleEndpoint: "/api/items/" + idStr + "/favorite",
					IdleLabel:        "Star",
					CommittedLabel:   "Starred",
					Committed:        it.Favorited,
					AllowUntoggle:    true,
					Variant:          ui.ButtonSecondary,
					Size:             ui.ButtonSizeSmall,
					ExtraAttrs:       html.Attrs{"data-bench-fav": idStr},
				}),
			},
		})
	}

	baseQuery := url.Values{}
	if search != "" {
		baseQuery.Set("q", search)
	}
	if category != "" && category != "all" {
		baseQuery.Set("category", category)
	}

	startIdx := 0
	endIdx := 0
	if total > 0 {
		startIdx = (page-1)*pageSize + 1
		endIdx = startIdx + len(items) - 1
	}

	return ui.Stack(ui.StackConfig{Gap: "md"},
		html.Heading(html.HeadingConfig{Level: 1}, render.Text("Service Catalog")),
		ui.FilterToolbar(ui.FilterToolbarConfig{
			Ctx:              ctx,
			Action:           "/catalog",
			ClientNavigation: true,
			ApplyLabel:       "Apply Filters",
			HideReset:        true,
			Search: &ui.FilterSearch{
				Name:        "q",
				Label:       "Search",
				Value:       search,
				Placeholder: "Filter by name, category, or region",
			},
			Facets: []ui.Facet{
				{
					Name:     "category",
					Label:    "Category",
					Value:    category,
					AllLabel: "All categories",
					Options: []ui.FacetOption{
						{Value: "compute", Label: "Compute"},
						{Value: "storage", Label: "Storage"},
						{Value: "network", Label: "Network"},
						{Value: "security", Label: "Security"},
					},
				},
			},
			ExtraAttrs: html.Attrs{"data-bench-filter-form": "1"},
		}),
		ui.DataTable(ui.DataTableConfig{
			Ctx:     ctx,
			Caption: "Registered services",
			Summary: fmt.Sprintf("%d–%d of %d services", startIdx, endIdx, total),
			Path:    "/catalog",
			Query:   baseQuery,
			Columns: []ui.Column{
				{Key: "name", Header: "Service", RowHeader: true},
				{Key: "category", Header: "Category"},
				{Key: "region", Header: "Region"},
				{Key: "status", Header: "Status"},
				{Key: "latency", Header: "Latency", Align: "end"},
				{Key: "fav", Header: "Favorite", Fit: true},
			},
			Rows: rows,
			Pagination: &ui.PaginationConfig{
				Ctx:        ctx,
				Page:       page,
				Pages:      totalPages,
				Path:       "/catalog",
				Query:      baseQuery,
				PageParam:  "page",
				ExtraAttrs: html.Attrs{"data-bench-pagination": "1"},
			},
			ExtraAttrs: html.Attrs{"data-bench-table": "1"},
		}),
	)
}

// --- Route 3: Item Detail (/items/{id}) ---

type itemDetailScreen struct {
	store *Store
}

func (s *itemDetailScreen) SetParams(map[string]string) {}

func (s *itemDetailScreen) Render() render.HTML {
	return s.RenderCtx(context.Background())
}

func (s *itemDetailScreen) RenderCtx(ctx context.Context) render.HTML {
	m, _ := uiapp.MatchFromContext(ctx)
	id, valid := parsePositiveIntID(m.Param("id"))
	var (
		it ServiceItem
		ok bool
	)
	if valid {
		it, ok = s.store.Get(id)
	}
	if !ok {
		uiapp.SetStatus(ctx, http.StatusNotFound)
		return ui.EmptyState(ui.EmptyStateConfig{
			Title:       "Service not found",
			Description: "No service matched that identifier.",
			Action:      ui.LinkButton(ui.LinkButtonConfig{Label: "Back to Catalog", Href: "/catalog"}),
		})
	}
	idStr := strconv.Itoa(it.ID)
	return ui.Stack(ui.StackConfig{Gap: "lg"},
		ui.Card(ui.CardConfig{
			Heading:      it.Name,
			HeadingLevel: 1,
			Description:  fmt.Sprintf("%s · %s · %s", it.Category, it.Region, it.Version),
			Action: ui.ToggleAction(ui.ToggleActionConfig{
				Ctx:              ctx,
				Endpoint:         "/api/items/" + idStr + "/favorite",
				UntoggleEndpoint: "/api/items/" + idStr + "/favorite",
				IdleLabel:        "Star",
				CommittedLabel:   "Starred",
				Committed:        it.Favorited,
				AllowUntoggle:    true,
				Variant:          ui.ButtonSecondary,
				ExtraAttrs:       html.Attrs{"data-bench-fav": idStr},
			}),
		},
			ui.Cluster(ui.ClusterConfig{Gap: "sm"},
				ui.StatusBadge(ui.StatusBadgeConfig{Label: it.Status, Variant: statusVariant(it.Status), Dot: true}),
				ui.StatusBadge(ui.StatusBadgeConfig{Label: fmt.Sprintf("%d ms p50", it.LatencyMs), Variant: ui.StatusInfo}),
				ui.StatusBadge(ui.StatusBadgeConfig{Label: "Owner: " + it.Owner, Variant: ui.StatusNeutral}),
			),
		),
		ui.Tabs(ui.TabsConfig{
			Ctx:        ctx,
			SignalName: "item_detail_tab",
			StateAttrs: true,
			ExtraAttrs: html.Attrs{"data-bench-tabs": "1"},
			Tabs: []ui.TabItem{
				{
					Label:   "Overview",
					Content: html.Paragraph(html.TextConfig{}, render.Text(fmt.Sprintf("%s serves traffic in %s under the %s team.", it.Name, it.Region, it.Owner))),
				},
				{
					Label:   "Metrics",
					Content: html.Paragraph(html.TextConfig{}, render.Text(fmt.Sprintf("Steady-state p50 latency is %d ms across 1 vCPU / 1 GiB nodes.", it.LatencyMs))),
				},
				{
					Label:   "Audit",
					Content: html.Paragraph(html.TextConfig{}, render.Text(fmt.Sprintf("Release %s verified with zero failing health checks.", it.Version))),
				},
			},
		}),
		ui.Collapsible(ui.CollapsibleConfig{
			Summary:    "Technical specifications",
			ExtraAttrs: html.Attrs{"data-bench-disclosure": "1"},
		},
			html.Paragraph(html.TextConfig{}, render.Text(fmt.Sprintf("Slug: %s | Category: %s | Region: %s | Version: %s", it.Slug, it.Category, it.Region, it.Version))),
		),
	)
}

// --- Route 4: Settings (/settings) ---

type settingsScreen struct {
	store *Store
}

func (s *settingsScreen) Render() render.HTML {
	return s.RenderCtx(context.Background())
}

func (s *settingsScreen) RenderCtx(ctx context.Context) render.HTML {
	cur := s.store.Settings()
	return ui.Stack(ui.StackConfig{Gap: "md"},
		html.Heading(html.HeadingConfig{Level: 1}, render.Text("Workspace Settings")),
		ui.Card(ui.CardConfig{Heading: "General", Description: "Server-validated workspace configuration."},
			ui.Form(ui.FormConfig{
				Ctx:         ctx,
				Action:      "/api/settings",
				Method:      "POST",
				ID:          "workspace-settings",
				SubmitLabel: "Save Settings",
				NoValidate:  true,
				ExtraAttrs: html.Attrs{
					"data-bench-form":     "1",
					"data-cui-rpc":        "/api/settings",
					"data-cui-rpc-signal": "settings_status",
				},
			},
				ui.TextField(ui.TextFieldConfig{
					Ctx:        ctx,
					Name:       "workspace_name",
					Label:      "Workspace name",
					Value:      cur.WorkspaceName,
					Required:   true,
					ExtraAttrs: html.Attrs{"data-bench-input": "workspace_name"},
				}),
				ui.Select(ui.SelectConfig{
					Ctx:      ctx,
					Name:     "region",
					Label:    "Default region",
					Selected: cur.Region,
					Options: []ui.SelectOption{
						{Value: "us-east", Text: "US East"},
						{Value: "eu-west", Text: "EU West"},
						{Value: "ap-south", Text: "AP South"},
					},
				}),
				ui.TextField(ui.TextFieldConfig{
					Ctx:        ctx,
					Name:       "alerts_email",
					Label:      "Alerts email",
					Value:      cur.AlertsEmail,
					ExtraAttrs: html.Attrs{"data-bench-input": "alerts_email"},
				}),
			),
			html.Paragraph(html.TextConfig{
				ExtraAttrs: html.Attrs{
					"data-cui-signal":        "settings_status",
					"data-bench-form-status": "1",
				},
			}, render.Text("")),
		),
	)
}

func statusVariant(st string) ui.StatusVariant {
	switch st {
	case "healthy":
		return ui.StatusSuccess
	case "degraded":
		return ui.StatusWarning
	default:
		return ui.StatusNeutral
	}
}
