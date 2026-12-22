package localfirst

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/battery/search"
	"github.com/DonaldMurillo/gofastr/core/featureflag"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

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

// battery/auth's Clear-Site-Data may still be deleting the browser's storage.
func TestNothingIsSavedAfterTheServerSignedOut(t *testing.T) {
	t.Parallel()
	for name, down := range map[string]string{"and the copy knows": "no path", "and the connection went": "/auth/logout"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, b := anaOn(t, variant{})
			b.net.saw = func(res *http.Response) { b.net.down.Store(res.Request.URL.Path == down) }
			if a := b.do(logout); a.status != http.StatusSeeOther {
				t.Fatalf("sign out: %d", a.status)
			}
			b.online()
			calls, saved := b.net.calls.Load(), b.copy.b.device.now()
			if err := b.copy.b.Sync(t.Context()); !errors.Is(err, errSignedOut) {
				t.Errorf("a sync = %v, want that nobody is signed in", err)
			}
			if n := b.net.calls.Load() - calls; n != 0 || !reflect.DeepEqual(saved, b.copy.b.device.now()) {
				t.Errorf("the sync called the server %d times, and the session went from %+v to %+v", n, saved, b.copy.b.device.now())
			}
			b.wantPageOf("nobody")
		})
	}
}

// The browser stops a copy that saves something while its storage is deleted,
// and shows that in place of the answer to the sign-out.
func TestNothingThatWaitedForASignOutSaves(t *testing.T) {
	t.Parallel()
	_, b := anaOn(t, variant{})
	d := b.copy.b.device
	saved := func() (state string) {
		if err := b.copy.db.QueryRow(`SELECT group_concat(key || '=' || value, ' ') FROM _localfirst_state WHERE key <> 'applying'`).Scan(&state); err != nil {
			t.Error(err)
		}
		return state
	}
	var before string
	var waiting sync.WaitGroup
	b.net.saw = func(res *http.Response) {
		if res.Request.URL.Path != "/auth/logout" {
			return
		}
		b.net.saw = nil
		before = saved()
		waiting.Go(func() { d.ask(t.Context()) })
		waiting.Go(func() { _ = d.sync(t.Context()) })
		waiting.Go(func() { _ = d.rounds(t.Context()) })
		waiting.Go(func() { d.serveTold(httptest.NewRecorder(), httptest.NewRequest("POST", toldPath+"?id=y", nil)) })
		waiting.Go(func() {
			w := httptest.NewRecorder()
			if d.pass(w, httptest.NewRequest("POST", "/auth/login", nil), http.NotFoundHandler()); w.Header().Get(tellHeader) == "" {
				t.Errorf("the copy would not hear how a request it passed on ended: %v", w.Header())
			}
		})
		waiting.Go(func() {
			w := httptest.NewRecorder()
			if d.serveSignOut(w, httptest.NewRequest("POST", "/auth/logout", nil)); w.Code != http.StatusNoContent {
				t.Errorf("a second sign-out: %d %s", w.Code, w.Body)
			}
		})
		time.Sleep(100 * time.Millisecond) // for them to get in line
	}
	if a := b.do(logout); a.status != http.StatusSeeOther {
		t.Fatalf("sign out: %d", a.status)
	}
	waiting.Wait()
	if _, err := d.collect(t.Context(), nil); !errors.Is(err, errSignedOut) {
		t.Errorf("a sync under way goes on: %v", err)
	}
	b.do(ask{method: "POST", path: toldPath + "?id=x", fetch: true})
	if a := b.do(ask{method: "POST", path: "/auth/login", fetch: true, form: url.Values{}}); !a.fromNetwork {
		t.Errorf("a request after the sign-out was not the server's to answer: %d", a.status)
	}
	if now := saved(); before == "" || now != before {
		t.Errorf("saved after the sign-out:\n%s\nwas\n%s", now, before)
	}
}

// Ben, signed in where this copy could not notice, is not asked about ana's
// changes as if they were his.
func TestSignOutOfSomebodyElseKeepsTheChanges(t *testing.T) {
	t.Parallel()
	s, b := anaAndBen(t, variant{})
	b.offline()
	b.create("tasks", map[string]any{"title": "Milk"})
	b.online()
	base, _ := url.Parse(s.base)
	b.jar.SetCookies(base, cookiesOf(t, s, "ben@example.com"))
	a := b.do(ask{method: "POST", path: "/auth/logout", form: url.Values{}})
	if a.status != http.StatusSeeOther || a.location != "/sign-in" {
		t.Errorf("sign out: %d to %q %s", a.status, a.location, a.body)
	}
	b.wantUnsent(1, 0)
	contains(t, b.do(ask{path: "/"}).body, "They belong to ana@example.com, who is signed out.")
}

// An expired session of ana's keeps her pages, but ben's does not bring them
// back.
func TestSecurity_AnotherSessionThatEndsDoesNotShowTheCopy(t *testing.T) {
	t.Parallel()
	s, b := anaAndBen(t, variant{})
	b.offline()
	b.create("tasks", map[string]any{"title": "Milk"})
	b.online()
	b.signIn("ben@example.com")
	contains(t, b.do(ask{path: "/"}).body, "They belong to ana@example.com")
	if _, err := s.db.Exec(`DELETE FROM auth_sessions`); err != nil {
		t.Fatal(err)
	}
	_ = b.copy.b.Sync(t.Context())
	contains(t, b.do(ask{path: "/"}).body, "They belong to ana@example.com, who is signed out.")
	b.wantUnsent(1, 0)
}

