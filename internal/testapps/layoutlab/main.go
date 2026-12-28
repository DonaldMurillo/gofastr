// Package main is layoutlab, the tree-layout runtime's fixture app: one
// shell layout with toolbar, aside and rail outlets and a crumbs route
// area, filled by screens and groups that each render a distinct marker
// for the browser tests to read.
//
//	go run ./internal/testapps/layoutlab        # :8095, or $PORT
package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	uiapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/store"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/isolation"
	"github.com/DonaldMurillo/gofastr/framework/static"
	ui "github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

const defaultAddr = ":8095"

var labStats struct {
	navigations atomic.Int64
}

func main() {
	fwApp := buildApp()
	if dir := exportDir(os.Args[1:]); dir != "" {
		var host *uihost.UIHost
		for _, m := range fwApp.Mountables() {
			if h, ok := m.(*uihost.UIHost); ok {
				host = h
				break
			}
		}
		if host == nil {
			log.Fatal("export: no uihost.UIHost mounted")
		}
		if _, err := (&static.Builder{
			Host:          host,
			OutDir:        dir,
			ExcludeRoutes: labExportExcludes,
		}).Build(context.Background()); err != nil {
			log.Fatalf("export: %v", err)
		}
		if err := writeLabScripts(dir); err != nil {
			log.Fatalf("export: %v", err)
		}
		log.Printf("layoutlab exported to %s", dir)
		return
	}
	listenAddr, err := isolation.ListenAddr(".", defaultAddr)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("layoutlab listening on http://localhost%s", listenAddr)
	if err := fwApp.Start(listenAddr); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}

func writeLabScripts(dir string) error {
	// gofastr:allow(worldreadable) public static-export asset dir, served by whatever host serves the export
	if err := os.MkdirAll(filepath.Join(dir, "__lab"), 0o755); err != nil {
		return err
	}
	for name, body := range map[string]string{
		"route-reducers.js": labReducersJS,
		"timeline.js":       labTimelineJS,
	} {
		// gofastr:allow(worldreadable) public static-export asset, served by whatever host serves the export
		if err := os.WriteFile(filepath.Join(dir, "__lab", name), []byte(body), 0o644); err != nil {
			return err
		}
	}
	return nil
}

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

var labExportExcludes = []string{"/broken", "/mixfail", "/slowfail", "/partsfail"}

func buildApp() *framework.App {
	site := buildSite()
	hostOpts := []uihost.Option{
		uihost.WithExtraScripts("/__lab/route-reducers.js", "/__lab/timeline.js"),
		uihost.WithCustomCSS(labDemoCSS),
	}
	if os.Getenv("LAYOUTLAB_PAGE_LOADING") == "1" {
		hostOpts = append(hostOpts, uihost.WithPageLoading(uiapp.LoadingComponent(pageBar())))
	}
	host := uihost.New(site, hostOpts...)
	fwApp := framework.NewApp(
		framework.WithConfig(framework.AppConfig{Name: "layoutlab"}),
	)
	fwApp.Use(host.RouteMatchMiddleware())
	fwApp.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Gofastr-Navigate") == "1" {
				labStats.navigations.Add(1)
			}
			next.ServeHTTP(w, r)
		})
	})
	fwApp.Mount(host)
	fwApp.Router().Get("/__lab/stats", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]int64{"navigations": labStats.navigations.Load()})
	}))
	//gofastr:allow(GOFASTR1003) TestTreeLayoutFillsE2E exercises the route-bound crumb reducer through the loaded script.
	fwApp.Router().Get("/__lab/route-reducers.js", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		_, _ = w.Write([]byte(labReducersJS))
	}))
	//gofastr:allow(GOFASTR1003) TestTreeLayoutFillsE2E checks the loaded timeline reports the changed message region.
	fwApp.Router().Get("/__lab/timeline.js", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		_, _ = w.Write([]byte(labTimelineJS))
	}))
	//gofastr:allow(GOFASTR1003) TestP14NonHTML404ToastsStatus navigates here through a JavaScript expression.
	fwApp.Router().Get("/nope-plain", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "no such page", http.StatusNotFound)
	}))

	return fwApp
}

var labItemsLayout *uiapp.Layout

var labPartsLayout *uiapp.Layout

func pageBar() render.HTML {
	return html.Div(html.DivConfig{
		ID:         "lab-page-bar",
		ExtraAttrs: html.Attrs{"role": "status"},
	}, render.Text("PAGE-BAR"))
}

const labReducersJS = `(function () {
	var G = window.__gofastr = window.__gofastr || {};
	G._reducers = G._reducers || {};
	G._reducers['lab.crumbs'] = function (deps) {
		var p = (deps['route.path'] || '/').split('?')[0];
		var parts = ['Home'];
		p.split('/').forEach(function (s) {
			if (!s) return;
			parts.push(s.charAt(0).toUpperCase() + s.slice(1));
		});
		return parts.join(' / ');
	};
	G._reducers['lab.mix'] = function (deps) {
		return (deps['route.path'] || '') + '|' + (deps['route.params.id'] || '');
	};
})();`

