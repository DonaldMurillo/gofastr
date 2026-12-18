package handler

import (
	"net/http"

	"github.com/DonaldMurillo/gofastr/internal/clientip"
)

// IsHTTPS reports whether r arrived over TLS, or from a trusted proxy that
// sent X-Forwarded-Proto: https. The trusted proxies are the ones
// framework.App puts on every request from AppConfig.TrustedProxies; with
// none, the header is ignored.
func IsHTTPS(r *http.Request) bool {
	return clientip.IsHTTPS(r, clientip.TrustedFrom(r.Context()))
}
