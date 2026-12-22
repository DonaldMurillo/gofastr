package localfirst

import (
	"context"
	"encoding/json"
	"errors"
	"sort"

	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/framework/live"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func (d *device) watchStatus() {
	lv := d.app.Live()
	d.statusChanged = lv.Channel("localfirst/status", func(ctx context.Context, _ live.Params) (live.Audience, error) {
		if u, _ := handler.GetUser(ctx); u == nil {
			return live.Deny, nil
		}
		return "owner", nil
	})
	for _, e := range d.entities {
		d.statusChanged.From(e.name)
	}
	d.statusLine = lv.Region("localfirst-status", func(ctx context.Context, _ live.Params) (render.HTML, error) {
		return d.status(ctx), nil
	}, d.statusChanged)
}

func (d *device) status(ctx context.Context) render.HTML {
	waiting, refused, err := d.unsent(ctx)
	if err != nil {
		d.app.Logger().Warn("localfirst: read the sync status", "err", err)
		return ""
	}
	var problem error
	if p := d.problem.Load(); p != nil {
		problem = *p
	}
	link := func(label, href string) render.HTML { return ui.Link(ui.LinkConfig{Text: label, Href: href}) }
	badge := func(label string, v ui.StatusVariant) render.HTML {
		return ui.StatusBadge(ui.StatusBadgeConfig{Label: label, Variant: v, Dot: true})
	}
	count := func(n int) map[string]any { return map[string]any{"count": n} }
	switch {
	case d.now().Expired:
		return link(phraseSignIn.Text(ctx), d.cfg.SignInPath)
	case refused > 0:
		return link(phraseRefused.Text(ctx, count(refused)), d.cfg.ChangesPath)
	case errors.Is(problem, errOffline) && waiting > 0:
		return badge(phraseOfflineWith.Text(ctx, count(waiting)), ui.StatusWarning)
	case errors.Is(problem, errOffline):
		return badge(phraseOffline.Text(ctx), ui.StatusNeutral)
	case problem != nil && !expected(problem):
		return badge(phraseTrouble.Text(ctx), ui.StatusWarning)
	case waiting > 0:
		return badge(phraseSaving.Text(ctx, count(waiting)), ui.StatusInfo)
	}
	return badge(phraseSaved.Text(ctx), ui.StatusSuccess)
}

func titled(title string, body ...render.HTML) render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapLG}, append([]render.HTML{ui.PageHeader(ui.PageHeaderConfig{Title: title})}, body...)...)
}

// page is a screen shown in place of the app's own, so outside its layout.
func page(title string, body ...render.HTML) render.HTML {
	return ui.Container(ui.ContainerConfig{Width: ui.ContainerPage, Pad: ui.ContainerPadPage}, titled(title, body...))
}

