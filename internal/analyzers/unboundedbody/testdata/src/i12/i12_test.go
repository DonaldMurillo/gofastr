package i12

import (
	"io"
	"net/http"
)

// A test handler reads its own fixture body.
func echo(w http.ResponseWriter, r *http.Request) {
	_, _ = io.ReadAll(r.Body)
}
