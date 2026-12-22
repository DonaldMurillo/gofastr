package admin

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

// activityEnv exposes posts, holds one post and one signed-up user, and
// wires Auth so the admin can name an actor.
func activityEnv(t *testing.T, more ...func(*Config)) (*env, string) {
	t.Helper()
	var userID string
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{Entities: []string{"posts"}}, func(x *env, c *Config) {
		ctx := context.Background()
		users := auth.NewEntityUserStore(x.db, "users")
		if err := users.EnsureSchema(ctx); err != nil {
			t.Fatal(err)
		}
		u, err := users.CreateUser(ctx, "ada@example.com", "$2a$10$hash", []string{"admin"})
		if err != nil {
			t.Fatal(err)
		}
		userID = u.GetID()
		c.Auth = auth.New(auth.AuthConfig{JWTSecret: "test-secret", UserStore: users})
		for _, f := range more {
			f(c)
		}
	})
	x.insert("posts", map[string]any{"id": "p-1", "title": "Hello world", "status": "draft"})
	return x, userID
}

// Each activity line reads as a sentence: who in bold, what they did,
// the record by its entity, muted, and its title as a link to it, and
// how long ago. An account
// reads as its email's local part, the full email on hover. A deleted
// record with no stored copy is named by its entity alone and links
// nowhere, and an actor no account matches keeps its id.
func TestRecentActivityReadsAsSentences(t *testing.T) {
	x, userID := activityEnv(t)
	now := time.Now().UTC()
	x.seedAudit("a1", "", "posts", "update", "p-1", userID, now.Add(-5*time.Minute))
	x.seedAudit("a2", "", "posts", "delete", "p-9", "", now.Add(-2*time.Hour))
	x.seedAudit("a3", "", "billing", "create", "rec-9", "ghost-1", now.Add(-3*24*time.Hour))
	body := get(x.as(theAdmin), "/admin").Body.String()
	if strings.Contains(body, "/admin/entities/posts/p-9") {
		t.Errorf("a deleted record links to its record screen:\n%s", body)
	}
	for _, want := range []string{
		`title="ada@example.com">ada</strong> updated <span class="fui-muted" data-cui-comp="ui-muted">Post</span> <a`, `href="/admin/entities/posts/p-1"`, `>Hello world</a>`, "5m ago",
		"<strong>System</strong> deleted Post", "2h ago",
		"<strong>ghost-1</strong> created billing rec-9", "3d ago",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("recent activity lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, userID) {
		t.Errorf("recent activity shows the actor's raw id %q", userID)
	}
}

// The activity line is markup built from escaped parts: an actor id or
// a record title that holds markup or a placeholder draws as text.
func TestRecentActivityEscapesTitles(t *testing.T) {
	x, userID := activityEnv(t)
	x.insert("posts", map[string]any{"id": "p-2", "title": "<img src=x onerror=alert(1)>", "status": "draft"})
	x.insert("posts", map[string]any{"id": "p-3", "title": "{actor}", "status": "draft"})
	now := time.Now().UTC()
	x.seedAudit("a1", "", "posts", "update", "p-2", userID, now)
	x.seedAudit("a2", "", "posts", "update", "p-3", userID, now)
	x.seedAudit("a3", "", "posts", "update", "p-1", "<i>ghost</i>", now)
	x.seedAudit("a4", "", "billing", "create", "<u>r</u>", "", now)
	body := get(x.as(theAdmin), "/admin").Body.String()
	if strings.Contains(body, "<u>r") || !strings.Contains(body, "created billing &lt;u&gt;r&lt;/u&gt;") {
		t.Errorf("an unlinked record label's markup is not escaped:\n%s", body)
	}
	if strings.Contains(body, "<i>ghost") || !strings.Contains(body, "<strong>&lt;i&gt;ghost&lt;/i&gt;</strong>") {
		t.Errorf("an actor id's markup is not escaped:\n%s", body)
	}
	if strings.Contains(body, "<img src=x") || !strings.Contains(body, ">&lt;img src=x onerror=alert(1)&gt;</a>") {
		t.Errorf("a record title's markup is not escaped:\n%s", body)
	}
	if !strings.Contains(body, `data-cui-comp="ui-link">{actor}</a>`) {
		t.Errorf("a record title's placeholder was filled:\n%s", body)
	}
}

// The Audit log page names the actor the same way.
func TestAuditPageNamesTheActor(t *testing.T) {
	x, userID := activityEnv(t)
	x.seedAudit("a1", "", "posts", "update", "p-1", userID, time.Now().UTC())
	body := get(x.as(theAdmin), "/admin/audit").Body.String()
	if !strings.Contains(body, "ada@example.com") || strings.Contains(body, ">"+userID+"<") {
		t.Errorf("the audit page does not name the actor:\n%s", body)
	}
}

// TestActorNamedByTheAppsUI: an app that names its actors on Config.UI
// (WithActorName) and gives the admin no Auth, or an Auth whose accounts do
// not hold the actor, gets that name whole on the audit page and the
// dashboard, and the id where the app gives none. An account Auth holds
// keeps its email.
func TestActorNamedByTheAppsUI(t *testing.T) {
	name := func(_ context.Context, id string) string {
		switch id {
		case "ghost-1":
			return " "
		case "boom-1":
			panic("account store down")
		case "crew-1":
			return "<b>Kim</b> @ Depot"
		case "desk-3":
			return "dispatch@depot-3"
		}
		return "Dispatcher " + id
	}
	without := func(m *auth.AuthManager) *env {
		x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{Entities: []string{"posts"}, Auth: m},
			func(_ *env, c *Config) { c.UI = c.UI.WithActorName(name) })
		x.insert("posts", map[string]any{"id": "p-1", "title": "Hello world", "status": "draft"})
		return x
	}
	withAuth, userID := activityEnv(t, func(c *Config) { c.UI = c.UI.WithActorName(name) })
	now := time.Now().UTC()
	for label, x := range map[string]*env{
		"no Auth":                  without(nil),
		"Auth without a store":     without(auth.New(auth.AuthConfig{JWTSecret: "test-secret"})),
		"Auth without the account": withAuth,
	} {
		x.seedAudit("n1", "", "posts", "update", "p-1", "emp-7", now)
		x.seedAudit("n2", "", "posts", "update", "p-1", "ghost-1", now.Add(-time.Minute))
		x.seedAudit("n4", "", "posts", "update", "p-1", "boom-1", now.Add(-time.Minute))
		x.seedAudit("n5", "", "posts", "update", "p-1", "crew-1", now.Add(-time.Minute))
		x.seedAudit("n6", "", "posts", "update", "p-1", "desk-3", now.Add(-time.Minute))
		for _, path := range []string{"/admin", "/admin/audit", "/admin/entities/posts/p-1?tab=activity"} {
			body := get(x.as(theAdmin), path).Body.String()
			for _, want := range []string{"Dispatcher emp-7", "ghost-1", "boom-1", "&lt;b&gt;Kim&lt;/b&gt; @ Depot<", "dispatch@depot-3<"} {
				if !strings.Contains(body, want) {
					t.Errorf("%s: %s does not show %q", label, path, want)
				}
			}
		}
	}
	withAuth.seedAudit("n3", "", "posts", "update", "p-1", userID, now)
	if body := get(withAuth.as(theAdmin), "/admin/audit").Body.String(); !strings.Contains(body, "ada@example.com") {
		t.Error("an account Auth holds is not named by its email")
	}
	if _, err := withAuth.db.Exec("UPDATE users SET email = ''"); err != nil {
		t.Fatal(err)
	}
	if body := get(withAuth.as(theAdmin), "/admin/audit").Body.String(); !strings.Contains(body, "Dispatcher "+userID) {
		t.Error("an account with no email is not named by the app")
	}
}

