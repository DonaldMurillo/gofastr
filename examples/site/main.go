package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/assets/brand"
	gflog "github.com/DonaldMurillo/gofastr/battery/log"
	"github.com/DonaldMurillo/gofastr/battery/sitesearch"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core-ui/island"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core-ui/widget/preset"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/examples/site/docpage"
	"github.com/DonaldMurillo/gofastr/examples/site/sitefooter"
	"github.com/DonaldMurillo/gofastr/examples/site/siteheader"
	"github.com/DonaldMurillo/gofastr/examples/site/siteradio"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/docs"
	"github.com/DonaldMurillo/gofastr/framework/docs/mcptools"
	"github.com/DonaldMurillo/gofastr/framework/gallery"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	fwimage "github.com/DonaldMurillo/gofastr/framework/image"
	"github.com/DonaldMurillo/gofastr/framework/isolation"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/icons"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

func main() {
	fwApp := setupServer()
	if dir := exportDir(os.Args[1:]); dir != "" {
		if err := fwApp.InitPlugins(); err != nil {
			fmt.Fprintf(os.Stderr, "export: %v\n", err)
			os.Exit(1)
		}
		if err := fwApp.ExportStatic(context.Background(), dir, exportBase(os.Args[1:])); err != nil {
			fmt.Fprintf(os.Stderr, "export: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("static site exported to %s\n", dir)
		return
	}
	addr, err := isolation.ListenAddr(".", ":8083")
	if err != nil {
		fmt.Fprintf(os.Stderr, "listen address: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("━─────────────────────────────────────────────\n  GoFastr product site (v2)\n  %s\n━─────────────────────────────────────────────\n", siteURL(addr))
	if err := fwApp.Start(addr); err != nil {
		fmt.Fprintf(os.Stderr, "Server error: %v\n", err)
		os.Exit(1)
	}
}

func siteURL(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "http://" + addr
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		return "http://" + net.JoinHostPort("localhost", port)
	}
	return "http://" + addr
}

func flagValue(args []string, name string) string {
	for i := range args {
		switch {
		case args[i] == name && i+1 < len(args):
			return args[i+1]
		case strings.HasPrefix(args[i], name+"="):
			return strings.TrimPrefix(args[i], name+"=")
		}
	}
	return ""
}

func exportDir(args []string) string  { return flagValue(args, "--export") }
func exportBase(args []string) string { return flagValue(args, "--export-base") }

func mustRegisterBattery(fwApp *framework.App, b framework.Battery) {
	if err := fwApp.Batteries.Register(b); err != nil {
		panic(err)
	}
}

func setupServer() *framework.App {
	site := app.NewApp("GoFastr")
	site.WithTheme(createTheme().Extend(siteheader.Tokens, sitefooter.Tokens, docpage.Tokens))

	_, paletteBuilder := ui.CommandPalette(ui.CommandPaletteConfig{
		Name: "site-command-palette", Placeholder: "Search docs, examples, components…",
		Commands: paletteCommands(), Search: true, SearchPage: "/search", FallbackHref: "/search",
	})
	search := sitesearch.New(siteSearchConfig())
	docsLink := app.NewOutlet("docs-link")
	radioVisible := func() bool { return true }
	site.SetDefaultLayout(mainLayout(docsLink, func() bool { return radioVisible() }))
	registerHome(site, docsLink, siteheader.HomeDocs())
	presence := &PresenceScreen{}
	registerScreens(site, search, presence)

	allowAIBots, markdownNeg := true, true
	host := uihost.New(site,
		uihost.WithNotFoundScreen(&NotFoundScreen{}),
		uihost.WithPublicLLMMD(),
		uihost.WithAppIcons(fwimage.AppIcons(brand.IconPNG())),
		uihost.WithDescription("Full-stack web apps in Go for one developer working with coding agents. Write the UI and server in plain Go and ship one binary, with no separate frontend build."),
		uihost.WithOpenGraph(uihost.OG{Title: "GoFastr", Image: publicURL() + shareImagePath, Type: "website"}),
		uihost.WithTwitterCard(uihost.TwitterCard{Card: "summary_large_image"}),
		uihost.WithSitemap(uihost.SitemapConfig{BaseURL: publicURL(), AutoCanonical: true, ExcludePaths: []string{"/search"}}),
		uihost.WithRobots(uihost.RobotsConfig{Disallow: []string{"/__gofastr/"}}),
		uihost.WithAgentReady(uihost.AgentReadyConfig{
			Title:              "GoFastr",
			Summary:            "Full-stack web apps in Go for one developer working with coding agents. Write the UI and server in plain Go, start small with progressive hydration and shared layouts, and ship one binary with SQLite or Postgres, auth, and MCP.",
			WhenToUse:          llmsWhenToUse(),
			CLI:                llmsCLI(),
			Sections:           llmsSections(),
			FullTextFunc:       llmsFullText,
			AllowAIBots:        &allowAIBots,
			ContentNegotiation: &markdownNeg,
			ContentSignals:     "ai-train=no, search=yes, ai-input=yes",
			AgentCard: &uihost.AgentCardConfig{
				Name:        "GoFastr",
				Description: "Framework docs and tools for the GoFastr docs site, served over MCP.",
				MCPEndpoint: "/mcp",
				SigningKeys: siteAgentCardSigningKeys(),
			},
		}),
		uihost.WithExtraScripts("/__site/livedash-reducers.js"),
	)
	host.SetStaticFS(homeAssets)

	presence.islands = host.Islands
	host.Islands.SetOnPresenceChange(func(topic string) {
		rosterHTML := string(renderPresenceRoster(host.Islands.PresenceRoster(topic)))
		for _, sid := range host.Islands.PresenceSessions(topic) {
			host.Islands.PushUpdate(island.IslandUpdate{IslandID: "presence-roster-" + topic, HTML: rosterHTML}, sid)
		}
	})

	publicRadio := siteOrigin == defaultOrigin && siteradio.ConfigFromEnv().BaseURL == ""
	var securityHeaders middleware.SecurityHeadersConfig
	if publicRadio {
		securityHeaders.MediaSources = []string{siteradio.MediaSource}
	}
	fwApp := framework.NewUIHostApp(host,
		framework.WithConfig(framework.AppConfig{Name: "site", BaseURL: publicURL(), SecurityHeaders: securityHeaders}),
		framework.WithMCPIntrospection(),
		framework.WithMCPTools(mcptools.Register),
		framework.WithMCP(),
		framework.WithAgentSkills(agentSkills()),
		framework.WithDIDWeb(siteDIDWebConfig()),
		framework.WithAgentPlugin(siteAgentPluginConfig()),
		framework.WithRSL(siteRSLConfig()),
		framework.WithNLWeb(siteNLWebConfig(search)),
		framework.WithAuthMD(siteAuthMDConfig()),
		framework.WithAPICatalog(siteAPICatalog()...),
		framework.WithARD(ardConfig()),
	)
	fwApp.RegisterPlugin(gflog.New(gflog.Config{}))
	fwApp.RegisterReadiness("docs-embed", func(context.Context) error {
		topics, err := docs.List()
		if err != nil {
			return err
		}
		if len(topics) == 0 {
			return fmt.Errorf("embedded docs corpus is empty")
		}
		return nil
	})

	r := fwApp.Router()
	mountSiteWebMCP(r, host)
	widget.MountBuilder(r, paletteBuilder)
	for _, b := range []framework.Battery{
		search,
		&llmsExport{handler: r},
		exportedFiles{"site-canvas-pictures", docsPictures},
		siteradio.StaticExport(),
	} {
		mustRegisterBattery(fwApp, b)
	}
	mountShareImage(fwApp)
	if publicRadio {
		siteradio.MountMedia(fwApp)
		if store := siteradio.MediaStoreFromApp(fwApp); store != nil {
			radioVisible = store.HasVisibleTracks
		}
	} else {
		siteradio.Mount(r)
	}

	registerDocMarkdownRoutes(r)
	mountAgentSkill(r)
	registerGuideSuggestions(fwApp)
	registerGuidePalette(fwApp)
	registerGuideFilters(fwApp)
	registerGuideLightbox(fwApp)
	registerDemoEndpoints(fwApp, host)
	mountDemoWidgets(r)
	registerPrintDemos(fwApp)
	mountCanvasDemo(r)
	mountWorkflowDemo(r)
	fwApp.Use(siteRequests.middleware)
	startLiveDashTicker(fwApp, host)
	wireFakeAnalytics(host, fwApp)
	return fwApp
}

// postDemo mounts an unauthenticated docs-site demo endpoint (no state or per-visitor demo state).
func postDemo(r *router.Router, path string, h http.HandlerFunc) {
	r.Post(path, h)
}

func noContentHandler(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }

func errorHandler(code int, msg string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { http.Error(w, msg, code) }
}

func registerDemoEndpoints(fwApp *framework.App, host *uihost.UIHost) {
	r := fwApp.Router()
	for _, route := range []struct {
		path string
		h    http.HandlerFunc
	}{
		{"/__site/kiln/approve", noContentHandler},
		{"/__site/kiln/reject", noContentHandler},
		{"/components/tag", guideServeTagDismiss},
		{"/__site/toggle/noop", noContentHandler},
		{"/__site/headless/subscribe", serveHeadlessSubscribe},
		{"/__site/headless/settings", serveHeadlessSettings},
		{"/__site/optimistic/edit/ok", noContentHandler},
		{"/__site/optimistic/edit/fail", errorHandler(http.StatusUnprocessableEntity, "validation failed")},
		{"/__site/optimistic/slow", func(w http.ResponseWriter, _ *http.Request) {
			time.Sleep(500 * time.Millisecond)
			w.WriteHeader(http.StatusNoContent)
		}},
		{"/__site/optimistic/fail", errorHandler(http.StatusUnprocessableEntity, "save failed")},
		{"/__site/optimistic/create", serveOptimisticCreate},
		{"/__site/optimistic/delete", serveOptimisticDelete},
		{"/__site/optimistic/delete/fail", errorHandler(http.StatusUnprocessableEntity, "delete rejected (demo)")},
		{"/__site/interactive/counter", serveInteractiveCounter},
		{"/__site/interactive/open-drawer", noContentHandler},
		{"/__site/interactive/submit", serveInteractiveSubmit},
		{"/__site/interactive/navigate", noContentHandler},
		{"/__site/interactive/error", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, "something went wrong")
		}},
		{"/__site/textarea/summary", textareaSummaryDemo},
		{"/__site/textfield/workspace", textFieldDemo},
		{"/__site/password/check", passwordCheckDemo},
		{"/__site/onetimecode/verify", echoDemoField(oneTimeCodeField, "✓ Received verbatim: ")},
		{"/__site/inputgroup/subdomain", echoDemoField(subdomainField, "✓ Received: ")},
		{"/__site/numberfield/seats", numberFieldSeatsDemo},
		{"/__site/checkbox/terms", checkboxTermsDemo},
		{"/__site/switch/mfa", switchMFADemo},
		{"/__site/select/region", selectRegionDemo},
		{"/__site/form/project", formProjectDemo},
		{"/__site/sortable/move", serveSortableMove},
		{"/__site/toast/push", func(w http.ResponseWriter, _ *http.Request) {
			ui.AddToastSuccess(w, "Saved", "Pushed from the server via the X-Gofastr-Toast header.", 5000)
			w.WriteHeader(http.StatusNoContent)
		}},
	} {
		postDemo(r, route.path, route.h)
	}
	r.Post(wizardDemoPath, wizardDemoPost(host))

	for _, route := range []struct {
		path string
		h    http.HandlerFunc
	}{
		{"/__site/toggle/noop", noContentHandler},
		{"/__site/headless/invoices/{theme}", serveHeadlessInvoices},
		{"/__site/headless/late", serveHeadlessLate},
		{"/__site/sortable/conflict", serveSortableConflict},
		{"/__site/workspace/ticket", serveWorkspaceTicket},
		{"/__site/workspace/customer", serveWorkspaceCustomer},
		{gallery.DatePickerDemoEndpoint, serveDatePickerDemo},
		{"/__site/datepicker/single-month", serveGuideSingleDateMonth},
		{"/__site/livedash-reducers.js", serveLiveDashReducers},
		{"/__site/livedash/health", noContentHandler},
		{"/__site/livedash/poll-fragment", serveLiveDashPoll},
		{"/__site/livedash/refresh", serveLiveDashRefresh},
	} {
		r.Get(route.path, route.h)
	}
}

func serveDatePickerDemo(w http.ResponseWriter, r *http.Request) {
	render.RespondHTML(w, ui.DatePickerMonth(gallery.DatePickerDemoFor(r.Context(), r.URL.Query().Get("month"))))
}

func serveLiveDashPoll(w http.ResponseWriter, _ *http.Request) {
	render.RespondHTML(w, renderDashPollCards(liveDash.snapshot()))
}

func mountDemoWidgets(r *router.Router) {
	widget.MountBuilder(r, interactive.SectionMenuDrawer(docsSectionMenuConfig()))
	widget.MountBuilder(r, interactive.SectionMenuDrawer(demoSectionMenuConfig()))
	guideMountSectionMenu(r)
	guideSetupNotificationBell(r)
	for _, b := range gallery.OptimisticDeleteModals() {
		widget.MountBuilder(r, b)
	}
	modalBody := ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyBetween, Align: ui.AlignCenter, NoWrap: true, Gap: ui.GapMD},
			html.Heading(html.HeadingConfig{Level: 3, ID: "demo-modal-heading"}, render.Text("Action confirmed")),
			ui.Button(ui.ButtonConfig{Label: "Close", Icon: icons.X, IconOnly: true, Variant: ui.ButtonGhost, ExtraAttrs: html.Attrs{"data-cui-action": "close"}}),
		),
		html.Paragraph(html.TextConfig{}, render.Text("The server accepted the request (2xx) and opened this dialog in place.")),
		ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyEnd, Gap: ui.GapSM},
			ui.Button(ui.ButtonConfig{Label: "Done", Variant: ui.ButtonPrimary, ExtraAttrs: html.Attrs{"data-cui-action": "close"}}),
		),
	)
	widget.MountBuilder(r, preset.Modal("demo-result-modal").LabelledBy("demo-modal-heading").Slot("body", app.NewStaticComponent(modalBody)).Hidden())
	mountHomeDemo(r)
	gallery.MountDemoWidgets(r, gallery.DemoWidgetPages{
		Modal:       []string{"/components/modal"},
		Drawer:      []string{"/components/drawer"},
		BottomSheet: []string{"/components/bottomsheet"},
		Popover:     []string{"/components/popover"},
		Sidebar:     []string{"/components/sidebardrawertrigger", "/headless/sidebardrawertrigger"},
	})
	ui.MountSidebar(widgetMounter{r}, guideSidebarConfig(), "/components/sidebar")
	ui.MountSidebar(widgetMounter{r}, guideSidebarCompactConfig(), "/components/sidebar")
	ui.MountSidebar(widgetMounter{r}, guideSidebarBrandRailConfig(), "/components/sidebarbrand")
	gallery.MountDemoFormRoute(r, func(slug string) string { return "/components/" + slug })
	_ = mountDemoUploadRoutes(r)
	widget.MountBuilder(r, preset.ToastStack("site-toasts").Mount(widget.TopRight))
}

