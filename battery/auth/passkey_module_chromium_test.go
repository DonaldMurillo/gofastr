//go:build chromium

package auth

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

// passkeyStubPage serves passkey.js and a page whose credentials API and
// host fetch are stubs: a conditional get waits until it is aborted, any
// other get answers a fake credential (or throws window.getError), and
// every request is counted in window.calls.
const passkeyStubPage = `<!doctype html><html><meta charset=utf-8>
<script>
window.calls = []; window.toasts = []; window.navs = []; window.aborts = 0; window.bodies = []; window.signals = [];
window.accepted = []; window.creates = 0; window.condGets = 0; window.submitted = [];
const json = (v) => new Response(JSON.stringify(v), {status: 200, headers: {'Content-Type': 'application/json'}});
const later = (ms, v) => new Promise((r) => setTimeout(() => r(v), ms));
window.listIds = [];
const pk = {challenge: 'AAAA', rpId: 'localhost', allowCredentials: [], userVerification: 'required', timeout: 60000};
window.__gofastr = {
  navigate: (p) => window.navs.push(p), invalidate: () => {},
  _toastOrFallback: (c) => window.toasts.push(c.title),
  fetch: (u, init) => {
    const url = new URL(u, location.href), path = url.pathname;
    window.calls.push(path);
    window.bodies.push(path + url.search + ' ' + ((init && init.body) || ''));
    if (path.endsWith('/passkey/list')) {
      const ids = window.listIds.slice();
      if (window.gateList) return new Promise((r) => {
        (window.listGates = window.listGates || []).push(() => r(json({rpId: 'localhost', userId: 'AQID', userName: 'a@x', passkeys: ids.map((id) => ({id}))})));
      });
      return later(window.listDelay || 0, json({rpId: 'localhost', userId: 'AQID', userName: 'a@x', passkeys: ids.map((id) => ({id}))}));
    }
    if (path.endsWith('/login/options') && window.optionsFail)
      return Promise.resolve(new Response(JSON.stringify({error: 'down', reason: 'x'}), {status: 503, headers: {'Content-Type': 'application/json'}}));
    if (path.endsWith('/login/options') && window.slowOptions)
      return later(window.slowOptions, json({publicKey: pk}));
    if (path.endsWith('/register/options') && window.needStepUp && !String(init.body).includes('"proof"'))
      return Promise.resolve(new Response(JSON.stringify({error: 'confirm', reason: 'passkey_reauth_required'}), {status: 403, headers: {'Content-Type': 'application/json'}}));
    if (path.endsWith('/register/options')) return Promise.resolve(json({binding: 'B', publicKey: {challenge: 'AAAA', rp: {id: 'localhost', name: 'x'},
      user: {id: 'AQID', name: 'a@x', displayName: 'a@x'}, pubKeyCredParams: [{type: 'public-key', alg: -7}], excludeCredentials: []}}));
    if (path.endsWith('/options')) return Promise.resolve(json({publicKey: Object.assign({}, pk, {timeout: window.optionsTimeout || 60000})}));
    if (path.endsWith('/passkey/register')) {
      window.listIds = ['AQID'];
      if (window.gateRegister) return new Promise((r) => { window.releaseRegister = () => r(json({})); });
      if (window.held) return Promise.resolve(json({redirect: '/work/7'}));
      if (window.slowRegister) return later(window.slowRegister, json({}));
    }
    if (path.endsWith('/passkey/login')) {
      if (window.slowLogin) return later(window.slowLogin, json({redirect: '/app'}));
      if (window.loginReason) return Promise.resolve(new Response(JSON.stringify({error: 'passkey sign-in failed', reason: window.loginReason}), {status: 404, headers: {'Content-Type': 'application/json'}}));
      return Promise.resolve(json({redirect: '/app'}));
    }
    if (path.endsWith('/passkey/reauth')) return Promise.resolve(json({proof: 'p'}));
    return Promise.resolve(json({}));
  },
};
PublicKeyCredential.getClientCapabilities = () => Promise.resolve(window.caps || {conditionalGet: true, conditionalCreate: true});
PublicKeyCredential.signalUnknownCredential = (o) => { window.signals.push(o.credentialId); return Promise.resolve(); };
PublicKeyCredential.signalAllAcceptedCredentials = (o) => { window.accepted.push(o.allAcceptedCredentialIds.length); return Promise.resolve(); };
const fake = {toJSON: () => ({id: 'AQID', response: {clientDataJSON: 'AQID', authenticatorData: 'AQID', signature: 'AQID', userHandle: 'AQID', attestationObject: 'AQID', transports: []}})};
navigator.credentials.get = (o) => {
  if (o.mediation === 'conditional') {
    window.condGets++;
    if (window.autoPick) return Promise.resolve(fake);
    return new Promise((_, reject) => o.signal.addEventListener('abort', () => {
      window.aborts++;
      reject(new DOMException('aborted', 'AbortError'));
    }));
  }
  if (window.getError) return Promise.reject(new DOMException('x', window.getError));
  if (window.holdGet) return later(window.holdGet, fake).then((v) => { window.getDone = (window.getDone || 0) + 1; return v; });
  return Promise.resolve(fake);
};
navigator.credentials.create = () => {
  window.creates++;
  if (window.gateCreate) return new Promise((res, rej) => {
    window.releaseCreate = (err) => err ? rej(new DOMException('x', err)) : res(fake);
  });
  if (window.slowCreate) return later(window.slowCreate, fake);
  if (window.holdGet && !window.getDone) window.overlap = true;
  return Promise.resolve(fake);
};
</script>
%s
<script src="/passkey.js"></script><script src="/passkey-manage.js"></script>`

