package handler

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/internal/clientip"
	"github.com/DonaldMurillo/gofastr/internal/scrubtest"
)

type errorResponse struct {
	Error        string              `json:"error"`
	Code         int                 `json:"code"`
	Reason       string              `json:"reason,omitempty"`
	Fields       map[string][]string `json:"fields,omitempty"`
	FieldReasons map[string][]string `json:"field_reasons,omitempty"`
	Success      bool                `json:"success"`
}

func assertFlatEnvelope(t *testing.T, status int, raw []byte, wantReason string) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("body is not JSON: %v: %s", err, raw)
	}
	if msg, ok := body["error"].(string); !ok || msg == "" {
		t.Fatalf(`"error" = %#v, want message text: %s`, body["error"], raw)
	}
	if code, ok := body["code"].(float64); !ok || int(code) != status {
		t.Errorf(`"code" = %#v, want %d: %s`, body["code"], status, raw)
	}
	if s, ok := body["success"].(bool); !ok || s {
		t.Errorf(`"success" = %#v, want false: %s`, body["success"], raw)
	}
	if wantReason != "" {
		if r, _ := body["reason"].(string); r != wantReason {
			t.Errorf(`"reason" = %#v, want %q: %s`, body["reason"], wantReason, raw)
		}
	} else if _, has := body["reason"]; has {
		t.Errorf(`"reason" sent for an error with none: %s`, raw)
	}
	if _, has := body["message"]; has {
		t.Errorf("nested-envelope key \"message\" at top level: %s", raw)
	}
	return body
}

func TestWriteError_FlatEnvelope(t *testing.T) {
	for _, tc := range []struct {
		name       string
		err        error
		status     int
		wantMsg    string
		wantReason string
	}{
		{"phrased", Fail(http.StatusUnauthorized, ReasonAuthenticationRequired), 401, ReasonAuthenticationRequired.English(), ReasonAuthenticationRequired.Code()},
		{"own wording", Errorf(http.StatusTeapot, "short and stout"), 418, "short and stout", ""},
		{"not an *Error", errors.New("pq: secret"), 500, "internal server error", "internal"},
		{"validation, no fields", ValidationError(nil), 400, "validation failed", "validation_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			WriteError(w, nil, tc.err)
			if w.Code != tc.status {
				t.Fatalf("status %d, want %d", w.Code, tc.status)
			}
			body := assertFlatEnvelope(t, tc.status, w.Body.Bytes(), tc.wantReason)
			if body["error"] != tc.wantMsg {
				t.Errorf(`"error" = %q, want %q`, body["error"], tc.wantMsg)
			}
			if _, has := body["fields"]; has {
				t.Errorf(`"fields" sent with no violations: %s`, w.Body)
			}
		})
	}
}

func TestWriteError_FlatEnvelopeCarriesFields(t *testing.T) {
	w := httptest.NewRecorder()
	WriteError(w, nil, ValidationError(map[string][]schema.Violation{
		"email": {{Reason: schema.ReasonRequired}},
	}))
	body := assertFlatEnvelope(t, 400, w.Body.Bytes(), "validation_failed")
	fields, _ := body["fields"].(map[string]any)
	reasons, _ := body["field_reasons"].(map[string]any)
	if got, _ := fields["email"].([]any); len(got) != 1 || got[0] != "is required" {
		t.Errorf(`"fields" = %v: %s`, body["fields"], w.Body)
	}
	if got, _ := reasons["email"].([]any); len(got) != 1 || got[0] != "required" {
		t.Errorf(`"field_reasons" = %v: %s`, body["field_reasons"], w.Body)
	}
}

func TestHandlerAdapter_FlatEnvelope(t *testing.T) {
	type in struct {
		Name string `json:"name"`
	}
	h := HandlerAdapter(func(_ context.Context, v in) (struct{}, error) {
		if v.Name == "taken" {
			return struct{}{}, Fail(http.StatusConflict, i18n.StatusPhrase(http.StatusConflict))
		}
		return struct{}{}, nil
	})
	post := func(body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h(w, decJSONPost("/", body))
		return w
	}
	for _, tc := range []struct {
		name, body, reason string
		want               int
	}{
		{"bind 400", `{"name":`, "invalid_json", http.StatusBadRequest},
		{"body cap 413", `{"name":"` + string(bytes.Repeat([]byte("a"), maxBodyBytes+1)) + `"}`, i18n.StatusPhrase(http.StatusRequestEntityTooLarge).Code(), http.StatusRequestEntityTooLarge},
		{"handler error", `{"name":"taken"}`, "conflict", http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := post(tc.body)
			if w.Code != tc.want {
				t.Fatalf("status %d: %s", w.Code, w.Body)
			}
			assertFlatEnvelope(t, tc.want, w.Body.Bytes(), tc.reason)
		})
	}
}

func TestWriteErrorIsTheEnvelope(t *testing.T) {
	for _, tc := range []struct {
		err        error
		wantStatus int
		want       string
	}{
		{Fail(http.StatusUnauthorized, i18n.StatusPhrase(http.StatusUnauthorized)), 401, `{"code":401,"error":"unauthorized","reason":"unauthorized","success":false}`},
		{Fail(999, i18n.StatusPhrase(http.StatusConflict)), 500, `{"code":500,"error":"conflict","reason":"conflict","success":false}`},
		{Errorf(http.StatusBadRequest, ""), 400, `{"code":400,"error":"","success":false}`},
	} {
		w := httptest.NewRecorder()
		WriteError(w, nil, tc.err)
		if got := strings.TrimSpace(w.Body.String()); got != tc.want {
			t.Errorf("%v: body %s, want %s", tc.err, got, tc.want)
		}
		if w.Code != tc.wantStatus {
			t.Errorf("%v: answered %d, want %d", tc.err, w.Code, tc.wantStatus)
		}
	}
}

