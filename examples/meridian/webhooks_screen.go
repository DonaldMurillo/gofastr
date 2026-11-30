package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/webhook"
	"github.com/DonaldMurillo/gofastr/battery/webhook/webhookapi"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

// The Webhooks screen, hand-maintained: the app spec has no block for it,
// so it lives outside screen_*.go, which gofastr pack reads back.
//
// /app/webhooks lists the signed-in user's webhooks; ?webhook=<id> opens
// one below the list with its recent deliveries (in-page state, in the
// query string). /app/webhooks/new is the create form. Every action is a
// small form that posts to a handler here: with the runtime it is an RPC
// that toasts and re-fetches the page, without it a native post that
// redirects back with ?result=. The scope always comes from the session
// (webhookAPI.OwnerScope), never from the form.

var (
	whTitle          = i18n.Define("meridian.webhooks.title", "Webhooks")
	whSubtitle       = i18n.Define("meridian.webhooks.subtitle", "Meridian sends a signed POST to your URL when your customers, subscriptions, invoices or payments change.")
	whNew            = i18n.Define("meridian.webhooks.new", "New webhook")
	whNewSubtitle    = i18n.Define("meridian.webhooks.new_subtitle", "Meridian posts each event you pick to this URL, signed with a secret only you and Meridian know.")
	whEmpty          = i18n.Define("meridian.webhooks.empty", "No webhooks yet")
	whEmptyDesc      = i18n.Define("meridian.webhooks.empty_desc", "Add one to hear about changes to your records as they happen.")
	whColEndpoint    = i18n.Define("meridian.webhooks.col.endpoint", "Endpoint")
	whColEvents      = i18n.Define("meridian.webhooks.col.events", "Events")
	whColStatus      = i18n.Define("meridian.webhooks.col.status", "Status")
	whColCreated     = i18n.Define("meridian.webhooks.col.created", "Created")
	whActive         = i18n.Define("meridian.webhooks.active", "Active")
	whPaused         = i18n.Define("meridian.webhooks.paused", "Paused")
	whFailing        = i18n.Define("meridian.webhooks.failing", "{{n}} failed in a row")
	whURL            = i18n.Define("meridian.webhooks.url", "Endpoint URL")
	whURLShort       = i18n.Define("meridian.webhooks.url_short", "URL")
	whURLHelp        = i18n.Define("meridian.webhooks.url_help", "A public https:// address.")
	whEventsLegend   = i18n.Define("meridian.webhooks.events", "Events to send")
	whCreate         = i18n.Define("meridian.webhooks.create", "Create webhook")
	whCancel         = i18n.Define("meridian.webhooks.cancel", "Back to webhooks")
	whDetail         = i18n.Define("meridian.webhooks.detail", "Endpoint")
	whClose          = i18n.Define("meridian.webhooks.close", "Close")
	whSecret         = i18n.Define("meridian.webhooks.secret", "Signing secret")
	whSecretSet      = i18n.Define("meridian.webhooks.secret_set", "Set. Meridian never shows it again; rotate it to get a new one.")
	whSecretOverlap  = i18n.Define("meridian.webhooks.secret_overlap", "Rotated. The old secret also signs until {{until}}.")
	whCreatedTitle   = i18n.Define("meridian.webhooks.created_title", "Webhook created")
	whCreatedBody    = i18n.Define("meridian.webhooks.created_body", "Copy the signing secret now. Meridian shows it this once; your endpoint uses it to check each request came from Meridian.")
	whRotatedTitle   = i18n.Define("meridian.webhooks.rotated_title", "New signing secret")
	whRotatedBody    = i18n.Define("meridian.webhooks.rotated_body", "Copy it now; Meridian shows it this once. Until {{until}} each request is signed with both the old secret and this one.")
	whDone           = i18n.Define("meridian.webhooks.done", "Done")
	whPause          = i18n.Define("meridian.webhooks.pause", "Pause")
	whResume         = i18n.Define("meridian.webhooks.resume", "Resume")
	whTest           = i18n.Define("meridian.webhooks.test", "Send test")
	whRotate         = i18n.Define("meridian.webhooks.rotate", "Rotate secret")
	whRotateConfirm  = i18n.Define("meridian.webhooks.rotate_confirm", "Make a new signing secret? The old one keeps signing for 24 hours.")
	whDelete         = i18n.Define("meridian.webhooks.delete", "Delete")
	whDeleteConfirm  = i18n.Define("meridian.webhooks.delete_confirm", "Delete this webhook? Meridian stops sending to it at once.")
	whDeliveries     = i18n.Define("meridian.webhooks.deliveries", "Recent deliveries")
	whDeliveriesDesc = i18n.Define("meridian.webhooks.deliveries_desc", "The 20 newest, newest first. A delivery that failed every retry can be sent again.")
	whNoDeliveries   = i18n.Define("meridian.webhooks.no_deliveries", "Nothing sent yet")
	whNoDeliveriesD  = i18n.Define("meridian.webhooks.no_deliveries_desc", "Send a test, or change one of your records.")
	whColEvent       = i18n.Define("meridian.webhooks.col.event", "Event")
	whColResponse    = i18n.Define("meridian.webhooks.col.response", "Response")
	whColAttempts    = i18n.Define("meridian.webhooks.col.attempts", "Attempts")
	whColWhen        = i18n.Define("meridian.webhooks.col.when", "When")
	whColError       = i18n.Define("meridian.webhooks.col.error", "Last error")
	whColActions     = i18n.Define("meridian.webhooks.col.actions", "Actions")
	whDelivered      = i18n.Define("meridian.webhooks.delivered", "Delivered")
	whQueued         = i18n.Define("meridian.webhooks.queued", "Queued")
	whRetrying       = i18n.Define("meridian.webhooks.retrying", "Retrying")
	whGaveUp         = i18n.Define("meridian.webhooks.gave_up", "Failed")
	whReplay         = i18n.Define("meridian.webhooks.replay", "Send again")
	whNotFound       = i18n.Define("meridian.webhooks.not_found", "That webhook does not exist, or it is not yours.")
	whLoadFailed     = i18n.Define("meridian.webhooks.load_failed", "Your webhooks could not be loaded. Try again in a moment.")

	whResultPaused   = i18n.Define("meridian.webhooks.result.paused", "Webhook paused.")
	whResultResumed  = i18n.Define("meridian.webhooks.result.resumed", "Webhook resumed.")
	whResultTested   = i18n.Define("meridian.webhooks.result.tested", "Test queued. It shows under Recent deliveries.")
	whResultDeleted  = i18n.Define("meridian.webhooks.result.deleted", "Webhook deleted.")
	whResultReplayed = i18n.Define("meridian.webhooks.result.replayed", "Delivery queued to send again.")
	whErrNotFound    = i18n.Define("meridian.webhooks.err.not_found", "That webhook or delivery does not exist, or it is not yours.")
	whErrTooSoon     = i18n.Define("meridian.webhooks.err.too_soon", "A test went out moments ago. Try again in a few seconds.")
	whErrPaused      = i18n.Define("meridian.webhooks.err.paused", "The webhook is paused. Resume it to send a test.")
	whErrNotDead     = i18n.Define("meridian.webhooks.err.not_dead", "Only a delivery that failed every retry can be sent again.")
	whErrEvents      = i18n.Define("meridian.webhooks.err.events", "Pick at least one event.")
	whErrLimit       = i18n.Define("meridian.webhooks.err.limit", "You have {{max}} webhooks, the most an account may have. Delete one first.")
	whErrURL         = i18n.Define("meridian.webhooks.err.url", "This URL cannot take webhooks: {{detail}}.")
	whErrHTTPS       = i18n.Define("meridian.webhooks.err.https", "Use an https:// URL: webhooks are signed, but only https keeps them private on the way.")
	whErrFailed      = i18n.Define("meridian.webhooks.err.failed", "That did not work. Try again in a moment.")
	whErrSignIn      = i18n.Define("meridian.webhooks.err.sign_in", "Sign in again to manage your webhooks.")
)

