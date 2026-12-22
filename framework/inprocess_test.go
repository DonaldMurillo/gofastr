package framework_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/internal/browserbuild"
)

func TestInProcessHandlerRefusesCredentials(t *testing.T) {
	application := framework.NewApp()
	called := false
	application.Router().Get("/check", http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		called = true
		if !framework.IsInProcessRequest(request) {
			t.Error("missing in-process marker")
		}
		if user, _ := handler.GetUser(request.Context()); user != "trusted" {
			t.Errorf("context user = %v", user)
		}
		writer.WriteHeader(http.StatusNoContent)
	}))
	for _, credential := range []string{"Cookie", "Authorization", "Proxy-Authorization", "X-API-Key", "X-Gofastr-Embed", "x-gofastr-embed", "cookie", "EmptyCookie", "URLUser", "TLS"} {
		t.Run(credential, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/check", nil)
			request = request.WithContext(handler.SetUser(context.Background(), "trusted"))
			switch credential {
			case "URLUser":
				request.URL.User = url.UserPassword("user", "password")
			case "TLS":
				request.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{{}}}
			case "EmptyCookie":
				request.Header["Cookie"] = nil
			default:
				request.Header[credential] = []string{"credential"}
			}
			called = false
			recorder := httptest.NewRecorder()
			application.InProcessHandler().ServeHTTP(recorder, request)
			if recorder.Code != http.StatusForbidden || called {
				t.Fatalf("credential accepted: status=%d dispatched=%v", recorder.Code, called)
			}
		})
	}
	request := httptest.NewRequest(http.MethodGet, "/check", nil)
	request = request.WithContext(handler.SetUser(request.Context(), "trusted"))
	recorder := httptest.NewRecorder()
	application.InProcessHandler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusNoContent || !called {
		t.Fatalf("trusted call: %d, dispatched=%v", recorder.Code, called)
	}
	if framework.IsInProcessRequest(request) {
		t.Fatal("entry point mutated caller's request")
	}
}

func TestSecurity_LocalUserRequestOnlyInABrowserBuild(t *testing.T) {
	request := func() *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/check", nil)
		for _, name := range []string{"Cookie", "Authorization", "Proxy-Authorization", "X-API-Key", "X-Gofastr-Embed", "Accept"} {
			r.Header.Set(name, "sent")
		}
		return r
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("a server program made a request of a user it did not sign in")
			}
		}()
		framework.LocalUserRequest(request(), "ana")
	}()

	browserbuild.InTest = true
	defer func() { browserbuild.InTest = false }()
	sent := request()
	r := framework.LocalUserRequest(sent, "ana")
	if user, _ := handler.GetUser(r.Context()); user != "ana" || !framework.IsInProcessRequest(r) {
		t.Errorf("user %v, in process %v", user, framework.IsInProcessRequest(r))
	}
	if want := (http.Header{"Cookie": {"sent"}, "Accept": {"sent"}}); !reflect.DeepEqual(r.Header, want) {
		t.Errorf("headers = %v, want %v", r.Header, want)
	}
	if framework.IsInProcessRequest(sent) || len(sent.Header) != 6 {
		t.Error("the caller's request was changed")
	}
}
