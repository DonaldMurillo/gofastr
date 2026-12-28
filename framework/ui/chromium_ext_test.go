//go:build chromium

package ui_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

type guardedPaletteScreen struct{}

func (guardedPaletteScreen) Render() render.HTML {
	return html.Main(html.MainConfig{},
		render.Tag("button", map[string]string{"id": "open", "type": "button", "data-cui-open": "command-palette"}, render.Text("Open palette")),
		render.Tag("form", map[string]string{"data-hui-leave-guard": ""},
			render.Tag("input", map[string]string{"id": "draft", "name": "draft", "aria-label": "Draft"})),
	)
}

func guardedPaletteServer(t *testing.T) string {
	t.Helper()
	commands := make([]ui.PaletteCommand, 12)
	for i := range commands {
		commands[i] = ui.PaletteCommand{Label: fmt.Sprintf("Command %03d — jump to the thing", i+1), Href: fmt.Sprintf("/cmd/%03d", i+1)}
	}
	_, pal := ui.CommandPalette(ui.CommandPaletteConfig{Commands: commands, FallbackHref: "/cmds"})
	coreApp := app.NewApp("GuardedPalette")
	coreApp.RegisterScreen(app.NewScreen("/", guardedPaletteScreen{}).WithTitle("Palette"), nil)
	host := uihost.New(coreApp)
	r := router.New()
	host.Mount(r)
	widget.MountBuilder(r, pal)
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestPalettePickAsksLeaveGuard(t *testing.T) {
	base := guardedPaletteServer(t)
	ctx := chromedptest.Context(t, chromedptest.WindowSize(1280, 800), chromedptest.Timeout(60*time.Second))
	var ok bool
	poll := func(expr string) chromedp.Action[chromedp.Void] {
		return chromedptest.PollInto(expr, &ok, chromedp.WithPollingTimeout(10*time.Second))
	}
	const ready = `		(() => { const G = window.__gofastr, input = document.getElementById('command-palette-input'); return !!(G && G.loadedModules && G.loadedModules['headless-combobox'] && G.loadedModules['headless-leaveguard'] &&
		input && document.activeElement === input); })()`
	listShown := `(() => { const lb = document.getElementById(document.getElementById('command-palette-input').getAttribute('aria-controls')); return !!lb && !lb.hidden && !!lb.querySelector('[role="option"]:not([hidden])'); })()`
	clear := chromedp.Evaluate[chromedp.Void](`(() => { const i = document.getElementById('command-palette-input'); i.value = ''; i.dispatchEvent(new Event('input', {bubbles: true})); })()`)
	typeWords := func(words string) chromedp.Action[chromedp.Void] {
		return chromedp.SendKeys(`#command-palette-input`, words)
	}
	rowActive := poll(`!!document.getElementById('command-palette-input').getAttribute('aria-activedescendant')`)
	asked := `(() => { const d = document.querySelector('[data-cui-confirm-part="cancel"]')?.closest('dialog'); return !!d && d.open && d.textContent.includes('unsaved changes'); })()`
	answer := func(part string) chromedp.Action[chromedp.Void] {
		return chromedp.Evaluate[chromedp.Void](`document.querySelector('dialog[open] [data-cui-confirm-part="` + part + `"]').click()`)
	}
	steps := []struct {
		name    string
		actions []chromedp.Action[chromedp.Void]
	}{
		{"open", []chromedp.Action[chromedp.Void]{
			chromedp.Navigate(base + "/"), chromedp.WaitVisible(chromedp.ID(`open`)), chromedp.Evaluate[chromedp.Void](`window.__nav = []`),
			chromedp.Click(chromedp.ID(`open`)),
			poll(ready),
			chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate = (h) => { window.__nav.push(h); return Promise.resolve(); }`),
		}},
		{"a click on the footer keeps the list", []chromedp.Action[chromedp.Void]{
			typeWords("Command 00"),
			poll(listShown),
			chromedp.Click(`.fui-cmd-palette__hints`), chromedp.Sleep(200 * time.Millisecond),
			poll(listShown),
		}},
		{"a dirty form is asked before a picked row leaves", []chromedp.Action[chromedp.Void]{
			chromedp.Evaluate[chromedp.Void](`(() => { const d = document.getElementById('draft'); d.value = 'unsaved'; d.dispatchEvent(new Event('input', {bubbles: true})); })()`),
			clear,
			typeWords("Command 004"),
			rowActive,
			chromedptest.PressEnter(),
			poll(asked),
			answer("cancel"),
			chromedp.Sleep(200 * time.Millisecond),
			poll(`window.__nav.length === 0 && !!document.querySelector('[data-cui-widget="command-palette"]')`),
		}},
		{"Discard opens the picked row", []chromedp.Action[chromedp.Void]{
			clear,
			typeWords("Command 004"),
			rowActive,
			chromedptest.PressEnter(),
			poll(asked),
			answer("accept-danger"),
			poll(`window.__nav.join() === '/cmd/004'`),
		}},
	}
	for _, s := range steps {
		if err := chromedp.Do(ctx, s.actions...); err != nil {
			var state string
			_ = chromedp.Do(ctx, chromedptest.EvalInto(`JSON.stringify({nav: window.__nav, open: !!document.querySelector('[data-cui-widget="command-palette"]'), value: (document.getElementById('command-palette-input') || {}).value})`, &state))
			t.Fatalf("%s: %v (%s)", s.name, err, state)
		}
	}
}

func TestCompactLayoutGeometry(t *testing.T) {
	site := app.NewApp("Layout checks")
	navcfg := ui.SidebarConfig{NavLabel: "Projects", NativeMobile: true, SuppressDrawerTrigger: true, Items: []ui.SidebarItem{{Label: "Project", Href: "/workspace"}}}
	nav, _ := component.SafeRenderCtx(context.Background(), ui.Sidebar(navcfg))
	rows := make([]render.HTML, 8)
	for i := range rows {
		rows[i] = ui.Card(ui.CardConfig{Variant: ui.CardRow, Href: "/workspace", Heading: "TASK-12", Description: "A record title that wraps to two short lines"}, ui.StatusBadge(ui.StatusBadgeConfig{Label: "Open"}))
	}
	detail := ui.Stack(ui.StackConfig{},
		ui.Responsive(ui.ResponsiveConfig{}, "", ui.LinkButton(ui.LinkButtonConfig{Label: "Back", Href: "/workspace"})),
		ui.PageHeader(ui.PageHeaderConfig{Compact: true, HeadingLevel: 2, Title: "A record title"}),
		ui.DetailList(ui.DetailListConfig{Inline: true, Items: []ui.DetailItem{{Label: "Assignee", Value: render.Text("Ada Lovelace")}}}),
		ui.Stack(ui.StackConfig{ID: "description", Gap: ui.GapMD, TrimMargins: true},
			html.Paragraph(html.TextConfig{}, render.Text("First paragraph")),
			html.Paragraph(html.TextConfig{}, render.Text("Second paragraph")),
		),
	)
	workspace := ui.Stack(ui.StackConfig{Screen: true, Gap: ui.GapNone},
		html.Header(html.HeaderConfig{Banner: true}, ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyBetween}, render.Text("Project"), ui.SidebarDrawerTrigger(navcfg))),
		ui.ContentRow(ui.ContentRowConfig{
			Viewport: true, PhoneNavFlush: true, Aside: render.Text("Context"), Sidebar: nav,
			Toolbar: ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyBetween},
				ui.Breadcrumbs(ui.BreadcrumbsConfig{Label: "Trail"}, ui.Crumb{Text: "Project", Current: true}),
				ui.Toolbar(ui.ToolbarConfig{Plain: true, Label: "Actions", Groups: []ui.ToolbarGroup{{Children: []render.HTML{ui.Button(ui.ButtonConfig{Label: "New"})}}}}),
			),
		}, html.Main(html.MainConfig{},
			ui.PageHeader(ui.PageHeaderConfig{Compact: true, Title: "Project", Badge: ui.StatusBadge(ui.StatusBadgeConfig{Label: "On track"})}),
			ui.ListDetail(ui.ListDetailConfig{
				ListLabel: "Records",
				List: ui.Stack(ui.StackConfig{Gap: ui.GapNone},
					ui.FilterToolbar(ui.FilterToolbarConfig{Compact: true, Action: "/workspace", Search: &ui.FilterSearch{Name: "q", Placeholder: "Filter records"}}),
					render.Join(rows...),
				),
				Detail: detail,
			}),
		)))
	compactNav, _ := component.SafeRenderCtx(context.Background(), ui.Sidebar(ui.SidebarConfig{Compact: true, CurrentPath: "/docs", Items: []ui.SidebarItem{{Label: "Article", Href: "/docs"}}}))
	docs := ui.Stack(ui.StackConfig{Screen: true, Gap: ui.GapNone},
		html.Header(html.HeaderConfig{Banner: true}, render.Text("Docs")),
		ui.ContentRow(ui.ContentRowConfig{Sidebar: compactNav}, html.Main(html.MainConfig{},
			ui.PageHeader(ui.PageHeaderConfig{Title: "Article", Compact: true}),
			html.Paragraph(html.TextConfig{}, render.Text("Introduction")),
		)))
	releases := ui.Stack(ui.StackConfig{Screen: true, Gap: ui.GapNone},
		html.Header(html.HeaderConfig{Banner: true}, ui.Banner(ui.BannerConfig{
			Strip: true, Title: "Tracker 2.4 is out",
			Body:   "Pinned views and saved filters ship today.",
			Action: ui.Link(ui.LinkConfig{Text: "Read the release notes", Href: "#release-one"}),
		})),
		html.Main(html.MainConfig{}, ui.Stack(ui.StackConfig{Gap: ui.Gap2XL},
			ui.Section(ui.SectionConfig{Compact: true, Heading: "Release one"}, render.Text("Changes")),
			ui.Section(ui.SectionConfig{Compact: true, Heading: "Release two"}, render.Text("Changes")),
		)))
	frame := ui.Stack(ui.StackConfig{Screen: true, Gap: ui.GapNone},
		html.Header(html.HeaderConfig{Banner: true}, render.Text("App")),
		ui.ContentRow(ui.ContentRowConfig{Sidebar: nav}, html.Main(html.MainConfig{},
			ui.PageHeader(ui.PageHeaderConfig{Title: "Invoices", Subtitle: "3 invoices"}),
			html.Paragraph(html.TextConfig{}, render.Text("Rows")),
		)))
	for path, body := range map[string]render.HTML{"/workspace": workspace, "/docs": docs, "/releases": releases, "/frame": frame} {
		site.RegisterScreen(app.NewScreen(path, app.NewStaticComponent(body)), nil)
	}
	host := uihost.New(site)
	fw := framework.NewApp()
	fw.Use(host.RouteMatchMiddleware())
	fw.Mount(host)
	mustNoErr(t, fw.InitPlugins())
	srv := httptest.NewServer(fw.Router())
	defer srv.Close()
	ctx := chromedptest.Context(t)
	check := func(t *testing.T, path string, width int64, js string) {
		t.Helper()
		pageCtx, cancel := chromedp.NewContext(ctx)
		defer cancel()
		var result string
		chromedptest.MustDo(t, pageCtx,
			chromedp.EmulateViewport(width, 800), chromedp.Navigate(srv.URL+path), chromedp.WaitReady(chromedp.CSS("main")),
			chromedp.Poll[chromedp.Void](`!!window.__gofastr`),
			chromedptest.EvalInto(`(()=>{const q=s=>document.querySelector(s), r=e=>e.getBoundingClientRect();`+js+`;return ""})()`, &result),
		)
		if result != "" {
			t.Fatal(result)
		}
	}
	t.Run("TitleBadge", func(t *testing.T) {
		for _, width := range []int64{1280, 390} {
			check(t, "/workspace", width, `		const title=q('main > .fui-page-header h1'), badge=q('main > .fui-page-header .fui-badge'); if(!title||!badge)return 'missing title or badge'; const a=r(title), b=r(badge);
		if(!(b.left>=a.right && b.left-a.right<=16 && b.top<a.bottom))return 'badge not beside the title'; if(document.documentElement.scrollWidth>innerWidth)return 'horizontal overflow';
		title.textContent='Customer billing settings and payments'; const c=r(title), d=r(badge); if(innerWidth===390 && !(Math.abs(d.left-c.left)<=1 && d.top>=c.bottom))return 'badge did not wrap below the long title';
		if(document.documentElement.scrollWidth>innerWidth)return 'long title overflows';`)
		}
	})
	t.Run("Workspace", func(t *testing.T) {
		check(t, "/workspace", 1280, `		const rows=[...document.querySelectorAll('.fui-card--row')]; if(rows.filter(e=>r(e).bottom<=800).length<7)return 'dense rows exceed viewport'; const filter=q('[data-cui-comp="ui-filter-toolbar"]');
		if(r(filter).height>48)return 'filter controls stack'; const term=q('dt'),value=q('dd'); if(Math.abs(r(term).y-r(value).y)>1)return 'detail fields stack'; const paragraphs=q('#description').children;
		if(r(paragraphs[1]).y-r(paragraphs[0]).bottom>8)return 'paragraph margins compound the gap'; if(getComputedStyle(q('[aria-label="Actions"]')).borderTopWidth!=='0px')return 'toolbar frame';
		if([...document.querySelectorAll('a')].some(e=>e.textContent==='Back'&&r(e).height))return 'desktop back link'; if(r(q('.fui-content-row__aside')).width!==288)return 'aside default drifted from 18rem';`)
	})
	t.Run("Phone", func(t *testing.T) {
		check(t, "/workspace", 390, `if(document.documentElement.scrollWidth!==390)return 'phone overflow';if([...document.querySelectorAll('summary,button')].filter(e=>r(e).height&&r(e).y<120&&/navigation/i.test(e.getAttribute('aria-label')||'')).length!==1)return 'duplicate menu';if(r(q('[aria-label="Trail"]')).x<12)return 'phone gutter';if(getComputedStyle(q('.fui-content-row__nav')).borderBottomWidth!=='0px')return 'empty nav band draws a separator'`)
	})
	t.Run("PhoneDocument", func(t *testing.T) {
		check(t, "/docs", 390, `		const trigger=q('.fui-sidebar__hamburger'); if(r(trigger).width<300||r(trigger).height<44)return 'small article navigation trigger';
		if(!getComputedStyle(trigger,'::after').content.includes(trigger.getAttribute('aria-label')))return 'article navigation label hidden';`)
	})
	t.Run("PhoneAnnouncement", func(t *testing.T) {
		check(t, "/releases", 390, `if(r(q('[data-cui-comp="ui-banner"]')).height>56)return 'announcement adds empty rows'`)
	})
	t.Run("FrameHeaderInset", func(t *testing.T) {
		check(t, "/frame", 1280, `		const main=q('.fui-content-row main'); const pad=parseFloat(getComputedStyle(main).paddingTop), inset=r(main.querySelector('h1')).top-r(main).top; if(pad<24)return 'the frame no longer pads main: '+pad;
		if(Math.abs(inset-pad)>1)return 'page header adds its own inset inside the padded main: '+inset+' for a '+pad+' pad';`)
	})
	t.Run("Document", func(t *testing.T) {
		check(t, "/docs", 1280, `
if(getComputedStyle(q('h1').closest('.fui-page-header')).borderBottomWidth!=='0px')return 'title divider';
const link=q('.fui-sidebar__link');
if(r(link).height>32)return 'loose rail';
if(getComputedStyle(link).backgroundColor!=='rgba(0, 0, 0, 0)')return 'filled rail marker';
`)
	})
}

func TestContentRowStickyFrame(t *testing.T) {
	site := app.NewApp("Sticky")
	items := make([]ui.SidebarItem, 40)
	for i := range items {
		items[i] = ui.SidebarItem{Label: fmt.Sprintf("Item %d", i), Href: fmt.Sprintf("/i/%d", i)}
	}
	nav, _ := component.SafeRenderCtx(context.Background(), ui.Sidebar(ui.SidebarConfig{NavLabel: "Pages", Items: items}))
	paras := make([]render.HTML, 120)
	for i := range paras {
		paras[i] = html.Paragraph(html.TextConfig{}, render.Text(fmt.Sprintf("Paragraph %d", i)))
	}
	page := ui.Stack(ui.StackConfig{Screen: true, Gap: ui.GapNone},
		ui.ContentRow(ui.ContentRowConfig{Sticky: true, Sidebar: nav, Toolbar: render.Text("Trail")}, html.Main(html.MainConfig{}, paras...)))
	site.RegisterScreen(app.NewScreen("/", app.NewStaticComponent(page)), nil)
	host := uihost.New(site)
	fw := framework.NewApp()
	fw.Use(host.RouteMatchMiddleware())
	fw.Mount(host)
	mustNoErr(t, fw.InitPlugins())
	srv := httptest.NewServer(fw.Router())
	defer srv.Close()
	ctx := chromedptest.Context(t)
	check := func(t *testing.T, width int64, js string) {
		t.Helper()
		var result string
		chromedptest.MustDo(t, ctx, chromedp.EmulateViewport(width, 800), chromedp.Navigate(srv.URL+"/"), chromedp.Poll[chromedp.Void](`!!window.__gofastr`),
			chromedptest.EvalInto(`(()=>{const q=s=>document.querySelector(s), r=e=>e.getBoundingClientRect();`+js+`;return ""})()`, &result))
		if result != "" {
			t.Fatal(result)
		}
	}
	t.Run("Desktop", func(t *testing.T) {
		check(t, 1280, `		const nav=q('.fui-content-row__nav'), bar=q('.fui-content-row__toolbar'); const n0=r(nav), b0=r(bar); if(Math.round(n0.height)!==innerHeight)return 'nav column is '+n0.height+'px, not one viewport';
		const sc=[nav,...nav.querySelectorAll('*')].find(e=>e.scrollHeight>e.clientHeight+1&&/(auto|scroll)/.test(getComputedStyle(e).overflowY)); if(!sc)return 'nav column does not overflow on its own'; scrollTo(0, 2000);
		if(scrollY<1000)return 'the window did not scroll'; const n1=r(nav), b1=r(bar); if(n1.top!==n0.top||n1.left!==n0.left)return 'nav column moved: '+n0.top+' -> '+n1.top;
		if(b1.top!==b0.top)return 'toolbar moved: '+b0.top+' -> '+b1.top; sc.scrollTop=300; if(sc.scrollTop<100)return 'nav column does not scroll'; if(scrollY<1000)return 'scrolling the nav column moved the window';
		if(getComputedStyle(bar).backgroundColor==='rgba(0, 0, 0, 0)')return 'toolbar is see-through'; if(document.documentElement.scrollWidth>innerWidth)return 'horizontal overflow';`)
	})
	t.Run("Phone", func(t *testing.T) {
		check(t, 390, `const bar=q('.fui-content-row__toolbar'); scrollTo(0, 3000); if(Math.abs(r(bar).top)>1)return 'phone toolbar left the top: '+r(bar).top; if(document.documentElement.scrollWidth>innerWidth)return 'phone overflow';`)
	})
}

func TestContentRowStickyPanelClearsTheToolbar(t *testing.T) {
	site := app.NewApp("Sticky panel")
	fields := make([]render.HTML, 80)
	for i := range fields {
		fields[i] = html.Paragraph(html.TextConfig{}, render.Text(fmt.Sprintf("Field %d", i)))
	}
	frame := ui.FormFrame(ui.FormFrameConfig{SidePanel: true, Main: fields, Side: []render.HTML{html.Paragraph(html.TextConfig{}, render.Text("Details"))}})
	page := ui.Stack(ui.StackConfig{Screen: true, Gap: ui.GapNone},
		ui.ContentRow(ui.ContentRowConfig{Sticky: true, Sidebar: render.Text("Nav"), Toolbar: render.Text("Trail")}, html.Main(html.MainConfig{}, frame)))
	site.RegisterScreen(app.NewScreen("/", app.NewStaticComponent(page)), nil)
	host := uihost.New(site)
	fw := framework.NewApp()
	fw.Use(host.RouteMatchMiddleware())
	fw.Mount(host)
	mustNoErr(t, fw.InitPlugins())
	srv := httptest.NewServer(fw.Router())
	defer srv.Close()
	ctx := chromedptest.Context(t)
	var result string
	chromedptest.MustDo(t, ctx, chromedp.EmulateViewport(1280, 800), chromedp.Navigate(srv.URL+"/"), chromedp.Poll[chromedp.Void](`!!window.__gofastr`),
		chromedptest.EvalInto(`		(()=>{const q=s=>document.querySelector(s), r=e=>e.getBoundingClientRect(); const bar=q('.fui-content-row__toolbar'), side=q('.fui-form-frame__side');
		if(getComputedStyle(side).position!=='sticky')return 'the side panel is not sticky'; scrollTo(0, 1500); if(scrollY<1000)return 'the window did not scroll'; const b=r(bar), s=r(side);
		if(s.top<b.bottom)return 'the side panel ('+s.top+') sits under the toolbar (bottom '+b.bottom+')'; if(s.top>b.bottom+40)return 'the side panel ('+s.top+') floats far below the toolbar (bottom '+b.bottom+')';
		return ""})()`, &result))
	if result != "" {
		t.Fatal(result)
	}
}

func TestContentRowStickySidebarFootCoversNoLink(t *testing.T) {
	site := app.NewApp("Sticky foot")
	items := make([]ui.SidebarItem, 30)
	for i := range items {
		items[i] = ui.SidebarItem{Label: fmt.Sprintf("Item %d", i), Href: fmt.Sprintf("/i/%d", i)}
	}
	nav, _ := component.SafeRenderCtx(context.Background(), ui.Sidebar(ui.SidebarConfig{NavLabel: "Pages", Items: items, Variant: ui.SidebarCollapsible}))
	page := ui.Stack(ui.StackConfig{Screen: true, Gap: ui.GapNone},
		ui.ContentRow(ui.ContentRowConfig{Sticky: true, Sidebar: nav, Toolbar: render.Text("Trail")},
			html.Main(html.MainConfig{}, html.Paragraph(html.TextConfig{}, render.Text("Body")))))
	site.RegisterScreen(app.NewScreen("/", app.NewStaticComponent(page)), nil)
	host := uihost.New(site)
	fw := framework.NewApp()
	fw.Use(host.RouteMatchMiddleware())
	fw.Mount(host)
	mustNoErr(t, fw.InitPlugins())
	srv := httptest.NewServer(fw.Router())
	defer srv.Close()
	ctx := chromedptest.Context(t)
	var result string
	chromedptest.MustDo(t, ctx, chromedp.EmulateViewport(1280, 800), chromedp.Navigate(srv.URL+"/"), chromedp.Poll[chromedp.Void](`!!window.__gofastr`),
		chromedptest.EvalInto(`		(()=>{ const foot=document.querySelector('.fui-sidebar__collapse'); if(!foot)return 'no collapse row'; const f=foot.getBoundingClientRect();
		if(f.bottom>innerHeight+1)return 'the collapse row is below the screen: '+f.bottom; const region=document.querySelector('.fui-sidebar__inline > .fui-sidebar__nav').getBoundingClientRect();
		for(const a of document.querySelectorAll('.fui-sidebar__inline a.fui-sidebar__link')){ const r=a.getBoundingClientRect(); const top=Math.max(r.top,region.top), bottom=Math.min(r.bottom,region.bottom);
		if(bottom<=top)continue; if(bottom>f.top+0.5&&top<f.bottom-0.5)return 'link '+a.textContent.trim()+' ('+top+'..'+bottom+' visible) lies under the collapse row ('+f.top+')'; }
		const last=[...document.querySelectorAll('.fui-sidebar__inline a.fui-sidebar__link')].pop(); last.scrollIntoView({block:'nearest'}); const lr=last.getBoundingClientRect(), f2=foot.getBoundingClientRect();
		if(lr.bottom>f2.top+0.5)return 'the last link cannot be scrolled clear of the collapse row'; if(scrollY!==0)return 'scrolling the nav moved the window'; return ""})()`, &result))
	if result != "" {
		t.Fatal(result)
	}
}

func TestContentRowStickyUnderHeader(t *testing.T) {
	site := app.NewApp("Below header")
	items := make([]ui.SidebarItem, 40)
	for i := range items {
		items[i] = ui.SidebarItem{Label: fmt.Sprintf("Item %d", i), Href: fmt.Sprintf("/i/%d", i)}
	}
	nav, _ := component.SafeRenderCtx(context.Background(), ui.Sidebar(ui.SidebarConfig{NavLabel: "Pages", Items: items}))
	paras := make([]render.HTML, 120)
	for i := range paras {
		paras[i] = html.Paragraph(html.TextConfig{}, render.Text(fmt.Sprintf("Paragraph %d", i)))
	}
	page := ui.Stack(ui.StackConfig{Screen: true, StickyHeader: true, Gap: ui.GapNone},
		html.Header(html.HeaderConfig{}, render.Text("Header")),
		ui.ContentRow(ui.ContentRowConfig{Sticky: true, Sidebar: nav}, html.Main(html.MainConfig{}, paras...)),
		html.Footer(html.FooterConfig{ContentInfo: true}, render.Text("Colophon")))
	site.RegisterScreen(app.NewScreen("/", app.NewStaticComponent(page)), nil)
	host := uihost.New(site)
	fw := framework.NewApp()
	fw.Use(host.RouteMatchMiddleware())
	fw.Mount(host)
	mustNoErr(t, fw.InitPlugins())
	srv := httptest.NewServer(fw.Router())
	defer srv.Close()
	ctx := chromedptest.Context(t)
	var result string
	chromedptest.MustDo(t, ctx, chromedp.EmulateViewport(1280, 800), chromedp.Navigate(srv.URL+"/"), chromedp.Poll[chromedp.Void](`!!window.__gofastr`),
		chromedptest.EvalInto(`		(()=>{const q=s=>document.querySelector(s), r=e=>e.getBoundingClientRect(); const hh=parseFloat(getComputedStyle(document.documentElement).getPropertyValue('--size-header-height'))||56;
		const nav=q('.fui-content-row__nav'), foot=q('footer'); if(Math.round(r(nav).height)!==Math.round(innerHeight-hh))return 'nav column is '+r(nav).height+'px, not the viewport less the '+hh+'px header'; scrollTo(0, 1500);
		if(scrollY<1000)return 'the window did not scroll'; if(Math.round(r(nav).top)!==Math.round(hh))return 'nav column top is '+r(nav).top+', not under the '+hh+'px header';
		if(Math.round(r(nav).height)!==Math.round(innerHeight-hh))return 'nav column is '+r(nav).height+'px once scrolled';
		if(Math.round(r(foot).left)!==0||Math.round(r(foot).width)!==innerWidth)return 'the footer is not full width: '+r(foot).left+' / '+r(foot).width; return ""})()`, &result))
	if result != "" {
		t.Fatal(result)
	}
}

func TestContentRowSectionMenuFillsColumn(t *testing.T) {
	site := app.NewApp("Fill column")
	items := make([]interactive.SectionItem, 60)
	for i := range items {
		items[i] = interactive.SectionItem{Label: fmt.Sprintf("Item %d", i), Href: fmt.Sprintf("/i/%d", i)}
	}
	menu := interactive.SectionMenu(interactive.SectionMenuConfig{FillColumn: true, Groups: []interactive.SectionGroup{{Label: "All", Items: items}}})
	page := ui.Stack(ui.StackConfig{Screen: true, StickyHeader: true, Gap: ui.GapNone},
		html.Header(html.HeaderConfig{}, render.Text("Header")),
		ui.ContentRow(ui.ContentRowConfig{Sticky: true, Sidebar: menu}, html.Main(html.MainConfig{}, render.Text("Body"))))
	site.RegisterScreen(app.NewScreen("/", app.NewStaticComponent(page)), nil)
	host := uihost.New(site)
	fw := framework.NewApp()
	fw.Use(host.RouteMatchMiddleware())
	fw.Mount(host)
	mustNoErr(t, fw.InitPlugins())
	srv := httptest.NewServer(fw.Router())
	defer srv.Close()
	ctx := chromedptest.Context(t)
	var result string
	chromedptest.MustDo(t, ctx, chromedp.EmulateViewport(1280, 800), chromedp.Navigate(srv.URL+"/"), chromedp.Poll[chromedp.Void](`!!window.__gofastr`),
		chromedptest.EvalInto(`		(()=>{const r=e=>e.getBoundingClientRect(); const nav=document.querySelector('.fui-content-row__nav'), rail=document.querySelector('.cui-section-menu__rail');
		if(Math.abs(r(nav).bottom-innerHeight)>1)return 'nav column ends at '+r(nav).bottom+', not the viewport bottom '+innerHeight;
		if(Math.abs(r(rail).bottom-r(nav).bottom)>1)return 'rail ends at '+r(rail).bottom+', short of the column bottom '+r(nav).bottom; const list=rail.querySelector('.cui-section-menu__body');
		if(list.scrollHeight<=list.clientHeight)return 'rail list does not overflow, so the check proves nothing'; list.scrollTop=400; if(list.scrollTop<100)return 'rail list does not scroll';
		if(nav.scrollHeight>nav.clientHeight+1)return 'the column scrolls too: a second scroller around the rail'; return ""})()`, &result))
	if result != "" {
		t.Fatal(result)
	}
}

func TestListDetailBackLinkOnlyOnPhoneDetail(t *testing.T) {
	site := app.NewApp("List detail back")
	page := func(detail render.HTML) render.HTML {
		return ui.ListDetail(ui.ListDetailConfig{
			ListLabel: "Issues", MobileSinglePane: true,
			BackHref: "/issues", BackLabel: "Back to issues",
			List: render.Text("Issue rows"), Detail: detail,
		})
	}
	site.RegisterScreen(app.NewScreen("/issues/1", app.NewStaticComponent(page(render.Text("Issue one")))), nil)
	site.RegisterScreen(app.NewScreen("/issues", app.NewStaticComponent(page(ui.ListDetailPlaceholder(render.Text("Pick an issue"))))), nil)
	host := uihost.New(site)
	fw := framework.NewApp()
	fw.Use(host.RouteMatchMiddleware())
	fw.Mount(host)
	mustNoErr(t, fw.InitPlugins())
	srv := httptest.NewServer(fw.Router())
	defer srv.Close()
	ctx := chromedptest.Context(t)
	check := func(t *testing.T, path string, width int64, js string) {
		t.Helper()
		var result string
		chromedptest.MustDo(t, ctx, chromedp.EmulateViewport(width, 844), chromedp.Navigate(srv.URL+path),
			chromedp.Poll[chromedp.Void](`!!window.__gofastr`),
			chromedptest.EvalInto(`(()=>{const q=s=>document.querySelector(s), shown=e=>!!e&&getComputedStyle(e).display!=='none'&&e.getBoundingClientRect().height>0;`+js+`;return ""})()`, &result))
		if result != "" {
			t.Fatal(result)
		}
	}
	t.Run("PhoneDetail", func(t *testing.T) {
		check(t, "/issues/1", 390, `		const back=q('.fui-list-detail__back'); if(!shown(back))return 'back link hidden on a phone detail'; if(shown(q('.fui-list-detail__list')))return 'list still shown beside the phone detail';
		if(back.getBoundingClientRect().bottom>q('.fui-list-detail__detail').getBoundingClientRect().top+80)return 'back link not at the top of the pane';`)
	})
	t.Run("PhonePlaceholder", func(t *testing.T) {
		check(t, "/issues", 390, `if(shown(q('.fui-list-detail__back')))return 'back link shown with the placeholder'`)
	})
	t.Run("Desktop", func(t *testing.T) {
		check(t, "/issues/1", 1280, `if(shown(q('.fui-list-detail__back')))return 'back link shown on desktop'`)
	})
}

func appShellRecipe(header, nav, toolbar, aside, main render.HTML) render.HTML {
	return ui.Stack(ui.StackConfig{Screen: true, Gap: ui.GapNone},
		html.Header(html.HeaderConfig{Banner: true}, header),
		ui.ContentRow(ui.ContentRowConfig{Viewport: true, PhoneNavFlush: true, Sidebar: nav, Toolbar: toolbar, Aside: aside, AsideLabel: "Context"}, main),
	)
}

func meridianRecipe(header, main, footer render.HTML) render.HTML {
	return ui.Stack(ui.StackConfig{Screen: true, Gap: ui.GapNone},
		html.Header(html.HeaderConfig{Banner: true}, header),
		main,
		html.Footer(html.FooterConfig{ContentInfo: true}, footer),
	)
}

type recipeBox struct {
	X, Y, W, H float64
}

func (b *recipeBox) UnmarshalJSON(data []byte) error {
	var arr [4]float64
	if err := json.Unmarshal(data, &arr); err != nil {
		return err
	}
	b.X, b.Y, b.W, b.H = arr[0], arr[1], arr[2], arr[3]
	return nil
}

type recipeSnapshot struct {
	Regions   map[string]*recipeBox `json:"regions"`
	DocScroll float64               `json:"docScroll"`
	DocView   float64               `json:"docView"`
	HeaderH   float64               `json:"headerH"`
	Token     string                `json:"token"`
	Cols      []bool                `json:"cols"`
}

func TestRecipeShapesKeepTheFrameGuarantees(t *testing.T) {
	site := app.NewApp("Frame recipes")
	for path, body := range recipePages(t) {
		site.RegisterScreen(app.NewScreen(path, app.NewStaticComponent(body)), nil)
	}
	host := uihost.New(site)
	fw := framework.NewApp()
	fw.Use(host.RouteMatchMiddleware())
	fw.Mount(host)
	mustNoErr(t, fw.InitPlugins())
	srv := httptest.NewServer(fw.Router())
	defer srv.Close()
	ctx := chromedptest.Context(t)
	snapshot := func(path string, width, height int64, sels []string, cols []string) recipeSnapshot {
		t.Helper()
		return recipeSnapshotAt(t, ctx, srv.URL, path, width, height, sels, cols)
	}
	t.Run("app-shell/viewport-scroll", func(t *testing.T) {
		cols := []string{`.fui-content-row__nav`, `.fui-content-row main`, `.fui-content-row__aside`}
		s := snapshot("/app-shell", 1280, 800, nil, cols)
		checkAppShellScroll(t, s)
	})
	for _, sz := range [][2]int64{{1280, 800}, {390, 844}} {
		w, h := sz[0], sz[1]
		t.Run(fmt.Sprintf("meridian/%d", w), func(t *testing.T) {
			brand := `header[role="banner"] a[href="/"]`
			heading := `#main-content main h1`
			s := snapshot("/meridian", w, h, []string{`#main-content main`, `footer[role="contentinfo"]`, brand, heading, `header[role="banner"]`}, nil)
			checkMeridianFrame(t, s, h, brand, heading)
		})
	}
}

func recipePages(t *testing.T) map[string]render.HTML {
	t.Helper()
	navCfg := ui.SidebarConfig{NavLabel: "Primary", DrawerTitle: "Acme Tracker", NativeMobile: true, SuppressDrawerTrigger: true, CurrentPath: "/inbox"}
	for i := 1; i <= 20; i++ {
		navCfg.Items = append(navCfg.Items, ui.SidebarItem{Label: fmt.Sprintf("Issue %d", i), Href: fmt.Sprintf("/inbox/%d", i)})
	}
	nav, err := component.SafeRenderCtx(context.Background(), ui.Sidebar(navCfg))
	fatalIf(t, err != nil, "sidebar render: %v", err)
	paras := make([]render.HTML, 30)
	for i := range paras {
		paras[i] = html.Paragraph(html.TextConfig{}, render.Text(fmt.Sprintf("Row %d: the quick brown fox jumps over the lazy dog.", i)))
	}
	appShellMain := html.Main(html.MainConfig{}, ui.Stack(ui.StackConfig{Gap: ui.GapMD}, paras...))
	toolbar := ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyBetween},
		ui.Breadcrumbs(ui.BreadcrumbsConfig{Label: "Trail"}, ui.Crumb{Text: "Inbox", Current: true}),
		ui.Toolbar(ui.ToolbarConfig{Plain: true, Label: "Actions", Groups: []ui.ToolbarGroup{{Children: []render.HTML{ui.Button(ui.ButtonConfig{Label: "New"})}}}}))
	asideItems := make([]render.HTML, 25)
	for i := range asideItems {
		asideItems[i] = html.Paragraph(html.TextConfig{}, render.Text(fmt.Sprintf("Activity %d", i)))
	}
	aside := ui.Stack(ui.StackConfig{Gap: ui.GapMD}, asideItems...)
	appShellHeader := ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyBetween}, html.Link(html.LinkConfig{Href: "/", Text: "Acme Tracker"}), ui.SidebarDrawerTrigger(navCfg))
	meridianHeader := ui.Container(ui.ContainerConfig{Width: ui.ContainerPage}, html.Link(html.LinkConfig{Href: "/", Text: "Meridian"}))
	meridianFooter := render.Text("Meridian")
	meridianMain := ui.Container(ui.ContainerConfig{As: "main", Width: ui.ContainerPage, Pad: ui.ContainerPadPage}, render.Join(html.Heading(html.HeadingConfig{Level: 1}, render.Text("Ship calm software")), html.Paragraph(html.TextConfig{}, render.Text("A short page."))))
	pages := map[string]render.HTML{
		"/app-shell": appShellRecipe(appShellHeader, nav, toolbar, aside, appShellMain),
		"/meridian":  meridianRecipe(meridianHeader, meridianMain, meridianFooter),
	}
	return pages
}

