// =============================================================================
// examples/site, the GoFastr product site AND the canonical feature gallery.
// The single example app: the product/marketing pages, the docs, and a
// one-page-per-primitive component showcase plus SEO / wizard / print demos.
//
// Boot: core-ui app + typed v2 theme + StyleSheet DSL output + UIHost on :8083.
// Plus a global ui.CommandPalette wired into the nav, a ui.ThemeToggle in the
// chrome, and a custom 404 screen rendered through the same layout. Dev
// livereload + SSE come for free via framework.NewApp.
// =============================================================================

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/assets/brand"
	gflog "github.com/DonaldMurillo/gofastr/battery/log"
	"github.com/DonaldMurillo/gofastr/battery/sitesearch"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core-ui/island"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core-ui/widget/preset"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/examples/site/docpage"
	"github.com/DonaldMurillo/gofastr/examples/site/sitefooter"
	"github.com/DonaldMurillo/gofastr/examples/site/siteheader"
	"github.com/DonaldMurillo/gofastr/examples/site/siteradio"
	"github.com/DonaldMurillo/gofastr/examples/site/tracker"
	"github.com/DonaldMurillo/gofastr/examples/site/tracker/appbar"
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

	// `site --export <dir>` renders the whole site to static HTML + assets
	// and exits, the native replacement for the wget mirror pages.yml used
	// to ship. Declaration-driven (no crawling) and dumps the split runtime
	// modules the crawl broke. See framework.App.ExportStatic.
	if dir := exportDir(os.Args[1:]); dir != "" {
		if err := fwApp.ExportStatic(context.Background(), dir, exportBase(os.Args[1:])); err != nil {
			fmt.Fprintf(os.Stderr, "export: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("static site exported to %s\n", dir)
		return
	}

	// $PORT wins (gofastr dev, dev-watch, and PaaS runtimes inject it, as a
	// bare port or host:port); default 8083 for plain `go run .`.
	addr, err := isolation.ListenAddr(".", ":8083")
	if err != nil {
		fmt.Fprintf(os.Stderr, "listen address: %v\n", err)
		os.Exit(1)
	}
	fmt.Println("━─────────────────────────────────────────────")
	fmt.Println("  GoFastr product site (v2)")
	fmt.Println("  " + siteURL(addr))
	fmt.Println("━─────────────────────────────────────────────")
	if err := fwApp.Start(addr); err != nil {
		fmt.Fprintf(os.Stderr, "Server error: %v\n", err)
		os.Exit(1)
	}
}

// siteURL is the browser URL for a listen address: one that binds every
// interface (":8083", "0.0.0.0:8083", "[::]:8083") is opened as
// localhost, any other host:port as given.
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

// exportDir scans args for `--export <dir>` or `--export=<dir>`, returning
// the target directory or "" when the flag is absent. Used by main to switch
// between serving and one-shot static export.
func exportDir(args []string) string {
	for i := range args {
		switch {
		case args[i] == "--export" && i+1 < len(args):
			return args[i+1]
		case strings.HasPrefix(args[i], "--export="):
			return strings.TrimPrefix(args[i], "--export=")
		}
	}
	return ""
}

// exportBase extracts the --export-base <path> flag (the URL subpath the
// static site is served under, e.g. "/gofastr" for a GitHub Pages project
// site). Returns "" when absent (apex deploy). Paired with --export.
func exportBase(args []string) string {
	for i := range args {
		switch {
		case args[i] == "--export-base" && i+1 < len(args):
			return args[i+1]
		case strings.HasPrefix(args[i], "--export-base="):
			return strings.TrimPrefix(args[i], "--export-base=")
		}
	}
	return ""
}

// ── Presence demo wiring (additive) ────────────────────────────────
// siteIslands holds the host's island manager so the presence demo
// screen (screen_presence.go) can read the live roster at render time.
// Set once in setupServer.
var siteIslands *island.Manager

// setupServer wires the whole site and returns the framework.App without
// binding a port, main() calls Start, tests drive app.Router() directly so
// the site is testable end-to-end.
func setupServer() *framework.App {
	site := app.NewApp("GoFastr")

	// The site's chrome packages bring their own tokens (type-ramp
	// steps, the colophon's 64px, the doc page's 96px, the banner
	// hairline); Extend adds them to the theme.
	t := createTheme().Extend(siteheader.Tokens, sitefooter.Tokens, docpage.Tokens, appbar.Tokens)
	site.WithTheme(t)

	// CommandPalette, the global ⌘K palette. We only need the widget
	// definition; the header's own search button opens it and binds the
	// shortcut, so the returned trigger is discarded. Search runs every
	// query over the full-text index battery/sitesearch builds from the
	// rendered pages (registered below); the Commands are the
	// short list a reader sees before typing.
	_, paletteBuilder := ui.CommandPalette(ui.CommandPaletteConfig{
		Name:        "site-command-palette",
		Placeholder: "Search docs, examples, components…",
		Commands:    paletteCommands(),
		Search:      true,
		// The search page the results end on ("See all results"), and
		// the trigger's no-script destination: the same page, answering
		// through its GET form.
		SearchPage:   "/search",
		FallbackHref: "/search",
	})

	// Full-text search over every rendered page: the palette's results
	// and the /search page live, and the index files the static export
	// writes for both to search with no server.
	search := sitesearch.New(siteSearchConfig())

	docsLink := app.NewOutlet("docs-link")
	site.SetDefaultLayout(mainLayout(docsLink))
	registerHome(site, docsLink, siteheader.HomeDocs())
	registerScreens(site, search)

	// allowAIBots is the *bool passed into WithAgentReady below so the
	// robots.txt advertises explicit AI-crawler rules.
	allowAIBots := true
	// markdownNeg turns on Accept: text/markdown content negotiation (paired
	// with WithPublicLLMMD above), lights up the scanner's Markdown check.
	markdownNeg := true

	host := uihost.New(site,
		uihost.WithNotFoundScreen(&NotFoundScreen{}),
		// Per-screen markdown surface (/llm-pages.md + /<screen>/llm.md). The
		// site has no per-user data shapes to leak, so publishing it is safe.
		// Content negotiation itself is turned on by the bundle's
		// ContentNegotiation field below.
		uihost.WithPublicLLMMD(),
		uihost.WithAppIcons(fwimage.AppIcons(brand.IconPNG())),
		uihost.WithDescription("Full-stack web apps in Go for one developer working with coding agents. Write the UI and server in plain Go and ship one binary, with no separate frontend build."),
		// No site-wide og:url: one fixed URL made every shared link unfurl
		// as the home page. The host copies each page's description into
		// og:description, and the card image is the same everywhere.
		uihost.WithOpenGraph(uihost.OG{
			Title: "GoFastr",
			Image: siteOrigin + shareImagePath,
			Type:  "website",
		}),
		uihost.WithTwitterCard(uihost.TwitterCard{Card: "summary_large_image"}),
		// No global WithCanonicalURL, a fixed canonical on every page would
		// declare the homepage canonical site-wide. Pages that need one
		// implement ScreenCanonical (see /seo); the rest omit it.
		// Sitewide SEO endpoints backing the /seo demo page.
		uihost.WithSitemap(uihost.SitemapConfig{BaseURL: siteOrigin}),
		// Open to crawlers but keep internal runtime endpoints out of the index.
		uihost.WithRobots(uihost.RobotsConfig{Disallow: []string{"/__gofastr/"}}),
		// Agent-readiness bundle: /llms.txt + A2A agent card + AI-bot
		// robots rules + Link response headers on every HTML page.
		// BaseURL is intentionally omitted, resolveBaseURL reuses the
		// sitemap's canonical origin above, so one origin drives all
		// discovery URLs.
		uihost.WithAgentReady(uihost.AgentReadyConfig{
			Title:   "GoFastr",
			Summary: "Full-stack web apps in Go for one developer working with coding agents. Write the UI and server in plain Go, start small with progressive hydration and shared layouts, and ship one binary with SQLite or Postgres, auth, and MCP.",
			// Tiered docs index (llmstxt.org): every embedded framework
			// doc as a raw-markdown link, grouped by the /docs/ reading
			// intents; /llms-full.txt is the whole corpus in one file.
			Sections:           llmsSections(),
			FullText:           llmsFullText(),
			AllowAIBots:        &allowAIBots,
			ContentNegotiation: &markdownNeg,
			ContentSignals:     "ai-train=no, search=yes, ai-input=yes",
			AgentCard: &uihost.AgentCardConfig{
				Name:        "GoFastr",
				Description: "Framework docs and tools for the GoFastr docs site, served over MCP.",
				MCPEndpoint: "/mcp",
			},
		}),
		// Live-dashboard demo: ship the computed-slice reducer as an
		// external script (CSP-safe, no inline JS). Must load AFTER
		// runtime.js, which is the WithExtraScripts order. The reducer
		// mirrors dashStatusLabel in screen_livedash.go.
		uihost.WithExtraScripts("/__site/livedash-reducers.js"),
	)
	host.SetStaticFS(homeAssets)

	// ── Presence demo wiring (additive) ────────────────────────────
	// Expose the island manager to the presence screen and wire the live
	// roster push: when a topic's roster changes (join/leave), re-render the
	// AvatarGroup and push it to every session on that topic via the existing
	// island SSE lane. This reuses PushUpdate, no new transport.
	siteIslands = host.Islands
	host.Islands.SetOnPresenceChange(func(topic string) {
		rosterHTML := string(renderPresenceRoster(host.Islands.PresenceRoster(topic)))
		for _, sid := range host.Islands.PresenceSessions(topic) {
			host.Islands.PushUpdate(island.IslandUpdate{
				IslandID: "presence-roster-" + topic,
				HTML:     rosterHTML,
			}, sid)
		}
	})

	fwApp := framework.NewUIHostApp(host,
		framework.WithConfig(framework.AppConfig{Name: "site"}),
		// Expose the framework's own docs + app introspection as MCP tools
		// (the site is its own origin), and auto-mount /mcp so the agent card
		// above advertises a live endpoint. Under `gofastr dev` /
		// dev-watch the framework auto-adds the mutating control tools;
		// the deployed site never sets GOFASTR_DEV, so its public /mcp
		// stays read-only.
		framework.WithMCPIntrospection(),
		framework.WithMCPTools(mcptools.Register),
		framework.WithMCP(),
	)

	// Structured logging (battery/log). Its MCP debug tools (log_recent,
	// log_filter, …) auto-register in the dev loop only, access logs
	// carry client IPs and the deployed site's /mcp is public by design.
	fwApp.RegisterPlugin(gflog.New(gflog.Config{}))

	// The site's own readiness: the embedded docs corpus it serves (both as
	// pages and as framework_docs_* MCP tools) must load. Zero registered
	// checks would make app_readiness report ready=false ("unconfirmed"),
	// which reads as an outage to a connecting agent.
	fwApp.RegisterReadiness("docs-embed", func(ctx context.Context) error {
		topics, err := docs.List()
		if err != nil {
			return err
		}
		if len(topics) == 0 {
			return fmt.Errorf("embedded docs corpus is empty")
		}
		return nil
	})

	// Mount the palette widget AFTER the host so its routes land on the
	// same router instance.
	widget.MountBuilder(fwApp.Router(), paletteBuilder)

	if err := fwApp.Batteries.Register(search); err != nil {
		panic(err)
	}
	// The static export writes /llms.txt, /llms-full.txt and /docs/<name>.md.
	if err := fwApp.Batteries.Register(&llmsExport{handler: fwApp.Router()}); err != nil {
		panic(err)
	}
	// The link-preview card, served live and written by the static export.
	mountShareImage(fwApp)
	// The static export writes the embedded GoFastr FM MP3 tracks at /radio/*.
	if err := fwApp.Batteries.Register(siteradio.StaticExport()); err != nil {
		panic(err)
	}

	if siteOrigin == "https://gofastr.dev" && siteradio.ConfigFromEnv().BaseURL == "" {
		siteradio.MountMedia(fwApp)
	} else {
		siteradio.Mount(fwApp.Router())
	}

	// Raw markdown for every embedded doc at /docs/<name>.md, the URLs
	// /llms.txt indexes. The HTML page stays at /docs/<name>.
	registerDocMarkdownRoutes(fwApp.Router())
	registerGuideSuggestions(fwApp)
	registerGuidePalette(fwApp)
	registerGuideFilters(fwApp)
	registerGuideLightbox(fwApp)

	widget.MountBuilder(fwApp.Router(), interactive.SectionMenuDrawer(docsSectionMenuConfig()))
	widget.MountBuilder(fwApp.Router(), interactive.SectionMenuDrawer(demoSectionMenuConfig()))
	guideMountSectionMenu(fwApp.Router())
	// The tracker's phone nav drawer and its notification bell.
	tracker.MountWidgets(widgetMounter{fwApp.Router()})
	// Kiln panel approve/reject, no-op endpoints. The OptimisticAction
	// runtime needs a real 2xx response to keep the optimistic label;
	// these record nothing because the page is a demo, but the round-trip
	// is genuine (network panel will show the POST).
	//gofastr:allow(GOFASTR1902) docs-site demo endpoint, unauthenticated by design (the NOTE at the interactive endpoints), keeps no state
	fwApp.Router().Post("/__site/kiln/approve", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	//gofastr:allow(GOFASTR1902) docs-site demo endpoint, unauthenticated by design (the NOTE at the interactive endpoints), keeps no state
	fwApp.Router().Post("/__site/kiln/reject", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	// Tag demo: the dismiss button posts here and swaps in the re-rendered demo.
	//gofastr:allow(GOFASTR1902) stateless gallery dismissal returns only demo HTML and changes no user data
	fwApp.Router().Post("/components/tag", http.HandlerFunc(guideServeTagDismiss))
	// ToggleAction demo, same deal: the toggle runtime keeps the
	// committed (or reverted) state only on a real 2xx, so the demo
	// buttons round-trip through this no-op. The GET twin answers the
	// FilterChipBar's no-script dismiss links: 204 leaves the page in place.
	fwApp.Router().Get("/__site/toggle/noop", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	//gofastr:allow(GOFASTR1902) docs-site demo endpoint, unauthenticated by design (the NOTE at the interactive endpoints), keeps no state
	fwApp.Router().Post("/__site/toggle/noop", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	// Headless landing demo endpoints (screen_headless_landing.go): the
	// newsletter round trip (island JSON with the runtime, urlencoded
	// full page without it) and the cold LoadAuto fragment. Same
	// caveat as the rest of the /__site/* family: demo-only, no CSRF,
	// no rate limit, no auth, bodies capped in the handlers.
	//gofastr:allow(GOFASTR1902) docs-site demo endpoint, unauthenticated by design (the NOTE at the interactive endpoints), keeps no state
	fwApp.Router().Post("/__site/headless/subscribe", http.HandlerFunc(serveHeadlessSubscribe))
	//gofastr:allow(GOFASTR1902) docs-site demo endpoint, unauthenticated by design (the NOTE at the interactive endpoints), keeps no state
	fwApp.Router().Post("/__site/headless/settings", http.HandlerFunc(serveHeadlessSettings))
	// The dashboard's invoice table island (screen_headless_dashboard.go):
	// a GET per theme, the re-rendered table back. Theme rides the path
	// so the no-script sort hrefs stay clean.
	fwApp.Router().Get("/__site/headless/invoices/{theme}", http.HandlerFunc(serveHeadlessInvoices))
	fwApp.Router().Get("/__site/headless/late", http.HandlerFunc(serveHeadlessLate))
	// Optimistic UI demo endpoints. See framework/docs/content/optimistic-ui.md
	// and the four /components/optimistic-* demos. Each endpoint is a
	// demo-only no-op or in-memory mutation; same caveat as the rest of
	// the /__site/* family: no CSRF, no rate limit, no auth.

	// Recipe 2 (inline edit): one endpoint returns 2xx so the
	// OptimisticAction commits; the other returns 422 so it shakes and
	// reverts. Neither reads a body, the OptimisticAction runtime is
	// fire-and-forget.
	//gofastr:allow(GOFASTR1902) docs-site demo endpoint, unauthenticated by design (the NOTE at the interactive endpoints), keeps no state
	fwApp.Router().Post("/__site/optimistic/edit/ok", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	//gofastr:allow(GOFASTR1902) docs-site demo endpoint, unauthenticated by design (the NOTE at the interactive endpoints), keeps no state
	fwApp.Router().Post("/__site/optimistic/edit/fail", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "validation failed", http.StatusUnprocessableEntity)
	}))

	// Recipe 7 (slow / failure): one delays then succeeds, one fails
	// immediately. The slow endpoint exercises the pending window
	// (aria-busy + disabled) before commit; the fail endpoint exercises
	// the shake-and-revert path.
	//gofastr:allow(GOFASTR1902) docs-site demo endpoint, unauthenticated by design (the NOTE at the interactive endpoints), keeps no state
	fwApp.Router().Post("/__site/optimistic/slow", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// Long enough to show the pending window (aria-busy + disabled),
		// short enough not to be a cheap connection-amplification lever on
		// a public origin.
		time.Sleep(500 * time.Millisecond)
		w.WriteHeader(http.StatusNoContent)
	}))
	//gofastr:allow(GOFASTR1902) docs-site demo endpoint, unauthenticated by design (the NOTE at the interactive endpoints), keeps no state
	fwApp.Router().Post("/__site/optimistic/fail", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "save failed", http.StatusUnprocessableEntity)
	}))

	// Recipe 3 (create): append a row to THIS VISITOR's create list and
	// return the fresh authoritative list HTML. The runtime swaps the list
	// region's innerHTML with the response body. Per-session (demo_state.go)
	// and capped at demoMaxCreateNotes so an Add loop can't grow a bucket
	// without bound. The create list is independent of the delete list so a
	// created n4 never reaches /components/optimisticdelete (whose modals are
	// mounted only for the initial n1–n3).
	//gofastr:allow(GOFASTR1902) docs-site demo endpoint, unauthenticated by design (the NOTE at the interactive endpoints), keeps no state
	fwApp.Router().Post("/__site/optimistic/create", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sess := demoStateWrite(w, r)
		sess.mu.Lock()
		if len(sess.createNotes) < demoMaxCreateNotes {
			id := fmt.Sprintf("n%d", sess.createNext)
			sess.createNext++
			sess.createNotes = append(sess.createNotes, optimisticNote{
				ID:    id,
				Title: fmt.Sprintf("Note #%d (created %s)", sess.createNext-1, time.Now().Format("15:04:05")),
			})
		}
		body := gallery.RenderOptimisticCreateList(sess.createNotes)
		sess.mu.Unlock()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, string(body))
	}))

	// Recipe 4 (delete): remove the row whose id matches ?id= from THIS
	// VISITOR's delete list, then return the fresh authoritative list HTML.
	// The runtime swaps the list region's innerHTML with the response body.
	// A missing or unknown id leaves the list unchanged.
	//gofastr:allow(GOFASTR1902) docs-site demo endpoint, unauthenticated by design (the NOTE at the interactive endpoints), keeps no state
	fwApp.Router().Post("/__site/optimistic/delete", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, string(body))
	}))

	// Recipe 4 failure path: the demo's "Delete n1 (will fail)" trigger
	// posts here. Always 422, never mutates the store, exercised by
	// TestE2E_Optimistic_Delete_Fail_LeavesListUnchanged to pin the
	// "failed delete leaves the list/row unchanged" invariant. The
	// runtime broadcasts the auto-built error object into opt-delete-list
	// and the html-mode region ignores the non-string value (no swap).
	//gofastr:allow(GOFASTR1902) docs-site demo endpoint, unauthenticated by design (the NOTE at the interactive endpoints), keeps no state
	fwApp.Router().Post("/__site/optimistic/delete/fail", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "delete rejected (demo)", http.StatusUnprocessableEntity)
	}))

	// ConfirmAction modals for the optimistic-delete demo, one per row
	// in the current notes list, mounted once at startup. After a
	// delete the matching trigger is gone from the rendered list, so a
	// stale modal is simply unreachable; reload re-renders without it.
	for _, b := range gallery.OptimisticDeleteModals() {
		widget.MountBuilder(fwApp.Router(), b)
	}

	// Interactive demo endpoints, each returns JSON the runtime pushes
	// into a signal or triggers a widget open / SPA navigate.
	//
	// NOTE: The endpoints below are unauthenticated demo handlers for the
	// interactive examples. They have no CSRF protection, rate limiting,
	// or input sanitization. Do NOT copy these as a template for
	// production code.
	//gofastr:allow(GOFASTR1902) docs-site demo endpoint, unauthenticated by design (the NOTE at the interactive endpoints), keeps no state
	fwApp.Router().Post("/__site/interactive/counter", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sess := demoStateWrite(w, r)
		sess.mu.Lock()
		sess.counter++
		n := sess.counter
		sess.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `%d`, n)
	}))
	//gofastr:allow(GOFASTR1902) docs-site demo endpoint, unauthenticated by design (the NOTE at the interactive endpoints), keeps no state
	fwApp.Router().Post("/__site/interactive/open-drawer", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	//gofastr:allow(GOFASTR1902) docs-site demo endpoint, unauthenticated by design (the NOTE at the interactive endpoints), keeps no state
	fwApp.Router().Post("/__site/interactive/submit", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Cap the body: this handler buffers the decoded message, so an
		// uncapped POST is a memory lever on a public origin. 4 KiB is far
		// more than the demo's one short field needs.
		r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
		var body struct {
			Message string `json:"message"`
		}
		if err := handler.DecodeStrict(r.Body, &body); err != nil {
			if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
				http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, "invalid JSON body", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		msg := "✓ Received: " + body.Message
		json.NewEncoder(w).Encode(msg)
	}))
	//gofastr:allow(GOFASTR1902) docs-site demo endpoint, unauthenticated by design (the NOTE at the interactive endpoints), keeps no state
	fwApp.Router().Post("/__site/interactive/navigate", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	//gofastr:allow(GOFASTR1902) docs-site demo endpoint, unauthenticated by design (the NOTE at the interactive endpoints), keeps no state
	fwApp.Router().Post("/__site/textarea/summary", http.HandlerFunc(handleTextareaSummaryDemo))
	//gofastr:allow(GOFASTR1902) docs-site demo endpoint, unauthenticated by design (the NOTE at the interactive endpoints), keeps no state
	fwApp.Router().Post("/__site/password/check", http.HandlerFunc(handlePasswordCheckDemo))
	//gofastr:allow(GOFASTR1902) docs-site demo endpoint, unauthenticated by design (the NOTE at the interactive endpoints), keeps no state
	fwApp.Router().Post("/__site/onetimecode/verify", http.HandlerFunc(handleOneTimeCodeDemo))
	//gofastr:allow(GOFASTR1902) docs-site demo endpoint, unauthenticated by design (the NOTE at the interactive endpoints), keeps no state
	fwApp.Router().Post("/__site/numberfield/seats", http.HandlerFunc(handleNumberFieldSeatsDemo))
	//gofastr:allow(GOFASTR1902) docs-site demo endpoint, unauthenticated by design (the NOTE at the interactive endpoints), keeps no state
	fwApp.Router().Post("/__site/checkbox/terms", http.HandlerFunc(handleCheckboxTermsDemo))
	//gofastr:allow(GOFASTR1902) docs-site demo endpoint, unauthenticated by design (the NOTE at the interactive endpoints), keeps no state
	fwApp.Router().Post("/__site/switch/mfa", http.HandlerFunc(handleSwitchMFADemo))
	//gofastr:allow(GOFASTR1902) docs-site demo endpoint, unauthenticated by design (the NOTE at the interactive endpoints), keeps no state
	fwApp.Router().Post("/__site/select/region", http.HandlerFunc(handleSelectRegionDemo))
	//gofastr:allow(GOFASTR1902) docs-site demo endpoint, unauthenticated by design (the NOTE at the interactive endpoints), keeps no state
	fwApp.Router().Post("/__site/form/project", http.HandlerFunc(handleFormProjectDemo))

	// Sortable kanban demo (/components/sortablelist): a 3-column board held
	// per visitor in demoState (see demo_state.go). The move endpoint accepts
	// order/moved/container/version and renews the board's version on the
	// 204; the conflict endpoint returns fresh <li> HTML for 409
	// reconciliation with the version those rows were read at. Each visitor
	// moves their own board, no shared global to vandalize.
	//gofastr:allow(GOFASTR1902) docs-site demo endpoint, unauthenticated by design (the NOTE at the interactive endpoints), keeps no state
	fwApp.Router().Post("/__site/sortable/move", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Cap the body, a move carries a handful of short card ids; without
		// this an attacker could POST a 10 MiB order=k1,k1,k1,… and inflate
		// the persisted board. Handle the parse error rather than swallow it.
		r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
		if err := r.ParseForm(); err != nil {
			if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
				http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if r.URL.Query().Get("list") == "priorities" {
			savePriorities(w, r)
			return
		}
		container := r.FormValue("container")
		moved := r.FormValue("moved")
		orderStr := r.FormValue("order")
		version := r.FormValue("version")

		sess := demoStateWrite(w, r)
		sess.mu.Lock()
		defer sess.mu.Unlock()

		// Optimistic-concurrency check (only when version is sent).
		if version != "" {
			if version != fmt.Sprintf("v%d", sess.kanbanVer) {
				w.WriteHeader(http.StatusConflict)
				return
			}
		}

		destIdx, destCol := sess.columnByID(container)
		if destCol == nil {
			http.Error(w, "unknown container", http.StatusBadRequest)
			return
		}

		// Build a card lookup across all columns.
		cardMap := map[string]kanbanCard{}
		for _, col := range sess.kanban {
			for _, c := range col.Cards {
				cardMap[c.Key] = c
			}
		}

		// Parse the new destination order. Dedup by key so a repeated id
		// (order=k1,k1,k1,…) can't inflate the column past the real card
		// count, each known card lands at most once.
		var newCards []kanbanCard
		seen := make(map[string]bool, len(cardMap))
		for k := range strings.SplitSeq(orderStr, ",") {
			k = strings.TrimSpace(k)
			if k == "" || seen[k] {
				continue
			}
			if c, ok := cardMap[k]; ok {
				seen[k] = true
				newCards = append(newCards, c)
			}
		}

		// Cross-container: remove the moved card from its source column.
		if moved != "" {
			for i := range sess.kanban {
				if i == destIdx {
					continue
				}
				for j, c := range sess.kanban[i].Cards {
					if c.Key == moved {
						sess.kanban[i].Cards = append(
							sess.kanban[i].Cards[:j],
							sess.kanban[i].Cards[j+1:]...)
						break
					}
				}
			}
		}

		sess.kanban[destIdx].Cards = newCards
		sess.kanbanVer++
		ui.RenewSortableVersion(w, fmt.Sprintf("v%d", sess.kanbanVer))
		w.WriteHeader(http.StatusNoContent)
	}))
	fwApp.Router().Get("/__site/sortable/conflict", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		container := r.URL.Query().Get("container")
		// Read path: a 409 reconciliation GET only ever follows a move that
		// already created the session, so it reads state and never mints a
		// cookie or creates one. A cookieless edge case reconciles to the seed.
		w.Header().Set("Cache-Control", "no-store")
		sess := demoStateForRequest(r)
		sess.mu.Lock()
		defer sess.mu.Unlock()
		_, col := sess.columnByID(container)
		if col == nil {
			http.Error(w, "unknown container", http.StatusNotFound)
			return
		}
		cfg := col.SortableConfig(sess.kanbanVer)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		ui.RenewSortableVersion(w, cfg.Version)
		fmt.Fprint(w, string(ui.SortableListItems(cfg)))
	}))

	// Workspace example (/examples/workspace): GET handlers returning the
	// detail HTML fragment the pane-host's data-cui-signal (mode=html)
	// regions swap in. The runtime uses r.text() for non-JSON responses,
	// so we return trusted server-rendered HTML with a text/html type.
	// Read-only demo lookups, no CSRF needed (see the note above).
	fwApp.Router().Get("/__site/workspace/ticket", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t, ok := wsTicketByID(r.URL.Query().Get("id"))
		if !ok {
			http.Error(w, "unknown ticket", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, string(renderTicketDetail(t)))
	}))
	fwApp.Router().Get("/__site/workspace/customer", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := wsCustomers[r.URL.Query().Get("id")]
		if !ok {
			http.Error(w, "unknown customer", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, string(renderCustomerDetail(c)))
	}))
	//gofastr:allow(GOFASTR1902) docs-site demo endpoint, unauthenticated by design (the NOTE at the interactive endpoints), keeps no state
	fwApp.Router().Post("/__site/interactive/error", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, "something went wrong")
	}))
	// Modal for the "RPC → Open Widget" demo.
	// Hidden by default, only appears when data-cui-rpc-open triggers it.
	modalBody := ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyBetween, Align: ui.AlignCenter, NoWrap: true, Gap: ui.GapMD},
			html.Heading(html.HeadingConfig{Level: 3, ID: "demo-modal-heading"}, render.Text("Action confirmed")),
			ui.Button(ui.ButtonConfig{
				Label:      "Close",
				Icon:       icons.X,
				IconOnly:   true,
				Variant:    ui.ButtonGhost,
				ExtraAttrs: html.Attrs{"data-cui-action": "close"},
			}),
		),
		html.Paragraph(html.TextConfig{}, render.Text("The server accepted the request (2xx) and opened this dialog in place.")),
		ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyEnd, Gap: ui.GapSM},
			ui.Button(ui.ButtonConfig{
				Label:      "Done",
				Variant:    ui.ButtonPrimary,
				ExtraAttrs: html.Attrs{"data-cui-action": "close"},
			}),
		),
	)
	widget.MountBuilder(fwApp.Router(), preset.Modal("demo-result-modal").
		LabelledBy("demo-modal-heading").
		Slot("body", app.NewStaticComponent(modalBody)).
		Hidden())

	mountHomeDemo(fwApp.Router())
	gallery.MountDemoWidgets(fwApp.Router(), gallery.DemoWidgetPages{
		Modal:       []string{"/components/modal"},
		Drawer:      []string{"/components/drawer"},
		BottomSheet: []string{"/components/bottomsheet"},
		Popover:     []string{"/components/popover"},
		Sidebar:     []string{"/components/sidebardrawertrigger", "/headless/sidebardrawertrigger"},
	})
	ui.MountSidebar(widgetMounter{fwApp.Router()}, guideSidebarConfig(), "/components/sidebar")
	ui.MountSidebar(widgetMounter{fwApp.Router()}, guideSidebarCompactConfig(), "/components/sidebar")
	ui.MountSidebar(widgetMounter{fwApp.Router()}, guideSidebarBrandRailConfig(), "/components/sidebarbrand")
	gallery.MountDemoFormRoute(fwApp.Router(), func(slug string) string { return "/components/" + slug })

	// Toast stack anchored top-right; auto-mount so every page can fire one.
	widget.MountBuilder(fwApp.Router(), preset.ToastStack("site-toasts").Mount(widget.TopRight))
	// Server-path toast demo: any data-cui-rpc handler can attach the toast
	// header on a 2xx and the runtime fires it (no SSE, no extra request).
	//gofastr:allow(GOFASTR1902) docs-site demo endpoint, unauthenticated by design (the NOTE at the interactive endpoints), keeps no state
	fwApp.Router().Post("/__site/toast/push", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		ui.AddToastSuccess(w, "Saved", "Pushed from the server via the X-Gofastr-Toast header.", 5000)
		w.WriteHeader(http.StatusNoContent)
	}))

	// DatePicker demo (/components/datepicker): a month change GETs the
	// calendar for the month in the query, built from the same config the
	// gallery tile renders, so the page and the island agree on the days.
	// A read with no state, like the workspace lookups below.
	fwApp.Router().Get(gallery.DatePickerDemoEndpoint, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cfg := gallery.DatePickerDemoFor(r.Context(), r.URL.Query().Get("month"))
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, string(ui.DatePickerMonth(cfg)))
	}))
	fwApp.Router().Get("/__site/datepicker/single-month", http.HandlerFunc(serveGuideSingleDateMonth))

	// Multi-step wizard round-trip demo (self-contained full-page form that
	// POSTs to itself, no site chrome). GET renders step 0; POST advances.
	fwApp.Router().Get(wizardDemoPath, http.HandlerFunc(WizardDemoHandler))
	fwApp.Router().Post(wizardDemoPath, http.HandlerFunc(WizardDemoHandler))

	// battery/print demo documents under /print/*.
	registerPrintDemos(fwApp)

	// ── Live-dashboard demo wiring (additive) ───────────────────
	// /examples/live-dashboard, a queue
	// ops dashboard fed by SSE island push. The demo state lives in
	// the package-level liveDash value (screen_livedash.go); this block
	// starts the ticker that advances it, registers the four island
	// regions for reconnect/refresh, and serves the reducer JS that
	// backs the store.Computed status pill.

	// Reducer JS for dash.status (the store.Computed pill). External
	// script via WithExtraScripts, CSP-clean, loaded AFTER runtime.js
	// so window.__gofastr._reducers isn't clobbered on boot. The body
	// mirrors dashStatusLabel in screen_livedash.go, keep them in
	// sync or the SSR label flashes on hydration.
	fwApp.Router().Get("/__site/livedash-reducers.js", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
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
	}))

	// Health endpoint for the NetworkRetryBanner's Retry button. The
	// runtime probes it on click AND on a gofastr:sse-status reconnect.
	// 204 = healthy; anything else keeps the banner up.
	fwApp.Router().Get("/__site/livedash/health", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	// Rung-3 demo fragment: the polled StatCards on /examples/live-dashboard.
	// A plain GET returning server-rendered HTML, the data-cui-poll region
	// swaps it in every 5s. Stateless by construction: no stream, no fanout,
	// any replica serves it.
	fwApp.Router().Get("/__site/livedash/poll-fragment", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, string(renderDashPollCards(liveDash.snapshot())))
	}))

	// Reconnect/refresh endpoint. SSE is lossy, a dropped frame is
	// gone. This endpoint returns the CURRENT rendered island HTML so
	// an app can reconcile after the SSE stream reconnects. The runtime
	// does NOT call this automatically; the doc shows the one-line
	// listener an app adds on gofastr:sse-status.
	fwApp.Router().Get("/__site/livedash/refresh", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		islandID := r.URL.Query().Get("island")
		snap := liveDash.snapshot()
		var body string
		switch islandID {
		case "stats":
			body = string(renderDashStats(snap))
		case "feed":
			body = string(renderDashFeed(snap))
		case "jobs":
			body = string(renderDashJobs(snap))
		default:
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, body)
	}))

	// Ticker goroutine: advance the demo state and push fresh island
	// HTML to every session on liveDashTopic. The push targets are
	// presence sessions, only viewers who joined the topic receive
	// updates. To isolate tenants, push per-tenant topics with per-tenant
	// state (a fixed topic broadcasts identical HTML to all viewers; see
	// docs/live-dashboards "Tenant isolation").
	liveDashCtx, stopLiveDash := context.WithCancel(context.Background())
	go func() {
		ticker := time.NewTicker(700 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-liveDashCtx.Done():
				return
			case <-ticker.C:
				liveDash.tick()
				liveDash.pushAll(host.Islands)
			}
		}
	}()
	// Stop the ticker on shutdown so RunWithSignals / SIGTERM drains
	// cleanly, no orphaned goroutine pushing into a closed manager.
	fwApp.OnStop(func() error {
		stopLiveDash()
		return nil
	})
	// Fake first-party analytics wiring (test/demo only; inert unless
	// SITE_ANALYTICS_FAKE=1). See analytics_demo.go.
	wireFakeAnalytics(host, fwApp)

	return fwApp
}

