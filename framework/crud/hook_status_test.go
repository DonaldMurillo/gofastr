package crud

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/hook"
)

func hookStatusHandler(t *testing.T, refuse error) *CrudHandler {
	t.Helper()
	db := setupDB(t, `CREATE TABLE hkstatus (id TEXT PRIMARY KEY, name TEXT)`)
	if _, err := db.Exec(`INSERT INTO hkstatus (id, name) VALUES ('r1', 'x')`); err != nil {
		t.Fatal(err)
	}
	ent := entity.Define("hkstatus", entity.EntityConfig{
		Name: "hkstatus", Table: "hkstatus",
		Fields: []schema.Field{{Name: "name", Type: schema.String, Required: true}},
	})
	ent.SetDB(db)
	ch := NewCrudHandler(ent, db)
	ch.Hooks = hook.NewHookRegistry()
	for _, ht := range []hook.HookType{hook.BeforeCreate, hook.BeforeUpdate, hook.BeforeDelete} {
		ch.Hooks.RegisterHook(ht, func(context.Context, any) error { return refuse })
	}
	return ch
}

// TestBeforeHookChoosesItsStatus: a refusing hook answered 400 whatever it
// returned, so "you may not change this field" could not be a 403.
func TestBeforeHookChoosesItsStatus(t *testing.T) {
	refusals := []struct {
		name string
		err  error
		want int
		text string
	}{
		{"plain error", errors.New("no thanks"), http.StatusBadRequest, "no thanks"},
		{"handler 403", handler.Errorf(http.StatusForbidden, "technicians may not reassign"), http.StatusForbidden, "technicians may not reassign"},
		{"handler 409 under a wrap", fmt.Errorf("job: %w", handler.Errorf(http.StatusConflict, "already billed")), http.StatusConflict, "already billed"},
		{"handler 409 over a validation error", &handler.Error{Code: http.StatusConflict, Message: "could not add the invoice", Err: NewValidationError(map[string][]schema.Violation{"internal_col": {{Reason: schema.ReasonRequired}}})}, http.StatusConflict, "could not add the invoice"},
		{"moved its own record", fmt.Errorf("move: %w", ErrReentrantMove), http.StatusConflict, "onflict"},
		{"nil validation error", (*ValidationError)(nil), http.StatusBadRequest, "validation failed"},
		{"wraps ErrForbidden", fmt.Errorf("not your crew: %w", ErrForbidden), http.StatusForbidden, "not your crew"},
		{"handler 500 is still a refusal", handler.Errorf(http.StatusInternalServerError, "odd"), http.StatusBadRequest, "odd"},
		{"handler 200 is still a refusal", handler.Errorf(http.StatusOK, "odd"), http.StatusBadRequest, "odd"},
	}
	for _, refusal := range refusals {
		ch := hookStatusHandler(t, refusal.err)
		t.Run(refusal.name, func(t *testing.T) {
			rr := serveHookStatus(t, http.MethodPost, "/hkstatus", `{"name":"n"}`, "", ch.Create())
			if rr.Code != refusal.want || !strings.Contains(rr.Body.String(), refusal.text) {
				t.Errorf("got %d %s, want %d with %q", rr.Code, rr.Body, refusal.want, refusal.text)
			}
			if strings.Contains(rr.Body.String(), "nternal") {
				t.Errorf("%s names the wrapped cause's column", rr.Body)
			}
			if got := HookRefusalStatus(&beforeHookError{err: refusal.err}); got != refusal.want {
				t.Errorf("HookRefusalStatus is %d, the route answers %d", got, refusal.want)
			}
		})
	}
}

func serveHookStatus(t *testing.T, method, path, body, id string, h http.HandlerFunc) *httptest.ResponseRecorder {
	t.Helper()
	req := makeRequest(t, RequestOpts{Method: method, Path: path, Body: body, UserID: "alice"})
	if id != "" {
		req.SetPathValue("id", id)
	}
	rr := httptest.NewRecorder()
	h(rr, req)
	return rr
}

