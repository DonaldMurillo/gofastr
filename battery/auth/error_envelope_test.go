package auth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/i18n"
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
