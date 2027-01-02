package localfirst

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/battery/search"
	"github.com/DonaldMurillo/gofastr/core/featureflag"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const addTask = `INSERT INTO tasks (id, user_id, title, status) VALUES ($1, $2, $3, 'todo')`

var work = ask{method: "POST", path: "/work", fetch: true}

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

func (b *browser) setCookies(email string) {
	b.t.Helper()
	base, _ := url.Parse(b.server.base)
	b.jar.SetCookies(base, cookiesOf(b.t, b.server, email))
}

func (b *browser) wantPageOf(email string) {
	b.t.Helper()
	a := b.land("/")
	chk(b.t, a.status == http.StatusOK && strings.Contains(a.body, "signed in as "+email), "page not %s's: %d %s", email, a.status, a.body)
}

func (b *browser) wantAnswer(what string, a ask, status int, body string, fromNetwork bool) {
	b.t.Helper()
	got := b.do(a)
	chk(b.t, got.status == status && (body == "" || got.body == body) && got.fromNetwork == fromNetwork,
		"%s: %d %q net=%v; want %d %q net=%v", what, got.status, got.body, got.fromNetwork, status, body, fromNetwork)
}

func (a ask) asForm() ask {
	a.fetch, a.form = false, url.Values{"a": {"1"}}
	return a
}

func (b *browser) signInHoldingBack(email string) { b.signInHoldingBackAnd(email, func() {}) }

func (b *browser) signInHoldingBackAnd(email string, then func()) {
	b.t.Helper()
	d := b.copy.b.device
	d.turn <- struct{}{}
	defer func() { <-d.turn }()
	b.signIn(email)
	then()
}

func withMemos(tenantID *atomic.Pointer[string]) variant {
	return variant{names: []string{"lists", "tasks", "memos"}, more: func(app *framework.App, browser bool) {
		app.Entity("memos", framework.EntityConfig{
			Scope:  &entity.ScopeConfig{MultiTenant: true, OwnerField: "author"},
			Fields: []schema.Field{{Name: "text", Type: schema.String}, {Name: "author", Type: schema.String, Hidden: true}},
		})
		if !browser {
			app.Use(func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					next.ServeHTTP(w, r.WithContext(tenant.SetTenantID(r.Context(), *tenantID.Load())))
				})
			})
		}
	}}
}

func inTenant(id string, scope *entity.ScopeConfig) (variant, *atomic.Pointer[string]) {
	var current atomic.Pointer[string]
	current.Store(&id)
	v := withMemos(&current)
	more := v.more
	v.names = append(v.names, "notes")
	v.more = func(app *framework.App, browser bool) {
		app.Entity("notes", framework.EntityConfig{
			Scope:  scope,
			Fields: []schema.Field{{Name: "text", Type: schema.String}, {Name: "author", Type: schema.String, Hidden: true}},
		})
		more(app, browser)
	}
	return v, &current
}

func slowly(f func(r *http.Request)) variant {
	return variant{more: func(app *framework.App, browser bool) {
		if browser {
			app.Use(func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Query().Get("slow") != "" {
						f(r)
					}
					next.ServeHTTP(w, r)
				})
			})
		}
	}}
}

func localized() variant {
	cat := i18n.NewMapCatalog()
	cat.Set("es", "x", i18n.Message{Text: "x"})
	return variant{opts: []framework.AppOption{framework.WithI18n(i18n.NewTranslator(cat, "en")), framework.WithLocalePrefixes()}}
}

