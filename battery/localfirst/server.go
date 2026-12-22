package localfirst

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/bodylimit"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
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
		if r.URL.Path == signOutPath && r.Header.Get(keepHeader) != "" {
			w = &keepWriter{ResponseWriter: w}
		}
		next.ServeHTTP(w, r)
	})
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
	if len(req.Ops) > maxOps || !allValid(req.Have) {
		handler.WriteError(w, r, handler.Fail(http.StatusBadRequest, i18n.StatusPhrase(http.StatusBadRequest)))
		return
	}
	ctx := r.Context()
	out := syncResponse{hello: s.hello(ctx, who)}
	if req.User != who.ID || req.Tenant != out.Tenant {
		writeJSON(w, r, http.StatusConflict, out)
		return
	}
	out.Refused = s.apply(ctx, req.Ops)
	if err := s.compare(ctx, req.Have, &out); err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, out)
}

func allValid(have map[string]held) bool {
	for _, h := range have {
		if !h.valid() {
			return false
		}
	}
	return true
}

func (s *server) fail(w http.ResponseWriter, r *http.Request, err error) {
	if r.Context().Err() != nil {
		return
	}
	if many, ok := errors.AsType[*tooManyRows](err); ok {
		s.app.Logger().Error("localfirst: a user may read more rows than a browser copy holds", "entity", many.entity, "max", many.max,
			"fix", "narrow what they read with the entity's Scope, or raise Config.MaxRows")
		handler.WriteError(w, r, handler.Fail(http.StatusUnprocessableEntity, reasonTooManyRows, map[string]any{"entity": many.entity, "max": many.max}))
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

func (s *server) entity(name string) *replicated {
	i := slices.IndexFunc(s.entities, func(e *replicated) bool { return e.name == name })
	if i < 0 {
		return nil
	}
	return s.entities[i]
}

// apply writes ops and returns the ones refused. One is tried again while
// others still succeed, for a row can point at a later one.
func (s *server) apply(ctx context.Context, ops []op) []refusal {
	for {
		var again []op
		var refused []refusal
		for _, o := range ops {
			if no := s.applyOne(ctx, o); no != nil {
				again, refused = append(again, o), append(refused, *no)
			}
		}
		if len(again) == 0 || len(again) == len(ops) || ctx.Err() != nil {
			return refused
		}
		ops = again
	}
}

var (
	errGone      = errors.New("localfirst: the row is gone")
	errForbidden = errors.New("localfirst: not allowed")
)

func (s *server) applyOne(ctx context.Context, o op) *refusal {
	no := &refusal{Entity: o.Entity, ID: o.ID}
	e := s.entity(o.Entity)
	if e == nil {
		no.Status, no.Text = http.StatusNotFound, reasonNotSynced.Text(ctx)
		return no
	}
	body, err := e.body(o.Set)
	if err != nil || !textsafe.Storable(o.ID) {
		no.Status, no.Text = http.StatusBadRequest, i18n.StatusPhrase(http.StatusBadRequest).Text(ctx)
		return no
	}
	err = s.app.InTx(ctx, func(ctx context.Context, _ *sql.Tx) error { return e.write(ctx, o, body) })
	switch {
	case err == nil:
		return nil
	case errors.Is(err, errGone), crud.IsNotFound(err):
		no.Status, no.Text = http.StatusNotFound, reasonGone.Text(ctx)
	case errors.Is(err, errForbidden):
		no.Status, no.Text = http.StatusForbidden, reasonForbidden.Text(ctx)
	default:
		no.Status, no.Text, no.Fields = e.ch.Refusal(ctx, err, body)
	}
	return no
}

func (e *replicated) body(set map[string]json.RawMessage) (map[string]any, error) {
	out := make(map[string]any, len(set))
	for key, raw := range set {
		if !e.writable[key] {
			continue
		}
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		var v any
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		out[key] = v
	}
	return out, nil
}

func (e *replicated) write(ctx context.Context, o op, body map[string]any) error {
	if !e.ch.CanReadScoped(ctx) {
		return errForbidden
	}
	now, err := e.ch.GetOne(ctx, o.ID, nil)
	if err != nil && !crud.IsNotFound(err) {
		return err
	}
	found := err == nil
	switch {
	case o.Delete && !found:
		return nil
	case o.Delete && !e.ch.CanDeleteRecordScoped(ctx, o.ID):
		return errForbidden
	case o.Delete:
		return e.ch.DeleteOne(ctx, o.ID)
	case found:
		return e.update(ctx, o.ID, now, body)
	case !o.New:
		return errGone
	case !e.ch.CanCreateScoped(ctx):
		return errForbidden
	}
	return e.create(ctx, o.ID, body)
}

func (e *replicated) create(ctx context.Context, id string, body map[string]any) error {
	st, field, to := e.move(body)
	if st != nil && !slices.Contains(st.InitialValues(e.ent.GetFields()), to) {
		delete(body, field)
	}
	made, err := e.ch.CreateWithID(ctx, id, body)
	if err != nil || st == nil {
		return err
	}
	return e.runMoves(ctx, id, st, fmt.Sprint(made[field]), to)
}

func (e *replicated) update(ctx context.Context, id string, now, body map[string]any) error {
	maps.DeleteFunc(body, func(key string, v any) bool { return sameJSON(v, now[key]) })
	if len(body) == 0 {
		return nil
	}
	if !e.ch.CanUpdateRecordScoped(ctx, id) {
		return errForbidden
	}
	st, field, to := e.move(body)
	var from string
	if st != nil {
		from, _ = now[field].(string)
		if path(st, from, to) != nil {
			delete(body, field)
		}
	}
	if len(body) > 0 {
		if _, err := e.ch.UpdateOne(ctx, id, body); err != nil {
			return err
		}
	}
	if st == nil {
		return nil
	}
	return e.runMoves(ctx, id, st, from, to)
}

// move is the state change body asks for. The stamps a move sets are left to it.
func (e *replicated) move(body map[string]any) (st *entity.StatesConfig, field, to string) {
	st = e.ent.Config.States
	if st == nil || st.Advisory {
		return nil, "", ""
	}
	field = e.ch.WireKey(st.Field)
	for _, stamp := range st.Guarded()[1:] {
		delete(body, e.ch.WireKey(stamp))
	}
	to, ok := body[field].(string)
	if !ok {
		return nil, "", ""
	}
	return st, field, to
}

func (e *replicated) runMoves(ctx context.Context, id string, st *entity.StatesConfig, from, to string) error {
	for _, key := range path(st, from, to) {
		if _, err := e.ch.RunTransition(ctx, id, key); err != nil {
			return err
		}
	}
	return nil
}

// path is the shortest run of moves from one state to another, nil for none.
func path(st *entity.StatesConfig, from, to string) []string {
	type step struct {
		at   string
		keys []string
	}
	seen := map[string]bool{from: true}
	for queue := []step{{at: from}}; len(queue) > 0; queue = queue[1:] {
		here := queue[0]
		if here.at == to {
			return here.keys
		}
		for _, t := range st.Transitions {
			if t.System || seen[t.To] || !slices.Contains(t.From, here.at) {
				continue
			}
			seen[t.To] = true
			queue = append(queue, step{t.To, append(slices.Clone(here.keys), t.Key)})
		}
	}
	return nil
}

func sameJSON(a, b any) bool {
	x, errX := json.Marshal(a)
	y, errY := json.Marshal(b)
	return errX == nil && errY == nil && bytes.Equal(x, y)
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