const (
	webhooksPath    = "/app/webhooks"
	webhooksNewPath = "/app/webhooks/new"
	// webhookCreatedSignal and webhookRotatedSignal name the regions a
	// create and a rotate answer fill with the one-time secret.
	webhookCreatedSignal = "webhook-created"
	webhookRotatedSignal = "webhook-rotated"
	// webhookRotateOverlap is how long a rotated-out secret keeps signing.
	webhookRotateOverlap = webhookapi.DefaultOverlap
	// webhookDeliveriesShown is how many deliveries the screen lists.
	webhookDeliveriesShown = 20
	webhookCreateFormID    = "webhook-create"
)

// siteHost is the UI host main.go mounts; a script-off create or rotate
// answers with a page it renders.
var siteHost *uihost.UIHost

// webhookResults are the ?result= notices a script-off action lands on.
var webhookResults = map[string]struct {
	text i18n.Phrase
	ok   bool
}{
	"paused":    {whResultPaused, true},
	"resumed":   {whResultResumed, true},
	"tested":    {whResultTested, true},
	"deleted":   {whResultDeleted, true},
	"replayed":  {whResultReplayed, true},
	"not-found": {whErrNotFound, false},
	"too-soon":  {whErrTooSoon, false},
	"paused-no": {whErrPaused, false},
	"not-dead":  {whErrNotDead, false},
	"failed":    {whErrFailed, false},
}

// WebhooksScreen lists the signed-in user's webhooks and opens one.
type WebhooksScreen struct{ component.ContextOnly }

func (s *WebhooksScreen) ScreenTitle(ctx context.Context) string { return whTitle.Text(ctx) }
func (s *WebhooksScreen) ScreenDescription(context.Context) string {
	return ""
}
func (s *WebhooksScreen) ScreenType() app.ScreenType { return app.ScreenPage }

