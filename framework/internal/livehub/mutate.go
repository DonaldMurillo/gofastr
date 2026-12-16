package livehub

import (
	"context"
	"errors"
	"html"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

// ConnHeader carries the caller's live id on a mutation, so its own
// connection gets no stale frame for the record the response already holds.
const ConnHeader = "X-Gofastr-Live"

type mutationRequest struct {
	Entity  string   `json:"e"`
	ID      string   `json:"id"`
	Field   string   `json:"field"`
	Value   string   `json:"value"`
	Version string   `json:"v"`
	Key     string   `json:"k"`
	Held    []string `json:"fs"` // the record's other fields the page shows
}

// mutationResponse is a 200: the version the caller's write committed,
// read inside its transaction ("" when that read failed), and the record
// as the caller reads it after the commit, the written field and every
// held one rendered, left out when that read fails.
type mutationResponse struct {
	V   string     `json:"v"`
	Cur *recordOut `json:"cur,omitempty"`
}

// conflictResponse is a 409: the record as the caller reads it now.
type conflictResponse struct {
	V     string                 `json:"v"`
	F     map[string]render.HTML `json:"f"`
	Error string                 `json:"error"`
}

// ServeMutation answers POST /__gofastr/live/m/<name>. The mutation runs in
// a transaction as the caller. A form post without script gets a 303 back
// to the page it came from.
func (h *Hub) ServeMutation(w http.ResponseWriter, r *http.Request, name string) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		errorJSON(w, r, http.StatusMethodNotAllowed)
		return
	}
	if crossSite(r) {
		errorJSON(w, r, http.StatusForbidden)
		return
	}
	m := h.mutation(name)
	if m == nil {
		errorJSON(w, r, http.StatusNotFound)
		return
	}
	if !mutationMediaType(r) {
		errorJSON(w, r, http.StatusUnsupportedMediaType)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, MaxSyncBody)
	req, isForm, err := readMutation(r)
	if err != nil {
		status := http.StatusBadRequest
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			status = http.StatusRequestEntityTooLarge
		}
		errorJSON(w, r, status)
		return
	}
	f := h.resolveField(req.Entity, req.Field)
	if f == nil || req.ID == "" {
		h.answer(w, r, isForm, http.StatusBadRequest, nil)
		return
	}
	ctx := withOrigin(r.Context(), r.Header.Get(ConnHeader), f.Entity, req.ID)
	c := Change{ID: req.ID, Field: f.Column, Value: req.Value, Version: req.Version, Key: req.Key}
	committed, err := h.run(ctx, m, f, c)
	switch {
	case errors.Is(err, ErrConflict):
		h.answerConflict(w, r, isForm, f, req.ID, req.Held)
	case err != nil:
		h.answerFailure(w, r, isForm, name, err)
	default:
		out := mutationResponse{V: committed}
		if cur, ok := h.readField(ctx, f, req.ID, req.Held); ok {
			out.Cur = &cur
		}
		h.answer(w, r, isForm, http.StatusOK, out)
	}
}

// run runs m in a transaction as the caller and returns the version its
// write committed, read inside the transaction.
func (h *Hub) run(ctx context.Context, m *MutationSpec, f *FieldSpec, c Change) (string, error) {
	var committed string
	err := h.env.InTx(ctx, func(ctx context.Context) error {
		if err := m.Fn(ctx, c); err != nil {
			return err
		}
		committed = h.readVersion(ctx, f.Entity, c.ID)
		return nil
	})
	return committed, err
}

// answerFailure answers a mutation that failed with the status its
// error maps to, logging a server error.
func (h *Hub) answerFailure(w http.ResponseWriter, r *http.Request, isForm bool, name string, err error) {
	status := mutationStatus(err)
	if status < 400 || status > 599 {
		status = http.StatusInternalServerError
	}
	if status >= 500 {
		h.env.Logger.Error("live: mutation failed", "mutation", name, "err", err)
	}
	h.answer(w, r, isForm, status, nil)
}

// answerConflict answers 409 with the record as the caller reads it, or
// 404 when the caller cannot read it.
func (h *Hub) answerConflict(w http.ResponseWriter, r *http.Request, isForm bool, f *FieldSpec, id string, held []string) {
	cur, ok := h.readField(r.Context(), f, id, held)
	if !ok {
		h.answer(w, r, isForm, http.StatusNotFound, nil)
		return
	}
	h.answer(w, r, isForm, http.StatusConflict, conflictResponse{V: cur.V, F: cur.F, Error: reasonUpdatedElsewhere.Text(r.Context())})
}

// mutationMediaType reports a JSON, urlencoded or multipart body.
func mutationMediaType(r *http.Request) bool {
	switch ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); ct {
	case "application/json", "application/x-www-form-urlencoded", "multipart/form-data":
		return true
	}
	return false
}

// mutationStatus is the status a failed mutation answers: the one the
// error carries, 404 for what the caller cannot read, and the CRUD write
// refusals as the CRUD routes answer them.
func mutationStatus(err error) int {
	var se statusError
	switch {
	case errors.As(err, &se) && se.StatusCode() >= 400 && se.StatusCode() < 600:
		return se.StatusCode()
	case errors.Is(err, crud.ErrForbidden):
		return http.StatusForbidden
	case gone(err):
		return http.StatusNotFound
	}
	if _, ok := errors.AsType[*crud.ValidationError](err); ok {
		return http.StatusBadRequest
	}
	if _, ok := errors.AsType[*crud.StateError](err); ok {
		return http.StatusUnprocessableEntity
	}
	return http.StatusInternalServerError
}

