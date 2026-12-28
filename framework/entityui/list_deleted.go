package entityui

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

const (
	deletedViewKey   = "deleted"
	deletedBodyLimit = 8 << 10
)

func (b *ListBuilder) deletedActions(ctx context.Context, s *listState, row map[string]any) render.HTML {
	m, id, back := s.m, s.m.rowID(row), listHref(s.path, s.q)
	var forms []render.HTML
	if canUpdate(ctx, m, id) {
		forms = append(forms, deletedWriteForm(ctx, m.api+"/"+m.idPath(id)+"/_restore",
			i18nui.EntityRestore.Text(ctx), ui.ButtonSecondary, interactive.Confirm{}, back))
	}
	if canDelete(ctx, m, id) {
		forms = append(forms, deletedWriteForm(ctx, m.api+"/"+m.idPath(id)+"/_purge",
			i18nui.EntityPurge.Text(ctx), ui.ButtonDanger, interactive.Confirm{
				Title:   i18nui.EntityPurgeTitle.Text(ctx, map[string]any{"entity": m.noun(ctx, false)}),
				Message: i18nui.EntityPurgeConfirm.Text(ctx), Accept: i18nui.EntityPurge.Text(ctx), Danger: true,
			}, back))
	}
	if len(forms) == 0 {
		return ""
	}
	return ui.Cluster(ui.ClusterConfig{Gap: ui.GapXS, Align: ui.AlignCenter, NoWrap: true}, forms...)
}

func deletedWriteForm(ctx context.Context, action, label string, variant ui.ButtonVariant, confirm interactive.Confirm, back string) render.HTML {
	rpc := interactive.Post(action).OnSuccess(interactive.Navigate(back))
	if confirm.Message != "" {
		rpc = rpc.WithConfirmDialog(confirm)
	}
	return ui.Form(ui.FormConfig{
		Action: action, Method: http.MethodPost, Ctx: ctx, HideSubmit: true, ExtraAttrs: rpc.Attrs(),
	},
		hiddenInput("back", back),
		ui.Button(ui.ButtonConfig{Ctx: ctx, Label: label, Type: "submit", Variant: variant}),
	)
}

// RestoreHandler serves POST <write base>/<id>/_restore under the caller's
// context. A JSON caller gets a toast and a status, a form post a 303 to
// its same-origin back path. Forbidden answers 403, a row out of scope or
// an entity without soft delete 404, a live row 409.
func (u *UI) RestoreHandler(entityName string) http.Handler {
	return u.serveDeletedWrite(entityName, "restore")
}

// PurgeHandler serves POST <write base>/<id>/_purge: it hard-deletes an
// already soft-deleted record (a live row answers 409); answers as RestoreHandler.
func (u *UI) PurgeHandler(entityName string) http.Handler {
	return u.serveDeletedWrite(entityName, "purge")
}

// canReadTrashed matches crud's trashedAllowedQ rule: soft-deleted rows are
// visible only to an authenticated caller, even on Public entities.
func canReadTrashed(ctx context.Context) bool { _, ok := handler.GetUser(ctx); return ok }

func (u *UI) serveDeletedWrite(entityName, op string) http.Handler {
	return postFormHandler(i18n.StatusPhrase(http.StatusForbidden), func(w http.ResponseWriter, r *http.Request) {
		u.handleDeletedWrite(w, r, entityName, op)
	})
}