// passkeyModulePages are the stub page's bodies, by path.
var passkeyModulePages = map[string]string{
	"/signin":  `<input id="who" data-passkey-autofill="/auth"><button id="in" data-passkey-login="/auth" hidden>Sign in</button>`,
	"/upgrade": `<div data-passkey-upgrade="/auth"></div>`,
	"/reauth":  `<form onsubmit="event.preventDefault()"><button id="re" data-passkey-reauth="/auth" hidden>Confirm</button></form>`,
	// A security-key-only device: no platform authenticator, no hybrid.
	"/add": `<script>window.caps = {passkeyPlatformAuthenticator: false, hybridTransport: false}</script><button id="add" data-passkey-register="/auth" hidden>Add</button>`,
	// A short challenge life, so the autofill request renews within the test.
	"/renew":   `<script>window.optionsTimeout = 2000</script><input data-passkey-autofill="/auth">`,
	"/unknown": `<button id="in" data-passkey-login="/auth" hidden>Sign in</button>`,
	"/guarded": `<script>window.needStepUp = true</script><button id="add" data-passkey-register="/auth" hidden>Add</button>`,
	// The conditional request stays pending: only the button signs in.
	"/unknownauto": `<input data-passkey-autofill="/auth"><button id="in" data-passkey-login="/auth" hidden>Sign in</button>`,
	"/two":         `<input id="a" data-passkey-autofill="/auth"><input id="b" data-passkey-autofill="/auth">`,
	"/late":        `<input id="a" data-passkey-autofill="/auth">`,
	"/gone":        `<script>window.slowOptions = 400</script><input id="who" data-passkey-autofill="/auth">`,
	"/flaky":       `<script>window.optionsFail = true</script><input data-passkey-autofill="/auth">`,
	"/racepick":    `<script>window.autoPick = true; window.slowLogin = 600</script><input data-passkey-autofill="/auth"><button id="in" data-passkey-login="/auth" hidden>Sign in</button>`,
	"/serial": `<script>window.holdGet = 500</script><form onsubmit="event.preventDefault()"><button id="re" data-passkey-reauth="/auth" hidden>Confirm</button></form>
<button id="add" data-passkey-register="/auth" hidden>Add</button>`,
	"/during":    `<script>window.gateCreate = true; window.gateRegister = true</script><div id="host"></div><button id="add" data-passkey-register="/auth" hidden>Add</button>`,
	"/cancel":    `<script>window.gateCreate = true; window.gateList = true</script><div id="host"></div><button id="add" data-passkey-register="/auth" hidden>Add</button>`,
	"/stale":     `<script>window.listDelay = 500</script><div data-passkey-list="/auth"></div><button id="add" data-passkey-register="/auth" hidden>Add</button>`,
	"/submitter": `<form id="f" onsubmit="event.preventDefault(); window.submitted.push((event.submitter ? event.submitter.name + '=' + event.submitter.value + '@' + event.submitter.formAction : 'form') + '|' + new FormData(event.target).get('passkey_reauth'))"><button id="re" name="op" value="close" formaction="/close" data-passkey-reauth="/auth" hidden>Confirm</button></form>`,
	"/nostorage": `<script>Object.defineProperty(window, 'sessionStorage', {get() { throw new Error('blocked'); }})</script><div data-passkey-upgrade="/auth"></div>`,
	"/send":      ``,
	"/held":      `<script>window.held = true</script><button id="add" data-passkey-register="/auth" data-passkey-next="/work/7" hidden>Add</button><button id="in" data-passkey-login="/auth" data-passkey-next="/work/7?a=1&amp;b=2" hidden>Sign in</button>`,
}

