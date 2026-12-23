package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/router"
)

type invitedMail struct{ to, body string }

// mailTap is both mail senders; every send lands on ch.
type mailTap struct{ ch chan invitedMail }

func (m mailTap) SendMagicLink(_ context.Context, to, link string) error {
	m.ch <- invitedMail{to, link}
	return nil
}

func (m mailTap) SendSignInCode(_ context.Context, to, code string) error {
	m.ch <- invitedMail{to, code}
	return nil
}

func (m mailTap) one(t *testing.T) invitedMail {
	t.Helper()
	select {
	case got := <-m.ch:
		return got
	case <-time.After(5 * time.Second):
		t.Fatal("no mail arrived")
		return invitedMail{}
	}
}

type inviteOnlyRig struct {
	mgr   *AuthManager
	users *memoryUserStore
	links *MagicLinkPlugin
	mail  mailTap
	r     *router.Router
}

func newInviteOnlyRig(t *testing.T) *inviteOnlyRig {
	t.Helper()
	f := &inviteOnlyRig{users: newMemoryUserStore(), mail: mailTap{ch: make(chan invitedMail, 8)}}
	f.mgr = New(AuthConfig{
		JWTSecret: "invite-only-test-secret", SessionTTL: time.Hour, SessionCookie: "session_id",
		UserStore: f.users, AllowInMemoryStores: true, InviteOnly: true,
		MailAddressRateLimit: &RateLimiterConfig{MaxAttempts: 1000, Window: time.Minute, BlockDuration: time.Minute},
	})
	f.links = NewMagicLinkPlugin(MagicLinkConfig{BaseURL: "https://app.test", EmailSender: f.mail, OnSuccessURL: "/home"})
	f.mgr.Use(NewCorePlugin())
	f.mgr.Use(f.links)
	f.mgr.Use(NewEmailCodePlugin(EmailCodeConfig{EmailSender: f.mail, OnSuccessURL: "/home"}))
	if err := f.mgr.Init(nil); err != nil {
		t.Fatal(err)
	}
	f.r = router.New()
	f.mgr.RegisterRoutes(f.r)
	t.Cleanup(func() { _ = f.mgr.OnStop(context.Background()) })
	return f
}

func (f *inviteOnlyRig) invite(t *testing.T, email string) {
	t.Helper()
	if _, err := f.users.CreateUser(context.Background(), email, "x", []string{"user"}); err != nil {
		t.Fatal(err)
	}
}

func (f *inviteOnlyRig) do(method, target, contentType, body string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	f.r.ServeHTTP(rec, req)
	return rec
}

func hasAccount(t *testing.T, s *memoryUserStore, email string) bool {
	t.Helper()
	_, _, err := s.FindByEmail(context.Background(), email)
	if err != nil && !errors.Is(err, ErrUserNotFound) {
		t.Fatal(err)
	}
	return err == nil
}

func TestInviteOnlyMailsAccountsOnly(t *testing.T) {
	for _, tc := range []struct{ name, path string }{
		{"link", "/auth/magic-link/send"},
		{"code", "/auth/email-code/send"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newInviteOnlyRig(t)
			f.invite(t, "elena@client.test")
			stranger := f.do(http.MethodPost, tc.path, "application/json", `{"email":"stranger@else.test"}`)
			invited := f.do(http.MethodPost, tc.path, "application/json", `{"email":"elena@client.test"}`)
			if stranger.Code != http.StatusOK || stranger.Code != invited.Code || stranger.Body.String() != invited.Body.String() {
				t.Fatalf("answers differ: stranger %d %s, invited %d %s", stranger.Code, stranger.Body, invited.Code, invited.Body)
			}
			if got := f.mail.one(t); got.to != "elena@client.test" {
				t.Fatalf("mailed %q", got.to)
			}
			select {
			case got := <-f.mail.ch:
				t.Fatalf("a second mail went to %q", got.to)
			case <-time.After(50 * time.Millisecond):
			}
			if hasAccount(t, f.users, "stranger@else.test") {
				t.Fatal("send created an account")
			}
		})
	}
}

// slowTap blocks every send, so an answer that waits for the mail never comes.
type slowTap struct{ release chan struct{} }