func startLiveDashTicker(fwApp *framework.App, host *uihost.UIHost) {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		ticker := time.NewTicker(700 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				liveDash.tick()
				liveDash.pushAll(host.Islands)
			}
		}
	}()
	fwApp.OnStop(func() error { cancel(); return nil })
}

func serveOptimisticCreate(w http.ResponseWriter, r *http.Request) {
	sess := demoStateWrite(w, r)
	sess.mu.Lock()
	if len(sess.createNotes) < demoMaxCreateNotes {
		id := fmt.Sprintf("n%d", sess.createNext)
		sess.createNext++
		sess.createNotes = append(sess.createNotes, optimisticNote{
			ID: id, Title: fmt.Sprintf("Note #%d (created %s)", sess.createNext-1, time.Now().Format("15:04:05")),
		})
	}
	body := gallery.RenderOptimisticCreateList(sess.createNotes)
	sess.mu.Unlock()
	render.RespondHTML(w, body)
}

func serveOptimisticDelete(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	sess := demoStateWrite(w, r)
	sess.mu.Lock()
	if id != "" {
		next := sess.deleteNotes[:0]
		for _, n := range sess.deleteNotes {
			if n.ID != id {
				next = append(next, n)
			}
		}
		sess.deleteNotes = append([]optimisticNote(nil), next...)
	}
	body := gallery.RenderOptimisticDeleteList(sess.deleteNotes)
	sess.mu.Unlock()
	render.RespondHTML(w, body)
}

