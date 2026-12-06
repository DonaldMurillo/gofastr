package harnesscmd

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
)

func TestSessionLabelRuneBoundary(t *testing.T) {
	prefix := strings.Repeat("a", 11) + "é"
	rec := httptest.NewRecorder()
	chatPage(rec, httptest.NewRequest(http.MethodGet, "/", nil), ids.SessionID(prefix+"本語tail"), "tok")
	_, label, _ := strings.Cut(rec.Body.String(), `id="status-session">`)
	got, _, _ := strings.Cut(label, "</span>")
	if want := "session " + prefix + "…"; got != want {
		t.Fatalf("session label = %q, want %q", got, want)
	}
}
