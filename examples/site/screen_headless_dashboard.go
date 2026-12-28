package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/bodylimit"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func dashboardRoutePath(segment string) string { return "/examples/headless/" + segment + "/dashboard" }

type dashboardSettingsState struct {
	Errors ui.FieldErrors
	Done   bool
}

type dashboardSettingsOutcome string

const (
	dashboardSettingsOK            dashboardSettingsOutcome = "ok"
	dashboardSettingsInvalidName   dashboardSettingsOutcome = "invalid-name"
	dashboardSettingsShortPassword dashboardSettingsOutcome = "short-password"
	dashboardSettingsMissingHook   dashboardSettingsOutcome = "missing-hook"
	dashboardSettingsBadHook       dashboardSettingsOutcome = "bad-hook"
	dashboardSettingsPath                                   = "/__site/headless/settings"
	dashboardSettingsSignal                                 = "hd-settings"
	dashboardInvoicesSignal                                 = "hd-invoices"
)

func dashboardValidate(form url.Values) (dashboardSettingsOutcome, ui.FieldErrors) {
	errs := ui.FieldErrors{}
	if strings.TrimSpace(form.Get("display")) == "" {
		errs["display"] = "A display name is required."
	}
	if pw := form.Get("password"); pw != "" && len(pw) < 8 {
		errs["password"] = "A new password needs at least 8 characters."
	}
	if form.Get("notify") == "webhook" {
		hook := strings.TrimSpace(form.Get("webhook"))
		switch {
		case hook == "":
			errs["webhook"] = "A webhook endpoint is required when notifications are webhook."
		case !strings.HasPrefix(hook, "/"):
			errs["webhook"] = "The webhook endpoint must be a path on this origin."
		}
	}
	if len(errs) == 0 {
		return dashboardSettingsOK, nil
	}
	switch {
	case errs["display"] != "":
		return dashboardSettingsInvalidName, errs
	case errs["password"] != "":
		return dashboardSettingsShortPassword, errs
	case errs["webhook"] == "A webhook endpoint is required when notifications are webhook.":
		return dashboardSettingsMissingHook, errs
	default:
		return dashboardSettingsBadHook, errs
	}
}