// passkeyModuleLab is the stub pages' origin and the one tab every
// step drives in turn.
type passkeyModuleLab struct {
	ctx    context.Context
	origin string
}

func TestPasskeyModuleRules(t *testing.T) {
	ln, origin := listenLocalhost(t)
	mux := http.NewServeMux()
	handlePasskeyScripts(mux)
	for path, body := range passkeyModulePages {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprintf(w, passkeyStubPage, body)
		})
	}
	serveOn(t, ln, mux)
	m := &passkeyModuleLab{ctx: chromedptest.Context(t), origin: origin}

	m.buttonWithdrawsAutofill(t)
	m.upgradeOncePerTabSession(t)
	m.reauthInvalidStateIsNotRegistered(t)
	m.autofillOptionsSaySo(t)
	m.autofillRenews(t)
	m.securityKeyDeviceShowsAdd(t)
	m.onlyUnknownReasonDrops(t)
	m.guardedAddStepsUp(t)
	m.firstPasskeyFinishesTheSignIn(t)
	m.autofillAndCeremonyRules(t)
	m.listDuringAddNeverSignals(t)
	// The same overlap, but the user cancels the prompt. Either order of
	// the cancel and the first list answer ends in a second list read,
	// and only that one signals.
	for _, answerFirst := range []bool{true, false} {
		m.cancelDuringAdd(t, answerFirst)
	}
	m.proofGoesAsTheButton(t)

	// Without storage to remember the offer, the quiet upgrade never asks.
	if n := m.num(t, "/nostorage", "", `window.calls.length`, chromedp.Sleep(400*time.Millisecond)); n != 0 {
		t.Errorf("upgrade without storage made %d requests", n)
	}
	m.sendRefusesOtherOrigin(t)
}

// A button sign-in withdraws the waiting autofill request, and once it
// signed in the request is not started again on the page it leaves.
func (m *passkeyModuleLab) buttonWithdrawsAutofill(t *testing.T) {
	var options, aborts int
	if err := chromedp.Do(m.ctx,
		chromedp.Navigate(m.origin+"/signin"),
		passkeyWait(`window.calls.filter(c => c.endsWith('/login/options')).length === 1 && !document.getElementById('in').hidden`),
		chromedp.Click(chromedp.CSS(`#in`)),
		passkeyWait(`window.navs.length === 1`),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`window.calls.filter(c => c.endsWith('/login/options')).length`, &options),
		chromedptest.EvalInto(`window.aborts`, &aborts),
	); err != nil {
		t.Fatalf("sign-in: %v", err)
	}
	if aborts != 1 {
		t.Errorf("the autofill request was withdrawn %d times, want 1", aborts)
	}
	if options != 2 {
		t.Errorf("login/options requested %d times, want 2 (autofill, then the button): autofill restarted after the sign-in", options)
	}
}