func recipeSnapshotJS(sels, cols []string) string {
	js := `(()=>{const q=s=>document.querySelector(s);const r=e=>{if(!e)return null;const b=e.getBoundingClientRect();return [b.x,b.y,b.width,b.height]};const out={regions:{`
	for i, s := range sels {
		if i > 0 {
			js += ","
		}
		js += fmt.Sprintf("%q:r(q(%q))", s, s)
	}
	js += `},docScroll:document.documentElement.scrollHeight,docView:document.documentElement.clientHeight,`
	js += `headerH:(()=>{const h=q('header[role="banner"]');return h?h.getBoundingClientRect().height:null})(),`
	js += `token:getComputedStyle(document.documentElement).getPropertyValue('--size-header-height').trim(),cols:[`
	for j, s := range cols {
		if j > 0 {
			js += ","
		}
		js += fmt.Sprintf(`(()=>{const e=q(%q);return e?e.scrollHeight>e.clientHeight:null})()`, s)
	}
	js += `]};return JSON.stringify(out)})()`
	return js
}

func recipeSnapshotAt(t *testing.T, ctx context.Context, base, path string, width, height int64, sels, cols []string) recipeSnapshot {
	t.Helper()
	js := recipeSnapshotJS(sels, cols)
	var raw string
	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(width, height), chromedp.Navigate(base+path), chromedp.Poll[chromedp.Void](`!!window.__gofastr`), chromedptest.EvalInto(js, &raw),
	); err != nil {
		t.Fatalf("chromedp (%s at %d): %v", path, width, err)
	}
	var snap recipeSnapshot
	if err := json.Unmarshal([]byte(raw), &snap); err != nil {
		t.Fatalf("snapshot decode (%s): %v", path, err)
	}
	return snap
}

