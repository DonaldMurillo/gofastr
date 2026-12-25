package crud

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/hook"
)

func TestCascadeRefusesHiddenRelation(t *testing.T) {
	for _, c := range []struct {
		name, value string
		rel         entity.Relation
		field       *schema.Field
	}{
		{"has_many hidden", `[{"id":"n1","body_text":"SECRET"}]`, entity.HasMany("child_rows", "notes", "post_id").WithCascadeWrite(true), nil},
		{"has_one hidden", `{"id":"n1","body_text":"SECRET"}`, entity.HasOne("profile_row", "notes", "post_id").WithCascadeWrite(true), nil},
		{"belongs_to hidden", `{"id":"n1","body_text":"SECRET"}`, entity.BelongsTo("lead_row", "notes", "note_id").WithCascadeWrite(true), nil},
		{"many_to_many hidden", `["seed"]`, entity.ManyToMany("tag_rows", "notes", "post_notes", "post_id", "note_id").WithCascadeWrite(true), nil},
		{"has_many behind a hidden field", `[{"id":"n1","body_text":"SECRET"}]`, entity.HasMany("child_rows", "notes", "post_id").WithCascadeWrite(true),
			&schema.Field{Name: "child_rows", Type: schema.JSON, Hidden: true}},
	} {
		t.Run(c.name, func(t *testing.T) {
			rel := c.rel
			if c.field == nil {
				rel.Hidden = true
			}
			ch, conn := hiddenCascadeFixture(t, rel, c.field)
			checkHiddenCascadePost(t, ch, conn, rel, c.value)
			checkHiddenCascadeMutate(t, ch, conn, rel)
		})
	}
}

func checkHiddenCascadePost(t *testing.T, ch *CrudHandler, conn *sql.DB, rel entity.Relation, rawVal string) {
	t.Helper()
	rec := doHTTP(t, ch.Create(), http.MethodPost, "/posts", fmt.Sprintf(`{"id":"p1","title":"t",%q:%s}`, ch.convertKey(rel.Name), rawVal))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "cascade_relation_hidden") || strings.Contains(rec.Body.String(), "SECRET") {
		t.Errorf("POST through hidden relation = %d %s", rec.Code, rec.Body.String())
	}
	if got := cascadeCounts(t, conn); got != [3]int{0, 1, 0} {
		t.Errorf("refused write left counts=%v, want [0 1 0]", got)
	}
}

func checkHiddenCascadeMutate(t *testing.T, ch *CrudHandler, conn *sql.DB, rel entity.Relation) {
	t.Helper()
	row := map[string]any{"id": "n2", "body_text": "server"}
	nested := map[entity.RelationType]any{entity.RelHasMany: []any{row}, entity.RelManyToMany: []any{"seed"}}[rel.Type]
	if nested == nil {
		nested = row
	}
	_, err := ch.CreateOne(WithServerWrites(context.Background()), map[string]any{"id": "p2", "title": "t", rel.Name: nested})
	mustNoErr(t, err)
	before := cascadeCounts(t, conn)
	if _, err := ch.UpdateOne(context.Background(), "p2", map[string]any{"title": "moved", rel.Name: nested}); !hasViolation(err, rel.Name, "validation.cascade_relation_hidden") {
		t.Errorf("update through hidden relation = %v", err)
	}
	if cascadeCounts(t, conn) != before || queryVal[string](t, conn, `SELECT title FROM posts WHERE id = 'p2'`) != "t" {
		t.Errorf("refused update mutated rows")
	}
	for _, id := range []string{"p2", "p3"} {
		if _, err := ch.UpsertOne(context.Background(), map[string]any{"id": id, "title": "moved", rel.Name: nested}); !hasViolation(err, rel.Name, "validation.cascade_relation_hidden") {
			t.Errorf("upsert %s through hidden relation = %v", id, err)
		}
	}
	if cascadeCounts(t, conn) != before {
		t.Errorf("refused upsert mutated rows")
	}
}

