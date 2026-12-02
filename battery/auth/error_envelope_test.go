package auth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/handler/handlertest"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/schema"
)

func TestAuthErrorIsTheHandlerEnvelope(t *testing.T) {
	handlertest.CheckEnvelope(t, func(w http.ResponseWriter, r *http.Request, status int, reason i18n.Phrase) {
		writeAuthError(w, r, status, reason)
	})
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
