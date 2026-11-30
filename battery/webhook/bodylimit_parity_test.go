package webhook

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/internal/bodylimit"
)

func TestIngestReadRefusalMatchesBodylimit(t *testing.T) {
	const limit = 64
	h, err := IngestHandler(IngestConfig{
		Source:       "github",
		Verifier:     HMACSHA256Verifier("X-Hub-Signature-256", "sha256=", "secret"),
		Store:        NewMemoryInboundStore(),
		MaxBodyBytes: limit,
	})
	if err != nil {
		t.Fatal(err)
	}
	other := errors.New("connection reset")
	for _, tc := range []struct {
		name string
		body io.Reader
		err  error
	}{
		{"over cap", strings.NewReader(strings.Repeat("a", limit+1)), &http.MaxBytesError{Limit: limit}},
		{"unreadable", iotest.ErrReader(other), other},
	} {
		req := httptest.NewRequest(http.MethodPost, "/hook", tc.body)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		want := httptest.NewRecorder()
		status, phrase := bodylimit.ReadRefusal(tc.err)
		i18n.HTTPError(want, req, status, phrase)
		if rec.Code != want.Code || rec.Body.String() != want.Body.String() {
			t.Errorf("%s: got %d %q, bodylimit says %d %q", tc.name, rec.Code, rec.Body, want.Code, want.Body)
		}
	}
}
