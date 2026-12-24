package crud

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
)

func jsonDocsHandler(t *testing.T, pg bool) (*CrudHandler, http.Handler, *sql.DB) {
	t.Helper()
	ddl := `CREATE TABLE json_docs (id TEXT PRIMARY KEY, parent_id TEXT, meta TEXT)`
	var db *sql.DB
	if pg {
		db = pgtest.DB(t)
		ddl = strings.Replace(ddl, "meta TEXT", "meta JSONB", 1)
	} else {
		db = setupDB(t)
	}
	if _, err := db.Exec(ddl); err != nil {
		t.Fatal(err)
	}
	docs := entity.Define("json_docs", entity.EntityConfig{
		Fields: []schema.Field{
			{Name: "parent_id", Type: schema.String},
			{Name: "meta", Type: schema.JSON},
		},
		Relations: []entity.Relation{entity.HasMany("parts", "json_docs", "parent_id").WithCascadeWrite(true)},
		Exposure:  &entity.ExposureConfig{Public: true, MCP: true},
	}.WithTimestamps(false))
	ch := cascadeHandler(db, CaseSnake, docs)
	routes := router.New()
	RegisterCrudRoutes(routes, ch, "/json_docs")
	return ch, routes, db
}

// refusalText is the answer a Go caller's error would have been over HTTP.
func refusalText(err error) string {
	var ve *ValidationError
	if !errors.As(err, &ve) {
		return fmt.Sprintf("500 %v", err)
	}
	for field, reasons := range ve.Fields() {
		return "400 " + field + " " + reasons[0].Code()
	}
	return "400"
}

func multipartBody(t *testing.T, field, value string) (string, string) {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField(field, value); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return body.String(), writer.FormDataContentType()
}

// writeJSONDoc sends meta, a JSON document's text, to every entry point
// that writes a JSON column, and returns what each answered.
func writeJSONDoc(t *testing.T, ch *CrudHandler, routes http.Handler, kept, meta string) map[string]string {
	t.Helper()
	send := func(method, target, contentType, body string) string {
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		req.Header.Set("Content-Type", contentType)
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		return strconv.Itoa(rec.Code) + " " + rec.Body.String()
	}
	server := mcp.NewServer()
	if err := RegisterEntityMCPTools(server, ch, routes); err != nil {
		t.Fatal(err)
	}
	text := strconv.Quote(meta)
	form, formType := multipartBody(t, "meta", meta)
	ctx := context.Background()
	_, createErr := ch.CreateOne(ctx, map[string]any{"meta": json.RawMessage(meta)})
	_, updateErr := ch.UpdateOne(ctx, kept, map[string]any{"meta": meta})
	_, upsertErr := ch.UpsertOne(ctx, map[string]any{"id": kept, "meta": meta})
	_, toolErr := server.CallTool(ctx, "json_docs_create", map[string]any{"meta": meta})
	return map[string]string{
		"create as text": send("POST", "/json_docs", "application/json", `{"meta":`+text+`}`),
		"multipart form": send("POST", "/json_docs", formType, form),
		"patch":          send("PATCH", "/json_docs/"+kept, "application/json", `{"meta":`+text+`}`),
		"batch":          send("POST", "/json_docs/_batch", "application/json", `{"items":[{"meta":`+text+`}]}`),
		"nested child":   send("POST", "/json_docs", "application/json", `{"parts":[{"meta":`+text+`}]}`),
		"CreateOne":      refusalText(createErr),
		"UpdateOne":      refusalText(updateErr),
		"UpsertOne":      refusalText(upsertErr),
		"MCP":            fmt.Sprint(toolErr),
	}
}

func TestJSONFieldRefusesWhatJSONBCannotStore(t *testing.T) {
	for engine, pg := range map[string]bool{"sqlite": false, "postgres": true} {
		t.Run(engine, func(t *testing.T) {
			ch, routes, db := jsonDocsHandler(t, pg)
			if _, err := db.Exec(`INSERT INTO json_docs (id, meta) VALUES ('kept', '{"ok":1}')`); err != nil {
				t.Fatal(err)
			}
			for meta, reason := range map[string]string{
				`{"a":1e200000}`:   "json_number_range",
				`1e200000`:         "json_number_range",
				`[0.5,1e-16384]`:   "json_number_range",
				`"\ud800"`:         "invalid_text",
				`{"\udc00x":true}`: "invalid_text",
			} {
				expectRefused(t, writeJSONDoc(t, ch, routes, "kept", meta), meta, reason)
			}
			expectStatus(t, routes, `{"meta":{"a":1e200000}}`, http.StatusBadRequest)
			expectStatus(t, routes, `{"meta":"{\"n\":1e131071,\"s\":\"\\ud83d\\ude00\"}"}`, http.StatusCreated)
			var rows int
			var meta string
			if err := db.QueryRow(`SELECT (SELECT COUNT(*) FROM json_docs), meta FROM json_docs WHERE id = 'kept'`).Scan(&rows, &meta); err != nil {
				t.Fatal(err)
			}
			if rows != 2 || strings.ReplaceAll(meta, " ", "") != `{"ok":1}` {
				t.Errorf("after the refusals: %d rows, kept meta %s", rows, meta)
			}
		})
	}
}

func expectRefused(t *testing.T, answers map[string]string, meta, reason string) {
	t.Helper()
	for entry, answer := range answers {
		if !strings.Contains(answer, "400") || !strings.Contains(answer, reason) || !strings.Contains(answer, "meta") {
			t.Errorf("%s of %s answered %s, want 400 naming meta with %s", entry, meta, answer, reason)
		}
	}
}

func expectStatus(t *testing.T, routes http.Handler, body string, want int) {
	t.Helper()
	if code, answer := doJSON(t, routes.ServeHTTP, "POST", "/json_docs", body); code != want {
		t.Errorf("create of %s answered %d %s, want %d", body, code, answer, want)
	}
}
