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
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/bodylimit"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

func main() {
	store := NewStore()

	pages := uiapp.NewApp("PulseBench")
	pages.WithTheme(theme.Default(theme.Overrides{
		Background:   "#ffffff",
		Surface:      "#ffffff",
		SurfaceSoft:  "#f8fafc",
		Border:       "#e2e8f0",
		BorderStrong: "#cbd5e1",
		Text:         "#0f172a",
		TextMuted:    "#475569",
		TextSubtle:   "#64748b",
		Primary:      "#0f766e",
		PrimaryFg:    "#ffffff",
		Accent:       "#0f766e",
		Success:      "#059669",
		Warning:      "#d97706",
		Danger:       "#dc2626",
		DangerFg:     "#ffffff",
		Info:         "#0284c7",
		RadiusSm:     6,
		RadiusMd:     8,
		RadiusLg:     12,
		Components:   theme.ComponentOptions{Density: theme.Compact},
		Dark: &theme.Overrides{
			Background:   "#020617",
			Surface:      "#0f172a",
			SurfaceSoft:  "#1e293b",
			Border:       "#1e293b",
			BorderStrong: "#334155",
			Text:         "#f1f5f9",
			TextMuted:    "#94a3b8",
			TextSubtle:   "#64748b",
			Primary:      "#14b8a6",
			PrimaryFg:    "#042f2e",
			Accent:       "#2dd4bf",
			Success:      "#10b981",
			Warning:      "#f59e0b",
			Danger:       "#dc2626",
			DangerFg:     "#ffffff",
			Info:         "#38bdf8",
		},
	}).Extend(Tokens))

	// Global command palette wired into the shell header (Ctrl+K / Meta+K).
	paletteItems := store.PaletteCommands()
	cmds := make([]ui.PaletteCommand, 0, len(paletteItems)+3)
	cmds = append(cmds,
		ui.PaletteCommand{Label: "Overview", Href: "/", Meta: "Route"},
		ui.PaletteCommand{Label: "Service Catalog", Href: "/catalog", Meta: "Route"},
		ui.PaletteCommand{Label: "Workspace Settings", Href: "/settings", Meta: "Route"},
	)
	for _, it := range paletteItems {
		cmds = append(cmds, ui.PaletteCommand{
			Label: it.Name,
			Href:  fmt.Sprintf("/items/%d", it.ID),
			Meta:  it.Category + " · " + it.Region,
		})
	}
	paletteTrigger, paletteBuilder := ui.CommandPalette(ui.CommandPaletteConfig{
		Name:         "pulsebench-palette",
		Placeholder:  "Jump to service or route…",
		Trigger:      ui.PaletteTriggerField,
		TriggerText:  "Search…",
		Commands:     cmds,
		FallbackHref: "/catalog",
		ExtraAttrs:   html.Attrs{"data-bench-cmd-panel": "1"},
	})

	shell := uiapp.NewNodeLayout("shell", uiapp.LayoutSpec{
		Areas: []uiapp.AreaSpec{{Name: "crumbs"}},
		Style: Style,
	}, func(ctx context.Context, l *uiapp.LayoutTree) render.Node {
		return html.DivNode(html.DivConfig{ExtraAttrs: html.Attrs{"data-bench-shell": "main"}},
			renderHeaderNode(ctx, paletteTrigger),
			html.DivNode(html.DivConfig{Class: Style.ShellCol() + " " + Style.Body()},
				ui.StackNode(ui.StackConfig{Gap: "lg"},
					l.RouteAreaNode("crumbs", func(ctx context.Context, m uiapp.Match) render.Node {
						return renderBreadcrumbs(ctx, store, m)
					}),
					l.PrimaryNode(),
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
		uihost.WithDescription("PulseBench full-UI comparative benchmark on GoFastr."),
	)

	fw := framework.NewUIHostApp(host,
		framework.WithConfig(framework.AppConfig{
			Name:        "PulseBench",
			Compression: true,
		}),
	)

	widget.MountBuilder(fw.Router(), paletteBuilder)

	//gofastr:allow(GOFASTR1902) public benchmark fixture mutation endpoint
	fw.Router().Post("/api/items/{id}/favorite", handleFavorite(store))

	//gofastr:allow(GOFASTR1902) public benchmark fixture mutation endpoint
	fw.Router().Post("/api/items/{id}/archive", handleArchive(store))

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

func handleArchive(store *Store) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := parsePositiveIntID(router.Param(r, "id"))
		if !ok {
			http.Error(w, "invalid id", http.StatusBadRequest)
			return
		}
		item, ok := store.Archive(id)
		if !ok {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":       item.ID,
			"archived": true,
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
	allowedFields := []string{"workspace_name", "region", "alerts_email", "api_key", "maintenance_date"}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil {
			http.Error(w, "unsupported media type", http.StatusUnsupportedMediaType)
			return
		}
		var payload struct {
			WorkspaceName   nonNullString `json:"workspace_name"`
			Region          nonNullString `json:"region"`
			AlertsEmail     nonNullString `json:"alerts_email"`
			APIKey          nonNullString `json:"api_key"`
			MaintenanceDate nonNullString `json:"maintenance_date"`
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
			payload.APIKey = nonNullString(vals.Get("api_key"))
			payload.MaintenanceDate = nonNullString(vals.Get("maintenance_date"))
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
			WorkspaceName:   name,
			Region:          region,
			AlertsEmail:     trimSettingsField(string(payload.AlertsEmail)),
			APIKey:          string(payload.APIKey),
			MaintenanceDate: string(payload.MaintenanceDate),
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

func renderHeaderNode(ctx context.Context, paletteTrigger render.HTML) render.Node {
	return html.HeaderNode(html.HeaderConfig{Class: Style.Header(), ExtraAttrs: html.Attrs{"data-bench-header": "1"}},
		html.DivNode(html.DivConfig{Class: Style.ShellCol() + " " + Style.HeaderRow()},
			html.DivNode(html.DivConfig{Class: Style.HeaderLeft()},
				html.LinkNode(html.LinkConfig{Href: "/", Text: "PulseBench", Class: Style.Brand()}),
				render.El("nav", html.Attrs{"aria-label": "Primary", "data-bench-nav": "1", "class": Style.Nav()},
					html.LinkNode(html.LinkConfig{Href: "/", Text: "Overview"}),
					html.LinkNode(html.LinkConfig{Href: "/catalog", Text: "Catalog"}),
					html.LinkNode(html.LinkConfig{Href: "/items/1", Text: "Featured Item"}),
					html.LinkNode(html.LinkConfig{Href: "/settings", Text: "Settings"}),
				),
			),
			html.DivNode(html.DivConfig{Class: Style.HeaderRight()},
				html.SpanNode(html.TextConfig{ExtraAttrs: html.Attrs{"data-bench-cmd-trigger": "1"}}, paletteTrigger),
				ui.ThemeToggle(ui.ThemeToggleConfig{
					Ctx:        ctx,
					Variant:    ui.ThemeToggleLabel,
					ExtraAttrs: html.Attrs{"data-bench-theme-toggle": "1"},
				}),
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
	component.ContextOnly
	store *Store
}

func (s *overviewScreen) RenderNode(ctx context.Context) render.Node {
	st := s.store.Stats()
	statCell := func(label, value string) render.Node {
		return html.DivNode(html.DivConfig{},
			html.DivNode(html.DivConfig{Class: Style.StatLabel()}, render.TextNode(label)),
			html.DivNode(html.DivConfig{Class: Style.StatValue()}, render.TextNode(value)),
		)
	}
	return ui.StackNode(ui.StackConfig{Gap: "xl"},
		render.El("section", html.Attrs{"class": Style.HeroCard(), "aria-label": "PulseBench Operations"},
			html.SpanNode(html.TextConfig{Class: Style.Eyebrow()}, render.TextNode("PulseBench Full-UI")),
			html.HeadingNode(html.HeadingConfig{Level: 1, Class: Style.HeroTitle()}, "PulseBench Operations"),
			html.ParagraphNode(html.TextConfig{Class: Style.HeroSub()},
				render.TextNode("Apples-to-apples rich UI benchmark comparing design systems, modals, command palettes, charts, keyboard a11y, and runtime tree-shaking under 1 vCPU / 1 GiB."),
			),
			ui.ClusterNode(ui.ClusterConfig{Gap: "md", Class: Style.HeroActions()},
				ui.LinkButton(ui.LinkButtonConfig{Label: "Browse Catalog", Href: "/catalog", Variant: ui.ButtonPrimary}),
				ui.LinkButton(ui.LinkButtonConfig{Label: "Workspace Settings", Href: "/settings", Variant: ui.ButtonSecondary}),
			),
		),
		render.El("section", html.Attrs{"class": Style.StatsGrid(), "aria-label": "Fleet summary"},
			statCell("Active Services", strconv.Itoa(st.Total)),
			statCell("Healthy", strconv.Itoa(st.Healthy)),
			statCell("Favorited", strconv.Itoa(st.Favorited)),
			statCell("Avg Latency", strconv.Itoa(st.AvgLatency)+" ms"),
		),
		ui.GridNode(ui.GridConfig{Gap: "lg"},
			ui.CardNode(ui.CardNodeConfig{Heading: "Cluster Health", Description: "Live status summary across regions."},
				ui.ClusterNode(ui.ClusterConfig{Gap: "sm"},
					ui.StatusBadgeNode(ui.StatusBadgeConfig{Label: strconv.Itoa(st.Healthy) + " healthy", Variant: ui.StatusSuccess, Dot: true}),
					ui.StatusBadgeNode(ui.StatusBadgeConfig{Label: strconv.Itoa(st.Degraded) + " degraded", Variant: ui.StatusWarning, Dot: true}),
					ui.StatusBadgeNode(ui.StatusBadgeConfig{Label: strconv.Itoa(st.Maintenance) + " maintenance", Variant: ui.StatusNeutral, Dot: true}),
				),
			),
			ui.CardNode(ui.CardNodeConfig{Heading: "On-Demand Components", Description: "Tables, confirm modals, charts, tabs, copy buttons, password inputs, and form validation stay off this initial route."},
				html.ParagraphNode(html.TextConfig{}, render.TextNode("Use the top nav or press Ctrl+K to jump directly to any service.")),
			),
		),
	)
}

// --- Route 2: Catalog (/catalog) ---

var catalogColumns = []ui.Column{
	{Key: "name", Header: "Service", RowHeader: true},
	{Key: "category", Header: "Category"},
	{Key: "region", Header: "Region"},
	{Key: "status", Header: "Status"},
	{Key: "latency", Header: "Latency", Align: "end"},
	{Key: "actions", Header: "Actions", Fit: true},
}

type catalogScreen struct {
	component.ContextOnly
	store *Store
}

func catalogRefreshURL(baseQuery url.Values, page int) string {
	params := url.Values{}
	for k, vals := range baseQuery {
		for _, v := range vals {
			params.Add(k, v)
		}
	}
	if page > 1 {
		params.Set("page", strconv.Itoa(page))
	}
	if enc := params.Encode(); enc != "" {
		return "/catalog?" + enc
	}
	return "/catalog"
}

func (s *catalogScreen) RenderNode(ctx context.Context) render.Node {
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

	baseQuery := url.Values{}
	if search != "" {
		baseQuery.Set("q", search)
	}
	if category != "" && category != "all" {
		baseQuery.Set("category", category)
	}
	refreshURL := catalogRefreshURL(baseQuery, page)

	rows := make([]ui.NodeRow, len(items))
	for i, it := range items {
		idStr := strconv.Itoa(it.ID)
		archiveAction := interactive.Post("/api/items/" + idStr + "/archive").
			WithConfirmDialog(interactive.Confirm{
				Title:   "Archive " + it.Name + "?",
				Message: "This removes the service from the active catalog.",
				Accept:  "Archive",
				Danger:  true,
			}).
			OnSuccessToast("Service archived").
			OnSuccess(interactive.Navigate(refreshURL))

		rows[i] = ui.NodeRow{
			ID: it.Slug,
			Cells: []render.Node{
				html.LinkNode(html.LinkConfig{
					Href:       "/items/" + idStr,
					Text:       it.Name,
					Class:      Style.ItemLink(),
					ExtraAttrs: html.Attrs{"data-bench-item-link": idStr},
				}),
				render.TextNode(it.Category),
				render.TextNode(it.Region),
				ui.StatusBadgeNode(ui.StatusBadgeConfig{Label: it.Status, Variant: statusVariant(it.Status), Dot: true}),
				render.Group(render.IntNode(it.LatencyMs), render.TextNode(" ms")),
				ui.ClusterNode(ui.ClusterConfig{Gap: "xs", NoWrap: true},
					ui.ToggleActionNode(ui.ToggleActionConfig{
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
					ui.ButtonNode(ui.ButtonConfig{
						Ctx:        ctx,
						Label:      "Archive",
						Variant:    ui.ButtonDanger,
						Size:       ui.ButtonSizeSmall,
						Action:     archiveAction,
						ExtraAttrs: html.Attrs{"data-bench-archive": idStr},
					}),
				),
			},
		}
	}

	startIdx := 0
	endIdx := 0
	if total > 0 {
		startIdx = (page-1)*pageSize + 1
		endIdx = startIdx + len(items) - 1
	}

	return html.DivNode(html.DivConfig{Class: Style.SectionStack()},
		html.HeadingNode(html.HeadingConfig{Level: 1, Class: Style.PageTitle()}, "Service Catalog"),
		html.DivNode(html.DivConfig{Class: Style.FilterBox()},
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
		),
		ui.DataTableNode(ui.DataTableNodeConfig{
			Ctx:     ctx,
			Caption: "Registered services",
			Summary: fmt.Sprintf("%d–%d of %d services", startIdx, endIdx, total),
			Path:    "/catalog",
			Query:   baseQuery,
			Columns: catalogColumns,
			Rows:    rows,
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
	component.ContextOnly
	store *Store
}

func (s *itemDetailScreen) SetParams(map[string]string) {}

func (s *itemDetailScreen) RenderNode(ctx context.Context) render.Node {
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
	labels := []string{"00h", "02h", "04h", "06h", "08h", "10h", "12h", "14h", "16h", "18h", "20h", "22h"}

	return ui.StackNode(ui.StackConfig{Gap: "xl"},
		html.DivNode(html.DivConfig{Class: Style.ItemCard()},
			html.DivNode(html.DivConfig{Class: Style.ItemHead()},
				html.DivNode(html.DivConfig{},
					html.HeadingNode(html.HeadingConfig{Level: 1, Class: Style.PageTitle()}, it.Name),
					html.ParagraphNode(html.TextConfig{Class: Style.CardSubtitle()}, render.TextNode(it.Category+" · "+it.Region+" · "+it.Version)),
				),
				ui.ClusterNode(ui.ClusterConfig{Gap: "sm"},
					ui.CopyButton(ui.CopyButtonConfig{
						Ctx:         ctx,
						Target:      "service-slug",
						Label:       "Copy slug",
						CopiedLabel: "Copied",
						ToastOnCopy: true,
						ToastTitle:  "Copied slug",
						ExtraAttrs:  html.Attrs{"data-bench-copy": "1"},
					}),
					ui.ToggleActionNode(ui.ToggleActionConfig{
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
				),
			),
			ui.ClusterNode(ui.ClusterConfig{Gap: "sm", Align: "center", Class: Style.ItemMeta()},
				ui.StatusBadgeNode(ui.StatusBadgeConfig{Label: it.Status, Variant: statusVariant(it.Status), Dot: true}),
				ui.StatusBadgeNode(ui.StatusBadgeConfig{Label: strconv.Itoa(it.LatencyMs) + " ms p50", Variant: ui.StatusInfo}),
				ui.StatusBadgeNode(ui.StatusBadgeConfig{Label: "Owner: " + it.Owner, Variant: ui.StatusNeutral}),
				render.El("code", html.Attrs{"id": "service-slug", "class": Style.CodePill()}, render.TextNode(it.Slug)),
			),
		),
		html.DivNode(html.DivConfig{Class: Style.ItemCard(), ID: "latency-chart-card"},
			html.HeadingNode(html.HeadingConfig{Level: 2, ID: "latency-chart-card-title", Class: Style.ChartTitle()}, "24h Latency (ms)"),
			html.DivNode(html.DivConfig{Class: Style.ChartWrap(), ExtraAttrs: html.Attrs{"data-bench-chart": "1"}},
				ui.LineChart(ui.LineChartConfig{
					Ctx:        ctx,
					Width:      640,
					Height:     200,
					ShowLegend: false,
					Labels:     labels,
					LabelledBy: "latency-chart-card-title",
					Series: []ui.LineSeries{
						{Name: "p50 latency", Values: it.LatencyHistory, Area: true},
					},
				}),
			),
		),
		html.DivNode(html.DivConfig{Class: Style.TabsCard()},
			ui.Tabs(ui.TabsConfig{
				Ctx:        ctx,
				SignalName: "item_detail_tab",
				StateAttrs: true,
				ExtraAttrs: html.Attrs{"data-bench-tabs": "1"},
				Tabs: []ui.TabItem{
					{
						Label:   "Overview",
						Content: html.Paragraph(html.TextConfig{}, render.Text(it.Name+" serves traffic in "+it.Region+" under the "+it.Owner+" team.")),
					},
					{
						Label:   "Metrics",
						Content: html.Paragraph(html.TextConfig{}, render.Text("Steady-state p50 latency is "+strconv.Itoa(it.LatencyMs)+" ms across 1 vCPU / 1 GiB nodes.")),
					},
					{
						Label:   "Audit",
						Content: html.Paragraph(html.TextConfig{}, render.Text("Release "+it.Version+" verified with zero failing health checks.")),
					},
				},
			}),
		),
		html.DivNode(html.DivConfig{Class: Style.DisclosureCard()},
			ui.CollapsibleNode(ui.CollapsibleConfig{
				Summary:    "Technical specifications",
				ExtraAttrs: html.Attrs{"data-bench-disclosure": "1"},
			},
				html.ParagraphNode(html.TextConfig{}, render.TextNode("Slug: "+it.Slug+" | Category: "+it.Category+" | Region: "+it.Region+" | Version: "+it.Version)),
			),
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
	return html.Div(html.DivConfig{Class: Style.SectionStack()},
		html.Heading(html.HeadingConfig{Level: 1, Class: Style.PageTitle()}, render.Text("Workspace Settings")),
		ui.Card(ui.CardConfig{Heading: "General", Description: "Server-validated workspace configuration with accessible focus management and toast feedback."},
			html.Div(html.DivConfig{Class: Style.SettingsForm()},
				ui.Form(ui.FormConfig{
					Ctx:        ctx,
					Action:     "/api/settings",
					Method:     "POST",
					ID:         "workspace-settings",
					HideSubmit: true,
					NoValidate: true,
					ExtraAttrs: html.Attrs{
						"data-bench-form":            "1",
						"data-cui-rpc":               "/api/settings",
						"data-cui-rpc-signal":        "settings_status",
						"data-cui-rpc-success-toast": "Settings saved",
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
					ui.FormField(ui.FormFieldConfig{
						Label: "Webhook API key",
						For:   "f-api-key",
						Input: func(c headless.FieldControl) render.HTML {
							return ui.PasswordInput(ui.PasswordInputConfig{
								Ctx:         ctx,
								Name:        "api_key",
								Field:       c,
								Placeholder: "pb_live_…",
								ExtraAttrs:  map[string]string{"data-bench-pw": "1"},
							})
						},
					}),
					ui.DateField(ui.DateFieldConfig{
						Ctx:   ctx,
						Name:  "maintenance_date",
						Label: "Next maintenance window",
						Value: cur.MaintenanceDate,
					}),
					html.Div(html.DivConfig{Class: Style.SubmitRow()},
						ui.Button(ui.ButtonConfig{
							Ctx:     ctx,
							Label:   "Save Settings",
							Type:    "submit",
							Variant: ui.ButtonPrimary,
						}),
					),
				),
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
