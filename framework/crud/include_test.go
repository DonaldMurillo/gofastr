package crud

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/framework/owner"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
)

func eachDialect(t *testing.T, fn func(t *testing.T, db *sql.DB)) {
	t.Run("sqlite", func(t *testing.T) { fn(t, setupDB(t)) })
	t.Run("postgres", func(t *testing.T) { fn(t, pgtest.DB(t)) })
}

func teamScope(team string) hook.HookFunc {
	return func(_ context.Context, data any) error {
		switch p := data.(type) {
		case *hook.ListPayload:
			p.AddWhere("team_id = $1", team)
		case *hook.GetPayload:
			p.AddWhere("team_id = $1", team)
		}
		return nil
	}
}

func maskField(field string) *hook.HookRegistry {
	reg := hook.NewHookRegistry()
	mask := func(_ context.Context, data any) error {
		switch p := data.(type) {
		case *hook.ListPayload:
			for _, r := range p.Results {
				r[field] = "MASKED"
			}
		case *hook.GetPayload:
			if p.Result != nil {
				p.Result[field] = "MASKED"
			}
		}
		return nil
	}
	reg.RegisterHook(hook.AfterList, mask)
	reg.RegisterHook(hook.AfterGet, mask)
	return reg
}

func wireKeysOf(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

type versionedReg struct{ m map[string]*entity.Entity }

func (r versionedReg) All() map[string]*entity.Entity {
	out := map[string]*entity.Entity{}
	for k, e := range r.m {
		out[strings.SplitN(k, "|", 2)[0]] = e
	}
	return out
}
func (r versionedReg) AllSorted() []*entity.Entity {
	out := make([]*entity.Entity, 0, len(r.m))
	for _, e := range r.m {
		out = append(out, e)
	}
	return out
}
func (r versionedReg) Get(name string) (*entity.Entity, error) {
	if e, ok := r.m[name+"|"]; ok {
		return e, nil
	}
	var found []*entity.Entity
	for k, e := range r.m {
		if strings.SplitN(k, "|", 2)[0] == name {
			found = append(found, e)
		}
	}
	if len(found) == 1 {
		return found[0], nil
	}
	if len(found) == 0 {
		return nil, errVerNotFound
	}
	return nil, errVerAmbiguous
}
func (r versionedReg) GetVersioned(name, version string) (*entity.Entity, error) {
	if e, ok := r.m[name+"|"+version]; ok {
		return e, nil
	}
	return nil, errVerNotFound
}

type constErr string

func (e constErr) Error() string { return string(e) }

const (
	errVerNotFound  = constErr("not found")
	errVerAmbiguous = constErr("ambiguous: multiple versions")
)

func mkRelEntity(name, version, targetName string) *entity.Entity {
	e := entity.Define(name, entity.EntityConfig{
		Table: name, Fields: []schema.Field{intField("id"), intField("author_id")},
		Relations: []entity.Relation{entity.BelongsTo("author", targetName, "author_id")},
	}.WithTimestamps(false))
	e.Version = version
	return e
}

func mkEntity(name, version string, fields []schema.Field) *entity.Entity {
	e := entity.Define(name, entity.EntityConfig{Table: name, Fields: fields}.WithTimestamps(false))
	e.Version = version
	return e
}

func listBody(t *testing.T, ch *CrudHandler, target string) (int, string) {
	t.Helper()
	rec := doHTTP(t, ch.List(), http.MethodGet, target, nil)
	return rec.Code, rec.Body.String()
}

func groupsGet(t *testing.T, ch *CrudHandler, target string, ctx func(context.Context) context.Context) (int, string) {
	t.Helper()
	rec := doHTTP(t, ch.List(), http.MethodGet, target, nil, withCtx(ctx))
	return rec.Code, rec.Body.String()
}

func projectNotes(t *testing.T, hooks map[string]*hook.HookRegistry) (projects, notes *CrudHandler) {
	t.Helper()
	pub := &entity.ExposureConfig{Public: true}
	hs, _, conn := newGraphHandlers(t, []entity.EntityConfig{
		entity.EntityConfig{Name: "projects", Table: "projects", Fields: []schema.Field{strField("id"), strField("team_id"), strField("name")},
			Relations: []entity.Relation{entity.HasMany("notes", "notes", "project_id")}, Exposure: pub}.WithTimestamps(false),
		entity.EntityConfig{Name: "notes", Table: "notes", Fields: []schema.Field{strField("id"), strField("project_id"), strField("team_id"), strField("body")},
			Relations: []entity.Relation{entity.BelongsTo("project", "projects", "project_id")}, Exposure: pub}.WithTimestamps(false),
	}, `CREATE TABLE projects (id TEXT PRIMARY KEY, team_id TEXT, name TEXT)`, `CREATE TABLE notes (id TEXT PRIMARY KEY, project_id TEXT, team_id TEXT, body TEXT)`)
	child := func(name string) *hook.HookRegistry { return hooks[name] }
	projects, notes = hs["projects"], hs["notes"]
	projects.ChildHooks, notes.ChildHooks = child, child
	seedRows(t, conn, "projects", []map[string]any{{"id": "p1", "team_id": "a", "name": "A-PROJECT"}, {"id": "p2", "team_id": "b", "name": "B-PROJECT-SECRET"}})
	seedRows(t, conn, "notes", []map[string]any{
		{"id": "n1", "project_id": "p1", "team_id": "a", "body": "A-NOTE"},
		{"id": "n2", "project_id": "p1", "team_id": "b", "body": "B-NOTE-SECRET"},
		{"id": "n3", "project_id": "p2", "team_id": "a", "body": "A-NOTE-2"},
	})
	return projects, notes
}

func groupsMembers(t *testing.T) (*CrudHandler, *sql.DB) {
	t.Helper()
	pub := &entity.ExposureConfig{Public: true}
	hs, _, conn := newGraphHandlers(t, []entity.EntityConfig{
		entity.EntityConfig{Name: "groups", Table: "groups", Fields: []schema.Field{strField("id"), strField("name")},
			Relations: []entity.Relation{entity.ManyToMany("members", "people", "memberships", "group_id", "person_id")}, Exposure: pub}.WithTimestamps(false),
		entity.EntityConfig{Name: "people", Table: "people", Fields: []schema.Field{strField("id"), strField("name")}, Exposure: pub}.WithTimestamps(false),
		entity.EntityConfig{Name: "memberships", Table: "memberships", Fields: []schema.Field{strField("id"), strField("group_id"), strField("person_id")},
			Exposure: &entity.ExposureConfig{Public: true, Access: entity.AccessControl{Read: "memberships.read"}}}.WithTimestamps(false),
	}, `CREATE TABLE groups (id TEXT PRIMARY KEY, name TEXT)`, `CREATE TABLE people (id TEXT PRIMARY KEY, name TEXT)`,
		`CREATE TABLE memberships (id TEXT PRIMARY KEY, group_id TEXT, person_id TEXT)`)
	seedRows(t, conn, "groups", []map[string]any{{"id": "g1", "name": "G"}})
	seedRows(t, conn, "people", []map[string]any{{"id": "u1", "name": "MEMBER-NAME"}})
	seedRows(t, conn, "memberships", []map[string]any{{"id": "m1", "group_id": "g1", "person_id": "u1"}})
	return hs["groups"], conn
}

func streamPostsHandler(t *testing.T) (*CrudHandler, stubRegistry) {
	t.Helper()
	ch, conn := newTestHandler(t, entity.EntityConfig{
		Name: "posts", Table: "posts", Fields: []schema.Field{strField("author_id"), strField("title"), strField("secret")},
		Relations: []entity.Relation{entity.BelongsTo("author", "authors", "author_id")},
	}.WithTimestamps(false), `CREATE TABLE posts (id TEXT PRIMARY KEY, author_id TEXT, title TEXT, secret TEXT)`, `CREATE TABLE authors (id TEXT PRIMARY KEY, name TEXT)`)
	reg := stubRegistry{byName: map[string]*entity.Entity{"posts": ch.Entity}}
	ch.Registry = reg
	seedRows(t, conn, "posts", []map[string]any{{"id": "p1", "author_id": "a1", "title": "hi", "secret": "topsecret"}})
	return ch, reg
}

func TestExplicitStreamWithResolvableIncludeRefused(t *testing.T) {
	ch, reg := streamPostsHandler(t)
	authors := entity.Define("authors", entity.EntityConfig{Name: "authors", Table: "authors", Fields: []schema.Field{strField("name")}}.WithTimestamps(false))
	authors.SetDB(ch.DB.(*sql.DB))
	reg.byName["authors"] = authors
	rec := doHTTP(t, ch.List(), http.MethodGet, "/posts?stream=true&include=author", nil, asUser("u1"))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "stream_include") {
		t.Fatalf("stream+include: %d %s, want 400 stream_include", rec.Code, rec.Body.String())
	}
}

func TestStreamWithIncludeRejected(t *testing.T) {
	ch, _ := streamPostsHandler(t)
	wantStatus(t, doHTTP(t, ch.List(), http.MethodGet, "/posts?stream=true&include=author", nil, asUser("u1")), http.StatusBadRequest)
}

func TestStreamWithAfterListRejected(t *testing.T) {
	ch, _ := streamPostsHandler(t)
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.AfterList, func(_ context.Context, d any) error {
		for _, r := range d.(*hook.ListPayload).Results {
			delete(r, "secret")
		}
		return nil
	})
	rec := doHTTP(t, ch.List(), http.MethodGet, "/posts?stream=true", nil, asUser("u1"))
	wantStatus(t, rec, http.StatusBadRequest)
	if strings.Contains(rec.Body.String(), "topsecret") {
		t.Fatalf("AfterList redaction bypassed: %s", rec.Body.String())
	}
}

type bytePivotDB struct{ *sql.DB }

func (d bytePivotDB) QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	return d.DB.QueryContext(ctx, "SELECT id, label, CAST(__parent_id AS BLOB) AS __parent_id FROM ("+q+")", args...)
}

func TestEagerLoadManyToManyByteParentKey(t *testing.T) {
	ch, conn, reg := covRelWorld(t)
	got, err := EagerLoad(t.Context(), bytePivotDB{conn}, ch.Entity, []entity.Relation{entity.ManyToMany("tags", "tags", "post_tags", "post_id", "tag_id")}, []string{"p1", "p2"}, reg)
	mustNoErr(t, err)
	if tags, _ := got["p1"]["tags"].([]map[string]any); len(tags) != 2 || got["p2"]["tags"] != nil {
		t.Fatalf("loaded tags = %v, want both tags on p1 only", got)
	}
}

func TestEagerLoadJoinsOnDeclaredKeys(t *testing.T) {
	conn := openTestDB(t,
		`CREATE TABLE skus (sku TEXT PRIMARY KEY, name TEXT)`, `CREATE TABLE lines (code TEXT PRIMARY KEY, sku_id TEXT)`,
		`CREATE TABLE tags (slug TEXT PRIMARY KEY, label TEXT, __parent_id TEXT)`, `CREATE TABLE line_tags (line_code TEXT, tag_slug TEXT)`)
	seedRows(t, conn, "skus", []map[string]any{{"sku": "k1", "name": "Bolt"}})
	seedRows(t, conn, "lines", []map[string]any{{"code": "l1", "sku_id": "k1"}})
	seedRows(t, conn, "tags", []map[string]any{{"slug": "t1", "label": "steel", "__parent_id": "metals"}})
	seedRows(t, conn, "line_tags", []map[string]any{{"line_code": "l1", "tag_slug": "t1"}})
	skus := entity.Define("skus", entity.EntityConfig{Fields: []schema.Field{strField("sku"), strField("name")}, PrimaryKey: []string{"sku"}}.WithTimestamps(false))
	tags := entity.Define("tags", entity.EntityConfig{Fields: []schema.Field{strField("slug"), strField("label"), strField("__parent_id")}, PrimaryKey: []string{"slug"}}.WithTimestamps(false))
	tagged := entity.ManyToMany("tags", "tags", "line_tags", "line_code", "tag_slug")
	tagged.ForeignKey = []string{"tag_slug"}
	lines := entity.Define("lines", entity.EntityConfig{
		Fields: []schema.Field{strField("code"), strField("sku_id")}, PrimaryKey: []string{"code"},
		Relations: []entity.Relation{entity.BelongsTo("sku", "skus", "sku_id"), tagged},
	}.WithTimestamps(false))
	got, err := EagerLoad(context.Background(), conn, lines, lines.Config.Relations, []string{"l1"}, stubRegistry{byName: map[string]*entity.Entity{"skus": skus, "tags": tags, "lines": lines}})
	mustNoErr(t, err)
	if sku, _ := got["l1"]["sku"].(map[string]any); sku["name"] != "Bolt" {
		t.Errorf("belongs_to sku = %v", got["l1"]["sku"])
	}
	if tagRows, _ := got["l1"]["tags"].([]map[string]any); len(tagRows) != 1 || tagRows[0]["label"] != "steel" || tagRows[0]["__parent_id"] != "metals" {
		t.Errorf("many_to_many tags = %v", got["l1"]["tags"])
	}
}

func TestEagerLoadRefusesCompositeParent(t *testing.T) {
	conn := openTestDB(t, `CREATE TABLE enrollments (student_id TEXT, course_id TEXT, PRIMARY KEY (student_id, course_id))`)
	ent := entity.Define("enrollments", entity.EntityConfig{
		Fields: []schema.Field{strField("student_id", true), strField("course_id", true)}, PrimaryKey: []string{"student_id", "course_id"},
		Relations: []entity.Relation{entity.HasMany("grades", "grades", "student_id")},
	}.WithTimestamps(false))
	if _, err := EagerLoad(context.Background(), conn, ent, ent.Config.Relations, []string{"s1\x1fc1"}); !errors.Is(err, entity.ErrCompositeKey) {
		t.Fatalf("composite parent err = %v, want ErrCompositeKey", err)
	}
}

func TestEagerLoadResolvesNameNotTable(t *testing.T) {
	conn := openTestDB(t, `CREATE TABLE stars (id TEXT PRIMARY KEY, name TEXT)`, `CREATE TABLE planets (id TEXT PRIMARY KEY, star_id TEXT, name TEXT)`)
	seedRows(t, conn, "stars", []map[string]any{{"id": "s1", "name": "Sol"}})
	seedRows(t, conn, "planets", []map[string]any{{"id": "p1", "star_id": "s1", "name": "Earth"}})
	planets := entity.Define("kepler_planet", entity.EntityConfig{Name: "kepler_planet", Table: "planets", Fields: []schema.Field{strField("star_id"), strField("name")}})
	stars := entity.Define("stars", entity.EntityConfig{Name: "stars", Table: "stars", Fields: []schema.Field{strField("name")}, Relations: []entity.Relation{entity.HasMany("planets", "kepler_planet", "star_id")}})
	got, err := EagerLoad(context.Background(), conn, stars, stars.Config.Relations, []string{"s1"}, stubRegistry{byName: map[string]*entity.Entity{"kepler_planet": planets, "stars": stars}})
	mustNoErr(t, err)
	if ps, _ := got["s1"]["planets"].([]map[string]any); len(ps) != 1 || ps[0]["name"] != "Earth" {
		t.Fatalf("planets = %v", got["s1"]["planets"])
	}
}

func nullFKWorld(t *testing.T) (*sql.DB, *CrudHandler, stubRegistry) {
	t.Helper()
	pub := &entity.ExposureConfig{Public: true}
	hs, reg, conn := newGraphHandlers(t, []entity.EntityConfig{
		entity.EntityConfig{Name: "authors", Table: "authors", Fields: []schema.Field{strField("name")}, Exposure: pub},
		entity.EntityConfig{Name: "posts", Table: "posts", Fields: []schema.Field{strField("author_id"), strField("title")},
			Relations: []entity.Relation{entity.BelongsTo("author", "authors", "author_id")}, Exposure: pub}.WithTimestamps(false),
	}, `CREATE TABLE posts (id TEXT PRIMARY KEY, author_id TEXT, title TEXT)`, `CREATE TABLE authors (id TEXT PRIMARY KEY, name TEXT)`)
	seedRows(t, conn, "authors", []map[string]any{{"id": "a1", "name": "alice"}})
	seedRows(t, conn, "posts", []map[string]any{{"id": "p1", "author_id": "a1", "title": "has author"}, {"id": "p2", "author_id": nil, "title": "orphan"}})
	return conn, hs["posts"], reg
}

func TestEagerLoadBelongsToNullFK(t *testing.T) {
	conn, ch, reg := nullFKWorld(t)
	got, err := EagerLoad(context.Background(), conn, ch.Entity, []entity.Relation{entity.BelongsTo("author", "authors", "author_id")}, []string{"p1", "p2"}, reg)
	mustNoErr(t, err)
	if author, _ := got["p1"]["author"].(map[string]any); author == nil || author["name"] != "alice" {
		t.Fatalf("p1 author = %v", author)
	}
	if _, present := got["p2"]["author"]; present {
		t.Errorf("NULL FK left author present: %v", got["p2"]["author"])
	}
}

func TestIncludeBelongsToNullFK(t *testing.T) {
	_, ch, _ := nullFKWorld(t)
	rec := doHTTP(t, ch.List(), http.MethodGet, "/posts?include=author", nil)
	wantStatus(t, rec, http.StatusOK)
	if body := rec.Body.String(); !strings.Contains(body, `"id":"p2"`) || strings.Contains(body, "converting NULL to string") {
		t.Fatalf("unexpected NULL FK response: %s", body)
	}
}

