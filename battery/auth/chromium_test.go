//go:build chromium

package auth

import (
	"context"
	"fmt"
	"html"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/webauthn"
	"github.com/chromedp/chromedp"
)

func enableVirtualAuthenticator(t *testing.T, ctx context.Context) {
	t.Helper()
	if err := chromedp.Do(ctx, chromedptest.Send(webauthn.Enable, webauthn.EnableParams{}), chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		_, err := chromedp.Call(ctx, webauthn.AddVirtualAuthenticator, webauthn.AddVirtualAuthenticatorParams{Options: &webauthn.VirtualAuthenticatorOptions{
			Protocol: webauthn.AuthenticatorProtocolCtap2, Ctap2version: webauthn.Ctap2versionCtap21,
			Transport: webauthn.AuthenticatorTransportInternal, HasResidentKey: true,
			HasUserVerification: true, IsUserVerified: true, AutomaticPresenceSimulation: true,
		}})
		return err
	})); err != nil {
		t.Fatalf("virtual authenticator: %v", err)
	}
}

func listenLocalhost(t *testing.T) (net.Listener, string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return ln, fmt.Sprintf("http://localhost:%d", ln.Addr().(*net.TCPAddr).Port)
}

func serveOn(t *testing.T, ln net.Listener, h http.Handler) {
	srv := &http.Server{Handler: h}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
}

func handlePasskeyScripts(mux *http.ServeMux) {
	mux.HandleFunc("/passkey.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		fmt.Fprint(w, passkeyJS)
	})
	mux.HandleFunc("/passkey-manage.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		fmt.Fprint(w, passkeyManageJS)
	})
}

func passkeyWait(expr string) chromedp.Action[chromedp.Void] {
	return chromedp.Poll[chromedp.Void](expr, chromedp.WithPollingTimeout(10*time.Second))
}

func TestAppleFormPostSignInInBrowser(t *testing.T) {
	ln, origin := listenLocalhost(t)
	apple := newFakeApple(t)
	apple.claims = apple.appleClaims("lee@example.com")
	authorize := httptest.NewServer(http.HandlerFunc(appleFormPostAuthorize))
	t.Cleanup(authorize.Close)
	apple.endpointsOverride = map[string]string{"authorization_endpoint": authorize.URL + "/authorize"}
	h, users := appleSignInApp(t, apple, origin)
	serveOn(t, ln, h)
	ctx := chromedptest.Context(t)
	chromedptest.MustDo(t, ctx, chromedp.Navigate(origin+"/auth/oauth/apple"))
	if who := waitSignedIn(t, ctx); who != "lee@example.com" {
		t.Fatalf("signed in as %q, want lee@example.com", who)
	}
	apple.checkClientSecret(t)
	if _, _, err := users.FindByEmail(context.Background(), "lee@example.com"); err != nil {
		t.Fatalf("account: %v", err)
	}
}

func appleFormPostAuthorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("response_mode") != "form_post" {
		http.Error(w, "response_mode must be form_post", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprintf(w, `<!doctype html><form id=f method=post action="%s"><input type=hidden name=code value="the-code"><input type=hidden name=state value="%s"><input type=hidden name=user value='{"name":{"firstName":"Lee"}}'></form><script>document.getElementById('f').submit()</script>`,
		html.EscapeString(q.Get("redirect_uri")), html.EscapeString(q.Get("state")))
}

func appleSignInApp(t *testing.T, apple *fakeApple, origin string) (http.Handler, *memoryUserStore) {
	provider, err := NewAppleProvider(AppleConfig{
		ClientID: apple.clientID, TeamID: "TEAM123456", KeyID: "KEY1234567",
		PrivateKey: apple.pem, RedirectURL: origin + "/auth/oauth/apple/callback",
		Issuer: apple.issuer, HTTPClient: newOIDCTestHTTPClient(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	users := newMemoryUserStore()
	mgr := New(AuthConfig{JWTSecret: "test-secret", UserStore: users, AllowInMemoryStores: true})
	mgr.Use(NewOAuth2Plugin(OAuth2Config{Providers: map[string]OAuth2Provider{"apple": provider}, StateSecret: "test-secret-key-state"}))
	app := framework.NewApp(WithBFFPosture(mgr, BFFPostureConfig{AllowedOrigins: []string{origin}}))
	if err := mgr.Init(nil); err != nil {
		t.Fatal(err)
	}
	mgr.RegisterRoutes(app.Router())
	app.Router().Get("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><p id=who>%s</p>`, html.EscapeString(signedInEmail(mgr, users, r)))
	}))
	return app.Router(), users
}

func signedInEmail(mgr *AuthManager, users *memoryUserStore, r *http.Request) string {
	sess, err := mgr.requestSession(r, false)
	if err != nil {
		return "nobody"
	}
	u, err := users.FindByID(r.Context(), sess.UserID)
	if err != nil {
		return "nobody"
	}
	return u.GetEmail()
}

func waitSignedIn(t *testing.T, ctx context.Context) string {
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); ; {
		var at string
		err := chromedp.Do(ctx, chromedptest.EvalInto(`location.pathname + '|' + (document.getElementById('who') ? document.getElementById('who').textContent : '')`, &at))
		if err == nil && len(at) > 2 && at[:2] == "/|" && at != "/|" {
			return at[2:]
		}
		if time.Now().After(deadline) {
			var body string
			_ = chromedp.Do(ctx, chromedptest.EvalInto(`location.href + ' ' + document.body.innerText`, &body))
			t.Fatalf("sign-in did not land: %v (%q)", err, body)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func TestPasskeyBrowserRoundTrip(t *testing.T) {
	ln, origin := listenLocalhost(t)
	f := newPasskeyFixtureFor(t, "localhost", origin)
	posts := &postLog{}
	serveOn(t, ln, posts.record(CSRF()(roundTripMux(t, f))))
	ctx := chromedptest.Context(t)
	enableVirtualAuthenticator(t, ctx)
	roundTripRegister(t, ctx, f, origin)
	roundTripSignIn(t, ctx, f, origin)
	roundTripDelete(t, ctx, f, origin)
	posts.check(t)
}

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
		fmt.Fprintf(w, `<!doctype html><html><meta charset=utf-8><meta name="csrf-token" content="%s">
<script>window.navs = []; window.toasts = [];
window.__gofastr = {navigate: function (p) { window.navs.push(p); }, invalidate: function () {},
  _toastOrFallback: function (c) { window.toasts.push(c.title); },
  fetch: function (u, i) { i = Object.assign({}, i); var h = new Headers(i.headers); h.set('X-Via-Host', '1'); i.headers = h; return fetch(u, i); }};</script>
<form><input data-passkey-name value="Laptop"><button id="add" data-passkey-register="/auth" hidden>Add a passkey</button></form>
<button id="in" data-passkey-login="/auth" hidden>Sign in with a passkey</button>
<button id="evil" data-passkey-login="//evil.example" hidden>Elsewhere</button>%s<script src="/passkey.js"></script><script src="/passkey-manage.js"></script>`, CSRFToken(r), del.String())
	})
	return mux
}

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
		t.Errorf("the server saw %d passkey POSTs, want >= 5: %v", len(l.posts), l.posts)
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
		t.Error("passkey buttons stayed hidden")
	}
	if !evilHidden {
		t.Error("cross-origin button was revealed")
	}
	if creds, err := f.pk.store.ListPasskeys(context.Background(), "u-alice"); err != nil || len(creds) != 1 || creds[0].Name != "Laptop" {
		t.Fatalf("after register: %+v, %v", creds, err)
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
	if !slices.ContainsFunc(f.sink.snapshot(), func(ev SecurityEvent) bool {
		return ev.Kind == "login.succeeded" && ev.UserID == "u-alice" && ev.Meta["via"] == "passkey"
	}) {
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

func TestPasskeyBrowserManageAndReauth(t *testing.T) {
	ln, origin := listenLocalhost(t)
	l := &manageLab{origin: origin, f: newPasskeyFixtureFor(t, "localhost", origin)}
	serveOn(t, ln, CSRF()(l.mux(t)))
	l.ctx = chromedptest.Context(t)
	enableVirtualAuthenticator(t, l.ctx)
	cred := l.addKeepsTransport(t)
	l.secondAddIsRefused(t)
	l.f.pk.config.ReauthMinAge = 0
	l.renameThenStepUp(t, cred)
	l.unknownCredentialIsDropped(t, cred)
}

type manageLab struct {
	ctx      context.Context
	origin   string
	f        *passkeyFixture
	mu       sync.Mutex
	redeemed []error
}

func (l *manageLab) mux(t *testing.T) *http.ServeMux {
	f := l.f
	mux := http.NewServeMux()
	mux.Handle("/auth/", f.r)
	handlePasskeyScripts(mux)
	mux.HandleFunc("POST /sensitive", func(w http.ResponseWriter, r *http.Request) {
		err := f.pk.RedeemReauthProof(r, r.FormValue(PasskeyReauthField))
		l.mu.Lock()
		l.redeemed = append(l.redeemed, err)
		l.mu.Unlock()
		fmt.Fprint(w, "<!doctype html><p id=done>done</p>")
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("as") == "alice" {
			mintSessionCookie(w, f.mgr.Config(), f.session(t, "u-alice"), time.Now().Add(time.Hour))
		}
		autofill, id := "", ""
		if r.URL.Query().Get("autofill") == "1" {
			autofill = `<input id="who" autocomplete="username" data-passkey-autofill="/auth">`
		}
		if creds, _ := f.pk.store.ListPasskeys(r.Context(), "u-alice"); len(creds) > 0 {
			id = PasskeyID(creds[0].ID)
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><html><meta charset=utf-8><meta name="csrf-token" content="%[1]s">
<script>window.navs = []; window.toasts = []; window.signals = [];
window.__gofastr = {navigate: function (p) { window.navs.push(p); }, invalidate: function () {},
  _toastOrFallback: function (c) { window.toasts.push(c.title); }};
for (const k of ['signalUnknownCredential', 'signalAllAcceptedCredentials', 'signalCurrentUserDetails']) {
  PublicKeyCredential[k] = function (o) { window.signals.push([k, o]); return Promise.resolve(); };
}</script>
<form><input data-passkey-name value="Laptop"><button id="add" data-passkey-register="/auth" hidden>Add</button><button id="ren" data-passkey-rename="/auth" data-passkey-id="%[2]s" hidden>Rename</button></form>
<form method="post" action="/sensitive"><input type="hidden" name="_csrf" value="%[1]s"><input type="hidden" name="requestSubmit" value="field"><button id="re" data-passkey-reauth="/auth" hidden>Confirm</button></form>
%[3]s<button id="in" data-passkey-login="/auth" hidden>Sign in</button><div data-passkey-list="/auth"></div>
<script src="/passkey.js"></script><script src="/passkey-manage.js"></script>`, CSRFToken(r), id, autofill)
	})
	return mux
}

func (l *manageLab) fail(t *testing.T, step string, err error) {
	t.Helper()
	var toasts []string
	_ = chromedp.Do(l.ctx, chromedptest.EvalInto(`window.toasts`, &toasts))
	t.Fatalf("%s: %v (toasts %v)", step, err, toasts)
}

func (l *manageLab) addKeepsTransport(t *testing.T) PasskeyCredential {
	if err := chromedp.Do(l.ctx,
		chromedp.Navigate(l.origin+"/?as=alice"),
		passkeyWait(`!!window.__gofastr.loadedModules.passkey && !document.getElementById('add').hidden`),
		chromedp.Click(chromedp.CSS(`#add`)),
		passkeyWait(`window.navs.length === 1`),
	); err != nil {
		l.fail(t, "register", err)
	}
	creds, _ := l.f.pk.store.ListPasskeys(context.Background(), "u-alice")
	if len(creds) != 1 || !slices.Contains(creds[0].Transports, "internal") {
		t.Fatalf("after register: %+v; want transport internal", creds)
	}
	return creds[0]
}

func (l *manageLab) secondAddIsRefused(t *testing.T) {
	var toasts []string
	if err := chromedp.Do(l.ctx,
		chromedp.Navigate(l.origin+"/"),
		passkeyWait(`!!window.__gofastr.loadedModules.passkey && !document.getElementById('add').hidden`),
		chromedp.Click(chromedp.CSS(`#add`)),
		passkeyWait(`window.toasts.length === 1`),
		chromedptest.EvalInto(`window.toasts`, &toasts),
	); err != nil {
		l.fail(t, "second register", err)
	}
	if len(toasts) != 1 || toasts[0] != "This device already holds a passkey for this account" {
		t.Errorf("second add toasts %v", toasts)
	}
}

func (l *manageLab) renameThenStepUp(t *testing.T, cred PasskeyCredential) {
	var listSignals int
	if err := chromedp.Do(l.ctx,
		chromedp.Sleep(1100*time.Millisecond),
		chromedp.Navigate(l.origin+"/?as=alice"),
		passkeyWait(`!!window.__gofastr.loadedModules.passkey && !document.getElementById('ren').hidden`),
		passkeyWait(`window.signals.some(s => s[0] === 'signalAllAcceptedCredentials')`),
		chromedptest.EvalInto(`window.signals.filter(s => s[0] === 'signalAllAcceptedCredentials' && s[1].allAcceptedCredentialIds.length === 1).length`, &listSignals),
		chromedp.SetValue(chromedp.CSS(`[data-passkey-name]`), "Work laptop"),
		chromedp.Click(chromedp.CSS(`#ren`)),
		passkeyWait(`window.navs.length === 1`),
		chromedp.Click(chromedp.CSS(`#re`)),
		chromedp.WaitReady(chromedp.CSS(`#done`)),
	); err != nil {
		l.fail(t, "rename and reauth", err)
	}
	if listSignals == 0 {
		t.Error("list did not signal accepted passkeys")
	}
	if c, _ := l.f.pk.store.GetPasskey(context.Background(), cred.ID); c.Name != "Work laptop" {
		t.Errorf("after rename: %q", c.Name)
	}
	l.mu.Lock()
	if len(l.redeemed) != 1 || l.redeemed[0] != nil {
		t.Errorf("step-up proof: %v, want one accepted", l.redeemed)
	}
	l.mu.Unlock()
}

func (l *manageLab) unknownCredentialIsDropped(t *testing.T, cred PasskeyCredential) {
	if _, err := l.f.pk.store.DeletePasskey(context.Background(), "u-alice", cred.ID); err != nil {
		t.Fatal(err)
	}
	var ac string
	var unknown []any
	if err := chromedp.Do(l.ctx,
		chromedptest.Send(network.ClearBrowserCookies, cdp.Empty{}),
		chromedp.Navigate(l.origin+"/?autofill=1"),
		passkeyWait(`!!window.__gofastr.loadedModules.passkey && !document.getElementById('in').hidden`),
		passkeyWait(`document.getElementById('who').autocomplete.includes('webauthn')`),
		chromedptest.AttrInto(&ac, chromedp.AttributeValue(chromedp.CSS(`#who`), "autocomplete")),
		chromedp.Click(chromedp.CSS(`#in`)),
		passkeyWait(`window.signals.some(s => s[0] === 'signalUnknownCredential')`),
		chromedptest.EvalInto(`window.signals.filter(s => s[0] === 'signalUnknownCredential').map(s => s[1].credentialId)`, &unknown),
	); err != nil {
		l.fail(t, "unknown credential", err)
	}
	if ac != "username webauthn" {
		t.Errorf("autofill autocomplete = %q, want username webauthn", ac)
	}
	if len(unknown) == 0 || slices.ContainsFunc(unknown, func(id any) bool { return id != PasskeyID(cred.ID) }) {
		t.Errorf("signalUnknownCredential ids %v, want only %s", unknown, PasskeyID(cred.ID))
	}
}
