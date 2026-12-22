package localfirst

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

func TestPagesComeFromTheServerUntilTheCopyIsReady(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{})
	register(t, s, "ana@example.com")
	b := openBrowser(t, s)
	if a := b.do(ask{path: "/"}); !a.fromNetwork || !strings.Contains(a.body, "signed in as nobody") {
		t.Fatalf("a signed-out visit: from the server %v, %s", a.fromNetwork, a.body)
	}
	b.signIn("ana@example.com")
	first := b.do(ask{path: "/"})
	if !first.fromNetwork {
		t.Fatal("a page came from a copy that is not there yet")
	}
	serverPage := b.page
	b.sync()

	// The open page holds the server's tokens, so it keeps talking to the server.
	if a := b.do(ask{path: "/lists", fetch: true, page: serverPage}); !a.fromNetwork {
		t.Error("a request of a page the server rendered was answered by the copy")
	}
	a := b.do(ask{path: "/"})
	if a.fromNetwork || a.status != http.StatusOK {
		t.Fatalf("from the server %v, status %d", a.fromNetwork, a.status)
	}
	contains(t, a.body, "signed in as ana@example.com", "All changes saved")
	if a := b.do(ask{path: "/lists", fetch: true}); a.fromNetwork {
		t.Error("a request of a page the copy rendered went to the server")
	}
	if a := b.do(ask{path: "/auth/me", fetch: true}); !a.fromNetwork || a.status != http.StatusOK {
		t.Errorf("an online path: from the server %v, status %d", a.fromNetwork, a.status)
	}

	b.net.down.Store(true)
	if a := b.do(ask{path: "/"}); a.status != http.StatusOK {
		t.Errorf("the page answered %d with no connection", a.status)
	}
	if a := b.do(ask{path: "/sign-in"}); a.status != http.StatusServiceUnavailable || !strings.Contains(a.body, "You are offline") {
		t.Errorf("an online path with no connection: %d %s", a.status, a.body)
	}
	b.visit()
}

func TestSecurity_CrossSiteWriteDoesNotReachTheCopy(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{})
	b := signedUp(t, s, "ana@example.com")
	for _, down := range []bool{false, true} {
		b.net.down.Store(down)
		for _, path := range []string{"/tasks", "/auth/logout", Path + "/sync", Path + "/changes"} {
			if a := b.do(ask{method: "POST", path: path, form: url.Values{"title": {"forged"}, "discard": {"1"}}, crossSite: true}); a.status < 400 {
				t.Errorf("a cross-site post to %s answered %d", path, a.status)
			}
		}
	}
	wantRows(t, b.copy, "tasks", "title", map[string]string{})
	if b.copy.b.device.now().User == nil {
		t.Error("another site signed the person out")
	}
}

func TestSignOutDeletesTheCopy(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{})
	b := signedUp(t, s, "ana@example.com")
	b.create("lists", map[string]any{"name": "Home"})
	b.create("tasks", map[string]any{"title": "Milk"})
	a := b.do(ask{method: "POST", path: "/auth/logout", form: url.Values{}})
	if a.status != http.StatusSeeOther || a.location != "/" {
		t.Fatalf("sign out: %d to %q\n%s", a.status, a.location, a.body)
	}
	if n := len(s.rows(t, "tasks", "title")); n != 1 {
		t.Errorf("%d tasks on the server, want the one made before signing out", n)
	}
	for _, table := range []string{"lists", "tasks"} {
		if got := b.copy.rows(t, table, "user_id"); len(got) != 0 {
			t.Errorf("%s left in the browser: %v", table, got)
		}
	}
	if a := b.land("/"); !a.fromNetwork || !strings.Contains(a.body, "signed in as nobody") {
		t.Errorf("after signing out: from the server %v, %s", a.fromNetwork, a.body)
	}
}