func TestBeforeUpdateAndDeleteHooksChooseTheirStatus(t *testing.T) {
	ch := hookStatusHandler(t, handler.Errorf(http.StatusForbidden, "dispatchers only"))
	reg := hook.NewHookRegistry()
	for _, ht := range []hook.HookType{hook.BeforeUpdate, hook.BeforeDelete} {
		reg.RegisterHook(ht, func(context.Context, any) error { return handler.Errorf(http.StatusForbidden, "dispatchers only") })
	}
	ch.Hooks = reg
	for _, op := range []struct {
		name, method, body string
		h                  http.HandlerFunc
	}{
		{"update", http.MethodPatch, `{"name":"n"}`, ch.Update()},
		{"delete", http.MethodDelete, "", ch.Delete()},
	} {
		if rr := serveHookStatus(t, op.method, "/hkstatus/r1", op.body, "r1", op.h); rr.Code != http.StatusForbidden {
			t.Errorf("%s: got %d %s, want 403", op.name, rr.Code, rr.Body)
		}
	}
	var rows int
	if err := ch.DB.(*sql.DB).QueryRow(`SELECT COUNT(*) FROM hkstatus`).Scan(&rows); err != nil || rows != 1 {
		t.Errorf("rows after a refused delete: %d, %v, want 1", rows, err)
	}
}

func TestHookRefusalStatus(t *testing.T) {
	refused := &beforeHookError{err: handler.Errorf(http.StatusForbidden, "no")}
	if got := HookRefusalStatus(refused); got != http.StatusForbidden {
		t.Errorf("refusal: got %d, want 403", got)
	}
	for name, err := range map[string]error{
		"nil":           nil,
		"other error":   handler.Errorf(http.StatusForbidden, "no"),
		"hook panicked": &beforeHookError{err: &hook.PanicError{Value: "boom"}},
	} {
		if got := HookRefusalStatus(err); got != 0 {
			t.Errorf("%s: got %d, want 0", name, got)
		}
	}
}

// TestHookFieldErrorsReachTheClient: NewValidationError is documented for
// hooks, and a form puts each message at its field, but the body said only
// "validation failed".
func TestHookFieldErrorsReachTheClient(t *testing.T) {
	violations := map[string][]schema.Violation{"customer_id": {{Reason: schema.ReasonRequired}}}
	for name, refuse := range map[string]error{
		"crud":    NewValidationError(violations),
		"handler": handler.ValidationError(violations),
	} {
		ch := hookStatusHandler(t, refuse).WithJSONCase(CaseCamel)
		rr := serveHookStatus(t, http.MethodPost, "/hkstatus", `{"name":"n"}`, "", ch.Create())
		if rr.Code < 400 || rr.Code > 499 || !strings.Contains(rr.Body.String(), `"fields":{"customerId":["is required"]}`) {
			t.Errorf("%s: got %d %s, want the field's message", name, rr.Code, rr.Body)
		}
	}
}

// A handler.Error's wrapped cause is for the log, as in handler.WriteError.
func TestHookReasonReachesTheClient(t *testing.T) {
	refuse := handler.Fail(http.StatusForbidden, schema.ReasonRequired, nil)
	rr := serveHookStatus(t, http.MethodPost, "/hkstatus", `{"name":"n"}`, "", hookStatusHandler(t, refuse).Create())
	body := rr.Body.String()
	if rr.Code != http.StatusForbidden || !strings.Contains(body, `"reason":"`+schema.ReasonRequired.Code()+`"`) || strings.Contains(body, `"fields"`) {
		t.Errorf("got %d %s, want 403 with the reason's code and no fields", rr.Code, body)
	}
}

func TestHookErrorCauseStaysOutOfTheBody(t *testing.T) {
	ch := hookStatusHandler(t, &handler.Error{Code: http.StatusForbidden, Message: "not allowed", Err: errors.New("pq: secret_table missing")})
	for name, rr := range map[string]*httptest.ResponseRecorder{
		"create": serveHookStatus(t, http.MethodPost, "/hkstatus", `{"name":"n"}`, "", ch.Create()),
	} {
		if body := rr.Body.String(); rr.Code != http.StatusForbidden || strings.Contains(body, "secret_table") || !strings.Contains(body, "not allowed") {
			t.Errorf("%s: got %d %s", name, rr.Code, body)
		}
	}
}