// The silent create runs once per tab session, not on every load, and
// once it saved a passkey the password manager gets the fresh list.
func (m *passkeyModuleLab) upgradeOncePerTabSession(t *testing.T) {
	var registers int
	if err := chromedp.Do(m.ctx,
		chromedp.Navigate(m.origin+"/upgrade"),
		passkeyWait(`window.calls.includes('/auth/passkey/register')`),
		passkeyWait(`window.accepted.includes(1)`),
		chromedp.Reload(),
		passkeyWait(`!!window.__gofastr.loadedModules && window.__gofastr.loadedModules.passkey`),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`window.calls.filter(c => c.endsWith('/register/options')).length`, &registers),
	); err != nil {
		var calls []string
		_ = chromedp.Do(m.ctx, chromedptest.EvalInto(`window.calls`, &calls))
		t.Fatalf("upgrade: %v (calls %v)", err, calls)
	}
	if registers != 0 {
		t.Errorf("the reloaded page asked for a conditional create again (%d register/options calls)", registers)
	}
}

// InvalidStateError means an excluded credential only for a create;
// a step-up that hits it shows the browser's own message.
func (m *passkeyModuleLab) reauthInvalidStateIsNotRegistered(t *testing.T) {
	var toasts []string
	if err := chromedp.Do(m.ctx,
		chromedp.Navigate(m.origin+"/reauth"),
		passkeyWait(`!document.getElementById('re').hidden`),
		chromedp.Evaluate[chromedp.Void](`window.getError = 'InvalidStateError'`),
		chromedp.Click(chromedp.CSS(`#re`)),
		passkeyWait(`window.toasts.length === 1`),
		chromedptest.EvalInto(`window.toasts`, &toasts),
	); err != nil {
		t.Fatalf("reauth: %v", err)
	}
	if toasts[0] == "This device already holds a passkey for this account" {
		t.Errorf("a step-up's InvalidStateError was reported as an already-registered passkey")
	}
}

// Autofill's options say so, and the button's do not.
func (m *passkeyModuleLab) autofillOptionsSaySo(t *testing.T) {
	var bodies []string
	if err := chromedp.Do(m.ctx,
		chromedp.Navigate(m.origin+"/signin"),
		passkeyWait(`window.calls.filter(c => c.endsWith('/login/options')).length === 1 && !document.getElementById('in').hidden`),
		chromedp.Click(chromedp.CSS(`#in`)),
		passkeyWait(`window.navs.length === 1`),
		chromedptest.EvalInto(`window.bodies.filter(b => b.startsWith('/auth/passkey/login/options'))`, &bodies),
	); err != nil {
		t.Fatalf("options bodies: %v", err)
	}
	if len(bodies) != 2 || bodies[0] != `/auth/passkey/login/options?autofill=1 {}` || bodies[1] != `/auth/passkey/login/options {}` {
		t.Errorf("login/options bodies %q, want the autofill flag on the first only", bodies)
	}
}

// The waiting autofill request is renewed before its challenge expires.
func (m *passkeyModuleLab) autofillRenews(t *testing.T) {
	var renewals int
	if err := chromedp.Do(m.ctx,
		chromedp.Navigate(m.origin+"/renew"),
		passkeyWait(`window.calls.filter(c => c.endsWith('/login/options')).length >= 3`),
		chromedptest.EvalInto(`window.calls.filter(c => c.endsWith('/login/options')).length`, &renewals),
	); err != nil {
		t.Fatalf("renew: %v (requests %d)", err, renewals)
	}
}

