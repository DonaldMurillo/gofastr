package crud

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/hook"
)

func phraseItemsHandler(t *testing.T, jsonCase JSONCase) *CrudHandler {
	t.Helper()
	ch, db := newTestHandler(t, entity.EntityConfig{
		Name: "items", Table: "items", Fields: []schema.Field{strField("title"), strField("body_text")},
		Exposure: &entity.ExposureConfig{Public: true},
	}.WithTimestamps(false), `CREATE TABLE items (id TEXT PRIMARY KEY, title TEXT, body_text TEXT)`)
	seedRows(t, db, "items", []map[string]any{{"id": "i1", "title": "a"}})
	return ch.WithJSONCase(jsonCase)
}

func assertDeterministic400(t *testing.T, call func() *httptest.ResponseRecorder) string {
	t.Helper()
	seen := map[string]bool{}
	var body string
	for range 64 {
		rec := call()
		wantStatus(t, rec, http.StatusBadRequest)
		body = rec.Body.String()
		seen[body] = true
	}
	if len(seen) != 1 {
		t.Fatalf("answered %d different responses: %v", len(seen), seen)
	}
	return body
}

func TestBatchEnvelopeRefusalTranslates(t *testing.T) {
	cat := i18n.NewMapCatalog()
	cat.Set("es", "error.invalid_body", i18n.Message{Text: "cuerpo no válido: {{detail}}"})
	cat.Set("es", "error.envelope.not_object", i18n.Message{Text: "el cuerpo debe ser un objeto JSON"})
	cat.Set("es", "error.envelope.duplicate_key", i18n.Message{Text: "clave {{key}} repetida"})
	cat.Set("es", "error.envelope.unknown_key", i18n.Message{Text: "clave {{key}} desconocida (se espera {{expected}})"})
	tr := i18n.NewTranslator(cat, "en")
	for _, tc := range []struct{ body, want string }{
		{`[1]`, "cuerpo no válido: el cuerpo debe ser un objeto JSON"},
		{`{"items":[{"title":"a"}],"items":[{"title":"b"}]}`, `cuerpo no válido: clave "items" repetida`},
		{`{"Items":[{"title":"a"}]}`, `cuerpo no válido: clave "Items" desconocida (se espera "items")`},
	} {
		ch, _ := batchEnvelopeHandler(t)
		req := batchEnvelopeRequest(t, http.MethodPost, tc.body)
		rec := httptest.NewRecorder()
		ch.BatchCreate()(rec, req.WithContext(i18n.WithTranslator(i18n.WithContext(req.Context(), i18n.Locale{Tag: "es"}), tr)))
		wantStatus(t, rec, http.StatusBadRequest)
		if b := decodeJSON[struct{ Error, Reason string }](t, rec); b.Error != tc.want || b.Reason != "invalid_body" {
			t.Fatalf("%s: body = %+v, want %q and invalid_body", tc.body, b, tc.want)
		}
	}
}

func TestBatchItemErrorMatchesSingleWrite(t *testing.T) {
	type errBody struct {
		Error        string              `json:"error"`
		Reason       string              `json:"reason"`
		Fields       map[string][]string `json:"fields"`
		FieldReasons map[string][]string `json:"field_reasons"`
	}
	for _, err := range []error{
		&ValidationError{fields: map[string][]schema.Violation{"a": {{Reason: schema.ReasonRequired}}}},
		&beforeHookError{err: errors.New("hook said no")}, errNotFound, errNoFieldsToUpdate,
		&StateError{Field: "status", Current: "draft", Moves: []string{"publish"}},
		&StateError{Field: "status", Current: "draft", hidden: true},
		&TransitionConflictError{Key: "publish", Current: "draft", Moves: []string{"archive"}},
		&transitionDeniedError{perm: "posts:publish"}, ErrUnknownTransition, ErrReentrantMove, &tenantMissingError{},
		fmt.Errorf("insert: %w", errors.New("UNIQUE constraint failed: bn.title")), errors.New("FOREIGN KEY constraint failed"),
		&constraintFieldsError{err: errors.New("NOT NULL constraint failed: bn.title"), fields: map[string][]schema.Violation{"title": {{Reason: schema.ReasonRequired}}}},
		errors.New("driver boom"),
	} {
		rec := httptest.NewRecorder()
		writeCRUDError(rec, httptest.NewRequest(http.MethodPost, "/bn", nil), err)
		body, raw := decodeJSON[errBody](t, rec), decodeJSON[map[string]any](t, rec)
		_, hasReason := raw["reason"]
		res := classifyDoErr(context.Background(), 2, err)
		if hasReason != (res.Reason != "") || res.Index != 2 || res.Error != body.Error || res.Reason != body.Reason ||
			!maps.EqualFunc(res.Fields, body.Fields, slices.Equal) || !maps.EqualFunc(res.FieldReasons, body.FieldReasons, slices.Equal) {
			t.Errorf("%T %v: batch %+v (hasReason=%v) != single %d %+v", err, err, res, hasReason, rec.Code, body)
		}
	}
}

