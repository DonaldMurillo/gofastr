package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func panicsHere() { panic("boom") }

func TestObserveSeesEveryRequestOnce(t *testing.T) {
	var seen []Observation
	observe := Observe(func(o Observation) { seen = append(seen, o) })
	serve := func(h http.HandlerFunc) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		Recovery()(observe(h)).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/a", nil))
		return w
	}
	serve(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
	serve(func(http.ResponseWriter, *http.Request) {})
	if w := serve(func(http.ResponseWriter, *http.Request) { panicsHere() }); w.Code != http.StatusInternalServerError {
		t.Errorf("Recovery answered %d: the panic did not go on", w.Code)
	}
	if len(seen) != 3 {
		t.Fatalf("%d observations", len(seen))
	}
	for i, want := range []int{http.StatusTeapot, http.StatusOK, http.StatusInternalServerError} {
		if seen[i].Status != want || seen[i].Request.URL.Path != "/a" || seen[i].Started.IsZero() {
			t.Errorf("observation %d = %+v, want status %d", i, seen[i], want)
		}
	}
	if o := seen[2]; o.Panic != "boom" || !strings.HasPrefix(o.Stack, "github.com/DonaldMurillo/gofastr/core/middleware.panicsHere") {
		t.Errorf("panic %v, stack %s", o.Panic, o.Stack)
	}
	if seen[0].Panic != nil || seen[0].Stack != "" {
		t.Errorf("a request that did not panic has %v %q", seen[0].Panic, seen[0].Stack)
	}
}