// A deleted record is named by its title from the row's stored copy, the
// way the Audit log page names it, and still links nowhere. A delete row
// names what was deleted even when the record is live again (restored).
func TestRecentActivityNamesDeletedRecord(t *testing.T) {
	x, _ := activityEnv(t)
	now := time.Now().UTC()
	x.seedAuditDiff("a1", "", "posts", "delete", "p-9", "", now, `{"old":{"id":"p-9","title":"Old news"}}`)
	x.seedAuditDiff("a2", "", "posts", "delete", "p-1", "", now.Add(-time.Minute), `{"old":{"id":"p-1","title":"Draft title"}}`)
	for _, path := range []string{"/admin", "/admin/audit"} {
		body := get(x.as(theAdmin), path).Body.String()
		for _, want := range []string{"Old news", "Draft title"} {
			if !strings.Contains(body, want) {
				t.Errorf("%s: a deleted record is not named %q from its stored copy:\n%s", path, want, body)
			}
		}
		if strings.Contains(body, "/admin/entities/posts/p-") {
			t.Errorf("%s: a delete row links to a record screen:\n%s", path, body)
		}
	}
	if body := get(x.as(theAdmin), "/admin").Body.String(); !strings.Contains(body, `<strong>System</strong> deleted <span class="fui-muted" data-cui-comp="ui-muted">Post</span> Old news`) {
		t.Errorf("the feed's delete line does not read as a sentence:\n%s", body)
	}
}

