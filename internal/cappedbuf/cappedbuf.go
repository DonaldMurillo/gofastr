// Package cappedbuf holds a child process's output up to a byte limit, discarding the rest without a write error.
package cappedbuf

import "bytes"

// Buffer keeps at most Limit bytes and sets Truncated when it drops any; Write never fails, so a command writing
// past the limit is not killed mid-stream by its own write error.
type Buffer struct {
	Limit     int
	Truncated bool
	buf       bytes.Buffer
}

// Write keeps what fits under Limit and reports all of p as written.
func (b *Buffer) Write(p []byte) (int, error) {
	if room := b.Limit - b.buf.Len(); room > 0 {
		if len(p) <= room {
			return b.buf.Write(p)
		}
		b.buf.Write(p[:room])
	}
	b.Truncated = true
	return len(p), nil
}

// Bytes returns what was kept.
func (b *Buffer) Bytes() []byte { return b.buf.Bytes() }

// Len returns how many bytes were kept.
func (b *Buffer) Len() int { return b.buf.Len() }