func TestWriteErrorTranslatesForRequest(t *testing.T) {
	cat := i18n.NewMapCatalog()
	cat.Set("fr", "error.validation_failed", i18n.Message{Text: "validation échouée"})
	cat.Set("fr", "validation.required", i18n.Message{Text: "est obligatoire"})
	ctx := i18n.WithTranslator(i18n.WithContext(context.Background(), i18n.Locale{Tag: "fr"}), i18n.NewTranslator(cat, "en"))
	w := httptest.NewRecorder()
	WriteError(w, httptest.NewRequest("POST", "/", nil).WithContext(ctx), ValidationError(map[string][]schema.Violation{"title": {{Reason: schema.ReasonRequired}}}))
	var body errorResponse
	if err := json.NewDecoder(w.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body.Error != "validation échouée" || body.Reason != "validation_failed" {
		t.Fatalf("message %q reason %q", body.Error, body.Reason)
	}
	if body.Fields["title"][0] != "est obligatoire" || body.FieldReasons["title"][0] != "required" {
		t.Fatalf("fields %v reasons %v", body.Fields, body.FieldReasons)
	}
}

func TestWriteErrorAppMessageHasNoReason(t *testing.T) {
	w := httptest.NewRecorder()
	WriteError(w, nil, Errorf(404, "no such widget"))
	var body errorResponse
	_ = json.NewDecoder(w.Body).Decode(&body)
	if body.Error != "no such widget" || body.Reason != "" {
		t.Fatalf("message %q reason %q", body.Error, body.Reason)
	}
}

func TestWriteErrorInternalHasReason(t *testing.T) {
	w := httptest.NewRecorder()
	WriteError(w, nil, context.Canceled)
	var body errorResponse
	_ = json.NewDecoder(w.Body).Decode(&body)
	if body.Reason != "internal" || body.Error != "internal server error" {
		t.Fatalf("message %q reason %q", body.Error, body.Reason)
	}
}

func TestRespondEncodeFailureIs500(t *testing.T) {
	for name, out := range map[string]any{
		"nan":     map[string]any{"score": math.NaN()},
		"channel": map[string]any{"c": make(chan int)},
	} {
		t.Run(name, func(t *testing.T) {
			w := httptest.NewRecorder()
			Respond(w, httptest.NewRequest(http.MethodGet, "/", nil), out)
			if w.Code != http.StatusInternalServerError {
				t.Fatalf("status %d, want 500; body %q", w.Code, w.Body.String())
			}
			if body := w.Body.String(); strings.Contains(body, "NaN") || strings.Contains(body, "unsupported") {
				t.Fatalf("encode error leaked into body: %s", body)
			}
		})
	}
	w := httptest.NewRecorder()
	Respond(w, httptest.NewRequest(http.MethodGet, "/", nil), map[string]int{"n": 1})
	if w.Code != http.StatusOK || w.Body.String() != "{\"n\":1}\n" {
		t.Fatalf("ok value: %d %q", w.Code, w.Body.String())
	}
}

type ctTestResponse struct{ ct, body string }

func (r ctTestResponse) ContentType() string { return r.ct }
func (r ctTestResponse) WriteBody(w http.ResponseWriter) error {
	_, err := w.Write([]byte(r.body))
	return err
}

func TestRespond_SanitizesContentType(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	for _, ct := range []string{
		"application/json\r\nX-Injected: 1",
		"text/html\nSet-Cookie: owned=1",
		"image/png\rContent-Length: 0",
		"text/css\x00text/html",
		"application/json\x7ftrailer",
	} {
		t.Run(ct, func(t *testing.T) {
			rec := httptest.NewRecorder()
			Respond(rec, req, ctTestResponse{ct: ct, body: "ok"})
			if got := rec.Header().Get("Content-Type"); strings.ContainsAny(got, "\r\n\x00\x7f") {
				t.Fatalf("unsanitized Content-Type reached response: %q", got)
			}
		})
	}
}

func TestRespond_SetsNosniffOnCustomTypes(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	for name, out := range map[string]any{
		"html":   HTML("<p>hi</p>"),
		"sse":    SSE{Event: "msg", Data: "ok"},
		"raw":    RawBytes{Data: []byte("x"), CT: "image/png"},
		"custom": ctTestResponse{ct: "application/zip", body: "x"},
	} {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			Respond(rec, req, out)
			if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
				t.Fatalf("custom response %q missing nosniff (got %q)", name, got)
			}
		})
	}
}

func TestRespond_RawBytesCTSanitized(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	for _, tc := range []struct{ name, in, want string }{
		{"crlf smuggle", "image/png\r\nX-Injected: 1", "image/pngX-Injected: 1"},
		{"lone CR", "text/csv\rSet-Cookie: owned=1", "text/csvSet-Cookie: owned=1"},
		{"nul", "a\x00b", "ab"},
		{"del", "x\x7fy", "xy"},
		{"all control -> fallback", "\r\n\x00\x7f", "application/octet-stream"},
		{"empty -> fallback", "", "application/octet-stream"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			Respond(rec, req, RawBytes{Data: []byte("x"), CT: tc.in})
			got := rec.Header().Get("Content-Type")
			if strings.ContainsAny(got, "\r\n\x00\x7f") || got != tc.want {
				t.Fatalf("Content-Type = %q, want %q", got, tc.want)
			}
		})
	}
	rec := httptest.NewRecorder()
	Respond(rec, req, ctTestResponse{ct: "", body: "x"})
	if got := rec.Header().Get("Content-Type"); got != "application/octet-stream" {
		t.Fatalf("custom empty Content-Type fallback: got %q", got)
	}
}

func TestWriteError_WrappedErrorGeneric500(t *testing.T) {
	inner := Errorf(http.StatusNotFound, "user 42 in shard db-prod-07")
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"wrapped *Error", fmt.Errorf("lookup failed: %w", inner)},
		{"nil error", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			WriteError(rec, nil, tc.err)
			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("expected 500, got %d", rec.Code)
			}
			body := rec.Body.String()
			for _, secret := range []string{"user 42", "shard", "lookup failed"} {
				if strings.Contains(body, secret) {
					t.Fatalf("inner error leaked: %s", body)
				}
			}
			if !strings.Contains(body, "internal server error") {
				t.Fatalf("expected generic 500 body, got: %s", body)
			}
		})
	}
}

