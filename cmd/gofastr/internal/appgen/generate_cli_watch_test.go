package appgen

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

func TestGeneratedCLIWatchPrintsJSONLines(t *testing.T) {
	opts := defaultCLIOptions()
	opts.only = []string{"posts"}
	opts.verbs = "watch"
	spec := cliFixtureSpec(t, opts)
	dir := t.TempDir()
	clitest.WriteTestFile(t, filepath.Join(dir, "go.mod"), "module example.com/app\n\ngo 1.21\n")
	clitest.WriteFileAll(t, filepath.Join(dir, "entities/client/client.go"), renderClient(bodyCapFixtureDecls()))
	for _, file := range RenderCLIFiles(spec) {
		clitest.WriteFileAll(t, filepath.Join(dir, "cmd/myapp", file.Name), file.Content)
	}
	bin := clitest.TestExecutablePath(filepath.Join(dir, spec.Binary))
	build := exec.Command("go", "build", "-o", bin, "./cmd/myapp")
	build.Dir = dir
	build.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOTOOLCHAIN=local")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build generated CLI: %v\n%s", err, out)
	}
	env := oaCLIEnv(t)
	for _, tc := range []struct {
		name, event, fields, wantData string
	}{
		{"multiline", "updated", "data: {\ndata:   \"id\": 9007199254740993\ndata: }\n", `{"id":9007199254740993}`},
		{"empty", "empty", "data:\n", `""`},
		{"text", "notice", "data: first \"line\"\ndata: second\n", `"first \"line\"\nsecond"`},
		{"event-name", "custom\x01event", "data: null\n", "null"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/posts/_events" {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte("event: " + tc.event + "\n" + tc.fields + "\n"))
			}))
			defer srv.Close()
			cmd := exec.Command(bin, "posts", "watch", "--url", srv.URL)
			cmd.Env = env
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("generated watch: %v (%s)", err, stderr.Bytes())
			}
			line, end, found := strings.Cut(string(out), "\n")
			if !found || end != "" || !json.Valid([]byte(line)) {
				t.Fatalf("watch stdout = %q, want exactly one valid JSON line", out)
			}
			var got struct {
				Event string          `json:"event"`
				Data  json.RawMessage `json:"data"`
			}
			if err := json.Unmarshal([]byte(line), &got); err != nil {
				t.Fatal(err)
			}
			if got.Event != tc.event || string(got.Data) != tc.wantData {
				t.Errorf("watch stdout = %s, want event %q with data %s", line, tc.event, tc.wantData)
			}
		})
	}
}
