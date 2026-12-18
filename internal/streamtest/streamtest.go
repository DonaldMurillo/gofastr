// Package streamtest records what a streaming response body has sent, so a
// test can wait for a frame while the stream stays open.
package streamtest

import (
	"io"
	"strings"
	"sync"
)

// Tail is everything a body sent so far, read by its own goroutine.
type Tail struct {
	mu    sync.Mutex
	b     strings.Builder
	ended bool
}

// Read starts reading body until it fails or ends.
func Read(body io.Reader) *Tail {
	t := &Tail{}
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := body.Read(buf)
			t.mu.Lock()
			t.b.Write(buf[:n])
			t.ended = err != nil
			t.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	return t
}

// Text is what the body sent so far.
func (t *Tail) Text() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.b.String()
}

// Has reports whether the body has sent s so far.
func (t *Tail) Has(s string) bool { return strings.Contains(t.Text(), s) }

// Done reports whether the body ended or failed.
func (t *Tail) Done() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.ended
}