func (s *WebhooksScreen) RenderCtx(ctx context.Context) render.HTML {
	header := ui.PageHeader(ui.PageHeaderConfig{
		Title:    whTitle.Text(ctx),
		Subtitle: whSubtitle.Text(ctx),
		Actions:  ui.LinkButton(ui.LinkButtonConfig{Label: whNew.Text(ctx), Href: webhooksNewPath}),
	})
	scope, err := webhookScopeOf(ctx, webhookapi.ActionRead)
	if err != nil {
		return ui.Stack(ui.StackConfig{Gap: ui.GapXL}, header, ui.Callout(ui.CalloutConfig{Variant: ui.StatusDanger}, render.Text(whErrSignIn.Text(ctx))))
	}
	subs, err := webhookMgr.SubscribersIn(ctx, scope)
	if err != nil {
		slog.Error("meridian: list webhooks", "error", textsafe.ScrubControlBytes(err.Error()))
		return ui.Stack(ui.StackConfig{Gap: ui.GapXL}, header, ui.Callout(ui.CalloutConfig{Variant: ui.StatusDanger}, render.Text(whLoadFailed.Text(ctx))))
	}
	slices.SortStableFunc(subs, func(a, b webhook.Subscriber) int { return a.Created.Compare(b.Created) })
	parts := []render.HTML{header, webhookResultNotice(ctx), webhookTable(ctx, subs)}
	if id := app.QueryFromContext(ctx).Get("webhook"); id != "" {
		parts = append(parts, webhookDetail(ctx, scope, id))
	}
	return ui.Stack(ui.StackConfig{Gap: ui.GapXL}, parts...)
}

func webhookTable(ctx context.Context, subs []webhook.Subscriber) render.HTML {
	now := time.Now()
	rows := make([]ui.Row, len(subs))
	for i, sub := range subs {
		rows[i] = ui.Row{ID: "webhook-row-" + sub.ID, Cells: map[string]render.HTML{
			"endpoint": ui.Link(ui.LinkConfig{Href: webhookHref(sub.ID), Text: sub.URL}),
			"events":   webhookEventTags(ctx, sub.Events),
			"status":   webhookStatusBadge(ctx, sub),
			"created":  agoTime(ctx, now, sub.Created),
		}}
	}
	return ui.DataTable(ui.DataTableConfig{
		Ctx: ctx,
		Columns: []ui.Column{
			{Key: "endpoint", Header: whColEndpoint.Text(ctx), Truncate: true, Phone: ui.PhoneTitle},
			{Key: "events", Header: whColEvents.Text(ctx), Wrap: true, Phone: ui.PhoneSubtitle},
			{Key: "status", Header: whColStatus.Text(ctx), Fit: true, Phone: ui.PhoneMeta},
			{Key: "created", Header: whColCreated.Text(ctx), Fit: true, Phone: ui.PhoneDetail},
		},
		Rows:          rows,
		Caption:       whTitle.Text(ctx),
		CaptionHidden: true,
		Responsive:    ui.ResponsiveRows,
		Empty: ui.EmptyStateConfig{
			Title:        whEmpty.Text(ctx),
			Description:  whEmptyDesc.Text(ctx),
			HeadingLevel: 2,
			Action:       ui.LinkButton(ui.LinkButtonConfig{Label: whNew.Text(ctx), Href: webhooksNewPath, Variant: ui.ButtonSecondary}),
		},
	})
}