// Nobody is signed in before and after, so nothing stays in doubt.
func TestSignOutWithoutACopySettles(t *testing.T) {
	t.Parallel()
	b := openBrowser(t, startServer(t, sqliteDB(t), variant{}))
	b.do(logout)
	if s := b.copy.b.device.now(); !s.Unsure {
		t.Fatalf("the sign-out did not reach the server: %+v", s)
	}
	if err := b.copy.b.Sync(t.Context()); !errors.Is(err, errSignedOut) {
		t.Errorf("Sync = %v, want it to say nobody is signed in", err)
	}
	if s := b.copy.b.device.now(); s.Unsure || s.Leaving {
		t.Errorf("who is signed in is still in doubt: %+v", s)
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
	a = b.do(ask{method: "POST", path: "/auth/logout", form: url.Values{"discard": {b.mark()}, "next": {"/bye"}}})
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
	if a := b.do(ask{method: "POST", path: Path + "/forget", form: url.Values{"discard": {b.mark()}}}); a.status != http.StatusSeeOther {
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
func (b *browser) signInHoldingBack(email string) { b.signInHoldingBackAnd(email, func() {}) }

func (b *browser) signInHoldingBackAnd(email string, then func()) {
	b.t.Helper()
	d := b.copy.b.device
	d.turn <- struct{}{}
	defer func() { <-d.turn }()
	b.signIn(email)
	then()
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

// The answer that ana is here is overtaken by ben's sign-in.
func TestSecurity_AnOldAnswerDoesNotSettleASignIn(t *testing.T) {
	t.Parallel()
	_, b := anaAndBen(t, variant{})
	b.do(ask{method: "POST", path: "/auth/anything", fetch: true, json: map[string]any{}})
	b.net.saw = func(res *http.Response) {
		if res.Request.Method == http.MethodGet && res.Request.URL.Path == Path {
			b.net.saw = nil
			b.signIn("ben@example.com")
		}
	}
	b.wantPageOf("ben@example.com")
	if b.net.saw != nil {
		t.Error("the page asked nobody who is here")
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
			b.do(ask{method: "POST", path: "/auth/logout", form: url.Values{"discard": {b.mark()}}})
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

// The sync gets its answer before the server hears of the sign-out.
func TestSecurity_ASyncUnderWayDoesNotUndoASignOut(t *testing.T) {
	t.Parallel()
	s, b := anaOn(t, variant{})
	d := b.copy.b.device
	b.net.onPost = func([]byte) {
		b.net.onPost = nil
		id := d.now().User.ID
		if err := d.forget(t.Context(), "", func(s *session) { s.LogOut, s.LogOutID = true, id }); err != nil {
			t.Error(err)
		}
	}
	if err := b.copy.b.Sync(t.Context()); !errors.Is(err, errSignedOut) {
		t.Errorf("Sync = %v, want that the person is signed out", err)
	}
	var sessions int
	if err := s.db.QueryRow(`SELECT count(*) FROM auth_sessions`).Scan(&sessions); err != nil || sessions != 0 || d.now().User != nil {
		t.Errorf("%d sessions are left on the server, and the copy is of %+v: %v", sessions, d.now().User, err)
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

// anaAndBen is ana's browser and ben, whom the server knows too.
func anaAndBen(t *testing.T, v variant) (*half, *browser) {
	t.Helper()
	s, b := anaOn(t, v)
	register(t, s, "ben@example.com")
	return s, b
}

func (b *browser) wantPageOf(email string) {
	b.t.Helper()
	if a := b.land("/"); a.status != http.StatusOK || !strings.Contains(a.body, "signed in as "+email) {
		b.t.Errorf("the page is not %s's: %d %s", email, a.status, a.body)
	}
}

// slowly has f run in the browser's own handling of a request with ?slow=1.
func slowly(f func(r *http.Request)) variant {
	return variant{more: func(app *framework.App, browser bool) {
		if !browser {
			return
		}
		app.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("slow") != "" {
					f(r)
				}
				next.ServeHTTP(w, r)
			})
		})
	}}
}

// A save of ana's is still running when the browser changes hands.
func TestSecurity_RunningSaveIsNotSentAsTheNextPerson(t *testing.T) {
	t.Parallel()
	for name, wait := range map[string]func(r *http.Request){
		"ends by itself": func(*http.Request) { time.Sleep(500 * time.Millisecond) },
		"is cancelled":   func(r *http.Request) { <-r.Context().Done() },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			started := make(chan struct{})
			s, b := anaAndBen(t, slowly(func(r *http.Request) { close(started); wait(r) }))
			ana, page, saved := b.id(), b.page, make(chan int, 1)
			go func() {
				saved <- b.do(ask{method: "POST", path: "/tasks?slow=1", fetch: true, page: page, json: map[string]any{"title": "Ana's"}}).status
			}()
			<-started
			b.signIn("ben@example.com")
			_ = b.copy.b.Sync(t.Context())
			status := <-saved
			_ = b.copy.b.Sync(t.Context())
			for _, owner := range s.rows(t, "tasks", "user_id") {
				if owner != ana {
					t.Error("ana's task is on the server as ben's")
				}
			}
			if kept := len(b.copy.rows(t, "tasks", "title")); (status == http.StatusCreated) != (kept == 1) {
				t.Errorf("the save answered %d and the browser holds %d tasks", status, kept)
			}
			if a := b.do(ask{path: "/"}); strings.Contains(a.body, "signed in as ana@example.com") {
				t.Error("ben is shown ana's page")
			}
		})
	}
}

// Ben signed in where this copy could not notice, and a page is asked for while
// a sync hands the browser over, or finds that it cannot.
func TestSecurity_APageThatWaitedIsNotOfWhoLeft(t *testing.T) {
	t.Parallel()
	for name, unsent := range map[string]bool{"handed over": false, "changes are unsent": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			started, end := make(chan struct{}), make(chan struct{})
			s, b := anaAndBen(t, slowly(func(*http.Request) { close(started); <-end }))
			if unsent {
				b.offline()
				b.create("tasks", map[string]any{"title": "Milk"})
				b.online()
			}
			base, _ := url.Parse(s.base)
			b.jar.SetCookies(base, cookiesOf(t, s, "ben@example.com"))
			page, d, slow, synced := b.page, b.copy.b.device, make(chan answer, 1), make(chan error, 1)
			go func() { slow <- b.do(ask{path: "/tasks?slow=1", fetch: true, page: page}) }()
			<-started
			go func() { synced <- d.sync(t.Context()) }()
			for shut := false; !shut; time.Sleep(time.Millisecond) {
				d.gate.mu.Lock()
				shut = d.gate.reopens != nil
				d.gate.mu.Unlock()
			}
			time.AfterFunc(100*time.Millisecond, func() { close(end) })
			a := b.do(ask{path: "/"})
			if strings.Contains(a.body, "signed in as ana@example.com") || unsent != (a.status == http.StatusConflict) {
				t.Errorf("ben's page: %d %s", a.status, a.body)
			}
			<-slow
			<-synced
		})
	}
}

