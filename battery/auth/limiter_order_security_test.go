package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/router"
)

const deadToken = "deadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeef" // not-a-secret: an unverifiable fixture token

const (
	jsonType = "application/json"
	textType = "text/plain"
	formType = "application/x-www-form-urlencoded"
)

// probeCall is one request from the victim's address. crossSite makes it
// a post from another origin; withSession rides the victim's cookie
// along, as it would from a sibling origin, where SameSite=Strict still sends it.
type probeCall struct {
	method, path, body, ctype string
	withSession, crossSite    bool
}

func post(path, body, ctype string) probeCall {
	return probeCall{method: http.MethodPost, path: path, body: body, ctype: ctype}
}

func get(path string) probeCall { return probeCall{method: http.MethodGet, path: path} }

func (c probeCall) withCookie() probeCall { c.withSession = true; return c }

func (c probeCall) fromOtherSite() probeCall { c.crossSite = true; return c }

func form(fields url.Values) string { return fields.Encode() }

func probeDo(r *router.Router, session string, c probeCall) *httptest.ResponseRecorder {
	req := httptest.NewRequest(c.method, c.path, strings.NewReader(c.body))
	if c.ctype != "" {
		req.Header.Set("Content-Type", c.ctype)
	}
	if c.withSession && session != "" {
		req.Header.Set("Cookie", "session_id="+session)
	}
	switch {
	case c.crossSite:
		req.Header.Set("Origin", "https://evil.example")
		req.Host = "app.example"
	default:
		// A browser always sends Fetch Metadata; without it a cookieless GET
		// gets the same-site hop page instead of the route's own answer.
		req.Header.Set("Sec-Fetch-Site", "same-origin")
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func probeResetRoutes(t *testing.T) (*router.Router, string) {
	_, r := setupDefaultResetRouter(t)
	return r, ""
}

func probeMagicRoutes(t *testing.T) (*router.Router, string) {
	return setupDefaultMagicRouter(t), ""
}

func probeCodeRoutes(t *testing.T) (*router.Router, string) {
	return newEmailCodeFixture(t, emailCodeOpts{}).r, ""
}

func probeEnrolRoutes(t *testing.T) (*router.Router, string) {
	_, r, s := setupTwoFAEnrollment(t)
	return r, s
}

func probeChallengeRoutes(t *testing.T) (*router.Router, string) {
	f := newChallengeFixture(t, TwoFAConfig{})
	r := router.New()
	f.mgr.RegisterRoutes(r)
	return r, f.login()
}

// probeVerifyRig has core and email-verification, one user (u-1,
// alice@example.com) and the sender that receives its links.
type probeVerifyRig struct {
	store  *userStoreWithPassword
	plugin *EmailVerificationPlugin
	mails  *stubEmailSender
	r      *router.Router
}

func newProbeVerifyRig(t *testing.T) *probeVerifyRig {
	t.Helper()
	g := &probeVerifyRig{store: newUserStoreWithPassword(), mails: &stubEmailSender{}}
	g.plugin = NewEmailVerificationPlugin(EmailVerificationConfig{BaseURL: "http://localhost", EmailSender: g.mails})
	mgr := New(AuthConfig{
		JWTSecret:           "test-secret",
		AllowInMemoryStores: true,
		SessionCookie:       "session_id",
		SessionTTL:          time.Hour,
		UserStore:           g.store,
	})
	mgr.Use(NewCorePlugin())
	mgr.Use(g.plugin)
	if err := mgr.Init(nil); err != nil {
		t.Fatalf("Init: %v", err)
	}
	hash, err := HashPassword("password123")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	user := &BasicUser{ID: "u-1", Email: "alice@example.com", Roles: []string{"user"}}
	g.store.users["alice@example.com"] = &storeEntry{user: user, hash: hash}
	g.store.byID[user.ID] = g.store.users["alice@example.com"]
	g.r = mountRoutes(mgr)
	return g
}

func (g *probeVerifyRig) routes(t *testing.T) (*router.Router, string) {
	return g.r, loginP17(t, g.r)
}

func probeVerifyRoutes(t *testing.T) (*router.Router, string) {
	return newProbeVerifyRig(t).routes(t)
}

func probePasswordRoutes(t *testing.T) (*router.Router, string) {
	t.Helper()
	store := newUserStoreWithPassword()
	mgr := New(AuthConfig{
		JWTSecret:           "test-secret",
		AllowInMemoryStores: true,
		SessionCookie:       "session_id",
		SessionTTL:          time.Hour,
		UserStore:           store,
	})
	mgr.Use(NewCorePlugin())
	if err := mgr.Init(nil); err != nil {
		t.Fatalf("Init: %v", err)
	}
	u := seedUser(t, store, "alice@example.com", "password123")
	sess, err := mgr.SessionStore().Create(context.Background(), u.GetID(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return mountRoutes(mgr), sess.Token
}

// moveAddress stands in for a host's profile edit: the battery has no
// email-change route, so a host writes the users table.
func (g *probeVerifyRig) moveAddress(from, to string) {
	e := g.store.users[from]
	delete(g.store.users, from)
	e.user.(*BasicUser).Email = to
	g.store.users[to] = e
}

type probeShape struct {
	name    string
	refusal int
	call    probeCall
}

// budgetSurface is one limiter-bearing route: how it is mounted, the
// requests it refuses for free, and the legitimate request sent after them.
type budgetSurface struct {
	name        string
	limit, want int
	build       func(t *testing.T) (*router.Router, string)
	shapes      []probeShape
	legit       probeCall
}

// Property: a request the route refuses for free (a cross-site post, a
// media type it does not decode, a missing session) is refused BEFORE the
// per-IP limiter counts it, at every limiter-bearing route of the mailed
// sign-in, verification and 2FA flows. Otherwise a page on another site
// posts from the victim's browser until the victim's own address is locked out.
func TestRefusedRequestsSpareTheBudget(t *testing.T) {
	for _, s := range budgetSurfaces() {
		for _, shape := range s.shapes {
			t.Run(s.name+" ["+shape.name+"]", func(t *testing.T) { assertSparesBudget(t, s, shape) })
		}
	}
}

// assertSparesBudget sends a surface's limit in refused requests of one
// shape and checks that none was counted: the legitimate request after
// them is not the limiter's 429, and a refused request gets its own status.
func assertSparesBudget(t *testing.T, s budgetSurface, shape probeShape) {
	t.Helper()
	r, session := s.build(t)
	for i := range s.limit {
		if w := probeDo(r, session, shape.call); w.Code == http.StatusTooManyRequests {
			t.Fatalf("refused request %d was counted: the limiter answered 429", i+1)
		}
	}
	if w := probeDo(r, session, s.legit); w.Code != s.want {
		t.Fatalf("SECURITY: %d %q requests consumed the victim's per-IP budget: the legitimate request answered %d, want %d", s.limit, shape.name, w.Code, s.want)
	}
	r, session = s.build(t)
	if w := probeDo(r, session, shape.call); w.Code != shape.refusal {
		t.Fatalf("%q request answered %d, want %d", shape.name, w.Code, shape.refusal)
	}
}

// budgetSurfaces lists every limiter-bearing route of the mailed sign-in,
// verification and 2FA flows with the budget its default throttle allows.
func budgetSurfaces() []budgetSurface {
	resetBody := `{"token":"` + deadToken + `","password":"newpassword123"}`
	codeBody := `{"code":"12345678"}`
	totpBody := `{"code":"000000"}`
	pwBody := `{"current_password":"wrongpassword1","password":"newpassword123"}`
	return []budgetSurface{
		{"POST /auth/password", 30, http.StatusUnprocessableEntity, probePasswordRoutes,
			[]probeShape{
				{"cross-site", http.StatusForbidden, post("/auth/password", pwBody, textType).withCookie().fromOtherSite()},
				{"no session", http.StatusUnauthorized, post("/auth/password", pwBody, jsonType)},
				{"media type", http.StatusUnsupportedMediaType, post("/auth/password", pwBody, textType).withCookie()},
			},
			post("/auth/password", pwBody, jsonType).withCookie()},
		{"POST /auth/forgot-password", 10, http.StatusOK, probeResetRoutes,
			[]probeShape{
				{"cross-site", http.StatusForbidden, post("/auth/forgot-password", form(url.Values{"email": {"alice@example.com"}}), formType).fromOtherSite()},
				{"media type", http.StatusUnsupportedMediaType, post("/auth/forgot-password", `{"email":"alice@example.com"}`, textType)},
			},
			post("/auth/forgot-password", `{"email":"alice@example.com"}`, jsonType)},
		{"POST /auth/reset-password", 10, http.StatusUnauthorized, probeResetRoutes,
			[]probeShape{
				{"cross-site", http.StatusForbidden, post("/auth/reset-password", form(url.Values{"token": {deadToken}, "password": {"newpassword123"}}), formType).fromOtherSite()},
				{"media type", http.StatusUnsupportedMediaType, post("/auth/reset-password", resetBody, textType)},
			},
			post("/auth/reset-password", resetBody, jsonType)},
		{"POST /auth/magic-link/send", 10, http.StatusOK, probeMagicRoutes,
			[]probeShape{
				{"cross-site", http.StatusForbidden, post("/auth/magic-link/send", `{"email":"alice@example.com"}`, textType).fromOtherSite()},
				{"media type", http.StatusUnsupportedMediaType, post("/auth/magic-link/send", `{"email":"alice@example.com"}`, textType)},
			},
			post("/auth/magic-link/send", `{"email":"alice@example.com"}`, jsonType)},
		{"POST /auth/magic-link/verify", 30, http.StatusUnauthorized, probeMagicRoutes,
			[]probeShape{
				{"cross-site", http.StatusForbidden, post("/auth/magic-link/verify", form(url.Values{"token": {deadToken}}), formType).fromOtherSite()},
				{"media type", http.StatusUnsupportedMediaType, post("/auth/magic-link/verify", form(url.Values{"token": {deadToken}}), textType)},
			},
			post("/auth/magic-link/verify", form(url.Values{"token": {deadToken}}), formType)}, // not-a-secret: the fixture token in a form body
		{"POST /auth/email-code/send", 10, http.StatusOK, probeCodeRoutes,
			[]probeShape{
				{"cross-site", http.StatusForbidden, post("/auth/email-code/send", form(url.Values{"email": {"erin@example.com"}}), formType).fromOtherSite()},
				{"media type", http.StatusUnsupportedMediaType, post("/auth/email-code/send", `{"email":"erin@example.com"}`, textType)},
			},
			post("/auth/email-code/send", `{"email":"erin@example.com"}`, jsonType)},
		{"POST /auth/email-code/verify", 30, http.StatusUnauthorized, probeCodeRoutes,
			[]probeShape{
				{"cross-site", http.StatusForbidden, post("/auth/email-code/verify", form(url.Values{"code": {"12345678"}}), formType).fromOtherSite()},
				{"media type", http.StatusUnsupportedMediaType, post("/auth/email-code/verify", codeBody, textType)},
			},
			post("/auth/email-code/verify", codeBody, jsonType)},
		{"POST /auth/send-verification", 10, http.StatusOK, probeVerifyRoutes,
			[]probeShape{
				{"cross-site", http.StatusForbidden, post("/auth/send-verification", "", "").withCookie().fromOtherSite()},
				{"no session", http.StatusUnauthorized, post("/auth/send-verification", "", "")},
			},
			post("/auth/send-verification", "", "").withCookie()},
		{"GET /auth/verify-email", 30, http.StatusUnauthorized, probeVerifyRoutes,
			[]probeShape{
				{"no session", http.StatusUnauthorized, get("/auth/verify-email?token=" + deadToken)},
			},
			get("/auth/verify-email?token=" + deadToken).withCookie()},
		{"POST /auth/2fa/verify", 10, http.StatusUnauthorized, probeEnrolRoutes,
			[]probeShape{
				{"cross-site", http.StatusForbidden, post("/auth/2fa/verify", totpBody, textType).withCookie().fromOtherSite()},
				{"media type", http.StatusUnsupportedMediaType, post("/auth/2fa/verify", totpBody, textType).withCookie()},
				{"no session", http.StatusUnauthorized, post("/auth/2fa/verify", totpBody, jsonType)},
			},
			post("/auth/2fa/verify", totpBody, jsonType).withCookie()},
		{"POST /auth/2fa/challenge", 10, http.StatusUnauthorized, probeChallengeRoutes,
			[]probeShape{
				{"cross-site", http.StatusForbidden, post("/auth/2fa/challenge", form(url.Values{"code": {"000000"}}), formType).withCookie().fromOtherSite()},
				{"media type", http.StatusUnsupportedMediaType, post("/auth/2fa/challenge", totpBody, textType).withCookie()},
				{"no session", http.StatusUnauthorized, post("/auth/2fa/challenge", totpBody, jsonType)},
			},
			post("/auth/2fa/challenge", totpBody, jsonType).withCookie()},
	}
}
