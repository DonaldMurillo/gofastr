package admin

import (
	"context"
	"database/sql"
	"encoding/json"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	appui "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/framework/owner"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
)

func lockedPosts() entity.EntityConfig {
	c := postsConfig()
	c.Exposure = &entity.ExposureConfig{Access: entity.AccessControl{Read: "posts:read", Create: "posts:write", Update: "posts:write", Delete: "posts:write"}}
	return c
}

func trashedPosts() entity.EntityConfig {
	c := lockedPosts()
	c.Scope = &entity.ScopeConfig{SoftDelete: true}
	return c
}

func statefulPosts() entity.EntityConfig {
	c := lockedPosts()
	c.States = &entity.StatesConfig{Field: "status", Transitions: []entity.Transition{{Key: "publish", From: []string{"draft"}, To: "published"}}}
	return c
}

func orgDocs() entity.EntityConfig {
	return entity.EntityConfig{Table: "org_docs", Scope: &entity.ScopeConfig{MultiTenant: true}, Fields: []schema.Field{{Name: "title", Type: schema.String, Required: true}}}.WithTimestamps(false)
}

func withPolicy(h http.Handler) http.Handler {
	p := access.NewRolePolicy()
	_ = p.Grant("admin", "unrelated:thing")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := access.WithPolicy(r.Context(), p)
		h.ServeHTTP(w, r.WithContext(access.WithRoles(ctx, callerHeldRoles(ctx))))
	})
}

func (x *env) withGrant(user roleUser, perms ...access.Permission) http.Handler {
	p := access.NewRolePolicy()
	p.Register(perms...)
	mustNoErr(x.t, p.Grant("admin", perms...))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := access.WithRoles(access.WithPolicy(handler.SetUser(r.Context(), user), p), user.roles)
		x.h.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (x *env) postStatus(id string) string {
	x.t.Helper()
	var s string
	mustNoErr(x.t, x.db.QueryRow(`SELECT status FROM posts WHERE id = ?`, id).Scan(&s))
	return s
}

func jsonReq(method, path, body string) *http.Request {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	return req
}

func TestElevationStopsAtExposedEntities(t *testing.T) {
	notes := lockedPosts()
	notes.Table, notes.Exposure = "notes", &entity.ExposureConfig{Access: entity.AccessControl{Read: "notes:read"}}
	x := setup(t, map[string]entity.EntityConfig{"posts": lockedPosts(), "notes": notes}, Config{Entities: []string{"posts"}}, nil)
	p := access.NewRolePolicy()
	_ = p.Grant("admin", "unrelated:thing")
	ctx := x.b.elevate(access.WithRoles(access.WithPolicy(context.Background(), p), []string{"admin"}))
	for name, want := range map[string]bool{"posts": true, "notes": false} {
		ch, err := x.app.CrudHandler(name)
		mustNoErr(t, err)
		if ch.CanReadScoped(ctx) != want {
			t.Errorf("SECURITY: elevated read of %s != %v", name, want)
		}
	}
}

func TestEntitiesNoneExposedByDefault(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{}, nil)
	mustStatus(t, get(x.as(theAdmin), "/admin/entities/posts"), http.StatusNotFound)
	if serve(x.as(theAdmin), jsonReq(http.MethodPost, "/admin/api/posts", `{"title":"x"}`)).Code == http.StatusCreated {
		t.Fatal("SECURITY: admin API wrote unexposed entity")
	}
}

func TestEntitiesUnknownNameFailsBoot(t *testing.T) {
	if _, _, err := trySetup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{Entities: []string{"post"}}, nil); err == nil || !strings.Contains(err.Error(), `"post"`) {
		t.Fatalf("Init = %v", err)
	}
}

func TestEntitiesNeedTheUI(t *testing.T) {
	if _, _, err := trySetup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{Entities: []string{"posts"}}, func(_ *env, c *Config) { c.UI = nil }); err == nil || !strings.Contains(err.Error(), "Config.UI") {
		t.Fatalf("Init = %v", err)
	}
}

func TestEntitiesOnlyNamedAreExposed(t *testing.T) {
	h := setup(t, map[string]entity.EntityConfig{"posts": postsConfig(), "notes": notesConfig()}, Config{Entities: []string{"posts"}}, nil).as(theAdmin)
	mustStatus(t, get(h, "/admin/entities/notes"), http.StatusNotFound)
	mustStatus(t, get(h, "/admin/_count/notes"), http.StatusNotFound)
	mustNotContain(t, get(h, "/admin").Body.String(), "/admin/entities/notes")
}

func TestAllEntitiesSkipsCRUDOff(t *testing.T) {
	off, no := notesConfig(), false
	off.Exposure = &entity.ExposureConfig{CRUD: &no}
	h := setup(t, map[string]entity.EntityConfig{"posts": postsConfig(), "notes": off}, Config{AllEntities: true}, nil).as(theAdmin)
	mustStatus(t, get(h, "/admin/entities/posts"), http.StatusOK)
	mustStatus(t, get(h, "/admin/entities/notes"), http.StatusNotFound)
}

