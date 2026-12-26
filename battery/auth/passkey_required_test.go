package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/router"
)

type codeSender struct {
	email, code string
	sent        int
}

func (s *codeSender) SendSignInCode(_ context.Context, email, code string) error {
	s.email, s.code = email, code
	s.sent++
	return nil
}

// newRequiredFixture is the passkey fixture on an app whose RequiredFor names u-alice and not u-bob.
func newRequiredFixture(t *testing.T, rpID, origin string) (*passkeyFixture, *codeSender) {
	t.Helper()
	f := newPasskeyFixtureFor(t, rpID, origin)
	f.sink, f.mail, f.notices = &recordingSink{}, &stubEmailSender{}, &stubEmailSender{}
	f.mgr = New(AuthConfig{JWTSecret: "test-secret", AllowInMemoryStores: true, SessionTTL: time.Hour, SessionCookie: "session_id",
		MailAddressRateLimit: &RateLimiterConfig{MaxAttempts: 1000, Window: time.Minute, BlockDuration: time.Minute},
		UserStore:            f.mgr.UserStore(), AuditSink: f.sink})
	f.pk = NewPasskeyPlugin(PasskeyConfig{NoticeSender: f.notices, RPID: rpID, Origins: []string{origin}, OnSuccessURL: "/app", TwoFactorURL: "/step",
		RequiredFor: func(_ context.Context, userID string) (bool, error) { return userID == "u-alice", nil }})
	f.twofa = nil
	codes := &codeSender{}
	f.mgr.Use(NewCorePlugin().WithTwoFactorURL("/step"))
	f.mgr.Use(NewEmailCodePlugin(EmailCodeConfig{EmailSender: codes, TwoFactorURL: "/step"}))
	f.mgr.Use(f.pk)
	f.mgr.Use(NewPasswordResetPlugin(PasswordResetConfig{BaseURL: "https://example.com", EmailSender: f.mail}))
	if err := f.mgr.Init(nil); err != nil {
		t.Fatalf("Init: %v", err)
	}
	pk := f.pk
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = pk.OnStop(ctx)
	})
	f.r = router.New()
	f.mgr.RegisterRoutes(f.r)
	return f, codes
}

func required(t *testing.T) *passkeyFixture {
	f, _ := newRequiredFixture(t, "example.com", "https://example.com")
	return f
}

func (f *passkeyFixture) stored(t *testing.T, token string) *Session {
	t.Helper()
	sess, err := f.mgr.SessionStore().Get(context.Background(), token)
	if err != nil {
		t.Fatalf("session %q: %v", token, err)
	}
	return sess
}

// add runs both halves of a registration as the session cookie names.
func (f *passkeyFixture) add(t *testing.T, cookie, query string) (*fakeAuthenticator, *httptest.ResponseRecorder) {
	t.Helper()
	a := newFakeAuthenticator(t, coseAlgES256)
	ch := challengeOf(t, f.do(t, "POST", "/passkey/register/options", cookie, nil))
	return a, f.do(t, "POST", "/passkey/register"+query, cookie, registerBody(a, ch))
}