func TestWriteError_NilOrOutOfRangeCodeIs500(t *testing.T) {
	var nilErr *Error
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"typed nil *Error", nilErr},
		{"code 0", &Error{Message: "bad thing"}},
		{"code 100", Errorf(http.StatusContinue, "nope")},
		{"code 200", Errorf(http.StatusOK, "nope")},
		{"code 302", Errorf(http.StatusFound, "nope")},
		{"code 600", Errorf(600, "nope")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { WriteError(w, r, tc.err) }))
			defer srv.Close()
			resp, err := http.Get(srv.URL)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusInternalServerError || !strings.Contains(string(body), `"code":500`) {
				t.Fatalf("client saw status %d body %s, want 500", resp.StatusCode, body)
			}
		})
	}
	rec := httptest.NewRecorder()
	WriteError(rec, nil, Errorf(http.StatusTeapot, "short and stout"))
	if rec.Code != http.StatusTeapot {
		t.Errorf("code 418: status %d, want 418", rec.Code)
	}
}

func TestRespond_NoServerHeader(t *testing.T) {
	w := httptest.NewRecorder()
	Respond(w, httptest.NewRequest(http.MethodGet, "/", nil), map[string]bool{"ok": true})
	if server := w.Header().Get("Server"); server != "" {
		t.Fatalf("response disclosed Server header: %q", server)
	}
}

func TestRespond_XContentTypeOptions(t *testing.T) {
	w := httptest.NewRecorder()
	Respond(w, httptest.NewRequest(http.MethodGet, "/", nil), HTML("<p>safe</p>"))
	if got := w.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("HTML response missing nosniff: %q", got)
	}
}

func TestRespondJSON_SetsNoSniff(t *testing.T) {
	w := httptest.NewRecorder()
	Respond(w, httptest.NewRequest(http.MethodGet, "/", nil), map[string]any{"ok": true})
	if got := w.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("JSON response missing nosniff: %q", got)
	}
}

func TestWriteError_SetsNoSniff(t *testing.T) {
	w := httptest.NewRecorder()
	WriteError(w, nil, Errorf(http.StatusBadRequest, "bad input"))
	if got := w.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("error JSON missing nosniff: %q", got)
	}
}

type testSecurityUser struct{ id string }

func (u *testSecurityUser) GetID() string { return u.id }

func TestContext_UserIsolation(t *testing.T) {
	ctx1 := SetUser(httptest.NewRequest(http.MethodGet, "/", nil).Context(), &testSecurityUser{id: "alice"})
	ctx2 := SetUser(httptest.NewRequest(http.MethodGet, "/", nil).Context(), &testSecurityUser{id: "bob"})
	u1, ok1 := GetUser(ctx1)
	u2, ok2 := GetUser(ctx2)
	if !ok1 || !ok2 {
		t.Fatalf("GetUser failed: ok1=%v ok2=%v", ok1, ok2)
	}
	if u1.(interface{ GetID() string }).GetID() != "alice" || u2.(interface{ GetID() string }).GetID() != "bob" {
		t.Errorf("user isolation failed")
	}
}

func TestContext_NilContextSafe(t *testing.T) {
	if u, ok := GetUser(context.Background()); ok || u != nil {
		t.Errorf("GetUser on empty context = (%v, %v)", u, ok)
	}
}

func TestContext_TypedKeysNeverCrossRead(t *testing.T) {
	ctx := SetLogger(SetRequestID(SetTenant(SetUser(context.Background(), "user-1"), "tenant-1"), "req-1"), "logger-1")
	if u, ok := GetUser(ctx); !ok || u != "user-1" {
		t.Fatalf("GetUser = (%v, %v)", u, ok)
	}
	if tn, ok := GetTenant(ctx); !ok || tn != "tenant-1" {
		t.Fatalf("GetTenant = (%v, %v)", tn, ok)
	}
	if id, ok := GetRequestID(ctx); !ok || id != "req-1" {
		t.Fatalf("GetRequestID = (%v, %v)", id, ok)
	}
	if l, ok := GetLogger(ctx); !ok || l != "logger-1" {
		t.Fatalf("GetLogger = (%v, %v)", l, ok)
	}
	onlyTenant := SetTenant(context.Background(), "t")
	if _, ok := GetUser(onlyTenant); ok {
		t.Fatal("phantom user read from tenant-only context")
	}
	if _, ok := GetRequestID(onlyTenant); ok {
		t.Fatal("phantom request id read from tenant-only context")
	}
}

type recheckRolesKey struct{}

func TestRecheckPrincipalRunsAndResets(t *testing.T) {
	ctx := context.Background()
	if _, ok := RecheckPrincipal(ctx); !ok {
		t.Fatal("nothing installed must re-check as ok")
	}
	live := true
	ctx = SetUser(ctx, "alice")
	ctx = WithPrincipalCheck(ctx, func(c context.Context) (context.Context, bool) {
		if !live {
			return c, false
		}
		return SetUser(c, "alice-fresh"), true
	})
	ctx = AddPrincipalCheck(ctx, func(c context.Context) (context.Context, bool) {
		u, _ := GetUser(c)
		return context.WithValue(c, recheckRolesKey{}, "roles-of-"+u.(string)), true
	})
	got, ok := RecheckPrincipal(ctx)
	if !ok {
		t.Fatal("live principal failed re-check")
	}
	if u, _ := GetUser(got); u != "alice-fresh" {
		t.Fatalf("user = %v, want alice-fresh", u)
	}
	if r := got.Value(recheckRolesKey{}); r != "roles-of-alice-fresh" {
		t.Fatalf("derivation saw %v", r)
	}
	if _, ok := RecheckPrincipal(got); !ok {
		t.Fatal("refreshed context lost check")
	}
	live = false
	if _, ok := RecheckPrincipal(ctx); ok {
		t.Fatal("revoked principal passed re-check")
	}
	if _, ok := RecheckPrincipal(SetUser(ctx, "bob")); !ok {
		t.Fatal("SetUser kept previous principal check")
	}
}

type errSecret string

func (e errSecret) Error() string { return string(e) }

type panicMidBody struct{}