func (s slowTap) SendMagicLink(context.Context, string, string) error { <-s.release; return nil }

func TestInviteOnlyAnswersBeforeTheMailIsSent(t *testing.T) {
	f := newInviteOnlyRig(t)
	f.invite(t, "elena@client.test")
	slow := slowTap{release: make(chan struct{})}
	f.links.config.EmailSender = slow
	defer close(slow.release)
	done := make(chan int, 1)
	go func() {
		done <- f.do(http.MethodPost, "/auth/magic-link/send", "application/json", `{"email":"elena@client.test"}`).Code
	}()
	select {
	case code := <-done:
		if code != http.StatusOK {
			t.Fatalf("status %d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("send waited for the mail, so its timing tells who has an account")
	}
}

func TestInviteOnlyRedeemCreatesNoAccount(t *testing.T) {
	f := newInviteOnlyRig(t)
	token, err := createPurposeToken(context.Background(), f.links.tokenStore, purposeMagicLink, "stranger@else.test", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	rec := f.do(http.MethodPost, "/auth/magic-link/verify", formType, "token="+token)
	if rec.Code != http.StatusUnauthorized || len(rec.Result().Cookies()) != 0 {
		t.Fatalf("status %d, cookies %v", rec.Code, rec.Result().Cookies())
	}
	if hasAccount(t, f.users, "stranger@else.test") {
		t.Fatal("redeem created an account")
	}
}

func TestInviteOnlyDoesNotMountRegister(t *testing.T) {
	f := newInviteOnlyRig(t)
	rec := f.do(http.MethodPost, "/auth/register", "application/json", `{"email":"stranger@else.test","password":"long-enough-1"}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status %d, want 404", rec.Code)
	}
	if hasAccount(t, f.users, "stranger@else.test") {
		t.Fatal("register created an account")
	}
}

func TestInviteOnlyRefusesOAuthNewcomer(t *testing.T) {
	users := newMemoryUserStore()
	mgr := New(AuthConfig{DevMode: true, UserStore: users, InviteOnly: true})
	p := &OAuth2Plugin{mgr: mgr}
	info := &OAuth2UserInfo{Provider: "google", ID: "g-1", Email: "stranger@else.test", EmailVerified: true}
	if _, _, err := p.resolveOAuthUser(context.Background(), users, info); !errors.Is(err, errNotInvited) {
		t.Fatalf("err = %v, want errNotInvited", err)
	}
	if hasAccount(t, users, info.Email) {
		t.Fatal("OAuth created an account")
	}
	rec := httptest.NewRecorder()
	p.refuseResolution(rec, httptest.NewRequest(http.MethodGet, "/", nil), "google", info, errNotInvited)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"reason":"not_invited"`) {
		t.Fatalf("answer %d %s", rec.Code, rec.Body)
	}
}

func TestCreateLinkSignsInAndLandsOnNext(t *testing.T) {
	f := newInviteOnlyRig(t)
	f.invite(t, "elena@client.test")
	link, err := f.links.CreateLink(context.Background(), " Elena@Client.test ", MagicLinkOptions{TTL: 48 * time.Hour, Next: "/work/WR-104"})
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(link)
	if err != nil || u.Host != "app.test" {
		t.Fatalf("link %q: %v", link, err)
	}
	page := f.do(http.MethodGet, u.RequestURI(), "", "")
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "next=%2Fwork%2FWR-104") {
		t.Fatalf("the confirmation form dropped next: %d %s", page.Code, page.Body)
	}
	form := url.Values{"token": {u.Query().Get("token")}}.Encode()
	rec := f.do(http.MethodPost, "/auth/magic-link/verify?next=%2Fwork%2FWR-104", formType, form)
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/work/WR-104" {
		t.Fatalf("landed on %d %q", rec.Code, rec.Header().Get("Location"))
	}
}

func TestCreateLinkRefusals(t *testing.T) {
	f := newInviteOnlyRig(t)
	f.invite(t, "elena@client.test")
	ctx := context.Background()
	if _, err := f.links.CreateLink(ctx, "stranger@else.test", MagicLinkOptions{}); !errors.Is(err, errNotInvited) {
		t.Fatalf("an address without an account: %v", err)
	}
	if _, err := f.links.CreateLink(ctx, "elena@client.test", MagicLinkOptions{Next: "https://evil.test/"}); err == nil {
		t.Fatal("an off-site Next was accepted")
	}
	if _, err := f.links.CreateLink(ctx, "", MagicLinkOptions{}); err == nil {
		t.Fatal("an empty address was accepted")
	}
	if _, err := NewMagicLinkPlugin(MagicLinkConfig{}).CreateLink(ctx, "elena@client.test", MagicLinkOptions{}); err == nil {
		t.Fatal("CreateLink before Init was accepted")
	}
}

func TestWithdrawMailedSignIns(t *testing.T) {
	f := newInviteOnlyRig(t)
	f.invite(t, "elena@client.test")
	f.invite(t, "devon@client.test")
	ctx := context.Background()
	open := func(email string) func() int {
		link, err := f.links.CreateLink(ctx, email, MagicLinkOptions{})
		if err != nil {
			t.Fatal(err)
		}
		u, _ := url.Parse(link)
		form := url.Values{"token": {u.Query().Get("token")}}.Encode()
		return func() int { return f.do(http.MethodPost, "/auth/magic-link/verify", formType, form).Code }
	}
	hers, theirs := open("elena@client.test"), open("devon@client.test")
	sent := f.do(http.MethodPost, "/auth/email-code/send", "application/json", `{"email":"elena@client.test"}`)
	code := f.mail.one(t).body

	if err := f.mgr.WithdrawMailedSignIns(ctx, "her-id", " Elena@Client.test "); err != nil {
		t.Fatal(err)
	}
	if got := hers(); got != http.StatusUnauthorized {
		t.Errorf("a withdrawn link answers %d", got)
	}
	if got := f.do(http.MethodPost, "/auth/email-code/verify", "application/json", `{"code":"`+code+`"}`, sent.Result().Cookies()...).Code; got != http.StatusUnauthorized {
		t.Errorf("a withdrawn code answers %d", got)
	}
	if got := theirs(); got != http.StatusFound {
		t.Errorf("another address lost its link: %d", got)
	}
	for name, store := range map[string]MagicLinkTokenStore{
		"withdraw a link": struct{ MagicLinkTokenStore }{NewMemoryMagicLinkTokenStore()},
		"read a link first": struct {
			MagicLinkTokenStore
			MagicLinkTokenPurger
		}{NewMemoryMagicLinkTokenStore(), NewMemoryMagicLinkTokenStore()},
	} {
		f.links.tokenStore = store
		if err := f.mgr.WithdrawMailedSignIns(ctx, "her-id", "elena@client.test"); err == nil {
			t.Errorf("a store that cannot %s was not reported", name)
		}
	}
}

// afterRedeem runs hook between the redeem of a token and what the sign-in does next.
type afterRedeem struct {
	*MemoryMagicLinkTokenStore
	hook func()
}

func (s *afterRedeem) RedeemToken(ctx context.Context, token string) (string, error) {
	got, err := s.MemoryMagicLinkTokenStore.RedeemToken(ctx, token)
	if hook := s.hook; hook != nil {
		s.hook = nil
		hook()
	}
	return got, err
}

func (f *inviteOnlyRig) withdraw(t *testing.T, email string) {
	t.Helper()
	if err := f.mgr.WithdrawMailedSignIns(context.Background(), "her-id", email); err != nil {
		t.Error(err)
	}
}

// underWay is a mailed sign-in for who whose store runs hook right after the redeem.
func underWay(t *testing.T, open bool, flow, who string) (f *inviteOnlyRig, store *afterRedeem, finish func() *httptest.ResponseRecorder) {
	t.Helper()
	f = newInviteOnlyRig(t)
	f.mgr.config.InviteOnly = !open
	f.invite(t, who)
	code, _ := f.mgr.Plugin("email-code")
	store = &afterRedeem{MemoryMagicLinkTokenStore: NewMemoryMagicLinkTokenStore()}
	f.links.tokenStore = store
	code.(*EmailCodePlugin).tokenStore, code.(*EmailCodePlugin).peeker = store, store
	if flow == "code" {
		cookies := f.do(http.MethodPost, "/auth/email-code/send", "application/json", `{"email":"`+who+`"}`).Result().Cookies()
		body := `{"code":"` + f.mail.one(t).body + `"}`
		return f, store, func() *httptest.ResponseRecorder {
			return f.do(http.MethodPost, "/auth/email-code/verify", "application/json", body, cookies...)
		}
	}
	link, err := f.links.CreateLink(context.Background(), who, MagicLinkOptions{})
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(link)
	body := url.Values{"token": {u.Query().Get("token")}}.Encode()
	return f, store, func() *httptest.ResponseRecorder {
		return f.do(http.MethodPost, "/auth/magic-link/verify", formType, body)
	}
}

// A sign-in caught between its redeem and its lookup does not reach the account the address went to next.
func TestWithdrawReachesASignInUnderWay(t *testing.T) {
	const who = "elena@client.test"
	try := func(open bool, flow, next string) {
		t.Run(fmt.Sprintf("open=%v/%s/%s", open, flow, next), func(t *testing.T) {
			f, store, finish := underWay(t, open, flow, who)
			end := func() {
				f.users.mu.Lock()
				defer f.users.mu.Unlock()
				delete(f.users.byID, f.users.users[who].user.GetID())
				delete(f.users.users, who)
			}
			store.hook = map[string]func(){
				"a new account": func() { end(); f.withdraw(t, who); f.invite(t, who) },
				"no account":    func() { end(); f.withdraw(t, who) },
			}[next]
			rec := finish()
			signedIn := cookieNamed(rec.Result().Cookies(), "session_id") != nil
			if want := next == "nothing"; signedIn != want || !want && rec.Code != http.StatusUnauthorized {
				t.Errorf("answered %d, signed in %v, want %v", rec.Code, signedIn, want)
			}
		})
	}
	for _, next := range []string{"nothing", "a new account", "no account"} {
		try(false, "link", next)
		try(false, "code", next)
		try(true, "link", next)
		try(true, "code", next)
	}
}

func TestMagicLinkVerifyIgnoresOffSiteNext(t *testing.T) {
	f := newInviteOnlyRig(t)
	f.invite(t, "elena@client.test")
	link, err := f.links.CreateLink(context.Background(), "elena@client.test", MagicLinkOptions{})
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(link)
	form := url.Values{"token": {u.Query().Get("token")}}.Encode()
	rec := f.do(http.MethodPost, "/auth/magic-link/verify?next=%2F%2Fevil.test", formType, form)
	if got := rec.Header().Get("Location"); got != "/home" {
		t.Fatalf("landed on %q, want OnSuccessURL", got)
	}
}

func TestMagicLinkRefusalGoesToOnFailureURL(t *testing.T) {
	f := newInviteOnlyRig(t)
	f.invite(t, "elena@client.test")
	f.links.config.OnFailureURL = "/sign-in?from=link"
	link, err := f.links.CreateLink(context.Background(), "elena@client.test", MagicLinkOptions{})
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(link)
	form := url.Values{"token": {u.Query().Get("token")}}.Encode()
	if got := f.do(http.MethodPost, u.Path, formType, form).Header().Get("Location"); got != "/home" {
		t.Fatalf("a good link landed on %q", got)
	}
	for name, rec := range map[string]*httptest.ResponseRecorder{
		"open a used link":    f.do(http.MethodGet, u.RequestURI(), "", ""),
		"confirm a used link": f.do(http.MethodPost, u.Path, formType, form),
		"open without token":  f.do(http.MethodGet, u.Path, "", ""),
	} {
		at, err := url.Parse(rec.Header().Get("Location"))
		if err != nil || rec.Code != http.StatusSeeOther || at.Path != "/sign-in" || at.Query().Get("from") != "link" || at.Query().Get("error") == "" {
			t.Errorf("%s: %d to %q", name, rec.Code, rec.Header().Get("Location"))
		}
		if len(rec.Result().Cookies()) != 0 || rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: cookies %v, Cache-Control %q", name, rec.Result().Cookies(), rec.Header().Get("Cache-Control"))
		}
	}
	f.links.config.OnFailureURL = ""
	if rec := f.do(http.MethodGet, u.RequestURI(), "", ""); rec.Code != http.StatusUnauthorized {
		t.Errorf("without OnFailureURL: %d", rec.Code)
	}
}