func checkAppShellScroll(t *testing.T, s recipeSnapshot) {
	t.Helper()
	mustTrue(t, s.DocScroll <= s.DocView+1, "document should not scroll at 1280 (scrollHeight=%v clientHeight=%v)", s.DocScroll, s.DocView)
	for i, scrolls := range s.Cols {
		mustTrue(t, scrolls, "column %d should scroll on its own at 1280", i)
	}
}

func checkMeridianFrame(t *testing.T, s recipeSnapshot, h int64, brand, heading string) {
	t.Helper()
	foot := s.Regions[`footer[role="contentinfo"]`]
	fatalIf(t, foot == nil, "footer missing")
	mustTrue(t, foot.Y+foot.H >= float64(h)-1, "footer should sit at the viewport bottom, got bottom=%v (viewport %d)", foot.Y+foot.H, h)
	b, h1, hdr := s.Regions[brand], s.Regions[heading], s.Regions[`header[role="banner"]`]
	fatalIf(t, b == nil || h1 == nil || hdr == nil, "brand=%v h1=%v header=%v", b, h1, hdr)
	if d := h1.X - b.X; d > 1 || d < -1 {
		t.Errorf("main's content should start on the header brand's edge: h1 x=%v, brand x=%v", h1.X, b.X)
	}
	if gap := h1.Y - (hdr.Y + hdr.H); gap < 40 {
		t.Errorf("Pad should keep the first block at least 40px under the header, got %v", gap)
	}
}

