package agentpermissions

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"regexp"
	"strings"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/bodylimit"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/embed"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

var agentID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)

// RegisterRoutes mounts the permission routes under the auth base path.
func (p *Plugin) RegisterRoutes(r *router.Router, base string) {
	group := r.Group(base+"/agents", p.session)
	for _, route := range []struct {
		path            string
		agent, activity bool
	}{
		{"/policy", false, false}, {"/activity", false, true},
		{"/{id}/permissions", true, false}, {"/{id}/activity", true, true},
	} {
		h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id := ""
			if route.agent {
				id = router.Param(r, "id")
			}
			if !textsafe.Storable(id) {
				i18n.HTTPError(w, r, http.StatusBadRequest, invalidChoice)
				return
			}
			if route.agent && !agentID.MatchString(id) {
				http.NotFound(w, r)
				return
			}
			p.page(w, r, id, route.activity, "")
		})
		group.Get(route.path, h)
		if !route.activity {
			group.Post(route.path, h)
		}
	}
}

func (p *Plugin) browserSession(r *http.Request) (context.Context, bool) {
	ctx, ok := handler.RecheckPrincipal(r.Context())
	return ctx, ok && !framework.IsInProcessRequest(r) && len(r.Header.Values("Authorization")) == 0 && p.human(ctx)
}

func (p *Plugin) human(ctx context.Context) bool {
	m, verified := auth.SessionManager(ctx)
	_, scoped := auth.TokenScopes(ctx)
	_, embedded := embed.GrantFromContext(ctx)
	user := auth.GetCurrentUser(ctx)
	if m == nil || m != p.manager || scoped || embedded || user == nil || user.GetID() == "" {
		return false
	}
	enabled, err := m.TwoFactorEnabled(ctx, user.GetID())
	return err == nil && (!enabled || verified)
}