const labTimelineJS = `(function () {
	'use strict';
	if (window.__labTimeline) return;
	var api = window.__labTimeline = {};

	// Region addresses -> short names (mirrors the CSS tags).
	var NAMES = {
		'l:shell#toolbar': 'toolbar outlet',
		'l:shell#aside': 'aside outlet',
		'l:shell#rail': 'rail outlet',
		'l:shell~crumbs': 'crumbs area',
		'l:shell': 'main slot',
		'l:bare': 'main slot (bare page)',
		'g:/items/:items': 'item detail slot',
	};
	function regionName(el) {
		var a = el.getAttribute('data-cui-outlet') || el.getAttribute('data-cui-area') ||
			el.getAttribute('data-cui-layout-slot') || '';
		if (a) return NAMES[a] || a;
		var k = el.getAttribute('data-cui-layout-key') || '';
		if (k === 'g:/items/:items') return 'kept layer (items list)';
		return k ? 'layer ' + k : 'region';
	}

	// --- panel -----------------------------------------------------------
	var panel = document.createElement('div');
	panel.id = 'lab-timeline';
	var bar = document.createElement('div');
	bar.className = 'lab-tl-bar';
	var title = document.createElement('strong');
	title.textContent = 'Timeline';
	var toggle = document.createElement('button');
	toggle.type = 'button';
	toggle.textContent = 'collapse';
	toggle.setAttribute('aria-expanded', 'true');
	var clear = document.createElement('button');
	clear.type = 'button';
	clear.textContent = 'clear';
	bar.appendChild(title);
	bar.appendChild(toggle);
	bar.appendChild(clear);
	var logBox = document.createElement('div');
	logBox.className = 'lab-tl-log';
	var hint = document.createElement('div');
	hint.className = 'lab-tl-hint';
	hint.textContent = 'Click any link: each navigation lists what happened, per region, with ms offsets. Changed boxes flash and carry +ms.';
	logBox.appendChild(hint);
	panel.appendChild(bar);
	panel.appendChild(logBox);
	document.body.appendChild(panel);

	toggle.addEventListener('click', function () {
	var min = panel.classList.toggle('lab-tl-min');
		toggle.textContent = min ? 'expand' : 'collapse';
		toggle.setAttribute('aria-expanded', min ? 'false' : 'true');
	});
	clear.addEventListener('click', function () {
		logBox.textContent = '';
		session = null;
	});

	// --- one block per navigation -----------------------------------------
	var session = null;
	var lastTypes = [];
	var sawPop = false;

	function startSession(t0, label, target) {
		if (session) session = null;
		while (logBox.children.length > 10) logBox.removeChild(logBox.firstChild);
		var block = document.createElement('div');
		block.className = 'lab-tl-nav';
		var path = document.createElement('div');
		path.className = 'lab-tl-path';
		path.textContent = label;
		block.appendChild(path);
		logBox.appendChild(block);
		session = { t0: t0, target: target || '', seen: {}, lines: 0, block: block };
	}
	function line(kind, text) {
		if (!session) return;
		if (session.lines++ > 60) return;
		var row = document.createElement('div');
		row.className = 'lab-tl-line';
		var t = document.createElement('span');
		t.className = 'lab-tl-ms';
		t.textContent = '+' + Math.round(performance.now() - session.t0) + ' ms';
		var body = document.createElement('span');
		body.className = 'lab-tl-kind-' + kind;
		body.textContent = text;
		row.appendChild(t);
		row.appendChild(body);
		session.block.appendChild(row);
		logBox.scrollTop = logBox.scrollHeight;
	}

	// 600 ms flash on the region itself; the tag is CSS (attr()).
	function flash(el, offsetMs) {
		el.removeAttribute('data-lab-flash');
		void el.offsetWidth; /* restart the animation */
		el.setAttribute('data-lab-flash', '+' + offsetMs + ' ms');
		clearTimeout(el.__labFlashT);
		el.__labFlashT = setTimeout(function () {
			el.removeAttribute('data-lab-flash');
		}, 600);
	}

	function regionChanged(el) {
		if (!session) return;
		var name = regionName(el);
		var text = (el.textContent || '').replace(/\s+/g, ' ').trim().slice(0, 48);
		if (!session.seen[name]) {
			session.seen[name] = true;
			line('change', name + ' changed \u2192 "' + text + '"');
		}
		flash(el, Math.round(performance.now() - session.t0));
		// Contained error: the failing aside fill leaves the outlet on a
		// fallback marker instead of failing the page.
		if (el.getAttribute('data-cui-outlet') === 'l:shell#aside' &&
			/^(\/broken\/|\/mixfail|\/slowfail)/.test(session.target) &&
			/ASIDE-(HELP|BOUNDARY-ERROR)/.test(text)) {
			line('error', 'contained error \u2014 the failing aside fill fell back (' + text.slice(0, 24) + ')');
		}
	}

	// --- observers ---------------------------------------------------------
	var mo = new MutationObserver(function (recs) {
		for (var i = 0; i < recs.length; i++) {
			var r = recs[i];
			if (r.type === 'childList') {
				if (r.addedNodes.length || r.removedNodes.length) regionChanged(r.target);
			} else if (r.type === 'attributes') {
				var v = r.target.getAttribute(r.attributeName);
				line('state', regionName(r.target) + ' \u00b7 ' +
					(v === null ? r.attributeName + ' cleared' : r.attributeName + '="' + v + '"'));
			}
		}
	});
	function watchAll() {
		var els = document.querySelectorAll(
			'[data-cui-outlet],[data-cui-area],[data-cui-layout-slot],[data-cui-layout-key]:not([data-cui-lang])');
		for (var i = 0; i < els.length; i++) {
			if (els[i].__labWatched) continue;
			els[i].__labWatched = true;
			mo.observe(els[i], {
				childList: true,
				attributes: true,
				attributeFilter: ['aria-busy', 'data-cui-loadstate'],
			});
		}
	}

	// --- the runtime's own events -------------------------------------------
	document.addEventListener('gofastr:beforenavigate', function (e) {
		var d = e.detail || {};
		startSession(performance.now(), 'click \u2192 ' + (d.path || ''), d.path || '');
		line('nav', 'navigation starts');
	});
	window.addEventListener('popstate', function () {
		sawPop = true;
		if (session) return;
		var p = location.pathname + location.search;
		startSession(performance.now(), 'history \u2192 ' + p, p);
		line('nav', 'history move (Back or Forward)');
	});
	document.addEventListener('gofastr:transition', function (e) {
		var d = e.detail || {};
		lastTypes = d.types || [];
		if (!session) startSession(performance.now(), 'navigate \u2192 ' + (d.to || ''), d.to || '');
		line('motion', 'view transition [' + lastTypes.join(', ') + '] ' +
			(d.from || '?') + ' \u2192 ' + (d.to || '?'));
	});
	window.addEventListener('gofastr:navigate', function (e) {
		var d = e.detail || {};
		if (!session) startSession(performance.now(), 'navigate \u2192 ' + (d.path || ''), d.path || '');
		line('nav', 'navigated ' + (d.cached ? '(cache replay) ' : '') +
			(d.prevPath || '?') + ' \u2192 ' + (d.path || '?'));
		watchAll(); /* new layers bring new regions to observe */
		var isBack = lastTypes.indexOf('back') >= 0 || (sawPop && !lastTypes.length);
		if (isBack) {
			setTimeout(function () {
				line('scroll', 'after Back \u00b7 window scrollY = ' + Math.round(window.scrollY) + ' px');
			}, 350);
		}
		lastTypes = [];
		sawPop = false;
	});

	watchAll();
	api.watchAll = watchAll;
})();`