// Between the look at whose copy it is and the answer, that can change.
func TestSecurity_ARequestIsAnsweredFromTheCopyItLookedAt(t *testing.T) {
	t.Parallel()
	_, b := anaAndBen(t, variant{})
	d, next := b.copy.b.device, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("the app answered") })
	was := d.now()
	for name, now := range map[string]session{
		"it is somebody else's": {User: was.User, Ready: true, Copy: "another"},
		"it may be":             {User: was.User, Ready: true, Copy: was.Copy, Unsure: true},
		"the server knows ben":  {User: was.User, Ready: true, Copy: was.Copy, Other: &person{ID: "ben"}},
	} {
		if err := d.change(t.Context(), func(s *session) { *s = now }); err != nil {
			t.Fatal(err)
		}
		if d.answer(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil), next, was) {
			t.Errorf("%s, and it answered", name)
		}
	}
}

// Ben is here, and a request of ana's would not end.
func TestSecurity_NobodyIsServedWhileTheCopyCannotBeEmptied(t *testing.T) {
	t.Parallel()
	started, end := make(chan struct{}), make(chan struct{})
	s, b := anaAndBen(t, slowly(func(*http.Request) { close(started); <-end }))
	base, _ := url.Parse(s.base)
	b.jar.SetCookies(base, cookiesOf(t, s, "ben@example.com"))
	page, d, slow := b.page, b.copy.b.device, make(chan answer, 1)
	go func() { slow <- b.do(ask{path: "/tasks?slow=1", fetch: true, page: page}) }()
	<-started
	short, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	if err := d.sync(short); err == nil {
		t.Error("the browser changed hands under a request of ana's")
	}
	if !d.now().Unsure {
		t.Error("the copy goes on as ana's")
	}
	close(end)
	<-slow
	b.wantPageOf("ben@example.com")
}

func TestSecurity_SavesDuringASignOutLeaveNothing(t *testing.T) {
	t.Parallel()
	_, b := anaOn(t, variant{})
	page := b.page
	b.offline()
	var wg sync.WaitGroup
	for i := range 24 {
		wg.Go(func() {
			time.Sleep(time.Duration(i%8) * time.Millisecond)
			b.do(ask{method: "POST", path: "/tasks", fetch: true, page: page, json: map[string]any{"title": fmt.Sprint(i)}})
		})
	}
	time.Sleep(4 * time.Millisecond)
	for b.logoutForGood().status == http.StatusConflict {
	}
	wg.Wait()
	wantRows(t, b.copy, "tasks", "title", map[string]string{})
}

