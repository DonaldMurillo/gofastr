//gofastr:test-reads /framework/docs/content/hooks-and-transactions.md

package framework

import (
	"archive/zip"
	"bytes"
	"cmp"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/jcs"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/core/webbotauth"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
	_ "github.com/DonaldMurillo/gofastr/framework/contracts/analyzers"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/clientip"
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

func TestSnapshotDeepCopyCopiesArrayElements(t *testing.T) {
	type gridHolder struct {
		Cells [2]*int
		Tags  [1]map[string]string
		Done  chan struct{}
	}
	one, two := 1, 2
	src := gridHolder{Cells: [2]*int{&one, &two}, Tags: [1]map[string]string{{"k": "v"}}}
	cp := snapshotDeepCopy(src)
	wantFalse(t, cp.Cells[0] == &one || cp.Cells[1] == &two || *cp.Cells[0] != 1 || *cp.Cells[1] != 2, "array of pointers not copied")
	cp.Tags[0]["k"] = "changed"
	*cp.Cells[1] = 9
	checkEq(t, src.Tags[0]["k"], "v")
	checkEq(t, two, 2)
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

func startedApp(t *testing.T, a *App) *App {
	t.Helper()
	started, cleanup := startApp(t, a)
	t.Cleanup(cleanup)
	return started
}

func withHost(host string) reqOpt { return func(r *http.Request) { r.Host = host } }

func getOK(t *testing.T, a *App, path string, opts ...reqOpt) *httptest.ResponseRecorder {
	t.Helper()
	rec := serveReq(t, a.router, http.MethodGet, path, nil, opts...)
	wantStatus(t, rec, http.StatusOK)
	return rec
}

func getOKJSON(t *testing.T, a *App, path string, opts ...reqOpt) map[string]any {
	t.Helper()
	return decodeJSON[map[string]any](t, getOK(t, a, path, opts...))
}

func varyTokens(h http.Header) map[string]bool {
	have := map[string]bool{}
	for _, v := range h.Values("Vary") {
		for _, part := range strings.Split(v, ",") {
			have[strings.ToLower(strings.TrimSpace(part))] = true
		}
	}
	return have
}

func postsTitleCfg() entity.EntityConfig {
	return entity.EntityConfig{Table: "posts", Fields: []schema.Field{{Name: "title", Type: schema.String}}}.WithTimestamps(false)
}

func TestWebBotAuth_ServesJWKS(t *testing.T) {
	a := startedApp(t, NewApp(WithWebBotAuth(WebBotAuthConfig{Keys: []map[string]any{{"kty": "OKP", "kid": "bot-1", "use": "sig", "alg": "EdDSA"}}})))
	body := getOK(t, a, "/.well-known/http-message-signatures-directory").Body.String()
	checkContains(t, body, `"keys"`)
	checkContains(t, body, "bot-1")
}

func TestWebBotAuth_NotConfigured404(t *testing.T) {
	expectDefaultApp404(t, "/.well-known/http-message-signatures-directory", "want 404,")
}

func TestUCP_ServesDiscovery(t *testing.T) {
	a := startedApp(t, NewApp(WithUCP(UCPConfig{ProtocolVersion: "0.1", Services: []map[string]any{{"name": "checkout"}}})))
	body := getOK(t, a, "/.well-known/ucp").Body.String()
	for _, want := range []string{`"protocolVersion"`, "0.1", "checkout"} {
		checkContains(t, body, want)
	}
}

func TestUCP_ServesOptionalSectionsOnlyWhenSet(t *testing.T) {
	full := getOKJSON(t, startedApp(t, NewApp(WithUCP(UCPConfig{
		ProtocolVersion: "0.1", Capabilities: []map[string]any{{"name": "checkout"}},
		Endpoints: []map[string]any{{"url": "/pay"}}, SpecURLs: []string{"https://ucp.example/spec"},
	}))), "/.well-known/ucp")
	checkEq(t, fmt.Sprint(full["capabilities"], full["endpoints"], full["specs"], full["services"]), "[map[name:checkout]] [map[url:/pay]] [https://ucp.example/spec] []")
	bare := getOKJSON(t, startedApp(t, NewApp(WithUCP(UCPConfig{ProtocolVersion: "0.1"}))), "/.well-known/ucp")
	for _, absent := range []string{"capabilities", "endpoints", "specs"} {
		_, has := bare[absent]
		checkFalse(t, has, "an unset UCP section was served: "+absent)
	}
}

func TestACP_ServesDiscovery(t *testing.T) {
	a := startedApp(t, NewApp(WithACP(ACPConfig{ProtocolVersion: "0.1", APIBaseURL: "https://shop.test/api", Transports: []string{"https"}, CapabilitiesServices: []map[string]any{{"name": "catalog"}}})))
	body := getOK(t, a, "/.well-known/acp.json").Body.String()
	for _, want := range []string{`"protocol"`, `"acp"`, "https://shop.test/api", `"services"`, "catalog"} {
		checkContains(t, body, want)
	}
}

// AgentRateLimitKey: a verified agent is its own bucket, an unverified caller is its IP.
func TestAgentRateLimitKeySplitsAgentFromIP(t *testing.T) {
	key := AgentRateLimitKey()
	r := httptest.NewRequest(http.MethodGet, "/api/feed", nil)
	r.RemoteAddr = "198.51.100.7:9"
	r.Header.Set("X-Forwarded-For", "10.0.0.1")
	wantEq(t, key(r), "198.51.100.7")
	wantEq(t, key(r.WithContext(webbotauth.WithAgent(r.Context(), &webbotauth.Agent{URL: "https://crawler.example/.well-known/http-message-signatures-directory"}))), "agent:https://crawler.example/.well-known/http-message-signatures-directory")
	wantEq(t, key(r.WithContext(clientip.WithTrusted(r.Context(), clientip.ParseProxies([]string{"198.51.100.7"})))), "10.0.0.1")
}

// A peer outside AppConfig.TrustedProxies sending X-Forwarded-For is keyed by its own address.
func TestAgentRateLimitKeyIgnoresUntrustedXFF(t *testing.T) {
	app := NewApp(WithoutDefaultMiddleware(), WithConfig(AppConfig{TrustedProxies: []string{"10.0.0.0/8"}}))
	var got []string
	app.Router().Get("/k", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = append(got, AgentRateLimitKey()(r)) }))
	for _, peer := range []string{"203.0.113.5:1", "10.1.2.3:1"} {
		serveReq(t, app.Router(), http.MethodGet, "/k", nil, withHeader("X-Forwarded-For", "1.2.3.4"), func(r *http.Request) { r.RemoteAddr = peer })
	}
	wantTruef(t, slices.Equal(got, []string{"203.0.113.5", "1.2.3.4"}), "keys = %q", got)
}

