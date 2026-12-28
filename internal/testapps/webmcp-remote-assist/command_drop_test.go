package main

import (
	"crypto/rand"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/clientip"
)

// applyCommand looked the session up under one lock and wrote to it under
// a second, so a sweep in between dropped the session and the write landed
// on the orphan while the caller got 200, not the 410 the nil branch
// promises (2026-10-27 E1). A 200 must mean the command reached a session
// that was still live: the drop then sees the write it answered for.
func TestCommandOnDroppedSessionIsGone(t *testing.T) {
	a := newAssistApp()
	const commanders = 8
	for i := 0; i < 3000; i++ {
		s := a.createSession()
		var wg sync.WaitGroup
		statuses := make(chan int, commanders)
		for range commanders {
			wg.Go(func() {
				_, st, _ := a.applyCommand(assistCommand{Session: s.id, Kind: cmdInstruction, Instruction: "look left"})
				statuses <- st
			})
		}
		var seqAtDrop uint64
		dropped := false
		for !dropped {
			a.mu.Lock()
			if s.seq >= commanders/2 {
				seqAtDrop = uint64(s.seq)
				a.dropLocked(s)
				dropped = true
			}
			a.mu.Unlock()
		}
		wg.Wait()
		close(statuses)
		ok := 0
		for st := range statuses {
			if st == http.StatusOK {
				ok++
			}
		}
		if uint64(ok) != seqAtDrop {
			t.Fatalf("iteration %d: %d commands answered 200, the session saw %d writes before it was dropped", i, ok, seqAtDrop)
		}
	}
}

func TestJoinTokenExchangesOnceEvenPastTheGuard(t *testing.T) {
	_, a := newTestApp(t)
	s := a.createSession()
	if _, _, ok := a.exchangeJoin(s.joinToken); !ok {
		t.Fatal("the first exchange failed")
	}
	if _, cookie, ok := a.exchangeJoin(s.joinToken); ok || cookie != "" {
		t.Fatal("a second exchange of the same token minted an operator cookie")
	}
}

func TestExpiredSupportCookieAuthorizesNothing(t *testing.T) {
	_, a := newTestApp(t)
	v := a.mintSupportCookie()
	req := httptest.NewRequest("GET", "/support", nil)
	req.AddCookie(&http.Cookie{Name: supportCookieName, Value: v})
	if !a.authorizeSupport(req) {
		t.Fatal("a fresh support cookie was refused")
	}
	a.mu.Lock()
	a.supporters[v] = time.Now().Add(-time.Second)
	a.mu.Unlock()
	if a.authorizeSupport(req) {
		t.Fatal("an expired support cookie authorized")
	}
}

func TestReadySignalOnlyFromSupport(t *testing.T) {
	_, app := newTestApp(t)
	session := app.createSession()
	if !app.relaySignal(session, roleSupport, signalMessage{To: roleOperator, Type: "ready"}) {
		t.Fatal("support readiness was refused")
	}
	if app.relaySignal(session, roleOperator, signalMessage{To: roleSupport, Type: "ready"}) {
		t.Fatal("operator spoofed support readiness")
	}
}

// The session cookie's Secure flag and the join link's scheme take
// X-Forwarded-Proto only from a proxy in AppConfig.TrustedProxies, the
// rule a reference app's authors copy.
func TestSecureRequestTrustsOnlyListedProxies(t *testing.T) {
	r := httptest.NewRequest("GET", "/support", nil) // RemoteAddr 192.0.2.1
	r.Header.Set("X-Forwarded-Proto", "https")
	s := &assistSession{joinToken: "tok"}
	if secureRequest(r) || !strings.HasPrefix(joinLink(r, s), "http://") {
		t.Fatalf("an unlisted peer's X-Forwarded-Proto counted: secure=%v link=%s", secureRequest(r), joinLink(r, s))
	}
	r = r.WithContext(clientip.WithTrusted(r.Context(), clientip.ParseProxies([]string{"192.0.2.0/24"})))
	if !secureRequest(r) || !strings.HasPrefix(joinLink(r, s), "https://") {
		t.Fatalf("a listed proxy's X-Forwarded-Proto did not count: secure=%v link=%s", secureRequest(r), joinLink(r, s))
	}
}

