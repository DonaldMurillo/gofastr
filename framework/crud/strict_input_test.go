package crud

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

func setupStrictInputPosts(t *testing.T, strict bool) *CrudHandler {
	t.Helper()
	db := setupDB(t, `
		CREATE TABLE authors (id TEXT PRIMARY KEY, name TEXT NOT NULL, created_at TEXT, updated_at TEXT);
		CREATE TABLE posts (
			id TEXT PRIMARY KEY,
			title TEXT NOT NULL,
			body_text TEXT,
			custom_col TEXT,
			secret_note TEXT,
			author_id TEXT,
			secret_author_id TEXT,
			created_at TEXT,
			updated_at TEXT
		);
	`)
	reg := newTestRegistry(t)
	authors := entity.Define("authors", entity.EntityConfig{
		Table:    "authors",
		Fields:   []schema.Field{{Name: "name", Type: schema.String, Required: true}},
		Exposure: &entity.ExposureConfig{Public: true},
	})
	posts := entity.Define("posts", entity.EntityConfig{
		Table: "posts",
		Fields: []schema.Field{
			{Name: "title", Type: schema.String, Required: true},
			{Name: "body_text", Type: schema.Text},
			{Name: "custom_col", Type: schema.String, WireName: "customWire"},
			{Name: "secret_note", Type: schema.String, Hidden: true},
			{Name: "author_id", Type: schema.String},
			{Name: "secret_author_id", Type: schema.String, Hidden: true},
		},
		Relations: []entity.Relation{
			{Name: "author", Type: entity.RelManyToOne, Entity: "authors", ForeignKey: []string{"author_id"}, CascadeWrite: true},
			{Name: "reviewer", Type: entity.RelManyToOne, Entity: "authors", ForeignKey: []string{"author_id"}, CascadeWrite: false},
			{Name: "secret_author", Type: entity.RelManyToOne, Entity: "authors", ForeignKey: []string{"secret_author_id"}, CascadeWrite: true, Hidden: true},
		},
		Exposure:    &entity.ExposureConfig{Public: true},
		StrictInput: strict,
	})
	reg.add(t, authors)
	reg.add(t, posts)
	ch := NewCrudHandler(posts, db).WithJSONCase(CaseCamel)
	ch.Registry = reg
	return ch
}

func decodeReason(t *testing.T, body string) string {
	t.Helper()
	var env map[string]any
	if err := json.Unmarshal([]byte(body), &env); err != nil {
		t.Fatalf("decode error body %q: %v", body, err)
	}
	reason, _ := env["reason"].(string)
	return reason
}

func TestStrictInputOffKeepsLenientBehavior(t *testing.T) {
	ch := setupStrictInputPosts(t, false)

	// Unknown body field is ignored by default.
	req := httptest.NewRequest(http.MethodPost, "/posts", strings.NewReader(`{"title":"hi","titel":"ignored"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	ch.Create()(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("lenient Create = %d, want 201: %s", rec.Code, rec.Body.String())
	}

	// Malformed pagination falls back to defaults by default.
	req = httptest.NewRequest(http.MethodGet, "/posts?page=abc&limit=-5&offset=nope", nil)
	rec = httptest.NewRecorder()
	ch.List()(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("lenient List = %d, want 200: %s", rec.Code, rec.Body.String())
	}
}

func TestStrictInputLeavesInProcessWritesLenient(t *testing.T) {
	ch := setupStrictInputPosts(t, true)
	row, err := ch.CreateOne(t.Context(), map[string]any{
		"title": "hi", "titel": "ignored", "author": map[string]any{"name": "Ada", "nmae": "ignored"},
	})
	if err != nil {
		t.Fatalf("CreateOne with unknown keys on a strict handler: %v", err)
	}
	if _, err := ch.UpdateOne(t.Context(), row["id"].(string), map[string]any{"title": "ho", "titel": "ignored"}); err != nil {
		t.Fatalf("UpdateOne with an unknown key on a strict handler: %v", err)
	}
}

func assertJSONPost(t *testing.T, h http.HandlerFunc, path, payload string, wantCode int, wantReason string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h(rec, req)
	if rec.Code != wantCode {
		t.Fatalf("POST %s (%s) = %d, want %d: %s", path, payload, rec.Code, wantCode, rec.Body.String())
	}
	if wantReason != "" && decodeReason(t, rec.Body.String()) != wantReason {
		t.Fatalf("POST %s (%s) reason = %q, want %q (body=%s)", path, payload, decodeReason(t, rec.Body.String()), wantReason, rec.Body.String())
	}
	return rec
}

func TestStrictInputRejectsUnknownBodyFields(t *testing.T) {
	ch := setupStrictInputPosts(t, true)
	id := createStrictSeedPost(t, ch)

	t.Run("create typos hidden and wire names", func(t *testing.T) {
		rec := assertJSONPost(t, ch.Create(), "/posts", `{"title":"hello","titel":"typo"}`, http.StatusBadRequest, "unknown_field")
		if !strings.Contains(rec.Body.String(), `\"titel\"`) {
			t.Fatalf("error body %s should name offending field", rec.Body.String())
		}
		for _, payload := range []string{
			`{"title":"hello","secretNote":"probe"}`,
			`{"title":"hello","secretAuthor":{"name":"Ghost"}}`,
			`{"title":"hello","secretAuthor":null}`,
			`{"title":"hello","secret_author":null}`,
			`{"title":"hello","reviewer":{"name":"Bob"}}`,
			`{"title":"hello","BodyText":"wrong-case"}`,
			`{"title":"hello","custom_col":"bypassed-wirename"}`,
			`{"title":"hello","customCol":"bypassed-wirename"}`,
		} {
			assertJSONPost(t, ch.Create(), "/posts", payload, http.StatusBadRequest, "unknown_field")
		}
		assertJSONPost(t, ch.Create(), "/posts", `{"title":"hello","customWire":"ok"}`, http.StatusCreated, "")
	})

	t.Run("update cascade batch and multipart", func(t *testing.T) {
		assertStrictUpdateAndBatch(t, ch, id)
		assertStrictCascadeAndMultipart(t, ch)
	})
}