// readVersion is the version of record id of entity as the caller reads
// it on ctx, "" when the read fails.
func (h *Hub) readVersion(ctx context.Context, entity, id string) string {
	rd, err := h.env.Reader(ctx, entity)
	if err != nil {
		return ""
	}
	row, err := rd.Get(id)
	if err != nil || row == nil {
		return ""
	}
	return h.Version(entity, row)
}

// readField reads record id as the caller and renders f's column of it,
// and each held column a field of f's entity renders: a write can move a
// sibling field (a hook's completed_at), and the writer's own page hears
// of its record only through this answer.
func (h *Hub) readField(ctx context.Context, f *FieldSpec, id string, held []string) (recordOut, bool) {
	rd, err := h.env.Reader(ctx, f.Entity)
	if err != nil {
		return recordOut{}, false
	}
	row, err := rd.Get(id)
	if err != nil || row == nil {
		return recordOut{}, false
	}
	out := recordOut{V: h.Version(f.Entity, row), F: map[string]render.HTML{f.Column: f.Render(ctx, row)}}
	for _, col := range held {
		if _, done := out.F[col]; done {
			continue
		}
		if s := h.field(f.Entity, col); s != nil {
			out.F[col] = s.Render(ctx, row)
		}
	}
	return out, true
}

// answer writes out with status, a 303 for a form post, or the shared
// error body when out is nil.
func (h *Hub) answer(w http.ResponseWriter, r *http.Request, isForm bool, status int, out any) {
	if isForm && status < 300 {
		http.Redirect(w, r, sameOriginReferer(r), http.StatusSeeOther)
		return
	}
	if isForm {
		formError(w, r, status)
		return
	}
	if out == nil {
		errorJSON(w, r, status)
		return
	}
	writeJSON(w, status, out)
}

// formError answers a form post that failed with its status and a page
// saying why, linking back to where it came from: a 303 would land a page
// with no script on the old value with no sign the write was refused.
func formError(w http.ResponseWriter, r *http.Request, status int) {
	ctx := r.Context()
	msg := i18n.StatusPhrase(status).Text(ctx)
	if status == http.StatusConflict {
		msg = reasonUpdatedElsewhere.Text(ctx)
	}
	if msg == "" {
		msg = http.StatusText(status)
	}
	body := ui.Callout(ui.CalloutConfig{Title: msg, Variant: ui.StatusDanger},
		ui.Link(ui.LinkConfig{Href: sameOriginReferer(r), Text: reasonBackToPage.Text(ctx)}))
	hd := w.Header()
	hd.Set("Content-Type", "text/html; charset=utf-8")
	hd.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, "<!doctype html>\n<title>"+html.EscapeString(msg)+"</title>\n"+string(body))
}

// sameOriginReferer is the path of the page a form came from, or "/" when
// the Referer is missing or names another origin.
func sameOriginReferer(r *http.Request) string {
	u, err := url.Parse(r.Referer())
	if err != nil || u.Host != r.Host || (u.Scheme != "http" && u.Scheme != "https") {
		return "/"
	}
	p := u.EscapedPath()
	if !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || strings.Contains(p, `\`) {
		return "/"
	}
	if u.RawQuery != "" {
		p += "?" + u.RawQuery
	}
	return p
}

// readMutation reads a JSON body, or a form post whose control carried the
// record in its formaction query and the value in its name=value pair.
func readMutation(r *http.Request) (mutationRequest, bool, error) {
	q := r.URL.Query()
	req := mutationRequest{Entity: q.Get("e"), ID: q.Get("id"), Field: q.Get("field"), Version: q.Get("v")}
	ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if ct == "application/json" {
		var body mutationRequest
		if err := handler.DecodeStrict(r.Body, &body); err != nil {
			return req, false, err
		}
		if body.Entity != "" {
			req.Entity = body.Entity
		}
		if body.ID != "" {
			req.ID = body.ID
		}
		if body.Field != "" {
			req.Field = body.Field
		}
		if body.Version != "" {
			req.Version = body.Version
		}
		req.Value, req.Key, req.Held = body.Value, body.Key, body.Held
		return req, false, nil
	}
	if ct == "multipart/form-data" {
		// The body is already capped at MaxSyncBody, so nothing spills to disk.
		if err := r.ParseMultipartForm(MaxSyncBody); err != nil {
			return req, true, err
		}
		_ = r.MultipartForm.RemoveAll()
	} else if err := r.ParseForm(); err != nil {
		return req, true, err
	}
	req.Value = r.PostForm.Get("value")
	req.Key = r.PostForm.Get("k")
	return req, true, nil
}

// resolveField finds the field a mutation writes: entity.column when the
// request names the entity (the control's formaction always does), else
// the one field registered for column.
func (h *Hub) resolveField(entity, column string) *FieldSpec {
	if e, c, ok := strings.Cut(column, "."); ok && entity == "" {
		entity, column = e, c
	}
	if entity != "" {
		return h.field(entity, column)
	}
	if all := h.fieldsByColumn(column); len(all) == 1 {
		return all[0]
	}
	return nil
}