func (p *Plugin) session(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Add("Content-Security-Policy", "frame-ancestors 'none'")
		ctx, ok := p.browserSession(r)
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if middleware.TokenFromContext(ctx) == "" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if r.Method == http.MethodPost {
			if auth.RejectCrossSiteForm(w, r) {
				return
			}
			if _, _, ok := middleware.VerifiedCSRFSubmission(ctx); !ok {
				w.WriteHeader(http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func readChoice(w http.ResponseWriter, r *http.Request) (Choice, error) {
	var c Choice
	r.Body = http.MaxBytesReader(w, r.Body, bodylimit.MaxJSONBodyBytes)
	typ := r.Header.Get("Content-Type")
	if handler.IsJSONContentType(typ) {
		if err := handler.DecodeStrict(r.Body, &c); err != nil {
			return c, err
		}
		return c, nil
	}
	if media, _, err := mime.ParseMediaType(typ); err != nil || media != "application/x-www-form-urlencoded" {
		return c, unsupported
	}
	if err := r.ParseForm(); err != nil {
		return c, err
	}
	if len(r.PostForm["version"]) != 1 || len(r.PostForm["mode"]) != 1 {
		return c, invalid
	}
	mode := r.PostForm.Get("mode")
	if !textsafe.Storable(mode) {
		return c, invalid
	}
	c = Choice{Version: r.PostForm.Get("version"), Mode: mode, Actions: r.PostForm["actions"]}
	return c, nil
}

var unsupported = errors.New("unsupported permission media type")

func choiceError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case bodylimit.TooLarge(err):
		status, phrase := bodylimit.TooLargeRefusal()
		i18n.HTTPError(w, r, status, phrase)
	case errors.Is(err, unsupported):
		i18n.HTTPError(w, r, http.StatusUnsupportedMediaType, i18n.StatusPhrase(http.StatusUnsupportedMediaType))
	default:
		i18n.HTTPError(w, r, http.StatusBadRequest, invalidChoice)
	}
}

type screen struct {
	component.ContextOnly
	View               View
	Events             []Event
	Path, ActivityPath string
}

func (p *Plugin) page(w http.ResponseWriter, r *http.Request, id string, activity bool, redirect string) {
	var choice *Choice
	if r.Method == http.MethodPost {
		c, err := readChoice(w, r)
		if err != nil {
			choiceError(w, r, err)
			return
		}
		choice = &c
	}
	ctx := r.Context()
	s, err := p.apply(ctx, auth.GetCurrentUser(ctx).GetID(), id, activity, choice)
	if err != nil {
		switch {
		case errors.Is(err, hidden), errors.Is(err, sql.ErrNoRows):
			http.NotFound(w, r)
		case errors.Is(err, invalid):
			i18n.HTTPError(w, r, http.StatusBadRequest, invalidChoice)
		case errors.Is(err, stale):
			i18n.HTTPError(w, r, http.StatusConflict, staleChoice)
		default:
			i18n.HTTPError(w, r, http.StatusServiceUnavailable, unavailableTitle)
		}
		return
	}
	base := p.manager.Config().BasePath + "/agents"
	s.Path, s.ActivityPath = base+"/policy", base+"/activity"
	if id != "" {
		s.Path, s.ActivityPath = base+"/"+id+"/permissions", base+"/"+id+"/activity"
	}
	w.Header().Add("Vary", "Accept")
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		w.Header().Set("Content-Type", "application/json")
		enc := json.NewEncoder(w)
		if activity {
			_ = enc.Encode(s.Events)
		} else {
			_ = enc.Encode(s.View)
		}
		return
	}
	if choice != nil {
		if redirect == "" {
			redirect = s.Path
		}
		http.Redirect(w, r, redirect, http.StatusSeeOther)
		return
	}
	p.Host.RenderScreen(w, r, s, uihost.ScreenResponse{})
}

func (p *Plugin) apply(ctx context.Context, user, id string, activity bool, c *Choice) (screen, error) {
	var s screen
	var opts *sql.TxOptions
	if p.postgres && c != nil {
		// What is read after the wait for the lock must be current.
		opts = &sql.TxOptions{Isolation: sql.LevelReadCommitted}
	}
	tx, err := p.DB.BeginTx(ctx, opts)
	if err != nil {
		return s, err
	}
	defer tx.Rollback()
	viewer, err := p.Directory.Viewer(ctx, tx, user)
	if err != nil {
		return s, err
	}
	if id == "" && !viewer.Admin {
		return s, hidden
	}
	s.View, err = p.review(ctx, tx, viewer.Company, user, id, c)
	if err != nil {
		return s, err
	}
	if activity {
		s.Events, err = history(ctx, tx, s.View)
		if err != nil {
			return s, err
		}
	}
	return s, tx.Commit()
}

// review loads the permissions the user may see, with their choice saved when
// they made one.
func (p *Plugin) review(ctx context.Context, tx *sql.Tx, company, user, id string, c *Choice) (View, error) {
	if c != nil {
		if err := p.lockCompany(ctx, tx, company); err != nil {
			return View{}, err
		}
	}
	v, err := p.formView(ctx, tx, company, id)
	if err != nil {
		return v, err
	}
	if id != "" && v.Owner != user {
		return v, hidden
	}
	if c == nil {
		return v, nil
	}
	if err = p.save(ctx, tx, v, user, *c); err != nil {
		return v, err
	}
	return p.formView(ctx, tx, company, id)
}

func (s screen) ScreenTitle(ctx context.Context) string {
	if s.Events != nil {
		return activityTitle.Text(ctx)
	}
	if s.View.AgentID == "" {
		return policyTitle.Text(ctx)
	}
	return ownerTitle.Text(ctx, map[string]any{"name": s.View.Name})
}

func paragraph(text string) render.HTML { return html.Paragraph(html.TextConfig{}, render.Text(text)) }

func (s screen) RenderCtx(ctx context.Context) render.HTML {
	return ui.AuthCard(ui.AuthCardConfig{Title: s.ScreenTitle(ctx), Body: s.content(ctx)})
}

func (s screen) content(ctx context.Context) render.HTML {
	if s.Events != nil {
		return ui.Stack(ui.StackConfig{Gap: ui.GapMD}, s.eventList(ctx), ui.Link(ui.LinkConfig{Text: back.Text(ctx), Href: s.Path}))
	}
	v := s.View
	intro := policyIntro.Text(ctx, map[string]any{"company": v.Company})
	all := allListed.Text(ctx)
	revoke := disable.Text(ctx)
	legend := delegable.Text(ctx)
	if v.AgentID != "" {
		intro = responsible.Text(ctx, map[string]any{"owner": v.Owner, "resource": v.Resource})
		all = allAvailable.Text(ctx)
		revoke = revokeAll.Text(ctx)
		legend = individual.Text(ctx)
	}
	options := []ui.CheckboxGroupOption{}
	n := 0
	for _, o := range v.Options {
		label := o.Label
		if o.Reason != "" {
			label += " · " + o.reasonText(ctx)
		}
		if o.Allowed {
			n++
		}
		options = append(options, ui.CheckboxGroupOption{Value: o.Key, Label: label, Checked: o.Granted, Disabled: !o.Allowed})
	}
	form := func(mode, label string, variant ui.ButtonVariant, fields ...render.HTML) render.HTML {
		fields = append(fields, html.Input(html.InputConfig{Type: "hidden", Name: "version", Value: v.Version}), html.Input(html.InputConfig{Type: "hidden", Name: "mode", Value: mode}))
		return ui.Form(ui.FormConfig{Ctx: ctx, Action: s.Path, SubmitLabel: label, SubmitVariant: variant, SubmitFullWidth: true}, fields...)
	}
	enabled := len(v.selected())
	body := []render.HTML{paragraph(intro), paragraph(enabledCount.Text(ctx, map[string]any{"enabled": i18n.Number(ctx, enabled), "total": i18n.Number(ctx, n)}))}
	if len(v.Stored) > enabled {
		body = append(body, paragraph(unavailableConsent.Text(ctx)))
	}
	body = append(body,
		form("custom", saveSelection.Text(ctx), ui.ButtonPrimary, ui.CheckboxGroup(ui.CheckboxGroupConfig{
			Ctx: ctx, Legend: legend, Name: "actions", Options: options, Help: newApproval.Text(ctx),
		})))
	if n > enabled {
		body = append(body, form("all", all, ui.ButtonSecondary))
	}
	if len(v.Stored) > 0 {
		body = append(body, form("revoke", revoke, ui.ButtonDanger))
	}
	body = append(body, ui.Link(ui.LinkConfig{Text: viewActivity.Text(ctx), Href: s.ActivityPath}))
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD}, body...)
}

func (s screen) eventList(ctx context.Context) render.HTML {
	rows := []render.HTML{}
	if len(s.Events) == 0 {
		rows = append(rows, paragraph(noActivity.Text(ctx)))
	}
	for _, e := range s.Events {
		label := e.AgentID
		if label == "" {
			label = policyLabel.Text(ctx)
		}
		detail := responsible.Text(ctx, map[string]any{"owner": e.Owner, "resource": e.Resource})
		if e.Before != nil {
			detail = changeText.Text(ctx, map[string]any{"before": actionList(ctx, e.Before), "after": actionList(ctx, e.After)})
		}
		rows = append(rows, ui.Card(ui.CardConfig{Heading: label + " · " + e.Decision, Description: e.At + " · " + e.Actor, Variant: ui.CardOutlined}, paragraph(detail)))
	}
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD}, rows...)
}
func actionList(ctx context.Context, keys []string) string {
	if len(keys) == 0 {
		return none.Text(ctx)
	}
	return strings.Join(keys, ", ")
}
