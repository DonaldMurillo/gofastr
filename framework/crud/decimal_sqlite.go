package crud

import (
	"context"
	"fmt"

	"github.com/DonaldMurillo/gofastr/core/schema"
)

func decimalStringArg(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		return x, x != ""
	case fmt.Stringer:
		s := x.String()
		return s, s != ""
	}
	return "", false
}

// refuseInexactDecimals refuses, on SQLite only, a Decimal its column would not store as sent.
func (ch *CrudHandler) refuseInexactDecimals(ctx context.Context, body map[string]any) error {
	var fields map[string][]schema.Violation
	for _, f := range ch.entitySchema().Fields {
		if f.Type != schema.Decimal {
			continue
		}
		s, ok := decimalStringArg(body[f.Name])
		if !ok {
			continue
		}
		violation, refused := schema.SQLiteDecimalRefusal(f.RawType, s)
		if !refused {
			continue
		}
		if fields == nil {
			if ch.onPostgres(ctx) {
				return nil
			}
			fields = map[string][]schema.Violation{}
		}
		fields[f.Name] = []schema.Violation{violation}
	}
	if fields != nil {
		return &ValidationError{fields: fields}
	}
	return nil
}
