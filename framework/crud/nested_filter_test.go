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
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/owner"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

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