func checkEagerScope(t *testing.T, ctx context.Context, table, col, valA, valB string, scope *entity.ScopeConfig) {
	t.Helper()
	conn := openTestDB(t, `CREATE TABLE sp_posts (id TEXT PRIMARY KEY)`, fmt.Sprintf(`CREATE TABLE %s (id TEXT PRIMARY KEY, post_id TEXT, %s TEXT, body TEXT)`, table, col))
	seedRows(t, conn, table, []map[string]any{
		{"id": "r-a", "post_id": "p1", col: valA, "body": "A sees"},
		{"id": "r-b", "post_id": "p1", col: valB, "body": "B secret"},
	})
	child := entity.Define(table, entity.EntityConfig{Name: table, Table: table, Scope: scope, Fields: []schema.Field{strField("post_id"), strField(col), strField("body")}}.WithTimestamps(false))
	posts := entity.Define("sp_posts", entity.EntityConfig{Name: "sp_posts", Table: "sp_posts"}.WithTimestamps(false))
	got, err := EagerLoad(ctx, conn, posts, []entity.Relation{entity.HasMany(table, table, "post_id")}, []string{"p1"}, stubRegistry{byName: map[string]*entity.Entity{"sp_posts": posts, table: child}})
	mustNoErr(t, err)
	if rows, _ := got["p1"][table].([]map[string]any); len(rows) != 1 || rows[0]["id"] != "r-a" || rows[0]["body"] == "B secret" {
		t.Fatalf("SECURITY: eager scope leaked: %v", rows)
	}
}

func TestEagerLoadScopesTenant(t *testing.T) {
	checkEagerScope(t, tenant.SetTenantID(context.Background(), "tenant-A"), "stcomments", "tenant_id", "tenant-A", "tenant-B", &entity.ScopeConfig{MultiTenant: true})
}

func TestEagerLoadScopesOwner(t *testing.T) {
	installOwnerExtractor(t)
	checkEagerScope(t, signedIn("alice"), "sonotes", "user_id", "alice", "bob", &entity.ScopeConfig{OwnerField: "user_id"})
}

func wantScopedList(t *testing.T, ch *CrudHandler, target, shown, hidden string) {
	t.Helper()
	code, body := listBody(t, ch, target)
	if code != http.StatusOK || strings.Contains(body, hidden) || !strings.Contains(body, shown) {
		t.Fatalf("%s = %d %s, want %s without %s", target, code, body, shown, hidden)
	}
}

func TestIncludeRunsChildBeforeList(t *testing.T) {
	nh := hook.NewHookRegistry()
	nh.RegisterHook(hook.BeforeList, teamScope("a"))
	projects, _ := projectNotes(t, map[string]*hook.HookRegistry{"notes": nh})
	wantScopedList(t, projects, "/projects?include=notes", "A-NOTE", "B-NOTE-SECRET")
}

func TestIncludeToOneRunsBeforeGet(t *testing.T) {
	ph := hook.NewHookRegistry()
	ph.RegisterHook(hook.BeforeGet, teamScope("a"))
	_, notes := projectNotes(t, map[string]*hook.HookRegistry{"projects": ph})
	wantScopedList(t, notes, "/notes?include=project", "A-PROJECT", "B-PROJECT-SECRET")
}

func TestIncludeChildBeforeHookErrorFails(t *testing.T) {
	nh := hook.NewHookRegistry()
	nh.RegisterHook(hook.BeforeList, func(context.Context, any) error { return errors.New("scope service down") })
	projects, _ := projectNotes(t, map[string]*hook.HookRegistry{"notes": nh})
	if code, body := listBody(t, projects, "/projects?include=notes"); code == http.StatusOK || strings.Contains(body, "NOTE") {
		t.Fatalf("include ran past failing BeforeList: %d %s", code, body)
	}
}

func TestNestedFilterRunsChildBeforeList(t *testing.T) {
	nh := hook.NewHookRegistry()
	nh.RegisterHook(hook.BeforeList, teamScope("a"))
	projects, _ := projectNotes(t, map[string]*hook.HookRegistry{"notes": nh})
	code, body := listBody(t, projects, "/projects?notes.body=B-NOTE-SECRET")
	if code != http.StatusOK || len(decodeListResponse(t, body).Data) != 0 {
		t.Fatalf("hidden note matched: %d %s", code, body)
	}
	if _, body = listBody(t, projects, "/projects?notes.body=A-NOTE"); len(decodeListResponse(t, body).Data) != 1 {
		t.Fatalf("in-scope note missed: %s", body)
	}
}

func TestPivotReadGateRBAC(t *testing.T) {
	ch, _ := groupsMembers(t)
	denied := func(ctx context.Context) context.Context {
		return access.WithRoles(access.WithPolicy(ctx, access.NewRolePolicy()), []string{"staff"})
	}
	for _, target := range []string{"/groups?include=members", "/groups?members.id=u1"} {
		if code, body := groupsGet(t, ch, target, denied); code != http.StatusForbidden || strings.Contains(body, "MEMBER-NAME") {
			t.Errorf("%s = %d %s, want 403", target, code, body)
		}
	}
	if code, body := groupsGet(t, ch, "/groups?include=members", func(ctx context.Context) context.Context { return ctxWithGrant(ctx, "memberships.read") }); code != http.StatusOK || !strings.Contains(body, "MEMBER-NAME") {
		t.Fatalf("granted caller: %d %s", code, body)
	}
}

func TestPivotReadGateTokenScope(t *testing.T) {
	ch, _ := groupsMembers(t)
	scoped := func(ctx context.Context) context.Context {
		return access.WithHeldScopes(ctxWithGrant(ctx, "memberships.read"), []string{"groups:read", "people:read"})
	}
	for _, target := range []string{"/groups?include=members", "/groups?members.id=u1"} {
		if code, body := groupsGet(t, ch, target, scoped); code != http.StatusForbidden || strings.Contains(body, "MEMBER-NAME") {
			t.Errorf("%s = %d %s, want 403", target, code, body)
		}
	}
}

func TestIncludeM2MRunsChildBeforeList(t *testing.T) {
	ch, conn := groupsMembers(t)
	seedRows(t, conn, "people", []map[string]any{{"id": "u2", "name": "HIDDEN-MEMBER"}})
	seedRows(t, conn, "memberships", []map[string]any{{"id": "m2", "group_id": "g1", "person_id": "u2"}})
	ph := hook.NewHookRegistry()
	ph.RegisterHook(hook.BeforeList, func(_ context.Context, d any) error {
		d.(*hook.ListPayload).AddWhere("name != $1", "HIDDEN-MEMBER")
		return nil
	})
	ch.ChildHooks = func(name string) *hook.HookRegistry {
		if name == "people" {
			return ph
		}
		return nil
	}
	granted := func(ctx context.Context) context.Context { return ctxWithGrant(ctx, "memberships.read") }
	if code, body := groupsGet(t, ch, "/groups?include=members", granted); code != http.StatusOK || !strings.Contains(body, "MEMBER-NAME") || strings.Contains(body, "HIDDEN-MEMBER") {
		t.Fatalf("include=members: %d %s", code, body)
	}
	if _, body := groupsGet(t, ch, "/groups?members.id=u2", granted); len(decodeListResponse(t, body).Data) != 0 {
		t.Fatalf("members.id=u2 matched hidden member: %s", body)
	}
}

func TestChildHooksPanicFailsClosed(t *testing.T) {
	projects, _ := projectNotes(t, nil)
	projects.ChildHooks = func(string) *hook.HookRegistry { panic("registry gone") }
	for _, target := range []string{"/projects?include=notes", "/projects?notes.body=A-NOTE"} {
		if code, body := listBody(t, projects, target); code == http.StatusOK || strings.Contains(body, "NOTE") || strings.Contains(body, "PROJECT") {
			t.Errorf("%s = %d %s, want refusal", target, code, body)
		}
	}
}

func TestChildHookRefusalMatchesRoute(t *testing.T) {
	nh := hook.NewHookRegistry()
	nh.RegisterHook(hook.BeforeList, func(context.Context, any) error { return errors.New("notes are closed today") })
	projects, notes := projectNotes(t, map[string]*hook.HookRegistry{"notes": nh})
	notes.Hooks = nh
	wantCode, want := listBody(t, notes, "/notes")
	if wantCode != http.StatusBadRequest {
		t.Fatalf("direct route = %d %s", wantCode, want)
	}
	for _, target := range []string{"/projects?include=notes", "/projects?notes.body=x"} {
		if code, body := listBody(t, projects, target); code != wantCode || body != want {
			t.Errorf("%s = %d %s, want %d %s", target, code, body, wantCode, want)
		}
	}
}

func TestToOneIDlessBeforeGetIs400(t *testing.T) {
	ph := hook.NewHookRegistry()
	ph.RegisterHook(hook.BeforeGet, func(_ context.Context, d any) error {
		if p, ok := d.(*hook.GetPayload); ok && p.ID == "" {
			return errors.New("project reads need an id")
		}
		return nil
	})
	_, notes := projectNotes(t, map[string]*hook.HookRegistry{"projects": ph})
	if code, body := listBody(t, notes, "/notes?include=project"); code != http.StatusBadRequest || !strings.Contains(body, `"error":"project reads need an id"`) {
		t.Fatalf("ID-less BeforeGet = %d %s", code, body)
	}
}

func TestScopedFilterHiddenFieldRejected(t *testing.T) {
	fields := []schema.Field{{Name: "name"}, {Name: "password_hash", Hidden: true}}
	_, err := parseScopedFilters("name=alice", fields, "author")
	mustNoErr(t, err)
	_, absentErr := parseScopedFilters("no_such_field=x", fields, "author")
	mustErr(t, absentErr)
	for _, expr := range []string{"password_hash=x", "password_hash_like=SEC%", "password_hash_in=a|b", "password_hash_gte=0"} {
		if _, err := parseScopedFilters(expr, fields, "author"); err == nil || len(err.Error()) == 0 || len(absentErr.Error()) == 0 {
			t.Errorf("scoped filter %q on hidden field = %v", expr, err)
		}
	}
}

func TestIncludeNearMissNamesRelation(t *testing.T) {
	comments := entity.Define("comments", entity.EntityConfig{
		Name: "comments", Table: "comments", Fields: []schema.Field{{Name: "body", Type: schema.Text}},
		Relations: []entity.Relation{entity.BelongsTo("issue_id", "issues", "issue_id"), entity.BelongsTo("author", "users", "author_id")},
	}.WithTimestamps(false))
	reg := stubRegistry{byName: map[string]*entity.Entity{"comments": comments}}
	for inc, want := range map[string]string{"issue": `did you mean "issue_id"?`, "issues": `did you mean "issue_id"?`, "user": `did you mean "author"?`, "users": `did you mean "author"?`} {
		if _, err := parseIncludeTreeQ(url.Values{"include": {inc}}, comments, reg); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("include=%s err=%v, want %s", inc, err, want)
		}
	}
	if _, err := parseIncludeTreeQ(url.Values{"include": {"xyz"}}, comments, reg); err == nil || strings.Contains(err.Error(), "did you mean") {
		t.Errorf("include=xyz err=%v", err)
	}
}

func checkRepeatedIncludeHooks(t *testing.T, rel entity.Relation, wrap func(map[string]any) any, wantGets int) {
	t.Helper()
	child := rhEntity(t, "kids")
	parent := rhEntity(t, "parents", rel)
	registry := hook.NewHookRegistry()
	lists, gets := 0, 0
	registry.RegisterHook(hook.AfterList, func(_ context.Context, payload any) error {
		lists++
		if rows := payload.(*hook.ListPayload).Results; len(rows) != 2 {
			t.Errorf("AfterList got %d rows, want 2", len(rows))
		}
		return nil
	})
	registry.RegisterHook(hook.AfterGet, func(context.Context, any) error { gets++; return nil })
	children := []map[string]any{{"id": "k1"}, {"id": "k2"}}
	rows := []map[string]any{{"id": 0, "kids": wrap(children[0])}, {"id": 1, "kids": wrap(children[1])}}
	rows = append(rows, rows[0])
	mustNoErr(t, rhHandler(t, parent, "kids", registry).applyChildReadHooks(WithReadHooks(context.Background()), []*IncludeNode{rhNode(child, rel), rhNode(child, rel)}, rows))
	if lists != 1 || gets != wantGets {
		t.Errorf("lists=%d gets=%d, want 1, %d", lists, gets, wantGets)
	}
}

func TestRepeatedIncludeHooksOnce(t *testing.T) {
	checkRepeatedIncludeHooks(t, entity.HasMany("kids", "kids", "parent_id"), func(m map[string]any) any { return []map[string]any{m} }, 0)
	checkRepeatedIncludeHooks(t, entity.BelongsTo("kids", "kids", "kid_id"), func(m map[string]any) any { return m }, 2)
}

func TestScopedINAliasTermsAreANDed(t *testing.T) {
	fields := []schema.Field{{Name: "author_id", Type: schema.Int, WireName: "writer"}}
	fs, err := parseScopedFilters("author_id_in=1|2,writer_in=3", fields, "comments")
	mustNoErr(t, err)
	if clause, args := filterClause(fs, 1); strings.Count(clause, " IN (") != 2 {
		t.Fatalf("rendered %q %v, want two IN lists", clause, args)
	}
	one, _ := parseScopedFilters("author_id_in=1|2", fields, "comments")
	if c, _ := filterClause(one, 1); strings.Count(c, " IN (") != 1 || !strings.Contains(c, "$1, $2") {
		t.Fatalf("single term rendered %q", c)
	}
}

func plainPostsCommentsWorld(t *testing.T, comments []map[string]any) *CrudHandler {
	t.Helper()
	hs, _, conn := newGraphHandlers(t, []entity.EntityConfig{
		makeEntityConfig("posts", "posts", "", []schema.Field{strField("title")}, func(c *entity.EntityConfig) {
			c.Relations = []entity.Relation{entity.HasMany("comments", "comments", "post_id")}
		}),
		makeEntityConfig("comments", "comments", "", []schema.Field{strField("post_id", true), strField("status"), strField("body")}),
	}, `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT)`, `CREATE TABLE comments (id TEXT PRIMARY KEY, post_id TEXT NOT NULL, status TEXT, body TEXT)`)
	seedRows(t, conn, "posts", []map[string]any{{"id": "p1", "title": "post"}})
	seedRows(t, conn, "comments", comments)
	return hs["posts"]
}

func TestInclude_MultiValueINReturnsAllMatches(t *testing.T) {
	ch := plainPostsCommentsWorld(t, []map[string]any{
		{"id": "c1", "post_id": "p1", "status": "published", "body": "pub"},
		{"id": "c2", "post_id": "p1", "status": "draft", "body": "draft"},
		{"id": "c3", "post_id": "p1", "status": "archived", "body": "arch"},
	})
	rec := doHTTP(t, ch.List(), http.MethodGet, "/posts?include=comments(status_in=published|draft)", nil, asUser("u1"))
	wantStatus(t, rec, http.StatusOK)
	if body := rec.Body.String(); !strings.Contains(body, `"pub"`) || !strings.Contains(body, `"draft"`) || strings.Contains(body, `"arch"`) {
		t.Errorf("multi-value _in body=%s", body)
	}
}

func TestInclude_MultiValueINNode(t *testing.T) {
	conn := openTestDB(t, `CREATE TABLE posts (id TEXT PRIMARY KEY)`, `CREATE TABLE comments (id TEXT PRIMARY KEY, post_id TEXT, status TEXT)`)
	seedRows(t, conn, "posts", []map[string]any{{"id": "p1"}})
	seedRows(t, conn, "comments", []map[string]any{{"id": "c1", "post_id": "p1", "status": "a"}, {"id": "c2", "post_id": "p1", "status": "b"}, {"id": "c3", "post_id": "p1", "status": "c"}})
	commentsEnt := entity.Define("comments", entity.EntityConfig{Name: "comments", Table: "comments", Fields: []schema.Field{strField("post_id"), strField("status")}})
	parsed, err := parseScopedFilters("status_in=a|b", commentsEnt.GetFields(), "comments")
	mustNoErr(t, err)
	node := &IncludeNode{Name: "comments", Relation: entity.HasMany("comments", "comments", "post_id"), Target: commentsEnt, Filters: parsed}
	result := map[string]map[string]any{"p1": {}}
	mustNoErr(t, loadIncludeNode(context.Background(), conn, "posts", []string{"id"}, node, []string{"p1"}, result, newIncludeBudget()))
	if got, _ := result["p1"]["comments"].([]map[string]any); len(got) != 2 {
		t.Fatalf("status_in=a|b returned %d comments, want 2", len(got))
	}
}

func TestIncludeRepeatedRelationKeepsFilters(t *testing.T) {
	ch := plainPostsCommentsWorld(t, []map[string]any{{"id": "c1", "post_id": "p1", "status": "draft"}, {"id": "c2", "post_id": "p1", "status": "archived"}})
	rec := doHTTP(t, ch.List(), http.MethodGet, "/posts?include=comments(status=draft),comments(status=archived)", nil, asUser("u1"))
	wantStatus(t, rec, http.StatusOK)
	if body := rec.Body.String(); !strings.Contains(body, `"draft"`) || !strings.Contains(body, `"archived"`) {
		t.Fatalf("merged include missing rows: %s", body)
	}
}

func TestIncludeRepeatedRelationNoDuplicates(t *testing.T) {
	ch := plainPostsCommentsWorld(t, []map[string]any{
		{"id": "both1", "post_id": "p1", "status": "draft", "body": "x"},
		{"id": "draft1", "post_id": "p1", "status": "draft", "body": "y"},
		{"id": "body1", "post_id": "p1", "status": "live", "body": "x"},
	})
	rec := doHTTP(t, ch.List(), http.MethodGet, "/posts?include=comments(status=draft),comments(body=x)", nil, asUser("u1"))
	wantStatus(t, rec, http.StatusOK)
	for _, id := range []string{"both1", "draft1", "body1"} {
		if got := strings.Count(rec.Body.String(), `"`+id+`"`); got != 1 {
			t.Errorf("%s appears %d times, want 1", id, got)
		}
	}
}

