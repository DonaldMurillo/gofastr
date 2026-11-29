package chromedptest

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/browserpath"
)

// BrowserPath resolves the executable the test Chrome launches, skipping
// the test under -short or when no browser is installed.
func BrowserPath(t testing.TB) string {
	t.Helper()
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	path, ok := browserpath.Find()
	if !ok {
		t.Skip("browser E2E requires Chrome, Chromium, or Edge")
	}
	return path
}