func serveInteractiveCounter(w http.ResponseWriter, r *http.Request) {
	sess := demoStateWrite(w, r)
	sess.mu.Lock()
	sess.counter++
	n := sess.counter
	sess.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `%d`, n)
}

func serveInteractiveSubmit(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Message string `json:"message"`
	}
	if !decodeStrictJSON(w, r, 4<<10, &body) {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode("✓ Received: " + body.Message)
}

func serveSortableMove(w http.ResponseWriter, r *http.Request) {
	if !parseCappedForm(w, r, 4<<10, "bad request") {
		return
	}
	if r.URL.Query().Get("list") == "priorities" {
		savePriorities(w, r)
		return
	}
	container, moved, orderStr, version := r.FormValue("container"), r.FormValue("moved"), r.FormValue("order"), r.FormValue("version")
	sess := demoStateWrite(w, r)
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if version != "" && version != fmt.Sprintf("v%d", sess.kanbanVer) {
		w.WriteHeader(http.StatusConflict)
		return
	}
	destIdx, destCol := sess.columnByID(container)
	if destCol == nil {
		http.Error(w, "unknown container", http.StatusBadRequest)
		return
	}
	applyKanbanMove(sess.kanban, destIdx, moved, orderStr)
	sess.kanbanVer++
	ui.RenewSortableVersion(w, fmt.Sprintf("v%d", sess.kanbanVer))
	w.WriteHeader(http.StatusNoContent)
}