// The save commits while the sign-out waits for it, so it counts as unsent.
func TestSignOutAsksAboutARunningSave(t *testing.T) {
	t.Parallel()
	started := make(chan struct{})
	_, b := anaOn(t, slowly(func(*http.Request) { close(started); time.Sleep(300 * time.Millisecond) }))
	page, saved := b.page, make(chan int, 1)
	b.offline()
	go func() {
		saved <- b.do(ask{method: "POST", path: "/tasks?slow=1", fetch: true, page: page, json: map[string]any{"title": "Milk"}}).status
	}()
	<-started
	a := b.do(ask{method: "POST", path: "/auth/logout", form: url.Values{}})
	if code := <-saved; code != http.StatusCreated || a.status != http.StatusConflict {
		t.Errorf("the save answered %d and the sign-out %d, want 201 and 409", code, a.status)
	}
	b.wantUnsent(1, 0)
}

// Ben's sign-in worked and the connection went right after.
func TestSecurity_NobodyIsServedWhileTheCopyCannotAskWhoIsHere(t *testing.T) {
	t.Parallel()
	s, b := anaAndBen(t, variant{})
	b.create("tasks", map[string]any{"title": "Ana's secret"})
	b.sync()
	open := b.page
	b.signIn("ben@example.com")
	b.offline()
	a := b.do(ask{path: "/"})
	contains(t, a.body, "Who is signed in is not known")
	if a.status != http.StatusServiceUnavailable || strings.Contains(a.body, "ana@example.com") {
		t.Errorf("a page that could be ana's or ben's: %d %s", a.status, a.body)
	}
	if a := b.do(ask{path: "/__gofastr/runtime.js", fetch: true, dest: "script", page: open}); a.status != http.StatusOK {
		t.Errorf("a script of a page that is open: %d", a.status)
	}
	if a := b.do(ask{path: "/tasks", fetch: true, page: open}); a.status != http.StatusServiceUnavailable || strings.Contains(a.body, "secret") {
		t.Errorf("rows that could be ana's or ben's: %d %s", a.status, a.body)
	}
	if a := b.do(ask{method: "POST", path: "/tasks", fetch: true, page: open, json: map[string]any{"title": "whose?"}}); a.status != http.StatusServiceUnavailable {
		t.Errorf("a save that could be ana's or ben's: %d", a.status)
	}
	b.online()
	b.wantPageOf("ben@example.com")

	b.sync()
	b.visit()
	b.signIn("ana@example.com")
	b.offline()
	if a := b.do(logout); a.status != http.StatusSeeOther {
		t.Fatalf("a sign-out while it is not known who is here: %d %s", a.status, a.body)
	}
	b.online()
	b.wantPageOf("nobody")
	if n := len(s.rows(t, "tasks", "title")); n != 1 {
		t.Errorf("%d tasks on the server, want only ana's", n)
	}
}

// cookiesOf is what a browser of email's holds once signed in.
func cookiesOf(t *testing.T, s *half, email string) []*http.Cookie {
	t.Helper()
	b := openBrowser(t, s)
	b.signIn(email)
	base, _ := url.Parse(s.base)
	cookies := b.jar.Cookies(base)
	for _, c := range cookies {
		c.Path = "/"
	}
	return cookies
}

// Whatever signs a person in counts, though the answer never reaches the page.
func TestSecurity_AnyRequestToTheServerCanChangeWhoIsHere(t *testing.T) {
	t.Parallel()
	var ben atomic.Pointer[[]*http.Cookie]
	s, b := anaAndBen(t, onServer(func(w http.ResponseWriter, r *http.Request, next http.Handler) {
		switch r.URL.Path {
		case "/auth/link", "/partner/callback":
			for _, c := range *ben.Load() {
				http.SetCookie(w, c)
			}
			http.Redirect(w, r, "/dropped", http.StatusSeeOther)
		case "/dropped":
			panic(http.ErrAbortHandler)
		default:
			next.ServeHTTP(w, r)
		}
	}))
	cookies := cookiesOf(t, s, "ben@example.com")
	ben.Store(&cookies)
	for name, a := range map[string]ask{
		"a link in a mail":                          {path: "/auth/link"},
		"a script's post whose redirect is dropped": {method: "POST", path: "/auth/link", fetch: true, json: map[string]any{}},
		"a post to a path the battery is not told":  {method: "POST", path: "/partner/callback", fetch: true, page: "a page of the server", json: map[string]any{}},
	} {
		b.signIn("ana@example.com")
		b.sync()
		b.visit()
		b.do(a)
		if a := b.do(ask{path: "/"}); strings.Contains(a.body, "signed in as ana@example.com") {
			t.Errorf("%s signed ben in, and ana's page is shown", name)
		}
		b.wantPageOf("ben@example.com")
	}
}

// Nothing signed anybody in, so the copy goes on without asking.
func TestAVisitThatDoesNotReachTheServerChangesNothing(t *testing.T) {
	t.Parallel()
	_, b := anaOn(t, variant{})
	b.offline()
	if a := b.do(ask{path: "/sign-in"}); a.status != http.StatusServiceUnavailable {
		t.Fatalf("the sign-in page with no connection: %d", a.status)
	}
	b.visit()
	b.create("tasks", map[string]any{"title": "Milk"})
}

