package localfirst

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

// The server sends a row without its tenant or a hidden owner, and the copy
// puts such a row back when the person saved it as it was.
func TestARowSavedWithoutAChangeStays(t *testing.T) {
	t.Parallel()
	for name, scope := range map[string]*entity.ScopeConfig{
		"of a tenant":         {MultiTenant: true},
		"with a hidden owner": {OwnerField: "author"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			v, _ := inTenant("acme", scope)
			_, b := anaOn(t, v)
			id := b.create("notes", map[string]any{"text": "one"})
			b.sync()
			b.patch("notes", id, map[string]any{"text": "one"})
			b.sync()
			if status, row := b.api("GET", "/notes/"+id, nil); status != http.StatusOK {
				t.Errorf("the row is gone from the browser: %d %v", status, row)
			}
		})
	}
}

// inTenant syncs an entity notes of scope, on a server that takes everybody to
// be of the tenant named.
func inTenant(id string, scope *entity.ScopeConfig) (variant, *atomic.Pointer[string]) {
	var current atomic.Pointer[string]
	current.Store(&id)
	v := withMemos(&current)
	more := v.more
	v.names = append(v.names, "notes")
	v.more = func(app *framework.App, browser bool) {
		app.Entity("notes", framework.EntityConfig{Scope: scope, Fields: []schema.Field{
			{Name: "text", Type: schema.String}, {Name: "author", Type: schema.String, Hidden: true}}})
		more(app, browser)
	}
	return v, &current
}

// click follows a link as the runtime does, with a fetch.
func (b *browser) click(path string) answer {
	b.t.Helper()
	r := ask{method: "GET", path: path, fetch: true}.request(b.t, b.copy.base)
	r.Header.Set("X-Gofastr-Navigate", "1")
	r.Header.Set(pageHeader, b.page)
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		b.t.Fatal(err)
	}
	res.Body.Close()
	// A script's fetch follows redirects, so the worker cannot say that it
	// never got there.
	b.tell(res.Header.Get(tellHeader), true)
	return answer{status: res.StatusCode, fromNetwork: res.Header.Get(answerHeader) == "network"}
}

// Ana is alone and signed in, and nothing she did reached the server.
func TestAScriptWithNoConnectionLeavesTheCopyOpen(t *testing.T) {
	t.Parallel()
	for name, try := range map[string]func(b *browser) answer{
		"the runtime of a page the server drew": func(b *browser) answer {
			return b.do(ask{method: "POST", path: "/__gofastr/session", fetch: true, page: "a page of the server"})
		},
		"a link to an online page": func(b *browser) answer { return b.click("/sign-in") },
	} {
		_, b := anaOn(t, variant{})
		b.offline()
		if a := try(b); a.status < 400 || a.fromNetwork {
			t.Errorf("%s: %d, sent on: %v", name, a.status, a.fromNetwork)
		}
		if a := b.do(ask{path: "/"}); a.status != http.StatusOK || !strings.Contains(a.body, "signed in as ana@example.com") {
			t.Errorf("%s, and ana cannot open her copy: %d", name, a.status)
		}
		b.online()
		if a := try(b); !a.fromNetwork {
			t.Errorf("%s: with a connection it is not sent on", name)
		}
	}
}

// Only a sign-out deletes the copy, and a link signs nobody out.
func TestSecurity_ALinkToTheSignOutKeepsTheCopy(t *testing.T) {
	t.Parallel()
	for name, follow := range map[string]func(b *browser){
		"another site's":                func(b *browser) { b.do(ask{path: "/auth/logout", crossSite: true}) },
		"one that never got there":      func(b *browser) { b.offline(); b.do(ask{path: "/auth/logout"}); b.online() },
		"a sign-out that never got out": func(b *browser) { neverSignedOut(b) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, b := anaOn(t, variant{})
			id := b.create("tasks", map[string]any{"title": "Milk"})
			b.sync()
			follow(b)
			if _, err := s.db.Exec(`DELETE FROM auth_sessions`); err != nil { // it expires later
				t.Fatal(err)
			}
			_ = b.copy.b.Sync(t.Context())
			b.visit()
			wantRows(t, b.copy, "tasks", "title", map[string]string{id: "Milk"})
		})
	}
}

