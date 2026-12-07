//go:build chromium

package auth

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

// The module's management and step-up paths in a real browser: the
// transports Chrome reports reach the store, a rename and a step-up
// round-trip, a deleted passkey answers 404 and the module tells the
// password manager to drop it, and the autofill field gains the
// webauthn token without blocking a button sign-in.
func TestPasskeyBrowserManageAndReauth(t *testing.T) {
	ln, origin := listenLocalhost(t)
	l := &manageLab{origin: origin, f: newPasskeyFixtureFor(t, "localhost", origin)}
	serveOn(t, ln, CSRF()(l.mux(t)))

	l.ctx = chromedptest.Context(t)
	enableVirtualAuthenticator(t, l.ctx)

	cred := l.addKeepsTransport(t)
	l.secondAddIsRefused(t)

	// The step-up below uses the passkey this test registered moments
	// earlier: from here only the predate rule applies, so it signs in
	// again first. (With the age rule on, the second add above ran before
	// the account's gate applied and met the browser's own refusal.)
	l.f.pk.config.ReauthMinAge = 0

	l.renameThenStepUp(t, cred)
	l.unknownCredentialIsDropped(t, cred)
}

// manageLab is the served management page and the tab that drives it.
type manageLab struct {
	ctx    context.Context
	origin string
	f      *passkeyFixture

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
		// The autofill field is a signed-out page's: Chrome's virtual
		// authenticator answers its request at once.
		autofill := ""
		if r.URL.Query().Get("autofill") == "1" {
			autofill = `<input id="who" autocomplete="username" data-passkey-autofill="/auth">`
		}
		id := ""
		if creds, _ := f.pk.store.ListPasskeys(r.Context(), "u-alice"); len(creds) > 0 {
			id = PasskeyID(creds[0].ID)
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		// Navigate, toast and the Signal API are stubbed so the test
		// reads what the module asked of them.
		fmt.Fprintf(w, `<!doctype html><html><meta charset=utf-8><meta name="csrf-token" content="%[1]s">
<script>window.navs = []; window.toasts = []; window.signals = [];
window.__gofastr = {navigate: function (p) { window.navs.push(p); }, invalidate: function () {},
  _toastOrFallback: function (c) { window.toasts.push(c.title); }};
for (const k of ['signalUnknownCredential', 'signalAllAcceptedCredentials', 'signalCurrentUserDetails']) {
  PublicKeyCredential[k] = function (o) { window.signals.push([k, o]); return Promise.resolve(); };
}</script>
<form><input data-passkey-name value="Laptop">
<button id="add" data-passkey-register="/auth" hidden>Add</button>
<button id="ren" data-passkey-rename="/auth" data-passkey-id="%[2]s" hidden>Rename</button></form>
<form method="post" action="/sensitive"><input type="hidden" name="_csrf" value="%[1]s"><input type="hidden" name="requestSubmit" value="field">
<button id="re" data-passkey-reauth="/auth" hidden>Confirm</button></form>
%[3]s
<button id="in" data-passkey-login="/auth" hidden>Sign in</button>
<div data-passkey-list="/auth"></div>
<script src="/passkey.js"></script><script src="/passkey-manage.js"></script>`, CSRFToken(r), id, autofill)
	})
	return mux
}

// fail stops the test at step, with the toasts the page showed.
func (l *manageLab) fail(t *testing.T, step string, err error) {
	t.Helper()
	var toasts []string
	_ = chromedp.Do(l.ctx, chromedptest.EvalInto(`window.toasts`, &toasts))
	t.Fatalf("%s: %v (toasts %v)", step, err, toasts)
}

// Add, and the store keeps the transport Chrome reported.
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
		t.Fatalf("after register: %+v; want one passkey with transport internal", creds)
	}
	return creds[0]
}

// A second add from the same authenticator matches excludeCredentials;
// the browser's InvalidStateError gets its own message.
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
		t.Errorf("second add toasts %v, want the already-registered message", toasts)
	}
}

// Rename, then step up: the form posts a proof the handler spends.
func (l *manageLab) renameThenStepUp(t *testing.T, cred PasskeyCredential) {
	var listSignals int
	if err := chromedp.Do(l.ctx,
		// Stores keep whole seconds: the new session must start in a
		// later second than the passkey for the passkey to predate it.
		chromedp.Sleep(1100*time.Millisecond),
		chromedp.Navigate(l.origin+"/?as=alice"),
		passkeyWait(`!!window.__gofastr.loadedModules.passkey && !document.getElementById('ren').hidden`),
		// The page's list told the password manager what is current.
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
		t.Error("the list did not signal the account's accepted passkeys")
	}
	if c, _ := l.f.pk.store.GetPasskey(context.Background(), cred.ID); c.Name != "Work laptop" {
		t.Errorf("after rename: %q", c.Name)
	}
	l.mu.Lock()
	if len(l.redeemed) != 1 || l.redeemed[0] != nil {
		t.Errorf("the step-up form's proof: %v, want one accepted", l.redeemed)
	}
	l.mu.Unlock()
}

// Removed on the server, still on the device: a sign-in answers 404
// and the module tells the password manager to drop it. The autofill
// field's own request waits meanwhile and must not block the button.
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
		t.Errorf("autofill field autocomplete = %q, want %q", ac, "username webauthn")
	}
	// Chrome's virtual authenticator answers the autofill request too, so
	// it may report the same passkey more than once; every report must
	// name it.
	if len(unknown) == 0 || slices.ContainsFunc(unknown, func(id any) bool { return id != PasskeyID(cred.ID) }) {
		t.Errorf("signalUnknownCredential ids %v, want only %s", unknown, PasskeyID(cred.ID))
	}
}
