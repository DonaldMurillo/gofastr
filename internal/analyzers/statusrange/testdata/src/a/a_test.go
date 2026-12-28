package a

import "net/http"

// A test writes whatever status it is probing.
func probeStatus(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(len(r.URL.Path))
}
