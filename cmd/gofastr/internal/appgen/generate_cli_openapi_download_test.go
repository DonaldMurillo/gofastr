package appgen

import (
	"bytes"
	"net/http"
	"os/exec"
	"strings"
	"testing"
)

// The CLI read every answer under the 1 MiB cap for JSON, so a larger export
// or image ended in "response body exceeds 1048576 bytes".
func TestOpenAPICLIWritesDownloadsOfAnySize(t *testing.T) {
	bin := buildOAPets(t, oaTempModule(t), `{"openapi":"3.0.3","info":{"title":"t","version":"1"},"paths":{
		"/export":{"get":{"operationId":"export","responses":{"200":{"description":"ok","content":{"text/csv":{}}}}}},
		"/render":{"post":{"operationId":"render","requestBody":{"required":true,"content":{"image/png":{"schema":{"type":"string","format":"binary"}}}},
			"responses":{"200":{"description":"ok","content":{"image/png":{}}}}}},
		"/pets":{"get":{"operationId":"listPets","responses":{"200":{"description":"ok","content":{"application/json":{}}}}}}}}`)
	big := bytes.Repeat([]byte("0123456789abcdef"), 200_000)
	list := []byte("[" + strings.Repeat("1,", 1<<20) + "1]")
	for _, tc := range []struct {
		name, args, contentType string
		answer                  []byte
		cut                     bool
		want                    string
		code                    int
		says                    string
	}{
		{name: "export", args: "export", contentType: "text/csv", answer: big, want: string(big)},
		{name: "image for an image", args: "render --file go.mod", contentType: "image/png", answer: big, want: string(big)},
		{name: "cut off", args: "export", contentType: "text/csv", answer: big, cut: true, want: string(big), code: 1, says: "unexpected EOF"},
		{name: "small JSON", args: "export", contentType: "application/json", answer: []byte(`{"id":7}`), want: "{\n  \"id\": 7\n}\n"},
		{name: "large JSON", args: "export", contentType: "application/json", answer: list, want: string(list)},
		{name: "declared JSON keeps its limit", args: "list-pets", contentType: "application/json", answer: list, code: 1, says: "exceeds"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := newOARecorder(t, "", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", tc.contentType)
				_, _ = w.Write(tc.answer)
				if tc.cut {
					_ = http.NewResponseController(w).Flush()
					panic(http.ErrAbortHandler)
				}
			})
			cmd := exec.Command(bin, append(strings.Fields(tc.args), "--url", srv.URL)...)
			var stdout, stderr strings.Builder
			cmd.Env, cmd.Stdout, cmd.Stderr = oaCLIEnv(t), &stdout, &stderr
			_ = cmd.Run()
			if got := stdout.String(); got != tc.want {
				t.Errorf("wrote %d bytes %.40q, want %d %.40q", len(got), got, len(tc.want), tc.want)
			}
			if code := cmd.ProcessState.ExitCode(); code != tc.code || !strings.Contains(stderr.String(), tc.says) {
				t.Errorf("exit %d, stderr %q, want %d and %q", code, stderr.String(), tc.code, tc.says)
			}
		})
	}
}