func (panicMidBody) ContentType() string { return "text/html; charset=utf-8" }
func (panicMidBody) WriteBody(w http.ResponseWriter) error {
	_, _ = w.Write([]byte("<p>partial"))
	panic("render failed")
}

func TestHandlerAdapter_PanicNoLeak(t *testing.T) {
	for _, tc := range []struct {
		name   string
		panic  any
		secret string
	}{
		{"db driver string", `pq: password authentication failed for user "admin" at /secret/path`, "pq:"},
		{"wrapped error value", errSecret("connect to 10.0.0.5:5432: refused"), "10.0.0.5"},
		{"internal path", "open /var/lib/app/secrets.key: permission denied", "secrets.key"},
		{"raw struct", struct{ Token string }{Token: "sk-live-abc123"}, "sk-live-abc123"}, // not-a-secret: fake token exercising the redaction path under test
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := HandlerAdapter(func(context.Context, struct{}) (struct{}, error) { panic(tc.panic) })
			w := httptest.NewRecorder()
			h(w, httptest.NewRequest(http.MethodGet, "/", nil))
			if w.Code != http.StatusInternalServerError {
				t.Fatalf("expected 500, got %d", w.Code)
			}
			body := w.Body.String()
			if strings.Contains(body, tc.secret) || !strings.Contains(body, "internal server error") {
				t.Errorf("unexpected 500 body: %s", body)
			}
		})
	}
}

func TestHandlerAdapter_PanicAfterResponseStartedAborts(t *testing.T) {
	h := HandlerAdapter(Handler[struct{}, panicMidBody](func(context.Context, struct{}) (panicMidBody, error) {
		return panicMidBody{}, nil
	}))
	w := httptest.NewRecorder()
	func() {
		defer func() {
			if rec := recover(); rec != http.ErrAbortHandler {
				t.Errorf("recovered %v, want http.ErrAbortHandler", rec)
			}
		}()
		h(w, httptest.NewRequest(http.MethodGet, "/", nil))
	}()
	if body := w.Body.String(); body != "<p>partial" {
		t.Errorf("body = %q, want partial page only", body)
	}
	srv := httptest.NewServer(h)
	defer srv.Close()
	resp, err := http.Get(srv.URL)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	if body, readErr := io.ReadAll(resp.Body); readErr == nil {
		t.Errorf("status %d body %q read cleanly; want aborted", resp.StatusCode, body)
	}
}

func TestHandlerAdapterRedPanicLogScrub(t *testing.T) {
	sink := &scrubtest.Sink{}
	scrubtest.InstallDefault(t, sink)
	malicious := "x\r\n\u202E\u009bINJECT\x00\x7f"
	h := HandlerAdapter[struct{}, struct{}](func(context.Context, struct{}) (struct{}, error) {
		panic(fmt.Sprintf("bad input %s", malicious))
	})
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("got %d, want 500", rec.Code)
	}
	got := sink.Get("error")
	if got == "" {
		t.Fatalf("panic never reached slog sink (attrs=%v)", sink.Attrs())
	}
	for _, bad := range []string{"\r", "\u202E", "\u009B", "\x00", "\x7f"} {
		if strings.Contains(got, bad) {
			t.Errorf("raw %q present in error attr %q", bad, got)
		}
	}
	h2 := HandlerAdapter[struct{}, struct{}](func(context.Context, struct{}) (struct{}, error) {
		panic("benign panic message")
	})
	rec2 := httptest.NewRecorder()
	h2(rec2, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec2.Code != http.StatusInternalServerError || !strings.Contains(sink.Get("error"), "benign panic message") {
		t.Errorf("benign panic failed: code=%d attr=%q", rec2.Code, sink.Get("error"))
	}
}

func TestRespondSSE_StripsNewlinesFromEventName(t *testing.T) {
	rec := httptest.NewRecorder()
	Respond(rec, httptest.NewRequest(http.MethodGet, "/events", nil), SSE{Event: "update\nretry: 0", Data: "safe"})
	if body := rec.Body.String(); strings.Contains(body, "retry: 0") {
		t.Fatalf("event name injected SSE control field: %q", body)
	}
}

func TestRespondSSE_StripsNewlinesFromEventID(t *testing.T) {
	rec := httptest.NewRecorder()
	Respond(rec, httptest.NewRequest(http.MethodGet, "/events", nil), SSE{ID: "42\nretry: 0", Event: "update", Data: "safe"})
	if body := rec.Body.String(); strings.Contains(body, "retry: 0") {
		t.Fatalf("event id injected SSE control field: %q", body)
	}
}

func TestRespondSSE_DataCannotInjectSecondEvent(t *testing.T) {
	rec := httptest.NewRecorder()
	Respond(rec, httptest.NewRequest(http.MethodGet, "/events", nil), SSE{Event: "update", Data: "hello\n\nid: forged\nevent: admin\ndata: owned"})
	if body := rec.Body.String(); strings.Contains(body, "\n\nevent: admin") || strings.Contains(body, "\n\nid: forged") {
		t.Fatalf("data injected second SSE frame: %q", body)
	}
}