// neverSignedOut signs out of the server, for the copy is not complete, with no
// connection.
func neverSignedOut(b *browser) {
	d := b.copy.b.device
	ready := func(yes bool) {
		if err := d.change(b.t.Context(), func(s *session) { s.Ready = yes }); err != nil {
			b.t.Fatal(err)
		}
	}
	ready(false)
	b.offline()
	b.do(ask{method: "POST", path: "/auth/logout", form: url.Values{}})
	b.online()
	ready(true)
}

func breakSessions(t *testing.T, s *half) (mend func()) {
	t.Helper()
	rename := func(from, to string) {
		if _, err := s.db.Exec(`ALTER TABLE ` + from + ` RENAME TO ` + to); err != nil {
			t.Fatal(err)
		}
	}
	rename("auth_sessions", "auth_sessions_away")
	return func() { rename("auth_sessions_away", "auth_sessions") }
}

// The server answers, but its database is not back yet.
func TestSecurity_UnreadSessionsAreNotNobody(t *testing.T) {
	t.Parallel()
	t.Run("a sign-out goes on waiting", func(t *testing.T) {
		t.Parallel()
		s, b := anaOn(t, variant{})
		b.offline()
		b.do(logout)
		b.online()
		mend := breakSessions(t, s)
		contains(t, b.do(ask{path: "/"}).body, "You are signed out")
		mend()
		b.wantPageOf("nobody")
	})
	t.Run("nobody sees the copy of the one before", func(t *testing.T) {
		t.Parallel()
		s, b := anaAndBen(t, variant{})
		b.signIn("ben@example.com")
		mend := breakSessions(t, s)
		contains(t, b.do(ask{path: "/"}).body, "Who is signed in is not known")
		mend()
		b.wantPageOf("ben@example.com")
	})
	t.Run("a sync is no sign-out", func(t *testing.T) {
		t.Parallel()
		s, b := anaOn(t, variant{})
		mend := breakSessions(t, s)
		if status, _, body := b.raw(syncRequest{User: b.id(), Have: map[string]held{}}); status != http.StatusServiceUnavailable {
			t.Errorf("a sync while the sessions cannot be read: %d %s", status, body)
		}
		_ = b.copy.b.Sync(t.Context())
		mend()
		if b.copy.b.device.now().Expired {
			t.Error("ana counts as signed out")
		}
	})
}

// What ana started in one tenant goes on once the copy is the other's.
func TestSecurity_NothingIsSavedForAnotherTenant(t *testing.T) {
	t.Parallel()
	v, current := inTenant("acme", &entity.ScopeConfig{MultiTenant: true})
	_, b := anaOn(t, v)
	ch, err := b.copy.app.CrudHandler("notes")
	if err != nil {
		t.Fatal(err)
	}
	acme := tenant.SetTenantID(handler.SetUser(t.Context(), b.copy.b.device.now().User), "acme")
	if _, err := ch.CreateOne(acme, map[string]any{"text": "while she is there"}); err != nil {
		t.Fatal(err)
	}
	b.sync()
	globex := "globex"
	current.Store(&globex)
	b.do(ask{method: "POST", path: "/auth/switch", fetch: true})
	b.sync()
	if _, err := ch.CreateOne(acme, map[string]any{"text": "too late"}); err == nil {
		t.Errorf("saved in the copy of %q: %v", b.copy.b.device.now().Tenant, b.copy.rows(t, "notes", "tenant_id"))
	}
}