func TestLLMsLinksMountedManifest(t *testing.T) {
	for _, tc := range []struct {
		name      string
		automatic bool
	}{{"manual", false}, {"automatic", true}} {
		t.Run(tc.name, func(t *testing.T) {
			host := uihost.New(app.NewApp("manifest"), uihost.WithAgentReady(uihost.AgentReadyConfig{Title: "Manifest", AgentCard: &uihost.AgentCardConfig{Name: "Manifest", MCPEndpoint: "/mcp"}}))
			opts := []AppOption{WithConfig(AppConfig{Name: "manifest"}), WithSecret("manifest-test-secret-with-32-bytes")}
			if tc.automatic {
				opts = append(opts, WithMCP())
			}
			a := NewUIHostApp(host, opts...)
			if !tc.automatic {
				a.Router().Get("/mcp", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
			}
			started := startedApp(t, a)
			body := serveReq(t, started.router, http.MethodGet, "/llms.txt", nil).Body.String()
			wantContains(t, body, "[MCP endpoint](/mcp)")
			linked := strings.Contains(body, "[MCP manifest]")
			mounted := serveReq(t, started.router, http.MethodGet, "/.well-known/mcp.json", nil).Code == http.StatusOK
			checkFalsef(t, linked != mounted || mounted != tc.automatic, "manifest linked=%t mounted=%t automatic=%t", linked, mounted, tc.automatic)
		})
	}
}

type isAgenticScreen struct{}

func (isAgenticScreen) Load(context.Context) error { return nil }
func (isAgenticScreen) Render() render.HTML {
	return render.HTML("<html><head><title>Home</title></head><body><h1>Home</h1><h2>What it does</h2><p>Generates barcodes.</p></body></html>")
}
func (s isAgenticScreen) RenderCtx(context.Context) render.HTML { return s.Render() }

type scorecardCheck struct {
	name string
	pass bool
}

func reportScorecard(t *testing.T, label string, checks []scorecardCheck) int {
	t.Helper()
	passed := 0
	for _, c := range checks {
		if c.pass {
			passed++
		} else {
			t.Errorf("FAIL: %s", c.name)
		}
	}
	t.Logf("%s: %d/%d passed", label, passed, len(checks))
	return passed
}

func isOpenAPISelfDescribing(r *httptest.ResponseRecorder) bool {
	if r.Code != http.StatusOK || !strings.Contains(r.Header().Get("Content-Type"), "json") {
		return false
	}
	var spec struct {
		Paths map[string]map[string]struct {
			OperationID string         `json:"operationId"`
			Description string         `json:"description"`
			Summary     string         `json:"summary"`
			Responses   map[string]any `json:"responses"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(r.Body.Bytes(), &spec); err != nil || len(spec.Paths) == 0 {
		return false
	}
	seen := map[string]bool{}
	for _, ops := range spec.Paths {
		for _, op := range ops {
			if op.OperationID == "" || seen[op.OperationID] || (op.Description == "" && op.Summary == "") || len(op.Responses) == 0 {
				return false
			}
			seen[op.OperationID] = true
		}
	}
	return true
}

func recMatch(r *httptest.ResponseRecorder, code int, ctSub string, bodySubs ...string) bool {
	if r.Code != code || !strings.Contains(r.Header().Get("Content-Type"), ctSub) {
		return false
	}
	body := r.Body.String()
	for _, sub := range bodySubs {
		if !strings.Contains(body, sub) {
			return false
		}
	}
	return true
}

func hostGetter(t *testing.T, a *App, host string) func(path, accept string) *httptest.ResponseRecorder {
	return func(path, accept string) *httptest.ResponseRecorder {
		opts := []reqOpt{withHost(host)}
		if accept != "" {
			opts = append(opts, withHeader("Accept", accept))
		}
		return serveReq(t, a.router, http.MethodGet, path, nil, opts...)
	}
}

// TestAgentReady_IsAgentic replicates the framework-reproducible checks of the is-agentic.com scanner.
func TestAgentReady_IsAgentic(t *testing.T) {
	botsOn, mdNeg := true, true
	coreApp := app.NewApp("isagentic")
	coreApp.RegisterScreen(app.NewScreen("/", &isAgenticScreen{}).WithTitle("Home"), nil)
	host := uihost.New(coreApp,
		uihost.WithSitemap(uihost.SitemapConfig{BaseURL: "https://isagentic.test"}),
		uihost.WithRobots(uihost.RobotsConfig{}),
		uihost.WithPublicLLMMD(),
		uihost.WithOrganization(uihost.OrganizationConfig{
			Name: "IsAgentic Test Co", URL: "https://isagentic.test", Email: "hello@isagentic.test", ContactType: "customer support",
			Address: uihost.PostalAddress{Street: "1 Test Way", Locality: "Testville", Region: "TS", PostalCode: "00001", Country: "US"},
		}),
		uihost.WithAgentReady(uihost.AgentReadyConfig{
			Title: "IsAgentic", Summary: "Scorecard test app for the is-agentic checks.",
			AllowAIBots: &botsOn, ContentNegotiation: &mdNeg, OpenAPIEndpoint: "/openapi.json",
			WhenToUse: "Reach for this service when you need barcodes generated or decoded programmatically.",
			CLI:       &uihost.CLIToolConfig{Name: "isagentic", Install: "npm install -g @isagentic/cli", Docs: "/docs/cli"},
			AgentCard: &uihost.AgentCardConfig{Name: "IsAgentic", MCPEndpoint: "/mcp"},
		}),
	)
	fwApp := NewUIHostApp(host, WithConfig(AppConfig{Name: "isagentic"}), WithMCP(), WithPublicOpenAPI(), WithDB(bannerTestDB(t)))
	fwApp.Entity("posts", postsTitleCfg())
	get := hostGetter(t, startedApp(t, fwApp), "isagentic.test")
	json404, md404 := get("/definitely-not-here", "application/json"), get("/definitely-not-here", "text/markdown")
	hostile404 := get("/<script>alert(1)</script>", "text/markdown")
	mdHome, htmlHome := get("/", "text/markdown"), get("/", "")
	llms := get("/llms.txt", "").Body.String()
	reportScorecard(t, "is-agentic scorecard", []scorecardCheck{
		{"openapi-spec-self-describing", isOpenAPISelfDescribing(get("/openapi.json", "application/json"))},
		{"json-404-problem", recMatch(json404, http.StatusNotFound, "json", "404")},
		{"markdown-404-recovery", recMatch(md404, http.StatusNotFound, "text/markdown", "](/")},
		{"markdown-404-no-reflection", hostile404.Code == http.StatusNotFound && !strings.Contains(hostile404.Body.String(), "<script>")},
		{"vary-accept-on-negotiated-page", varyTokens(mdHome.Header())["accept"] && varyTokens(htmlHome.Header())["accept"]},
		{"vary-accept-on-negotiated-404", varyTokens(md404.Header())["accept"] && varyTokens(json404.Header())["accept"]},
		{"llms-when-to-use", strings.Contains(llms, "## When to use") && strings.Contains(llms, "Reach for this service")},
		{"llms-cli-section", strings.Contains(llms, "npm install -g @isagentic/cli")},
		{"llms-links-api-and-mcp", strings.Contains(llms, "/openapi.json") && strings.Contains(llms, "/mcp")},
		{"mcp-manifest", recMatch(get("/.well-known/mcp.json", ""), http.StatusOK, "json", "/mcp", "streamable")},
		{"api-json-error", recMatch(get("/api/definitely/not/routed", "application/json"), http.StatusNotFound, "application/problem+json", `"status":404`)},
		{"api-record-miss-json", recMatch(get("/api/posts/does-not-exist", "application/json"), http.StatusNotFound, "json")},
		{"q0-exclusion-falls-back-to-html", recMatch(get("/definitely-not-here", "application/problem+json;q=0, text/markdown;q=0, text/html"), http.StatusNotFound, "text/html")},
		{"org-jsonld", recMatch(htmlHome, http.StatusOK, "", "application/ld+json", `"Organization"`, `"contactPoint"`, `"PostalAddress"`)},
	})
}

func TestAgentReady_Scorecard_AllElevenPass(t *testing.T) {
	botsOn, mdNeg := true, true
	coreApp := app.NewApp("scorecard")
	coreApp.RegisterScreen(app.NewScreen("/", &isAgenticScreen{}).WithTitle("Home"), nil)
	host := uihost.New(coreApp,
		uihost.WithSitemap(uihost.SitemapConfig{BaseURL: "https://scorecard.test"}),
		uihost.WithRobots(uihost.RobotsConfig{}),
		uihost.WithPublicLLMMD(),
		uihost.WithAgentReady(uihost.AgentReadyConfig{
			Title: "Scorecard", Summary: "Scorecard test app.", AllowAIBots: &botsOn,
			ContentSignals: "ai-train=no, search=yes, ai-input=yes", ContentNegotiation: &mdNeg,
			AgentCard: &uihost.AgentCardConfig{Name: "Scorecard", MCPEndpoint: "/mcp"},
		}),
	)
	fwApp := NewUIHostApp(host, WithConfig(AppConfig{Name: "scorecard"}), WithMCP(),
		WithOAuthProtectedResource(OAuthProtectedResourceConfig{Resource: "https://scorecard.test"}),
		WithOAuthAuthorizationServer(OAuthAuthorizationServerConfig{Issuer: "https://scorecard.test"}),
	)
	fwApp.Entity("posts", postsTitleCfg())
	get := hostGetter(t, startedApp(t, fwApp), "scorecard.test")
	robots := get("/robots.txt", "")
	robotsBody := robots.Body.String()
	passed := reportScorecard(t, "agent-ready scorecard", []scorecardCheck{
		{"robots-txt", recMatch(robots, http.StatusOK, "text/plain", "User-agent:")},
		{"sitemap", recMatch(get("/sitemap.xml", ""), http.StatusOK, "xml")},
		{"link-headers", get("/", "").Header().Get("Link") != ""},
		{"markdown-negotiation", recMatch(get("/", "text/markdown"), http.StatusOK, "text/markdown")},
		{"ai-bot-rules", regexp.MustCompile(`(?i)gptbot|claude-web|anthropic-ai|google-extended|perplexitybot|ccbot|bytespider`).MatchString(robotsBody)},
		{"content-signals", regexp.MustCompile(`(?im)^content-signal:`).MatchString(robotsBody)},
		{"api-catalog", get("/.well-known/api-catalog", "").Code == http.StatusOK},
		{"oauth-protected-resource", get("/.well-known/oauth-protected-resource", "").Code == http.StatusOK},
		{"mcp-server-card", get("/.well-known/mcp/server-card.json", "").Code == http.StatusOK},
		{"agent-skills-index", get("/.well-known/agent-skills/index.json", "").Code == http.StatusOK},
		{"oauth-authorization-server", get("/.well-known/oauth-authorization-server", "").Code == http.StatusOK},
	})
	checkEq(t, passed, 11)
}

func TestAuthMD_ServesMarkdown(t *testing.T) {
	a := startedApp(t, NewApp(WithAuthMD(AuthMDConfig{Markdown: "# Agent auth\n\nRegister at /agent/register."})))
	rec := getOK(t, a, "/auth.md")
	checkContains(t, rec.Header().Get("Content-Type"), "text/markdown")
	checkContains(t, rec.Body.String(), "# Agent auth")
}

func TestAuthMD_NotConfigured404(t *testing.T) {
	expectDefaultApp404(t, "/auth.md", "want 404 without WithAuthMD,")
}

func TestAuthMD_AgentAuthMergedIntoAS(t *testing.T) {
	a := startedApp(t, NewApp(
		WithOAuthAuthorizationServer(OAuthAuthorizationServerConfig{Issuer: "https://ex.test"}),
		WithAuthMD(AuthMDConfig{Markdown: "# auth", AgentAuth: &AgentAuthBlock{IdentityEndpoint: "https://ex.test/agent/identity", ClaimEndpoint: "https://ex.test/agent/identity/claim"}}),
	))
	body := getOK(t, a, "/.well-known/oauth-authorization-server", withHost("ex.test")).Body.String()
	for _, want := range []string{`"agent_auth"`, `"identity_endpoint"`, "https://ex.test/agent/identity", `"identity_types_supported"`, "anonymous", `"skill"`} {
		checkContains(t, body, want)
	}
}

// TestContractToolsRegisterWithIntrospection guards the wiring.
func TestContractToolsRegisterWithIntrospection(t *testing.T) {
	app := NewApp(WithConfig(AppConfig{Name: "contracts-mcp"}), WithMCP(), WithMCPIntrospection())
	mustInit(t, app)
	wantErr(t, app.registerContractTools(), "contract tools were not registered during init")
}

func TestContractsExplainToolReturnsTheWholeRule(t *testing.T) {
	out, err := NewApp(WithConfig(AppConfig{Name: "contracts-explain"})).toolContractsExplain(t.Context(), map[string]any{"rule": "routing/colon-path-parameter"})
	must(t, err)
	view, ok := out.(contractRuleView)
	wantTruef(t, ok, "unexpected type %T", out)
	checkEq(t, view.ID, contracts.RuleColonPathParam)
	for name, val := range map[string]string{"Why": view.Why, "Fix": view.Fix, "DocCommand": view.DocCommand, "Suppress": view.Suppress} {
		checkFalsef(t, val == "", "%s is empty", name)
	}
	checkTrue(t, len(view.Examples) > 0, "no example pair returned")
}

func TestContractsExplainToolRejectsUnknownRule(t *testing.T) {
	app := NewApp(WithConfig(AppConfig{Name: "contracts-explain-bad"}))
	wantErr(t, err2(app.toolContractsExplain(t.Context(), map[string]any{"rule": "GOFASTR9999"})), "unknown rule accepted")
	_, err := app.toolContractsExplain(t.Context(), map[string]any{"rule": "colon-path"})
	wantErrContains(t, err, "did you mean")
	checkErrContains(t, err, contracts.RuleColonPathParam)
}

func TestContractsListFiltersByCapability(t *testing.T) {
	out, err := NewApp(WithConfig(AppConfig{Name: "contracts-list"})).toolContractsList(t.Context(), map[string]any{"capability": "routing"})
	must(t, err)
	rules := out.(map[string]any)["rules"].([]contractRuleView)
	wantTrue(t, len(rules) > 0, "no routing rules returned")
	for _, r := range rules {
		checkEq(t, r.Capability, string(contracts.CapRouting), r.ID)
		checkEq(t, r.Why, "", r.ID)
	}
}

func TestContractsCapabilitiesToolSummarises(t *testing.T) {
	out, err := NewApp(WithConfig(AppConfig{Name: "contracts-caps"})).toolContractsCapabilities(t.Context(), nil)
	must(t, err)
	doc := unmarshalJSON[struct {
		Verify       string `json:"verify"`
		Capabilities []struct {
			Name                           string `json:"name"`
			Rules, Errors, Warnings, Infos int
		} `json:"capabilities"`
	}](t, mustMarshalJSON(t, out))
	checkFalse(t, doc.Verify == "", "missing verify command")
	wantTrue(t, len(doc.Capabilities) > 0, "no capabilities returned")
	total, prev := 0, -1
	for _, c := range doc.Capabilities {
		checkTruef(t, c.Rules > 0, "%s has 0 rules", c.Name)
		checkEq(t, c.Errors+c.Warnings+c.Infos, c.Rules, c.Name)
		order := contracts.Capability(c.Name).Order()
		checkTruef(t, order > prev, "%s out of report order", c.Name)
		prev = order
		total += c.Rules
	}
	checkEq(t, total, len(contracts.AllRules()))
}

func TestContractsListWithoutFilterReturnsEverything(t *testing.T) {
	out, err := NewApp(WithConfig(AppConfig{Name: "contracts-list-all"})).toolContractsList(t.Context(), map[string]any{})
	must(t, err)
	m := out.(map[string]any)
	checkAnyEq(t, m["count"], len(contracts.AllRules()))
	note, _ := m["note"].(string)
	checkFalse(t, note == "", "missing default posture note")
}

func TestContractsListRejectsAnUnknownCapability(t *testing.T) {
	wantErr(t, err2(NewApp(WithConfig(AppConfig{Name: "contracts-list-bad"})).toolContractsList(t.Context(), map[string]any{"capability": "nonsense"})), "unknown capability accepted")
}

func TestContractsExplainRequiresARule(t *testing.T) {
	app := NewApp(WithConfig(AppConfig{Name: "contracts-explain-empty"}))
	wantErr(t, err2(app.toolContractsExplain(t.Context(), map[string]any{})), "missing rule accepted")
	wantErr(t, err2(app.toolContractsExplain(t.Context(), map[string]any{"rule": "   "})), "blank rule accepted")
}

func TestEntityMCPToolsCRUDLifecycle(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		createPostsTable(t, db)
		app := NewApp(WithDB(db))
		app.Entity("posts", entity.EntityConfig{Table: "posts", Fields: []schema.Field{{Name: "title", Type: schema.String, Required: true}, {Name: "body", Type: schema.Text}, {Name: "status", Type: schema.String}}, Exposure: &entity.ExposureConfig{MCP: true}})
		created := callMCPTool(t, app.MCP, "posts_create", map[string]any{"title": "Hello MCP", "body": "Created through a tool", "status": "draft"}).(map[string]any)
		id, _ := created["id"].(string)
		wantFalse(t, id == "", "create missing id")
		wantAnyEq(t, callMCPTool(t, app.MCP, "posts_get", map[string]any{"id": id}).(map[string]any)["title"], "Hello MCP")
		wantAnyEq(t, callMCPTool(t, app.MCP, "posts_update", map[string]any{"id": id, "title": "Hello MCP", "status": "published"}).(map[string]any)["status"], "published")
		wantEq(t, len(callMCPTool(t, app.MCP, "posts_list", map[string]any{"limit": 10}).(map[string]any)["data"].([]any)), 1)
		wantAnyEq(t, callMCPTool(t, app.MCP, "posts_delete", map[string]any{"id": id}).(map[string]any)["deleted"], true)
	})
}

func TestCustomEndpointHTTPAndMCPRegistration(t *testing.T) {
	app := NewApp()
	app.Entity("posts", entity.EntityConfig{Fields: []schema.Field{{Name: "title", Type: schema.String}}, Exposure: &entity.ExposureConfig{CRUD: new(false)}, Endpoints: []entity.Endpoint{{
		Method: http.MethodPost, Path: "{id}/publish", Name: "posts_publish", Description: "Publish a post", MCP: true,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(r.PathValue("id") + ":published")) }),
		MCPHandler: func(_ context.Context, p map[string]any) (any, error) {
			return map[string]any{"id": p["id"], "status": "published"}, nil
		},
	}}})
	harnessAs(t, app, "u1").Request(http.MethodPost, "/posts/post-1/publish", nil).Execute().AssertStatus(t, http.StatusOK).AssertBodyContains(t, "post-1:published")
	wantAnyEq(t, callMCPTool(t, app.MCP, "posts_publish", map[string]any{"id": "post-1"}).(map[string]any)["status"], "published")
}

// callMCPTool dispatches a tool call with an authenticated caller in context.
func callMCPTool(t *testing.T, server *mcp.Server, name string, params map[string]any) any {
	t.Helper()
	ctx := handler.SetUser(context.Background(), struct{ ID string }{ID: "u1"})
	resp := server.HandleRequest(ctx, mcp.Request{JSONRPC: "2.0", ID: 1, Method: "tools/call", Params: mustMarshalJSON(t, map[string]any{"name": name, "arguments": params})})
	wantTruef(t, resp.Error == nil, "MCP tool %s failed: %v", name, resp.Error)
	result := unmarshalJSON[struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}](t, mustMarshalJSON(t, resp.Result))
	return unmarshalJSON[any](t, []byte(result.Content[0].Text))
}

func openMemDB(t *testing.T) *sql.DB { t.Helper(); return sqltest.OpenMemory(t) }

// GroupEntity sets BasePath so grouped MCP tools dispatch to the mounted group path.
func TestGroupEntityMCPToolsReachGroupedRoutes(t *testing.T) {
	db := openMemDB(t)
	app := NewApp(WithDB(db))
	app.GroupEntity(app.Group("/api"), "widgets", entity.EntityConfig{Exposure: &entity.ExposureConfig{MCP: true, Public: true}, Fields: []schema.Field{{Name: "name", Type: schema.String}}})
	mustAutoMigrate(t, db, app)
	mustf(t, err2(app.MCP.CallTool(context.Background(), "widgets_list", map[string]any{})), "widgets_list")
}

// Nested groups must dispatch using the full composed prefix.
func TestNestedGroupEntityMCPToolsReachRoutes(t *testing.T) {
	db := openMemDB(t)
	app := NewApp(WithDB(db))
	app.GroupEntity(app.Group("/api").Group("/v2"), "gadgets", entity.EntityConfig{Exposure: &entity.ExposureConfig{MCP: true, Public: true}, Fields: []schema.Field{{Name: "name", Type: schema.String}}})
	mustAutoMigrate(t, db, app)
	mustf(t, err2(app.MCP.CallTool(context.Background(), "gadgets_list", map[string]any{})), "gadgets_list")
}

func TestGroupClaimsQueuedEndpoints(t *testing.T) {
	app := NewApp()
	queued := entity.Endpoint{Method: "POST", Path: "{id}/revoke", Public: true, Handler: http.HandlerFunc(noContent)}
	app.EntityEndpoints("licenses", queued)
	cfg := entity.EntityConfig{Fields: []schema.Field{{Name: "name", Type: schema.String}}, Endpoints: []entity.Endpoint{{Method: "POST", Path: "{id}/renew", Public: true, Handler: http.HandlerFunc(noContent)}}}
	app.GroupEntity(app.Group("/v1"), "licenses", cfg)
	for _, action := range []string{"revoke", "renew"} {
		checkStatus(t, serveReq(t, app.Router(), "POST", "/v1/licenses/abc/"+action, nil), http.StatusNoContent)
	}
	must(t, app.checkQueuedEndpointsClaimed())
	wantEq(t, len(cfg.Endpoints), 1)
}

func TestGroupRefusalKeepsEndpointQueue(t *testing.T) {
	app := NewApp()
	g := app.Group("/v1")
	ep := entity.Endpoint{Method: "POST", Path: "{id}/revoke", Public: true, Handler: http.HandlerFunc(noContent)}
	app.EntityEndpoints("licenses", ep)
	mustPanic(t, func() { app.GroupEntity(g, "licenses", entity.EntityConfig{Endpoints: []entity.Endpoint{ep}}) })
	wantFalse(t, len(app.pendingEndpoints["licenses"]) != 1 || len(app.Registry.All()) != 0 || app.checkQueuedEndpointsClaimed() == nil, "failed registration corrupted queue")
	app.GroupEntity(g, "licenses", entity.EntityConfig{})
	mustf(t, app.checkQueuedEndpointsClaimed(), "retry did not claim queued endpoints")
}

// One entity registered into two version groups gets the queued endpoints in both.
func TestEveryGroupGetsQueuedEndpoints(t *testing.T) {
	app := NewApp()
	app.EntityEndpoints("licenses", entity.Endpoint{Method: "POST", Path: "{id}/revoke", Public: true, Handler: http.HandlerFunc(noContent)})
	cfg := entity.EntityConfig{Fields: []schema.Field{{Name: "name", Type: schema.String}}}
	for _, p := range []string{"/v1", "/v2"} {
		app.GroupEntity(app.Group(p), "licenses", cfg)
		checkStatus(t, serveReq(t, app.Router(), "POST", p+"/licenses/abc/revoke", nil), http.StatusNoContent)
	}
	mustf(t, app.checkQueuedEndpointsClaimed(), "claimed queue reported unregistered")
}

func TestOAuthMetadataRefusesInvalidURLs(t *testing.T) {
	for _, res := range []string{"", "not-a-url", "/api", "http://api.example", "https:///api", "https://api.example/#fragment", "https://api.example/#", "https://user@api.example"} {
		t.Run("resource/"+res, func(t *testing.T) {
			err := NewApp(WithOAuthProtectedResource(OAuthProtectedResourceConfig{Resource: res})).Start("not-an-address")
			wantErrContains(t, err, "OAuth protected resource")
			wantErrContains(t, err, "Resource")
		})
	}
	for _, iss := range []string{"", "issuer", "http://auth.example", "https:///issuer", "https://auth.example/#fragment", "https://auth.example/?query", "https://auth.example/?", "https://user@auth.example"} {
		t.Run("issuer/"+iss, func(t *testing.T) {
			err := NewApp(WithOAuthProtectedResource(OAuthProtectedResourceConfig{Resource: "https://api.example/v1?audience=app", AuthorizationServers: []string{iss}})).Start("not-an-address")
			wantErrContains(t, err, "AuthorizationServers[0]")
		})
	}
}

func TestOAuthMetadataAllowsResourceQuery(t *testing.T) {
	err := NewApp(WithOAuthProtectedResource(OAuthProtectedResourceConfig{Resource: "https://api.example/v1?audience=app", AuthorizationServers: []string{"https://auth.example/issuer"}})).Start("not-an-address")
	wantErr(t, err, "expected address validation error")
	wantNotContains(t, err.Error(), "OAuth protected resource")
}

// TestOAuthProtectedResource_OptionalFields pins every optional RFC 9728 metadata field.
func TestOAuthProtectedResource_OptionalFields(t *testing.T) {
	cfg := OAuthProtectedResourceConfig{
		Resource: "https://api.example.test", AuthorizationServers: []string{"https://auth.example.test"},
		ScopesSupported: []string{"read", "write"}, BearerMethodsSupported: []string{"header", "body"},
		JWKSURI: "https://api.example.test/.well-known/jwks.json", ResourceName: "Example API",
		ResourceDocumentation: "https://api.example.test/docs", ResourcePolicyURI: "https://api.example.test/privacy",
		ResourceTOSURI: "https://api.example.test/tos",
	}
	doc := getOKJSON(t, startedApp(t, NewApp(WithOAuthProtectedResource(cfg))), "/.well-known/oauth-protected-resource")
	for k, want := range map[string]string{
		"resource": cfg.Resource, "jwks_uri": cfg.JWKSURI, "resource_name": cfg.ResourceName,
		"resource_documentation": cfg.ResourceDocumentation, "resource_policy_uri": cfg.ResourcePolicyURI, "resource_tos_uri": cfg.ResourceTOSURI,
	} {
		checkAnyEq(t, doc[k], want)
	}
	for k, want := range map[string][]string{
		"authorization_servers": cfg.AuthorizationServers, "scopes_supported": cfg.ScopesSupported, "bearer_methods_supported": cfg.BearerMethodsSupported,
	} {
		got, _ := doc[k].([]any)
		var strs []string
		for _, v := range got {
			s, _ := v.(string)
			strs = append(strs, s)
		}
		checkTruef(t, slices.Equal(strs, want), "%s = %v, want %v", k, strs, want)
	}
}

// TestOAuthProtectedResource_BearerDefaultsToHeader pins the RFC 6750 default and omitted optional fields.
func TestOAuthProtectedResource_BearerDefaultsToHeader(t *testing.T) {
	doc := getOKJSON(t, startedApp(t, NewApp(WithOAuthProtectedResource(OAuthProtectedResourceConfig{Resource: "https://api.example.test"}))), "/.well-known/oauth-protected-resource")
	got, _ := doc["bearer_methods_supported"].([]any)
	checkFalsef(t, len(got) != 1 || got[0] != "header", "bearer_methods_supported = %v", got)
	for _, key := range []string{"jwks_uri", "resource_name", "resource_documentation", "resource_policy_uri", "resource_tos_uri", "authorization_servers", "scopes_supported"} {
		checkNoMapKey(t, doc, key)
	}
}

// TestOAuthProtectedResourceServesThePathInsertedURL verifies RFC 9728 §3.1 path-inserted URLs.
func TestOAuthProtectedResourceServesThePathInsertedURL(t *testing.T) {
	a := startedApp(t, NewApp(WithOAuthProtectedResource(OAuthProtectedResourceConfig{Resource: "https://api.example.com/mcp", AuthorizationServers: []string{"https://auth.example.com"}})))
	for _, p := range []string{"/.well-known/oauth-protected-resource/mcp", "/.well-known/oauth-protected-resource"} {
		wantAnyEq(t, getOKJSON(t, a, p)["resource"], "https://api.example.com/mcp")
	}
}

// TestOAuthResourceMetadataPathsRefuseNonLiteralPaths: only literal router paths get a dedicated route.
func TestOAuthResourceMetadataPathsRefuseNonLiteralPaths(t *testing.T) {
	for res, want := range map[string]int{
		"https://api.example.com": 1, "https://api.example.com/": 1, "https://api.example.com/mcp/": 2,
		"https://api.example.com/v1/mcp": 2, "https://api.example.com/{id}": 1, "https://api.example.com/a/../b": 1,
		"https://api.example.com/a%2Fb": 1, "https://api.example.com/a b": 1, "https://api.example.com//double": 1,
		"https://api.example.com/a:b": 1, "https://api.example.com/%zz": 1,
	} {
		checkEq(t, len((&OAuthProtectedResourceConfig{Resource: res}).metadataPaths()), want, res)
	}
}

func TestOAuthProtectedResource_Handler(t *testing.T) {
	app := NewApp(WithOAuthProtectedResource(OAuthProtectedResourceConfig{Resource: "https://api.example", AuthorizationServers: []string{"https://auth.example"}, ScopesSupported: []string{"read", "write"}, ResourceName: "Example API"}))
	rec := httptest.NewRecorder()
	app.handleOAuthProtectedResource(rec, httptest.NewRequest(http.MethodGet, "/.well-known/oauth-protected-resource", nil))
	wantStatus(t, rec, http.StatusOK)
	checkContains(t, rec.Header().Get("Content-Type"), "application/json")
	doc := decodeJSON[map[string]any](t, rec)
	checkAnyEq(t, doc["resource"], "https://api.example")
	checkAnyEq(t, doc["resource_name"], "Example API")
	m, _ := doc["bearer_methods_supported"].([]any)
	checkFalsef(t, len(m) != 1 || m[0] != "header", "bearer_methods_supported = %v", m)
	as, _ := doc["authorization_servers"].([]any)
	checkFalsef(t, len(as) != 1 || as[0] != "https://auth.example", "authorization_servers = %v", as)
}

func TestOAuthProtectedResource_NotConfigured404(t *testing.T) {
	rec := httptest.NewRecorder()
	NewApp().handleOAuthProtectedResource(rec, httptest.NewRequest(http.MethodGet, "/.well-known/oauth-protected-resource", nil))
	checkStatus(t, rec, http.StatusNotFound)
}

func TestOAuthProtectedResource_RouteMounted(t *testing.T) {
	doc := getOKJSON(t, startedApp(t, NewApp(WithOAuthProtectedResource(OAuthProtectedResourceConfig{Resource: "https://api.example"}))), "/.well-known/oauth-protected-resource")
	checkAnyEq(t, doc["resource"], "https://api.example")
}

func TestOAuthProtectedResource_NotMountedByDefault(t *testing.T) {
	expectDefaultApp404(t, "/.well-known/oauth-protected-resource", "without the option, route should be absent (404);")
}

const pinnedJWKSBody = "{\n  \"keys\": [\n    {\n      \"kid\": \"bot-1\",\n      \"kty\": \"OKP\",\n      \"use\": \"sig\"\n    }\n  ]\n}"

// TestWebBotAuth_PublishingBytesPinnedWhenVerifyUnset pins the exact JWKS directory bytes.
func TestWebBotAuth_PublishingBytesPinnedWhenVerifyUnset(t *testing.T) {
	a := startedApp(t, NewApp(WithWebBotAuth(WebBotAuthConfig{Keys: []map[string]any{{"kty": "OKP", "kid": "bot-1", "use": "sig"}}})))
	rec := getOK(t, a, "/.well-known/http-message-signatures-directory")
	checkEq(t, strings.TrimRight(rec.Body.String(), "\n"), pinnedJWKSBody)
	checkEq(t, rec.Header().Get("Content-Type"), "application/json; charset=utf-8")
}

// TestWebBotAuth_PublishingBytesIdenticalWithVerifySet: enabling verification keeps the document identical.
func TestWebBotAuth_PublishingBytesIdenticalWithVerifySet(t *testing.T) {
	a := startedApp(t, NewApp(WithWebBotAuth(WebBotAuthConfig{Keys: []map[string]any{{"kty": "OKP", "kid": "bot-1", "use": "sig"}}, Verify: &WebBotAuthVerifyConfig{}})))
	checkEq(t, strings.TrimRight(getOK(t, a, "/.well-known/http-message-signatures-directory").Body.String(), "\n"), pinnedJWKSBody)
}

// TestWebBotAuth_VerifyNilAddsNothing: without Verify, requests pass through untouched.
func TestWebBotAuth_VerifyNilAddsNothing(t *testing.T) {
	a := startedApp(t, NewApp(WithWebBotAuth(WebBotAuthConfig{Keys: []map[string]any{{"kty": "OKP"}}})))
	a.router.Get("/probe", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		checkTrue(t, VerifiedAgent(r.Context()) == nil, "VerifiedAgent non-nil without Verify")
		w.WriteHeader(http.StatusOK)
	}))
	wantStatus(t, serveReq(t, a.router, http.MethodGet, "/probe", nil, withHeader("Signature-Input", `sig1=("@authority");tag="web-bot-auth"`)), http.StatusOK)
}

// TestWebBotAuth_ObserveModePassesThrough: observe mode serves unsigned traffic.
func TestWebBotAuth_ObserveModePassesThrough(t *testing.T) {
	a := startedApp(t, NewApp(WithWebBotAuth(WebBotAuthConfig{Keys: []map[string]any{{"kty": "OKP"}}, Verify: &WebBotAuthVerifyConfig{}})))
	a.router.Get("/probe", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		checkTrue(t, VerifiedAgent(r.Context()) == nil, "unsigned request annotated as verified")
		w.WriteHeader(http.StatusOK)
	}))
	wantStatus(t, serveReq(t, a.router, http.MethodGet, "/probe", nil), http.StatusOK)
}

// TestWebBotAuth_RequireModeBlocksUnsigned: require mode 403s unsigned traffic with Accept-Signature.
func TestWebBotAuth_RequireModeBlocksUnsigned(t *testing.T) {
	a := startedApp(t, NewApp(WithWebBotAuth(WebBotAuthConfig{Keys: []map[string]any{{"kty": "OKP"}}, Verify: &WebBotAuthVerifyConfig{Require: true}})))
	a.router.Get("/probe", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("require mode served unsigned traffic") }))
	rec := serveReq(t, a.router, http.MethodGet, "/probe", nil)
	wantStatus(t, rec, http.StatusForbidden)
	checkFalse(t, rec.Header().Get("Accept-Signature") == "", "403 carries no Accept-Signature")
}

func TestVerifiedAgent_PlainContext(t *testing.T) {
	checkTrue(t, VerifiedAgent(context.Background()) == nil, "plain context VerifiedAgent must be nil")
}

// WebBotAuthVerifyConfig.MaxValidity reaches the verifier, and zero keeps the default.
func TestWebBotAuth_MaxValidityWired(t *testing.T) {
	for _, tc := range []struct{ cfg, want time.Duration }{{0, webbotauth.DefaultMaxValidity}, {time.Minute, time.Minute}} {
		a := startedApp(t, NewApp(WithWebBotAuth(WebBotAuthConfig{Verify: &WebBotAuthVerifyConfig{MaxValidity: tc.cfg}})))
		checkEq(t, a.webBotAuthVerifier.MaxValidity(), tc.want)
	}
}

// Well-known base URLs come from AppConfig.BaseURL when set, and X-Forwarded-Proto only from TrustedProxies.
func TestWellKnownBaseNotSpoofable(t *testing.T) {
	cardURL := func(t *testing.T, cfg AppConfig, host, proto, remote string) string {
		t.Helper()
		fw := NewApp(WithMCP(), WithConfig(cfg))
		fw.Entity("posts", postsTitleCfg())
		opts := []reqOpt{withHost(host), func(r *http.Request) { r.RemoteAddr = remote }}
		if proto != "" {
			opts = append(opts, withHeader("X-Forwarded-Proto", proto))
		}
		card := decodeJSON[struct {
			Remotes []struct {
				URL string `json:"url"`
			} `json:"remotes"`
		}](t, getOK(t, startedApp(t, fw), "/.well-known/mcp/server-card.json", opts...))
		wantTrue(t, len(card.Remotes) > 0, "card has no remotes")
		return card.Remotes[0].URL
	}
	t.Run("configured base wins over Host and proto", func(t *testing.T) {
		got := cardURL(t, AppConfig{BaseURL: "https://app.example.com"}, "evil.example", "http", "203.0.113.9:4444")
		checkTruef(t, strings.HasPrefix(got, "https://app.example.com/"), "spoofed Host/proto: %q", got)
	})
	t.Run("forwarded proto ignored from an untrusted peer", func(t *testing.T) {
		got := cardURL(t, AppConfig{TrustedProxies: []string{"10.0.0.0/8"}}, "app.example.com", "https", "203.0.113.9:4444")
		checkFalsef(t, strings.HasPrefix(got, "https://"), "untrusted X-Forwarded-Proto: %q", got)
	})
	t.Run("forwarded proto honored from a trusted proxy", func(t *testing.T) {
		got := cardURL(t, AppConfig{TrustedProxies: []string{"10.0.0.0/8"}}, "app.example.com", "https", "10.1.2.3:4444")
		checkTruef(t, strings.HasPrefix(got, "https://"), "trusted X-Forwarded-Proto ignored: %q", got)
	})
}

// TestMCPServerCard_NameDerivedFromConfig pins reverse-DNS card naming and catalog displayName.
func TestMCPServerCard_NameDerivedFromConfig(t *testing.T) {
	const appName = "My Cool App_v2.io"
	a := startedApp(t, NewApp(WithConfig(AppConfig{Name: appName}), WithMCP()))
	checkAnyEq(t, getOKJSON(t, a, "/mcp/server-card")["name"], "io.gofastr/my-cool-app-v2-io")
	entries, _ := getOKJSON(t, a, "/.well-known/mcp/catalog.json")["entries"].([]any)
	wantTrue(t, len(entries) > 0, "catalog has no entries")
	first := entries[0].(map[string]any)
	checkAnyEq(t, first["displayName"], appName)
	checkAnyEq(t, first["identifier"], "urn:air:io.gofastr/my-cool-app-v2-io")
}

// TestMCPServerCard_NameFallsBackForAllInvalidChars pins fallback to "app" when all chars are stripped.
func TestMCPServerCard_NameFallsBackForAllInvalidChars(t *testing.T) {
	a := startedApp(t, NewApp(WithConfig(AppConfig{Name: "🎉✨"}), WithMCP()))
	checkAnyEq(t, getOKJSON(t, a, "/mcp/server-card")["name"], "io.gofastr/app")
}

// TestWellKnownCardVariesOnInputs: the MCP server card declares Vary on Host and X-Forwarded-Proto.
func TestWellKnownCardVariesOnInputs(t *testing.T) {
	a := startedApp(t, NewApp(WithMCP()))
	for _, path := range []string{"/.well-known/mcp/server-card.json", "/mcp/server-card"} {
		rec := getOK(t, a, path, withHost("cards.example"), withHeader("X-Forwarded-Proto", "https"))
		have := varyTokens(rec.Header())
		for _, want := range []string{"host", "x-forwarded-proto"} {
			checkTruef(t, have[want], "SECURITY: [wellknown] %s Vary missing %q (%q)", path, want, rec.Header().Values("Vary"))
		}
	}
}

// TestAgentSkillsIndexNoConfigMutation pins that serving /.well-known/agent-skills/index.json never mutates App config.
func TestAgentSkillsIndexNoConfigMutation(t *testing.T) {
	a := startedApp(t, NewApp(WithAgentSkills([]AgentSkillEntry{{Name: "a", URL: "https://ex.test/a.md"}, {Name: "b", URL: "https://ex.test/b.md"}, {Name: "c", URL: "https://ex.test/c.md"}})))
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			checkStatus(t, serveReq(t, a.router, http.MethodGet, "/.well-known/agent-skills/index.json", nil), http.StatusOK)
		})
	}
	wg.Wait()
	doc := decodeJSON[struct {
		Skills []AgentSkillEntry `json:"skills"`
	}](t, getOK(t, a, "/.well-known/agent-skills/index.json"))
	wantFalsef(t, len(doc.Skills) != 3 || doc.Skills[0].Type != "skill-md", "response skills = %+v", doc.Skills)
	wantEq(t, a.agentSkills[0].Type, "", "SECURITY: [agent-skills-mutation]")
}

// Property: every well-known discovery endpoint sets X-Content-Type-Options: nosniff even without DefaultMiddleware.
func TestWellKnownSetsNoSniff(t *testing.T) {
	fw := NewApp(
		WithoutDefaultMiddleware(), WithMCP(),
		WithAgentSkills([]AgentSkillEntry{{Name: "a", URL: "https://ex.test/a.md"}}),
		WithOAuthAuthorizationServer(OAuthAuthorizationServerConfig{Issuer: "https://auth.example"}),
		WithOAuthProtectedResource(OAuthProtectedResourceConfig{Resource: "https://ex.test/api"}),
		WithOpenAIAppsChallenge("tok-123"), WithAuthMD(AuthMDConfig{Markdown: "# Auth"}),
		WithWebBotAuth(WebBotAuthConfig{}), WithUCP(UCPConfig{}), WithACP(ACPConfig{}),
		WithARD(ARDConfig{RegistryPath: "/ard"}),
		WithDIDWeb(DIDWebConfig{Domain: "ex.test"}),
		WithAgentPlugin(AgentPluginConfig{Name: "test-plugin", Description: "Test plugin"}),
		WithRSL(RSLConfig{Contents: []RSLContent{{URL: "/", Licenses: []RSLLicense{{PermitsUsage: []string{"search"}}}}}}),
		WithNLWeb(NLWebConfig{Query: func(_ context.Context, _ NLWebRequest) ([]NLWebResult, error) { return nil, nil }}),
	)
	fw.Entity("posts", postsTitleCfg())
	a := startedApp(t, fw)
	for _, p := range []string{
		"/auth.md", "/.well-known/http-message-signatures-directory", "/.well-known/ucp", "/.well-known/acp.json",
		"/.well-known/api-catalog", "/.well-known/mcp/server-card.json", "/mcp/server-card", "/.well-known/mcp/catalog.json",
		"/.well-known/mcp.json", "/.well-known/agent-skills/index.json", "/.well-known/oauth-authorization-server",
		"/.well-known/openai-apps-challenge", "/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/api",
		"/.well-known/ai-catalog.json", "/.well-known/ard.json", "/ard/agents",
		"/.well-known/did.json", "/plugin.json", "/mcp.json", "/.well-known/agent-plugins/test-plugin.zip",
		"/license.xml", "/ask?query=hello",
	} {
		checkEq(t, getOK(t, a, p).Header().Get("X-Content-Type-Options"), "nosniff", p)
	}
}

func expectDefaultApp404(t *testing.T, route, wantPrefix string) {
	t.Helper()
	rec := serveReq(t, startedApp(t, NewApp()).router, http.MethodGet, route, nil)
	checkTruef(t, rec.Code == http.StatusNotFound, "%s got %d", wantPrefix, rec.Code)
}

func fetchCatalogLinkset(t *testing.T, a *App) []map[string]any {
	t.Helper()
	rec := getOK(t, startedApp(t, a), "/.well-known/api-catalog")
	checkContains(t, rec.Header().Get("Content-Type"), "application/linkset+json")
	return decodeJSON[struct {
		Linkset []map[string]any `json:"linkset"`
	}](t, rec).Linkset
}

func TestAPICatalog_RouteMountedWithAPI(t *testing.T) {
	linkset := fetchCatalogLinkset(t, openapiApp(t))
	wantTrue(t, len(linkset) > 0, "missing linkset")
	checkMapKey(t, linkset[0], "service-desc")
}

func TestAPICatalog_NotMountedWithoutAPI(t *testing.T) {
	expectDefaultApp404(t, "/.well-known/api-catalog", "want 404 without entities,")
}

func TestAPICatalog_CustomEntriesWithoutEntities(t *testing.T) {
	linkset := fetchCatalogLinkset(t, NewApp(
		WithConfig(AppConfig{BaseURL: "https://example.com"}),
		WithAPICatalog(
			APICatalogEntry{Anchor: "/api/custom", ServiceDesc: "/api/openapi.json", ServiceDoc: "/api", Status: "/healthz", Service: "/api/custom"},
			APICatalogEntry{Anchor: "https://status.example.com/v1", ServiceDesc: "https://status.example.com/openapi.json"},
		),
	))
	wantEq(t, len(linkset), 2)
	checkAnyEq(t, linkset[0]["anchor"], "https://example.com/api/custom")
	checkAnyEq(t, linkset[1]["anchor"], "https://status.example.com/v1")
}

func TestAPICatalog_RejectsInvalidURLs(t *testing.T) {
	for _, tc := range []struct {
		name  string
		entry APICatalogEntry
	}{
		{"empty anchor", APICatalogEntry{ServiceDesc: "/openapi.json"}},
		{"no link targets", APICatalogEntry{Anchor: "/api"}},
		{"javascript anchor", APICatalogEntry{Anchor: "javascript:alert(1)", ServiceDesc: "/openapi.json"}},
		{"protocol-relative desc", APICatalogEntry{Anchor: "/api", ServiceDesc: "//evil.example/spec"}},
		{"whitespace in status", APICatalogEntry{Anchor: "/api", Status: "/health\nz"}},
		{"empty host https", APICatalogEntry{Anchor: "https://", ServiceDesc: "/openapi.json"}},
		{"empty host http", APICatalogEntry{Anchor: "/api", ServiceDesc: "http://"}},
		{"malformed host bracket", APICatalogEntry{Anchor: "https://[", ServiceDesc: "/openapi.json"}},
		{"port without hostname", APICatalogEntry{Anchor: "https://:8080/api", ServiceDesc: "/openapi.json"}},
	} {
		t.Run(tc.name, func(t *testing.T) { mustPanic(t, func() { WithAPICatalog(tc.entry) }) })
	}
}

func TestAPICatalog_MixedCRUDKeepsDefaultAnchorFirst(t *testing.T) {
	a := openapiApp(t)
	WithConfig(AppConfig{BaseURL: "https://example.com"})(a)
	WithAPICatalog(APICatalogEntry{
		Anchor: "/api/custom", ServiceDesc: "/api/openapi.json", DescType: "application/openapi+json",
		ServiceDoc: "/api/docs", DocType: "text/markdown", Status: "/healthz", StatusType: "application/health+json",
		Service: "/api/custom", ServiceType: "application/vnd.custom+json",
	})(a)
	linkset := fetchCatalogLinkset(t, a)
	wantEq(t, len(linkset), 2)
	wantAnyEq(t, linkset[0]["anchor"], "https://example.com/")
	wantAnyEq(t, linkset[1]["anchor"], "https://example.com/api/custom")
	for rel, wantType := range map[string]string{
		"service-desc": "application/openapi+json", "service-doc": "text/markdown",
		"status": "application/health+json", "service": "application/vnd.custom+json",
	} {
		checkAnyEq(t, linkset[1][rel].([]any)[0].(map[string]any)["type"], wantType)
	}
}

func TestAPICatalog_CustomRootAnchorOverridesDefault(t *testing.T) {
	a := openapiApp(t)
	WithConfig(AppConfig{BaseURL: "https://example.com"})(a)
	WithAPICatalog(APICatalogEntry{Anchor: "/", ServiceDesc: "/custom-openapi.json"})(a)
	linkset := fetchCatalogLinkset(t, a)
	wantEq(t, len(linkset), 1)
	checkAnyEq(t, linkset[0]["service-desc"].([]any)[0].(map[string]any)["href"], "https://example.com/custom-openapi.json")
}

func TestAPICatalog_AcceptsCaseInsensitiveHTTPScheme(t *testing.T) {
	linkset := fetchCatalogLinkset(t, NewApp(WithConfig(AppConfig{BaseURL: "https://example.com"}), WithAPICatalog(APICatalogEntry{Anchor: "/api", ServiceDesc: "HTTPS://api.example.com/openapi.json", ServiceDoc: "HTTP://docs.example.com/api"})))
	wantEq(t, len(linkset), 1)
	checkAnyEq(t, linkset[0]["service-desc"].([]any)[0].(map[string]any)["href"], "HTTPS://api.example.com/openapi.json")
}

func TestMCPServerCard_RouteMountedWithMCP(t *testing.T) {
	a := startedApp(t, NewApp(WithMCP()))
	for _, path := range []string{"/.well-known/mcp/server-card.json", "/mcp/server-card"} {
		rec := getOK(t, a, path)
		checkContains(t, rec.Header().Get("Content-Type"), "application/mcp-server-card+json", path)
		doc := decodeJSON[map[string]any](t, rec)
		for _, k := range []string{"$schema", "name", "version", "description"} {
			checkMapKey(t, doc, k)
		}
		name, _ := doc["name"].(string)
		checkContains(t, name, "/", path)
		remotes, _ := doc["remotes"].([]any)
		checkTrue(t, len(remotes) > 0, path+" missing remotes")
	}
	checkMapKey(t, getOKJSON(t, a, "/.well-known/mcp/catalog.json"), "specVersion")
}

func TestMCPServerCard_NotMountedWithoutMCP(t *testing.T) {
	expectDefaultApp404(t, "/.well-known/mcp/server-card.json", "want 404 without WithMCP,")
}

func TestAgentSkillsIndex_EmptyByDefault(t *testing.T) {
	doc := getOKJSON(t, startedApp(t, NewApp()), "/.well-known/agent-skills/index.json")
	checkMapKey(t, doc, "$schema")
	skills, ok := doc["skills"].([]any)
	wantTruef(t, ok, "skills is %T", doc["skills"])
	checkEq(t, len(skills), 0)
}

func TestAgentSkillsIndex_WithSkills(t *testing.T) {
	a := startedApp(t, NewApp(WithAgentSkills([]AgentSkillEntry{{Name: "code-review", Description: "Review code.", URL: "/.well-known/agent-skills/code-review/SKILL.md", Digest: "sha256:abc"}})))
	skills, _ := getOKJSON(t, a, "/.well-known/agent-skills/index.json")["skills"].([]any)
	wantEq(t, len(skills), 1)
	checkAnyEq(t, skills[0].(map[string]any)["type"], "skill-md")
}

func TestOAuthAuthorizationServer(t *testing.T) {
	a := startedApp(t, NewApp(WithOAuthAuthorizationServer(OAuthAuthorizationServerConfig{
		Issuer: "https://auth.example", AuthorizationEndpoint: "https://auth.example/authorize", TokenEndpoint: "https://auth.example/token",
		DeviceAuthorizationEndpoint: "https://auth.example/device", CodeChallengeMethodsSupported: []string{"S256"}, ScopesSupported: []string{"openid", "read"},
	})))
	doc := getOKJSON(t, a, "/.well-known/oauth-authorization-server")
	checkAnyEq(t, doc["issuer"], "https://auth.example")
	if got, ok := doc["code_challenge_methods_supported"].([]any); !ok || len(got) != 1 || got[0] != "S256" || doc["device_authorization_endpoint"] != "https://auth.example/device" {
		t.Fatalf("agent metadata: %v", doc)
	}
	checkAnyEq(t, doc["token_endpoint"], "https://auth.example/token")
}

func TestOAuthAuthorizationServerDeviceOnly(t *testing.T) {
	a := startedApp(t, NewApp(WithOAuthAuthorizationServer(OAuthAuthorizationServerConfig{
		Issuer: "https://auth.example", DeviceAuthorizationEndpoint: "https://auth.example/device", ResponseTypesSupported: []string{},
	})))
	rec := httptest.NewRecorder()
	a.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/.well-known/oauth-authorization-server", nil))
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil || string(doc["response_types_supported"]) != "[]" {
		t.Fatalf("device-only metadata: %s", rec.Body.String())
	}
}

func TestOAuthAuthorizationServer_NotMountedByDefault(t *testing.T) {
	expectDefaultApp404(t, "/.well-known/oauth-authorization-server", "want 404 by default,")
}

func TestAgentSkillsOptionOwnsEntries(t *testing.T) {
	skills := []AgentSkillEntry{{Name: "initial"}}
	app := NewApp(WithAgentSkills(skills))
	skills[0].Name = "later"
	rec := httptest.NewRecorder()
	app.handleAgentSkillsIndex(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	doc := decodeJSON[struct{ Skills []AgentSkillEntry }](t, rec)
	wantFalsef(t, len(doc.Skills) != 1 || doc.Skills[0].Name != "initial", "agent skills = %#v", doc.Skills)
}

func TestOAuthAuthorizationServerOptionOwnsCapabilities(t *testing.T) {
	scopes := []string{"profile"}
	app := NewApp(WithOAuthAuthorizationServer(OAuthAuthorizationServerConfig{Issuer: "https://issuer.example", ScopesSupported: scopes}))
	scopes[0] = "changed"
	wantEq(t, app.oauthAuthServer.ScopesSupported[0], "profile")
}

func TestARD_ManifestServedIdenticallyAndJCSValid(t *testing.T) {
	expectDefaultApp404(t, ARDCatalogPath, "ai-catalog without WithARD")
	expectDefaultApp404(t, ARDManifestPath, "ard.json without WithARD")

	queries := []string{"get weather in Seattle", "5 day forecast"}
	ext := map[string]any{"acme:tier": "pro"}
	fw := NewApp(
		WithConfig(AppConfig{BaseURL: "https://acme.example"}),
		WithARD(ARDConfig{
			Publisher: "acme.example",
			Host: &ARDHost{
				DisplayName:      "Acme Corp",
				Identifier:       "did:web:acme.example",
				DocumentationURL: "/docs",
				LogoURL:          "/logo.png",
			},
			Entries: []ARDEntry{
				{
					Context:               map[string]any{"acme": "https://acme.example/ns#"},
					Identifier:            "urn:air:acme.example:mcp/weather",
					DisplayName:           "Weather Node",
					Type:                  ARDTypeMCPServerCard,
					URL:                   "/.well-known/mcp/server-card.json",
					Capabilities:          []string{"WeatherTool"},
					Description:           "Live telemetry",
					Tags:                  []string{"weather"},
					RepresentativeQueries: queries,
					Metadata:              map[string]any{"tier": "enterprise", "retries": 3},
					Extensions:            ext,
				},
				{
					Identifier:            "urn:air:acme.example:skill/inline",
					DisplayName:           "Inline Skill",
					Type:                  ARDTypeAgentSkillsMD,
					Data:                  "# Inline skill\n",
					RepresentativeQueries: []string{"run inline skill", "use inline helper"},
				},
			},
		}),
	)
	// Caller mutation after WithARD must not alter served config.
	queries[0] = "mutated"
	ext["acme:tier"] = "mutated"

	a := startedApp(t, fw)
	catRec := getOK(t, a, ARDCatalogPath)
	ardRec := getOK(t, a, ARDManifestPath)
	wantEq(t, catRec.Body.String(), ardRec.Body.String(), "ai-catalog.json and ard.json must be byte-identical")
	checkContains(t, catRec.Header().Get("Content-Type"), ARDCatalogMediaType)
	checkEq(t, catRec.Header().Get("Access-Control-Allow-Origin"), "*")
	checkEq(t, catRec.Header().Get("X-Content-Type-Options"), "nosniff")
	checkEq(t, catRec.Header().Get("Vary"), "")

	var parsed any
	must(t, json.Unmarshal(catRec.Body.Bytes(), &parsed))
	if _, err := jcs.Canonicalize(parsed); err != nil {
		t.Fatalf("manifest is not valid JCS (RFC 8785) input: %v", err)
	}
	doc := decodeJSON[map[string]any](t, catRec)
	checkAnyEq(t, doc["specVersion"], ARDSpecVersion)
	hostObj := doc["host"].(map[string]any)
	checkAnyEq(t, hostObj["documentationUrl"], "https://acme.example/docs")
	checkAnyEq(t, hostObj["logoUrl"], "https://acme.example/logo.png")
	entries := doc["entries"].([]any)
	wantEq(t, len(entries), 2)
	e0 := entries[0].(map[string]any)
	checkAnyEq(t, e0["url"], "https://acme.example/.well-known/mcp/server-card.json")
	checkAnyEq(t, e0["acme:tier"], "pro")
	checkAnyEq(t, e0["representativeQueries"].([]any)[0], "get weather in Seattle")

	// Without BaseURL, response carries Vary on Host and X-Forwarded-Proto.
	unpinned := startedApp(t, NewApp(WithARD(ARDConfig{DisableAutoEntries: true})))
	uRec := getOK(t, unpinned, ARDManifestPath)
	vary := strings.Join(uRec.Header().Values("Vary"), ", ")
	checkContains(t, vary, "Host")
	checkContains(t, vary, "X-Forwarded-Proto")
}

func TestARD_RejectsInvalidConfigs(t *testing.T) {
	validEntry := ARDEntry{
		Identifier: "urn:air:acme.example:mcp/a",
		Type:       ARDTypeMCPServerCard,
		URL:        "https://acme.example/card.json",
	}
	for _, tc := range []struct {
		name string
		cfg  ARDConfig
	}{
		{"missing identifier", ARDConfig{Entries: []ARDEntry{{Type: ARDTypeMCPServerCard, URL: "/card.json"}}}},
		{"missing type", ARDConfig{Entries: []ARDEntry{{Identifier: "urn:air:acme.example:a", URL: "/card.json"}}}},
		{"neither url nor data", ARDConfig{Entries: []ARDEntry{{Identifier: "urn:air:acme.example:a", Type: ARDTypeMCPServerCard}}}},
		{"both url and data", ARDConfig{Entries: []ARDEntry{{Identifier: "urn:air:acme.example:a", Type: ARDTypeMCPServerCard, URL: "/a", Data: map[string]any{}}}}},
		{"bad url", ARDConfig{Entries: []ARDEntry{{Identifier: "urn:air:acme.example:a", Type: ARDTypeMCPServerCard, URL: "javascript:alert(1)"}}}},
		{"host missing displayName", ARDConfig{Host: &ARDHost{Identifier: "did:web:acme.example"}}},
		{"publisher missing displayName", ARDConfig{Entries: []ARDEntry{{Identifier: "urn:air:acme.example:a", Type: ARDTypeMCPServerCard, URL: "/a", Publisher: &ARDPublisher{Identifier: "did:web:acme.example"}}}}},
		{"duplicate identifier without version", ARDConfig{Entries: []ARDEntry{validEntry, validEntry}}},
		{"duplicate identifier and version", ARDConfig{Entries: []ARDEntry{
			{Identifier: "urn:air:acme.example:a", Type: ARDTypeMCPServerCard, URL: "/a", Version: "1.0.0"},
			{Identifier: "urn:air:acme.example:a", Type: ARDTypeMCPServerCard, URL: "/b", Version: "1.0.0"},
		}}},
		{"mixed unversioned and versioned", ARDConfig{Entries: []ARDEntry{
			{Identifier: "urn:air:acme.example:a", Type: ARDTypeMCPServerCard, URL: "/a"},
			{Identifier: "urn:air:acme.example:a", Type: ARDTypeMCPServerCard, URL: "/b", Version: "1.0.0"},
		}}},
		{"trust manifest missing contributor", ARDConfig{Entries: []ARDEntry{{Identifier: "urn:air:acme.example:a", Type: ARDTypeMCPServerCard, URL: "/a", TrustManifests: []ARDTrustManifest{{}}}}}},
		{"trust manifest signer mismatch", ARDConfig{Entries: []ARDEntry{{Identifier: "urn:air:acme.example:a", Type: ARDTypeMCPServerCard, URL: "/a", TrustManifests: []ARDTrustManifest{{
			Contributor: "did:web:acme.example",
			Signature:   &ARDSignature{Signer: "did:web:other.example", Profile: "jws", IssuedAt: "2026-12-01T00:00:00Z", JWS: "abc"},
		}}}}}},
		{"trust subject missing url and digest", ARDConfig{Entries: []ARDEntry{{Identifier: "urn:air:acme.example:a", Type: ARDTypeMCPServerCard, URL: "/a", TrustManifests: []ARDTrustManifest{{
			Contributor: "did:web:acme.example",
			Subject:     &ARDTrustSubject{Identifier: "urn:air:acme.example:a", Type: ARDTypeMCPServerCard},
		}}}}}},
		{"metadata non-scalar", ARDConfig{Entries: []ARDEntry{{Identifier: "urn:air:acme.example:a", Type: ARDTypeMCPServerCard, URL: "/a", Metadata: map[string]any{"nested": []string{"x"}}}}}},
		{"extension collides with core term", ARDConfig{Entries: []ARDEntry{{Identifier: "urn:air:acme.example:a", Type: ARDTypeMCPServerCard, URL: "/a", Extensions: map[string]any{"type": "override"}}}}},
		{"updatedAt missing utc offset", ARDConfig{Entries: []ARDEntry{{Identifier: "urn:air:acme.example:a", Type: ARDTypeMCPServerCard, URL: "/a", UpdatedAt: "2026-12-01T10:00:00"}}}},
		{"invalid registry path", ARDConfig{RegistryPath: "ard"}},
	} {
		t.Run(tc.name, func(t *testing.T) { mustPanic(t, func() { WithARD(tc.cfg) }) })
	}
}

func TestARD_AutoEntriesRespectGatesAndExplicitOverride(t *testing.T) {
	site := app.NewApp("Acme")
	host := uihost.New(site, uihost.WithAgentReady(uihost.AgentReadyConfig{
		BaseURL: "https://acme.example",
		AgentCard: &uihost.AgentCardConfig{
			Name:        "Acme A2A",
			Description: "Acme card",
			MCPEndpoint: "/mcp",
		},
	}))
	fw := NewUIHostApp(host,
		WithConfig(AppConfig{Name: "acme", BaseURL: "https://acme.example"}),
		WithMCP(),
		WithMCPTools(func(s *mcp.Server) error {
			if err := s.RegisterTool("public_ping", "Public ping", map[string]any{"type": "object"}, func(context.Context, map[string]any) (any, error) { return "ok", nil }); err != nil {
				return err
			}
			return s.RegisterTool("secret_admin", "Secret", map[string]any{"type": "object"}, func(context.Context, map[string]any) (any, error) { return "no", nil },
				mcp.WithToolGate(func(context.Context) error { return errors.New("denied") }))
		}),
		WithAgentSkills([]AgentSkillEntry{{Name: "deploy-helper", Description: "Deploy apps", URL: "/skills/deploy/SKILL.md", Digest: "sha256:abc"}}),
		WithARD(ARDConfig{
			RegistryPath: "/ard",
			Entries: []ARDEntry{{
				Identifier:            "urn:air:acme.example:agent/custom",
				DisplayName:           "Custom Agent Card Entry",
				Type:                  ARDTypeA2AAgentCard,
				URL:                   "/.well-known/agent-card.json",
				RepresentativeQueries: []string{"talk to acme agent", "invoke acme assistant"},
			}},
		}),
	)
	a := startedApp(t, fw)
	doc := getOKJSON(t, a, ARDManifestPath)
	entries := doc["entries"].([]any)
	// Explicit agent-card entry overrides auto agent-card; MCP, skill, and registry are auto-derived -> 4 total.
	wantEq(t, len(entries), 4)

	byType := map[string]map[string]any{}
	for _, raw := range entries {
		m := raw.(map[string]any)
		byType[m["type"].(string)] = m
	}
	checkAnyEq(t, byType[ARDTypeA2AAgentCard]["identifier"], "urn:air:acme.example:agent/custom")
	mcpCaps := byType[ARDTypeMCPServerCard]["capabilities"].([]any)
	wantEq(t, len(mcpCaps), 1)
	checkAnyEq(t, mcpCaps[0], "public_ping")
	checkAnyEq(t, byType[ARDTypeAgentSkillsMD]["identifier"], "urn:air:acme.example:skill/deploy-helper")
	checkAnyEq(t, byType[ARDTypeAIRegistry]["url"], "https://acme.example/ard")

	// Localhost origin falls back to agent.localhost publisher domain per ARD Appendix C.
	local := startedApp(t, NewApp(WithConfig(AppConfig{Name: "demo", BaseURL: "http://localhost:8080"}), WithMCP(), WithARD(ARDConfig{})))
	localEntries := getOKJSON(t, local, ARDManifestPath)["entries"].([]any)
	checkContains(t, localEntries[0].(map[string]any)["identifier"].(string), "urn:air:agent.localhost:")

	// DisableAutoEntries serves only explicit entries.
	onlyExplicit := startedApp(t, NewApp(WithMCP(), WithARD(ARDConfig{DisableAutoEntries: true})))
	wantEq(t, len(getOKJSON(t, onlyExplicit, ARDManifestPath)["entries"].([]any)), 0)
}

func TestARD_RegistrySearchExploreAndList(t *testing.T) {
	fw := NewApp(
		WithConfig(AppConfig{BaseURL: "https://registry.example"}),
		WithARD(ARDConfig{
			DisableAutoEntries: true,
			RegistryPath:       "/ard",
			Referrals: []ARDReferral{{
				Identifier:  "urn:air:partner.example:registry/main",
				DisplayName: "Partner Finder",
				URL:         "https://partner.example/ard/search",
			}},
			Entries: []ARDEntry{
				{
					Context:               map[string]any{"okf": "https://openknowledgeformat.org/ns#"},
					Identifier:            "urn:air:acme.example:mcp/weather",
					DisplayName:           "Weather v1",
					Type:                  ARDTypeMCPServerCard,
					URL:                   "https://acme.example/weather-v1.json",
					Version:               "1.0.0",
					UpdatedAt:             "2026-10-01T00:00:00Z",
					Tags:                  []string{"weather"},
					RepresentativeQueries: []string{"current wind speed in Chicago", "forecast for Seattle"},
					Metadata:              map[string]any{"region": "us-east"},
					Extensions:            map[string]any{"okf:taxonomy": "noaa"},
				},
				{
					Context:               map[string]any{"okf": "https://openknowledgeformat.org/ns#"},
					Identifier:            "urn:air:acme.example:mcp/weather",
					DisplayName:           "Weather v2",
					Type:                  ARDTypeMCPServerCard,
					URL:                   "https://acme.example/weather-v2.json",
					Version:               "2.0.0",
					UpdatedAt:             "2026-12-01T00:00:00Z",
					Tags:                  []string{"weather", "telemetry"},
					RepresentativeQueries: []string{"current wind speed in Chicago", "forecast for Seattle"},
					Metadata:              map[string]any{"region": "us-east"},
					TrustManifests: []ARDTrustManifest{{
						Contributor: "did:web:acme.example",
						Attestations: []ARDAttestation{{
							Type: "SOC2-Type2",
							URI:  "https://trust.acme.example/soc2.pdf",
						}},
					}},
					Extensions: map[string]any{"okf:taxonomy": "noaa"},
				},
				{
					Identifier:            "urn:air:other.example:skill/tax",
					DisplayName:           "Tax Calculator",
					Type:                  ARDTypeAgentSkillsMD,
					URL:                   "https://other.example/tax/SKILL.md",
					Version:               "1.2.0",
					Tags:                  []string{"finance"},
					RepresentativeQueries: []string{"calculate quarterly sales tax", "estimate tax liability"},
				},
			},
		}),
	)
	a := startedApp(t, fw)

	postJSON := func(path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		a.router.ServeHTTP(rec, req)
		return rec
	}

	// 1a. Unfiltered search matching both v1.0.0 and v2.0.0 deduplicates to latest SemVer (2.0.0).
	dedupRec := postJSON("/ard/search", `{"query":{"text":"Chicago"}}`)
	checkStatus(t, dedupRec, http.StatusOK)
	dedupResults := decodeJSON[map[string]any](t, dedupRec)["results"].([]any)
	wantEq(t, len(dedupResults), 1)
	checkAnyEq(t, dedupResults[0].(map[string]any)["version"], "2.0.0")

	// 1b. Short 1-2 char tokens ("in") in entry text must not false-match unrelated query words ("invoice").
	noMatchRec := postJSON("/ard/search", `{"query":{"text":"invoice"}}`)
	checkStatus(t, noMatchRec, http.StatusOK)
	wantEq(t, len(decodeJSON[map[string]any](t, noMatchRec)["results"].([]any)), 0)

	// 1c. Filtered search supports JSONPath + derived publisher + @context IRI resolution + referrals.
	rec := postJSON("/ard/search", `{
		"query": {
			"@context": {"ext": "https://openknowledgeformat.org/ns#"},
			"text": "wind speed in Chicago",
			"filter": {
				"publisher": ["acme.example"],
				"ext:taxonomy": "noaa",
				"$.trustManifests[*].attestations[*].type": ["SOC2-Type2"],
				"$.metadata.region": ["us-east"]
			}
		},
		"federation": "referrals",
		"pageSize": 5
	}`)
	checkStatus(t, rec, http.StatusOK)
	searchDoc := decodeJSON[map[string]any](t, rec)
	results := searchDoc["results"].([]any)
	wantEq(t, len(results), 1)
	r0 := results[0].(map[string]any)
	checkAnyEq(t, r0["version"], "2.0.0")
	checkAnyEq(t, r0["source"], "https://registry.example/ard")
	wantTrue(t, r0["score"].(float64) >= 80 && r0["score"].(float64) <= 100, "expected high score")
	refs := searchDoc["referrals"].([]any)
	wantEq(t, len(refs), 1)
	checkAnyEq(t, refs[0].(map[string]any)["url"], "https://partner.example/ard/search")

	// 2. Explicit version filter (bare, JSONPath, full IRI, and @context-prefixed) returns older matching versions.
	for _, q := range []string{
		`{"query":{"text":"Chicago","filter":{"version":["1.0.0","2.0.0"]}}}`,
		`{"query":{"text":"Chicago","filter":{"$.version":["1.0.0","2.0.0"]}}}`,
		`{"query":{"text":"Chicago","filter":{"https://agenticresourcediscovery.org/ns#version":["1.0.0","2.0.0"]}}}`,
		`{"query":{"text":"Chicago","filter":{"$['https://agenticresourcediscovery.org/ns#version']":["1.0.0","2.0.0"]}}}`,
		`{"query":{"@context":{"ard":"https://agenticresourcediscovery.org/ns#"},"text":"Chicago","filter":{"ard:version":["1.0.0","2.0.0"]}}}`,
	} {
		verRec := postJSON("/ard/search", q)
		checkStatus(t, verRec, http.StatusOK)
		wantEq(t, len(decodeJSON[map[string]any](t, verRec)["results"].([]any)), 2)
	}

	// 3. Invalid requests return 400 with Appendix B Error shape (including pageSize=0 and leading wildcard).
	for _, bad := range []string{
		`{"query":{}}`,
		`{"query":{"text":"x","filter":{"$..type":["a"]}}}`,
		`{"query":{"text":"x","filter":{"$[*]":["a"]}}}`,
		`{"query":{"text":"x"},"pageSize":0}`,
		`{"query":{"text":"x"},"pageSize":500}`,
		`{"query":{"text":"x"},"federation":"bogus"}`,
	} {
		badRec := postJSON("/ard/search", bad)
		checkStatus(t, badRec, http.StatusBadRequest)
		checkAnyEq(t, decodeJSON[map[string]any](t, badRec)["errorCode"], "INVALID_ARGUMENT")
	}

	// 4. POST /explore returns facet counts over latest versions (each type count == 1, not 2) and rejects invalid facet paths even on 0 matches.
	expRec := postJSON("/ard/explore", `{"resultType":{"facets":[{"field":"type"},{"field":"publisher"}]}}`)
	checkStatus(t, expRec, http.StatusOK)
	expDoc := decodeJSON[map[string]any](t, expRec)
	checkAnyEq(t, expDoc["resultType"], "facets")
	typeBuckets := expDoc["facets"].(map[string]any)["type"].(map[string]any)["buckets"].([]any)
	wantEq(t, len(typeBuckets), 2)
	for _, b := range typeBuckets {
		checkAnyEq(t, b.(map[string]any)["count"], float64(1))
	}
	checkStatus(t, postJSON("/ard/explore", `{"query":{"filter":{"publisher":["nobody.example"]}},"resultType":{"facets":[{"field":"$..bad"}]}}`), http.StatusBadRequest)

	// 5. GET /agents returns every version (total 3) with pagination.
	p1 := getOKJSON(t, a, "/ard/agents?pageSize=2")
	checkAnyEq(t, p1["total"], float64(3))
	wantEq(t, len(p1["items"].([]any)), 2)
	tok := p1["pageToken"].(string)
	p2 := getOKJSON(t, a, "/ard/agents?pageSize=2&pageToken="+tok)
	wantEq(t, len(p2["items"].([]any)), 1)
	_, hasNext := p2["pageToken"]
	wantFalse(t, hasNext, "last page must omit pageToken")
}

func verifyDetachedES256JWS(t *testing.T, jws string, pub *ecdsa.PublicKey, wantKID, wantTyp string, payloadObj map[string]any) {
	t.Helper()
	parts := strings.Split(jws, ".")
	wantEq(t, len(parts), 3)
	wantEq(t, parts[1], "")

	hdrBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	wantNoErr(t, err)
	var hdr map[string]any
	wantNoErr(t, json.Unmarshal(hdrBytes, &hdr))
	checkAnyEq(t, hdr["alg"], "ES256")
	checkAnyEq(t, hdr["kid"], wantKID)
	checkAnyEq(t, hdr["typ"], wantTyp)
	for _, forbidden := range []string{"jku", "jwk", "x5u", "x5c", "b64"} {
		_, present := hdr[forbidden]
		wantFalse(t, present, "forbidden JWS header "+forbidden)
	}

	canonical, err := jcs.Canonicalize(payloadObj)
	wantNoErr(t, err)
	signingInput := []byte(parts[0] + "." + base64.RawURLEncoding.EncodeToString(canonical))
	sum := sha256.Sum256(signingInput)
	sigBytes, err := base64.RawURLEncoding.DecodeString(parts[2])
	wantNoErr(t, err)
	wantEq(t, len(sigBytes), 64)
	r := new(big.Int).SetBytes(sigBytes[:32])
	s := new(big.Int).SetBytes(sigBytes[32:])
	wantTrue(t, ecdsa.Verify(pub, sum[:], r, s), "ES256 signature verification failed for "+wantTyp)
}

func TestDIDWebAndARDSigning(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	wantNoErr(t, err)

	a := startedApp(t, NewApp(
		WithConfig(AppConfig{BaseURL: "https://acme.example", Name: "Acme"}),
		WithMCP(),
		WithDIDWeb(DIDWebConfig{
			Services: []DIDWebService{{
				ID:              "#ard",
				Type:            "AgenticResourceDiscovery",
				ServiceEndpoint: ARDCatalogPath,
			}},
		}),
		WithARD(ARDConfig{
			SigningKey: &ARDSigningKey{
				KeyID:        "assertion-key",
				Signer:       key,
				ExpiresAfter: time.Hour,
			},
		}),
	))

	// 1. Verify /.well-known/did.json exposes the P-256 public JWK without private "d" and authorizes assertionMethod.
	didRec := getOK(t, a, DIDWebPath)
	checkContains(t, didRec.Header().Get("Content-Type"), DIDWebMediaType)
	checkEq(t, didRec.Header().Get("Access-Control-Allow-Origin"), "*")
	didDoc := decodeJSON[map[string]any](t, didRec)
	checkAnyEq(t, didDoc["id"], "did:web:acme.example")
	vms := didDoc["verificationMethod"].([]any)
	wantEq(t, len(vms), 1)
	vm0 := vms[0].(map[string]any)
	wantKID := "did:web:acme.example#assertion-key"
	checkAnyEq(t, vm0["id"], wantKID)
	checkAnyEq(t, vm0["controller"], "did:web:acme.example")
	pubJWK := vm0["publicKeyJwk"].(map[string]any)
	checkAnyEq(t, pubJWK["kty"], "EC")
	checkAnyEq(t, pubJWK["crv"], "P-256")
	_, hasPrivate := pubJWK["d"]
	wantFalse(t, hasPrivate, "did.json must never leak private JWK parameter d")
	assertMethods := didDoc["assertionMethod"].([]any)
	wantEq(t, len(assertMethods), 1)
	checkAnyEq(t, assertMethods[0], wantKID)

	xb, err := base64.RawURLEncoding.DecodeString(pubJWK["x"].(string))
	wantNoErr(t, err)
	yb, err := base64.RawURLEncoding.DecodeString(pubJWK["y"].(string))
	wantNoErr(t, err)
	resolvedPub := &ecdsa.PublicKey{
		Curve: elliptic.P256(),
		X:     new(big.Int).SetBytes(xb),
		Y:     new(big.Int).SetBytes(yb),
	}

	// 2. Verify /.well-known/ai-catalog.json and /.well-known/ard.json are byte-identical.
	catRec := getOK(t, a, ARDCatalogPath)
	ardRec := getOK(t, a, ARDManifestPath)
	wantEq(t, catRec.Body.String(), ardRec.Body.String())

	// 3. Cryptographically verify the catalog root signature and publisher trustManifest signature.
	catDoc := decodeJSON[map[string]any](t, catRec)
	rootSig := catDoc["signature"].(map[string]any)
	checkAnyEq(t, rootSig["signer"], "did:web:acme.example")
	checkAnyEq(t, rootSig["profile"], ARDProfileDIDWebV1)
	wantTrue(t, rootSig["expiresAt"].(string) != "", "expected expiresAt")
	rootJWS := rootSig["jws"].(string)

	rootPayload := deepCloneJSONMap(catDoc)
	delete(rootPayload, "additionalSignatures")
	delete(rootPayload["signature"].(map[string]any), "jws")
	verifyDetachedES256JWS(t, rootJWS, resolvedPub, wantKID, ARDCatalogJWSType, rootPayload)

	entries := catDoc["entries"].([]any)
	wantTrue(t, len(entries) >= 1, "expected at least one derived ARD entry")
	e0 := entries[0].(map[string]any)
	tms := e0["trustManifests"].([]any)
	wantEq(t, len(tms), 1)
	tm0 := tms[0].(map[string]any)
	tmSig := tm0["signature"].(map[string]any)
	tmJWS := tmSig["jws"].(string)
	tmPayload := deepCloneJSONMap(tm0)
	delete(tmPayload, "additionalSignatures")
	delete(tmPayload["signature"].(map[string]any), "jws")
	verifyDetachedES256JWS(t, tmJWS, resolvedPub, wantKID, ARDTrustManifestJWSType, tmPayload)

	// 4. Auto-mounts /.well-known/did.json even without explicit WithDIDWeb, and localhost BaseURL stays consistent across did.json and signed ard.json.
	autoDID := startedApp(t, NewApp(
		WithConfig(AppConfig{BaseURL: "http://localhost:8080"}),
		WithMCP(),
		WithARD(ARDConfig{RegistryPath: "/ard", SigningKey: &ARDSigningKey{Signer: key}}),
	))
	localDIDDoc := getOKJSON(t, autoDID, DIDWebPath)
	checkAnyEq(t, localDIDDoc["id"], "did:web:agent.localhost")
	localARD := getOKJSON(t, autoDID, ARDCatalogPath)
	checkAnyEq(t, localARD["signature"].(map[string]any)["signer"], "did:web:agent.localhost")
	// Registry /ard/agents includes signed publisher trustManifests.
	localAgents := getOKJSON(t, autoDID, "/ard/agents")
	agentItems := localAgents["items"].([]any)
	wantTrue(t, len(agentItems) >= 1 && len(agentItems[0].(map[string]any)["trustManifests"].([]any)) == 1, "expected signed trustManifest in /ard/agents")

	// 5. Validation panics: non-P-256 signer, sub-second ExpiresAfter, unpinned BaseURL, mismatched Host.Identifier / DIDWeb.Domain, key-ID collision.
	key2, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	wantNoErr(t, err)
	_, edPriv, err := ed25519.GenerateKey(rand.Reader)
	wantNoErr(t, err)
	mustPanic(t, func() { WithARD(ARDConfig{SigningKey: &ARDSigningKey{Signer: edPriv}}) })
	mustPanic(t, func() { WithARD(ARDConfig{SigningKey: &ARDSigningKey{Signer: key, ExpiresAfter: -time.Second}}) })
	mustPanic(t, func() {
		WithARD(ARDConfig{SigningKey: &ARDSigningKey{Signer: key, ExpiresAfter: 500 * time.Millisecond}})
	})
	mustPanic(t, func() { WithDIDWeb(DIDWebConfig{Domain: "not a domain"}) })
	mustPanic(t, func() { WithDIDWeb(DIDWebConfig{Domain: "127.0.0.1"}) })
	mustPanic(t, func() { WithDIDWeb(DIDWebConfig{Keys: []DIDWebKey{{KeyID: "bad#id", PublicKey: &key.PublicKey}}}) })
	mustPanic(t, func() { WithDIDWeb(DIDWebConfig{Keys: []DIDWebKey{{KeyID: " spaced ", PublicKey: &key.PublicKey}}}) })
	mustPanic(t, func() {
		_, _ = NewApp(WithMCP(), WithARD(ARDConfig{SigningKey: &ARDSigningKey{Signer: key}})).Prepare(t.Context())
	})
	mustPanic(t, func() {
		_, _ = NewApp(
			WithConfig(AppConfig{BaseURL: "https://acme.example"}),
			WithMCP(),
			WithARD(ARDConfig{
				Host:       &ARDHost{DisplayName: "Acme", Identifier: "did:web:other.example"},
				SigningKey: &ARDSigningKey{Signer: key},
			}),
		).Prepare(t.Context())
	})
	mustPanic(t, func() {
		_, _ = NewApp(
			WithConfig(AppConfig{BaseURL: "https://acme.example"}),
			WithDIDWeb(DIDWebConfig{Domain: "other.example"}),
			WithARD(ARDConfig{Publisher: "acme.example", SigningKey: &ARDSigningKey{Signer: key}}),
		).Prepare(t.Context())
	})
	mustPanic(t, func() {
		_, _ = NewApp(
			WithConfig(AppConfig{BaseURL: "https://acme.example"}),
			WithDIDWeb(DIDWebConfig{Keys: []DIDWebKey{{KeyID: "k1", PublicKey: &key2.PublicKey}}}),
			WithARD(ARDConfig{SigningKey: &ARDSigningKey{KeyID: "k1", Signer: key}}),
		).Prepare(t.Context())
	})
}

func TestAgentPluginRSLAndNLWeb(t *testing.T) {
	var lastPrev []string
	a := startedApp(t, NewApp(
		WithConfig(AppConfig{BaseURL: "https://acme.example"}),
		WithMCP(),
		WithAgentPlugin(AgentPluginConfig{
			Name:        "acme",
			DisplayName: "Acme Plugin",
			Version:     "1.2.3",
			Description: "Portable Acme tools and skills",
			License:     "MIT",
			Homepage:    "/",
			Skills: []AgentPluginSkill{{
				Name:    "deploy",
				Content: "---\nname: deploy\ndescription: Deploy Acme apps\n---\n# Deploy\n",
			}},
		}),
		WithARD(ARDConfig{}),
		WithRSL(RSLConfig{
			MaxAgeDays: 7,
			Contents: []RSLContent{{
				URL:       "/",
				Server:    "/olp",
				Copyright: "Acme Corp",
				Terms:     "/terms",
				Licenses: []RSLLicense{{
					PermitsUsage:   []string{"search", "ai-input"},
					ProhibitsUsage: []string{"ai-train"},
					PermitsGeo:     []string{"US"},
					Payment:        &RSLPayment{Type: "purchase", Standard: "/std", Custom: "/custom", Amount: "1.50", Currency: "USD"},
				}},
			}},
		}),
		WithNLWeb(NLWebConfig{
			Query: func(_ context.Context, req NLWebRequest) ([]NLWebResult, error) {
				lastPrev = req.Prev
				return []NLWebResult{{
					URL:         "/docs/" + req.Query,
					Name:        "Doc: " + req.Query,
					Score:       92,
					Description: "Matched " + req.Query,
					SchemaObject: map[string]any{
						"@context": "https://schema.org",
						"@type":    "TechArticle",
						"name":     "Doc: " + req.Query,
					},
				}}, nil
			},
		}),
	))

	// 1. Agent Plugins 1.1.0: /plugin.json, /mcp.json, deterministic ZIP bundle, and ARD auto-entry digest.
	pluginDoc := getOKJSON(t, a, AgentPluginManifestPath)
	checkAnyEq(t, pluginDoc["$schema"], AgentPluginSchemaURL)
	checkAnyEq(t, pluginDoc["name"], "acme")
	checkAnyEq(t, pluginDoc["homepage"], "https://acme.example/")

	mcpDoc := getOKJSON(t, a, AgentPluginMCPPath)
	checkAnyEq(t, mcpDoc["$schema"], AgentPluginMCPSchemaURL)
	mcpSrvs := mcpDoc["mcpServers"].(map[string]any)
	acmeSrv := mcpSrvs["acme"].(map[string]any)
	checkAnyEq(t, acmeSrv["type"], "streamable-http")
	checkAnyEq(t, acmeSrv["url"], "https://acme.example/mcp")

	zipRec1 := getOK(t, a, "/.well-known/agent-plugins/acme.zip")
	zipRec2 := getOK(t, a, "/.well-known/agent-plugins/acme.zip")
	checkEq(t, zipRec1.Header().Get("Content-Type"), ARDTypeAgentPluginsZip)
	wantTrue(t, bytes.Equal(zipRec1.Body.Bytes(), zipRec2.Body.Bytes()), "agent plugin zip must be deterministic")

	zr, err := zip.NewReader(bytes.NewReader(zipRec1.Body.Bytes()), int64(zipRec1.Body.Len()))
	wantNoErr(t, err)
	zipNames := make([]string, 0, len(zr.File))
	for _, f := range zr.File {
		zipNames = append(zipNames, f.Name)
	}
	wantTrue(t, slices.Equal(zipNames, []string{"plugin.json", "mcp.json", "skills/deploy/SKILL.md"}), fmt.Sprintf("unexpected zip entries %v", zipNames))

	zipDigest := fmt.Sprintf("sha256:%x", sha256.Sum256(zipRec1.Body.Bytes()))
	ardDoc := getOKJSON(t, a, ARDCatalogPath)
	foundPlugin := false
	for _, raw := range ardDoc["entries"].([]any) {
		e := raw.(map[string]any)
		if e["type"] == ARDTypeAgentPluginsZip {
			foundPlugin = true
			checkAnyEq(t, e["identifier"], "urn:air:acme.example:plugin/acme")
			checkAnyEq(t, e["url"], "https://acme.example/.well-known/agent-plugins/acme.zip")
			checkAnyEq(t, e["digest"], zipDigest)
		}
	}
	wantTrue(t, foundPlugin, "expected auto-derived ARD entry for agent plugin zip")

	// AgentPlugin validation panics (including case-insensitive plugin_root and Cwd traversal).
	mustPanic(t, func() { WithAgentPlugin(AgentPluginConfig{Name: "Bad_Name"}) })
	mustPanic(t, func() { WithAgentPlugin(AgentPluginConfig{Name: "a--b"}) })
	mustPanic(t, func() {
		WithAgentPlugin(AgentPluginConfig{
			Name:       "acme",
			MCPServers: map[string]AgentPluginMCPServer{"s": {Type: "stdio", Command: "run", Env: map[string]string{"plugin_root": "/x"}}},
		})
	})
	mustPanic(t, func() {
		WithAgentPlugin(AgentPluginConfig{
			Name:       "acme",
			MCPServers: map[string]AgentPluginMCPServer{"s": {Type: "stdio", Command: "run", Cwd: "../escape"}},
		})
	})

	// 2. RSL 1.0: /license.xml XML shape, namespace, resolved relative URLs, and validation panics.
	rslRec := getOK(t, a, RSLDefaultPath)
	checkContains(t, rslRec.Header().Get("Content-Type"), RSLMediaType)
	var rslParsed xmlRSLDoc
	wantNoErr(t, xml.Unmarshal(rslRec.Body.Bytes(), &rslParsed))
	checkEq(t, rslParsed.XMLNS, RSLNamespace)
	checkEq(t, rslParsed.MaxAge, 7)
	wantEq(t, len(rslParsed.Contents), 1)
	checkEq(t, rslParsed.Contents[0].URL, "/")
	checkEq(t, rslParsed.Contents[0].Server, "https://acme.example/olp")
	checkEq(t, rslParsed.Contents[0].Copyright, "Acme Corp")
	checkEq(t, rslParsed.Contents[0].Terms, "https://acme.example/terms")
	wantEq(t, len(rslParsed.Contents[0].Licenses), 1)
	checkEq(t, rslParsed.Contents[0].Licenses[0].Payment.Type, "purchase")
	checkEq(t, rslParsed.Contents[0].Licenses[0].Payment.Standard, "https://acme.example/std")
	checkEq(t, rslParsed.Contents[0].Licenses[0].Payment.Custom, "https://acme.example/custom")
	checkEq(t, rslParsed.Contents[0].Licenses[0].Payment.Amount.Currency, "USD")
	checkEq(t, rslParsed.Contents[0].Licenses[0].Payment.Amount.Value, "1.50")
	mustPanic(t, func() { WithRSL(RSLConfig{}) })
	mustPanic(t, func() {
		WithRSL(RSLConfig{Contents: []RSLContent{{URL: "/", Licenses: []RSLLicense{{PermitsUsage: []string{"bogus"}}}}}})
	})
	mustPanic(t, func() {
		WithRSL(RSLConfig{Contents: []RSLContent{{URL: "/", Licenses: []RSLLicense{{PermitsGeo: []string{"usa"}}}}}})
	})
	mustPanic(t, func() {
		WithRSL(RSLConfig{Contents: []RSLContent{{URL: "/", Licenses: []RSLLicense{{Payment: &RSLPayment{Type: "purchase", Amount: "1.00", Currency: "usd"}}}}}})
	})

	// 3. NLWeb: GET JSON, POST JSON, streaming=true rejection (400), repeated prev, and 400 validation errors.
	getRec := getOK(t, a, "/ask?query=routing&prev=first&prev=second")
	wantTrue(t, slices.Equal(lastPrev, []string{"first", "second"}), fmt.Sprintf("repeated prev = %v", lastPrev))
	getAsk := decodeJSON[map[string]any](t, getRec)
	wantTrue(t, getAsk["query_id"].(string) != "", "expected generated query_id")
	resList := getAsk["results"].([]any)
	wantEq(t, len(resList), 1)
	res0 := resList[0].(map[string]any)
	checkAnyEq(t, res0["url"], "https://acme.example/docs/routing")
	checkAnyEq(t, res0["site"], "acme.example")
	checkAnyEq(t, res0["score"], float64(92))

	postReq := httptest.NewRequest(http.MethodPost, "/ask", strings.NewReader(`{"query":"auth","query_id":"q-42","mode":"summarize"}`))
	postReq.Header.Set("Content-Type", "application/json")
	postRec := httptest.NewRecorder()
	a.router.ServeHTTP(postRec, postReq)
	checkStatus(t, postRec, http.StatusOK)
	postDoc := decodeJSON[map[string]any](t, postRec)
	checkAnyEq(t, postDoc["query_id"], "q-42")

	// Explicit streaming=true is rejected (GoFastr enforces push-only SSE on /__gofastr/sse).
	streamRec := serveReq(t, a.router, http.MethodGet, "/ask?query=routing&streaming=true", nil)
	checkStatus(t, streamRec, http.StatusBadRequest)
	checkAnyEq(t, decodeJSON[map[string]any](t, streamRec)["errorCode"], "INVALID_ARGUMENT")

	// Accept: text/event-stream still answers JSON when streaming is not requested.
	acceptSSE := httptest.NewRequest(http.MethodGet, "/ask?query=routing", nil)
	acceptSSE.Header.Set("Accept", "text/event-stream")
	acceptRec := httptest.NewRecorder()
	a.router.ServeHTTP(acceptRec, acceptSSE)
	checkStatus(t, acceptRec, http.StatusOK)
	checkContains(t, acceptRec.Header().Get("Content-Type"), "application/json")

	checkStatus(t, serveReq(t, a.router, http.MethodGet, "/ask", nil), http.StatusBadRequest)
	checkStatus(t, serveReq(t, a.router, http.MethodGet, "/ask?query=x&mode=invalid", nil), http.StatusBadRequest)
	checkStatus(t, serveReq(t, a.router, http.MethodGet, "/ask?query=x&query_id=bad+id", nil), http.StatusBadRequest)
	mustPanic(t, func() { WithNLWeb(NLWebConfig{}) })
}

func TestARD_SwarmRegressions(t *testing.T) {
	// 1. ARD §5.3.2 filter-before-dedup, scalar filters, null rejection, cross-namespace ext: non-match,
	// SemVer 10.0.0 vs 2.0.0 and 1.0.0--1 vs 1.0.0-0, UpdatedAt fallback, federation:none, 413/415/OPTIONS, negative facet limit.
	mutableStruct := &struct {
		Items []string `json:"items"`
	}{Items: []string{"original"}}
	rawPayload := json.RawMessage(`{"inline":true}`)

	var nlwebLastPrev []string
	fw := startedApp(t, NewApp(
		WithConfig(AppConfig{BaseURL: "https://registry.example", Name: "Reg"}),
		WithARD(ARDConfig{
			RegistryPath:       "/ard",
			DisableAutoEntries: true,
			Referrals:          []ARDReferral{{Identifier: "urn:air:partner.example:registry/main", DisplayName: "Partner", URL: "https://partner.example/ard/search"}},
			Entries: []ARDEntry{
				{
					Context:     map[string]any{"ext": "https://a.example/ns#"},
					Identifier:  "urn:air:acme.example:tool/multi",
					DisplayName: "Multi Tool MCP",
					Type:        ARDTypeMCPServerCard,
					URL:         "https://acme.example/multi-1.4.2.json",
					Version:     "1.4.2",
					Metadata:    map[string]any{"tier": 2, "verified": true},
					Extensions:  map[string]any{"ext:kind": "alpha"},
				},
				{
					Context:     map[string]any{"ext": "https://a.example/ns#"},
					Identifier:  "urn:air:acme.example:tool/multi",
					DisplayName: "Multi Tool A2A",
					Type:        ARDTypeA2AAgentCard,
					URL:         "https://acme.example/multi-2.0.0.json",
					Version:     "2.0.0",
					Metadata:    map[string]any{"tier": 3, "verified": false},
					Extensions:  map[string]any{"ext:kind": "alpha"},
				},
				{
					Identifier:  "urn:air:acme.example:tool/semver",
					DisplayName: "SemVer Two",
					Type:        ARDTypeMCPServerCard,
					URL:         "https://acme.example/sv-2.json",
					Version:     "2.0.0",
				},
				{
					Identifier:  "urn:air:acme.example:tool/semver",
					DisplayName: "SemVer Ten",
					Type:        ARDTypeMCPServerCard,
					URL:         "https://acme.example/sv-10.json",
					Version:     "10.0.0",
				},
				{
					Identifier:  "urn:air:acme.example:tool/pre",
					DisplayName: "Pre Zero",
					Type:        ARDTypeMCPServerCard,
					URL:         "https://acme.example/pre-0.json",
					Version:     "1.0.0-0",
				},
				{
					Identifier:  "urn:air:acme.example:tool/pre",
					DisplayName: "Pre DashOne",
					Type:        ARDTypeMCPServerCard,
					URL:         "https://acme.example/pre-dash1.json",
					Version:     "1.0.0--1",
				},
				{
					Identifier:  "urn:air:acme.example:tool/timefallback",
					DisplayName: "Time Fallback Old",
					Type:        ARDTypeMCPServerCard,
					URL:         "https://acme.example/tf-old.json",
					Version:     "v-alpha",
					UpdatedAt:   "2026-01-01T00:00:00Z",
				},
				{
					Identifier:  "urn:air:acme.example:tool/timefallback",
					DisplayName: "Time Fallback New",
					Type:        ARDTypeMCPServerCard,
					URL:         "https://acme.example/tf-new.json",
					Version:     "v-beta",
					UpdatedAt:   "2026-06-01T00:00:00Z",
				},
				{
					Identifier:  "urn:air:acme.example:tool/inline",
					DisplayName: "Inline Cloned",
					Type:        ARDTypeMCPServerCard,
					Data:        rawPayload,
					Extensions:  map[string]any{"custom": mutableStruct},
				},
			},
		}),
		WithAgentPlugin(AgentPluginConfig{
			Name:    "multi-skill",
			Version: "1.0.0",
			Skills: []AgentPluginSkill{
				{Name: "zebra", Content: "# Z\n"},
				{Name: "alpha", Content: "# A\n"},
			},
		}),
		WithNLWeb(NLWebConfig{
			Site: "registry.example",
			Query: func(_ context.Context, req NLWebRequest) ([]NLWebResult, error) {
				nlwebLastPrev = req.Prev
				return []NLWebResult{{URL: "/docs/a", Name: "Doc A", Score: 80}}, nil
			},
		}),
	))

	// Mutate caller's struct & raw bytes after WithARD to confirm deep cloning detached them.
	mutableStruct.Items[0] = "mutated"
	rawPayload[0] = 'X'
	catDoc := getOKJSON(t, fw, ARDCatalogPath)
	foundInline := false
	for _, raw := range catDoc["entries"].([]any) {
		e := raw.(map[string]any)
		if e["identifier"] == "urn:air:acme.example:tool/inline" {
			foundInline = true
			checkAnyEq(t, e["data"].(map[string]any)["inline"], true)
			checkAnyEq(t, e["custom"].(map[string]any)["items"].([]any)[0], "original")
		}
	}
	wantTrue(t, foundInline, "expected inline cloned entry")

	postJSON := func(path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		fw.router.ServeHTTP(rec, req)
		return rec
	}

	// ARD §5.3.2: filtering by type=MCP must return 1.4.2 even though 2.0.0 (A2A) has higher version.
	fRec := postJSON("/ard/search", `{"query":{"text":"Multi","filter":{"type":"application/mcp-server-card+json"}}}`)
	checkStatus(t, fRec, http.StatusOK)
	fRes := decodeJSON[map[string]any](t, fRec)["results"].([]any)
	wantEq(t, len(fRes), 1)
	checkAnyEq(t, fRes[0].(map[string]any)["version"], "1.4.2")

	// Numeric & bool filters match scalar metadata.
	numRec := postJSON("/ard/search", `{"query":{"text":"Multi","filter":{"$.metadata.tier":2,"$.metadata.verified":true}}}`)
	checkStatus(t, numRec, http.StatusOK)
	wantEq(t, len(decodeJSON[map[string]any](t, numRec)["results"].([]any)), 1)

	// Cross-namespace ext: must NOT false-match entry's https://a.example/ns#ext:kind.
	nsRec := postJSON("/ard/search", `{"query":{"@context":{"ext":"https://b.example/ns#"},"text":"Multi","filter":{"ext:kind":"alpha"}}}`)
	checkStatus(t, nsRec, http.StatusOK)
	wantEq(t, len(decodeJSON[map[string]any](t, nsRec)["results"].([]any)), 0)

	// federation: "none" must omit referrals.
	noRefRec := postJSON("/ard/search", `{"query":{"text":"Multi"},"federation":"none"}`)
	checkStatus(t, noRefRec, http.StatusOK)
	_, hasRefs := decodeJSON[map[string]any](t, noRefRec)["referrals"]
	wantFalse(t, hasRefs, "federation=none must omit referrals")

	// SemVer 10.0.0 > 2.0.0, 1.0.0--1 > 1.0.0-0, and UpdatedAt fallback picks 2026-06-01.
	svRec := postJSON("/ard/search", `{"query":{"text":"SemVer"}}`)
	checkAnyEq(t, decodeJSON[map[string]any](t, svRec)["results"].([]any)[0].(map[string]any)["version"], "10.0.0")
	preRec := postJSON("/ard/search", `{"query":{"text":"Pre"}}`)
	checkAnyEq(t, decodeJSON[map[string]any](t, preRec)["results"].([]any)[0].(map[string]any)["version"], "1.0.0--1")
	tfRec := postJSON("/ard/search", `{"query":{"text":"Time Fallback"}}`)
	checkAnyEq(t, decodeJSON[map[string]any](t, tfRec)["results"].([]any)[0].(map[string]any)["version"], "v-beta")

	// null filters (bare and inside arrays), oversized filter value list (>64), negative facet limit/minCount -> 400.
	checkStatus(t, postJSON("/ard/search", `{"query":{"text":"x","filter":{"type":null}}}`), http.StatusBadRequest)
	checkStatus(t, postJSON("/ard/search", `{"query":{"text":"x","filter":{"type":["a",null]}}}`), http.StatusBadRequest)
	tooMany := `"` + strings.Repeat(`a","`, 65) + `a"`
	checkStatus(t, postJSON("/ard/search", `{"query":{"text":"x","filter":{"type":[`+tooMany+`]}}}`), http.StatusBadRequest)
	checkStatus(t, postJSON("/ard/explore", `{"resultType":{"facets":[{"field":"type","limit":-1}]}}`), http.StatusBadRequest)
	checkStatus(t, postJSON("/ard/explore", `{"resultType":{"facets":[{"field":"type","minCount":-1}]}}`), http.StatusBadRequest)

	// 415 Unsupported Media Type on non-JSON POST and 413 Request Entity Too Large on >1 MiB body.
	badCT := httptest.NewRequest(http.MethodPost, "/ard/search", strings.NewReader(`{"query":{"text":"x"}}`))
	badCT.Header.Set("Content-Type", "text/plain")
	badCTRec := httptest.NewRecorder()
	fw.router.ServeHTTP(badCTRec, badCT)
	checkStatus(t, badCTRec, http.StatusUnsupportedMediaType)

	huge := `{"query":{"text":"` + strings.Repeat("a", (1<<20)+100) + `"}}`
	checkStatus(t, postJSON("/ard/search", huge), http.StatusRequestEntityTooLarge)

	// CORS OPTIONS preflight on /ard/search, /ard/explore, /ard/agents, and /ask.
	for _, p := range []string{"/ard/search", "/ard/explore", "/ard/agents", "/ask"} {
		optRec := serveReq(t, fw.router, http.MethodOptions, p, nil)
		checkStatus(t, optRec, http.StatusNoContent)
		checkEq(t, optRec.Header().Get("Access-Control-Allow-Origin"), "*")
	}

	// Multi-skill ZIP ordering (alpha before zebra).
	zipRec := getOK(t, fw, "/.well-known/agent-plugins/multi-skill.zip")
	zr, err := zip.NewReader(bytes.NewReader(zipRec.Body.Bytes()), int64(zipRec.Body.Len()))
	wantNoErr(t, err)
	var zNames []string
	for _, f := range zr.File {
		zNames = append(zNames, f.Name)
	}
	wantTrue(t, slices.Equal(zNames, []string{"plugin.json", "skills/alpha/SKILL.md", "skills/zebra/SKILL.md"}), fmt.Sprintf("zip order %v", zNames))

	// NLWeb: Cache-Control private no-store, Vary Cookie/Authorization, ?site= not reflected into res.Site,
	// POST streaming=true rejected with 400, POST prev comma-string, 415 non-JSON, query/prev length caps.
	spoofRec := getOK(t, fw, "/ask?query=hello&site=evil.example")
	checkEq(t, spoofRec.Header().Get("Cache-Control"), "private, no-store")
	varyAll := strings.Join(spoofRec.Header().Values("Vary"), ",")
	checkContains(t, varyAll, "Cookie")
	checkContains(t, varyAll, "Authorization")
	checkAnyEq(t, decodeJSON[map[string]any](t, spoofRec)["results"].([]any)[0].(map[string]any)["site"], "registry.example")

	checkStatus(t, postJSON("/ask", `{"query":"hello","streaming":true}`), http.StatusBadRequest)

	csvPrevRec := postJSON("/ask", `{"query":"hello","prev":"one, two"}`)
	checkStatus(t, csvPrevRec, http.StatusOK)
	wantTrue(t, slices.Equal(nlwebLastPrev, []string{"one", "two"}), fmt.Sprintf("POST string prev = %v", nlwebLastPrev))

	nlBadCT := httptest.NewRequest(http.MethodPost, "/ask", strings.NewReader(`{"query":"hello"}`))
	nlBadCT.Header.Set("Content-Type", "text/plain")
	nlBadCTRec := httptest.NewRecorder()
	fw.router.ServeHTTP(nlBadCTRec, nlBadCT)
	checkStatus(t, nlBadCTRec, http.StatusUnsupportedMediaType)

	checkStatus(t, serveReq(t, fw.router, http.MethodGet, "/ask?query="+strings.Repeat("x", 2049), nil), http.StatusBadRequest)

	// 2. Option validation panics: root RegistryPath, Signature without Subject, int64 > 2^53-1,
	// bad json.Number, cyclic map, RSL non-decimal amount, AgentPlugin bad remote URL/headers/cwd/nil ext,
	// WithAgentSkills bad URL, DIDWeb javascript:/fragment URIs, did:web %3Aport + non-HTTPS/subpath BaseURL.
	mustPanic(t, func() { WithARD(ARDConfig{RegistryPath: "/"}) })
	mustPanic(t, func() {
		WithARD(ARDConfig{Entries: []ARDEntry{{
			Identifier: "urn:air:a.example:t/1", Type: ARDTypeMCPServerCard, URL: "/x",
			TrustManifests: []ARDTrustManifest{{Contributor: "did:web:a.example", Signature: &ARDSignature{Profile: "p", Signer: "did:web:a.example", IssuedAt: "2026-01-01T00:00:00Z", JWS: "a..b"}}},
		}}})
	})
	mustPanic(t, func() {
		WithARD(ARDConfig{Entries: []ARDEntry{{Identifier: "urn:air:a.example:t/1", Type: ARDTypeMCPServerCard, URL: "/x", Metadata: map[string]any{"big": int64(1) << 54}}}})
	})
	mustPanic(t, func() {
		WithARD(ARDConfig{Entries: []ARDEntry{{Identifier: "urn:air:a.example:t/1", Type: ARDTypeMCPServerCard, URL: "/x", Metadata: map[string]any{"bad": json.Number("notanumber")}}}})
	})
	cyclic := map[string]any{}
	cyclic["self"] = cyclic
	mustPanic(t, func() {
		WithARD(ARDConfig{Entries: []ARDEntry{{Identifier: "urn:air:a.example:t/1", Type: ARDTypeMCPServerCard, Data: cyclic}}})
	})
	mustPanic(t, func() {
		WithRSL(RSLConfig{Contents: []RSLContent{{URL: "/", Licenses: []RSLLicense{{Payment: &RSLPayment{Type: "purchase", Amount: "1e2", Currency: "USD"}}}}}})
	})
	mustPanic(t, func() {
		WithAgentPlugin(AgentPluginConfig{Name: "p", Extensions: map[string]map[string]any{"ns": nil}})
	})
	mustPanic(t, func() {
		WithAgentPlugin(AgentPluginConfig{Name: "p", MCPServers: map[string]AgentPluginMCPServer{"s": {Type: "streamable-http", URL: "http://remote.example/mcp"}}})
	})
	mustPanic(t, func() {
		WithAgentPlugin(AgentPluginConfig{Name: "p", MCPServers: map[string]AgentPluginMCPServer{"s": {Type: "streamable-http", URL: "https://user:pass@remote.example/mcp"}}})
	})
	mustPanic(t, func() {
		WithAgentPlugin(AgentPluginConfig{Name: "p", MCPServers: map[string]AgentPluginMCPServer{"s": {Type: "streamable-http", URL: "https://remote.example/mcp", Headers: map[string]string{"X-Foo": "a", "x-foo": "b"}}}})
	})
	mustPanic(t, func() {
		WithAgentPlugin(AgentPluginConfig{Name: "p", MCPServers: map[string]AgentPluginMCPServer{"s": {Type: "stdio", Command: "run", Cwd: "/etc"}}})
	})
	// Valid Agent Plugins 1.1.0 stdio Command and Cwd forms must succeed, while non-prefixed Cwd and absolute Command panic.
	_ = WithAgentPlugin(AgentPluginConfig{Name: "p", MCPServers: map[string]AgentPluginMCPServer{
		"s1": {Type: "stdio", Command: "run", Cwd: "./dir/foo..bar"},
		"s2": {Type: "stdio", Command: "./bin/server", Cwd: "${PLUGIN_ROOT}/work"},
		"s3": {Type: "stdio", Command: "tool", Cwd: "${PLUGIN_DATA}"},
	}})
	mustPanic(t, func() {
		WithAgentPlugin(AgentPluginConfig{Name: "p", MCPServers: map[string]AgentPluginMCPServer{"s": {Type: "stdio", Command: "run", Cwd: "dir/foo..bar"}}})
	})
	mustPanic(t, func() {
		WithAgentPlugin(AgentPluginConfig{Name: "p", MCPServers: map[string]AgentPluginMCPServer{"s": {Type: "stdio", Command: "/usr/bin/tool"}}})
	})
	mustPanic(t, func() { WithAgentSkills([]AgentSkillEntry{{Name: "s", URL: "javascript:alert(1)"}}) })
	mustPanic(t, func() { WithDIDWeb(DIDWebConfig{AlsoKnownAs: []string{"javascript:alert(1)"}}) })
	mustPanic(t, func() { WithDIDWeb(DIDWebConfig{AlsoKnownAs: []string{"https://acme.example/id#frag"}}) })
	_ = WithDIDWeb(DIDWebConfig{Services: []DIDWebService{
		{ID: "did:web:acme.example#mcp", Type: "ModelContextProtocol", ServiceEndpoint: "/mcp"},
		{ID: "https://acme.example/svc#v1", Type: "Custom", ServiceEndpoint: "/svc"},
	}})
	mustPanic(t, func() {
		WithDIDWeb(DIDWebConfig{Services: []DIDWebService{{ID: "did:web:acme.example#", Type: "T", ServiceEndpoint: "/x"}}})
	})
	mustPanic(t, func() {
		WithDIDWeb(DIDWebConfig{Services: []DIDWebService{{ID: "javascript:alert(1)#x", Type: "T", ServiceEndpoint: "/x"}}})
	})

	// 3. did:web %3A<port> preservation, plain-HTTP/subpath/mismatch rejections.
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	wantNoErr(t, err)
	portApp := startedApp(t, NewApp(
		WithConfig(AppConfig{BaseURL: "https://acme.example:8443"}),
		WithMCP(),
		WithARD(ARDConfig{Publisher: "acme.example", SigningKey: &ARDSigningKey{Signer: key}}),
	))
	checkAnyEq(t, getOKJSON(t, portApp, DIDWebPath)["id"], "did:web:acme.example%3A8443")
	mustPanic(t, func() {
		_, _ = NewApp(WithConfig(AppConfig{BaseURL: "http://acme.example"}), WithARD(ARDConfig{SigningKey: &ARDSigningKey{Signer: key}})).Prepare(t.Context())
	})
	mustPanic(t, func() {
		_, _ = NewApp(WithConfig(AppConfig{BaseURL: "https://acme.example/sub"}), WithARD(ARDConfig{SigningKey: &ARDSigningKey{Signer: key}})).Prepare(t.Context())
	})
	mustPanic(t, func() {
		_, _ = NewApp(WithConfig(AppConfig{BaseURL: "https://acme.example"}), WithARD(ARDConfig{Publisher: "other.example", SigningKey: &ARDSigningKey{Signer: key}})).Prepare(t.Context())
	})

	// 4. Dev-implied MCP must not leak into ARD auto-entries, capabilities, or Agent Plugin mcp.json.
	devApp := NewApp(
		WithConfig(AppConfig{BaseURL: "https://dev.example"}),
		WithARD(ARDConfig{}),
		WithAgentPlugin(AgentPluginConfig{Name: "devapp"}),
	)
	devApp.mcpAutoMount = true
	devApp.mcpMountDevImplied = true
	devApp = startedApp(t, devApp)
	wantEq(t, len(getOKJSON(t, devApp, ARDCatalogPath)["entries"].([]any)), 1) // plugin only, no dev-implied MCP
	checkStatus(t, serveReq(t, devApp.router, http.MethodGet, AgentPluginMCPPath, nil), http.StatusNotFound)

	// Explicit MCP must still exclude WithDevImplied tools from ARD capabilities.
	pubMCPApp := startedApp(t, NewApp(
		WithConfig(AppConfig{BaseURL: "https://pub.example"}),
		WithMCP(),
		WithMCPTools(func(s *mcp.Server) error {
			if err := s.RegisterTool("public_tool", "public", nil, func(context.Context, map[string]any) (any, error) { return "ok", nil }); err != nil {
				return err
			}
			return s.RegisterTool("dev_only_tool", "dev", nil, func(context.Context, map[string]any) (any, error) { return "ok", nil }, mcp.WithDevImplied())
		}),
		WithARD(ARDConfig{}),
	))
	pubEntries := getOKJSON(t, pubMCPApp, ARDCatalogPath)["entries"].([]any)
	caps := pubEntries[0].(map[string]any)["capabilities"].([]any)
	wantEq(t, len(caps), 1)
	checkAnyEq(t, caps[0], "public_tool")

	// 5a. Standard App.ExportStatic at apex writes framework discovery files (including WithMCPTools & WithMCPIntrospection capabilities),
	// omits expiresAt from static-exported signed ARD catalogs, and refuses before InitPlugins instead of running it or writing a partial tool list.
	expKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	wantNoErr(t, err)
	expApp := NewApp(
		WithConfig(AppConfig{BaseURL: "https://static.example", Name: "StaticApp"}),
		WithMCP(),
		WithMCPIntrospection(),
		WithMCPTools(func(s *mcp.Server) error {
			return s.RegisterTool("static_tool", "exported", nil, func(context.Context, map[string]any) (any, error) { return "ok", nil })
		}),
		WithARD(ARDConfig{
			SigningKey: &ARDSigningKey{
				KeyID:        "static-key",
				Signer:       expKey,
				ExpiresAfter: 24 * time.Hour,
			},
		}),
		WithDIDWeb(DIDWebConfig{
			Services: []DIDWebService{{ID: "#mcp", Type: "ModelContextProtocol", ServiceEndpoint: "/mcp"}},
		}),
		WithRSL(RSLConfig{Contents: []RSLContent{{URL: "/", Licenses: []RSLLicense{{PermitsUsage: []string{"search"}}}}}}),
		WithAgentPlugin(AgentPluginConfig{Name: "staticapp", Homepage: "/"}),
		WithAgentSkills([]AgentSkillEntry{{Name: "static-skill", Description: "exported skill", URL: "/.well-known/agent-skills/static-skill/SKILL.md"}}),
		WithAuthMD(AuthMDConfig{Markdown: "# Public\n"}),
	)
	site := app.NewApp("static-export-test")
	site.Register("/", &staticTestScreen{}, nil)
	expApp.Mount(uihost.New(site))
	dir := t.TempDir()
	wantErrContains(t, expApp.ExportStatic(t.Context(), dir, ""), "call App.InitPlugins before App.ExportStatic")
	wantFalse(t, expApp.initialized.Load(), "ExportStatic must not run InitPlugins")
	mustInit(t, expApp)
	wantNoErr(t, expApp.ExportStatic(t.Context(), dir, ""))
	for _, rel := range []string{
		".well-known/ai-catalog.json",
		".well-known/ard.json",
		".well-known/did.json",
		".well-known/agent-skills/index.json",
		"license.xml",
		"plugin.json",
		"mcp.json",
		".well-known/agent-plugins/staticapp.zip",
		"auth.md",
		".well-known/mcp/server-card.json",
		".well-known/mcp.json",
	} {
		data, readErr := os.ReadFile(filepath.Join(dir, rel))
		wantNoErr(t, readErr)
		wantTrue(t, len(data) > 0, "expected non-empty exported "+rel)
	}
	aiCatBytes, err := os.ReadFile(filepath.Join(dir, ".well-known/ai-catalog.json"))
	wantNoErr(t, err)
	ardBytes, err := os.ReadFile(filepath.Join(dir, ".well-known/ard.json"))
	wantNoErr(t, err)
	wantEq(t, string(aiCatBytes), string(ardBytes), "exported ai-catalog.json and ard.json must be byte-identical")
	zipBytes, err := os.ReadFile(filepath.Join(dir, ".well-known/agent-plugins/staticapp.zip"))
	wantNoErr(t, err)
	wantZipDigest := fmt.Sprintf("sha256:%x", sha256.Sum256(zipBytes))
	checkContains(t, string(aiCatBytes), `"static_tool"`)
	checkContains(t, string(aiCatBytes), `"app_routes"`)
	checkContains(t, string(aiCatBytes), `"https://static.example/.well-known/agent-plugins/staticapp.zip"`)
	checkContains(t, string(aiCatBytes), `"`+wantZipDigest+`"`)
	checkNotContains(t, string(aiCatBytes), `"expiresAt"`)
	var expCatDoc map[string]any
	wantNoErr(t, json.Unmarshal(aiCatBytes, &expCatDoc))
	expRootSig := expCatDoc["signature"].(map[string]any)
	expRootPayload := deepCloneJSONMap(expCatDoc)
	delete(expRootPayload, "additionalSignatures")
	delete(expRootPayload["signature"].(map[string]any), "jws")
	verifyDetachedES256JWS(t, expRootSig["jws"].(string), &expKey.PublicKey, "did:web:static.example#static-key", ARDCatalogJWSType, expRootPayload)

	// 5b. Signed ARD static export to a non-empty basePath must fail because did:web resolves at the origin root.
	subErr := expApp.ExportStatic(t.Context(), t.TempDir(), "/project")
	wantTrue(t, subErr != nil && strings.Contains(subErr.Error(), "did:web"), "expected signed subpath ExportStatic error mentioning did:web:", subErr)

	// 5c. Unsigned static export to a non-empty basePath rewrites root-relative URLs across ARD, agent-skills, did.json, plugin, and agent-card.
	unsignedExp := NewApp(
		WithConfig(AppConfig{BaseURL: "https://static.example", Name: "StaticApp"}),
		WithMCP(),
		WithARD(ARDConfig{}),
		WithDIDWeb(DIDWebConfig{
			Services: []DIDWebService{{ID: "#mcp", Type: "ModelContextProtocol", ServiceEndpoint: "/mcp"}},
		}),
		WithAgentPlugin(AgentPluginConfig{Name: "staticapp", Homepage: "/"}),
		WithAgentSkills([]AgentSkillEntry{{Name: "static-skill", Description: "exported skill", URL: "/.well-known/agent-skills/static-skill/SKILL.md"}}),
	)
	unsignedSite := app.NewApp("unsigned-subpath-export")
	unsignedSite.Register("/", &staticTestScreen{}, nil)
	unsignedExp.Mount(uihost.New(unsignedSite))
	mustInit(t, unsignedExp)
	for _, base := range []string{"https://static.example", "https://static.example/project/"} {
		unsignedExp.Config.BaseURL = base
		subDir := t.TempDir()
		wantNoErr(t, unsignedExp.ExportStatic(t.Context(), subDir, "/project"))
		subCat, err := os.ReadFile(filepath.Join(subDir, ".well-known/ai-catalog.json"))
		wantNoErr(t, err)
		subZip, err := os.ReadFile(filepath.Join(subDir, ".well-known/agent-plugins/staticapp.zip"))
		wantNoErr(t, err)
		subZipDigest := fmt.Sprintf("sha256:%x", sha256.Sum256(subZip))
		checkContains(t, string(subCat), `"https://static.example/project/.well-known/agent-plugins/staticapp.zip"`)
		checkContains(t, string(subCat), `"`+subZipDigest+`"`)
		subSkills, err := os.ReadFile(filepath.Join(subDir, ".well-known/agent-skills/index.json"))
		wantNoErr(t, err)
		checkContains(t, string(subSkills), `"https://static.example/project/.well-known/agent-skills/static-skill/SKILL.md"`)
		subDID, err := os.ReadFile(filepath.Join(subDir, ".well-known/did.json"))
		wantNoErr(t, err)
		checkContains(t, string(subDID), `"https://static.example/project/mcp"`)
		subPlugin, err := os.ReadFile(filepath.Join(subDir, "plugin.json"))
		wantNoErr(t, err)
		checkContains(t, string(subPlugin), `"https://static.example/project/"`)
		subMCP, err := os.ReadFile(filepath.Join(subDir, "mcp.json"))
		wantNoErr(t, err)
		checkContains(t, string(subMCP), `"https://static.example/project/mcp"`)
	}

	// 6. ExportStatic without AppConfig.BaseURL must skip discovery files rather than baking http://example.com.
	unpinnedExp := NewApp(WithMCP(), WithARD(ARDConfig{}))
	unpinnedSite := app.NewApp("unpinned-export")
	unpinnedSite.Register("/", &staticTestScreen{}, nil)
	unpinnedExp.Mount(uihost.New(unpinnedSite))
	unpinnedDir := t.TempDir()
	wantNoErr(t, unpinnedExp.ExportStatic(t.Context(), unpinnedDir, ""))
	_, statErr := os.Stat(filepath.Join(unpinnedDir, ".well-known/ai-catalog.json"))
	wantTrue(t, errors.Is(statErr, os.ErrNotExist), "unpinned ExportStatic must not write example.com discovery files")

	// 7. App.Mount forwards AppConfig.BaseURL into UIHost Link headers and unsigned agent card (no Vary: Host).
	fwdSite := app.NewApp("fwd-base")
	fwdSite.Register("/", &staticTestScreen{}, nil)
	fwdHost := uihost.New(fwdSite, uihost.WithAgentReady(uihost.AgentReadyConfig{
		AgentCard: &uihost.AgentCardConfig{Name: "Fwd", MCPEndpoint: "/mcp"},
	}))
	fwdApp := startedApp(t, NewUIHostApp(fwdHost,
		WithConfig(AppConfig{BaseURL: "https://pinned.example"}),
		WithARD(ARDConfig{}),
	))
	pageRec := getOK(t, fwdApp, "/", withHost("spoof.invalid"))
	checkContains(t, pageRec.Header().Get("Link"), "<https://pinned.example/.well-known/ai-catalog.json>")
	checkNotContains(t, strings.Join(pageRec.Header().Values("Vary"), ","), "Host")
	cardRec := getOK(t, fwdApp, "/.well-known/agent-card.json", withHost("spoof.invalid"))
	checkContains(t, cardRec.Body.String(), "https://pinned.example/mcp")
	checkNotContains(t, strings.Join(cardRec.Header().Values("Vary"), ","), "Host")

	// 8. Public ARD MCP capabilities fail closed on access-controlled entity CRUD tools (hiding gated ops, keeping Anyone reads).
	gatedApp := NewApp(
		WithConfig(AppConfig{BaseURL: "https://gated.example"}),
		WithDB(openMemDB(t)),
		WithMCP(),
		WithARD(ARDConfig{}),
	)
	gatedApp.Entity("secrets", entity.EntityConfig{
		Table:  "secrets",
		Fields: []schema.Field{{Name: "title", Type: schema.String}},
		Exposure: &entity.ExposureConfig{
			MCP: true,
			Access: entity.AccessControl{
				Read:   "secrets:read",
				Create: "secrets:write",
				Update: "secrets:write",
				Delete: "secrets:delete",
			},
		},
	})
	gatedApp.Entity("articles", entity.EntityConfig{
		Table:  "articles",
		Fields: []schema.Field{{Name: "title", Type: schema.String}},
		Exposure: &entity.ExposureConfig{
			MCP: true,
			Access: entity.AccessControl{
				Read:   entity.Anyone,
				Create: "articles:write",
			},
		},
	})
	gatedApp = startedApp(t, gatedApp)
	gatedBody := getOK(t, gatedApp, ARDCatalogPath).Body.String()
	for _, hidden := range []string{"secrets_list", "secrets_get", "secrets_create", "secrets_update", "secrets_delete", "articles_create", "articles_update", "articles_delete"} {
		checkNotContains(t, gatedBody, `"`+hidden+`"`)
	}
	checkContains(t, gatedBody, `"articles_list"`)
	checkContains(t, gatedBody, `"articles_get"`)
}

type staticTestScreen struct{}

func (*staticTestScreen) Title() string       { return "Home" }
func (*staticTestScreen) Render() render.HTML { return render.HTML("<main>ok</main>") }

type failingP256Signer struct{ pub crypto.PublicKey }

func (f failingP256Signer) Public() crypto.PublicKey { return f.pub }
func (failingP256Signer) Sign(io.Reader, []byte, crypto.SignerOpts) ([]byte, error) {
	return nil, errors.New("boom")
}

func TestARD_CodeRabbitRegressions(t *testing.T) {
	t.Run("clone_subslice_and_array", testARDCloneSubsliceAndArray)
	t.Run("ordering_aliases_escapes_agents", testARDOrderingAliasesEscapesAndAgents)
	t.Run("internal_error_and_nlweb_nan", testARDInternalErrorAndNLWebNaN)
	t.Run("export_agentcard_headers_and_gate", testARDExportAgentCardHeadersAndGate)
}

func testARDCloneSubsliceAndArray(t *testing.T) {
	// Shared-backing sub-slice (non-cyclic) must succeed while true cycle panics.
	items := make([]any, 2)
	items[0] = "a"
	items[1] = items[:1]
	arrMap := map[string]any{"k": "before"}
	arr := [1]map[string]any{arrMap}

	fw := startedApp(t, NewApp(
		WithConfig(AppConfig{BaseURL: "https://clone.example"}),
		WithARD(ARDConfig{
			Entries: []ARDEntry{
				{Identifier: "urn:air:clone.example:tool/sub", DisplayName: "Sub", Type: ARDTypeMCPServerCard, Data: items},
				{Identifier: "urn:air:clone.example:tool/arr", DisplayName: "Arr", Type: ARDTypeMCPServerCard, Data: arr},
			},
		}),
		WithAgentPlugin(AgentPluginConfig{
			Name:       "arrplug",
			Extensions: map[string]map[string]any{"acme": {"arr": arr}},
		}),
	))
	arrMap["k"] = "mutated"
	catBody := getOK(t, fw, ARDCatalogPath).Body.String()
	checkContains(t, catBody, `"before"`)
	checkNotContains(t, catBody, `"mutated"`)
	plugBody := getOK(t, fw, AgentPluginManifestPath).Body.String()
	checkContains(t, plugBody, `"before"`)
	checkNotContains(t, plugBody, `"mutated"`)

	cyclic := make([]any, 1)
	cyclic[0] = cyclic
	mustPanic(t, func() {
		WithARD(ARDConfig{Entries: []ARDEntry{{Identifier: "urn:air:clone.example:tool/cyc", DisplayName: "Cyc", Type: ARDTypeMCPServerCard, Data: cyclic}}})
	})
}

func testARDOrderingAliasesEscapesAndAgents(t *testing.T) {
	fw := startedApp(t, NewApp(
		WithConfig(AppConfig{BaseURL: "https://ord.example"}),
		WithARD(ARDConfig{
			RegistryPath: "/ard",
			Entries: []ARDEntry{
				{
					Identifier: "urn:air:ord.example:svc/mixed", DisplayName: "Mixed Dec",
					Type: ARDTypeMCPServerCard, URL: "https://ord.example/dec.json",
					Version: "1.0.0", UpdatedAt: "2026-12-01T00:00:00Z",
					Context:    map[string]any{"acme": "https://acme.example/ns#"},
					Extensions: map[string]any{"acme:region": "us", "acme:alias": "hit"},
				},
				{
					Identifier: "urn:air:ord.example:svc/mixed", DisplayName: "Mixed Jan",
					Type: ARDTypeMCPServerCard, URL: "https://ord.example/jan.json",
					Version: "2.0.0", UpdatedAt: "2026-01-01T00:00:00Z",
				},
				{
					Identifier: "urn:air:ord.example:svc/mixed", DisplayName: "Mixed Nightly",
					Type: ARDTypeA2AAgentCard, URL: "https://ord.example/nightly.json",
					Version: "nightly", UpdatedAt: "2026-06-01T00:00:00Z",
				},
				{
					Identifier: "urn:air:ord.example:svc/esc", DisplayName: "Line\nTab\t😀",
					Type: ARDTypeMCPServerCard, URL: "https://ord.example/esc.json",
					Metadata: map[string]any{"a\nb": "ok", "emoji😀": "yes"},
				},
			},
		}),
	))
	post := func(path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		fw.router.ServeHTTP(rec, req)
		return rec
	}

	// Pre-filter version ordering: nightly forces updatedAt for svc/mixed, so MCP filter picks 1.0.0 (Dec) over 2.0.0 (Jan).
	ordRec := post("/ard/search", `{"query":{"text":"Mixed","filter":{"type":"application/mcp-server-card+json"}}}`)
	checkStatus(t, ordRec, http.StatusOK)
	ordRes := decodeJSON[map[string]any](t, ordRec)["results"].([]any)
	wantEq(t, len(ordRes), 1)
	checkAnyEq(t, ordRes[0].(map[string]any)["version"], "1.0.0")

	// String JSON-LD @context binds ard: prefix so ard:version acts as a version filter.
	strCtxRec := post("/ard/search", `{"query":{"@context":"https://agenticresourcediscovery.org/context/v1","text":"Mixed","filter":{"ard:version":"2.0.0"}}}`)
	checkStatus(t, strCtxRec, http.StatusOK)
	strCtxRes := decodeJSON[map[string]any](t, strCtxRec)["results"].([]any)
	wantEq(t, len(strCtxRes), 1)
	checkAnyEq(t, strCtxRes[0].(map[string]any)["version"], "2.0.0")

	// Strict JSON decoding rejects duplicate keys and mis-cased fields with 400.
	for _, badJSON := range []string{
		`{"query":{"text":"one","text":"two"}}`,
		`{"Query":{"text":"one"}}`,
	} {
		rec := post("/ard/search", badJSON)
		checkStatus(t, rec, http.StatusBadRequest)
		checkContains(t, rec.Body.String(), `"INVALID_ARGUMENT"`)
	}

	// Direct @context term alias (including overriding a core field name and compact-IRI bindings).
	aliasRec := post("/ard/search", `{"query":{"@context":{"region":"https://acme.example/ns#region","displayName":"https://acme.example/ns#alias"},"text":"Mixed","filter":{"region":"us","displayName":"hit"}}}`)
	checkStatus(t, aliasRec, http.StatusOK)
	wantEq(t, len(decodeJSON[map[string]any](t, aliasRec)["results"].([]any)), 1)
	compactRec := post("/ard/search", `{"query":{"@context":{"acme":"https://acme.example/ns#","region":"acme:region"},"text":"Mixed","filter":{"region":"us"}}}`)
	checkStatus(t, compactRec, http.StatusOK)
	wantEq(t, len(decodeJSON[map[string]any](t, compactRec)["results"].([]any)), 1)

	// RFC 9535 escapes: \u0061, \n, and UTF-16 surrogate pair \uD83D\uDE00; invalid escape and bare "$" return 400.
	escRec := post("/ard/search", `{"query":{"text":"Line","filter":{"$['displ\\u0061yName']":"Line\nTab\t😀","$['metadata']['a\\nb']":"ok","$['metadata']['emoji\\uD83D\\uDE00']":"yes"}}}`)
	checkStatus(t, escRec, http.StatusOK)
	wantEq(t, len(decodeJSON[map[string]any](t, escRec)["results"].([]any)), 1)
	for _, badPath := range []string{`$['bad\\x']`, `$`, ``} {
		rec := post("/ard/search", `{"query":{"text":"Line","filter":{"`+badPath+`":"v"}}}`)
		checkStatus(t, rec, http.StatusBadRequest)
		checkContains(t, rec.Body.String(), `"INVALID_ARGUMENT"`)
	}

	// GET /ard/agents rejects unsupported filter and orderBy params with 400 INVALID_ARGUMENT.
	for _, path := range []string{"/ard/agents?filter=type=mcp", "/ard/agents?orderBy=updatedAt"} {
		rec := serveReq(t, fw.router, http.MethodGet, path, nil)
		checkStatus(t, rec, http.StatusBadRequest)
		checkContains(t, rec.Body.String(), `"INVALID_ARGUMENT"`)
	}
}

func testARDInternalErrorAndNLWebNaN(t *testing.T) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	wantNoErr(t, err)
	fw := startedApp(t, NewApp(
		WithConfig(AppConfig{BaseURL: "https://err.example"}),
		WithARD(ARDConfig{
			RegistryPath: "/ard",
			SigningKey:   &ARDSigningKey{Signer: failingP256Signer{pub: &k.PublicKey}},
			Entries:      []ARDEntry{{Identifier: "urn:air:err.example:tool/a", DisplayName: "A", Type: ARDTypeMCPServerCard, URL: "https://err.example/a.json"}},
		}),
		WithNLWeb(NLWebConfig{
			Query: func(context.Context, NLWebRequest) ([]NLWebResult, error) {
				return []NLWebResult{{URL: "/a", Name: "A", SchemaObject: map[string]any{"bad": math.NaN()}}}, nil
			},
		}),
	))
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodPost, "/ard/search", `{"query":{"text":"A"}}`},
		{http.MethodPost, "/ard/explore", `{"resultType":{"facets":[{"field":"type"}]}}`},
		{http.MethodGet, "/ard/agents", ""},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		if tc.body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		fw.router.ServeHTTP(rec, req)
		checkStatus(t, rec, http.StatusInternalServerError)
		checkContains(t, rec.Body.String(), `"INTERNAL_ERROR"`)
	}

	nlRec := serveReq(t, fw.router, http.MethodGet, "/ask?query=hello", nil)
	checkStatus(t, nlRec, http.StatusInternalServerError)
	checkContains(t, nlRec.Body.String(), `"INTERNAL_ERROR"`)
	checkContains(t, nlRec.Header().Get("Content-Type"), "application/json")
	wantEq(t, nlRec.Header().Get("Access-Control-Allow-Origin"), "*")
	wantTrue(t, nlRec.Header().Get("Cache-Control") != "", "expected Cache-Control on NLWeb error")
}

func testARDExportAgentCardHeadersAndGate(t *testing.T) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	wantNoErr(t, err)
	buildExportApp := func(signed, blockCatalog bool) *App {
		ardCfg := ARDConfig{}
		if signed {
			ardCfg.SigningKey = &ARDSigningKey{KeyID: "k1", Signer: k}
		}
		a := NewApp(
			WithConfig(AppConfig{BaseURL: "https://hdr.example"}),
			WithARD(ardCfg),
			WithRSL(RSLConfig{Contents: []RSLContent{{URL: "/", Licenses: []RSLLicense{{PermitsUsage: []string{"search"}}}}}}),
		)
		if blockCatalog {
			a.Use(func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == ARDCatalogPath || r.URL.Path == ARDManifestPath {
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					next.ServeHTTP(w, r)
				})
			})
		}
		site := app.NewApp("hdr-test")
		site.Register("/", &staticTestScreen{}, nil)
		a.Mount(uihost.New(site, uihost.WithAgentCard(uihost.AgentCardConfig{Name: "HdrAgent", MCPEndpoint: "/mcp"})))
		return a
	}

	// Allowed signed export writes agent-card.json and preserves discovery headers in _headers.
	dir := t.TempDir()
	expApp := buildExportApp(true, false)
	wantNoErr(t, expApp.ExportStatic(t.Context(), dir, ""))
	cardBytes, err := os.ReadFile(filepath.Join(dir, ".well-known/agent-card.json"))
	wantNoErr(t, err)
	checkContains(t, string(cardBytes), `"HdrAgent"`)
	headersBytes, err := os.ReadFile(filepath.Join(dir, "_headers"))
	wantNoErr(t, err)
	checkContains(t, string(headersBytes), "/.well-known/ai-catalog.json")
	checkContains(t, string(headersBytes), "Content-Type: application/ai-catalog+json")
	checkContains(t, string(headersBytes), "Access-Control-Allow-Origin: *")

	testARDExportNeedsInitPlugins(t)

	// Signed UIHost AgentCard static export to non-empty basePath must fail because /.well-known/jwks.json resolves at origin root.
	signedCardApp := NewApp(WithConfig(AppConfig{BaseURL: "https://hdr.example"}), WithARD(ARDConfig{}))
	signedSite := app.NewApp("signed-card-subpath")
	signedSite.Register("/", &staticTestScreen{}, nil)
	signedCardApp.Mount(uihost.New(signedSite, uihost.WithAgentReady(uihost.AgentReadyConfig{
		BaseURL: "https://hdr.example",
		AgentCard: &uihost.AgentCardConfig{
			Name:        "SignedCard",
			MCPEndpoint: "/mcp",
			SigningKeys: []uihost.AgentCardSigningKey{{KeyID: "card-k1", Signer: k}},
		},
	})))
	cardSubErr := signedCardApp.ExportStatic(t.Context(), t.TempDir(), "/project")
	wantTrue(t, cardSubErr != nil && strings.Contains(cardSubErr.Error(), "jwks.json"), "expected signed AgentCard subpath error, got:", cardSubErr)

	// Middleware returning 401 on catalog paths must block BOTH signed and unsigned exports.
	for _, signed := range []bool{true, false} {
		err := buildExportApp(signed, true).ExportStatic(t.Context(), t.TempDir(), "")
		wantTrue(t, err != nil && strings.Contains(err.Error(), "401"), "expected 401 export failure for signed=", signed, "got:", err)
	}
}

// A registrar may work once only (sync.Once) or need a plugin's Init, so
// export must leave it to InitPlugins and refuse until that has run.
func testARDExportNeedsInitPlugins(t *testing.T) {
	t.Helper()
	pluginReady, calls := false, 0
	var once sync.Once
	fw := NewApp(
		WithConfig(AppConfig{BaseURL: "https://hdr.example"}),
		WithMCP(),
		WithMCPTools(func(s *mcp.Server) (err error) {
			calls++
			once.Do(func() { err = registerNamed("once_tool")(s) })
			return err
		}),
		WithMCPTools(func(s *mcp.Server) error {
			if !pluginReady {
				return nil
			}
			return registerNamed("ready_after_plugin")(s)
		}),
		WithARD(ARDConfig{}),
	)
	fw.RegisterPlugin(&initFlagPlugin{onInit: func() { pluginReady = true }})
	site := app.NewApp("late-reg-test")
	site.Register("/", &staticTestScreen{}, nil)
	fw.Mount(uihost.New(site))
	for range 2 {
		wantErrContains(t, fw.ExportStatic(t.Context(), t.TempDir(), ""), "call App.InitPlugins before App.ExportStatic")
	}
	wantEq(t, calls, 0, "registrar calls before InitPlugins")
	mustInit(t, fw)
	dir := t.TempDir()
	for range 2 {
		wantNoErr(t, fw.ExportStatic(t.Context(), dir, ""))
	}
	wantEq(t, calls, 1, "registrar calls after InitPlugins and two exports")
	for _, name := range []string{ARDCatalogPath, ARDManifestPath} {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		wantNoErr(t, err)
		for _, tool := range []string{"once_tool", "ready_after_plugin"} {
			checkContains(t, string(raw), `"`+tool+`"`)
			wantTrue(t, fw.MCP.HasTool(tool), tool+" is missing from the live server")
		}
	}
}

type initFlagPlugin struct{ onInit func() }

func (*initFlagPlugin) Name() string      { return "init-flag-plugin" }
func (p *initFlagPlugin) Init(*App) error { p.onInit(); return nil }

type weirdKey int

type cloneShape struct {
	Tags []string `json:"tags"`
}

func ardEntryWith(mut func(*ARDEntry)) func() {
	e := ARDEntry{Identifier: "urn:air:acme.example:a", Type: ARDTypeMCPServerCard, URL: "/a", Version: "1.0.0"}
	mut(&e)
	return func() { WithARD(ARDConfig{Entries: []ARDEntry{e}}) }
}

func ardTrustWith(mut func(*ARDTrustManifest)) func() {
	return ardEntryWith(func(e *ARDEntry) {
		tm := ARDTrustManifest{Contributor: "did:web:acme.example"}
		mut(&tm)
		e.TrustManifests = []ARDTrustManifest{tm}
	})
}

func ardSignatureWith(mut func(*ARDSignature)) func() {
	return ardTrustWith(func(tm *ARDTrustManifest) {
		tm.Subject = &ARDTrustSubject{Identifier: "urn:air:acme.example:a", Type: ARDTypeMCPServerCard, Digest: "sha256:ab"}
		tm.Signature = &ARDSignature{Signer: tm.Contributor, Profile: "jws", IssuedAt: "2026-12-01T00:00:00Z", JWS: "a..b"}
		mut(tm.Signature)
	})
}

func ardSubjectWith(mut func(*ARDTrustSubject)) func() {
	return ardTrustWith(func(tm *ARDTrustManifest) {
		tm.Subject = &ARDTrustSubject{Identifier: "urn:air:acme.example:a", Type: ARDTypeMCPServerCard, Digest: "sha256:ab"}
		mut(tm.Subject)
	})
}

func ardReferralWith(mut func(*ARDReferral)) func() {
	r := ARDReferral{Identifier: "urn:air:p.example:r", DisplayName: "P", URL: "https://p.example/ard"}
	mut(&r)
	return func() { WithARD(ARDConfig{Referrals: []ARDReferral{r}}) }
}

func pluginWith(mut func(*AgentPluginConfig)) func() {
	cfg := AgentPluginConfig{Name: "acme"}
	mut(&cfg)
	return func() { WithAgentPlugin(cfg) }
}

func pluginServer(name string, srv AgentPluginMCPServer) func() {
	return pluginWith(func(c *AgentPluginConfig) { c.MCPServers = map[string]AgentPluginMCPServer{name: srv} })
}

func rslWith(mut func(*RSLConfig, *RSLContent, *RSLPayment)) func() {
	cfg, c, p := RSLConfig{}, RSLContent{URL: "/"}, RSLPayment{}
	c.Licenses = []RSLLicense{{Payment: &p}}
	mut(&cfg, &c, &p)
	cfg.Contents = []RSLContent{c}
	return func() { WithRSL(cfg) }
}

func TestDiscoveryConfigRefusals(t *testing.T) {
	bad := string([]byte{0xff})
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	wantNoErr(t, err)
	remote := func(mut func(*AgentPluginMCPServer)) func() {
		s := AgentPluginMCPServer{Type: "sse", URL: "https://acme.example/sse"}
		mut(&s)
		return pluginServer("s", s)
	}
	stdio := func(mut func(*AgentPluginMCPServer)) func() {
		s := AgentPluginMCPServer{Type: "stdio", Command: "run"}
		mut(&s)
		return pluginServer("s", s)
	}
	didKey := func(k DIDWebKey) func() { return func() { WithDIDWeb(DIDWebConfig{Keys: []DIDWebKey{k}}) } }
	signing := func(base string, k ARDSigningKey) func() {
		return func() {
			_, _ = NewApp(WithConfig(AppConfig{BaseURL: base}), WithARD(ARDConfig{SigningKey: &k})).Prepare(t.Context())
		}
	}
	for _, tc := range []struct {
		want string
		fn   func()
	}{
		{"Publisher must be a valid DNS", func() { WithARD(ARDConfig{Publisher: "localhost"}) }},
		{"Publisher must be a valid DNS", func() { WithARD(ARDConfig{Publisher: "-bad.example"}) }},
		{"Publisher must be a valid DNS", func() { WithARD(ARDConfig{Publisher: "a_b.example"}) }},
		{"Publisher must be a valid DNS", func() { WithARD(ARDConfig{Publisher: strings.Repeat("a.", 130) + "example"}) }},
		{"Host.DisplayName must be valid UTF-8", func() { WithARD(ARDConfig{Host: &ARDHost{DisplayName: "A" + bad}}) }},
		{"RegistryPath contains disallowed", func() { WithARD(ARDConfig{RegistryPath: "/ard?x"}) }},
		{"Referrals[0].Identifier", ardReferralWith(func(r *ARDReferral) { r.Identifier = "nope" })},
		{"Referrals[0].DisplayName", ardReferralWith(func(r *ARDReferral) { r.DisplayName = " " })},
		{"Referrals[0].Type", ardReferralWith(func(r *ARDReferral) { r.Type = "text/html" })},
		{"Referrals[0].URL is required", ardReferralWith(func(r *ARDReferral) { r.URL = "" })},
		{"must be valid UTF-8", ardEntryWith(func(e *ARDEntry) { e.Description = bad })},
		{"Tags: invalid UTF-8", ardEntryWith(func(e *ARDEntry) { e.Tags = []string{bad} })},

		{"Subject: Identifier and Type are required", ardSubjectWith(func(s *ARDTrustSubject) { s.Type = "" })},
		{"must match the parent entry", ardSubjectWith(func(s *ARDTrustSubject) { s.Identifier = "urn:air:acme.example:b" })},
		{"Subject.URL", ardSubjectWith(func(s *ARDTrustSubject) { s.URL = "ftp://x" })},
		{"Subject.Version", ardSubjectWith(func(s *ARDTrustSubject) { s.Version = "2.0.0" })},
		{"Signer: must equal Contributor", ardSignatureWith(func(s *ARDSignature) { s.Signer = "did:web:other.example" })},
		{"Profile, IssuedAt, and JWS are required", ardSignatureWith(func(s *ARDSignature) { s.JWS = "" })},
		{"Signature.IssuedAt", ardSignatureWith(func(s *ARDSignature) { s.IssuedAt = "yesterday" })},
		{"Signature.ExpiresAt", ardSignatureWith(func(s *ARDSignature) { s.ExpiresAt = "2026-12-01T00:00:00" })},
		{"TrustSchema: Identifier and Version", ardTrustWith(func(m *ARDTrustManifest) { m.TrustSchema = &ARDTrustSchema{Identifier: "x"} })},
		{"AdditionalSignatures", ardTrustWith(func(m *ARDTrustManifest) { m.AdditionalSignatures = math.Inf(1) })},
		{"Attestations[0]: Type and absolute URI", ardTrustWith(func(m *ARDTrustManifest) { m.Attestations = []ARDAttestation{{Type: "SOC2"}} })},
		{"Attestations[0]: Size", ardTrustWith(func(m *ARDTrustManifest) {
			n := int64(-1)
			m.Attestations = []ARDAttestation{{Type: "SOC2", URI: "https://a.example/s", Size: &n}}
		})},
		{"Provenance[0]", ardTrustWith(func(m *ARDTrustManifest) { m.Provenance = []ARDProvenance{{Relation: "built"}} })},
		{`Extensions["x"]`, ardTrustWith(func(m *ARDTrustManifest) { m.Extensions = map[string]any{"x": math.NaN()} })},

		{"must not contain a fragment", remote(func(s *AgentPluginMCPServer) { s.URL += "#x" })},
		{"must not contain userinfo", remote(func(s *AgentPluginMCPServer) { s.URL = "https://u:p@acme.example/" })},
		{"must use https", remote(func(s *AgentPluginMCPServer) { s.URL = "http://acme.example/" })},
		{"URL is required", remote(func(s *AgentPluginMCPServer) { s.URL = " " })},
		{"stdio fields not permitted", remote(func(s *AgentPluginMCPServer) { s.Command = "run" })},
		{"invalid HTTP header name", remote(func(s *AgentPluginMCPServer) { s.Headers = map[string]string{"": "v"} })},
		{"invalid HTTP header name", remote(func(s *AgentPluginMCPServer) { s.Headers = map[string]string{"a b": "v"} })},
		{"invalid HTTP header value", remote(func(s *AgentPluginMCPServer) { s.Headers = map[string]string{"X-A": "v\r\nX-B: w"} })},
		{"case-insensitive duplicate", remote(func(s *AgentPluginMCPServer) { s.Headers = map[string]string{"X-A": "v", "x-a": "w"} })},
		{"Extensions namespace cannot be empty", remote(func(s *AgentPluginMCPServer) { s.Extensions = map[string]any{"": map[string]any{}} })},
		{"must be a JSON object", remote(func(s *AgentPluginMCPServer) { s.Extensions = map[string]any{"com.x": 1} })},
		{"Type must be streamable-http", remote(func(s *AgentPluginMCPServer) { s.Type = "grpc" })},
		{"MCPServers key cannot be empty", pluginServer(" ", AgentPluginMCPServer{Type: "stdio", Command: "run"})},
		{"URL/Headers not permitted", stdio(func(s *AgentPluginMCPServer) { s.URL = "https://a.example" })},
		{"Command must be a bare", stdio(func(s *AgentPluginMCPServer) { s.Command = "" })},
		{"Command must be a bare", stdio(func(s *AgentPluginMCPServer) { s.Command = "/bin/sh" })},
		{"Command must be a bare", stdio(func(s *AgentPluginMCPServer) { s.Command = "C:run" })},
		{"Command must be a bare", stdio(func(s *AgentPluginMCPServer) { s.Command = "./../run" })},
		{"Command must be a bare", stdio(func(s *AgentPluginMCPServer) { s.Command = `bin\run` })},
		{"Cwd must start with", stdio(func(s *AgentPluginMCPServer) { s.Cwd = "${PLUGIN_ROOT}/a/../../b" })},
		{"Cwd must start with", stdio(func(s *AgentPluginMCPServer) { s.Cwd = `./a\b` })},
		{"Cwd must start with", stdio(func(s *AgentPluginMCPServer) { s.Cwd = "./a\x00" })},
		{"invalid Name", func() { WithAgentPlugin(AgentPluginConfig{Name: "a_b"}) }},
		{"Author.URL", pluginWith(func(c *AgentPluginConfig) { c.Author = &AgentPluginAuthor{URL: "ftp://x"} })},
		{"Extensions namespace", pluginWith(func(c *AgentPluginConfig) { c.Extensions = map[string]map[string]any{" ": {}} })},
		{"non-nil JSON object", pluginWith(func(c *AgentPluginConfig) { c.Extensions = map[string]map[string]any{"com.x": nil} })},
		{"Skills[0].Name", pluginWith(func(c *AgentPluginConfig) { c.Skills = []AgentPluginSkill{{Name: "../x", Content: "c"}} })},
		{"duplicate skill", pluginWith(func(c *AgentPluginConfig) {
			c.Skills = []AgentPluginSkill{{Name: "x", Content: "c"}, {Name: "x", Content: "d"}}
		})},
		{"Content is required", pluginWith(func(c *AgentPluginConfig) { c.Skills = []AgentPluginSkill{{Name: "x"}} })},

		{"MaxAgeDays", rslWith(func(c *RSLConfig, _ *RSLContent, _ *RSLPayment) { c.MaxAgeDays = -1 })},
		{"Contents[0].URL is required", rslWith(func(_ *RSLConfig, c *RSLContent, _ *RSLPayment) { c.URL = " " })},
		{"Contents[0].LastMod", rslWith(func(_ *RSLConfig, c *RSLContent, _ *RSLPayment) { c.LastMod = "2026-12-01" })},
		{"at least one License", rslWith(func(_ *RSLConfig, c *RSLContent, _ *RSLPayment) { c.Licenses = nil })},
		{"Payment.Type", rslWith(func(_ *RSLConfig, _ *RSLContent, p *RSLPayment) { p.Type = "barter" })},
		{"Payment.Type is required", rslWith(func(_ *RSLConfig, _ *RSLContent, p *RSLPayment) { p.Amount = "1" })},
		{"Payment.Amount", rslWith(func(_ *RSLConfig, _ *RSLContent, p *RSLPayment) { p.Type, p.Amount = "use", "1." })},
		{"Payment.Amount", rslWith(func(_ *RSLConfig, _ *RSLContent, p *RSLPayment) { p.Type, p.Amount = "use", "-1" })},
		{"Currency requires Amount", rslWith(func(_ *RSLConfig, _ *RSLContent, p *RSLPayment) { p.Currency = "USD" })},

		{"PublicKey is nil", didKey(DIDWebKey{})},
		{"Keys[0]", didKey(DIDWebKey{PublicKey: "not a key"})},
		{"Keys[0]: KeyID", didKey(DIDWebKey{PublicKey: key.Public(), KeyID: "a#b"})},
		{"Keys[0]: KeyID", didKey(DIDWebKey{PublicKey: key.Public(), KeyID: "bad%zz"})},
		{"Services[0].ID", func() {
			WithDIDWeb(DIDWebConfig{Services: []DIDWebService{{ID: "#bad%2", Type: "T", ServiceEndpoint: "/x"}}})
		}},
		{"Services[0].ID", func() {
			WithDIDWeb(DIDWebConfig{Services: []DIDWebService{{ID: "did:web:acme.example#%", Type: "T", ServiceEndpoint: "/x"}}})
		}},
		{"unsupported purpose", didKey(DIDWebKey{PublicKey: key.Public(), Purposes: []string{"world-domination"}})},
		{"duplicate KeyID", func() {
			WithDIDWeb(DIDWebConfig{Keys: []DIDWebKey{{PublicKey: key.Public(), KeyID: "k"}, {PublicKey: key.Public(), KeyID: "k"}}})
		}},
		{"Domain must be a valid", func() { WithDIDWeb(DIDWebConfig{Domain: "acme.example:99999"}) }},
		{"Domain must be a valid", func() { WithDIDWeb(DIDWebConfig{Domain: "acme.example:080"}) }},
		{"AlsoKnownAs[0]", func() { WithDIDWeb(DIDWebConfig{AlsoKnownAs: []string{"https://a b.example"}}) }},
		{"AlsoKnownAs[0]", func() { WithDIDWeb(DIDWebConfig{AlsoKnownAs: []string{"/about"}}) }},
		{"Type and ServiceEndpoint are required", func() { WithDIDWeb(DIDWebConfig{Services: []DIDWebService{{ID: "#s", Type: "T"}}}) }},
		{"Services[0].ServiceEndpoint", func() {
			WithDIDWeb(DIDWebConfig{Services: []DIDWebService{{ID: "#s", Type: "T", ServiceEndpoint: []any{math.NaN()}}}})
		}},
		{"Payment.Amount", rslWith(func(_ *RSLConfig, _ *RSLContent, p *RSLPayment) { p.Type, p.Currency, p.Amount = "use", "USD", ".5" })},
		{"root-relative path or http(s) URL", remote(func(s *AgentPluginMCPServer) { s.URL = "https://[::1" })},
		{"SigningKey.Signer is nil", signing("https://acme.example", ARDSigningKey{})},
		{"SigningKey.KeyID", signing("https://acme.example", ARDSigningKey{Signer: key, KeyID: "a/b"})},
		{"SigningKey.KeyID", signing("https://acme.example", ARDSigningKey{Signer: key, KeyID: "bad%zz"})},
		{"whitespace or control", signing("https://acme.example/\x01", ARDSigningKey{Signer: key})},
		{"valid http(s) URL", signing("ftp://acme.example", ARDSigningKey{Signer: key})},
		{"valid DNS domain", signing("https://203.0.113.7", ARDSigningKey{Signer: key})},
	} {
		t.Run(tc.want, func(t *testing.T) { mustPanicContains(t, tc.want, tc.fn) })
	}
}

func TestDiscoveryConfigAccepts(t *testing.T) {
	wantTrue(t, isValidDIDKeyID("key%201"), "a well-formed escape was refused")
	for _, cwd := range []string{"${PLUGIN_ROOT}", "${PLUGIN_DATA}/cache", "./sub"} {
		pluginServer("s", AgentPluginMCPServer{Type: "stdio", Command: "./bin/run", Cwd: cwd})()
	}
	pluginServer("s", AgentPluginMCPServer{
		Type: "sse", URL: "http://localhost:9/sse", Headers: map[string]string{"X-A": "a\tb"}, Extensions: map[string]any{"com.x": map[string]any{"n": 1}},
	})()
	ardSignatureWith(func(s *ARDSignature) { s.ExpiresAt = "2027-12-01T00:00:00+02:00" })()
	ardSubjectWith(func(s *ARDTrustSubject) { s.URL, s.Version = "/a", "1.0.0" })()
	rslWith(func(_ *RSLConfig, c *RSLContent, p *RSLPayment) {
		c.LastMod, p.Type, p.Amount, p.Currency = "2026-12-01T00:00:00Z", "use", "0.25", "EUR"
	})()
}

func TestARDExtensionValuesAreJCSSafe(t *testing.T) {
	bad := string([]byte{0xff})
	big := int64(1) << 53
	num := 3
	type namedMap map[string]int
	type namedList []string
	for _, v := range []any{
		nil, true, "ok", 7, int64(-7), uint(7), uint64(7), float32(1.5), 2.5, json.Number("12"), json.Number("1.5e3"), &num, (*int)(nil),
		[]string{"a"}, [2]int{1, 2}, map[string]string{"a": "b"}, namedMap{"a": 1}, namedList{"a"}, []any{1, "a"}, json.RawMessage(`{"a":1}`), cloneShape{Tags: []string{"x"}},
	} {
		ardEntryWith(func(e *ARDEntry) { e.Extensions = map[string]any{"okf:v": v} })()
	}
	for _, v := range []any{
		bad, math.NaN(), float32(math.Inf(1)), int(big), -big, uint(big), uint64(big), json.Number(""), json.Number("9007199254740993"), json.Number("x"),
		[]string{bad}, map[string]string{"a": bad}, map[string]any{bad: 1}, map[weirdKey]int{1: 1}, json.RawMessage(`{"a":`), json.RawMessage(`{"a":1,"a":2}`),
		func() {}, make(chan int), complex(1, 2), struct{ F func() }{func() {}}, []any{[]any{math.NaN()}}, [1]float64{math.NaN()}, map[string]float64{"a": math.NaN()},
	} {
		t.Run(fmt.Sprintf("%T", v), func(t *testing.T) {
			mustPanicContains(t, "okf:v", ardEntryWith(func(e *ARDEntry) { e.Extensions = map[string]any{"okf:v": v} }))
		})
	}
	for v, ok := range map[any]bool{
		uint(7): true, uint64(7): true, float32(1): true, 1.5: true, json.Number("2"): true, nil: true,
		uint(big): false, uint64(big): false, math.Inf(1): false, float32(math.Inf(1)): false, json.Number("-"): false, bad: false,
	} {
		wantEq(t, isValidARDMetadataScalar(v), ok, fmt.Sprintf("metadata %T %v", v, v))
	}
}

func TestDiscoveryConfigIsDetachedFromTheCaller(t *testing.T) {
	size, tags := int64(9), []string{"kept"}
	type namedMap map[string][]string
	ext := map[string]any{
		"okf:bytes": []byte("kept"), "okf:strings": tags, "okf:map": map[string]string{"k": "kept"}, "okf:named": namedMap{"k": tags},
		"okf:ptr": &cloneShape{Tags: tags}, "okf:struct": cloneShape{Tags: tags}, "okf:list": []map[string]any{{"k": tags}},
		"okf:nilmap": map[string]any(nil), "okf:nillist": []any(nil), "okf:nilbytes": []byte(nil), "okf:nilptr": (*cloneShape)(nil), "okf:nilnamed": namedMap(nil),
		"okf:at": time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
	}
	methods := []string{"kept"}
	trust := ARDTrustManifest{
		Contributor: "did:web:acme.example", TrustSchema: &ARDTrustSchema{Identifier: "x", Version: "1", VerificationMethods: methods},
		Subject:      &ARDTrustSubject{Identifier: "urn:air:acme.example:a", Type: ARDTypeMCPServerCard, URL: "/a"},
		Attestations: []ARDAttestation{{Type: "SOC2", URI: "https://a.example/s", Size: &size}},
		Provenance:   []ARDProvenance{{Relation: "built", SourceID: "git"}}, Extensions: map[string]any{"okf:x": tags}, AdditionalSignatures: []any{"s"},
	}
	author := &AgentPluginAuthor{Name: "kept", URL: "/team"}
	words := []string{"kept"}
	plugin := AgentPluginConfig{
		Name: "acme", Version: "3.1.4", Author: author, Repository: "/src", PrivacyPolicyURL: "/privacy", TermsOfServiceURL: "https://acme.example/tos",
		Keywords: words, ArchivePath: "/acme.zip", MCPServers: map[string]AgentPluginMCPServer{"s": {Type: "sse", URL: "/sse"}},
	}
	a := startedApp(t, NewApp(
		WithConfig(AppConfig{Name: "Acme Co./x!", BaseURL: "https://acme.example"}),
		WithAgentPlugin(plugin),
		WithAgentSkills([]AgentSkillEntry{{Name: "Zip It", URL: "/zip.zip", Type: "archive"}, {Name: "no url"}}),
		WithARD(ARDConfig{
			RegistryPath: "/ard", Host: &ARDHost{DisplayName: "Acme Host", LogoURL: "/logo.png"},
			Entries: []ARDEntry{
				{Identifier: "urn:air:acme.example:a", Type: ARDTypeMCPServerCard, URL: "/a", Extensions: ext, TrustManifests: []ARDTrustManifest{trust}, Publisher: &ARDPublisher{Identifier: "did:web:acme.example", DisplayName: "Acme"}},
				{Identifier: "urn:air:acme.example:zip", Type: ARDTypeAgentPluginsZip, URL: "/acme.zip"},
			},
		}),
	))
	before := getOK(t, a, ARDManifestPath).Body.String()
	pluginBefore := getOK(t, a, AgentPluginManifestPath).Body.String()
	tags[0], methods[0], words[0], size, author.Name = "changed", "changed", "changed", 1, "changed"
	copy(ext["okf:bytes"].([]byte), "gone")
	ext["okf:map"].(map[string]string)["k"] = "changed"
	trust.Subject.URL, trust.Provenance[0].SourceID = "/changed", "changed"
	wantEq(t, getOK(t, a, ARDManifestPath).Body.String(), before)
	wantEq(t, getOK(t, a, AgentPluginManifestPath).Body.String(), pluginBefore)

	entries := map[string]map[string]any{}
	for _, raw := range unmarshalJSON[map[string]any](t, []byte(before))["entries"].([]any) {
		e := raw.(map[string]any)
		entries[e["identifier"].(string)] = e
	}
	manifest := entries["urn:air:acme.example:a"]["trustManifests"].([]any)[0].(map[string]any)
	checkAnyEq(t, manifest["subject"].(map[string]any)["url"], "https://acme.example/a")
	checkAnyEq(t, entries["urn:air:acme.example:a"]["publisher"].(map[string]any)["displayName"], "Acme")
	checkAnyEq(t, entries["urn:air:acme.example:zip"]["version"], "3.1.4")
	checkContains(t, entries["urn:air:acme.example:zip"]["digest"].(string), "sha256:")
	checkAnyEq(t, entries["urn:air:acme.example:skill/zip-it"]["type"], ARDTypeAgentSkillsZip)
	checkAnyEq(t, entries["urn:air:acme.example:registry/acme-co--x"]["displayName"], "Acme Host ARD Registry")
	wantEq(t, len(entries), 4)

	doc := unmarshalJSON[map[string]any](t, []byte(pluginBefore))
	checkAnyEq(t, doc["author"].(map[string]any)["url"], "https://acme.example/team")
	checkAnyEq(t, doc["repository"], "https://acme.example/src")
	checkAnyEq(t, doc["privacyPolicyUrl"], "https://acme.example/privacy")
	checkAnyEq(t, doc["termsOfServiceUrl"], "https://acme.example/tos")
	checkAnyEq(t, doc["keywords"].([]any)[0], "kept")
	srv := getOKJSON(t, a, AgentPluginMCPPath)["mcpServers"].(map[string]any)["s"].(map[string]any)
	checkAnyEq(t, srv["url"], "https://acme.example/sse")
}

type (
	jsonBlob    []byte
	jsonCode    [2]int
	jsonWords   []string
	jsonTable   map[string]int
	jsonLevel   int
	jsonPtrItem int
	jsonPtrPart struct{ N jsonPtrItem }
	jsonPtrByte byte
)

func (jsonCode) MarshalText() ([]byte, error)     { return []byte("code"), nil }
func (jsonWords) MarshalJSON() ([]byte, error)    { return []byte(`{"words":1}`), nil }
func (jsonTable) MarshalJSON() ([]byte, error)    { return []byte(`["table"]`), nil }
func (jsonLevel) MarshalText() ([]byte, error)    { return []byte("level"), nil }
func (*jsonPtrItem) MarshalJSON() ([]byte, error) { return []byte(`"item"`), nil }
func (*jsonPtrByte) MarshalText() ([]byte, error) { return []byte("byte"), nil }

func TestARDCloneEncodesLikeTheOriginal(t *testing.T) {
	item, level, blob, list := jsonPtrItem(1), jsonLevel(1), jsonBlob("hi"), []jsonPtrItem{1}
	arr := [1]jsonPtrItem{1}
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, v := range []any{
		nil, true, "s", 1, uint8(1), 1.5, float32(0.1), json.Number("1.50"), at, &at, []time.Time{at},
		[]byte("hi"), []byte(nil), []byte{}, jsonBlob("hi"), jsonBlob(nil), jsonBlob{}, &blob, []jsonBlob{blob}, [2]byte{1, 2}, []jsonPtrByte{1}, [1]jsonPtrByte{1},
		json.RawMessage(`{"a":1}`), json.RawMessage(nil), []json.RawMessage{json.RawMessage(`1`)},
		[2]int{1, 2}, jsonCode{1, 2}, &jsonCode{1, 2}, []jsonCode{{1, 2}}, map[string]jsonCode{"k": {1, 2}},
		[]string{"a"}, []string(nil), []string{}, jsonWords{"a"}, jsonWords(nil), &jsonWords{"a"}, []int{1}, [][]int{{1}, nil},
		map[string]string{"a": "b"}, map[string]string(nil), map[string]any(nil), map[string]int{"a": 1}, jsonTable{"a": 1}, jsonTable(nil), &jsonTable{"a": 1}, map[string]jsonTable{"k": nil},
		level, &level, []jsonLevel{1}, (*jsonLevel)(nil), (*int)(nil), (*cloneShape)(nil), []*jsonLevel{nil, &level},
		item, &item, list, &list, arr, &arr, [][1]jsonPtrItem{{1}}, map[string]jsonPtrItem{"k": 1}, map[string][]jsonPtrItem{"k": {1}},
		jsonPtrPart{1}, &jsonPtrPart{1}, []jsonPtrPart{{1}}, [1]jsonPtrPart{{1}}, &[1]jsonPtrPart{{1}}, map[string]jsonPtrPart{"k": {1}},
		cloneShape{Tags: []string{"<x>"}}, []cloneShape{{}}, []any{jsonCode{1, 2}, []any{blob}, nil}, []any(nil), map[string]any{"k": []any{&item}},
	} {
		want, err := json.Marshal(v)
		wantNoErr(t, err)
		got, err := json.Marshal(deepCloneJSONValue(v))
		wantNoErr(t, err)
		checkEq(t, string(got), string(want), fmt.Sprintf("%T", v))
	}
	words := jsonWords{"kept"}
	blobs := []jsonBlob{jsonBlob("kept")}
	clone := deepCloneJSONValue(map[string]any{"w": words, "b": blobs})
	before, _ := json.Marshal(clone)
	words[0], blobs[0][0] = "changed", 'X'
	after, _ := json.Marshal(clone)
	wantEq(t, string(after), string(before))
}

func TestARDSignedRegistryKeepsOneSnapshot(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	wantNoErr(t, err)
	other, _, err := ed25519.GenerateKey(rand.Reader)
	wantNoErr(t, err)
	ours := ARDTrustManifest{Contributor: "did:web:acme.example"}
	a := startedApp(t, NewApp(
		WithConfig(AppConfig{BaseURL: "https://acme.example"}),
		WithDIDWeb(DIDWebConfig{Keys: []DIDWebKey{{PublicKey: other, Purposes: []string{"authentication"}}}, AlsoKnownAs: []string{"https://acme.example/about"}}),
		WithARD(ARDConfig{
			RegistryPath: "/ard", DisableAutoEntries: true, Host: &ARDHost{DisplayName: "Acme"}, SigningKey: &ARDSigningKey{Signer: key},
			Entries: []ARDEntry{
				{Identifier: "urn:air:acme.example:signed", Type: "t", URL: "/a"},
				{Identifier: "urn:air:acme.example:inline", Type: "t", Data: map[string]any{"a": 1}},
				{Identifier: "urn:air:other.example:foreign", Type: "t", URL: "/b"},
				{Identifier: "urn:air:acme.example:already", Type: "t", URL: "/c", TrustManifests: []ARDTrustManifest{ours}},
			},
		}),
	))
	first := getOK(t, a, ARDManifestPath).Body.String()
	wantEq(t, getOK(t, a, ARDCatalogPath).Body.String(), first)
	doc := unmarshalJSON[map[string]any](t, []byte(first))
	checkAnyEq(t, doc["host"].(map[string]any)["identifier"], "did:web:acme.example")
	want := map[string]int{"signed": 1, "inline": 0, "foreign": 0, "already": 0}
	items := getOKJSON(t, a, "/ard/agents")["items"].([]any)
	wantEq(t, len(items), len(want))
	for _, raw := range items {
		e, got := raw.(map[string]any), 0
		manifests, _ := e["trustManifests"].([]any)
		for _, m := range manifests {
			if m.(map[string]any)["signature"] != nil {
				got++
			}
		}
		id := e["identifier"].(string)
		wantEq(t, got, want[id[strings.LastIndexByte(id, ':')+1:]], id)
	}
	did := getOKJSON(t, a, DIDWebPath)
	checkAnyEq(t, did["alsoKnownAs"].([]any)[0], "https://acme.example/about")
	wantEq(t, len(did["verificationMethod"].([]any)), 2)
	wantEq(t, len(did["authentication"].([]any)), 1)
}

func TestDiscoveryWithoutABaseURL(t *testing.T) {
	a := startedApp(t, NewApp(
		WithMCP(), WithAgentPlugin(AgentPluginConfig{Name: "acme"}),
		WithDIDWeb(DIDWebConfig{Domain: "Acme.example:8443", Services: []DIDWebService{{ID: "https://acme.example/svc", Type: "T", ServiceEndpoint: map[string]any{"uri": "https://acme.example/x"}}}}),
		WithNLWeb(NLWebConfig{Query: func(context.Context, NLWebRequest) ([]NLWebResult, error) { return []NLWebResult{{URL: "/a"}}, nil }}),
		WithARD(ARDConfig{
			Referrals: []ARDReferral{{Identifier: "urn:air:p.example:r", DisplayName: "P", URL: "https://p.example"}},
			Entries:   []ARDEntry{{Identifier: "urn:air:acme.example:card", Type: ARDTypeMCPServerCard, URL: "/.well-known/mcp/server-card.json"}},
		}),
	))
	cards := 0
	for _, raw := range getOKJSON(t, a, ARDManifestPath)["entries"].([]any) {
		if raw.(map[string]any)["type"] == ARDTypeMCPServerCard {
			cards++
		}
	}
	wantEq(t, cards, 1)
	did := getOKJSON(t, a, DIDWebPath)
	checkAnyEq(t, did["id"], "did:web:acme.example%3A8443")
	checkAnyEq(t, did["service"].([]any)[0].(map[string]any)["id"], "https://acme.example/svc")
	result := getOKJSON(t, a, "/ask?query=x", withHost("tenant.example:81"))["results"].([]any)[0].(map[string]any)
	checkAnyEq(t, result["site"], "tenant.example")
	checkAnyEq(t, result["url"], "http://tenant.example:81/a")
	for i := range 3 * maxAgentPluginArchiveCacheEntries {
		getOK(t, a, "/.well-known/agent-plugins/acme.zip", withHost(fmt.Sprintf("h%d.example", i)))
	}
	wantTrue(t, len(a.agentPluginCache.entries) <= maxAgentPluginArchiveCacheEntries, "one cached archive per Host header")
}

func TestDiscoveryHandlersAnswer404WhenOff(t *testing.T) {
	a := NewApp()
	for _, h := range []http.HandlerFunc{
		a.handleARDManifest, a.handleARDSearch, a.handleARDExplore, a.handleARDAgents, a.handleAgentPluginManifest, a.handleAgentPluginMCP, a.handleAgentPluginArchive,
		a.handleDIDWeb, a.handleNLWeb, a.handleRSL,
	} {
		rec := httptest.NewRecorder()
		h(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		checkStatus(t, rec, http.StatusNotFound)
	}
}

func TestARDRegistryRefusals(t *testing.T) {
	a := startedApp(t, NewApp(WithARD(ARDConfig{RegistryPath: "/ard", Referrals: []ARDReferral{{Identifier: "urn:air:p.example:r", DisplayName: "P", URL: "https://p.example"}}})))
	long := strings.Repeat("x", maxARDQueryTextBytes+1)
	many := func(n int, format string) string {
		parts := make([]string, n)
		for i := range parts {
			parts[i] = fmt.Sprintf(format, i)
		}
		return strings.Join(parts, ",")
	}
	search := func(query string) string { return `{"query":{"text":"x",` + query + `}}` }
	explore := func(facets string) string { return `{"resultType":{"facets":[` + facets + `]}}` }
	for _, tc := range []struct{ path, body, want string }{
		{"/ard/search", ` `, "could not be decoded"},
		{"/ard/search", `{`, "body ends before"},
		{"/ard/search", `{"query":{"text":"` + long + `"}}`, "query.text exceeds"},
		{"/ard/search", `{"query":{"text":"x"},"pageToken":"***"}`, "invalid pageToken"},
		{"/ard/search", `{"query":{"text":"x"},"pageToken":"` + strings.Repeat("A", 65) + `"}`, "invalid pageToken"},
		{"/ard/search", `{"query":{"text":"x"},"pageToken":"` + encodeARDPageToken(-1) + `"}`, "invalid pageToken"},
		{"/ard/search", search(`"filter":{"type":null}`), "cannot be null"},
		{"/ard/search", search(`"filter":{"type":{"a":1}}`), "scalar or array"},
		{"/ard/search", search(`"filter":{"type":[["a"]]}`), "array elements"},
		{"/ard/search", search(`"filter":{"":"a"}`), "cannot be empty"},
		{"/ard/search", search(`"filter":{` + many(maxARDFilterClauses+1, `"k%d":"a"`) + `}`), "too many filter clauses"},
		{"/ard/search", search(`"filter":{"type":[` + many(maxARDFilterValues+1, `"%d"`) + `]}`), "exceeds maximum of"},
		{"/ard/search", search(`"@context":{` + many(maxARDContextPrefixes+1, `"p%d":"u"`) + `}`), "@context exceeds"},
		{"/ard/search", search(`"@context":[{` + many(maxARDContextPrefixes, `"p%d":"u"`) + `},"` + ARDBaseContext + `"]`), "@context exceeds"},
		{"/ard/search", search(`"@context":` + strings.Repeat("[", 10) + strings.Repeat("]", 10)), "nesting too deep"},
		{"/ard/explore", `{}`, "resultType.facets is required"},
		{"/ard/explore", explore(``), "resultType.facets is required"},
		{"/ard/explore", explore(many(maxARDFacets+1, `{"field":"f%d"}`)), "too many facets"},
		{"/ard/explore", explore(`{"field":" "}`), "facet field is required"},
		{"/ard/explore", explore(`{"field":"type","limit":-1}`), "non-negative"},
		{"/ard/explore", `{"query":{"text":"` + long + `"},` + explore(`{"field":"type"}`)[1:], "query.text exceeds"},
		{"/ard/explore", `{"query":{"filter":{"$":"a"}},` + explore(`{"field":"type"}`)[1:], "must start with $"},
	} {
		rec := serveReq(t, a.router, http.MethodPost, tc.path, tc.body, withJSON())
		checkStatus(t, rec, http.StatusBadRequest)
		checkContains(t, decodeJSON[map[string]any](t, rec)["message"].(string), tc.want)
	}
	for _, q := range []string{"pageSize=0", "pageSize=x", "pageSize=101", "pageToken=***"} {
		checkStatus(t, serveReq(t, a.router, http.MethodGet, "/ard/agents?"+q, nil), http.StatusBadRequest)
	}
	checkStatus(t, serveReq(t, a.router, http.MethodPost, "/ard/search", "x", withHeader("Content-Type", "text/plain")), http.StatusUnsupportedMediaType)
}

func TestARDRegistryFiltersAndRanks(t *testing.T) {
	entry := func(id, name, desc string, mut func(*ARDEntry)) ARDEntry {
		e := ARDEntry{Identifier: id, DisplayName: name, Description: desc, Type: "t/" + name, URL: "/" + name}
		mut(&e)
		return e
	}
	a := startedApp(t, NewApp(WithARD(ARDConfig{DisableAutoEntries: true, RegistryPath: "/ard", Entries: []ARDEntry{
		entry("urn:air:a.example:one", "alpha", "translates whale song", func(e *ARDEntry) {
			e.Context = []any{map[string]string{"ex": "https://ex.example/ns#"}, ARDBaseContext}
			e.Tags, e.RepresentativeQueries = []string{"sea", "audio"}, []string{"decode whales"}
			e.Metadata, e.Extensions = map[string]any{"rank": 7, "live": true, "zone": "eu"}, map[string]any{"ex:kind": "marine"}
		}),
		entry("urn:air:b.example:two", "beta", "whale tracker", func(e *ARDEntry) {
			e.Context, e.Extensions = []string{ARDBaseContext}, map[string]any{"ard:kind": "chart"}
			e.Tags, e.Metadata = []string{"sea", "maps"}, map[string]any{"rank": 7.5, "zone": "us"}
		}),
		entry("https://c.example/three", "gamma", "maps of roads", func(e *ARDEntry) { e.Tags = []string{"maps"} }),
		entry("urn:air:v.example:old", "zeta1", "versioned", func(e *ARDEntry) { e.Version, e.UpdatedAt = "r1", "2026-12-02T00:00:00Z" }),
		entry("urn:air:v.example:old", "zeta2", "versioned", func(e *ARDEntry) { e.Version, e.UpdatedAt = "r2", "2026-12-01T00:00:00Z" }),
		entry("urn:air:v.example:undated", "eta1", "undated", func(e *ARDEntry) { e.Version = "r1" }),
		entry("urn:air:v.example:undated", "eta2", "undated", func(e *ARDEntry) { e.Version = "r2" }),
	}})))
	post := func(path, body string) map[string]any {
		t.Helper()
		rec := serveReq(t, a.router, http.MethodPost, path, body, withJSON())
		wantEq(t, rec.Code, http.StatusOK, body+rec.Body.String())
		return decodeJSON[map[string]any](t, rec)
	}
	for _, tc := range []struct{ query, want string }{
		{`"text":"decode whales"`, "alpha beta"},
		{`"text":"whale tracker"`, "beta alpha"},
		{`"text":"!!!"`, ""},
		{`"text":"` + strings.Repeat("zz ", maxARDQueryTokens) + `whale"`, ""},
		{`"text":"decode whales","filter":{"tags":["sea","sea"]}`, "alpha beta"},
		{`"text":"whale","filter":{"publisher":"a.example"}`, "alpha"},
		{`"text":"roads","filter":{"publisher":"c.example"}`, ""},
		{`"text":"whale","filter":{"$.metadata.rank":7}`, "alpha"},
		{`"text":"whale","filter":{"$.metadata.rank":"7"}`, ""},
		{`"text":"whale","filter":{"$.metadata.live":true}`, "alpha"},
		{`"text":"whale","filter":{"$.metadata.*":"us"}`, "beta"},
		{`"text":"whale","filter":{"$.metadata.zone.deeper.still":"us"}`, ""},
		{`"text":"whale","filter":{"tags":["audio"]}`, "alpha"},
		{`"text":"whale","filter":{"tags":[]}`, ""},
		{`"text":"whale","filter":{"https://ex.example/ns#kind":"marine"}`, "alpha"},
		{`"@context":["` + ARDBaseContext + `"],"text":"whale","filter":{"ard:tags":"audio"}`, "alpha"},
		{`"text":"whale","filter":{"https://agenticresourcediscovery.org/ns#kind":"chart"}`, "beta"},
		{`"text":"versioned"`, "zeta1"},
		{`"text":"undated"`, "eta1"},
	} {
		var names []string
		for _, r := range post("/ard/search", `{"query":{`+tc.query+`}}`)["results"].([]any) {
			names = append(names, r.(map[string]any)["displayName"].(string))
		}
		checkEq(t, strings.Join(names, " "), tc.want, tc.query)
	}

	page := post("/ard/search", `{"query":{"text":"whale"},"pageSize":1}`)
	rest := post("/ard/search", `{"query":{"text":"whale"},"pageSize":1,"pageToken":"`+page["pageToken"].(string)+`"}`)
	_, more := rest["pageToken"]
	wantFalse(t, more, "the last page must have no pageToken")
	wantTrue(t, page["results"].([]any)[0].(map[string]any)["identifier"] != rest["results"].([]any)[0].(map[string]any)["identifier"], "both pages hold the same entry")

	facets := post("/ard/explore", `{"query":{"text":"whale maps"},"resultType":{"facets":[{"field":"tags","limit":1},{"field":"$.tags[*]","minCount":3},{"field":"$.metadata.zone"},{"field":"https://agenticresourcediscovery.org/ns#kind"}]}}`)["facets"].(map[string]any)
	got, err := json.Marshal(facets)
	wantNoErr(t, err)
	wantEq(t, string(got), `{"$.metadata.zone":{"buckets":[{"count":1,"value":"eu"},{"count":1,"value":"us"}],"otherCount":0},"$.tags[*]":{"buckets":[],"otherCount":0},"https://agenticresourcediscovery.org/ns#kind":{"buckets":[{"count":1,"value":"chart"}],"otherCount":0},"tags":{"buckets":[{"count":2,"value":"maps"}],"otherCount":3}}`)
}

func TestARDPathProfile(t *testing.T) {
	for path, want := range map[string]string{
		`$.a.b_1`: "a|b_1", `$.a[*].*`: "a|*|*", `$["a b"]['it\'s']`: "a b|it's", `$['\\\/\b\f\n\r\t']`: "\\/\b\f\n\r\t",
		`$['\u00e9\ud83d\ude00']`: "é😀", `$.é`: "é",
	} {
		segs, err := parseARDPathProfile(path)
		wantNoErr(t, err, path)
		var names []string
		for _, s := range segs {
			if s.wildcard {
				s.name = "*"
			}
			names = append(names, s.name)
		}
		checkEq(t, strings.Join(names, "|"), want, path)
	}
	for path, want := range map[string]string{
		`$`: "must start with $", `$a`: "unexpected character", `$.`: "trailing dot", `$.1a`: "invalid shorthand", `$[0]`: "wildcard or quoted", `$[`: "wildcard or quoted",
		`$['a'`: "expected ']'", `$['a`: "unterminated", `$['a\`: "trailing escape", `$['\x']`: "unsupported escape", `$['\u12`: "truncated", `$['\uzzzz']`: "hex digits",
		`$['\ud83d']`: "unpaired", `$['\ude00\ude00']`: "unpaired", `$['\ud83d\u0041']`: "low surrogate", `$` + strings.Repeat(".a", maxARDPathSegments+1): "exceeds maximum",
	} {
		_, err := parseARDPathProfile(path)
		wantTrue(t, err != nil, "accepted "+path)
		checkContains(t, err.Error(), want, path)
	}
}

func TestARDSemverOrder(t *testing.T) {
	ordered := []string{
		"1.0.0-1", "1.0.0-2", "1.0.0-10", "1.0.0-alpha", "1.0.0-alpha.1", "1.0.0-alpha.beta", "1.0.0-beta", "1.0.0", "1.0.1", "1.2.0", "1.10.0+build.01", "2.0.0",
	}
	for i, x := range ordered {
		for j, y := range ordered {
			vx, okX := parseARDSemver(x)
			vy, okY := parseARDSemver(y)
			wantTrue(t, okX && okY, x+" or "+y+" did not parse")
			checkEq(t, compareARDSemver(vx, vy), cmp.Compare(i, j), x+" against "+y)
		}
	}
	for _, s := range []string{"", "1", "1.0", "01.0.0", "1.x.0", "1.0.99999999999999999999", "1.0.0-", "1.0.0-01", "1.0.0-a..b", "1.0.0-a_b", "1.0.0+", "1.0.0+a_b"} {
		_, ok := parseARDSemver(s)
		wantFalse(t, ok, "accepted "+s)
	}
}

func TestNLWebRequestRulesAndResultURLs(t *testing.T) {
	var seen NLWebRequest
	fail := false
	a := startedApp(t, NewApp(
		WithConfig(AppConfig{BaseURL: "https://acme.example/docs"}),
		WithRSL(RSLConfig{Path: "/rsl.xml", Contents: []RSLContent{{URL: "/", Licenses: []RSLLicense{{}}}, {URL: "https://cdn.example/", Licenses: []RSLLicense{{}}}}}),
		WithNLWeb(NLWebConfig{Site: "acme", Query: func(_ context.Context, req NLWebRequest) ([]NLWebResult, error) {
			if seen = req; fail {
				return nil, errors.New("secret detail")
			}
			return []NLWebResult{{}, {URL: "/a", Score: -4}, {URL: "https://x.example/b", Score: 400}, {URL: "javascript:alert(1)"}, {URL: "//x.example"}, {URL: "/a b"}}, nil
		}}),
	))
	rsl := getOK(t, a, "/rsl.xml").Body.String()
	checkContains(t, rsl, `url="/docs/"`)
	checkContains(t, rsl, `url="https://cdn.example/"`)
	long := strings.Repeat("x", maxNLWebQueryBytes+1)
	post := func(body string) *httptest.ResponseRecorder {
		return serveReq(t, a.router, http.MethodPost, "/ask", body, withJSON())
	}
	for _, tc := range []struct{ body, want string }{
		{`{"query":"` + long + `"}`, "query exceeds"},
		{`{"query":"x","decontextualized_query":"` + long + `"}`, "decontextualized_query exceeds"},
		{`{"query":"x","prev":["` + long + `"]}`, "prev item exceeds"},
		{`{"query":"x","prev":[` + strings.Repeat(`"a",`, maxNLWebPrevItems) + `"a"]}`, "maximum item count"},
		{`{"query":"x","prev":7}`, "prev must be"},
		{`{"query":"x","query_id":"` + strings.Repeat("q", maxNLWebQueryIDBytes+1) + `"}`, "invalid query_id"},
		{`{"query":`, "body ends before"},
	} {
		rec := post(tc.body)
		checkStatus(t, rec, http.StatusBadRequest)
		checkContains(t, decodeJSON[map[string]any](t, rec)["message"].(string), tc.want)
	}
	checkStatus(t, post(`{"query":"`+strings.Repeat("x", 1<<20)+`"}`), http.StatusRequestEntityTooLarge)
	checkStatus(t, serveReq(t, a.router, http.MethodPost, "/ask", "x", withHeader("Content-Type", "text/plain")), http.StatusUnsupportedMediaType)
	checkStatus(t, serveReq(t, a.router, http.MethodGet, "/ask?query=x&streaming=maybe", nil), http.StatusBadRequest)

	for req, want := range map[string]string{`"a, b"`: "a|b", `["a","b"]`: "a|b", `"[\"a\",\"b, c\"]"`: "a|b, c", `null`: "", `" "`: ""} {
		checkStatus(t, post(`{"query":"x","prev":`+req+`}`), http.StatusOK)
		checkEq(t, strings.Join(seen.Prev, "|"), want, req)
	}
	got := ""
	for _, raw := range decodeJSON[map[string]any](t, post(`{"query":"x"}`))["results"].([]any) {
		r := raw.(map[string]any)
		checkAnyEq(t, r["site"], "acme")
		got += fmt.Sprintf("%v %v\n", r["url"], r["score"])
	}
	wantEq(t, got, " 0\nhttps://acme.example/docs/a 0\nhttps://x.example/b 100\n 0\n 0\n 0\n")

	fail = true
	rec := post(`{"query":"x"}`)
	checkStatus(t, rec, http.StatusInternalServerError)
	wantFalse(t, strings.Contains(rec.Body.String(), "secret"), "the query error reached the caller")
}
