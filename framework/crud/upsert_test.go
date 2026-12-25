package crud

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/internal/casing"
)

func upsertSecurityContext(userID, tenantID string) context.Context {
	ctx := context.Background()
	if userID != "" {
		ctx = handler.SetUser(ctx, &testUser{id: userID})
	}
	if tenantID != "" {
		ctx = tenant.SetTenantID(ctx, tenantID)
	}
	return ctx
}

func violationKeys(err error) map[string][]string {
	var validation *ValidationError
	if !errors.As(err, &validation) {
		return nil
	}
	out := map[string][]string{}
	for field, vs := range validation.Fields() {
		for _, v := range vs {
			out[field] = append(out[field], v.Reason.Key())
		}
	}
	return out
}

func queryLines(t testing.TB, conn *sql.DB, q string) []string {
	t.Helper()
	rows, err := conn.Query(q)
	mustNoErr(t, err)
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		mustNoErr(t, rows.Scan(&s))
		out = append(out, s)
	}
	mustNoErr(t, rows.Err())
	return out
}

func mustUpsertOK(t *testing.T, ch *CrudHandler, ctx context.Context, body map[string]any) map[string]any {
	t.Helper()
	row, err := ch.UpsertOne(ctx, body)
	mustNoErr(t, err)
	return row
}

func mustUpsertFail(t *testing.T, ch *CrudHandler, ctx context.Context, body map[string]any) error {
	t.Helper()
	_, err := ch.UpsertOne(ctx, body)
	mustErr(t, err)
	return err
}

func mustUpsertErrIs(t *testing.T, ch *CrudHandler, ctx context.Context, body map[string]any, target error) {
	t.Helper()
	if err := mustUpsertFail(t, ch, ctx, body); !errors.Is(err, target) {
		t.Fatalf("err = %v, want %v", err, target)
	}
}

func upsertHookMock(t *testing.T) (*CrudHandler, sqlmock.Sqlmock) {
	t.Helper()
	conn, mock, err := sqlmock.New()
	mustNoErr(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return NewCrudHandler(entity.Define("notes", entity.EntityConfig{Table: "notes", Fields: []schema.Field{strField("id"), strField("title")}}.WithTimestamps(false)), conn).WithJSONCase(CaseSnake), mock
}

func expectMockConflict(mock sqlmock.Sqlmock, lock, newTitle string) {
	mock.ExpectBegin()
	mock.ExpectQuery(`SELECT id, title FROM notes WHERE id = \$1` + lock).WithArgs("existing").WillReturnRows(sqlmock.NewRows([]string{"id", "title"}).AddRow("existing", "old"))
	mock.ExpectQuery(`INSERT INTO notes .* ON CONFLICT .* DO UPDATE SET`).WithArgs("existing", newTitle).WillReturnRows(sqlmock.NewRows([]string{"id", "title"}).AddRow("existing", newTitle))
	mock.ExpectCommit()
}

func TestUpsertBeforeUpdateConflictFailsClosed(t *testing.T) {
	for name, hk := range map[string]hook.HookFunc{
		"reject": func(context.Context, any) error { return errors.New("update rejected") },
		"stamp":  func(_ context.Context, d any) error { d.(map[string]any)["title"] = "stamped"; return nil },
	} {
		t.Run(name, func(t *testing.T) { checkUpsertBeforeUpdateConflict(t, hk) })
	}
}

func checkUpsertBeforeUpdateConflict(t *testing.T, hk hook.HookFunc) {
	t.Helper()
	ch, mock := upsertHookMock(t)
	expectMockConflict(mock, "", "first")
	mustUpsertOK(t, ch, context.Background(), map[string]any{"id": "existing", "title": "first"})
	mustNoErr(t, mock.ExpectationsWereMet())
	calls := 0
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.BeforeUpdate, func(ctx context.Context, d any) error { calls++; return hk(ctx, d) })
	for _, p := range []hook.HookType{hook.BeforeCreate, hook.AfterCreate, hook.AfterUpdate} {
		ch.Hooks.RegisterHook(p, func(context.Context, any) error { calls++; return nil })
	}
	body := map[string]any{"id": "existing", "title": "bypass"}
	res, err := ch.UpsertOne(context.Background(), body)
	if err == nil || !strings.Contains(err.Error(), "BeforeUpdate") || !strings.Contains(err.Error(), "UpdateOne") || res != nil || calls != 0 || !reflect.DeepEqual(body, map[string]any{"id": "existing", "title": "bypass"}) {
		t.Fatalf("refused upsert: res=%v err=%v hooks=%d body=%v", res, err, calls, body)
	}
}

func TestUpsertBeforeUpdateNewKeyFailsClosed(t *testing.T) {
	ch, _ := upsertHookMock(t)
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.BeforeUpdate, func(context.Context, any) error { return nil })
	if err := mustUpsertFail(t, ch, WithServerWrites(context.Background()), map[string]any{"id": "new", "title": "new"}); !strings.Contains(err.Error(), "BeforeUpdate") {
		t.Fatalf("new key bypassed BeforeUpdate guard: %v", err)
	}
}

func TestUpsertReadLocksTheRowOnPostgres(t *testing.T) {
	ch, mock := upsertHookMock(t)
	rememberDialect(ch.DB.(*sql.DB), true)
	expectMockConflict(mock, " FOR UPDATE", "new")
	mustUpsertOK(t, ch, context.Background(), map[string]any{"id": "existing", "title": "new"})
	mustNoErr(t, mock.ExpectationsWereMet())
}