func TestAsideReleasesEmptyOutlet(t *testing.T) {
	emptyOutlet := html.Div(html.DivConfig{ExtraAttrs: html.Attrs{"data-cui-outlet": "app#aside"}})
	site := app.NewApp("Aside release")
	site.RegisterScreen(app.NewScreen("/recipe", app.NewStaticComponent(
		meridianRecipe(render.Text("h"),
			ui.ContentRow(ui.ContentRowConfig{Aside: emptyOutlet, AsideLabel: "Context"}, html.Main(html.MainConfig{}, render.Text("m"))),
			render.Text("f")),
	)), nil)
	host := uihost.New(site)
	fw := framework.NewApp()
	fw.Use(host.RouteMatchMiddleware())
	fw.Mount(host)
	mustNoErr(t, fw.InitPlugins())
	srv := httptest.NewServer(fw.Router())
	defer srv.Close()
	ctx := chromedptest.Context(t)
	var display string
	chromedptest.MustDo(t, ctx,
		chromedp.EmulateViewport(1280, 800), chromedp.Navigate(srv.URL+"/recipe"), chromedp.Poll[chromedp.Void](`!!window.__gofastr`),
		chromedptest.EvalInto(`getComputedStyle(document.querySelector('aside[aria-label="Context"]')).display`, &display),
	)
	mustTrue(t, display == "none", "an aside holding only an empty outlet must release its column, got display=%q", display)
}

