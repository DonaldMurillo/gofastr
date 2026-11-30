package a

import (
	"net/http/httptest"
	"testing"
)

// A test may write twice: quiet.
func TestTwice(t *testing.T) {
	w := httptest.NewRecorder()
	defer func() { w.WriteHeader(200) }()
	w.WriteHeader(400)
}
