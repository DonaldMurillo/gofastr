package auth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/schema"
)

func TestAuthErrorIsTheHandlerEnvelope(t *testing.T) {
	for _, tc := range []struct {
		status, wantStatus int
		reason             i18n.Phrase
		want               string
	}{
		{http.StatusUnauthorized, 401, i18n.StatusPhrase(http.StatusUnauthorized), `{"code":401,"error":"unauthorized","reason":"unauthorized","success":false}`},
		{999, 500, i18n.StatusPhrase(http.StatusConflict), `{"code":500,"error":"conflict","reason":"conflict","success":false}`},
		{http.StatusBadRequest, 400, i18n.Phrase{}, `{"code":400,"error":"","success":false}`},
	} {
		w := httptest.NewRecorder()
		writeAuthError(w, httptest.NewRequest(http.MethodGet, "/", nil), tc.status, tc.reason)
		if got := strings.TrimSpace(w.Body.String()); got != tc.want {
			t.Errorf("status %d: body %s, want %s", tc.status, got, tc.want)
		}
		if w.Code != tc.wantStatus {
			t.Errorf("status %d answered %d, want %d", tc.status, w.Code, tc.wantStatus)
		}
	}
}

func TestAuthFieldErrorIsTheHandlerEnvelope(t *testing.T) {
	for _, tc := range []struct {
		reason i18n.Phrase
		field  string
		why    schema.Violation
		want   string
	}{
		{reasonPasswordTooLong, "password", schema.Violation{Reason: schema.ReasonMaxLength, Params: map[string]any{"max": 128}},
			`{"code":422,"error":"password too long","field_reasons":{"password":["max_length"]},"fields":{"password":["must be at most 128 characters"]},"reason":"password_too_long","success":false}`},
		{reasonPasswordsMismatch, "confirm_password", schema.Violation{Reason: reasonConfirmMismatch}, ""},
	} {
		r := httptest.NewRequest(http.MethodPost, "/", nil)
		w := httptest.NewRecorder()
		writeAuthFieldError(w, r, tc.reason, tc.field, tc.why)
		got := strings.TrimSpace(w.Body.String())
		if tc.want != "" && got != tc.want {
			t.Errorf("%s: body %s, want %s", tc.field, got, tc.want)
		}
		ref := httptest.NewRecorder()
		handler.WriteError(ref, r, &handler.Error{Code: http.StatusUnprocessableEntity, Reason: tc.reason, Violations: map[string][]schema.Violation{tc.field: {tc.why}}})
		if want := strings.TrimSpace(ref.Body.String()); got != want {
			t.Errorf("%s: body %s, WriteError sends %s", tc.field, got, want)
		}
		if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
			t.Errorf("%s: answered %d with Cache-Control %q", tc.field, w.Code, w.Header().Get("Cache-Control"))
		}
	}
}
