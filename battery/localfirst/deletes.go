package localfirst

import (
	"context"
	"encoding/json"
)

// addDeletes puts the deletes, in their order, in the request that has the last
// of the other changes, or in one after it: with a row the server may delete
// what points at it, and it takes no new row that points at one that is gone.
func (b *batch) addDeletes(ctx context.Context) error {
	if len(b.gone) == 0 {
		return nil
	}
	changed, err := scan(ctx, b.tx, scanKey, `SELECT entity, id FROM _localfirst_dirty ORDER BY last, id`)
	if err != nil {
		return err
	}
	needed := map[key]bool{}
	for _, k := range changed {
		if err := b.need(ctx, k, needed); err != nil {
			return err
		}
	}
	for _, k := range changed {
		s, isDelete := b.gone[k]
		if !isDelete {
			continue
		}
		if sent, waits := needed[k]; waits {
			b.out.more = b.out.more || sent
			continue
		}
		at, err := b.add(ctx, s)
		if err != nil {
			return err
		}
		if at == noRoom {
			b.out.more = true
			return nil
		}
	}
	return nil
}

// need adds the rows that k's change, which is not saved yet, needs on the
// server. It is true for a change in this request: the next can go by whether
// it was saved.
func (b *batch) need(ctx context.Context, k key, needed map[key]bool) error {
	e := b.d.entity(k.entity)
	if e == nil || len(e.links) == 0 {
		return nil
	}
	here, err := e.local(ctx, k.id)
	if err != nil {
		return err
	}
	base, err := readBase(ctx, b.tx, k)
	if err != nil {
		return err
	}
	for _, p := range e.leaves(here, base) {
		needed[p] = needed[p] || b.placed[k] == included
	}
	return nil
}

// leaves is the rows that here, a new row, points at, or that base does and
// here does not.
func (e *replicated) leaves(here map[string]json.RawMessage, base *baseRow) (out []key) {
	if here == nil {
		return nil
	}
	for link := range e.links {
		now, points := e.pointsAt(link, here)
		if base != nil {
			was, pointed := e.pointsAt(link, base.row)
			if !pointed || was == now {
				continue
			}
			now, points = was, true
		}
		if points {
			out = append(out, now)
		}
	}
	return out
}
