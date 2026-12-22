package main

import (
	"errors"
	"net/http"
)

const maxFormBytes = 64 << 10

// parseForm caps and parses a form post. It answers the request itself and
// returns false on a refusal.
func parseForm(w http.ResponseWriter, r *http.Request) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	if err := r.ParseForm(); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			http.Error(w, "The form is too large.", http.StatusRequestEntityTooLarge)
			return false
		}
		http.Error(w, "The form could not be read.", http.StatusBadRequest)
		return false
	}
	return true
}