func TestIncludeNestedRepeatNoDuplicates(t *testing.T) {
	hs, _, conn := newGraphHandlers(t, []entity.EntityConfig{
		makeEntityConfig("nest_posts", "nest_posts", "", []schema.Field{strField("title")}, func(c *entity.EntityConfig) {
			c.Relations = []entity.Relation{entity.HasMany("comments", "nest_comments", "post_id")}
		}),
		makeEntityConfig("nest_comments", "nest_comments", "", []schema.Field{strField("post_id", true)}, func(c *entity.EntityConfig) {
			c.Relations = []entity.Relation{entity.HasMany("replies", "nest_replies", "comment_id")}
		}),
		makeEntityConfig("nest_replies", "nest_replies", "", []schema.Field{strField("comment_id", true), strField("status"), strField("body")}),
	}, `CREATE TABLE nest_posts (id TEXT PRIMARY KEY, title TEXT)`, `CREATE TABLE nest_comments (id TEXT PRIMARY KEY, post_id TEXT NOT NULL)`,
		`CREATE TABLE nest_replies (id TEXT PRIMARY KEY, comment_id TEXT NOT NULL, status TEXT, body TEXT)`)
	seedRows(t, conn, "nest_posts", []map[string]any{{"id": "p1", "title": "post"}})
	seedRows(t, conn, "nest_comments", []map[string]any{{"id": "c1", "post_id": "p1"}})
	seedRows(t, conn, "nest_replies", []map[string]any{
		{"id": "both1", "comment_id": "c1", "status": "draft", "body": "x"},
		{"id": "draft1", "comment_id": "c1", "status": "draft", "body": "y"},
	})
	rec := doHTTP(t, hs["nest_posts"].List(), http.MethodGet, "/nest_posts?include=comments.replies(status=draft),comments.replies(body=x)", nil, asUser("u1"))
	wantStatus(t, rec, http.StatusOK)
	for _, id := range []string{"both1", "draft1"} {
		if got := strings.Count(rec.Body.String(), `"`+id+`"`); got != 1 {
			t.Errorf("reply %s appears %d times, want 1", id, got)
		}
	}
}

func TestIncludeRepeatKeepsItsOwnNode(t *testing.T) {
	ch := plainPostsCommentsWorld(t, []map[string]any{
		{"id": "dr1", "post_id": "p1", "status": "draft"},
		{"id": "ar1", "post_id": "p1", "status": "archived"},
		{"id": "li1", "post_id": "p1", "status": "live"},
	})
	for inc, want := range map[string][]string{
		"comments(status=draft),comments(status=archived),comments(status=archived)": {"dr1", "ar1"},
		"comments(status=draft),comments":                                            {"dr1", "ar1", "li1"},
	} {
		rec := doHTTP(t, ch.List(), http.MethodGet, "/posts?include="+inc, nil, asUser("u1"))
		wantStatus(t, rec, http.StatusOK)
		for _, id := range want {
			if got := strings.Count(rec.Body.String(), `"`+id+`"`); got != 1 {
				t.Errorf("%s: %s count=%d, want 1", inc, id, got)
			}
		}
	}
}

func findRowByID(rows []map[string]any, id string) map[string]any {
	for _, r := range rows {
		if r["id"] == id {
			return r
		}
	}
	return nil
}

func TestInProcessIncludeFilterVerbatim(t *testing.T) {
	ch, conn, _ := covRelWorld(t)
	seedRows(t, conn, "comments", []map[string]any{
		{"id": "c3", "post_id": "p2", "body": "hello world"}, {"id": "c4", "post_id": "p2", "body": "a+b"},
		{"id": "c5", "post_id": "p2", "body": "x#y"}, {"id": "c6", "post_id": "p2", "body": "a b"},
	})
	for _, body := range []string{"hello world", "a+b", "x#y"} {
		t.Run(body, func(t *testing.T) {
			rows, err := ch.ListAll(context.Background(), ListOptions{Includes: []string{"comments(body=" + body + ")"}})
			mustNoErr(t, err)
			p2 := findRowByID(rows, "p2")
			if p2 == nil {
				t.Fatal("p2 missing")
			}
			if comments, _ := p2["comments"].([]map[string]any); len(comments) != 1 || comments[0]["body"] != body {
				t.Fatalf("attached %v, want %q", comments, body)
			}
		})
	}
	got, err := ch.GetOne(context.Background(), "p2", []string{"comments(body=hello world)"})
	mustNoErr(t, err)
	if comments, _ := got["comments"].([]map[string]any); len(comments) != 1 {
		t.Fatalf("GetOne attached %v", comments)
	}
	type post struct {
		ID string `json:"id"`
	}
	_, err = NewTypedQuery[post](ch).Include("comments(body=hello world)").Find(context.Background())
	mustNoErr(t, err)
}

const manyRows = 33000

func seedNumbered(t *testing.T, conn *sql.DB, insertSelect string, n int) {
	t.Helper()
	mustExec(t, conn, `WITH RECURSIVE seq(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM seq WHERE i < ?) `+insertSelect, n)
}

func assertRelated(t *testing.T, row map[string]any, want map[string]int) {
	t.Helper()
	for rel, n := range want {
		got := 0
		switch v := row[rel].(type) {
		case []map[string]any:
			got = len(v)
		case map[string]any:
			if v != nil {
				got = 1
			}
		}
		if got != n {
			t.Errorf("%v has %d related %s, want %d", row["id"], got, rel, n)
		}
	}
}

func TestListAllIncludesMoreRowsThanOneStatementBinds(t *testing.T) {
	ch, conn, reg := covRelWorld(t)
	ch.Registry = reg
	seedNumbered(t, conn, `INSERT INTO posts (id, title) SELECT printf('q%05d', i), 'bulk' FROM seq`, manyRows)
	seedRows(t, conn, "posts", []map[string]any{{"id": "z1", "title": "last", "author_id": "u1"}})
	seedRows(t, conn, "comments", []map[string]any{{"id": "c9", "post_id": "z1", "body": "late"}})
	seedRows(t, conn, "post_tags", []map[string]any{{"post_id": "z1", "tag_id": "t1"}})
	rows, err := ch.ListAll(t.Context(), ListOptions{Includes: []string{"author", "comments", "profile", "tags"}})
	mustNoErr(t, err)
	if len(rows) != manyRows+3 {
		t.Fatalf("got %d rows, want %d", len(rows), manyRows+3)
	}
	assertRelated(t, rows[0], map[string]int{"author": 1, "comments": 2, "profile": 1, "tags": 2})
	assertRelated(t, rows[2], map[string]int{"author": 0, "comments": 0, "profile": 0, "tags": 0})
	assertRelated(t, rows[len(rows)-1], map[string]int{"author": 1, "comments": 1, "profile": 0, "tags": 1})
}

func TestEagerLoadBindsManyParentsAndTargets(t *testing.T) {
	ch, conn, reg := covRelWorld(t)
	seedNumbered(t, conn, `INSERT INTO posts (id, title, author_id) SELECT 'q' || i, 'bulk', 'gone' || i FROM seq`, manyRows)
	ids := make([]string, 0, manyRows+3)
	ids = append(ids, "p1")
	for i := range manyRows {
		ids = append(ids, "q"+strconv.Itoa(i+1))
	}
	ids = append(ids, "p2", "p1")
	got, err := EagerLoad(t.Context(), conn, ch.Entity, ch.Entity.Config.Relations, ids, reg)
	mustNoErr(t, err)
	assertRelated(t, got["p1"], map[string]int{"author": 1, "comments": 2, "profile": 1, "tags": 2})
	assertRelated(t, got["p2"], map[string]int{"author": 1, "comments": 0, "profile": 0, "tags": 0})
	got["p1"]["author"].(map[string]any)["seen"] = true
	if got["p2"]["author"].(map[string]any)["seen"] != true {
		t.Error("two parents of one author got two copies")
	}
}

func TestEagerLoadBindsManyCompositeKeys(t *testing.T) {
	conn := openTestDB(t, `CREATE TABLE lines (id TEXT PRIMARY KEY, store TEXT, order_no TEXT)`)
	seedRows(t, conn, "lines", []map[string]any{{"id": "a", "store": "s1", "order_no": "0"}, {"id": "b", "store": "s1", "order_no": "17499"}})
	lines := entity.Define("lines", entity.EntityConfig{Fields: []schema.Field{strField("store"), strField("order_no")}}.WithTimestamps(false))
	ent := entity.Define("orders", entity.EntityConfig{
		Fields: []schema.Field{strField("store"), strField("no")}, PrimaryKey: []string{"store", "no"},
		Relations: []entity.Relation{{Type: entity.RelHasMany, Name: "lines", Entity: "lines", ForeignKey: []string{"store", "order_no"}}},
	}.WithTimestamps(false))
	ids := make([]string, 17500)
	for i := range ids {
		ids[i] = entity.JoinKey([]string{"s1", strconv.Itoa(i)})
	}
	got, err := EagerLoad(t.Context(), conn, ent, ent.Config.Relations, ids, stubRegistry{byName: map[string]*entity.Entity{"orders": ent, "lines": lines}})
	mustNoErr(t, err)
	for id, want := range map[string]int{ids[0]: 1, ids[1]: 0, ids[len(ids)-1]: 1} {
		assertRelated(t, got[id], map[string]int{"lines": want})
	}
}

func pivotHookWorld(t *testing.T, conn *sql.DB, hooks map[string]*hook.HookRegistry) (groups, memberships *CrudHandler) {
	t.Helper()
	mustExec(t, conn, `CREATE TABLE groups (id TEXT PRIMARY KEY, name TEXT)`)
	mustExec(t, conn, `CREATE TABLE people (id TEXT PRIMARY KEY, name TEXT)`)
	mustExec(t, conn, `CREATE TABLE memberships (id TEXT PRIMARY KEY, group_id TEXT, person_id TEXT, team_id TEXT)`)
	pub := &entity.ExposureConfig{Public: true}
	groupEnt := entity.Define("groups", entity.EntityConfig{Fields: []schema.Field{strField("id"), strField("name")},
		Relations: []entity.Relation{entity.ManyToMany("members", "people", "memberships", "group_id", "person_id")}, Exposure: pub}.WithTimestamps(false))
	peopleEnt := entity.Define("people", entity.EntityConfig{Fields: []schema.Field{strField("id"), strField("name")}, Exposure: pub}.WithTimestamps(false))
	memberEnt := entity.Define("memberships", entity.EntityConfig{Fields: []schema.Field{strField("id"), strField("group_id"), strField("person_id"), strField("team_id")}, Exposure: pub}.WithTimestamps(false))
	child := func(name string) *hook.HookRegistry { return hooks[name] }
	groups, memberships = cascadeHandler(conn, CaseSnake, groupEnt, peopleEnt, memberEnt), cascadeHandler(conn, CaseSnake, memberEnt, groupEnt, peopleEnt)
	groups.ChildHooks, memberships.ChildHooks = child, child
	pgSeed(t, conn, "groups", []map[string]any{{"id": "g1", "name": "G"}})
	pgSeed(t, conn, "people", []map[string]any{{"id": "u1", "name": "MEMBER-NAME"}, {"id": "u2", "name": "OTHER-TEAM-MEMBER"}, {"id": "u3", "name": "HIDDEN-PERSON"}})
	pgSeed(t, conn, "memberships", []map[string]any{
		{"id": "m1", "group_id": "g1", "person_id": "u1", "team_id": "a"},
		{"id": "m2", "group_id": "g1", "person_id": "u2", "team_id": "b"},
		{"id": "m3", "group_id": "g1", "person_id": "u3", "team_id": "a"},
	})
	return groups, memberships
}

func pivotTeamHooks() map[string]*hook.HookRegistry {
	reg := hook.NewHookRegistry()
	reg.RegisterHook(hook.BeforeList, teamScope("a"))
	return map[string]*hook.HookRegistry{"memberships": reg}
}

func TestIncludeM2MRunsPivotBeforeList(t *testing.T) {
	eachDialect(t, func(t *testing.T, conn *sql.DB) {
		groups, _ := pivotHookWorld(t, conn, pivotTeamHooks())
		wantScopedList(t, groups, "/groups?include=members", "MEMBER-NAME", "OTHER-TEAM-MEMBER")
	})
}

func TestNestedM2MRunsPivotBeforeList(t *testing.T) {
	eachDialect(t, func(t *testing.T, conn *sql.DB) {
		groups, _ := pivotHookWorld(t, conn, pivotTeamHooks())
		for id, want := range map[string]int{"u2": 0, "u1": 1} {
			code, body := listBody(t, groups, "/groups?members.id="+id)
			if code != http.StatusOK || len(decodeListResponse(t, body).Data) != want {
				t.Errorf("members.id=%s = %d %s, want %d", id, code, body, want)
			}
		}
	})
}

func TestM2MTargetAndPivotHooksCompose(t *testing.T) {
	eachDialect(t, func(t *testing.T, conn *sql.DB) {
		hooks := pivotTeamHooks()
		people := hook.NewHookRegistry()
		people.RegisterHook(hook.BeforeList, func(_ context.Context, d any) error {
			d.(*hook.ListPayload).AddWhere("name != $1", "HIDDEN-PERSON")
			return nil
		})
		hooks["people"] = people
		groups, _ := pivotHookWorld(t, conn, hooks)
		code, body := listBody(t, groups, "/groups?include=members(name_ne=nobody)")
		if code != http.StatusOK || !strings.Contains(body, "MEMBER-NAME") || strings.Contains(body, "OTHER-TEAM-MEMBER") || strings.Contains(body, "HIDDEN-PERSON") {
			t.Fatalf("include=members: %d %s", code, body)
		}
		for id, want := range map[string]int{"u1": 1, "u2": 0, "u3": 0} {
			if _, body := listBody(t, groups, "/groups?members.id="+id); len(decodeListResponse(t, body).Data) != want {
				t.Errorf("members.id=%s mismatch: %s", id, body)
			}
		}
		wantScopedList(t, groups, "/groups?cursor=&include=members&members.id=u1", "MEMBER-NAME", "OTHER-TEAM-MEMBER")
		if _, body := listBody(t, groups, "/groups?cursor=&members.id=u2"); strings.Contains(body, `"g1"`) {
			t.Fatalf("cursor page members.id=u2 matched g1: %s", body)
		}
	})
}

func TestPivotHookRefusalMatchesRoute(t *testing.T) {
	reg := hook.NewHookRegistry()
	reg.RegisterHook(hook.BeforeList, func(context.Context, any) error { return errors.New("memberships are closed today") })
	groups, memberships := pivotHookWorld(t, openTestDB(t), map[string]*hook.HookRegistry{"memberships": reg})
	memberships.Hooks = reg
	wantCode, want := listBody(t, memberships, "/memberships")
	if wantCode != http.StatusBadRequest {
		t.Fatalf("direct route = %d %s", wantCode, want)
	}
	for _, target := range []string{"/groups?include=members", "/groups?members.id=u1"} {
		if code, body := listBody(t, groups, target); code != wantCode || body != want {
			t.Errorf("%s = %d %s, want %d %s", target, code, body, wantCode, want)
		}
	}
}

func TestPivotHooksPanicFailsClosed(t *testing.T) {
	groups, _ := pivotHookWorld(t, openTestDB(t), nil)
	groups.ChildHooks = func(name string) *hook.HookRegistry {
		if name == "memberships" {
			panic("registry gone")
		}
		return nil
	}
	for _, target := range []string{"/groups?include=members", "/groups?members.id=u1"} {
		if code, body := listBody(t, groups, target); code == http.StatusOK || strings.Contains(body, "MEMBER") {
			t.Errorf("%s = %d %s, want refusal", target, code, body)
		}
	}
}

func TestInProcessM2MRunsPivotHooks(t *testing.T) {
	groups, _ := pivotHookWorld(t, openTestDB(t), pivotTeamHooks())
	ctx := WithReadHooks(context.Background())
	rows, err := groups.ListAll(ctx, ListOptions{Includes: []string{"members"}})
	mustNoErr(t, err)
	if got := fmt.Sprint(rows); strings.Contains(got, "OTHER-TEAM-MEMBER") || !strings.Contains(got, "MEMBER-NAME") {
		t.Fatalf("ListAll include=members: %s", got)
	}
	if n, err := groups.CountAll(ctx, ListOptions{NestedFilters: []NestedFilter{{Relation: "members", Field: "id", Op: filter.OpEq, Value: "u2"}}}); err != nil || n != 0 {
		t.Fatalf("CountAll members.id=u2 = %d, %v", n, err)
	}
}

func TestQualifiedThroughStillGatesPivot(t *testing.T) {
	groups, _ := pivotHookWorld(t, openTestDB(t), pivotTeamHooks())
	groups.Entity.Config.Relations[0].Through = "main.memberships"
	for _, target := range []string{"/groups?include=members", "/groups?members.id=u2"} {
		if code, body := listBody(t, groups, target); code == http.StatusOK || strings.Contains(body, "OTHER-TEAM-MEMBER") {
			t.Errorf("%s = %d %s, want refusal", target, code, body)
		}
	}
}

func TestIncludeAmbiguousPivotPhrased(t *testing.T) {
	students := entity.Define("students", entity.EntityConfig{
		Fields:    []schema.Field{strField("id")},
		Relations: []entity.Relation{entity.ManyToMany("courses", "courses", "enrollments", "student_id", "course_id")},
	}.WithTimestamps(false))
	students.Version = "/v1"
	courses := mkEntity("courses", "", []schema.Field{strField("id")})
	reg := versionedReg{m: map[string]*entity.Entity{
		"students|/v1": students, "courses|": courses,
		"enrollments|/v2": mkEntity("enrollments", "/v2", []schema.Field{strField("student_id"), strField("course_id")}),
		"enrollments|/v3": mkEntity("enrollments", "/v3", []schema.Field{strField("student_id"), strField("course_id")}),
	}}
	_, err := parseIncludeTreeQ(url.Values{"include": {"courses"}}, students, reg)
	mustErr(t, err)
	if _, code := i18n.ErrorText(context.Background(), err, reasonInvalidQuery); code != reasonIncludePivot.Code() {
		t.Fatalf("code = %q, want %q (%v)", code, reasonIncludePivot.Code(), err)
	}
}

type includedLines struct {
	orders, lines   *CrudHandler
	conn            *sql.DB
	orderID, lineID string
}

