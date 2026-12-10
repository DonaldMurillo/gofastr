package auth

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/DonaldMurillo/gofastr/core/bodylimit"
	"github.com/DonaldMurillo/gofastr/core/i18n"
)

// auth uses core/bodylimit directly for its body cap and refusal answers;
// this exercises every refusal branch end-to-end against bodylimit.
func TestBodyRefusalsMatchBodylimit(t *testing.T) {
	big := strings.Repeat("a", int(bodylimit.MaxJSONBodyBytes)+1)
	overCap := &http.MaxBytesError{Limit: bodylimit.MaxJSONBodyBytes}
	other := errors.New("other")
	for _, tc := range []struct {
		name string
		body io.Reader
		form bool
		want func() (int, i18n.Phrase)
	}{
		{"json over cap", strings.NewReader(`"` + big + `"`), false, func() (int, i18n.Phrase) { return bodylimit.ReadRefusal(overCap) }},
		{"json unreadable", iotest.ErrReader(other), false, func() (int, i18n.Phrase) { return bodylimit.ReadRefusal(other) }},
		{"json malformed", strings.NewReader(`{"email":`), false, func() (int, i18n.Phrase) { return bodylimit.DecodeRefusal(other) }},
		{"form over cap", strings.NewReader("a=" + big), true, func() (int, i18n.Phrase) { return bodylimit.FormRefusal(overCap) }},
		{"form malformed", strings.NewReader("a=%zz"), true, func() (int, i18n.Phrase) { return bodylimit.FormRefusal(other) }},
	} {
		req := httptest.NewRequest(http.MethodPost, "/login", tc.body)
		rec := httptest.NewRecorder()
		if tc.form {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Body = http.MaxBytesReader(rec, req.Body, bodylimit.MaxJSONBodyBytes)
			parseAuthFormOrRefuse(rec, req)
		} else {
			req.Header.Set("Content-Type", "application/json")
			var dst struct {
				Email string `json:"email"`
			}
			decodeJSONLimited(rec, req, &dst)
		}
		want := httptest.NewRecorder()
		status, phrase := tc.want()
		writeAuthError(want, req, status, phrase)
		if rec.Code != want.Code || rec.Body.String() != want.Body.String() {
			t.Errorf("%s: got %d %s, bodylimit says %d %s", tc.name, rec.Code, rec.Body, want.Code, want.Body)
		}
	}
}
