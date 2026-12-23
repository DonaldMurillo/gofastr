package localfirst

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

const ana = "ana@example.com"

var note = ask{method: "POST", path: "/note", fetch: true}

func (b *browser) wantAnswer(what string, a ask, status int, body string, fromNetwork bool) {
	b.t.Helper()
	got := b.do(a)
	if got.status != status || body != "" && got.body != body || got.fromNetwork != fromNetwork {
		b.t.Errorf("%s: %d %q, from the server %v; want %d %q, %v", what, got.status, got.body, got.fromNetwork, status, body, fromNetwork)
	}
}

// post is note or the like as a form of the open page, which navigates.
func (a ask) asForm() ask {
	a.fetch, a.form = false, url.Values{"a": {"1"}}
	return a
}

// The copy's own session and token are what lets a request in, as on a server.
func TestSecurity_TheCopyChecksTheTokenOfItsPages(t *testing.T) {
	t.Parallel()
	_, b := anaOn(t, variant{})
	page, server := b.page, b.serverToken()
	forged := note
	forged.csrf = "m1.AAAA"
	b.wantAnswer("another token", forged, http.StatusForbidden, "", false)
	b.tokens.Delete(page)
	b.wantAnswer("no token", note, http.StatusForbidden, "", false)
	b.visit()
	b.wantAnswer("the page's token", note, http.StatusOK, ana, false)
	b.wantAnswer("a form", note.asForm(), http.StatusOK, ana, false)

	// Each half keeps its own cookie, so neither makes the other's pages stale.
	b.visit()
	if a := b.do(ask{method: "POST", path: "/note", fetch: true, page: "a page of the server", csrf: server}); a.status != http.StatusOK || !a.fromNetwork {
		t.Errorf("a page the server drew before: %d %s", a.status, a.body)
	}
}

// A page of the copy has a token the server cannot check.
func TestAPageOfTheCopyPostsToTheServer(t *testing.T) {
	t.Parallel()
	s, b := anaOn(t, variant{})
	online := ask{method: "POST", path: "/online", fetch: true}
	b.wantAnswer("a script", online, http.StatusOK, ana, true)
	put := online
	put.method = "PUT"
	b.wantAnswer("another method", put, http.StatusOK, ana, true)
	b.wantAnswer("a form", online.asForm(), http.StatusOK, ana, true)
	b.visit()
	b.tokens.Store(b.page, b.serverToken())
	delete(b.jar.shared, auth.CSRFCookieName)
	b.wantAnswer("a script with a token of the server's that is over", online, http.StatusOK, ana, true)
	b.visit()

	forged := online.asForm()
	forged.crossSite = true
	b.wantAnswer("another site's form", forged, http.StatusForbidden, "", true)
	b.visit()
	token, _ := b.tokens.Load(b.page)
	forged.form.Set("_csrf", token.(string))
	b.wantAnswer("another site's form with the page's token", forged, http.StatusForbidden, "", true)
	b.visit()

	unsigned := online
	unsigned.page = "a page of the server"
	b.wantAnswer("a page of the server without its token", unsigned, http.StatusForbidden, "", true)
	unsigned.csrf = token.(string)
	b.visit()
	b.wantAnswer("a page the copy did not draw, with its token", unsigned, http.StatusForbidden, "", true)

	for what, token := range map[string]string{"no token": "", "another token": "m1.AAAA"} {
		b.visit()
		b.tokens.Store(b.page, token)
		b.wantAnswer("a script with "+what, online, http.StatusForbidden, "", true)
		b.wantAnswer("a form with "+what, online.asForm(), http.StatusForbidden, "", true)
	}
	b.visit()

	register(t, s, "ben@example.com")
	b.signInUnheard("ben@example.com")
	b.wantAnswer("ana's page, with ben signed in", online, http.StatusForbidden, "", true)
	delete(b.jar.server, "session_id")
	b.wantAnswer("ana's page, with nobody signed in", online, http.StatusOK, "nobody", true)
}

// The server's token is for requests the copy's own check let through, and
// there is none.
func TestSecurity_ACopyThatChecksNothingGivesNoTokenAway(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{})
	register(t, s, ana)
	for name, csrf := range map[string]func() middleware.Middleware{
		"no check": func() middleware.Middleware { return func(next http.Handler) http.Handler { return next } },
		"all of it skipped": func() middleware.Middleware {
			return auth.CSRF(func(c *middleware.CSRFConfig) { c.Skip = func(*http.Request) bool { return true } })
		},
	} {
		b := signedIn(t, s, ana, variant{csrf: csrf})
		b.wantAnswer(name+", in the copy", note, http.StatusOK, ana, false)
		b.wantAnswer(name+", on the server", ask{method: "POST", path: "/online", fetch: true}, http.StatusForbidden, "", true)
	}
}

