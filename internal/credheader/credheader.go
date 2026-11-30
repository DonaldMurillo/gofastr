// Package credheader names the request headers whose values make a request a caller's credential.
package credheader

import "net/http"

// Embed is the header that carries an embed frame's grant.
const Embed = "X-Gofastr-Embed"

// Names returns a fresh list of the credential headers, in the order a credential fingerprint hashes them.
func Names() []string { return []string{"Authorization", "X-API-Key", Embed, "Cookie"} }

// Carries reports whether h has a non-empty value in any credential header.
func Carries(h http.Header) bool {
	for _, name := range Names() {
		for _, v := range h.Values(name) {
			if v != "" {
				return true
			}
		}
	}
	return false
}