func TestRawTableNotServed(t *testing.T) {
	addRaw := func(x *env, _ *Config) {
		x.app.Table(migrate.Table{Name: "claims", Columns: []migrate.Column{
			{Name: "room", Type: schema.UUID, RawType: "UUID", PrimaryKey: true},
			{Name: "slot", Type: schema.String, PrimaryKey: true},
			{Name: "label", Type: schema.String},
		}})
	}
	h := setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{AllEntities: true}, addRaw).as(theAdmin)
	mustStatus(t, get(h, "/admin/entities/posts"), http.StatusOK)
	mustStatus(t, get(h, "/admin/entities/claims"), http.StatusNotFound)
	if _, _, err := trySetup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{Entities: []string{"posts", "claims"}}, addRaw); err == nil || !strings.Contains(err.Error(), "more than one spelling") {
		t.Errorf("UUID raw table = %v", err)
	}
}

func TestEntityListEscapesValues(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{Entities: []string{"posts"}}, nil)
	x.insert("posts", map[string]any{"id": "p1", "title": "<script>alert(1)</script>", "status": "draft"})
	x.insert("posts", map[string]any{"id": "p2", "title": "Second", "status": "published"})
	body := get(x.as(theAdmin), "/admin/entities/posts").Body.String()
	mustNotContain(t, body, "<script>alert(1)</script>")
	mustContain(t, body, "&lt;script&gt;", "Second")
}

func TestEntityElevationLiftsAccess(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": lockedPosts()}, Config{Entities: []string{"posts"}}, nil)
	x.insert("posts", map[string]any{"id": "p1", "title": "Locked one", "status": "draft"})
	h := withPolicy(x.as(theAdmin))
	mustStatus(t, get(h, "/posts"), http.StatusForbidden)
	for _, p := range []string{"/admin/entities/posts", "/admin/entities/posts/p1", "/admin/_count/posts"} {
		if body := get(h, p).Body.String(); !strings.Contains(body, "Locked one") && !strings.Contains(body, ">1<") {
			t.Errorf("admin cannot read %s", p)
		}
	}
	mustStatus(t, serve(h, jsonReq(http.MethodPost, "/admin/api/posts", `{"title":"Made here","status":"draft"}`)), http.StatusCreated)
	mustStatus(t, serve(h, jsonReq(http.MethodPatch, "/admin/api/posts/p1", `{"title":"Renamed"}`)), http.StatusOK)
	if len(x.auditOps("posts")) != 2 {
		t.Fatalf("audit ops = %v", x.auditOps("posts"))
	}
	mustStatus(t, serve(withPolicy(x.as(aReader)), jsonReq(http.MethodDelete, "/admin/api/posts/p1", "")), http.StatusForbidden)
}

func TestEntityElevationKeepsTenantScope(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"org_docs": orgDocs()}, Config{Entities: []string{"org_docs"}}, nil)
	x.insert("org_docs", map[string]any{"id": "da", "title": "doc for tenant-a", "tenant_id": "tenant-a"})
	x.insert("org_docs", map[string]any{"id": "db", "title": "doc for tenant-b", "tenant_id": "tenant-b"})
	a := asTenant(x.h, theAdmin, "tenant-a")
	list := get(a, "/admin/entities/org_docs").Body.String()
	mustContain(t, list, "doc for tenant-a")
	mustNotContain(t, list, "doc for tenant-b")
	mustNotContain(t, get(a, "/admin/entities/org_docs/db").Body.String(), "doc for tenant-b")
	if serve(a, jsonReq(http.MethodPatch, "/admin/api/org_docs/db", `{"title":"hijacked"}`)).Code == http.StatusOK {
		t.Error("SECURITY: updated other tenant's row")
	}
	mustContain(t, get(a, "/admin/_count/org_docs").Body.String(), ">1<")
	mustNotContain(t, get(x.as(theAdmin), "/admin/entities/org_docs").Body.String(), "doc for tenant")
}

func TestEntityRecordTitleInCrumbs(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{Entities: []string{"posts"}}, nil)
	x.insert("posts", map[string]any{"id": "p1", "title": "Hello world", "status": "draft"})
	mustContain(t, get(x.as(theAdmin), "/admin/entities/posts/p1").Body.String(), "<title>Hello world", `aria-current="page"`, "Hello world")
	mustNotContain(t, get(x.as(theAdmin), "/admin/entities/posts/missing").Body.String(), "Hello world")
}

func TestEntityCountReadsAndFormats(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig().WithTimestamps(true)}, Config{Entities: []string{"posts"}}, nil)
	for _, id := range []string{"p1", "p2", "p3"} {
		x.insert("posts", map[string]any{"id": id, "title": id, "status": "draft"})
	}
	body := mustStatus(t, get(x.as(theAdmin), "/admin/_count/posts"), http.StatusOK)
	mustContain(t, body, ">3<", `href="/admin/entities/posts"`)
	mustNotContain(t, body, "Updated")
	mustContain(t, get(x.as(theAdmin), "/admin").Body.String(), `data-cui-poll-src="/admin/_count/posts"`, `href="/admin/entities/posts/create"`)
	x.insert("posts", map[string]any{"id": "p4", "title": "p4", "status": "draft", "updated_at": time.Now().UTC().Add(-2*time.Hour - time.Minute).Format("2006-01-02 15:04:05")})
	mustContain(t, get(x.as(theAdmin), "/admin/_count/posts").Body.String(), "Updated 2h ago")
	ctx := context.Background()
	if countText(ctx, 12345, true) != "10,000+" || countText(ctx, 9999, true) != "9,999" || countText(i18n.WithContext(ctx, i18n.Locale{Tag: "fr"}), 9999, true) != "9\u202f999" || countText(ctx, 3, false) != "—" {
		t.Error("countText formatting mismatch")
	}
}