func applyKanbanMove(cols []kanbanColumn, destIdx int, moved, orderStr string) {
	cardMap := make(map[string]kanbanCard)
	for _, col := range cols {
		for _, c := range col.Cards {
			cardMap[c.Key] = c
		}
	}
	cols[destIdx].Cards = orderedKanbanCards(cardMap, orderStr)
	if moved == "" {
		return
	}
	for i := range cols {
		if i != destIdx {
			cols[i].Cards = removeKanbanCard(cols[i].Cards, moved)
		}
	}
}

func orderedKanbanCards(cardMap map[string]kanbanCard, orderStr string) []kanbanCard {
	var out []kanbanCard
	seen := make(map[string]bool, len(cardMap))
	for k := range strings.SplitSeq(orderStr, ",") {
		k = strings.TrimSpace(k)
		if k == "" || seen[k] {
			continue
		}
		if c, ok := cardMap[k]; ok {
			seen[k] = true
			out = append(out, c)
		}
	}
	return out
}

func removeKanbanCard(cards []kanbanCard, key string) []kanbanCard {
	for i, c := range cards {
		if c.Key == key {
			return append(cards[:i], cards[i+1:]...)
		}
	}
	return cards
}

func serveSortableConflict(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	sess := demoStateForRequest(r)
	sess.mu.Lock()
	defer sess.mu.Unlock()
	_, col := sess.columnByID(r.URL.Query().Get("container"))
	if col == nil {
		http.Error(w, "unknown container", http.StatusNotFound)
		return
	}
	cfg := col.SortableConfig(sess.kanbanVer)
	ui.RenewSortableVersion(w, cfg.Version)
	render.RespondHTML(w, ui.SortableListItems(cfg))
}