func (b *browser) onDisk(text string) bool {
	b.t.Helper()
	var file string
	noErr(b.t, b.copy.db.QueryRow(`SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&file))
	var all []byte
	for _, suffix := range []string{"", "-wal"} {
		raw, err := os.ReadFile(file + suffix)
		req(b.t, err == nil || errors.Is(err, os.ErrNotExist), "%v", err)
		all = append(all, raw...)
	}
	return strings.Contains(string(all), text)
}

func later(keep chan context.Context) variant {
	return variant{more: func(app *framework.App, browser bool) {
		app.Router().Post("/later", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			if browser {
				keep <- context.WithoutCancel(r.Context())
			}
		}))
	}}
}

func (b *browser) later(keep chan context.Context) context.Context {
	b.t.Helper()
	a := b.do(ask{method: "POST", path: "/later", fetch: true})
	req(b.t, a.status == http.StatusOK, "later: %d", a.status)
	return <-keep
}

func inCopy(do func(ctx context.Context)) variant {
	return variant{more: func(app *framework.App, browser bool) {
		app.Router().Post("/work", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			if browser {
				do(r.Context())
			}
		}))
	}}
}

func holdDatabase(t *testing.T, conn *sql.DB) func() {
	t.Helper()
	held := try(conn.Conn(t.Context()))(t)
	t.Cleanup(func() { held.Close() })
	run := func(query string) {
		t.Helper()
		_, e := held.ExecContext(t.Context(), query)
		noErr(t, e)
	}
	run("BEGIN IMMEDIATE")
	return func() { run("ROLLBACK") }
}

func (b *browser) untilShut() { b.untilShutTo(&b.copy.b.device.gate) }

func (b *browser) untilShutTo(g *gate) {
	for shut := false; !shut; time.Sleep(time.Millisecond) {
		g.mu.Lock()
		shut = g.reopens != nil
		g.mu.Unlock()
	}
}

func openAnaAndBenWithDB(t *testing.T, v variant, dsn string) (*half, *browser, *sql.DB) {
	t.Helper()
	s := startServer(t, sqliteDB(t), v)
	register(t, s, ana)
	register(t, s, ben)
	conn := browserDB(t, dsn)
	b := openBrowserWith(t, s, conn, v)
	b.enter(ana)
	return s, b, conn
}

func (b *browser) click(path string) answer {
	b.t.Helper()
	r := ask{method: "GET", path: path, fetch: true}.request(b.t, b.copy.base)
	r.Header.Set("X-Gofastr-Navigate", "1")
	r.Header.Set(pageHeader, b.page)
	res := try(http.DefaultClient.Do(r))(b.t)
	res.Body.Close()
	b.tell(res.Header.Get(tellHeader), true)
	return answer{status: res.StatusCode, fromNetwork: res.Header.Get(answerHeader) == "network"}
}

func neverSignedOut(b *browser) {
	d := b.copy.b.device
	ready := func(yes bool) { noErr(b.t, d.change(b.t.Context(), func(s *session) { s.Ready = yes })) }
	ready(false)
	b.offDo(logout)
	b.online()
	ready(true)
}

func breakSessions(t *testing.T, s *half) func() {
	t.Helper()
	rename := func(from, to string) { s.exec(t, `ALTER TABLE `+from+` RENAME TO `+to) }
	rename("auth_sessions", "auth_sessions_away")
	return func() { rename("auth_sessions_away", "auth_sessions") }
}

type breaking struct {
	auth.TwoFAStore
	down atomic.Bool
}

func (b *breaking) GetTwoFA(ctx context.Context, id string) (*auth.TwoFAState, error) {
	if b.down.Load() {
		return nil, errors.New("no connection")
	}
	return b.TwoFAStore.GetTwoFA(ctx, id)
}

// --- Identity & session lifecycle ---

func TestSignOutDeletesTheCopy(t *testing.T) {
	s, b := pAna(t)
	b.add("lists", "name", "Home")
	b.add("tasks", "title", "Milk")
	a := b.do(logout)
	req(t, a.status == http.StatusSeeOther && a.location == "/", "sign out: %d %q %s", a.status, a.location, a.body)
	chk(t, len(s.rows(t, "tasks", "title")) == 1, "server tasks mismatch")
	wantRows(t, b.copy, "lists", "user_id", sm())
	wantRows(t, b.copy, "tasks", "user_id", sm())
	landed := b.land("/")
	chk(t, landed.fromNetwork && strings.Contains(landed.body, "signed in as nobody"), "after sign out: net=%v %s", landed.fromNetwork, landed.body)
}

func TestNothingIsSavedAfterTheServerSignedOut(t *testing.T) {
	t.Parallel()
	for name, down := range map[string]string{"and the copy knows": "no path", "and the connection went": "/auth/logout"} {
		t.Run(name, func(t *testing.T) {
			_, b := pAna(t)
			b.net.saw = func(res *http.Response) { b.net.down.Store(res.Request.URL.Path == down) }
			req(t, b.do(logout).status == http.StatusSeeOther, "logout failed")
			b.online()
			calls, saved := b.net.calls.Load(), b.copy.b.device.now()
			chk(t, errors.Is(b.syncErr(), errSignedOut), "sync want errSignedOut")
			chk(t, b.net.calls.Load()-calls == 0 && reflect.DeepEqual(saved, b.copy.b.device.now()), "sync called server or changed session")
			b.wantPageOf("nobody")
		})
	}
}

func TestNothingThatWaitedForASignOutSaves(t *testing.T) {
	_, b := pAna(t)
	d := b.copy.b.device
	saved := func() (state string) {
		chk(t, b.copy.db.QueryRow(`SELECT group_concat(key || '=' || value, ' ') FROM _localfirst_state WHERE key <> 'applying'`).Scan(&state) == nil, "scan state")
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
			d.pass(w, httptest.NewRequest("POST", "/auth/login", nil), http.NotFoundHandler())
			chk(t, w.Header().Get(tellHeader) != "", "missing tell header")
		})
		waiting.Go(func() {
			w := httptest.NewRecorder()
			d.serveSignOut(w, httptest.NewRequest("POST", "/auth/logout", nil))
			chk(t, w.Code == http.StatusNoContent, "second sign-out: %d", w.Code)
		})
		time.Sleep(100 * time.Millisecond)
	}
	req(t, b.do(logout).status == http.StatusSeeOther, "logout failed")
	waiting.Wait()
	_, err := d.collect(t.Context(), nil)
	chk(t, errors.Is(err, errSignedOut), "collect: %v", err)
	b.do(ask{method: "POST", path: toldPath + "?id=x", fetch: true})
	chk(t, b.do(ask{method: "POST", path: "/auth/login", fetch: true, form: url.Values{}}).fromNetwork, "post-logout not sent to server")
	now := saved()
	chk(t, before != "" && now == before, "state changed:\n%s\nwas\n%s", now, before)
}

func TestSignOutOfSomebodyElseKeepsTheChanges(t *testing.T) {
	_, b := pAnaBen(t)
	b.offAdd("tasks", "title", "Milk")
	b.online()
	b.setCookies(ben)
	a := b.do(logout)
	chk(t, a.status == http.StatusSeeOther && a.location == "/sign-in", "sign out: %d %q", a.status, a.location)
	b.wantUnsent(1, 0)
	contains(t, b.home().body, "They belong to ana@example.com, who is signed out.")
}

func TestSecurity_AnotherSessionThatEndsDoesNotShowTheCopy(t *testing.T) {
	s, b := pAnaBen(t)
	b.offAdd("tasks", "title", "Milk")
	b.online()
	b.signIn(ben)
	contains(t, b.home().body, "They belong to ana@example.com")
	s.exec(t, `DELETE FROM auth_sessions`)
	_ = b.syncErr()
	contains(t, b.home().body, "They belong to ana@example.com, who is signed out.")
	b.wantUnsent(1, 0)
}

func TestSignOutWithoutACopySettles(t *testing.T) {
	t.Parallel()
	b := openBrowser(t, startServer(t, sqliteDB(t), variant{}))
	b.do(logout)
	req(t, b.copy.b.device.now().Unsure, "expected Unsure")
	chk(t, errors.Is(b.syncErr(), errSignedOut), "want errSignedOut")
	s := b.copy.b.device.now()
	chk(t, !s.Unsure && !s.Leaving, "still in doubt: %+v", s)
}

func TestSignOutAsksBeforeLosingChanges(t *testing.T) {
	_, b := pAna(t)
	b.offAdd("tasks", "title", "Milk")
	a := b.do(ask{method: "POST", path: "/auth/logout", form: url.Values{"next": {"/bye"}}})
	req(t, a.status == http.StatusConflict, "sign out: %d", a.status)
	contains(t, a.body, "Unsent changes: 1", `name="discard"`, `name="next" type="hidden" value="/bye"`)
	b.wantUnsent(1, 0)
	a = b.do(ask{method: "POST", path: "/auth/logout", form: url.Values{"discard": {b.mark()}, "next": {"/bye"}}})
	req(t, a.status == http.StatusSeeOther && a.location == "/bye", "discard logout: %d %s", a.status, a.body)
	wantRows(t, b.copy, "tasks", "title", sm())
	p := b.home()
	chk(t, p.status == http.StatusServiceUnavailable && strings.Contains(p.body, "You are signed out"), "before server heard: %d %s", p.status, p.body)
	b.online()
	landed := b.land("/")
	chk(t, landed.fromNetwork && strings.Contains(landed.body, "signed in as nobody"), "online: %v %s", landed.fromNetwork, landed.body)
}

func TestSecurity_AnotherPersonNeverSeesOrSendsTheCopy(t *testing.T) {
	s, b := pAnaBen(t)
	b.addSync("tasks", "title", "Ana's")
	t.Run("nothing unsent", func(t *testing.T) { handsOverAnEmptyCopy(t, b) })
	t.Run("unsent changes", func(t *testing.T) { keepsUnsentChangesApart(t, b, s) })
	t.Run("deleted on request", func(t *testing.T) { deletesUnsentChanges(t, b) })
}

func handsOverAnEmptyCopy(t *testing.T, b *browser) {
	t.Helper()
	b.signIn(ben)
	a := b.home()
	req(t, a.fromNetwork && strings.Contains(a.body, ben), "ben's page: net=%v %s", a.fromNetwork, a.body)
	wantRows(t, b.copy, "tasks", "title", sm())
	b.sync()
	b.visit()
}

func keepsUnsentChangesApart(t *testing.T, b *browser, s *half) {
	t.Helper()
	b.offAdd("tasks", "title", "Ben's")
	b.online()
	b.signInHoldingBack(ana)
	a := b.home()
	req(t, a.status == http.StatusConflict, "ana over ben: %d %s", a.status, a.body)
	contains(t, a.body, ben, ana, "Unsent changes: 1")
	chk(t, !strings.Contains(a.body, "Ben&#39;s"), "leaked ben's change")
	api := b.do(ask{path: "/tasks", fetch: true})
	chk(t, api.fromNetwork && !strings.Contains(api.body, "Ben"), "api leaked ben: %d %s", api.status, api.body)
	chk(t, b.syncErr() != nil, "sync passed over ben's copy")
	ret := b.do(ask{method: "POST", path: Path + "/return", form: url.Values{}})
	req(t, ret.location == "/sign-in", "return: %d %q", ret.status, ret.location)
	b.signIn(ben)
	b.visit()
	b.sync()
	titles, owners := s.rows(t, "tasks", "title"), s.rows(t, "tasks", "user_id")
	for id, title := range titles {
		chk(t, title != "Ben's" || owners[id] == b.id(), "ben's task owned by %s", owners[id])
	}
	chk(t, len(titles) == 2, "tasks=%v, want 2", titles)
}

func deletesUnsentChanges(t *testing.T, b *browser) {
	t.Helper()
	b.offAdd("tasks", "title", "never")
	b.online()
	b.signInHoldingBack(ana)
	b.home()
	a := b.do(ask{method: "POST", path: Path + "/forget", form: url.Values{"discard": {b.mark()}}})
	req(t, a.status == http.StatusSeeOther, "forget: %d %s", a.status, a.body)
	p := b.home()
	chk(t, p.fromNetwork && strings.Contains(p.body, ana), "ana's page: net=%v %s", p.fromNetwork, p.body)
	wantRows(t, b.copy, "tasks", "title", sm())
}

func TestSecurity_SyncDuringASignInDoesNotSettleIt(t *testing.T) {
	_, b := pAnaBen(t)
	b.signInWhile(ben, b.sync)
	a := b.home()
	req(t, a.fromNetwork && strings.Contains(a.body, ben), "ben's page: net=%v %s", a.fromNetwork, a.body)
}

func TestSecurity_AnOldAnswerDoesNotSettleASignIn(t *testing.T) {
	_, b := pAnaBen(t)
	b.do(ask{method: "POST", path: "/auth/anything", fetch: true, json: kv()})
	b.net.saw = func(res *http.Response) {
		if res.Request.Method == http.MethodGet && res.Request.URL.Path == Path {
			b.net.saw = nil
			b.signIn(ben)
		}
	}
	b.wantPageOf(ben)
	chk(t, b.net.saw == nil, "saw hook never fired")
}

func TestSecurity_SignOutDuringASyncStoresNothing(t *testing.T) {
	s, b := pAna(t)
	s.exec(t, addTask, testID(1), b.id(), "t")
	out := false
	b.net.onPost = func([]byte) {
		if !out {
			out = true
			b.logoutForGood()
		}
	}
	chk(t, b.syncErr() != nil, "sync passed after sign-out")
	req(t, out, "sign-out did not run")
	wantRows(t, b.copy, "tasks", "title", sm())
	chk(t, b.copy.b.device.now().User == nil, "user still set")
}

func TestSecurity_ASyncUnderWayDoesNotUndoASignOut(t *testing.T) {
	s, b := pAna(t)
	d := b.copy.b.device
	b.net.onPost = func([]byte) {
		b.net.onPost = nil
		id := d.now().User.ID
		chk(t, d.forget(t.Context(), "", func(s *session) { s.LogOut, s.LogOutID = true, id }) == nil, "forget failed")
	}
	chk(t, errors.Is(b.syncErr(), errSignedOut), "want errSignedOut")
	chk(t, s.count(t, "auth_sessions") == 0 && d.now().User == nil, "sessions or user left")
}

func TestExpiredSessionKeepsTheCopy(t *testing.T) {
	s, b := pAna(t)
	s.exec(t, `DELETE FROM auth_sessions`)
	id := b.add("tasks", "title", "Milk")
	_ = b.syncErr()
	a := b.home()
	req(t, !a.fromNetwork, "copy stopped answering")
	contains(t, a.body, "Sign in to sync", `href="/sign-in"`)
	b.inSync(ana)
	wantRows(t, s, "tasks", "title", sm(id, "Milk"))
}

func TestSecurity_TheCopyIsOfOneTenant(t *testing.T) {
	t.Parallel()
	acme, globex := "acme", "globex"
	var current atomic.Pointer[string]
	current.Store(&acme)
	v := withMemos(&current)
	s, b := anaOn(t, v)
	s.exec(t, `INSERT INTO memos (id, text, tenant_id, author) VALUES ($1, 'ours', 'acme', $3), ($2, 'theirs', 'globex', $3)`, testID(1), testID(2), b.id())
	b.sync()
	wantRows(t, b.copy, "memos", "text", sm(testID(1), "ours"))
	mine := b.offAdd("memos", "text", "written offline")
	st, _ := b.api("GET", "/memos/"+testID(1), nil)
	chk(t, st == http.StatusOK, "offline read: %d", st)
	switched := ask{method: "POST", path: "/auth/switch", fetch: true}
	b.online()
	current.Store(&globex)
	b.do(switched)
	_ = b.syncErr()
	p := b.home()
	chk(t, p.status == http.StatusConflict && strings.Contains(p.body, "another organization"), "other tenant: %d %s", p.status, p.body)
	st, _ = b.api("GET", "/memos/"+testID(1), nil)
	chk(t, st >= 400, "cross-tenant read: %d", st)
	st, _, body := b.raw(syncRequest{User: b.id(), Tenant: acme, Have: map[string]held{"memos": empty()},
		Ops: []op{{Entity: "memos", ID: testID(3), New: true, Set: set("text", `"x"`)}}})
	chk(t, st == http.StatusConflict, "stale tenant sync: %d %s", st, body)
	wantRows(t, s, "memos", "tenant_id", sm(testID(1), acme, testID(2), globex))
	current.Store(&acme)
	b.do(switched)
	b.sync()
	wantRows(t, s, "memos", "tenant_id", sm(testID(1), acme, testID(2), globex, mine, acme))
	current.Store(&globex)
	b.do(switched)
	b.sync()
	wantRows(t, b.copy, "memos", "text", sm(testID(2), "theirs"))
}

func TestSecurity_RunningSaveIsNotSentAsTheNextPerson(t *testing.T) {
	t.Parallel()
	for name, wait := range map[string]func(r *http.Request){
		"ends by itself": func(*http.Request) { time.Sleep(500 * time.Millisecond) },
		"is cancelled":   func(r *http.Request) { <-r.Context().Done() },
	} {
		pRun(t, name, func(t *testing.T) {
			started := make(chan struct{})
			s, b := anaAndBen(t, slowly(func(r *http.Request) { close(started); wait(r) }))
			anaID, page, saved := b.id(), b.page, make(chan int, 1)
			go func() {
				saved <- b.do(ask{method: "POST", path: "/tasks?slow=1", fetch: true, page: page, json: kv("title", "Ana's")}).status
			}()
			<-started
			b.signIn(ben)
			_ = b.syncErr()
			status := <-saved
			_ = b.syncErr()
			for _, owner := range s.rows(t, "tasks", "user_id") {
				chk(t, owner == anaID, "ana's task saved as %s", owner)
			}
			kept := len(b.copy.rows(t, "tasks", "title"))
			chk(t, (status == http.StatusCreated) == (kept == 1), "status=%d kept=%d", status, kept)
			chk(t, !strings.Contains(b.home().body, "signed in as "+ana), "ben shown ana's page")
		})
	}
}

func TestSecurity_APageThatWaitedIsNotOfWhoLeft(t *testing.T) {
	t.Parallel()
	for name, unsent := range map[string]bool{"handed over": false, "changes are unsent": true} {
		pRun(t, name, func(t *testing.T) {
			started, end := make(chan struct{}), make(chan struct{})
			_, b := anaAndBen(t, slowly(func(*http.Request) { close(started); <-end }))
			if unsent {
				b.offAdd("tasks", "title", "Milk")
				b.online()
			}
			b.setCookies(ben)
			page, d, slow, synced := b.page, b.copy.b.device, make(chan answer, 1), make(chan error, 1)
			go func() { slow <- b.do(ask{path: "/tasks?slow=1", fetch: true, page: page}) }()
			<-started
			go func() { synced <- d.sync(t.Context()) }()
			b.untilShut()
			time.AfterFunc(100*time.Millisecond, func() { close(end) })
			a := b.home()
			chk(t, !strings.Contains(a.body, "signed in as "+ana) && unsent == (a.status == http.StatusConflict), "ben's page: %d %s", a.status, a.body)
			<-slow
			<-synced
		})
	}
}

func TestSecurity_ARequestIsAnsweredFromTheCopyItLookedAt(t *testing.T) {
	_, b := pAnaBen(t)
	d, next := b.copy.b.device, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("app answered") })
	was := d.now()
	for name, now := range map[string]session{
		"it is somebody else's": {User: was.User, Ready: true, Copy: "another"},
		"it may be":             {User: was.User, Ready: true, Copy: was.Copy, Unsure: true},
		"the server knows ben":  {User: was.User, Ready: true, Copy: was.Copy, Other: &person{ID: "ben"}},
	} {
		noErr(t, d.change(t.Context(), func(s *session) { *s = now }))
		chk(t, !d.answer(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil), next, was), "%s answered", name)
	}
}

func TestSecurity_NobodyIsServedWhileTheCopyCannotBeEmptied(t *testing.T) {
	t.Parallel()
	started, end := make(chan struct{}), make(chan struct{})
	_, b := anaAndBen(t, slowly(func(*http.Request) { close(started); <-end }))
	b.setCookies(ben)
	page, d, slow := b.page, b.copy.b.device, make(chan answer, 1)
	go func() { slow <- b.do(ask{path: "/tasks?slow=1", fetch: true, page: page}) }()
	<-started
	short, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	chk(t, d.sync(short) != nil, "handed over under active request")
	chk(t, d.now().Unsure, "copy still sure it is ana's")
	close(end)
	<-slow
	b.wantPageOf(ben)
}

func TestSecurity_SavesDuringASignOutLeaveNothing(t *testing.T) {
	_, b := pAna(t)
	page := b.page
	b.offline()
	var wg sync.WaitGroup
	for i := range 24 {
		wg.Go(func() {
			time.Sleep(time.Duration(i%8) * time.Millisecond)
			b.do(ask{method: "POST", path: "/tasks", fetch: true, page: page, json: kv("title", fmt.Sprint(i))})
		})
	}
	time.Sleep(4 * time.Millisecond)
	for b.logoutForGood().status == http.StatusConflict {
	}
	wg.Wait()
	wantRows(t, b.copy, "tasks", "title", sm())
}

func TestSignOutAsksAboutARunningSave(t *testing.T) {
	t.Parallel()
	started := make(chan struct{})
	_, b := anaOn(t, slowly(func(*http.Request) { close(started); time.Sleep(300 * time.Millisecond) }))
	page, saved := b.page, make(chan int, 1)
	b.offline()
	go func() {
		saved <- b.do(ask{method: "POST", path: "/tasks?slow=1", fetch: true, page: page, json: kv("title", "Milk")}).status
	}()
	<-started
	a := b.do(logout)
	chk(t, <-saved == http.StatusCreated && a.status == http.StatusConflict, "want 201 and 409, got logout=%d", a.status)
	b.wantUnsent(1, 0)
}

func TestSecurity_NobodyIsServedWhileTheCopyCannotAskWhoIsHere(t *testing.T) {
	s, b := pAnaBen(t)
	b.addSync("tasks", "title", "Ana's secret")
	open := b.page
	b.signIn(ben)
	b.offline()
	a := b.home()
	contains(t, a.body, "Who is signed in is not known")
	chk(t, a.status == http.StatusServiceUnavailable && !strings.Contains(a.body, ana), "ambiguous page: %d %s", a.status, a.body)
	chk(t, b.do(ask{path: "/__gofastr/runtime.js", fetch: true, dest: "script", page: open}).status == http.StatusOK, "script failed")
	rows := b.do(ask{path: "/tasks", fetch: true, page: open})
	chk(t, rows.status == http.StatusServiceUnavailable && !strings.Contains(rows.body, "secret"), "ambiguous rows: %d %s", rows.status, rows.body)
	chk(t, b.do(ask{method: "POST", path: "/tasks", fetch: true, page: open, json: kv("title", "whose?")}).status == http.StatusServiceUnavailable, "ambiguous save")
	b.online()
	b.wantPageOf(ben)
	b.sync()
	b.visit()
	b.signIn(ana)
	b.offline()
	req(t, b.do(logout).status == http.StatusSeeOther, "logout while unsure failed")
	b.online()
	b.wantPageOf("nobody")
	chk(t, len(s.rows(t, "tasks", "title")) == 1, "server tasks mismatch")
}

func TestSecurity_AnyRequestToTheServerCanChangeWhoIsHere(t *testing.T) {
	t.Parallel()
	var benCookies atomic.Pointer[[]*http.Cookie]
	s, b := anaAndBen(t, onServer(func(w http.ResponseWriter, r *http.Request, next http.Handler) {
		switch r.URL.Path {
		case "/auth/link", "/partner/callback":
			for _, c := range *benCookies.Load() {
				http.SetCookie(w, c)
			}
			http.Redirect(w, r, "/dropped", http.StatusSeeOther)
		case "/dropped":
			panic(http.ErrAbortHandler)
		default:
			next.ServeHTTP(w, r)
		}
	}))
	cs := cookiesOf(t, s, ben)
	benCookies.Store(&cs)
	for name, a := range map[string]ask{
		"a link in a mail":                          {path: "/auth/link"},
		"a script's post whose redirect is dropped": {method: "POST", path: "/auth/link", fetch: true, json: kv()},
		"a post to a path the battery is not told":  {method: "POST", path: "/partner/callback", fetch: true, page: "a page of the server", json: kv()},
	} {
		b.enter(ana)
		b.do(a)
		chk(t, !strings.Contains(b.home().body, "signed in as "+ana), "%s showed ana's page", name)
		b.wantPageOf(ben)
	}
}

func TestAVisitThatDoesNotReachTheServerChangesNothing(t *testing.T) {
	_, b := pAna(t)
	b.offline()
	req(t, b.do(ask{path: "/sign-in"}).status == http.StatusServiceUnavailable, "offline /sign-in")
	b.visit()
	b.add("tasks", "title", "Milk")
}

func TestSecurity_ARestartRemembersASignInOnItsWay(t *testing.T) {
	s, before := pAnaBen(t)
	var after *browser
	before.signInWhile(ben, func() {
		after = openBrowserWith(t, s, before.copy.db, variant{})
		after.jar = before.jar
		after.copy.b.device.client = after.client()
	})
	after.offline()
	chk(t, after.home().status == http.StatusServiceUnavailable, "ana's page after restart")
	after.online()
	after.wantPageOf(ben)
}

func TestSecurity_HandingOverKeepsALaterDoubt(t *testing.T) {
	s, b := pAnaBen(t)
	register(t, s, "cat@example.com")
	b.signIn(ben)
	b.signInWhile("cat@example.com", b.sync)
	b.wantPageOf("cat@example.com")
}

func TestSecurity_AnEmptiedCopyKeepsWhatIsInDoubt(t *testing.T) {
	_, b := pAna(t)
	d := b.copy.b.device
	was := session{Copy: d.now().Copy, User: d.now().User, Ready: true, Passed: []string{"a sign-in"}, Unsure: true, Turns: 7, ForgetDue: true}
	noErr(t, d.change(t.Context(), func(s *session) { *s = was }))
	noErr(t, d.quiet(t.Context(), func(ctx context.Context, tx *sql.Tx) error { return d.empty(ctx, tx, func(*session) {}) }))
	now := d.now()
	want := session{Copy: now.Copy, Passed: was.Passed, Unsure: true, Turns: 7, ForgetDue: true}
	chk(t, now.Copy != was.Copy && reflect.DeepEqual(now, want), "got %+v, want %+v", now, want)
}

func TestSecurity_PathsWithALanguage(t *testing.T) {
	s, b := pAnaBen(t, localized())
	b.addSync("tasks", "title", "Ana's")
	contains(t, b.do(ask{path: "/es"}).body, `action="/es/auth/logout"`)
	chk(t, b.do(ask{path: "/es/sign-in"}).fromNetwork, "/es/sign-in not from server")
	b.visit()
	b.offAdd("tasks", "title", "refused", "slug", "x")
	form := url.Values{"entity": {"tasks"}, "id": {testID(1)}, "do": {"undo"}, "n": {"1"}}
	chk(t, b.do(ask{method: "POST", path: "/es" + Path + "/changes", form: form}).location == "/es/changes", "es changes redirect")
	chk(t, b.do(ask{method: "POST", path: "/es/auth/logout", form: url.Values{}}).status == http.StatusConflict, "es logout unsent")
	b.online()
	out := b.do(ask{method: "POST", path: "/es/auth/logout", form: url.Values{"next": {"/es"}}})
	chk(t, out.status == http.StatusSeeOther && out.location == "/es", "es logout: %d %q", out.status, out.location)
	wantRows(t, b.copy, "tasks", "title", sm())
	chk(t, len(s.rows(t, "tasks", "title")) == 2, "server tasks want 2")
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
	a := b.land("/")
	chk(t, a.status == http.StatusServiceUnavailable && strings.Contains(a.body, "You are signed out"), "failed logout: %d %s", a.status, a.body)
	broken.Store(false)
	b.wantPageOf("nobody")
}

func TestSignOutOfAnAppThatAnswers401(t *testing.T) {
	_, b := pAna(t, variant{more: func(app *framework.App, browser bool) {
		if !browser {
			app.Use(func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == Path && auth.GetCurrentUser(r.Context()) == nil {
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					next.ServeHTTP(w, r)
				})
			})
		}
	}})
	req(t, b.do(logout).status == http.StatusSeeOther, "sign out failed")
	b.wantPageOf("nobody")
}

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
	b.addSync("tasks", "title", "Milk")
	for _, k := range []string{"text/html", "application/json"} {
		kind.Store(&k)
		b.do(ask{method: "POST", path: "/auth/anything", form: url.Values{}})
		chk(t, b.home().status == http.StatusServiceUnavailable, "%s: want 503", k)
		chk(t, errors.Is(b.syncErr(), errOffline) == (k == "text/html"), "%s: errOffline mismatch", k)
		now := b.copy.b.device.now()
		chk(t, now.User != nil && !now.Expired, "%s: ana signed out", k)
		kind.Store(nil)
		b.visit()
	}
}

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
		id := b.addSync("tasks", "title", "Milk")
		noErr(t, b.copy.b.device.change(t.Context(), func(s *session) { s.Ready = false }))
		token := b.serverToken()
		want := sm()
		if forged {
			b.do(ask{method: "POST", path: "/auth/logout", form: url.Values{}, crossSite: true})
			s.exec(t, `DELETE FROM auth_sessions`)
			want[id] = "Milk"
		} else {
			a := b.do(ask{method: "POST", path: "/auth/logout", fetch: true, page: "a page of the server", csrf: token, json: kv()})
			req(t, a.status < 400 && a.fromNetwork, "%s: %d", name, a.status)
		}
		_ = b.syncErr()
		wantRows(t, b.copy, "tasks", "title", want)
	}
}

func TestSecurity_SignOutLeadsNowhereElse(t *testing.T) {
	_, b := pAna(t)
	chk(t, b.do(ask{method: "POST", path: "/auth/logout", form: url.Values{"next": {"//elsewhere.example"}}}).location == "/", "logout redirect")
	chk(t, b.do(ask{path: "//elsewhere.example"}).location == "/", "follow-up redirect")
}

func TestSecurity_NothingOfThePersonStays(t *testing.T) {
	t.Parallel()
	var flags *featureflag.SQLStore
	var words *search.SQLiteFTS
	_, b := anaAndBen(t, variant{more: func(app *framework.App, browser bool) {
		app.WithAuditLog(framework.AuditConfig{})
		app.Entity("drafts", framework.EntityConfig{
			Scope:  &entity.ScopeConfig{OwnerField: "user_id"},
			Fields: []schema.Field{{Name: "user_id", Type: schema.String}, {Name: "text", Type: schema.String}},
		})
		if browser {
			var errFlags, errWords error
			flags, errFlags = featureflag.NewSQLStore(app.DB)
			words, errWords = search.NewSQLiteFTS(app.DB, search.SQLiteFTSConfig{Table: "found"})
			if err := errors.Join(errFlags, errWords, words.EnsureSchema(t.Context())); err != nil {
				panic(err)
			}
		}
	}})
	b.addSync("tasks", "title", "a secret")
	b.add("drafts", "text", "kept here only")
	noErr(t, errors.Join(flags.Set(featureflag.Flag{Key: "new-list", Enabled: true}),
		words.Index(t.Context(), search.Document{ID: "1", Type: "tasks", Text: "zebrafish", Owner: b.id()})))
	req(t, b.copy.count(t, "audit_log") > 0 && b.copy.count(t, "drafts") == 1 && b.onDisk("a secret"), "missing trace")
	anaPage := b.page
	b.inSync(ben)
	chk(t, b.copy.count(t, "audit_log", "drafts", "_localfirst_pages", "_localfirst_lost") == 0, "rows left behind")
	chk(t, !b.onDisk("a secret") && !b.onDisk("zebrafish"), "disk still holds ana's data")
	chk(t, b.do(ask{path: "/lists", fetch: true, page: anaPage}).fromNetwork, "ana's open page answered from ben's copy")
	f, err := flags.Get(t.Context(), "new-list")
	chk(t, err == nil && f != nil, "flag lost: %v", err)
}

func TestSecurity_NobodyGetsTheCopyBeforeForgetWorked(t *testing.T) {
	_, b := pAnaBen(t)
	calls := 0
	b.copy.b.device.cfg.Forget = func(context.Context) error {
		if calls++; calls == 1 {
			return errors.New("busy")
		}
		return nil
	}
	b.signIn(ben)
	chk(t, b.syncErr() != nil && b.copy.b.device.now().User == nil, "ben got copy before Forget worked")
	b.sync()
	b.visit()
	b.sync()
	chk(t, calls == 2, "Forget ran %d times, want 2", calls)
	chk(t, b.do(logout).status == http.StatusSeeOther && calls == 3, "logout/Forget mismatch: calls=%d", calls)
}

func holdWALReader(t *testing.T, db *sql.DB) func() {
	t.Helper()
	ctx := t.Context()
	c, err := db.Conn(ctx)
	noErr(t, err)
	_, err = c.ExecContext(ctx, "BEGIN DEFERRED")
	noErr(t, err)
	var n int
	noErr(t, c.QueryRowContext(ctx, "SELECT count(*) FROM _localfirst_state").Scan(&n))
	return func() {
		_, _ = c.ExecContext(ctx, "ROLLBACK")
		_ = c.Close()
	}
}

func TestSecurity_BusyCheckpointRetriesUntilTruncated(t *testing.T) {
	t.Run("next person sync", func(t *testing.T) {
		_, b := pAnaBen(t)
		b.addSync("tasks", "title", "a secret")
		release := holdWALReader(t, b.copy.db)
		b.signIn(ben)
		chk(t, b.syncErr() != nil && b.copy.b.device.now().TruncateDue, "expected busy checkpoint to keep TruncateDue")
		chk(t, b.syncErr() != nil, "sync must keep failing while reader blocks truncation")
		release()
		noErr(t, b.syncErr())
		chk(t, !b.copy.b.device.now().TruncateDue && !b.onDisk("a secret"), "secret still on disk after retry sync")
	})

	t.Run("sign out retry", func(t *testing.T) {
		_, b := pAnaBen(t)
		b.addSync("tasks", "title", "a secret")
		release := holdWALReader(t, b.copy.db)
		first := b.do(logout)
		chk(t, first.status == http.StatusInternalServerError && b.copy.b.device.now().TruncateDue, "first logout = %d, want 500 with TruncateDue", first.status)
		blocked := b.do(logout)
		chk(t, blocked.status != http.StatusSeeOther && b.copy.b.device.now().TruncateDue, "second logout succeeded while checkpoint busy: %d", blocked.status)
		release()
		second := b.do(logout)
		chk(t, second.status == http.StatusSeeOther, "retry logout = %d, want 303", second.status)
		chk(t, !b.copy.b.device.now().TruncateDue && !b.onDisk("a secret"), "secret still on disk after retry logout")
	})
}

func TestSignOutOnItsWayIsNotTheNextPersons(t *testing.T) {
	_, b := pAnaBen(t)
	token := b.serverToken()
	b.offDo(logout)
	b.online()
	b.do(ask{method: "POST", path: Path + "/sync", fetch: true})
	a := b.do(ask{method: "POST", path: "/auth/login", fetch: true, csrf: token, page: "a sign-in page in another tab", json: sm("email", ben, "password", password)})
	req(t, a.status == http.StatusOK, "sign in: %d", a.status)
	b.wantPageOf(ben)
}

func TestSignOutThatWaitedSparesWhoSignedInSince(t *testing.T) {
	_, b := pAnaBen(t)
	b.offDo(logout)
	b.online()
	b.setCookies(ben)
	b.wantPageOf(ben)
}

func TestARefusedChangeKeepsItsBrowser(t *testing.T) {
	s, b := pAnaBen(t)
	s.exec(t, `INSERT INTO tasks (id, user_id, title, slug, status) VALUES ($1, 'cat', 't', 'dup', 'todo')`, testID(9))
	b.offAdd("tasks", "title", "mine", "slug", "dup")
	b.onSync()
	b.wantUnsent(0, 1)
	b.signIn(ben)
	a := b.home()
	contains(t, a.body, "Unsent changes: 1")
	chk(t, a.status == http.StatusConflict, "ben over refused: %d", a.status)
	var cleared []string
	b.net.saw = func(res *http.Response) {
		if res.Request.URL.Path == "/auth/logout" {
			cleared = append(cleared, res.Header.Get("Clear-Site-Data"))
		}
	}
	b.do(ask{method: "POST", path: Path + "/return", form: url.Values{}})
	req(t, len(cleared) > 0, "ben not signed out")
	for _, kinds := range cleared {
		chk(t, !strings.Contains(kinds, "storage") && !strings.Contains(kinds, "*"), "cleared %s", kinds)
	}
}

func TestTheUnsentScreenIsAPageOfTheCopy(t *testing.T) {
	_, b := pAna(t)
	b.offAdd("tasks", "title", "Milk")
	req(t, b.do(logout).status == http.StatusConflict, "want 409")
	a := b.do(ask{path: "/tasks", fetch: true})
	chk(t, a.status == http.StatusOK && !a.fromNetwork, "script answered %d net=%v", a.status, a.fromNetwork)
}

func TestSecurity_AnOpenStreamEndsWithItsPerson(t *testing.T) {
	t.Parallel()
	for name, leave := range map[string]func(b *browser){
		"signs out":           func(b *browser) { b.do(logout) },
		"another comes":       func(b *browser) { b.signIn(ben); b.sync() },
		"another may be here": func(b *browser) { b.signIn(ben) },
		"another waits": func(b *browser) {
			b.offAdd("lists", "name", "x")
			b.online()
			b.signInHoldingBack(ben)
			b.home()
		},
	} {
		pRun(t, name, func(t *testing.T) {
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
			_, still := handler.RecheckPrincipal(*held.Load())
			req(t, still, "stream ended early")
			leave(b)
			_, still = handler.RecheckPrincipal(*held.Load())
			chk(t, !still, "stream kept going")
		})
	}
}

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
	b.signInHoldingBackAnd(ben, func() { noErr(t, b.copy.b.device.change(t.Context(), func(s *session) { s.Unsure = false })) })
	b.copy.b.device.problem.Store(nil)
	start := time.Now()
	a := b.do(ask{method: "POST", path: "/tasks?slow=1", fetch: true, page: page, json: kv("title", "Ana's")})
	chk(t, <-after != nil, "handler continued as ana")
	chk(t, a.status >= 400 && time.Since(start) <= gateGrace, "status=%d after %v", a.status, time.Since(start))
	wantRows(t, b.copy, "tasks", "title", sm())
	b.wantPageOf(ben)
}

func TestSecurity_NothingIsSavedForSomebodyWhoLeft(t *testing.T) {
	_, b := pAnaBen(t, variant{more: func(app *framework.App, _ bool) {
		app.Entity("drafts", framework.EntityConfig{
			Scope:  &entity.ScopeConfig{OwnerField: "user_id"},
			Fields: []schema.Field{{Name: "user_id", Type: schema.String}, {Name: "text", Type: schema.String}},
		})
	}})
	ch := try(b.copy.app.CrudHandler("tasks"))(t)
	drafts, err := b.copy.app.CrudHandler("drafts")
	noErr(t, err)
	her, anaCtx := b.id(), handler.SetUser(t.Context(), b.copy.b.device.now().User)
	id := b.add("tasks", "title", "Milk")
	_, err = ch.CreateOne(anaCtx, kv("title", "while ana is here"))
	noErr(t, err)
	b.sync()
	b.inSync(ben)
	_, err = ch.CreateOne(anaCtx, kv("title", "Ana's"))
	chk(t, errors.Is(err, errLeft), "create: %v", err)
	_, err = drafts.CreateOne(anaCtx, kv("text", "Ana's"))
	chk(t, errors.Is(err, errLeft), "draft: %v", err)
	b.copy.exec(t, addTask, id, her, "x")
	_, err = ch.UpdateOne(anaCtx, id, kv("title", "Ana's"))
	chk(t, errors.Is(err, errLeft), "update: %v", err)
	chk(t, errors.Is(ch.DeleteOne(anaCtx, id), errLeft), "delete")
}

// --- SQL guard & handover serialization ---

func TestSecurity_NoSQLRunsForSomebodyWhoLeft(t *testing.T) {
	t.Parallel()
	keep := make(chan context.Context, 1)
	_, b := anaAndBen(t, later(keep))
	her, conn, ctx := b.id(), b.copy.db, b.later(keep)
	ch := try(b.copy.app.CrudHandler("tasks"))(t)
	every := framework.NewTypedQuery[struct{}](ch)
	exec := func(id string) func() error {
		return func() error { _, e := conn.ExecContext(ctx, addTask, testID(1), id, "Milk"); return e }
	}
	ops := map[string]func() error{
		"exec": exec(her),
		"read": func() error { var n int; return conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks`).Scan(&n) },
		"transaction": func() error {
			tx, e := conn.BeginTx(ctx, nil)
			if e != nil {
				return e
			}
			return tx.Rollback()
		},
		"update all": func() error { _, e := every.UpdateAll(ctx, kv("title", "Ana's")); return e },
		"delete all": func() error { _, e := every.DeleteAll(ctx); return e },
	}
	noErr(t, ops["exec"]())
	for name, run := range ops {
		chk(t, name == "exec" || run() == nil, "%s while ana is here", name)
	}
	b.sync()
	b.enter(ben)
	his := b.add("tasks", "title", "Ben's")
	ops["exec"] = exec(b.id())
	for name, run := range ops {
		chk(t, errors.Is(run(), errLeft), "%s in ben's copy", name)
	}
	wantRows(t, b.copy, "tasks", "title", sm(his, "Ben's"))
}