func TestCountFallsBackToBoundedRead(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig().WithTimestamps(true)}, Config{Entities: []string{"posts"}}, nil)
	for _, id := range []string{"p1", "p2", "p3"} {
		x.insert("posts", map[string]any{"id": id, "title": id, "status": "draft"})
	}
	prev := countDeadline
	countDeadline = 0
	t.Cleanup(func() { countDeadline = prev })
	mustContain(t, get(x.as(theAdmin), "/admin/_count/posts").Body.String(), ">3<")
}

func TestCountTextStopsBeingExactAtManyRows(t *testing.T) {
	if got := countText(context.Background(), manyRows, true); got != "10,000+" {
		t.Errorf("countText(%d) = %q", manyRows, got)
	}
}

func TestEntityScreensOpenAsDrawers(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{Entities: []string{"posts"}}, nil)
	posts, err := x.app.Registry.Get("posts")
	mustNoErr(t, err)
	list := x.b.entityBase(posts)
	want := map[string]bool{list + "/create": false, list + "/:id": false}
	for _, r := range x.site.Routes() {
		if _, ok := want[r.Path]; !ok {
			if r.Path == list && r.Intercept != nil {
				t.Errorf("list intercepts: %+v", r.Intercept)
			}
			continue
		}
		if r.Intercept == nil || r.Intercept.From != list || r.Intercept.As != appui.ScreenDrawer {
			t.Errorf("%s bad intercept: %+v", r.Path, r.Intercept)
		}
		want[r.Path] = true
	}
	for p, seen := range want {
		if !seen {
			t.Errorf("no screen at %s", p)
		}
	}
}

func TestRecordDrawerSteps(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{Entities: []string{"posts"}}, nil)
	for _, p := range [][2]string{{"p1", "Alpha"}, {"p2", "Bravo"}, {"p3", "Charlie"}} {
		x.insert("posts", map[string]any{"id": p[0], "title": p[1], "status": "draft"})
	}
	posts, err := x.app.Registry.Get("posts")
	mustNoErr(t, err)
	list := x.b.entityBase(posts)
	req := httptest.NewRequest(http.MethodGet, list+"/p2", nil)
	req.Header.Set("X-Gofastr-Navigate", "1")
	req.Header.Set("X-Gofastr-Intercept", "1")
	req.Header.Set("X-Gofastr-From", list+"?sort=title&dir=desc")
	body := serve(x.as(theAdmin), req).Body.String()
	for label, want := range map[string]string{"Previous": list + "/p3", "Next": list + "/p1"} {
		mustContain(t, regexp.MustCompile(`<a[^>]*aria-label="`+label+` record"[^>]*>`).FindString(body), `href="`+want+`"`, "data-cui-intercept-swap")
	}
}

func commentsConfig() entity.EntityConfig {
	return entity.EntityConfig{
		Table: "comments",
		Fields: []schema.Field{
			{Name: "body", Type: schema.String, Required: true},
			{Name: "post_id", Type: schema.Relation, To: "posts"},
		},
		Relations: []entity.Relation{entity.BelongsTo("post", "posts", "post_id")},
	}.WithTimestamps(false)
}

func TestCreateOpensOverRelatedRecord(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig(), "comments": commentsConfig()}, Config{Entities: []string{"posts", "comments"}}, nil)
	also := map[string][]string{}
	for _, r := range x.site.Routes() {
		if r.Intercept != nil {
			also[r.Path] = r.Intercept.AlsoFrom
		}
	}
	if !slices.Equal(also["/admin/entities/comments/create"], []string{"/admin/entities/posts/:id"}) || len(also["/admin/entities/posts/create"]) != 0 {
		t.Errorf("create intercept mismatch: %v", also)
	}
}

func TestRelatedRecordStacksAsDrawer(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig(), "comments": commentsConfig()}, Config{Entities: []string{"posts", "comments"}}, nil)
	x.insert("posts", map[string]any{"id": "p1", "title": "Alpha", "status": "draft"})
	x.insert("comments", map[string]any{"id": "c1", "body": "First", "post_id": "p1"})
	drawer := func(path, from string) bool {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("X-Gofastr-Navigate", "1")
		req.Header.Set("X-Gofastr-Intercept", "1")
		req.Header.Set("X-Gofastr-From", from)
		return strings.Contains(serve(x.as(theAdmin), req).Body.String(), `data-cui-comp="ui-drawer-bar"`)
	}
	if !drawer("/admin/entities/posts/p1", "/admin/entities/comments/c1") || !drawer("/admin/entities/comments/c1", "/admin/entities/posts/p1") || drawer("/admin/entities/posts/p1", "/admin/") {
		t.Error("related record drawer stacking mismatch")
	}
}

