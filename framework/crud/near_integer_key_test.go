package crud

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// nearInteger is no integer, though its float64 is 1.
const nearInteger = "1.0000000000000001"

// A number a hair off an integer names no row. As a float64 it rounds to
// the integer, so a nested update, a link and a batch update of
// 1.0000000000000001 each wrote row 1.
func TestNearIntegerKeyNamesNoRow(t *testing.T) {
	for engine, pg := range map[string]bool{"sqlite": false, "postgres": true} {
		t.Run(engine, func(t *testing.T) {
			ch, db := intCascadeHandler(t, pg)
			for _, stmt := range []string{`INSERT INTO notes (id, post_id, body) VALUES (1, 1, 'kept')`, `INSERT INTO posts (id, lead_id) VALUES (1, 1)`} {
				if _, err := db.Exec(stmt); err != nil {
					t.Fatal(err)
				}
			}
			nearIntegerRefusedOverHTTP(t, ch)
			nearIntegerRefusedInProcess(t, ch)

			var n, lead, links int
			var body string
			if err := db.QueryRow(`SELECT (SELECT COUNT(*) FROM notes), (SELECT MAX(body) FROM notes), (SELECT COALESCE(MAX(lead_id), 0) FROM posts), (SELECT COUNT(*) FROM post_notes)`).Scan(&n, &body, &lead, &links); err != nil {
				t.Fatal(err)
			}
			if n != 1 || body != "kept" || lead != 1 || links != 0 {
				t.Errorf("%d notes, body %q, lead %d, %d links; want 1, kept, 1, 0", n, body, lead, links)
			}
		})
	}
}

func nearIntegerRefusedOverHTTP(t *testing.T, ch *CrudHandler) {
	t.Helper()
	child := `{"id":` + nearInteger + `,"body":"http"}`
	for _, body := range []string{
		`{"lead":` + child + `}`, `{"note":` + child + `}`, `{"notes":[` + child + `]}`,
		`{"tagged":[` + child + `]}`, `{"tagged":[` + nearInteger + `]}`,
	} {
		wantUnusableIDRefused(t, ch, body)
	}
	batch := httptest.NewRequest(http.MethodPatch, "/posts/_batch", strings.NewReader(`{"items":[{"id":`+nearInteger+`,"lead_id":null}]}`))
	batch.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	ch.BatchUpdate()(rec, batch)
	if rec.Code >= 500 || strings.Contains(rec.Body.String(), `"committed":true`) {
		t.Errorf("batch update of id %s = %d %s, want it refused", nearInteger, rec.Code, rec.Body.String())
	}
}

func nearIntegerRefusedInProcess(t *testing.T, ch *CrudHandler) {
	t.Helper()
	ctx, id := context.Background(), json.Number(nearInteger)
	notes := ch.childHandlerFor(ch.Registry.(stubRegistry).byName["notes"])
	if _, err := notes.UpsertOne(ctx, map[string]any{"id": id, "body": "upsert"}); err == nil {
		t.Errorf("upsert of id %s was accepted", id)
	}
	for _, body := range []map[string]any{
		{"notes": []any{map[string]any{"id": id, "body": "nested"}}},
		{"tagged": []any{id}},
	} {
		if _, err := ch.UpdateOne(ctx, "1", body); err == nil {
			t.Errorf("update with %v was accepted", body)
		}
	}
}
