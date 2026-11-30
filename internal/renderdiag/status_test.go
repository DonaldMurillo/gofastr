package renderdiag

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestResponseAnswers500AfterAReportedPanic(t *testing.T) {
	var outer []string
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req = req.WithContext(WithObserver(req.Context(), func(m string) { outer = append(outer, m) }))
	rec := httptest.NewRecorder()
	w, r := TestResponse(rec, req)
	Report(r.Context(), "component", struct{}{}, "boom")
	w.WriteHeader(http.StatusOK)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d after a reported panic, want 500", rec.Code)
	}
	if len(outer) != 1 {
		t.Fatalf("the request's own observer saw %d reports, want 1", len(outer))
	}
}

func TestReportScrubsThePanicValue(t *testing.T) {
	var got string
	ctx := WithObserver(context.Background(), func(m string) { got = m })
	Report(ctx, "component", struct{}{}, "a\x1b[31mb")
	if strings.ContainsRune(got, 0x1b) {
		t.Fatalf("report carries a raw escape: %q", got)
	}
}

type headerCounter struct {
	http.ResponseWriter
	calls []int
}

func (h *headerCounter) WriteHeader(code int) {
	h.calls = append(h.calls, code)
	h.ResponseWriter.WriteHeader(code)
}

func TestResponseWritesOneFinalStatus(t *testing.T) {
	hc := &headerCounter{ResponseWriter: httptest.NewRecorder()}
	w, _ := TestResponse(hc, httptest.NewRequest(http.MethodGet, "/", nil))
	w.WriteHeader(http.StatusNotFound)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("x"))
	if len(hc.calls) != 1 || hc.calls[0] != http.StatusNotFound {
		t.Fatalf("WriteHeader reached the writer as %v, want [404]", hc.calls)
	}
}

// Whichever is installed last, a retired report never reaches the panic observer.
func TestRetiredReportSkipsALaterPanicObserver(t *testing.T) {
	var panics, retireds int
	ctx := WithRetiredReporter(context.Background(), func(string) { retireds++ })
	ctx = WithObserver(ctx, func(string) { panics++ })
	ReportRetired(ctx, "retired markup")
	if panics != 0 || retireds != 1 {
		t.Fatalf("panic observer saw %d, retired reporter %d; want 0 and 1", panics, retireds)
	}
}