func TestRowUnderHeaderHasNoDeadScroll(t *testing.T) {
	nav, err := component.SafeRenderCtx(context.Background(), ui.Sidebar(ui.SidebarConfig{NavLabel: "Primary", Items: []ui.SidebarItem{{Label: "Inbox", Href: "/inbox"}}}))
	mustNoErr(t, err)
	site := app.NewApp("Row dead scroll")
	site.RegisterScreen(app.NewScreen("/row", app.NewStaticComponent(
		ui.Stack(ui.StackConfig{Screen: true, Gap: ui.GapNone},
			html.Header(html.HeaderConfig{Banner: true}, html.Link(html.LinkConfig{Href: "/", Text: "Acme"})),
			ui.ContentRow(ui.ContentRowConfig{Sidebar: nav}, html.Main(html.MainConfig{}, render.Text("short page"))),
			html.Footer(html.FooterConfig{ContentInfo: true}, render.Text("Acme")),
		),
	)), nil)
	host := uihost.New(site)
	fw := framework.NewApp()
	fw.Use(host.RouteMatchMiddleware())
	fw.Mount(host)
	mustNoErr(t, fw.InitPlugins())
	srv := httptest.NewServer(fw.Router())
	defer srv.Close()
	ctx := chromedptest.Context(t)
	var got struct{ Scroll, View, FooterTop, FooterBottom, NavBottom float64 }
	chromedptest.MustDo(t, ctx,
		chromedp.EmulateViewport(1280, 800), chromedp.Navigate(srv.URL+"/row"), chromedp.Poll[chromedp.Void](`!!window.__gofastr`),
		chromedptest.EvalInto(`(() => { const f = document.querySelector('footer[role="contentinfo"]').getBoundingClientRect(); const n = document.querySelector('.fui-content-row__nav').getBoundingClientRect(); return {Scroll: document.documentElement.scrollHeight, View: document.documentElement.clientHeight, FooterTop: f.top, FooterBottom: f.bottom, NavBottom: n.bottom}; })()`, &got),
	)
	mustTrue(t, got.Scroll <= got.View+1, "short page under a header must not scroll: scrollHeight=%v clientHeight=%v", got.Scroll, got.View)
	if d := got.FooterBottom - got.View; d < -1 || d > 1 {
		t.Errorf("footer should sit at the viewport bottom, got bottom=%v (viewport %v)", got.FooterBottom, got.View)
	}
	if d := got.NavBottom - got.FooterTop; d < -1 || d > 1 {
		t.Errorf("nav column should reach the footer, got nav bottom=%v footer top=%v", got.NavBottom, got.FooterTop)
	}
}