func hiddenCascadeFixture(t *testing.T, rel entity.Relation, extra *schema.Field) (*CrudHandler, *sql.DB) {
	t.Helper()
	fields := []schema.Field{strField("id"), strField("title"), strField("note_id")}
	if extra != nil {
		fields = append(fields, *extra)
	}
	pub := &entity.ExposureConfig{Public: true}
	hs, _, conn := newGraphHandlers(t, []entity.EntityConfig{
		entity.EntityConfig{Name: "notes", Table: "notes", Fields: []schema.Field{strField("id"), strField("post_id"), strField("body_text")}, Exposure: pub}.WithTimestamps(false),
		entity.EntityConfig{Name: "posts", Table: "posts", Fields: fields, Relations: []entity.Relation{rel}, Exposure: pub}.WithTimestamps(false),
	}, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT, note_id TEXT, child_rows TEXT)`,
		`CREATE TABLE notes (id TEXT PRIMARY KEY, post_id TEXT, body_text TEXT)`,
		`CREATE TABLE post_notes (post_id TEXT, note_id TEXT, PRIMARY KEY (post_id, note_id))`)
	seedRows(t, conn, "notes", []map[string]any{{"id": "seed", "body_text": "seed"}})
	return hs["posts"], conn
}

func cascadeCounts(t *testing.T, conn *sql.DB) [3]int {
	t.Helper()
	return [3]int{rowCount(t, conn, "posts"), rowCount(t, conn, "notes"), rowCount(t, conn, "post_notes")}
}

func hasViolation(err error, field, code string) bool {
	var verr *ValidationError
	if !errors.As(err, &verr) {
		return false
	}
	for _, v := range verr.fields[field] {
		if v.Reason.Key() == code {
			return true
		}
	}
	return false
}

func hookScopedNotesHandler(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	conn := openTestDB(t,
		`CREATE TABLE notes (id TEXT PRIMARY KEY, post_id TEXT, status TEXT, body TEXT)`,
		`CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT, note_id TEXT)`,
		`CREATE TABLE post_notes (post_id TEXT NOT NULL, note_id TEXT NOT NULL, PRIMARY KEY (post_id, note_id))`)
	notes, posts := cascadeEntity("notes", []schema.Field{strField("post_id"), strField("status"), strField("body")}), cascadePostsEntity()
	notes.SetDB(conn)
	posts.SetDB(conn)
	ch := cascadeHandler(conn, CaseSnake, posts, notes)
	nh := hook.NewHookRegistry()
	pubOnly := func(_ context.Context, d any) error {
		switch p := d.(type) {
		case *hook.ListPayload:
			p.AddWhere("status = $1", "published")
		case *hook.GetPayload:
			p.AddWhere("status = $1", "published")
		}
		return nil
	}
	nh.RegisterHook(hook.BeforeList, pubOnly)
	nh.RegisterHook(hook.BeforeGet, pubOnly)
	ch.ChildHooks = func(name string) *hook.HookRegistry { return map[string]*hook.HookRegistry{"notes": nh}[name] }
	return ch, conn
}

func sendPosts(ch *CrudHandler, method, path, id, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if id != "" {
		r.SetPathValue("id", id)
	}
	rec := httptest.NewRecorder()
	if method == http.MethodPost {
		ch.Create()(rec, r)
	} else {
		ch.Update()(rec, r)
	}
	return rec
}

func TestCascadeHonoursChildBeforeHookScope(t *testing.T) {
	ch, conn := hookScopedNotesHandler(t)
	seedRows(t, conn, "notes", []map[string]any{
		{"id": "n-draft", "post_id": "p0", "status": "draft", "body": "DRAFT-SECRET"},
		{"id": "n-pub", "post_id": "p1", "status": "published", "body": "PUB"},
	})
	seedRows(t, conn, "posts", []map[string]any{{"id": "p0", "title": "seed"}, {"id": "p1", "title": "seed"}})
	if gr := doHTTP(t, ch.Get(), http.MethodGet, "/posts/p0?include=notes", nil, withPathID("p0")); gr.Code != http.StatusOK || strings.Contains(gr.Body.String(), "DRAFT-SECRET") {
		t.Fatalf("precondition include = %d %s", gr.Code, gr.Body.String())
	}
	for _, c := range []struct{ name, method, path, id, body string }{
		{"m2m bare-id link", http.MethodPost, "/posts", "", `{"title":"t","tagged":["%s"]}`},
		{"m2m item update", http.MethodPost, "/posts", "", `{"title":"t","tagged":[{"id":"%s","status":"draft"}]}`},
		{"has_many item update", http.MethodPut, "/posts/p0", "p0", `{"title":"t","notes":[{"id":"%s","body":"x"}]}`},
		{"has_one item update", http.MethodPut, "/posts/p0", "p0", `{"title":"t","note":{"id":"%s","body":"x"}}`},
		{"belongs_to reference", http.MethodPost, "/posts", "", `{"title":"t","note_id":"%s"}`},
	} {
		missing := sendPosts(ch, c.method, c.path, c.id, strings.ReplaceAll(c.body, "%s", "no-such-note"))
		hidden := sendPosts(ch, c.method, c.path, c.id, strings.ReplaceAll(c.body, "%s", "n-draft"))
		if hidden.Code != missing.Code || hidden.Code != http.StatusNotFound || strings.Contains(hidden.Body.String(), "DRAFT-SECRET") {
			t.Errorf("SECURITY: %s: hidden=%d missing=%d (%s)", c.name, hidden.Code, missing.Code, hidden.Body.String())
		}
	}
	if rec := sendPosts(ch, http.MethodPut, "/posts/p0", "p0", `{"title":"t","note":{"body":"OVERWRITE"}}`); strings.Contains(rec.Body.String(), "DRAFT-SECRET") {
		t.Errorf("SECURITY: has_one update leaked draft: %s", rec.Body.String())
	}
	if queryVal[string](t, conn, `SELECT body FROM notes WHERE id = 'n-draft'`) != "DRAFT-SECRET" {
		t.Errorf("SECURITY: cascade write changed hook-hidden note")
	}
	if rec := sendPosts(ch, http.MethodPost, "/posts", "", `{"title":"t","tagged":[{"id":"n-pub","body":"PUB2"}],"note_id":"n-pub"}`); rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), "PUB2") {
		t.Fatalf("visible note: %d %s", rec.Code, rec.Body.String())
	}
}

func TestCascadeReadBackHonoursChildBeforeHookScope(t *testing.T) {
	ch, conn := hookScopedNotesHandler(t)
	seedRows(t, conn, "notes", []map[string]any{{"id": "n-pub", "status": "published", "body": "WAS-PUBLIC"}})
	draft, pub := `{"status":"draft","body":"DRAFT-SECRET"}`, `{"status":"published","body":"PUB"}`
	got := postCascade(t, ch, `{"title":"t","note":`+draft+`,"notes":[`+draft+`],"tagged":[`+draft+`,{"id":"n-pub","status":"draft"}]}`)
	tagged, _ := got["tagged"].([]any)
	if len(tagged) != 2 {
		t.Fatalf("tagged = %v, want 2", got["tagged"])
	}
	for rel, c := range map[string]any{"note": got["note"], "notes": firstOf(t, got["notes"]), "tagged created": tagged[0], "tagged moved": tagged[1]} {
		if m, ok := c.(map[string]any); !ok || len(m) != 1 || m["id"] == nil {
			t.Errorf("SECURITY: %s = %v, want id only", rel, c)
		}
	}
	if got = postCascade(t, ch, `{"title":"t","note":`+pub+`,"notes":[`+pub+`]}`); got["note"].(map[string]any)["body"] != "PUB" {
		t.Fatalf("published cascade child = %v", got["note"])
	}
}

type undeclaredBelongsToCase struct {
	name, method, payloadFmt string
	seedParent               bool
}

func TestBelongsToNeedsDeclaredKey(t *testing.T) {
	ops := []undeclaredBelongsToCase{
		{"create", http.MethodPost, `{"id":"p1","title":"after",%q:{"id":"new","name":"SECRET"}}`, false},
		{"update-new", http.MethodPatch, `{"title":"after",%q:{"name":"SECRET"}}`, true},
		{"update-existing", http.MethodPatch, `{"id":"p1","title":"after",%q:{"id":"old","name":"SECRET"}}`, true},
	}
	for _, relation := range []string{"lead", "reviewer"} {
		for _, op := range ops {
			t.Run(relation+"/"+op.name, func(t *testing.T) { checkBelongsToUndeclaredKey(t, relation, op) })
		}
	}
}

func checkBelongsToUndeclaredKey(t *testing.T, relation string, op undeclaredBelongsToCase) {
	t.Helper()
	fk, pub := relation+"_id", &entity.ExposureConfig{Public: true}
	hs, _, conn := newGraphHandlers(t, []entity.EntityConfig{
		entity.EntityConfig{Name: "people", Table: "people", Fields: []schema.Field{{Name: "id", Type: schema.String, AutoGenerate: schema.AutoUUID}, strField("name")}, Exposure: pub}.WithTimestamps(false),
		entity.EntityConfig{Name: "parents", Table: "parents", Fields: []schema.Field{strField("id"), strField("title")}, Relations: []entity.Relation{entity.BelongsTo(relation, "people", fk).WithCascadeWrite(true)}, Exposure: pub}.WithTimestamps(false),
	}, `CREATE TABLE people (id TEXT PRIMARY KEY, name TEXT)`, fmt.Sprintf(`CREATE TABLE parents (id TEXT PRIMARY KEY, title TEXT, %s TEXT)`, fk))
	seedRows(t, conn, "people", []map[string]any{{"id": "old", "name": "original"}})
	write := hs["parents"].Create()
	if op.seedParent {
		seedRows(t, conn, "parents", []map[string]any{{"id": "p1", "title": "before", fk: "old"}})
		write = hs["parents"].Update()
	}
	rec := doHTTP(t, write, op.method, "/parents/p1", fmt.Sprintf(op.payloadFmt, relation), withPathID("p1"))
	body := rec.Body.String()
	if rec.Code != http.StatusBadRequest || !strings.Contains(body, relation) || !strings.Contains(body, "cascade_key_not_writable") || strings.Contains(body, "SECRET") {
		t.Errorf("%s = %d %s", op.method, rec.Code, body)
	}
	if rowCount(t, conn, "people") != 1 || queryVal[string](t, conn, `SELECT name FROM people WHERE id = 'old'`) != "original" {
		t.Errorf("people mutated")
	}
	if !op.seedParent && rowCount(t, conn, "parents") != 0 {
		t.Errorf("created parent row")
	}
	if op.seedParent && (queryVal[string](t, conn, `SELECT title FROM parents WHERE id = 'p1'`) != "before" || queryVal[string](t, conn, `SELECT `+fk+` FROM parents WHERE id = 'p1'`) != "old") {
		t.Errorf("parent mutated")
	}
}

func relwriteWorld(t *testing.T) *CrudHandler {
	t.Helper()
	hs, _, conn := newGraphHandlers(t, []entity.EntityConfig{
		makeEntityConfig("orders", "orders", "user_id", []schema.Field{strField("user_id", true), strField("total")}),
		makeEntityConfig("items", "items", "user_id", []schema.Field{strField("id"), strField("user_id", true), strField("order_id"), strField("label")},
			func(c *entity.EntityConfig) {
				c.Relations = []entity.Relation{entity.BelongsTo("order", "orders", "order_id")}
			}),
	}, `CREATE TABLE orders (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, total TEXT)`, `CREATE TABLE items (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, order_id TEXT, label TEXT)`)
	seedRows(t, conn, "orders", []map[string]any{{"id": "o-alice", "user_id": "alice", "total": "10.00"}, {"id": "o-bob", "user_id": "bob", "total": "20.00"}})
	return hs["items"]
}

func TestRelWriteForeignBelongsToRefused(t *testing.T) {
	ch := relwriteWorld(t)
	wantStatus(t, doHTTP(t, ch.Create(), http.MethodPost, "/items", `{"id":"i1","label":"mine","order_id":"o-bob"}`, asUser("alice")), http.StatusNotFound)
	wantStatus(t, doHTTP(t, ch.Create(), http.MethodPost, "/items", `{"id":"i2","label":"mine","order_id":"o-alice"}`, asUser("alice")), http.StatusCreated)
	wantStatus(t, doHTTP(t, ch.Update(), http.MethodPatch, "/items/i2", `{"order_id":"o-bob"}`, asUser("alice"), withPathID("i2")), http.StatusNotFound)
	wantStatus(t, doHTTP(t, ch.Update(), http.MethodPatch, "/items/i2", `{"order_id":"o-alice","label":"moved"}`, asUser("alice"), withPathID("i2")), http.StatusOK)
}

func TestRelWriteCrossOwnerAndServerWritesExempt(t *testing.T) {
	ch := relwriteWorld(t)
	wantStatus(t, doHTTP(t, ch.Create(), http.MethodPost, "/items", `{"id":"i3","label":"admin","order_id":"o-bob"}`, asUser("alice"), withCrossOwner()), http.StatusCreated)
	wantStatus(t, doHTTP(t, ch.Create(), http.MethodPost, "/items", `{"id":"i4","label":"import","order_id":"o-bob"}`, asUser("alice"), withCtx(WithServerWrites)), http.StatusCreated)
}

func TestRelWriteUnscopedTargetUntouched(t *testing.T) {
	hs, _, conn := newGraphHandlers(t, []entity.EntityConfig{
		makeEntityConfig("catalogs", "catalogs", "", []schema.Field{strField("name")}),
		makeEntityConfig("widgets", "widgets", "user_id", []schema.Field{strField("id"), strField("user_id", true), strField("catalog_id"), strField("label")},
			func(c *entity.EntityConfig) {
				c.Relations = []entity.Relation{entity.BelongsTo("catalog", "catalogs", "catalog_id")}
			}),
	}, `CREATE TABLE catalogs (id TEXT PRIMARY KEY, name TEXT)`, `CREATE TABLE widgets (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, catalog_id TEXT, label TEXT)`)
	seedRows(t, conn, "catalogs", []map[string]any{{"id": "c1", "name": "shared"}})
	wantStatus(t, doHTTP(t, hs["widgets"].Create(), http.MethodPost, "/widgets", `{"id":"w1","label":"x","catalog_id":"c1"}`, asUser("alice")), http.StatusCreated)
}

func TestRelWriteMissingTargetStill404sViaGuard(t *testing.T) {
	wantStatus(t, doHTTP(t, relwriteWorld(t).Create(), http.MethodPost, "/items", `{"id":"i5","label":"ghost","order_id":"o-ghost"}`, asUser("alice")), http.StatusNotFound)
}
