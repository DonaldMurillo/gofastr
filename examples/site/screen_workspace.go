package main

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

const wsPaneParam = "pane"

type wsTicket struct {
	ID, Subject, Requester, Priority, Body, CustomerID, StatusLabel string
	Status                                                          ui.StatusVariant
}

type wsCustomer struct{ ID, Name, Plan, Note, OpenTickets string }

var wsTickets = []wsTicket{
	{"4021", "SSO login loops back to sign-in", "dana@northwind.io", "High", "After the Okta redirect the app bounces straight back to /login. Started this morning; other SSO tenants are unaffected. Suspecting the Sec-Fetch-Site cookie guard.", "north", "Open", ui.StatusDanger},
	{"4019", "CSV export truncates at 10k rows", "sam@acme.test", "Normal", "The invoices export stops at exactly 10,000 rows with no error. Likely a default page cap on the cursor stream.", "acme", "Pending", ui.StatusWarning},
	{"4008", "Webhook retries fire twice", "lee@globex.co", "Normal", "Downstream sees two deliveries per event during a redeploy. Reads like an at-least-once outbox with a consumer that isn't idempotent yet.", "globex", "Pending", ui.StatusWarning},
	{"3990", "Dark-mode chart labels unreadable", "dana@northwind.io", "Low", "Axis labels render near-black on the dark surface. A token wired to the wrong --color-* variable, most likely.", "north", "Triaged", ui.StatusInfo},
	{"3971", "Add SAML group → role mapping", "sam@acme.test", "Low", "Feature request to map IdP groups onto app roles at login. Shipped in the last release; keeping open until the customer confirms.", "acme", "Shipped", ui.StatusSuccess},
}

var wsCustomers = map[string]wsCustomer{
	"north":  {"north", "Northwind Trading", "Enterprise", "SSO via Okta. Renewal in 3 months. Treat auth issues as priority.", "2 open tickets"},
	"acme":   {"acme", "Acme Corp", "Growth", "Heavy export/API user. Sensitive to data-completeness bugs.", "2 open tickets"},
	"globex": {"globex", "Globex", "Growth", "Runs its own webhook consumers; cares about delivery semantics.", "1 open ticket"},
}

func wsTicketByID(id string) (wsTicket, bool) {
	for _, t := range wsTickets {
		if t.ID == id {
			return t, true
		}
	}
	return wsTicket{}, false
}

type WorkspaceScreen struct{ component.ContextOnly }

func (*WorkspaceScreen) ScreenTitle(context.Context) string { return "Workspace example" }
func (*WorkspaceScreen) ScreenDescription(context.Context) string {
	return "A full-page master-detail workspace built on ui.PaneHost. Click a ticket to load its detail into a pane, no navigation."
}
func (*WorkspaceScreen) ScreenType() app.ScreenType { return app.ScreenPage }

