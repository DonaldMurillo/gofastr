package entityui

import (
	"cmp"
	"context"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/internal/fieldtext"
)

const (
	titleSep     = " · "
	maxTitleHops = 1
)

func (u *UI) rowTitles(ctx context.Context, m *meta, rows []map[string]any, hops int) []string {
	parts := make([][]string, len(rows))
	for _, name := range m.titleFields() {
		u.appendTitleField(ctx, m, rows, parts, name, hops)
	}
	out := make([]string, len(rows))
	for i, p := range parts {
		out[i] = strings.Join(p, titleSep)
	}
	return out
}

func (u *UI) appendTitleField(ctx context.Context, m *meta, rows []map[string]any, parts [][]string, name string, hops int) {
	f, ok := m.field(name)
	if !ok || m.hiddenFromCaller(f) {
		return
	}
	var labels map[string]string
	if f.Type == schema.Relation {
		if hops >= maxTitleHops {
			return
		}
		if labels = u.resolveLabelsAt(ctx, m, name, columnIDs(m, rows, name), hops+1); labels == nil {
			return
		}
	}
	for i, row := range rows {
		v := fieldtext.Cell(m.rowValue(row, name))
		if labels != nil {
			v = labels[v]
		}
		if v != "" {
			parts[i] = append(parts[i], v)
		}
	}
}

func (u *UI) recordTitle(ctx context.Context, m *meta, row map[string]any) string {
	return cmp.Or(u.rowTitles(ctx, m, []map[string]any{row}, 0)[0], m.singular(ctx))
}

func (u *UI) titleMap(ctx context.Context, m *meta, rows []map[string]any, hops int) map[string]string {
	titles := u.rowTitles(ctx, m, rows, hops)
	labels := make(map[string]string, len(rows))
	for i, row := range rows {
		if id := m.rowID(row); id != "" && canReadRecord(ctx, m.ch, id) {
			labels[id] = cmp.Or(titles[i], id)
		}
	}
	return labels
}

func columnIDs(m *meta, rows []map[string]any, col string) []string {
	ids, seen := make([]string, 0, len(rows)), make(map[string]bool, len(rows))
	for _, row := range rows {
		if v := fieldtext.Cell(m.rowValue(row, col)); v != "" && !seen[v] {
			seen[v] = true
			ids = append(ids, v)
		}
	}
	return ids
}

func (u *UI) pageTitles(ctx context.Context, s *listState, rows []map[string]any) {
	titles := u.rowTitles(ctx, s.m, rows, 0)
	s.titles = make(map[string]string, len(rows))
	for i, row := range rows {
		s.titles[s.m.rowID(row)] = titles[i]
	}
}

func (s *listState) rowTitle(ctx context.Context, row map[string]any) string {
	return cmp.Or(s.titles[s.m.rowID(row)], s.m.singular(ctx))
}