func forIncludedLines(t *testing.T, dueName, metaName string, meta any, fn func(t *testing.T, fx includedLines)) {
	eachDialect(t, func(t *testing.T, conn *sql.DB) {
		ctx := context.Background()
		lines := entity.Define("lines", entity.EntityConfig{
			Fields: []schema.Field{strField("order_id"), {Name: dueName, Type: schema.Date}, {Name: metaName, Type: schema.JSON}, {Name: "price", Type: schema.Decimal}},
		}.WithTimestamps(false))
		orders := entity.Define("orders", entity.EntityConfig{
			Fields: []schema.Field{strField("title")}, Relations: []entity.Relation{entity.HasMany("lines", "lines", "order_id")},
		}.WithTimestamps(false))
		for _, ent := range []*entity.Entity{orders, lines} {
			mustNoErr(t, migrate.MigrateEntity(conn, ent))
			ent.SetDB(conn)
		}
		reg := stubRegistry{byName: map[string]*entity.Entity{"orders": orders, "lines": lines}}
		fx := includedLines{orders: NewCrudHandler(orders, conn), lines: NewCrudHandler(lines, conn), conn: conn}
		fx.orders.Registry, fx.lines.Registry = reg, reg
		order, err := fx.orders.CreateOne(ctx, map[string]any{"title": "o"})
		mustNoErr(t, err)
		fx.orderID, _ = order["id"].(string)
		line, err := fx.lines.CreateOne(ctx, map[string]any{"order_id": fx.orderID, dueName: "2026-10-27", metaName: meta, "price": "12.5"})
		mustNoErr(t, err)
		fx.lineID, _ = line["id"].(string)
		fn(t, fx)
	})
}

func (fx includedLines) includedLine(t *testing.T) map[string]any {
	t.Helper()
	got, err := fx.orders.GetOne(context.Background(), fx.orderID, []string{"lines"})
	mustNoErr(t, err)
	rows, _ := got["lines"].([]map[string]any)
	if len(rows) != 1 {
		t.Fatalf("included lines = %#v, want 1", got["lines"])
	}
	return rows[0]
}

func (fx includedLines) directLine(t *testing.T) map[string]any {
	t.Helper()
	got, err := fx.lines.GetOne(context.Background(), fx.lineID, nil)
	mustNoErr(t, err)
	return got
}

func TestIncludedJSONKeepsStoredKeys(t *testing.T) {
	meta := map[string]any{"key_name": "v", "Outer": map[string]any{"inner_key": []any{map[string]any{"deep_key": true}}}}
	forIncludedLines(t, "due", "meta", meta, func(t *testing.T, fx includedLines) {
		key := fx.lines.convertKey("meta")
		direct, included := fx.directLine(t)[key], fx.includedLine(t)[key]
		if !reflect.DeepEqual(direct, meta) || !reflect.DeepEqual(included, direct) {
			t.Fatalf("meta direct=%#v included=%#v want=%#v", direct, included, meta)
		}
		_, err := fx.lines.UpdateOne(context.Background(), fx.lineID, map[string]any{"meta": included})
		mustNoErr(t, err)
		if after := fx.directLine(t)[key]; !reflect.DeepEqual(after, meta) {
			t.Fatalf("meta after resave = %#v, want %#v", after, meta)
		}
	})
}

func TestCountAllValidatesIncludePaths(t *testing.T) {
	forIncludedLines(t, "due", "meta", nil, func(t *testing.T, fx includedLines) {
		ctx := t.Context()
		for _, name := range []string{"nonexistent", "lines.nonexistent"} {
			opts := ListOptions{Includes: []string{name}}
			_, listErr := fx.orders.ListAll(ctx, opts)
			mustErr(t, listErr)
			if n, err := fx.orders.CountAll(ctx, opts); err == nil || err.Error() != listErr.Error() {
				t.Errorf("CountAll(%q) = (%d, %v), want %v", name, n, err, listErr)
			}
		}
		if n, err := fx.orders.CountAll(ctx, ListOptions{Includes: []string{"lines"}}); n != 1 || err != nil {
			t.Errorf("CountAll valid = (%d, %v), want (1, nil)", n, err)
		}
	})
}

func TestIncludedMixedCaseFieldsDecode(t *testing.T) {
	forIncludedLines(t, "Due", "Meta", map[string]any{"a": float64(1)}, func(t *testing.T, fx includedLines) {
		direct, included := fx.directLine(t), fx.includedLine(t)
		for _, name := range []string{"Due", "Meta"} {
			key := fx.lines.convertKey(name)
			if !reflect.DeepEqual(included[key], direct[key]) {
				t.Errorf("included %s = %#v, want %#v", key, included[key], direct[key])
			}
		}
		if direct[fx.lines.convertKey("Due")] != "2026-10-27" {
			t.Errorf("direct Due = %#v", direct[fx.lines.convertKey("Due")])
		}
	})
}

func TestEagerLoadDecodesLikeInclude(t *testing.T) {
	forIncludedLines(t, "due", "meta", map[string]any{"a": float64(1)}, func(t *testing.T, fx includedLines) {
		direct := fx.directLine(t)
		loaded, err := EagerLoad(context.Background(), fx.conn, fx.orders.Entity, fx.orders.Entity.Config.Relations, []string{fx.orderID}, fx.orders.Registry)
		mustNoErr(t, err)
		rows, _ := loaded[fx.orderID]["lines"].([]map[string]any)
		if len(rows) != 1 {
			t.Fatalf("eager lines = %#v", loaded[fx.orderID])
		}
		for _, col := range []string{"due", "meta", "price"} {
			if got, want := rows[0][col], direct[fx.lines.convertKey(col)]; !reflect.DeepEqual(got, want) {
				t.Errorf("eager %s = %#v, want %#v", col, got, want)
			}
		}
	})
}

func TestRelationHiddenRefusesInclude(t *testing.T) {
	eachDialect(t, func(t *testing.T, conn *sql.DB) {
		mustExec(t, conn, `CREATE TABLE husers (id TEXT PRIMARY KEY, email TEXT)`)
		mustExec(t, conn, `CREATE TABLE hnotes (id TEXT PRIMARY KEY, body TEXT, owner_ref TEXT)`)
		pub := &entity.ExposureConfig{Public: true}
		hidden := entity.HasMany("owned_notes", "hnotes", "owner_ref")
		hidden.Hidden = true
		userEnt := entity.Define("husers", entity.EntityConfig{Fields: []schema.Field{strField("id"), strField("email")}, Relations: []entity.Relation{entity.HasMany("notes", "hnotes", "owner_ref"), hidden}, Exposure: pub}.WithTimestamps(false))
		noteEnt := entity.Define("hnotes", entity.EntityConfig{Fields: []schema.Field{strField("id"), strField("body"), {Name: "owner_ref", Type: schema.String, Hidden: true}}, Exposure: pub}.WithTimestamps(false))
		users := cascadeHandler(conn, CaseCamel, userEnt, noteEnt)
		pgSeed(t, conn, "husers", []map[string]any{{"id": "u1", "email": "u@x"}})
		pgSeed(t, conn, "hnotes", []map[string]any{{"id": "n1", "body": "mine", "owner_ref": "u1"}})
		get := func(inc string) (int, string) {
			rec := doHTTP(t, users.Get(), http.MethodGet, "/husers/u1?include="+inc, nil, withPathID("u1"))
			return rec.Code, rec.Body.String()
		}
		if code, body := get("notes"); code != http.StatusOK || !strings.Contains(body, "mine") {
			t.Fatalf("include=notes = %d %s", code, body)
		}
		code, body := get("owned_notes")
		_, unknown := get("no_such_relation")
		if code != http.StatusBadRequest || strings.Contains(body, "mine") || strings.ReplaceAll(body, "owned_notes", "X") != strings.ReplaceAll(unknown, "no_such_relation", "X") {
			t.Fatalf("include=owned_notes = %d %s vs %s", code, body, unknown)
		}
	})
}

func TestRepeatedIncludeKeyIsRefused(t *testing.T) {
	posts := entity.Define("posts", entity.EntityConfig{Name: "posts", Table: "posts", Fields: []schema.Field{strField("title")}, Relations: []entity.Relation{entity.BelongsTo("author", "users", "author_id")}}.WithTimestamps(false))
	users := entity.Define("users", entity.EntityConfig{Name: "users", Table: "users", Fields: []schema.Field{strField("name")}}.WithTimestamps(false))
	ch := NewCrudHandler(posts, nil)
	for _, q := range []url.Values{{"include": {"author", "bogus"}}, {"include": {"author", "author"}}, {"include": {"", "bogus"}}} {
		if _, err := ch.readQuery(httptest.NewRequest(http.MethodGet, "/posts?"+q.Encode(), nil)); err == nil || !strings.Contains(err.Error(), "include is sent") {
			t.Errorf("%v err=%v", q, err)
		}
	}
	_, err := parseIncludeTreeQ(url.Values{"include": {"author"}}, posts, stubRegistry{byName: map[string]*entity.Entity{"posts": posts, "users": users}})
	mustNoErr(t, err)
}

func TestNestedIncludeRunsHooksUnderWireName(t *testing.T) {
	pub := &entity.ExposureConfig{Public: true}
	hs, _, conn := newGraphHandlers(t, []entity.EntityConfig{
		entity.EntityConfig{Name: "notes", Table: "notes", Fields: []schema.Field{strField("id"), strField("project_id"), {Name: "cards", Type: schema.String, WireName: "card_refs"}},
			Relations: []entity.Relation{entity.BelongsTo("project", "projects", "project_id")}, Exposure: pub}.WithTimestamps(false),
		entity.EntityConfig{Name: "projects", Table: "projects", Fields: []schema.Field{strField("id"), {Name: "owner_id", Type: schema.String, WireName: "owner"}},
			Relations: []entity.Relation{entity.HasMany("cards", "cards", "project_id"), entity.BelongsTo("owner_id", "owners", "owner_id")}, Exposure: pub}.WithTimestamps(false),
		entity.EntityConfig{Name: "cards", Table: "cards", Fields: []schema.Field{strField("id"), strField("project_id"), strField("number")}, Exposure: pub}.WithTimestamps(false),
		entity.EntityConfig{Name: "owners", Table: "owners", Fields: []schema.Field{strField("id"), strField("secret")}, Exposure: pub}.WithTimestamps(false),
	}, `CREATE TABLE notes (id TEXT PRIMARY KEY, project_id TEXT, cards TEXT)`, `CREATE TABLE projects (id TEXT PRIMARY KEY, owner_id TEXT)`,
		`CREATE TABLE cards (id TEXT PRIMARY KEY, project_id TEXT, number TEXT)`, `CREATE TABLE owners (id TEXT PRIMARY KEY, secret TEXT)`)
	hooks := map[string]*hook.HookRegistry{"cards": maskField("number"), "owners": maskField("secret")}
	notes := hs["notes"]
	notes.ChildHooks = func(name string) *hook.HookRegistry { return hooks[name] }
	seedRows(t, conn, "owners", []map[string]any{{"id": "o1", "secret": "OWNER-SECRET"}})
	seedRows(t, conn, "projects", []map[string]any{{"id": "p1", "owner_id": "o1"}})
	seedRows(t, conn, "cards", []map[string]any{{"id": "c1", "project_id": "p1", "number": "4111-SECRET"}})
	seedRows(t, conn, "notes", []map[string]any{{"id": "n1", "project_id": "p1", "cards": "x"}})
	quiet := hook.NewHookRegistry()
	quiet.RegisterHook(hook.AfterList, func(context.Context, any) error { return nil })
	quiet.RegisterHook(hook.AfterGet, func(context.Context, any) error { return nil })
	for _, tc := range []struct {
		name, target, secret string
		ph                   *hook.HookRegistry
	}{
		{"root alias", "/notes?include=project.cards", "4111-SECRET", nil},
		{"parent hop alias", "/notes?include=project.owner_id", "OWNER-SECRET", nil},
		{"root alias hooked", "/notes?include=project.cards", "4111-SECRET", quiet},
		{"parent hop alias hooked", "/notes?include=project.owner_id", "OWNER-SECRET", quiet},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hooks["projects"] = tc.ph
			wantScopedList(t, notes, tc.target, "MASKED", tc.secret)
		})
	}
}

func TestInclude_UsesTargetEntityWireMapNotParents(t *testing.T) {
	comments := entity.Define("comments", entity.EntityConfig{Table: "comments", Fields: []schema.Field{intField("id"), {Name: "body_text", Type: schema.String, WireName: "content"}}}.WithTimestamps(false))
	posts := entity.Define("posts", entity.EntityConfig{
		Table: "posts", Fields: []schema.Field{intField("id"), {Name: "body_text", Type: schema.String, WireName: "summary"}, intField("post_id")},
		Relations: []entity.Relation{entity.HasMany("comments", "comments", "post_id")},
	}.WithTimestamps(false))
	ch := &CrudHandler{Entity: posts, Registry: versionedReg{m: map[string]*entity.Entity{"posts|": posts, "comments|": comments}}}
	rel, ok := relationByName(posts, "comments")
	if !ok {
		t.Fatal("relation not declared")
	}
	got, err := ch.formatRelationValueDeep(rel, nil, []map[string]any{{"id": 1, "body_text": "hello"}}, true, map[uintptr]*convertedSubtree{}, newIncludeBudget())
	mustNoErr(t, err)
	out, ok := got.([]map[string]any)
	if !ok || len(out) != 1 || out[0]["content"] == nil || out[0]["summary"] != nil {
		t.Fatalf("unexpected converted rows: %#v (keys=%v)", got, wireKeysOf(out[0]))
	}
}

func TestInclude_WireConverterFallbacks(t *testing.T) {
	plain := entity.Define("plain", entity.EntityConfig{Table: "plain", Fields: []schema.Field{strField("body_text")}}.WithTimestamps(false))
	parent := entity.Define("posts", entity.EntityConfig{Table: "posts", Fields: []schema.Field{{Name: "body_text", Type: schema.String, WireName: "summary"}}}.WithTimestamps(false))
	if got := (&CrudHandler{Entity: parent}).hopTreeFor("anything").conv("body_text"); got == "" {
		t.Error("no registry dropped key")
	}
	if got := (&CrudHandler{Entity: parent, Registry: versionedReg{m: map[string]*entity.Entity{}}}).hopTreeFor("missing").conv("body_text"); got == "" {
		t.Error("missing target dropped key")
	}
	if got := (&CrudHandler{Entity: parent, Registry: versionedReg{m: map[string]*entity.Entity{"plain|": plain}}}).hopTreeFor("plain").conv("body_text"); got == "" || got == "summary" {
		t.Errorf("plain target converter = %q", got)
	}
}

func benchTracker(b testing.TB) (*readerFixture, []string, []string) {
	b.Helper()
	f := newReaderFixture(b, scopedIssuesConfig(), readerLinksConfig())
	f.hideClosed()
	f.exec(b, `CREATE INDEX issue_links_blocked ON issue_links (blocked_id, blocker_id)`)
	f.exec(b, `CREATE INDEX issue_links_blocker ON issue_links (blocker_id, blocked_id)`)
	var all, page, rows []string
	for i := range 320 {
		id, status := fmt.Sprintf("b%03d", i), "open"
		if i%7 == 3 {
			status = "closed"
		} else if i%11 == 5 {
			status = "draft"
		}
		all = append(all, id)
		if status == "open" && len(page) < 100 {
			page = append(page, id)
		}
		rows = append(rows, fmt.Sprintf("('%s', 'alice', 't1', '%s', NULL, NULL)", id, status))
	}
	f.exec(b, "INSERT INTO issues (id, owner, tenant_id, status, secret, deleted_at) VALUES "+strings.Join(rows, ", "))
	rows = rows[:0]
	var links []string
	for k := range 75 {
		id := fmt.Sprintf("bl%02d", k)
		links = append(links, id)
		rows = append(rows, fmt.Sprintf("('%s', '%s', '%s', 'alice', 't1', NULL)", id, all[(k*37+5)%len(all)], page[k]))
	}
	f.exec(b, "INSERT INTO issue_links (id, blocker_id, blocked_id, owner, tenant_id, deleted_at) VALUES "+strings.Join(rows, ", "))
	return f, page, links
}

func BenchmarkCountRelated(b *testing.B) {
	f, page, links := benchTracker(b)
	for _, c := range []struct {
		name, rel string
		parent    *CrudHandler
		ids       []string
	}{
		{"many_to_many", "blocked_by", f.handler(f.issues), page},
		{"many_to_one", "blocker", f.handler(f.links), links},
		{"has_many", "outgoing", f.handler(f.issues), page},
	} {
		b.Run(c.name, func(b *testing.B) {
			r := c.parent.Reader(aliceT1())
			b.ReportAllocs()
			for b.Loop() {
				_, err := r.CountRelated(c.rel, c.ids, ListOptions{})
				mustNoErr(b, err)
			}
		})
	}
}

func TestCountRelatedProbesTargetsByKey(t *testing.T) {
	f, page, links := benchTracker(t)
	for _, c := range []struct {
		rel    string
		parent *CrudHandler
		ids    []string
	}{
		{"blocked_by", f.handler(f.issues), page}, {"blocks", f.handler(f.issues), page}, {"blocker", f.handler(f.links), links},
	} {
		r := c.parent.Reader(aliceT1())
		rr, err := r.resolveRelated("CountRelated", c.rel, ListOptions{})
		mustNoErr(t, err)
		stmt, args, _, err := rr.countQuery(r.ctx, c.parent, c.ids)
		mustNoErr(t, err)
		if plan := queryPlan(t, f, stmt, args); strings.Contains(plan, "SCAN issues") {
			t.Errorf("%s scans target table:\n%s", c.rel, plan)
		}
	}
}