func TestMagicLinkInitRefusesOffSiteOnFailureURL(t *testing.T) {
	for _, to := range []string{"https://evil.test/", "//evil.test", "sign-in"} {
		if err := NewMagicLinkPlugin(MagicLinkConfig{BaseURL: "https://app.test", OnFailureURL: to}).Init(New(AuthConfig{DevMode: true})); err == nil || !strings.Contains(err.Error(), "OnFailureURL") {
			t.Errorf("OnFailureURL %q: %v", to, err)
		}
	}
}

func TestEmailCodeRefusalGoesToOnFailureURL(t *testing.T) {
	mgr := New(AuthConfig{DevMode: true, JWTSecret: "on-failure-test-secret", UserStore: newMemoryUserStore(), AllowInMemoryStores: true})
	mgr.Use(NewEmailCodePlugin(EmailCodeConfig{EmailSender: mailTap{ch: make(chan invitedMail, 1)}, OnFailureURL: "/sign-in/code"}))
	if err := mgr.Init(nil); err != nil {
		t.Fatal(err)
	}
	r := router.New()
	mgr.RegisterRoutes(r)
	req := httptest.NewRequest(http.MethodPost, "/auth/email-code/verify", strings.NewReader("code=12345678&next=%2Fwork"))
	req.Header.Set("Content-Type", formType)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if got := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || got != "/sign-in/code?error=invalid_code&next=%2Fwork" {
		t.Errorf("a wrong code with no Referer went to %d %q", rec.Code, got)
	}
	code, _ := mgr.Plugin("email-code")
	code.(*EmailCodePlugin).verifyLimit = NewRateLimiter(RateLimiterConfig{MaxAttempts: 1, Window: time.Minute, BlockDuration: time.Minute})
	for range 2 {
		req = httptest.NewRequest(http.MethodPost, "/auth/email-code/verify", strings.NewReader("code=12345678&next=%2Fwork"))
		req.Header.Set("Content-Type", formType)
		rec = httptest.NewRecorder()
		r.ServeHTTP(rec, req)
	}
	if got := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || got != "/sign-in/code?error=rate_limit&next=%2Fwork" {
		t.Errorf("a try over the limit went to %d %q", rec.Code, got)
	}
	bad := NewEmailCodePlugin(EmailCodeConfig{OnFailureURL: "https://evil.test/"})
	if err := bad.Init(New(AuthConfig{DevMode: true, JWTSecret: "x", AllowInMemoryStores: true})); err == nil || !strings.Contains(err.Error(), "OnFailureURL") {
		t.Errorf("an off-site OnFailureURL was accepted: %v", err)
	}
}

