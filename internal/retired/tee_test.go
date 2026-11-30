package retired

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A WriteHeader with no Content-Type leaves the kind to the first Write,
// which net/http sniffs: a PNG is skipped, not read as text.
func TestMiddlewareSniffsAfterABareWriteHeader(t *testing.T) {
	_, got := serveMW(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, "\x89PNG\r\n\x1a\n"+`<div class="ui-button">`)
	})
	if len(got) != 0 {
		t.Fatalf("a PNG body was scanned: %q", got)
	}
}

func TestMiddlewareScansStructuredJSONSuffix(t *testing.T) {
	_, got := serveMW(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		fmt.Fprint(w, `{"detail":"<div class=\"ui-button\"><span data-fui-signal>1</span></div>"}`)
	})
	if !equalStrings(got, wantPageFindings) {
		t.Fatalf("reports = %q, want %q", got, wantPageFindings)
	}
}

func TestMiddlewareReportsEveryFindingToAReporterInDev(t *testing.T) {
	UseForTest(t, fixtureSet(t))
	var got []string
	ctx := renderdiagRetiredReporter(func(m string) { got = append(got, m) })
	h := Middleware(func() bool { return true })(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, page)
	}))
	for range 2 {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/reporter-dev", nil).WithContext(ctx))
	}
	if len(got) != 2*len(wantPageFindings) {
		t.Fatalf("reporter saw %d findings over two responses, want %d", len(got), 2*len(wantPageFindings))
	}
}

// http.NewResponseController reaches the real writer through the tee.
func TestMiddlewareUnwrapsForTheResponseController(t *testing.T) {
	UseForTest(t, fixtureSet(t))
	errs := make(chan error, 1)
	srv := httptest.NewServer(Middleware(func() bool { return false })(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		errs <- http.NewResponseController(w).SetWriteDeadline(time.Now().Add(time.Minute))
	})))
	defer srv.Close()
	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if err := <-errs; err != nil {
		t.Fatalf("SetWriteDeadline through the tee: %v", err)
	}
}

// A body past scanCap is recorded up to the cap and passed on whole.
func TestMiddlewareRecordsUpToTheCap(t *testing.T) {
	filler := strings.Repeat("a", scanCap)
	rec, got := serveMW(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, filler)
		fmt.Fprint(w, `<div class="ui-button">`)
	})
	if len(got) != 0 {
		t.Fatalf("markup past the cap was scanned: %q", got)
	}
	if rec.Body.Len() != scanCap+len(`<div class="ui-button">`) {
		t.Fatalf("response body is %d bytes, want it passed on whole", rec.Body.Len())
	}
}
