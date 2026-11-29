package a

import (
	"io"
	"net/http"
)

// A test reads its local server's answer whole.
func readAnswer(resp *http.Response) ([]byte, error) {
	return io.ReadAll(resp.Body)
}