// A device that reports no platform authenticator and no hybrid
// transport may still hold a security key: the add button shows.
func (m *passkeyModuleLab) securityKeyDeviceShowsAdd(t *testing.T) {
	var addShown bool
	if err := chromedp.Do(m.ctx,
		chromedp.Navigate(m.origin+"/add"),
		passkeyWait(`!!window.__gofastr.loadedModules && window.__gofastr.loadedModules.passkey`),
		chromedp.Sleep(200*time.Millisecond),
		chromedptest.EvalInto(`!document.getElementById('add').hidden`, &addShown),
	); err != nil {
		t.Fatalf("add: %v", err)
	}
	if !addShown {
		t.Error("the add button stayed hidden on a device without a platform authenticator or hybrid")
	}
}

// Only the unknown-credential reason drops a passkey from the
// password manager; another 404 leaves it.
func (m *passkeyModuleLab) onlyUnknownReasonDrops(t *testing.T) {
	for reason, want := range map[string]int{"passkey_unknown_credential": 1, "not_found": 0} {
		var signals int
		if err := chromedp.Do(m.ctx,
			chromedp.Navigate(m.origin+"/unknown"),
			passkeyWait(`!document.getElementById('in').hidden`),
			chromedp.Evaluate[chromedp.Void](`window.loginReason = `+fmt.Sprintf("%q", reason)),
			chromedp.Click(chromedp.CSS(`#in`)),
			passkeyWait(`window.toasts.length === 1`),
			chromedp.Sleep(100*time.Millisecond),
			chromedptest.EvalInto(`window.signals.length`, &signals),
		); err != nil {
			t.Fatalf("404 %s: %v", reason, err)
		}
		if signals != want {
			t.Errorf("404 with reason %q: %d signalUnknownCredential calls, want %d", reason, signals, want)
		}
	}
}

// Asked for a step-up, adding a passkey runs one and sends its proof.
func (m *passkeyModuleLab) guardedAddStepsUp(t *testing.T) {
	var seq []string
	if err := chromedp.Do(m.ctx,
		chromedp.Navigate(m.origin+"/guarded"),
		passkeyWait(`!document.getElementById('add').hidden`),
		chromedp.Click(chromedp.CSS(`#add`)),
		// The add is done once it re-renders the page.
		passkeyWait(`window.navs.length === 1`),
		chromedp.Sleep(200*time.Millisecond),
		chromedptest.EvalInto(`window.bodies.filter(b => !b.startsWith('/auth/passkey/list')).map(b => b.split(' ')[0] + (b.includes('"proof":"p"') ? '+proof' : '') + (b.includes('"binding":"B"') ? '+binding' : ''))`, &seq),
	); err != nil {
		t.Fatalf("guarded add: %v", err)
	}
	want := []string{"/auth/passkey/register/options", "/auth/passkey/reauth/options", "/auth/passkey/reauth", "/auth/passkey/register/options+proof", "/auth/passkey/register+binding"}
	if !slices.Equal(seq, want) {
		t.Errorf("guarded add requests %v, want %v", seq, want)
	}
}

// A passkey that finished a held sign-in goes where the server says, and
// either button tells the server the page the reader was after.
func (m *passkeyModuleLab) firstPasskeyFinishesTheSignIn(t *testing.T) {
	var navs, sent []string
	if err := chromedp.Do(m.ctx,
		chromedp.Navigate(m.origin+"/held"),
		passkeyWait(`!document.getElementById('add').hidden && !document.getElementById('in').hidden`),
		chromedp.Click(chromedp.CSS(`#add`)),
		passkeyWait(`window.navs.length === 1`),
		chromedp.Click(chromedp.CSS(`#in`)),
		passkeyWait(`window.navs.length === 2`),
		chromedptest.EvalInto(`window.navs`, &navs),
		chromedptest.EvalInto(`window.bodies.map(b => b.split(' ')[0]).filter(b => b.includes('?next='))`, &sent),
	); err != nil {
		t.Fatalf("first passkey: %v", err)
	}
	if want := []string{"/work/7", "/app"}; !slices.Equal(navs, want) {
		t.Errorf("went to %v, want %v", navs, want)
	}
	if want := []string{"/auth/passkey/register?next=%2Fwork%2F7", "/auth/passkey/login?next=%2Fwork%2F7%3Fa%3D1%26b%3D2"}; !slices.Equal(sent, want) {
		t.Errorf("sent %v, want %v", sent, want)
	}
}

