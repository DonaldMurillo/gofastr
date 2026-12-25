//gofastr:test-reads /framework/docs/content/hooks-and-transactions.md
package framework

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func execTypedBeforeCreate[T any](t *testing.T, body map[string]any, fn func(context.Context, *T) error) {
	t.Helper()
	app := NewApp(WithoutDefaultMiddleware())
	OnBeforeCreate[T](app, "rows", fn)
	must(t, app.HookRegistry("rows").ExecuteHooks(context.Background(), hook.BeforeCreate, body))
}

func runMergeWithMutation[T any](t *testing.T, body map[string]any, mutate func(*T)) {
	t.Helper()
	var v T
	mustf(t, unmarshalHookPayload(body, &v), "unmarshal")
	before := v
	if mutate != nil {
		mutate(&v)
	}
	mustf(t, mergeStructIntoMap(&before, &v, body), "merge")
}

func TestTypedAfterHookCommitDocs(t *testing.T) {
	source, err := os.ReadFile("typed_hooks.go")
	must(t, err)
	_, comment, _ := strings.Cut(string(source), "// OnAfterCreate ")
	comment, _, _ = strings.Cut(comment, "func OnAfterCreate")
	checkNotContains(t, comment, "already committed")
	checkContains(t, comment, "before commit")
	checkContains(t, comment, "rolls back")
	document, err := os.ReadFile("docs/content/hooks-and-transactions.md")
	must(t, err)
	for _, stale := range []string{"Create/Update has already committed it", "Create/Update have already committed the row"} {
		checkNotContains(t, string(document), stale)
	}
}

// TestTypedHook_AfterCreateErrorPropagates verifies typed AfterCreate errors surface to CreateOne.
func TestTypedHook_AfterCreateErrorPropagates(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app, ch := hookApp(t, db)
		ran := false
		OnAfterCreate(app, "posts", func(context.Context, *hookTestPost) error { ran = true; return errors.New("typed after-create reject") })
		_, err := ch.CreateOne(context.Background(), map[string]any{"title": "x"})
		wantTrue(t, ran, "AfterCreate hook did not run")
		wantErrContains(t, err, "typed after-create reject")
	})
}

// TestTypedHook_AfterUpdateErrorPropagates verifies typed AfterUpdate errors surface to UpdateOne.
func TestTypedHook_AfterUpdateErrorPropagates(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app, ch := hookApp(t, db)
		created, err := ch.CreateOne(context.Background(), map[string]any{"title": "orig"})
		mustf(t, err, "seed")
		ran := false
		OnAfterUpdate(app, "posts", func(context.Context, *hookTestPost) error { ran = true; return errors.New("typed after-update reject") })
		_, err = ch.UpdateOne(context.Background(), created["id"].(string), map[string]any{"title": "new"})
		wantTrue(t, ran, "AfterUpdate hook did not run")
		wantErrContains(t, err, "typed after-update reject")
	})
}

// TestTypedHookDeleteTypeDriftFailsClosed: non-string delete payloads fail closed without invoking callbacks.
func TestTypedHookDeleteTypeDriftFailsClosed(t *testing.T) {
	for _, s := range []struct {
		name  string
		phase hook.HookType
		reg   func(*App, string, func(context.Context, string) error)
	}{
		{"OnBeforeDelete", hook.BeforeDelete, OnBeforeDelete},
		{"OnAfterDelete", hook.AfterDelete, OnAfterDelete},
	} {
		t.Run(s.name, func(t *testing.T) {
			app := NewApp(WithoutDefaultMiddleware())
			var calls []string
			s.reg(app, "edges", func(_ context.Context, id string) error { calls = append(calls, id); return nil })
			checkErrf(t, app.HookRegistry("edges").ExecuteHooks(context.Background(), s.phase, 42), "SECURITY: %s accepted drifted payload", s.name)
			checkEq(t, len(calls), 0)
		})
	}
}

type embedSecretFields struct {
	Secret string `json:"secret"`
}
type embedRow struct {
	embedSecretFields
	Title string `json:"title"`
}
type EmbedSecrets struct {
	Secret string `json:"secret"`
}
type embedOptRow struct {
	EmbedSecrets `json:",omitempty"`
	Title        string `json:"title"`
}
type embedPtrRow struct {
	*EmbedSecrets
	Title string `json:"title"`
}
type shadowRow struct {
	EmbedSecrets
	Secret string `json:"secret"`
}
type tieA struct{ Note string }
type tieB struct{ Note string }
type tieRow struct {
	tieA
	tieB
	Title string `json:"title"`
}
type taggedNote struct {
	Note string `json:"Note"`
}
type untaggedNote struct{ Note string }
type tagWinsRow struct {
	untaggedNote
	taggedNote
}
type profileFields struct {
	Secret string `json:"secret"`
}
type profileRow struct {
	profileFields `json:"profile"`
}
type HookCount int
type badTagRow struct {
	HookCount `json:"bad\\name"`
}
type ProfileHolder struct {
	profileFields `json:"profile"`
}
type heldProfileRow struct{ *ProfileHolder }

// A tag with options and no name still promotes, as encoding/json does.
func TestTypedHookTagOptionsPromote(t *testing.T) {
	body := map[string]any{"title": "t", "secret": "s3cr3t"}
	execTypedBeforeCreate(t, body, func(_ context.Context, v *embedOptRow) error { v.Secret = ""; return nil })
	checkAnyEq(t, body["secret"], "")
	checkNoMapKey(t, body, "EmbedSecrets")
}

// Dropping the pointer that holds a tagged unexported embed clears it.
func TestTypedHookNilHolderClears(t *testing.T) {
	p := map[string]any{"profile": map[string]any{"secret": "leak"}}
	execTypedBeforeCreate(t, p, func(_ context.Context, v *heldProfileRow) error { v.ProfileHolder = nil; return nil })
	checkAnyEq(t, p["profile"], nil)
}

// A tagged unexported embed and an invalid tag name map to the key JSON uses.
func TestTypedHookJSONNamesMatch(t *testing.T) {
	p := map[string]any{"profile": map[string]any{"secret": "leak"}}
	execTypedBeforeCreate(t, p, func(_ context.Context, v *profileRow) error { v.profileFields.Secret = ""; return nil })
	prof, _ := p["profile"].(map[string]any)
	checkFalsef(t, prof == nil || prof["secret"] != "", "profile = %v", p["profile"])
	c := map[string]any{}
	execTypedBeforeCreate(t, c, func(_ context.Context, v *badTagRow) error { v.HookCount = 3; return nil })
	checkEq(t, len(c), 1)
	checkAnyEq(t, c["hook_count"], int64(3))
}

// The merge writes only the fields JSON encodes (shadowing, ties, and tagged precedence).
func TestTypedHookShadowedFieldIgnored(t *testing.T) {
	outer := map[string]any{"secret": "user"}
	execTypedBeforeCreate(t, outer, func(_ context.Context, v *shadowRow) error { v.Secret = "set"; return nil })
	checkAnyEq(t, outer["secret"], "set")
	body := map[string]any{"secret": "user"}
	execTypedBeforeCreate(t, body, func(_ context.Context, v *shadowRow) error { v.EmbedSecrets.Secret = "admin"; return nil })
	checkAnyEq(t, body["secret"], "user")
	ties := map[string]any{"title": "t"}
	execTypedBeforeCreate(t, ties, func(_ context.Context, v *tieRow) error { v.tieA.Note = "hidden"; return nil })
	checkNoMapKey(t, ties, "note")
	tw := map[string]any{"Note": "n"}
	execTypedBeforeCreate(t, tw, func(_ context.Context, v *tagWinsRow) error { v.taggedNote.Note = "tagged"; return nil })
	checkAnyEq(t, tw["Note"], "tagged")
}