func serveWorkspaceTicket(w http.ResponseWriter, r *http.Request) {
	t, ok := wsTicketByID(r.URL.Query().Get("id"))
	if !ok {
		http.Error(w, "unknown ticket", http.StatusNotFound)
		return
	}
	render.RespondHTML(w, renderTicketDetail(t))
}

func serveWorkspaceCustomer(w http.ResponseWriter, r *http.Request) {
	c, ok := wsCustomers[r.URL.Query().Get("id")]
	if !ok {
		http.Error(w, "unknown customer", http.StatusNotFound)
		return
	}
	render.RespondHTML(w, renderCustomerDetail(c))
}

func serveLiveDashReducers(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	fmt.Fprint(w, `(function(){
  var G = window.__gofastr = window.__gofastr || {};
  G._reducers = G._reducers || {};
  // Mirrors dashStatusLabel(open, ackd) in screen_livedash.go.
  G._reducers['dash.status'] = function(deps) {
    var open = (deps['dash.incidentsOpen'] - 0) || 0;
    if (open <= 0) return 'All systems operational';
    if (open <= 2) return 'Degraded: ' + open + ' open';
    return 'Major incident: ' + open + ' open';
  };
})();
`)
}

func serveLiveDashRefresh(w http.ResponseWriter, r *http.Request) {
	snap := liveDash.snapshot()
	var body render.HTML
	switch r.URL.Query().Get("island") {
	case "stats":
		body = renderDashStats(snap)
	case "feed":
		body = renderDashFeed(snap)
	case "jobs":
		body = renderDashJobs(snap)
	default:
		http.NotFound(w, r)
		return
	}
	render.RespondHTML(w, body)
}

