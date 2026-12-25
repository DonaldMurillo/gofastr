package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/internal/devstate"
)

// The app offers a tool with no name, which the bridge warns about: the client reads stdout as the protocol, so the
// warning belongs on stderr.
func TestDevMCPKeepsStdoutForTheProtocol(t *testing.T) {
	t.Parallel()
	bin, err := clitest.GofastrTestBinary()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	clitest.WriteTestFile(t, filepath.Join(dir, "go.mod"), "module app\n\ngo 1.27\n\nrequire github.com/DonaldMurillo/gofastr v0.1.0\n")
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"","inputSchema":{"type":"object"}}]}}`)
	}))
	defer app.Close()
	record, err := devstate.NewRecorder(dir, strings.TrimPrefix(app.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer record.Close()
	record.Started(1)
	cmd := exec.Command(bin, "dev", "mcp", "--dir", dir)
	cmd.Stdin = strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}` + "\n" +
		`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n" +
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"dev_status","arguments":{}}}` + "\n")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("dev mcp: %v\n%s", err, stderr.String())
	}
	if !strings.Contains(stderr.String(), "left out") {
		t.Errorf("stderr = %q, want the warning about the unnamed tool", stderr.String())
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 2 {
		t.Fatalf("stdout = %q, want two answers", out)
	}
	for _, line := range lines {
		var msg struct{ Result map[string]any }
		if err := json.Unmarshal([]byte(line), &msg); err != nil || msg.Result == nil {
			t.Errorf("not an answer: %q (%v)", line, err)
		}
	}
	if !strings.Contains(lines[0], "after_build") {
		t.Errorf("initialize gives the agent no instructions: %s", lines[0])
	}
}