var (
	labStore  = store.New("lab")
	labCrumbs = store.Computed[string](labStore, "crumbs", "lab.crumbs", "route.path")
	labMix    = store.Computed[string](labStore, "mix", "lab.mix", "route.path", "route.params.id")
)

func crumbsFor(path string) string {
	parts := []string{"Home"}
	segs := strings.Split(strings.Split(path, "?")[0], "/")
	for _, s := range segs {
		if s == "" {
			continue
		}
		if s[0] >= 'a' && s[0] <= 'z' {
			s = string(s[0]-'a'+'A') + s[1:]
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, " / ")
}

func mixFor(path, id string) string { return path + "|" + id }

func buildSite() *uiapp.App {
	site := uiapp.NewApp("Layout Lab")
	site.WithTheme(theme.Default())

	shellToolbar := uiapp.NewOutlet("toolbar", uiapp.OutletOptions{
		Loading: &uiapp.Loading{
			Show:  uiapp.LoadingComponent(ui.Spinner(ui.SpinnerConfig{Label: "Loading"})),
			After: 150 * time.Millisecond,
			Min:   300 * time.Millisecond,
		},
		Transition: uiapp.Crossfade(150 * time.Millisecond),
	})
	shellAside := uiapp.NewOutlet("aside", uiapp.OutletOptions{Default: &HelpPanel{}}) // Default when unfilled
	shellRail := uiapp.NewOutlet("rail")                                               // FallbackNothing (slow3's group fill)
	shell := uiapp.NewLayout("shell", uiapp.LayoutSpec{
		Primary: uiapp.PrimaryConfig{Transition: uiapp.Transition{Name: "shell"}},
		Outlets: []*uiapp.Outlet{shellToolbar, shellAside, shellRail},
		Areas: []uiapp.AreaSpec{{Name: "crumbs", Loading: &uiapp.Loading{
			Show:  uiapp.LoadingComponent(marker("CRUMBS-LOADING")),
			After: 150 * time.Millisecond,
		}}},
	}, func(ctx context.Context, l *uiapp.LayoutTree) render.HTML {
		header := ui.Box(ui.BoxConfig{Pad: ui.BoxPadSM}, ui.Stack(ui.StackConfig{ID: "shell-header"},
			html.Nav(html.NavConfig{Label: "Main"}, ui.Cluster(ui.ClusterConfig{},
				navGroup("Basics",
					navLink("/", "Home"),
					navLink("/inbox", "Inbox"),
					navLink("/inbox/1", "Message 1"),
					navLink("/settings", "Settings"),
					navLink("/bare", "Bare"),
				),
				navGroup("Errors",
					navLink("/broken/load", "Broken load"),
					navLink("/broken/panic", "Broken panic"),
					navLink("/broken/boundary", "Broken boundary"),
					navLink("/nope", "Missing page"),
				),
				navGroup("Loading",
					navLink("/slow/300", "Slow"),
					navLink("/slow3/200", "Slow3"),
				),
				navGroup("Items",
					navLink("/items", "Items"),
					navLink("/items/1", "Item 1"),
					navLink("/items/2", "Item 2"),
					navLink("/items/3", "Item 3"),
					navLink("/items/30#lab-detail-p2", "Item 30 §2"),
				),
				navGroup("Motion",
					navLink("/wobble", "Wobble"),
				),
			)),
			l.RouteArea("crumbs", func(ctx context.Context, m uiapp.Match) render.HTML {
				labCrumbs.Seed(ctx, crumbsFor(m.Path()))
				labMix.Seed(ctx, mixFor(m.Path(), m.Param("id")))
				return html.Div(html.DivConfig{ExtraAttrs: html.Attrs{"id": "lab-crumbs"}},
					render.Text("crumbs:"+m.Path()))
			}),
			func() render.HTML {
				return ui.Cluster(ui.ClusterConfig{Gap: ui.GapXS},
					uiapp.Route.Title.Bind(ctx, "span", map[string]string{"id": "lab-route-title", "class": "lab-route"}),
					uiapp.Route.Param("id").Bind(ctx, "span", map[string]string{"id": "lab-route-param", "class": "lab-route"}),
					labCrumbs.Bind(ctx, "span", map[string]string{"id": "lab-crumbs-bind"}),
					labMix.Bind(ctx, "span", map[string]string{"id": "lab-mix-bind"}),
				)
			}(),
		))
		return ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD}, ui.Stack(ui.StackConfig{Class: "shell", Screen: true, Gap: ui.GapNone},
			html.Header(html.HeaderConfig{Banner: true}, header),
			ui.ContentRow(ui.ContentRowConfig{
				Toolbar: ui.Box(ui.BoxConfig{Pad: ui.BoxPadSM}, l.Place(shellToolbar)),
				Aside:   l.Place(shellAside),
			}, ui.Box(ui.BoxConfig{Pad: ui.BoxPadSM}, l.Primary())),
			html.Footer(html.FooterConfig{ContentInfo: true}, ui.Box(ui.BoxConfig{Pad: ui.BoxPadSM}, l.Place(shellRail))),
		))
	})
	site.SetDefaultLayout(shell)

	inbox := uiapp.NewScreenGroup("/inbox", nil)
	inbox.Fill(shellToolbar, &GroupToolbar{})
	inbox.Screen(uiapp.NewScreen("/inbox", &InboxScreen{}).
		WithTitle("Inbox").
		Fill(shellToolbar, &InboxToolbar{}), nil)
	inbox.Screen(uiapp.NewScreen("{id}", &MessageScreen{}).
		WithTitle("Message").
		Fill(shellToolbar, &MessageToolbar{}).
		Fill(shellAside, &SenderCard{}), nil)
	site.Router.ScreenGroup(inbox)

	site.RegisterScreen(uiapp.NewScreen("/slow/{ms}", &SlowScreen{}).
		WithTitle("Slow").
		WithLoading(&uiapp.Loading{
			Show:  uiapp.LoadingComponent(ui.SkeletonCard(ui.SkeletonCardConfig{Label: "Loading page"})),
			After: 150 * time.Millisecond,
			Min:   250 * time.Millisecond,
		}).
		Fill(shellAside, &SlowPanel{}), nil)

	site.RegisterScreen(uiapp.NewScreen("/mix", &MixScreen{}).
		WithTitle("Mix").
		Fill(shellToolbar, &SleepFill{label: "TOOLBAR-MIX", ms: 50}).
		Fill(shellAside, &SleepFill{label: "ASIDE-MIX", ms: 800}), nil)
	site.RegisterScreen(uiapp.NewScreen("/mixfail", &BrokenScreen{marker: "SCREEN-MIXFAIL"}).
		WithTitle("Mixfail").
		Fill(shellToolbar, &SleepFill{label: "TOOLBAR-MIXFAIL", ms: 50}).
		Fill(shellAside, &BrokenLoad{}), nil)

	site.RegisterScreen(uiapp.NewScreen("/slowfail", &BrokenScreen{marker: "SCREEN-SLOWFAIL"}).
		WithTitle("Slowfail").
		Fill(shellToolbar, &SleepFill{label: "TOOLBAR-SLOWFAIL", ms: 500}).
		Fill(shellAside, &BrokenLoad{}), nil)

	labItemsLayout = uiapp.NewLayout("items", uiapp.LayoutSpec{
		Primary: uiapp.PrimaryConfig{
			Loading: &uiapp.Loading{
				Show:  uiapp.LoadingComponent(ui.SkeletonRow(ui.SkeletonRowConfig{Label: "Loading item"})),
				After: 150 * time.Millisecond,
				Min:   250 * time.Millisecond,
			},
			Transition: uiapp.Slide(uiapp.Right, 220*time.Millisecond),
		},
	}, func(ctx context.Context, l *uiapp.LayoutTree) render.HTML {
		return ui.ListDetail(ui.ListDetailConfig{
			List: listMarkup(), ListLabel: "Items", Detail: l.Primary(),
		})
	})
	items := uiapp.NewScreenGroup("/items", labItemsLayout)
	items.Fill(shellToolbar, &ItemsToolbar{})
	items.Screen(uiapp.NewScreen("/items", &ItemsIndexScreen{}).WithTitle("Items"), nil)
	items.Screen(uiapp.NewScreen("{id}", &ItemDetailScreen{}).WithTitle("Item").
		Fill(shellAside, &ItemAside{}), nil)
	site.Router.ScreenGroup(items)

	site.RegisterScreen(uiapp.NewScreen("/first/{tag}", &FirstScreen{}).WithTitle("First"), nil)

	bareLayout := uiapp.NewLayout("bare", uiapp.LayoutSpec{}, func(ctx context.Context, l *uiapp.LayoutTree) render.HTML {
		return html.Div(html.DivConfig{Class: "bare"},
			html.Header(html.HeaderConfig{Banner: true, ExtraAttrs: html.Attrs{"id": "bare-header"}},
				uiapp.Route.Title.Bind(ctx, "span", map[string]string{"id": "lab-route-title", "class": "lab-route"}),
				uiapp.Route.Param("id").Bind(ctx, "span", map[string]string{"id": "lab-route-param", "class": "lab-route"}),
				labCrumbs.Bind(ctx, "span", map[string]string{"id": "lab-crumbs-bind"}),
				labMix.Bind(ctx, "span", map[string]string{"id": "lab-mix-bind"}),
			),
			l.Primary(),
		)
	})
	bareScreen := uiapp.NewScreen("/bare", &BareScreen{})
	bareScreen.Layout = bareLayout
	site.RegisterScreen(bareScreen.WithTitle("Bare"), nil)

	site.RegisterScreen(uiapp.NewScreen("/", &HomeScreen{}).WithTitle("Home"), nil)
	site.RegisterScreen(uiapp.NewScreen("/settings", &SettingsScreen{}).WithTitle("Settings"), nil)

	site.RegisterScreen(uiapp.NewScreen("/broken/load", &BrokenScreen{marker: "SCREEN-BROKEN-LOAD"}).
		WithTitle("Broken load").
		Fill(shellAside, &BrokenLoad{}), nil)
	site.RegisterScreen(uiapp.NewScreen("/broken/panic", &BrokenScreen{marker: "SCREEN-BROKEN-PANIC"}).
		WithTitle("Broken panic").
		Fill(shellAside, &BrokenPanic{}), nil)
	site.RegisterScreen(uiapp.NewScreen("/broken/boundary", &BrokenScreen{marker: "SCREEN-BROKEN-BOUNDARY"}).
		WithTitle("Broken boundary").
		Fill(shellAside, &BrokenBoundary{}), nil)

	slow3 := uiapp.NewScreenGroup("/slow3", nil)
	slow3.Fill(shellRail, &SlowRail{})
	slow3.Screen(uiapp.NewScreen("{ms}", &Slow3Screen{}).
		WithTitle("Slow3").
		Fill(shellToolbar, &SlowToolbar{}).
		Fill(shellAside, &SlowPanel{}), nil)
	site.Router.ScreenGroup(slow3)

	partsToolbar := uiapp.NewOutlet("toolbar")
	partsAside := uiapp.NewOutlet("aside", uiapp.OutletOptions{
		Default:  &HelpPanel{},
		Deferred: true,
		Loading: &uiapp.Loading{
			Show:  uiapp.LoadingComponent(marker("ASIDE-LOADING")),
			After: 150 * time.Millisecond,
			Min:   250 * time.Millisecond,
		},
	})
	partsRail := uiapp.NewOutlet("rail", uiapp.OutletOptions{
		Deferred: true,
		Loading: &uiapp.Loading{
			Show:  uiapp.LoadingComponent(marker("RAIL-LOADING")),
			After: 150 * time.Millisecond,
			Min:   250 * time.Millisecond,
		},
	})
	labPartsLayout = uiapp.NewLayout("pshell", uiapp.LayoutSpec{
		Primary: uiapp.PrimaryConfig{Transition: uiapp.Transition{Name: "pshell"}},
		Outlets: []*uiapp.Outlet{partsToolbar, partsAside, partsRail},
		Areas:   []uiapp.AreaSpec{{Name: "crumbs"}},
	}, func(ctx context.Context, l *uiapp.LayoutTree) render.HTML {
		return html.Div(html.DivConfig{Class: "shell"},
			html.Header(html.HeaderConfig{Banner: true, ExtraAttrs: html.Attrs{"id": "pshell-header"}},
				html.Nav(html.NavConfig{Label: "Parts"},
					navLink("/parts", "Parts"),
					navLink("/parts2", "Parts 2"),
					navLink("/partsfail", "Parts fail"),
				),
				l.RouteArea("crumbs", func(ctx context.Context, m uiapp.Match) render.HTML {
					return html.Div(html.DivConfig{ExtraAttrs: html.Attrs{"id": "lab-crumbs"}},
						render.Text("crumbs:"+m.Path()))
				}),
			),
			l.Place(partsToolbar),
			l.Primary(),
			l.Place(partsAside),
			l.Place(partsRail),
		)
	})
	partsScreen := uiapp.NewScreen("/parts", &PartsScreen{}).
		WithTitle("Parts").
		Fill(partsToolbar, &SleepFill{label: "TOOLBAR-PARTS", ms: 50}).
		Fill(partsAside, &SleepFill{label: "ASIDE-PARTS-SLOW", ms: 800}).
		Fill(partsRail, &SleepFill{label: "RAIL-PARTS", ms: 100})
	partsScreen.Layout = labPartsLayout
	site.RegisterScreen(partsScreen, nil)
	//gofastr:allow(GOFASTR1003) TestP10PartsE2E and TestP10PartsSupersededE2E navigate here through JavaScript expressions.
	parts2Screen := uiapp.NewScreen("/parts2", &PartsTwoScreen{}).
		WithTitle("Parts two").
		Fill(partsToolbar, &SleepFill{label: "TOOLBAR-PARTS2", ms: 50}).
		Fill(partsAside, &SleepFill{label: "ASIDE-PARTS2-SLOW", ms: 700}).
		Fill(partsRail, &SleepFill{label: "RAIL-PARTS2", ms: 100})
	parts2Screen.Layout = labPartsLayout
	site.RegisterScreen(parts2Screen, nil)
	partsFailScreen := uiapp.NewScreen("/partsfail", &BrokenScreen{marker: "SCREEN-PARTSFAIL"}).
		WithTitle("Parts fail").
		Fill(partsToolbar, &SleepFill{label: "TOOLBAR-PARTSFAIL", ms: 50}).
		Fill(partsAside, &BrokenLoad{}).
		Fill(partsRail, &SleepFill{label: "RAIL-PARTSFAIL", ms: 100})
	partsFailScreen.Layout = labPartsLayout
	site.RegisterScreen(partsFailScreen, nil)

	site.RegisterScreen(uiapp.NewScreen("/wobble", &WobbleScreen{}).
		WithTitle("Wobble").
		Fill(shellToolbar, &WobbleToolbar{}), nil)

	return site
}