type swapScreen struct{}

func (swapScreen) Render() render.HTML {
	return ui.Responsive(ui.ResponsiveConfig{Below: ui.StackBelowLG}, render.Text("Desktop variant"), render.Text("Mobile variant"))
}

func TestResponsiveSheetLoadsAfterSoftNav(t *testing.T) {
	site := app.NewApp("Responsive nav")
	site.RegisterScreen(app.NewScreen("/", app.NewStaticComponent(ui.Link(ui.LinkConfig{Text: "Go", Href: "/swap", ID: "go"}))), nil)
	site.RegisterScreen(app.NewScreen("/swap", swapScreen{}), nil)
	host := uihost.New(site)
	fw := framework.NewApp()
	fw.Use(host.RouteMatchMiddleware())
	fw.Mount(host)
	mustNoErr(t, fw.InitPlugins())
	srv := httptest.NewServer(fw.Router())
	defer srv.Close()
	ctx := chromedptest.Context(t)
	var result string
	chromedptest.MustDo(t, ctx,
		chromedp.EmulateViewport(1280, 800), chromedp.Navigate(srv.URL+"/"), chromedp.Poll[chromedp.Void](`!!window.__gofastr`),
		chromedp.Evaluate[chromedp.Void](`window.__softNavMarker = 1`), chromedp.Click(chromedp.CSS(`#go`)), chromedp.WaitReady(chromedp.CSS(`.fui-responsive`)),
		chromedp.Poll[chromedp.Void](`(() => { const m = document.querySelector('.fui-responsive__mobile'); return m && getComputedStyle(m).display === 'none'; })()`, chromedp.WithPollingTimeout(3e9)),
		chromedptest.EvalInto(`(() => { if (window.__softNavMarker !== 1) return 'the navigation was a full reload'; const d = document.querySelector('.fui-responsive__desktop'); if (getComputedStyle(d).display === 'none') return 'desktop variant hidden at 1280'; return ''; })()`, &result),
	)
	if result != "" {
		t.Fatal(result)
	}
}

func TestTOCPhoneSheetInAside(t *testing.T) {
	items, sections := tocSections(6)
	toc := ui.TableOfContents(ui.TOCConfig{Items: items, Target: "main", Sticky: true, PhoneSheet: true})
	page := ui.Stack(ui.StackConfig{Screen: true, Gap: ui.GapNone},
		ui.ContentRow(ui.ContentRowConfig{Aside: render.Raw(`<div data-cui-outlet="probe#toc">`) + toc + render.Raw(`</div>`), AsideLabel: "On this page", PhoneAsideFlush: true}, html.Main(html.MainConfig{}, sections...)))
	check := tocPage(t, page, "phonesheet")
	t.Run("Desktop", func(t *testing.T) {
		check(t, 1280, `		const nav=q('[data-cui-comp="ui-toc"]'); if(getComputedStyle(q('.cui-sheet-pill')).display!=='none')return 'the pill shows on desktop'; scrollTo(0, 3000); await wait(200); const n=r(nav);
		if(n.height===0)return 'the list is not drawn'; if(n.top<0||n.top>200)return 'the list did not stick: top '+n.top;`)
	})
	t.Run("Phone", func(t *testing.T) {
		check(t, 390, `		const aside=q('.fui-content-row__aside'), pill=q('.cui-sheet-pill'); if(parseFloat(getComputedStyle(aside).borderTopWidth)!==0)return 'the stacked aside draws a rule';
		if(r(aside).height>1)return 'the stacked aside is '+r(aside).height+'px tall'; if(getComputedStyle(pill).display==='none')return 'no pill on a phone'; q('#s3').scrollIntoView(); await wait(400);
		const label=q('.cui-sheet-pill__label').textContent; if(label!=='Section 3')return 'pill names '+JSON.stringify(label)+', not the section in view'; pill.click(); await wait(400); const nav=q('[data-cui-comp="ui-toc"]');
		if(!q('.cui-phone-sheet__sheet').matches(':popover-open'))return 'the pill did not open the sheet'; if(getComputedStyle(nav).position!=='static')return 'the list stays sticky in the sheet';
		if(getComputedStyle(nav,'::before').display!=='none')return 'the list repeats its label under the sheet title'; if(!q('[data-cui-comp="ui-toc"] a[aria-current]'))return 'nothing marked in the sheet';`)
	})
}

