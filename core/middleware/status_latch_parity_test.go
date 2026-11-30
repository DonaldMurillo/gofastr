package middleware

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestStatusWrappersLatchAlike(t *testing.T) {
	steps := map[string]func(w http.ResponseWriter){
		"103 then write": func(w http.ResponseWriter) { w.WriteHeader(103); _, _ = io.WriteString(w, "x") },
		"201 then 500":   func(w http.ResponseWriter) { w.WriteHeader(201); w.WriteHeader(500) },
		"write then 500": func(w http.ResponseWriter) { _, _ = io.WriteString(w, "x"); w.WriteHeader(500) },
		"101":            func(w http.ResponseWriter) { w.WriteHeader(101) },
		"flush then 500": func(w http.ResponseWriter) { _ = http.NewResponseController(w).Flush(); w.WriteHeader(500) },
		"copy then 500": func(w http.ResponseWriter) {
			_, _ = io.Copy(w, io.LimitReader(strings.NewReader("x"), 1))
			w.WriteHeader(500)
		},
		"103 only":           func(w http.ResponseWriter) { w.WriteHeader(103) },
		"nothing":            func(http.ResponseWriter) {},
		"103 then 404 write": func(w http.ResponseWriter) { w.WriteHeader(103); w.WriteHeader(404); _, _ = io.WriteString(w, "x") },
	}
	want := map[string]int{
		"103 then write": 200, "201 then 500": 201, "write then 500": 200, "101": 101,
		"flush then 500": 200, "copy then 500": 200, "103 only": 0, "nothing": 0, "103 then 404 write": 404,
	}
	wrappers := map[string]func(http.ResponseWriter) (http.ResponseWriter, func() int){
		"logging": func(w http.ResponseWriter) (http.ResponseWriter, func() int) {
			rw := wrapResponseWriter(w)
			return reveal(rw), func() int { return latched(&rw.statusRecorder) }
		},
		"metrics and tracing": func(w http.ResponseWriter) (http.ResponseWriter, func() int) {
			sw := newStatusWriter(w)
			return sw, func() int { return latched(&sw.statusRecorder) }
		},
		"recovery": func(w http.ResponseWriter) (http.ResponseWriter, func() int) {
			rw := &recoveryWriter{statusRecorder: statusRecorder{ResponseWriter: w}}
			return rw, func() int {
				if !rw.started() {
					return 0
				}
				return panickedStatus(rw, false, 0)
			}
		},
	}
	for name, step := range steps {
		for wname, wrap := range wrappers {
			w, status := wrap(httptest.NewRecorder())
			step(w)
			if got := status(); got != want[name] {
				t.Errorf("%s through %s: latched %d, want %d", name, wname, got, want[name])
			}
		}
	}
}

func latched(r *statusRecorder) int {
	if !r.wroteHeader {
		return 0
	}
	return r.status
}