// webhookDetail is the opened webhook: what it is, its actions and its
// recent deliveries. Another user's id reads as not found.
func webhookDetail(ctx context.Context, scope webhook.Scope, id string) render.HTML {
	sub, err := webhookMgr.SubscriberIn(ctx, scope, id)
	if err != nil {
		if errors.Is(err, webhook.ErrNotFound) {
			app.SetStatus(ctx, http.StatusNotFound)
		} else {
			slog.Error("meridian: read webhook", "error", textsafe.ScrubControlBytes(err.Error()))
		}
		return ui.Callout(ui.CalloutConfig{Variant: ui.StatusWarning, Standing: true}, render.Text(whNotFound.Text(ctx)))
	}
	page := webhookHref(sub.ID)
	secret := whSecretSet.Text(ctx)
	if sub.PreviousSecret != "" && time.Now().Before(sub.PreviousSecretUntil) {
		secret = whSecretOverlap.Text(ctx, map[string]any{"until": i18n.DateTime(ctx, sub.PreviousSecretUntil, i18n.DateMedium, i18n.TimeShort)})
	}
	pause := webhookOp(ctx, webhookOpPath(sub.ID, "pause"), page, whPause.Text(ctx), ui.ButtonSecondary, "")
	if !sub.Active {
		pause = webhookOp(ctx, webhookOpPath(sub.ID, "resume"), page, whResume.Text(ctx), ui.ButtonSecondary, "")
	}
	rotate := ui.Form(ui.FormConfig{
		Ctx: ctx, Action: webhookOpPath(sub.ID, "rotate"), Method: "POST", HideSubmit: true,
		ExtraAttrs: interactive.Post(webhookOpPath(sub.ID, "rotate")).
			WithConfirmDialog(interactive.Confirm{Message: whRotateConfirm.Text(ctx), Accept: whRotate.Text(ctx)}).
			OnSuccess(interactive.SetSignal(webhookRotatedSignal)).Attrs(),
	}, ui.Button(ui.ButtonConfig{Ctx: ctx, Label: whRotate.Text(ctx), Variant: ui.ButtonSecondary, Size: ui.ButtonSizeSmall, Type: "submit"}))
	actions := ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter},
		pause,
		webhookOp(ctx, webhookOpPath(sub.ID, "test"), page, whTest.Text(ctx), ui.ButtonSecondary, ""),
		rotate,
		webhookOp(ctx, webhookOpPath(sub.ID, "delete"), webhooksPath, whDelete.Text(ctx), ui.ButtonDanger, whDeleteConfirm.Text(ctx)),
	)
	card := ui.Card(ui.CardConfig{
		ID:           "webhook-detail",
		Heading:      whDetail.Text(ctx),
		HeadingLevel: 2,
		Action:       ui.LinkButton(ui.LinkButtonConfig{Label: whClose.Text(ctx), Href: webhooksPath, Variant: ui.ButtonGhost, Size: ui.ButtonSizeSmall}),
		Footer:       actions,
	},
		ui.DetailList(ui.DetailListConfig{Items: []ui.DetailItem{
			{Label: whURLShort.Text(ctx), Value: ui.InlineCode(sub.URL)},
			{Label: whColEvents.Text(ctx), Value: webhookEventTags(ctx, sub.Events)},
			{Label: whColStatus.Text(ctx), Value: webhookStatusBadge(ctx, sub)},
			{Label: whSecret.Text(ctx), Value: render.Text(secret)},
		}}),
		// A rotate answer fills this with the new secret; it starts empty.
		interactive.BindHTML(ui.Stack(ui.StackConfig{Gap: ui.GapMD}), webhookRotatedSignal),
	)
	return ui.Stack(ui.StackConfig{Gap: ui.GapLG}, card, webhookDeliveries(ctx, scope, sub.ID, page))
}

func webhookDeliveries(ctx context.Context, scope webhook.Scope, id, page string) render.HTML {
	ds, err := webhookMgr.DeliveriesIn(ctx, scope, id, webhookDeliveriesShown)
	var body render.HTML
	if err != nil {
		slog.Error("meridian: list webhook deliveries", "error", textsafe.ScrubControlBytes(err.Error()))
		body = ui.Callout(ui.CalloutConfig{Variant: ui.StatusDanger}, render.Text(whLoadFailed.Text(ctx)))
	} else {
		body = webhookDeliveryTable(ctx, ds, id, page)
	}
	return ui.Card(ui.CardConfig{
		ID:           "webhook-deliveries",
		Heading:      whDeliveries.Text(ctx),
		HeadingLevel: 2,
		Description:  whDeliveriesDesc.Text(ctx),
	}, body)
}

func webhookDeliveryTable(ctx context.Context, ds []webhook.Delivery, id, page string) render.HTML {
	now := time.Now()
	rows := make([]ui.Row, len(ds))
	for i, d := range ds {
		response := ui.EmptyValue()
		if d.ResponseStatus != 0 {
			response = ui.InlineCode(strconv.Itoa(d.ResponseStatus))
		}
		lastErr := ui.EmptyValue()
		if d.LastError != "" {
			lastErr = render.Text(d.LastError)
		}
		var actions render.HTML
		if d.Status == webhook.StatusDead {
			actions = webhookOp(ctx, webhookOpPath(id, "deliveries/"+url.PathEscape(d.ID)+"/replay"), page, whReplay.Text(ctx), ui.ButtonSecondary, "")
		}
		rows[i] = ui.Row{ID: "webhook-delivery-" + d.ID, Cells: map[string]render.HTML{
			"event":    ui.InlineCode(d.Event),
			"status":   webhookDeliveryBadge(ctx, d),
			"response": response,
			"attempts": render.Text(i18n.Number(ctx, d.Attempts)),
			"when":     agoTime(ctx, now, d.CreatedAt),
			"error":    lastErr,
			"actions":  actions,
		}}
	}
	return ui.DataTable(ui.DataTableConfig{
		Ctx: ctx,
		Columns: []ui.Column{
			{Key: "event", Header: whColEvent.Text(ctx), Phone: ui.PhoneTitle},
			{Key: "status", Header: whColStatus.Text(ctx), Fit: true, Phone: ui.PhoneMeta},
			{Key: "response", Header: whColResponse.Text(ctx), Fit: true, Phone: ui.PhoneDetail},
			{Key: "attempts", Header: whColAttempts.Text(ctx), Fit: true, Align: "end"},
			{Key: "when", Header: whColWhen.Text(ctx), Fit: true, Phone: ui.PhoneSubtitle},
			{Key: "error", Header: whColError.Text(ctx), Truncate: true},
			{Key: "actions", Header: whColActions.Text(ctx), Fit: true, Align: "end", Phone: ui.PhoneEnd},
		},
		Rows:          rows,
		Caption:       whDeliveries.Text(ctx),
		CaptionHidden: true,
		Responsive:    ui.ResponsiveRows,
		Flush:         true,
		Empty: ui.EmptyStateConfig{
			Title:        whNoDeliveries.Text(ctx),
			Description:  whNoDeliveriesD.Text(ctx),
			HeadingLevel: 3,
			Compact:      true,
		},
	})
}

