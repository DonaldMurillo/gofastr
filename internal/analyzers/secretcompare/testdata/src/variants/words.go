package variants

import (
	"net/http"
	"net/url"
	"os"
)

// One fixture per credential word, each naming only that word.

func csrfForm(r *http.Request, csrf string) bool {
	return r.FormValue("csrf") == csrf // want `csrf compared`
}

func nonceForm(r *http.Request, nonce string) bool {
	return r.PostFormValue("nonce") == nonce // want `nonce compared`
}

func secretEnv(secret string) bool {
	return os.Getenv("APP_SECRET") == secret // want `secret compared`
}

func otpQuery(q url.Values, otp string) bool {
	return q.Get("otp") == otp // want `otp compared`
}

func pinForm(r *http.Request, pin string) bool {
	return r.FormValue("pin") == pin // want `pin compared`
}

func passwordForm(r *http.Request, password string) bool {
	return r.PostFormValue("password") == password // want `password compared`
}

func passwdForm(r *http.Request, passwd string) bool {
	return r.FormValue("passwd") == passwd // want `passwd compared`
}

func signatureHeader(h http.Header, signature string) bool {
	return h.Get("X-Signature") == signature // want `signature compared`
}

func macHeader(h http.Header, wantMAC string) bool {
	return h.Get("X-Mac") == wantMAC // want `wantMAC compared`
}

func bearerHeader(h http.Header, bearer string) bool {
	return h.Get("Authorization") == bearer // want `bearer compared`
}

func apikeyHeader(h http.Header, apikey string) bool {
	return h.Get("X-Api-Key") == apikey // want `apikey compared`
}

// A Get on a receiver of no known type counts when the receiver names a
// header, query, form or cookie.
type kv interface {
	Get(name string) string
}

func headersGet(headers kv, storedToken string) bool {
	return headers.Get("X-Token") == storedToken // want `compared`
}

func queryGet(query kv, storedToken string) bool {
	return query.Get("token") == storedToken // want `compared`
}

func formGet(form kv, storedToken string) bool {
	return form.Get("token") == storedToken // want `compared`
}

// Silent: a Get on a receiver that names no input source.
func cacheGet(cache kv, storedToken string) bool {
	return cache.Get("token") == storedToken
}

// Silent: hash and digest are not credential words; the values they
// name are content digests.
func digestHeader(h http.Header, digest string) bool {
	return h.Get("Digest") == digest
}

func hashQuery(q url.Values, hash string) bool {
	return q.Get("hash") == hash
}