func navLink(href, text string) render.HTML {
	return html.Link(html.LinkConfig{
		Href:       href,
		Text:       text,
		ExtraAttrs: html.Attrs{"data-nav": href},
	})
}

func navGroup(name string, links ...render.HTML) render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapXS},
		html.Strong(html.TextConfig{}, render.Text(name)),
		ui.Cluster(ui.ClusterConfig{Gap: ui.GapLG}, links...),
	)
}

type HomeScreen struct{}

func (s *HomeScreen) Render() render.HTML {
	return ui.Stack(ui.StackConfig{ID: "lab-home"},
		ui.Cluster(ui.ClusterConfig{}, marker("SCREEN-HOME")),
		html.Heading(html.HeadingConfig{Level: 2}, render.Text("Scenarios")),
		html.Paragraph(html.TextConfig{}, render.Text(
			"Each card names one behaviour of the layout runtime. Open the Timeline panel (bottom right) and click a card's link; the panel lists what happened, when, and which region changed.")),
		ui.Grid(ui.GridConfig{}, scenarioCards()...),
	)
}

func scenarioLink(href, text string) render.HTML {
	return html.Link(html.LinkConfig{Href: href, Text: text})
}

func scenarioCards() []render.HTML {
	cards := []struct {
		id, title, what string
		links           []render.HTML
		watch           string
	}{
		{
			id: "P1", title: "One URL, many regions",
			what:  "A route fills the toolbar and the aside beside the main slot, in one response.",
			links: []render.HTML{scenarioLink("/inbox", "Inbox"), scenarioLink("/inbox/1", "Message 1")},
			watch: "The toolbar and aside swap their content; the header never re-renders (type in nothing, watch the boxes' tags) and the page does not reload.",
		},
		{
			id: "P2", title: "A failing fill stays in its outlet",
			what:  "The aside fill fails (error, panic, panic-with-fallback) and only the aside degrades.",
			links: []render.HTML{scenarioLink("/broken/load", "Broken load"), scenarioLink("/broken/panic", "Broken panic"), scenarioLink("/broken/boundary", "Broken boundary")},
			watch: "The aside falls back (help panel or the fill's own error card) and says which fallback it shows; the main slot keeps the screen's marker and the status stays 200. The static copy leaves these routes out — the export refuses a page whose fill failed — so their links land on the exported 404 page instead.",
		},
		{
			id: "P3", title: "Fills load concurrently",
			what:  "Three fills that each sleep 200 ms resolve in parallel, not in sequence.",
			links: []render.HTML{scenarioLink("/slow3/200", "Slow3")},
			watch: "All three regions (toolbar, aside, rail) land around +200 ms in the Timeline, not +600 ms.",
		},
		{
			id: "P4", title: "Changing regions say they are busy",
			what:  "While a slow fetch is in flight, every region it will change is marked and dims after a delay.",
			links: []render.HTML{scenarioLink("/slow/900", "Slow 900 ms")},
			watch: "The toolbar, aside, crumbs and main slot grow a “waiting” tag and dim; a fast page (Settings) never dims.",
		},
		{
			id: "P7", title: "Route values reach the header",
			what:  "Title, :id param, breadcrumbs and a computed mix are bound to signals seeded from the route.",
			links: []render.HTML{scenarioLink("/inbox/2", "Message 2"), scenarioLink("/settings", "Settings")},
			watch: "The four header values change on every navigation without the header re-rendering; the mix (path|id) never shows a half-updated pair.",
		},
		{
			id: "P8", title: "The list layer is kept",
			what:  "The 200-row list lives in the /items group's own layer, so detail routes swap only the detail.",
			links: []render.HTML{scenarioLink("/items", "Items"), scenarioLink("/items/1", "Item 1")},
			watch: "Type in the filter, bump the counter, scroll the list, then click rows: the list keeps its DOM, its text and its scroll; the detail slot flashes “+N ms” instead.",
		},
		{
			id: "P9", title: "Loading content per region",
			what:  "A slow fill shows its declared loading piece after a delay, holds a minimum, then swaps in.",
			links: []render.HTML{scenarioLink("/slow/700", "Slow 700 ms")},
			watch: "The toolbar shows a spinner (~150 ms in, held ≥300 ms); the old content is parked and restored if the flight fails (see /slowfail's toolbar input).",
		},
		{
			id: "P10", title: "The fast fill paints first",
			what:  "The envelope streams: a 50 ms toolbar fill and an 800 ms aside fill arrive as they finish.",
			links: []render.HTML{scenarioLink("/mix", "Mix"), scenarioLink("/mixfail", "Mix, late failure")},
			watch: "The toolbar lands near +70 ms while the aside keeps its loading content until ~+800 ms; on /mixfail the late error is contained to the aside.",
		},
		{
			id: "P11", title: "Swaps animate as view transitions",
			what:  "Each commit rides the View Transitions API with a direction type; item details slide.",
			links: []render.HTML{scenarioLink("/settings", "Settings"), scenarioLink("/inbox", "Inbox"), scenarioLink("/items/1", "Item 1")},
			watch: "Settings → Inbox crossfades the main slot; Item 1 → Item 2 slides right; Back plays the mirrored direction. The Timeline logs each transition and its types.",
		},
		{
			id: "P12", title: "Back restores your place",
			what:  "Leaving a page records what was at the top of the viewport; Back puts it back.",
			links: []render.HTML{scenarioLink("/items/30#lab-detail-p2", "Item 30 §2"), scenarioLink("/wobble", "Wobble")},
			watch: "Scroll deep into Item 30, go elsewhere, come Back: the same paragraph sits at the same offset — even on /wobble, whose toolbar height changes between visits.",
		},
	}
	out := make([]render.HTML, 0, len(cards))
	for _, c := range cards {
		out = append(out, ui.Card(ui.CardConfig{
			Heading: c.id + " · " + c.title, Description: c.what,
			ExtraAttrs: html.Attrs{"data-lab-scenario": c.id},
		},
			ui.Cluster(ui.ClusterConfig{}, c.links...),
			html.Paragraph(html.TextConfig{},
				render.Join(html.Strong(html.TextConfig{}, render.Text("Watch for: ")), render.Text(c.watch))),
		))
	}
	return out
}