func renderDashboardSettings(ctx context.Context, r landingRoute, state dashboardSettingsState) render.HTML {
	if state.Done {
		return ui.Callout(ui.CalloutConfig{Variant: ui.StatusSuccess, ID: "hd-settings-done", Title: "Settings saved"},
			render.Text("This demo persists nothing: the round trip — validation, focus transfer, the announcement — is the point. Reload for the form again."))
	}
	return ui.Form(ui.FormConfig{
		Action: dashboardSettingsPath, Method: "POST", ID: "hd-settings", SubmitLabel: "Save settings",
		Errors:      state.Errors,
		FieldIDs:    map[string]string{"display": "hd-display", "password": "hd-password", "webhook": "hd-webhook"},
		FieldLabels: map[string]string{"display": "Display name", "password": "New password", "webhook": "Webhook endpoint"},
		FieldOrder:  []string{"display", "password", "webhook"}, NoValidate: true,
		ExtraAttrs: interactive.Post(dashboardSettingsPath).OnSuccess(interactive.SetSignal(dashboardSettingsSignal)).Attrs(),
	},
		ui.TextField(ui.TextFieldConfig{
			Name: "display", Label: "Display name", ID: "hd-display", Required: true, AutoComplete: "nickname",
			Help: "Server-validated on both paths: the island answers the region, the no-script POST redirects back.", Error: state.Errors["display"],
		}),
		ui.FormField(ui.FormFieldConfig{
			Label: "New password", For: "hd-password", Help: "Leave blank to keep the current one. Eight characters minimum when set.",
			Input: func(c headless.FieldControl) render.HTML {
				return ui.PasswordInput(ui.PasswordInputConfig{Name: "password", Autocomplete: "new-password", Field: c})
			},
		}),
		ui.FormField(ui.FormFieldConfig{
			Label: "Avatar", For: "hd-avatar",
			Help: "The drop zone is a label for the input: the whole target opens the picker with no script. Chosen names are listed and announced.",
			Input: func(c headless.FieldControl) render.HTML {
				return ui.FileUpload(ui.FileUploadConfig{Name: "avatar", ID: c.ID, Label: "Drop an image here, or", Accept: "image/*", MaxSizeMB: 2, Ctx: ctx})
			},
		}),
		ui.RadioGroup(ui.RadioGroupConfig{
			Legend: "Notifications", Name: "notify",
			Options: []ui.RadioGroupOption{{Label: "None", Value: "none", Checked: true}, {Label: "Email digest", Value: "email"}, {Label: "Webhook", Value: "webhook"}},
		}),
		ui.ConditionalField(ui.ConditionalFieldConfig{
			WhenName: "notify", WhenValue: "webhook",
			Children: []render.HTML{
				ui.TextField(ui.TextFieldConfig{
					Name: "webhook", Label: "Webhook endpoint", ID: "hd-webhook", Placeholder: "/hooks/deploy-events",
					Help: "A path on this origin; the demo validates shape only.", Error: state.Errors["webhook"],
				}),
				ui.Checkbox(ui.ToggleConfig{Name: "retries", Label: "Retry failed deliveries", Value: "on", ID: "hd-retries"}),
				ui.ConditionalField(ui.ConditionalFieldConfig{
					WhenName: "retries", WhenValue: "on",
					Children: []render.HTML{
						ui.NumberField(ui.NumberFieldConfig{Name: "retry-count", Label: "Retry count", ID: "hd-retry-count", Help: "Attempts before the delivery is dropped."}),
					},
				}),
			},
		}),
		html.Input(html.InputConfig{Type: "hidden", Name: "theme", Value: r.Segment}),
	)
}

func parseDashboardSort(q url.Values) (string, ui.SortDir) {
	sortBy := q.Get("sort")
	if sortBy != "issued" && sortBy != "amount" {
		sortBy = ""
	}
	var dir ui.SortDir
	if d := ui.SortDir(q.Get("dir")); d == ui.SortAsc || d == ui.SortDesc {
		dir = d
	}
	return sortBy, dir
}

type HeadlessDashboardScreen struct {
	Route    landingRoute
	Settings dashboardSettingsState
	SortBy   string
	SortDir  ui.SortDir
}

func (s *HeadlessDashboardScreen) ScreenTitle(context.Context) string {
	return "Billing & usage · " + s.Route.Name + " theme"
}
func (s *HeadlessDashboardScreen) ScreenDescription(context.Context) string {
	return "A basic dashboard on the rebuilt components: a record summary with live signals, a chart with a text alternative, an invoice table that sorts without script, and the settings form unchanged."
}
func (s *HeadlessDashboardScreen) ScreenType() app.ScreenType { return app.ScreenPage }

func (s *HeadlessDashboardScreen) SetParams(p map[string]string) {
	if r, ok := landingRouteFor(p["theme"]); ok {
		s.Route = r
	}
}

func (s *HeadlessDashboardScreen) Load(ctx context.Context) error {
	if _, ok := landingRouteFor(s.Route.Segment); !ok {
		return errors.New("headless dashboard: unknown theme " + s.Route.Segment)
	}
	q := app.QueryFromContext(ctx)
	s.SortBy, s.SortDir = parseDashboardSort(q)
	switch o := dashboardSettingsOutcome(q.Get("settings")); o {
	case dashboardSettingsOK:
		s.Settings = dashboardSettingsState{Done: true}
	case dashboardSettingsInvalidName, dashboardSettingsShortPassword, dashboardSettingsMissingHook, dashboardSettingsBadHook:
		probes := map[dashboardSettingsOutcome]url.Values{
			dashboardSettingsShortPassword: {"display": {"x"}, "password": {"short"}},
			dashboardSettingsMissingHook:   {"display": {"x"}, "notify": {"webhook"}},
			dashboardSettingsBadHook:       {"display": {"x"}, "notify": {"webhook"}, "webhook": {"example.com/hook"}},
		}
		_, errs := dashboardValidate(probes[o])
		s.Settings = dashboardSettingsState{Errors: errs}
	}
	return nil
}

