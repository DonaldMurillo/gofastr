package localfirst

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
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
			if a := b.do(ask{method: "POST", path: path, form: url.Values{"title": {"forged"}, "discard": {b.mark()}}, crossSite: true}); a.status < 400 {
				t.Errorf("a cross-site post to %s answered %d", path, a.status)
			}
		}
	}
	wantRows(t, b.copy, "tasks", "title", map[string]string{})
	if b.copy.b.device.now().User == nil {
		t.Error("another site signed the person out")
	}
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
	after.jar, after.page, after.tokens = before.jar, before.page, before.tokens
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
	_, b := anaAndBen(t, variant{})
	runtime := ask{path: "/__gofastr/runtime.js", fetch: true, dest: "script"}
	open := runtime
	open.page = b.page
	b.offline()
	b.create("tasks", map[string]any{"title": "Milk"})
	b.online()
	b.signIn("ben@example.com")
	if a := b.do(ask{path: "/"}); a.status != http.StatusConflict {
		t.Fatalf("ben's page over ana's unsent change: %d", a.status)
	}
	b.offline()
	for _, part := range []ask{runtime, open} {
		if a := b.do(part); a.status != http.StatusOK {
			t.Errorf("the runtime of the page %q: %d", part.page, a.status)
		}
	}
	if a := b.do(logout); a.status != http.StatusServiceUnavailable {
		t.Fatalf("sign ben out with no connection: %d", a.status)
	}
	b.online()
	b.signIn("ana@example.com")
	b.sync()

	b.offline()
	if a := b.do(logout); a.status != http.StatusSeeOther {
		t.Fatalf("sign out: %d", a.status)
	}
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
	b.copy.b.device.synced.Store(nil)
	posts = b.net.posts.Load()
	b.do(tick)
	if b.net.posts.Load() == posts {
		t.Error("a page asking long after the last sync started none")
	}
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
