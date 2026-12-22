package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/internal/browserbuild"
)

func TestInProcessSessionAndCSRF(t *testing.T) {
	manager := newMultiTenantTestMgr(t)
	application := framework.NewApp()
	application.Use(SessionMiddleware(manager))
	application.Use(CSRF())
	testInProcessAuthPosture(t, application, http.StatusForbidden)
}

func TestInProcessBFFPosture(t *testing.T) {
	application := framework.NewApp(WithBFFPosture(newMultiTenantTestMgr(t), BFFPostureConfig{
		AllowedOrigins: []string{"https://app.example.com"},
	}))
	testInProcessAuthPosture(t, application, http.StatusForbidden)
}

func TestInProcessRequireAuth(t *testing.T) {
	application := framework.NewApp()
	application.Use(RequireAuth(NewJWTAuth("inprocess-requireauth", time.Hour)))
	testInProcessAuthPosture(t, application, http.StatusUnauthorized)
}

// refused is the status a network request with a context user (and no
// credential) gets: CSRF answers 403, RequireAuth 401.
func testInProcessAuthPosture(t *testing.T, application *framework.App, refused int) {
	t.Helper()
	application.Router().Post("/check", http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		user, _ := handler.GetUser(request.Context())
		if user == nil {
			writer.WriteHeader(http.StatusUnauthorized)
			return
		}
		writer.WriteHeader(http.StatusNoContent)
	}))
	for _, test := range []struct {
		name    string
		handler http.Handler
		user    bool
		status  int
	}{
		{"Local", application.InProcessHandler(), true, http.StatusNoContent},
		{"AnonymousLocal", application.InProcessHandler(), false, http.StatusUnauthorized},
		{"Network", application.Router(), true, refused},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/check", nil)
			if test.user {
				request = request.WithContext(handler.SetUser(request.Context(), &BasicUser{ID: "alice"}))
			}
			recorder := httptest.NewRecorder()
			test.handler.ServeHTTP(recorder, request)
			if recorder.Code != test.status {
				t.Fatalf("status = %d, want %d: %s", recorder.Code, test.status, recorder.Body.String())
			}
		})
	}
}

// A copy of the app in the person's own browser has no session to resolve and
// no server page to take a CSRF token from.
func TestLocalUserRequestKeepsItsUser(t *testing.T) {
	browserbuild.InTest = true
	defer func() { browserbuild.InTest = false }()
	application := framework.NewApp()
	application.Use(SessionMiddleware(newMultiTenantTestMgr(t)))
	application.Use(CSRF())
	application.Router().Post("/check", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user := GetCurrentUser(r.Context()); user == nil || user.GetID() != "ana" {
			t.Errorf("user = %v", user)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	request := httptest.NewRequest(http.MethodPost, "/check", nil)
	request.AddCookie(&http.Cookie{Name: "inner_tenant_session", Value: "ended"})
	recorder := httptest.NewRecorder()
	application.Router().ServeHTTP(recorder, framework.LocalUserRequest(request, &BasicUser{ID: "ana"}))
	if recorder.Code != http.StatusNoContent {
		t.Fatalf("status = %d: %s", recorder.Code, recorder.Body)
	}
}