// Two fields tagged with one name at one depth cancel out, as in JSON.
func TestJSONFieldsTaggedTieDropped(t *testing.T) {
	str := reflect.TypeOf("")
	typ := reflect.StructOf([]reflect.StructField{{Name: "A", Type: str, Tag: `json:"note"`}, {Name: "B", Type: str, Tag: `json:"note"`}, {Name: "Title", Type: str, Tag: `json:"title"`}})
	for _, f := range jsonFields(typ) {
		checkFalsef(t, f.name == "note", "jsonFields kept tied field %v", f.index)
	}
}

// A hook that drops an embedded pointer clears the fields it promoted.
func TestTypedHookNilEmbedClears(t *testing.T) {
	body := map[string]any{"title": "t", "secret": "s3cr3t"}
	execTypedBeforeCreate(t, body, func(_ context.Context, v *embedPtrRow) error { v.EmbedSecrets = nil; return nil })
	checkAnyEq(t, body["secret"], "")
}

// A hook's write to a promoted field lands on that field's own key.
func TestTypedHookEmbeddedFieldMerges(t *testing.T) {
	body := map[string]any{"title": "t", "secret": "s3cr3t"}
	execTypedBeforeCreate(t, body, func(_ context.Context, v *embedRow) error { v.Secret = ""; return nil })
	checkAnyEq(t, body["secret"], "")
	checkEq(t, len(body), 2)
}

type formHookRow struct {
	Title string   `json:"title"`
	Count *int64   `json:"count"`
	Done  bool     `json:"done"`
	Ratio *float64 `json:"ratio"`
}

// A typed Before hook accepts form-shaped JSON strings for optional ints, bools, and floats.
func TestTypedHookTakesFormShapedBody(t *testing.T) {
	db := sqltest.OpenMemory(t)
	execSQL(t, db, `CREATE TABLE forms (id TEXT PRIMARY KEY, title TEXT, count INTEGER, done INTEGER, ratio REAL, created_at TEXT, updated_at TEXT)`)
	app := NewApp(WithDB(db))
	app.Entity("forms", entity.EntityConfig{Fields: []schema.Field{{Name: "title", Type: schema.String, Required: true}, {Name: "count", Type: schema.Int}, {Name: "done", Type: schema.Bool}, {Name: "ratio", Type: schema.Float}}})
	var seen []formHookRow
	record := func(_ context.Context, v *formHookRow) error { seen = append(seen, *v); return nil }
	OnBeforeCreate[formHookRow](app, "forms", record)
	OnBeforeUpdate[formHookRow](app, "forms", record)
	row := formJSONData(t, app, http.MethodPost, "/forms", `{"title":"a","count":"","done":"true","ratio":""}`, http.StatusCreated)
	checkFalsef(t, row["count"] != nil || row["done"] != true, "blanks: %v", row)
	row = formJSONData(t, app, http.MethodPost, "/forms", `{"title":"b","count":"2","done":"false","ratio":"1.5"}`, http.StatusCreated)
	checkFalsef(t, row["count"] != float64(2) || row["done"] != false || row["ratio"] != 1.5, "values: %v", row)
	checkFalsef(t, len(seen) != 2 || seen[1].Count == nil || *seen[1].Count != 2 || seen[1].Done || seen[1].Ratio == nil || *seen[1].Ratio != 1.5, "hook saw %+v", seen)
	id, _ := row["id"].(string)
	row = formJSONData(t, app, http.MethodPatch, "/forms/"+id, `{"count":"","done":"true","ratio":""}`, http.StatusOK)
	checkFalsef(t, row["count"] != nil || row["done"] != true || row["ratio"] != nil, "blank update: %v", row)
	checkAnyEq(t, formJSONData(t, app, http.MethodPatch, "/forms/"+id, `{"count":"7"}`, http.StatusOK)["count"], float64(7))
	for _, c := range []struct{ method, path string }{{http.MethodPost, "/forms"}, {http.MethodPatch, "/forms/" + id}} {
		refusesUnreadableCount(t, app, c.method, c.path)
	}
}

func refusesUnreadableCount(t *testing.T, app *App, method, path string) {
	t.Helper()
	rec := serveFormJSON(t, app, method, path, `{"title":"c","count":"abc"}`)
	wantStatus(t, rec, http.StatusBadRequest)
	for _, leak := range []string{"formHookRow", "int64", "Go struct"} {
		checkNotContains(t, rec.Body.String(), leak, method)
	}
}

func serveFormJSON(t *testing.T, app *App, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	return serveReq(t, app.Router(), method, path, body, withJSON(), withCtx(setWidgetUser))
}

func formJSONData(t *testing.T, app *App, method, path, body string, want int) map[string]any {
	t.Helper()
	rec := serveFormJSON(t, app, method, path, body)
	wantStatus(t, rec, want)
	return decodeJSON[struct {
		Data map[string]any `json:"data"`
	}](t, rec).Data
}

// UpsertOne runs BeforeCreate hooks with form-body cleanup and honors hook writes.
func TestTypedHookUpsertTakesFormShapedBody(t *testing.T) {
	db := sqltest.OpenMemory(t)
	execSQL(t, db,
		`CREATE TABLE forms (id TEXT PRIMARY KEY, title TEXT, count INTEGER, done INTEGER, ratio REAL, created_at TEXT, updated_at TEXT)`,
		`INSERT INTO forms (id, title, count, done, ratio) VALUES ('f1', 'a', 5, 0, 2.5)`,
	)
	app := NewApp(WithDB(db))
	app.Entity("forms", entity.EntityConfig{Fields: []schema.Field{{Name: "id", Type: schema.String}, {Name: "title", Type: schema.String, Required: true}, {Name: "count", Type: schema.Int}, {Name: "done", Type: schema.Bool}, {Name: "ratio", Type: schema.Float}}}.WithTimestamps(false))
	OnBeforeCreate[formHookRow](app, "forms", func(_ context.Context, v *formHookRow) error {
		if v.Ratio == nil {
			v.Ratio = new(9.0)
		}
		return nil
	})
	ch, err := app.CrudHandler("forms")
	must(t, err)
	mustf(t, err2(ch.UpsertOne(WithServerWrites(context.Background()), map[string]any{"id": "f1", "title": "b", "count": "", "done": "true", "ratio": ""})), "upsert")
	var count sql.NullInt64
	var done bool
	var ratio sql.NullFloat64
	must(t, db.QueryRow(`SELECT count, done, ratio FROM forms WHERE id = 'f1'`).Scan(&count, &done, &ratio))
	checkFalsef(t, count.Valid || !done || ratio.Float64 != 9, "row = count %v, done %v, ratio %v", count, done, ratio)
}

type redHookProfile struct {
	Secret string `json:"secret,omitempty"`
}
type redHookPost struct {
	Title   string          `json:"title,omitempty"`
	Meta    map[string]any  `json:"meta,omitempty"`
	Tags    []string        `json:"tags,omitempty"`
	Profile *redHookProfile `json:"profile,omitempty"`
}

func metaHas(m map[string]any, want string) bool {
	for k := range m {
		if strings.EqualFold(strings.ReplaceAll(k, "_", ""), want) {
			return true
		}
	}
	return false
}

func assertProfileSecretRedacted(t *testing.T, label string, body map[string]any) {
	t.Helper()
	if prof, ok := body["profile"].(map[string]any); ok {
		sec, present := prof["secret"]
		checkFalsef(t, present && sec != "", "SECURITY: %s nested secret %q survived", label, sec)
	}
}