func queryPlan(t *testing.T, f *readerFixture, stmt string, args []any) string {
	t.Helper()
	rows, err := f.db.Query("EXPLAIN QUERY PLAN "+stmt, args...)
	mustNoErr(t, err)
	defer rows.Close()
	var b strings.Builder
	for rows.Next() {
		var id, parent, unused int
		var detail string
		mustNoErr(t, rows.Scan(&id, &parent, &unused, &detail))
		b.WriteString(detail + "\n")
	}
	mustNoErr(t, rows.Err())
	return b.String()
}

func TestNestedFilter_FailsClosedOnAmbiguousTarget(t *testing.T) {
	hidden := []schema.Field{intField("id"), {Name: "password_hash", Type: schema.String, Hidden: true}}
	reg := versionedReg{m: map[string]*entity.Entity{"users|/api/v1": mkEntity("users", "/api/v1", hidden), "users|/api/v2": mkEntity("users", "/api/v2", hidden)}}
	if _, err := parseNestedFiltersValues(url.Values{"author.password_hash_like": {"$2a$"}}, mkRelEntity("posts", "/api/v3", "users"), reg); err == nil || !strings.Contains(err.Error(), "resolve relation target") {
		t.Fatalf("ambiguous target err = %v", err)
	}
}

func TestResolveTarget_PrefersSourceVersionOverUnversioned(t *testing.T) {
	exposed := []schema.Field{intField("id"), strField("password_hash")}
	scrubbed := []schema.Field{intField("id"), {Name: "password_hash", Type: schema.String, Hidden: true}}
	reg := versionedReg{m: map[string]*entity.Entity{"users|": mkEntity("users", "", exposed), "users|/api/v1": mkEntity("users", "/api/v1", scrubbed)}}
	target, err := entity.ResolveTarget(reg, mkEntity("posts", "/api/v1", []schema.Field{intField("id")}), "users")
	mustNoErr(t, err)
	if target.Version != "/api/v1" {
		t.Fatalf("resolved version %q, want /api/v1", target.Version)
	}
	for _, f := range target.GetFields() {
		if f.Name == "password_hash" && !f.Hidden {
			t.Error("resolved entity exposes password_hash")
		}
	}
	_, err = parseNestedFiltersValues(url.Values{"author.password_hash_like": {"x"}}, mkRelEntity("posts", "/api/v1", "users"), reg)
	mustErr(t, err)
}

func TestResolveTarget_UnversionedSourceUnchanged(t *testing.T) {
	users := mkEntity("users", "", []schema.Field{intField("id")})
	got, err := entity.ResolveTarget(versionedReg{m: map[string]*entity.Entity{"users|": users}}, mkEntity("posts", "", []schema.Field{intField("id")}), "users")
	mustNoErr(t, err)
	if got != users {
		t.Error("unversioned resolution changed")
	}
}

var writeRouteHeadings = []string{
	"### POST {p}", "### PUT {p}/{id}", "### PATCH {p}/{id}", "### DELETE {p}/{id}",
	"### POST {p}/_batch", "### PATCH {p}/_batch", "### DELETE {p}/_batch",
}

func llmDefEnt(name string, cfg entity.EntityConfig) *entity.Entity {
	cfg.Name, cfg.Table = name, name
	return entity.Define(name, cfg.WithTimestamps(false))
}

func ordersHandlerWithReadPermission(t *testing.T) *CrudHandler {
	t.Helper()
	ent := entity.Define("orders", entity.EntityConfig{
		Fields:   []schema.Field{intField("total"), strField("internal_note")},
		Exposure: &entity.ExposureConfig{Access: entity.AccessControl{Read: "orders:read"}},
	})
	return &CrudHandler{Entity: ent}
}

func findLLMMDLine(t *testing.T, doc, needle string) string {
	t.Helper()
	for line := range strings.SplitSeq(doc, "\n") {
		if strings.Contains(line, needle) {
			return line
		}
	}
	t.Fatalf("no line containing %q in llm.md:\n%s", needle, doc)
	return ""
}

func llmFilterExamples(t *testing.T, md string) []string {
	t.Helper()
	start, end := strings.Index(md, "**Filter operators**"), strings.Index(md, "Or name the operator by word")
	if start < 0 || end < start {
		t.Fatalf("llm.md has no filter-operator table:\n%s", md)
	}
	var out []string
	for _, m := range regexp.MustCompile("\\| `([^`|]+=[^`|]*)` \\|\n").FindAllStringSubmatch(md[start:end], -1) {
		out = append(out, m[1])
	}
	if len(out) < 8 {
		t.Fatalf("found %d example cells, want >= 8:\n%s", len(out), md[start:end])
	}
	return out
}

func TestLLMMDNamesAmbiguousKeyWithPinnedWireName(t *testing.T) {
	const want = "`?stage_in=` reads two ways and answers 400: send `?stage_in[eq]=`"
	control := EntityLLMMD(mkEntity("stages", "", []schema.Field{strField("stage"), strField("stage_in")}))
	if !strings.Contains(control, want) {
		t.Fatalf("control (no WireName) lost the ambiguity line")
	}
	pinned := EntityLLMMD(mkEntity("stages", "", []schema.Field{strField("stage"), {Name: "stage_in", Type: schema.String, WireName: "stage_in"}}))
	if n := strings.Count(pinned, "`?stage_in=` reads two ways"); n != 1 || !strings.Contains(pinned, want) {
		t.Errorf("pinned WireName ambiguity line count = %d, want 1:\n%s", n, pinned)
	}
	renamed := EntityLLMMD(mkEntity("stages", "", []schema.Field{
		strField("stage"), strField("phase"), {Name: "stage_in", Type: schema.String, WireName: "phase_in"},
	}))
	for _, key := range []string{"stage_in", "phase_in"} {
		if n := strings.Count(renamed, "`?"+key+"=` reads two ways"); n != 1 {
			t.Errorf("%s ambiguity line written %d times, want 1", key, n)
		}
	}
}

func TestLLMMD_LimitDocMustReflectEntityMaxListLimit(t *testing.T) {
	ent := llmDefEnt("posts", entity.EntityConfig{
		Fields:     []schema.Field{strField("title")},
		Pagination: &entity.PaginationConfig{MaxListLimit: 3},
	})
	if doc := EntityLLMMD(ent); !strings.Contains(doc, "Items per page (default 3, max 3)") {
		t.Errorf("llm.md limit row missing cap:\n%s", doc)
	}
}

func TestRegistryIndexPagesLinkFollowsPath(t *testing.T) {
	reg := stubRegistry{byName: map[string]*entity.Entity{"posts": llmDefEnt("posts", entity.EntityConfig{Fields: []schema.Field{strField("title")}})}}
	if md := RegistryLLMMD(reg, "App", nil, ""); strings.Contains(md, "llm-pages.md") || strings.Contains(md, "## Pages") {
		t.Errorf("unexpected page index link:\n%s", md)
	}
	if md := RegistryLLMMD(reg, "App", nil, "/site/llm-pages.md"); !strings.Contains(md, "[/site/llm-pages.md](/site/llm-pages.md)") {
		t.Errorf("index missing served page index link:\n%s", md)
	}
}

func TestLLMMDRequiresTheSamePermissionAsList(t *testing.T) {
	rec := httptest.NewRecorder()
	LLMMDHandlerFor(ordersHandlerWithReadPermission(t)).ServeHTTP(rec, reqWithRolesOnly(httptest.NewRequest("GET", "/orders/llm.md", nil), "u1"))
	if rec.Code == http.StatusOK || strings.Contains(rec.Body.String(), "internal_note") {
		t.Fatalf("SECURITY: [disclosure] llm.md = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestLLMMDStillRefusesAnonymous(t *testing.T) {
	rec := doRouter(t, LLMMDHandlerFor(ordersHandlerWithReadPermission(t)), "GET", "/orders/llm.md", nil)
	if rec.Code == http.StatusOK {
		t.Fatal("SECURITY: [disclosure] llm.md served an anonymous caller")
	}
}

func TestLLMMDServesPermittedCaller(t *testing.T) {
	rec := httptest.NewRecorder()
	LLMMDHandlerFor(ordersHandlerWithReadPermission(t)).ServeHTTP(rec, reqWithGrant(httptest.NewRequest("GET", "/orders/llm.md", nil), "u1", "orders:read"))
	wantStatus(t, rec, http.StatusOK)
}

func TestLLMMDIndexHidesUngrantedEntities(t *testing.T) {
	reg := stubRegistry{byName: map[string]*entity.Entity{
		"orders":   entity.Define("orders", entity.EntityConfig{Fields: []schema.Field{intField("total")}, Exposure: &entity.ExposureConfig{Access: entity.AccessControl{Read: "orders:read"}}}),
		"products": entity.Define("products", entity.EntityConfig{Fields: []schema.Field{strField("name")}, Exposure: &entity.ExposureConfig{}}),
	}}
	rec := httptest.NewRecorder()
	RegistryLLMMDHandler(reg, "Test API", nil, "").ServeHTTP(rec, reqWithRolesOnly(httptest.NewRequest("GET", "/api/llm.md", nil), "u1"))
	wantStatus(t, rec, http.StatusOK)
	if body := rec.Body.String(); !strings.Contains(body, "products") || strings.Contains(body, "orders") {
		t.Errorf("SECURITY: [disclosure] index body mismatch:\n%s", body)
	}
}

func TestLLMMDIndexShowsGrantedEntity(t *testing.T) {
	reg := stubRegistry{byName: map[string]*entity.Entity{
		"orders": entity.Define("orders", entity.EntityConfig{Fields: []schema.Field{intField("total")}, Exposure: &entity.ExposureConfig{Access: entity.AccessControl{Read: "orders:read"}}}),
	}}
	rec := httptest.NewRecorder()
	RegistryLLMMDHandler(reg, "Test API", nil, "").ServeHTTP(rec, reqWithGrant(httptest.NewRequest("GET", "/api/llm.md", nil), "u1", "orders:read"))
	if !strings.Contains(rec.Body.String(), "orders") {
		t.Error("index hid orders from a caller who holds orders:read")
	}
}

func TestLLMMDIndexFollowsTokenScopes(t *testing.T) {
	reg := stubRegistry{byName: map[string]*entity.Entity{
		"customers": entity.Define("customers", entity.EntityConfig{Fields: []schema.Field{strField("name")}, Exposure: &entity.ExposureConfig{}}),
		"invoices":  entity.Define("invoices", entity.EntityConfig{Fields: []schema.Field{intField("total")}, Exposure: &entity.ExposureConfig{}}),
	}}
	req := reqWithRolesOnly(httptest.NewRequest("GET", "/api/llm.md", nil), "u1")
	req = req.WithContext(access.WithHeldScopes(req.Context(), []string{"llm.md:read", "customers:read"}))
	rec := httptest.NewRecorder()
	RegistryLLMMDHandler(reg, "Test API", nil, "").ServeHTTP(rec, req)
	if body := rec.Body.String(); !strings.Contains(body, "customers") || strings.Contains(body, "invoices") {
		t.Errorf("token-scoped index mismatch:\n%s", body)
	}
}

func TestCursorIndexOmitsTotal(t *testing.T) {
	got := RegistryLLMMD(stubRegistry{byName: map[string]*entity.Entity{"posts": covRelEntity()}}, "example", nil, "")
	if !strings.Contains(got, "returns `{data, cursor, hasMore}`") || strings.Contains(got, "{data, cursor, hasMore, total}") {
		t.Fatal("registry index advertises a cursor total the route does not return")
	}
}

func TestLLMMDFilterExamplesAreAccepted(t *testing.T) {
	ch, _ := newTestHandler(t, entity.EntityConfig{
		Name: "tickets", Table: "tickets",
		Fields:   []schema.Field{{Name: "id", Type: schema.Int, AutoGenerate: schema.AutoIncrement}, strField("title"), intField("priority")},
		Exposure: &entity.ExposureConfig{Public: true},
	}.WithTimestamps(false), `CREATE TABLE tickets (id INTEGER PRIMARY KEY AUTOINCREMENT, title TEXT, priority INTEGER)`)
	r := router.New()
	RegisterCrudRoutes(r, ch, "/tickets")
	for _, ex := range llmFilterExamples(t, EntityLLMMD(ch.Entity)) {
		wantStatus(t, doRouter(t, r, http.MethodGet, "/tickets?"+ex, nil), http.StatusOK)
	}
}

func TestLLMMDFilterExamplesMatchTheFieldType(t *testing.T) {
	shops := llmDefEnt("shops", entity.EntityConfig{
		Fields:   []schema.Field{{Name: "id", Type: schema.Int, AutoGenerate: schema.AutoIncrement}},
		Exposure: &entity.ExposureConfig{Public: true},
	})
	for _, c := range []struct {
		name  string
		field schema.Field
		suits int
	}{
		{"int", intField("v"), 7}, {"float", schema.Field{Name: "v", Type: schema.Float}, 7},
		{"decimal", schema.Field{Name: "v", Type: schema.Decimal}, 7}, {"bool", boolField("v"), 3},
		{"timestamp", schema.Field{Name: "v", Type: schema.Timestamp}, 7}, {"date", schema.Field{Name: "v", Type: schema.Date}, 7},
		{"enum", schema.Field{Name: "v", Type: schema.Enum, Values: []string{"open", "closed"}}, 8},
		{"uuid", schema.Field{Name: "v", Type: schema.UUID}, 8}, {"string", strField("v"), 8},
		{"reference to an integer key", schema.Field{Name: "v", Type: schema.Relation, To: "shops"}, 7},
	} {
		t.Run(c.name, func(t *testing.T) {
			ch, _ := newTestHandler(t, entity.EntityConfig{
				Name: "things", Table: "things", Fields: []schema.Field{c.field, strField("id")},
				Exposure: &entity.ExposureConfig{Public: true},
			}.WithTimestamps(false), `CREATE TABLE things (v TEXT, id TEXT PRIMARY KEY)`)
			ch.Registry = stubRegistry{byName: map[string]*entity.Entity{"shops": shops, "things": ch.Entity}}
			r := router.New()
			RegisterCrudRoutes(r, ch, "/things")
			named := 0
			for _, ex := range llmFilterExamples(t, EntityLLMMD(ch.Entity)) {
				if strings.HasPrefix(ex, "v") {
					named++
				}
				wantStatus(t, doRouter(t, r, http.MethodGet, "/things?"+ex, nil), http.StatusOK)
			}
			if named != c.suits {
				t.Errorf("%d example rows name %s field, want %d", named, c.name, c.suits)
			}
		})
	}
}

func TestLLMMDFilterExamplePlaceholderKeepsTextSample(t *testing.T) {
	var b strings.Builder
	writeLLMOpRow(&b, "_in", filter.OpIn, "is one of", "a,b,c", nil, filter.NewKeySpeller())
	if !strings.Contains(b.String(), "`<field>_in=a,b,c`") {
		t.Errorf("placeholder row = %q", b.String())
	}
}

func TestLLMMD_EnumValuesEscapeCellPipe(t *testing.T) {
	ent := llmDefEnt("tickets", entity.EntityConfig{Fields: []schema.Field{
		{Name: "id", Type: schema.UUID, AutoGenerate: schema.AutoUUID},
		{Name: "status", Type: schema.Enum, Values: []string{"open", "in review", "closed"}},
	}})
	line := findLLMMDLine(t, EntityLLMMD(ent), "`status`")
	if !strings.Contains(line, `open\|in review\|closed`) || strings.Count(strings.ReplaceAll(line, `\|`, ""), "|") != 6 {
		t.Errorf("bad enum row %q", line)
	}
}

func TestSanitizeDefaultCutsOnRuneBoundary(t *testing.T) {
	got := sanitizeDefault(strings.Repeat("é", 60))
	if !utf8.ValidString(got) || got != strings.Repeat("é", 50)+"…" {
		t.Fatalf("sanitizeDefault(60) = %q", got)
	}
	if s := strings.Repeat("é", 10); sanitizeDefault(s) != s {
		t.Fatalf("short multi-byte default mangled")
	}
}

func TestLLMMD_TenantNoteUsesConfiguredColumn(t *testing.T) {
	ent := llmDefEnt("docs", entity.EntityConfig{
		Fields: []schema.Field{{Name: "id", Type: schema.UUID, AutoGenerate: schema.AutoUUID}, strField("title")},
		Scope:  &entity.ScopeConfig{MultiTenant: true, TenantField: "org_id"},
	})
	_, after, ok := strings.Cut(EntityLLMMD(ent), "## Multi-tenancy")
	if !ok || !strings.Contains(after, "`orgId`") || strings.Contains(after, "`tenant_id`") || strings.Contains(after, "`tenantId`") {
		t.Errorf("bad multi-tenancy note (ok=%v):\n%s", ok, after)
	}
}

func TestLLMMD_ListParamsDocumentPerPageOffset(t *testing.T) {
	ent := llmDefEnt("items", entity.EntityConfig{Fields: []schema.Field{{Name: "id", Type: schema.UUID, AutoGenerate: schema.AutoUUID}, strField("title")}})
	doc := EntityLLMMD(ent)
	for _, row := range []string{"`per_page`", "`offset`"} {
		if !strings.Contains(doc, "| "+row+" |") {
			t.Errorf("llm.md list parameters omit %s", row)
		}
	}
}

func TestLLMMDListsEveryFilterSuffix(t *testing.T) {
	md := EntityLLMMD(llmDefEnt("posts", entity.EntityConfig{Fields: []schema.Field{strField("title")}}))
	for _, s := range filter.FilterSuffixes {
		if !strings.Contains(md, "| `"+s.Suffix+"` |") {
			t.Errorf("llm.md operator table missing %s", s.Suffix)
		}
	}
}

func TestLLMMD_ReadOnlyMountMustNotAdvertiseWriteRoutes(t *testing.T) {
	ent, db, r := covSimpleEntity(t)
	RegisterCrudRoutes(r, NewCrudHandler(ent, db), "/widgets", CrudRouteOptions{ReadOnly: true})
	for _, w := range []struct{ method, path string }{
		{http.MethodPost, "/widgets"}, {http.MethodPut, "/widgets/w1"}, {http.MethodPatch, "/widgets/w1"}, {http.MethodDelete, "/widgets/w1"},
		{http.MethodPost, "/widgets/_batch"}, {http.MethodPatch, "/widgets/_batch"}, {http.MethodDelete, "/widgets/_batch"},
	} {
		rec := doRouter(t, r, w.method, w.path, "{}", asUser("u1"))
		if rec.Code != http.StatusNotFound && rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s %s = %d, want 404/405", w.method, w.path, rec.Code)
		}
	}
	rec := doRouter(t, r, http.MethodGet, "/widgets/llm.md", nil, asUser("u1"))
	wantStatus(t, rec, http.StatusOK)
	for _, h := range writeRouteHeadings {
		if adv := strings.ReplaceAll(h, "{p}", "/widgets"); strings.Contains(rec.Body.String(), adv) {
			t.Errorf("ReadOnly llm.md advertises %q", adv)
		}
	}
}

func TestEntityLLMMD_ReadOnlyOmitsWriteSections(t *testing.T) {
	ent := llmDefEnt("widgets", entity.EntityConfig{Fields: []schema.Field{strField("name", true)}})
	ro, full := EntityLLMMD(ent, LLMMDOptions{ReadOnly: true}), EntityLLMMD(ent)
	for _, h := range writeRouteHeadings {
		h = strings.ReplaceAll(h, "{p}", "/widgets")
		if strings.Contains(ro, h) || !strings.Contains(full, h) {
			t.Errorf("heading %q: ro=%v full=%v", h, strings.Contains(ro, h), strings.Contains(full, h))
		}
	}
	if strings.Contains(ro, "| Create |") || strings.Contains(ro, "| Update |") || !strings.Contains(full, "| Create |") {
		t.Errorf("Create/Update columns mismatch")
	}
	for _, want := range []string{"This resource is served read-only", "### GET /widgets\n", "### GET /widgets/{id}\n", "### GET /widgets/_events\n"} {
		if !strings.Contains(ro, want) {
			t.Errorf("read-only doc missing %q", want)
		}
	}
}

func TestRegistryLLMMD_ReadOnlyMountCountsReadRoutes(t *testing.T) {
	reg := stubRegistry{byName: map[string]*entity.Entity{"widgets": llmDefEnt("widgets", entity.EntityConfig{Fields: []schema.Field{strField("name")}})}}
	md := RegistryLLMMD(reg, "MyApp", func(e *entity.Entity) MountInfo { return MountInfo{Mounted: true, ReadOnly: e.GetTable() == "widgets"} }, "")
	if !strings.Contains(md, "| [widgets](/widgets/llm.md) | `/widgets` | 3 | read-only |") || strings.Contains(md, "`/widgets` | 8 ") {
		t.Errorf("read-only index count wrong:\n%s", md)
	}
}

func TestRegistryLLMMD_RouteReality(t *testing.T) {
	reg := stubRegistry{byName: map[string]*entity.Entity{
		"posts":   covRelEntity(),
		"jobs":    llmDefEnt("jobs", entity.EntityConfig{Fields: []schema.Field{strField("n")}, Endpoints: []entity.Endpoint{{Method: "POST", Path: "/jobs/retry", Description: "retry"}}}),
		"secrets": llmDefEnt("secrets", entity.EntityConfig{Fields: []schema.Field{strField("n")}}),
	}}
	md := RegistryLLMMD(reg, "MyApp", func(e *entity.Entity) MountInfo { return MountInfo{Mounted: e.GetTable() == "posts"} }, "")
	if !strings.Contains(md, "[posts](/posts/llm.md)") || !strings.Contains(md, "| jobs | `/jobs` | 1 |") ||
		strings.Contains(md, "jobs/llm.md") || strings.Contains(md, "secrets") {
		t.Errorf("route reality mismatch:\n%s", md)
	}
	if !strings.Contains(RegistryLLMMD(reg, "MyApp", nil, ""), "secrets") {
		t.Errorf("nil predicate must keep legacy behavior")
	}
}

func TestLLMMDListEnvelopesMatchRoute(t *testing.T) {
	ch, db := newTestHandler(t, entity.EntityConfig{
		Name: "items", Table: "items", Fields: []schema.Field{strField("title")}, Exposure: &entity.ExposureConfig{Public: true},
	}.WithTimestamps(false), `CREATE TABLE items (id TEXT PRIMARY KEY, title TEXT)`)
	seedRows(t, db, "items", []map[string]any{{"id": "i1", "title": "a"}, {"id": "i2", "title": "b"}})
	doc, keyRE := EntityLLMMD(ch.Entity), regexp.MustCompile(`"(\w+)":`)
	for _, c := range []struct{ heading, query string }{
		{"**Offset response:**", "/items?page=1&limit=1"},
		{"**Cursor response**", "/items?cursor=&limit=1"},
	} {
		_, section, ok := strings.Cut(doc, c.heading)
		if !ok {
			t.Fatalf("missing %s", c.heading)
		}
		if sec, _, cut := strings.Cut(section, "```\n\n"); cut {
			section = sec
		}
		got := decodeJSON[map[string]any](t, doHTTP(t, ch.WithJSONCase(CaseCamel).List(), http.MethodGet, c.query, nil))
		keys := keyRE.FindAllStringSubmatch(section, -1)
		if len(keys) == 0 {
			t.Fatalf("no keys in %s", c.heading)
		}
		for _, m := range keys {
			if _, ok := got[m[1]]; !ok {
				t.Errorf("%s documents %q missing from %v", c.heading, m[1], got)
			}
		}
	}
}

func TestLLMMD_VersionedEndpointsUseMountedPath(t *testing.T) {
	ent := llmDefEnt("posts", entity.EntityConfig{Fields: []schema.Field{intField("id"), strField("title")}})
	ent.Version = "/api/v1"
	md := EntityLLMMD(ent)
	for _, want := range []string{
		"### GET /api/v1/posts", "### GET /api/v1/posts/{id}", "### POST /api/v1/posts",
		"### PUT /api/v1/posts/{id}", "### PATCH /api/v1/posts/{id}", "### DELETE /api/v1/posts/{id}",
		"### POST /api/v1/posts/_batch", "### GET /api/v1/posts/_events",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("llm.md missing %q", want)
		}
	}
	if m := regexp.MustCompile(`(?m)^### (GET|POST|PUT|PATCH|DELETE) /posts`).FindAllString(md, -1); len(m) > 0 {
		t.Errorf("unmounted bare endpoints: %v", m)
	}
}