// The worker can stop while a sign-in is on its way.
func TestSecurity_ARestartRemembersASignInOnItsWay(t *testing.T) {
	t.Parallel()
	s, before := anaAndBen(t, variant{})
	var after *browser
	before.signInWhile("ben@example.com", func() {
		after = openBrowserWith(t, s, before.copy.db, variant{})
		after.jar = before.jar
		after.copy.b.device.client = after.client()
	})
	after.offline()
	if a := after.do(ask{path: "/"}); a.status != http.StatusServiceUnavailable {
		t.Errorf("ana's page after a restart, with ben signed in: %d %s", a.status, a.body)
	}
	after.online()
	after.wantPageOf("ben@example.com")
}

// Cat signs in while the browser goes from ana to ben.
func TestSecurity_HandingOverKeepsALaterDoubt(t *testing.T) {
	t.Parallel()
	s, b := anaAndBen(t, variant{})
	register(t, s, "cat@example.com")
	b.signIn("ben@example.com")
	b.signInWhile("cat@example.com", b.sync)
	b.wantPageOf("cat@example.com")
}

// What is not known yet of the next person outlives the last one's rows.
func TestSecurity_AnEmptiedCopyKeepsWhatIsInDoubt(t *testing.T) {
	t.Parallel()
	_, b := anaOn(t, variant{})
	d := b.copy.b.device
	was := session{Copy: d.now().Copy, User: d.now().User, Ready: true, Passed: []string{"a sign-in"}, Unsure: true, Turns: 7, ForgetDue: true}
	if err := d.change(t.Context(), func(s *session) { *s = was }); err != nil {
		t.Fatal(err)
	}
	if err := d.quiet(t.Context(), func(ctx context.Context, tx *sql.Tx) error { return d.empty(ctx, tx, func(*session) {}) }); err != nil {
		t.Fatal(err)
	}
	now := d.now()
	want := session{Copy: now.Copy, Passed: was.Passed, Unsure: true, Turns: 7, ForgetDue: true}
	if now.Copy == was.Copy || !reflect.DeepEqual(now, want) {
		t.Errorf("%+v became %+v, want a copy of nobody's as much in doubt", was, now)
	}
}

func localized() variant {
	cat := i18n.NewMapCatalog()
	cat.Set("es", "x", i18n.Message{Text: "x"})
	return variant{opts: []framework.AppOption{framework.WithI18n(i18n.NewTranslator(cat, "en")), framework.WithLocalePrefixes()}}
}

func TestSecurity_PathsWithALanguage(t *testing.T) {
	t.Parallel()
	s, b := anaAndBen(t, localized())
	b.create("tasks", map[string]any{"title": "Ana's"})
	b.sync()
	contains(t, b.do(ask{path: "/es"}).body, `action="/es/auth/logout"`)
	if a := b.do(ask{path: "/es/sign-in"}); !a.fromNetwork {
		t.Error("the copy answered the sign-in page itself")
	}
	b.visit()
	b.offline()
	b.create("tasks", map[string]any{"title": "refused", "slug": "x"})
	form := url.Values{"entity": {"tasks"}, "id": {testID(1)}, "do": {"undo"}, "n": {"1"}}
	if a := b.do(ask{method: "POST", path: "/es" + Path + "/changes", form: form}); a.location != "/es/changes" {
		t.Errorf("the changes page in a language leads to %q: %d %s", a.location, a.status, a.body)
	}
	if a := b.do(ask{method: "POST", path: "/es/auth/logout", form: url.Values{}}); a.status != http.StatusConflict {
		t.Errorf("a sign-out with an unsent change: %d", a.status)
	}
	b.online()
	if a := b.do(ask{method: "POST", path: "/es/auth/logout", form: url.Values{"next": {"/es"}}}); a.status != http.StatusSeeOther || a.location != "/es" {
		t.Errorf("sign out: %d to %q", a.status, a.location)
	}
	wantRows(t, b.copy, "tasks", "title", map[string]string{})
	if n := len(s.rows(t, "tasks", "title")); n != 2 {
		t.Errorf("%d tasks on the server, want 2", n)
	}
	b.wantPageOf("nobody")
}

func TestFailedSignOutShowsThePersonSignedOut(t *testing.T) {
	t.Parallel()
	var broken atomic.Bool
	_, b := anaOn(t, onServer(func(w http.ResponseWriter, r *http.Request, next http.Handler) {
		if r.URL.Path == "/auth/logout" && broken.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		next.ServeHTTP(w, r)
	}))
	broken.Store(true)
	b.do(logout)
	if a := b.land("/"); a.status != http.StatusServiceUnavailable || !strings.Contains(a.body, "You are signed out") {
		t.Errorf("a page while the server cannot sign the person out: %d %s", a.status, a.body)
	}
	broken.Store(false)
	b.wantPageOf("nobody")
}

// Some apps let nobody unknown near any route.
func TestSignOutOfAnAppThatAnswers401(t *testing.T) {
	t.Parallel()
	v := variant{more: func(app *framework.App, browser bool) {
		if browser {
			return
		}
		app.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == Path && auth.GetCurrentUser(r.Context()) == nil {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				next.ServeHTTP(w, r)
			})
		})
	}}
	_, b := anaOn(t, v)
	if a := b.do(logout); a.status != http.StatusSeeOther {
		t.Fatalf("sign out: %d", a.status)
	}
	b.wantPageOf("nobody")
}