func TestHasManyIsNoParentOrRelatedList(t *testing.T) {
	posts := postsConfig()
	posts.Relations = []entity.Relation{entity.HasMany("comments", "comments", "post_id")}
	comments := commentsConfig()
	comments.Relations = nil
	x := setup(t, map[string]entity.EntityConfig{"posts": posts, "comments": comments}, Config{Entities: []string{"posts", "comments"}}, nil)
	x.insert("posts", map[string]any{"id": "p1", "title": "Alpha", "status": "draft"})
	x.insert("comments", map[string]any{"id": "c1", "body": "First words", "post_id": "p1"})
	mustNotContain(t, get(x.as(theAdmin), "/admin/entities/comments/c1?tab=related").Body.String(), i18nui.EntitySlotFailedBody.English(), "?tab=related")
	mustContain(t, get(x.as(theAdmin), "/admin/entities/posts/p1?tab=related").Body.String(), `id="eui-related-comments"`, "First words")
	also := map[string][]string{}
	for _, r := range x.site.Routes() {
		if r.Intercept != nil {
			also[r.Path] = r.Intercept.AlsoFrom
		}
	}
	for path, want := range map[string][]string{
		"/admin/entities/posts/create": nil, "/admin/entities/comments/create": {"/admin/entities/posts/:id"},
		"/admin/entities/posts/:id": {"/admin/entities/comments/:id"}, "/admin/entities/comments/:id": {"/admin/entities/posts/:id"},
	} {
		if !slices.Equal(also[path], want) {
			t.Errorf("%s opens over %v, want %v", path, also[path], want)
		}
	}
}

func TestAdminTrashRestoresAndPurges(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": trashedPosts()}, Config{Entities: []string{"posts"}}, nil)
	x.insert("posts", map[string]any{"id": "p1", "title": "Binned one", "status": "draft", "deleted_at": "2026-01-01T00:00:00Z"})
	x.insert("posts", map[string]any{"id": "p2", "title": "Binned two", "status": "draft", "deleted_at": "2026-01-01T00:00:00Z"})
	h := withPolicy(x.as(theAdmin))
	mustContain(t, get(h, "/admin/entities/posts?view=deleted").Body.String(), "Binned one")
	mustStatus(t, serve(withPolicy(x.as(aReader)), jsonReq(http.MethodPost, "/admin/api/posts/p1/_restore", `{}`)), http.StatusForbidden)
	mustStatus(t, serve(h, jsonReq(http.MethodPost, "/admin/api/posts/p1/_restore", `{}`)), http.StatusOK)
	body := get(h, "/admin/entities/posts").Body.String()
	mustContain(t, body, "Binned one")
	if !regexp.MustCompile(`>All<span [^>]*class="fui-tab-nav__badge"[^>]*>1</span>`).MatchString(body) || !regexp.MustCompile(`>Deleted<span [^>]*class="fui-tab-nav__badge"[^>]*>1</span>`).MatchString(body) {
		t.Fatal("view tabs missing counts")
	}
	mustStatus(t, serve(h, jsonReq(http.MethodPost, "/admin/api/posts/p2/_purge", `{}`)), http.StatusOK)
	var n int
	mustNoErr(t, x.db.QueryRow(`SELECT COUNT(*) FROM posts WHERE id = 'p2'`).Scan(&n))
	if n != 0 {
		t.Fatal("purged row still stored")
	}
}

func TestAdminOverrideNeedsCapability(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": statefulPosts()}, Config{Entities: []string{"posts"}}, nil)
	x.insert("posts", map[string]any{"id": "p1", "title": "Stuck one", "status": "published"})
	body := `{"state":"draft","reason":"published by mistake"}`
	plain := withPolicy(x.as(theAdmin))
	mustNotContain(t, get(plain, "/admin/entities/posts/p1").Body.String(), "published by mistake", "-override")
	msg := mustStatus(t, serve(plain, jsonReq(http.MethodPost, "/admin/api/posts/p1/_override", body)), http.StatusForbidden)
	if strings.Contains(msg, "{entity}") || x.postStatus("p1") != "published" {
		t.Fatalf("refusal/status mismatch: %s / %s", msg, x.postStatus("p1"))
	}
	granted := x.withGrant(theAdmin, "posts:override_state")
	mustContain(t, get(granted, "/admin/entities/posts/p1").Body.String(), "-override")
	mustStatus(t, serve(granted, jsonReq(http.MethodPost, "/admin/api/posts/p1/_override", body)), http.StatusOK)
	if x.postStatus("p1") != "draft" || !slices.Equal(x.auditOps("posts"), []string{"state_override"}) {
		t.Fatalf("status=%q ops=%v", x.postStatus("p1"), x.auditOps("posts"))
	}
}

func TestAdminToolsMountTogether(t *testing.T) {
	c := statefulPosts()
	c.Scope = &entity.ScopeConfig{SoftDelete: true}
	h := setup(t, map[string]entity.EntityConfig{"posts": c}, Config{Entities: []string{"posts"}, SavedViews: true}, nil).as(theAdmin)
	rr := post(h, "/admin/api/posts/_views", url.Values{"name": {"Drafts"}, "filter": {`status = "draft"`}, "back": {"/admin/entities/posts"}})
	mustStatus(t, rr, http.StatusSeeOther)
	saved, err := url.Parse(rr.Header().Get("Location"))
	mustNoErr(t, err)
	mustStatus(t, post(h, "/admin/api/posts/_views/_delete?id="+url.QueryEscape(saved.Query().Get("saved")), url.Values{"back": {"/admin/entities/posts"}}), http.StatusSeeOther)
	mustNotContain(t, get(h, "/admin/entities/posts").Body.String(), "Drafts")
}

