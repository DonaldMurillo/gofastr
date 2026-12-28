package entityui

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/dsl"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

// SavedViewsHandler serves the saved-view forms' posts:
//
//	POST <write base>/_views                  save the current view
//	POST <write base>/_views/_delete?id=<id>  delete one of the caller's
//
// The filter and columns are re-checked before anything is stored (400
// naming the field). A JSON caller gets a status and a toast, a form post
// a 303 back to the list.
func (u *UI) SavedViewsHandler(entityName string) http.Handler {
	return postFormHandler(i18n.StatusPhrase(http.StatusForbidden), func(w http.ResponseWriter, r *http.Request) {
		u.serveSavedViews(w, r, entityName)
	})
}

func (u *UI) serveSavedViews(w http.ResponseWriter, r *http.Request, entityName string) {
	m, err := u.meta(entityName)
	if err != nil || !m.hasAPI || u.views == nil {
		writeStatusError(w, r, http.StatusNotFound)
		return
	}
	ctx := m.withTranslator(r.Context())
	if access.UserID(ctx) == "" {
		writeBulkError(w, r, http.StatusForbidden, reasonViewSignIn)
		return
	}
	if !requireRead(w, r, ctx, m) {
		return
	}
	body, jsonCall, ok := decodeSavedViewBody(w, r)
	if !ok {
		return
	}
	back, backOK := scrubBackPath(body.Back)
	if !jsonCall && !backOK {
		writeBulkError(w, r, http.StatusBadRequest, reasonMissingReturnPath)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/_views/_delete") {
		u.deleteSavedView(ctx, w, r, m, body, back, backOK, jsonCall)
		return
	}
	u.createSavedView(ctx, w, r, m, body, back, backOK, jsonCall)
}

const savedViewBodyLimit = 16 << 10

type savedViewBody struct {
	Name   string `json:"name"`
	Filter string `json:"filter"`
	Cols   string `json:"cols"`
	Back   string `json:"back"`
	Key    string `json:"key"`
}

func decodeSavedViewBody(w http.ResponseWriter, r *http.Request) (body savedViewBody, jsonCall, ok bool) {
	if handler.IsJSONContentType(r.Header.Get("Content-Type")) {
		if !decodeBody(w, r, savedViewBodyLimit, &body) {
			return savedViewBody{}, true, false
		}
		return body, true, true
	}
	if !parseBodyForm(w, r, savedViewBodyLimit) {
		return savedViewBody{}, false, false
	}
	f := r.PostForm
	return savedViewBody{Name: f.Get("name"), Filter: f.Get("filter"), Cols: f.Get("cols"), Back: f.Get("back"), Key: f.Get("key")}, false, true
}

func (u *UI) createSavedView(ctx context.Context, w http.ResponseWriter, r *http.Request, m *meta, body savedViewBody, back string, backOK, jsonCall bool) {
	name, filt := strings.TrimSpace(body.Name), strings.TrimSpace(body.Filter)
	if !textsafe.Storable(name) || !textsafe.Storable(filt) {
		writeBulkError(w, r, http.StatusBadRequest, reasonSavedBadText)
		return
	}
	var cols []string
	if strings.TrimSpace(body.Cols) != "" {
		cols = strings.Split(body.Cols, ",")
		for i, c := range cols {
			cols[i] = strings.TrimSpace(c)
		}
	}
	s := &listState{m: m, key: body.Key, p: listParamsFor(body.Key)}
	if filt != "" {
		if _, err := dsl.ParsePredicate(filt, u.queryableFields(ctx, m, nil)); err != nil {
			writeBulkError(w, r, http.StatusBadRequest, reasonSavedBadFilter)
			return
		}
	}
	if len(cols) > 0 && !s.validColsNames(cols) {
		writeBulkError(w, r, http.StatusBadRequest, reasonSavedBadCols)
		return
	}
	v, err := u.views.Create(ctx, SavedView{Entity: m.name, Name: name, Filter: filt, Columns: cols})
	if err != nil {
		writeSavedViewError(w, r, err)
		return
	}
	if jsonCall {
		ui.AddToast(w, ui.ToastTrigger{Variant: ui.StatusSuccess, TTL: 6000, Title: i18nui.EntitySavedSaved.Text(ctx)})
		writeBulkJSON(w, http.StatusOK, map[string]any{"id": v.ID})
		return
	}
	redirectSavedBack(w, r, back, backOK, withSavedParam(back, body.Key, v.ID))
}

func (u *UI) deleteSavedView(ctx context.Context, w http.ResponseWriter, r *http.Request, m *meta, body savedViewBody, back string, backOK, jsonCall bool) {
	id := r.URL.Query().Get("id")
	if id == "" || !textsafe.Storable(id) {
		writeStatusError(w, r, http.StatusNotFound)
		return
	}
	if err := u.views.Delete(ctx, m.name, id); err != nil {
		if errors.Is(err, ErrSavedViewNotFound) {
			writeStatusError(w, r, http.StatusNotFound)
			return
		}
		slog.ErrorContext(ctx, "entityui: saved view delete", "entity", m.name, "error", err)
		writeBulkError(w, r, http.StatusInternalServerError, reasonDeleteFailed)
		return
	}
	if jsonCall {
		ui.AddToast(w, ui.ToastTrigger{Variant: ui.StatusSuccess, TTL: 6000, Title: i18nui.EntitySavedDeleted.Text(ctx)})
		writeBulkJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	redirectSavedBack(w, r, back, backOK, withoutSavedParam(back, body.Key))
}

func redirectSavedBack(w http.ResponseWriter, r *http.Request, back string, backOK bool, target string) {
	if !backOK {
		writeBulkError(w, r, http.StatusBadRequest, reasonMissingReturnPath)
		return
	}
	loc, locOK := scrubBackPath(target)
	if !locOK {
		loc = back
	}
	http.Redirect(w, r, loc, http.StatusSeeOther)
}

func writeSavedViewError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, ErrSavedViewBlank):
		writeBulkError(w, r, http.StatusBadRequest, reasonViewNameRequired)
	case errors.Is(err, ErrSavedViewExists):
		writeBulkError(w, r, http.StatusConflict, reasonViewNameTaken)
	case errors.Is(err, ErrSavedViewCap):
		writeBulkError(w, r, http.StatusConflict, reasonTooManySavedViews)
	case errors.Is(err, ErrSavedViewTooLong):
		writeBulkError(w, r, http.StatusBadRequest, reasonViewTooLong)
	case errors.Is(err, ErrSavedViewNotFound):
		writeStatusError(w, r, http.StatusNotFound)
	default:
		writeBulkError(w, r, http.StatusInternalServerError, reasonSaveFailed)
	}
}

func withSavedParam(back, key, id string) string {
	return handler.WithQuery(back, func(q url.Values) { q.Set(param(key, "saved"), id) })
}

func withoutSavedParam(back, key string) string {
	return handler.WithQuery(back, func(q url.Values) { q.Del(param(key, "saved")) })
}