func createStrictSeedPost(t *testing.T, ch *CrudHandler) string {
	t.Helper()
	rec := assertJSONPost(t, ch.Create(), "/posts", `{
		"title": "hello",
		"bodyText": "world",
		"_csrf": "tok",
		"author": {"name": "Ada"}
	}`, http.StatusCreated, "")
	var created struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode created: %v", err)
	}
	id, _ := created.Data["id"].(string)
	return id
}

func assertStrictUpdateAndBatch(t *testing.T, ch *CrudHandler, id string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPatch, "/posts/"+id, strings.NewReader(`{"title":"updated","boddy":"typo"}`))
	req.SetPathValue("id", id)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	ch.Update()(rec, req)
	if rec.Code != http.StatusBadRequest || decodeReason(t, rec.Body.String()) != "unknown_field" {
		t.Fatalf("strict Update unknown field = %d %s, want 400 unknown_field", rec.Code, rec.Body.String())
	}

	rec = assertJSONPost(t, ch.BatchCreate(), "/posts/_batch", `{"items":[{"title":"ok","bogus":1}]}`, http.StatusBadRequest, "batch_item")
	if !strings.Contains(rec.Body.String(), `\"bogus\"`) {
		t.Fatalf("strict BatchCreate missing field name: %s", rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodPatch, "/posts/_batch", strings.NewReader(`{"items":[{"id":"`+id+`","title":"ok","extra":1}]}`))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	ch.BatchUpdate()(rec, req)
	if rec.Code != http.StatusBadRequest || decodeReason(t, rec.Body.String()) != "batch_item" || !strings.Contains(rec.Body.String(), `\"extra\"`) {
		t.Fatalf("strict BatchUpdate unknown field = %d %s, want 400 batch_item naming extra", rec.Code, rec.Body.String())
	}
}

