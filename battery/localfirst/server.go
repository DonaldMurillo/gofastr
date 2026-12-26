package localfirst

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core/bodylimit"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/internal/httpwrite"
)

type server struct {
	app      *framework.App
	auth     *auth.AuthManager
	entities []*replicated
	maxRows  int
	maxBytes int
}

func (s *server) mount() {
	r := s.app.Router()
	r.Get(Path, http.HandlerFunc(s.serveHello))
	r.Post(Path, handler.RefuseCrossSite(http.HandlerFunc(s.serveSync)))
}

func keepCopy(signOutPath string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if routedPath(r) == signOutPath && r.Header.Get(keepHeader) != "" {
			w = &keepWriter{ResponseWriter: w}
		}
		next.ServeHTTP(w, r)
	})
}

// routedPath is the path the router sends r to, without the language it takes off.
func routedPath(r *http.Request) string {
	set, _, ok := i18n.PathLocale(r.Context())
	if !ok || i18n.PathLocaleStripped(r.Context()) {
		return r.URL.Path
	}
	if tag, rest := set.Split(r.URL.Path); tag != "" && tag != set.Default {
		return rest
	}
	return r.URL.Path
}

type keepWriter struct{ http.ResponseWriter }

func (w *keepWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *keepWriter) WriteHeader(status int) {
	w.keep()
	w.ResponseWriter.WriteHeader(status)
}

func (w *keepWriter) Write(p []byte) (int, error) {
	w.keep()
	return w.ResponseWriter.Write(p)
}

func (w *keepWriter) WriteString(s string) (int, error) {
	w.keep()
	return io.WriteString(w.ResponseWriter, s)
}

func (w *keepWriter) WritePrecompressedDeflate(flateBytes []byte, rawCRC uint32, raw string) (int, error) {
	w.keep()
	return httpwrite.WritePrecompressedDeflate(w.ResponseWriter, flateBytes, rawCRC, raw)
}

func (w *keepWriter) ReadFrom(src io.Reader) (int64, error) {
	w.keep()
	return io.Copy(w.ResponseWriter, src)
}

func (w *keepWriter) keep() {
	const name = "Clear-Site-Data"
	var rest []string
	for _, kind := range strings.Split(strings.Join(w.Header().Values(name), ","), ",") {
		switch kind = strings.TrimSpace(kind); kind {
		case "", `"*"`, `"storage"`, `"executionContexts"`:
		default:
			rest = append(rest, kind)
		}
	}
	if w.Header().Del(name); len(rest) > 0 {
		w.Header().Set(name, strings.Join(rest, ", "))
	}
}

func refuseToken(w http.ResponseWriter, r *http.Request) bool {
	w.Header().Set("Cache-Control", "no-store")
	if _, scoped := access.HeldScopes(r.Context()); !scoped {
		return false
	}
	handler.WriteError(w, r, handler.Fail(http.StatusForbidden, reasonScopedToken))
	return true
}

// caller is the browser session's user, nil when nobody is signed in. It is
// not ok once it has refused the request.
func (s *server) caller(w http.ResponseWriter, r *http.Request) (_ *person, ok bool) {
	if refuseToken(w, r) || refuseUnread(w, r) {
		return nil, false
	}
	ctx := r.Context()
	u, _ := handler.GetUser(ctx)
	who, ok := u.(interface {
		GetID() string
		GetEmail() string
		GetRoles() []string
	})
	if !ok || who.GetID() == "" {
		return nil, true
	}
	factor, err := s.factor(ctx, who.GetID())
	if err != nil {
		s.app.Logger().ErrorContext(ctx, "localfirst: look for a second factor", "err", err)
	}
	if err != nil || s.strange(ctx) {
		handler.WriteError(w, r, handler.Fail(http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError)))
		return nil, false
	}
	return &person{ID: who.GetID(), Email: who.GetEmail(), Roles: who.GetRoles(), Factor: factor}, true
}

// refuseUnread refuses a request whose session could not be read, which says
// nothing about who is signed in.
func refuseUnread(w http.ResponseWriter, r *http.Request) bool {
	if _, known := handler.RecheckPrincipal(r.Context()); known {
		return false
	}
	handler.WriteError(w, r, handler.Fail(http.StatusServiceUnavailable, i18n.StatusPhrase(http.StatusServiceUnavailable)))
	return true
}

func (s *server) serveHello(w http.ResponseWriter, r *http.Request) {
	switch who, ok := s.caller(w, r); {
	case !ok:
	case who == nil:
		writeJSON(w, r, http.StatusOK, hello{SignedOut: true, CSRF: csrfToken(r.Context())})
	default:
		writeJSON(w, r, http.StatusOK, s.hello(r.Context(), who))
	}
}

func (s *server) hello(ctx context.Context, who *person) hello {
	return hello{User: who, Tenant: tenant.GetTenantID(ctx), CSRF: csrfToken(ctx)}
}

func csrfToken(ctx context.Context) string {
	if token := middleware.TokenFromContext(ctx); token != "" {
		return middleware.MaskCSRFToken(token)
	}
	return ""
}

func (s *server) serveSync(w http.ResponseWriter, r *http.Request) {
	who, ok := s.caller(w, r)
	if !ok {
		return
	}
	if who == nil {
		handler.WriteError(w, r, handler.Fail(http.StatusUnauthorized, handler.ReasonAuthenticationRequired))
		return
	}
	if !handler.IsJSONContentType(r.Header.Get("Content-Type")) {
		handler.WriteError(w, r, handler.Fail(http.StatusUnsupportedMediaType, i18n.ReasonJSONMediaType))
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, bodylimit.MaxJSONBodyBytes))
	if err != nil {
		handler.WriteError(w, r, handler.Fail(bodylimit.ReadRefusal(err)))
		return
	}
	var req syncRequest
	if err := handler.UnmarshalStrict(body, &req); err != nil {
		handler.WriteError(w, r, handler.Fail(bodylimit.DecodeRefusal(err)))
		return
	}
	if !req.valid() {
		handler.WriteError(w, r, handler.Fail(http.StatusBadRequest, i18n.StatusPhrase(http.StatusBadRequest)))
		return
	}
	ctx := crud.WithRequest(crud.WithAuditRequest(r.Context(), r), r)
	out := syncResponse{hello: s.hello(ctx, who)}
	if req.User != who.ID || req.Tenant != out.Tenant {
		writeJSON(w, r, http.StatusConflict, out)
		return
	}
	if out.Refused, err = s.apply(ctx, who.ID, &req); err != nil {
		s.app.Logger().ErrorContext(ctx, "localfirst: find out whether a change is saved", "err", err)
		handler.WriteError(w, r, handler.Fail(http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError)))
		return
	}
	s.compare(ctx, &req, &out)
	if ctx.Err() == nil {
		writeJSON(w, r, http.StatusOK, out)
	}
}

func writeJSON(w http.ResponseWriter, r *http.Request, status int, v any) {
	raw, err := json.Marshal(v)
	if err != nil {
		handler.WriteError(w, r, handler.Fail(http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError)))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

// entity is nil for one that is not synced, or whose module is off.
func (s *server) entity(name string) *replicated {
	if e := entityNamed(s.entities, name); e != nil && s.app.Modules().EntityEnabled(e.ent) {
		return e
	}
	return nil
}

func entityNamed(entities []*replicated, name string) *replicated {
	i := slices.IndexFunc(entities, func(e *replicated) bool { return e.name == name })
	if i < 0 {
		return nil
	}
	return entities[i]
}