func paletteCommands() []ui.PaletteCommand {
	return []ui.PaletteCommand{
		{Label: "Get started", Href: "/get-started", Meta: "/get-started"},
		{Label: "Why GoFastr?", Href: "/philosophy", Meta: "/philosophy"},
		{Label: "All docs", Href: "/docs/", Meta: "/docs/"},
		{Label: "Components", Href: "/components/", Meta: "/components/"},
		{Label: "Headless primitives", Href: "/headless/", Meta: "/headless/"},
		{Label: "Examples", Href: "/examples", Meta: "/examples"},
		{Label: "Plugins", Href: "/plugins", Meta: "/plugins"},
		{Label: "Kiln", Href: "/kiln", Meta: "/kiln"},
	}
}

func siteSearchConfig() sitesearch.Config {
	exclude := make([]string, 0, len(landingRoutes)-1)
	for _, r := range landingRoutes[1:] {
		exclude = append(exclude, "/examples/headless/"+r.Segment)
	}
	return sitesearch.Config{
		Exclude: exclude,
		Groups: []sitesearch.Group{
			{Prefix: "/docs/", Label: "Docs"},
			{Prefix: "/components/", Label: "Components"},
			{Prefix: "/examples", Label: "Examples"},
			{Prefix: "/headless", Label: "Headless"},
			{Prefix: "/plugins", Label: "Plugins"},
			{Prefix: "/kiln", Label: "Kiln"},
		},
	}
}