func TestAdminSavedViewsPerAdmin(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{Entities: []string{"posts"}, SavedViews: true}, nil)
	x.insert("posts", map[string]any{"id": "p1", "title": "Draft one", "status": "draft"})
	x.insert("posts", map[string]any{"id": "p2", "title": "Live one", "status": "published"})
	h := x.as(theAdmin)
	rr := post(h, "/admin/api/posts/_views", url.Values{"name": {"Drafts only"}, "filter": {`status = "draft"`}, "back": {"/admin/entities/posts"}})
	mustStatus(t, rr, http.StatusSeeOther)
	loc := rr.Header().Get("Location")
	if !strings.HasPrefix(loc, "/admin/entities/posts?") || !strings.Contains(loc, "saved=") {
		t.Fatalf("loc = %q", loc)
	}
	page := get(h, loc).Body.String()
	mustContain(t, page, "Drafts only", "Draft one")
	mustNotContain(t, page, "Live one")
	other := get(x.as(roleUser{id: "admin-2", roles: []string{"admin"}}), loc).Body.String()
	mustNotContain(t, other, "Drafts only")
	mustContain(t, other, "Live one")
	if vs, err := x.b.SavedViews().List(context.Background(), "posts"); err == nil && len(vs) != 0 {
		t.Fatal("SECURITY: store listed views without user")
	}
}

func TestAdminSavesAViewOfALockedEntity(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": lockedPosts()}, Config{Entities: []string{"posts"}, SavedViews: true}, nil)
	mustStatus(t, post(withPolicy(x.as(theAdmin)), "/admin/api/posts/_views", url.Values{"name": {"Drafts only"}, "filter": {`status = "draft"`}, "back": {"/admin/entities/posts"}}), http.StatusSeeOther)
}

func enrollmentsEnv(t *testing.T) *env {
	t.Helper()
	x := setup(t, map[string]entity.EntityConfig{"enrollments": entity.EntityConfig{
		Table: "enrollments", PrimaryKey: []string{"student_id", "course_id"}, SearchFields: []string{"grade"},
		Fields: []schema.Field{{Name: "student_id", Type: schema.String, Required: true}, {Name: "course_id", Type: schema.String, Required: true}, {Name: "grade", Type: schema.String}},
	}.WithTimestamps(false)}, Config{Entities: []string{"enrollments"}}, nil)
	x.insert("enrollments", map[string]any{"student_id": "s1", "course_id": "c1", "grade": "Alpha"})
	x.insert("enrollments", map[string]any{"student_id": "a/b", "course_id": "c1", "grade": "Gamma"})
	return x
}

func (x *env) grade(student, course string) string {
	x.t.Helper()
	var g string
	if err := x.db.QueryRow(`SELECT grade FROM enrollments WHERE student_id = ? AND course_id = ?`, student, course).Scan(&g); err != nil {
		return "<" + err.Error() + ">"
	}
	return g
}

func TestCompositeRecordScreen(t *testing.T) {
	h := enrollmentsEnv(t).as(theAdmin)
	mustContain(t, mustStatus(t, get(h, "/admin/entities/enrollments/s1/c1"), http.StatusOK), "Alpha")
	mustContain(t, mustStatus(t, get(h, "/admin/entities/enrollments/a%2Fb/c1"), http.StatusOK), "Gamma")
	mustStatus(t, get(h, "/admin/entities/enrollments/s1"), http.StatusNotFound)
	mustStatus(t, get(h, "/admin/entities/enrollments/a/b/c1"), http.StatusNotFound)
}

func TestAdminMissingRecord404(t *testing.T) {
	h := enrollmentsEnv(t).as(theAdmin)
	mustContain(t, mustStatus(t, get(h, "/admin/entities/enrollments/s9/c9"), http.StatusNotFound), `aria-label="Not found"`)
	req := httptest.NewRequest(http.MethodGet, "/admin/entities/enrollments/s9/c9", nil)
	req.Header.Set("X-Gofastr-Navigate", "1")
	mustStatus(t, serve(h, req), http.StatusNotFound)
}

func TestCompositeCrumbNamesSlashKey(t *testing.T) {
	mustContain(t, get(enrollmentsEnv(t).as(theAdmin), "/admin/entities/enrollments/a%2Fb/c1").Body.String(), `aria-current="page" class="fui-breadcrumbs__link">a/b</span>`)
}

func TestCompositeAdminWrites(t *testing.T) {
	x := enrollmentsEnv(t)
	mustStatus(t, serve(x.as(theAdmin), jsonReq(http.MethodPatch, "/admin/api/enrollments/a%2Fb/c1", `{"grade":"Delta"}`)), http.StatusOK)
	if x.grade("a/b", "c1") != "Delta" || x.grade("s1", "c1") != "Alpha" {
		t.Fatalf("grades = %q / %q", x.grade("a/b", "c1"), x.grade("s1", "c1"))
	}
	if rr := serve(x.as(theAdmin), jsonReq(http.MethodDelete, "/admin/api/enrollments/s1/c1", "")); rr.Code/100 != 2 || !strings.HasPrefix(x.grade("s1", "c1"), "<") {
		t.Fatalf("delete failed: %d %q", rr.Code, x.grade("s1", "c1"))
	}
}