// WebhookNewScreen is the create form. A script-off create that was
// refused renders it again with the reader's input and the refusal.
type WebhookNewScreen struct {
	component.ContextOnly
	url     string
	events  []string
	errs    ui.FieldErrors
	summary string
}

// refusedCreateForm is the create form again with the reader's input and
// a refusal: inline on its field, or, for one that belongs to no field (a
// store failure, say), as the form's summary.
func refusedCreateForm(target string, events []string, field, msg string) *WebhookNewScreen {
	s := &WebhookNewScreen{url: target, events: events, errs: ui.FieldErrors{}}
	if field == "" {
		s.summary = msg
	} else {
		s.errs[field] = msg
	}
	return s
}

func (s *WebhookNewScreen) ScreenTitle(ctx context.Context) string { return whNew.Text(ctx) }
func (s *WebhookNewScreen) ScreenDescription(context.Context) string {
	return ""
}
func (s *WebhookNewScreen) ScreenType() app.ScreenType { return app.ScreenPage }

func (s *WebhookNewScreen) RenderCtx(ctx context.Context) render.HTML {
	options := make([]ui.CheckboxGroupOption, len(webhookCatalog))
	for i, e := range webhookCatalog {
		options[i] = ui.CheckboxGroupOption{Value: e.name, Label: e.name + " — " + e.text.Text(ctx), Checked: slices.Contains(s.events, e.name)}
	}
	form := ui.Form(ui.FormConfig{
		Ctx: ctx, ID: webhookCreateFormID, Action: webhooksNewPath, Method: "POST",
		SubmitLabel: whCreate.Text(ctx), Errors: s.errs, Summary: s.summary,
		FieldLabels: map[string]string{"url": whURL.Text(ctx), "events": whEventsLegend.Text(ctx)},
		FieldOrder:  []string{"url", "events"},
		ExtraAttrs:  interactive.Post(webhooksNewPath).OnSuccess(interactive.SetSignal(webhookCreatedSignal)).Attrs(),
	},
		ui.FormField(ui.FormFieldConfig{Label: whURL.Text(ctx), For: "webhook-url", Required: true, Help: whURLHelp.Text(ctx), Error: s.errs["url"], Input: func(c headless.FieldControl) render.HTML {
			return ui.Control(ui.ControlConfig{Field: c, Type: "url", Name: "url", Value: s.url, Placeholder: "https://example.com/meridian", NoSpellCheck: true})
		}}),
		ui.CheckboxGroup(ui.CheckboxGroupConfig{Ctx: ctx, Name: "events", Legend: whEventsLegend.Text(ctx), Options: options, Error: s.errs["events"]}),
	)
	return ui.Stack(ui.StackConfig{Gap: ui.GapXL},
		ui.PageHeader(ui.PageHeaderConfig{
			Title:    whNew.Text(ctx),
			Subtitle: whNewSubtitle.Text(ctx),
			Actions:  ui.LinkButton(ui.LinkButtonConfig{Label: whCancel.Text(ctx), Href: webhooksPath, Variant: ui.ButtonSecondary}),
		}),
		// A create answer replaces the form with the one-time secret.
		ui.Card(ui.CardConfig{}, interactive.BindHTML(ui.Stack(ui.StackConfig{Gap: ui.GapLG}, form), webhookCreatedSignal)),
	)
}

// webhookSecretPage is a script-off create or rotate answer: the secret,
// shown this once, on a page of its own.
type webhookSecretPage struct {
	component.ContextOnly
	panel render.HTML
}

func (s *webhookSecretPage) ScreenTitle(ctx context.Context) string { return whTitle.Text(ctx) }
func (s *webhookSecretPage) RenderCtx(ctx context.Context) render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapXL},
		ui.PageHeader(ui.PageHeaderConfig{Title: whTitle.Text(ctx)}),
		ui.Card(ui.CardConfig{}, s.panel),
	)
}

