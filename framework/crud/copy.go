package crud

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"strings"
	"uuid"

	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/owner"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

// Copy reads and writes an entity's rows as another database holds them. It
// runs no hook, validation, permission or scope, keeps the ids and timestamps
// it is given, and emits no event; live pages still refresh. It is for code
// that keeps a second copy of rows a CrudHandler already accepted elsewhere.
type Copy struct{ ch *CrudHandler }

// Copy returns the entity's Copy.
func (ch *CrudHandler) Copy() Copy { return Copy{ch: ch} }

// Get returns row id by wire key, whoever owns it. ok is false when there is
// none or it is soft-deleted.
func (c Copy) Get(ctx context.Context, id string) (row map[string]any, ok bool, err error) {
	ch := c.ch
	kc, ka := ch.keyWhere(id)
	cols := ch.visibleFields()
	qb := query.Select(ch.keyedCols(cols)...).From(ch.Entity.GetTable()).Where(kc, ka...)
	if ch.Entity.Config.Scope.SoftDelete {
		qb.Where("deleted_at IS NULL")
	}
	sqlStr, args := qb.Build()
	row, err = ch.scanOwn(ctx, id, cols, sqlStr, args)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	return row, err == nil, err
}

// Put writes row, keyed by wire key, over whatever this database holds under
// its key, and returns it as Get then reads it. A column row lacks takes ctx's
// owner or tenant when it is that column, else NULL or, where the column
// refuses NULL, its type's zero. Keys that are no field are ignored.
func (c Copy) Put(ctx context.Context, row map[string]any) (map[string]any, error) {
	ch := c.ch
	body := maps.Clone(row)
	if err := ch.bodyColumns(body); err != nil {
		return nil, err
	}
	if err := ch.coerceNumberColumnValues(body); err != nil {
		return nil, err
	}
	id, ok := entity.RowKey(body, ch.keyCols(), nil)
	if !ok {
		return nil, fmt.Errorf("copy %s: the row has no %s", ch.Entity.GetName(), strings.Join(ch.keyCols(), ", "))
	}
	var cols, marks, sets []string
	var vals []any
	for _, f := range ch.Entity.GetFields() {
		v, sent := body[f.Name]
		if !sent || v == nil {
			v = ch.copyBlank(ctx, f)
		}
		name := query.QuoteKeyword(f.Name)
		cols, vals = append(cols, name), append(vals, ch.bindJSONValue(f.Name, v))
		marks = append(marks, fmt.Sprintf("$%d", len(vals)))
		if !ch.isKeyCol(f.Name) {
			sets = append(sets, name+" = EXCLUDED."+name)
		}
	}
	keys := query.QuoteKeywords(ch.keyCols())
	if len(sets) == 0 {
		sets = []string{keys[0] + " = EXCLUDED." + keys[0]}
	}
	visible := ch.visibleFields()
	stored, err := ch.scanOne(ch.conn(ctx).QueryRowContext(ctx, fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s) ON CONFLICT (%s) DO UPDATE SET %s RETURNING %s",
		query.QuoteKeyword(ch.Entity.GetTable()), strings.Join(cols, ", "), strings.Join(marks, ", "),
		strings.Join(keys, ", "), strings.Join(sets, ", "), strings.Join(query.QuoteKeywords(visible), ", ")), vals...), visible)
	if err != nil {
		return nil, fmt.Errorf("copy %s: %w", ch.Entity.GetName(), err)
	}
	c.changed(ctx, id)
	return stored, nil
}

// copyBlank is what Put stores in a column the row does not carry.
func (ch *CrudHandler) copyBlank(ctx context.Context, f schema.Field) any {
	scope := ch.Entity.Config.Scope
	if scope.MultiTenant && f.Name == ch.Entity.Config.TenantColumn() {
		return tenant.GetTenantID(ctx)
	}
	if scope.OwnerField != "" && f.Name == scope.OwnerField {
		if id, ok := owner.Get(ctx); ok {
			return id
		}
	}
	if entity.CanHoldNull(f, ch.keyCols()) {
		return nil
	}
	switch f.Type {
	case schema.Int, schema.Float:
		return 0
	case schema.Bool:
		return false
	case schema.Decimal:
		return "0"
	case schema.JSON:
		return "null"
	case schema.Timestamp:
		return "1970-01-01T00:00:00Z"
	case schema.Date:
		return "1970-01-01"
	default:
		return ""
	}
}

// Delete removes row id for good. A row that is not there is not an error.
func (c Copy) Delete(ctx context.Context, id string) error {
	ch := c.ch
	kc, ka := ch.keyWhere(id)
	sqlStr, args := query.Delete(ch.Entity.GetTable()).Where(kc, ka...).Build()
	if _, err := ch.conn(ctx).ExecContext(ctx, sqlStr, args...); err != nil {
		return fmt.Errorf("copy %s: %w", ch.Entity.GetName(), err)
	}
	c.changed(ctx, id)
	return nil
}

// changed tells the App's live data; no column is known, so every channel fed
// by the entity refreshes.
func (c Copy) changed(ctx context.Context, id string) {
	if c.ch.changes != nil {
		c.ch.changes.Changed(ctx, c.ch.Entity.GetName(), id, map[string]any{})
	}
}

type givenKeyKey struct{}

// CreateWithID is CreateOne for a row another database already named id. The
// entity's key is a generated UUID, or a key the body would carry; a taken id
// answers the conflict a unique column does.
func (ch *CrudHandler) CreateWithID(ctx context.Context, id string, body map[string]any) (map[string]any, error) {
	body = maps.Clone(body)
	if body == nil {
		body = map[string]any{}
	}
	if err := ch.bodyColumns(body); err != nil {
		return nil, err
	}
	keys := ch.keyCols()
	parts, err := entity.SplitKey(id, len(keys))
	if err != nil {
		return nil, badKey(keys[0])
	}
	given := map[string]string{}
	for i, k := range keys {
		f, _ := fieldNamed(ch.Entity, k)
		switch f.AutoGenerate {
		case schema.AutoUUID:
			if u, err := uuid.Parse(parts[i]); err != nil || u.String() != parts[i] {
				return nil, badKey(k)
			}
			given[k] = parts[i]
		case schema.AutoNone:
			body[k] = parts[i]
		default:
			return nil, badKey(k)
		}
	}
	return ch.createOne(ctx, body, given)
}

func badKey(col string) error {
	return &ValidationError{fields: map[string][]schema.Violation{col: {{Reason: reasonKeyMalformed}}}}
}

// takeGivenKey returns the generated key columns CreateWithID was given and a
// context without them, so a write a hook or a cascade makes gets a key of its
// own.
func takeGivenKey(ctx context.Context) (context.Context, map[string]string) {
	given, _ := ctx.Value(givenKeyKey{}).(map[string]string)
	if given != nil {
		ctx = context.WithValue(ctx, givenKeyKey{}, map[string]string(nil))
	}
	return ctx, given
}

// Refusal is what this entity's routes answer err with: the status, the text
// in ctx's language and, for a refused field, its messages by wire key. sent
// is the body the write was given. An unknown error is logged and answers a
// generic 500, so the text is safe to show.
func (ch *CrudHandler) Refusal(ctx context.Context, err error, sent map[string]any) (status int, text string, fields map[string][]string) {
	f := crudRefusal(ctx, ch.withConstraintFields(err, sentKeys(sent)), ch.convertKey)
	return f.code, f.text, f.fields
}