func TestCompositeSavedViewsMount(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"enrollments": entity.EntityConfig{
		Table: "enrollments", PrimaryKey: []string{"student_id", "course_id"}, Scope: &entity.ScopeConfig{SoftDelete: true},
		Fields: []schema.Field{{Name: "student_id", Type: schema.String, Required: true}, {Name: "course_id", Type: schema.String, Required: true}, {Name: "grade", Type: schema.String}},
	}.WithTimestamps(false)}, Config{Entities: []string{"enrollments"}, SavedViews: true}, nil)
	x.insert("enrollments", map[string]any{"student_id": "s1", "course_id": "c1", "grade": "Alpha"})
	h := x.as(theAdmin)
	rr := post(h, "/admin/api/enrollments/_views", url.Values{"name": {"Alphas"}, "filter": {`grade = "Alpha"`}, "back": {"/admin/entities/enrollments"}})
	mustStatus(t, rr, http.StatusSeeOther)
	saved, err := url.Parse(rr.Header().Get("Location"))
	mustNoErr(t, err)
	mustStatus(t, post(h, "/admin/api/enrollments/_views/_delete?id="+url.QueryEscape(saved.Query().Get("saved")), url.Values{"back": {"/admin/entities/enrollments"}}), http.StatusSeeOther)
	mustNotContain(t, get(h, "/admin/entities/enrollments").Body.String(), "Alphas")
	if rr := serve(h, jsonReq(http.MethodDelete, "/admin/api/enrollments/s1/c1", "")); rr.Code/100 != 2 {
		t.Fatalf("delete = %d", rr.Code)
	}
	mustStatus(t, serve(h, jsonReq(http.MethodPost, "/admin/api/enrollments/s1/c1/_restore", `{}`)), http.StatusOK)
}

func TestCompositeRecordHref(t *testing.T) {
	x := enrollmentsEnv(t)
	x.insert("enrollments", map[string]any{"student_id": "a b", "course_id": "c1", "grade": "Epsilon"})
	e, _ := x.b.exposedNamed("enrollments")
	if got := x.b.recordHref(e, entity.JoinKey([]string{"a b", "c1"})); got != "/admin/entities/enrollments/a%20b/c1" {
		t.Errorf("recordHref = %q", got)
	}
	for _, bad := range []string{"s1", "a%2520b/c1/x", "%61/c1"} {
		if got := x.b.recordHref(e, bad); got != "" {
			t.Errorf("recordHref(%q) = %q", bad, got)
		}
	}
	body := post(x.as(theAdmin), "/admin/_palette", url.Values{"q": {"Epsilon"}}).Body.String()
	mustContain(t, body, "/admin/entities/enrollments/a%20b/c1")
	mustNotContain(t, body, "%2520")
	mustContain(t, mustStatus(t, get(x.as(theAdmin), "/admin/entities/enrollments/a%20b/c1"), http.StatusOK), "Epsilon")
}

func TestAdminListsEntityWithNoFields(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"tags": {Table: "tags"}}, Config{Entities: []string{"tags"}}, nil)
	for _, id := range []string{"tag-1", "tag-2"} {
		_, err := x.db.Exec(`INSERT INTO tags (id) VALUES (?)`, id)
		mustNoErr(t, err)
	}
	mustContain(t, mustStatus(t, get(x.as(theAdmin), "/admin/entities/tags"), http.StatusOK), `href="/admin/entities/tags/tag-1"`, `href="/admin/entities/tags/tag-2"`)
}

func TestAdminListRejectsRowCountChange(t *testing.T) {
	for _, change := range []string{"drop", "append"} {
		t.Run(change, func(t *testing.T) {
			x, h := parityEnv(t)
			calls := 0
			x.app.HookRegistry("cases").RegisterHook(hook.AfterList, func(_ context.Context, data any) error {
				calls++
				p := data.(*hook.ListPayload)
				if change == "append" {
					p.Results = append(p.Results, p.Results[0])
				} else {
					p.Results = nil
				}
				return nil
			})
			body := serve(h, preq(http.MethodGet, "/admin/entities/cases", "")).Body.String()
			if calls == 0 || !strings.Contains(body, "See server logs.") {
				t.Fatalf("accepted %s (calls=%d)", change, calls)
			}
		})
	}
}

func TestRelatedThroughCompositeForeignKey(t *testing.T) {
	orders := entity.Define("orders", entity.EntityConfig{PrimaryKey: []string{"store", "no"}, Fields: []schema.Field{{Name: "store", Type: schema.String, Required: true}, {Name: "no", Type: schema.Int, Required: true}}})
	lines := entity.Define("lines", entity.EntityConfig{Fields: []schema.Field{{Name: "order_store", Type: schema.String}, {Name: "order_no", Type: schema.Int}}, Relations: []entity.Relation{entity.BelongsTo("order", "orders", "order_store", "order_no")}})
	b := &Battery{ents: []*entity.Entity{orders, lines}}
	if !slices.Equal(b.relatedTo(orders), []string{"lines"}) || !slices.Equal(b.parentRecords(lines), []string{"/entities/orders/:store/:no"}) {
		t.Error("composite FK relation mismatch")
	}
}