func TestSignOutAsksBeforeLosingChanges(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{})
	b := signedUp(t, s, "ana@example.com")
	b.net.down.Store(true)
	b.create("tasks", map[string]any{"title": "Milk"})
	a := b.do(ask{method: "POST", path: "/auth/logout", form: url.Values{"next": {"/bye"}}})
	if a.status != http.StatusConflict {
		t.Fatalf("sign out with an unsent change: %d", a.status)
	}
	contains(t, a.body, "Unsent changes: 1", `name="discard"`)
	b.wantUnsent(1, 0)

	contains(t, a.body, `name="next" type="hidden" value="/bye"`)
	a = b.do(ask{method: "POST", path: "/auth/logout", form: url.Values{"discard": {"1"}, "next": {"/bye"}}})
	if a.status != http.StatusSeeOther || a.location != "/bye" {
		t.Fatalf("sign out for good: %d %s", a.status, a.body)
	}
	if n := len(b.copy.rows(t, "tasks", "title")); n != 0 {
		t.Errorf("%d tasks left in the browser", n)
	}
	// Nothing may show the person as signed in while the server has not heard.
	if a := b.do(ask{path: "/"}); a.status != http.StatusServiceUnavailable || !strings.Contains(a.body, "You are signed out") {
		t.Errorf("a page before the server heard of the sign-out: %d %s", a.status, a.body)
	}
	b.net.down.Store(false)
	if a := b.land("/"); !a.fromNetwork || !strings.Contains(a.body, "signed in as nobody") {
		t.Errorf("once connected: from the server %v, %s", a.fromNetwork, a.body)
	}
}

func TestSecurity_AnotherPersonNeverSeesOrSendsTheCopy(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{})
	b := signedUp(t, s, "ana@example.com")
	register(t, s, "ben@example.com")
	b.create("tasks", map[string]any{"title": "Ana's"})
	b.sync()

	t.Run("nothing unsent", func(t *testing.T) { handsOverAnEmptyCopy(t, b) })
	t.Run("unsent changes", func(t *testing.T) { keepsUnsentChangesApart(t, b, s) })
	t.Run("deleted on request", func(t *testing.T) { deletesUnsentChanges(t, b) })
}

func handsOverAnEmptyCopy(t *testing.T, b *browser) {
	t.Helper()
	b.signIn("ben@example.com")
	if a := b.do(ask{path: "/"}); !a.fromNetwork || !strings.Contains(a.body, "ben@example.com") {
		t.Fatalf("ben's page: from the server %v, %s", a.fromNetwork, a.body)
	}
	if n := len(b.copy.rows(t, "tasks", "title")); n != 0 {
		t.Errorf("%d of ana's tasks left for ben", n)
	}
	b.sync()
	b.visit()
}

func keepsUnsentChangesApart(t *testing.T, b *browser, s *half) {
	t.Helper()
	b.net.down.Store(true)
	b.create("tasks", map[string]any{"title": "Ben's"})
	b.net.down.Store(false)
	// The write above is sent soon after; hold it back.
	b.signInHoldingBack("ana@example.com")
	a := b.do(ask{path: "/"})
	if a.status != http.StatusConflict {
		t.Fatalf("ana's page over ben's unsent change: %d %s", a.status, a.body)
	}
	contains(t, a.body, "ben@example.com", "ana@example.com", "Unsent changes: 1")
	if strings.Contains(a.body, "Ben&#39;s") {
		t.Error("the page shows ben's change to ana")
	}
	if a := b.do(ask{path: "/tasks", fetch: true}); !a.fromNetwork || strings.Contains(a.body, "Ben") {
		t.Errorf("the API answered ana from ben's copy: %d %s", a.status, a.body)
	}
	if err := b.copy.b.Sync(t.Context()); err == nil {
		t.Error("a sync passed as ana over ben's copy")
	}

	if a := b.do(ask{method: "POST", path: Path + "/return", form: url.Values{}}); a.location != "/sign-in" {
		t.Fatalf("sign in as ben: %d to %q %s", a.status, a.location, a.body)
	}
	b.signIn("ben@example.com")
	b.visit()
	b.sync()
	titles := s.rows(t, "tasks", "title")
	owners := s.rows(t, "tasks", "user_id")
	for id, title := range titles {
		if title == "Ben's" && owners[id] != b.id() {
			t.Errorf("ben's change was saved as %s", owners[id])
		}
	}
	if len(titles) != 2 {
		t.Errorf("tasks on the server = %v, want both", titles)
	}
}

func deletesUnsentChanges(t *testing.T, b *browser) {
	t.Helper()
	b.net.down.Store(true)
	b.create("tasks", map[string]any{"title": "never"})
	b.net.down.Store(false)
	b.signInHoldingBack("ana@example.com")
	b.do(ask{path: "/"})
	if a := b.do(ask{method: "POST", path: Path + "/forget", form: url.Values{}}); a.status != http.StatusSeeOther {
		t.Fatalf("forget: %d %s", a.status, a.body)
	}
	if a := b.do(ask{path: "/"}); !a.fromNetwork || !strings.Contains(a.body, "ana@example.com") {
		t.Errorf("ana's page: from the server %v, %s", a.fromNetwork, a.body)
	}
	if n := len(b.copy.rows(t, "tasks", "title")); n != 0 {
		t.Errorf("%d tasks left", n)
	}
}