// ASSIST_TRUSTED_PROXIES reaches AppConfig.TrustedProxies, so the shipped
// binary behind the TLS proxy its README describes issues a Secure cookie.
func TestTrustedProxiesEnvReachesTheApp(t *testing.T) {
	for _, tc := range []struct {
		env  string
		want bool
	}{
		{"10.9.0.0/16, 192.0.2.1", true},
		{"", false},
	} {
		t.Setenv("ASSIST_TRUSTED_PROXIES", tc.env)
		app := buildApp()
		t.Cleanup(assist.stopJanitor)
		var secure bool
		app.Router().HandleFunc(http.MethodGet, "/__probe", func(w http.ResponseWriter, r *http.Request) { secure = secureRequest(r) })
		r := httptest.NewRequest(http.MethodGet, "/__probe", nil) // RemoteAddr 192.0.2.1
		r.Header.Set("X-Forwarded-Proto", "https")
		app.Router().ServeHTTP(httptest.NewRecorder(), r)
		if secure != tc.want {
			t.Fatalf("ASSIST_TRUSTED_PROXIES=%q: listed proxy's X-Forwarded-Proto counted = %v, want %v", tc.env, secure, tc.want)
		}
	}
}

// Pins: the session store is BOUNDED, the examples/site/demo_store.go
// shape — a hard LRU cap (maxLiveSessions=128) evicts on every create,
// and a background janitor (sweepExpired) reclaims expired sessions and
// support credentials so the 10-minute TTL is not only lazy.
//
// Surfaces: session.go::createSession (LRU insert + evictOverflowLocked),
// lookup (LRU refresh), sweepExpired/janitor (idle reclaim of sessions
// and supporters). Before the fix a support-key holder scripting
// POST /support/sessions grew the sessions map, the byToken map, and one
// resident channel goroutine per session without bound, and a session
// nobody revisited was NEVER dropped despite the TTL (dropLocked ran
// only on an exact-id revisit).

// TestSessionStoreBounded: 300 scripted POST /support/sessions from one
// logged-in support key. The store must hold at most the cap afterwards.
func TestSessionStoreBounded(t *testing.T) {
	srv, a := newTestApp(t)

	// Baseline first: a fresh app must start near-empty or the flood count
	// below proves nothing.
	a.mu.Lock()
	baseSessions := len(a.sessions)
	baseTokens := len(a.byToken)
	a.mu.Unlock()
	if baseSessions > 8 {
		t.Fatalf("setup broken: fresh app already holds %d sessions", baseSessions)
	}
	baseGoroutines := runtime.NumGoroutine()

	cookie := supportLogin(t, srv)

	const flood = 300
	const cap = 128
	admitted := 0
	for i := range flood {
		resp, err := noRedirectClient.Do(withCookie(t, srv, cookie, "POST", "/support/sessions", nil))
		if err != nil {
			t.Fatalf("setup broken: POST #%d: %v", i+1, err)
		}
		loc := resp.Header.Get("Location")
		code := resp.StatusCode
		resp.Body.Close()
		// The first POST against an empty store must succeed; later ones
		// may legitimately be refused once a cap exists (that is the fix,
		// not a setup failure).
		if i == 0 && (code != http.StatusSeeOther || !strings.HasPrefix(loc, "/support/session/")) {
			t.Fatalf("setup broken: first POST = %d -> %q, want 303 to the session page", code, loc)
		}
		if code == http.StatusSeeOther {
			admitted++
		}
	}

	a.mu.Lock()
	live := len(a.sessions)
	tokens := len(a.byToken)
	a.mu.Unlock()
	goroutines := runtime.NumGoroutine()
	t.Logf("flood=%d admitted=%d sessions=%d (baseline %d) byToken=%d (baseline %d) goroutines %d -> %d",
		flood, admitted, live, baseSessions, tokens, baseTokens, baseGoroutines, goroutines)

	if live > cap {
		t.Errorf("SECURITY: [webmcp-sessionstore-unbounded] %d POSTs to /support/sessions by one support-key holder left %d live sessions resident (bound %d): %d join-token entries and ~%d channel goroutines are held for sessions nobody will ever revisit — the store is a memory-exhaustion target a single valid credential can grow without limit",
			admitted, live, cap, tokens, goroutines-baseGoroutines)
	}
}

