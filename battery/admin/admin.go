// Package admin is the back office for GoFastr apps: a dashboard, the entity
// screens and the ops pages, drawn in one gated shell through the app's UI
// host.
package admin

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/battery/queue"
	appui "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/browserzone"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/bodylimit"
	"github.com/DonaldMurillo/gofastr/core/deploy"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/entityui"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

// Config configures the Admin battery.
type Config struct {
	PathPrefix, Title, Logo        string
	UI                             *entityui.UI
	Entities                       []string
	AllEntities                    bool
	Themes                         []ui.ThemeChoice
	Time                           browserzone.Display
	Queue                          queue.Browsable
	DB                             *sql.DB
	AuditTable                     string
	QueueListLimit, AuditListLimit int
	SavedViews                     bool
	SavedViewsTable                string
	BulkJobs                       *BulkJobs
	Authorize                      func(ctx context.Context) bool
	AdminRole, LoginPath           string
	SignOutPath                    string
	Policy                         *access.RolePolicy
	GrantStore                     *access.GrantStore
	Auth                           *auth.AuthManager
	EffectiveRoles                 func(ctx context.Context, userID string) []access.RoleWithOrigin
	ProcessModules                 processModuleController
	Pages                          []Page
	Cards                          []Card
	Metrics                        []Metric
	Attention                      []Watch
	DashboardNew                   string
	Links                          []Link
	Commands                       []ui.PaletteCommand
	EmailPreviews                  []EmailPreview
	Logger                         *slog.Logger
}

// Battery is the framework Battery implementation.
type Battery struct {
	cfg        Config
	app        *framework.App
	db         *sql.DB
	host       *uihost.UIHost
	router     *router.Router
	ents       []*entity.Entity
	names      []string
	ui         *entityui.UI
	ops        []opsPage
	savedViews entityui.SavedViewStore
}

