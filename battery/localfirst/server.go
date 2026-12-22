package localfirst

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/bodylimit"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

type server struct {
	app      *framework.App
	entities []*replicated
	maxRows  int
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

// caller is the browser session's user, nil when nobody is signed in.
func caller(r *http.Request) *person {
	u, _ := handler.GetUser(r.Context())
	who, ok := u.(interface {
		GetID() string
		GetEmail() string
		GetRoles() []string
	})
	if !ok || who.GetID() == "" {
		return nil
	}
	return &person{ID: who.GetID(), Email: who.GetEmail(), Roles: who.GetRoles()}
}

func (s *server) serveHello(w http.ResponseWriter, r *http.Request) {
	if refuseToken(w, r) {
		return
	}
	who := caller(r)
	if who == nil {
		writeJSON(w, r, http.StatusOK, hello{SignedOut: true})
		return
	}
	writeJSON(w, r, http.StatusOK, s.hello(r.Context(), who))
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
	if refuseToken(w, r) {
		return
	}
	who := caller(r)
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
	ctx := crud.WithReadHooks(crud.WithAuditRequest(r.Context(), r))
	out := syncResponse{hello: s.hello(ctx, who)}
	if req.User != who.ID || req.Tenant != out.Tenant {
		writeJSON(w, r, http.StatusConflict, out)
		return
	}
	out.Refused = s.apply(ctx, who.ID, &req)
	if err := s.compare(ctx, req.Have, &out); err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, out)
}

func (s *server) fail(w http.ResponseWriter, r *http.Request, err error) {
	if r.Context().Err() != nil {
		return
	}
	s.app.Logger().ErrorContext(r.Context(), "localfirst: sync failed", "err", err)
	handler.WriteError(w, r, handler.Fail(http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError)))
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

func (s *server) entity(name string) *replicated { return entityNamed(s.entities, name) }

func entityNamed(entities []*replicated, name string) *replicated {
	i := slices.IndexFunc(entities, func(e *replicated) bool { return e.name == name })
	if i < 0 {
		return nil
	}
	return entities[i]
}

type tooManyRows struct {
	entity string
	max    int
}

func (e *tooManyRows) Error() string {
	return fmt.Sprintf("localfirst: more than %d rows of %s to copy", e.max, e.entity)
}

func (s *server) compare(ctx context.Context, have map[string]held, out *syncResponse) error {
	out.Buckets, out.Bits = map[string][]bucket{}, map[string]int{}
	size := 0
	for _, e := range s.entities {
		h, ok := have[e.name]
		if !ok {
			continue
		}
		rows, err := e.rows(ctx, s.maxRows)
		if many, ok := errors.AsType[*tooManyRows](err); ok {
			s.app.Logger().Error("localfirst: a user may read more rows than a browser copy holds", "entity", many.entity, "max", many.max,
				"fix", "narrow what they read with the entity's Scope, or raise Config.MaxRows")
			out.Problem = reasonTooManyRows.Text(ctx, map[string]any{"entity": many.entity, "max": many.max})
			continue
		}
		if err != nil {
			return err
		}
		bits := bitsFor(len(rows))
		out.Bits[e.name] = bits
		for _, b := range differing(rows, h, max(bits, h.Bits)) {
			if size > answerBytes {
				out.More = true
				break
			}
			for _, r := range b.Rows {
				size += len(r.Row)
			}
			out.Buckets[e.name] = append(out.Buckets[e.name], b)
		}
	}
	return nil
}

// differing is the buckets, 1<<bits of them, whose rows h does not hold.
func differing(rows []row, h held, bits int) []bucket {
	now := digests(rows, h.Bits)
	var out []bucket
	for n, b := range split(rows, bits) {
		if coarse := n >> (bits - h.Bits); now[coarse] == h.Digests[coarse] {
			continue
		}
		out = append(out, bucket{Bits: bits, N: n, Rows: b})
	}
	return out
}

func (e *replicated) rows(ctx context.Context, most int) ([]row, error) {
	if !e.ch.CanReadScoped(ctx) {
		return nil, nil
	}
	found, err := e.ch.ListAll(ctx, crud.ListOptions{Limit: most + 1})
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", e.name, err)
	}
	if len(found) > most {
		return nil, &tooManyRows{entity: e.name, max: most}
	}
	out := make([]row, 0, len(found))
	for _, r := range found {
		raw, err := json.Marshal(r)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", e.name, err)
		}
		out = append(out, row{ID: fmt.Sprint(r[e.keyWire()]), Version: versionOf(raw), Row: raw})
	}
	return out, nil
}