// TestHooksNeverSeeTheFormToken: the page's own forms send the CSRF token
// as _csrf beside the fields, and a hook that allows some keys and refuses
// the rest refused every save made from the generated form.
func TestHooksNeverSeeTheFormToken(t *testing.T) {
	multipartBody := "--b\r\nContent-Disposition: form-data; name=\"_csrf\"\r\n\r\ntok\r\n" +
		"--b\r\nContent-Disposition: form-data; name=\"name\"\r\n\r\nn\r\n" +
		"--b\r\nContent-Disposition: form-data; name=\"nope\"\r\n\r\nx\r\n--b--\r\n"
	for _, tc := range []struct{ name, contentType, body string }{
		{"json", "application/json", `{"_csrf":"tok","name":"n","nope":"x"}`},
		{"multipart", "multipart/form-data; boundary=b", multipartBody},
	} {
		ch := hookStatusHandler(t, nil)
		var seen []string
		ch.Hooks.RegisterHook(hook.BeforeUpdate, func(_ context.Context, data any) error {
			seen = slices.Sorted(maps.Keys(data.(map[string]any)))
			return nil
		})
		req := makeRequest(t, RequestOpts{Method: http.MethodPatch, Path: "/hkstatus/r1", Body: tc.body, UserID: "alice"})
		req.Header.Set("Content-Type", tc.contentType)
		req.SetPathValue("id", "r1")
		ch.Update()(httptest.NewRecorder(), req)
		if !slices.Contains(seen, "name") || slices.Contains(seen, "_csrf") || !slices.Contains(seen, "nope") {
			t.Errorf("%s: the hook saw %v, want name, the undeclared nope and no _csrf", tc.name, seen)
		}
	}
}

func TestAFieldNamedLikeTheFormTokenIsKept(t *testing.T) {
	ent := entity.Define("hktoken", entity.EntityConfig{
		Name: "hktoken", Table: "hktoken",
		Fields: []schema.Field{{Name: "form_token", WireName: "_csrf", Type: schema.String}},
	})
	ch := NewCrudHandler(ent, nil)
	var form bytes.Buffer
	mw := multipart.NewWriter(&form)
	_ = mw.WriteField("_csrf", "mine")
	_ = mw.Close()
	upload := httptest.NewRequest(http.MethodPost, "/hktoken", &form)
	upload.Header.Set("Content-Type", mw.FormDataContentType())
	for name, req := range map[string]*http.Request{
		"json":      makeRequest(t, RequestOpts{Method: http.MethodPost, Path: "/hktoken", Body: `{"_csrf":"mine"}`, UserID: "alice"}),
		"multipart": upload,
	} {
		body, _, err := ch.readRequestBody(req)
		if err != nil || body["form_token"] != "mine" {
			t.Errorf("%s: got %v, %v, want the entity's own field", name, body, err)
		}
	}
}

// TestNestedHookRefusalNamesItsChild: a nested write's hook refusal keeps
// its status, and its field messages carry the child's path, so a form
// does not show them on the parent's input of the same name.
func TestNestedHookRefusalNamesItsChild(t *testing.T) {
	violations := map[string][]schema.Violation{"display_name": {{Reason: schema.ReasonRequired}}}
	for _, test := range []struct {
		name   string
		refuse error
		want   int
		text   string
	}{
		{"crud fields", NewValidationError(violations), http.StatusBadRequest, `"fields":{"guests.0.display":["is required"]}`},
		{"handler fields", handler.ValidationError(violations), http.StatusBadRequest, `"fields":{"guests.0.display":["is required"]}`},
		{"own status", &handler.Error{Code: http.StatusForbidden, Message: "not your guest", Err: NewValidationError(violations)}, http.StatusForbidden, `"not your guest"`},
		{"plain error", errors.New("no thanks"), http.StatusBadRequest, "guests.0: no thanks"},
	} {
		t.Run(test.name, func(t *testing.T) {
			database := setupDB(t,
				`CREATE TABLE posts (id TEXT PRIMARY KEY, display_name TEXT)`,
				`CREATE TABLE guests (id TEXT PRIMARY KEY, post_id TEXT, display_name TEXT)`,
			)
			guests := cascadeEntity("guests", []schema.Field{
				{Name: "post_id", Type: schema.String},
				{Name: "display_name", WireName: "display", Type: schema.String},
			})
			posts := cascadeEntity("posts", []schema.Field{{Name: "display_name", Type: schema.String}},
				entity.HasMany("guests", "guests", "post_id").WithCascadeWrite(true))
			ch := cascadeHandler(database, CaseSnake, posts, guests)
			ch.Hooks = hook.NewHookRegistry()
			child := hook.NewHookRegistry()
			child.RegisterHook(hook.BeforeCreate, func(context.Context, any) error { return test.refuse })
			ch.ChildHooks = func(string) *hook.HookRegistry { return child }
			rr := serveHookStatus(t, http.MethodPost, "/posts", `{"guests":[{"display":"g"}]}`, "", ch.Create())
			if rr.Code != test.want || !strings.Contains(rr.Body.String(), test.text) {
				t.Errorf("got %d %s, want %d with %s", rr.Code, rr.Body, test.want, test.text)
			}
		})
	}
}