type SettingsScreen struct{}

func (s *SettingsScreen) Render() render.HTML { return marker("SCREEN-SETTINGS") }

type InboxScreen struct{}

func (s *InboxScreen) Render() render.HTML { return marker("SCREEN-INBOX") }

type MessageScreen struct {
	id string
}

func (s *MessageScreen) SetParams(m map[string]string) { s.id = m["id"] }

func (s *MessageScreen) ScreenTitle(ctx context.Context) string { return "Message " + s.id }

func (s *MessageScreen) Render() render.HTML { return marker("SCREEN-MESSAGE-" + s.id) }

func (s *MessageScreen) StaticPaths(ctx context.Context) []map[string]string {
	return []map[string]string{{"id": "1"}, {"id": "404"}}
}

type SlowScreen struct {
	ms string
}

func (s *SlowScreen) SetParams(m map[string]string) { s.ms = m["ms"] }

func (s *SlowScreen) Render() render.HTML { return marker("SCREEN-SLOW-" + s.ms) }

type ItemsIndexScreen struct{}

func (s *ItemsIndexScreen) Render() render.HTML { return marker("SCREEN-ITEMS") }

type ItemDetailScreen struct {
	id string
}

func (s *ItemDetailScreen) SetParams(m map[string]string) { s.id = m["id"] }

