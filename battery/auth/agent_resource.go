package auth

import (
	"net/http"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/netguard"
)

// Protect requires an agent bearer token and scope at the exact configured resource.
// Install globally after SessionMiddleware and before CSRF.
func (p *AgentPlugin) Protect(scope string) middleware.Middleware {
	if !scopePattern.MatchString(scope) || strings.Contains(scope, "*") {
		panic("auth: agent resource needs one explicit scope")
	}
	return func(next http.Handler) http.Handler {
		challenge := `Bearer resource_metadata="` + p.issuer + `/.well-known/oauth-protected-resource", scope="` + scope + `"`
		checked := p.requireScope(next, challenge, scope)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			resource := r.URL.Path == strings.TrimPrefix(p.Resource, p.issuer)
			agent := strings.HasPrefix(extractBearerToken(r), p.prefix)
			if !resource && !agent {
				next.ServeHTTP(w, r)
				return
			}
			if !resource && !p.isMCPDispatch(r) {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if !netguard.HostAllowed(r.Host, []string{p.host}) || !agent || len(r.Header.Values("Authorization")) != 1 {
				w.Header().Set("WWW-Authenticate", challenge)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			checked.ServeHTTP(w, r)
		})
	}
}

// Entity tools re-dispatch through the router with the original MCP request in context.
func (p *AgentPlugin) isMCPDispatch(r *http.Request) bool {
	orig, ok := mcp.RequestFromContext(r.Context())
	return ok && orig != nil && orig.URL.Path == strings.TrimPrefix(p.Resource, p.issuer) && extractBearerToken(orig) == extractBearerToken(r)
}

func (p *AgentPlugin) requireScope(next http.Handler, challenge, scope string) http.Handler {
	return TokenMiddleware(p.tokens.mgr.UserStore(), nil, p.tokens.tokens, WithTokenPrefix(p.prefix))(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := TokenID(r.Context()); !ok || GetCurrentUser(r.Context()) == nil {
			w.Header().Set("WWW-Authenticate", challenge+`, error="invalid_token"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if !HasScope(r.Context(), scope) {
			w.Header().Set("WWW-Authenticate", challenge+`, error="insufficient_scope"`)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	}))
}

// CSRFOption exempts the two public OAuth endpoints from CSRF.
// Pair it with Protect and CSRF. Browser consent always requires a verified submission.
func (p *AgentPlugin) CSRFOption() CSRFOption {
	return withCSRFSkip(func(r *http.Request) bool {
		return r.Method == http.MethodPost && (r.URL.Path == p.base+"/device" || r.URL.Path == p.base+"/token")
	})
}