// TestSessionStoreSweepReclaims: the idle sweep half of the bound — an
// expired session and an expired support credential are both reclaimed
// by sweepExpired (what the janitor runs on a cadence), not left
// resident until an exact-id revisit.
func TestSessionStoreSweepReclaims(t *testing.T) {
	srv, a := newTestApp(t)

	// One live session via the real path, then backdate its expiry.
	cookie := supportLogin(t, srv)
	resp, err := noRedirectClient.Do(withCookie(t, srv, cookie, "POST", "/support/sessions", nil))
	if err != nil {
		t.Fatalf("setup broken: create session: %v", err)
	}
	resp.Body.Close()
	a.mu.Lock()
	var sid string
	for id, s := range a.sessions {
		sid = id
		s.expires = time.Now().Add(-time.Second) // idle beyond sessionTTL
	}
	// And one stale support credential past its cookieTTL.
	stale := "stale-support-credential"
	a.supporters[stale] = time.Now().Add(-time.Second)
	a.mu.Unlock()

	a.sweepExpired()
	a.mu.Lock()
	live, tokens := len(a.sessions), len(a.byToken)
	supporters := len(a.supporters)
	a.mu.Unlock()
	if live != 0 || tokens != 0 {
		t.Errorf("SECURITY: [webmcp-sessionstore-unbounded] sweepExpired left %d sessions and %d join tokens resident after expiry — the TTL must reclaim a session nobody revisits (channel goroutine, token entry, sockets), not only an exact-id lookup", live, tokens)
	}
	if a.supporterAlive(stale) {
		t.Errorf("SECURITY: [webmcp-sessionstore-unbounded] sweepExpired left an expired support credential resident (supporters=%d) — a 12h cookieTTL nothing sweeps is an unbounded map of client-minted state", supporters)
	}
	if a.lookup(sid) != nil {
		t.Error("SECURITY: [webmcp-sessionstore-unbounded] lookup returned a session whose expiry the sweep should have reclaimed")
	}
}

// supporterAlive reports whether a support credential is still resident.
func (a *assistApp) supporterAlive(v string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	_, ok := a.supporters[v]
	return ok
}

// sweepExpired dropped an expired support credential from the map and left
// its sockets open until the next frame or the idle re-check, so a socket
// kept receiving the session after the credential it was admitted on had
// expired. The sweep now closes every socket that credential owns.
func TestSweepClosesExpiredSupportSockets(t *testing.T) {
	srv, a := newTestApp(t)
	a.mu.Lock()
	a.recheckEvery = time.Hour // only the sweep may close it
	a.mu.Unlock()
	s := a.createSession()
	cookie := supportLogin(t, srv)
	ws := strictDialWS(t, srv, "/support/session/"+s.id+"/ws", fmt.Sprintf("%s=%s", cookie.Name, cookie.Value))
	defer ws.conn.Close()
	strictDrainWS(ws, 200*time.Millisecond)

	a.mu.Lock()
	a.supporters[cookie.Value] = time.Now().Add(-time.Second)
	a.mu.Unlock()
	a.sweepExpired()

	start := time.Now()
	for ws.recvText(3*time.Second) != nil {
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("SECURITY: the support socket stayed open after the sweep expired its credential")
	}
}

// The sweep closed a credential's sockets one after another, and each
// Close waits up to a second for the peer's Close frame. With peers that
// never answer, the fourth socket kept receiving the session about three
// seconds after its credential expired. Every close now starts at once.
func TestSweepClosesSocketsTogether(t *testing.T) {
	srv, a := newTestApp(t)
	a.mu.Lock()
	a.recheckEvery = time.Hour // only the sweep may close them
	a.mu.Unlock()
	cookie := supportLogin(t, srv)
	const n = 4
	conns := make([]*strictWS, n)
	for i := range conns {
		s := a.createSession()
		conns[i] = strictDialWS(t, srv, "/support/session/"+s.id+"/ws", fmt.Sprintf("%s=%s", cookie.Name, cookie.Value))
		defer conns[i].conn.Close()
		strictDrainWS(conns[i], 200*time.Millisecond)
	}

	a.mu.Lock()
	a.supporters[cookie.Value] = time.Now().Add(-time.Second)
	a.mu.Unlock()
	start := time.Now()
	a.sweepExpired()

	// recvText answers nil on the server's Close frame, which these
	// peers never answer, so every server-side Close waits its full
	// second for a reply.
	waits := make(chan time.Duration, n)
	for _, ws := range conns {
		go func() {
			for ws.recvText(5*time.Second) != nil {
			}
			waits <- time.Since(start)
		}()
	}
	for range n {
		if d := <-waits; d > 700*time.Millisecond {
			t.Fatalf("a socket got its Close %v after the sweep; want every close started at once", d)
		}
	}
}