func (s *ItemDetailScreen) StaticPaths(ctx context.Context) []map[string]string {
	out := make([]map[string]string, 0, 4)
	for _, id := range []string{"1", "2", "3", "30"} {
		out = append(out, map[string]string{"id": id})
	}
	return out
}

func (s *ItemDetailScreen) Render() render.HTML {
	n, err := strconv.Atoi(s.id)
	if err != nil || n < 1 {
		n = 3
	}
	if n > 40 {
		n = 40
	}
	ps := make([]render.HTML, 0, n)
	for i := 1; i <= n; i++ {
		ps = append(ps, html.Paragraph(html.TextConfig{ExtraAttrs: html.Attrs{
			"id":       "lab-detail-p" + strconv.Itoa(i),
			"data-key": "detail-" + strconv.Itoa(i),
		}}, render.Text("Detail "+s.id+" paragraph "+strconv.Itoa(i))))
	}
	return html.Div(html.DivConfig{},
		marker("SCREEN-DETAIL-"+s.id),
		render.Join(ps...),
	)
}

func (s *SlowScreen) StaticPaths(ctx context.Context) []map[string]string {
	return []map[string]string{{"ms": "300"}, {"ms": "700"}, {"ms": "900"}}
}

func listMarkup() render.HTML {
	rows := make([]render.HTML, 0, 200)
	for i := 1; i <= 200; i++ {
		rows = append(rows, html.Link(html.LinkConfig{
			Href: "/items/" + strconv.Itoa(i),
			Text: "Item " + strconv.Itoa(i),
			ExtraAttrs: html.Attrs{
				"data-row": strconv.Itoa(i),
				"data-key": "row-" + strconv.Itoa(i),
			},
		}))
	}
	return html.Div(html.DivConfig{ExtraAttrs: html.Attrs{"id": "lab-list"}},
		html.Input(html.InputConfig{

			Type: "text", Name: "filter", ID: "lab-filter", Placeholder: "filter",
			ExtraAttrs: html.Attrs{"aria-label": "Filter items"},
		}),
		html.Button(html.ButtonConfig{
			Label:      "+1",
			ExtraAttrs: html.Attrs{"id": "lab-count-btn", "data-cui-signal-inc": "lab.count:1"},
		}),
		html.Span(html.TextConfig{ExtraAttrs: html.Attrs{"id": "lab-count", "data-cui-signal": "lab.count"}}, render.Text("0")),
		ui.Stack(ui.StackConfig{Gap: ui.GapXS}, rows...),
	)
}

