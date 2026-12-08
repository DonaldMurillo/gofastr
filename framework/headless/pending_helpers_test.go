package headless

import (
	"net/http"
	"testing"
	"time"
)

// awaitRelease holds request until release closes and reports false
// when the request ends first.
func awaitRelease(request *http.Request, release <-chan struct{}) bool {
	select {
	case <-release:
		return true
	case <-request.Context().Done():
		return false
	}
}

// waitSignal fails the test with msg unless ch delivers within d.
func waitSignal(t *testing.T, ch <-chan struct{}, d time.Duration, msg string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(d):
		t.Fatal(msg)
	}
}