// New constructs the Admin battery for framework.App.RegisterBattery.
func New(cfg Config) *Battery {
	cfg.PathPrefix = strings.TrimRight(cmp.Or(cfg.PathPrefix, "/admin"), "/")
	cfg.AuditTable = cmp.Or(cfg.AuditTable, "audit_log")
	cfg.SavedViewsTable = cmp.Or(cfg.SavedViewsTable, "admin_saved_views")
	if cfg.QueueListLimit <= 0 {
		cfg.QueueListLimit = 50
	}
	if cfg.AuditListLimit <= 0 {
		cfg.AuditListLimit = 50
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.SignOutPath == "" && cfg.Auth != nil {
		cfg.SignOutPath = cfg.Auth.Config().BasePath + "/logout"
	}
	return &Battery{cfg: cfg, db: cfg.DB}
}

func (b *Battery) logger() *slog.Logger {
	if b.cfg.Logger != nil {
		return b.cfg.Logger
	}
	return slog.Default()
}

func (b *Battery) loadFailed(ctx context.Context, label string, phrase i18n.Phrase, err error, header []render.HTML, logAttrs ...any) render.HTML {
	b.logger().Error(label, append(logAttrs, "error", err)...)
	c := callout(ui.StatusDanger, phrase.Text(ctx))
	if len(header) == 0 {
		return c
	}
	return stackLG(append(header, c)...)
}

// Name implements framework.Battery.
func (b *Battery) Name() string { return "admin" }

// ReservedEmbedPrefixes reports the mounted prefix, so no embed grant reaches the back office.
func (b *Battery) ReservedEmbedPrefixes() []string {
	return []string{cmp.Or(b.cfg.PathPrefix, "/admin")}
}

// Init implements framework.Battery.
func (b *Battery) Init(app *framework.App) error {
	b.app, b.db = app, cmp.Or(b.db, app.DB)
	if b.host = findUIHost(app); b.host == nil {
		return errors.New("admin: every admin page renders through the app's UI host; mount one first (framework.NewUIHostApp or uihost.New)")
	}
	b.router = app.Router()
	for _, step := range []func() error{b.initEntities, b.checkConfig, b.initSavedViews} {
		if err := step(); err != nil {
			return err
		}
	}
	b.initBulkJobs()
	b.mount()
	return nil
}

func findUIHost(app *framework.App) *uihost.UIHost {
	for _, m := range app.Mountables() {
		if h, ok := m.(*uihost.UIHost); ok {
			return h
		}
	}
	return nil
}

func (b *Battery) initEntities() error {
	ents, err := b.entitiesToExpose()
	if err != nil {
		return err
	}
	b.ents = ents
	for _, e := range ents {
		b.names = append(b.names, e.GetName())
	}
	if len(b.ents) == 0 {
		return nil
	}
	if b.cfg.UI == nil {
		return fmt.Errorf("admin: exposing %s needs Config.UI (app.EntityUI(ext)): the admin draws entity screens with it", entityNames(b.ents))
	}
	b.ui = b.cfg.UI.WithAPIPath(func(e *entity.Entity) (string, bool) {
		if b.writable(e) {
			return b.apiBase(e), true
		}
		return "", false
	}).WithRecordPath(func(e *entity.Entity) (string, bool) {
		if b.exposed(e) {
			return b.entityBase(e), true
		}
		return "", false
	}).WithActorName(b.actorName)
	return nil
}

func (b *Battery) initSavedViews() error {
	if !b.cfg.SavedViews {
		return nil
	}
	sv, err := newSavedViews(context.Background(), b.db, b.cfg.SavedViewsTable)
	if err != nil {
		return fmt.Errorf("admin: saved views: %w", err)
	}
	b.savedViews = sv
	if b.ui != nil {
		b.ui = b.ui.WithSavedViews(sv)
	}
	return nil
}

func (b *Battery) initBulkJobs() {
	if b.cfg.BulkJobs == nil {
		return
	}
	b.cfg.BulkJobs.setAdmit(b.admitJob)
	jobsUI := b.jobsUI()
	b.cfg.BulkJobs.Bind(jobsUI)
	if n, err := jobsUI.ResumeBulkJobs(context.Background(), entityui.BulkResumeGrace); err != nil {
		b.logger().Error("admin: resume bulk jobs", "resumed", n, "error", err)
	} else if n > 0 {
		b.logger().Info("admin: resumed bulk jobs", "count", n)
	}
}

func (b *Battery) jobsUI() *entityui.UI {
	app := b.cfg.UI
	return app.WithAPIPath(func(e *entity.Entity) (string, bool) {
		if b.writable(e) {
			return b.apiBase(e), true
		}
		if b.exposed(e) {
			return "", false
		}
		return app.WritePath(e)
	})
}

// SavedViews returns the saved views store, or nil when Config.SavedViews is off.
func (b *Battery) SavedViews() entityui.SavedViewStore { return b.savedViews }

func (b *Battery) checkConfig() error {
	for _, fn := range []func() error{
		b.checkEntityIcons, b.checkPages, b.checkCards, b.checkMetrics,
		b.checkDashboardNew, b.checkAttention, b.checkLinks,
		func() error { return checkEmailPreviews(b.cfg.EmailPreviews) },
		b.checkFeatureConfig,
	} {
		if err := fn(); err != nil {
			return err
		}
	}
	return nil
}

func (b *Battery) checkEntityIcons() error {
	for _, e := range b.ents {
		if n := navOf(e); n != nil {
			if err := checkIcon(n.Icon, "entity "+e.GetName()); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkPage(i int, p Page, seen map[string]bool) error {
	if !strings.HasPrefix(p.Path, "/") || strings.HasPrefix(p.Path, "//") || strings.ContainsAny(p.Path, "?#\\") {
		return fmt.Errorf("admin: Pages[%d].Path %q must be a path under the admin, starting with /", i, p.Path)
	}
	if reservedPagePath(p.Path) {
		return fmt.Errorf("admin: Pages[%d].Path %q is one of the admin's own paths", i, p.Path)
	}
	if seen[p.Path] {
		return fmt.Errorf("admin: Pages[%d].Path %q is used twice", i, p.Path)
	}
	seen[p.Path] = true
	if p.Build == nil {
		return fmt.Errorf("admin: Pages[%d] (%s) has no Build", i, p.Path)
	}
	if p.Title.IsZero() {
		return fmt.Errorf("admin: Pages[%d] (%s) has no Title", i, p.Path)
	}
	if p.Nav != nil {
		return checkIcon(p.Nav.Icon, "page "+p.Path)
	}
	return nil
}

func (b *Battery) checkPages() error {
	seen := map[string]bool{}
	for i, p := range b.cfg.Pages {
		if err := checkPage(i, p, seen); err != nil {
			return err
		}
	}
	return nil
}

func (b *Battery) checkCards() error {
	keys := map[string]bool{}
	for i, c := range b.cfg.Cards {
		switch {
		case !entity.ValidKey(c.Key):
			return fmt.Errorf("admin: Cards[%d].Key %q must be a lowercase slug", i, c.Key)
		case keys[c.Key]:
			return fmt.Errorf("admin: Cards[%d].Key %q is used twice", i, c.Key)
		case c.Build == nil || c.Title.IsZero():
			return fmt.Errorf("admin: Cards[%d] (%s) needs a Title and a Build", i, c.Key)
		case c.Poll < 0:
			return fmt.Errorf("admin: Cards[%d] (%s) has a negative Poll", i, c.Key)
		}
		keys[c.Key] = true
	}
	return nil
}

func (b *Battery) checkMetrics() error {
	most := maxFigures
	if b.cfg.Queue != nil {
		most--
	}
	if len(b.cfg.Metrics) > most {
		return fmt.Errorf("admin: Metrics holds %d figures; the strip takes at most %d (%d, less one for the Failed jobs figure a Queue adds)", len(b.cfg.Metrics), most, maxFigures)
	}
	for i, m := range b.cfg.Metrics {
		if err := b.checkMetric(m, ""); err != nil {
			return fmt.Errorf("admin: Metrics[%d]: %w", i, err)
		}
	}
	return nil
}

func (b *Battery) checkDashboardNew() error {
	if n := b.cfg.DashboardNew; n != "" {
		if _, ok := b.exposedNamed(n); !ok {
			return fmt.Errorf("admin: DashboardNew %q is not an entity the admin exposes", n)
		}
	}
	return nil
}

func (b *Battery) checkAttention() error {
	for i, w := range b.cfg.Attention {
		if err := b.checkWatch(w); err != nil {
			return fmt.Errorf("admin: Attention[%d] %w", i, err)
		}
	}
	return nil
}

func (b *Battery) checkLinks() error {
	for i, l := range b.cfg.Links {
		if l.Label.IsZero() || !strings.HasPrefix(l.Href, "/") || strings.HasPrefix(l.Href, "//") {
			return fmt.Errorf("admin: Links[%d] needs a Label and a same-origin Href", i)
		}
		if err := checkIcon(l.Icon, "link "+l.Label.English()); err != nil {
			return err
		}
	}
	return nil
}

func (b *Battery) checkFeatureConfig() error {
	if !savedViewsTableRe.MatchString(b.cfg.SavedViewsTable) {
		return fmt.Errorf("admin: SavedViewsTable %q must be a lowercase identifier ([a-z_][a-z0-9_]*)", b.cfg.SavedViewsTable)
	}
	if b.cfg.SavedViews && b.db == nil {
		return errors.New("admin: Config.SavedViews needs Config.DB or an app database")
	}
	if b.cfg.BulkJobs != nil && b.cfg.UI == nil {
		return errors.New("admin: Config.BulkJobs needs Config.UI (app.EntityUI with Extensions.Jobs = the same runner): the jobs run the entity screens' bulk actions")
	}
	return nil
}

func checkIcon(name, owner string) error {
	if name != "" && !ui.IconRegistered(name) {
		return fmt.Errorf("admin: %s names icon %q, which the kit does not register (ui.RegisterIcon adds one)", owner, name)
	}
	return nil
}

func entityNames(ents []*entity.Entity) string {
	names := make([]string, len(ents))
	for i, e := range ents {
		names[i] = e.GetName()
	}
	return strings.Join(names, ", ")
}

func (b *Battery) refuseBodyError(w http.ResponseWriter, r *http.Request, page string, err error) {
	if bodylimit.TooLarge(err) {
		b.refuse(w, r, page, http.StatusRequestEntityTooLarge, "body-too-large")
		return
	}
	b.refuse(w, r, page, http.StatusBadRequest, "bad-input")
}

// CheckDeployShape asks the Jobs page's queue and the bulk jobs' queue, once when they are the same queue.
func (b *Battery) CheckDeployShape(shape deploy.Shape) []deploy.Finding {
	out := deploy.Ask(b.cfg.Queue, shape)
	if b.cfg.BulkJobs != nil && !deploy.Same(b.cfg.BulkJobs.q, b.cfg.Queue) {
		out = append(out, b.cfg.BulkJobs.CheckDeployShape(shape)...)
	}
	return out
}

func stackLG(parts ...render.HTML) render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapLG}, parts...)
}

func pageHeader(ctx context.Context, title, sub i18n.Phrase, actions render.HTML) render.HTML {
	return ui.PageHeader(ui.PageHeaderConfig{Title: title.Text(ctx), Subtitle: sub.Text(ctx), Actions: actions})
}

func callout(variant ui.StatusVariant, msg string) render.HTML {
	return ui.Callout(ui.CalloutConfig{Variant: variant}, render.Text(msg))
}

func badge(label string, variant ui.StatusVariant) render.HTML {
	return ui.StatusBadge(ui.StatusBadgeConfig{Label: label, Variant: variant})
}

func mutedText(s string) render.HTML { return ui.Muted(render.Text(s)) }

func hiddenInput(name, value string) render.HTML {
	return html.Input(html.InputConfig{Type: "hidden", Name: name, Value: value})
}

func card2(heading string, body ...render.HTML) render.HTML {
	return ui.Card(ui.CardConfig{Heading: heading, HeadingLevel: 2}, body...)
}

func clusterCenter(gap ui.Gap, parts ...render.HTML) render.HTML {
	return ui.Cluster(ui.ClusterConfig{Gap: gap, Align: ui.AlignCenter}, parts...)
}

func tagCluster(ctx context.Context, labels []string) render.HTML {
	if len(labels) == 0 {
		return ""
	}
	tags := make([]render.HTML, len(labels))
	for i, l := range labels {
		tags[i] = ui.Tag(ui.TagConfig{Ctx: ctx, Label: l})
	}
	return ui.Cluster(ui.ClusterConfig{Gap: ui.GapXS}, tags...)
}

func ctxQuery(ctx context.Context) url.Values {
	if r := appui.RequestFromContext(ctx); r != nil {
		return r.URL.Query()
	}
	return nil
}

func pageWithQuery(base string, q url.Values) string {
	if encoded := q.Encode(); encoded != "" {
		return base + "?" + encoded
	}
	return base
}

func groupLabel(ctx context.Context, g string) string {
	if g != "" {
		return i18nui.NavGroupLabel(ctx, nil, g, "")
	}
	return i18nui.AdminEntities.Text(ctx)
}