func runRedRefBefore(t *testing.T, tag, noun string, phase hook.HookType, register func(*App, string, func(context.Context, *redHookPost) error)) {
	t.Helper()
	app := NewApp(WithoutDefaultMiddleware())
	register(app, "posts", func(_ context.Context, v *redHookPost) error {
		delete(v.Meta, "isAdmin")
		v.Tags[0] = "redacted"
		if v.Profile != nil {
			v.Profile.Secret = ""
		}
		return nil
	})
	body := map[string]any{"id": "1", "title": "t", "meta": map[string]any{"isAdmin": true}, "tags": []any{"a", "b"}, "profile": map[string]any{"secret": "s3cr3t"}}
	mustf(t, app.HookRegistry("posts").ExecuteHooks(context.Background(), phase, body), "ExecuteHooks")
	if meta, ok := body["meta"].(map[string]any); ok {
		checkFalsef(t, metaHas(meta, "isAdmin"), "SECURITY: [%s] meta survived into %s: %v", tag, noun, meta)
	}
	if tags, ok := body["tags"].([]any); ok && len(tags) > 0 {
		checkAnyEq(t, tags[0], "redacted")
	}
	assertProfileSecretRedacted(t, "["+tag+"] "+noun, body)
}

func runRedRefAfter(t *testing.T, label string, phase hook.HookType, register func(*App, string, func(context.Context, *redHookPost) error)) {
	t.Helper()
	app := NewApp(WithoutDefaultMiddleware())
	register(app, "posts", func(_ context.Context, v *redHookPost) error {
		delete(v.Meta, "secret")
		if v.Profile != nil {
			v.Profile.Secret = ""
		}
		return nil
	})
	body := map[string]any{"id": "1", "title": "t", "meta": map[string]any{"secret": "leak"}, "profile": map[string]any{"secret": "leak"}}
	mustf(t, app.HookRegistry("posts").ExecuteHooks(context.Background(), phase, body), "%s ExecuteHooks", label)
	if meta, ok := body["meta"].(map[string]any); ok {
		checkFalsef(t, metaHas(meta, "secret"), "SECURITY: [typedhook-refalias-after] %s secret survived: %v", label, meta)
	}
	assertProfileSecretRedacted(t, label, body)
	wantFalsef(t, body["id"] != "1" || body["title"] != "t", "%s clobbered siblings: %v", label, body)
}

// TestTypedHookRedRefAliasMutationDrop verifies in-place reference mutations land in BeforeCreate.
func TestTypedHookRedRefAliasMutationDrop(t *testing.T) {
	runRedRefBefore(t, "typedhook-refalias-before", "INSERT", hook.BeforeCreate, OnBeforeCreate[redHookPost])
}

// TestTypedHookRedRefAliasAfterResp verifies in-place reference redactions land in AfterCreate/AfterUpdate.
func TestTypedHookRedRefAliasAfterResp(t *testing.T) {
	t.Run("create", func(t *testing.T) { runRedRefAfter(t, "AfterCreate", hook.AfterCreate, OnAfterCreate[redHookPost]) })
	t.Run("update", func(t *testing.T) { runRedRefAfter(t, "AfterUpdate", hook.AfterUpdate, OnAfterUpdate[redHookPost]) })
}

// TestTypedHookRedRefAliasBeforeUpdate verifies in-place reference mutations land in BeforeUpdate.
func TestTypedHookRedRefAliasBeforeUpdate(t *testing.T) {
	runRedRefBefore(t, "typedhook-refalias-beforeupdate", "UPDATE", hook.BeforeUpdate, OnBeforeUpdate[redHookPost])
}

// A non-map payload preserves big integers beyond float64 precision.
func TestHookNonMapKeepsBigIntegers(t *testing.T) {
	var dest []any
	must(t, unmarshalHookPayload([]any{int64(9007199254740993), 2}, &dest))
	checkEq(t, fmt.Sprint(dest[0]), "9007199254740993")
	checkAnyEq(t, dest[1], float64(2))
}

type hookSecPost struct {
	ID      string `json:"id,omitempty"`
	Title   string `json:"title,omitempty"`
	IsAdmin bool   `json:"isAdmin,omitempty"`
	Balance int    `json:"balance,omitempty"`
	Role    string `json:"role,omitempty"`
	Secret  string `json:"secret,omitempty"`
}

// TestTypedHook_ForcedZeroOverrides asserts forced zero values override client input even with omitempty.
func TestTypedHook_ForcedZeroOverrides(t *testing.T) {
	for _, tc := range []struct {
		name    string
		client  map[string]any
		force   func(*hookSecPost)
		wantKey string
		want    any
	}{
		{"bool true forced false", map[string]any{"title": "t", "is_admin": true}, func(p *hookSecPost) { p.IsAdmin = false }, "is_admin", false},
		{"int forced zero", map[string]any{"title": "t", "balance": 999}, func(p *hookSecPost) { p.Balance = 0 }, "balance", 0},
		{"string forced empty", map[string]any{"title": "t", "role": "admin"}, func(p *hookSecPost) { p.Role = "" }, "role", ""},
		{"non-zero mutation still flows back", map[string]any{"title": "t"}, func(p *hookSecPost) { p.Title = "changed" }, "title", "changed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := maps.Clone(tc.client)
			runMergeWithMutation(t, body, tc.force)
			wantMapKey(t, body, tc.wantKey)
			got := body[tc.wantKey]
			if i, ok := got.(int64); ok {
				got = int(i)
			}
			wantAnyEq(t, got, tc.want)
		})
	}
}

// TestTypedHook_UpdateNoForcedFieldUnchanged guards sparse BeforeUpdate bodies against widening.
func TestTypedHook_UpdateNoForcedFieldUnchanged(t *testing.T) {
	body := map[string]any{"title": "updated"}
	runMergeWithMutation[hookSecPost](t, body, nil)
	wantNoMapKey(t, body, "balance")
	wantNoMapKey(t, body, "is_admin")
	wantAnyEq(t, body["title"], "updated")
}

// TestTypedAfterHooksCanRedact pins that typed AfterCreate/AfterUpdate hooks redact response maps.
func TestTypedAfterHooksCanRedact(t *testing.T) {
	run := func(t *testing.T, label string, phase hook.HookType, reg func(*App)) {
		t.Helper()
		app := NewApp(WithoutDefaultMiddleware())
		reg(app)
		body := map[string]any{"id": "1", "title": "t", "secret": "topsecret"}
		mustf(t, app.HookRegistry("posts").ExecuteHooks(context.Background(), phase, body), "%s ExecuteHooks", label)
		wantAnyEq(t, body["secret"], "")
		wantFalsef(t, body["id"] != "1" || body["title"] != "t", "%s clobbered fields: %v", label, body)
	}
	redact := func(_ context.Context, v *hookSecPost) error { v.Secret = ""; return nil }
	t.Run("create", func(t *testing.T) {
		run(t, "AfterCreate", hook.AfterCreate, func(a *App) { OnAfterCreate(a, "posts", redact) })
	})
	t.Run("update", func(t *testing.T) {
		run(t, "AfterUpdate", hook.AfterUpdate, func(a *App) { OnAfterUpdate(a, "posts", redact) })
	})
	t.Run("untyped_no_regression", func(t *testing.T) {
		run(t, "untyped", hook.AfterCreate, func(a *App) {
			a.HookRegistry("posts").RegisterHook(hook.AfterCreate, func(_ context.Context, data any) error {
				if m, ok := data.(map[string]any); ok {
					m["secret"] = ""
				}
				return nil
			})
		})
	})
}