func TestBatchUpdateMissingKeyHasReason(t *testing.T) {
	rec := doHTTP(t, phraseItemsHandler(t, CaseSnake).BatchUpdate(), http.MethodPatch, "/items/_batch", `{"items":[{"title":"x"}]}`)
	if resp := decodeBatch(t, rec); rec.Code != http.StatusBadRequest || len(resp.Results) != 1 || resp.Results[0].Reason != reasonItemMissingKey.Code() || resp.Results[0].Error != "missing id" {
		t.Fatalf("batch update = %d %+v", rec.Code, resp)
	}
}

func TestBatchDeleteManyMissingIDRollsBack(t *testing.T) {
	ch, db := covBatchHandler(t)
	mustExec(t, db, `INSERT INTO bn (id, title) VALUES ('a', 'first'), ('', 'legacy')`)
	if ids, err := ch.BatchDeleteMany(t.Context(), []string{"a", ""}); err == nil || rowCount(t, db, "bn") != 2 {
		t.Fatalf("BatchDeleteMany ids=%q err=%v rows=%d", ids, err, rowCount(t, db, "bn"))
	}
}

func TestBatchDeleteMissingIDRollsBack(t *testing.T) {
	for _, missing := range []string{`null`, `""`} {
		t.Run(missing, func(t *testing.T) {
			ch, db := covBatchHandler(t)
			mustExec(t, db, `INSERT INTO bn (id, title) VALUES ('a', 'first'), ('', 'legacy'), ('b', 'last')`)
			rec := httptest.NewRecorder()
			ch.BatchDelete()(rec, batchReq(http.MethodDelete, `{"ids":["a",`+missing+`,"b"]}`))
			if resp := decodeBatch(t, rec); rec.Code != http.StatusBadRequest || resp.Committed || len(resp.Results) != 3 ||
				resp.Results[1].Reason != reasonMissingID.Code() || !resp.Results[2].Skipped || rowCount(t, db, "bn") != 3 {
				t.Fatalf("batch delete = %d %+v rows=%d", rec.Code, resp, rowCount(t, db, "bn"))
			}
		})
	}
}

func TestBatchFoldRefusalIsDeterministic(t *testing.T) {
	ch := phraseItemsHandler(t, CaseCamel)
	body := assertDeterministic400(t, func() *httptest.ResponseRecorder {
		return doHTTP(t, ch.BatchCreate(), http.MethodPost, "/items/_batch", `{"items":[{"bodyText":"a","body_text":"b"}]}`)
	})
	if !strings.Contains(body, "bodyText") || !strings.Contains(body, "body_text") || strings.Contains(body, "another spelling") {
		t.Fatalf("refusal = %s, want keys_fold naming both spellings", body)
	}
}

func TestMultipartRefusalIsDeterministic(t *testing.T) {
	ch, _ := dupFormHandler(t)
	raw := "--B\r\nContent-Disposition: form-data; name=\"title\"\r\n\r\none\r\n--B\r\nContent-Disposition: form-data; name=\"title\"\r\n\r\ntwo\r\n" +
		"--B\r\nContent-Disposition: form-data; name=\"zeta\"\r\n\r\none\r\n--B\r\nContent-Disposition: form-data; name=\"zeta\"\r\n\r\ntwo\r\n--B--\r\n"
	body := assertDeterministic400(t, func() *httptest.ResponseRecorder {
		return doHTTP(t, ch.Create(), http.MethodPost, "/dupmp_notes", raw, asUser("alice"), withHeader("Content-Type", "multipart/form-data; boundary=B"))
	})
	if !strings.Contains(body, `"reason":"`+reasonDupFormKey.Code()+`"`) || !strings.Contains(body, `\"title\"`) {
		t.Fatalf("refusal = %s, want duplicate_form_key naming title", body)
	}
}

