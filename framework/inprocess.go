package framework

import (
	"context"
	"net/http"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/internal/browserbuild"
	"github.com/DonaldMurillo/gofastr/internal/credheader"
)

type inProcessCallKey struct{}

// InProcessHandler serves trusted server-side calls through the app's router,
// taking identity only from the caller's context. A request carrying any
// credential is refused with 403. Never serve it on a listener.
func (a *App) InProcessHandler() http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		for header := range request.Header {
			if isInProcessCredentialHeader(header) {
				i18n.HTTPError(writer, request, http.StatusForbidden, i18n.StatusPhrase(http.StatusForbidden))
				return
			}
		}
		if request.URL.User != nil || (request.TLS != nil && len(request.TLS.PeerCertificates) != 0) {
			i18n.HTTPError(writer, request, http.StatusForbidden, i18n.StatusPhrase(http.StatusForbidden))
			return
		}
		ctx := context.WithValue(request.Context(), inProcessCallKey{}, true)
		a.router.ServeHTTP(writer, request.WithContext(ctx))
	})
}

func isInProcessCredentialHeader(header string) bool {
	if strings.EqualFold(header, "Proxy-Authorization") {
		return true
	}
	for _, name := range credheader.Names() {
		if strings.EqualFold(header, name) {
			return true
		}
	}
	return false
}

// IsInProcessRequest reports whether InProcessHandler admitted this request
// or LocalUserRequest made it; no header can set it.
func IsInProcessRequest(request *http.Request) bool {
	marked, _ := request.Context().Value(inProcessCallKey{}).(bool)
	return marked
}

// LocalUserRequest returns r as a request of user, the person whose browser
// this App runs in, for a wrapper added with WrapServer to pass on. The App
// takes that user where no session cookie names another, as it does for
// InProcessHandler, and asks for no CSRF token, so the wrapper refuses a
// forged cross-site write itself (handler.IsForgedCrossSiteWrite). Every
// credential header but Cookie is dropped. It panics on a server, where
// nothing may skip the sign-in: only a browser build (gofastr build
// --target=browser) has one person.
func LocalUserRequest(r *http.Request, user any) *http.Request {
	if !browserbuild.Here() {
		panic("framework: LocalUserRequest outside a browser build")
	}
	r = r.Clone(context.WithValue(handler.SetUser(r.Context(), user), inProcessCallKey{}, true))
	for name := range r.Header {
		if isInProcessCredentialHeader(name) && !strings.EqualFold(name, "Cookie") {
			r.Header.Del(name)
		}
	}
	return r
}
