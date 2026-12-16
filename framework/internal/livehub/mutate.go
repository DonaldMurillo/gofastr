package livehub

import (
	"context"
	"errors"
	"mime"
	"net/http"
	"net/url"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/crud"
)

// ConnHeader carries the caller's live id on a mutation, so its own
// connection gets no stale frame for the record the response already holds.
const ConnHeader = "X-Gofastr-Live"

type mutationRequest struct {
	Entity  string `json:"e"`
	ID      string `json:"id"`
	Field   string `json:"field"`
	Value   string `json:"value"`
	Version string `json:"v"`
	Key     string `json:"k"`
}

type mutationResponse struct {
	V     string                 `json:"v"`
	F     map[string]render.HTML `json:"f"`
	Error string                 `json:"error,omitempty"`
}

// ServeMutation answers POST /__gofastr/live/m/<name>. The mutation runs in
// a transaction as the caller; the answer carries the record's field as
// the caller now reads it. A form post without script gets a 303 back to
// the page it came from.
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
	m := mutation(name)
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
	f := resolveField(req.Entity, req.Field)
	if f == nil || req.ID == "" {
		h.answerMutation(w, r, isForm, http.StatusBadRequest, mutationResponse{})
		return
	}
	ctx := WithHub(r.Context(), h)
	ctx = withOrigin(ctx, r.Header.Get(ConnHeader), f.Entity, req.ID)
	c := Change{ID: req.ID, Field: f.Column, Value: req.Value, Version: req.Version, Key: req.Key}
	err = h.env.InTx(ctx, func(ctx context.Context) error { return m.Fn(ctx, c) })
	if err != nil && !errors.Is(err, ErrConflict) {
		status := mutationStatus(err)
		if status >= 500 {
			h.env.Logger.Error("live: mutation failed", "mutation", name, "err", err)
		}
		h.answerMutation(w, r, isForm, status, mutationResponse{})
		return
	}
	out, ok := h.readField(ctx, f, req.ID)
	switch {
	case !ok:
		h.answerMutation(w, r, isForm, http.StatusNotFound, mutationResponse{})
	case err != nil:
		out.Error = reasonUpdatedElsewhere.Text(r.Context())
		h.answerMutation(w, r, isForm, http.StatusConflict, out)
	default:
		h.answerMutation(w, r, isForm, http.StatusOK, out)
	}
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
	case gone(err):
		return http.StatusNotFound
	case errors.Is(err, crud.ErrForbidden):
		return http.StatusForbidden
	}
	if _, ok := errors.AsType[*crud.ValidationError](err); ok {
		return http.StatusBadRequest
	}
	if _, ok := errors.AsType[*crud.StateError](err); ok {
		return http.StatusUnprocessableEntity
	}
	return http.StatusInternalServerError
}

// readField reads record id as the caller and renders f's column of it.
func (h *Hub) readField(ctx context.Context, f *FieldSpec, id string) (mutationResponse, bool) {
	rd, err := h.env.Reader(ctx, f.Entity)
	if err != nil {
		return mutationResponse{}, false
	}
	row, err := rd.Get(id)
	if err != nil || row == nil {
		return mutationResponse{}, false
	}
	return mutationResponse{V: Version(row), F: map[string]render.HTML{f.Column: f.Render(ctx, row)}}, true
}

func (h *Hub) answerMutation(w http.ResponseWriter, r *http.Request, isForm bool, status int, out mutationResponse) {
	if isForm {
		http.Redirect(w, r, sameOriginReferer(r), http.StatusSeeOther)
		return
	}
	if status != http.StatusOK && status != http.StatusConflict {
		errorJSON(w, r, status)
		return
	}
	if out.F == nil {
		out.F = map[string]render.HTML{}
	}
	writeJSON(w, status, out)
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
		req.Value, req.Key = body.Value, body.Key
		return req, false, nil
	}
	if err := r.ParseForm(); err != nil {
		return req, true, err
	}
	req.Value = r.PostForm.Get("value")
	req.Key = r.PostForm.Get("k")
	return req, true, nil
}

// resolveField finds the field a mutation writes: entity.column when the
// request names the entity (the control's formaction always does), else
// the one field registered for column.
func resolveField(entity, column string) *FieldSpec {
	if e, c, ok := strings.Cut(column, "."); ok && entity == "" {
		entity, column = e, c
	}
	if entity != "" {
		return field(entity, column)
	}
	if all := fieldsByColumn(column); len(all) == 1 {
		return all[0]
	}
	return nil
}