func post(ctx context.Context, action, label string, variant ui.ButtonVariant, values map[string]string) render.HTML {
	var fields []render.HTML
	for _, name := range sortedKeys(values) {
		fields = append(fields, html.Input(html.InputConfig{Type: "hidden", Name: name, Value: values[name]}))
	}
	fields = append(fields, ui.Button(ui.ButtonConfig{Ctx: ctx, Label: label, Type: "submit", Variant: variant}))
	return ui.Form(ui.FormConfig{Ctx: ctx, Action: action, HideSubmit: true}, fields...)
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

type offlineScreen struct {
	component.ContextOnly
	home bool // the start page is there without a connection
}

func (offlineScreen) ScreenTitle(ctx context.Context) string { return phraseOfflineTitle.Text(ctx) }

func (s offlineScreen) RenderCtx(ctx context.Context) render.HTML {
	body := []render.HTML{html.Paragraph(html.TextConfig{}, render.Text(phraseOfflineBody.Text(ctx)))}
	if s.home {
		body = append(body, ui.Cluster(ui.ClusterConfig{}, ui.LinkButton(ui.LinkButtonConfig{Label: phraseOfflineHome.Text(ctx), Href: "/"})))
	}
	return page(phraseOfflineTitle.Text(ctx), body...)
}

type signedOutScreen struct{ component.ContextOnly }

func (signedOutScreen) ScreenTitle(ctx context.Context) string { return phraseSignedOutTitle.Text(ctx) }

func (signedOutScreen) RenderCtx(ctx context.Context) render.HTML {
	return page(phraseSignedOutTitle.Text(ctx), html.Paragraph(html.TextConfig{}, render.Text(phraseSignedOutBody.Text(ctx))))
}

type unsentScreen struct {
	component.ContextOnly
	path, next string
	count      int
}

func (unsentScreen) ScreenTitle(ctx context.Context) string { return phraseUnsentTitle.Text(ctx) }

func (s unsentScreen) RenderCtx(ctx context.Context) render.HTML {
	return page(phraseUnsentTitle.Text(ctx),
		html.Paragraph(html.TextConfig{}, render.Text(phraseUnsentBody.Text(ctx, map[string]any{"count": s.count}))),
		ui.Cluster(ui.ClusterConfig{},
			ui.LinkButton(ui.LinkButtonConfig{Label: phraseUnsentStay.Text(ctx), Href: "/"}),
			post(ctx, s.path, phraseUnsentGo.Text(ctx), ui.ButtonDanger, map[string]string{"discard": "1", "next": s.next})))
}

type blockedScreen struct {
	component.ContextOnly
	s      session
	signIn string
	count  int
}

func (blockedScreen) ScreenTitle(ctx context.Context) string { return phraseBlockedTitle.Text(ctx) }

func (p *person) label() string {
	if p.Email != "" {
		return p.Email
	}
	return p.ID
}

func (s blockedScreen) RenderCtx(ctx context.Context) render.HTML {
	vars := map[string]any{"owner": s.s.User.label(), "user": s.s.Other.label(), "count": s.count}
	line, signIn := phraseBlockedNobody, ui.LinkButton(ui.LinkButtonConfig{Label: phraseBlockedSignIn.Text(ctx, vars), Href: s.signIn})
	switch s.s.Other.ID {
	case "":
	case s.s.User.ID:
		line, signIn = phraseBlockedTenant, ""
	default:
		line, signIn = phraseBlockedOther, post(ctx, Path+"/return", phraseBlockedSignIn.Text(ctx, vars), ui.ButtonPrimary, nil)
	}
	return page(phraseBlockedTitle.Text(ctx),
		html.Paragraph(html.TextConfig{}, render.Text(line.Text(ctx, vars))),
		ui.Cluster(ui.ClusterConfig{}, signIn,
			post(ctx, Path+"/forget", phraseBlockedForget.Text(ctx), ui.ButtonDanger, nil)))
}

// ChangesScreen lists the changes the server refused, to mount at
// Config.ChangesPath.
func ChangesScreen(b *Battery) component.Component { return &changesScreen{b: b} }

type changesScreen struct {
	component.ContextOnly
	b *Battery
}

func (s *changesScreen) ScreenTitle(ctx context.Context) string { return phraseChangesTitle.Text(ctx) }

func (s *changesScreen) RenderCtx(ctx context.Context) render.HTML {
	title := phraseChangesTitle.Text(ctx)
	var list []refusedChange
	if s.b.device != nil {
		var err error
		if list, err = s.b.device.refusedChanges(ctx); err != nil {
			s.b.app.Logger().Error("localfirst: read the refused changes", "err", err)
		}
	}
	if len(list) == 0 {
		return titled(title, ui.EmptyState(ui.EmptyStateConfig{Title: phraseChangesNone.Text(ctx), HeadingLevel: 2}))
	}
	body := []render.HTML{html.Paragraph(html.TextConfig{}, render.Text(phraseChangesBody.Text(ctx)))}
	for _, c := range list {
		body = append(body, s.card(ctx, c))
	}
	return titled(title, body...)
}

type refusedChange struct {
	refusal
	op   op
	gone bool
}

func (d *device) refusedChanges(ctx context.Context) ([]refusedChange, error) {
	rs, err := d.app.DB.QueryContext(ctx, `SELECT gone, refusal, op FROM _localfirst_refused ORDER BY entity, id`)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	var out []refusedChange
	for rs.Next() {
		var c refusedChange
		var no, lost string
		if err := rs.Scan(&c.gone, &no, &lost); err != nil {
			return nil, err
		}
		if err := errors.Join(json.Unmarshal([]byte(no), &c.refusal), json.Unmarshal([]byte(lost), &c.op)); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rs.Err()
}

func (s *changesScreen) card(ctx context.Context, c refusedChange) render.HTML {
	e := s.b.device.entity(c.Entity)
	if e == nil {
		return ""
	}
	display := e.ent.Config.Display
	if display == nil {
		display = &entity.DisplayConfig{}
	}
	why := []render.HTML{render.Text(c.Text)}
	var items []ui.DetailItem
	labels := map[string]string{}
	for _, f := range e.ent.GetFields() {
		labels[e.ch.WireKey(f.Name)] = i18nui.FieldLabel(ctx, s.b.app.Translator(), e.name, f.Name, display.Fields[f.Name].Label)
	}
	for _, name := range sortedKeys(c.Fields) {
		for _, text := range c.Fields[name] {
			why = append(why, html.Paragraph(html.TextConfig{}, render.Text(labels[name]+": "+text)))
		}
	}
	for _, name := range sortedKeys(c.op.Set) {
		items = append(items, ui.DetailItem{Label: labels[name], Value: render.Text(shown(c.op.Set[name]))})
	}
	body := []render.HTML{ui.Callout(ui.CalloutConfig{Variant: ui.StatusWarning, Standing: true}, why...)}
	switch {
	case c.op.Delete:
		body = append(body, html.Paragraph(html.TextConfig{}, render.Text(phraseDeleted.Text(ctx))))
	case len(items) > 0:
		body = append(body, ui.DetailList(ui.DetailListConfig{Items: items}))
	}
	do := func(label, what string, v ui.ButtonVariant) render.HTML {
		return post(ctx, Path+"/changes", label, v, map[string]string{"entity": c.Entity, "id": c.ID, "do": what})
	}
	actions := []render.HTML{do(phraseRetry.Text(ctx), "retry", ui.ButtonPrimary), do(phraseUndo.Text(ctx), "undo", ui.ButtonSecondary)}
	if c.gone {
		actions = []render.HTML{do(phraseDismiss.Text(ctx), "dismiss", ui.ButtonSecondary)}
	}
	return ui.Card(ui.CardConfig{
		Heading: i18nui.EntitySingular(ctx, s.b.app.Translator(), e.name, display.Singular), HeadingLevel: 2,
		Footer: ui.Cluster(ui.ClusterConfig{}, actions...),
	}, ui.Stack(ui.StackConfig{}, body...))
}

func shown(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	return string(raw)
}