// Neither a portal's page nor an empty answer says that nobody is signed in.
func TestAnswerThatIsNotTheServersSettlesNothing(t *testing.T) {
	t.Parallel()
	var kind atomic.Pointer[string]
	_, b := anaOn(t, onServer(func(w http.ResponseWriter, r *http.Request, next http.Handler) {
		if k := kind.Load(); k != nil && r.URL.Path == Path {
			w.Header().Set("Content-Type", *k)
			_, _ = w.Write([]byte("{}"))
			return
		}
		next.ServeHTTP(w, r)
	}))
	b.create("tasks", map[string]any{"title": "Milk"})
	b.sync()
	for _, k := range []string{"text/html", "application/json"} {
		kind.Store(&k)
		b.do(ask{method: "POST", path: "/auth/anything", form: url.Values{}})
		if a := b.do(ask{path: "/"}); a.status != http.StatusServiceUnavailable {
			t.Errorf("%s: a page while nobody can say who is here: %d", k, a.status)
		}
		if err := b.copy.b.Sync(t.Context()); errors.Is(err, errOffline) != (k == "text/html") {
			t.Errorf("%s: a sync = %v", k, err)
		}
		if now := b.copy.b.device.now(); now.User == nil || now.Expired {
			t.Errorf("%s: ana counts as signed out", k)
		}
		kind.Store(nil)
		b.visit()
	}
}