func upsertCascadeFixture(t *testing.T, arm string, jc JSONCase, extraFields ...schema.Field) (*CrudHandler, *sql.DB) {
	t.Helper()
	fields := []schema.Field{strField("id"), strField("title"), strField("note_id")}
	for _, e := range extraFields {
		if i := slices.IndexFunc(fields, func(f schema.Field) bool { return f.Name == e.Name }); i >= 0 {
			fields[i] = e
		} else {
			fields = append(fields, e)
		}
	}
	hs, _, conn := newGraphHandlers(t, []entity.EntityConfig{
		entity.EntityConfig{Name: "notes", Table: "notes", Fields: []schema.Field{strField("id"), strField("post_id"), strField("body_text")}}.WithTimestamps(false),
		entity.EntityConfig{Name: "posts", Table: "posts", Fields: fields, Relations: []entity.Relation{entity.HasMany("child_rows", "notes", "post_id").WithCascadeWrite(true), entity.HasOne("profile_row", "notes", "post_id").WithCascadeWrite(true), entity.BelongsTo("lead_row", "notes", "note_id").WithCascadeWrite(true), entity.ManyToMany("_tags", "notes", "post_notes", "post_id", "note_id").WithCascadeWrite(true)}}.WithTimestamps(false),
	}, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT, note_id TEXT, child_rows TEXT, profile_row TEXT, profileRow TEXT, tag_label TEXT)`, `CREATE TABLE notes (id TEXT PRIMARY KEY, post_id TEXT, body_text TEXT)`, `CREATE TABLE post_notes (post_id TEXT, note_id TEXT, PRIMARY KEY (post_id, note_id))`)
	hs["posts"].WithJSONCase(jc)
	seedRows(t, conn, "notes", []map[string]any{{"id": "child", "body_text": "before-child"}})
	if arm == "conflict" {
		seedRows(t, conn, "posts", []map[string]any{{"id": "parent", "title": "before"}})
		seedRows(t, conn, "notes", []map[string]any{{"id": "kid", "post_id": "parent", "body_text": "before-kid"}})
	}
	return hs["posts"], conn
}

func upsertCascadeState(t *testing.T, conn *sql.DB) string {
	t.Helper()
	var out strings.Builder
	for _, q := range []string{`SELECT id || '|' || COALESCE(title, '') || '|' || COALESCE(note_id, '') FROM posts ORDER BY id`, `SELECT id || '|' || COALESCE(post_id, '') || '|' || COALESCE(body_text, '') FROM notes ORDER BY id`, `SELECT post_id || '|' || note_id FROM post_notes ORDER BY post_id, note_id`} {
		out.WriteString(strings.Join(queryLines(t, conn, q), "\n") + "\n--\n")
	}
	return out.String()
}

func checkUpsertMatchesControl(t *testing.T, arm string, jc JSONCase, fields []schema.Field, body, hookAdds map[string]any) map[string]any {
	t.Helper()
	control, controlDB := upsertCascadeFixture(t, arm, jc, fields...)
	cb := maps.Clone(body)
	maps.Copy(cb, hookAdds)
	want, wantErr := map[string]any(nil), error(nil)
	if arm == "insert" {
		want, wantErr = control.CreateOne(context.Background(), cb)
	} else {
		want, wantErr = control.UpdateOne(context.Background(), "parent", cb)
	}
	ch, conn := upsertCascadeFixture(t, arm, jc, fields...)
	afterHooks := 0
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.BeforeCreate, func(_ context.Context, d any) error { maps.Copy(d.(map[string]any), hookAdds); return nil })
	incAfter := func(context.Context, any) error { afterHooks++; return nil }
	ch.Hooks.RegisterHook(hook.AfterCreate, incAfter)
	ch.Hooks.RegisterHook(hook.AfterUpdate, incAfter)
	got, err := ch.UpsertOne(context.Background(), maps.Clone(body))
	if (err == nil) != (wantErr == nil) {
		t.Fatalf("%s upsert=%v,%v control=%v,%v", arm, got, err, want, wantErr)
	}
	if err != nil {
		if gk, wk := violationKeys(err), violationKeys(wantErr); !reflect.DeepEqual(gk, wk) || (gk == nil && err.Error() != wantErr.Error()) {
			t.Errorf("%s err=%v (%v) control=%v (%v)", arm, err, gk, wantErr, wk)
		}
	} else if !reflect.DeepEqual(got, want) || afterHooks != 1 {
		t.Errorf("%s upsert=%v (after=%d) control=%v", arm, got, afterHooks, want)
	}
	if gs, ws := upsertCascadeState(t, conn), upsertCascadeState(t, controlDB); gs != ws {
		t.Errorf("%s state\n%s\ncontrol\n%s", arm, gs, ws)
	}
	return got
}

func cascadeValues(rel entity.Relation) []any {
	nested := map[string]any{"id": "new-child", "body_text": "nested child"}
	switch rel.Type {
	case entity.RelHasMany:
		return []any{nil, []any{nested}, []any{}, []any{map[string]any{"id": "child", "body_text": "after-child"}}}
	case entity.RelManyToMany:
		return []any{nil, []any{"child"}, []any{}, []any{nested}}
	default:
		return []any{nil, nested, map[string]any{"id": "child", "body_text": "after-child"}, map[string]any{}, ""}
	}
}

func TestUpsertCascadesMatchCreateAndUpdate(t *testing.T) {
	for _, jc := range []JSONCase{CaseSnake, CaseCamel} {
		fx, _ := upsertCascadeFixture(t, "insert", jc)
		for _, rel := range fx.Entity.Config.Relations {
			checkUpsertRelCases(t, fx, jc, rel)
		}
	}
}

func checkUpsertRelCases(t *testing.T, fx *CrudHandler, jc JSONCase, rel entity.Relation) {
	t.Helper()
	keys := []string{rel.Name, fx.convertKey(rel.Name), casing.ToSnake(fx.convertKey(rel.Name))}
	for i, key := range keys {
		if slices.Contains(keys[:i], key) {
			continue
		}
		for vi, val := range cascadeValues(rel) {
			for _, arm := range []string{"insert", "conflict"} {
				t.Run(fmt.Sprintf("%s/%s/%d/%s", jc, key, vi, arm), func(t *testing.T) {
					checkUpsertMatchesControl(t, arm, jc, nil, map[string]any{"id": "parent", "title": "after", key: val}, nil)
				})
			}
		}
	}
}

func TestUpsertCascadeTakesItsArmsRules(t *testing.T) {
	body := map[string]any{"id": "parent", "title": "after", "lead_row": map[string]any{"id": "child", "body_text": "after-child"}}
	checkUpsertMatchesControl(t, "insert", CaseSnake, nil, body, nil)
	if got := checkUpsertMatchesControl(t, "conflict", CaseSnake, nil, body, nil); got == nil || got["lead_row"] == nil {
		t.Fatalf("conflict upsert = %v, want updated lead_row", got)
	}
}

func TestUpsertCascadeFillsRequiredKey(t *testing.T) {
	fields := []schema.Field{strField("note_id", true)}
	existing := map[string]any{"id": "parent", "title": "after", "lead_row": map[string]any{"id": "child", "body_text": "lead"}}
	if got := checkUpsertMatchesControl(t, "insert", CaseSnake, fields, existing, nil); got != nil {
		t.Fatalf("insert existing child = %v", got)
	}
	if got := checkUpsertMatchesControl(t, "conflict", CaseSnake, fields, existing, nil); got == nil || got["note_id"] != "child" {
		t.Fatalf("conflict = %v, want note_id child", got)
	}
	if got := checkUpsertMatchesControl(t, "insert", CaseSnake, fields, map[string]any{"id": "parent", "title": "after", "lead_row": map[string]any{"id": "fresh", "body_text": "lead"}}, nil); got == nil || got["note_id"] != "fresh" {
		t.Fatalf("insert fresh = %v, want note_id fresh", got)
	}
}

func TestUpsertCascadeOnlyConflictIsAWrite(t *testing.T) {
	for rel, nested := range map[string]any{"child_rows": []any{map[string]any{"id": "kid", "body_text": "after-kid"}}, "_tags": []any{"child"}} {
		if got := checkUpsertMatchesControl(t, "conflict", CaseSnake, nil, map[string]any{"id": "parent", rel: nested}, nil); got == nil || got[rel] == nil {
			t.Fatalf("conflict upsert %s = %v", rel, got)
		}
	}
}

func TestUpsertCascadesEveryRelationAtOnce(t *testing.T) {
	arms := map[string][3]string{"insert": {"many-child", "one-child", "lead-child"}, "conflict": {"kid", "kid", "child"}}
	for _, jc := range []JSONCase{CaseSnake, CaseCamel} {
		for arm, ids := range arms {
			t.Run(string(jc)+"/"+arm, func(t *testing.T) {
				ch, _ := upsertCascadeFixture(t, arm, jc)
				body := map[string]any{"id": "parent", "title": "after", ch.convertKey("child_rows"): []any{map[string]any{"id": ids[0], "body_text": "many"}}, ch.convertKey("profile_row"): map[string]any{"id": ids[1], "body_text": "one"}, ch.convertKey("lead_row"): map[string]any{"id": ids[2], "body_text": "lead"}, ch.convertKey("_tags"): []any{"child"}}
				got := checkUpsertMatchesControl(t, arm, jc, nil, body, nil)
				for _, rel := range ch.Entity.Config.Relations {
					if got[ch.convertKey(rel.Name)] == nil {
						t.Errorf("upsert result missing %s: %v", rel.Name, got)
					}
				}
			})
		}
	}
}

func TestUpsertCascadesHookValues(t *testing.T) {
	for _, arm := range []string{"insert", "conflict"} {
		fx, _ := upsertCascadeFixture(t, arm, CaseCamel)
		for _, rel := range fx.Entity.Config.Relations {
			checkUpsertMatchesControl(t, arm, CaseCamel, nil, map[string]any{"id": "parent", "title": "after"}, map[string]any{fx.convertKey(rel.Name): cascadeValues(rel)[1]})
		}
	}
}

func TestUpsertIgnoresNonCascadeKeys(t *testing.T) {
	for arm, want := range map[string]string{"insert": "parent|after|\n--\nchild||before-child\n--\n\n--\n", "conflict": "parent|after|\n--\nchild||before-child\nkid|parent|before-kid\n--\n\n--\n"} {
		ch, conn := upsertCascadeFixture(t, arm, CaseCamel)
		body := map[string]any{"id": "parent", "title": "after"}
		for i := range ch.Entity.Config.Relations {
			ch.Entity.Config.Relations[i].CascadeWrite = false
			body[ch.convertKey(ch.Entity.Config.Relations[i].Name)] = map[string]any{}
		}
		if res := mustUpsertOK(t, ch, context.Background(), body); res["title"] != "after" || upsertCascadeState(t, conn) != want {
			t.Errorf("%s non-cascade mismatch: res=%v state=%q", arm, res, upsertCascadeState(t, conn))
		}
	}
}

func checkUpsertCascadeAlias(t *testing.T, fields []schema.Field, body map[string]any, wantRels []string) {
	t.Helper()
	creator, _ := upsertCascadeFixture(t, "insert", CaseCamel, fields...)
	mustNoErr(t, creator.Entity.Validate())
	created, err := creator.CreateOne(context.Background(), maps.Clone(body))
	mustNoErr(t, err)
	var got []string
	for _, rel := range creator.Entity.Config.Relations {
		switch created[creator.convertKey(rel.Name)].(type) {
		case map[string]any, []map[string]any:
			got = append(got, rel.Name)
		}
	}
	if !slices.Equal(got, wantRels) {
		t.Fatalf("create cascades = %v, want %v", got, wantRels)
	}
	checkUpsertMatchesControl(t, "insert", CaseCamel, fields, body, nil)
	checkUpsertMatchesControl(t, "conflict", CaseCamel, fields, body, nil)
}

func TestUpsertNormalizesCascadeKeys(t *testing.T) {
	checkUpsertCascadeAlias(t, []schema.Field{{Name: casing.ToCamel("child_rows"), WireName: "nestedValue", Type: schema.JSON, Hidden: true}},
		map[string]any{"id": "parent", "title": "after", "nestedValue": []any{map[string]any{"id": "new-child", "body_text": "nested child"}}}, []string{"child_rows"})
	checkUpsertCascadeAlias(t, []schema.Field{{Name: casing.ToCamel("profile_row"), WireName: "nestedValue", Type: schema.JSON, Hidden: true}},
		map[string]any{"id": "parent", "title": "after", "nestedValue": map[string]any{"id": "new-child", "body_text": "nested child"}}, []string{"profile_row"})
	checkUpsertCascadeAlias(t, []schema.Field{{Name: "tag_label", WireName: "_tags", Type: schema.JSON, Hidden: true}},
		map[string]any{"id": "parent", "title": "after", "_tags": []any{"child"}}, []string{"_tags"})
}

func TestUpsertKeepsScalarAliases(t *testing.T) {
	for _, alias := range []string{"tags", "Tags"} {
		for _, key := range []string{alias, "tag_label"} {
			checkUpsertCascadeAlias(t, []schema.Field{{Name: "tag_label", WireName: alias, Type: schema.String}}, map[string]any{"id": "parent", "title": "after", key: "plain scalar"}, nil)
		}
	}
}

func TestUpsertGeneratedCascadeMatchesCreate(t *testing.T) {
	fields := []schema.Field{{Name: "profileRow", Type: schema.UUID, AutoGenerate: schema.AutoUUID, Hidden: true}}
	checkUpsertMatchesControl(t, "insert", CaseCamel, fields, map[string]any{"id": "parent", "title": "after"}, nil)
	ch, conn := upsertCascadeFixture(t, "conflict", CaseCamel, fields...)
	before := upsertCascadeState(t, conn)
	err := mustUpsertFail(t, ch, context.Background(), map[string]any{"id": "parent", "title": "after"})
	if !reflect.DeepEqual(violationKeys(err), map[string][]string{"profile_row": {"validation.not_object"}}) || upsertCascadeState(t, conn) != before {
		t.Errorf("conflict upsert = %v", err)
	}
}

func TestUpsertRefusesCascadeFilledKey(t *testing.T) {
	hs, _, conn := newGraphHandlers(t, []entity.EntityConfig{
		entity.EntityConfig{Name: "users", Table: "users", Fields: []schema.Field{strField("id"), strField("name")}}.WithTimestamps(false),
		entity.EntityConfig{Name: "profiles", Table: "profiles", PrimaryKey: []string{"user_id"}, Fields: []schema.Field{strField("user_id"), strField("bio")},
			Relations: []entity.Relation{entity.BelongsTo("user", "users", "user_id").WithCascadeWrite(true)}}.WithTimestamps(false),
	}, `CREATE TABLE users (id TEXT PRIMARY KEY, name TEXT)`, `CREATE TABLE profiles (user_id TEXT PRIMARY KEY, bio TEXT)`)
	seedRows(t, conn, "users", []map[string]any{{"id": "u1", "name": "Ada"}})
	seedRows(t, conn, "profiles", []map[string]any{{"user_id": "u1", "bio": "stored"}})
	ch := hs["profiles"]
	for _, nested := range []map[string]any{{"id": "u1", "name": "Ada"}, {"id": "u2", "name": "Bo"}} {
		if !hasViolation(mustUpsertFail(t, ch, context.Background(), map[string]any{"bio": "moved", "user": nested}), "user", "validation.cascade_upsert_key") {
			t.Errorf("want cascade_upsert_key on %v", nested["id"])
		}
	}
	if queryVal[string](t, conn, `SELECT GROUP_CONCAT(id) FROM users`) != "u1" || queryVal[string](t, conn, `SELECT bio FROM profiles WHERE user_id = 'u1'`) != "stored" {
		t.Errorf("refused upserts mutated rows")
	}
	mustUpsertOK(t, ch, context.Background(), map[string]any{"user_id": "u1", "bio": "kept"})
}

func TestUpsertValidatesCascadeForeignKey(t *testing.T) {
	for _, arm := range []string{"insert", "conflict create child", "conflict update child"} {
		for _, txMode := range []string{"owned", "context", "bound"} {
			t.Run(arm+"/"+txMode, func(t *testing.T) {
				eachDialect(t, func(t *testing.T, conn *sql.DB) { runUpsertFKValidationCase(t, conn, arm, txMode) })
			})
		}
	}
}

func runUpsertFKValidationCase(t *testing.T, conn *sql.DB, arm, txMode string) {
	t.Helper()
	mustExec(t, conn, `CREATE TABLE notes (id TEXT PRIMARY KEY, body TEXT)`)
	mustExec(t, conn, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT, note_id TEXT)`)
	notes := entity.Define("notes", entity.EntityConfig{Fields: []schema.Field{{Name: "id", Type: schema.String, Default: "bad"}, strField("body")}}.WithTimestamps(false))
	posts := entity.Define("posts", entity.EntityConfig{Fields: []schema.Field{strField("id"), strField("title"), {Name: "note_id", Type: schema.String, Required: true, Pattern: "^ok-"}}, Relations: []entity.Relation{entity.BelongsTo("lead_row", "notes", "note_id").WithCascadeWrite(true)}}.WithTimestamps(false))
	notes.SetDB(conn)
	posts.SetDB(conn)
	ch, ctx := cascadeHandler(conn, CaseSnake, posts, notes), context.Background()
	_, createErr := ch.CreateOne(ctx, map[string]any{"id": "control", "lead_row": map[string]any{"id": "bad", "body": "nested"}})
	want := violationKeys(createErr)
	if createErr == nil || crudRefusal(ctx, createErr).code != http.StatusBadRequest || !reflect.DeepEqual(want, map[string][]string{"note_id": {"validation.pattern"}}) || rowCount(t, conn, "notes") != 0 {
		t.Fatalf("create control = %v (%v)", createErr, want)
	}
	if arm != "insert" {
		mustExec(t, conn, `INSERT INTO posts (id,title,note_id) VALUES ('parent','before','ok-before')`)
	}
	if arm == "conflict update child" {
		mustExec(t, conn, `INSERT INTO notes (id,body) VALUES ('bad','before-child')`)
	}
	execUpsertFKTx(t, conn, ch, arm, txMode, want)
	verifyUpsertFKAfter(t, conn, ch, notes, arm)
}