var panicShapes = []struct {
	name string
	fire func()
}{
	{"string", func() { panic("boom") }},
	{"error", func() { panic(errors.New("boom")) }},
	{"struct", func() { panic(struct{ Code int }{500}) }},
	{"nil-deref", func() { p := nilIntPtr(); _ = *p }},
	{"index-out-of-range", func() { s := nilStrings(); _ = s[1] }},
	{"nil-map-write", func() { m := nilStringMap(); m["x"] = "y" }},
}

func nilStrings() []string            { return nil }
func nilStringMap() map[string]string { return nil }

func TestHooks_RecoverPanicsAsErrors(t *testing.T) {
	for _, shape := range panicShapes {
		t.Run(shape.name, func(t *testing.T) {
			app := NewApp(WithoutDefaultMiddleware())
			OnBeforeCreate(app, "posts", func(context.Context, *hookTestPost) error { shape.fire(); return nil })
			err := app.HookRegistry("posts").ExecuteHooks(context.Background(), hook.BeforeCreate, map[string]any{"title": "hi"})
			wantErrf(t, err, "expected error from hook panic")
		})
	}
}

// TestHooks_AfterRecoveryStillCallsLater ensures recovered panics stop subsequent hooks like errors.
func TestHooks_AfterRecoveryStillCallsLater(t *testing.T) {
	app := NewApp(WithoutDefaultMiddleware())
	calls := 0
	OnBeforeCreate(app, "posts", func(context.Context, *hookTestPost) error { calls++; panic("boom") })
	OnBeforeCreate(app, "posts", func(context.Context, *hookTestPost) error { calls++; return nil })
	wantErrf(t, app.HookRegistry("posts").ExecuteHooks(context.Background(), hook.BeforeCreate, map[string]any{"title": "hi"}), "expected panic error")
	wantEq(t, calls, 1)
}

type hookSecEdge struct {
	ID     string `json:"id,omitempty"`
	UserID string `json:"userId,omitempty"`
	Secret string `json:"-"`
	Title  string `json:"title,omitempty"`
}

// TestTypedHook_SkippedFieldNeverMerged ensures json:"-" fields never leak into payloads.
func TestTypedHook_SkippedFieldNeverMerged(t *testing.T) {
	body := map[string]any{"title": "t"}
	runMergeWithMutation(t, body, func(v *hookSecEdge) { v.Secret = "supersecret" })
	checkNoMapKey(t, body, "secret")
	checkEq(t, len(body), 1)
}

// TestTypedHook_JSONTagHonoredOnWriteBack maps camelCase tags back to snake_case columns.
func TestTypedHook_JSONTagHonoredOnWriteBack(t *testing.T) {
	body := map[string]any{"user_id": "u1"}
	runMergeWithMutation(t, body, func(v *hookSecEdge) {
		wantEq(t, v.UserID, "u1")
		v.UserID = "u2"
	})
	checkAnyEq(t, body["user_id"], "u2")
}

// TestTypedHook_UnknownKeysNeitherBreakNorEcho preserves unknown keys untouched.
func TestTypedHook_UnknownKeysNeitherBreakNorEcho(t *testing.T) {
	body := map[string]any{"title": "t", "hax": map[string]any{"injected": true}}
	runMergeWithMutation(t, body, func(v *hookSecEdge) { v.Title = "changed" })
	checkAnyEq(t, body["title"], "changed")
	hax, ok := body["hax"].(map[string]any)
	checkTrue(t, ok && hax["injected"] == true, "unknown value preserved")
	checkNoMapKey(t, body, "Hax")
}

// TestTypedHook_TypeConfusedPayloadFailsClosed refuses type-confused payloads without running callbacks.
func TestTypedHook_TypeConfusedPayloadFailsClosed(t *testing.T) {
	type shape struct {
		N int `json:"n,omitempty"`
	}
	for _, s := range []struct {
		name    string
		phase   hook.HookType
		payload any
		reg     func(*App, string, func(context.Context, *shape) error)
	}{
		{"OnBeforeCreate", hook.BeforeCreate, "not-a-number", OnBeforeCreate[shape]},
		{"OnAfterCreate", hook.AfterCreate, "not-a-number", OnAfterCreate[shape]},
		{"OnBeforeUpdate", hook.BeforeUpdate, []any{1, 2}, OnBeforeUpdate[shape]},
		{"OnAfterUpdate", hook.AfterUpdate, false, OnAfterUpdate[shape]},
	} {
		t.Run(s.name, func(t *testing.T) {
			app := NewApp(WithoutDefaultMiddleware())
			invoked := false
			s.reg(app, "edges", func(context.Context, *shape) error { invoked = true; return nil })
			wantErrf(t, app.HookRegistry("edges").ExecuteHooks(context.Background(), s.phase, map[string]any{"n": s.payload}), "SECURITY: %s accepted bad payload", s.name)
			checkFalse(t, invoked, "callback ran on type-confused payload")
		})
	}
}

type hookSnakeAccount struct {
	Title   string `json:"title"`
	IsAdmin bool   `json:"is_admin"`
	APIKey  string `json:"api_key"`
}

// TestTypedHookSeesSnakeTaggedFields verifies snake-tagged fields decode and merge on all write surfaces.
func TestTypedHookSeesSnakeTaggedFields(t *testing.T) {
	demote := func(saw *bool) func(context.Context, *hookSnakeAccount) error {
		return func(_ context.Context, v *hookSnakeAccount) error { *saw = v.IsAdmin; v.IsAdmin = false; return nil }
	}
	redact := func(saw *bool) func(context.Context, *hookSnakeAccount) error {
		return func(_ context.Context, v *hookSnakeAccount) error { *saw = v.APIKey != ""; v.APIKey = ""; return nil }
	}
	for _, s := range []struct {
		name  string
		phase hook.HookType
		body  map[string]any
		key   string
		want  any
		reg   func(*App, *bool)
	}{
		{"before-create", hook.BeforeCreate, map[string]any{"title": "t", "is_admin": true}, "is_admin", false, func(a *App, saw *bool) { OnBeforeCreate(a, "accts", demote(saw)) }},
		{"before-update", hook.BeforeUpdate, map[string]any{"is_admin": true}, "is_admin", false, func(a *App, saw *bool) { OnBeforeUpdate(a, "accts", demote(saw)) }},
		{"after-create", hook.AfterCreate, map[string]any{"title": "t", "apiKey": "sk_live_1"}, "apiKey", "", func(a *App, saw *bool) { OnAfterCreate(a, "accts", redact(saw)) }},
		{"after-update", hook.AfterUpdate, map[string]any{"title": "t", "apiKey": "sk_live_1"}, "apiKey", "", func(a *App, saw *bool) { OnAfterUpdate(a, "accts", redact(saw)) }},
	} {
		t.Run(s.name, func(t *testing.T) {
			app := NewApp(WithoutDefaultMiddleware())
			var saw bool
			n := len(s.body)
			s.reg(app, &saw)
			must(t, app.HookRegistry("accts").ExecuteHooks(context.Background(), s.phase, s.body))
			checkTrue(t, saw, "hook read zero for snake-tagged field")
			checkAnyEq(t, s.body[s.key], s.want)
			checkEq(t, len(s.body), n)
		})
	}
}

type unmarshalablePost struct {
	Title string             `json:"title,omitempty"`
	Meta  map[string]string  `json:"meta,omitempty"`
	Tags  []string           `json:"tags,omitempty"`
	Self  *unmarshalablePost `json:"self,omitempty"`
	Done  chan struct{}      `json:"done,omitempty"`
}