// Every media frame took the shared mutex and fanned out an event, with no
// frame budget. Frames now pass a per-socket token bucket (battery/rtc's
// shape); a socket over it is closed. The limiter's clock is frozen and
// its rate small, so the bucket admits exactly its burst and the frame
// after it closes the socket, whatever the machine's speed.
func TestMediaFramesAreRateLimited(t *testing.T) {
	srv, a := newTestApp(t)
	const rate = 4
	frozen := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	a.mu.Lock()
	a.frameRate = rate
	a.frameClock = func() time.Time { return frozen }
	a.mu.Unlock()
	s := a.createSession()
	cookie := supportLogin(t, srv)
	ws := strictDialWS(t, srv, "/support/session/"+s.id+"/ws", fmt.Sprintf("%s=%s", cookie.Name, cookie.Value))
	defer ws.conn.Close()
	strictDrainWS(ws, 200*time.Millisecond)

	a.mu.Lock()
	before := s.seq
	a.mu.Unlock()

	// One write of many frames, so a server close mid-flood cannot fail
	// the write half-way through the test's own framing.
	const flood = 1000
	var buf []byte
	for i := range flood {
		buf = append(buf, maskedText(t, fmt.Sprintf(`{"kind":"media","up":%t}`, i%2 == 0))...)
	}
	start := time.Now()
	_, _ = ws.conn.Write(buf)
	for ws.recvText(3*time.Second) != nil {
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("the socket stayed open through a frame flood")
	}
	a.mu.Lock()
	published := s.seq - before
	a.mu.Unlock()
	// Each admitted media frame publishes one event; with no refill the
	// bucket admits its burst (2x rate) and nothing more.
	if published != 2*rate {
		t.Fatalf("%d of %d flood frames published; want exactly the burst, %d", published, flood, 2*rate)
	}
}

// maskedText frames payload as one masked client text frame.
func maskedText(t *testing.T, payload string) []byte {
	t.Helper()
	var mask [4]byte
	if _, err := rand.Read(mask[:]); err != nil {
		t.Fatal(err)
	}
	if len(payload) >= 126 {
		t.Fatalf("payload too long for a short frame: %d", len(payload))
	}
	out := []byte{0x81, byte(0x80 | len(payload))}
	out = append(out, mask[:]...)
	for i := range len(payload) {
		out = append(out, payload[i]^mask[i%4])
	}
	return out
}

// The assist socket checked its role cookie once, at the upgrade: a support
// credential that expired or was revoked afterwards kept relaying signals
// and receiving the session until the browser left (2026-10-27 bug bash,
// unrechecked). An idle ticker and every inbound frame re-run the role
// check and close the socket.
func TestWSClosesRevokedSupport(t *testing.T) {
	t.Run("idle", func(t *testing.T) { testWSClosesRevokedSupport(t, 20*time.Millisecond, false) })
	t.Run("on frame", func(t *testing.T) { testWSClosesRevokedSupport(t, time.Hour, true) })
}

func testWSClosesRevokedSupport(t *testing.T, every time.Duration, frame bool) {
	srv, a := newTestApp(t)
	a.mu.Lock()
	a.recheckEvery = every
	a.mu.Unlock()
	s := a.createSession()
	cookie := supportLogin(t, srv)
	ws := strictDialWS(t, srv, "/support/session/"+s.id+"/ws", fmt.Sprintf("%s=%s", cookie.Name, cookie.Value))
	defer ws.conn.Close()
	strictDrainWS(ws, 200*time.Millisecond)

	a.mu.Lock()
	delete(a.supporters, cookie.Value)
	a.mu.Unlock()
	if frame {
		ws.sendText(`{"kind":"media","up":true}`)
	}

	// recvText answers nil on a close frame, on EOF and on its deadline;
	// only the deadline takes the full wait.
	start := time.Now()
	for ws.recvText(3*time.Second) != nil {
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("SECURITY: the support socket stayed open after its credential was revoked")
	}
}
