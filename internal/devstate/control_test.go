package devstate

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/mcp"
)

func newLoop(t *testing.T, project string) *Recorder {
	t.Helper()
	r, err := NewRecorder(project, "127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.Close)
	return r
}

func TestEachLoopHasItsOwnPrivateKey(t *testing.T) {
	project := t.TempDir()
	if got := Key(Dir(project)); got != "" {
		t.Fatalf("a project with no record has the key %q", got)
	}
	r := newLoop(t, project)
	first := Key(r.Dir())
	if len(first) < 20 {
		t.Fatalf("key = %q", first)
	}
	info, err := os.Stat(filepath.Join(r.Dir(), keyFile))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("key mode = %v", info.Mode())
	}
	r.Close()
	if again := Key(newLoop(t, project).Dir()); again == first || again == "" {
		t.Errorf("the next loop's key = %q, the first's %q", again, first)
	}
}

func TestRestartRequestReachesTheLoopOnce(t *testing.T) {
	defer func(d time.Duration) { restartPoll = d }(restartPoll)
	restartPoll = time.Millisecond
	project := t.TempDir()
	if err := RequestRestart(Dir(project)); err == nil {
		t.Error("a restart was asked of no loop")
	}
	r := newLoop(t, project)
	if err := RequestRestart(r.Dir()); err != nil {
		t.Fatal(err)
	}
	r.Close()

	r = newLoop(t, project)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	asked := r.Restarts(ctx)
	select {
	case <-asked:
		t.Fatal("a request made to the loop before this one restarted it")
	case <-time.After(30 * time.Millisecond):
	}
	if err := RequestRestart(r.Dir()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-asked:
	case <-time.After(5 * time.Second):
		t.Fatal("the request never arrived")
	}
	select {
	case <-asked:
		t.Fatal("one request restarted twice")
	case <-time.After(30 * time.Millisecond):
	}
	if (*Recorder)(nil).Restarts(ctx) != nil {
		t.Error("a nil Recorder sends restarts")
	}
}

func TestSinceReturnsOnlyWhatCameAfterTheMark(t *testing.T) {
	r := newLoop(t, t.TempDir())
	print := func(text string) {
		t.Helper()
		if _, err := r.Tee(io.Discard).Write([]byte(text)); err != nil {
			t.Fatal(err)
		}
	}
	print("before\n")
	mark := MarkOutput(r.Dir())
	if got, err := Since(r.Dir(), mark); err != nil || got != "" {
		t.Fatalf("nothing printed: %q, %v", got, err)
	}
	print("\x1b[31mafter\x1b[0m\n")
	if got, err := Since(r.Dir(), mark); err != nil || strings.TrimSpace(got) != "after" {
		t.Errorf("Since = %q, %v", got, err)
	}
}

func TestAnswerSendsLongTextUnquoted(t *testing.T) {
	out, err := Answer(map[string]any{"a": "<b>"}, Section{"empty", ""}, Section{"html", "<p>\"x\"</p>\n"})
	if err != nil {
		t.Fatal(err)
	}
	content := out.(mcp.ToolResult).Content
	if len(content) != 2 || content[0].Text != `{"a":"<b>"}` || content[1].Text != "html:\n<p>\"x\"</p>\n" {
		t.Errorf("content = %+v", content)
	}
	out, err = Explained(func(context.Context, map[string]any) (any, error) { return nil, os.ErrNotExist })(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if r := out.(mcp.ToolResult); !r.IsError || r.Content[0].Text != os.ErrNotExist.Error() {
		t.Errorf("explained = %+v", r)
	}
}
