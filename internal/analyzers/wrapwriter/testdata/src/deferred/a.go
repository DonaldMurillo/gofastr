package deferred

import "net/http"

func Mw(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r)
		defer w.Header().Set("X-Done", "1") // want `response header changed after the next handler`
	})
}

func Mw2(next http.Handler, note func(string)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r)
		defer w.Header().Del("X-Trace") // want `response header changed after the next handler`
	})
}