func TestTwoSignOutsAreOfOnePerson(t *testing.T) {
	t.Parallel()
	s, b := anaAndBen(t, variant{})
	b.offline()
	d := b.copy.b.device
	d.asking <- struct{}{} // so that both have begun before one is done
	var both sync.WaitGroup
	for range 2 {
		both.Go(func() {
			d.serveSignOut(httptest.NewRecorder(), httptest.NewRequest("POST", "/auth/logout", strings.NewReader("discard=x")))
		})
	}
	time.Sleep(50 * time.Millisecond)
	<-d.asking
	both.Wait()
	if now := d.now(); !now.LogOut || now.LogOutID == "" {
		t.Errorf("the sign-out that waits is of whoever is signed in: %+v", now)
	}
	b.online()
	base, _ := url.Parse(s.base)
	b.jar.SetCookies(base, cookiesOf(t, s, "ben@example.com"))
	b.wantPageOf("ben@example.com")
}

// Ana's changes stay in the browser, so her handler must not go on in it.
func TestSyncInAHandlerEndsItWhenSomebodyElseIsHere(t *testing.T) {
	t.Parallel()
	var battery atomic.Pointer[Battery]
	after := make(chan error, 1)
	s, b := anaAndBen(t, slowly(func(r *http.Request) {
		_ = battery.Load().Sync(r.Context())
		after <- r.Context().Err()
	}))
	battery.Store(b.copy.b)
	b.offline()
	b.create("tasks", map[string]any{"title": "Milk"})
	b.online()
	base, _ := url.Parse(s.base)
	b.jar.SetCookies(base, cookiesOf(t, s, "ben@example.com"))
	b.do(ask{path: "/?slow=1"})
	if err := <-after; err == nil {
		t.Error("the handler goes on")
	}
	b.wantUnsent(1, 0)
}

// The connection goes once the server has the sign-out, and ana signs in again
// from a tab that was open.
func TestASignInAfterASignOutInDoubtStays(t *testing.T) {
	t.Parallel()
	_, b := anaOn(t, variant{})
	in := ask{method: "POST", path: "/auth/login", fetch: true, csrf: b.serverToken(), page: "a sign-in page in another tab",
		json: map[string]string{"email": "ana@example.com", "password": password}}
	b.net.saw = func(res *http.Response) {
		if res.Request.URL.Path == "/auth/logout" {
			b.net.saw = nil
			b.offline()
		}
	}
	b.do(logout)
	if a := b.do(in); a.status != http.StatusServiceUnavailable {
		t.Errorf("a sign-in with no connection: %d", a.status)
	}
	b.online()
	if a := b.do(in); a.status != http.StatusOK {
		t.Fatalf("sign in: %d %s", a.status, a.body)
	}
	b.wantPageOf("ana@example.com")
}

// A page that asked about ana's changes is still open when ben has made his.
func TestAnAnswerToAnOldPageDeletesNoOtherChange(t *testing.T) {
	t.Parallel()
	s, b := anaAndBen(t, variant{})
	b.offline()
	b.create("tasks", map[string]any{"title": "Milk"})
	asked := b.mark()
	b.online()
	b.sync()
	b.signIn("ben@example.com")
	b.sync()
	b.visit()
	b.offline()
	b.create("tasks", map[string]any{"title": "Ben's"})
	old := url.Values{"discard": {asked}}
	if a := b.do(ask{method: "POST", path: "/auth/logout", form: old}); a.status != http.StatusConflict {
		t.Errorf("signing out on ana's page: %d", a.status)
	} else {
		contains(t, a.body, b.mark())
	}
	b.wantUnsent(1, 0)
	b.online()
	b.signInHoldingBack("ana@example.com")
	b.do(ask{path: "/"})
	if a := b.do(ask{method: "POST", path: Path + "/forget", form: old}); a.status != http.StatusConflict {
		t.Errorf("deleting on ana's page: %d", a.status)
	} else {
		contains(t, a.body, b.mark())
	}
	b.wantUnsent(1, 0)
	if n := len(s.rows(t, "tasks", "title")); n != 1 {
		t.Errorf("%d tasks on the server, want ana's", n)
	}
}