// signInHoldingBack signs in while no sync can run, as when the two happen
// close together.
func (b *browser) signInHoldingBack(email string) {
	b.t.Helper()
	d := b.copy.b.device
	d.turn <- struct{}{}
	defer func() { <-d.turn }()
	b.signIn(email)
}

// A sync that runs while a sign-in is on its way hears of the person before.
func TestSecurity_SyncDuringASignInDoesNotSettleIt(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{})
	b := signedUp(t, s, "ana@example.com")
	register(t, s, "ben@example.com")
	b.signInWhile("ben@example.com", b.sync)
	if a := b.do(ask{path: "/"}); !a.fromNetwork || !strings.Contains(a.body, "ben@example.com") {
		t.Fatalf("ben's page: from the server %v, %s", a.fromNetwork, a.body)
	}
}

// The person leaves while an answer full of their rows is on its way.
func TestSecurity_SignOutDuringASyncStoresNothing(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{})
	b := signedUp(t, s, "ana@example.com")
	if _, err := s.db.Exec(`INSERT INTO tasks (id, user_id, title, status) VALUES ($1, $2, 't', 'todo')`, testID(1), b.id()); err != nil {
		t.Fatal(err)
	}
	out := false
	b.net.onPost = func([]byte) {
		if !out {
			out = true
			b.do(ask{method: "POST", path: "/auth/logout", form: url.Values{"discard": {"1"}}})
		}
	}
	if err := b.copy.b.Sync(t.Context()); err == nil {
		t.Error("the sync of a person who left passed")
	}
	if !out {
		t.Fatal("the sign-out did not run")
	}
	wantRows(t, b.copy, "tasks", "title", map[string]string{})
	if b.copy.b.device.now().User != nil {
		t.Error("the copy still names the person who left")
	}
}

func TestExpiredSessionKeepsTheCopy(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{})
	b := signedUp(t, s, "ana@example.com")
	if _, err := s.db.Exec(`DELETE FROM auth_sessions`); err != nil {
		t.Fatal(err)
	}
	id := b.create("tasks", map[string]any{"title": "Milk"})
	_ = b.copy.b.Sync(t.Context())
	a := b.do(ask{path: "/"})
	if a.fromNetwork {
		t.Fatal("the copy stopped answering when the session ended")
	}
	contains(t, a.body, "Sign in to sync", `href="/sign-in"`)
	b.signIn("ana@example.com")
	b.sync()
	wantRows(t, s, "tasks", "title", map[string]string{id: "Milk"})
}

func TestRefusedChangeIsKeptAndShown(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{})
	b := signedUp(t, s, "ana@example.com")
	other := openBrowser(t, s)
	other.signIn("ana@example.com")
	other.sync()
	other.visit()

	taken := other.create("tasks", map[string]any{"title": "first", "slug": "milk"})
	other.sync()
	b.net.down.Store(true)
	mine := b.create("tasks", map[string]any{"title": "second", "slug": "milk"})
	b.net.down.Store(false)
	b.sync()
	b.wantUnsent(0, 1)
	wantRows(t, s, "tasks", "title", map[string]string{taken: "first"})
	if got := b.copy.rows(t, "tasks", "title")[mine]; got != "second" {
		t.Errorf("the refused task reads %q in the browser, want it kept", got)
	}
	contains(t, b.do(ask{path: "/"}).body, "Changes the server refused: 1", `href="/changes"`)
	contains(t, b.do(ask{path: "/changes"}).body, "Task", "second", "milk", "Try again", "Undo my change")
	sent := b.net.changes.Load()
	b.sync()
	if b.net.changes.Load() != sent {
		t.Error("a refused change was sent again without being asked to")
	}

	b.patch("tasks", mine, map[string]any{"slug": "oat"})
	b.sync()
	b.wantUnsent(0, 0)
	wantRows(t, b.copy, "tasks", "slug", map[string]string{taken: "milk", mine: "oat"})

	b.net.down.Store(true)
	b.patch("tasks", mine, map[string]any{"slug": nil})
	other.patch("tasks", other.create("tasks", map[string]any{"title": "third"}), map[string]any{"slug": "rye"})
	other.sync()
	b.patch("tasks", mine, map[string]any{"slug": "rye"})
	b.net.down.Store(false)
	b.sync()
	b.wantUnsent(0, 1)
	a := b.do(ask{method: "POST", path: Path + "/changes", form: url.Values{"entity": {"tasks"}, "id": {mine}, "do": {"undo"}}})
	if a.status != http.StatusSeeOther || a.location != "/changes" {
		t.Fatalf("undo: %d to %q", a.status, a.location)
	}
	b.wantUnsent(0, 0)
	if got := b.copy.rows(t, "tasks", "slug")[mine]; got != "oat" {
		t.Errorf("after undo the slug is %q, want oat", got)
	}
}

