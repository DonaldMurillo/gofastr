package entityui

import (
	"context"
	"net/url"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func (s *listState) parseColsNames() []string {
	var out []string
	for _, v := range s.q[s.p.cols] {
		for name := range strings.SplitSeq(v, ",") {
			if name = strings.TrimSpace(name); name != "" {
				out = append(out, name)
			}
		}
	}
	return out
}

func (s *listState) validColsNames(names []string) bool {
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		if _, ok := s.m.field(name); !ok || s.m.omitted(name) || seen[name] {
			return false
		}
		seen[name] = true
	}
	return true
}

func (s *listState) applyColsParam() {
	names := s.parseColsNames()
	if len(names) == 0 || !s.validColsNames(names) {
		return
	}
	for _, name := range names {
		if !slices.Contains(s.available, name) {
			return
		}
	}
	s.setColumns(names)
}

func (s *listState) setColumns(names []string) {
	if tf := s.m.titleField(); tf != "" && slices.Contains(s.available, tf) && !slices.Contains(names, tf) {
		names = append([]string{tf}, names...)
	}
	s.columns = names
}

func (b *ListBuilder) columnsMenu(ctx context.Context, s *listState) render.HTML {
	if !b.colsMenu || len(s.available) == 0 {
		return ""
	}
	tf := s.m.titleField()
	order, shown, shownOrder := columnPickerOrder(s, tf)
	href := func(names []string) string {
		q := s.carryWithSort(s.p.cols)
		q.Set(s.p.cols, strings.Join(names, ","))
		return listHref(s.path, q)
	}
	cols := make([]ui.ColumnChoice, len(order))
	for i, name := range order {
		cols[i] = columnChoice(ctx, s.m, order, shown, shownOrder, tf, name, href)
	}
	return ui.ColumnPicker(ui.ColumnPickerConfig{
		ID: "eui-" + listIDSafe(s.key, s.m.name) + "-cols", Label: i18nui.EntityColumns.Text(ctx),
		Columns: cols, ResetHref: s.dropColsHref(), ResetLabel: i18nui.FilterReset.Text(ctx), Ctx: ctx,
	})
}

func columnPickerOrder(s *listState, tf string) (order []string, shown map[string]bool, shownOrder []string) {
	shown = make(map[string]bool, len(s.columns))
	for _, c := range s.columns {
		shown[c] = true
	}
	order = make([]string, 0, len(s.available))
	for _, c := range s.columns {
		if slices.Contains(s.available, c) {
			order = append(order, c)
		}
	}
	if tf != "" && !shown[tf] && slices.Contains(s.available, tf) {
		order, shown[tf] = append(order, tf), true
	}
	for _, c := range s.available {
		if !shown[c] {
			order = append(order, c)
		}
	}
	for _, c := range order {
		if shown[c] {
			shownOrder = append(shownOrder, c)
		}
	}
	return order, shown, shownOrder
}

func columnChoice(ctx context.Context, m *meta, order []string, shown map[string]bool, shownOrder []string, tf, name string, href func([]string) string) ui.ColumnChoice {
	c := ui.ColumnChoice{Label: m.label(ctx, name), Shown: shown[name], Locked: tf != "" && name == tf}
	if !c.Locked {
		next := make([]string, 0, len(order))
		for _, o := range order {
			if (o == name) != shown[o] {
				next = append(next, o)
			}
		}
		c.ToggleHref = href(next)
	}
	if i := slices.Index(shownOrder, name); i >= 0 {
		if i > 0 {
			c.UpHref = href(swapped(shownOrder, i, i-1))
		}
		if i < len(shownOrder)-1 {
			c.DownHref = href(swapped(shownOrder, i, i+1))
		}
	}
	return c
}

func swapped(names []string, i, j int) []string {
	out := slices.Clone(names)
	out[i], out[j] = out[j], out[i]
	return out
}

func (s *listState) dropColsHref() string { return listHref(s.path, s.carryWithSort(s.p.cols)) }

func (s *listState) carryWithSort(exclude ...string) url.Values {
	q := s.carry(exclude...)
	for _, k := range []string{s.p.sort, s.p.dir} {
		if v := strings.TrimSpace(s.q.Get(k)); v != "" {
			q.Set(k, v)
		}
	}
	return q
}
