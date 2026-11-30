package mcpserver

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/sseframe"
)

// TestSanitizeSSEDataFramesLikeSSEFrame runs one table of payloads through
// sanitizeSSEData and sseframe.Append; the bytes match except for the
// directive keywords the transport defangs, and neither keeps a CR or NUL.
func TestSanitizeSSEDataFramesLikeSSEFrame(t *testing.T) {
	for _, tc := range []struct{ in, defanged string }{
		{"plain", "plain"},
		{"a\nb\n", "a\nb\n"},
		{"a\r\nb\x00c", "a\r\nb\x00c"},
		{"\r\r\n", "\r\r\n"},
		{`{"event:":"x","id:":1}`, `{"event_:":"x","id_:":1}`},
		{"retry: 1\ndata: x", "retry_: 1\ndata_: x"},
		{"ev\rent: forged", "event_: forged"},
	} {
		var want strings.Builder
		sseframe.Append(&want, "", "", false, tc.defanged)
		got := string(sanitizeSSEData([]byte(tc.in)))
		if got != want.String() || strings.ContainsAny(got, "\r\x00") {
			t.Errorf("sanitizeSSEData(%q) = %q, want %q with no CR or NUL", tc.in, got, want.String())
		}
	}
}