func (*WorkspaceScreen) RenderCtx(ctx context.Context) render.HTML {
	slot, key, linked := ui.PaneDeepLink(app.QueryFromContext(ctx), wsPaneParam)
	openTicket, ticketLinked := wsTicket{}, false
	if linked && slot == "secondary" {
		openTicket, ticketLinked = wsTicketByID(key)
	}

	rows := make([]render.HTML, len(wsTickets))
	for i, t := range wsTickets {
		action := interactive.Get("/__site/workspace/ticket?id=" + t.ID).OnSuccess(interactive.SetSignal("ws-ticket"))
		open := interactive.PaneKey(ui.Button(ui.ButtonConfig{
			Label: "#" + t.ID + " " + t.Subject, AriaLabel: "Open ticket " + t.ID + ": " + t.Subject, Variant: ui.ButtonGhost,
			ExtraAttrs: html.MergeAttrs(html.Attrs{"data-hui-pane-open-control": "secondary"}, action.Attrs()),
		}), t.ID)
		rows[i] = ui.Card(ui.CardConfig{Variant: ui.CardRow},
			ui.Cluster(ui.ClusterConfig{Align: ui.AlignCenter, Gap: ui.GapSM}, ui.StatusBadge(ui.StatusBadgeConfig{Label: t.StatusLabel, Variant: t.Status}), open))
	}
	primary := ui.Stack(ui.StackConfig{Gap: ui.GapSM}, html.Heading(html.HeadingConfig{Level: 2}, render.Text("Support queue")), ui.Stack(ui.StackConfig{Gap: ui.GapXS}, rows...))

	ticketRegion := ui.EmptyState(ui.EmptyStateConfig{Title: "Select a ticket", Description: "Choose a row on the left to load its detail here.", HeadingLevel: 3})
	if ticketLinked {
		ticketRegion = renderTicketDetail(openTicket)
	}
	secondary := ui.Stack(ui.StackConfig{}, paneHeader("Ticket", "secondary"), interactive.BindHTML(render.Tag("div", nil, ticketRegion), "ws-ticket"))
	tertiary := ui.Stack(ui.StackConfig{}, paneHeader("Customer", "tertiary"),
		interactive.BindHTML(render.Tag("div", nil, ui.EmptyState(ui.EmptyStateConfig{Title: "No customer open", Description: "Open a ticket, then choose “View customer”.", HeadingLevel: 3})), "ws-customer"))

	return ui.Stack(ui.StackConfig{Gap: ui.GapLG},
		ui.PageHeader(ui.PageHeaderConfig{
			Eyebrow:  "Example · Pane host",
			Title:    "Support workspace",
			Subtitle: "A master-detail layout on ui.PaneHost. Clicking a ticket loads its detail into the pane beside the list via an RPC without page navigation, and “View customer” fills a third pane the same way. Narrow the window to see the pane become an overlay drawer.",
		}),
		ui.PaneHost(ui.PaneHostConfig{
			Ctx: ctx, ID: "workspace", Primary: primary, Secondary: secondary, Tertiary: tertiary,
			SecondaryLabel: "Ticket detail", TertiaryLabel: "Customer detail", DeepLinkParam: wsPaneParam, SecondaryOpen: ticketLinked,
		}),
	)
}

func paneHeader(title, pane string) render.HTML {
	return ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyBetween, Align: ui.AlignCenter},
		html.Heading(html.HeadingConfig{Level: 2}, render.Text(title)),
		interactive.ClosePaneOnClick(ui.Button(ui.ButtonConfig{Label: "Close", Variant: ui.ButtonGhost}), pane),
	)
}

func renderTicketDetail(t wsTicket) render.HTML {
	return ui.Stack(ui.StackConfig{},
		html.Heading(html.HeadingConfig{Level: 3}, render.Text(t.Subject)),
		ui.DetailList(ui.DetailListConfig{Inline: true, Items: []ui.DetailItem{
			{Label: "Ticket", Value: render.Text("#" + t.ID)},
			{Label: "Status", Value: ui.StatusBadge(ui.StatusBadgeConfig{Label: t.StatusLabel, Variant: t.Status})},
			{Label: "Priority", Value: render.Text(t.Priority)},
			{Label: "Requester", Value: render.Text(t.Requester)},
			{Label: "Customer", Value: render.Text(wsCustomers[t.CustomerID].Name)},
		}}),
		html.Paragraph(html.TextConfig{}, render.Text(t.Body)),
		ui.Cluster(ui.ClusterConfig{}, ui.Button(ui.ButtonConfig{
			Label: "View customer", Variant: ui.ButtonSecondary,
			ExtraAttrs: html.MergeAttrs(html.Attrs{"data-hui-pane-open-control": "tertiary"},
				interactive.Get("/__site/workspace/customer?id="+t.CustomerID).OnSuccess(interactive.SetSignal("ws-customer")).Attrs()),
		})),
	)
}

func renderCustomerDetail(c wsCustomer) render.HTML {
	return ui.Stack(ui.StackConfig{},
		html.Heading(html.HeadingConfig{Level: 3}, render.Text(c.Name)),
		ui.DetailList(ui.DetailListConfig{Inline: true, Items: []ui.DetailItem{{Label: "Plan", Value: render.Text(c.Plan)}, {Label: "Activity", Value: render.Text(c.OpenTickets)}}}),
		html.Paragraph(html.TextConfig{}, render.Text(c.Note)),
	)
}
