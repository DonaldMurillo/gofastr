package generatecmd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

func TestWatchJSONFlagErrors(t *testing.T) {
	command := exec.Command(clitest.BuildGofastrBinary(t), "generate", "--watch", "--json", "--unknown")
	output, err := command.Output()
	if err == nil || !json.Valid(output) {
		t.Fatalf("invalid watch flags must produce one JSON error: %v\n%s", err, output)
	}
}

func TestWatchJSONCyclesStayReadable(t *testing.T) {
	binary := clitest.BuildGofastrBinary(t)
	root := t.TempDir()
	extension := clitest.WriteReportExtension(t, root, "")
	config := "version: 1\ncodegen:\n  output: gen\n  generators:\n    - name: custom/report\n      extension: report\n      source:\n        type: json_file\n        path: input.json\n  extensions:\n    - name: report\n      command: " + extension + "\n"
	clitest.WriteSettings(t, root, config)
	input := filepath.Join(root, "input.json")
	if err := os.WriteFile(input, []byte(`{"save":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	w := startJSONWatch(t, binary, root)
	for index, content := range []string{`{"save":1}`, `{"save":2}`, `invalid json`, `{"save":3}`} {
		if index > 0 {
			replaceFile(t, input, content)
		}
		w.expectCycle(t, index, index == 2)
		time.Sleep(350 * time.Millisecond)
	}
}

type watchCycle struct {
	Errors []json.RawMessage `json:"errors"`
	Files  []json.RawMessage `json:"files"`
}

// jsonWatch is a running "generate --watch --json" and the cycles it has
// printed so far.
type jsonWatch struct {
	ctx      context.Context
	stderr   *clitest.SyncBuffer
	results  chan watchCycle
	failures chan error
}

func startJSONWatch(t *testing.T, binary, root string) *jsonWatch {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	command := exec.CommandContext(ctx, binary, "generate", "--watch", "--json", "--config=gofastr.settings.yml")
	command.Dir = root
	w := &jsonWatch{ctx: ctx, stderr: &clitest.SyncBuffer{}, results: make(chan watchCycle), failures: make(chan error, 1)}
	command.Stderr = w.stderr
	stdout, err := command.StdoutPipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		_ = command.Wait()
	})
	go w.read(stdout)
	return w
}

func (w *jsonWatch) read(stdout io.Reader) {
	decoder := json.NewDecoder(stdout)
	for {
		var result watchCycle
		if err := decoder.Decode(&result); err != nil {
			w.failures <- err
			return
		}
		select {
		case w.results <- result:
		case <-w.ctx.Done():
			return
		}
	}
}

// expectCycle reads the next cycle and checks it failed only when
// wantErrors, and otherwise generated files.
func (w *jsonWatch) expectCycle(t *testing.T, index int, wantErrors bool) {
	t.Helper()
	select {
	case result := <-w.results:
		if (len(result.Errors) > 0) != wantErrors {
			t.Fatalf("cycle %d has unexpected errors: %s", index, fmt.Sprint(result.Errors))
		}
		if !wantErrors && len(result.Files) == 0 {
			t.Fatalf("cycle %d has no generated files", index)
		}
	case err := <-w.failures:
		t.Fatalf("cycle %d corrupted stdout: %v; stderr: %s", index, err, w.stderr.String())
	case <-w.ctx.Done():
		t.Fatalf("cycle %d did not finish: %s", index, w.stderr.String())
	}
}

// replaceFile swaps in the new content with a rename, so the watcher's
// poll never hashes a truncated file. os.WriteFile truncates first: a poll
// landing between the truncate and the write starts a cycle for the empty
// file and a second one for the content, and the second one's result is
// then read as the next cycle's.
func replaceFile(t *testing.T, path, content string) {
	t.Helper()
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
}
