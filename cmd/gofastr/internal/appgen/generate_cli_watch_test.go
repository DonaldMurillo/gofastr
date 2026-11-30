package appgen

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

func TestGeneratedCLIWatchPrintsJSONLines(t *testing.T) {
	opts := defaultCLIOptions()
	opts.only = []string{"posts"}
	opts.verbs = "watch,get,list"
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
	var controls, escaped strings.Builder
	for r := rune(0x7f); r <= 0x9f; r++ {
		controls.WriteRune(r)
		fmt.Fprintf(&escaped, "\\u%04x", r)
	}
	payload := " ~" + controls.String() + "\u00a0 "
	wantPayload := `" ~` + escaped.String() + "\u00a0 \""
	for _, verb := range []string{"get", "list"} {
		t.Run(verb+"-json-terminal-controls", func(t *testing.T) {
			path := "/api/posts"
			record, err := json.Marshal(map[string]string{"title": payload})
			if err != nil {
				t.Fatal(err)
			}
			args := []string{"posts", verb}
			wantJSON := string(record)
			response := `{"data":` + wantJSON + `}`
			if verb == "get" {
				path += "/1"
				args = append(args, "1")
			} else {
				response = `{"data":[` + wantJSON + `]}`
				wantJSON = response
				args = append(args, "-o", "json")
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != path {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, response)
			}))
			defer srv.Close()
			args = append(args, "--url", srv.URL)
			cmd := exec.Command(bin, args...)
			cmd.Env = env
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("generated %s: %v (%s)", verb, err, out)
			}
			if strings.ContainsAny(string(out), controls.String()) {
				t.Errorf("%s stdout contains raw DEL or C1: %q", verb, out)
			}
			var got, want any
			if err := json.Unmarshal(out, &got); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(wantJSON), &want); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("%s decoded output = %q, want %q", verb, got, want)
			}
		})
	}
	for _, tc := range []struct {
		name, event, fields, wantData string
	}{
		{"multiline", "updated", "data: {\ndata:   \"id\": 9007199254740993\ndata: }\n", `{"id":9007199254740993}`},
		{"empty", "empty", "data:\n", `""`},
		{"text", "notice", "data: first \"line\"\ndata: second\n", `"first \"line\"\nsecond"`},
		{"event-name", "custom\x01event", "data: null\n", "null"},
		{"terminal-controls-json", controls.String(), "data: \"" + payload + "\"\n", wantPayload},
		{"terminal-controls-text", controls.String(), "data: " + payload + "\n", wantPayload},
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
			if strings.ContainsAny(line, controls.String()) {
				t.Errorf("watch stdout contains raw DEL or C1: %q", line)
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