// Ana's page of refused changes is open in another tab.
func TestAnOldChangesPageDecidesNothingNew(t *testing.T) {
	t.Parallel()
	_, b := anaOn(t, variant{})
	lose := func(id string) (n int64) {
		t.Helper()
		if err := b.copy.db.QueryRow(`INSERT INTO _localfirst_lost (entity, id, refusal, op) VALUES ('tasks', $1, '{}', '{}') RETURNING n`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	first := lose("x")
	b.press("dismiss", "tasks", "x", first)
	lose("y")
	b.press("dismiss", "tasks", "x", first)
	b.wantUnsent(0, 1)

	b.offline()
	id := b.create("tasks", map[string]any{"title": "Milk"})
	b.patch("tasks", id, map[string]any{"title": "Oat milk"})
	if _, err := b.copy.db.Exec(`INSERT INTO _localfirst_refused (entity, id, seq, tries, refusal, op) SELECT entity, id, last, 0, '{}', '{}' FROM _localfirst_dirty`); err != nil {
		t.Fatal(err)
	}
	b.wantUnsent(0, 2)
	b.press("retry", "tasks", id, 1)
	b.wantUnsent(0, 2)
	b.press("retry", "tasks", id, 2)
	b.wantUnsent(1, 1)
}

func TestSecurity_OnlyTheWorkerTellsHowARequestEnded(t *testing.T) {
	t.Parallel()
	_, b := anaOn(t, variant{})
	if a := b.do(ask{method: "POST", path: toldPath + "?id=x", crossSite: true, form: url.Values{}}); a.status != http.StatusForbidden {
		t.Errorf("another site says so: %d", a.status)
	}
	b.offline()
	b.visit()
}

// The server takes what it is sent and never answers.
func TestNobodyWaitsLongForADeadConnection(t *testing.T) {
	t.Parallel()
	hangs := func() (v variant, dead *atomic.Bool) {
		dead = &atomic.Bool{}
		return onServer(func(w http.ResponseWriter, r *http.Request, next http.Handler) {
			if dead.Load() {
				<-r.Context().Done()
				return
			}
			next.ServeHTTP(w, r)
		}), dead
	}
	const patience = 300 * time.Millisecond
	soon := func(t *testing.T, what string, do func()) {
		t.Helper()
		start := time.Now()
		if do(); time.Since(start) > 10*patience {
			t.Errorf("%s took %v", what, time.Since(start))
		}
	}
	t.Run("a sign-out", func(t *testing.T) {
		t.Parallel()
		v, dead := hangs()
		_, b := anaOn(t, v)
		b.create("tasks", map[string]any{"title": "Milk"})
		b.sync()
		d := b.copy.b.device
		d.patience = patience
		d.problem.Store(nil) // as in a worker that has just started
		dead.Store(true)
		go func() { _ = d.sync(context.Background()) }() // the page's own
		time.Sleep(patience / 3)
		soon(t, "signing out", func() {
			d.serveSignOut(httptest.NewRecorder(), httptest.NewRequest("POST", "/auth/logout", nil))
		})
		wantRows(t, b.copy, "tasks", "title", map[string]string{})
	})
	t.Run("a change undone", func(t *testing.T) {
		t.Parallel()
		v, dead := hangs()
		_, b := anaOn(t, v)
		d := b.copy.b.device
		d.patience = patience
		dead.Store(true)
		r := httptest.NewRequest("POST", Path+"/changes", strings.NewReader("do=undo&entity=tasks&id=x&n=1"))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		soon(t, "undoing", func() { d.answer(httptest.NewRecorder(), r, http.NotFoundHandler(), d.now()) })
	})
}

// Ben's page came from the server and asks for his copy.
func TestAFirstCopyIsNotPutOff(t *testing.T) {
	t.Parallel()
	_, b := anaAndBen(t, variant{})
	b.signIn("ben@example.com")
	b.do(ask{path: "/"})
	b.do(ask{method: "POST", path: Path + "/sync", fetch: true})
	if !b.copy.b.device.now().Ready {
		t.Error("the sync was put off as ana had one a moment ago")
	}
}

func TestSecurity_AnotherSiteDecidesNothingWhileTheCopyIsBlocked(t *testing.T) {
	t.Parallel()
	_, b := anaAndBen(t, variant{})
	b.offline()
	b.create("tasks", map[string]any{"title": "Milk"})
	b.online()
	b.signIn("ben@example.com")
	if a := b.do(ask{path: "/"}); a.status != http.StatusConflict {
		t.Fatalf("ben's page over ana's unsent change: %d", a.status)
	}
	for _, path := range []string{"/return", "/forget"} {
		b.do(ask{method: "POST", path: Path + path, form: url.Values{"discard": {b.mark()}}, crossSite: true})
	}
	b.wantUnsent(1, 0)
}

func TestOneRequestThatFailsSaysNothingOfAnother(t *testing.T) {
	t.Parallel()
	_, b := anaOn(t, variant{})
	d := b.copy.b.device
	for _, id := range []string{"login", "visit"} {
		if err := d.note(t.Context(), func(s *session) { s.pass(id) }); err != nil {
			t.Fatal(err)
		}
	}
	b.tell(toldPath+"?id=visit", false)
	if now := d.now(); !slices.Equal(now.Passed, []string{"login"}) {
		t.Errorf("on their way still: %v, want the login", now.Passed)
	}
}

// One writer has saved the session and not yet said so when another saves it.
func TestTheSessionInMemoryIsTheOneSaved(t *testing.T) {
	t.Parallel()
	_, b := anaOn(t, variant{})
	d := b.copy.b.device
	var second sync.WaitGroup
	turns := func(n int64) func(*session) { return func(s *session) { s.Turns = n } }
	err := d.saving(func() error {
		return d.app.InTx(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
			queue, _ := db.CommitQueueFromContext(ctx)
			queue.Add(func() {
				second.Go(func() {
					if err := d.change(t.Context(), turns(1002)); err != nil {
						t.Error(err)
					}
				})
				time.Sleep(100 * time.Millisecond)
			})
			return d.save(ctx, tx, turns(1001))
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	second.Wait()
	if now := d.now(); now.Turns != 1002 {
		t.Errorf("the copy goes by the session of turn %d, and saved is 1002", now.Turns)
	}
}

// A form of a page that was open must not become a visit, which leaves out
// what was filled in.
func TestAFormAfterASignOutReachesTheServer(t *testing.T) {
	t.Parallel()
	_, b := anaOn(t, variant{})
	b.do(logout)
	if a := b.do(ask{method: "POST", path: "/auth/login", form: url.Values{"email": {"ana@example.com"}}}); !a.fromNetwork {
		t.Errorf("the sign-in form was answered %d by the copy, to %q", a.status, a.location)
	}
}

// The request that asked for the sync is no request of ana's to wait for.
func TestADecisionDoesNotHoldUpAHandover(t *testing.T) {
	t.Parallel()
	s, b := anaAndBen(t, variant{})
	base, _ := url.Parse(s.base)
	b.jar.SetCookies(base, cookiesOf(t, s, "ben@example.com"))
	start := time.Now()
	b.press("undo", "tasks", "x", 1)
	if took := time.Since(start); took > gateGrace {
		t.Errorf("the answer took %v", took)
	}
	if u := b.copy.b.device.now().User; u == nil || u.Email != "ben@example.com" {
		t.Errorf("the copy is %+v's", u)
	}
}

func TestAnOpenStreamDoesNotHoldUpASignOut(t *testing.T) {
	t.Parallel()
	_, b := anaOn(t, variant{})
	d, opened := b.copy.b.device, make(chan struct{})
	r := httptest.NewRequestWithContext(t.Context(), "GET", "/__gofastr/sse", nil)
	r.Header.Set("Accept", "text/event-stream")
	go d.answer(httptest.NewRecorder(), r, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(opened)
		<-r.Context().Done()
	}), d.now())
	<-opened
	short, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	reopen, err := d.gate.shut(short, time.Minute, time.Minute)
	if err != nil {
		t.Fatalf("the copy cannot be emptied while a stream is open: %v", err)
	}
	reopen()
}