func TestEditToADeletedRowIsShown(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{})
	b := signedUp(t, s, "ana@example.com")
	id := b.create("tasks", map[string]any{"title": "Milk"})
	b.sync()
	b.net.down.Store(true)
	b.patch("tasks", id, map[string]any{"title": "Oat milk"})
	if _, err := s.db.Exec(`DELETE FROM tasks`); err != nil {
		t.Fatal(err)
	}
	b.net.down.Store(false)
	b.sync()
	wantRows(t, b.copy, "tasks", "title", map[string]string{})
	b.wantUnsent(0, 1)
	contains(t, b.do(ask{path: "/changes"}).body, "Oat milk", "deleted", "Dismiss")
	b.do(ask{method: "POST", path: Path + "/changes", form: url.Values{"entity": {"tasks"}, "id": {id}, "do": {"dismiss"}}})
	b.wantUnsent(0, 0)
	b.sync()
	wantRows(t, s, "tasks", "title", map[string]string{})
}

func TestRefusedDeleteCanBeUndone(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{})
	tag := testID(1)
	if _, err := s.db.Exec(`INSERT INTO tags (id, name) VALUES ($1, 'red')`, tag); err != nil {
		t.Fatal(err)
	}
	b := signedUp(t, s, "ana@example.com", "staff")
	b.net.down.Store(true)
	b.remove("tags", tag)
	s.setRoles(t, "ana@example.com", "reader")
	b.net.down.Store(false)
	b.sync()
	b.wantUnsent(0, 1)
	contains(t, b.do(ask{path: "/changes"}).body, "You deleted this record.", "not allowed")
	b.do(ask{method: "POST", path: Path + "/changes", form: url.Values{"entity": {"tags"}, "id": {tag}, "do": {"undo"}}})
	wantRows(t, b.copy, "tags", "name", map[string]string{tag: "red"})
	b.wantUnsent(0, 0)
}

// An older copy drops a field it does not know; the update has to fetch it.
func TestNewFieldArrivesAfterAnUpdate(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{fields: []schema.Field{{Name: "color", Type: schema.String}}})
	conn := sqliteDB(t)
	register(t, s, "ana@example.com")
	old := openBrowserWith(t, s, conn, variant{})
	old.signIn("ana@example.com")
	old.sync()
	old.visit()
	id := old.create("tasks", map[string]any{"title": "Milk"})
	untouched := old.create("tasks", map[string]any{"title": "Bread"})
	old.sync()
	if _, err := s.db.Exec(`UPDATE tasks SET color = 'red'`); err != nil {
		t.Fatal(err)
	}
	old.sync()
	old.net.down.Store(true)
	old.patch("tasks", id, map[string]any{"title": "Oat milk"})

	updated := openBrowserWith(t, s, conn, variant{fields: []schema.Field{{Name: "color", Type: schema.String}}})
	updated.jar = old.jar
	updated.copy.b.device.client = updated.client()
	updated.sync()
	wantRows(t, updated.copy, "tasks", "color", map[string]string{id: "red", untouched: "red"})
	wantRows(t, s, "tasks", "color", map[string]string{id: "red", untouched: "red"})
	wantRows(t, s, "tasks", "title", map[string]string{id: "Oat milk", untouched: "Bread"})
}

// The worker stops after half a minute and starts again from what is stored.
func TestTheCopySurvivesARestart(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{})
	conn := sqliteDB(t)
	register(t, s, "ana@example.com")
	before := openBrowserWith(t, s, conn, variant{})
	before.signIn("ana@example.com")
	before.sync()
	before.visit()
	before.net.down.Store(true)
	id := before.create("tasks", map[string]any{"title": "Milk"})

	after := openBrowserWith(t, s, conn, variant{})
	after.jar, after.page = before.jar, before.page
	after.copy.b.device.client = after.client()
	after.net.down.Store(true)
	if status, row := after.api("GET", "/tasks/"+id, nil); status != http.StatusOK || row["title"] != "Milk" {
		t.Fatalf("the open page's request after a restart: %d %v", status, row)
	}
	after.visit()
	after.wantUnsent(1, 0)
	after.net.down.Store(false)
	after.sync()
	wantRows(t, s, "tasks", "title", map[string]string{id: "Milk"})
}

