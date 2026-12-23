package devtoolscmd

import (
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

func devtoolsPage() string {
	return page("GoFastr DevTools", "", "", "devtools.js")
}

func panelPage() string {
	t := theme.Default(theme.Overrides{Components: theme.ComponentOptions{Density: theme.Compact}})
	body := panelBody()
	return page("GoFastr", uihost.New(app.NewApp("gofastr-devtools")).AppCSSFor(t)+ui.ComponentCSS(body, t), body, "page.js", "panel.js")
}

func page(title, css string, body render.HTML, scripts ...string) string {
	head := []render.HTML{
		render.VoidTag("meta", map[string]string{"charset": "utf-8"}),
		render.Tag("title", nil, render.Text(title)),
	}
	if css != "" {
		head = append(head, render.Tag("style", nil, render.HTML(css)))
	}
	parts := []render.HTML{body}
	for _, src := range scripts {
		parts = append(parts, render.Tag("script", map[string]string{"src": src}))
	}
	return "<!doctype html>" + string(render.Tag("html", map[string]string{"lang": "en"},
		render.Tag("head", nil, head...),
		render.Tag("body", nil, parts...),
	)) + "\n"
}

func panelBody() render.HTML {
	absent := render.Tag("div", map[string]string{"id": "absent"}, ui.EmptyState(ui.EmptyStateConfig{
		Title:       "This page does not run GoFastr",
		Description: "Open a page of a GoFastr app in this tab. A static page without the runtime shows nothing here.",
	}))
	present := render.Tag("div", map[string]string{"id": "present", "hidden": ""},
		ui.Stack(ui.StackConfig{Gap: ui.GapLG},
			ui.TabNav(ui.TabNavConfig{Label: "GoFastr", Items: []ui.TabNavItem{
				{Text: "Page", Href: "#page", Current: true},
				{Text: "Signals", Href: "#signals"},
				{Text: "Requests", Href: "#requests"},
				{Text: "Events", Href: "#events"},
				{Text: "Logs", Href: "#logs"},
				{Text: "Server", Href: "#server"},
			}}),
			pageView(), signalsView(), requestsView(), eventsView(), logsView(), serverView(),
		))
	return render.Join(
		html.Main(html.MainConfig{}, ui.Box(ui.BoxConfig{Pad: ui.BoxPadMD}, absent, present)),
		badgeSamples(),
	)
}

// badgeSamples holds one badge of each tone for panel.js to copy, hidden
// and not in a <template>, whose components ui.ComponentCSS leaves out.
func badgeSamples() render.HTML {
	tones := []ui.StatusVariant{ui.StatusSuccess, ui.StatusWarning, ui.StatusDanger, ui.StatusInfo, ui.StatusNeutral}
	out := make([]render.HTML, len(tones))
	for i, tone := range tones {
		out[i] = ui.StatusBadge(ui.StatusBadgeConfig{ID: "badge-" + string(tone), Label: string(tone), Variant: tone})
	}
	return render.Tag("div", map[string]string{"hidden": ""}, out...)
}

func pageView() render.HTML {
	return view("page", "Page",
		ui.DetailList(ui.DetailListConfig{Inline: true, Items: []ui.DetailItem{
			{Label: "Path", Value: value("page-path")},
			{Label: "Push stream", Value: value("page-stream")},
			{Label: "Server", Value: value("page-dev")},
			{Label: "Runtime modules", Value: value("page-modules")},
		}}),
		table("regions", "Islands, polls, widgets and components", "Nothing the runtime drives is on this page.",
			ui.Column{Key: "kind", Header: "Kind", Fit: true, Phone: ui.PhoneLead},
			ui.Column{Key: "name", Header: "Name", Wrap: true, Phone: ui.PhoneTitle},
			ui.Column{Key: "detail", Header: "Detail", Wrap: true, Phone: ui.PhoneDetail},
			ui.Column{Key: "element", Header: "Element", Wrap: true, Phone: ui.PhoneSubtitle},
			ui.Column{Key: "inspect", Header: "", Fit: true, Phone: ui.PhoneEnd},
		))
}

func signalsView() render.HTML {
	return view("signals", "Signals", table("signals", "Signals", "This page has no signals.",
		ui.Column{Key: "name", Header: "Name", Fit: true, Phone: ui.PhoneTitle},
		ui.Column{Key: "value", Header: "Value", Wrap: true, Phone: ui.PhoneSubtitle},
		ui.Column{Key: "scope", Header: "Scope", Fit: true, Phone: ui.PhoneDetail},
		ui.Column{Key: "bound", Header: "Elements", Fit: true, Align: "end"},
		ui.Column{Key: "trust", Header: "", Fit: true, Phone: ui.PhoneEnd},
	))
}

func requestsView() render.HTML {
	return view("requests", "Requests", ui.Cluster(ui.ClusterConfig{}, button("clear-requests", "Clear")),
		table("requests", "Requests", "No requests yet. Requests made before DevTools opened are missing.",
			ui.Column{Key: "time", Header: "Time", Fit: true, Phone: ui.PhoneDetail},
			ui.Column{Key: "kind", Header: "Kind", Fit: true, Phone: ui.PhoneMeta},
			ui.Column{Key: "call", Header: "Request", Wrap: true, Phone: ui.PhoneTitle},
			ui.Column{Key: "status", Header: "Status", Fit: true, Phone: ui.PhoneEnd},
			ui.Column{Key: "took", Header: "Took", Fit: true, Align: "end"},
			ui.Column{Key: "asked", Header: "X-Gofastr answer headers", Wrap: true, Phone: ui.PhoneSubtitle},
		))
}

func eventsView() render.HTML {
	return view("events", "Events", ui.Cluster(ui.ClusterConfig{}, button("clear-events", "Clear")),
		table("events", "Events", "No events yet.",
			ui.Column{Key: "time", Header: "Time", Fit: true, Phone: ui.PhoneDetail},
			ui.Column{Key: "kind", Header: "Event", Fit: true, Phone: ui.PhoneTitle},
			ui.Column{Key: "detail", Header: "Detail", Wrap: true, Phone: ui.PhoneSubtitle},
		))
}

func logsView() render.HTML {
	absent := render.Tag("div", map[string]string{"id": "logs-absent", "hidden": ""}, ui.EmptyState(ui.EmptyStateConfig{
		Title:       "The server gives out no log lines",
		Description: "Run the app with gofastr dev on this machine. The lines come from battery/log: app.RegisterPlugin(log.New(log.Config{})).",
	}))
	present := render.Tag("div", map[string]string{"id": "logs-present", "hidden": ""}, ui.Stack(ui.StackConfig{Gap: ui.GapLG},
		ui.Cluster(ui.ClusterConfig{}, button("clear-logs", "Clear"), button("ask-logs", "Refresh"), value("logs-state")),
		table("logs", "Server log", "No log lines yet.",
			ui.Column{Key: "time", Header: "Time", Fit: true, Phone: ui.PhoneDetail},
			ui.Column{Key: "level", Header: "Level", Fit: true, Phone: ui.PhoneLead},
			ui.Column{Key: "line", Header: "Line", Wrap: true, Phone: ui.PhoneTitle},
		),
	))
	return view("logs", "Logs", absent, present)
}

func serverView() render.HTML {
	absent := render.Tag("div", map[string]string{"id": "server-absent"}, ui.EmptyState(ui.EmptyStateConfig{
		Title:       "The server's tools do not answer",
		Description: "Run the app with gofastr dev on this machine to see its pages here.",
	}))
	present := render.Tag("div", map[string]string{"id": "server-present", "hidden": ""}, ui.Stack(ui.StackConfig{Gap: ui.GapLG},
		ui.DetailList(ui.DetailListConfig{Inline: true, Items: []ui.DetailItem{
			{Label: "This page", Value: value("server-screen")},
			{Label: "Source", Value: value("server-source")},
			{Label: "Build", Value: value("server-build")},
		}}),
		table("pages", "Pages", "The app registers no pages.",
			ui.Column{Key: "path", Header: "Path", Wrap: true, Phone: ui.PhoneTitle},
			ui.Column{Key: "type", Header: "Screen", Wrap: true, Phone: ui.PhoneDetail},
			ui.Column{Key: "source", Header: "Source", Wrap: true, Phone: ui.PhoneSubtitle},
			ui.Column{Key: "policies", Header: "Policies", Fit: true, Align: "end"},
		),
	))
	return view("server", "Server", ui.Cluster(ui.ClusterConfig{}, button("ask-server", "Refresh")), absent, present)
}

func view(id, label string, children ...render.HTML) render.HTML {
	attrs := map[string]string{"aria-label": label, "data-view": id}
	if id != "page" {
		attrs["hidden"] = ""
	}
	return render.Tag("section", attrs, ui.Stack(ui.StackConfig{Gap: ui.GapLG}, children...))
}

func button(id, label string) render.HTML {
	return ui.Button(ui.ButtonConfig{ID: id, Label: label, Variant: ui.ButtonSecondary, Size: ui.ButtonSizeSmall})
}

func value(id string) render.HTML {
	return render.Tag("span", map[string]string{"id": id})
}

// table is a kit table with the one row panel.js copies for each value, and
// the empty state it shows for none. A value that can be long goes in the
// title or subtitle slot, the ones that give way in a docked panel.
func table(id, caption, empty string, columns ...ui.Column) render.HTML {
	cells := make(map[string]render.HTML, len(columns))
	for _, c := range columns {
		cells[c.Key] = cell(c.Key)
	}
	return render.Join(
		render.Tag("div", map[string]string{"data-table": id, "hidden": ""},
			ui.DataTableRows(ui.DataTableConfig{Caption: caption, Responsive: ui.ResponsiveRows}, columns, []ui.Row{{Cells: cells}})),
		render.Tag("div", map[string]string{"id": id + "-empty"}, ui.EmptyState(ui.EmptyStateConfig{Title: empty, Compact: true})),
	)
}

func cell(key string) render.HTML {
	switch key {
	case "inspect":
		return ui.Button(ui.ButtonConfig{Label: "Inspect", Variant: ui.ButtonSecondary, Size: ui.ButtonSizeSmall})
	case "value", "call", "element":
		return render.Tag("span", map[string]string{"data-field": key}, ui.InlineCode(key))
	}
	return render.Tag("span", map[string]string{"data-field": key})
}