func TestSecurity_AHandOverWaitsForSQLThatRuns(t *testing.T) {
	t.Parallel()
	keep := make(chan context.Context, 1)
	_, b := anaAndBen(t, later(keep))
	d, ctx, s := b.copy.b.device, b.later(keep), b.copy.b.device.now()
	leave := try(d.stillOf(s)(ctx, false))(t)
	b.signIn(ben)
	synced := make(chan error, 1)
	go func() { synced <- d.sync(t.Context()) }()
	b.untilShut()
	chk(t, d.now().User.ID == s.User.ID, "changed hands during SQL")
	waiting := make(chan error, 1)
	go func() { _, e := b.copy.db.ExecContext(ctx, addTask, testID(2), s.User.ID, "Ana's"); waiting <- e }()
	time.Sleep(50 * time.Millisecond)
	leave()
	noErr(t, <-synced)
	chk(t, errors.Is(<-waiting, errLeft), "waiting SQL want errLeft")
	wantRows(t, b.copy, "tasks", "title", sm())
	b.wantPageOf(ben)
}

func TestAnOpenTransactionEndsBeforeAHandOver(t *testing.T) {
	t.Parallel()
	keep := make(chan context.Context, 1)
	_, b := anaAndBen(t, later(keep))
	d, ctx, another, her := b.copy.b.device, b.later(keep), b.later(keep), b.id()
	b.signIn(ben)
	var open [2]*sql.Tx
	for i, begin := range []context.Context{ctx, t.Context()} {
		tx := try(b.copy.db.BeginTx(begin, &sql.TxOptions{ReadOnly: true}))(t)
		defer tx.Rollback()
		open[i] = tx
	}
	start, synced := time.Now(), make(chan error, 1)
	go func() { synced <- b.syncErr() }()
	b.untilShutTo(&d.sqlGate)
	var n int
	chk(t, errors.Is(open[1].QueryRowContext(another, `SELECT 1`).Scan(&n), context.DeadlineExceeded) && time.Since(start) <= gateGrace, "late tx")
	noErr(t, open[1].Rollback())
	_, err := open[0].ExecContext(ctx, addTask, testID(3), her, "Ana's")
	chk(t, err == nil, "open tx exec: %v", err)
	chk(t, b.copy.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks`).Scan(&n) == nil, "read beside open tx")
	chk(t, open[0].Commit() == nil, "commit open tx")
	chk(t, errors.Is(<-synced, errOther) && time.Since(start) <= gateGrace, "sync want errOther")
	wantRows(t, b.copy, "tasks", "title", sm(testID(3), "Ana's"))
}

func TestSecurity_AnAbandonedSavepointShowsNothingToTheNextPerson(t *testing.T) {
	t.Parallel()
	keep := make(chan context.Context, 1)
	_, b, _ := openAnaAndBenWithDB(t, later(keep), "?_pragma=journal_mode(WAL)")
	b.addSync("tasks", "title", "Ana's")
	ctx := b.later(keep)
	c := try(b.copy.db.Conn(ctx))(t)
	defer c.Close()
	for _, text := range []string{"SAVEPOINT s", "SELECT COUNT(*) FROM tasks"} {
		_, e := c.ExecContext(ctx, text)
		noErr(t, e)
	}
	b.signIn(ben)
	synced := make(chan error, 1)
	go func() { synced <- b.syncErr() }()
	b.untilShutTo(&b.copy.b.device.sqlGate)
	time.Sleep(50 * time.Millisecond)
	chk(t, b.copy.b.device.now().User.Email == ana, "copy changed hands during savepoint")
	noErr(t, c.Close())
	noErr(t, <-synced)
	wantRows(t, b.copy, "tasks", "title", sm())
	b.visit()
	his := b.addSync("tasks", "title", "Ben's")
	wantRows(t, b.copy, "tasks", "title", sm(his, "Ben's"))
}

func TestSecurity_ACopyThatCannotBeSavedIsNobodysPage(t *testing.T) {
	t.Parallel()
	_, b, _ := openAnaAndBenWithDB(t, variant{}, "?_pragma=busy_timeout(50)")
	b.addSync("tasks", "title", "Ana's")
	b.signInUnheard(ben)
	letGo := holdDatabase(t, b.copy.db)
	for range 2 {
		req(t, b.syncErr() != nil, "copy was saved while locked")
	}
	letGo()
	noErr(t, b.copy.b.device.change(t.Context(), func(*session) {}))
	chk(t, b.copy.b.device.now().Unsure, "copy still sure")
	b.sync()
	b.wantPageOf(ben)
}

func TestAHandOverGivesUpOnAConnection(t *testing.T) {
	_, b := pAnaBen(t)
	b.copy.db.SetMaxOpenConns(1)
	c, err := b.copy.db.Conn(t.Context())
	noErr(t, err)
	defer c.Close()
	start := time.Now()
	err = b.copy.b.device.inPeace(t.Context(), func(context.Context, *sql.Tx) error { return nil })
	chk(t, errors.Is(err, context.DeadlineExceeded) && time.Since(start) <= 2*gateLimit, "%v after %v", err, time.Since(start))
}

func TestSecurity_ARowOfSomebodyElseIsNotSent(t *testing.T) {
	s, b := pAnaBen(t)
	her := b.id()
	b.enter(ben)
	b.copy.exec(t, addTask, testID(1), her, "Ana's")
	b.addSync("tasks", "title", "Ben's")
	for name, h := range map[string]*half{"server": s, "copy": b.copy} {
		var got string
		err := h.db.QueryRowContext(t.Context(), `SELECT group_concat(title) FROM tasks`).Scan(&got)
		chk(t, err == nil && got == "Ben's", "%s=%q err=%v", name, got, err)
	}
	b.wantUnsent(0, 0)
}

func TestAnEditOfARowOnlyToReadIsRefused(t *testing.T) {
	t.Parallel()
	v := variant{names: []string{"notes"}, more: func(app *framework.App, _ bool) {
		app.Entity("notes", framework.EntityConfig{
			Scope:  &entity.ScopeConfig{OwnerField: "user_id", CrossOwnerRead: "tags:read"},
			Fields: []schema.Field{{Name: "user_id", Type: schema.String}, {Name: "title", Type: schema.String}},
		})
	}}
	s := startServer(t, sqliteDB(t), v)
	register(t, s, ana, "reader")
	s.exec(t, `INSERT INTO notes (id, user_id, title) VALUES ($1, 'ben', $2)`, testID(1), "Ben's")
	b := signedIn(t, s, ana, v)
	b.copy.exec(t, `UPDATE notes SET title = 'Mine'`)
	b.sync()
	b.refusedList()
}

func TestSecurity_ARowOfAnotherTenantIsNotSent(t *testing.T) {
	t.Parallel()
	v, _ := inTenant("acme", &entity.ScopeConfig{MultiTenant: true})
	s, b := anaOn(t, v)
	for n, ten := range []string{"acme", "", "globex"} {
		b.copy.exec(t, `INSERT INTO notes (id, tenant_id, text) VALUES ($1, $2, 'of ' || $2)`, testID(n), ten)
	}
	b.sync()
	var got string
	err := s.db.QueryRowContext(t.Context(), `SELECT group_concat(text) FROM (SELECT text FROM notes ORDER BY text)`).Scan(&got)
	chk(t, err == nil && got == "of ,of acme", "server=%q err=%v", got, err)
}

func TestSecurity_AHandlerThatHandsOverWritesNothingMore(t *testing.T) {
	t.Parallel()
	var b *browser
	var beside, after error
	done := make(chan struct{})
	_, b = anaAndBen(t, inCopy(func(ctx context.Context) {
		defer close(done)
		her, conn := b.id(), b.copy.db
		ctx = context.WithoutCancel(ctx)
		add := func(n int) error { _, e := conn.ExecContext(ctx, addTask, testID(n), her, "Ana's"); return e }
		leave, err := b.copy.b.device.stillOf(b.copy.b.device.now())(ctx, false)
		if err != nil {
			t.Error(err)
			return
		}
		written := make(chan struct{})
		go func() {
			defer close(written)
			b.untilShutTo(&b.copy.b.device.sqlGate)
			time.AfterFunc(50*time.Millisecond, leave)
			beside = add(1)
		}()
		chk(t, b.copy.b.Sync(ctx) == nil, "sync in handler failed")
		after = add(2)
		<-written
	}))
	b.signInUnheard(ben)
	b.do(work)
	<-done
	chk(t, errors.Is(beside, errLeft) && errors.Is(after, errLeft), "beside=%v after=%v", beside, after)
	wantRows(t, b.copy, "tasks", "title", sm())
	b.wantPageOf(ben)
}

type saveIn func(ctx context.Context, conn *sql.DB, her string) error

func aStatement(ctx context.Context, conn *sql.DB, her string) error {
	_, err := conn.ExecContext(ctx, addTask, testID(1), her, "Ana's")
	return err
}

func aTransaction(ctx context.Context, conn *sql.DB, her string) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, addTask, testID(1), her, "Ana's"); err != nil {
		return err
	}
	return tx.Commit()
}

func TestSecurity_SQLThatWaitsForTheDatabaseIsWaitedFor(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		lock string
		save saveIn
	}{
		"a statement":            {"immediate", aStatement},
		"a deferred transaction": {"deferred", aTransaction},
	} {
		pRun(t, name, func(t *testing.T) {
			var b *browser
			done := make(chan error, 1)
			v := inCopy(func(ctx context.Context) {
				her, conn := b.id(), b.copy.db
				ctx = context.WithoutCancel(ctx)
				go func() { done <- tc.save(ctx, conn, her) }()
				time.Sleep(50 * time.Millisecond)
			})
			var conn *sql.DB
			_, b, conn = openAnaAndBenWithDB(t, v, "?_txlock="+tc.lock)
			b.signInUnheard(ben)
			letGo := holdDatabase(t, conn)
			b.do(work)
			time.Sleep(300 * time.Millisecond)
			letGo()
			synced := b.syncErr()
			chk(t, <-done == nil, "work failed")
			chk(t, errors.Is(synced, errOther), "sync=%v want errOther", synced)
			wantRows(t, b.copy, "tasks", "title", sm(testID(1), "Ana's"))
			u := b.copy.b.device.now().User
			chk(t, u != nil && u.Email == ana, "owner=%v", u)
		})
	}
}

func TestASyncDoesNotWaitForItself(t *testing.T) {
	t.Parallel()
	keep := make(chan context.Context, 1)
	_, b := anaAndBen(t, later(keep))
	ctx := b.later(keep)
	b.signIn(ben)
	start := time.Now()
	chk(t, b.copy.b.Sync(ctx) == nil && time.Since(start) <= gateGrace, "sync after %v", time.Since(start))
	b.wantPageOf(ben)
}

func TestAHandOverOverOneConnection(t *testing.T) {
	t.Parallel()
	keep := make(chan context.Context, 1)
	_, b := anaAndBen(t, later(keep))
	b.copy.db.SetMaxOpenConns(1)
	d, ctx, her := b.copy.b.device, b.later(keep), b.id()
	handOver := func(during func(), wantAdd, wantSync error) {
		t.Helper()
		b.signIn(ben)
		synced, start := make(chan error, 1), time.Now()
		go func() { synced <- d.sync(t.Context()) }()
		b.untilShut()
		added := make(chan error, 1)
		go func() { _, e := b.copy.db.ExecContext(ctx, addTask, testID(1), her, "Ana's"); added <- e }()
		time.Sleep(50 * time.Millisecond)
		during()
		chk(t, errors.Is(<-added, wantAdd), "add want %v", wantAdd)
		chk(t, errors.Is(<-synced, wantSync) && time.Since(start) <= gateLimit, "sync want %v", wantSync)
	}
	_, leave, err := d.gate.enter(t.Context())
	noErr(t, err)
	handOver(leave, nil, errOther)
	b.inSync(ana)
	leave, err = d.stillOf(d.now())(ctx, false)
	noErr(t, err)
	handOver(leave, errLeft, nil)
	b.wantPageOf(ben)
}

func TestSecurity_TheCopysSessionIsItsPersons(t *testing.T) {
	_, b := pAna(t)
	d := b.copy.b.device
	was, store := d.now(), copySessions{d: d}
	live, leave, err := d.gate.enter(t.Context())
	noErr(t, err)
	get := func(what string, ctx context.Context, token string, want error) {
		t.Helper()
		got, e := store.Get(ctx, token)
		chk(t, errors.Is(e, want) && (want != nil || got != nil && got.UserID == was.User.ID && got.ExpiresAt.After(time.Now())), "%s: %+v %v want %v", what, got, e, want)
	}
	get("its token", t.Context(), d.token+was.Copy, nil)
	get("no secret", t.Context(), was.Copy, auth.ErrSessionNotFound)
	get("old copy", t.Context(), d.token+"before", auth.ErrSessionNotFound)
	get("no copy", t.Context(), d.token, auth.ErrSessionNotFound)
	unsure := was
	unsure.Unsure = true
	d.session.Store(&unsure)
	get("unsure", t.Context(), d.token+was.Copy, errUnsure)
	get("in request", live, d.token+was.Copy, nil)
	leave()
	get("after request", live, d.token+was.Copy, errUnsure)
	nobody := session{Copy: was.Copy, Ready: true}
	d.session.Store(&nobody)
	get("nobody", t.Context(), d.token+was.Copy, auth.ErrSessionNotFound)
	d.session.Store(&was)
	for id, want := range map[string]bool{was.User.ID: true, "ben": false, "": false} {
		u, _ := (copyUsers{auth.NewEntityUserStore(b.copy.db, "auth_users"), d}).FindByID(t.Context(), id)
		chk(t, (u != nil) == want, "user %q=%+v", id, u)
	}
	r := note.request(t, "")
	r.AddCookie(&http.Cookie{Name: "session_id", Value: "planted"})
	r.AddCookie(&http.Cookie{Name: "other", Value: "kept"})
	r = d.asPerson(r, was)
	first, _ := r.Cookie("session_id")
	other, err := r.Cookie("other")
	chk(t, first != nil && first.Value == d.token+was.Copy && err == nil && other.Value == "kept", "cookies=%q", r.Header["Cookie"])
}

func TestSecurity_AContextIsOfOnePersonInOneTenant(t *testing.T) {
	t.Parallel()
	of := func(id, ten string) session { return session{User: &person{ID: id}, Tenant: ten, Ready: true} }
	was := of("ana", "one")
	unsure := was
	unsure.Unsure = true
	d := &device{}
	was.User.Factor = factorPassed
	d.session.Store(&was)
	for id, want := range map[string]bool{"ana": true, "ben": false, "": false} {
		f, err := (copyFactors{d: d}).GetTwoFA(t.Context(), id)
		chk(t, err == nil && (f != nil) == want, "2FA %q: %+v %v", id, f, err)
	}
	ctx := d.asPerson(note.request(t, ""), was).Context()
	for name, c := range map[string]struct {
		now                  session
		wantStream, wantSQLs bool
	}{
		"the same":       {was, true, true},
		"unsure":         {unsure, false, true},
		"another person": {of("ben", "one"), false, false},
		"another tenant": {of("ana", "two"), false, false},
		"nobody":         {session{Ready: true}, false, false},
	} {
		d.session.Store(&c.now)
		_, ok := handler.RecheckPrincipal(ctx)
		chk(t, ok == c.wantStream, "%s: stream=%v", name, ok)
		leave, err := d.stillOf(was)(ctx, false)
		chk(t, (err == nil) == c.wantSQLs, "%s: SQL=%v", name, err)
		if err == nil {
			leave()
		}
		req(t, len(d.sqlGate.visits) == 0, "%s: leaked sqlGate visit", name)
	}
}

// --- CSRF, tokens, credentials, 2FA, custom auth ---

func TestSecurity_TheCopyChecksTheTokenOfItsPages(t *testing.T) {
	_, b := pAna(t)
	page, server := b.page, b.serverToken()
	forged := note
	forged.csrf = "m1.AAAA"
	b.wantAnswer("another token", forged, http.StatusForbidden, "", false)
	b.tokens.Delete(page)
	b.wantAnswer("no token", note, http.StatusForbidden, "", false)
	b.visit()
	b.wantAnswer("the page's token", note, http.StatusOK, ana, false)
	b.wantAnswer("a form", note.asForm(), http.StatusOK, ana, false)
	b.visit()
	a := b.do(ask{method: "POST", path: "/note", fetch: true, page: "a page of the server", csrf: server})
	chk(t, a.status == http.StatusOK && a.fromNetwork, "server page: %d %s", a.status, a.body)
}

func TestAPageOfTheCopyPostsToTheServer(t *testing.T) {
	s, b := pAna(t)
	online := ask{method: "POST", path: "/online", fetch: true}
	b.wantAnswer("a script", online, http.StatusOK, ana, true)
	put := online
	put.method = "PUT"
	b.wantAnswer("another method", put, http.StatusOK, ana, true)
	b.wantAnswer("a form", online.asForm(), http.StatusOK, ana, true)
	b.visit()
	b.tokens.Store(b.page, b.serverToken())
	delete(b.jar.shared, auth.CSRFCookieName)
	b.wantAnswer("expired server token", online, http.StatusOK, ana, true)
	b.visit()
	forged := online.asForm()
	forged.crossSite = true
	b.wantAnswer("cross-site form", forged, http.StatusForbidden, "", true)
	b.visit()
	token, _ := b.tokens.Load(b.page)
	forged.form.Set("_csrf", token.(string))
	b.wantAnswer("cross-site form with token", forged, http.StatusForbidden, "", true)
	b.visit()
	unsigned := online
	unsigned.page = "a page of the server"
	b.wantAnswer("server page no token", unsigned, http.StatusForbidden, "", true)
	unsigned.csrf = token.(string)
	b.visit()
	b.wantAnswer("server page with copy token", unsigned, http.StatusForbidden, "", true)
	for what, tok := range map[string]string{"no token": "", "another token": "m1.AAAA"} {
		b.visit()
		b.tokens.Store(b.page, tok)
		b.wantAnswer("script "+what, online, http.StatusForbidden, "", true)
		b.wantAnswer("form "+what, online.asForm(), http.StatusForbidden, "", true)
	}
	b.visit()
	register(t, s, ben)
	b.signInUnheard(ben)
	b.wantAnswer("ana's page with ben", online, http.StatusForbidden, "", true)
	delete(b.jar.server, "session_id")
	b.wantAnswer("ana's page nobody", online, http.StatusOK, "nobody", true)
}

func TestSecurity_ACopyThatChecksNothingGivesNoTokenAway(t *testing.T) {
	s := pServer(t)
	register(t, s, ana)
	for name, csrf := range map[string]func() middleware.Middleware{
		"no check": func() middleware.Middleware { return func(next http.Handler) http.Handler { return next } },
		"all of it skipped": func() middleware.Middleware {
			return auth.CSRF(func(c *middleware.CSRFConfig) { c.Skip = func(*http.Request) bool { return true } })
		},
	} {
		b := signedIn(t, s, ana, variant{csrf: csrf})
		b.wantAnswer(name+", copy", note, http.StatusOK, ana, false)
		b.wantAnswer(name+", server", ask{method: "POST", path: "/online", fetch: true}, http.StatusForbidden, "", true)
	}
}

func TestSecurity_APageOfTheCopyPostsToItsTenant(t *testing.T) {
	t.Parallel()
	v, current := inTenant("acme", &entity.ScopeConfig{MultiTenant: true})
	_, b := anaOn(t, v)
	online := ask{method: "POST", path: "/online", fetch: true}
	b.wantAnswer("in its tenant", online, http.StatusOK, ana, true)
	current.Store(new("globex"))
	b.wantAnswer("in another", online, http.StatusForbidden, "", true)
}

func TestAPageOfTheCopyPostsAgainBehindASignInWall(t *testing.T) {
	_, b := pAna(t, variant{more: func(app *framework.App, browser bool) {
		if browser {
			app.Use(func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if auth.GetCurrentUser(r.Context()) == nil {
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					next.ServeHTTP(w, r)
				})
			})
		}
	}})
	for _, what := range []string{"once", "again"} {
		b.wantAnswer(what, ask{method: "POST", path: "/online", fetch: true}, http.StatusOK, ana, true)
	}
}

func TestALargeFormOfTheServerGoesThere(t *testing.T) {
	_, b := pAna(t, variant{csrf: func() middleware.Middleware {
		return auth.CSRF(func(c *middleware.CSRFConfig) { c.MaxFormBytes = 4 << 20 })
	}})
	form := note.asForm()
	form.form.Set("a", strings.Repeat("x", 2<<20))
	b.wantAnswer("copy form", form, http.StatusOK, ana, false)
	b.tokens.Store(b.page, b.serverToken())
	b.wantAnswer("server form", form, http.StatusOK, ana, true)
}

func TestAPageOfTheCopyCanHoldTheServersToken(t *testing.T) {
	_, b := pAna(t)
	own, _ := b.tokens.Load(b.page)
	b.tokens.Store(b.page, b.serverToken())
	b.wantAnswer("script", note, http.StatusOK, ana, false)
	b.add("tasks", "title", "Milk")
	b.wantAnswer("server form", note.asForm(), http.StatusOK, ana, true)
	for _, a := range []ask{note, note.asForm()} {
		delete(b.jar.shared, "auth_csrf")
		b.visit()
		b.tokens.Store(b.page, b.serverToken())
		b.wantAnswer("new server token", a, http.StatusOK, ana, !a.fetch)
	}
	b.visit()
	b.tokens.Store(b.page, b.serverToken())
	calls := b.net.calls.Load()
	b.wantAnswer("known token", note, http.StatusOK, ana, false)
	b.tokens.Store(b.page, "m1.AAAA")
	b.wantAnswer("unknown token", note, http.StatusForbidden, "", false)
	chk(t, b.net.calls.Load()-calls == 0, "asked server %d times", b.net.calls.Load()-calls)
	b.visit()
	b.offline()
	b.visit()
	now, _ := b.tokens.Load(b.page)
	chk(t, now != own, "token not masked")
	b.wantAnswer("copy form", note.asForm(), http.StatusOK, ana, false)
	b.online()
	b.visit()
	b.tokens.Store(b.page, b.serverToken())
	delete(b.jar.shared, auth.BrowserCSRFPrefix+auth.CSRFCookieName)
	b.wantAnswer("no copy cookie", note, http.StatusForbidden, "", false)
}

func TestTheServersTokenLeavesTheBody(t *testing.T) {
	_, b := pAna(t, variant{more: func(app *framework.App, _ bool) {
		app.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				chk(t, err == nil, "read body: %v", err)
				r = r.Clone(r.Context())
				r.Body = io.NopCloser(bytes.NewReader(body))
				next.ServeHTTP(w, r)
			})
		})
	}})
	id := b.add("tasks", "title", "Milk")
	b.tokens.Store(b.page, b.serverToken())
	b.mod("tasks", id, "title", "Tea")
	_, row := b.api("GET", "/tasks/"+id, nil)
	chk(t, row["title"] == "Tea", "task=%v", row)
}

func TestSecurity_AnotherCredentialGoesToTheServer(t *testing.T) {
	_, b := pAna(t)
	for header, server := range map[string]bool{
		"Authorization=Bearer x": true, "X-API-Key=x": true, "X-Gofastr-Embed=x": true, "Authorization=Basic x": false,
	} {
		a := b.do(ask{path: "/tasks", fetch: true, header: header})
		chk(t, a.fromNetwork == server, "%s: %d net=%v", header, a.status, a.fromNetwork)
	}
}

func TestTheSecondFactorCountsInTheCopy(t *testing.T) {
	s, b := pAna(t)
	vault := ask{path: "/vault", fetch: true}
	b.wantAnswer("no factor", vault, http.StatusOK, ana, false)
	noErr(t, s.factors.SetTwoFA(t.Context(), b.id(), &auth.TwoFAState{Enabled: true, Verified: true}))
	b.sync()
	b.wantAnswer("unverified factor", vault, http.StatusForbidden, "", false)
	noErr(t, s.mgr.SessionStore().(auth.SessionTwoFAMarker).MarkTwoFactorVerified(t.Context(), b.jar.server["session_id"]))
	b.sync()
	b.offline()
	b.wantAnswer("verified factor", vault, http.StatusOK, ana, false)
}

func TestAnAppThatSignsPeopleInItself(t *testing.T) {
	t.Parallel()
	v := variant{
		session: func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if c, err := r.Cookie("session_id"); err == nil {
					r = r.WithContext(handler.SetUser(r.Context(), &auth.BasicUser{ID: c.Value, Email: c.Value}))
				}
				next.ServeHTTP(w, r)
			})
		},
		signIn: func(cfg *Config, _ bool) { cfg.Auth, cfg.Online = nil, []string{"/enter"} },
		more: func(app *framework.App, _ bool) {
			app.Router().Post("/enter", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.SetCookie(w, &http.Cookie{Name: "session_id", Value: r.FormValue("as"), HttpOnly: true, Path: "/"})
			}))
		},
	}
	s := startServer(t, sqliteDB(t), v)
	b := openBrowserWith(t, s, sqliteDB(t), v)
	enter := func(who string) {
		t.Helper()
		b.home()
		a := b.do(ask{method: "POST", path: "/enter", form: url.Values{"as": {who}}, fetch: true})
		req(t, a.status == http.StatusOK && a.fromNetwork, "%s enter: %d net=%v", who, a.status, a.fromNetwork)
		b.sync()
	}
	enter(ana)
	b.offline()
	b.wantPageOf(ana)
	b.wantAnswer("copy handler", note, http.StatusOK, ana, false)
	id := b.add("tasks", "title", "Ana's")
	b.onSync()
	wantRows(t, s, "tasks", "user_id", sm(id, ana))
	enter("ben")
	b.wantPageOf("ben")
	wantRows(t, b.copy, "tasks", "title", sm())
}

func TestSecurity_TheCopyIsNotToldOfNoFactorWhenNobodyKnows(t *testing.T) {
	t.Parallel()
	store := &breaking{}
	_, b := anaOn(t, variant{signIn: func(cfg *Config, browser bool) {
		p, err := auth.PluginAs[*auth.TwoFAPlugin](cfg.Auth, "twofa")
		if err != nil {
			t.Error(err)
		} else if !browser {
			store.TwoFAStore = auth.NewMemoryTwoFAStore()
			p.SetStore(store)
		}
	}})
	noErr(t, store.SetTwoFA(t.Context(), b.id(), &auth.TwoFAState{Enabled: true, Verified: true}))
	b.sync()
	store.down.Store(true)
	err := b.syncErr()
	chk(t, err != nil && strings.Contains(err.Error(), "500"), "sync: %v", err)
	b.offline()
	b.wantAnswer("factor unknown", ask{path: "/vault", fetch: true}, http.StatusForbidden, "", false)
}

func TestTheAuthRoutesAreWhereConfigAuthHasThem(t *testing.T) {
	_, b := pAna(t, variant{base: "/account"})
	a := b.do(ask{method: "POST", path: "/account/register", fetch: true, json: sm("email", "new@example.com", "password", password)})
	chk(t, a.status < 300 && a.fromNetwork, "register: %d net=%v", a.status, a.fromNetwork)
	b.enter(ana)
	out := logout
	out.path = "/account/logout"
	res := b.do(out)
	chk(t, res.status == http.StatusSeeOther && !res.fromNetwork, "logout: %d net=%v", res.status, res.fromNetwork)
	chk(t, b.copy.b.device.now().User == nil, "user still set")
	chk(t, strings.Contains(b.land("/").body, "signed in as nobody"), "page after logout")
	own := New(Config{Entities: []string{"tasks"}, SignInPath: "/in", ChangesPath: "/changes", SignOutPath: "/out", Auth: auth.New(auth.AuthConfig{BasePath: "/account"})})
	chk(t, own.cfg.SignOutPath == "/out", "SignOutPath=%s", own.cfg.SignOutPath)
}

func TestConfigAuthIsNotForgotten(t *testing.T) {
	t.Parallel()
	for name, wrong := range map[string]*auth.AuthManager{"left out": nil, "another": auth.New(auth.AuthConfig{DevMode: true})} {
		t.Run(name, func(t *testing.T) {
			s := pServer(t, variant{signIn: func(cfg *Config, _ bool) { cfg.Auth = wrong }})
			register(t, s, ana)
			b := openBrowser(t, s)
			b.signIn(ana)
			err := b.syncErr()
			chk(t, err != nil && strings.Contains(err.Error(), "500"), "sync: %v", err)
			a := b.home()
			chk(t, a.fromNetwork && strings.Contains(a.body, "signed in as "+ana), "page: %d net=%v", a.status, a.fromNetwork)
		})
	}
}

// --- Whose copy, doubts, dead connections, races ---

func TestARowSavedWithoutAChangeStays(t *testing.T) {
	t.Parallel()
	for name, scope := range map[string]*entity.ScopeConfig{"of a tenant": {MultiTenant: true}, "with a hidden owner": {OwnerField: "author"}} {
		pRun(t, name, func(t *testing.T) {
			v, _ := inTenant("acme", scope)
			_, b := anaOn(t, v)
			id := b.addSync("notes", "text", "one")
			b.modSync("notes", id, "text", "one")
			st, row := b.api("GET", "/notes/"+id, nil)
			chk(t, st == http.StatusOK, "row gone: %d %v", st, row)
		})
	}
}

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
		a := try(b)
		chk(t, a.status >= 400 && !a.fromNetwork, "%s offline: %d net=%v", name, a.status, a.fromNetwork)
		p := b.home()
		chk(t, p.status == http.StatusOK && strings.Contains(p.body, "signed in as "+ana), "%s copy closed: %d", name, p.status)
		b.online()
		chk(t, try(b).fromNetwork, "%s online not forwarded", name)
	}
}

func TestSecurity_ALinkToTheSignOutKeepsTheCopy(t *testing.T) {
	t.Parallel()
	for name, follow := range map[string]func(b *browser){
		"another site's":                func(b *browser) { b.do(ask{path: "/auth/logout", crossSite: true}) },
		"one that never got there":      func(b *browser) { b.offline(); b.do(ask{path: "/auth/logout"}); b.online() },
		"a sign-out that never got out": func(b *browser) { neverSignedOut(b) },
	} {
		t.Run(name, func(t *testing.T) {
			s, b := pAna(t)
			id := b.addSync("tasks", "title", "Milk")
			follow(b)
			s.exec(t, `DELETE FROM auth_sessions`)
			_ = b.syncErr()
			b.visit()
			wantRows(t, b.copy, "tasks", "title", sm(id, "Milk"))
		})
	}
}

func TestSecurity_UnreadSessionsAreNotNobody(t *testing.T) {
	t.Parallel()
	t.Run("a sign-out goes on waiting", func(t *testing.T) {
		s, b := pAna(t)
		b.offDo(logout)
		b.online()
		mend := breakSessions(t, s)
		contains(t, b.home().body, "You are signed out")
		mend()
		b.wantPageOf("nobody")
	})
	t.Run("nobody sees the copy of the one before", func(t *testing.T) {
		s, b := pAnaBen(t)
		b.signIn(ben)
		mend := breakSessions(t, s)
		contains(t, b.home().body, "Who is signed in is not known")
		mend()
		b.wantPageOf(ben)
	})
	t.Run("a sync is no sign-out", func(t *testing.T) {
		s, b := pAna(t)
		mend := breakSessions(t, s)
		st, _, body := b.raw(syncRequest{User: b.id(), Have: map[string]held{}})
		chk(t, st == http.StatusServiceUnavailable, "sync: %d %s", st, body)
		_ = b.syncErr()
		mend()
		chk(t, !b.copy.b.device.now().Expired, "ana counted as signed out")
	})
}

func TestSecurity_NothingIsSavedForAnotherTenant(t *testing.T) {
	t.Parallel()
	v, current := inTenant("acme", &entity.ScopeConfig{MultiTenant: true})
	_, b := anaOn(t, v)
	ch, err := b.copy.app.CrudHandler("notes")
	noErr(t, err)
	acme := tenant.SetTenantID(handler.SetUser(t.Context(), b.copy.b.device.now().User), "acme")
	_, err = ch.CreateOne(acme, kv("text", "while she is there"))
	noErr(t, err)
	b.sync()
	current.Store(new("globex"))
	b.do(ask{method: "POST", path: "/auth/switch", fetch: true})
	b.sync()
	_, err = ch.CreateOne(acme, kv("text", "too late"))
	chk(t, err != nil, "saved in tenant %q", b.copy.b.device.now().Tenant)
}

func TestTwoSignOutsAreOfOnePerson(t *testing.T) {
	_, b := pAnaBen(t)
	b.offline()
	d := b.copy.b.device
	d.asking <- struct{}{}
	var both sync.WaitGroup
	for range 2 {
		both.Go(func() {
			d.serveSignOut(httptest.NewRecorder(), httptest.NewRequest("POST", "/auth/logout", strings.NewReader("discard=x")))
		})
	}
	time.Sleep(50 * time.Millisecond)
	<-d.asking
	both.Wait()
	now := d.now()
	chk(t, now.LogOut && now.LogOutID != "", "bad logout state: %+v", now)
	b.online()
	b.setCookies(ben)
	b.wantPageOf(ben)
}

func TestSyncInAHandlerEndsItWhenSomebodyElseIsHere(t *testing.T) {
	t.Parallel()
	var battery atomic.Pointer[Battery]
	after := make(chan error, 1)
	_, b := anaAndBen(t, slowly(func(r *http.Request) {
		_ = battery.Load().Sync(r.Context())
		after <- r.Context().Err()
	}))
	battery.Store(b.copy.b)
	b.offAdd("tasks", "title", "Milk")
	b.online()
	b.setCookies(ben)
	b.do(ask{path: "/?slow=1"})
	chk(t, <-after != nil, "handler continued")
	b.wantUnsent(1, 0)
}

func TestASignInAfterASignOutInDoubtStays(t *testing.T) {
	_, b := pAna(t)
	in := ask{method: "POST", path: "/auth/login", fetch: true, csrf: b.serverToken(), page: "a sign-in page in another tab", json: sm("email", ana, "password", password)}
	b.net.saw = func(res *http.Response) {
		if res.Request.URL.Path == "/auth/logout" {
			b.net.saw = nil
			b.offline()
		}
	}
	b.do(logout)
	chk(t, b.do(in).status == http.StatusServiceUnavailable, "offline sign-in")
	b.online()
	req(t, b.do(in).status == http.StatusOK, "online sign-in failed")
	b.wantPageOf(ana)
}

func TestAnAnswerToAnOldPageDeletesNoOtherChange(t *testing.T) {
	s, b := pAnaBen(t)
	b.offAdd("tasks", "title", "Milk")
	asked := b.mark()
	b.onSync()
	b.enter(ben)
	b.offAdd("tasks", "title", "Ben's")
	old := url.Values{"discard": {asked}}
	a := b.do(ask{method: "POST", path: "/auth/logout", form: old})
	chk(t, a.status == http.StatusConflict, "old logout: %d", a.status)
	contains(t, a.body, b.mark())
	b.wantUnsent(1, 0)
	b.online()
	b.signInHoldingBack(ana)
	b.home()
	f := b.do(ask{method: "POST", path: Path + "/forget", form: old})
	chk(t, f.status == http.StatusConflict, "old forget: %d", f.status)
	contains(t, f.body, b.mark())
	b.wantUnsent(1, 0)
	chk(t, len(s.rows(t, "tasks", "title")) == 1, "server tasks want 1")
}

func TestAnOldChangesPageDecidesNothingNew(t *testing.T) {
	_, b := pAna(t)
	lose := func(id string) (n int64) {
		t.Helper()
		noErr(t, b.copy.db.QueryRow(`INSERT INTO _localfirst_lost (entity, id, refusal, op) VALUES ('tasks', $1, '{}', '{}') RETURNING n`, id).Scan(&n))
		return n
	}
	first := lose("x")
	b.press("dismiss", "tasks", "x", first)
	lose("y")
	b.press("dismiss", "tasks", "x", first)
	b.wantUnsent(0, 1)
	id := b.offAdd("tasks", "title", "Milk")
	b.mod("tasks", id, "title", "Oat milk")
	b.copy.exec(t, `INSERT INTO _localfirst_refused (entity, id, seq, tries, refusal, op) SELECT entity, id, last, 0, '{}', '{}' FROM _localfirst_dirty`)
	b.wantUnsent(0, 2)
	b.press("retry", "tasks", id, 1)
	b.wantUnsent(0, 2)
	b.press("retry", "tasks", id, 2)
	b.wantUnsent(1, 1)
}

func TestSecurity_OnlyTheWorkerTellsHowARequestEnded(t *testing.T) {
	_, b := pAna(t)
	chk(t, b.do(ask{method: "POST", path: toldPath + "?id=x", crossSite: true, form: url.Values{}}).status == http.StatusForbidden, "cross-site told")
	b.offline()
	b.visit()
}

func TestNobodyWaitsLongForADeadConnection(t *testing.T) {
	t.Parallel()
	hangs := func() (variant, *atomic.Bool) {
		dead := &atomic.Bool{}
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
		do()
		chk(t, time.Since(start) <= 10*patience, "%s took %v", what, time.Since(start))
	}
	pRun(t, "a sign-out", func(t *testing.T) {
		v, dead := hangs()
		_, b := anaOn(t, v)
		b.addSync("tasks", "title", "Milk")
		d := b.copy.b.device
		d.patience = patience
		d.problem.Store(nil)
		dead.Store(true)
		go func() { _ = d.sync(context.Background()) }()
		time.Sleep(patience / 3)
		soon(t, "signing out", func() { d.serveSignOut(httptest.NewRecorder(), httptest.NewRequest("POST", "/auth/logout", nil)) })
		wantRows(t, b.copy, "tasks", "title", sm())
	})
	pRun(t, "a change undone", func(t *testing.T) {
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

func TestAFirstCopyIsNotPutOff(t *testing.T) {
	_, b := pAnaBen(t)
	b.signIn(ben)
	b.home()
	b.do(ask{method: "POST", path: Path + "/sync", fetch: true})
	chk(t, b.copy.b.device.now().Ready, "first copy put off")
}

func TestSecurity_AnotherSiteDecidesNothingWhileTheCopyIsBlocked(t *testing.T) {
	_, b := pAnaBen(t)
	b.offAdd("tasks", "title", "Milk")
	b.online()
	b.signIn(ben)
	req(t, b.home().status == http.StatusConflict, "want 409")
	for _, path := range []string{"/return", "/forget"} {
		b.do(ask{method: "POST", path: Path + path, form: url.Values{"discard": {b.mark()}}, crossSite: true})
	}
	b.wantUnsent(1, 0)
}

func TestOneRequestThatFailsSaysNothingOfAnother(t *testing.T) {
	_, b := pAna(t)
	d := b.copy.b.device
	for _, id := range []string{"login", "visit"} {
		noErr(t, d.note(t.Context(), func(s *session) { s.pass(id) }))
	}
	b.tell(toldPath+"?id=visit", false)
	chk(t, slices.Equal(d.now().Passed, []string{"login"}), "passed=%v", d.now().Passed)
}

func TestTheSessionInMemoryIsTheOneSaved(t *testing.T) {
	_, b := pAna(t)
	d := b.copy.b.device
	var second sync.WaitGroup
	turns := func(n int64) func(*session) { return func(s *session) { s.Turns = n } }
	noErr(t, d.saving(func() error {
		return d.app.InTx(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
			queue, _ := db.CommitQueueFromContext(ctx)
			queue.Add(func() {
				second.Go(func() { chk(t, d.change(t.Context(), turns(1002)) == nil, "second change") })
				time.Sleep(100 * time.Millisecond)
			})
			return d.save(ctx, tx, turns(1001))
		})
	}))
	second.Wait()
	chk(t, d.now().Turns == 1002, "turns=%d, want 1002", d.now().Turns)
}

func TestAFormAfterASignOutReachesTheServer(t *testing.T) {
	_, b := pAna(t)
	b.do(logout)
	a := b.do(ask{method: "POST", path: "/auth/login", form: url.Values{"email": {ana}}})
	chk(t, a.fromNetwork, "login form handled by copy: %d %q", a.status, a.location)
}

func TestADecisionDoesNotHoldUpAHandover(t *testing.T) {
	_, b := pAnaBen(t)
	b.setCookies(ben)
	start := time.Now()
	b.press("undo", "tasks", "x", 1)
	chk(t, time.Since(start) <= gateGrace, "took %v", time.Since(start))
	u := b.copy.b.device.now().User
	chk(t, u != nil && u.Email == ben, "owner=%+v", u)
}

func TestAnOpenStreamDoesNotHoldUpASignOut(t *testing.T) {
	_, b := pAna(t)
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
	reopen := try(d.gate.shut(short, time.Minute, time.Minute))(t)
	reopen()
}

func TestKeepWriterDropsWhatWouldEmptyTheBrowserCopy(t *testing.T) {
	for name, tc := range map[string]struct {
		sent       []string
		write      func(*keepWriter)
		want, body string
	}{
		"storage beside cookies, on Write": {[]string{`"storage", "cookies"`}, func(w *keepWriter) { _, _ = w.Write([]byte("ok")) }, `"cookies"`, "ok"},
		"everything, on ReadFrom":          {[]string{`"*"`}, func(w *keepWriter) { _, _ = w.ReadFrom(strings.NewReader("copied")) }, "", "copied"},
		"two header lines, on WriteHeader": {[]string{`"cache"`, `"executionContexts"`}, func(w *keepWriter) { w.WriteHeader(http.StatusAccepted) }, `"cache"`, ""},
	} {
		rec := httptest.NewRecorder()
		for _, v := range tc.sent {
			rec.Header().Add("Clear-Site-Data", v)
		}
		w := &keepWriter{ResponseWriter: rec}
		tc.write(w)
		if got := rec.Header().Get("Clear-Site-Data"); got != tc.want || rec.Body.String() != tc.body || w.Unwrap() != http.ResponseWriter(rec) {
			t.Errorf("%s: Clear-Site-Data %q with body %q, want %q with %q", name, got, rec.Body.String(), tc.want, tc.body)
		}
	}
}

func TestRefusalsAndTheUnreadWriterSayWhatTheyAre(t *testing.T) {
	for want, err := range map[string]error{
		"localfirst: unknown field colour":                                                                   unknownField("colour"),
		"localfirst: 3 changes are only in this browser":                                                     &unsentError{count: 3},
		"localfirst: you can read more than 500 rows of {{entity}}, which is more than a browser copy holds": &tooMuch{reasonTooManyRows, 500},
	} {
		if err.Error() != want {
			t.Errorf("Error() = %q, want %q", err.Error(), want)
		}
	}
	u := unread{http.Header{}}
	u.WriteHeader(http.StatusInternalServerError)
	u.Header().Set("X-Seen", "yes")
	if n, err := u.Write([]byte("abc")); n != 3 || err != nil || u.header.Get("X-Seen") != "yes" {
		t.Errorf("unread.Write = %d, %v with header %v", n, err, u.header)
	}
	if New(Config{Entities: []string{"tasks"}, SignInPath: "/in", ChangesPath: "/changes", SignOutPath: "/out"}).InBrowser() {
		t.Error("a test process reported itself as the copy in a browser")
	}
}
