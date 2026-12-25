package crud

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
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