// A sign-in page still needs its styles while the copy may show nobody's rows,
// and its own are as good as the server's without a connection.
func TestStylesAndScriptsAreServedWhileSignedOut(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{})
	b := signedUp(t, s, "ana@example.com")
	b.net.down.Store(true)
	if a := b.do(ask{method: "POST", path: "/auth/logout", form: url.Values{"discard": {"1"}}}); a.status != http.StatusSeeOther {
		t.Fatalf("sign out: %d", a.status)
	}
	runtime := ask{path: "/__gofastr/runtime.js", fetch: true, dest: "script"}
	if a := b.do(runtime); a.status != http.StatusOK || a.fromNetwork {
		t.Errorf("the runtime with no connection: %d, from the server %v", a.status, a.fromNetwork)
	}
	if a := b.do(ask{path: "/tasks", fetch: true}); a.status != http.StatusServiceUnavailable {
		t.Errorf("rows after signing out: %d", a.status)
	}
	b.net.down.Store(false)
	if a := b.do(runtime); a.status != http.StatusOK || !a.fromNetwork {
		t.Errorf("the runtime once connected: %d, from the server %v", a.status, a.fromNetwork)
	}
}

func TestAnOpenPageHasTheCopySync(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{})
	b := signedUp(t, s, "ana@example.com")
	tick := ask{method: "POST", path: Path + "/sync", fetch: true}
	posts := b.net.posts.Load()
	if a := b.do(tick); a.status != http.StatusNoContent {
		t.Fatalf("a page asking for a sync: %d %s", a.status, a.body)
	}
	if n := b.net.posts.Load() - posts; n != 0 {
		t.Errorf("%d syncs right after one, with nothing to send", n)
	}
	b.net.down.Store(true)
	id := b.create("tasks", map[string]any{"title": "Milk"})
	b.net.down.Store(false)
	if a := b.do(tick); a.status != http.StatusNoContent {
		t.Fatalf("a page asking for a sync: %d %s", a.status, a.body)
	}
	wantRows(t, s, "tasks", "title", map[string]string{id: "Milk"})
	b.copy.b.device.synced.Store(0)
	posts = b.net.posts.Load()
	b.do(tick)
	if b.net.posts.Load() == posts {
		t.Error("a page asking long after the last sync started none")
	}
}

func TestUndoRemovesARowTheServerNeverHad(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{})
	b := signedUp(t, s, "ana@example.com", "staff")
	b.net.down.Store(true)
	b.create("tags", map[string]any{"name": "red"})
	s.setRoles(t, "ana@example.com", "reader")
	b.net.down.Store(false)
	b.sync()
	b.wantUnsent(0, 1)
	refused := b.copy.rows(t, "tags", "name")
	for id := range refused {
		b.do(ask{method: "POST", path: Path + "/changes", form: url.Values{"entity": {"tags"}, "id": {id}, "do": {"undo"}}})
	}
	wantRows(t, b.copy, "tags", "name", map[string]string{})
	b.wantUnsent(0, 0)
}

// A role change on the server changes no row, only who may read it.
func TestRowsFollowThePersonsRoles(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{})
	tag := testID(1)
	if _, err := s.db.Exec(`INSERT INTO tags (id, name) VALUES ($1, 'red')`, tag); err != nil {
		t.Fatal(err)
	}
	b := signedUp(t, s, "ana@example.com")
	wantRows(t, b.copy, "tags", "name", map[string]string{})
	s.setRoles(t, "ana@example.com", "reader")
	b.sync()
	wantRows(t, b.copy, "tags", "name", map[string]string{tag: "red"})
	if status, _ := b.api("GET", "/tags/"+tag, nil); status != http.StatusOK {
		t.Errorf("reading a tag with the new role: %d", status)
	}
	s.setRoles(t, "ana@example.com", "guest")
	b.sync()
	wantRows(t, b.copy, "tags", "name", map[string]string{})
}