func registerScreens(site *app.App, search *sitesearch.Battery, presence *PresenceScreen) {
	group, out := docsGroup()
	for _, hub := range hubScreens() {
		group.Screen(guideScreen(hub.Path, hub.Screen, out).Fill(out.Rail, hub.Screen.TOC()), nil)
	}
	group.Screen(guideScreen("/get-started", &GetStartedScreen{}, out).Fill(out.Rail, app.NewStaticComponent(contentsRail(gsPath))), nil)
	group.Screen(guideScreen("/philosophy", &PhilosophyScreen{}, out).Fill(out.Rail, app.NewStaticComponent(phTOC())), nil)
	for _, page := range projectPages {
		scr := newProjectDocScreen(page)
		group.Screen(guideScreen(page.Path, scr, out).Fill(out.Rail, app.NewStaticComponent(scr.TOC())), nil)
	}
	for _, page := range sitePages {
		group.Screen(guideScreen(page.Path, page, out).Fill(out.Rail, app.NewStaticComponent(page.TOC())), nil)
	}
	group.Screen(guideScreen("/kiln", &KilnScreen{}, out), nil)

	for _, s := range []struct {
		path string
		comp component.Component
		opts []app.ScreenOption
	}{
		{"/search", sitesearch.Screen(search), nil},
		{"/examples", &ExamplesScreen{}, nil},
		{"/examples/workspace", &WorkspaceScreen{}, nil},
		{"/examples/catalog", &CatalogScreen{}, nil},
		{"/examples/catalog/:id", &CatalogItemScreen{}, []app.ScreenOption{app.InterceptFrom("/examples/catalog", app.ScreenDrawer, "/components/drawerbar")}},
		{"/examples/presence", presence, nil},
		{"/examples/live-dashboard", &LiveDashboardScreen{}, nil},
		{"/examples/canvas", &CanvasScreen{}, nil},
		{"/examples/workflow", &WorkflowScreen{}, []app.ScreenOption{app.NoScreenCache()}},
		{"/plugins", &PluginsScreen{}, nil},
		{"/plugins/:name", &PluginScreen{}, nil},
		{"/components/", &ComponentsIndexScreen{}, nil},
	} {
		group.Screen(groupScreen(s.path, s.comp, s.opts...), nil)
	}
	for _, entry := range componentCatalog {
		showcase := &ComponentShowcaseScreen{Entry: entry}
		detail := groupScreen("/components/"+entry.Slug, showcase).Fill(out.Crumbs, app.NewContextComponent(showcase.crumbs))
		if guide := componentGuides[entry.Slug]; guide.published() && !guide.Wide {
			detail.Fill(out.Rail, app.NewContextComponent(func(ctx context.Context) render.HTML {
				if sitesearch.Indexing(ctx) {
					return ""
				}
				return guide.outline(entry.Slug, entry.Name)
			}))
		}
		group.Screen(detail, nil)
	}
	site.Router.ScreenGroup(group)

	for _, s := range []struct {
		path string
		comp component.Component
		opts []app.ScreenOption
	}{
		{"/examples/headless/:theme/landing", &HeadlessLandingScreen{}, nil},
		{"/examples/headless/:theme/dashboard", &HeadlessDashboardScreen{}, nil},
		{"/reader", &ArticleScreen{}, []app.ScreenOption{app.AsArticle()}},
		{"/seo", &SEOScreen{}, nil},
		{"/seo-bundle", &SEOBundleScreen{}, nil},
		{wizardDemoPath, &WizardDemoScreen{}, nil},
	} {
		site.Register(s.path, s.comp, nil, s.opts...)
	}

	hFrame, hOut := headlessLayout()
	hGroup := app.NewScreenGroup("/headless", hFrame)
	hGroup.Screen(groupScreen("/headless/", &HeadlessIndexScreen{}), nil)
	for _, spec := range headless.Specs() {
		prim := &HeadlessPrimitiveScreen{Spec: spec}
		detail := groupScreen(headlessPath(spec.Name), prim).
			Fill(hOut.Crumbs, app.NewContextComponent(prim.crumbs)).
			Fill(hOut.Rail, app.NewContextComponent(func(ctx context.Context) render.HTML {
				if sitesearch.Indexing(ctx) {
					return ""
				}
				return prim.outline()
			}))
		hGroup.Screen(detail, nil)
	}
	site.Router.ScreenGroup(hGroup)
}

type widgetMounter struct{ r *router.Router }

func (m widgetMounter) MountWidget(def *widget.Definition) { widget.Mount(m.r, def) }