// Ana's page of one tenant does not post to another one.
func TestSecurity_APageOfTheCopyPostsToItsTenant(t *testing.T) {
	t.Parallel()
	v, current := inTenant("acme", &entity.ScopeConfig{MultiTenant: true})
	_, b := anaOn(t, v)
	online := ask{method: "POST", path: "/online", fetch: true}
	b.wantAnswer("in its tenant", online, http.StatusOK, ana, true)
	current.Store(new("globex"))
	b.wantAnswer("in another", online, http.StatusForbidden, "", true)
}

// Some apps let nobody in who is not signed in, whatever they ask for. What a
// post did to the session is not known before the server is asked.
func TestAPageOfTheCopyPostsAgainBehindASignInWall(t *testing.T) {
	t.Parallel()
	_, b := anaOn(t, variant{more: func(app *framework.App, browser bool) {
		if !browser {
			return
		}
		app.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if auth.GetCurrentUser(r.Context()) == nil {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				next.ServeHTTP(w, r)
			})
		})
	}})
	for _, what := range []string{"once", "again"} {
		b.wantAnswer(what, ask{method: "POST", path: "/online", fetch: true}, http.StatusOK, ana, true)
	}
}

func TestALargeFormOfTheServerGoesThere(t *testing.T) {
	t.Parallel()
	_, b := anaOn(t, variant{csrf: func() middleware.Middleware {
		return auth.CSRF(func(c *middleware.CSRFConfig) { c.MaxFormBytes = 4 << 20 })
	}})
	form := note.asForm()
	form.form.Set("a", strings.Repeat("x", 2<<20))
	b.wantAnswer("the copy's form", form, http.StatusOK, ana, false)
	b.tokens.Store(b.page, b.serverToken())
	b.wantAnswer("the server's form", form, http.StatusOK, ana, true)
}

// The runtime puts the token of a page it fetched into the open one, and keeps
// it when it goes back to a page it has.
func TestAPageOfTheCopyCanHoldTheServersToken(t *testing.T) {
	t.Parallel()
	_, b := anaOn(t, variant{})
	own, _ := b.tokens.Load(b.page)
	b.tokens.Store(b.page, b.serverToken())
	b.wantAnswer("a script", note, http.StatusOK, ana, false)
	b.create("tasks", map[string]any{"title": "Milk"})
	b.wantAnswer("the server's form", note.asForm(), http.StatusOK, ana, true)

	// The server gives another token once its cookie is gone.
	for _, a := range []ask{note, note.asForm()} {
		delete(b.jar.shared, "auth_csrf")
		b.visit()
		b.tokens.Store(b.page, b.serverToken())
		b.wantAnswer("the server's new token", a, http.StatusOK, ana, !a.fetch)
	}
	b.visit()
	b.tokens.Store(b.page, b.serverToken())
	calls := b.net.calls.Load()
	b.wantAnswer("a token the copy knows", note, http.StatusOK, ana, false)
	b.tokens.Store(b.page, "m1.AAAA")
	b.wantAnswer("a token of nobody's", note, http.StatusForbidden, "", false)
	if n := b.net.calls.Load() - calls; n != 0 {
		t.Errorf("the server was asked %d times about them", n)
	}

	b.visit()
	b.offline()
	b.visit()
	if now, _ := b.tokens.Load(b.page); now == own {
		t.Error("the pages show the token itself")
	}
	b.wantAnswer("the copy's form", note.asForm(), http.StatusOK, ana, false)

	// The app's own check has the last word: without the copy's cookie there is
	// nothing the token could stand for.
	b.online()
	b.visit()
	b.tokens.Store(b.page, b.serverToken())
	delete(b.jar.shared, auth.BrowserCSRFPrefix+auth.CSRFCookieName)
	b.wantAnswer("the server's token without the copy's cookie", note, http.StatusForbidden, "", false)
}

// A middleware can read the body and give the request it passes on another.
func TestTheServersTokenLeavesTheBody(t *testing.T) {
	t.Parallel()
	_, b := anaOn(t, variant{more: func(app *framework.App, _ bool) {
		app.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				r = r.Clone(r.Context())
				r.Body = io.NopCloser(bytes.NewReader(body))
				next.ServeHTTP(w, r)
			})
		})
	}})
	id := b.create("tasks", map[string]any{"title": "Milk"})
	b.tokens.Store(b.page, b.serverToken())
	b.patch("tasks", id, map[string]any{"title": "Tea"})
	if _, row := b.api("GET", "/tasks/"+id, nil); row["title"] != "Tea" {
		t.Errorf("the task is %v", row)
	}
}

// The copy knows one person, and only the server knows whose a key is.
func TestSecurity_AnotherCredentialGoesToTheServer(t *testing.T) {
	t.Parallel()
	_, b := anaOn(t, variant{})
	for header, server := range map[string]bool{
		"Authorization=Bearer x": true, "X-API-Key=x": true, "X-Gofastr-Embed=x": true,
		"Authorization=Basic x": false, // which a browser sends by itself
	} {
		if a := b.do(ask{path: "/tasks", fetch: true, header: header}); a.fromNetwork != server {
			t.Errorf("a request with %s: %d, from the server %v", header, a.status, a.fromNetwork)
		}
	}
}

