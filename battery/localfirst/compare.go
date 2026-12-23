package localfirst

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/hook"
)

const (
	firstPage = 16
	maxPage   = filter.MaxINListEntries
	pageBytes = 1 << 20
)

// listing is the rows of an entity a caller may read, with JSON while all of it fits an answer.
type listing struct {
	rows  []row
	bytes int
	whole bool
	deep  bool // a row is left out, for no answer can hold it
}

func (l *listing) add(r row) {
	if tooDeep(r.Row) {
		l.deep = true
		return
	}
	l.bytes += r.size
	if l.whole && l.bytes > answerBytes {
		l.whole = false
		for i := range l.rows {
			l.rows[i].Row = nil
		}
	}
	if !l.whole {
		r.Row = nil
	}
	l.rows = append(l.rows, r)
}

// tooMuch is why a browser cannot hold what its person may read of an entity.
type tooMuch struct {
	why i18n.Phrase
	max int
}

func (e *tooMuch) Error() string { return "localfirst: " + e.why.Format(map[string]any{"max": e.max}) }

// compare puts in out the buckets whose rows differ from the copy's, as many as an answer holds.
func (s *server) compare(ctx context.Context, req *syncRequest, out *syncResponse) {
	out.Buckets, out.Bits = map[string][]bucket{}, map[string]int{}
	size, from := 0, req.From
	if from != nil && s.entity(from.Entity) == nil {
		from = nil // an older build of this server had it, or its module went off
	}
	for _, e := range s.entities {
		h, ok := req.Have[e.name]
		if !ok || from != nil && from.Entity != e.name {
			continue
		}
		s.compareOne(ctx, e, h, from, &size, out)
		if from = nil; out.Next != nil || ctx.Err() != nil {
			return
		}
	}
}

func (s *server) compareOne(ctx context.Context, e *replicated, h held, from *cursor, size *int, out *syncResponse) {
	l, err := s.list(ctx, e)
	var picked []bucket
	if err == nil {
		picked, out.Next = l.pick(e.name, h, from, size)
		err = e.fill(ctx, l, picked)
	}
	if err != nil {
		out.Problem = cmp.Or(out.Problem, s.leaveOut(ctx, e, err))
		return
	}
	out.Buckets[e.name], out.Bits[e.name] = picked, bitsFor(len(l.rows), l.bytes)
	if l.deep {
		out.Problem = cmp.Or(out.Problem, reasonTooDeep.Text(ctx, map[string]any{"entity": e.name}))
	}
}

func (s *server) leaveOut(ctx context.Context, e *replicated, err error) string {
	if much, ok := errors.AsType[*tooMuch](err); ok {
		s.app.Logger().ErrorContext(ctx, "localfirst: a user may read more of an entity than a browser copy holds", "entity", e.name, "max", much.max,
			"fix", "narrow what they read with the entity's Scope, or raise Config.MaxRows or Config.MaxBytes")
		return much.why.Text(ctx, map[string]any{"entity": e.name, "max": much.max})
	}
	if ctx.Err() == nil {
		s.app.Logger().ErrorContext(ctx, "localfirst: read an entity for a sync", "entity", e.name, "err", err)
	}
	return reasonUnread.Text(ctx, map[string]any{"entity": e.name})
}

// pick is the buckets, from where the last answer ended, whose rows h does not hold, and where
// the next answer goes on once size is enough for one.
func (l *listing) pick(entity string, h held, from *cursor, size *int) (picked []bucket, next *cursor) {
	fine := max(bitsFor(len(l.rows), l.bytes), h.Bits)
	now := digests(l.rows, h.Bits)
	for n, rows := range split(l.rows, fine) {
		if coarse := n >> (fine - h.Bits); now[coarse] == h.Digests[coarse] || from != nil && from.passed(fine, n) {
			continue
		}
		if *size > answerBytes {
			return picked, &cursor{Entity: entity, Bits: fine, N: n}
		}
		for _, r := range rows {
			*size += r.size
		}
		picked = append(picked, bucket{Bits: fine, N: n, Rows: rows})
	}
	return picked, nil
}