func TestMixedCaseAuditTable(t *testing.T) {
	run := func(t *testing.T, db *sql.DB) {
		ctx := context.Background()
		mustNoErr(t, framework.EnsureAuditTable(db, "AuditLog"))
		mustNoErr(t, framework.AppendAuditEvent(ctx, db, "AuditLog", "notes", "create", "n1", "u1", nil))
		b := New(Config{AuditTable: "AuditLog"})
		b.db = db
		if n, err := b.countAuditWhere(ctx, auditFilter{}); err != nil || n != 1 {
			t.Fatalf("count = %d %v", n, err)
		}
		if rows, err := b.queryAudit(ctx, 10); err != nil || len(rows) != 1 {
			t.Fatalf("rows = %d %v", len(rows), err)
		}
	}
	t.Run("sqlite", func(t *testing.T) { run(t, newDB(t)) })
	t.Run("postgres", func(t *testing.T) { run(t, pgtest.DB(t)) })
}

func TestUndecodablePairWarns(t *testing.T) {
	const w = "Filter not applied"
	x := auditFilterEnv(t)
	seedAuditDays(x, time.Now().UTC())
	for _, p := range []string{"/admin/audit?entity=posts%ZZ", "/admin/audit?actor=u1%ZZ", "/admin/audit?op=create%ZZ", "/admin/audit?from=2026-01-01%ZZ", "/admin/audit?ent%ZZity=posts"} {
		mustContain(t, get(x.as(theAdmin), p).Body.String(), w)
	}
	mustNotContain(t, get(x.as(theAdmin), "/admin/audit?entity=posts&limit=5%ZZ").Body.String(), w)
	qh := queueEnv(t, &fakeQueue{}).as(theAdmin)
	mustContain(t, get(qh, "/admin/queue?status=failed%ZZ").Body.String(), w)
	mustNotContain(t, get(qh, "/admin/queue?status=failed").Body.String(), w)
	mustContain(t, get(paletteEnv(t, Config{}).as(theAdmin), "/admin/search?q=launch%ZZ").Body.String(), w)
}

func TestAdminRelationCellLinksExposedRecord(t *testing.T) {
	ents := map[string]entity.EntityConfig{
		"authors": entity.EntityConfig{Table: "authors", Fields: []schema.Field{{Name: "name", Type: schema.String}}, Exposure: &entity.ExposureConfig{Public: true}}.WithTimestamps(false),
		"posts":   entity.EntityConfig{Table: "posts", Fields: []schema.Field{{Name: "title", Type: schema.String}, {Name: "author_id", Type: schema.Relation, To: "authors"}}}.WithTimestamps(false),
	}
	for _, tc := range []struct {
		exposed []string
		link    bool
	}{{[]string{"posts", "authors"}, true}, {[]string{"posts"}, false}} {
		x := setup(t, ents, Config{Entities: tc.exposed}, nil)
		x.insert("authors", map[string]any{"id": "a1", "name": "Ada Writer"})
		x.insert("posts", map[string]any{"id": "p1", "title": "Hello", "author_id": "a1"})
		body := get(withPolicy(x.as(theAdmin)), "/admin/entities/posts").Body.String()
		mustContain(t, body, "Ada Writer")
		if strings.Contains(body, `href="/admin/entities/authors/a1"`) != tc.link {
			t.Errorf("exposed %v link mismatch", tc.exposed)
		}
	}
}

func TestCatalogHidesAdminWidgets(t *testing.T) {
	setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{}, nil)
	names := func(user any, page string) []string {
		req := httptest.NewRequest(http.MethodGet, "/__gofastr/widgets?page="+page, nil)
		if user != nil {
			req = req.WithContext(handler.SetUser(req.Context(), user))
		}
		rec := httptest.NewRecorder()
		widget.ServeWidgetList(rec, req)
		var list []struct{ Cfg struct{ Name string `json:"name"` } `json:"cfg"` }
		mustNoErr(t, json.Unmarshal(rec.Body.Bytes(), &list))
		out := make([]string, 0, len(list))
		for _, w := range list {
			out = append(out, w.Cfg.Name)
		}
		return out
	}
	adminOnly := map[string]bool{}
	for _, n := range names(theAdmin, "/admin") {
		adminOnly[n] = true
	}
	for _, n := range names(theAdmin, "/elsewhere") {
		delete(adminOnly, n)
	}
	if len(adminOnly) < 3 {
		t.Fatalf("adminOnly = %v", adminOnly)
	}
	for _, user := range []any{aReader, nil} {
		for _, n := range names(user, "/admin") {
			if adminOnly[n] {
				t.Errorf("catalog for %v lists admin widget %s", user, n)
			}
		}
	}
}

