package admin

import (
	"context"
	"net/http"
	"strings"

	appui "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/internal/listfilter"
)

const (
	maxPaletteBody  int64 = 4 << 10
	maxPaletteQuery       = 200
	paletteRecords        = 5
	paletteCap            = 20
)

func (b *Battery) handlePalette(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxPaletteBody)
	if err := r.ParseForm(); err != nil {
		i18n.HTTPError(w, r, http.StatusBadRequest, i18n.StatusPhrase(http.StatusBadRequest))
		return
	}
	ctx := appui.WithRequest(r.Context(), r)
	cmds := b.paletteCommands(ctx, r.PostFormValue("q"))
	writeHTML(w, ui.PaletteResults(ctx, paletteName, cmds, i18nui.AdminPaletteEmpty.Text(ctx)))
}

func (b *Battery) renderSearch(ctx context.Context, _ map[string]string) render.HTML {
	q, dropped := "", false
	if r := appui.RequestFromContext(ctx); r != nil {
		q = r.URL.Query().Get("q")
		dropped = listfilter.DroppedNarrowing(r.URL.RawQuery, func(name string) bool { return name == "q" })
	}
	label := i18nui.AdminSearch.Text(ctx)
	parts := []render.HTML{
		ui.PageHeader(ui.PageHeaderConfig{Title: label}),
		ui.FilterToolbar(ui.FilterToolbarConfig{
			Action: b.cfg.PathPrefix + "/search", HideReset: true, Ctx: ctx,
			Search: &ui.FilterSearch{Name: "q", Value: q, Placeholder: label, Label: label},
		}),
	}
	if dropped {
		parts = append(parts, listfilter.Warning(ctx))
	}
	cmds := b.paletteCommands(ctx, q)
	if len(cmds) == 0 {
		return stackLG(append(parts, ui.EmptyState(ui.EmptyStateConfig{Title: i18nui.AdminPaletteEmpty.Text(ctx), HeadingLevel: 2}))...)
	}
	rows := make([]render.HTML, len(cmds))
	for i, c := range cmds {
		rows[i] = clusterCenter(ui.GapSM, ui.Link(ui.LinkConfig{Href: c.Href, Text: c.Label}), mutedText(c.Meta))
	}
	return stackLG(append(parts, ui.Stack(ui.StackConfig{Gap: ui.GapSM}, rows...))...)
}

func (b *Battery) paletteCommands(ctx context.Context, q string) []ui.PaletteCommand {
	q = strings.TrimSpace(q)
	if r := []rune(q); len(r) > maxPaletteQuery {
		q = string(r[:maxPaletteQuery])
	}
	needle := strings.ToLower(q)
	var out []ui.PaletteCommand
	add := func(c ui.PaletteCommand) {
		if len(out) < paletteCap && (needle == "" || strings.Contains(strings.ToLower(c.Label), needle)) {
			out = append(out, c)
		}
	}
	b.addPalettePages(ctx, add)
	b.addPaletteEntities(ctx, add)
	for _, c := range b.cfg.Commands {
		add(c)
	}
	if q == "" || !b.authorized(ctx) {
		return out
	}
	return b.appendPaletteRecords(ctx, q, out)
}

func (b *Battery) addPalettePages(ctx context.Context, add func(ui.PaletteCommand)) {
	page := i18nui.AdminPalettePage.Text(ctx)
	add(ui.PaletteCommand{Label: i18nui.AdminDashboard.Text(ctx), Href: b.cfg.PathPrefix, Meta: page})
	for _, it := range b.opsItems(ctx) {
		add(ui.PaletteCommand{Label: it.Label, Href: it.Href, Meta: page})
	}
	for _, p := range b.cfg.Pages {
		if b.pageAllows(ctx, p) {
			add(ui.PaletteCommand{Label: p.Title.Text(ctx), Href: b.cfg.PathPrefix + p.Path, Meta: page})
		}
	}
}

func (b *Battery) addPaletteEntities(ctx context.Context, add func(ui.PaletteCommand)) {
	authed := b.authorized(ctx)
	for _, e := range b.ents {
		plural := b.plural(ctx, e)
		add(ui.PaletteCommand{Label: plural, Href: b.entityBase(e), Meta: i18nui.AdminEntities.Text(ctx)})
		if authed && b.canCreateEntity(b.elevate(ctx), e) {
			add(ui.PaletteCommand{
				Label: i18nui.AdminPaletteNew.Text(ctx, map[string]any{"entity": b.singular(ctx, e)}),
				Href:  b.entityBase(e) + "/create", Meta: plural,
			})
		}
	}
}

func (b *Battery) appendPaletteRecords(ctx context.Context, q string, out []ui.PaletteCommand) []ui.PaletteCommand {
	rctx := b.elevate(ctx)
	for _, e := range b.ents {
		for _, m := range b.ui.SearchRecords(rctx, e.GetName(), q, paletteRecords) {
			if len(out) >= paletteCap {
				return out
			}
			if href := b.recordHref(e, m.ID); href != "" {
				out = append(out, ui.PaletteCommand{Label: m.Title, Href: href, Meta: b.singular(ctx, e)})
			}
		}
	}
	return out
}
