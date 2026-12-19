// Package streamtest records what a streaming response body has sent, so a
// test can wait for a frame while the stream stays open.
package streamtest

import (
	"io"
	"strings"
	"sync"
)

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

func (t *Tail) Text() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.b.String()
}

func (t *Tail) Has(s string) bool { return strings.Contains(t.Text(), s) }

func (t *Tail) Done() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.ended
}