func execUpsertFKTx(t *testing.T, conn *sql.DB, ch *CrudHandler, arm, txMode string, want map[string][]string) {
	t.Helper()
	ctx, child, tx := context.Background(), map[string]any{"body": "changed"}, (*sql.Tx)(nil)
	if arm != "conflict create child" {
		child["id"] = "bad"
	}
	if txMode != "owned" {
		tx = beginTestTx(t, conn)
		defer tx.Rollback()
		if txMode == "context" {
			ctx = db.WithTx(ctx, tx)
		} else {
			ch.DB = tx
		}
	}
	if err := mustUpsertFail(t, ch, ctx, map[string]any{"id": "parent", "title": "after", "lead_row": child}); crudRefusal(ctx, err).code != http.StatusBadRequest || !reflect.DeepEqual(violationKeys(err), want) {
		t.Errorf("upsert = %v, want 400 %v", err, want)
	}
	if tx != nil {
		_, err := tx.Exec(`INSERT INTO notes (id,body) VALUES ('ok-unrelated','keep')`)
		mustNoErr(t, err)
		mustNoErr(t, tx.Commit())
	}
}

func verifyUpsertFKAfter(t *testing.T, conn *sql.DB, ch *CrudHandler, notes *entity.Entity, arm string) {
	t.Helper()
	wantBad := map[string]int{"conflict update child": 1}[arm]
	if rowCount(t, conn, "notes", "id = 'bad'") != wantBad || (wantBad == 1 && queryVal[string](t, conn, `SELECT body FROM notes WHERE id = 'bad'`) != "before-child") {
		t.Errorf("bad child state mismatch")
	}
	if (arm == "insert" && rowCount(t, conn, "posts") != 0) || (arm != "insert" && (queryVal[string](t, conn, `SELECT title FROM posts WHERE id = 'parent'`) != "before" || queryVal[string](t, conn, `SELECT note_id FROM posts WHERE id = 'parent'`) != "ok-before")) {
		t.Errorf("parent state mismatch")
	}
	ch.DB = conn
	notes.Config.Fields[0].Default = "ok-child"
	if row := mustUpsertOK(t, ch, context.Background(), map[string]any{"id": "parent", "title": "valid", "lead_row": map[string]any{"body": "valid-child"}}); row["note_id"] != "ok-child" {
		t.Fatalf("valid cascade = %v, want ok-child", row)
	}
}