type WobbleScreen struct{}

func (s *WobbleScreen) Render() render.HTML {
	n := 20
	if o := wobbleParas.Load(); o > 0 {
		n = int(o)
	}
	ps := make([]render.HTML, 0, n)
	for i := 1; i <= n; i++ {
		ps = append(ps, html.Paragraph(html.TextConfig{ExtraAttrs: html.Attrs{
			"id":       "lab-wobble-p" + strconv.Itoa(i),
			"data-key": "wobble-" + strconv.Itoa(i),
		}}, render.Text("Wobble paragraph "+strconv.Itoa(i))))
	}
	return html.Div(html.DivConfig{},
		marker("SCREEN-WOBBLE"),
		render.Join(ps...),
	)
}

var wobbleParas atomic.Int64

var wobbleOverride atomic.Int64

func wobbleLines() int {
	if o := wobbleOverride.Load(); o >= 0 {
		return int(2 + o)
	}
	return int(2 + labStats.navigations.Load()%4)
}

type WobbleToolbar struct{}

func (t *WobbleToolbar) Render() render.HTML {
	lines := make([]render.HTML, 0, 5)
	for i := 1; i <= wobbleLines(); i++ {
		lines = append(lines, ui.Box(ui.BoxConfig{Pad: ui.BoxPadSM, Surface: true}, render.Text("WOB-LINE-"+strconv.Itoa(i))))
	}
	return ui.Stack(ui.StackConfig{ID: "lab-wobble-toolbar", Gap: ui.GapXS}, lines...)
}

type ItemsToolbar struct{}

func (t *ItemsToolbar) Render() render.HTML {
	return html.Div(html.DivConfig{ExtraAttrs: html.Attrs{"id": "lab-items-toolbar"}},
		render.Text("TOOLBAR-ITEMS"),
		html.Input(html.InputConfig{
			Type: "text", Name: "note", ID: "lab-tool-input", Placeholder: "toolbar note",
			ExtraAttrs: html.Attrs{"aria-label": "Toolbar note"},
		}),
	)
}

type FirstScreen struct {
	tag string
}

func (s *FirstScreen) SetParams(m map[string]string) { s.tag = m["tag"] }

func (s *FirstScreen) RenderCtx(ctx context.Context) render.HTML {
	return render.Join(
		marker("SCREEN-FIRST-"+s.tag),
		uiapp.Route.Param("tag").Bind(ctx, "span", map[string]string{"id": "lab-first-tag", "class": "lab-route"}),
	)
}

func (s *FirstScreen) Render() render.HTML { return marker("SCREEN-FIRST-" + s.tag) }

