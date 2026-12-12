package framework

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

func TestAudit_RedactPanicOnCreateDoesNotAbortRequest(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := auditAppWithRedact(t, db, func(string, map[string]any) map[string]any {
			panic("boom")
		})

		req := httptest.NewRequest(http.MethodPost, "/posts", strings.NewReader(`{"title":"hello"}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("SECURITY: [audit] create request panicked when Redact panicked: %v. Attack: audit-hook DoS on create.", r)
			}
		}()
		app.Router().ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated {
			t.Fatalf("SECURITY: [audit] create request failed when Redact panicked: status=%d body=%s. Attack: audit-hook DoS on create.", rec.Code, rec.Body.String())
		}
	})
}

func TestAudit_RedactPanicOnUpdateDoesNotAbortRequest(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		redact := func(_ string, row map[string]any) map[string]any {
			if row["title"] == "after" {
				panic("boom")
			}
			return row
		}
		ta := TestHarness(t, auditAppWithRedact(t, db, redact))
		create := ta.Post("/posts", map[string]any{"title": "before"})
		create.AssertStatus(t, http.StatusCreated)

		var created map[string]any
		if err := json.Unmarshal([]byte(create.Body()), singleMap(&created)); err != nil {
			t.Fatalf("decode create: %v", err)
		}

		req := httptest.NewRequest(http.MethodPut, "/posts/"+created["id"].(string), strings.NewReader(`{"title":"after"}`))
		req.Header.Set("Content-Type", "application/json")
		req.SetPathValue("id", created["id"].(string))
		rec := httptest.NewRecorder()

		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("SECURITY: [audit] update request panicked when Redact panicked: %v. Attack: audit-hook DoS on update.", r)
			}
		}()
		ta.App.Router().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("SECURITY: [audit] update request failed when Redact panicked: status=%d body=%s. Attack: audit-hook DoS on update.", rec.Code, rec.Body.String())
		}
	})
}

func TestAudit_RedactPanicOnDeleteDoesNotAbortRequest(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		redact := func(_ string, row map[string]any) map[string]any {
			if len(row) == 1 && row["id"] != nil {
				panic("boom")
			}
			return row
		}
		ta := TestHarness(t, auditAppWithRedact(t, db, redact))
		create := ta.Post("/posts", map[string]any{"title": "to-delete"})
		create.AssertStatus(t, http.StatusCreated)

		var created map[string]any
		if err := json.Unmarshal([]byte(create.Body()), singleMap(&created)); err != nil {
			t.Fatalf("decode create: %v", err)
		}

		req := httptest.NewRequest(http.MethodDelete, "/posts/"+created["id"].(string), nil)
		req.SetPathValue("id", created["id"].(string))
		rec := httptest.NewRecorder()

		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("SECURITY: [audit] delete request panicked when Redact panicked: %v. Attack: audit-hook DoS on delete.", r)
			}
		}()
		ta.App.Router().ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("SECURITY: [audit] delete request failed when Redact panicked: status=%d body=%s. Attack: audit-hook DoS on delete.", rec.Code, rec.Body.String())
		}
	})
}

func TestAudit_DeleteRedactOmittedIDKeepsOriginalRecordID(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		redact := func(_ string, row map[string]any) map[string]any {
			if len(row) == 1 && row["id"] != nil {
				return map[string]any{}
			}
			return row
		}
		ta := TestHarness(t, auditAppWithRedact(t, db, redact))
		create := ta.Post("/posts", map[string]any{"title": "to-delete"})
		create.AssertStatus(t, http.StatusCreated)

		var created map[string]any
		if err := json.Unmarshal([]byte(create.Body()), singleMap(&created)); err != nil {
			t.Fatalf("decode create: %v", err)
		}
		id := created["id"].(string)

		ta.Delete("/posts/"+id).AssertStatus(t, http.StatusNoContent)

		rows := readAuditRows(t, db)
		last := rows[len(rows)-1]
		if last["record_id"] != id {
			t.Fatalf("SECURITY: [audit] delete audit row lost original record_id when Redact omitted id: got=%q want=%q. Attack: audit-forensics erasure via malformed redact callback.", last["record_id"], id)
		}
	})
}

// actorStripApp wires a single-field posts app with an audit log whose Actor
// resolver returns actor, migrates the table, and returns the harness as a
// signed-in user ready to write the row the audit will record.
func actorStripApp(t *testing.T, db *sql.DB, actor string) *TestApp {
	t.Helper()
	app := NewApp(WithDB(db), WithoutDefaultMiddleware())
	app.Entity("posts", entity.EntityConfig{
		Table: "posts",
		Fields: []schema.Field{
			{Name: "title", Type: schema.String, Required: true},
		},
	}.WithTimestamps(false))
	if err := AutoMigrate(db, app.Registry); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	app.WithAuditLog(AuditConfig{
		Actor: func(_ context.Context) string { return actor },
	})
	return TestHarness(t, app).AsUser(struct{ ID string }{ID: "u1"})
}

// actorStripsControl creates a post as actor, whose name carries control
// bytes between "alice" and "admin", and wants the audit row's actor_id
// with them stripped.
func actorStripsControl(t *testing.T, actor, control string) {
	t.Helper()
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		ta := actorStripApp(t, db, actor)
		ta.Post("/posts", map[string]any{"title": "hello"}).AssertStatus(t, http.StatusCreated)

		rows := readAuditRows(t, db)
		if rows[0]["actor_id"] != "aliceadmin" {
			t.Fatalf("SECURITY: [audit] actor_id retained %s/control bytes %q. Attack: audit-log injection via actor resolver.", control, rows[0]["actor_id"])
		}
	})
}

func TestAudit_ActorStripsNewlines(t *testing.T) {
	actorStripsControl(t, "alice\nadmin", "newline")
}

// deleteRedactStripsRecordID wires an app whose Redact callback rewrites a
// lone id row to forgedID (carrying control bytes), deletes a post, and
// asserts the delete audit row's record_id came back with those bytes
// stripped: the audit row must record the redacted id, not forged lines.
func deleteRedactStripsRecordID(t *testing.T, db *sql.DB, forgedID, control string) {
	t.Helper()
	redact := func(_ string, row map[string]any) map[string]any {
		if len(row) == 1 && row["id"] != nil {
			return map[string]any{"id": forgedID}
		}
		return row
	}
	ta := TestHarness(t, auditAppWithRedact(t, db, redact))
	create := ta.Post("/posts", map[string]any{"title": "to-delete"})
	create.AssertStatus(t, http.StatusCreated)

	var created map[string]any
	if err := json.Unmarshal([]byte(create.Body()), singleMap(&created)); err != nil {
		t.Fatalf("decode create: %v", err)
	}

	ta.Delete("/posts/"+created["id"].(string)).AssertStatus(t, http.StatusNoContent)

	rows := readAuditRows(t, db)
	last := rows[len(rows)-1]
	if last["record_id"] != "public-idforged" {
		t.Fatalf("SECURITY: [audit] delete audit record_id retained %s/control payload %q. Attack: audit-log record_id injection via redact callback.", control, last["record_id"])
	}
}

func TestAudit_DeleteRedactStripsNewlinesFromRecordID(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		deleteRedactStripsRecordID(t, db, "public-id\nforged", "newline")
	})
}

func TestAudit_ActorStripsNUL(t *testing.T) {
	actorStripsControl(t, "alice\x00admin", "NUL")
}

func TestAudit_DeleteRedactStripsNULFromRecordID(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		deleteRedactStripsRecordID(t, db, "public-id\x00forged", "NUL")
	})
}

func TestAudit_ActorPanicOnCreateDoesNotAbortRequest(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app := auditApp(t, db, "")
		app.WithAuditLog(AuditConfig{
			Actor: func(context.Context) string { panic("boom") },
		})
		req := httptest.NewRequest(http.MethodPost, "/posts", strings.NewReader(`{"title":"hello"}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("SECURITY: [audit] create request panicked when Actor panicked: %v. Attack: actor-hook DoS on create.", r)
			}
		}()
		app.Router().ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated {
			t.Fatalf("SECURITY: [audit] create request failed when Actor panicked: status=%d body=%s. Attack: actor-hook DoS on create.", rec.Code, rec.Body.String())
		}
	})
}

