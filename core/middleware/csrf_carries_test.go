package middleware

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCSRFConfigCarries(t *testing.T) {
	const token = "signed.token" // not-a-secret: the test only compares it
	form := func(value string) string { return "a=1&_csrf=" + value }
	large := "a=" + strings.Repeat("x", 1<<20) + "&_csrf=" + token
	var cfg CSRFConfig
	for name, c := range map[string]struct {
		header, contentType, body, token string
		want                             bool
	}{
		"the header":                {header: token, token: token, want: true},
		"both masked":               {header: MaskCSRFToken(token), token: MaskCSRFToken(token), want: true},
		"another header":            {header: "other", token: token},
		"a form":                    {contentType: "application/x-www-form-urlencoded", body: form(token), token: token, want: true},
		"a header beside a form":    {header: "other", contentType: "application/x-www-form-urlencoded", body: form(token), token: token},
		"a body that is no form":    {contentType: "application/json", body: form(token), token: token},
		"none asked for":            {token: ""},
		"none asked for, none sent": {contentType: "application/x-www-form-urlencoded", body: form(""), token: ""},
		"nonsense asked for":        {header: maskedPrefix, token: maskedPrefix},
		"a form that is too large":  {contentType: "application/x-www-form-urlencoded", body: large, token: token},
	} {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(c.body))
		r.Header.Set("X-CSRF-Token", c.header)
		r.Header.Set("Content-Type", c.contentType)
		if got := cfg.Carries(r, c.token); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
		if left, err := io.ReadAll(r.Body); err != nil || string(left) != c.body {
			t.Errorf("%s: %d bytes of %d are left to read, %v", name, len(left), len(c.body), err)
		}
	}
	if cfg.Carries(httptest.NewRequest(http.MethodGet, "/", nil), token) {
		t.Error("a request without a token carries one")
	}
}