// The person signs out before the first copy is complete, so on the server.
func TestSignOutDeletesAnIncompleteCopy(t *testing.T) {
	t.Parallel()
	refuseForged := onServer(func(w http.ResponseWriter, r *http.Request, next http.Handler) {
		if r.Header.Get("Sec-Fetch-Site") == "cross-site" && r.Method == http.MethodPost {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
	for name, forged := range map[string]bool{"the person": false, "another site": true} {
		s, b := anaOn(t, refuseForged)
		id := b.create("tasks", map[string]any{"title": "Milk"})
		b.sync()
		if err := b.copy.b.device.change(t.Context(), func(s *session) { s.Ready = false }); err != nil {
			t.Fatal(err)
		}
		token := b.serverToken()
		if forged {
			b.do(ask{method: "POST", path: "/auth/logout", form: url.Values{}, crossSite: true})
			if _, err := s.db.Exec(`DELETE FROM auth_sessions`); err != nil { // it expires later
				t.Fatal(err)
			}
		} else if a := b.do(ask{method: "POST", path: "/auth/logout", fetch: true, page: "a page of the server", csrf: token, json: map[string]any{}}); a.status >= 400 || !a.fromNetwork {
			t.Fatalf("%s: sign out: %d", name, a.status)
		}
		_ = b.copy.b.Sync(t.Context())
		want := map[string]string{}
		if forged {
			want[id] = "Milk"
		}
		wantRows(t, b.copy, "tasks", "title", want)
	}
}

func TestSecurity_SignOutLeadsNowhereElse(t *testing.T) {
	t.Parallel()
	_, b := anaOn(t, variant{})
	if a := b.do(ask{method: "POST", path: "/auth/logout", form: url.Values{"next": {"//elsewhere.example"}}}); a.location != "/" {
		t.Errorf("signing out leads to %q", a.location)
	}
	if a := b.do(ask{path: "//elsewhere.example"}); a.location != "/" {
		t.Errorf("the first page after it leads to %q", a.location)
	}
}

func (b *browser) onDisk(text string) bool {
	b.t.Helper()
	var file string
	if err := b.copy.db.QueryRow(`SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&file); err != nil {
		b.t.Fatal(err)
	}
	var all []byte
	for _, suffix := range []string{"", "-wal"} {
		raw, err := os.ReadFile(file + suffix)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			b.t.Fatal(err)
		}
		all = append(all, raw...)
	}
	return strings.Contains(string(all), text)
}

// What the person wrote is kept in more places than the synced tables.
func TestSecurity_NothingOfThePersonStays(t *testing.T) {
	t.Parallel()
	var flags *featureflag.SQLStore
	var words *search.SQLiteFTS
	_, b := anaAndBen(t, variant{more: func(app *framework.App, browser bool) {
		app.WithAuditLog(framework.AuditConfig{})
		app.Entity("drafts", framework.EntityConfig{Scope: &entity.ScopeConfig{OwnerField: "user_id"},
			Fields: []schema.Field{{Name: "user_id", Type: schema.String}, {Name: "text", Type: schema.String}}})
		if browser {
			var errFlags, errWords error
			flags, errFlags = featureflag.NewSQLStore(app.DB)
			words, errWords = search.NewSQLiteFTS(app.DB, search.SQLiteFTSConfig{Table: "found"})
			if err := errors.Join(errFlags, errWords, words.EnsureSchema(t.Context())); err != nil {
				panic(err)
			}
		}
	}})
	b.create("tasks", map[string]any{"title": "a secret"})
	b.sync()
	b.create("drafts", map[string]any{"text": "kept here only"})
	if err := errors.Join(flags.Set(featureflag.Flag{Key: "new-list", Enabled: true}),
		words.Index(t.Context(), search.Document{ID: "1", Type: "tasks", Text: "zebrafish", Owner: b.id()})); err != nil {
		t.Fatal(err)
	}
	if b.copy.count(t, "audit_log") == 0 || b.copy.count(t, "drafts") != 1 || !b.onDisk("a secret") {
		t.Fatal("the browser keeps no trace that could be left behind")
	}
	ana := b.page
	b.signIn("ben@example.com")
	b.sync()
	if n := b.copy.count(t, "audit_log", "drafts", "_localfirst_pages", "_localfirst_lost"); n != 0 {
		t.Errorf("%d rows are left", n)
	}
	if b.onDisk("a secret") || b.onDisk("zebrafish") {
		t.Error("the file still holds what ana wrote")
	}
	if a := b.do(ask{path: "/lists", fetch: true, page: ana}); !a.fromNetwork {
		t.Error("a page ana left open is answered from ben's copy")
	}
	if f, err := flags.Get(t.Context(), "new-list"); err != nil || f == nil {
		t.Errorf("the app's own settings went with ana: %v", err)
	}
}

func (h *half) count(t *testing.T, tables ...string) (total int) {
	t.Helper()
	for _, table := range tables {
		var n int
		if err := h.db.QueryRow(`SELECT count(*) FROM ` + table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		total += n
	}
	return total
}

func TestSecurity_NobodyGetsTheCopyBeforeForgetWorked(t *testing.T) {
	t.Parallel()
	_, b := anaAndBen(t, variant{})
	calls := 0
	b.copy.b.device.cfg.Forget = func(context.Context) error {
		if calls++; calls == 1 {
			return errors.New("busy")
		}
		return nil
	}
	b.signIn("ben@example.com")
	if err := b.copy.b.Sync(t.Context()); err == nil || b.copy.b.device.now().User != nil {
		t.Errorf("ben has the browser though what ana left is there: %v", err)
	}
	b.sync()
	b.visit()
	b.sync()
	if calls != 2 {
		t.Errorf("Forget ran %d times, want until it worked", calls)
	}
	if a := b.do(logout); a.status != http.StatusSeeOther || calls != 3 {
		t.Errorf("sign out: %d, Forget ran %d times", a.status, calls)
	}
}

// Not every browser empties itself when the server asks it to.
func TestSignOutOnItsWayIsNotTheNextPersons(t *testing.T) {
	t.Parallel()
	_, b := anaAndBen(t, variant{})
	token := b.serverToken()
	b.offline()
	b.do(logout)
	b.online()
	b.do(ask{method: "POST", path: Path + "/sync", fetch: true})
	a := b.do(ask{method: "POST", path: "/auth/login", fetch: true, csrf: token, page: "a sign-in page in another tab",
		json: map[string]string{"email": "ben@example.com", "password": password}})
	if a.status != http.StatusOK {
		t.Fatalf("sign in: %d", a.status)
	}
	b.wantPageOf("ben@example.com")
}

// Ben signed in where this copy could not notice, before it reached the server.
func TestSignOutThatWaitedSparesWhoSignedInSince(t *testing.T) {
	t.Parallel()
	s, b := anaAndBen(t, variant{})
	b.offline()
	b.do(logout)
	b.online()
	base, _ := url.Parse(s.base)
	b.jar.SetCookies(base, cookiesOf(t, s, "ben@example.com"))
	b.wantPageOf("ben@example.com")
}

// A change the server refused is one that only this browser has.
func TestARefusedChangeKeepsItsBrowser(t *testing.T) {
	t.Parallel()
	s, b := anaAndBen(t, variant{})
	if _, err := s.db.Exec(`INSERT INTO tasks (id, user_id, title, slug, status) VALUES ($1, 'cat', 't', 'dup', 'todo')`, testID(9)); err != nil {
		t.Fatal(err)
	}
	b.offline()
	b.create("tasks", map[string]any{"title": "mine", "slug": "dup"})
	b.online()
	b.sync()
	b.wantUnsent(0, 1)
	b.signIn("ben@example.com")
	a := b.do(ask{path: "/"})
	contains(t, a.body, "Unsent changes: 1")
	if a.status != http.StatusConflict {
		t.Errorf("ben's page over ana's refused change: %d", a.status)
	}
	cleared := []string{}
	b.net.saw = func(res *http.Response) {
		if res.Request.URL.Path == "/auth/logout" {
			cleared = append(cleared, res.Header.Get("Clear-Site-Data"))
		}
	}
	b.do(ask{method: "POST", path: Path + "/return", form: url.Values{}})
	if len(cleared) == 0 {
		t.Fatal("ben was not signed out")
	}
	for _, kinds := range cleared {
		if strings.Contains(kinds, "storage") || strings.Contains(kinds, "*") {
			t.Errorf("signing ben out clears %s, ana's change with it", kinds)
		}
	}
}

func TestTheUnsentScreenIsAPageOfTheCopy(t *testing.T) {
	t.Parallel()
	_, b := anaOn(t, variant{})
	b.offline()
	b.create("tasks", map[string]any{"title": "Milk"})
	if a := b.do(ask{method: "POST", path: "/auth/logout", form: url.Values{}}); a.status != http.StatusConflict {
		t.Fatalf("sign out: %d", a.status)
	}
	if a := b.do(ask{path: "/tasks", fetch: true}); a.status != http.StatusOK || a.fromNetwork {
		t.Errorf("a script on it is answered %d", a.status)
	}
}

// An open live stream asks again whose it is, and must end with the person.
func TestSecurity_AnOpenStreamEndsWithItsPerson(t *testing.T) {
	t.Parallel()
	for name, leave := range map[string]func(b *browser){
		"signs out":           func(b *browser) { b.do(logout) },
		"another comes":       func(b *browser) { b.signIn("ben@example.com"); b.sync() },
		"another may be here": func(b *browser) { b.signIn("ben@example.com") },
		"another waits": func(b *browser) {
			b.offline()
			b.create("lists", map[string]any{"name": "x"})
			b.net.down.Store(false)
			b.signInHoldingBack("ben@example.com")
			b.do(ask{path: "/"})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var held atomic.Pointer[context.Context]
			_, b := anaAndBen(t, variant{more: func(app *framework.App, browser bool) {
				app.Use(func(next http.Handler) http.Handler {
					return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						if browser && r.URL.Path == "/" && held.Load() == nil {
							held.Store(new(context.WithoutCancel(r.Context())))
						}
						next.ServeHTTP(w, r)
					})
				})
			}})
			b.visit()
			if _, still := handler.RecheckPrincipal(*held.Load()); !still {
				t.Fatal("the stream ended while its person is signed in")
			}
			leave(b)
			if _, still := handler.RecheckPrincipal(*held.Load()); still {
				t.Error("the stream goes on")
			}
		})
	}
}

// A handler of the app may ask for a sync, which must not wait for itself.
func TestSyncInAHandlerCanHandOver(t *testing.T) {
	t.Parallel()
	var battery atomic.Pointer[Battery]
	after := make(chan error, 1)
	_, b := anaAndBen(t, slowly(func(r *http.Request) {
		_ = battery.Load().Sync(r.Context())
		after <- r.Context().Err()
	}))
	battery.Store(b.copy.b)
	page := b.page
	b.signInHoldingBackAnd("ben@example.com", func() {
		// The copy has not heard of ben yet, as when the server ended ana's session.
		if err := b.copy.b.device.change(t.Context(), func(s *session) { s.Unsure = false }); err != nil {
			t.Fatal(err)
		}
	})
	b.copy.b.device.problem.Store(nil)
	start := time.Now()
	a := b.do(ask{method: "POST", path: "/tasks?slow=1", fetch: true, page: page, json: map[string]any{"title": "Ana's"}})
	if err := <-after; err == nil {
		t.Error("the handler goes on as ana in ben's copy")
	}
	if a.status < 400 || time.Since(start) > gateGrace {
		t.Errorf("the save answered %d after %v", a.status, time.Since(start))
	}
	wantRows(t, b.copy, "tasks", "title", map[string]string{})
	b.wantPageOf("ben@example.com")
}

// What an app starts beside a request goes on when the request is cancelled.
func TestSecurity_NothingIsSavedForSomebodyWhoLeft(t *testing.T) {
	t.Parallel()
	_, b := anaAndBen(t, variant{more: func(app *framework.App, _ bool) {
		app.Entity("drafts", framework.EntityConfig{Scope: &entity.ScopeConfig{OwnerField: "user_id"},
			Fields: []schema.Field{{Name: "user_id", Type: schema.String}, {Name: "text", Type: schema.String}}})
	}})
	ch, err := b.copy.app.CrudHandler("tasks")
	if err != nil {
		t.Fatal(err)
	}
	drafts, err := b.copy.app.CrudHandler("drafts") // kept in the browser only
	if err != nil {
		t.Fatal(err)
	}
	her := b.id()
	ana := handler.SetUser(t.Context(), b.copy.b.device.now().User)
	id := b.create("tasks", map[string]any{"title": "Milk"})
	if _, err := ch.CreateOne(ana, map[string]any{"title": "while ana is here"}); err != nil {
		t.Fatal(err)
	}
	b.sync()
	b.signIn("ben@example.com")
	b.sync()
	if _, err := ch.CreateOne(ana, map[string]any{"title": "Ana's"}); !errors.Is(err, errLeft) {
		t.Errorf("a create for ana in ben's copy = %v, want %v", err, errLeft)
	}
	if _, err := drafts.CreateOne(ana, map[string]any{"text": "Ana's"}); !errors.Is(err, errLeft) {
		t.Errorf("a draft for ana in ben's copy = %v, want %v", err, errLeft)
	}
	if _, err := b.copy.db.Exec(`INSERT INTO tasks (id, user_id, title, status) VALUES ($1, $2, 'x', 'todo')`, id, her); err != nil {
		t.Fatal(err)
	}
	if _, err := ch.UpdateOne(ana, id, map[string]any{"title": "Ana's"}); !errors.Is(err, errLeft) {
		t.Errorf("a change for ana in ben's copy = %v, want %v", err, errLeft)
	}
	if err := ch.DeleteOne(ana, id); !errors.Is(err, errLeft) {
		t.Errorf("a delete for ana in ben's copy = %v, want %v", err, errLeft)
	}
}
