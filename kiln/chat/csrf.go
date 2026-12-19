package chat

import (
	"net/http"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/netguard"
)

func sameOriginOnly(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if crossSite(r) {
			http.Error(w, "forbidden: cross-site request", http.StatusForbidden)
			return
		}
		if r.Header.Get("Origin") != "" && !netguard.IsLoopbackAuthority(r.Host) {
			http.Error(w, "forbidden: unexpected Host (DNS-rebinding guard)", http.StatusForbidden)
			return
		}
		h.ServeHTTP(w, r)
	})
}

func crossSite(r *http.Request) bool {
	return handler.IsCrossSiteRequestStrict(r)
}
