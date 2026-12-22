package main

import (
	"errors"
	"net/http"
	"net/url"

	"github.com/DonaldMurillo/gofastr/core/textsafe"
)

const maxFormBytes = 64 << 10

// readForm parses a small POST form and answers the request itself when the
// body is too large or holds text the database cannot store.
func readForm(w http.ResponseWriter, r *http.Request) (url.Values, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	if err := r.ParseForm(); err != nil {
		status := http.StatusBadRequest
		if tooLarge := new(http.MaxBytesError); errors.As(err, &tooLarge) {
			status = http.StatusRequestEntityTooLarge
		}
		http.Error(w, http.StatusText(status), status)
		return nil, false
	}
	for _, values := range r.PostForm {
		for _, v := range values {
			if !textsafe.Storable(v) {
				http.Error(w, "the form holds text that cannot be stored", http.StatusBadRequest)
				return nil, false
			}
		}
	}
	return r.PostForm, true
}