func TestRelatedTabSkipsAKeyNoListCanFilterOn(t *testing.T) {
	prev := owner.GetExtractor()
	owner.SetExtractor(func(context.Context) (any, bool) { return theAdmin.id, true })
	t.Cleanup(func() { owner.SetExtractor(prev) })
	title := schema.Field{Name: "title", Type: schema.String}
	assignee := schema.Field{Name: "assignee_id", Type: schema.Relation, To: "users"}
	author := entity.BelongsTo("user", "users", "user_id")
	for name, tc := range map[string]struct {
		notes  entity.EntityConfig
		listed bool
	}{
		"owner column":           {entity.EntityConfig{Fields: []schema.Field{title}, Scope: &entity.ScopeConfig{OwnerField: "user_id"}, Relations: []entity.Relation{author}}, false},
		"hidden relation field":  {entity.EntityConfig{Fields: []schema.Field{title, {Name: "user_id", Type: schema.Relation, To: "users", Hidden: true}}}, false},
		"NoQuery relation field": {entity.EntityConfig{Fields: []schema.Field{title, {Name: "user_id", Type: schema.Relation, To: "users", NoQuery: true}}}, false},
		"owner + visible key":    {entity.EntityConfig{Fields: []schema.Field{title, assignee}, Scope: &entity.ScopeConfig{OwnerField: "user_id"}, Relations: []entity.Relation{author}}, true},
	} {
		t.Run(name, func(t *testing.T) {
			tc.notes.Table = "notes"
			users := entity.EntityConfig{Table: "users", Fields: []schema.Field{{Name: "name", Type: schema.String}}}.WithTimestamps(false)
			x := setup(t, map[string]entity.EntityConfig{"users": users, "notes": tc.notes.WithTimestamps(false)}, Config{Entities: []string{"users", "notes"}}, nil)
			for _, id := range []string{"u1", theAdmin.id} {
				x.insert("users", map[string]any{"id": id, "name": "User " + id})
			}
			note := map[string]any{"id": "n1", "title": "Water the plants", "user_id": theAdmin.id}
			if tc.listed {
				note["assignee_id"] = "u1"
			}
			x.insert("notes", note)
			body := get(x.as(theAdmin), "/admin/entities/users/u1?tab=related").Body.String()
			mustContain(t, body, "User u1")
			mustNotContain(t, body, i18nui.EntitySlotFailedBody.English())
			if strings.Contains(body, "?tab=related") != tc.listed || strings.Contains(body, "Water the plants") != tc.listed {
				t.Errorf("listed mismatch for %s", name)
			}
		})
	}
}

var undoAttr = regexp.MustCompile(`data-cui-rpc-method="DELETE"[^>]*data-cui-rpc-success-action="([^"]*)"|data-cui-rpc-success-action="([^"]*)"[^>]*data-cui-rpc-method="DELETE"`)

func TestAdminDeleteOffersUndo(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": trashedPosts()}, Config{Entities: []string{"posts"}}, nil)
	x.insert("posts", map[string]any{"id": "p1", "title": "Keep me", "status": "draft"})
	h := withPolicy(x.as(theAdmin))
	for _, path := range []string{"/admin/entities/posts", "/admin/entities/posts/p1"} {
		m := undoAttr.FindStringSubmatch(get(h, path).Body.String())
		if m == nil {
			t.Fatalf("%s missing Undo", path)
		}
		var a struct {
			Label string            `json:"label"`
			Attrs map[string]string `json:"attrs"`
		}
		mustNoErr(t, json.Unmarshal([]byte(html.UnescapeString(m[1]+m[2])), &a))
		if a.Label != "Undo" || a.Attrs["data-cui-rpc"] != "/admin/api/posts/p1/_restore" {
			t.Fatalf("%s Undo = %+v", path, a)
		}
	}
	if rr := serve(h, jsonReq(http.MethodDelete, "/admin/api/posts/p1", "")); rr.Code/100 != 2 {
		t.Fatalf("delete = %d", rr.Code)
	}
	mustNotContain(t, get(h, "/admin/entities/posts").Body.String(), "Keep me")
	mustStatus(t, serve(h, jsonReq(http.MethodPost, "/admin/api/posts/p1/_restore", `{}`)), http.StatusOK)
	mustContain(t, get(h, "/admin/entities/posts").Body.String(), "Keep me")
}

func TestAdminBulkDeleteOffersUndo(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": trashedPosts()}, Config{Entities: []string{"posts"}}, nil)
	x.insert("posts", map[string]any{"id": "p1", "title": "Keep me", "status": "draft"})
	x.insert("posts", map[string]any{"id": "p2", "title": "Me too", "status": "draft"})
	h := withPolicy(x.as(theAdmin))
	mustContain(t, get(h, "/admin/entities/posts").Body.String(), `name="undo" type="hidden" value="1"`, `name="back" type="hidden" value="/admin/entities/posts"`)
	rr := serve(h, jsonReq(http.MethodPost, "/admin/api/posts/_bulk", `{"action":"delete","scope":"selected","ids":["p1","p2"],"undo":"1","back":"/admin/entities/posts"}`))
	mustStatus(t, rr, http.StatusOK)
	var toasts []struct {
		Action struct {
			Label string            `json:"label"`
			Attrs map[string]string `json:"attrs"`
		} `json:"action"`
	}
	if err := json.Unmarshal([]byte(rr.Header().Get("X-Gofastr-Toast")), &toasts); err != nil || len(toasts) != 1 {
		t.Fatalf("toast = %q (%v)", rr.Header().Get("X-Gofastr-Toast"), err)
	}
	undo := toasts[0].Action
	if undo.Label != "Undo" || undo.Attrs["data-cui-rpc"] != "/admin/api/posts/_bulk" || undo.Attrs["data-cui-rpc-navigate"] != "/admin/entities/posts" {
		t.Fatalf("Undo = %+v", undo)
	}
	mustNotContain(t, get(h, "/admin/entities/posts").Body.String(), "Keep me", "Me too")
	mustStatus(t, serve(h, jsonReq(http.MethodPost, "/admin/api/posts/_bulk", undo.Attrs["data-cui-rpc-body"])), http.StatusOK)
	mustContain(t, get(h, "/admin/entities/posts").Body.String(), "Keep me", "Me too")
}