func TestTypedHookSnapshotIsDeepWhenTheValueCannotBeMarshalled(t *testing.T) {
	body := map[string]any{"id": "1", "meta": map[string]any{"role": "admin"}, "tags": []any{"secret", "b"}}
	execTypedBeforeCreate(t, body, func(_ context.Context, v *unmarshalablePost) error {
		v.Meta["role"] = "user"
		v.Tags[0] = "redacted"
		return nil
	})
	checkAnyEq(t, body["meta"].(map[string]any)["role"], "user")
	checkAnyEq(t, body["tags"].([]any)[0], "redacted")
}

func TestSnapshotDeepCopyFollowsPointerCycles(t *testing.T) {
	p := &unmarshalablePost{Title: "a", Meta: map[string]string{"k": "v"}}
	p.Self = p
	cp := snapshotDeepCopy(*p)
	wantFalse(t, cp.Self == p || cp.Self.Self != cp.Self, "cycle not copied cleanly")
	cp.Meta["k"] = "changed"
	checkEq(t, p.Meta["k"], "v")
}

func TestSnapshotDeepCopyEndsMapAndSliceCycles(t *testing.T) {
	type cyclicHolder struct {
		Data  map[string]any
		Items []any
		Done  chan struct{}
	}
	m := map[string]any{}
	m["self"] = m
	s := make([]any, 1)
	s[0] = s
	cp := snapshotDeepCopy(cyclicHolder{Data: m, Items: s})
	inner, _ := cp.Data["self"].(map[string]any)
	checkFalse(t, inner == nil || reflect.ValueOf(inner).Pointer() != reflect.ValueOf(cp.Data).Pointer() || reflect.ValueOf(cp.Data).Pointer() == reflect.ValueOf(m).Pointer(), "map cycle copy")
	innerS, _ := cp.Items[0].([]any)
	checkFalse(t, len(innerS) != 1 || reflect.ValueOf(innerS).Pointer() != reflect.ValueOf(cp.Items).Pointer() || reflect.ValueOf(cp.Items).Pointer() == reflect.ValueOf(s).Pointer(), "slice cycle copy")
}

func TestSnapshotDeepCopyKeysPointersByType(t *testing.T) {
	type pairAtOneAddress struct{ X int }
	type sharedAddressHolder struct {
		P    *pairAtOneAddress
		X    *int
		Done chan struct{}
	}
	p := &pairAtOneAddress{X: 7}
	cp := snapshotDeepCopy(sharedAddressHolder{P: p, X: &p.X})
	wantFalse(t, cp.P == p || cp.X == &p.X || cp.P.X != 7 || *cp.X != 7, "pointers sharing address")
}

type embeddedMeta struct {
	Meta map[string]string `json:"meta,omitempty"`
}
type embeddingPost struct {
	embeddedMeta
	Done chan struct{} `json:"done,omitempty"`
}

func TestTypedHookSnapshotCopiesUnexportedEmbeddedStructs(t *testing.T) {
	body := map[string]any{"id": "1", "meta": map[string]any{"role": "admin"}}
	execTypedBeforeCreate(t, body, func(_ context.Context, v *embeddingPost) error { v.Meta["role"] = "user"; return nil })
	checkAnyEq(t, body["meta"].(map[string]any)["role"], "user")
}

type hookTestPost struct {
	ID    string `json:"id,omitempty"`
	Title string `json:"title,omitempty"`
	Body  string `json:"body,omitempty"`
}

func hookApp(t *testing.T, db *sql.DB) (*App, *crud.CrudHandler) {
	t.Helper()
	createPostsTestTable(t, db)
	app := NewApp(WithDB(db), WithoutDefaultMiddleware())
	app.Entity("posts", entity.EntityConfig{Table: "posts", Fields: []schema.Field{{Name: "title", Type: schema.String, Required: true}, {Name: "body", Type: schema.Text}}}.WithTimestamps(false))
	ent, _ := app.Registry.Get("posts")
	ch := crud.NewCrudHandler(ent, db)
	ch.Hooks = app.HookRegistry("posts")
	return app, ch
}

func TestTypedHook_BeforeCreate_ReceivesT(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app, ch := hookApp(t, db)
		var seen *hookTestPost
		OnBeforeCreate(app, "posts", func(_ context.Context, p *hookTestPost) error { seen = p; return nil })
		mustf(t, err2(ch.CreateOne(context.Background(), map[string]any{"title": "hi", "body": "world"})), "CreateOne")
		wantFalse(t, seen == nil, "hook ran")
		wantEq(t, seen.Title, "hi")
		wantEq(t, seen.Body, "world")
	})
}

func TestTypedHook_BeforeCreate_MutationFlowsBack(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app, ch := hookApp(t, db)
		OnBeforeCreate(app, "posts", func(_ context.Context, p *hookTestPost) error { p.Title += "-modified"; return nil })
		got, err := ch.CreateOne(context.Background(), map[string]any{"title": "hello"})
		mustf(t, err, "CreateOne")
		wantAnyEq(t, got["title"], "hello-modified")
	})
}

func TestTypedHook_AfterCreate_SeesID(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app, ch := hookApp(t, db)
		var sawID string
		OnAfterCreate(app, "posts", func(_ context.Context, p *hookTestPost) error { sawID = p.ID; return nil })
		got, err := ch.CreateOne(context.Background(), map[string]any{"title": "x"})
		mustf(t, err, "CreateOne")
		wantFalse(t, sawID == "", "populated ID")
		wantAnyEq(t, sawID, got["id"])
	})
}

func TestTypedHook_BeforeCreate_ErrorRollsBack(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app, ch := hookApp(t, db)
		OnBeforeCreate(app, "posts", func(context.Context, *hookTestPost) error { return errors.New("typed reject") })
		wantErr(t, err2(ch.CreateOne(context.Background(), map[string]any{"title": "x"})), "expected rejection")
		wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM posts"), 0)
	})
}

func TestTypedHook_Update_PartialThenFull(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app, ch := hookApp(t, db)
		created, err := ch.CreateOne(context.Background(), map[string]any{"title": "orig", "body": "b"})
		mustf(t, err, "seed")
		var beforePartial, afterFull *hookTestPost
		OnBeforeUpdate(app, "posts", func(_ context.Context, p *hookTestPost) error { beforePartial = p; return nil })
		OnAfterUpdate(app, "posts", func(_ context.Context, p *hookTestPost) error { afterFull = p; return nil })
		mustf(t, err2(ch.UpdateOne(context.Background(), created["id"].(string), map[string]any{"title": "updated"})), "update")
		wantFalsef(t, beforePartial == nil || beforePartial.Title != "updated" || beforePartial.Body != "", "BeforeUpdate: %+v", beforePartial)
		wantFalsef(t, afterFull == nil || afterFull.Title != "updated" || afterFull.Body != "b", "AfterUpdate: %+v", afterFull)
	})
}

func TestTypedHook_Delete_PassesID(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		app, ch := hookApp(t, db)
		created, err := ch.CreateOne(context.Background(), map[string]any{"title": "x"})
		mustf(t, err, "seed")
		id := created["id"].(string)
		var beforeID, afterID string
		OnBeforeDelete(app, "posts", func(_ context.Context, gotID string) error { beforeID = gotID; return nil })
		OnAfterDelete(app, "posts", func(_ context.Context, gotID string) error { afterID = gotID; return nil })
		mustf(t, ch.DeleteOne(context.Background(), id), "delete")
		wantEq(t, beforeID, id)
		wantEq(t, afterID, id)
	})
}

type hookCard struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	CardNumber string `json:"cardNumber"`
	Line2      string `json:"line2"`
}

