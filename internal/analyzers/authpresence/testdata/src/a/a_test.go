package a

import "net/http"

// A test may test presence alone: quiet.
func presenceInTest(r *http.Request) bool {
	return r.Header.Get("Authorization") != ""
}
