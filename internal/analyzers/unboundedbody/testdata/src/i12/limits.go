package i12

import (
	"io"
	"net/http"
)

var configuredMax int64 = 1 << 20

// A mount whose limit is not a constant earns no credit.
func limitBodyVar(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength > configuredMax {
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, configuredMax)
		next.ServeHTTP(w, r)
	})
}

func VarMounted() http.Handler {
	return limitBodyVar(varHandler())
}

func varHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body) // want `reads an inbound request body with no size cap`
	})
}

// FormValue parses the whole body.
func formValue(w http.ResponseWriter, r *http.Request) {
	_ = r.FormValue("q") // want `parses the request form with no cap`
}