// The first passkey finishes the sign-in that waited for one, and every
// later sign-in waits for it, whatever proved the mailbox.
func TestPasskeyRequiredHoldsEverySignIn(t *testing.T) {
	f := required(t)
	held := f.session(t, "u-alice")
	if !f.stored(t, held).PendingTwoFactor {
		t.Fatal("alice signed in without a passkey")
	}
	if bob := f.session(t, "u-bob"); f.stored(t, bob).PendingTwoFactor {
		t.Error("RequiredFor does not name bob, and he waits for a passkey")
	}

	a, w := f.add(t, held, "?next=/work/7")
	if w.Code != http.StatusCreated || !strings.Contains(w.Body.String(), `"redirect":"/work/7"`) {
		t.Fatalf("first passkey: %d %s", w.Code, w.Body)
	}
	full := passkeySessionCookie(w)
	if s := f.stored(t, full); s.PendingTwoFactor || !s.TwoFactorVerified || s.UserID != "u-alice" {
		t.Fatalf("after the first passkey: %+v", s)
	}
	if _, err := f.mgr.SessionStore().Get(context.Background(), held); !errors.Is(err, ErrSessionNotFound) {
		t.Errorf("the held session outlived the sign-in it became: %v", err)
	}
	if w := f.do(t, "GET", "/passkey/list", full, nil); w.Code != http.StatusOK {
		t.Errorf("the released session cannot manage passkeys: %d", w.Code)
	}

	again := f.session(t, "u-alice")
	if !f.stored(t, again).PendingTwoFactor {
		t.Fatal("a later sign-in went without the passkey")
	}
	ch := challengeOf(t, f.do(t, "POST", "/passkey/login/options", again, nil))
	in := f.do(t, "POST", "/passkey/login?next=/work/8", again, loginBody(a, ch, "u-alice"))
	if in.Code != http.StatusOK || !strings.Contains(in.Body.String(), `"redirect":"/work/8"`) || strings.Contains(in.Body.String(), "two_factor_required") {
		t.Fatalf("passkey sign-in: %d %s", in.Code, in.Body)
	}
	if s := f.stored(t, passkeySessionCookie(in)); s.PendingTwoFactor || !s.TwoFactorVerified {
		t.Errorf("a passkey left the sign-in waiting: %+v", s)
	}
	if _, err := f.mgr.SessionStore().Get(context.Background(), again); !errors.Is(err, ErrSessionNotFound) {
		t.Errorf("the held session outlived the passkey sign-in: %v", err)
	}
}

// The page that finishes a sign-in asks which button to show.
func TestPasskeyWaiting(t *testing.T) {
	f := required(t)
	ask := func(cookie, who string, first bool) {
		t.Helper()
		r := httptest.NewRequest("GET", "/step", nil)
		if cookie != "" {
			r.AddCookie(&http.Cookie{Name: "session_id", Value: cookie})
		}
		if got, isFirst, err := f.pk.Waiting(r); err != nil || got != who || isFirst != first {
			t.Errorf("Waiting = %q %v %v, want %q %v", got, isFirst, err, who, first)
		}
	}
	held := f.session(t, "u-alice")
	ask("", "", false)
	ask(held, "u-alice", true)
	ask(f.session(t, "u-bob"), "", false)
	_, w := f.add(t, held, "")
	ask(passkeySessionCookie(w), "", false)
	ask(f.session(t, "u-alice"), "u-alice", false)
}

// A mailbox alone adds no second passkey, however the request is shaped.
func TestPasskeyRequiredMailboxCannotAddAnother(t *testing.T) {
	f := required(t)
	early, race := f.session(t, "u-alice"), f.session(t, "u-alice")
	// Its challenge is from before the first passkey, its answer from after.
	b := newFakeAuthenticator(t, coseAlgES256)
	ch := challengeOf(t, f.do(t, "POST", "/passkey/register/options", race, nil))
	if w := f.do(t, "POST", "/passkey/register/options", early, map[string]bool{"conditional": true}); w.Code != http.StatusForbidden {
		t.Errorf("a silent create stood in for the second step: %d %s", w.Code, w.Body)
	}
	if _, w := f.add(t, early, ""); w.Code != http.StatusCreated {
		t.Fatalf("first passkey: %d %s", w.Code, w.Body)
	}
	if w := f.do(t, "POST", "/passkey/register", race, registerBody(b, ch)); w.Code != http.StatusForbidden || passkeySessionCookie(w) != "" {
		t.Errorf("a second mailbox session added a passkey: %d %s", w.Code, w.Body)
	}
	held := f.session(t, "u-alice")
	for _, call := range []struct{ method, path string }{{"POST", "/passkey/register/options"}, {"GET", "/passkey/list"}, {"POST", "/passkey/reauth/options"},
		{"POST", "/passkey/rename"}, {"POST", "/passkey/delete"}} {
		if w := f.do(t, call.method, call.path, held, map[string]string{"id": "AQID", "name": "x"}); w.Code != http.StatusForbidden {
			t.Errorf("held session, %s: %d %s", call.path, w.Code, w.Body)
		}
	}
	if creds, _ := f.pk.store.ListPasskeys(context.Background(), "u-alice"); len(creds) != 1 {
		t.Errorf("%d passkeys, want 1", len(creds))
	}
}

