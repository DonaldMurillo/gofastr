package consent

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"

	coreapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

// Banner asks a visitor who has no valid choice and loads the granted scripts for one who has. Mount
// it as a route area, l.RouteArea("consent", b.Banner): it names the page the choice returns to.
func (b *Battery) Banner(ctx context.Context, _ coreapp.Match) render.HTML {
	if uihost.IsStaticExport(ctx) {
		return ""
	}
	r := coreapp.RequestFromContext(ctx)
	if c := b.Choice(r); c.Made {
		return b.scriptTags(c.Granted)
	}
	if b.cfg.Mode == Consent && b.onPolicyPage(ctx, r) {
		return ""
	}
	return ui.ConsentBanner(b.bannerConfig(ctx, currentPage(ctx, r), Choice{}))
}

func (b *Battery) onPolicyPage(ctx context.Context, r *http.Request) bool {
	if r == nil || r.URL == nil {
		return false
	}
	u, err := r.URL.Parse(b.cfg.PolicyHref)
	if err != nil || u.Host != "" && !sameHost(u, r.Host) {
		return false
	}
	set, _, _ := i18n.PathLocale(ctx)
	return slices.ContainsFunc(set.All(), func(tag string) bool { return set.Path(tag, r.URL.Path) == u.Path })
}

func sameHost(u *url.URL, host string) bool {
	own := url.URL{Scheme: u.Scheme, Host: host}
	return strings.EqualFold(u.Hostname(), own.Hostname()) && portOf(u) == portOf(&own)
}

func portOf(u *url.URL) string {
	port := strings.TrimLeft(u.Port(), "0")
	if port == map[string]string{"http": "80", "https": "443"}[u.Scheme] {
		return ""
	}
	return port
}

// currentPage is r's address with its query and the locale prefix the router took off.
func currentPage(ctx context.Context, r *http.Request) string {
	if r == nil || r.URL == nil {
		return "/"
	}
	_, tag, _ := i18n.PathLocale(ctx)
	return i18n.LocalePath(ctx, tag, r.URL.RequestURI())
}

// SettingsLink links the cookie policy page.
func (b *Battery) SettingsLink(ctx context.Context) render.HTML {
	return ui.Link(ui.LinkConfig{Href: b.cfg.PolicyHref, Text: phraseSettings.Text(ctx)})
}

func (b *Battery) bannerConfig(ctx context.Context, ret string, c Choice) ui.ConsentBannerConfig {
	cfg := ui.ConsentBannerConfig{
		Ctx:        ctx,
		PolicyHref: b.cfg.PolicyHref,
		Action:     Path,
		Return:     ret,
		Policy:     b.cfg.PolicyVersion,
	}
	if b.cfg.Mode == NoticeOnly {
		cfg.Notice = true
		cfg.Title, cfg.Body = phraseNoticeTitle.Text(ctx), phraseNoticeBody.Text(ctx)
		return cfg
	}
	cfg.Title, cfg.Body = phraseConsentTitle.Text(ctx), phraseConsentBody.Text(ctx)
	cfg.Categories = append(cfg.Categories, ui.ConsentCategory{
		Name: necessaryName, Label: phraseNecessary.Text(ctx), Help: b.cfg.NecessaryDescription, Locked: true,
	})
	for _, cat := range b.cfg.Categories {
		cfg.Categories = append(cfg.Categories, ui.ConsentCategory{
			Name: cat.Name, Label: cat.Label, Help: cat.Description, Checked: slices.Contains(c.Granted, cat.Name),
		})
	}
	return cfg
}

func (b *Battery) scriptTags(granted []string) render.HTML {
	var out []render.HTML
	for _, s := range b.cfg.Scripts {
		if slices.Contains(granted, s.Category) {
			out = append(out, render.Tag("script", map[string]string{"defer": "", "src": uihost.ScriptURL(s.path(), s.JS)}))
		}
	}
	return render.Join(out...)
}