// webhookSecretPanel shows a secret this once: after a create
// (until is zero) or a rotation.
func webhookSecretPanel(ctx context.Context, sub webhook.Subscriber, secret string, until time.Time) render.HTML {
	title, body := whCreatedTitle.Text(ctx), whCreatedBody.Text(ctx)
	if !until.IsZero() {
		title = whRotatedTitle.Text(ctx)
		body = whRotatedBody.Text(ctx, map[string]any{"until": i18n.DateTime(ctx, until, i18n.DateMedium, i18n.TimeShort)})
	}
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		ui.Callout(ui.CalloutConfig{Variant: ui.StatusSuccess, Title: title}, render.Text(body)),
		ui.CodeBlock(ui.CodeBlockConfig{Ctx: ctx, ID: "webhook-secret-value", Code: secret, Filename: whSecret.Text(ctx), Label: whSecret.Text(ctx), ShowCopy: true, Wrap: true}),
		ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM},
			ui.LinkButton(ui.LinkButtonConfig{Label: whDone.Text(ctx), Href: webhookHref(sub.ID)})),
	)
}

// webhookOp is one action: a form holding one button, posted as an RPC
// that toasts and re-fetches page, or natively without the runtime.
func webhookOp(ctx context.Context, path, page, label string, variant ui.ButtonVariant, confirm string) render.HTML {
	rpc := interactive.Post(path)
	if confirm != "" {
		rpc = rpc.WithConfirmDialog(interactive.Confirm{Message: confirm, Accept: label, Danger: variant == ui.ButtonDanger})
	}
	return ui.Form(ui.FormConfig{
		Ctx: ctx, Action: path, Method: "POST", HideSubmit: true,
		ExtraAttrs: rpc.OnSuccess(interactive.Navigate(page)).Attrs(),
	}, ui.Button(ui.ButtonConfig{Ctx: ctx, Label: label, Variant: variant, Size: ui.ButtonSizeSmall, Type: "submit"}))
}

func webhookHref(id string) string { return webhooksPath + "?webhook=" + url.QueryEscape(id) }

func webhookOpPath(id, op string) string { return webhooksPath + "/" + url.PathEscape(id) + "/" + op }

func webhookEventTags(ctx context.Context, events []string) render.HTML {
	tags := make([]render.HTML, len(events))
	for i, e := range events {
		tags[i] = ui.Tag(ui.TagConfig{Ctx: ctx, Label: e})
	}
	return ui.Cluster(ui.ClusterConfig{Gap: ui.GapXS}, tags...)
}

func webhookStatusBadge(ctx context.Context, sub webhook.Subscriber) render.HTML {
	if sub.Active {
		if sub.ConsecutiveFailures > 0 {
			return ui.StatusBadge(ui.StatusBadgeConfig{Label: whFailing.Text(ctx, map[string]any{"n": sub.ConsecutiveFailures}), Variant: ui.StatusWarning, Dot: true})
		}
		return ui.StatusBadge(ui.StatusBadgeConfig{Label: whActive.Text(ctx), Variant: ui.StatusSuccess, Dot: true})
	}
	return ui.StatusBadge(ui.StatusBadgeConfig{Label: whPaused.Text(ctx), Variant: ui.StatusNeutral, Dot: true})
}

func webhookDeliveryBadge(ctx context.Context, d webhook.Delivery) render.HTML {
	switch d.Status {
	case webhook.StatusSuccess:
		return ui.StatusBadge(ui.StatusBadgeConfig{Label: whDelivered.Text(ctx), Variant: ui.StatusSuccess})
	case webhook.StatusPending:
		if d.Attempts == 0 {
			return ui.StatusBadge(ui.StatusBadgeConfig{Label: whQueued.Text(ctx), Variant: ui.StatusInfo})
		}
		return ui.StatusBadge(ui.StatusBadgeConfig{Label: whRetrying.Text(ctx), Variant: ui.StatusWarning})
	default:
		return ui.StatusBadge(ui.StatusBadgeConfig{Label: whGaveUp.Text(ctx), Variant: ui.StatusDanger})
	}
}

// agoTime is a relative time with the exact one in its title.
func agoTime(ctx context.Context, now, t time.Time) render.HTML {
	if t.IsZero() {
		return ui.EmptyValue()
	}
	u := t.UTC()
	return html.Time(html.TimeConfig{Datetime: u.Format(time.RFC3339), ExtraAttrs: html.Attrs{"title": i18n.DateTime(ctx, u, i18n.DateMedium, i18n.TimeShort)}},
		render.Text(ui.Ago(ctx, now, t)))
}

func webhookResultNotice(ctx context.Context) render.HTML {
	res, ok := webhookResults[app.QueryFromContext(ctx).Get("result")]
	if !ok {
		return ""
	}
	variant := ui.StatusSuccess
	if !res.ok {
		variant = ui.StatusDanger
	}
	return ui.Callout(ui.CalloutConfig{Variant: variant}, render.Text(res.text.Text(ctx)))
}

// webhookScopeOf is the scope the request in ctx acts in.
func webhookScopeOf(ctx context.Context, act webhookapi.Action) (webhook.Scope, error) {
	r := app.RequestFromContext(ctx)
	if r == nil {
		return webhook.Scope{}, webhookapi.ErrSignIn
	}
	return webhookAPI.OwnerScope(r.WithContext(ctx), act)
}