// num evaluates expr on a page once the module has run.
func (m *passkeyModuleLab) num(t *testing.T, page, setup, expr string, acts ...chromedp.Action[chromedp.Void]) int {
	t.Helper()
	var n int
	run := []chromedp.Action[chromedp.Void]{chromedp.Navigate(m.origin + page), passkeyWait(`!!window.__gofastr.loadedModules && window.__gofastr.loadedModules.passkey`)}
	if setup != "" {
		run = append(run, chromedp.Evaluate[chromedp.Void](setup))
	}
	run = append(run, acts...)
	run = append(run, chromedptest.EvalInto(expr, &n))
	if err := chromedp.Do(m.ctx, run...); err != nil {
		t.Fatalf("%s: %v", page, err)
	}
	return n
}

// autofillAndCeremonyRules reads one number per page: how the
// autofill request and the ceremonies share a page.
func (m *passkeyModuleLab) autofillAndCeremonyRules(t *testing.T) {
	// With the conditional request held pending, only the button's
	// sign-in can report the deleted passkey: it withdraws the request,
	// and its own 404 drops the passkey.
	if n := m.num(t, "/unknownauto", `window.loginReason = 'passkey_unknown_credential'`, `window.aborts * 10 + window.signals.length`,
		passkeyWait(`window.condGets === 1 && !document.getElementById('in').hidden`),
		chromedp.Click(chromedp.CSS(`#in`)), passkeyWait(`window.signals.length === 1`)); n != 11 {
		t.Errorf("button sign-in over a pending autofill: aborts*10+signals = %d, want 11", n)
	}

	// Two autofill fields on one page: one owns the conditional request.
	if n := m.num(t, "/two", "", `window.calls.filter(c => c.endsWith('/login/options')).length`, chromedp.Sleep(500*time.Millisecond)); n != 1 {
		t.Errorf("two autofill fields asked for %d conditional options, want 1", n)
	}

	// A second field that arrives while the first one's request waits
	// leaves it alone.
	if n := m.num(t, "/late", "", `window.calls.filter(c => c.endsWith('/login/options')).length * 10 + window.condGets`,
		passkeyWait(`window.condGets === 1`),
		chromedp.Evaluate[chromedp.Void](`const b = document.createElement('input'); b.setAttribute('data-passkey-autofill', '/auth'); document.body.appendChild(b); window.__gofastr._moduleScanners.passkey(document)`),
		chromedp.Sleep(500*time.Millisecond)); n != 11 {
		t.Errorf("a late second autofill field: options*10+gets = %d, want 11", n)
	}

	// The field went away while its options were on their way: no
	// conditional request starts for it.
	if n := m.num(t, "/gone", `document.getElementById('who').remove()`, `window.condGets`, chromedp.Sleep(800*time.Millisecond)); n != 0 {
		t.Errorf("a removed field's options started %d conditional requests", n)
	}

	// An endpoint failure shows once and is retried later, not at once.
	if n := m.num(t, "/flaky", "", `window.toasts.length * 100 + window.calls.filter(c => c.endsWith('/login/options')).length`, chromedp.Sleep(1500*time.Millisecond)); n/100 != 1 || n%100 > 2 {
		t.Errorf("autofill against a failing endpoint: %d toasts and %d requests in 1.5s, want 1 and at most 2", n/100, n%100)
	}

	// An autofill pick whose sign-in is still on its way holds the button:
	// one sign-in POST, one navigation.
	if n := m.num(t, "/racepick", "", `window.calls.filter(c => c === '/auth/passkey/login').length * 10 + window.navs.length`,
		passkeyWait(`window.calls.includes('/auth/passkey/login') && !document.getElementById('in').hidden`),
		chromedp.Click(chromedp.CSS(`#in`)), chromedp.Sleep(1200*time.Millisecond)); n != 11 {
		t.Errorf("button during an autofill sign-in: logins*10+navs = %d, want 11", n)
	}

	// A step-up waiting on the authenticator holds a second ceremony back.
	if n := m.num(t, "/serial", "", `(window.overlap ? 100 : 0) + window.creates`,
		passkeyWait(`!document.getElementById('re').hidden && !document.getElementById('add').hidden`),
		chromedp.Click(chromedp.CSS(`#re`)), chromedp.Click(chromedp.CSS(`#add`)),
		passkeyWait(`window.creates === 1`)); n != 1 {
		t.Errorf("an add during a pending step-up: overlap/creates = %d, want 1 (no overlap)", n)
	}

	// A list read that began before an add never signals its older list.
	if n := m.num(t, "/stale", "", `window.accepted.filter(l => l === 0).length * 10 + window.accepted.length`,
		passkeyWait(`!document.getElementById('add').hidden`),
		chromedp.Click(chromedp.CSS(`#add`)), chromedp.Sleep(1500*time.Millisecond)); n != 1 {
		t.Errorf("stale list signals: empty*10+total = %d, want only the fresh one (1)", n)
	}
}

