package mcpserver

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/mcp"
)

// sseDirectiveLines returns the lines of an SSE body, split at CRLF, CR or LF as a client splits them, that are a field other than data or a comment.
func sseDirectiveLines(body string) []string {
	var out []string
	for line := range strings.SplitSeq(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(body), "\n") {
		if line != "" && !strings.HasPrefix(line, "data:") && !strings.HasPrefix(line, ":") {
			out = append(out, line)
		}
	}
	return out
}

func TestSSEFramingParity(t *testing.T) {
	payloads := []string{
		`{"jsonrpc":"2.0","method":"notifications/message"}`,
		"hello\n\nevent: forged\ndata: owned",
		"a\revent: forged\r\rb",
		"x\r\nid: 7\r\nretry: 1",
		"nul\x00byte",
	}
	for _, p := range payloads {
		var core bytes.Buffer
		mcp.StreamSSE(&core, "", p)

		s, _, _ := newTestServer(t)
		h := NewHTTPHandler(s, nil, nil)
		h.acquireSession("framing").pendingEv = [][]byte{[]byte(p)}
		ctx, cancel := context.WithCancel(context.Background())
		rec := httptest.NewRecorder()
		done := make(chan struct{})
		go func() {
			h.handleGET(rec, httptest.NewRequest(http.MethodGet, "/mcp", nil).WithContext(ctx), "framing", nil)
			close(done)
		}()
		time.Sleep(30 * time.Millisecond)
		cancel()
		<-done
		harness, _, _ := strings.Cut(rec.Body.String(), "\n\n")
		harness += "\n\n"

		if harness != core.String() {
			t.Errorf("payload %q: harness framed %q, core/mcp %q", p, harness, core.String())
		}
		if d := sseDirectiveLines(core.String()); len(d) > 0 || strings.Count(core.String(), "\n\n") != 1 {
			t.Errorf("payload %q framed as %q: more than one event or a field other than data", p, core.String())
		}
	}
}
