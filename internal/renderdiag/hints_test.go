package renderdiag

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The test writer latched a 103 Early Hints as the response, so the
// handler's 201 never reached the client.
func TestResponseKeepsStatusAfterHints(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w, _ = TestResponse(w, r)
		w.WriteHeader(http.StatusEarlyHints)
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, "made")
	}))
	defer srv.Close()
	resp, err := srv.Client().Get(srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("status = %d, want 201", resp.StatusCode)
	}
}

type recordingFlusher struct {
	header  http.Header
	flushes int
	wrote   bool
}

func newRecordingFlusher() *recordingFlusher {
	return &recordingFlusher{header: http.Header{}}
}

func (r *recordingFlusher) Header() http.Header         { return r.header }
func (r *recordingFlusher) Write(b []byte) (int, error) { r.wrote = true; return len(b), nil }
func (r *recordingFlusher) WriteHeader(int)             {}
func (r *recordingFlusher) Flush()                      { r.flushes++ }

func TestResponseDelegatesFlushAndUnwrap(t *testing.T) {
	under := newRecordingFlusher()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	w, _ := TestResponse(under, req)
	flusher, ok := w.(http.Flusher)
	if !ok {
		t.Error("wrapped writer hides http.Flusher")
	} else {
		flusher.Flush()
	}
	rc := http.NewResponseController(w)
	if err := rc.Flush(); err != nil {
		t.Fatalf("ResponseController.Flush through the wrapper: %v", err)
	}
	if under.flushes != 2 {
		t.Fatalf("underlying writer flushed %d times, want 2", under.flushes)
	}
	if got := w.(interface{ Unwrap() http.ResponseWriter }).Unwrap(); got != http.ResponseWriter(under) {
		t.Fatalf("Unwrap returned %T, want the underlying writer", got)
	}
}

type failingFlusher struct {
	*recordingFlusher
	err error
}

func (w failingFlusher) FlushError() error { return w.err }

func TestResponsePropagatesFlushError(t *testing.T) {
	want := errors.New("flush failed")
	under := failingFlusher{recordingFlusher: newRecordingFlusher(), err: want}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	w, _ := TestResponse(under, req)
	if _, ok := w.(interface{ FlushError() error }); !ok {
		t.Error("flush-capable wrapper lacks FlushError")
	}
	if err := http.NewResponseController(w).Flush(); !errors.Is(err, want) {
		t.Fatalf("ResponseController.Flush = %v, want %v", err, want)
	}
}

type plainWriter struct{ header http.Header }

func (p *plainWriter) Header() http.Header         { return p.header }
func (p *plainWriter) Write(b []byte) (int, error) { return len(b), nil }
func (p *plainWriter) WriteHeader(int)             {}

// A controller over the wrapper must not report a flush that never
// happened: the wrapper answered Flusher even over a writer that cannot
// flush, so rc.Flush() returned nil and hid the failure from the caller.
func TestResponseFlushAnswersFailureWhenTheWriterCannotFlush(t *testing.T) {
	under := &plainWriter{header: http.Header{}}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	w, _ := TestResponse(under, req)
	if _, ok := w.(http.Flusher); ok {
		t.Error("wrapped writer advertises unsupported http.Flusher")
	}
	if err := http.NewResponseController(w).Flush(); !errors.Is(err, http.ErrNotSupported) {
		t.Fatalf("ResponseController.Flush = %v, want ErrNotSupported", err)
	}
}

type kindSubject struct{}

// TestReportNamesWhatPanicked pins the message wording: the kind prefix
// says what panicked, so a layout build's panic is not logged as a
// component's. The generated e2e gate greps for "component render
// panic:", so the component spelling is load-bearing too.
func TestReportNamesWhatPanicked(t *testing.T) {
	cases := map[string]string{
		"component":     "component render panic: renderdiag.kindSubject:",
		"layout build":  "layout build render panic: renderdiag.kindSubject:",
		"layout area":   "layout area render panic: renderdiag.kindSubject:",
		"fill fallback": "fill fallback render panic: renderdiag.kindSubject:",
	}
	for kind, want := range cases {
		var got string
		ctx := WithObserver(context.Background(), func(msg string) { got = msg })
		Report(ctx, kind, kindSubject{}, "boom")
		if !strings.HasPrefix(got, want) {
			t.Errorf("Report(%q) message = %q, want prefix %q", kind, got, want)
		}
	}
}

// A request built on ProductionContext keeps its writer, and the same
// request without it gets the test-only wrapper.
func TestProductionContextKeepsWriter(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	w, _ := TestResponse(rec, req.WithContext(ProductionContext(t, context.Background())))
	if w != http.ResponseWriter(rec) {
		t.Fatalf("production context wrapped the writer: %T", w)
	}
	if w, _ := TestResponse(rec, req); w == http.ResponseWriter(rec) {
		t.Fatal("a request without the exemption kept its writer")
	}
}

func TestResponsePreservesFlushError(t *testing.T) {
	cause := errors.New("flush failed")
	underlying := &errorFlusher{ResponseRecorder: httptest.NewRecorder(), err: cause}
	w, _ := TestResponse(underlying, httptest.NewRequest(http.MethodGet, "/", nil))
	if err := http.NewResponseController(w).Flush(); !errors.Is(err, cause) {
		t.Fatalf("Flush error = %v, want %v", err, cause)
	}
}

type errorFlusher struct {
	*httptest.ResponseRecorder
	err error
}

func (w *errorFlusher) FlushError() error { return w.err }

func TestRetiredReporterReceivesMessage(t *testing.T) {
	var got []string
	ctx := WithRetiredReporter(context.Background(), func(message string) {
		got = append(got, message)
	})
	ReportRetired(ctx, `retired markup: class "ui-button" (v9.0.0: gone); run gofastr upgrade`)
	if len(got) != 1 || got[0] != `retired markup: class "ui-button" (v9.0.0: gone); run gofastr upgrade` {
		t.Fatalf("reporter got %q", got)
	}
}

func TestRetiredReportWithoutReporterLogs(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(old)

	ReportRetired(context.Background(), "retired markup: attr \"data-cui-signal\"")

	if text := logs.String(); !bytes.Contains([]byte(text), []byte("data-cui-signal")) ||
		!bytes.Contains([]byte(text), []byte("level=WARN")) {
		t.Fatalf("missing warn log: %s", text)
	}
}

// A retired-name report must never look like a render panic to an
// installed panic observer, and vice versa: the two context keys are
// separate channels.
func TestRetiredAndPanicObserversAreSeparate(t *testing.T) {
	var panics, retireds []string
	ctx := WithObserver(context.Background(), func(string) { panics = append(panics, "x") })
	ctx = WithRetiredReporter(ctx, func(message string) { retireds = append(retireds, message) })

	ReportRetired(ctx, "retired markup: class \"ui-button\"")
	if len(panics) != 0 {
		t.Fatalf("retired report reached the panic observer: %v", panics)
	}
	if len(retireds) != 1 {
		t.Fatalf("retired observer missed the report: %v", retireds)
	}
	if HasRetiredReporter(context.Background()) {
		t.Fatal("HasRetiredReporter true without a reporter")
	}
	if !HasRetiredReporter(ctx) {
		t.Fatal("HasRetiredReporter false with a reporter installed")
	}
}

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
