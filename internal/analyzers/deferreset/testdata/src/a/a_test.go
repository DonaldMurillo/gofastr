package a

import "net/http"

// A test may leave the reset inline: quiet.
func (q *queue) drainInTest(next http.Handler, w http.ResponseWriter, r *http.Request) {
	q.claim()
	next.ServeHTTP(w, r)
	q.unclaim()
}