func TestTheSecondFactorCountsInTheCopy(t *testing.T) {
	t.Parallel()
	s, b := anaOn(t, variant{})
	vault := ask{path: "/vault", fetch: true}
	b.wantAnswer("no factor", vault, http.StatusOK, ana, false)
	if err := s.factors.SetTwoFA(t.Context(), b.id(), &auth.TwoFAState{Enabled: true, Verified: true}); err != nil {
		t.Fatal(err)
	}
	b.sync()
	b.wantAnswer("a factor not asked for", vault, http.StatusForbidden, "", false)
	if err := s.mgr.SessionStore().(auth.SessionTwoFAMarker).MarkTwoFactorVerified(t.Context(), b.jar.server["session_id"]); err != nil {
		t.Fatal(err)
	}
	b.sync()
	b.offline()
	b.wantAnswer("a factor passed", vault, http.StatusOK, ana, false)
}

// An app can sign people in without battery/auth. In the copy its middleware
// finds no session, and leaves the person who is there.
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
		b.do(ask{path: "/"})
		if a := b.do(ask{method: "POST", path: "/enter", form: url.Values{"as": {who}}, fetch: true}); a.status != http.StatusOK || !a.fromNetwork {
			t.Fatalf("%s signs in: %d %s, from the server: %v", who, a.status, a.body, a.fromNetwork)
		}
		b.sync()
	}
	enter(ana)
	b.offline()
	b.wantPageOf(ana)
	b.wantAnswer("a handler of the copy", note, http.StatusOK, ana, false)
	id := b.create("tasks", map[string]any{"title": "Ana's"})
	b.online()
	b.sync()
	wantRows(t, s, "tasks", "user_id", map[string]string{id: ana})
	enter("ben")
	b.wantPageOf("ben")
	wantRows(t, b.copy, "tasks", "title", map[string]string{})
}

// breaking is a store that can fail.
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

// A factor nobody can look up is not a factor nobody has.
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
	if err := store.SetTwoFA(t.Context(), b.id(), &auth.TwoFAState{Enabled: true, Verified: true}); err != nil {
		t.Fatal(err)
	}
	b.sync()
	store.down.Store(true)
	if err := b.copy.b.Sync(t.Context()); err == nil || !strings.Contains(err.Error(), "500") {
		t.Errorf("sync: %v", err)
	}
	b.offline()
	b.wantAnswer("a factor not asked for", ask{path: "/vault", fetch: true}, http.StatusForbidden, "", false)
}

func TestTheAuthRoutesAreWhereConfigAuthHasThem(t *testing.T) {
	t.Parallel()
	_, b := anaOn(t, variant{base: "/account"})
	a := b.do(ask{method: "POST", path: "/account/register", fetch: true, json: map[string]string{"email": "new@example.com", "password": password}})
	if a.status >= 300 || !a.fromNetwork {
		t.Errorf("a new account: %d %s, from the server %v", a.status, a.body, a.fromNetwork)
	}
	b.signIn(ana)
	b.sync()
	b.visit()
	out := logout
	out.path = "/account/logout"
	if a := b.do(out); a.status != http.StatusSeeOther || a.fromNetwork {
		t.Errorf("a sign-out: %d %s, from the server %v", a.status, a.body, a.fromNetwork)
	}
	if u := b.copy.b.device.now().User; u != nil {
		t.Errorf("the copy is still %s's", u.Email)
	}
	if a := b.land("/"); !strings.Contains(a.body, "signed in as nobody") {
		t.Errorf("the server's page after it: %d %s", a.status, a.body)
	}
	own := New(Config{Entities: []string{"tasks"}, SignInPath: "/in", ChangesPath: "/changes", SignOutPath: "/out", Auth: auth.New(auth.AuthConfig{BasePath: "/account"})})
	if got := own.cfg.SignOutPath; got != "/out" {
		t.Errorf("a SignOutPath of the app's own became %s", got)
	}
}

func TestConfigAuthIsNotForgotten(t *testing.T) {
	t.Parallel()
	for name, wrong := range map[string]*auth.AuthManager{"left out": nil, "another": auth.New(auth.AuthConfig{DevMode: true})} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := startServer(t, sqliteDB(t), variant{signIn: func(cfg *Config, _ bool) { cfg.Auth = wrong }})
			register(t, s, ana)
			b := openBrowser(t, s)
			b.signIn(ana)
			if err := b.copy.b.Sync(t.Context()); err == nil || !strings.Contains(err.Error(), "500") {
				t.Errorf("sync: %v", err)
			}
			if a := b.do(ask{path: "/"}); !a.fromNetwork || !strings.Contains(a.body, "signed in as "+ana) {
				t.Errorf("the page: %d, from the server %v", a.status, a.fromNetwork)
			}
		})
	}
}
