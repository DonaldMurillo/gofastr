//go:build chromium

package auth

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

// The browser module drives both ceremonies against the plugin's routes
// with Chrome's virtual authenticator: add a passkey while signed in,
// sign in with it after the session is gone, then remove it. This is
// the wire shape a real browser sends, not one shaped by hand.
func TestPasskeyBrowserRoundTrip(t *testing.T) {
	// WebAuthn refuses an IP address as the RP ID; localhost is a
	// secure context over plain HTTP.
	ln, origin := listenLocalhost(t)
	f := newPasskeyFixtureFor(t, "localhost", origin)
	posts := &postLog{}
	// CSRF is mounted the way WithBFFPosture mounts it, so every
	// POST the module makes has to carry the page's token.
	serveOn(t, ln, posts.record(CSRF()(roundTripMux(t, f))))

	ctx := chromedptest.Context(t)
	enableVirtualAuthenticator(t, ctx)

	roundTripRegister(t, ctx, f, origin)
	roundTripSignIn(t, ctx, f, origin)
	roundTripDelete(t, ctx, f, origin)
	posts.check(t)
}

// roundTripMux serves the module and a page whose buttons drive it.
func roundTripMux(t *testing.T, f *passkeyFixture) *http.ServeMux {
	mux := http.NewServeMux()
	mux.Handle("/auth/", f.r)
	handlePasskeyScripts(mux)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("as") == "alice" {
			mintSessionCookie(w, f.mgr.Config(), f.session(t, "u-alice"), time.Now().Add(time.Hour))
		}
		var del strings.Builder
		creds, _ := f.pk.store.ListPasskeys(r.Context(), "u-alice")
		for _, c := range creds {
			fmt.Fprintf(&del, `<button id="del" data-passkey-delete="/auth" data-passkey-id="%s" hidden>Remove</button>`, PasskeyID(c.ID))
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		// The runtime's navigate and toast are stubbed: the test reads
		// what the module asked them for.
		fmt.Fprintf(w, `<!doctype html><html><meta charset=utf-8><meta name="csrf-token" content="%s">
<script>window.navs = []; window.toasts = [];
window.__gofastr = {navigate: function (p) { window.navs.push(p); }, invalidate: function () {},
  _toastOrFallback: function (c) { window.toasts.push(c.title); },
  fetch: function (u, i) { i = Object.assign({}, i); var h = new Headers(i.headers); h.set('X-Via-Host', '1'); i.headers = h; return fetch(u, i); }};</script>
<form><input data-passkey-name value="Laptop">
<button id="add" data-passkey-register="/auth" hidden>Add a passkey</button></form>
<button id="in" data-passkey-login="/auth" hidden>Sign in with a passkey</button>
<button id="evil" data-passkey-login="//evil.example" hidden>Elsewhere</button>
%s<script src="/passkey.js"></script><script src="/passkey-manage.js"></script>`, CSRFToken(r), del.String())
	})
	return mux
}

// postLog records every POST the server sees, with whether it came
// through the page's host transport. Every request the module sends goes through the page's
// window.__gofastr.fetch (the host transport's entry point), which
// the stub marks with X-Via-Host.
type postLog struct {
	mu    sync.Mutex
	posts []string
}

func (l *postLog) record(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			l.mu.Lock()
			l.posts = append(l.posts, r.URL.Path+" via="+r.Header.Get("X-Via-Host"))
			l.mu.Unlock()
		}
		next.ServeHTTP(w, r)
	})
}

func (l *postLog) check(t *testing.T) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.posts) < 5 {
		t.Errorf("the server saw %d passkey POSTs, want register, login and delete: %v", len(l.posts), l.posts)
	}
	for _, p := range l.posts {
		if !strings.HasSuffix(p, " via=1") {
			t.Errorf("POST bypassed window.__gofastr.fetch: %s", p)
		}
	}
}

func roundTripRegister(t *testing.T, ctx context.Context, f *passkeyFixture, origin string) {
	var shown, evilHidden bool
	var toasts []string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(origin+"/?as=alice"),
		passkeyWait(`!!window.__gofastr.loadedModules.passkey`),
		chromedptest.EvalInto(`!document.getElementById('add').hidden && !document.getElementById('in').hidden`, &shown),
		chromedptest.EvalInto(`document.getElementById('evil').hidden`, &evilHidden),
		chromedp.Click(chromedp.CSS(`#add`)),
		passkeyWait(`window.navs.length === 1`),
		chromedptest.EvalInto(`window.toasts`, &toasts),
	); err != nil {
		t.Fatalf("register: %v (toasts %v)", err, toasts)
	}
	if !shown {
		t.Error("the passkey buttons stayed hidden in a browser with WebAuthn")
	}
	if !evilHidden {
		t.Error("a button aimed at another origin was revealed")
	}
	creds, err := f.pk.store.ListPasskeys(context.Background(), "u-alice")
	if err != nil || len(creds) != 1 || creds[0].Name != "Laptop" {
		t.Fatalf("after register: %+v, %v; want one passkey named Laptop", creds, err)
	}
}

func roundTripSignIn(t *testing.T, ctx context.Context, f *passkeyFixture, origin string) {
	var navs, toasts []string
	if err := chromedp.Do(ctx,
		chromedptest.Send(network.ClearBrowserCookies, cdp.Empty{}),
		chromedp.Navigate(origin+"/"),
		passkeyWait(`!!window.__gofastr.loadedModules.passkey`),
		chromedp.Click(chromedp.CSS(`#in`)),
		passkeyWait(`window.navs.length === 1`),
		chromedptest.EvalInto(`window.navs`, &navs),
		chromedptest.EvalInto(`window.toasts`, &toasts),
	); err != nil {
		t.Fatalf("sign in: %v (toasts %v)", err, toasts)
	}
	if len(navs) != 1 || navs[0] != "/app" {
		t.Errorf("sign-in navigated to %v, want [/app]", navs)
	}
	signedIn := slices.ContainsFunc(f.sink.snapshot(), func(ev SecurityEvent) bool {
		return ev.Kind == "login.succeeded" && ev.UserID == "u-alice" && ev.Meta["via"] == "passkey"
	})
	if !signedIn {
		t.Errorf("no passkey login.succeeded for u-alice; events %+v", f.sink.snapshot())
	}
}

func roundTripDelete(t *testing.T, ctx context.Context, f *passkeyFixture, origin string) {
	var toasts []string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(origin+"/?as=alice"),
		passkeyWait(`!!window.__gofastr.loadedModules.passkey && !document.getElementById('del').hidden`),
		chromedp.Click(chromedp.CSS(`#del`)),
		passkeyWait(`window.navs.length === 1`),
		chromedptest.EvalInto(`window.toasts`, &toasts),
	); err != nil {
		t.Fatalf("delete: %v (toasts %v)", err, toasts)
	}
	if creds, _ := f.pk.store.ListPasskeys(context.Background(), "u-alice"); len(creds) != 0 {
		t.Errorf("after delete: %d passkeys, want 0", len(creds))
	}
}