func eachMigratedEntity(t *testing.T, name string, cfg entity.EntityConfig, fn func(*testing.T, *CrudHandler, *sql.DB)) {
	eachDialect(t, func(t *testing.T, conn *sql.DB) {
		ent := entity.Define(name, cfg)
		mustNoErr(t, migrate.MigrateEntity(conn, ent))
		ent.SetDB(conn)
		fn(t, NewCrudHandler(ent, conn).WithJSONCase(CaseSnake), conn)
	})
}

var defaultNotesCfg = entity.EntityConfig{Fields: []schema.Field{strField("title"), {Name: "status", Type: schema.String, Default: "published"}}}.WithTimestamps(false)

func TestUpsertConflictKeepsOmittedColumns(t *testing.T) {
	eachMigratedEntity(t, "dnotes", defaultNotesCfg, func(t *testing.T, ch *CrudHandler, conn *sql.DB) {
		mustExec(t, conn, `INSERT INTO dnotes (id, title, status) VALUES ('n1', 'orig', 'draft')`)
		if got := mustUpsertOK(t, ch, context.Background(), map[string]any{"id": "n1", "title": "edited"}); queryVal[string](t, conn, `SELECT title FROM dnotes WHERE id = 'n1'`) != "edited" || queryVal[string](t, conn, `SELECT status FROM dnotes WHERE id = 'n1'`) != "draft" || got["status"] != "draft" {
			t.Errorf("conflict arm overwrote status: %v", got)
		}
		mustUpsertOK(t, ch, context.Background(), map[string]any{"id": "n2", "title": "new"})
		if queryVal[string](t, conn, `SELECT status FROM dnotes WHERE id = 'n2'`) != "published" {
			t.Errorf("inserted status != published")
		}
	})
}

