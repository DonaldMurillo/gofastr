package web

import (
	"net/http"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/netguard"
)

func (s *Server) guardLoopback(w http.ResponseWriter, r *http.Request) bool {
	if !netguard.HostAllowed(r.Host, s.hosts) {
		i18n.HTTPError(w, r, http.StatusForbidden, reasonNonLoopbackHost)
		return true
	}
	if !netguard.OriginAllowed(r, nil) {
		i18n.HTTPError(w, r, http.StatusForbidden, i18n.ReasonOriginRefused)
		return true
	}
	return false
}
