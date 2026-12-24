package crud

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// A nested child id that no integer key can equal names no row, so it
// answers 404 as the record routes and a belongs_to child do. Postgres
// refuses to compare such a value with an integer column, and no driver
// binds an object, so the has_one, has_many and many_to_many ownership
// reads answered 500 and logged an internal error for a client's typo.
func TestCascadeChildUnusableIDIsNotFound(t *testing.T) {
	for engine, pg := range map[string]bool{"sqlite": false, "postgres": true} {
		t.Run(engine, func(t *testing.T) {
			ch, db := intCascadeHandler(t, pg)
			if _, err := db.Exec(`INSERT INTO posts (id) VALUES (1)`); err != nil {
				t.Fatal(err)
			}
			for _, id := range []string{`"abc"`, `1.5`, `99999999999999999999`, `true`, `{"x":1}`, `[1]`} {
				child := fmt.Sprintf(`{"id":%s,"body":"b"}`, id)
				wantUnusableIDRefused(t, ch, `{"lead":`+child+`}`)
				wantUnusableIDRefused(t, ch, `{"note":`+child+`}`)
				wantUnusableIDRefused(t, ch, `{"notes":[`+child+`]}`)
				wantUnusableIDRefused(t, ch, `{"tagged":[`+child+`]}`)
			}
			wantUnusableIDRefused(t, ch, `{"tagged":["abc"]}`)
		})
	}
}

// wantUnusableIDRefused wants the PATCH answered 404, or 400 where a number
// is refused as no integer before any row is read.
func wantUnusableIDRefused(t *testing.T, ch *CrudHandler, body string) {
	t.Helper()
	rec := sendPosts(ch, http.MethodPatch, "/posts/1", "1", body)
	noInteger := rec.Code == http.StatusBadRequest && strings.Contains(rec.Body.String(), "validation_failed")
	if rec.Code != http.StatusNotFound && !noInteger {
		t.Errorf("PATCH %s = %d %s, want 404", body, rec.Code, rec.Body.String())
	}
}
