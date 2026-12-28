package rt

import "net/http"

// A test may answer in English.
func refuseInTest(w http.ResponseWriter) {
	http.Error(w, "not here", http.StatusNotFound)
}