// Of two first passkeys added at once one is stored, whichever handler got further.
func TestPasskeyRequiredFirstIsOne(t *testing.T) {
	f := required(t)
	var wg sync.WaitGroup
	codes := make([]int, 6)
	adds := make([]func(), len(codes))
	for i := range codes {
		held := f.session(t, "u-alice")
		a := newFakeAuthenticator(t, coseAlgES256)
		ch := challengeOf(t, f.do(t, "POST", "/passkey/register/options", held, nil))
		body := registerBody(a, ch)
		adds[i] = func() { codes[i] = f.do(t, "POST", "/passkey/register", held, body).Code }
	}
	for _, add := range adds {
		wg.Go(add)
	}
	wg.Wait()
	made := 0
	for _, c := range codes {
		if c == http.StatusCreated {
			made++
		} else if c != http.StatusForbidden {
			t.Errorf("a losing first passkey answered %d", c)
		}
	}
	if creds, _ := f.pk.store.ListPasskeys(context.Background(), "u-alice"); made != 1 || len(creds) != 1 {
		t.Errorf("%d answered 201 and %d are stored, want 1 and 1", made, len(creds))
	}
}

// lateStore runs before between the handler's look at the account's passkeys and its write.
type lateStore struct {
	PasskeyStore
	before func()
}

func (s lateStore) AddPasskey(ctx context.Context, cred PasskeyCredential, most int) error {
	s.before()
	return s.PasskeyStore.AddPasskey(ctx, cred, most)
}

// The write itself refuses a second first passkey, not only the look before it.
func TestPasskeyRequiredFirstIsOneAtTheWrite(t *testing.T) {
	f := required(t)
	base := f.pk.store
	f.pk.store = lateStore{base, func() {
		if err := base.AddPasskey(context.Background(), PasskeyCredential{ID: []byte("other"), UserID: "u-alice", CreatedAt: time.Now()}, 5); err != nil {
			t.Error(err)
		}
	}}
	if _, w := f.add(t, f.session(t, "u-alice"), ""); w.Code != http.StatusForbidden || passkeySessionCookie(w) != "" {
		t.Errorf("a passkey stored after the look: %d %s", w.Code, w.Body)
	}
	if creds, _ := base.ListPasskeys(context.Background(), "u-alice"); len(creds) != 1 {
		t.Errorf("%d passkeys, want 1", len(creds))
	}
}

// A silent create begun before the account had to have a passkey does not become its second step.
func TestPasskeyRequiredSilentCreateReleasesNothing(t *testing.T) {
	f := required(t)
	named := f.pk.config.RequiredFor
	f.pk.config.RequiredFor = func(context.Context, string) (bool, error) { return false, nil }
	sess := f.session(t, "u-alice")
	a := newFakeAuthenticator(t, coseAlgES256)
	ch := challengeOf(t, f.do(t, "POST", "/passkey/register/options", sess, map[string]bool{"conditional": true}))
	f.pk.config.RequiredFor = named
	if w := f.do(t, "POST", "/passkey/register", sess, registerBody(a, ch)); w.Code != http.StatusForbidden || passkeySessionCookie(w) != "" {
		t.Errorf("a silent create released the sign-in: %d %s", w.Code, w.Body)
	}
}