// mountWebhookScreens mounts the two screens and the form handlers. The
// handlers refuse a cross-site form post, since the app mounts no CSRF
// middleware.
func mountWebhookScreens(fwApp *framework.App, site *app.App) {
	if webhookAPI == nil {
		return
	}
	site.RegisterScreen(app.NewScreen(webhooksPath, &WebhooksScreen{}).WithTitle("Webhooks").WithPolicy(authPolicy("/login", "")), appLayout)
	site.RegisterScreen(app.NewScreen(webhooksNewPath, &WebhookNewScreen{}).WithTitle("New webhook").WithPolicy(authPolicy("/login", "")), appLayout)
	r := fwApp.Router()
	post := func(path string, h http.HandlerFunc) { r.Post(path, handler.RefuseCrossSite(h)) }
	post(webhooksNewPath, handleWebhookCreate)
	post(webhooksPath+"/{id}/pause", webhookAction(func(ctx context.Context, s webhook.Scope, r *http.Request) (string, error) {
		_, err := webhookAPI.SetPaused(ctx, s, router.Param(r, "id"), true)
		return "paused", err
	}))
	post(webhooksPath+"/{id}/resume", webhookAction(func(ctx context.Context, s webhook.Scope, r *http.Request) (string, error) {
		_, err := webhookAPI.SetPaused(ctx, s, router.Param(r, "id"), false)
		return "resumed", err
	}))
	post(webhooksPath+"/{id}/test", webhookAction(func(ctx context.Context, s webhook.Scope, r *http.Request) (string, error) {
		_, err := webhookMgr.TestIn(ctx, s, router.Param(r, "id"))
		return "tested", err
	}))
	post(webhooksPath+"/{id}/delete", webhookAction(func(ctx context.Context, s webhook.Scope, r *http.Request) (string, error) {
		return "deleted", webhookMgr.UnsubscribeIn(ctx, s, router.Param(r, "id"))
	}))
	post(webhooksPath+"/{id}/deliveries/{delivery}/replay", webhookAction(func(ctx context.Context, s webhook.Scope, r *http.Request) (string, error) {
		return "replayed", webhookAPI.Replay(ctx, s, router.Param(r, "id"), router.Param(r, "delivery"))
	}))
	post(webhooksPath+"/{id}/rotate", handleWebhookRotate)
}

// webhookAction runs op in the caller's scope and answers like the admin's
// ops: a toast and 204 to an RPC, a redirect with ?result= otherwise. A
// delete lands on the list, every other action on the webhook it acted on.
func webhookAction(op func(ctx context.Context, s webhook.Scope, r *http.Request) (string, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		page := webhookHref(router.Param(r, "id"))
		s, err := webhookAPI.OwnerScope(r, webhookapi.ActionWrite)
		if err != nil {
			webhookRefuse(w, r, page, err)
			return
		}
		result, err := op(ctx, s, r)
		if err != nil {
			webhookRefuse(w, r, page, err)
			return
		}
		if result == "deleted" {
			page = webhooksPath
		}
		ui.InvalidateScreens(w, webhooksPath)
		if isWebhookRPC(r) {
			ui.AddToast(w, ui.ToastTrigger{Variant: ui.StatusSuccess, Title: webhookResults[result].text.Text(ctx), TTL: 4000})
			w.WriteHeader(http.StatusNoContent)
			return
		}
		http.Redirect(w, r, withWebhookResult(page, result), http.StatusSeeOther)
	}
}

func handleWebhookCreate(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	s, err := webhookAPI.OwnerScope(r, webhookapi.ActionWrite)
	if err != nil {
		webhookRefuse(w, r, webhooksNewPath, err)
		return
	}
	vals, ok := webhookFormValues(w, r)
	if !ok {
		return
	}
	target, events := vals.Get("url"), vals["events"]
	sub, secret, err := webhookAPI.Create(ctx, s, target, events, false)
	if err != nil {
		field, msg, status := webhookCreateRefusal(ctx, s, err)
		if isWebhookRPC(r) {
			body := map[string]any{"error": msg}
			if field != "" {
				body["fields"] = map[string]string{field: msg}
			}
			webhookJSON(w, status, body)
			return
		}
		siteHost.RenderScreen(w, r, refusedCreateForm(target, events, field, msg), uihost.ScreenResponse{Status: status})
		return
	}
	ui.InvalidateScreens(w, webhooksPath)
	webhookSecretAnswer(w, r, webhookSecretPanel(ctx, sub, secret, time.Time{}), http.StatusCreated)
}

func handleWebhookRotate(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	page := webhookHref(router.Param(r, "id"))
	s, err := webhookAPI.OwnerScope(r, webhookapi.ActionWrite)
	if err != nil {
		webhookRefuse(w, r, page, err)
		return
	}
	sub, secret, err := webhookAPI.RotateSecret(ctx, s, router.Param(r, "id"), webhookRotateOverlap)
	if err != nil {
		webhookRefuse(w, r, page, err)
		return
	}
	ui.InvalidateScreens(w, webhooksPath)
	webhookSecretAnswer(w, r, webhookSecretPanel(ctx, sub, secret, sub.PreviousSecretUntil), http.StatusOK)
}

