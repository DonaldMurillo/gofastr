package auth

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func TestCSRFInputMatchesUIForm(t *testing.T) {
	input := regexp.MustCompile(`<input type="hidden" name="_csrf"[^>]*>`)
	value := regexp.MustCompile(`value="[^"]*"`)
	var inputs map[string]string
	var cookie *http.Cookie
	rec := httptest.NewRecorder()
	CSRF()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		inputs = map[string]string{
			"CSRFInputHTML":    string(CSRFInputHTML(r)),
			"CSRFInputFromCtx": string(CSRFInputFromCtx(r.Context())),
			"ui.Form":          input.FindString(string(ui.Form(ui.FormConfig{Action: "/save", Ctx: r.Context()}))),
		}
	})).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	for _, c := range rec.Result().Cookies() {
		if c.Name == CSRFCookieName {
			cookie = c
		}
	}
	want := `<input type="hidden" name="_csrf" value="">`
	for name, in := range inputs {
		if got := value.ReplaceAllString(in, `value=""`); got != want {
			t.Errorf("%s renders %q, want the shape %q", name, in, want)
			continue
		}
		if !csrfValueAccepted(t, cookie, in) {
			t.Errorf("%s carries a token the middleware refuses: %q", name, in)
		}
	}
}