func TestPasskeyRequiredKeepsTheLast(t *testing.T) {
	f := required(t)
	a, w := f.add(t, f.session(t, "u-alice"), "")
	full := passkeySessionCookie(w)
	id := func(a *fakeAuthenticator) map[string]string { return map[string]string{"id": PasskeyID(a.credID)} }
	if w := f.do(t, "POST", "/passkey/delete", full, id(a)); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"reason":"passkey_last"`) {
		t.Fatalf("removing the only passkey: %d %s", w.Code, w.Body)
	}
	if _, w := f.add(t, full, ""); w.Code != http.StatusCreated || strings.Contains(w.Body.String(), "redirect") {
		t.Fatalf("a second passkey: %d %s", w.Code, w.Body)
	}
	if w := f.do(t, "POST", "/passkey/delete", full, id(a)); w.Code != http.StatusNoContent {
		t.Errorf("removing one of two: %d %s", w.Code, w.Body)
	}
	// Another request removes a passkey between this one's look and its delete.
	third, _ := f.add(t, full, "")
	f.pk.store = &racedPasskeys{f.pk.store.(*MemoryPasskeyStore), third.credID}
	left, _ := f.pk.store.ListPasskeys(context.Background(), "u-alice")
	other := slices.IndexFunc(left, func(c PasskeyCredential) bool { return string(c.ID) != string(third.credID) })
	if w := f.do(t, "POST", "/passkey/delete", full, map[string]string{"id": PasskeyID(left[other].ID)}); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"reason":"passkey_last"`) {
		t.Errorf("removing the last of two at once: %d %s", w.Code, w.Body)
	}
	// An account RequiredFor does not name may go without.
	b := f.enrol(t, "u-bob")
	if w := f.do(t, "POST", "/passkey/delete", f.session(t, "u-bob"), id(b)); w.Code != http.StatusNoContent {
		t.Errorf("bob removing his only passkey: %d %s", w.Code, w.Body)
	}
}

// racedPasskeys loses gone to another request just before a delete.
type racedPasskeys struct {
	*MemoryPasskeyStore
	gone []byte
}

func (s *racedPasskeys) DeletePasskeyButLast(ctx context.Context, userID string, id []byte) (bool, error) {
	if _, err := s.MemoryPasskeyStore.DeletePasskeyButLast(ctx, userID, s.gone); err != nil {
		return false, err
	}
	return s.MemoryPasskeyStore.DeletePasskeyButLast(ctx, userID, id)
}

// A reset proves the mailbox, which is what the passkey is there to outlast.
func TestPasskeyRequiredSurvivesAReset(t *testing.T) {
	f := required(t)
	if _, w := f.add(t, f.session(t, "u-alice"), ""); w.Code != http.StatusCreated {
		t.Fatalf("first passkey: %d", w.Code)
	}
	if w := f.do(t, "POST", "/forgot-password", "", map[string]string{"email": "alice@example.com"}); w.Code != http.StatusOK {
		t.Fatalf("forgot-password: %d %s", w.Code, w.Body)
	}
	_, mail := f.mail.snapshot()
	if w := f.do(t, "POST", "/reset-password", "", map[string]string{"token": extractTokenFromBody(mail), "password": "brandnewpw1"}); w.Code != http.StatusOK {
		t.Fatalf("reset-password: %d %s", w.Code, w.Body)
	}
	if creds, _ := f.pk.store.ListPasskeys(context.Background(), "u-alice"); len(creds) != 1 {
		t.Errorf("%d passkeys after a reset, want 1", len(creds))
	}
	if w := f.do(t, "POST", "/passkey/register/options", f.session(t, "u-alice"), nil); w.Code != http.StatusForbidden {
		t.Errorf("a reset opened the account to a new passkey: %d", w.Code)
	}
}

// RequiredFor failing holds the sign-in back rather than letting it through.
func TestPasskeyRequiredFailsClosed(t *testing.T) {
	f := required(t)
	a, _ := f.add(t, f.session(t, "u-alice"), "")
	full, _, err := f.pk.mintPasskeySession(context.Background(), "u-alice")
	if err != nil {
		t.Fatal(err)
	}
	f.pk.config.RequiredFor = func(context.Context, string) (bool, error) { return false, errors.New("down") }
	if _, _, err := f.mgr.MintSession(context.Background(), "u-alice", time.Hour); !errors.Is(err, ErrTwoFactorEnforcement) {
		t.Errorf("a sign-in went through without the answer: %v", err)
	}
	if w := f.login(t, a, "u-alice"); w.Code != http.StatusInternalServerError || passkeySessionCookie(w) != "" {
		t.Errorf("passkey sign-in: %d", w.Code)
	}
	if w := f.do(t, "POST", "/passkey/delete", full.Token, map[string]string{"id": PasskeyID(a.credID)}); w.Code != http.StatusInternalServerError {
		t.Errorf("removing the last passkey: %d", w.Code)
	}
}

// plainSessions is a session store that cannot hold a sign-in back.
type plainSessions struct{ SessionStore }

// plainPasskeys is a passkey store that cannot keep a last one.
type plainPasskeys struct{ PasskeyStore }

