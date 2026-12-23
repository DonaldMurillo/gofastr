package localfirst

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

// refusedChange is a change the server did not save. lost numbers one whose
// row is not here any more, and last is the last local change of any other.
type refusedChange struct {
	refusal
	op         op
	title      string
	last, lost int64
	failed     bool // on a fault of the server's, not refused
}

func (d *device) refusedChanges(ctx context.Context) (out []refusedChange, err error) {
	err = d.app.InTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if out, err = scan(ctx, tx, scanRefused, `SELECT d.last, 0, r.tries > 0, r.refusal, r.op `+refusedRows+` ORDER BY d.first, d.id`); err != nil {
			return err
		}
		for i := range out {
			if err := d.look(ctx, tx, &out[i]); err != nil {
				return err
			}
		}
		lost, err := scan(ctx, tx, scanRefused, `SELECT 0, n, 0, refusal, op FROM _localfirst_lost ORDER BY n`)
		for _, c := range lost {
			if err := d.nameLost(ctx, &c); err != nil {
				return err
			}
			out = append(out, c)
		}
		return err
	})
	return out, err
}

// nameLost titles a change with what is left of its row where the change itself
// does not name it.
func (d *device) nameLost(ctx context.Context, c *refusedChange) error {
	e := d.entity(c.Entity)
	if c.title = e.title(c.op.Set); c.title != "" || e == nil {
		return nil
	}
	here, err := e.local(ctx, c.ID)
	c.title = e.title(here)
	return err
}

func scanRefused(rs *sql.Rows) (c refusedChange, err error) {
	var no, o string
	if err := rs.Scan(&c.last, &c.lost, &c.failed, &no, &o); err != nil {
		return c, err
	}
	return c, errors.Join(json.Unmarshal([]byte(no), &c.refusal), json.Unmarshal([]byte(o), &c.op))
}

func (d *device) look(ctx context.Context, tx *sql.Tx, c *refusedChange) error {
	k := key{c.Entity, c.ID}
	now, err := d.diff(ctx, tx, k)
	if err != nil {
		return err
	}
	var row map[string]json.RawMessage
	if now != nil {
		c.op, row = now.op, now.row
	}
	if row == nil {
		base, err := readBase(ctx, tx, k)
		if err != nil || base == nil {
			return err
		}
		row = base.row
	}
	c.title = d.entity(c.Entity).title(row)
	return nil
}

func (e *replicated) title(row map[string]json.RawMessage) string {
	if e == nil {
		return ""
	}
	var parts []string
	for _, name := range e.titleFields() {
		var text string
		if wire := e.ch.WireKey(name); e.links[wire] == "" && json.Unmarshal(row[wire], &text) == nil && text != "" {
			parts = append(parts, text)
		}
	}
	return strings.Join(parts, " · ")
}

func (e *replicated) titleFields() []string {
	if d := e.ent.Config.Display; d != nil && len(d.TitleFields) > 0 {
		return d.TitleFields
	}
	fields := e.ent.GetFields()
	for _, name := range []string{"name", "title"} {
		if slices.ContainsFunc(fields, func(f schema.Field) bool { return f.Name == name }) {
			return []string{name}
		}
	}
	for _, f := range fields {
		if f.Type == schema.String && e.writable[e.ch.WireKey(f.Name)] {
			return []string{f.Name}
		}
	}
	return nil
}

// serveChange does what the person decided about one change. It reports false
// when it answered already.
func (d *device) serveChange(w http.ResponseWriter, r *http.Request) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	entity, id := r.FormValue("entity"), r.FormValue("id")
	n, err := strconv.ParseInt(r.FormValue("n"), 10, 64)
	if err != nil || !textsafe.Storable(entity) || !textsafe.Storable(id) {
		handler.WriteError(w, r, handler.Fail(http.StatusBadRequest, i18n.StatusPhrase(http.StatusBadRequest)))
		return false
	}
	switch r.FormValue("do") {
	case "undo":
		err = d.undo(r.Context(), key{entity, id}, n)
	case "dismiss":
		_, err = d.app.DB.ExecContext(r.Context(), `DELETE FROM _localfirst_lost WHERE n = $1`, n)
	default:
		_, err = d.app.DB.ExecContext(r.Context(), `DELETE FROM _localfirst_refused WHERE entity = $1 AND id = $2
			AND EXISTS (SELECT 1 FROM _localfirst_dirty WHERE entity = $1 AND id = $2 AND last = $3)`, entity, id, n)
	}
	if err != nil {
		d.fail(w, r, err)
	}
	return err == nil
}

// undo puts a refused row back as the server last confirmed it, unless it
// changed after the change the person was shown, which is number last.
func (d *device) undo(ctx context.Context, k key, last int64) error {
	e := d.entity(k.entity)
	if e == nil {
		return nil
	}
	return d.quiet(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var shown, sent bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 `+refusedRows+` AND r.entity = $1 AND r.id = $2 AND d.last = $3),
			EXISTS (SELECT 1 FROM _localfirst_sent WHERE entity = $1 AND id = $2)`, k.entity, k.id, last).Scan(&shown, &sent)
		if err != nil || !shown {
			return err
		}
		if !sent {
			return e.restore(ctx, tx, k)
		}
		// The server may save it yet, or have saved it. As a change of its own
		// the undoing is sent once that is known.
		if _, err := tx.ExecContext(ctx, `UPDATE _localfirst_state SET value = '0' WHERE key = 'applying'`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM _localfirst_refused WHERE entity = $1 AND id = $2`, k.entity, k.id); err != nil {
			return err
		}
		_, err = e.putBack(ctx, tx, k)
		return err
	})
}