// mountList adds a passkey list to #host and scans it.
var mountList = chromedp.Evaluate[chromedp.Void](`const l = document.createElement('div'); l.setAttribute('data-passkey-list', '/auth'); document.getElementById('host').appendChild(l); window.__gofastr._moduleScanners['passkey-manage'](document)`)

// A list read that starts during an add and answers before it ends,
// with the list from before the add, never signals.
// Gated: the list mounts while the authenticator holds the add, so it
// reads the old list; its answer arrives before the add settles.
func (m *passkeyModuleLab) listDuringAddNeverSignals(t *testing.T) {
	var during []int
	if err := chromedp.Do(m.ctx,
		chromedp.Navigate(m.origin+"/during"),
		passkeyWait(`!!window.__gofastr.loadedModules && !document.getElementById('add').hidden`),
		chromedp.Click(chromedp.CSS(`#add`)),
		passkeyWait(`!!window.releaseCreate`),
		mountList,
		passkeyWait(`window.calls.filter(c => c.endsWith('/passkey/list')).length === 1`),
		chromedp.Sleep(100*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`window.releaseCreate()`),
		passkeyWait(`!!window.releaseRegister`),
		chromedp.Sleep(100*time.Millisecond),
		chromedptest.EvalInto(`window.accepted.slice()`, &during),
	); err != nil {
		t.Fatalf("during: %v", err)
	}
	if len(during) != 0 {
		t.Errorf("a list read overlapping an add signalled %v before the add settled", during)
	}
	var after []int
	if err := chromedp.Do(m.ctx,
		chromedp.Evaluate[chromedp.Void](`window.releaseRegister()`),
		passkeyWait(`window.navs.length === 1`),
		chromedp.Sleep(100*time.Millisecond),
		chromedptest.EvalInto(`window.accepted`, &after),
	); err != nil {
		t.Fatalf("during, after release: %v", err)
	}
	if !slices.Equal(after, []int{1}) {
		t.Errorf("signals after the add %v, want the fresh list once ([1])", after)
	}
}