func tocSections(n int) ([]ui.TOCItem, []render.HTML) {
	items := make([]ui.TOCItem, n)
	sections := make([]render.HTML, n)
	for i := range items {
		id := fmt.Sprintf("s%d", i)
		items[i] = ui.TOCItem{ID: id, Label: fmt.Sprintf("Section %d", i)}
		body := []render.HTML{html.Heading(html.HeadingConfig{Level: 2}, render.Text(items[i].Label))}
		for range 30 {
			body = append(body, html.Paragraph(html.TextConfig{}, render.Text("Body")))
		}
		sections[i] = html.Div(html.DivConfig{ID: id}, body...)
	}
	return items, sections
}

func TestTOCInOtherPopoverKeepsLabel(t *testing.T) {
	items := []ui.TOCItem{{ID: "a", Label: "A"}, {ID: "b", Label: "B"}}
	toc := ui.TableOfContents(ui.TOCConfig{Label: "In this file", Items: items, Sticky: true})
	page := render.Raw(`<div popover="manual" id="tools">`) + toc + render.Raw(`</div>`)
	check := tocPage(t, page, "")
	check(t, 1280, `
q('#tools').showPopover();
const nav=q('[data-cui-comp="ui-toc"]');
if(getComputedStyle(nav,'::before').display==='none')return 'the list lost its label in an unrelated popover';
if(getComputedStyle(nav).position!=='sticky')return 'the list lost its stickiness in an unrelated popover';
`)
}

func TestAnchoredRailFoldsOnPhone(t *testing.T) {
	items := make([]ui.RailItem, 4)
	sections := make([]render.HTML, 4)
	for i := range items {
		items[i] = ui.RailItem{Eyebrow: fmt.Sprintf("%02d", i), Text: fmt.Sprintf("Intent %d", i), Anchor: fmt.Sprintf("i%d", i), Count: 3}
		body := []render.HTML{}
		for range 30 {
			body = append(body, html.Paragraph(html.TextConfig{}, render.Text("Body")))
		}
		sections[i] = ui.Section(ui.SectionConfig{ID: items[i].Anchor, Heading: items[i].Text}, body...)
	}
	rail := ui.AnchoredRail(ui.AnchoredRailConfig{Label: "By intent", Items: items, ObserveSelector: "#sections", PhoneSheet: true})
	page := rail + html.Div(html.DivConfig{ID: "sections"}, sections...)
	check := tocPage(t, page, "phonesheet")
	check(t, 390, `
q('#i2').scrollIntoView(); await wait(400);
const label=q('.cui-sheet-pill__label').textContent;
if(label!=='Intent 2')return 'pill names '+JSON.stringify(label)+', not the intent in view';
q('.cui-sheet-pill').click(); await wait(400);
const aside=q('[data-cui-comp="ui-anchored-rail"]');
if(!q('.cui-phone-sheet__sheet').matches(':popover-open'))return 'the pill did not open the sheet';
if(getComputedStyle(aside).position!=='static')return 'the rail stays sticky in the sheet';
if(getComputedStyle(q('.fui-anchored-rail__label')).display!=='none')return 'the rail repeats its label under the sheet title';
`)
}

func TestAnchoredRailBarClearsSections(t *testing.T) {
	items := make([]ui.RailItem, 4)
	sections := make([]render.HTML, 4)
	for i := range items {
		items[i] = ui.RailItem{Text: fmt.Sprintf("Intent %d", i), Anchor: fmt.Sprintf("i%d", i)}
		body := []render.HTML{}
		for range 30 {
			body = append(body, html.Paragraph(html.TextConfig{}, render.Text("Body")))
		}
		sections[i] = ui.Section(ui.SectionConfig{ID: items[i].Anchor, Heading: items[i].Text}, body...)
	}
	rail := ui.AnchoredRail(ui.AnchoredRailConfig{Label: "On this page", Items: items, ObserveSelector: "#sections", PhoneSheet: true, PhoneSheetTop: true})
	page := rail + html.Div(html.DivConfig{ID: "sections"}, sections...)
	check := tocPage(t, page, "phonesheet")
	check(t, 390, `		const bar=q('.cui-sheet-pill--bar'); bar.click(); await wait(400); q('.cui-phone-sheet__sheet a[href="#i2"]').click(); await wait(600); const b=r(bar), s=r(q('#i2'));
		if(Math.round(b.top)!==0)return 'the bar is not pinned: top '+b.top; if(s.top<b.bottom-1)return 'section top '+s.top+' sits under the bar (bottom '+b.bottom+')'; const label=q('.cui-sheet-pill__label').textContent;
		if(label!=='Intent 2')return 'the bar names '+JSON.stringify(label)+', not the section below it';`)
}

func TestBarSheetHangsBeforeScroll(t *testing.T) {
	items := []ui.RailItem{{Text: "Intent 0", Anchor: "i0"}, {Text: "Intent 1", Anchor: "i1"}}
	sections := []render.HTML{
		ui.Section(ui.SectionConfig{ID: "i0", Heading: "Intent 0"}, html.Paragraph(html.TextConfig{}, render.Text("Body"))),
		ui.Section(ui.SectionConfig{ID: "i1", Heading: "Intent 1"}, html.Paragraph(html.TextConfig{}, render.Text("Body"))),
	}
	rail := ui.AnchoredRail(ui.AnchoredRailConfig{Label: "On this page", Items: items, ObserveSelector: "#sections", PhoneSheet: true, PhoneSheetTop: true})
	intro := make([]render.HTML, 8)
	for i := range intro {
		intro[i] = html.Paragraph(html.TextConfig{}, render.Text("Intro"))
	}
	page := html.Div(html.DivConfig{}, intro...) + rail + html.Div(html.DivConfig{ID: "sections"}, sections...)
	check := tocPage(t, page, "phonesheet")
	check(t, 390, `		const bar=q('.cui-sheet-pill--bar'), sheet=q('.cui-phone-sheet__sheet'); const b=r(bar); if(b.top<100)return 'fixture: the bar should start in flow, top '+b.top; bar.click(); await wait(400);
		if(!sheet.matches(':popover-open'))return 'the bar did not open the sheet'; const s=r(sheet); if(Math.abs(s.top-b.bottom)>1)return 'the sheet hangs at '+s.top+', the bar ends at '+b.bottom;
		const dim=parseFloat(getComputedStyle(sheet,'::backdrop').insetBlockStart); if(Math.abs(dim-b.bottom)>1)return 'the dim starts at '+dim+', the bar ends at '+b.bottom;`)
}

