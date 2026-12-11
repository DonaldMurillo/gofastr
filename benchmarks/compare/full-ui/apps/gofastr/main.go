package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"

	uiapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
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
	pages.WithTheme(theme.Default(theme.Overrides{}))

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

	shell := uiapp.NewLayout("shell", uiapp.LayoutSpec{
		Areas: []uiapp.AreaSpec{{Name: "crumbs"}},
	}, func(ctx context.Context, l *uiapp.LayoutTree) render.HTML {
		return html.Div(html.DivConfig{ExtraAttrs: html.Attrs{"data-bench-shell": "main"}},
			renderHeader(ctx, paletteTrigger),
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
		fw.Router().Post("/__bench/reset", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { //gofastr:allow(GOFASTR1003) benchmark reset route exercised by harness/loadgen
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

func handleFavorite(store *Store) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.Atoi(router.Param(r, "id"))
		if err != nil {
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
		id, err := strconv.Atoi(router.Param(r, "id"))
		if err != nil {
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

func handleSettings(store *Store) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			WorkspaceName   string `json:"workspace_name"`
			Region          string `json:"region"`
			AlertsEmail     string `json:"alerts_email"`
			APIKey          string `json:"api_key"`
			MaintenanceDate string `json:"maintenance_date"`
		}
		if strings.Contains(r.Header.Get("Content-Type"), "application/json") {
			if err := handler.DecodeStrict(http.MaxBytesReader(w, r.Body, 1<<20), &payload); err != nil {
				writeValidationError(w, map[string][]string{"workspace_name": {"Invalid JSON body."}}, "Invalid form submission.")
				return
			}
		} else {
			_ = r.ParseForm()
			payload.WorkspaceName = r.FormValue("workspace_name")
			payload.Region = r.FormValue("region")
			payload.AlertsEmail = r.FormValue("alerts_email")
			payload.APIKey = r.FormValue("api_key")
			payload.MaintenanceDate = r.FormValue("maintenance_date")
		}

		name := strings.TrimSpace(payload.WorkspaceName)
		if len(name) < 3 {
			writeValidationError(w, map[string][]string{
				"workspace_name": {"Workspace name must be at least 3 characters."},
			}, "Workspace name must be at least 3 characters.")
			return
		}
		region := payload.Region
		if region != "us-east" && region != "eu-west" && region != "ap-south" {
			region = "us-east"
		}
		store.UpdateSettings(WorkspaceSettings{
			WorkspaceName:   name,
			Region:          region,
			AlertsEmail:     strings.TrimSpace(payload.AlertsEmail),
			APIKey:          payload.APIKey,
			MaintenanceDate: payload.MaintenanceDate,
		})
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("Settings saved for " + name))
	})
}

func writeValidationError(w http.ResponseWriter, fields map[string][]string, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"success": false,
		"error":   msg,
		"fields":  fields,
	})
}

