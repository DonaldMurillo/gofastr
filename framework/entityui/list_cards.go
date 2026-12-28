package entityui

import (
	"cmp"
	"context"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/internal/fieldtext"
)

func (b *ListBuilder) cards(ctx context.Context, s *listState, rows []map[string]any, total int, known bool, page int) render.HTML {
	if len(rows) == 0 {
		return ui.EmptyState(b.emptyState(ctx, s))
	}
	card := cardFieldsOf(s)
	labels := b.ui.resolveRowLabels(ctx, s, rows, append([]string{card.title, card.subtitle, card.badge}, card.meta...))
	cards := make([]render.HTML, len(rows))
	noLinks := b.noLinks || s.deletedView
	for i, row := range rows {
		cards[i] = b.renderCard(ctx, s, card, labels, row, i, noLinks)
	}
	out := ui.Grid(ui.GridConfig{Min: "20rem", Gap: ui.GapMD}, cards...)
	if pg := b.paginationConfig(ctx, s, total, known, page); pg != nil {
		out = render.Join(out, ui.Pagination(*pg))
	}
	return out
}

func (b *ListBuilder) renderCard(ctx context.Context, s *listState, card cardFieldSet, labels labelResolver, row map[string]any, i int, noLinks bool) render.HTML {
	id := s.m.rowID(row)
	title := cmp.Or(b.cardPlain(ctx, s, labels, row, card.title), id)
	titleNode := render.Text(title)
	if !noLinks {
		titleNode = ui.Link(ui.LinkConfig{Href: s.recordHref(id), Text: title, Variant: ui.LinkTitle})
	}
	header := []render.HTML{titleNode}
	if badge := cardBadge(ctx, s, row, card.badge); badge != "" {
		header = append(header, badge)
	}
	head := ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter}, header...)
	if desc := b.cardPlain(ctx, s, labels, row, card.subtitle); desc != "" {
		head = ui.Stack(ui.StackConfig{Gap: ui.GapXS}, head, ui.Muted(render.Text(desc)))
	}
	var footer render.HTML
	if s.deletedView {
		footer = b.deletedActions(ctx, s, row)
	} else if !noLinks && !b.top {
		footer = b.rowActions(ctx, s, row, i)
	}
	body := render.Text(b.cardMetaLine(ctx, s, labels, row, card.meta))
	return ui.Card(ui.CardConfig{Header: head, Footer: footer}, html.Span(html.TextConfig{ExtraAttrs: html.Attrs{"data-cui-internal": ""}}, body))
}

func (b *ListBuilder) cardPlain(ctx context.Context, s *listState, labels labelResolver, row map[string]any, field string) string {
	if field == "" {
		return ""
	}
	if f, ok := s.m.field(field); ok {
		return b.ui.plainText(ctx, s, labels, f, row, field)
	}
	return ""
}

func cardBadge(ctx context.Context, s *listState, row map[string]any, field string) render.HTML {
	if field == "" {
		return ""
	}
	f, ok := s.m.field(field)
	if !ok || f.Type != schema.Enum {
		return ""
	}
	if v := fieldtext.Cell(s.m.rowValue(row, field)); v != "" {
		return ui.StatusBadge(ui.StatusBadgeConfig{Label: s.m.valueLabel(ctx, field, v), Variant: enumVariant(v)})
	}
	return ""
}

func (b *ListBuilder) cardMetaLine(ctx context.Context, s *listState, labels labelResolver, row map[string]any, fields []string) string {
	var parts []string
	for _, name := range fields {
		if v := b.cardPlain(ctx, s, labels, row, name); v != "" {
			parts = append(parts, s.m.label(ctx, name)+": "+v)
		}
	}
	return strings.Join(parts, " · ")
}

func cardFieldsOf(s *listState) (out cardFieldSet) {
	if c := s.m.d.Card; c != nil {
		out = cardFieldSet{title: c.Title, subtitle: c.Subtitle, badge: c.Badge, meta: c.Meta}
	}
	out.title = cmp.Or(out.title, s.m.titleField())
	if s.m.d.Card == nil {
		out.badge = defaultCardBadge(s, out.title)
	}
	if len(out.meta) == 0 {
		out.meta = defaultCardMeta(s, out)
	}
	return out
}

func defaultCardBadge(s *listState, title string) string {
	for _, c := range s.columns {
		if f, ok := s.m.field(c); ok && f.Type == schema.Enum && c != title {
			return c
		}
	}
	return ""
}

func defaultCardMeta(s *listState, out cardFieldSet) []string {
	var meta []string
	for _, c := range s.columns {
		if c == out.title || c == out.subtitle || c == out.badge {
			continue
		}
		meta = append(meta, c)
		if len(meta) == 3 {
			break
		}
	}
	return meta
}

type cardFieldSet struct {
	title, subtitle, badge string
	meta                   []string
}