// After hooks write back onto camelCase response keys without creating snake_case duplicates.
func TestTypedAfterHookRedactsCamelKey(t *testing.T) {
	redact := func(_ context.Context, v *hookCard) error { v.CardNumber = ""; return nil }
	for _, tc := range []struct {
		phase hook.HookType
		reg   func(*App, string, func(context.Context, *hookCard) error)
	}{{hook.AfterCreate, OnAfterCreate[hookCard]}, {hook.AfterUpdate, OnAfterUpdate[hookCard]}} {
		app := NewApp(WithoutDefaultMiddleware())
		tc.reg(app, "cards", redact)
		body := map[string]any{"id": "1", "title": "visa", "cardNumber": "4111111111111111"}
		must(t, app.HookRegistry("cards").ExecuteHooks(context.Background(), tc.phase, body))
		wantAnyEq(t, body["cardNumber"], "")
		wantNoMapKey(t, body, "card_number")
	}
}

// A column with a digit segment (line_2) writes back onto the payload's own key.
func TestTypedBeforeHookKeepsDigitKey(t *testing.T) {
	body := map[string]any{"title": "visa", "line_2": "typed by caller"}
	execTypedBeforeCreate(t, body, func(_ context.Context, v *hookCard) error { v.Line2 = "Suite 4"; return nil })
	wantAnyEq(t, body["line_2"], "Suite 4")
}

func setWidgetUser(ctx context.Context) context.Context {
	return handler.SetUser(ctx, struct{ ID string }{ID: "u1"})
}

func setupWidgetApp(t *testing.T) *App {
	t.Helper()
	db := sqltest.OpenMemory(t)
	execSQL(t, db,
		`CREATE TABLE widgets (id TEXT PRIMARY KEY, title TEXT NOT NULL, state TEXT NOT NULL DEFAULT 'draft', created_at TEXT, updated_at TEXT)`,
		`INSERT INTO widgets (id, title, state) VALUES ('w1','published widget','published'), ('w2','draft widget','draft')`,
	)
	app := NewApp(WithDB(db))
	app.Entity("widgets", entity.EntityConfig{Fields: []schema.Field{{Name: "title", Type: schema.String, Required: true}, {Name: "state", Type: schema.String}}})
	return app
}

// TestOnBeforeList_TypedReceivesPayload pins the BeforeList typed wrapper.
func TestOnBeforeList_TypedReceivesPayload(t *testing.T) {
	app := setupWidgetApp(t)
	var captured *hook.ListPayload
	OnBeforeList(app, "widgets", func(_ context.Context, p *hook.ListPayload) error {
		captured = p
		p.AddWhere("state = $1", "published")
		return nil
	})
	rec := serveReq(t, app.Router(), http.MethodGet, "/widgets", nil, withCtx(setWidgetUser))
	wantStatus(t, rec, http.StatusOK)
	wantFalse(t, captured == nil, "OnBeforeList did not fire")
	checkFalse(t, captured.Request == nil, "nil Request")
	checkEq(t, decodeJSON[struct {
		Total int `json:"total"`
	}](t, rec).Total, 1)
}

// TestOnBeforeGet_TypedScopesLookup pins the BeforeGet typed wrapper.
func TestOnBeforeGet_TypedScopesLookup(t *testing.T) {
	app := setupWidgetApp(t)
	OnBeforeGet(app, "widgets", func(_ context.Context, p *hook.GetPayload) error { p.AddWhere("state = $1", "published"); return nil })
	checkStatus(t, serveReq(t, app.Router(), http.MethodGet, "/widgets/w1", nil, withCtx(setWidgetUser)), http.StatusOK)
	checkStatus(t, serveReq(t, app.Router(), http.MethodGet, "/widgets/w2", nil, withCtx(setWidgetUser)), http.StatusNotFound)
}

// TestOnAfterList_TypedCanMutateResults pins AfterList's typed wrapper.
func TestOnAfterList_TypedCanMutateResults(t *testing.T) {
	app := setupWidgetApp(t)
	OnAfterList(app, "widgets", func(_ context.Context, p *hook.ListPayload) error {
		for _, row := range p.Results {
			row["title"] = "REDACTED"
		}
		return nil
	})
	rec := serveReq(t, app.Router(), http.MethodGet, "/widgets", nil, withCtx(setWidgetUser))
	for _, row := range decodeJSON[struct {
		Data []map[string]any `json:"data"`
	}](t, rec).Data {
		checkAnyEq(t, row["title"], "REDACTED")
	}
}

// TestOnAfterGet_TypedCanMutateResult pins AfterGet's typed wrapper.
func TestOnAfterGet_TypedCanMutateResult(t *testing.T) {
	app := setupWidgetApp(t)
	OnAfterGet(app, "widgets", func(_ context.Context, p *hook.GetPayload) error {
		if p.Result != nil {
			p.Result["title"] = "REDACTED"
		}
		return nil
	})
	rec := serveReq(t, app.Router(), http.MethodGet, "/widgets/w1", nil, withCtx(setWidgetUser))
	var got map[string]any
	must(t, json.Unmarshal(rec.Body.Bytes(), singleMap(&got)))
	checkAnyEq(t, got["title"], "REDACTED")
}

type queryTestPost struct {
	ID    string `json:"id,omitempty"`
	Title string `json:"title,omitempty"`
	Views int    `json:"views,omitempty"`
}

var (
	queryPostsTitle = entity.NewStringColumn("title")
	queryPostsViews = entity.NewIntColumn("views")
	queryPostsID    = entity.NewStringColumn("id")
)