func renderHeader(ctx context.Context, paletteTrigger render.HTML) render.HTML {
	return render.Tag("header", html.Attrs{"data-bench-header": "1"},
		ui.Container(ui.ContainerConfig{},
			ui.Cluster(ui.ClusterConfig{Gap: "md", Justify: "between", Align: "center"},
				ui.Cluster(ui.ClusterConfig{Gap: "md", Align: "center"},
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
				ui.Cluster(ui.ClusterConfig{Gap: "sm", Align: "center"},
					render.Tag("span", html.Attrs{"data-bench-cmd-trigger": "1"}, paletteTrigger),
					ui.ThemeToggle(ui.ThemeToggleConfig{
						Ctx:        ctx,
						Variant:    ui.ThemeToggleIcon,
						ExtraAttrs: html.Attrs{"data-bench-theme-toggle": "1"},
					}),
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
		if id, err := strconv.Atoi(m.Param("id")); err == nil {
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
			Eyebrow:  "PulseBench Full-UI",
			Title:    "PulseBench Operations",
			Subtitle: "Apples-to-apples rich UI benchmark comparing design systems, modals, command palettes, charts, keyboard a11y, and runtime tree-shaking under 1 vCPU / 1 GiB.",
			Actions: []render.HTML{
				ui.LinkButton(ui.LinkButtonConfig{Label: "Browse Catalog", Href: "/catalog", Variant: ui.ButtonPrimary}),
				ui.LinkButton(ui.LinkButtonConfig{Label: "Workspace Settings", Href: "/settings", Variant: ui.ButtonSecondary}),
			},
		}),
		ui.StatStrip(ui.StatStripConfig{
			Label: "Fleet summary",
			Cells: []render.HTML{
				ui.StatCard(ui.StatCardConfig{Label: "Active Services", Value: strconv.Itoa(st.Total), Plain: true}),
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
			ui.Card(ui.CardConfig{Heading: "On-Demand Components", Description: "Tables, confirm modals, charts, tabs, copy buttons, password inputs, and form validation stay off this initial route."},
				html.Paragraph(html.TextConfig{}, render.Text("Use the top nav or press Ctrl+K to jump directly to any service.")),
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
		archiveAttrs := interactive.Post("/api/items/" + idStr + "/archive").
			WithConfirmDialog(interactive.Confirm{
				Title:   "Archive " + it.Name + "?",
				Message: "This removes the service from the active catalog.",
				Accept:  "Archive",
				Danger:  true,
			}).
			OnSuccessToast("Service archived").
			OnSuccess(interactive.Navigate("/catalog")).
			Attrs()
		archiveAttrs["data-bench-archive"] = idStr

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
				"actions": ui.Cluster(ui.ClusterConfig{Gap: "xs"},
					ui.ToggleAction(ui.ToggleActionConfig{
						Ctx:            ctx,
						Endpoint:       "/api/items/" + idStr + "/favorite",
						IdleLabel:      "Star",
						CommittedLabel: "Starred",
						Committed:      it.Favorited,
						AllowUntoggle:  true,
						Variant:        ui.ButtonSecondary,
						Size:           ui.ButtonSizeSmall,
						ExtraAttrs:     html.Attrs{"data-bench-fav": idStr},
					}),
					ui.Button(ui.ButtonConfig{
						Ctx:        ctx,
						Label:      "Archive",
						Variant:    ui.ButtonDanger,
						Size:       ui.ButtonSizeSmall,
						ExtraAttrs: archiveAttrs,
					}),
				),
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
				{Key: "actions", Header: "Actions", Fit: true},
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
	id, _ := strconv.Atoi(m.Param("id"))
	it, ok := s.store.Get(id)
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

	return ui.Stack(ui.StackConfig{Gap: "lg"},
		ui.Card(ui.CardConfig{
			Heading:      it.Name,
			HeadingLevel: 1,
			Description:  fmt.Sprintf("%s · %s · %s", it.Category, it.Region, it.Version),
			Action: ui.Cluster(ui.ClusterConfig{Gap: "sm"},
				ui.CopyButton(ui.CopyButtonConfig{
					Ctx:         ctx,
					Target:      "service-slug",
					Label:       "Copy slug",
					CopiedLabel: "Copied",
					ToastOnCopy: true,
					ToastTitle:  "Copied slug",
					ExtraAttrs:  html.Attrs{"data-bench-copy": "1"},
				}),
				ui.ToggleAction(ui.ToggleActionConfig{
					Ctx:            ctx,
					Endpoint:       "/api/items/" + idStr + "/favorite",
					IdleLabel:      "Star",
					CommittedLabel: "Starred",
					Committed:      it.Favorited,
					AllowUntoggle:  true,
					Variant:        ui.ButtonSecondary,
					ExtraAttrs:     html.Attrs{"data-bench-fav": idStr},
				}),
			),
		},
			ui.Cluster(ui.ClusterConfig{Gap: "sm", Align: "center"},
				ui.StatusBadge(ui.StatusBadgeConfig{Label: it.Status, Variant: statusVariant(it.Status), Dot: true}),
				ui.StatusBadge(ui.StatusBadgeConfig{Label: fmt.Sprintf("%d ms p50", it.LatencyMs), Variant: ui.StatusInfo}),
				ui.StatusBadge(ui.StatusBadgeConfig{Label: "Owner: " + it.Owner, Variant: ui.StatusNeutral}),
				render.Tag("code", html.Attrs{"id": "service-slug"}, render.Text(it.Slug)),
			),
		),
		ui.Card(ui.CardConfig{Heading: "24h Latency (ms)", ID: "latency-chart-card"},
			html.Div(html.DivConfig{ExtraAttrs: html.Attrs{"data-bench-chart": "1"}},
				ui.LineChart(ui.LineChartConfig{
					Ctx:        ctx,
					Width:      640,
					Height:     200,
					ShowLegend: true,
					Labels:     labels,
					LabelledBy: "latency-chart-card-title",
					Series: []ui.LineSeries{
						{Name: "p50 latency", Values: it.LatencyHistory, Area: true},
					},
				}),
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
		ui.Card(ui.CardConfig{Heading: "General", Description: "Server-validated workspace configuration with accessible focus management and toast feedback."},
			ui.Form(ui.FormConfig{
				Ctx:         ctx,
				Action:      "/api/settings",
				Method:      "POST",
				ID:          "workspace-settings",
				SubmitLabel: "Save Settings",
				NoValidate:  true,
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