func (s *FirstScreen) StaticPaths(ctx context.Context) []map[string]string {
	return []map[string]string{{"tag": "hello"}}
}

type BareScreen struct{}

type ItemAside struct {
	id string
}

func (a *ItemAside) SetParams(m map[string]string) { a.id = m["id"] }

func (a *ItemAside) Render() render.HTML { return marker("ASIDE-ITEM-" + a.id) }

func (s *BareScreen) RenderCtx(ctx context.Context) render.HTML {
	m, _ := uiapp.MatchFromContext(ctx)
	labCrumbs.Seed(ctx, crumbsFor(m.Path()))
	labMix.Seed(ctx, mixFor(m.Path(), m.Param("id")))
	return s.Render()
}

func (s *BareScreen) Render() render.HTML { return marker("SCREEN-BARE") }

type HelpPanel struct{}

func (h *HelpPanel) Render() render.HTML {
	return render.Join(marker("ASIDE-HELP"),
		labBadge("default content: this page did not fill the aside, or its fill failed"))
}

type GroupToolbar struct{}

func (g *GroupToolbar) Render() render.HTML { return marker("TOOLBAR-GROUP") }

type InboxToolbar struct{}

func (t *InboxToolbar) Render() render.HTML { return marker("TOOLBAR-INBOX") }

type MessageToolbar struct{}

func (t *MessageToolbar) Render() render.HTML { return marker("TOOLBAR-MESSAGE") }

type SenderCard struct {
	id string
}

func (c *SenderCard) SetParams(m map[string]string) { c.id = m["id"] }

func (c *SenderCard) Load(ctx context.Context) error {
	if c.id == "404" {
		return uiapp.ErrNoFill
	}
	return nil
}

func (c *SenderCard) Render() render.HTML { return marker("ASIDE-SENDER-" + c.id) }

type SlowPanel struct {
	ms string
}

func (p *SlowPanel) SetParams(m map[string]string) { p.ms = m["ms"] }

func (p *SlowPanel) Load(ctx context.Context) error {
	d, err := strconv.Atoi(p.ms)
	if err != nil {
		return nil
	}
	if d > 3000 {
		d = 3000
	}
	if d > 0 {
		time.Sleep(time.Duration(d) * time.Millisecond)
	}
	return nil
}

func (p *SlowPanel) Render() render.HTML { return marker("ASIDE-SLOW-" + p.ms) }

type BrokenScreen struct {
	marker string
}

func (s *BrokenScreen) Render() render.HTML { return marker(s.marker) }

type BrokenLoad struct{}

func (b *BrokenLoad) Load(ctx context.Context) error {
	return errors.New("boom <img src=x onerror=alert(1)>\u009b[31m\u202eevil")
}

func (b *BrokenLoad) Render() render.HTML { return marker("ASIDE-BOOM-LOAD") }

type BrokenPanic struct{}

func (b *BrokenPanic) Render() render.HTML {
	panic("aside fill panicked: <img src=x onerror=alert(1)>\u009b[31m\u202eevil")
}

type BrokenBoundary struct{}

func (b *BrokenBoundary) Render() render.HTML { panic("boundary fill panicked") }

func (b *BrokenBoundary) RenderError(err error) render.HTML {
	return render.Join(marker("ASIDE-BOUNDARY-ERROR"), labBadge("error boundary fallback"))
}

type PartsScreen struct{}

func (s *PartsScreen) Render() render.HTML { return marker("SCREEN-PARTS") }

type PartsTwoScreen struct{}

func (s *PartsTwoScreen) Render() render.HTML { return marker("SCREEN-PARTS2") }

type MixScreen struct{}

func (s *MixScreen) Render() render.HTML { return marker("SCREEN-MIX") }

type SleepFill struct {
	label string
	ms    int
}

func (f *SleepFill) Load(ctx context.Context) error {
	time.Sleep(time.Duration(f.ms) * time.Millisecond)
	return nil
}

func (f *SleepFill) Render() render.HTML { return marker(f.label) }

type Slow3Screen struct {
	ms string
}

func (s *Slow3Screen) SetParams(m map[string]string) { s.ms = m["ms"] }

func (s *Slow3Screen) Render() render.HTML { return marker("SCREEN-SLOW3-" + s.ms) }

func (s *Slow3Screen) StaticPaths(ctx context.Context) []map[string]string {
	return []map[string]string{{"ms": "200"}}
}

type SlowToolbar struct {
	ms string
}

func (t *SlowToolbar) SetParams(m map[string]string) { t.ms = m["ms"] }

func (t *SlowToolbar) Load(ctx context.Context) error { return sleepMillis(t.ms) }

func (t *SlowToolbar) Render() render.HTML { return marker("TOOLBAR-SLOW3-" + t.ms) }

type SlowRail struct {
	ms string
}

func (r *SlowRail) SetParams(m map[string]string) { r.ms = m["ms"] }

func (r *SlowRail) Load(ctx context.Context) error { return sleepMillis(r.ms) }

func (r *SlowRail) Render() render.HTML { return marker("RAIL-SLOW3-" + r.ms) }

func sleepMillis(ms string) error {
	d, err := strconv.Atoi(ms)
	if err != nil {
		return nil
	}
	if d > 3000 {
		d = 3000
	}
	if d > 0 {
		time.Sleep(time.Duration(d) * time.Millisecond)
	}
	return nil
}

func marker(label string) render.HTML {
	return html.Div(html.DivConfig{
		ID:         "lab-" + label,
		ExtraAttrs: html.Attrs{"data-lab-marker": label},
	}, render.Text(label))
}

func labBadge(text string) render.HTML {
	return html.Div(html.DivConfig{ExtraAttrs: html.Attrs{"data-lab-badge": text}})
}