func (s *HeadlessDashboardScreen) StaticPaths(context.Context) []map[string]string {
	return landingStaticPaths()
}
func (s *HeadlessDashboardScreen) Render() render.HTML                       { return s.render(context.Background()) }
func (s *HeadlessDashboardScreen) RenderCtx(ctx context.Context) render.HTML { return s.render(ctx) }

func (s *HeadlessDashboardScreen) render(ctx context.Context) render.HTML {
	r := s.Route
	return ui.Themed(r.Ref, container(
		ui.PageHeader(ui.PageHeaderConfig{
			Actions: landingThemeSwitcher(dashboardRoutePath, r.Segment), Title: "Billing & usage",
			Subtitle: "Northwind Workspace on the Pro plan, September 2026.",
		}),
		dashboardSummary(),
		ui.Grid(ui.GridConfig{Min: "24rem"}, dashboardUsageSection(), dashboardInvoicesSection(r, s.SortBy, s.SortDir)),
		ui.Section(ui.SectionConfig{
			ID: "hd-settings-section", Heading: "Account settings",
			Description: "Server-validated. With the runtime: an island swap and focus lands on the summary. Without script: the same POST redirects back and this page re-renders the answer.",
		}, interactive.BindHTML(html.Div(html.DivConfig{ID: "hd-settings-region"}, renderDashboardSettings(ctx, r, s.Settings)), dashboardSettingsSignal)),
	))
}

var (
	dashboardUsageMonths = []string{"January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"}
	dashboardUsageShort  = []string{"Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"}
	dashboardUsageValues = []float64{0.86, 0.90, 0.97, 1.02, 0.99, 1.08, 1.15, 1.21, 1.18, 1.26, 1.31, 1.42}
)

func dashboardSummary() render.HTML {
	return ui.RecordSummary(ui.RecordSummaryConfig{
		ID: "hd-summary", HeadingLevel: 2, Tone: ui.RecordSummaryToneWarning,
		Eyebrow:     "Northwind Workspace · Billing",
		Title:       "Usage is near the plan ceiling",
		Description: "API requests and storage both track close to the Pro plan's included amounts. Nothing has throttled; the next invoice grows only if the seats renew as they stand.",
		Status:      ui.StatusBadge(ui.StatusBadgeConfig{Label: "Pro plan · active", Variant: ui.StatusSuccess}),
		Highlight: ui.Callout(ui.CalloutConfig{ID: "hd-summary-decision", Title: "Next decision · Oct 1", Variant: ui.StatusWarning},
			render.Text("Seats renew at 12 on Oct 1. Three seats have been idle for 60 days — removing them keeps the invoice at $171.50.")),
		Metrics: ui.MetricBand(ui.MetricBandConfig{
			ID: "hd-summary-metrics", Label: "Billing and usage signals",
			Items: []ui.MetricBandItem{
				{Label: "Seats", Value: "9 of 12", Hint: "3 idle 60+ days"},
				{Label: "API requests", Value: "1.42M", Hint: "of 1.5M included"},
				{Label: "Storage", Value: "96 GB", Hint: "of 100 GB included"},
				{Label: "Next invoice", Value: "$196.00", Hint: "due Oct 1"},
			},
		}),
		Aside:   ui.Muted(render.Text("Billing contact: ada@northwind.dev. Annual plan, monthly invoices.")),
		Footer:  ui.Muted(render.Text("Usage as of Sep 28 · invoices from the billing provider")),
		Actions: ui.LinkButton(ui.LinkButtonConfig{ID: "hd-summary-action", Label: "Manage billing", Href: "#hd-settings-section"}),
	})
}