// An edit's line lists what it changed under it, old value struck
// through, the way the Audit log page does; a create lists nothing.
func TestRecentActivityListsChanges(t *testing.T) {
	x, userID := activityEnv(t)
	now := time.Now().UTC()
	x.seedAuditDiff("a1", "", "posts", "update", "p-1", userID, now,
		`{"old":{"title":"Hello world","status":"draft"},"new":{"title":"Hello world","status":"published"}}`)
	x.seedAuditDiff("a2", "", "posts", "create", "p-1", userID, now.Add(-time.Minute), `{"new":{"title":"Hello world","status":"draft"}}`)
	// The markup only: an inlined head's sheets name the marker too.
	_, body, _ := strings.Cut(get(x.as(theAdmin), "/admin").Body.String(), "<body")
	if n := strings.Count(body, `data-cui-comp="ui-change-list"`); n != 1 {
		t.Fatalf("recent activity draws %d change lists, want 1 (the edit's):\n%s", n, body)
	}
	list := body[strings.Index(body, `data-cui-comp="ui-change-list"`):]
	for _, want := range []string{"Status", ">Draft<", ">Published<"} {
		if !strings.Contains(list, want) {
			t.Errorf("the edit's change list lacks %q:\n%s", want, list)
		}
	}
}

// A bulk run's summary row says what the run did and to how many records
// ("deleted 2 posts in bulk"); a set or a move reads as an update. An
// app's own action, a run that went through on nothing, and a row whose
// detail does not parse keep the generic line.
func TestRecentActivityNamesBulkRuns(t *testing.T) {
	named := []string{
		`{"action":"delete","count":2,"done":2,"skipped":0,"failed":0,"status":"done"}`,
		`{"action":"restore","count":3,"done":1,"skipped":2,"failed":0,"status":"done"}`,
		`{"action":"set:status:published","count":4,"done":4,"skipped":0,"failed":0,"status":"done"}`,
		`{"action":"move:publish","count":2,"done":2,"skipped":0,"failed":0,"status":"done"}`,
	}
	generic := []string{
		`{"action":"archive","count":2,"done":2,"skipped":0,"failed":0,"status":"done"}`,
		`{"action":"delete","count":2,"done":0,"skipped":2,"failed":0,"status":"done"}`,
		`not json`,
	}
	feed := func(diffs []string) string {
		x, userID := activityEnv(t)
		now := time.Now().UTC()
		for i, d := range diffs {
			id := "b" + strconv.Itoa(i)
			x.seedAuditDiff(id, "", "posts", "bulk", "run-"+id, userID, now.Add(-time.Duration(i)*time.Minute), d)
		}
		return get(x.as(theAdmin), "/admin").Body.String()
	}
	body := feed(named)
	for _, want := range []string{
		"</strong> deleted 2 posts in bulk",
		"</strong> restored 1 post in bulk",
		"</strong> updated 4 posts in bulk",
		"</strong> updated 2 posts in bulk",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("recent activity lacks %q:\n%s", want, body)
		}
	}
	if body := feed(generic); strings.Count(body, "ran a bulk action on") != len(generic) {
		t.Errorf("an app action, an empty run or a bad detail lost the generic line:\n%s", body)
	}
}
