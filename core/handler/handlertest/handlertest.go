// Package handlertest checks a package's own error writer against the
// core/handler error envelope. Only tests import it.
package handlertest

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/i18n"
)

// ErrorWriter answers a request with an error of status and reason.
type ErrorWriter func(w http.ResponseWriter, r *http.Request, status int, reason i18n.Phrase)

// CheckEnvelope wants write to answer the body and status WriteError
// answers for a reason phrase, a status outside 400-599 and an empty
// reason.
func CheckEnvelope(t *testing.T, write ErrorWriter) {
	t.Helper()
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
		write(w, httptest.NewRequest(http.MethodGet, "/", nil), tc.status, tc.reason)
		if got := strings.TrimSpace(w.Body.String()); got != tc.want {
			t.Errorf("status %d: body %s, want %s", tc.status, got, tc.want)
		}
		if w.Code != tc.wantStatus {
			t.Errorf("status %d answered %d, want %d", tc.status, w.Code, tc.wantStatus)
		}
	}
}
