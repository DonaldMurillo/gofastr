package pluginhost

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/DonaldMurillo/gofastr/framework/access"
)

// Allow reports whether both granted and the caller's scopes allow required.
func Allow(ctx context.Context, granted []string, required string) bool {
	perms := make([]access.Permission, len(granted))
	for i, g := range granted {
		perms[i] = access.Permission(g)
	}
	want := access.Permission(required)
	if !access.ScopeMatch(perms, want) {
		return false
	}
	return access.ScopeAllows(ctx, want)
}

// Guard runs next only when [Allow] permits, else [WriteCapabilityDenied].
func Guard(granted []string, required string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !Allow(r.Context(), granted, required) {
			WriteCapabilityDenied(w, required)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// WriteCapabilityDenied writes a 403 E_CAPABILITY_DENIED JSON body.
func WriteCapabilityDenied(w http.ResponseWriter, capability string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusForbidden)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"error":      "E_CAPABILITY_DENIED",
		"capability": capability,
	})
}
