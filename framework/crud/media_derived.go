package crud

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"

	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/schema"
)

type imageSource struct {
	column string
	value  any
}

var errImageSourceChanged = errors.New("upsert: image source changed during the write; reload before retrying")

func (ch *CrudHandler) resetImageDerived(ctx context.Context, req *http.Request, key []any, body map[string]any, sets func(schema.Field) bool) (map[string]bool, []imageSource, error) {
	if len(key) == 0 {
		return nil, nil, nil
	}
	var images []schema.Field
	fields := make(map[string]schema.Field)
	for _, field := range ch.Entity.GetFields() {
		fields[field.Name] = field
		if _, sent := body[field.Name]; sent && field.Type == schema.Image && sets(field) {
			images = append(images, field)
		}
	}
	if len(images) == 0 {
		return nil, nil, nil
	}
	previous, err := ch.storedImages(ctx, req, key, images)
	if err != nil || previous == nil {
		return nil, nil, err
	}
	cleared := make(map[string]bool)
	sources := make([]imageSource, 0, len(images))
	for index, image := range images {
		var value any
		if previous[index].Valid {
			value = previous[index].String
		}
		sources = append(sources, imageSource{column: image.Name, value: value})
		replacement, _ := body[image.Name].(string)
		if replacement != previous[index].String {
			ch.clearDerived(ctx, image, fields, body, sets, cleared)
		}
	}
	return cleared, sources, nil
}

func (ch *CrudHandler) storedImages(ctx context.Context, req *http.Request, key []any, images []schema.Field) ([]sql.NullString, error) {
	columns := make([]string, len(images))
	for index, image := range images {
		columns[index] = image.Name
	}
	condition, args := ch.keyCond(key)
	selectRow := query.Select(columns...).From(ch.Entity.GetTable()).Where(condition, args...)
	ch.ApplyTenantScope(selectRow, req)
	applyOwnerScope(ch, selectRow, req, false)
	if ch.Entity.Config.Scope.SoftDelete {
		selectRow.Where("deleted_at IS NULL")
	}
	statement, args := selectRow.Build()
	previous := make([]sql.NullString, len(columns))
	destinations := make([]any, len(columns))
	for index := range previous {
		destinations[index] = &previous[index]
	}
	if err := ch.conn(ctx).QueryRowContext(ctx, statement, args...).Scan(destinations...); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("read image derivatives source: %w", err)
	}
	return previous, nil
}

func (ch *CrudHandler) clearDerived(ctx context.Context, image schema.Field, fields map[string]schema.Field, body map[string]any, sets func(schema.Field) bool, cleared map[string]bool) {
	for _, name := range DerivedColumns(image) {
		field, declared := fields[name]
		if !declared || !ch.updateSets(WithServerWrites(ctx), field, true) || !ch.upsertSetsGuarded(ctx, name, true) {
			continue
		}
		if _, sent := body[name]; sent && sets(field) {
			continue
		}
		body[name] = nil
		cleared[name] = true
	}
}