func dashboardUsageSection() render.HTML {
	alt := make([]ui.DetailItem, len(dashboardUsageValues))
	for i, v := range dashboardUsageValues {
		alt[i] = ui.DetailItem{Label: dashboardUsageMonths[i] + " requests", Value: render.Text(fmt.Sprintf("%.2fM", v))}
	}
	return ui.Section(ui.SectionConfig{
		ID: "hd-usage", Heading: "API usage, twelve months",
		Description: "Millions of requests per month against the 1.5M included. The values are listed as text under the chart.",
	}, ui.Stack(ui.StackConfig{},
		ui.LineChart(ui.LineChartConfig{
			ID: "hd-usage-chart", LabelledBy: "hd-usage-title",
			Series: []ui.LineSeries{{Name: "API requests (millions)", Values: dashboardUsageValues, Area: true}},
			Labels: dashboardUsageShort, Width: 520, Height: 220,
		}),
		ui.Collapsible(ui.CollapsibleConfig{Summary: "Monthly values as text"}, ui.DetailList(ui.DetailListConfig{Items: alt})),
	))
}

type dashboardInvoice struct {
	Number, Issued, Status string
	AmountCents            int
}

var dashboardInvoices = []dashboardInvoice{
	{Number: "INV‑018", Issued: "2026-09-01", AmountCents: 19600, Status: "paid"},
	{Number: "INV‑017", Issued: "2026-08-01", AmountCents: 19600, Status: "paid"},
	{Number: "INV‑016", Issued: "2026-07-01", AmountCents: 17150, Status: "paid"},
	{Number: "INV‑015", Issued: "2026-06-01", AmountCents: 17150, Status: "refunded"},
	{Number: "INV‑014", Issued: "2026-05-01", AmountCents: 14700, Status: "overdue"},
}

func dashboardInvoiceDate(iso string) string {
	if len(iso) != 10 {
		return iso
	}
	m := int(iso[5]-'0')*10 + int(iso[6]-'0')
	if m < 1 || m > 12 {
		return iso
	}
	return dashboardUsageShort[m-1] + " " + strings.TrimPrefix(iso[8:10], "0")
}

func dashboardInvoiceBadge(status string) render.HTML {
	switch status {
	case "paid":
		return ui.StatusBadge(ui.StatusBadgeConfig{Label: "Paid", Variant: ui.StatusSuccess})
	case "refunded":
		return ui.StatusBadge(ui.StatusBadgeConfig{Label: "Refunded", Variant: ui.StatusNeutral})
	default:
		return ui.StatusBadge(ui.StatusBadgeConfig{Label: "Overdue", Variant: ui.StatusDanger})
	}
}

func dashboardSortedInvoices(sortBy string, dir ui.SortDir) []dashboardInvoice {
	rows := append([]dashboardInvoice(nil), dashboardInvoices...)
	sort.SliceStable(rows, func(i, j int) bool {
		if sortBy == "" {
			return rows[i].Issued > rows[j].Issued
		}
		var d int
		if sortBy == "amount" {
			d = cmp.Compare(rows[i].AmountCents, rows[j].AmountCents)
		} else {
			d = cmp.Compare(rows[i].Issued, rows[j].Issued)
		}
		if dir == ui.SortDesc {
			return d > 0
		}
		return d < 0
	})
	return rows
}

