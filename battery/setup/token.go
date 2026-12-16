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

func setSetupCookie(w http.ResponseWriter, r *http.Request, cookieValue string) {
	secure := handler.IsHTTPS(r)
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