func TestPasskeyRequiredInit(t *testing.T) {
	who := func(context.Context, string) (bool, error) { return true, nil }
	boot := func(cfg PasskeyConfig, store SessionStore, more ...AuthPlugin) error {
		mgr := New(AuthConfig{JWTSecret: "s", AllowInMemoryStores: true, SessionTTL: time.Hour, SessionCookie: "sid", UserStore: newMemoryUserStore(), SessionStore: store})
		cfg.NoAddedNotice, cfg.RPID, cfg.Origins = true, "example.com", []string{"https://example.com"}
		mgr.Use(NewPasskeyPlugin(cfg))
		for _, p := range more {
			mgr.Use(p)
		}
		return mgr.Init(nil)
	}
	mail := func(at string) AuthPlugin {
		return NewEmailCodePlugin(EmailCodeConfig{EmailSender: &codeSender{}, TwoFactorURL: at})
	}
	for name, c := range map[string]struct {
		err  error
		says string
	}{
		"no page of its own":      {boot(PasskeyConfig{RequiredFor: who}, nil), "PasskeyConfig.TwoFactorURL"},
		"no page for a code":      {boot(PasskeyConfig{RequiredFor: who, TwoFactorURL: "/step"}, nil, mail("")), "EmailCodeConfig.TwoFactorURL"},
		"beside a 2FA plugin":     {boot(PasskeyConfig{RequiredFor: who, TwoFactorURL: "/step"}, nil, NewTwoFAPlugin(TwoFAConfig{})), "cannot run next to"},
		"passkeys it can empty":   {boot(PasskeyConfig{RequiredFor: who, TwoFactorURL: "/step", Store: plainPasskeys{NewMemoryPasskeyStore()}}, nil), "PasskeyLastKeeper"},
		"a store that holds none": {boot(PasskeyConfig{RequiredFor: who, TwoFactorURL: "/step"}, plainSessions{NewMemorySessionStore()}), "SessionPendingMarker"},
	} {
		if c.err == nil || !strings.Contains(c.err.Error(), c.says) {
			t.Errorf("%s: Init = %v, want it to name %s", name, c.err, c.says)
		}
	}
	if err := boot(PasskeyConfig{RequiredFor: who, TwoFactorURL: "/step"}, nil, mail("/step")); err != nil {
		t.Errorf("a complete setup: %v", err)
	}
	// Passkeys nobody has to have ask nothing of the other sign-ins.
	if err := boot(PasskeyConfig{}, nil, mail("")); err != nil {
		t.Errorf("without RequiredFor: %v", err)
	}
}

// A held mailed sign-in keeps the page the reader was after, and only a path of this app.
func TestPasskeyRequiredCarriesNext(t *testing.T) {
	f, codes := newRequiredFixture(t, "example.com", "https://example.com")
	send := func(path string, in url.Values, jar []*http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "https://example.com/auth"+path, strings.NewReader(in.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		for _, c := range jar {
			req.AddCookie(c)
		}
		w := httptest.NewRecorder()
		f.r.ServeHTTP(w, req)
		return w
	}
	for next, want := range map[string]string{"/work/7?tab=a": "/step?next=%2Fwork%2F7%3Ftab%3Da", "//evil.example": "/step", "": "/step"} {
		asked := send("/email-code/send", url.Values{"email": {"alice@example.com"}}, nil)
		code := codes.code
		w := send("/email-code/verify", url.Values{"code": {code}, "next": {next}}, asked.Result().Cookies())
		if got := w.Header().Get("Location"); w.Code != http.StatusSeeOther || got != want {
			t.Errorf("next %q: %d to %q, want %q", next, w.Code, got, want)
		}
	}
	a, _ := f.add(t, f.session(t, "u-alice"), "")
	ch := challengeOf(t, f.do(t, "POST", "/passkey/login/options", "", nil))
	if w := f.do(t, "POST", "/passkey/login?next=//evil.example", "", loginBody(a, ch, "u-alice")); !strings.Contains(w.Body.String(), `"redirect":"/app"`) {
		t.Errorf("a passkey sign-in was sent to another site: %s", w.Body)
	}
}