func (e *replicated) restore(ctx context.Context, tx *sql.Tx, k key) error {
	base, err := e.putBack(ctx, tx, k)
	if err != nil {
		return err
	}
	if err := forgetRow(ctx, tx, k); err != nil || base == nil {
		return err
	}
	return writeBase(ctx, tx, k, *base)
}

// putBack gives a row its confirmed values and returns them, nil when it is
// gone: the server never had it, or another row here holds its unique value
// and the next sync brings it when that one lets go.
func (e *replicated) putBack(ctx context.Context, tx *sql.Tx, k key) (*baseRow, error) {
	base, err := readBase(ctx, tx, k)
	if err != nil {
		return nil, err
	}
	if base != nil {
		err = db.InSavepoint(ctx, tx, func(ctx context.Context, tx *sql.Tx) error { return e.putFields(ctx, base.row) })
		if !e.isTaken(ctx, err) {
			return base, err
		}
	}
	return nil, e.ch.Copy().Delete(ctx, k.id)
}

// ChangesScreen lists the changes the server refused, to mount at
// Config.ChangesPath.
func ChangesScreen(b *Battery) component.Component { return &changesScreen{b: b} }

type changesScreen struct {
	component.ContextOnly
	b *Battery
}

func (s *changesScreen) ScreenTitle(ctx context.Context) string { return phraseChangesTitle.Text(ctx) }

func (s *changesScreen) RenderCtx(ctx context.Context) render.HTML {
	title := phraseChangesTitle.Text(ctx)
	var list []refusedChange
	if s.b.device != nil {
		var err error
		if list, err = s.b.device.refusedChanges(ctx); err != nil {
			s.b.app.Logger().Error("localfirst: read the refused changes", "err", err)
			return titled(title, ui.Callout(ui.CalloutConfig{Variant: ui.StatusDanger, Standing: true}, render.Text(phraseChangesUnread.Text(ctx))))
		}
	}
	if len(list) == 0 {
		return titled(title, ui.EmptyState(ui.EmptyStateConfig{Title: phraseChangesNone.Text(ctx), HeadingLevel: 2}))
	}
	body := []render.HTML{html.Paragraph(html.TextConfig{}, render.Text(phraseChangesBody.Text(ctx)))}
	for _, c := range list {
		body = append(body, s.card(ctx, c))
	}
	return titled(title, body...)
}

func (s *changesScreen) card(ctx context.Context, c refusedChange) render.HTML {
	kind, label := s.names(ctx, c.Entity)
	heading := kind
	if c.title != "" {
		heading += ": " + c.title
	}
	body := []render.HTML{ui.Callout(ui.CalloutConfig{Variant: ui.StatusWarning, Standing: true}, why(ctx, c, label)...)}
	var items []ui.DetailItem
	for _, name := range sortedKeys(c.op.Set) {
		items = append(items, ui.DetailItem{Label: label(name), Value: render.Text(shown(c.op.Set[name]))})
	}
	switch {
	case c.op.Delete:
		body = append(body, html.Paragraph(html.TextConfig{}, render.Text(phraseDeleted.Text(ctx))))
	case len(items) > 0:
		body = append(body, ui.DetailList(ui.DetailListConfig{Items: items}))
	}
	return ui.Card(ui.CardConfig{Heading: heading, HeadingLevel: 2, Footer: ui.Cluster(ui.ClusterConfig{}, c.actions(ctx, heading)...)},
		ui.Stack(ui.StackConfig{}, body...))
}

func why(ctx context.Context, c refusedChange, label func(string) string) []render.HTML {
	if c.failed {
		return []render.HTML{render.Text(reasonFailed.Text(ctx))}
	}
	out := []render.HTML{render.Text(c.Text)}
	for _, name := range sortedKeys(c.Fields) {
		for _, text := range c.Fields[name] {
			out = append(out, html.Paragraph(html.TextConfig{}, render.Text(label(name)+": "+text)))
		}
	}
	return out
}

func (c refusedChange) actions(ctx context.Context, record string) []render.HTML {
	do := func(label i18n.Phrase, what string, n int64, v ui.ButtonVariant) render.HTML {
		return postAbout(ctx, Path+"/changes", label.Text(ctx), record, v,
			map[string]string{"entity": c.Entity, "id": c.ID, "do": what, "n": strconv.FormatInt(n, 10)})
	}
	if c.lost > 0 {
		return []render.HTML{do(phraseDismiss, "dismiss", c.lost, ui.ButtonSecondary)}
	}
	return []render.HTML{do(phraseRetry, "retry", c.last, ui.ButtonPrimary), do(phraseUndo, "undo", c.last, ui.ButtonSecondary)}
}

// names is what the app calls an entity and its fields. One this build does not
// sync goes by the names in its declaration.
func (s *changesScreen) names(ctx context.Context, name string) (kind string, label func(wire string) string) {
	e := s.b.device.entity(name)
	if e == nil {
		return name, func(wire string) string { return wire }
	}
	display := cmp.Or(e.ent.Config.Display, &entity.DisplayConfig{})
	labels := map[string]string{}
	for _, f := range e.ent.GetFields() {
		labels[e.ch.WireKey(f.Name)] = i18nui.FieldLabel(ctx, s.b.app.Translator(), e.name, f.Name, display.Fields[f.Name].Label)
	}
	return i18nui.EntitySingular(ctx, s.b.app.Translator(), e.name, display.Singular),
		func(wire string) string { return cmp.Or(labels[wire], wire) }
}

func shown(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	return string(raw)
}