// withMemos adds an entity per tenant, with an owner the wire does not show.
// Only the server knows a visitor's tenant.
func withMemos(tenantID *atomic.Pointer[string]) variant {
	return variant{names: []string{"lists", "tasks", "memos"}, more: func(app *framework.App, browser bool) {
		app.Entity("memos", framework.EntityConfig{
			Scope:  &entity.ScopeConfig{MultiTenant: true, OwnerField: "author"},
			Fields: []schema.Field{{Name: "text", Type: schema.String}, {Name: "author", Type: schema.String, Hidden: true}},
		})
		if browser {
			return
		}
		app.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				next.ServeHTTP(w, r.WithContext(tenant.SetTenantID(r.Context(), *tenantID.Load())))
			})
		})
	}}
}

func TestSecurity_TheCopyIsOfOneTenant(t *testing.T) {
	t.Parallel()
	acme, globex := "acme", "globex"
	var current atomic.Pointer[string]
	current.Store(&acme)
	v := withMemos(&current)
	s := startServer(t, sqliteDB(t), v)
	register(t, s, "ana@example.com")
	b := openBrowserWith(t, s, sqliteDB(t), v)
	b.signIn("ana@example.com")
	b.sync()
	b.visit()
	if _, err := s.db.Exec(`INSERT INTO memos (id, text, tenant_id, author) VALUES ($1, 'ours', 'acme', $3), ($2, 'theirs', 'globex', $3)`,
		testID(1), testID(2), b.id()); err != nil {
		t.Fatal(err)
	}
	b.sync()
	wantRows(t, b.copy, "memos", "text", map[string]string{testID(1): "ours"})
	b.net.down.Store(true)
	mine := b.create("memos", map[string]any{"text": "written offline"})
	if status, _ := b.api("GET", "/memos/"+testID(1), nil); status != http.StatusOK {
		t.Errorf("reading a memo of the tenant offline: %d", status)
	}

	// The person switches tenant while a change of the first one waits.
	switched := ask{method: "POST", path: "/auth/switch", fetch: true}
	b.net.down.Store(false)
	current.Store(&globex)
	b.do(switched)
	_ = b.copy.b.Sync(t.Context())
	if a := b.do(ask{path: "/"}); a.status != http.StatusConflict || !strings.Contains(a.body, "another organization") {
		t.Errorf("a page in the other tenant: %d %s", a.status, a.body)
	}
	if status, _ := b.api("GET", "/memos/"+testID(1), nil); status < 400 {
		t.Errorf("reading the first tenant's memo from the second: %d", status)
	}
	stale := syncRequest{User: b.id(), Tenant: acme, Have: map[string]held{"memos": empty()},
		Ops: []op{{Entity: "memos", ID: testID(3), New: true, Set: map[string]json.RawMessage{"text": json.RawMessage(`"x"`)}}}}
	if status, _, body := b.raw(stale); status != http.StatusConflict {
		t.Errorf("a sync of the first tenant's copy in the second: %d %s", status, body)
	}
	wantRows(t, s, "memos", "tenant_id", map[string]string{testID(1): acme, testID(2): globex})

	current.Store(&acme)
	b.do(switched)
	b.sync()
	wantRows(t, s, "memos", "tenant_id", map[string]string{testID(1): acme, testID(2): globex, mine: acme})

	// With nothing unsent the copy becomes the other tenant's.
	current.Store(&globex)
	b.do(switched)
	b.sync()
	wantRows(t, b.copy, "memos", "text", map[string]string{testID(2): "theirs"})
}

// An open live stream asks again whose it is, and must end with the person.
func TestSecurity_AnOpenStreamEndsWithItsPerson(t *testing.T) {
	t.Parallel()
	var held atomic.Pointer[context.Context]
	s := startServer(t, sqliteDB(t), variant{})
	register(t, s, "ana@example.com")
	b := openBrowserWith(t, s, sqliteDB(t), variant{more: func(app *framework.App, browser bool) {
		app.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/" {
					ctx := context.WithoutCancel(r.Context())
					held.Store(&ctx)
				}
				next.ServeHTTP(w, r)
			})
		})
	}})
	b.signIn("ana@example.com")
	b.sync()
	b.visit()
	stream := *held.Load()
	if _, still := handler.RecheckPrincipal(stream); !still {
		t.Fatal("the stream ended while its person is signed in")
	}
	b.do(ask{method: "POST", path: "/auth/logout", form: url.Values{}})
	if _, still := handler.RecheckPrincipal(stream); still {
		t.Error("the stream goes on after its person signed out")
	}
}
