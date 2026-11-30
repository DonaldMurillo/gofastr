package a

import "net/http"

// A test may fan out: quiet.
func fanInTest(store Store, r *http.Request) {
	for _, c := range r.Cookies() {
		_, _ = store.Get(r.Context(), c.Value)
	}
}