// webhookSecretAnswer sends the one-time secret: to an RPC as the HTML the
// page's secret region shows, otherwise as a page of its own. Neither is
// cached or redirected, so the secret lands in no URL and no history.
func webhookSecretAnswer(w http.ResponseWriter, r *http.Request, panel render.HTML, status int) {
	w.Header().Set("Cache-Control", "no-store")
	if isWebhookRPC(r) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(panel))
		return
	}
	siteHost.RenderScreen(w, r, &webhookSecretPage{panel: panel}, uihost.ScreenResponse{Status: status, CacheControl: "no-store"})
}

// webhookCreateRefusal names the field a refused create is about, the
// reader's words for it and the status.
func webhookCreateRefusal(ctx context.Context, s webhook.Scope, err error) (field, msg string, status int) {
	switch {
	case errors.Is(err, webhookapi.ErrBadEvents):
		return "events", whErrEvents.Text(ctx), http.StatusBadRequest
	case errors.Is(err, webhookapi.ErrLimit):
		return "url", whErrLimit.Text(ctx, map[string]any{"max": webhookAPI.Limit(s)}), http.StatusConflict
	case errors.Is(err, webhookapi.ErrNeedHTTPS):
		return "url", whErrHTTPS.Text(ctx), http.StatusBadRequest
	case errors.Is(err, webhook.ErrRefused):
		return "url", whErrURL.Text(ctx, map[string]any{"detail": webhookapi.RefusalDetail(err)}), http.StatusBadRequest
	}
	slog.Error("meridian: create webhook", "error", textsafe.ScrubControlBytes(err.Error()))
	return "", whErrFailed.Text(ctx), http.StatusInternalServerError
}

// webhookRefuse answers a refused action: the error envelope to an RPC
// (the runtime toasts it), a redirect with ?result= otherwise.
func webhookRefuse(w http.ResponseWriter, r *http.Request, page string, err error) {
	result, status := "failed", http.StatusInternalServerError
	switch {
	case errors.Is(err, webhookapi.ErrSignIn):
		result, status = "failed", http.StatusUnauthorized
	case errors.Is(err, webhookapi.ErrForbidden):
		result, status = "failed", http.StatusForbidden
	case errors.Is(err, webhook.ErrNotFound):
		result, status = "not-found", http.StatusNotFound
	case errors.Is(err, webhook.ErrTooSoon):
		result, status = "too-soon", http.StatusTooManyRequests
	case errors.Is(err, webhook.ErrPaused):
		result, status = "paused-no", http.StatusConflict
	case errors.Is(err, webhookapi.ErrNotDead):
		result, status = "not-dead", http.StatusConflict
	default:
		slog.Error("meridian: webhook action", "error", textsafe.ScrubControlBytes(err.Error()))
	}
	ctx := r.Context()
	msg := webhookResults[result].text.Text(ctx)
	if status == http.StatusUnauthorized {
		msg = whErrSignIn.Text(ctx)
	}
	if isWebhookRPC(r) || status == http.StatusUnauthorized || status == http.StatusForbidden {
		webhookJSON(w, status, map[string]any{"error": msg})
		return
	}
	if status == http.StatusNotFound {
		page = webhooksPath
	}
	http.Redirect(w, r, withWebhookResult(page, result), http.StatusSeeOther)
}

func withWebhookResult(page, result string) string {
	u, err := url.Parse(page)
	if err != nil {
		return page
	}
	q := u.Query()
	q.Set("result", result)
	u.RawQuery = q.Encode()
	return u.String()
}

// webhookJSON writes the error envelope ({error, fields}) every route
// answers a refusal with; the runtime puts it into the form's fields.
func webhookJSON(w http.ResponseWriter, status int, body map[string]any) {
	encoded, err := json.Marshal(body)
	if err != nil {
		status, encoded = http.StatusInternalServerError, []byte(`{"error":"internal error"}`)
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(append(encoded, '\n'))
}

func isWebhookRPC(r *http.Request) bool {
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return err == nil && mt == "application/json"
}

// webhookFormValues reads the create form: a JSON object of strings and
// string arrays from the runtime, an urlencoded body from a native post.
func webhookFormValues(w http.ResponseWriter, r *http.Request) (url.Values, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if !isWebhookRPC(r) {
		if err := r.ParseForm(); err != nil {
			handler.WriteError(w, r, err)
			return nil, false
		}
		return r.PostForm, true
	}
	var raw map[string]any
	//gofastr:allow(floatnum) only strings and string arrays become form values; a number is dropped
	if err := handler.DecodeStrict(r.Body, &raw); err != nil {
		handler.WriteError(w, r, err)
		return nil, false
	}
	vals := url.Values{}
	for k, v := range raw {
		switch t := v.(type) {
		case string:
			vals.Add(k, t)
		case []any:
			for _, item := range t {
				if s, ok := item.(string); ok {
					vals.Add(k, s)
				}
			}
		}
	}
	return vals, true
}