func dashboardInvoicesTable(segment, sortBy string, dir ui.SortDir) render.HTML {
	rows := dashboardSortedInvoices(sortBy, dir)
	out := make([]ui.Row, len(rows))
	for i, inv := range rows {
		out[i] = ui.Row{ID: inv.Number, Cells: map[string]render.HTML{
			"invoice": render.Text(inv.Number),
			"issued":  render.Text(dashboardInvoiceDate(inv.Issued)),
			"amount":  render.Text(fmt.Sprintf("$%.2f", float64(inv.AmountCents)/100)),
			"status":  dashboardInvoiceBadge(inv.Status),
		}}
	}
	return ui.DataTableRows(ui.DataTableConfig{
		ID: "hd-invoices-table", Caption: "Invoice table, five most recent", CaptionHidden: true,
		Path: dashboardRoutePath(segment), SortBy: sortBy, SortDir: dir,
		Island: headless.Island{Signal: dashboardInvoicesSignal, Endpoint: "/__site/headless/invoices/" + segment},
	}, []ui.Column{
		{Key: "invoice", Header: "Invoice"},
		{Key: "issued", Header: "Issued", Sortable: true},
		{Key: "amount", Header: "Amount", Sortable: true, Align: "end"},
		{Key: "status", Header: "Status"},
	}, out)
}

func dashboardInvoicesSection(r landingRoute, sortBy string, dir ui.SortDir) render.HTML {
	return ui.Section(ui.SectionConfig{
		ID: "hd-invoices", Heading: "Recent invoices",
		Description: "Five most recent. Sorting asks the server: an island swap with the runtime, a plain link without it.",
	}, interactive.BindHTML(html.Div(html.DivConfig{ID: "hd-invoices-region"}, dashboardInvoicesTable(r.Segment, sortBy, dir)), dashboardInvoicesSignal))
}

func serveHeadlessInvoices(w http.ResponseWriter, r *http.Request) {
	route, ok := landingRouteFor(router.Param(r, "theme"))
	if !ok {
		http.Error(w, "unknown theme", http.StatusBadRequest)
		return
	}
	sortBy, dir := parseDashboardSort(r.URL.Query())
	render.RespondHTML(w, dashboardInvoicesTable(route.Segment, sortBy, dir))
}

func parseHeadlessSettingsForm(w http.ResponseWriter, r *http.Request) (url.Values, bool, bool) {
	switch ct := r.Header.Get("Content-Type"); {
	case strings.HasPrefix(ct, "application/json"):
		var body struct {
			Display  string `json:"display"`
			Password string `json:"password"`
			Notify   string `json:"notify"`
			Webhook  string `json:"webhook"`
			Theme    string `json:"theme"`
		}
		if !decodeStrictJSON(w, r, 8<<10, &body) {
			return nil, false, false
		}
		return url.Values{"display": {body.Display}, "password": {body.Password}, "notify": {body.Notify}, "webhook": {body.Webhook}, "theme": {body.Theme}}, true, true
	case strings.HasPrefix(ct, "multipart/form-data"):
		r.Body = http.MaxBytesReader(w, r.Body, 8<<20)
		if err := r.ParseMultipartForm(8 << 10); err != nil {
			if bodylimit.TooLarge(err) {
				http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			} else {
				http.Error(w, "invalid form body", http.StatusBadRequest)
			}
			return nil, false, false
		}
		if r.MultipartForm == nil || len(r.MultipartForm.Value) == 0 {
			http.Error(w, "invalid form body", http.StatusBadRequest)
			return nil, false, false
		}
		return r.MultipartForm.Value, true, true
	default:
		if !parseCappedForm(w, r, 8<<10, "invalid form body") {
			return nil, false, false
		}
		return r.PostForm, false, true
	}
}

func serveHeadlessSettings(w http.ResponseWriter, r *http.Request) {
	form, island, ok := parseHeadlessSettingsForm(w, r)
	if !ok {
		return
	}
	segment := form.Get("theme")
	form.Del("theme")
	route, ok := landingRouteFor(segment)
	if !ok {
		http.Error(w, "unknown theme", http.StatusBadRequest)
		return
	}
	outcome, errs := dashboardValidate(form)
	state := dashboardSettingsState{Errors: errs, Done: outcome == dashboardSettingsOK}
	if island {
		render.RespondHTML(w, renderDashboardSettings(r.Context(), route, state))
		return
	}
	http.Redirect(w, r, dashboardRoutePath(route.Segment)+"?"+url.Values{"settings": {string(outcome)}}.Encode(), http.StatusSeeOther)
}