// cancelDuringAdd cancels the add's prompt while a list read is held,
// answering that read before the cancel or after it.
func (m *passkeyModuleLab) cancelDuringAdd(t *testing.T, answerFirst bool) {
	var calls int
	var signals []int
	steps := []chromedp.Action[chromedp.Void]{
		chromedp.Navigate(m.origin + "/cancel"),
		passkeyWait(`!!window.__gofastr.loadedModules && !document.getElementById('add').hidden`),
		chromedp.Click(chromedp.CSS(`#add`)),
		passkeyWait(`!!window.releaseCreate`),
		mountList,
		passkeyWait(`(window.listGates || []).length === 1`),
	}
	steps = append(steps, cancelOrder(answerFirst)...)
	steps = append(steps,
		passkeyWait(`window.calls.filter(c => c.endsWith('/passkey/list')).length === 2 && (window.listGates || []).length === 1`),
		chromedp.Evaluate[chromedp.Void](`window.listGates.shift()()`),
		passkeyWait(`window.accepted.length === 1`),
		chromedp.Sleep(100*time.Millisecond),
		chromedptest.EvalInto(`window.calls.filter(c => c.endsWith('/passkey/list')).length`, &calls),
		chromedptest.EvalInto(`window.accepted`, &signals),
	)
	if err := chromedp.Do(m.ctx, steps...); err != nil {
		t.Fatalf("cancel (answer first %v): %v", answerFirst, err)
	}
	if calls != 2 || !slices.Equal(signals, []int{0}) {
		t.Errorf("cancel (answer first %v): %d list reads, signals %v; want 2 reads and one signal from the second", answerFirst, calls, signals)
	}
}

// cancelOrder releases the held list read and cancels the prompt, in
// the order asked; answered first, the read must not signal.
func cancelOrder(answerFirst bool) []chromedp.Action[chromedp.Void] {
	release := chromedp.Evaluate[chromedp.Void](`window.listGates.shift()()`)
	cancel := chromedp.Evaluate[chromedp.Void](`window.releaseCreate('NotAllowedError')`)
	if !answerFirst {
		return []chromedp.Action[chromedp.Void]{cancel, chromedp.Sleep(100 * time.Millisecond), release}
	}
	var early []int
	return []chromedp.Action[chromedp.Void]{
		release, chromedp.Sleep(100 * time.Millisecond),
		chromedptest.EvalInto(`window.accepted.slice()`, &early), chromedp.Func(func(context.Context, *chromedp.Target) error {
			if len(early) != 0 {
				return fmt.Errorf("the list answer during the add signalled %v", early)
			}
			return nil
		}), cancel,
	}
}

// The proof goes as the button would have submitted it.
func (m *passkeyModuleLab) proofGoesAsTheButton(t *testing.T) {
	var submitted []string
	if err := chromedp.Do(m.ctx,
		chromedp.Navigate(m.origin+"/submitter"),
		passkeyWait(`!document.getElementById('re').hidden`),
		chromedp.Click(chromedp.CSS(`#re`)),
		passkeyWait(`window.submitted.length === 1`),
		chromedptest.EvalInto(`window.submitted`, &submitted),
	); err != nil {
		t.Fatalf("submitter: %v", err)
	}
	if submitted[0] != "op=close@"+m.origin+"/close|p" {
		t.Errorf("step-up form submitted as %q, want the button's own name, value and formaction", submitted[0])
	}
}

// The transport refuses another origin before the host fetch sees it.
func (m *passkeyModuleLab) sendRefusesOtherOrigin(t *testing.T) {
	var refused string
	if err := chromedp.Do(m.ctx,
		chromedp.Navigate(m.origin+"/send"),
		passkeyWait(`!!window.__gofastr._passkey`),
		chromedptest.EvalInto(`window.__gofastr._passkey.send('https://evil.example/passkey/list', {}).then(() => 'sent', (e) => e.message + '|' + window.calls.length)`, &refused,
			chromedp.EvalAwaitPromise),
	); err != nil {
		t.Fatalf("send: %v", err)
	}
	if refused != "Passkey request failed|0" {
		t.Errorf("off-origin send: %q, want refused with no fetch", refused)
	}
}