func TestAudit_ActorPanicOnUpdateDoesNotAbortRequest(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		armed := false
		app := auditApp(t, db, "")
		app.WithAuditLog(AuditConfig{
			Actor: func(context.Context) string {
				if armed {
					panic("boom")
				}
				return ""
			},
		})
		ta := TestHarness(t, app).AsUser(struct{ ID string }{ID: "u1"})
		create := ta.Post("/posts", map[string]any{"title": "before"})
		create.AssertStatus(t, http.StatusCreated)
		var created map[string]any
		if err := json.Unmarshal([]byte(create.Body()), singleMap(&created)); err != nil {
			t.Fatalf("decode create: %v", err)
		}
		armed = true

		req := httptest.NewRequest(http.MethodPut, "/posts/"+created["id"].(string), strings.NewReader(`{"title":"after"}`))
		req.Header.Set("Content-Type", "application/json")
		req.SetPathValue("id", created["id"].(string))
		rec := httptest.NewRecorder()

		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("SECURITY: [audit] update request panicked when Actor panicked: %v. Attack: actor-hook DoS on update.", r)
			}
		}()
		app.Router().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("SECURITY: [audit] update request failed when Actor panicked: status=%d body=%s. Attack: actor-hook DoS on update.", rec.Code, rec.Body.String())
		}
	})
}

