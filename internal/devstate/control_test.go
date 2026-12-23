package devstate

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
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
	if _, err := RequestRestart(Dir(project)); err == nil {
		t.Error("a restart was asked of no loop")
	}
	r := newLoop(t, project)
	if _, err := RequestRestart(r.Dir()); err != nil {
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
	id, err := RequestRestart(r.Dir())
	if err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-asked:
		if got != id || id == "" {
			t.Errorf("the loop got request %q, want %q", got, id)
		}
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

func askAtOnce(t *testing.T, dir string) []string {
	t.Helper()
	ids := make([]string, 8)
	var start, done sync.WaitGroup
	start.Add(1)
	for i := range ids {
		done.Go(func() {
			start.Wait()
			id, err := RequestRestart(dir)
			if err != nil {
				t.Error(err)
			}
			ids[i] = id
		})
	}
	start.Done()
	done.Wait()
	return ids
}

func TestRestartRequestsAtOnceShareOneID(t *testing.T) {
	r := newLoop(t, t.TempDir())
	for range 50 {
		ids := askAtOnce(t, r.Dir())
		want, err := r.root.ReadFile(restartFile)
		if err != nil {
			t.Fatal(err)
		}
		if i := slices.IndexFunc(ids, func(id string) bool { return id != string(want) }); i >= 0 {
			t.Fatalf("a caller waits for restart %q, but the loop will answer %q", ids[i], want)
		}
		if err := r.root.Remove(restartFile); err != nil {
			t.Fatal(err)
		}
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

func TestOutputRotatedBetweenItsReadsIsReadOnce(t *testing.T) {
	r := newLoop(t, t.TempDir())
	reads := 0
	older, newer, err := readBoth(func(name string) (printed, error) {
		if reads++; reads == 2 {
			r.size = maxOutputFile
			r.appendLocked([]byte("second file"))
		}
		return readIdentified(r.Dir(), name)
	})
	if err != nil || !strings.Contains(string(older.text), "build 1") || string(newer.text) != "second file" {
		t.Errorf("read %q then %q, %v", older.text, newer.text, err)
	}
}

func TestProofIsGoodForOneProcess(t *testing.T) {
	r := newLoop(t, t.TempDir())
	one, two := Proof(r.Dir(), 1), Proof(r.Dir(), 2)
	if one == "" || one == two || one != Proof(r.Dir(), 1) || strings.Contains(one, Key(r.Dir())) {
		t.Errorf("SECURITY: [credential-reuse] proofs %q and %q", one, two)
	}
	if got := Proof(Dir(t.TempDir()), 1); got != "" {
		t.Errorf("a proof without a key: %q", got)
	}
}

func TestAnswerSendsLongTextUnquoted(t *testing.T) {
	out, err := Answer(map[string]any{"a": "<b>"}, Section{"empty", ""}, Section{"html", "<p>\"x\"</p>\n"})
	if err != nil {
		t.Fatal(err)
	}
	content := out.Content
	if len(content) != 2 || content[0].Text != `{"a":"<b>"}` || content[1].Text != "html:\n<p>\"x\"</p>\n" {
		t.Errorf("content = %+v", content)
	}
	explained, err := Explained(func(context.Context, map[string]any) (any, error) { return nil, os.ErrNotExist })(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if r := explained.(mcp.ToolResult); !r.IsError || r.Content[0].Text != os.ErrNotExist.Error() {
		t.Errorf("explained = %+v", r)
	}
}

func TestSinceFollowsTheMarkAcrossRotations(t *testing.T) {
	old := maxOutputFile
	maxOutputFile = 100
	defer func() { maxOutputFile = old }()
	line := func(c string, n int) string { return strings.Repeat(c, n-1) + "\n" }
	for name, tc := range map[string]struct {
		before, after []string
		want          string
	}{
		"new file shorter than the mark":    {[]string{line("a", 60)}, []string{line("b", 30), line("c", 20)}, line("b", 30) + line("c", 20)},
		"new file longer than the mark":     {[]string{line("a", 20)}, []string{line("b", 70), line("c", 90)}, line("b", 70) + line("c", 90)},
		"new file starts as the old did":    {[]string{line("a", 20)}, []string{line("b", 70), line("a", 20), line("c", 70)}, line("b", 70) + line("a", 20) + line("c", 70)},
		"marked while empty":                {nil, []string{line("b", 70), line("c", 90)}, line("b", 70) + line("c", 90)},
		"marked file gone, the rest is new": {[]string{line("a", 20)}, []string{line("b", 90), line("c", 90), line("d", 90)}, line("c", 90) + line("d", 90)},
	} {
		t.Run(name, func(t *testing.T) {
			r := newLoop(t, t.TempDir())
			// Without its first line the file can start as a later one does.
			_, err := r.out.Seek(0, io.SeekStart)
			if err := errors.Join(err, r.out.Truncate(0)); err != nil {
				t.Fatal(err)
			}
			r.size = 0
			out := r.Tee(io.Discard)
			for _, text := range tc.before {
				io.WriteString(out, text)
			}
			mark := MarkOutput(r.Dir())
			for _, text := range tc.after {
				io.WriteString(out, text)
			}
			got, err := Since(r.Dir(), mark)
			if err != nil || strings.TrimSpace(got) != strings.TrimSpace(tc.want) {
				t.Errorf("Since = %q, %v, want %q", got, err, tc.want)
			}
		})
	}
}