func TestLLMMD_UnversionedUnchanged(t *testing.T) {
	if !strings.Contains(EntityLLMMD(llmDefEnt("posts", entity.EntityConfig{Fields: []schema.Field{intField("id")}})), "### GET /posts") {
		t.Error("unversioned llm.md should advertise bare table path")
	}
}

func TestLLMMDUsesMountedWireKeys(t *testing.T) {
	for _, casing := range []JSONCase{CaseCamel, CaseSnake} {
		ent := llmDefEnt("articles", entity.EntityConfig{Fields: []schema.Field{
			strField("author_name"), {Name: "body_text", WireName: "content", Type: schema.Text},
		}})
		crud := NewCrudHandler(ent, nil).WithJSONCase(casing)
		rec := doRouter(t, LLMMDHandlerFor(crud), "GET", "/articles/llm.md", nil, asUser("user"))
		wantStatus(t, rec, http.StatusOK)
		for _, col := range []string{"author_name", "body_text"} {
			key := crud.WireKey(col)
			for _, want := range []string{"| `" + key + "` |", `"` + key + `": "<value>"`} {
				if !strings.Contains(rec.Body.String(), want) {
					t.Errorf("%s llm.md lacks %q", casing, want)
				}
			}
		}
	}
}

func TestLLMMDPostExampleEscapesWireKeys(t *testing.T) {
	for _, wire := range []string{`quoted"key`, `back\slash`, "line\nbreak", "tab\tkey", "control\x01key"} {
		t.Run(wire, func(t *testing.T) {
			ent := entity.Define("articles", entity.EntityConfig{Fields: []schema.Field{{Name: "body_text", WireName: wire, Type: schema.String}}}.WithTimestamps(false))
			_, ex, ok := strings.Cut(EntityLLMMD(ent), "**Request body:** JSON object with writable fields.\n```json\n")
			if !ok {
				t.Fatal("POST request example missing")
			}
			ex, _, ok = strings.Cut(ex, "\n```")
			if !ok {
				t.Fatal("POST request example has no closing fence")
			}
			var body map[string]string
			mustNoErr(t, json.Unmarshal([]byte(ex), &body))
			if len(body) != 1 || body[wire] != "<value>" {
				t.Fatalf("POST body = %#v, want key %q", body, wire)
			}
		})
	}
}

func TestLLMMDEscapesPipeInsideEnumValue(t *testing.T) {
	ent := llmDefEnt("tickets", entity.EntityConfig{Fields: []schema.Field{{Name: "status", Type: schema.Enum, Values: []string{"a|b", "c"}}}})
	if line := findLLMMDLine(t, EntityLLMMD(ent), "`status`"); strings.Count(strings.ReplaceAll(line, `\|`, ""), "|") != 6 {
		t.Fatalf("row %q has wrong pipe count", line)
	}
}

func TestLLMMDExampleBracketsAmbiguousKey(t *testing.T) {
	doc := EntityLLMMD(llmDefEnt("deals", entity.EntityConfig{Fields: []schema.Field{strField("id_in")}}))
	if !strings.Contains(doc, "`id[in]=") || strings.Contains(doc, "`id_in=a,b,c`") {
		t.Fatalf("_in example not bracketed:\n%s", doc)
	}
}

func TestLLMMDIndexHidesEntitiesWithoutScopeContext(t *testing.T) {
	owned := scopedEntity("notes", "user_id", false, false)
	tenanted := scopedEntity("orgs", "", true, false, strField("body"))
	plain := llmDefEnt("pages", entity.EntityConfig{Fields: []schema.Field{strField("body")}})
	ctx := context.Background()
	if !canListEntity(ctx, plain) || canListEntity(ctx, entity.Define("notes", owned)) || canListEntity(ctx, entity.Define("orgs", tenanted)) {
		t.Fatal("canListEntity scope filtering mismatch")
	}
}

func gateEntity(t *testing.T, name string, cfg entity.EntityConfig) *entity.Entity {
	t.Helper()
	cfg.Fields = append(cfg.Fields, strField("body"))
	return entity.Define(name, cfg.WithTimestamps(false))
}

func withTempOwnerExtractor(t *testing.T, fn func(context.Context) (any, bool)) {
	t.Helper()
	prev := owner.GetExtractor()
	owner.SetExtractor(fn)
	t.Cleanup(func() { owner.SetExtractor(prev) })
}

func publicGateEntity(t *testing.T, name string, scope *entity.ScopeConfig) *entity.Entity {
	t.Helper()
	return gateEntity(t, name, entity.EntityConfig{Scope: scope, Exposure: &entity.ExposureConfig{CRUD: new(true), Public: true}})
}

func nestedFilterOn(target string) []nestedFilter {
	return []nestedFilter{{Relation: entity.Relation{Type: entity.RelHasMany, Name: target, Entity: target, ForeignKey: []string{"board_id"}}, Field: "body"}}
}

func runNestedScopes(t *testing.T, ch *CrudHandler, ctx context.Context, target string) []filter.ParsedFilter {
	t.Helper()
	nf := nestedFilterOn(target)
	mustNoErr(t, ch.scopeNestedFiltersForCaller(ctx, nf))
	return nf[0].scopes
}

func wantNestedScope(t *testing.T, got []filter.ParsedFilter, col, val string) {
	t.Helper()
	for _, sc := range got {
		if sc.Field == col {
			if sc.Value != val {
				t.Errorf("scope on %q binds %q, want %q", col, sc.Value, val)
			}
			return
		}
	}
	t.Errorf("no scope predicate on %q: %+v", col, got)
}

func TestScopeNestedFiltersForCaller_ScopedTargets(t *testing.T) {
	ownerScoped := publicGateEntity(t, "notes", &entity.ScopeConfig{OwnerField: "owner_id"})
	multiTenant := publicGateEntity(t, "tnotes", &entity.ScopeConfig{MultiTenant: true})
	plain := publicGateEntity(t, "pnotes", nil)
	reg := stubRegistry{byName: map[string]*entity.Entity{"notes": ownerScoped, "tnotes": multiTenant, "pnotes": plain}}
	ch := &CrudHandler{Entity: publicGateEntity(t, "boards", nil), Registry: &reg}

	withTempOwnerExtractor(t, func(context.Context) (any, bool) { return "u1", true })
	bg := context.Background()
	tctx := tenant.SetTenantID(bg, "tenant-a")

	wantNestedScope(t, runNestedScopes(t, ch, bg, "notes"), "owner_id", "u1")
	if got := runNestedScopes(t, ch, owner.AllowCrossOwner(bg), "notes"); len(got) != 0 {
		t.Errorf("cross-owner narrowed: %+v", got)
	}
	wantNestedScope(t, runNestedScopes(t, ch, tctx, "tnotes"), "tenant_id", "tenant-a")
	if got := runNestedScopes(t, ch, tenant.AllowCrossTenant(bg), "tnotes"); len(got) != 0 {
		t.Errorf("cross-tenant narrowed: %+v", got)
	}
	wantNestedScope(t, runNestedScopes(t, ch, owner.AllowCrossOwner(tctx), "tnotes"), "tenant_id", "tenant-a")
	wantNestedScope(t, runNestedScopes(t, ch, tenant.AllowCrossTenant(bg), "notes"), "owner_id", "u1")

	owner.SetExtractor(func(context.Context) (any, bool) { return nil, false })
	mustErr(t, ch.scopeNestedFiltersForCaller(bg, nestedFilterOn("notes")))
	if got := eagerScopeFilters(bg, ownerScoped); len(got) != 1 || got[0].Value != "" {
		t.Errorf("ownerless caller narrowed = %+v, want empty value", got)
	}
	owner.SetExtractor(func(context.Context) (any, bool) { return "u1", true })

	if got := runNestedScopes(t, ch, bg, "pnotes"); len(got) != 0 {
		t.Errorf("unscoped public target gained predicates: %+v", got)
	}
	if err := ch.scopeNestedFiltersForCaller(bg, nestedFilterOn("ghosts")); err == nil || !strings.Contains(err.Error(), "ghosts") {
		t.Errorf("unregistered target = %v, want error naming ghosts", err)
	}
}

func TestScopeNestedFiltersForCallerStillRefusesUnreadableTargets(t *testing.T) {
	gated := gateEntity(t, "secrets", entity.EntityConfig{Exposure: &entity.ExposureConfig{CRUD: new(true), Access: entity.AccessControl{Read: "secrets:read"}}})
	reg := stubRegistry{byName: map[string]*entity.Entity{"secrets": gated}}
	ch := &CrudHandler{Entity: publicGateEntity(t, "boards", nil), Registry: &reg}
	if err := ch.scopeNestedFiltersForCaller(context.Background(), nestedFilterOn("secrets")); err == nil || !strings.Contains(err.Error(), "secrets") {
		t.Fatalf("read-gated target = %v, want refusal naming secrets", err)
	}
}

var relationShapeCases = []struct {
	name string
	rel  entity.Relation
}{
	{"many-to-one", entity.Relation{Type: entity.RelManyToOne, Entity: "notes", ForeignKey: []string{"note_id"}}},
	{"has-many", entity.Relation{Type: entity.RelHasMany, Entity: "notes", ForeignKey: []string{"board_id"}}},
	{"has-one", entity.Relation{Type: entity.RelHasOne, Entity: "notes", ForeignKey: []string{"board_id"}}},
	{"many-to-many", entity.Relation{Type: entity.RelManyToMany, Entity: "notes", Through: "board_notes", LocalKey: "board_id", ForeignKeyTarget: "note_id"}},
}

func TestBuildExistsSubqueryEmitsScopePredicates(t *testing.T) {
	for _, sh := range relationShapeCases {
		t.Run(sh.name, func(t *testing.T) { checkShapeScopePredicates(t, sh.rel) })
	}
	nf := nestedFilter{
		Relation: entity.Relation{Type: entity.RelHasMany, Entity: "notes", ForeignKey: []string{"board_id"}},
		Field:    "body", Op: filter.OpEq, Value: "x", table: "notes",
		scopes: []filter.ParsedFilter{{Field: "owner_id; DROP TABLE notes --", Op: filter.OpEq, Value: "u1"}},
	}
	if sql, _ := buildExistsSubquery("boards", []string{"id"}, nf); sql != "1 = 0" {
		t.Errorf("unsafe scope column = %q, want 1 = 0", sql)
	}
}

func checkShapeScopePredicates(t *testing.T, rel entity.Relation) {
	t.Helper()
	nf := nestedFilter{
		Relation: rel, Field: "body", Op: filter.OpEq, Value: "x", table: "note_rows",
		scopes: []filter.ParsedFilter{{Field: "owner_id", Op: filter.OpEq, Value: "u1"}, {Field: "tenant_id", Op: filter.OpEq, Value: "t1"}},
	}
	sql, args := buildExistsSubquery("boards", []string{"id"}, nf)
	for _, want := range []string{`note_rows.owner_id = $`, `note_rows.tenant_id = $`} {
		if !strings.Contains(sql, want) {
			t.Errorf("missing %q in:\n%s", want, sql)
		}
	}
	if len(args) != 3 {
		t.Fatalf("args = %v, want 3", args)
	}
	for i, want := range []any{"u1", "t1", "x"} {
		if args[i] != want || !strings.Contains(sql, fmt.Sprintf("$%d", i+1)) {
			t.Errorf("arg[%d] = %v, want %v in %s", i, args[i], want, sql)
		}
	}
}

func TestResolvedTableUsesTargetTable(t *testing.T) {
	rel := entity.Relation{Entity: "authors"}
	renamed := entity.Define("authors", entity.EntityConfig{Table: "acct_authors", Fields: []schema.Field{strField("name")}}.WithTimestamps(false))
	if got := resolvedTable(renamed, rel); got != "acct_authors" {
		t.Errorf("resolvedTable = %q, want acct_authors", got)
	}
	if got := resolvedTable(nil, rel); got != "authors" {
		t.Errorf("resolvedTable(nil) = %q, want authors", got)
	}
}