func TestTOCBarInAsidePinsOnPhone(t *testing.T) {
	items, sections := tocSections(4)
	toc := ui.TableOfContents(ui.TOCConfig{Items: items, Target: "main", Sticky: true, PhoneSheet: true, PhoneSheetTop: true})
	page := ui.Stack(ui.StackConfig{Screen: true, Gap: ui.GapNone},
		ui.ContentRow(ui.ContentRowConfig{Aside: render.Raw(`<div data-cui-outlet="probe#toc">`) + toc + render.Raw(`</div>`), AsideLabel: "On this page"}, html.Main(html.MainConfig{}, sections...)))
	check := tocPage(t, page, "phonesheet")
	t.Run("Phone", func(t *testing.T) {
		check(t, 390, `		const bar=q('.cui-sheet-pill--bar'), main=q('main'), aside=q('.fui-content-row__aside'); if(r(bar).top>r(main).top)return 'the bar trails the article: bar '+r(bar).top+', main '+r(main).top;
		if(parseFloat(getComputedStyle(aside).borderTopWidth)!==0)return 'the stacked aside draws a rule'; for(const y of [1500, 3500, document.documentElement.scrollHeight]){ scrollTo(0, y); await wait(200);
		if(Math.round(r(bar).top)!==0)return 'at scroll '+y+' the bar is not pinned: top '+r(bar).top; } bar.click(); await wait(400); const s=r(q('.cui-phone-sheet__sheet'));
		if(Math.abs(s.top-r(bar).bottom)>1)return 'the sheet hangs at '+s.top+', the bar ends at '+r(bar).bottom;`)
	})
	t.Run("Desktop", func(t *testing.T) {
		check(t, 1280, `		const main=q('main'), aside=q('.fui-content-row__aside');
		if(Math.abs(r(aside).top-r(main).top)>1||r(aside).left<r(main).left+100)return 'the aside left the side column: aside '+JSON.stringify(r(aside))+', main '+JSON.stringify(r(main));`)
	})
}

func tocPage(t *testing.T, page render.HTML, module string) func(t *testing.T, width int64, js string) {
	t.Helper()
	site := app.NewApp("TOC")
	site.RegisterScreen(app.NewScreen("/", app.NewStaticComponent(page)), nil)
	host := uihost.New(site)
	fw := framework.NewApp()
	fw.Use(host.RouteMatchMiddleware())
	fw.Mount(host)
	mustNoErr(t, fw.InitPlugins())
	srv := httptest.NewServer(fw.Router())
	t.Cleanup(srv.Close)
	ctx := chromedptest.Context(t)
	ready := `true`
	if module != "" {
		ready = `!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules.` + module + `)`
	}
	return func(t *testing.T, width int64, js string) {
		t.Helper()
		var result string
		chromedptest.MustDo(t, ctx, chromedp.EmulateViewport(width, 800), chromedp.Navigate(srv.URL+"/"),
			chromedp.Poll[chromedp.Void](ready),
			chromedptest.EvalInto(`(async()=>{const q=s=>document.querySelector(s), r=e=>e.getBoundingClientRect(), wait=ms=>new Promise(f=>setTimeout(f,ms));`+js+`;return ""})()`,
				&result, chromedp.EvalAwaitPromise))
		if result != "" {
			t.Fatal(result)
		}
	}
}

type workspaceItem struct{}

func (*workspaceItem) Render() render.HTML { return render.Text("Item detail") }

type workspaceContext struct{}

func (*workspaceContext) Render() render.HTML {
	return ui.Card(ui.CardConfig{Heading: "Context"}, ui.DetailList(ui.DetailListConfig{
		Items: []ui.DetailItem{{Label: "Team", Value: ui.AvatarGroup(ui.AvatarGroupConfig{
			Avatars: []ui.AvatarConfig{{Name: "Ada", Size: ui.AvatarSm}, {Name: "Grace", Size: ui.AvatarSm}, {Name: "Alan", Size: ui.AvatarSm}, {Name: "Barbara", Size: ui.AvatarSm}, {Name: "Edsger", Size: ui.AvatarSm}, {Name: "Frances", Size: ui.AvatarSm}},
			Max:     6, ShowNames: true,
		})}},
	}))
}

func TestWorkspaceKeptListAndEmptyAside(t *testing.T) {
	site := app.NewApp("Workspace")
	aside := app.NewOutlet("context")
	shell := app.NewLayout("workspace", app.LayoutSpec{Outlets: []*app.Outlet{aside}}, func(_ context.Context, l *app.LayoutTree) render.HTML {
		return ui.Stack(ui.StackConfig{Screen: true, Gap: ui.GapNone},
			ui.ContentRow(ui.ContentRowConfig{Aside: l.Place(aside), AsideLabel: "Activity", Toolbar: ui.Toolbar(ui.ToolbarConfig{Label: "Actions", Groups: []ui.ToolbarGroup{{Children: []render.HTML{html.Link(html.LinkConfig{Href: "/items/empty", Text: "Empty"}), html.Link(html.LinkConfig{Href: "/items/full", Text: "Full"})}}}})}, l.Primary()))
	})
	site.SetDefaultLayout(shell)
	layer := app.NewLayout("items", app.LayoutSpec{}, func(_ context.Context, l *app.LayoutTree) render.HTML {
		rows := make([]render.HTML, 80)
		for i := range rows {
			rows[i] = html.Paragraph(html.TextConfig{}, render.Text(fmt.Sprintf("Item %d", i)))
		}
		return ui.ListDetail(ui.ListDetailConfig{List: render.Join(rows...), ListLabel: "Items", Detail: l.Primary()})
	})
	group := app.NewScreenGroup("/items", layer)
	group.Screen(app.NewScreen("/items/full", &workspaceItem{}).Fill(aside, &workspaceContext{}), nil)
	group.Screen(app.NewScreen("/items/empty", &workspaceItem{}), nil)
	site.Router.ScreenGroup(group)
	host := uihost.New(site)
	fw := framework.NewApp()
	fw.Use(host.RouteMatchMiddleware())
	fw.Mount(host)
	mustNoErr(t, fw.InitPlugins())
	srv := httptest.NewServer(fw.Router())
	defer srv.Close()
	ctx := chromedptest.Context(t)
	var before, after float64
	var contextFits bool
	chromedptest.MustDo(t, ctx, chromedp.EmulateViewport(1280, 800), chromedp.Navigate(srv.URL+"/items/full"), chromedp.Poll[chromedp.Void](`!!window.__gofastr`), chromedptest.EvalInto(`document.querySelector('.fui-content-row__aside').getBoundingClientRect().width`, &before), chromedptest.EvalInto(`(()=>{const aside=document.querySelector('.fui-content-row__aside'), group=aside.querySelector('[data-cui-comp="ui-avatar-group"]');return group.getBoundingClientRect().right<=aside.getBoundingClientRect().right})()`, &contextFits), chromedp.Evaluate[chromedp.Void](`window.keptList=document.querySelector('.fui-list-detail__list');keptList.scrollTop=200`), chromedp.Click(`a[href="/items/empty"]`), chromedp.Poll[chromedp.Void](`location.pathname === '/items/empty' && document.querySelector('.fui-content-row__aside > [data-cui-outlet]').textContent === ''`), chromedptest.EvalInto(`document.querySelector('.fui-content-row__aside').getBoundingClientRect().width`, &after))
	fatalIf(t, !contextFits, "context values are clipped inside the narrow desktop aside")
	fatalIf(t, before <= 0 || after != 0, "aside width %v -> %v, want visible -> zero", before, after)
	var kept bool
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`keptList===document.querySelector('.fui-list-detail__list') && keptList.scrollTop===200`, &kept))
	fatalIf(t, !kept, "list node or scroll lost across detail navigation")
	chromedptest.MustDo(t, ctx, chromedp.Click(`a[href="/items/full"]`), chromedp.Poll[chromedp.Void](`location.pathname === '/items/full' && !!document.querySelector('.fui-content-row__aside [data-cui-comp="ui-avatar-group"]')`), chromedptest.EvalInto(`document.querySelector('.fui-content-row__aside').getBoundingClientRect().width`, &after))
	fatalIf(t, after != before, "refilled aside width %v, want %v", after, before)
	var stacks bool
	chromedptest.MustDo(t, ctx, chromedp.EmulateViewport(390, 844), chromedptest.EvalInto(`		(() => { const list = document.querySelector('.fui-list-detail__list').getBoundingClientRect(); const detail = document.querySelector('.fui-list-detail__detail').getBoundingClientRect();
		const aside = document.querySelector('.fui-content-row__aside').getBoundingClientRect(); return detail.top >= list.bottom && aside.top >= detail.bottom && document.documentElement.scrollWidth === 390; })()`, &stacks))
	fatalIf(t, !stacks, "phone panes overflow or do not stack in document order")
}