func (u *UI) handleDeletedWrite(w http.ResponseWriter, r *http.Request, entityName, op string) {
	ctx, m, id, ok := u.prepareDeletedWrite(w, r, entityName)
	if !ok {
		return
	}
	back, jsonCall, ok := decodeDeletedWriteBack(w, r)
	if !ok || !u.requireDeletedRowVisible(ctx, w, r, m, op, id) {
		return
	}
	if err := runDeletedWrite(ctx, m, op, id); err != nil {
		writeDeletedWriteErr(ctx, w, r, m, op, err)
		return
	}
	if jsonCall {
		ui.AddToast(w, ui.ToastTrigger{Variant: ui.StatusSuccess, TTL: 6000, Title: trashToast(ctx, m, op)})
		writeBulkJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

func (u *UI) prepareDeletedWrite(w http.ResponseWriter, r *http.Request, entityName string) (context.Context, *meta, string, bool) {
	m, err := u.meta(entityName)
	if err != nil || !m.hasAPI || !m.e.Config.Scope.SoftDelete {
		writeStatusError(w, r, http.StatusNotFound)
		return nil, nil, "", false
	}
	ctx := m.withTranslator(crud.WithReadHooks(r.Context()))
	if !requireRead(w, r, ctx, m) {
		return nil, nil, "", false
	}
	if !canReadTrashed(ctx) {
		writeBulkError(w, r, http.StatusUnauthorized, handler.ReasonAuthenticationRequired)
		return nil, nil, "", false
	}
	id := crud.PathRecordID(r, m.keys)
	if id == "" {
		writeStatusError(w, r, http.StatusNotFound)
		return nil, nil, "", false
	}
	return ctx, m, id, true
}

func decodeDeletedWriteBack(w http.ResponseWriter, r *http.Request) (back string, jsonCall, ok bool) {
	if handler.IsJSONContentType(r.Header.Get("Content-Type")) {
		var body struct {
			Back string `json:"back"`
		}
		if !decodeBody(w, r, deletedBodyLimit, &body) {
			return "", true, false
		}
		back, _ = scrubBackPath(body.Back)
		return back, true, true
	}
	if !parseBodyForm(w, r, deletedBodyLimit) {
		return "", false, false
	}
	back, haveBack := scrubBackPath(r.PostFormValue("back"))
	if !haveBack {
		writeBulkError(w, r, http.StatusBadRequest, reasonMissingReturnPath)
		return "", false, false
	}
	return back, false, true
}

func (u *UI) requireDeletedRowVisible(ctx context.Context, w http.ResponseWriter, r *http.Request, m *meta, op, id string) bool {
	visible, err := u.hookedRowVisible(ctx, m, id)
	if err != nil {
		slog.ErrorContext(ctx, "entityui: trash write read", "entity", m.name, "op", op, "error", err)
		writeBulkError(w, r, http.StatusInternalServerError, reasonWriteFailed)
		return false
	}
	if !visible {
		writeStatusError(w, r, http.StatusNotFound)
		return false
	}
	return true
}

func runDeletedWrite(ctx context.Context, m *meta, op, id string) error {
	if op == "restore" {
		return m.ch.RestoreOne(crud.WithReadHooks(ctx), id)
	}
	return m.ch.PurgeOne(crud.WithReadHooks(ctx), id)
}

func writeDeletedWriteErr(ctx context.Context, w http.ResponseWriter, r *http.Request, m *meta, op string, writeErr error) {
	switch {
	case errors.Is(writeErr, crud.ErrForbidden):
		writeStatusError(w, r, http.StatusForbidden)
	case crud.IsNotFound(writeErr), errors.Is(writeErr, crud.ErrNoSoftDelete):
		writeStatusError(w, r, http.StatusNotFound)
	case errors.Is(writeErr, crud.ErrNotSoftDeleted):
		writeBulkError(w, r, http.StatusConflict, reasonNotDeleted)
	case crud.IsHookRefusal(writeErr):
		writeBulkError(w, r, crud.HookRefusalStatus(writeErr), reasonWriteFailed)
	default:
		slog.ErrorContext(ctx, "entityui: trash write", "entity", m.name, "op", op, "error", writeErr)
		writeBulkError(w, r, http.StatusInternalServerError, reasonWriteFailed)
	}
}

func (u *UI) hookedRowVisible(ctx context.Context, m *meta, id string) (bool, error) {
	for _, deleted := range []bool{true, false} {
		ids, err := u.readIDs(ctx, m, []string{id}, deleted)
		if err != nil {
			return false, err
		}
		if len(ids) > 0 {
			return true, nil
		}
	}
	return false, nil
}

func trashToast(ctx context.Context, m *meta, op string) string {
	phrase := i18nui.EntityPurged
	if op == "restore" {
		phrase = i18nui.EntityRestored
	}
	return phrase.Text(ctx, map[string]any{"entity": m.singular(ctx)})
}

func scrubBackPath(s string) (string, bool) {
	if len(s) > 2048 || !handler.IsSafeRelativePath(s) {
		return "", false
	}
	for i := range len(s) {
		if s[i] < 0x20 || s[i] == 0x7f {
			return "", false
		}
	}
	return s, true
}