func TestEmailCodeFormKeepsNext(t *testing.T) {
	f := newInviteOnlyRig(t)
	f.invite(t, "elena@client.test")
	sent := f.do(http.MethodPost, "/auth/email-code/send", formType, "email=elena%40client.test&next=%2Fcode")
	if sent.Code != http.StatusSeeOther {
		t.Fatalf("send: %d", sent.Code)
	}
	code := f.mail.one(t).body
	wrong := httptest.NewRequest(http.MethodPost, "/auth/email-code/verify", strings.NewReader("code=nope&next=%2Fwork"))
	wrong.Header.Set("Content-Type", formType)
	wrong.Header.Set("Referer", "http://example.com/code?next=/work")
	wrong.AddCookie(sent.Result().Cookies()[0])
	rec := httptest.NewRecorder()
	f.r.ServeHTTP(rec, wrong)
	if got := rec.Header().Get("Location"); !strings.HasPrefix(got, "/code?error=") || !strings.HasSuffix(got, "&next=%2Fwork") {
		t.Fatalf("a wrong code went to %q, without next", got)
	}
	ok := f.do(http.MethodPost, "/auth/email-code/verify", formType, "code="+code+"&next=%2Fwork", sent.Result().Cookies()...)
	if ok.Code != http.StatusSeeOther || ok.Header().Get("Location") != "/work" {
		t.Fatalf("landed on %d %q", ok.Code, ok.Header().Get("Location"))
	}
}