func wantEventType(t *testing.T, got <-chan event.Event, want string) {
	t.Helper()
	select {
	case ev := <-got:
		if ev.Type != want {
			t.Errorf("announced %s, want %s", ev.Type, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("announced nothing, want %s", want)
	}
}

func TestUpsertRollbackAnnouncesNothing(t *testing.T) {
	eachMigratedEntity(t, "dnotes", defaultNotesCfg, func(t *testing.T, ch *CrudHandler, conn *sql.DB) {
		mustExec(t, conn, `INSERT INTO dnotes (id, title, status) VALUES ('n1', 'before', 'draft')`)
		bus, got := event.NewEventBus(), make(chan event.Event, 8)
		ch.Events = bus
		sub := func(_ context.Context, ev event.Event) error { got <- ev; return nil }
		t.Cleanup(bus.Subscribe(event.EntityCreated, sub))
		t.Cleanup(bus.Subscribe(event.EntityUpdated, sub))
		runTx := func(title string, fin func(*sql.Tx) error) {
			tx := beginTestTx(t, conn)
			mustUpsertOK(t, ch, db.WithTx(context.Background(), tx), map[string]any{"id": "n1", "title": title})
			mustNoErr(t, fin(tx))
		}
		runTx("after", (*sql.Tx).Rollback)
		wantNoCascadeEvent(t, got, time.Second, "rolled-back upsert")
		runTx("kept", (*sql.Tx).Commit)
		wantEventType(t, got, event.EntityUpdated)
		mustUpsertOK(t, ch, context.Background(), map[string]any{"id": "n9", "title": "new"})
		wantEventType(t, got, event.EntityCreated)
	})
}

func TestUpsertEmptyBodyInsertsDefaults(t *testing.T) {
	ch, conn := newTestHandler(t, makeEntityConfig("counter_items", "counter_items", "", []schema.Field{{Name: "id", Type: schema.Int, AutoGenerate: schema.AutoIncrement}, strField("title")}), `CREATE TABLE counter_items (id INTEGER PRIMARY KEY AUTOINCREMENT, title TEXT)`)
	if row := mustUpsertOK(t, ch, context.Background(), map[string]any{}); rowCount(t, conn, "counter_items") != 1 || row["id"] == nil {
		t.Errorf("rows=%d row=%v", rowCount(t, conn, "counter_items"), row)
	}
}

func TestUpsertDoNothingSkipsSoftDeleted(t *testing.T) {
	ch, conn := newTestHandler(t, scopedEntity("tags", "", false, true, strField("id")), `CREATE TABLE tags (id TEXT PRIMARY KEY, deleted_at TEXT)`)
	seedRows(t, conn, "tags", []map[string]any{{"id": "t1", "deleted_at": "2024-01-01T00:00:00Z"}})
	mustUpsertErrIs(t, ch, context.Background(), map[string]any{"id": "t1"}, errSoftDeletedResurrection)
}

func TestUpsertFloatIDNamesTheRow(t *testing.T) {
	cfg := entity.EntityConfig{Fields: []schema.Field{{Name: "id", Type: schema.Int, AutoGenerate: schema.AutoIncrement, ReadOnly: true}, strField("label"), {Name: "photo", Type: schema.Image}, {Name: "pan", Type: schema.String, Mask: func(context.Context, any) any { return "****" }}}}.WithTimestamps(false)
	eachMigratedEntity(t, "cards", cfg, func(t *testing.T, ch *CrudHandler, conn *sql.DB) {
		mustExec(t, conn, `INSERT INTO cards (id, label, photo, pan) VALUES (3000000, 'old', 'up/a.png', '4111')`)
		ch.Hooks = hook.NewHookRegistry()
		ch.Hooks.RegisterHook(hook.BeforeGet, func(_ context.Context, p any) error {
			if id := p.(*hook.GetPayload).ID; id != "3000000" {
				return fmt.Errorf("BeforeGet was asked for %q", id)
			}
			return nil
		})
		for i, id := range []any{float64(3000000), float32(3000000), json.Number("3e6"), json.Number("3000000.0")} {
			for field, val := range map[string]string{"pan": "****", "photo": "up/a.png"} {
				label := fmt.Sprint(field, i)
				mustUpsertOK(t, ch, WithReadHooks(context.Background()), map[string]any{"id": id, "label": label, field: val})
				if rowCount(t, conn, "cards") != 1 || queryVal[string](t, conn, `SELECT max(label) FROM cards`) != label || queryVal[string](t, conn, `SELECT max(pan) FROM cards`) != "4111" {
					t.Errorf("upsert id %T(%v) %s stored wrong state", id, id, field)
				}
			}
		}
	})
}

func TestCallerSuppliedIncrementShapes(t *testing.T) {
	for want, vals := range map[bool][]any{false: {nil, 0, int32(0), int64(0), float64(0), json.Number("0"), "", "0"}, true: {7, int32(7), int64(7), float64(7), json.Number("7"), "7", true}} {
		for _, v := range vals {
			if callerSuppliedIncrement(v) != want {
				t.Errorf("callerSuppliedIncrement(%#v) = %v, want %v", v, !want, want)
			}
		}
	}
}

func TestIncrementBindValueCoercion(t *testing.T) {
	for _, c := range []struct{ in, want any }{{7, int64(7)}, {int32(7), int64(7)}, {float64(7), int64(7)}, {json.Number("7"), int64(7)}, {json.Number("x"), json.Number("x")}, {"7", "7"}} {
		if got, err := incrementBindValue(c.in); err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("incrementBindValue(%#v) = %#v, %v", c.in, got, err)
		}
	}
	for _, in := range []any{float64(9007199254740993), json.Number("9007199254740993.0")} {
		if _, err := incrementBindValue(in); err == nil {
			t.Errorf("incrementBindValue(%#v) accepted precision loss", in)
		}
	}
}

func TestToolParamValuesShapes(t *testing.T) {
	for _, c := range []struct {
		in   any
		want []string
	}{{[]any{"draft", 2, true}, []string{"draft", "2", "true"}}, {"draft", []string{"draft"}}, {3.5, []string{"3.5"}}, {1000000.0, []string{"1000000"}}, {json.Number("9007199254740993"), []string{"9007199254740993"}}} {
		if got := toolParamValues(c.in); !reflect.DeepEqual(got, c.want) {
			t.Errorf("toolParamValues(%#v) = %v, want %v", c.in, got, c.want)
		}
	}
}

func pgPagesUpsert(t *testing.T, table string) (*CrudHandler, *sql.DB) {
	t.Helper()
	return pgCrudSetup(t, makeEntityConfig(table, table, "owner_id", []schema.Field{strField("id"), strField("owner_id"), strField("title"), strField("body")}), `CREATE TABLE `+table+` (id TEXT PRIMARY KEY, owner_id TEXT, title TEXT, body TEXT)`)
}

func wantPageRow(t *testing.T, conn *sql.DB, table, id, wantOwner, wantBody string) {
	t.Helper()
	var o, b string
	mustNoErr(t, conn.QueryRow("SELECT owner_id, body FROM "+table+" WHERE id = $1", id).Scan(&o, &b))
	if o != wantOwner || b != wantBody {
		t.Fatalf("row %s/%s = %q %q, want %q %q", table, id, o, b, wantOwner, wantBody)
	}
}

func TestPGUpsertNormalizedPKCannotHijack(t *testing.T) {
	ch, conn := pgPagesUpsert(t, "upsert_hook_pages")
	pgSeed(t, conn, "upsert_hook_pages", []map[string]any{{"id": "pricing", "owner_id": "alice", "title": "Pricing", "body": "alice original"}})
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.BeforeCreate, lowerPKHook)
	mustUpsertErrIs(t, ch, upsertSecurityContext("bob", ""), map[string]any{"id": "PRICING", "title": "Pricing", "body": "bob overwrote"}, errUpsertForeignRow)
	wantPageRow(t, conn, "upsert_hook_pages", "pricing", "alice", "alice original")
}