func TestIsHTTPSReadsTrustedProxiesFromContext(t *testing.T) {
	for _, tc := range []struct {
		name    string
		tls     bool
		proto   string
		trusted []string
		want    bool
	}{
		{"plain", false, "", nil, false},
		{"direct TLS", true, "", nil, true},
		{"untrusted peer", false, "https", nil, false},
		{"unlisted peer", false, "https", []string{"10.0.0.1"}, false},
		{"listed peer", false, "https", []string{"192.0.2.0/24"}, true},
		{"listed peer says http", false, "http", []string{"192.0.2.0/24"}, false},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r = r.WithContext(clientip.WithTrusted(r.Context(), clientip.ParseProxies(tc.trusted)))
		if tc.tls {
			r.TLS = &tls.ConnectionState{}
		}
		if tc.proto != "" {
			r.Header.Set("X-Forwarded-Proto", tc.proto)
		}
		if got := IsHTTPS(r); got != tc.want {
			t.Errorf("%s: IsHTTPS = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestRefuseCrossSite(t *testing.T) {
	h := RefuseCrossSite(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	for _, tc := range []struct {
		name, method, ct string
		hdr              map[string]string
		wantRefused      bool
	}{
		{"cross-site form POST", "POST", "application/x-www-form-urlencoded", map[string]string{"Sec-Fetch-Site": "cross-site"}, true},
		{"cross-site multipart via Origin", "POST", "multipart/form-data; boundary=x", map[string]string{"Origin": "https://evil.example"}, true},
		{"cross-site text/plain DELETE", "DELETE", "text/plain", map[string]string{"Sec-Fetch-Site": "cross-site"}, true},
		{"cross-site bodyless PUT", "PUT", "", map[string]string{"Sec-Fetch-Site": "cross-site"}, true},
		{"same-origin form POST", "POST", "application/x-www-form-urlencoded", map[string]string{"Sec-Fetch-Site": "same-origin"}, false},
		{"curl POST (no browser headers)", "POST", "application/x-www-form-urlencoded", nil, false},
		{"cross-site JSON POST (preflighted)", "POST", "application/json", map[string]string{"Sec-Fetch-Site": "cross-site"}, false},
		{"cross-site GET", "GET", "", map[string]string{"Sec-Fetch-Site": "cross-site"}, false},
		{"cross-site CORS preflight", "OPTIONS", "", map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://spa.example", "Access-Control-Request-Method": "POST"}, false},
	} {
		r := httptest.NewRequest(tc.method, "http://app.example/form", strings.NewReader("a=1"))
		r.Host = "app.example"
		if tc.ct != "" {
			r.Header.Set("Content-Type", tc.ct)
		}
		for k, v := range tc.hdr {
			r.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if refused := rec.Code == http.StatusForbidden; refused != tc.wantRefused {
			t.Errorf("%s: status %d; refused=%v, want %v", tc.name, rec.Code, refused, tc.wantRefused)
		}
	}
}

func TestIsCrossSiteRequest(t *testing.T) {
	for _, tc := range []struct {
		name, sfs, origin string
		want              bool
	}{
		{"same-origin fetch metadata", "same-origin", "https://evil.example", false},
		{"none is a navigation", "none", "", false},
		{"cross-site refused", "cross-site", "https://app.example", true},
		{"same-site sibling subdomain falls through to Origin", "same-site", "https://evil.app.example", true},
		{"same-site sibling port falls through to Origin", "same-site", "http://localhost:3000", true},
		{"same-site with matching Origin", "same-site", "https://app.example", false},
		{"same-site with null Origin", "same-site", "null", true},
		{"same-site with no Origin", "same-site", "", true},
		{"same-site with unparseable Origin", "same-site", "://", true},
		{"unknown value falls through", "weird", "https://evil.example", true},
		{"no metadata, foreign Origin", "", "https://evil.example", true},
		{"no metadata, matching Origin case-folded", "", "https://APP.example", false},
		{"no metadata, null Origin", "", "null", false},
		{"no metadata, no Origin (curl)", "", "", false},
		{"no metadata, unparseable Origin", "", "://", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", "/", nil)
			r.Host = "app.example"
			if tc.sfs != "" {
				r.Header.Set("Sec-Fetch-Site", tc.sfs)
			}
			if tc.origin != "" {
				r.Header.Set("Origin", tc.origin)
			}
			if got := IsCrossSiteRequest(r); got != tc.want {
				t.Fatalf("IsCrossSiteRequest = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestIsCrossSiteRequestReadsEveryFetchSiteLine(t *testing.T) {
	req := func(lines ...string) *http.Request {
		r := httptest.NewRequest("POST", "/", nil)
		r.Host = "app.example"
		for _, line := range lines {
			r.Header.Add("Sec-Fetch-Site", line)
		}
		return r
	}
	for _, tc := range []struct {
		name   string
		lines  []string
		origin string
		want   bool
	}{
		{"same-origin on one line, cross-site on the next", []string{"same-origin", "Cross-Site"}, "https://app.example", true},
		{"cross-site in a comma list", []string{"same-origin, cross-site"}, "https://app.example", true},
		{"mixed-case cross-site", []string{"Cross-Site"}, "https://app.example", true},
		{"mixed-case same-site falls through to Origin", []string{"SAME-SITE"}, "https://evil.app.example", true},
		{"same-site beats same-origin on another line", []string{"Same-Origin", "same-site"}, "null", true},
		{"mixed-case same-origin", []string{"Same-Origin"}, "https://evil.example", false},
		{"none", []string{"none"}, "https://evil.example", false},
		{"an unknown value still falls through to Origin", []string{"same-origin, weird"}, "https://evil.example", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := req(tc.lines...)
			if tc.origin != "" {
				r.Header.Set("Origin", tc.origin)
			}
			if got := IsCrossSiteRequest(r); got != tc.want {
				t.Errorf("IsCrossSiteRequest(%v, %q) = %v, want %v", tc.lines, tc.origin, got, tc.want)
			}
		})
	}
	for _, tc := range []struct {
		lines []string
		want  bool
	}{
		{[]string{"cross-site"}, true},
		{[]string{"same-origin", "Cross-Site"}, true},
		{[]string{"SAME-SITE"}, true},
		{[]string{"same-origin"}, false},
		{[]string{"none"}, false},
		{nil, false},
	} {
		if got := IsCrossOriginFetchMetadata(req(tc.lines...)); got != tc.want {
			t.Errorf("IsCrossOriginFetchMetadata(%v) = %v, want %v", tc.lines, got, tc.want)
		}
	}
}

func TestIsForgeableRequest(t *testing.T) {
	for ct, want := range map[string]bool{
		"":                                  true,
		"application/x-www-form-urlencoded": true,
		"multipart/form-data; boundary=x":   true,
		"Text/Plain; charset=utf-8":         true,
		"text/ping":                         true,
		"Application/CSP-Report":            true,
		"application/reports+json":          true,
		"application/json":                  false,
		"application/xml":                   false,
		"text/ping-other":                   false,
		"application/csp-report2":           false,
	} {
		r := httptest.NewRequest("POST", "/", nil)
		if ct != "" {
			r.Header.Set("Content-Type", ct)
		}
		if got := IsForgeableRequest(r); got != want {
			t.Fatalf("IsForgeableRequest(%q) = %v, want %v", ct, got, want)
		}
	}
}

func TestIsCrossSiteRequestStrictRefusesBareNullOrigin(t *testing.T) {
	mk := func(sfs, origin string) *http.Request {
		r := httptest.NewRequest("POST", "/", nil)
		r.Host = "app.example"
		if sfs != "" {
			r.Header.Set("Sec-Fetch-Site", sfs)
		}
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		return r
	}
	if !IsCrossSiteRequestStrict(mk("", "null")) || IsCrossSiteRequestStrict(mk("same-origin", "null")) ||
		IsCrossSiteRequestStrict(mk("", "")) || !IsCrossSiteRequestStrict(mk("", "https://evil.example")) {
		t.Fatal("IsCrossSiteRequestStrict contract violated")
	}
}

func TestIsCrossOriginSubresource(t *testing.T) {
	for _, tc := range []struct {
		name, method, site, mode, dest string
		want                           bool
	}{
		{"no fetch metadata (curl, old browser)", "GET", "", "", "", false},
		{"same-origin fetch", "GET", "same-origin", "cors", "empty", false},
		{"same-origin script", "GET", "same-origin", "no-cors", "script", false},
		{"typed address bar", "GET", "none", "navigate", "document", false},
		{"cross-site link click", "GET", "cross-site", "navigate", "document", false},
		{"cross-site HEAD navigation", "HEAD", "cross-site", "navigate", "document", false},
		{"cross-site iframe", "GET", "cross-site", "navigate", "iframe", false},
		{"cross-site script tag", "GET", "cross-site", "no-cors", "script", true},
		{"cross-site image", "GET", "cross-site", "no-cors", "image", true},
		{"cross-site fetch", "GET", "cross-site", "cors", "empty", true},
		{"cross-site form post", "POST", "cross-site", "navigate", "document", true},
		{"cross-site object navigation", "GET", "cross-site", "navigate", "object", true},
		{"cross-site embed navigation", "GET", "cross-site", "navigate", "embed", true},
		{"same-site sibling script", "GET", "same-site", "no-cors", "script", true},
		{"same-site sibling link click", "GET", "same-site", "navigate", "document", false},
		{"unknown site value", "GET", "weird", "no-cors", "script", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(tc.method, "/x", nil)
			for k, v := range map[string]string{"Sec-Fetch-Site": tc.site, "Sec-Fetch-Mode": tc.mode, "Sec-Fetch-Dest": tc.dest} {
				if v != "" {
					r.Header.Set(k, v)
				}
			}
			if got := IsCrossOriginSubresource(r); got != tc.want {
				t.Fatalf("IsCrossOriginSubresource = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestIsolateResources(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	h := IsolateResources(func(r *http.Request) bool { return r.URL.Path == "/public.js" })(ok)
	for _, tc := range []struct {
		name, path, site string
		want             int
	}{
		{"cross-site script refused", "/app.js", "cross-site", http.StatusForbidden},
		{"allowed path passes", "/public.js", "cross-site", http.StatusNoContent},
		{"same-origin passes", "/app.js", "same-origin", http.StatusNoContent},
		{"no metadata passes", "/app.js", "", http.StatusNoContent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", tc.path, nil)
			if tc.site != "" {
				r.Header.Set("Sec-Fetch-Site", tc.site)
				r.Header.Set("Sec-Fetch-Mode", "no-cors")
				r.Header.Set("Sec-Fetch-Dest", "script")
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.want {
				t.Fatalf("status %d, want %d", w.Code, tc.want)
			}
		})
	}
	r := httptest.NewRequest("GET", "/app.js", nil)
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	w := httptest.NewRecorder()
	IsolateResources(nil)(ok).ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("nil allow: status %d, want 403", w.Code)
	}
}

func TestIsolateResourcesVariesOnFetchMetadata(t *testing.T) {
	h := IsolateResources(nil)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Add("Vary", "Accept-Encoding")
		w.Header().Set("Cache-Control", "public, max-age=60")
	}))
	for _, site := range []string{"same-origin", "cross-site"} {
		r := httptest.NewRequest("GET", "/app.js", nil)
		r.Header.Set("Sec-Fetch-Site", site)
		r.Header.Set("Sec-Fetch-Mode", "no-cors")
		r.Header.Set("Sec-Fetch-Dest", "script")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		vary := strings.Join(w.Header().Values("Vary"), ",")
		for _, want := range []string{"Sec-Fetch-Site", "Sec-Fetch-Mode", "Sec-Fetch-Dest"} {
			if !strings.Contains(vary, want) {
				t.Errorf("%s (%d): Vary %q lacks %s", site, w.Code, vary, want)
			}
		}
		if site == "same-origin" && !strings.Contains(vary, "Accept-Encoding") {
			t.Errorf("handler Vary dropped: %q", vary)
		}
	}
}

func TestNeedsSameSiteHop(t *testing.T) {
	for _, c := range []struct {
		name, url, site, origin string
		want                    bool
	}{
		{"cross-site", "/x", "cross-site", "", true},
		{"no fetch metadata", "/x?t=1", "", "", true},
		{"no metadata, foreign Origin", "/x", "", "https://evil.example", true},
		{"hop reload", "/x?t=1&" + SameSiteHopParam + "=1", "", "", false},
		{"marker on a cross-site link", "/x?" + SameSiteHopParam + "=1", "cross-site", "", true},
		{"same-origin", "/x", "same-origin", "", false},
		{"typed URL", "/x", "none", "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "http://192.168.1.5:8080"+c.url, nil)
			if c.site != "" {
				r.Header.Set("Sec-Fetch-Site", c.site)
			}
			if c.origin != "" {
				r.Header.Set("Origin", c.origin)
			}
			if got := NeedsSameSiteHop(r); got != c.want {
				t.Fatalf("NeedsSameSiteHop = %v, want %v", got, c.want)
			}
		})
	}
}

func TestSameSiteHopTarget(t *testing.T) {
	noFM := httptest.NewRequest("GET", "/x", nil)
	fm := httptest.NewRequest("GET", "/x", nil)
	fm.Header.Set("Sec-Fetch-Site", "cross-site")
	for _, c := range []struct {
		name, target string
		fm           bool
		want         string
	}{
		{"no query", "/setup", false, "/setup?" + SameSiteHopParam + "=1"},
		{"query", "/setup?token=a", false, "/setup?token=a&" + SameSiteHopParam + "=1"},
		{"already marked", "/setup?" + SameSiteHopParam + "=1", false, "/setup?" + SameSiteHopParam + "=1"},
		{"fetch metadata", "/setup?token=a", true, "/setup?token=a"},
		{"fragment", "/setup#step2", false, "/setup?" + SameSiteHopParam + "=1#step2"},
		{"query and fragment", "/setup?token=a#step2", false, "/setup?token=a&" + SameSiteHopParam + "=1#step2"},
		{"marked query with fragment", "/setup?" + SameSiteHopParam + "#step2", false, "/setup?" + SameSiteHopParam + "#step2"},
		{"marker in fragment", "/setup#step2?" + SameSiteHopParam + "=1", false, "/setup?" + SameSiteHopParam + "=1#step2?" + SameSiteHopParam + "=1"},
		{"fragment only", "#step2", false, "?" + SameSiteHopParam + "=1#step2"},
		{"empty fragment and query", "/setup?#", false, "/setup?" + SameSiteHopParam + "=1#"},
		{"malformed query escape", "/setup?token=%zz", false, "/setup?token=%zz&" + SameSiteHopParam + "=1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := noFM
			if c.fm {
				r = fm
			}
			if got := SameSiteHopTarget(r, c.target); got != c.want {
				t.Fatalf("SameSiteHopTarget(%q) = %q, want %q", c.target, got, c.want)
			}
		})
	}
}

func TestSameSiteHopFragmentReload(t *testing.T) {
	const refreshPrefix = "0;url="
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if NeedsSameSiteHop(r) {
			w.Header().Set("Refresh", refreshPrefix+SameSiteHopTarget(r, "/setup#step2"))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	client := srv.Client()
	client.Timeout = 5 * time.Second
	first, err := client.Get(srv.URL + "/setup#step2")
	if err != nil {
		t.Fatal(err)
	}
	first.Body.Close()
	target, ok := strings.CutPrefix(first.Header.Get("Refresh"), refreshPrefix)
	if !ok {
		t.Fatalf("expected hop, got Refresh %q", first.Header.Get("Refresh"))
	}
	reload, err := client.Get(srv.URL + target)
	if err != nil {
		t.Fatal(err)
	}
	reload.Body.Close()
	if reload.StatusCode != http.StatusNoContent || reload.Header.Get("Refresh") != "" {
		t.Fatal("expected hop to terminate after one reload")
	}
}

func assertCSPReportRefusals(t *testing.T, post func(ct, body string) int, h http.Handler) {
	t.Helper()
	for _, tc := range []struct {
		ct, body string
		want     int
	}{
		{"application/json", `[]`, http.StatusUnsupportedMediaType},
		{"text/plain", `x`, http.StatusUnsupportedMediaType},
		{"application/reports+json", `{`, http.StatusBadRequest},
		{"application/csp-report", `{}`, http.StatusBadRequest},
		{"application/reports+json", "[" + strings.Repeat(" ", maxCSPReportBody) + "]", http.StatusBadRequest},
	} {
		if c := post(tc.ct, tc.body); c != tc.want {
			t.Errorf("%s %.20q: status %d, want %d", tc.ct, tc.body, c, tc.want)
		}
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/__gofastr/csp-report", nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET: status %d, want 405", w.Code)
	}
}

func TestCSPReportHandler(t *testing.T) {
	var got []CSPReport
	h := CSPReportHandler(func(_ *http.Request, r CSPReport) { got = append(got, r) })
	post := func(ct, body string) int {
		r := httptest.NewRequest("POST", "/__gofastr/csp-report", strings.NewReader(body))
		r.Header.Set("Content-Type", ct)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	if c := post("application/reports+json", `[
		{"type":"csp-violation","body":{"documentURL":"https://app.example/p?token=secret#x","blockedURL":"trusted-types-sink","effectiveDirective":"require-trusted-types-for","disposition":"enforce","sample":"Element innerHTML|<img src=x onerror=\u0007alert(1)>","sourceFile":"https://app.example/a.js?v=1","lineNumber":3,"columnNumber":9,"statusCode":200}},
		{"type":"deprecation","body":{}}
	]`); c != http.StatusNoContent || len(got) != 1 {
		t.Fatalf("reports+json: status=%d count=%d", c, len(got))
	}
	r := got[0]
	if r.DocumentURL != "https://app.example/p" || r.SourceFile != "https://app.example/a.js" {
		t.Errorf("query/fragment kept: %q %q", r.DocumentURL, r.SourceFile)
	}
	if strings.ContainsRune(r.Sample, 0x07) || !strings.Contains(r.Sample, "%07") {
		t.Errorf("control byte not escaped: %q", r.Sample)
	}
	if r.EffectiveDirective != "require-trusted-types-for" || r.LineNumber != 3 || r.Disposition != "enforce" {
		t.Errorf("fields lost: %+v", r)
	}
	got = nil
	if c := post("application/csp-report", `{"csp-report":{"document-uri":"http://app.example/","violated-directive":"script-src-elem 'self'","blocked-uri":"inline","script-sample":"alert(1)"}}`); c != http.StatusNoContent || len(got) != 1 || got[0].EffectiveDirective != "script-src-elem" || got[0].BlockedURL != "inline" {
		t.Fatalf("legacy report: status=%d got=%+v", c, got)
	}
	got = nil
	many := "[" + strings.TrimSuffix(strings.Repeat(`{"type":"csp-violation","body":{"sample":"`+strings.Repeat("a", 1000)+`"}},`, 40), ",") + "]"
	if c := post("application/reports+json", many); c != http.StatusNoContent || len(got) != maxCSPReportsPerReq || len(got[0].Sample) > maxCSPReportField {
		t.Fatalf("batch failed: status=%d len=%d", c, len(got))
	}
	assertCSPReportRefusals(t, post, h)
}

func TestCSPReportHandlerRefusesSmuggledKeys(t *testing.T) {
	h := CSPReportHandler(func(*http.Request, CSPReport) { t.Fatal("smuggled report reached fn") })
	for _, tc := range []struct{ ct, body string }{
		{"application/reports+json", `[{"type":"csp-violation","type":"x","body":{}}]`},
		{"application/reports+json", `[{"type":"csp-violation","body":{"documentURL":"a","DocumentURL":"b"}}]`},
		{"application/csp-report", `{"csp-report":{"blocked-uri":"a"},"csp-report":{"blocked-uri":"b"}}`},
	} {
		r := httptest.NewRequest("POST", "/__gofastr/csp-report", strings.NewReader(tc.body))
		r.Header.Set("Content-Type", tc.ct)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", tc.body, w.Code)
		}
	}
}

func TestBindSourcePriority(t *testing.T) {
	r := httptest.NewRequest("GET", "/?id=query", nil)
	r.Header.Set("X-ID", "header")
	r.SetPathValue("id", "path")
	var dst struct {
		ID string `header:"X-ID" query:"id" path:"id"`
	}
	if err := Bind(r, &dst); err != nil || dst.ID != "path" {
		t.Fatalf("Bind = %v ID=%q", err, dst.ID)
	}
}

type scopeRecursiveBody struct {
	*scopeRecursiveBody
	Value string `json:"value"`
}

func TestRecursiveEmbeddedBodyTerminates(t *testing.T) {
	if os.Getenv("GOFASTR_SCOPE_BODY_CHILD") == "1" {
		jsonFieldsOf(reflect.TypeFor[scopeRecursiveBody]())
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestRecursiveEmbeddedBodyTerminates$")
	cmd.Env = append(os.Environ(), "GORACE=atexit_sleep_ms=0", "GOFASTR_SCOPE_BODY_CHILD=1")
	if e := cmd.Run(); e != nil {
		t.Fatalf("recursive embedded struct did not terminate: %v", e)
	}
}

func TestSweepSafeRelativePath(t *testing.T) {
	for _, p := range []string{"/", "/a/b?x=1", "/a%20b"} {
		if !IsSafeRelativePath(p) {
			t.Errorf("IsSafeRelativePath(%q) = false", p)
		}
	}
	for _, p := range []string{"", "a", "//evil", "/%2Fevil", "/a\\b", "/a%5Cb", "/a\x00", "/a%0d%0a", "/a\tb", "/a%09b", "http://evil/"} {
		if IsSafeRelativePath(p) {
			t.Errorf("IsSafeRelativePath(%q) = true", p)
		}
	}
}

func TestIsSafeRelativePathRejectsDotSegments(t *testing.T) {
	for _, p := range []string{
		"/.", "/..", "/./reports", "/drafts/../reports", "/reports/./", "/reports/..",
		"/%2e/reports", "/drafts/.%2E/reports", "/drafts/%2e%2e/reports", "/drafts%2F..%2Freports",
	} {
		if IsSafeRelativePath(p) {
			t.Errorf("IsSafeRelativePath(%q) = true, want false", p)
		}
	}
	for _, p := range []string{
		"/.well-known/reports.json", "/reports/.../draft", "/reports%2e", "/reports/a%2Fb",
		"/reports?next=/drafts/../reports#./summary",
	} {
		if !IsSafeRelativePath(p) {
			t.Errorf("IsSafeRelativePath(%q) = false, want true", p)
		}
	}
}

func TestSweepBindRefusesInfinity(t *testing.T) {
	for _, v := range []string{"Inf", "-Inf", "+Inf", "NaN"} {
		var dst struct {
			F float64 `query:"f"`
		}
		if err := Bind(httptest.NewRequest(http.MethodGet, "/?f="+url.QueryEscape(v), nil), &dst); err == nil {
			t.Errorf("?f=%s bound %v", v, dst.F)
		}
	}
}

func TestSweepBindCutsQueryAtDEL(t *testing.T) {
	var dst struct {
		Q string `query:"q"`
	}
	if err := Bind(httptest.NewRequest(http.MethodGet, "/?q=ab%7Fcd", nil), &dst); err != nil || dst.Q != "ab" {
		t.Fatalf("Bind kept DEL byte: %q, %v", dst.Q, err)
	}
}

func TestWithQuery(t *testing.T) {
	setSaved := func(q url.Values) { q.Set("saved", "v1") }
	delSaved := func(q url.Values) { q.Del("saved") }
	for _, tc := range []struct {
		name, target string
		edit         func(url.Values)
		want         string
	}{
		{"plain path", "/orders", setSaved, "/orders?saved=v1"},
		{"fragment only", "/orders#list", setSaved, "/orders?saved=v1#list"},
		{"query and fragment", "/orders?sort=name#list", setSaved, "/orders?saved=v1&sort=name#list"},
		{"replaces existing key before fragment", "/orders?saved=old&sort=name#list", setSaved, "/orders?saved=v1&sort=name#list"},
		{"question mark inside fragment", "/orders#list?sort=name", setSaved, "/orders?saved=v1#list?sort=name"},
		{"multiple hashes keep first split", "/orders?a=1#frag#2", setSaved, "/orders?a=1&saved=v1#frag#2"},
		{"empty fragment preserved", "/orders#", setSaved, "/orders?saved=v1#"},
		{"delete last param keeps fragment", "/orders?saved=v1#list", delSaved, "/orders#list"},
		{"delete one param keeps others and fragment", "/orders?saved=v1&sort=name#list", delSaved, "/orders?sort=name#list"},
		{"malformed escape keeps valid params", "/orders?a=1&bad=%ZZ#list", setSaved, "/orders?a=1&saved=v1#list"},
		{"nil edit preserves target", "/orders?a=1#list", nil, "/orders?a=1#list"},
		{"delete from empty query", "/orders", delSaved, "/orders"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := WithQuery(tc.target, tc.edit); got != tc.want {
				t.Errorf("WithQuery(%q) = %q, want %q", tc.target, got, tc.want)
			}
		})
	}
}