// list reads the rows a page at a time.
func (s *server) list(ctx context.Context, e *replicated) (*listing, error) {
	l := &listing{whole: true}
	if s.entity(e.name) == nil || !e.ch.CanReadScoped(ctx) {
		return l, nil
	}
	var after *filter.Predicate
	for n := firstPage; ; {
		page, err := e.page(ctx, after, n)
		if refusesReader(err) {
			return &listing{whole: true}, nil
		}
		if err != nil {
			return nil, err
		}
		size := 0
		for _, r := range page {
			l.add(r)
			size += r.size
		}
		switch {
		case len(l.rows) > s.maxRows:
			return nil, &tooMuch{reasonTooManyRows, s.maxRows}
		case l.bytes > s.maxBytes:
			return nil, &tooMuch{reasonTooManyBytes, s.maxBytes >> 20}
		case len(page) < n:
			return l, nil
		}
		last, err := e.last(ctx, page)
		if err != nil {
			return nil, err
		}
		after = &filter.Predicate{Field: e.ent.KeyColumns()[0], Op: filter.OpGt, Value: last}
		n = min(8*n, maxPage, 1+pageBytes/(1+size/len(page)))
	}
}

// last is the key that page ends at, which a read hook may have put anywhere in it.
func (e *replicated) last(ctx context.Context, page []row) (string, error) {
	if e.ch.Hooks == nil || len(e.ch.Hooks.HooksFor(hook.AfterList)) == 0 {
		return page[len(page)-1].ID, nil
	}
	key, ids := e.ent.KeyColumns()[0], make([]string, len(page))
	for i, r := range page {
		ids[i] = r.ID
	}
	found, err := e.ch.ListAll(ctx, crud.ListOptions{Fields: []string{key}, Limit: 1,
		Where: &filter.Predicate{Field: key, Op: filter.OpIn, Values: ids}, Sorts: []filter.ParsedSort{{Field: key, Desc: true}}})
	switch {
	case err != nil:
		return "", fmt.Errorf("read %s: %w", e.name, err)
	case len(found) == 0:
		return "", fmt.Errorf("read %s: a page of it is gone", e.name)
	}
	return fmt.Sprint(found[0][e.keyWire()]), nil
}

// refusesReader reports a read hook's word that the caller may read none of an entity's rows.
func refusesReader(err error) bool {
	fail, ok := errors.AsType[*handler.Error](err)
	return ok && fail.Code == http.StatusForbidden || errors.Is(err, crud.ErrForbidden)
}

// fill gives rows their JSON when l has it no more, and leaves out one that is gone since.
func (e *replicated) fill(ctx context.Context, l *listing, buckets []bucket) error {
	if l.whole {
		return nil
	}
	var rows []row
	for _, b := range buckets {
		rows = append(rows, b.Rows...)
	}
	now := map[string]row{}
	for len(rows) > 0 {
		n := firstPart(rows)
		if err := e.again(ctx, rows[:n], now); err != nil {
			return err
		}
		rows = rows[n:]
	}
	for i, b := range buckets {
		filled := make([]row, 0, len(b.Rows))
		for _, r := range b.Rows {
			if r, ok := now[r.ID]; ok && !tooDeep(r.Row) {
				filled = append(filled, r)
			}
		}
		buckets[i].Rows = filled
	}
	return nil
}

func (e *replicated) again(ctx context.Context, rows []row, now map[string]row) error {
	ids := make([]string, len(rows))
	for i, r := range rows {
		ids[i] = r.ID
	}
	page, err := e.page(ctx, &filter.Predicate{Field: e.ent.KeyColumns()[0], Op: filter.OpIn, Values: ids}, len(ids))
	for _, r := range page {
		now[r.ID] = r
	}
	return err
}

// firstPart is how many of rows to read at once.
func firstPart(rows []row) int {
	size := 0
	for i, r := range rows {
		if size += r.size; size >= pageBytes || i+1 == maxPage {
			return i + 1
		}
	}
	return len(rows)
}

// page is the first n rows that where allows, in the order of their keys.
func (e *replicated) page(ctx context.Context, where *filter.Predicate, n int) ([]row, error) {
	found, err := e.ch.ListAll(crud.WithReadHooks(ctx), crud.ListOptions{Where: where, Sorts: []filter.ParsedSort{{Field: e.ent.KeyColumns()[0]}}, Limit: n})
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", e.name, err)
	}
	out := make([]row, 0, len(found))
	for _, r := range found {
		// A key a read hook adds is no column, so a copy cannot keep it.
		maps.DeleteFunc(r, func(name string, _ any) bool { return !e.kept[name] })
		raw, err := json.Marshal(r)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", e.name, err)
		}
		out = append(out, row{ID: fmt.Sprint(r[e.keyWire()]), Version: versionOf(raw), Row: raw, size: len(raw)})
	}
	return out, nil
}