func waitForPGInsertLock(t *testing.T, conn *sql.DB, done <-chan error) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if queryVal[int](t, conn, `SELECT COUNT(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND query LIKE 'INSERT INTO upsert_race_pages%' AND datname = current_database()`) > 0 {
			return
		}
		select {
		case err := <-done:
			t.Fatalf("upsert finished before commit: %v", err)
		default:
		}
	}
	t.Fatal("bob's upsert never blocked")
}

func TestPGUpsertRaceCannotHijack(t *testing.T) {
	ch, conn := pgPagesUpsert(t, "upsert_race_pages")
	conn.SetMaxOpenConns(4)
	other := beginTestTx(t, conn)
	defer other.Rollback()
	_, err := other.Exec("INSERT INTO upsert_race_pages (id, owner_id, title, body) VALUES ('race-1','alice','A','alice concurrent')")
	mustNoErr(t, err)
	done := make(chan error, 1)
	go func() {
		_, e := ch.UpsertOne(upsertSecurityContext("bob", ""), map[string]any{"id": "race-1", "title": "B", "body": "bob overwrote"})
		done <- e
	}()
	waitForPGInsertLock(t, conn, done)
	mustNoErr(t, other.Commit())
	select {
	case err := <-done:
		if !errors.Is(err, errUpsertForeignRow) {
			t.Fatalf("err = %v, want errUpsertForeignRow", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("upsert timed out")
	}
	wantPageRow(t, conn, "upsert_race_pages", "race-1", "alice", "alice concurrent")
}

func stampedItems(t *testing.T, hooks *hook.HookRegistry) (*CrudHandler, *sql.DB) {
	t.Helper()
	ch, conn := newTestHandler(t, entity.EntityConfig{Table: "items", Fields: []schema.Field{strField("id"), strField("title")}, Exposure: &entity.ExposureConfig{Public: true}}, `CREATE TABLE items (id TEXT PRIMARY KEY, title TEXT, created_at TEXT, updated_at TEXT)`)
	ch.Hooks = hooks
	return ch, conn
}

func TestUpsertBindsStoredTimestamp(t *testing.T) {
	ch, conn := stampedItems(t, nil)
	mustUpsertOK(t, ch, context.Background(), map[string]any{"id": "a", "title": "x", "created_at": "2026-01-01T00:00:00Z"})
	if queryVal[string](t, conn, `SELECT created_at FROM items WHERE id = 'a'`) != "2026-01-01T00:00:00.000000Z" || len(decodeListResponse(t, doHTTP(t, ch.List(), http.MethodGet, "/items?created_at=2026-01-01T00:00:00Z", nil).Body.String()).Data) != 1 {
		t.Fatalf("stored timestamp or filter mismatch")
	}
}

func TestCreateHookTimeBindsStoredLayout(t *testing.T) {
	reg := hook.NewHookRegistry()
	reg.RegisterHook(hook.BeforeCreate, func(_ context.Context, d any) error {
		d.(map[string]any)["created_at"] = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		return nil
	})
	ch, conn := stampedItems(t, reg)
	_, err := ch.CreateOne(context.Background(), map[string]any{"id": "b", "title": "y"})
	mustNoErr(t, err)
	if got := queryVal[string](t, conn, `SELECT created_at FROM items WHERE id = 'b'`); got != "2026-01-01T00:00:00.000000Z" {
		t.Fatalf("stored created_at = %q", got)
	}
}

func TestUpsertNothingHiddenReturnsID(t *testing.T) {
	ch := readBackNotes(t, nil)
	assertIDOnly(t, "DO NOTHING on a draft", mustUpsertOK(t, ch, context.Background(), map[string]any{"id": "n2"}), "n2")
	if got := mustUpsertOK(t, ch, context.Background(), map[string]any{"id": "n1"}); got["body"] != "pub" {
		t.Fatalf("DO NOTHING on published row = %v", got)
	}
}

func pagesUpsertWorld(t *testing.T, hk hook.HookFunc, mutate ...func(*entity.EntityConfig)) (*CrudHandler, *sql.DB) {
	t.Helper()
	ch, conn := newTestHandler(t, makeEntityConfig("pages", "pages", "owner_id", []schema.Field{strField("id"), strField("owner_id"), strField("title"), strField("body")}, mutate...), `CREATE TABLE pages (id TEXT PRIMARY KEY, owner_id TEXT, title TEXT, body TEXT, deleted_at TEXT)`)
	seedRows(t, conn, "pages", []map[string]any{{"id": "pricing", "owner_id": "alice", "title": "Pricing", "body": "alice original"}})
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.BeforeCreate, hk)
	return ch, conn
}

func lowerPKHook(_ context.Context, data any) error {
	if s, ok := data.(map[string]any)["id"].(string); ok {
		data.(map[string]any)["id"] = strings.ToLower(s)
	}
	return nil
}

func slugPKHook(_ context.Context, data any) error {
	m := data.(map[string]any)
	if s, ok := m["title"].(string); m["id"] == nil && ok {
		m["id"] = strings.ToLower(s)
	}
	return nil
}

func TestUpsertNormalizedPKCannotHijack(t *testing.T) {
	ch, conn := pagesUpsertWorld(t, lowerPKHook)
	mustUpsertErrIs(t, ch, upsertSecurityContext("bob", ""), map[string]any{"id": "PRICING", "title": "Pricing", "body": "bob overwrote"}, errUpsertForeignRow)
	wantPageRow(t, conn, "pages", "pricing", "alice", "alice original")
}

func TestUpsertDerivedPKCannotHijack(t *testing.T) {
	ch, conn := pagesUpsertWorld(t, slugPKHook)
	mustUpsertErrIs(t, ch, upsertSecurityContext("bob", ""), map[string]any{"title": "Pricing", "body": "bob overwrote"}, errUpsertForeignRow)
	wantPageRow(t, conn, "pages", "pricing", "alice", "alice original")
	if row := mustUpsertOK(t, ch, upsertSecurityContext("alice", ""), map[string]any{"title": "Pricing", "body": "alice edited"}); row["body"] != "alice edited" {
		t.Fatalf("owner upsert = %v", row)
	}
}

func TestUpsertNormalizedPKKeepsSoftDelete(t *testing.T) {
	ch, conn := pagesUpsertWorld(t, lowerPKHook, func(c *entity.EntityConfig) { c.Scope.SoftDelete = true })
	mustExec(t, conn, `INSERT INTO pages (id, owner_id, title, body, deleted_at) VALUES ('gone','bob','Gone','bob old','2024-01-01T00:00:00Z')`)
	mustUpsertErrIs(t, ch, upsertSecurityContext("bob", ""), map[string]any{"id": "GONE", "title": "Gone", "body": "revived"}, errSoftDeletedResurrection)
	wantPageRow(t, conn, "pages", "gone", "bob", "bob old")
}

func TestUpsertChecksBelongsToScope(t *testing.T) {
	ch := relwriteWorld(t)
	conn, alice := ch.DB.(*sql.DB), upsertSecurityContext("alice", "")
	if !errors.Is(mustUpsertFail(t, ch, alice, map[string]any{"id": "i2", "label": "x", "order_id": "o-bob"}), errNotFound) || rowCount(t, conn, "items", "id = 'i2'") != 0 {
		t.Fatalf("insert arm onto bob's order failed guard")
	}
	mustUpsertOK(t, ch, alice, map[string]any{"id": "i3", "label": "x", "order_id": "o-alice"})
	if !errors.Is(mustUpsertFail(t, ch, alice, map[string]any{"id": "i3", "label": "y", "order_id": "o-bob"}), errNotFound) || queryVal[string](t, conn, `SELECT order_id FROM items WHERE id = 'i3'`) != "o-alice" {
		t.Fatalf("update arm onto bob's order failed guard")
	}
}

func ownerPostsUpsert(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	return newTestHandler(t, scopedEntity("posts", "owner_id", false, false, strField("id"), strField("title")), `CREATE TABLE posts (id TEXT PRIMARY KEY, owner_id TEXT, title TEXT)`)
}

func tenantPostsUpsert(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	return newTestHandler(t, scopedEntity("posts", "", true, false, strField("id"), strField("tenant_id"), strField("title")), `CREATE TABLE posts (id TEXT PRIMARY KEY, tenant_id TEXT, title TEXT)`)
}

func assertUpsertScopeHijackRefused(t *testing.T, ch *CrudHandler, conn *sql.DB, col, victim, title string, attackerCtx context.Context) {
	t.Helper()
	seedRows(t, conn, "posts", []map[string]any{{"id": "post-1", col: victim, "title": title}})
	mustUpsertFail(t, ch, attackerCtx, map[string]any{"id": "post-1", "title": "pwned"})
	if queryVal[string](t, conn, `SELECT `+col+` FROM posts WHERE id = 'post-1'`) != victim || queryVal[string](t, conn, `SELECT title FROM posts WHERE id = 'post-1'`) != title {
		t.Fatalf("SECURITY: %s=%s row hijacked", col, victim)
	}
}

func TestUpsert_RefusesSoftDeletedResurrection(t *testing.T) {
	ch, conn := newTestHandler(t, scopedEntity("posts", "", false, true, strField("id"), strField("title", true), schema.Field{Name: "body", Type: schema.Text}), `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT, body TEXT, deleted_at TEXT)`)
	seedRows(t, conn, "posts", []map[string]any{{"id": "post-1", "title": "deleted", "body": "legacy", "deleted_at": "2024-01-01T00:00:00Z"}})
	mustUpsertFail(t, ch, context.Background(), map[string]any{"id": "post-1", "title": "mutated", "body": "tampered"})
	if queryVal[string](t, conn, `SELECT body FROM posts WHERE id = 'post-1'`) != "legacy" {
		t.Fatalf("rejected upsert mutated body")
	}
}

func TestUpsert_OwnerFieldStampedFromContext(t *testing.T) {
	ch, _ := ownerPostsUpsert(t)
	if row := mustUpsertOK(t, ch, upsertSecurityContext("alice", ""), map[string]any{"id": "post-1", "title": "hello"}); row["owner_id"] != "alice" {
		t.Fatalf("owner_id = %v, want alice", row["owner_id"])
	}
}

func TestUpsert_BodyOwnerFieldCannotOverrideContext(t *testing.T) {
	ch, _ := ownerPostsUpsert(t)
	if row := mustUpsertOK(t, ch, upsertSecurityContext("bob", ""), map[string]any{"id": "post-1", "owner_id": "alice", "title": "tampered"}); row["owner_id"] != "bob" {
		t.Fatalf("owner_id = %v, want bob", row["owner_id"])
	}
}

func TestUpsert_AnonymousCallerRejectedOnOwnerScopedEntity(t *testing.T) {
	ch, _ := ownerPostsUpsert(t)
	mustUpsertFail(t, ch, context.Background(), map[string]any{"id": "post-1", "title": "anonymous"})
}

func TestUpsert_AnonymousBodyOwnerFieldRejected(t *testing.T) {
	ch, _ := ownerPostsUpsert(t)
	mustUpsertFail(t, ch, context.Background(), map[string]any{"id": "post-1", "owner_id": "alice", "title": "forged"})
}

func TestUpsert_CannotHijackOtherOwnersRow(t *testing.T) {
	ch, conn := ownerPostsUpsert(t)
	assertUpsertScopeHijackRefused(t, ch, conn, "owner_id", "alice", "alice secret", upsertSecurityContext("bob", ""))
}

func TestUpsert_CannotHijackOtherTenantsRow(t *testing.T) {
	ch, conn := tenantPostsUpsert(t)
	assertUpsertScopeHijackRefused(t, ch, conn, "tenant_id", "tenant-a", "a secret", upsertSecurityContext("", "tenant-b"))
}

func TestUpsert_RejectsDangerousMediaURL(t *testing.T) {
	ch, conn := newTestHandler(t, makeEntityConfig("profiles", "profiles", "", []schema.Field{strField("id"), {Name: "avatar", Type: schema.Image}}), `CREATE TABLE profiles (id TEXT PRIMARY KEY, avatar TEXT)`)
	for _, bad := range []string{"javascript:alert(document.cookie)", "data:text/html,<script>alert(1)</script>", "../../../etc/passwd"} {
		mustUpsertFail(t, ch, context.Background(), map[string]any{"id": "p1", "avatar": bad})
	}
	mustUpsertOK(t, ch, context.Background(), map[string]any{"id": "p2", "avatar": "https://cdn.example.com/a.png"})
	if rowCount(t, conn, "profiles", "id = 'p1'") != 0 {
		t.Errorf("dangerous avatar URL persisted")
	}
}

func TestUpsert_MissingTenantContextRejected(t *testing.T) {
	ch, _ := tenantPostsUpsert(t)
	mustUpsertFail(t, ch, context.Background(), map[string]any{"id": "post-1", "title": "orphan"})
}

func TestUpsert_BodyTenantFieldWithoutContextRejected(t *testing.T) {
	ch, _ := tenantPostsUpsert(t)
	mustUpsertFail(t, ch, context.Background(), map[string]any{"id": "post-1", "tenant_id": "victim-tenant", "title": "forged"})
}

func TestUpsertAutoIncrementPKHonored(t *testing.T) {
	ch, conn := newTestHandler(t, makeEntityConfig("counter_items", "counter_items", "", []schema.Field{{Name: "id", Type: schema.Int, AutoGenerate: schema.AutoIncrement}, strField("title")}), `CREATE TABLE counter_items (id INTEGER PRIMARY KEY AUTOINCREMENT, title TEXT)`)
	seedRows(t, conn, "counter_items", []map[string]any{{"id": 1, "title": "original"}})
	mustUpsertOK(t, ch, context.Background(), map[string]any{"id": 1, "title": "updated"})
	if rowCount(t, conn, "counter_items") != 1 || queryVal[string](t, conn, `SELECT title FROM counter_items WHERE id = 1`) != "updated" {
		t.Fatalf("autoinc upsert did not overwrite row 1")
	}
}

const staleStamp = "2000-01-01T00:00:00.000000Z"

func forStampedNotes(t *testing.T, fn func(t *testing.T, ch *CrudHandler, rec *insertRecorder, conn *sql.DB)) {
	eachMigratedEntity(t, "tsnotes", entity.EntityConfig{Fields: []schema.Field{strField("title")}}.WithTimestamps(true), func(t *testing.T, ch *CrudHandler, conn *sql.DB) {
		mustExec(t, conn, `INSERT INTO tsnotes (id, title, created_at, updated_at) VALUES ('n1', 'orig', $1, $1)`, staleStamp)
		rec := &insertRecorder{db: conn}
		ch.DB = rec
		fn(t, ch, rec, conn)
	})
}

func stampMoved(t *testing.T, conn *sql.DB, col string) bool {
	t.Helper()
	return queryVal[int](t, conn, `SELECT COUNT(*) FROM tsnotes WHERE id = 'n1' AND `+col+` > $1`, staleStamp) == 1
}

func TestUpsertConflictRestampsUpdatedAt(t *testing.T) {
	forStampedNotes(t, func(t *testing.T, ch *CrudHandler, rec *insertRecorder, conn *sql.DB) {
		mustUpsertOK(t, ch, context.Background(), map[string]any{"id": "n1", "title": "edited", "updated_at": "1999-01-01T00:00:00.000000Z"})
		_, set, ok := strings.Cut(rec.inserts[0], "DO UPDATE SET ")
		set, _, _ = strings.Cut(set, " RETURNING ")
		if len(rec.inserts) != 1 || !ok || !strings.Contains(set, "updated_at = $") || strings.Contains(set, "created_at") || !stampMoved(t, conn, "updated_at") || stampMoved(t, conn, "created_at") {
			t.Errorf("bad conflict timestamp behavior: inserts=%q", rec.inserts)
		}
	})
}

func TestUpsertNoopKeepsUpdatedAt(t *testing.T) {
	forStampedNotes(t, func(t *testing.T, ch *CrudHandler, rec *insertRecorder, conn *sql.DB) {
		mustUpsertOK(t, ch, context.Background(), map[string]any{"id": "n1"})
		if len(rec.inserts) != 1 || !strings.Contains(rec.inserts[0], "DO NOTHING") || stampMoved(t, conn, "updated_at") {
			t.Errorf("noop upsert mutated updated_at or SQL: %q", rec.inserts)
		}
	})
}

func TestUpsertScopedNoopKeepsUpdatedAt(t *testing.T) {
	run := func(t *testing.T, cfg entity.EntityConfig, ctx context.Context) {
		ch, conn := newTestHandler(t, cfg, `CREATE TABLE posts (id TEXT PRIMARY KEY, owner_id TEXT, tenant_id TEXT, title TEXT, created_at TEXT, updated_at TEXT)`)
		mustExec(t, conn, `INSERT INTO posts (id, owner_id, tenant_id, title, created_at, updated_at) VALUES ('p1', 'alice', 'tenant-a', 'orig', $1, $1)`, staleStamp)
		mustUpsertOK(t, ch, ctx, map[string]any{"id": "p1"})
		noop := queryVal[string](t, conn, `SELECT updated_at FROM posts WHERE id = 'p1'`)
		mustUpsertOK(t, ch, ctx, map[string]any{"id": "p1", "title": "new"})
		if noop != staleStamp || queryVal[string](t, conn, `SELECT updated_at FROM posts WHERE id = 'p1'`) == staleStamp {
			t.Errorf("updated_at noop=%q after=%q", noop, queryVal[string](t, conn, `SELECT updated_at FROM posts WHERE id = 'p1'`))
		}
	}
	t.Run("owner", func(t *testing.T) {
		run(t, scopedEntity("posts", "owner_id", false, false, strField("id"), strField("title")).WithTimestamps(true), upsertSecurityContext("alice", ""))
	})
	t.Run("tenant", func(t *testing.T) {
		run(t, scopedEntity("posts", "", true, false, strField("id"), strField("tenant_id"), strField("owner_id"), strField("title")).WithTimestamps(true), upsertSecurityContext("", "tenant-a"))
	})
}
