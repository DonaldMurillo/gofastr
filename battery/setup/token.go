package setup

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"net/http"

	"github.com/DonaldMurillo/gofastr/core/handler"
)

const (
	setupCookieName = "gofastr_setup"
	tokenBytes      = 32
)

func generateToken() (string, error) {
	b := make([]byte, tokenBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func tokenEqual(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func hasASCIIForwardedHTTPS(r *http.Request) bool {
	lines := r.Header.Values("X-Forwarded-Proto")
	if len(lines) == 0 {
		return false
	}
	for _, v := range lines {
		if len(v) != 5 || (v[0]|0x20) != 'h' || (v[1]|0x20) != 't' || (v[2]|0x20) != 't' || (v[3]|0x20) != 'p' || (v[4]|0x20) != 's' {
			return false
		}
	}
	return true
}

func setSetupCookie(w http.ResponseWriter, r *http.Request, cookieValue string, trustAnyForwardedHTTPS bool) {
	secure := handler.IsHTTPS(r) || (trustAnyForwardedHTTPS && hasASCIIForwardedHTTPS(r))
	http.SetCookie(w, &http.Cookie{
		Name:     setupCookieName,
		Value:    cookieValue,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   secure,
	})
}

func hasSetupCookie(r *http.Request, expected string) bool {
	if expected == "" {
		return false
	}
	c, err := r.Cookie(setupCookieName)
	if err != nil {
		return false
	}
	return tokenEqual(c.Value, expected)
}