func TestBuildExistsSubqueryHidesSoftDeletedInEveryShape(t *testing.T) {
	for _, sh := range relationShapeCases {
		t.Run(sh.name, func(t *testing.T) {
			nf := nestedFilter{Relation: sh.rel, Field: "body", Op: "eq", Value: "x", softDelete: true, table: "note_rows"}
			sql, _ := buildExistsSubquery("boards", []string{"id"}, nf)
			if !strings.Contains(sql, "note_rows.deleted_at IS NULL") || strings.Contains(sql, "FROM notes ") || strings.Contains(sql, "JOIN notes ") {
				t.Errorf("bad soft-delete SQL:\n%s", sql)
			}
			nf.softDelete = false
			if plain, _ := buildExistsSubquery("boards", []string{"id"}, nf); strings.Contains(plain, "deleted_at") {
				t.Errorf("unexpected deleted_at:\n%s", plain)
			}
		})
	}
}

func TestRelatedScopeHelpersHonourCrossScopeMarkers(t *testing.T) {
	ownerTarget := gateEntity(t, "onotes", entity.EntityConfig{Scope: &entity.ScopeConfig{OwnerField: "owner_id"}, Exposure: &entity.ExposureConfig{CRUD: new(true)}})
	tenantTarget := gateEntity(t, "tnotes2", entity.EntityConfig{Scope: &entity.ScopeConfig{MultiTenant: true}, Exposure: &entity.ExposureConfig{CRUD: new(true)}})
	withTempOwnerExtractor(t, func(context.Context) (any, bool) { return "u1", true })
	bg := context.Background()
	cases := []struct {
		name   string
		ctx    context.Context
		target *entity.Entity
		want   int
	}{
		{"owner applied", bg, ownerTarget, 1},
		{"owner skipped", owner.AllowCrossOwner(bg), ownerTarget, 0},
		{"tenant applied", tenant.SetTenantID(bg, "a"), tenantTarget, 1},
		{"tenant skipped", tenant.AllowCrossTenant(bg), tenantTarget, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			node := &IncludeNode{Target: tc.target}
			applyRelatedScope(tc.ctx, node)
			if len(node.Filters) != tc.want {
				t.Fatalf("filters = %d (%+v), want %d", len(node.Filters), node.Filters, tc.want)
			}
		})
	}
}

func TestCheckIncludeReadableRecursesAndRefuses(t *testing.T) {
	gated := gateEntity(t, "secrets", entity.EntityConfig{Exposure: &entity.ExposureConfig{CRUD: new(true), Access: entity.AccessControl{Read: "secrets:read"}}})
	open := publicGateEntity(t, "opens", nil)
	ch := &CrudHandler{Entity: open}
	nodes := []*IncludeNode{{Name: "parent", Target: open, Children: []*IncludeNode{{Name: "child", Target: gated}}}}
	if err := ch.checkIncludeReadable(context.Background(), nodes); err == nil || !strings.Contains(err.Error(), "secrets") {
		t.Fatalf("gated child = %v, want refusal naming secrets", err)
	}
	mustNoErr(t, ch.checkIncludeReadable(context.Background(), []*IncludeNode{{Name: "p", Target: open}}))
	mustNoErr(t, ch.checkIncludeReadable(context.Background(), []*IncludeNode{{Name: "p"}}))
}

func TestWriteIncludeErrorStatusMapping(t *testing.T) {
	for _, tc := range []struct {
		name       string
		err        error
		wantStatus int
		wantBody   string
	}{
		{"posture refusal", &includeForbiddenError{Entity: "users"}, http.StatusForbidden, "users"},
		{"budget overrun", errIncludeBudget, http.StatusBadRequest, ""},
		{"anything else", errors.New("boom"), http.StatusInternalServerError, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			writeIncludeError(rec, httptest.NewRequest(http.MethodGet, "/", nil), "list", tc.err)
			wantStatus(t, rec, tc.wantStatus)
			if tc.wantBody != "" && !strings.Contains(rec.Body.String(), tc.wantBody) {
				t.Errorf("body should name %q, got %s", tc.wantBody, rec.Body.String())
			}
			if tc.wantStatus == http.StatusInternalServerError && strings.Contains(rec.Body.String(), "boom") {
				t.Errorf("internal error echoed detail: %s", rec.Body.String())
			}
		})
	}
}

func TestRelatedScopeHelpersNoOpWhenUnscoped(t *testing.T) {
	node := &IncludeNode{Target: publicGateEntity(t, "plain", nil)}
	applyRelatedScope(context.Background(), node)
	if len(node.Filters) != 0 {
		t.Errorf("unscoped entity gained %d filters: %+v", len(node.Filters), node.Filters)
	}
	applyRelatedScope(context.Background(), nil)
	applyRelatedScope(context.Background(), &IncludeNode{})
}

func TestResolveNestedFiltersCarriesSoftDeleteAndResolvedTable(t *testing.T) {
	target := gateEntity(t, "notes", entity.EntityConfig{
		Table: "note_rows", Scope: &entity.ScopeConfig{SoftDelete: true}, Exposure: &entity.ExposureConfig{CRUD: new(true), Public: true},
	})
	reg := stubRegistry{byName: map[string]*entity.Entity{"notes": target}}
	parent := gateEntity(t, "boards", entity.EntityConfig{
		Exposure:  &entity.ExposureConfig{CRUD: new(true), Public: true},
		Relations: []entity.Relation{{Type: entity.RelHasMany, Name: "notes", Entity: "notes", ForeignKey: []string{"board_id"}}},
	})
	for _, spec := range []NestedFilter{
		{Relation: "notes", Field: "body", Op: filter.OpEq, Value: "x"},
		{Relation: "notes", Field: "body", Op: filter.OpIn, Values: []string{"x", "y"}},
	} {
		got, err := resolveNestedFilters(parent, &reg, []NestedFilter{spec})
		mustNoErr(t, err)
		if len(got) != 1 || !got[0].softDelete || got[0].table != "note_rows" {
			t.Errorf("op %v: got=%+v, want softDelete=true table=note_rows", spec.Op, got)
		}
	}
}

func TestEagerScopeFiltersExemptCrossScopeCallers(t *testing.T) {
	ownerScoped := publicGateEntity(t, "notes", &entity.ScopeConfig{OwnerField: "owner_id"})
	tenantScoped := publicGateEntity(t, "tnotes", &entity.ScopeConfig{MultiTenant: true})
	granted := publicGateEntity(t, "gnotes", &entity.ScopeConfig{OwnerField: "owner_id", CrossOwnerRead: "notes:read:all"})
	withTempOwnerExtractor(t, func(context.Context) (any, bool) { return "u1", true })
	bg := context.Background()
	policy := access.NewRolePolicy()
	policy.Grant("auditor", "notes:read:all")
	auditorCtx := access.WithRoles(access.WithPolicy(bg, policy), []string{"auditor"})

	for _, tc := range []struct {
		name   string
		ctx    context.Context
		target *entity.Entity
		want   int
	}{
		{"ordinary owner", bg, ownerScoped, 1},
		{"ordinary tenant", bg, tenantScoped, 1},
		{"cross-owner lifts owner", owner.AllowCrossOwner(bg), ownerScoped, 0},
		{"cross-tenant lifts tenant", tenant.AllowCrossTenant(bg), tenantScoped, 0},
		{"cross-owner keeps tenant", owner.AllowCrossOwner(bg), tenantScoped, 1},
		{"cross-tenant keeps owner", tenant.AllowCrossTenant(bg), ownerScoped, 1},
		{"CrossOwnerRead granted", auditorCtx, granted, 0},
		{"CrossOwnerRead ungranted", bg, granted, 1},
	} {
		if got := eagerScopeFilters(tc.ctx, tc.target); len(got) != tc.want {
			t.Errorf("%s: got %d filters (%v), want %d", tc.name, len(got), got, tc.want)
		}
	}
}

func TestListAll_NestedFilterParity(t *testing.T) {
	ch, _, _ := covRelWorld(t)
	rec := doHTTP(t, ch.List(), http.MethodGet, "/posts?author.name=alice", nil, asUser("u1"))
	wantStatus(t, rec, http.StatusOK)
	httpResp := decodeListResponse(t, rec.Body.String())

	rows, err := ch.ListAll(context.Background(), ListOptions{NestedFilters: []NestedFilter{{Relation: "author", Field: "name", Op: filter.OpEq, Value: "alice"}}})
	mustNoErr(t, err)
	if len(rows) != len(httpResp.Data) {
		t.Fatalf("in-process rows = %d, HTTP rows = %d", len(rows), len(httpResp.Data))
	}
	none, err := ch.ListAll(context.Background(), ListOptions{NestedFilters: []NestedFilter{{Relation: "author", Field: "name", Op: filter.OpEq, Value: "nobody"}}})
	mustNoErr(t, err)
	if len(none) != 0 {
		t.Errorf("non-matching nested filter returned %d rows, want 0", len(none))
	}
}

func TestCountAll_NestedFilter(t *testing.T) {
	ch, _, _ := covRelWorld(t)
	n, err := ch.CountAll(context.Background(), ListOptions{NestedFilters: []NestedFilter{{Relation: "author", Field: "name", Op: filter.OpEq, Value: "alice"}}})
	mustNoErr(t, err)
	if n != 2 {
		t.Errorf("CountAll nested = %d, want 2", n)
	}
}

func TestListAll_NestedFilterUnknownRelation(t *testing.T) {
	ch, _, _ := covRelWorld(t)
	_, err := ch.ListAll(context.Background(), ListOptions{NestedFilters: []NestedFilter{{Relation: "ghost", Field: "x", Op: filter.OpEq, Value: "y"}}})
	mustErr(t, err)
}

func postsCommentsWorld(t *testing.T, postRels, commentRels []entity.Relation) (map[string]*CrudHandler, stubRegistry, *sql.DB) {
	t.Helper()
	return newGraphHandlers(t, []entity.EntityConfig{
		makeEntityConfig("posts", "posts", "user_id", []schema.Field{strField("user_id", true), strField("title")},
			func(c *entity.EntityConfig) { c.Relations = postRels }),
		makeEntityConfig("comments", "comments", "user_id", []schema.Field{strField("user_id", true), strField("post_id", true), strField("body")},
			func(c *entity.EntityConfig) { c.Relations = commentRels }),
	}, `CREATE TABLE posts (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, title TEXT)`,
		`CREATE TABLE comments (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, post_id TEXT NOT NULL, body TEXT)`)
}

func listCountAs(t *testing.T, ch *CrudHandler, path, user string) int {
	t.Helper()
	rec := doHTTP(t, ch.List(), http.MethodGet, path, nil, asUser(user))
	wantStatus(t, rec, http.StatusOK)
	return len(decodeListResponse(t, rec.Body.String()).Data)
}

func TestNestedFilterCountsOnlyTheCallersOwnRows(t *testing.T) {
	hs, _, conn := postsCommentsWorld(t, []entity.Relation{entity.HasMany("comments", "comments", "post_id")}, nil)
	seedRows(t, conn, "posts", []map[string]any{{"id": "p1", "user_id": "alice", "title": "alice post"}})
	seedRows(t, conn, "comments", []map[string]any{
		{"id": "c-alice", "user_id": "alice", "post_id": "p1", "body": "alice comment"},
		{"id": "c-bob", "user_id": "bob", "post_id": "p1", "body": "bob secret"},
	})
	ch := hs["posts"]
	for _, tc := range []struct {
		q    string
		want int
	}{
		{"comments.body=alice+comment", 1},
		{"comments.body=bob+secret", 0},
		{"comments.body=no+such+comment+anywhere", 0},
		{"comments.body_like=bob", 0},
		{"comments.body_like=zzz", 0},
		{"comments.body_like=alice", 1},
		{"comments.body_in=bob+secret", 0},
		{"comments.body_in=alice+comment,other", 1},
	} {
		if got := listCountAs(t, ch, "/posts?"+tc.q, "alice"); got != tc.want {
			t.Errorf("SECURITY: [oracle] ?%s = %d rows, want %d", tc.q, got, tc.want)
		}
	}
}

func TestNestedFilterScopesTheManyToOneBranch(t *testing.T) {
	hs, _, conn := postsCommentsWorld(t, nil, []entity.Relation{entity.BelongsTo("post", "posts", "post_id")})
	seedRows(t, conn, "posts", []map[string]any{
		{"id": "p-alice", "user_id": "alice", "title": "alice title"},
		{"id": "p-bob", "user_id": "bob", "title": "bob secret title"},
	})
	seedRows(t, conn, "comments", []map[string]any{
		{"id": "c1", "user_id": "alice", "post_id": "p-alice", "body": "one"},
		{"id": "c2", "user_id": "alice", "post_id": "p-bob", "body": "two"},
	})
	ch := hs["comments"]
	if got := listCountAs(t, ch, "/comments?post.title=alice+title", "alice"); got != 1 {
		t.Errorf("alice own post title = %d, want 1", got)
	}
	if hit, miss := listCountAs(t, ch, "/comments?post.title=bob+secret+title", "alice"), listCountAs(t, ch, "/comments?post.title=no+such+title", "alice"); hit != miss {
		t.Errorf("SECURITY: [oracle] many-to-one hit=%d miss=%d", hit, miss)
	}
}

func TestResolveNestedFiltersCarriesNoCallerScope(t *testing.T) {
	target := publicGateEntity(t, "notes", &entity.ScopeConfig{OwnerField: "owner_id"})
	reg := stubRegistry{byName: map[string]*entity.Entity{"notes": target}}
	parent := gateEntity(t, "boards", entity.EntityConfig{
		Exposure:  &entity.ExposureConfig{CRUD: new(true), Public: true},
		Relations: []entity.Relation{{Type: entity.RelHasMany, Name: "notes", Entity: "notes", ForeignKey: []string{"board_id"}}},
	})
	got, err := resolveNestedFilters(parent, &reg, []NestedFilter{{Relation: "notes", Field: "body", Value: "x"}})
	mustNoErr(t, err)
	if len(got[0].scopes) != 0 {
		t.Errorf("in-process path gained caller scopes: %+v", got[0].scopes)
	}
	if sql, _ := buildExistsSubquery("boards", []string{"id"}, got[0]); strings.Contains(sql, "owner_id") {
		t.Errorf("in-process subquery narrowed by owner:\n%s", sql)
	}
}

func postsAuthorWorld(userFields []schema.Field, userRels ...entity.Relation) (*entity.Entity, *entity.Entity, stubRegistry) {
	users := entity.Define("users", entity.EntityConfig{Name: "users", Table: "users", Fields: userFields, Relations: userRels}.WithTimestamps(false))
	posts := entity.Define("posts", entity.EntityConfig{
		Name: "posts", Table: "posts", Fields: []schema.Field{strField("author_id")},
		Relations: []entity.Relation{entity.BelongsTo("author", "users", "author_id")},
	}.WithTimestamps(false))
	return posts, users, stubRegistry{byName: map[string]*entity.Entity{"users": users, "posts": posts}}
}

func repeatSlice(val string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = val
	}
	return out
}

func TestNestedFilterSurfacesAgree(t *testing.T) {
	posts, _, reg := postsAuthorWorld([]schema.Field{
		intField("age"), strField("nick_name"),
		{Name: "secret", Type: schema.String, NoQuery: true},
		{Name: "pass", Type: schema.String, Hidden: true},
		strField("manager_id"),
	}, entity.BelongsTo("manager", "users", "manager_id"))
	many := make([]string, filter.MaxINListEntries+1)
	for i := range many {
		many[i] = fmt.Sprint(i)
	}
	maxHops := "author" + strings.Repeat(".manager", maxIncludeDepth-1)
	for _, tc := range []struct {
		name   string
		spec   NestedFilter
		reason i18n.Phrase
	}{
		{"eq", NestedFilter{Relation: "author", Field: "age", Op: filter.OpEq, Value: "5"}, i18n.Phrase{}},
		{"gte", NestedFilter{Relation: "author", Field: "age", Op: filter.OpGte, Value: "5"}, i18n.Phrase{}},
		{"camel field", NestedFilter{Relation: "author", Field: "nickName", Op: filter.OpLike, Value: "al"}, i18n.Phrase{}},
		{"in", NestedFilter{Relation: "author", Field: "age", Op: filter.OpIn, Values: []string{"1", "2"}}, i18n.Phrase{}},
		{"self relation", NestedFilter{Relation: "author.manager", Field: "age", Op: filter.OpEq, Value: "1"}, i18n.Phrase{}},
		{"max hops", NestedFilter{Relation: maxHops, Field: "age", Op: filter.OpEq, Value: "1"}, i18n.Phrase{}},
		{"bad value", NestedFilter{Relation: "author", Field: "age", Op: filter.OpEq, Value: "abc"}, reasonNestedFilter},
		{"bad in value", NestedFilter{Relation: "author", Field: "age", Op: filter.OpIn, Values: []string{"1", "x"}}, reasonNestedFilter},
		{"in over cap", NestedFilter{Relation: "author", Field: "age", Op: filter.OpIn, Values: many}, reasonNestedInListOverCap},
		{"like on int", NestedFilter{Relation: "author", Field: "age", Op: filter.OpLike, Value: "1"}, reasonNestedFilter},
		{"no_query", NestedFilter{Relation: "author", Field: "secret", Op: filter.OpEq, Value: "x"}, reasonNestedNotFilterable},
		{"hidden", NestedFilter{Relation: "author", Field: "pass", Op: filter.OpEq, Value: "x"}, reasonNestedUnknownField},
		{"unknown field", NestedFilter{Relation: "author", Field: "nope", Op: filter.OpEq, Value: "x"}, reasonNestedUnknownField},
		{"unknown relation", NestedFilter{Relation: "editor", Field: "age", Op: filter.OpEq, Value: "1"}, reasonNestedUnknownRel},
		{"too many hops", NestedFilter{Relation: maxHops + ".manager", Field: "age", Op: filter.OpEq, Value: "1"}, reasonNestedTooManyHops},
	} {
		t.Run(tc.name, func(t *testing.T) { checkNestedSurfaceParity(t, posts, reg, tc.spec, tc.reason) })
	}
}

