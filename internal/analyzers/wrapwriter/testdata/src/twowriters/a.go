package twowriters

import "net/http"

type tee struct {
	http.ResponseWriter
	shadow http.ResponseWriter
}

func (t *tee) Unwrap() http.ResponseWriter { return t.ResponseWriter }

// The literal names the shadow first; a walk in map order wraps the wrong writer on some runs, so it stands here
// several times.
func Mw(next http.Handler, shadow http.ResponseWriter) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t := &tee{shadow: shadow, ResponseWriter: w}
		next.ServeHTTP(t, r)
		w.Header().Set("X-Done", "1") // want `response header changed after the next handler`
	})
}

func Mw2(next http.Handler, shadow http.ResponseWriter) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t := &tee{shadow: shadow, ResponseWriter: w}
		next.ServeHTTP(t, r)
		w.Header().Set("X-Done", "1") // want `response header changed after the next handler`
	})
}

func Mw3(next http.Handler, shadow http.ResponseWriter) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t := &tee{shadow: shadow, ResponseWriter: w}
		next.ServeHTTP(t, r)
		w.Header().Set("X-Done", "1") // want `response header changed after the next handler`
	})
}

func Mw4(next http.Handler, shadow http.ResponseWriter) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t := &tee{shadow: shadow, ResponseWriter: w}
		next.ServeHTTP(t, r)
		w.Header().Set("X-Done", "1") // want `response header changed after the next handler`
	})
}

func Mw5(next http.Handler, shadow http.ResponseWriter) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t := &tee{shadow: shadow, ResponseWriter: w}
		next.ServeHTTP(t, r)
		w.Header().Set("X-Done", "1") // want `response header changed after the next handler`
	})
}

func Mw6(next http.Handler, shadow http.ResponseWriter) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t := &tee{shadow: shadow, ResponseWriter: w}
		next.ServeHTTP(t, r)
		w.Header().Set("X-Done", "1") // want `response header changed after the next handler`
	})
}