var (
	textareaSummaryDemo  = demoValidator(schema.Field{Name: "incident_summary", Type: schema.Text, Required: true, Min: new(20.0)})
	passwordCheckDemo    = demoValidator(schema.Field{Name: "passphrase", Type: schema.String, Required: true, Min: new(12.0)})
	numberFieldSeatsDemo = demoValidator(schema.Field{Name: "max_seats", Type: schema.Int, Required: true, Min: new(1.0), Max: new(50.0)})
	checkboxTermsDemo    = demoValidator(schema.Field{Name: "terms", Type: schema.Enum, Required: true, Values: []string{"accepted"}})
	switchMFADemo        = demoValidator(schema.Field{Name: "enforce_mfa", Type: schema.Enum, Required: true, Values: []string{"true"}})
	selectRegionDemo     = demoValidator(schema.Field{Name: "region", Type: schema.Enum, Required: true, Values: []string{"us", "eu"}})
	textFieldDemo        = demoValidator(
		schema.Field{Name: "workspace_slug", Type: schema.String, Required: true, Min: new(3.0), Max: new(32.0), Pattern: "^[a-z]+(-[a-z]+)*$"},
		schema.Field{Name: "custom_domain", Type: schema.String, Required: true, Max: new(253.0), Pattern: `^([a-z0-9]([a-z0-9-]*[a-z0-9])?\.)+[a-z]{2,}$`},
	)
	projectSlugField = schema.Field{Name: "project_slug", Type: schema.String, Required: true, Pattern: "^[a-z0-9-]{3,}$"}
	formProjectDemo  = demoValidator(projectSlugField, schema.Field{Name: "seat_limit", Type: schema.Int, Required: true, Min: new(1.0)})
	subdomainField   = schema.Field{Name: "subdomain", Type: schema.String, Required: true, Max: new(63.0), Pattern: "^(?:" + subdomainPattern + ")$"}
	oneTimeCodeField = schema.Field{Name: "code", Type: schema.String, Required: true, Pattern: "^[0-9]{6}$"}
)

func isSlugToken(s string) bool { return schema.Validate(projectSlugField, s) == nil }

func decodeStrictJSON(w http.ResponseWriter, r *http.Request, limit int64, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	if err := handler.DecodeStrict(r.Body, dst); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
		} else {
			http.Error(w, "invalid JSON body", http.StatusBadRequest)
		}
		return false
	}
	return true
}

func parseCappedForm(w http.ResponseWriter, r *http.Request, limit int64, errMsg string) bool {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	if err := r.ParseForm(); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
		} else {
			http.Error(w, errMsg, http.StatusBadRequest)
		}
		return false
	}
	return true
}

func demoValidator(fields ...schema.Field) http.HandlerFunc {
	s := schema.Schema{Fields: fields}
	return func(w http.ResponseWriter, r *http.Request) {
		values, ok := decodeDemoBody(w, r)
		if !ok {
			return
		}
		if res := schema.ValidateAll(s, values); !res.Valid {
			handler.WriteError(w, r, handler.ValidationError(res.Errors))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func decodeDemoBody(w http.ResponseWriter, r *http.Request) (map[string]any, bool) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<10))
	if err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
		} else {
			http.Error(w, "invalid JSON body", http.StatusBadRequest)
		}
		return nil, false
	}
	var values map[string]any
	if err := handler.UnmarshalStrict(body, &values, handler.UseNumber()); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return nil, false
	}
	return values, true
}

func echoDemoField(field schema.Field, prefix string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		values, ok := decodeDemoBody(w, r)
		if !ok {
			return
		}
		value, isString := values[field.Name].(string)
		if !isString {
			delete(values, field.Name)
		}
		if res := schema.ValidateAll(schema.Schema{Fields: []schema.Field{field}}, values); !res.Valid {
			handler.WriteError(w, r, handler.ValidationError(res.Errors))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		json.NewEncoder(w).Encode(prefix + value)
	}
}