func checkNestedSurfaceParity(t *testing.T, posts *entity.Entity, reg stubRegistry, spec NestedFilter, reason i18n.Phrase) {
	t.Helper()
	key, values := spec.Relation+"."+spec.Field, []string{spec.Value}
	if spec.Op != filter.OpEq {
		key += "_" + string(spec.Op)
	}
	if spec.Op == filter.OpIn {
		values = []string{strings.Join(spec.Values, ",")}
	}
	viaHTTP, httpErr := parseNestedFiltersValues(url.Values{key: values}, posts, reg)
	viaGo, goErr := resolveNestedFilters(posts, reg, []NestedFilter{spec})
	if nestedReason(httpErr) != reason.Key() || nestedReason(goErr) != reason.Key() {
		t.Fatalf("refusals http=%q(%v) go=%q(%v), want %q", nestedReason(httpErr), httpErr, nestedReason(goErr), goErr, reason.Key())
	}
	if !reason.IsZero() {
		return
	}
	h, g := viaHTTP[0], viaGo[0]
	if h.Field != g.Field || h.Op != g.Op || h.Value != g.Value || !reflect.DeepEqual(h.Values, g.Values) ||
		h.colType != g.colType || len(h.Hops) != len(g.Hops) || h.table != g.table {
		t.Fatalf("HTTP %+v, in-process %+v", h, g)
	}
}

func nestedReason(err error) string {
	if err == nil {
		return ""
	}
	var p i18n.Phrased
	if !errors.As(err, &p) {
		return "unphrased"
	}
	reason, _ := p.Phrased()
	return reason.Key()
}

func unregisteredTargetPosts() (*entity.Entity, stubRegistry) {
	posts := entity.Define("posts", entity.EntityConfig{
		Fields:    []schema.Field{strField("id"), strField("author_id")},
		Relations: []entity.Relation{entity.BelongsTo("author", "auth_users", "author_id")},
	})
	return posts, stubRegistry{byName: map[string]*entity.Entity{"posts": posts}}
}

func TestNestedFilterRefusesUnregisteredTarget(t *testing.T) {
	posts, reg := unregisteredTargetPosts()
	if _, err := parseNestedFiltersValues(url.Values{"author.password_hash_like": {"$2a$"}}, posts, reg); err == nil || !strings.Contains(err.Error(), "auth_users") {
		t.Fatalf("SECURITY: unregistered target = %v, want error naming auth_users", err)
	}
}

func TestResolveNestedFiltersRefusesUnregisteredTarget(t *testing.T) {
	posts, reg := unregisteredTargetPosts()
	_, err := resolveNestedFilters(posts, reg, []NestedFilter{{Relation: "author", Field: "password_hash", Value: "x"}})
	mustErr(t, err)
}

func TestNestedFilterRefusesWithoutRegistry(t *testing.T) {
	posts, _ := unregisteredTargetPosts()
	_, err := parseNestedFiltersValues(url.Values{"author.password_hash_like": {"$2a$"}}, posts, nil)
	mustErr(t, err)
}

func assertNoSQLInjection(t *testing.T, sql string) {
	t.Helper()
	if strings.Contains(sql, ";") || strings.Contains(sql, "DROP") || strings.Contains(sql, "OR 1=1") {
		t.Fatalf("SECURITY: unsafe SQL generated: %s", sql)
	}
}

func TestBuildExistsSubquery_UnsafeRelationIdentifiers(t *testing.T) {
	for _, tc := range []struct {
		name, ppk string
		nf        nestedFilter
	}{
		{"unsafe BelongsTo fk", "id", nestedFilter{Relation: entity.Relation{Type: entity.RelManyToOne, Entity: "authors", ForeignKey: []string{"author_id; DROP TABLE users"}}, Field: "name", Op: "eq", Value: "alice"}},
		{"unsafe HasMany fk", "id", nestedFilter{Relation: entity.Relation{Type: entity.RelHasMany, Entity: "comments", ForeignKey: []string{"post_id; DROP TABLE users"}}, Field: "content", Op: "eq", Value: "test"}},
		{"unsafe ManyToMany through", "id", nestedFilter{Relation: entity.Relation{Type: entity.RelManyToMany, Entity: "tags", Through: "post_tags; DROP TABLE users", LocalKey: "post_id", ForeignKeyTarget: "tag_id"}, Field: "name", Op: "eq", Value: "go"}},
		{"unsafe ManyToMany local_key", "id", nestedFilter{Relation: entity.Relation{Type: entity.RelManyToMany, Entity: "tags", Through: "post_tags", LocalKey: "post_id OR 1=1", ForeignKeyTarget: "tag_id"}, Field: "name", Op: "eq", Value: "go"}},
		{"unsafe ManyToMany target_key", "id", nestedFilter{Relation: entity.Relation{Type: entity.RelManyToMany, Entity: "tags", Through: "post_tags", LocalKey: "post_id", ForeignKeyTarget: "tag_id OR 1=1"}, Field: "name", Op: "eq", Value: "go"}},
		{"unsafe parent pk", "id; SELECT 1", nestedFilter{Relation: entity.Relation{Type: entity.RelHasMany, Entity: "comments", ForeignKey: []string{"post_id"}}, Field: "content", Op: "eq", Value: "test"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sql, _ := buildExistsSubquery("posts", []string{tc.ppk}, tc.nf)
			assertNoSQLInjection(t, sql)
			if sql != "1 = 0" {
				t.Fatalf("got %q, want 1 = 0", sql)
			}
		})
	}
}

func TestBuildExistsSubquery_UnsafeHopChain(t *testing.T) {
	toAuthor := relationHop{Relation: entity.Relation{Type: entity.RelManyToOne, Entity: "authors", ForeignKey: []string{"author_id"}}, Target: &entity.Entity{Config: entity.EntityConfig{PrimaryKey: []string{"id"}}}, Table: "authors"}
	toTeam := relationHop{Relation: entity.Relation{Type: entity.RelManyToOne, Entity: "teams", ForeignKey: []string{"team_id"}}, Target: &entity.Entity{Config: entity.EntityConfig{PrimaryKey: []string{"id"}}}, Table: "teams"}
	nf := func(hops ...relationHop) nestedFilter {
		return nestedFilter{Hops: hops, Field: "name", Op: filter.OpEq, Value: "core"}
	}

	if sql, _ := buildExistsSubquery("posts", []string{"id"}, nf(toAuthor, toTeam)); !strings.Contains(sql, "EXISTS (SELECT 1 FROM teams") {
		t.Fatalf("safe chain missing second hop: %s", sql)
	}
	t.Run("unsafe target primary key", func(t *testing.T) {
		hop := toAuthor
		hop.Target = &entity.Entity{Config: entity.EntityConfig{PrimaryKey: []string{"id; DROP TABLE users"}}}
		sql, _ := buildExistsSubquery("posts", []string{"id"}, nf(hop, toTeam))
		assertNoSQLInjection(t, sql)
		if sql != "1 = 0" {
			t.Fatalf("want 1 = 0, got %s", sql)
		}
	})
	t.Run("unsafe scope on a later hop", func(t *testing.T) {
		hop := toTeam
		hop.Scopes = []filter.ParsedFilter{{Field: "org_id OR 1=1", Op: filter.OpEq, Value: "o1"}}
		sql, _ := buildExistsSubquery("posts", []string{"id"}, nf(toAuthor, hop))
		assertNoSQLInjection(t, sql)
		if sql != "1 = 0" {
			t.Fatalf("want 1 = 0, got %s", sql)
		}
	})
	t.Run("unsafe key on the second hop", func(t *testing.T) {
		hop := toTeam
		hop.Relation.ForeignKey = []string{"team_id; DROP TABLE users"}
		sql, _ := buildExistsSubquery("posts", []string{"id"}, nf(toAuthor, hop))
		assertNoSQLInjection(t, sql)
		if !strings.HasPrefix(sql, "EXISTS (SELECT 1 FROM authors") || !strings.HasSuffix(sql, "AND 1 = 0)") {
			t.Fatalf("want outer EXISTS closed with AND 1 = 0, got %s", sql)
		}
	})
}

func TestNestedINListCapEverySurface(t *testing.T) {
	hs, reg, conn := postsCommentsWorld(t, []entity.Relation{entity.HasMany("comments", "comments", "post_id")}, nil)
	seedRows(t, conn, "posts", []map[string]any{{"id": "p1", "user_id": "alice", "title": "alice post"}})
	seedRows(t, conn, "comments", []map[string]any{
		{"id": "c-1", "user_id": "alice", "post_id": "p1", "body": "first"},
		{"id": "c-2", "user_id": "bob", "post_id": "p1", "body": "second"},
	})
	ch, fields := hs["posts"], []schema.Field{strField("title")}
	over := filter.MaxINListEntries + 1
	overCommas := strings.Repeat("v,", over-1) + "v"

	t.Run("flat_field_in_reference", func(t *testing.T) {
		_, err := filter.ParseFiltersValues(url.Values{"title_in": {overCommas}}, fields)
		mustErr(t, err)
	})
	t.Run("where_json_values_reference", func(t *testing.T) {
		_, err := filter.ParseWhere(fmt.Sprintf(`{"field":"title","op":"in","values":[%s]}`, strings.Join(repeatSlice(`"v"`, over), ",")), fields)
		mustErr(t, err)
	})
	t.Run("where_json_comma_value_reference", func(t *testing.T) {
		_, err := filter.ParseWhere(fmt.Sprintf(`{"field":"title","op":"in","value":"%s"}`, overCommas), fields)
		mustErr(t, err)
	})
	t.Run("nested_http_field_in", func(t *testing.T) {
		_, err := parseNestedFiltersValues(url.Values{"comments.body_in": {overCommas}}, ch.Entity, reg)
		mustErr(t, err)
	})
	t.Run("in_process_values", func(t *testing.T) {
		_, err := resolveNestedFilters(ch.Entity, reg, []NestedFilter{{Relation: "comments", Field: "body", Op: filter.OpIn, Values: repeatSlice("v", over)}})
		mustErr(t, err)
	})
	_, err := resolveNestedFilters(ch.Entity, reg, []NestedFilter{{Relation: "comments", Field: "body", Op: filter.OpIn, Values: repeatSlice("v", filter.MaxINListEntries)}})
	mustNoErr(t, err)
}

func TestNestedIn_BelongsToCoalescesToIN(t *testing.T) {
	nf := nestedFilter{Relation: entity.Relation{Type: entity.RelManyToOne, Name: "author", Entity: "users", ForeignKey: []string{"author_id"}}, Field: "name", Op: filter.OpIn, Values: []string{"alice", "bob"}}
	sql, args := buildExistsSubquery("posts", []string{"id"}, nf)
	if !strings.Contains(sql, "users.name IN ($1,$2)") || strings.Count(sql, "EXISTS") != 1 || len(args) != 2 || args[0] != "alice" || args[1] != "bob" {
		t.Errorf("sql=%s args=%v, want coalesced IN with [alice bob]", sql, args)
	}
}

func TestNestedLikeRefusesUnstorableText(t *testing.T) {
	for _, v := range []string{"a\xffb", "a\x00b"} {
		mustErr(t, checkNestedValues("author.name_like", nestedFilter{Op: filter.OpLike, Value: v, colType: schema.String}))
	}
	mustNoErr(t, checkNestedValues("author.name_like", nestedFilter{Op: filter.OpLike, Value: "ada", colType: schema.String}))
}

func TestNestedFilterHopRefusesUnreadableTarget(t *testing.T) {
	gated := gateEntity(t, "secrets", entity.EntityConfig{Exposure: &entity.ExposureConfig{CRUD: new(true), Access: entity.AccessControl{Read: "secrets:read"}}})
	reg := stubRegistry{byName: map[string]*entity.Entity{"secrets": gated}}
	ch := &CrudHandler{Entity: publicGateEntity(t, "boards", nil), Registry: &reg}
	rel := entity.Relation{Type: entity.RelHasMany, Name: "secrets", Entity: "secrets", ForeignKey: []string{"board_id"}}
	mustErr(t, ch.scopeNestedFiltersForCaller(context.Background(), []nestedFilter{{Hops: []relationHop{{Relation: rel, Target: gated, Table: "secrets"}}, Relation: rel, Field: "body"}}))
}

func TestNestedFilterValueTypeChecked(t *testing.T) {
	posts, _, reg := postsAuthorWorld([]schema.Field{intField("age")})
	_, err := parseNestedFiltersValues(url.Values{"author.age": {"abc"}}, posts, reg)
	mustErr(t, err)
	_, err = parseNestedFiltersValues(url.Values{"author.age": {"5"}}, posts, reg)
	mustNoErr(t, err)
}

func TestNestedFilterPivotScopesReachSQL(t *testing.T) {
	rel := entity.ManyToMany("tags", "tags", "post_tags", "post_id", "tag_id")
	tags := entity.Define("tags", entity.EntityConfig{Name: "tags", Table: "tags", Fields: []schema.Field{strField("label")}}.WithTimestamps(false))
	nf := nestedFilter{
		Hops:     []relationHop{{Relation: rel, Target: tags, Table: "tags", PivotScopes: []filter.ParsedFilter{{Field: "user_id", Op: filter.OpEq, Value: "u1"}}}},
		Relation: rel, Field: "label", Op: filter.OpEq, Value: "go",
	}
	if sql, args := buildExistsSubquery("posts", []string{"id"}, nf); !strings.Contains(sql, "post_tags.user_id") || len(args) != 2 {
		t.Fatalf("pivot scope missing: %s %v", sql, args)
	}
}

func TestNestedFilterFieldIsOneIdentifier(t *testing.T) {
	for _, bad := range []string{"a.b", "a b", "a;--", "name OR 1=1"} {
		if isSafeIdentifier(bad) {
			t.Errorf("isSafeIdentifier(%q) = true", bad)
		}
	}
	rel := entity.Relation{Type: entity.RelHasMany, Name: "c", Entity: "c", ForeignKey: []string{"p_id"}}
	if sql, _ := buildExistsSubquery("p", []string{"id"}, nestedFilter{Relation: rel, Field: "x OR 1=1", Op: filter.OpEq, Value: "v"}); sql != "1 = 0" {
		t.Fatalf("unsafe field rendered %q, want 1 = 0", sql)
	}
}

func TestNestedFilterInProcessHookScopesAreOptIn(t *testing.T) {
	posts, _, reg := postsAuthorWorld([]schema.Field{intField("age")})
	userHooks := hook.NewHookRegistry()
	userHooks.RegisterHook(hook.BeforeList, func(_ context.Context, d any) error {
		d.(*hook.ListPayload).AddWhere("age > $1", 0)
		return nil
	})
	ch := &CrudHandler{Entity: posts, Registry: reg, ChildHooks: func(name string) *hook.HookRegistry {
		if name == "users" {
			return userHooks
		}
		return nil
	}}
	scoped := func(ctx context.Context) int {
		nf, err := resolveNestedFilters(posts, reg, []NestedFilter{{Relation: "author", Field: "age", Op: filter.OpEq, Value: "5"}})
		mustNoErr(t, err)
		mustNoErr(t, ch.scopeNestedFiltersInProcess(ctx, nf))
		return len(nf[0].Hops[0].HookScopes)
	}
	if n := scoped(context.Background()); n != 0 {
		t.Errorf("without WithReadHooks: %d clauses, want 0", n)
	}
	if n := scoped(WithReadHooks(context.Background())); n != 1 {
		t.Errorf("under WithReadHooks: %d clauses, want 1", n)
	}
}

func TestInProcessNestedFilterEmitsColumn(t *testing.T) {
	posts, _, reg := postsAuthorWorld([]schema.Field{{Name: "display_name", WireName: "displayName", Type: schema.String}})
	nf, err := resolveNestedFilters(posts, reg, []NestedFilter{{Relation: "author", Field: "displayName", Op: filter.OpEq, Value: "x"}})
	mustNoErr(t, err)
	if nf[0].Field != "display_name" {
		t.Fatalf("field = %q, want display_name", nf[0].Field)
	}
}

func TestNestedFilterMisalignedHopMatchesNothing(t *testing.T) {
	child := entity.Define("lines", entity.EntityConfig{Name: "lines", Table: "lines", Fields: []schema.Field{strField("a"), strField("b")}}.WithTimestamps(false))
	rel := entity.Relation{Type: entity.RelHasMany, Name: "lines", Entity: "lines", ForeignKey: []string{"a", "b"}}
	if sql, _ := buildExistsSubquery("orders", []string{"id"}, nestedFilter{Hops: []relationHop{{Relation: rel, Target: child, Table: "lines"}}, Relation: rel, Field: "a", Op: filter.OpEq, Value: "x"}); sql != "1 = 0" {
		t.Fatalf("misaligned hop rendered %q, want 1 = 0", sql)
	}
}

func TestNestedFilterOrderIsStable(t *testing.T) {
	posts, _, reg := postsAuthorWorld([]schema.Field{strField("a"), strField("b"), strField("c")})
	q := url.Values{"author.c": {"1"}, "author.a": {"1"}, "author.b": {"1"}, "author.d": {"1"}, "author.e": {"1"}}
	for range 30 {
		if _, err := parseNestedFiltersValues(q, posts, reg); err == nil || !strings.Contains(err.Error(), `"d"`) {
			t.Fatalf("first refusal = %v, want author.d", err)
		}
		nf, err := parseNestedFiltersValues(url.Values{"author.c": {"1"}, "author.a": {"1"}, "author.b": {"1"}}, posts, reg)
		if err != nil || nf[0].Field != "a" || nf[1].Field != "b" || nf[2].Field != "c" {
			t.Fatalf("filters out of order: %v %v", nf, err)
		}
	}
}