func TestBatchCreate_AnonymousIsRejected(t *testing.T) {
	installOwnerExtractor(t)
	ch, _ := setupOwnerScopedHandler(t)
	wantStatus(t, doHTTP(t, ch.BatchCreate(), http.MethodPost, "/api/logs/_batch", `{"items":[{"notes":"a"},{"notes":"b"}]}`), http.StatusUnauthorized)
}

func TestBatchUpdate_AnonymousIsRejected(t *testing.T) {
	installOwnerExtractor(t)
	ch, db := setupOwnerScopedHandler(t)
	seedRow(t, db, "log-a1", "alice", "alice original")
	wantStatus(t, doHTTP(t, ch.BatchUpdate(), http.MethodPost, "/api/logs/_batch_update", `{"items":[{"id":"log-a1","notes":"hijacked"}]}`), http.StatusUnauthorized)
	var notes string
	if mustNoErr(t, db.QueryRow(`SELECT notes FROM logs WHERE id=?`, "log-a1").Scan(&notes)); notes != "alice original" {
		t.Errorf("anonymous BatchUpdate mutated row: %q", notes)
	}
}

func TestBatchDelete_AnonymousIsRejected(t *testing.T) {
	installOwnerExtractor(t)
	ch, db := setupOwnerScopedHandler(t)
	seedRow(t, db, "log-a1", "alice", "alice's row")
	wantStatus(t, doHTTP(t, ch.BatchDelete(), http.MethodPost, "/api/logs/_batch_delete", `{"ids":["log-a1"]}`), http.StatusUnauthorized)
	if rowCount(t, db, "logs", "id = 'log-a1'") != 1 {
		t.Errorf("anonymous BatchDelete removed row")
	}
}

func TestBatchRoutesMatchSingleRow(t *testing.T) {
	ch, db := setupSecurityTestHandler(t, makeEntityConfig("posts", "posts", "", []schema.Field{strField("title"), strField("parent_id")}, func(c *entity.EntityConfig) {
		c.Exposure, c.Relations = &entity.ExposureConfig{Public: true}, []entity.Relation{entity.BelongsTo("parent", "posts", "parent_id")}
	}), `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT, parent_id TEXT)`)
	seedRows(t, db, "posts", []map[string]any{{"id": "p1", "title": "seed"}})
	seen := map[hook.HookType][2]string{}
	ch.Registry, ch.Hooks = stubRegistry{byName: map[string]*entity.Entity{"posts": ch.Entity}}, hook.NewHookRegistry()
	ch.ChildHooks = func(string) *hook.HookRegistry { return ch.Hooks }
	ch.Hooks.RegisterHook(hook.BeforeGet, func(_ context.Context, d any) error { return d.(*hook.GetPayload).Request.ParseForm() })
	for _, ht := range []hook.HookType{hook.AfterCreate, hook.AfterUpdate, hook.AfterDelete} {
		ch.Hooks.RegisterHook(ht, func(ctx context.Context, _ any) error {
			if r := AuditRequestFromContext(ctx); r != nil {
				seen[ht] = [2]string{r.UserAgent(), r.Form.Get("audit")}
			}
			return nil
		})
	}
	for _, rt := range []struct {
		name, method, body string
		serve              http.HandlerFunc
		hook               hook.HookType
	}{
		{"create", http.MethodPost, `{"items":[{"title":"a","parent_id":"p1"}]}`, ch.BatchCreate(), hook.AfterCreate},
		{"update", http.MethodPatch, `{"items":[{"id":"p1","title":"b"}]}`, ch.BatchUpdate(), hook.AfterUpdate},
		{"delete", http.MethodDelete, `{"ids":["p1"]}`, ch.BatchDelete(), hook.AfterDelete},
	} {
		rec := doHTTP(t, rt.serve, rt.method, "/posts/_batch?audit="+rt.name, rt.body, withHeader("User-Agent", "batch-agent/"+rt.name))
		wantStatus(t, rec, http.StatusOK)
		if rec.Header().Get("Cache-Control") != "no-store" || seen[rt.hook] != [2]string{"batch-agent/" + rt.name, rt.name} {
			t.Errorf("batch %s: cc=%q meta=%v", rt.name, rec.Header().Get("Cache-Control"), seen[rt.hook])
		}
	}
}