func assertStrictCascadeAndMultipart(t *testing.T, ch *CrudHandler) {
	t.Helper()
	for _, payload := range []string{
		`{"title":"hello","author":{"name":"Grace","nmae":"typo"}}`,
		`{"title":"hello","author":{"name":"Grace","_csrf":"nested-not-allowed"}}`,
	} {
		assertJSONPost(t, ch.Create(), "/posts", payload, http.StatusBadRequest, "validation_failed")
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("title", "from-form")
	_ = mw.WriteField("typo_field", "bad")
	_ = mw.Close()
	req := httptest.NewRequest(http.MethodPost, "/posts", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	ch.Create()(rec, req)
	if rec.Code != http.StatusBadRequest || decodeReason(t, rec.Body.String()) != "unknown_field" {
		t.Fatalf("strict multipart unknown field = %d %s, want 400 unknown_field", rec.Code, rec.Body.String())
	}
}

func TestStrictInputRejectsMalformedPagination(t *testing.T) {
	ch := setupStrictInputPosts(t, false).WithStrictInput()

	badQueries := []struct {
		query  string
		reason string
	}{
		{"?page=0", "invalid_pagination"},
		{"?page=-1", "invalid_pagination"},
		{"?page=abc", "invalid_pagination"},
		{"?page=", "invalid_pagination"},
		{"?page=+1", "invalid_pagination"},
		{"?limit=0", "invalid_pagination"},
		{"?limit=-5", "invalid_pagination"},
		{"?limit=abc", "invalid_pagination"},
		{"?limit=", "invalid_pagination"},
		{"?per_page=0", "invalid_pagination"},
		{"?per_page=abc", "invalid_pagination"},
		{"?offset=-1", "invalid_offset"},
		{"?offset=abc", "invalid_offset"},
		{"?offset=", "invalid_offset"},
		{"?offset=+2", "invalid_offset"},
		// Huge all-digit page still reports offset_too_large from requireBoundedOffset.
		{"?page=99999999999999999999999999", "offset_too_large"},
		// Overflowing page suppressed by offset or cursor is still rejected.
		{"?offset=0&page=99999999999999999999999999", "invalid_pagination"},
		{"?cursor=&page=99999999999999999999999999", "invalid_pagination"},
	}
	for _, tc := range badQueries {
		t.Run(tc.query, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/posts"+tc.query, nil)
			rec := httptest.NewRecorder()
			ch.List()(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("GET /posts%s = %d, want 400: %s", tc.query, rec.Code, rec.Body.String())
			}
			if got := decodeReason(t, rec.Body.String()); got != tc.reason {
				t.Fatalf("GET /posts%s reason = %q, want %q (body=%s)", tc.query, got, tc.reason, rec.Body.String())
			}
		})
	}

	goodQueries := []string{"", "?page=1&limit=10", "?per_page=5", "?offset=0&limit=5"}
	for _, q := range goodQueries {
		req := httptest.NewRequest(http.MethodGet, "/posts"+q, nil)
		rec := httptest.NewRecorder()
		ch.List()(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /posts%s = %d, want 200: %s", q, rec.Code, rec.Body.String())
		}
	}

	// Direct ServeStreamingList also refuses malformed ?offset= under StrictInput.
	req := httptest.NewRequest(http.MethodGet, "/posts?offset=bad", nil)
	rec := httptest.NewRecorder()
	ch.ServeStreamingList(req.Context(), rec, req, ch.VisibleFields(), nil, nil, nil, 1, 20, nil)
	if rec.Code != http.StatusBadRequest || decodeReason(t, rec.Body.String()) != "invalid_offset" {
		t.Fatalf("ServeStreamingList ?offset=bad = %d %s, want 400 invalid_offset", rec.Code, rec.Body.String())
	}
}

func TestStrictInputCaseSnakeAndMCPSchema(t *testing.T) {
	db := setupDB(t, `CREATE TABLE notes (id TEXT PRIMARY KEY, body_text TEXT, created_at TEXT, updated_at TEXT)`)
	ent := entity.Define("notes", entity.EntityConfig{
		Table:       "notes",
		Fields:      []schema.Field{{Name: "body_text", Type: schema.String}},
		Exposure:    &entity.ExposureConfig{Public: true},
		StrictInput: true,
	})
	ch := NewCrudHandler(ent, db).WithJSONCase(CaseSnake)

	// Under CaseSnake + StrictInput, camelCase key is rejected; snake_case succeeds.
	req := httptest.NewRequest(http.MethodPost, "/notes", strings.NewReader(`{"bodyText":"nope"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	ch.Create()(rec, req)
	if rec.Code != http.StatusBadRequest || decodeReason(t, rec.Body.String()) != "unknown_field" {
		t.Fatalf("CaseSnake camelCase key = %d %s, want 400 unknown_field", rec.Code, rec.Body.String())
	}
	req = httptest.NewRequest(http.MethodPost, "/notes", strings.NewReader(`{"body_text":"ok"}`))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	ch.Create()(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("CaseSnake snake_case key = %d %s, want 201", rec.Code, rec.Body.String())
	}

	// MCP write schema sets additionalProperties: false when StrictInput is on and no visible CascadeWrite exists.
	if ap, ok := writeToolSchema(ent, nil)["additionalProperties"].(bool); !ok || ap {
		t.Fatalf("writeToolSchema additionalProperties = %v, want false", writeToolSchema(ent, nil)["additionalProperties"])
	}
}

func TestStrictCreateToolAndCascades(t *testing.T) {
	ctx := handler.SetUser(context.Background(), &testUser{id: "u1"})
	open := strictTools(t, false)
	if _, err := open.CallTool(ctx, "posts_create", map[string]any{"title": "a", "author": map[string]any{"name": "Ada"}}); err != nil {
		t.Errorf("nested create through a visible cascade: %v", err)
	}
	if _, err := open.CallTool(ctx, "posts_create", map[string]any{"title": "a", "titel": "b"}); err == nil {
		t.Error("the route accepted an unknown argument on an entity with a visible cascade")
	}

	closed := strictTools(t, true)
	if _, err := closed.CallTool(ctx, "posts_create", map[string]any{"title": "a"}); err != nil {
		t.Errorf("plain create: %v", err)
	}
	_, err := closed.CallTool(ctx, "posts_create", map[string]any{"title": "a", "author": map[string]any{"name": "Ada"}})
	if err == nil || !strings.Contains(err.Error(), `unknown argument "author"`) {
		t.Errorf("nested create through a hidden cascade = %v, want the schema to refuse author", err)
	}
}

func strictTools(t *testing.T, hideAuthor bool) *mcp.Server {
	t.Helper()
	ch := setupStrictInputPosts(t, true)
	for i := range ch.Entity.Config.Relations {
		if ch.Entity.Config.Relations[i].Name == "author" {
			ch.Entity.Config.Relations[i].Hidden = hideAuthor
		}
	}
	r, srv := router.New(), mcp.NewServer()
	RegisterCrudRoutes(r, ch, "/posts")
	if err := RegisterEntityMCPTools(srv, ch, r); err != nil {
		t.Fatalf("register mcp tools: %v", err)
	}
	return srv
}