func TestAudit_ActorPanicOnDeleteDoesNotAbortRequest(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		armed := false
		app := auditApp(t, db, "")
		app.WithAuditLog(AuditConfig{
			Actor: func(context.Context) string {
				if armed {
					panic("boom")
				}
				return ""
			},
		})
		ta := TestHarness(t, app).AsUser(struct{ ID string }{ID: "u1"})
		create := ta.Post("/posts", map[string]any{"title": "to-delete"})
		create.AssertStatus(t, http.StatusCreated)
		var created map[string]any
		if err := json.Unmarshal([]byte(create.Body()), singleMap(&created)); err != nil {
			t.Fatalf("decode create: %v", err)
		}
		armed = true

		req := httptest.NewRequest(http.MethodDelete, "/posts/"+created["id"].(string), nil)
		req.SetPathValue("id", created["id"].(string))
		rec := httptest.NewRecorder()

		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("SECURITY: [audit] delete request panicked when Actor panicked: %v. Attack: actor-hook DoS on delete.", r)
			}
		}()
		app.Router().ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("SECURITY: [audit] delete request failed when Actor panicked: status=%d body=%s. Attack: actor-hook DoS on delete.", rec.Code, rec.Body.String())
		}
	})
}

func TestAudit_RedactUnmarshalableCreateValueDoesNotEraseDiff(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		ta := TestHarness(t, auditAppWithRedact(t, db, func(_ string, row map[string]any) map[string]any {
			row["poison"] = func() {}
			return row
		}))
		ta.Post("/posts", map[string]any{"title": "hello"}).AssertStatus(t, http.StatusCreated)

		rows := readAuditRows(t, db)
		diff, _ := rows[len(rows)-1]["diff"].(string)
		if diff == "" {
			t.Fatalf("SECURITY: [audit] create audit diff disappeared when Redact returned an unmarshalable value. Attack: audit-evidence erasure via malicious redact output.")
		}
	})
}

func TestAudit_RedactUnmarshalableUpdateValueDoesNotEraseDiff(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		redact := func(_ string, row map[string]any) map[string]any {
			if row["title"] == "after" {
				row["poison"] = make(chan int)
			}
			return row
		}
		ta := TestHarness(t, auditAppWithRedact(t, db, redact))
		create := ta.Post("/posts", map[string]any{"title": "before"})
		create.AssertStatus(t, http.StatusCreated)
		var created map[string]any
		if err := json.Unmarshal([]byte(create.Body()), singleMap(&created)); err != nil {
			t.Fatalf("decode create: %v", err)
		}
		ta.Put("/posts/"+created["id"].(string), map[string]any{"title": "after"}).AssertStatus(t, http.StatusOK)

		rows := readAuditRows(t, db)
		diff, _ := rows[len(rows)-1]["diff"].(string)
		if diff == "" {
			t.Fatalf("SECURITY: [audit] update audit diff disappeared when Redact returned an unmarshalable value. Attack: audit-evidence erasure via malicious redact output.")
		}
	})
}

func TestAuditUpdateMasksOnlyFailedImage(t *testing.T) {
	row := map[string]any{"title": "private"}
	bad := map[string]any{"value": make(chan int)}
	good := map[string]any{"title": "public"}
	for _, tc := range []struct {
		old, newRow map[string]any
		want        string
	}{
		{bad, good, `{"new":{"title":"public"},"old":{"title":"[redaction failed]"}}`},
		{good, bad, `{"new":{"title":"[redaction failed]"},"old":{"title":"public"}}`},
	} {
		if got := string(buildAuditUpdateDiff(tc.old, tc.newRow, row, row, nil)); got != tc.want {
			t.Errorf("diff = %s, want %s", got, tc.want)
		}
	}
}

type auditEncodeOnce struct{ calls int }

func (v *auditEncodeOnce) MarshalJSON() ([]byte, error) {
	v.calls++
	if v.calls == 1 {
		return nil, &json.UnsupportedValueError{Str: "cannot encode fixture"}
	}
	return []byte(`"private"`), nil
}

func TestAuditUpdateDoesNotRetryFailedEncoder(t *testing.T) {
	value := new(auditEncodeOnce)
	row := map[string]any{"title": value}
	got := buildAuditUpdateDiff(nil, row, nil, row, nil)
	if value.calls != 1 || string(got) != `{"new":{"title":"[redaction failed]"}}` {
		t.Fatalf("calls = %d, diff = %s, want one call and a masked row", value.calls, got)
	}
}

func TestAuditUpdateDoesNotRetryOldEncoder(t *testing.T) {
	value := new(auditEncodeOnce)
	old := map[string]any{"title": value}
	current := map[string]any{"title": "public"}
	got := buildAuditUpdateDiff(old, current, old, current, nil)
	if value.calls != 1 || string(got) != `{"new":{"title":"public"},"old":{"title":"[redaction failed]"}}` {
		t.Fatalf("calls = %d, diff = %s, want one call, masked old and preserved new", value.calls, got)
	}
}
