package auth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
)

// Two sign-ins of one user have two names, neither gives its token away,
// and a request without one carries none.
func TestSessionMiddlewareNamesTheSignIn(t *testing.T) {
	mgr := New(AuthConfig{JWTSecret: "test", DevMode: true, SessionCookie: "s",
		UserStore: newMultiTenantTestMgr(t).UserStore(), SessionStore: NewMemorySessionStore()})
	user, err := mgr.UserStore().CreateUser(t.Context(), "alice@example.com", "x", nil)
	if err != nil {
		t.Fatal(err)
	}
	name := func(token string) (got string) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req = req.WithContext(handler.SetCredential(handler.SetUser(req.Context(), &BasicUser{ID: "outer"}), "outer"))
		if token != "" {
			req.AddCookie(&http.Cookie{Name: mgr.Config().SessionCookie, Value: token})
		}
		SessionMiddleware(mgr)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			got = handler.Credential(r.Context())
		})).ServeHTTP(httptest.NewRecorder(), req)
		return got
	}
	var names []string
	for range 2 {
		sess, err := mgr.SessionStore().Create(t.Context(), user.GetID(), time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		n := name(sess.Token)
		if n == "" || n != name(sess.Token) || strings.Contains(n, sess.Token) {
			t.Fatalf("a sign-in is named %q", n)
		}
		names = append(names, n)
	}
	if names[0] == names[1] {
		t.Error("two sign-ins of one user have one name")
	}
	if n := name(""); n != "" {
		t.Errorf("an anonymous request keeps the name %q", n)
	}
}
