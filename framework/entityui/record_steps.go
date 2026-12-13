package entityui

import (
	"context"
	"log/slog"
	"net/url"

	appui "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

// Steps turns on the drawer's previous and next record over list, the
// list the drawer opens from, in the order that list shows its rows. Only
// a drawer over this entity's list at Base draws them. Off by default; a
// nil list turns it off.
func (b *RecordBuilder) Steps(list *ListBuilder) *RecordBuilder { b.steps = list; return b }

func (u *UI) neighbours(ctx context.Context, m *meta, list *ListBuilder, base, id string) (prev, next string) {
	s, ok := stepListState(ctx, m, list, base)
	if !ok {
		return "", ""
	}
	where, err := s.predicate(list)
	if err != nil {
		return "", ""
	}
	rows, err := m.listRows(ctx, crud.ListOptions{
		Where:   where,
		Filters: s.facetFilters(),
		Search:  s.search,
		Fields:  m.keys,
		Sorts:   s.sorts,
		Limit:   EveryMatchCap,
	})
	if err != nil {
		slog.WarnContext(ctx, "entityui: record steps", "entity", m.name, "error", err)
		return "", ""
	}
	return stepNeighbours(ctx, m, rows, base, id)
}

func stepListState(ctx context.Context, m *meta, list *ListBuilder, base string) (*listState, bool) {
	if list.entity != m.name || appui.OverlayOriginFromContext(ctx) != base {
		return nil, false
	}
	if list.key != "" && !entity.ValidKey(list.key) {
		return nil, false
	}
	q := appui.OverlayOriginQueryFromContext(ctx)
	if q == nil {
		q = url.Values{}
	}
	s := &listState{m: m, key: list.key, p: listParamsFor(list.key), pins: list.where, q: q}
	if err := s.resolveColumns(list); err != nil {
		return nil, false
	}
	if err := list.openSaved(ctx, s); err != nil || s.savedGone {
		return nil, false
	}
	if err := list.narrow(ctx, s); err != nil || s.filterBad {
		return nil, false
	}
	s.resolveSort(list)
	return s, true
}

func stepNeighbours(ctx context.Context, m *meta, rows []map[string]any, base, id string) (prev, next string) {
	idx := -1
	for i, row := range rows {
		if m.rowID(row) == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return "", ""
	}
	for j := idx - 1; j >= 0; j-- {
		if rid := m.rowID(rows[j]); m.lookupRecord(ctx, rid, rows[j]) != nil {
			prev = under(base, m.idPath(rid))
			break
		}
	}
	for j := idx + 1; j < len(rows); j++ {
		if rid := m.rowID(rows[j]); m.lookupRecord(ctx, rid, rows[j]) != nil {
			next = under(base, m.idPath(rid))
			break
		}
	}
	return prev, next
}
