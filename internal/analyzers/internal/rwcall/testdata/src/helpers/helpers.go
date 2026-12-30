package helpers

import (
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
)

type custom struct{}

func (custom) Header() http.Header { return nil }
func (custom) WriteHeader(int)     {}
func (custom) Write([]byte) (int, error) {
	return 0, nil
}

type notWriter struct{}

func (notWriter) Header() string  { return "" }
func (notWriter) WriteHeader(int) {}

type holder struct{ w http.ResponseWriter }

func direct(w http.ResponseWriter) {
	w.WriteHeader(204) // want `response write`
}

func second(code int, w http.ResponseWriter) {
	http.Error(w, "x", code) // want `response write`
}

func viaJSON(w http.ResponseWriter, v any) {
	json.NewEncoder(w).Encode(v) // want `response write`
}

func viaTemplate(t *template.Template, w http.ResponseWriter) {
	t.Execute(w, nil)              // want `response write`
	t.ExecuteTemplate(w, "x", nil) // want `response write`
}

func transitive(w http.ResponseWriter) {
	direct(w) // want `response write`
}

func twice(w http.ResponseWriter) {
	transitive(w)  // want `response write`
	second(500, w) // want `response write`
}

func onlyInLiteral(w http.ResponseWriter) func() {
	return func() {
		w.WriteHeader(500) // want `response write`
	}
}

func throughField(h holder) {
	h.w.WriteHeader(500) // want `response write`
}

func neverWrites(w http.ResponseWriter) {
	_ = w.Header()
}

func ownWriter(c custom, n notWriter) {
	c.WriteHeader(200) // want `response write`
	n.WriteHeader(200)
}

func generic[T any](w http.ResponseWriter, v T) {
	fmt.Fprint(w, v) // want `response write`
}

func callers(w http.ResponseWriter, h holder, c custom, t *template.Template) {
	direct(w)                 // want `response write`
	second(500, w)            // want `response write`
	viaJSON(w, 1)             // want `response write`
	viaTemplate(t, w)         // want `response write`
	twice(w)                  // want `response write`
	generic(w, 1)             // want `response write`
	ownWriter(c, notWriter{}) // want `response write`
	onlyInLiteral(w)
	throughField(h)
	neverWrites(w)
	json.NewEncoder(nil).Encode(1)
	json.NewEncoder(w).SetIndent("", "")
	(func(http.ResponseWriter) {})(w)
}
