package b

import "net/http"

// A test may answer with the error text: quiet.
func leakInTest(w http.ResponseWriter, err error) {
	http.Error(w, err.Error(), http.StatusInternalServerError)
}