func seededQueryPostsHandler(t *testing.T, db *sql.DB) *crud.CrudHandler {
	t.Helper()
	execSQL(t, db, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT NOT NULL, views INTEGER DEFAULT 0)`)
	_, ch := postsHandlerApp(t, db, []schema.Field{{Name: "title", Type: schema.String, Required: true}, {Name: "views", Type: schema.Int}})
	for _, r := range []struct {
		id, title string
		views     int
	}{{"p1", "alpha", 10}, {"p2", "bravo", 25}, {"p3", "charlie", 50}, {"p4", "delta", 100}} {
		mustf(t, err2(db.Exec("INSERT INTO posts(id, title, views) VALUES ($1, $2, $3)", r.id, r.title, r.views)), "seed")
	}
	return ch
}

func nestedBlogPostsHandler(t *testing.T, db *sql.DB) *crud.CrudHandler {
	t.Helper()
	seedBlogDB(t, db)
	app := nestedBlogApp(t, db)
	ent, _ := app.Registry.Get("posts")
	ch := crud.NewCrudHandler(ent, db)
	ch.Hooks = app.HookRegistry("posts")
	ch.Registry = app.Registry
	return ch
}

func TestTypedQuery_WhereOrderFind(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		got, err := NewTypedQuery[queryTestPost](seededQueryPostsHandler(t, db)).Where(queryPostsViews.Gte(25)).Order(queryPostsViews.Asc()).Find(context.Background())
		mustf(t, err, "Find")
		wantEq(t, len(got), 3)
		for i, want := range []string{"bravo", "charlie", "delta"} {
			wantEq(t, got[i].Title, want)
		}
	})
}

func TestTypedQuery_First_NotFound(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		_, err := NewTypedQuery[queryTestPost](seededQueryPostsHandler(t, db)).Where(queryPostsTitle.Eq("does-not-exist")).First(context.Background())
		wantTruef(t, IsNotFound(err) || errors.Is(err, sql.ErrNoRows), "got %v", err)
	})
}

func TestTypedQuery_Count(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		n, err := NewTypedQuery[queryTestPost](seededQueryPostsHandler(t, db)).Where(queryPostsViews.Gt(20)).Count(context.Background())
		mustf(t, err, "Count")
		wantEq(t, n, 3)
	})
}

func TestTypedQuery_StringOps(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		ch := seededQueryPostsHandler(t, db)
		got, err := NewTypedQuery[queryTestPost](ch).Where(queryPostsTitle.Like("%a%")).Order(queryPostsTitle.Asc()).Find(context.Background())
		mustf(t, err, "Like")
		wantEq(t, len(got), 4)
		gotIn, err := NewTypedQuery[queryTestPost](ch).Where(queryPostsID.In("p1", "p3")).Order(queryPostsID.Asc()).Find(context.Background())
		mustf(t, err, "In")
		wantFalsef(t, len(gotIn) != 2 || gotIn[0].ID != "p1" || gotIn[1].ID != "p3", "In: %+v", gotIn)
	})
}

func TestTypedQuery_UpdateAll(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		ch := seededQueryPostsHandler(t, db)
		n, err := NewTypedQuery[queryTestPost](ch).Where(queryPostsViews.Gte(50)).UpdateAll(context.Background(), map[string]any{"title": "boosted"})
		mustf(t, err, "UpdateAll")
		wantEq(t, n, 2)
		boosted, err := NewTypedQuery[queryTestPost](ch).Where(queryPostsTitle.Eq("boosted")).Find(context.Background())
		mustf(t, err, "Find")
		wantEq(t, len(boosted), 2)
	})
}

func TestTypedQuery_DeleteAll(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		ch := seededQueryPostsHandler(t, db)
		n, err := NewTypedQuery[queryTestPost](ch).Where(queryPostsViews.Lt(30)).DeleteAll(context.Background())
		mustf(t, err, "DeleteAll")
		wantEq(t, n, 2)
		remaining, err := NewTypedQuery[queryTestPost](ch).Find(context.Background())
		mustf(t, err, "Find")
		wantEq(t, len(remaining), 2)
		for _, p := range remaining {
			wantTruef(t, p.Views >= 30, "views = %d", p.Views)
		}
	})
}

func TestTypedQuery_EmptyInReturnsZero(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		got, err := NewTypedQuery[queryTestPost](seededQueryPostsHandler(t, db)).Where(queryPostsID.In()).Find(context.Background())
		mustf(t, err, "Find")
		wantEq(t, len(got), 0)
	})
}

func TestTypedQuery_WhereNested_MultiHop(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		ch := nestedBlogPostsHandler(t, db)
		nf := crud.NestedFilter{Relation: "author.profile", Field: "bio", Op: filter.OpLike, Value: "Alice"}
		got, err := NewTypedQuery[queryTestPost](ch).WhereNested(nf).Find(context.Background())
		mustf(t, err, "Find")
		wantFalsef(t, len(got) != 1 || got[0].ID != "p1", "got %+v", got)
		cnt, err := NewTypedQuery[queryTestPost](ch).WhereNested(nf).Count(context.Background())
		mustf(t, err, "Count")
		wantEq(t, cnt, 1)
	})
}

// TestTypedQuery_WhereNested_ErrorPropagation asserts invalid nested filters error on Find and Count.
func TestTypedQuery_WhereNested_ErrorPropagation(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		ch := nestedBlogPostsHandler(t, db)
		nf := crud.NestedFilter{Relation: "unknown_rel", Field: "name", Op: filter.OpEq, Value: "Alice"}
		wantErr(t, err2(NewTypedQuery[queryTestPost](ch).WhereNested(nf).Find(context.Background())), "Find unknown relation")
		wantErr(t, err2(NewTypedQuery[queryTestPost](ch).WhereNested(nf).Count(context.Background())), "Count unknown relation")
	})
}

// TestTypedQuery_WhereNested_UpdateAll_DeleteAll asserts UpdateAll and DeleteAll apply WhereNested.
func TestTypedQuery_WhereNested_UpdateAll_DeleteAll(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		ch := nestedBlogPostsHandler(t, db)
		nf := crud.NestedFilter{Relation: "author", Field: "name", Op: filter.OpEq, Value: "Alice"}
		n, err := NewTypedQuery[queryTestPost](ch).WhereNested(nf).UpdateAll(context.Background(), map[string]any{"title": "Alice Post"})
		mustf(t, err, "UpdateAll")
		wantEq(t, n, 1)
		wantEq(t, queryString(t, db, "SELECT title FROM posts WHERE id = 'p1'"), "Alice Post")
		wantNeq(t, queryString(t, db, "SELECT title FROM posts WHERE id = 'p2'"), "Alice Post")
		delN, err := NewTypedQuery[queryTestPost](ch).WhereNested(nf).DeleteAll(context.Background())
		mustf(t, err, "DeleteAll")
		wantEq(t, delN, 1)
		wantEq(t, queryString(t, db, "SELECT id FROM posts WHERE id = 'p2'"), "p2")
	})
}

// TestTypedQuery_Exists_DoesNotMutateLimit asserts Exists does not corrupt the builder's limit.
func TestTypedQuery_Exists_DoesNotMutateLimit(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		q := NewTypedQuery[queryTestPost](seededQueryPostsHandler(t, db))
		exists, err := q.Exists(context.Background())
		mustf(t, err, "Exists")
		wantTrue(t, exists, "expected exists=true")
		rows, err := q.Find(context.Background())
		mustf(t, err, "Find")
		wantEq(t, len(rows), 4)
	})
}

// TestTypedQuery_First_DoesNotMutateLimit verifies First does not mutate the builder's limit.
func TestTypedQuery_First_DoesNotMutateLimit(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		q := NewTypedQuery[queryTestPost](seededQueryPostsHandler(t, db))
		row, err := q.First(context.Background())
		mustf(t, err, "First")
		wantFalse(t, row == nil, "non-nil row")
		rows, err := q.Find(context.Background())
		mustf(t, err, "Find")
		wantEq(t, len(rows), 4)
	})
}

type e2ePost struct {
	ID    string `json:"id,omitempty"`
	Title string `json:"title,omitempty"`
	Body  string `json:"body,omitempty"`
}

type e2ePostsRepo struct{ handler *crud.CrudHandler }

func setupE2EPostsRepo(t *testing.T, db *sql.DB) *e2ePostsRepo {
	t.Helper()
	createPostsTestTable(t, db)
	app := NewApp(WithDB(db), WithoutDefaultMiddleware())
	app.Entity("posts", entity.EntityConfig{Table: "posts", Fields: []schema.Field{{Name: "title", Type: schema.String, Required: true}, {Name: "body", Type: schema.Text}}}.WithTimestamps(false))
	ent, err := app.Registry.Get("posts")
	must(t, err)
	h := crud.NewCrudHandler(ent, app.DB)
	h.JSONCase, h.Hooks, h.Events, h.Registry = app.JSONCasing(), app.HookRegistry("posts"), app.Events(), app.Registry
	return &e2ePostsRepo{handler: h}
}

func marshalPostRows(rows []*e2ePost) ([]map[string]any, error) {
	bodies := make([]map[string]any, len(rows))
	for i, row := range rows {
		b, err := MarshalEntity(row)
		if err != nil {
			return nil, err
		}
		bodies[i] = b
	}
	return bodies, nil
}

func unmarshalPostRows(results []map[string]any, rows []*e2ePost) ([]*e2ePost, error) {
	for i, res := range results {
		if err := UnmarshalEntity(res, rows[i]); err != nil {
			return nil, err
		}
	}
	return rows, nil
}

func (r *e2ePostsRepo) Create(ctx context.Context, row *e2ePost) error {
	body, err := MarshalEntity(row)
	if err != nil {
		return err
	}
	out, err := r.handler.CreateOne(ctx, body)
	if err != nil {
		return err
	}
	return UnmarshalEntity(out, row)
}

func (r *e2ePostsRepo) Get(ctx context.Context, id string) (*e2ePost, error) {
	out, err := r.handler.GetOne(ctx, id, nil)
	if err != nil {
		return nil, err
	}
	var p e2ePost
	return &p, UnmarshalEntity(out, &p)
}

func (r *e2ePostsRepo) Update(ctx context.Context, id string, row *e2ePost) error {
	body, err := MarshalEntity(row)
	if err != nil {
		return err
	}
	delete(body, "id")
	out, err := r.handler.UpdateOne(ctx, id, body)
	if err != nil {
		return err
	}
	return UnmarshalEntity(out, row)
}

func (r *e2ePostsRepo) Delete(ctx context.Context, id string) error {
	return r.handler.DeleteOne(ctx, id)
}
func (r *e2ePostsRepo) Query() *TypedQuery[e2ePost] { return NewTypedQuery[e2ePost](r.handler) }
func (r *e2ePostsRepo) WithTx(tx *sql.Tx) *e2ePostsRepo {
	h := *r.handler
	h.DB = tx
	return &e2ePostsRepo{handler: &h}
}
func (r *e2ePostsRepo) Exists(ctx context.Context, id string) (bool, error) {
	return r.Query().Where(entity.NewUUIDColumn("id").Eq(id)).Exists(ctx)
}
func (r *e2ePostsRepo) Count(ctx context.Context) (int, error) { return r.Query().Count(ctx) }

func (r *e2ePostsRepo) FirstOrCreate(ctx context.Context, row *e2ePost, match entity.Condition) (*e2ePost, error) {
	if existing, err := r.Query().Where(match).First(ctx); err == nil {
		return existing, nil
	} else if !IsNotFound(err) {
		return nil, err
	}
	return row, r.Create(ctx, row)
}

func (r *e2ePostsRepo) BatchCreate(ctx context.Context, rows []*e2ePost) ([]*e2ePost, error) {
	bodies, err := marshalPostRows(rows)
	if err != nil {
		return nil, err
	}
	results, err := r.handler.BatchCreateMany(ctx, bodies)
	if err != nil {
		return nil, err
	}
	return unmarshalPostRows(results, rows)
}

func (r *e2ePostsRepo) BatchUpdate(ctx context.Context, ids []string, rows []*e2ePost) ([]*e2ePost, error) {
	bodies, err := marshalPostRows(rows)
	if err != nil {
		return nil, err
	}
	for _, b := range bodies {
		delete(b, "id")
	}
	results, err := r.handler.BatchUpdateMany(ctx, ids, bodies)
	if err != nil {
		return nil, err
	}
	return unmarshalPostRows(results, rows)
}

func (r *e2ePostsRepo) BatchDelete(ctx context.Context, ids []string) error {
	return err2(r.handler.BatchDeleteMany(ctx, ids))
}

var e2ePostsTitle = entity.NewStringColumn("title")

func TestTypedRepoContract_RoundTrip(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		repo, ctx := setupE2EPostsRepo(t, db), context.Background()
		p := &e2ePost{Title: "hello", Body: "world"}
		mustf(t, repo.Create(ctx, p), "create")
		wantFalse(t, p.ID == "", "ID populated")
		got, err := repo.Get(ctx, p.ID)
		mustf(t, err, "get")
		wantFalsef(t, got.Title != "hello" || got.Body != "world", "get: %+v", got)
		got.Title = "updated"
		mustf(t, repo.Update(ctx, got.ID, got), "update")
		wantEq(t, got.Title, "updated")
		list, err := repo.Query().Where(e2ePostsTitle.Like("%date%")).Find(ctx)
		mustf(t, err, "query")
		wantFalsef(t, len(list) != 1 || list[0].Title != "updated", "query: %+v", list)
		mustf(t, repo.Delete(ctx, got.ID), "delete")
		_, err = repo.Get(ctx, got.ID)
		wantTruef(t, IsNotFound(err), "expected not-found, got %v", err)
	})
}

func TestTypedRepoContract_ExistsCountFirstOrCreate(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		repo, ctx := setupE2EPostsRepo(t, db), context.Background()
		n, err := repo.Count(ctx)
		must(t, err)
		wantEq(t, n, 0)
		exists, err := repo.Exists(ctx, "missing")
		must(t, err)
		wantFalse(t, exists, "missing exists")
		got, err := repo.FirstOrCreate(ctx, &e2ePost{Title: "fresh", Body: "body"}, e2ePostsTitle.Eq("fresh"))
		mustf(t, err, "FirstOrCreate create")
		wantFalse(t, got.ID == "", "expected ID")
		got2, err := repo.FirstOrCreate(ctx, &e2ePost{Title: "ignored"}, e2ePostsTitle.Eq("fresh"))
		mustf(t, err, "FirstOrCreate find")
		wantEq(t, got2.ID, got.ID)
		n, err = repo.Count(ctx)
		must(t, err)
		wantEq(t, n, 1)
		exists, _ = repo.Exists(ctx, got.ID)
		wantTrue(t, exists, "Exists true")
	})
}

func TestTypedRepoContract_BatchOps(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		repo, ctx := setupE2EPostsRepo(t, db), context.Background()
		out, err := repo.BatchCreate(ctx, []*e2ePost{{Title: "A"}, {Title: "B"}, {Title: "C"}})
		mustf(t, err, "BatchCreate")
		wantEq(t, len(out), 3)
		for _, r := range out {
			wantFalse(t, r.ID == "", "missing ID")
		}
		patched, err := repo.BatchUpdate(ctx, []string{out[0].ID, out[1].ID}, []*e2ePost{{Title: "A2"}, {Title: "B2"}})
		mustf(t, err, "BatchUpdate")
		wantFalsef(t, patched[0].Title != "A2" || patched[1].Title != "B2", "BatchUpdate: %+v", patched)
		mustf(t, repo.BatchDelete(ctx, []string{out[0].ID, out[2].ID}), "BatchDelete")
		n, _ := repo.Count(ctx)
		wantEq(t, n, 1)
	})
}

func TestTypedRepoContract_IncludePopulatesRelationFields(t *testing.T) {
	type modelUser struct {
		ID   string `json:"id,omitempty"`
		Name string `json:"name,omitempty"`
	}
	type modelComment struct {
		ID     string `json:"id,omitempty"`
		Body   string `json:"body,omitempty"`
		PostID string `json:"postId,omitempty"`
	}
	type modelPost struct {
		ID       string          `json:"id,omitempty"`
		Title    string          `json:"title,omitempty"`
		AuthorID string          `json:"authorId,omitempty"`
		Author   *modelUser      `json:"author,omitempty"`
		Comments []*modelComment `json:"comments,omitempty"`
	}
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		got, err := NewTypedQuery[modelPost](nestedBlogPostsHandler(t, db)).Where(entity.NewStringColumn("id").Eq("p1")).Include("author", "comments").First(context.Background())
		mustf(t, err, "First")
		wantFalsef(t, got.Author == nil, "nil Author: %+v", got)
		wantEq(t, got.Author.Name, "Alice")
		wantEq(t, len(got.Comments), 2)
	})
}

func TestTypedRepoContract_WithTx(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		repo, ctx := setupE2EPostsRepo(t, db), context.Background()
		tx, err := db.BeginTx(ctx, nil)
		mustf(t, err, "begin tx")
		if err := repo.WithTx(tx).Create(ctx, &e2ePost{Title: "tentative"}); err != nil {
			_ = tx.Rollback()
			t.Fatalf("tx create: %v", err)
		}
		mustf(t, tx.Rollback(), "rollback")
		wantEq(t, queryInt(t, db, "SELECT COUNT(*) FROM posts"), 0)
	})
}
