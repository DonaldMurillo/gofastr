package admin

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/DonaldMurillo/gofastr/battery/email"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/lazyre"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

// EmailPreview is one mail the Emails page renders with sample data.
type EmailPreview struct {
	// Name is the mail's unique tab and URL key, 1–64 lowercase letters,
	// digits, "-" or "_", starting with a letter or digit.
	Name string
	// Render builds the mail from sample data; it runs unelevated, and an error or a panic draws a generic notice.
	Render func(ctx context.Context) (email.Email, error)
}

var (
	emailPreviewName = lazyre.Pattern{Expr: `^[a-z0-9][a-z0-9_-]{0,63}$`}
	errPreviewPanic  = errors.New("admin: email preview panicked")
)

const emailFrameCSP = "sandbox; default-src 'none'; style-src 'unsafe-inline'; img-src https: data:; " +
	"font-src https: data:; frame-ancestors 'self'; base-uri 'none'; form-action 'none'"

func checkEmailPreviews(previews []EmailPreview) error {
	seen := map[string]bool{}
	for i, p := range previews {
		switch {
		case !emailPreviewName.MatchString(p.Name):
			return fmt.Errorf("admin: EmailPreviews[%d].Name %q must be lowercase letters, digits, - and _", i, p.Name)
		case seen[p.Name]:
			return fmt.Errorf("admin: EmailPreviews[%d].Name %q is used twice", i, p.Name)
		case p.Render == nil:
			return fmt.Errorf("admin: EmailPreviews[%d] (%s) has no Render", i, p.Name)
		}
		seen[p.Name] = true
	}
	return nil
}

func (b *Battery) emailPreview(name string) (EmailPreview, bool) {
	for _, p := range b.cfg.EmailPreviews {
		if p.Name == name {
			return p, true
		}
	}
	return EmailPreview{}, false
}

func (b *Battery) renderEmail(ctx context.Context, p EmailPreview) (msg email.Email, err error) {
	defer func() {
		reason := ""
		if recover() != nil {
			msg, err, reason = email.Email{}, errPreviewPanic, "panic"
		} else if err != nil {
			reason = fmt.Sprintf("render: %T", err)
		}
		if reason != "" {
			b.logger().Error("admin: email preview failed", "preview", p.Name, "reason", reason)
		}
	}()
	return p.Render(crud.WithoutElevation(ctx))
}

func (b *Battery) renderEmails(ctx context.Context, _ map[string]string) render.HTML {
	sel := b.cfg.EmailPreviews[0]
	if q := ctxQuery(ctx); q != nil {
		if p, ok := b.emailPreview(q.Get("name")); ok {
			sel = p
		}
	}
	tabs := make([]ui.TabNavItem, len(b.cfg.EmailPreviews))
	for i, p := range b.cfg.EmailPreviews {
		tabs[i] = ui.TabNavItem{Text: p.Name, Href: b.cfg.PathPrefix + "/emails?name=" + urlQueryEscape(p.Name), Current: p.Name == sel.Name}
	}
	return stackLG(
		pageHeader(ctx, i18nui.AdminEmails, i18nui.AdminEmailsSub, ""),
		ui.TabNav(ui.TabNavConfig{Items: tabs, Label: i18nui.AdminEmailTemplates.Text(ctx)}),
		b.emailDetail(ctx, sel),
	)
}

func (b *Battery) emailDetail(ctx context.Context, p EmailPreview) render.HTML {
	msg, err := b.renderEmail(ctx, p)
	if err != nil {
		return callout(ui.StatusDanger, i18nui.AdminEmailFailed.Text(ctx))
	}
	htmlBody := callout(ui.StatusInfo, i18nui.AdminEmailNoHTML.Text(ctx))
	if msg.HTMLBody != "" {
		htmlBody = ui.AspectRatioComponent(ui.AspectRatioConfig{Ratio: ui.AspectRatio4_3},
			html.IFrame(html.IFrameConfig{Src: b.cfg.PathPrefix + "/_email/" + pathSegment(p.Name), Title: i18nui.AdminEmailHTML.Text(ctx)}))
	}
	textBody := callout(ui.StatusInfo, i18nui.AdminEmailNoText.Text(ctx))
	if msg.TextBody != "" {
		textBody = ui.CodeBlock(ui.CodeBlockConfig{Ctx: ctx, Code: msg.TextBody, Language: "text", Scroll: true, Wrap: true})
	}
	return stackLG(
		ui.DetailList(ui.DetailListConfig{Items: []ui.DetailItem{{Label: i18nui.AdminEmailSubject.Text(ctx), Value: render.Text(msg.Subject)}}}),
		card2(i18nui.AdminEmailHTML.Text(ctx), htmlBody),
		card2(i18nui.AdminEmailText.Text(ctx), textBody),
	)
}

func (b *Battery) mountEmails(r *router.Router) {
	if len(b.cfg.EmailPreviews) == 0 {
		return
	}
	r.Get(b.cfg.PathPrefix+"/_email/{name}", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, ok := b.emailPreview(r.PathValue("name"))
		if !ok {
			http.NotFound(w, r)
			return
		}
		msg, err := b.renderEmail(r.Context(), p)
		if err != nil {
			i18n.HTTPError(w, r, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
			return
		}
		if msg.HTMLBody == "" {
			http.NotFound(w, r)
			return
		}
		h := w.Header()
		h.Set("Content-Security-Policy", emailFrameCSP)
		h.Set("X-Frame-Options", "SAMEORIGIN")
		writeHTML(w, render.HTML(msg.HTMLBody))
	}))
}