// paletteCommands is what the ⌘K palette lists before a reader types:
// the site's entry points. Everything else is a search away.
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

// siteSearchConfig labels results by section and indexes the headless
// showcase once: its other themes render the default's text.
func siteSearchConfig() sitesearch.Config {
	// The tracker's issues are fixture data; indexed, they outrank the
	// docs for words like "auth".
	exclude := []string{"/examples/tracker"}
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

// registerScreens wires every route, the main pages plus the per-
// component showcase pages. Lives in main.go so the route catalog and
// the palette seed stay editable side by side.
func registerScreens(site *app.App, search *sitesearch.Battery) {
	group, out := docsGroup()
	group.Screen(groupScreen("/search", sitesearch.Screen(search)), nil)
	for _, hub := range hubScreens() {
		group.Screen(guideScreen(hub.Path, hub.Screen, out).Fill(out.Rail, hub.Screen.TOC()), nil)
	}
	group.Screen(guideScreen("/get-started", &GetStartedScreen{}, out).Fill(out.Rail, app.NewStaticComponent(contentsRail(gsPath))), nil)
	group.Screen(guideScreen("/philosophy", &PhilosophyScreen{}, out).Fill(out.Rail, app.NewStaticComponent(phTOC())), nil)
	for _, page := range projectPages {
		scr := newProjectDocScreen(page)
		group.Screen(guideScreen(page.Path, scr, out).Fill(out.Rail, app.NewStaticComponent(scr.TOC())), nil)
	}
	group.Screen(guideScreen("/faq", FAQScreen{}, out).Fill(out.Rail, app.NewStaticComponent(articleOutline(faqBody))), nil)
	group.Screen(groupScreen("/examples", &ExamplesScreen{}), nil)
	// Advanced, full-page interactive example: a master-detail workspace
	// on ui.PaneHost. Its /__site/workspace/* detail endpoints are mounted
	// in setupServer.
	group.Screen(groupScreen("/examples/workspace", &WorkspaceScreen{}), nil)
	// Intercepting route: the detail is a normal page registration, and
	// InterceptFrom only changes how a soft nav that STARTED on the list
	// presents it. Hard load, refresh, or an external link still render
	// the full page, the deep link stays the canonical render.
	group.Screen(groupScreen("/examples/catalog", &CatalogScreen{}), nil)
	group.Screen(groupScreen("/examples/catalog/:id", &CatalogItemScreen{},
		app.InterceptFrom("/examples/catalog", app.ScreenDrawer, "/components/drawerbar")), nil)
	// ── Presence demo ──────────────────────────────────────────────
	// /examples/presence, a live avatar roster. The screen declares its
	// topic (PresenceTopics), and handlePage signs it into the SSE <meta>
	// tag so the connection joins it.
	group.Screen(groupScreen("/examples/presence", &PresenceScreen{}), nil)
	// ── Live-dashboard demo ────────────────────────────────────────
	// /examples/live-dashboard, an ops
	// dashboard fed by SSE island push. The ticker that advances the
	// demo state is wired in setupServer; see screen_livedash.go.
	group.Screen(groupScreen("/examples/live-dashboard", &LiveDashboardScreen{}), nil)

	// Acme Tracker, the tree-layout showcase: a whole product app with its
	// own shell (app bar, sidebar, toolbar, aside), so it is a standalone
	// group like the headless showcases, outside the docs layer.
	tracker.Register(site, "/examples/tracker")

	// The headless showcases stay out of the docs layer on purpose:
	// each renders a whole themed product page (its own theme scope), so a
	// site nav column beside it would misrepresent the page it demos.
	// ── Headless landing, the theme-layer showcase (additive) ──────
	// /examples/headless/{theme}/landing: one screen parameterised by
	// the theme segment, its content scoped by the route's
	// boot-registered theme (screen_headless_landing.go). Its
	// /__site/headless/* endpoints are mounted in setupServer.
	site.Register("/examples/headless/:theme/landing", &HeadlessLandingScreen{}, nil)
	// The form family's dashboard: same parameterised shape, scoped by
	// the theme segment (screen_headless_dashboard.go).
	site.Register("/examples/headless/:theme/dashboard", &HeadlessDashboardScreen{}, nil)
	group.Screen(groupScreen("/plugins", &PluginsScreen{}), nil)
	group.Screen(groupScreen("/plugins/:name", &PluginScreen{}), nil)
	group.Screen(guideScreen("/kiln", &KilnScreen{}, out), nil)
	// /reader: a reader-ready article, the simple way. This is a normal
	// screen; app.AsArticle() on its registration is the whole reader-mode
	// switch (wraps content in <article>, emits Article JSON-LD +
	// og:type=article, derives the headline from ScreenTitle). Load it in
	// Safari or Firefox and the browser's Reader icon lights up.
	site.Register("/reader", &ArticleScreen{}, nil, app.AsArticle())
	// SEO demo pages (per-concern interfaces + the ScreenSEO bundle).
	site.Register("/seo", &SEOScreen{}, nil)
	site.Register("/seo-bundle", &SEOBundleScreen{}, nil)

	group.Screen(groupScreen("/components/", &ComponentsIndexScreen{}), nil)
	for _, entry := range componentCatalog {
		showcase := &ComponentShowcaseScreen{Entry: entry}
		detail := groupScreen("/components/"+entry.Slug, showcase).
			Fill(out.Crumbs, app.NewContextComponent(showcase.crumbs))
		if guide := componentGuides[entry.Slug]; guide.published() && !guide.Wide {
			detail.Fill(out.Rail, app.NewStaticComponent(guide.outline(entry.Slug, entry.Name)))
		}
		group.Screen(detail, nil)
	}
	site.Router.ScreenGroup(group)

	hFrame, hOut := headlessLayout()
	hGroup := app.NewScreenGroup("/headless", hFrame)
	hGroup.Screen(groupScreen("/headless/", &HeadlessIndexScreen{}), nil)
	for _, spec := range headless.Specs() {
		prim := &HeadlessPrimitiveScreen{Spec: spec}
		detail := groupScreen(headlessPath(spec.Name), prim).
			Fill(hOut.Crumbs, app.NewContextComponent(prim.crumbs)).
			Fill(hOut.Rail, app.NewStaticComponent(prim.outline()))
		hGroup.Screen(detail, nil)
	}
	site.Router.ScreenGroup(hGroup)
}

// widgetMounter adapts the router to ui.WidgetMounter for packages that
// mount their own widgets (the tracker).
type widgetMounter struct{ r *router.Router }

func (m widgetMounter) MountWidget(def *widget.Definition) { widget.Mount(m.r, def) }

func handleTextareaSummaryDemo(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	var body struct {
		Summary string `json:"incident_summary"`
	}
	if err := handler.DecodeStrict(r.Body, &body); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	if utf8.RuneCountInString(strings.TrimSpace(body.Summary)) < 20 {
		handler.WriteError(w, r, handler.ValidationError(map[string][]schema.Violation{
			"incident_summary": {{Reason: schema.ReasonMinLength, Params: map[string]any{"min": 20}}},
		}))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func handlePasswordCheckDemo(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	var body struct {
		Passphrase string `json:"passphrase"`
	}
	if err := handler.DecodeStrict(r.Body, &body); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	if utf8.RuneCountInString(body.Passphrase) < 12 {
		handler.WriteError(w, r, handler.ValidationError(map[string][]schema.Violation{
			"passphrase": {{Reason: schema.ReasonMinLength, Params: map[string]any{"min": 12}}},
		}))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func handleOneTimeCodeDemo(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	var body struct {
		Code string `json:"code"`
	}
	if err := handler.DecodeStrict(r.Body, &body); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	if !isDigits(body.Code, 6) {
		handler.WriteError(w, r, handler.ValidationError(map[string][]schema.Violation{
			"code": {{Reason: schema.ReasonPattern, Params: map[string]any{"pattern": "6 digits"}}},
		}))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode("✓ Received verbatim: " + body.Code)
}

func isDigits(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func handleNumberFieldSeatsDemo(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	var body struct {
		Seats string `json:"max_seats"`
	}
	if err := handler.DecodeStrict(r.Body, &body); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	n, err := strconv.Atoi(strings.TrimSpace(body.Seats))
	if err != nil {
		handler.WriteError(w, r, handler.ValidationError(map[string][]schema.Violation{
			"max_seats": {{Reason: schema.ReasonNotInteger}},
		}))
		return
	}
	if n < 1 {
		handler.WriteError(w, r, handler.ValidationError(map[string][]schema.Violation{
			"max_seats": {{Reason: schema.ReasonMin, Params: map[string]any{"min": 1}}},
		}))
		return
	}
	if n > 50 {
		handler.WriteError(w, r, handler.ValidationError(map[string][]schema.Violation{
			"max_seats": {{Reason: schema.ReasonMax, Params: map[string]any{"max": 50}}},
		}))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func handleCheckboxTermsDemo(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	var body struct {
		Terms string `json:"terms"`
	}
	if err := handler.DecodeStrict(r.Body, &body); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	if body.Terms != "accepted" {
		handler.WriteError(w, r, handler.ValidationError(map[string][]schema.Violation{
			"terms": {{Reason: schema.ReasonRequired}},
		}))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func handleSwitchMFADemo(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	var body struct {
		EnforceMFA string `json:"enforce_mfa"`
	}
	if err := handler.DecodeStrict(r.Body, &body); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	if body.EnforceMFA != "true" {
		handler.WriteError(w, r, handler.ValidationError(map[string][]schema.Violation{
			"enforce_mfa": {{Reason: schema.ReasonRequired}},
		}))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func handleSelectRegionDemo(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	var body struct {
		Timezone string `json:"guide-tz"`
		Region   string `json:"region"`
	}
	if err := handler.DecodeStrict(r.Body, &body); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	if body.Region != "us" && body.Region != "eu" {
		handler.WriteError(w, r, handler.ValidationError(map[string][]schema.Violation{
			"region": {{Reason: schema.ReasonRequired}},
		}))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func handleFormProjectDemo(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	var body struct {
		Slug  string `json:"project_slug"`
		Seats string `json:"seat_limit"`
	}
	if err := handler.DecodeStrict(r.Body, &body); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	violations := map[string][]schema.Violation{}
	if !isSlugToken(body.Slug) {
		violations["project_slug"] = []schema.Violation{{Reason: schema.ReasonPattern, Params: map[string]any{"pattern": "^[a-z0-9-]{3,}$"}}}
	}
	seats, err := strconv.Atoi(strings.TrimSpace(body.Seats))
	if err != nil || seats < 1 {
		violations["seat_limit"] = []schema.Violation{{Reason: schema.ReasonMin, Params: map[string]any{"min": 1}}}
	}
	if len(violations) > 0 {
		handler.WriteError(w, r, handler.ValidationError(violations))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func isSlugToken(s string) bool {
	if len(s) < 3 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	return true
}
