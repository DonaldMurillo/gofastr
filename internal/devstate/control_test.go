package devstate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/internal/procalive"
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

func newRecorder(t *testing.T, addr string) (*Recorder, string) {
	t.Helper()
	project := t.TempDir()
	r, err := NewRecorder(project, addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.Close)
	return r, r.Dir()
}

func output(t *testing.T, dir string, q Query) (string, bool) {
	t.Helper()
	got, err := Output(dir, q)
	if err != nil {
		t.Fatal(err)
	}
	return got["output"].(string), got["truncated"].(bool)
}

func deadPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	return cmd.Process.Pid
}

func TestStatusFollowsTheLoop(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r, dir := newRecorder(t, ln.Addr().String())
	check := func(phase string, build int) map[string]any {
		t.Helper()
		got := Status(dir)
		if got["phase"] != phase || got["build"] != build {
			t.Fatalf("status = %v, want %s of build %d", got, phase, build)
		}
		return got
	}
	check(Building, 1)
	r.Phase(BuildFailed, "main.go:3: undefined: x")
	if got := check(BuildFailed, 1); got["error"] != "main.go:3: undefined: x" {
		t.Errorf("a failed build lost its error: %v", got)
	}
	r.Phase(Building, "")
	r.Started(4242)
	if got := check(Running, 2); got["app_pid"] != 4242 || got["url"] != "http://"+ln.Addr().String() || got["error"] != nil {
		t.Errorf("running status = %v", got)
	}
	ln.Close()
	check("starting", 2)
	fmt.Fprintln(r.Tee(&bytes.Buffer{}), "panic: no database")
	r.Phase(Exited, "exit status 2")
	got := check(Exited, 2)
	if got["error"] != "exit status 2" || !strings.Contains(got["output"].(string), "panic: no database") || got["app_pid"] != nil {
		t.Errorf("a crash must come with its status and the app's last output: %v", got)
	}
	r.Close()
	check(Stopped, 2)
}

func TestStatusWithoutARecordSaysNotRunning(t *testing.T) {
	if got := Status(Dir(t.TempDir())); got["phase"] != Stopped || !strings.Contains(got["next"].(string), "gofastr dev") {
		t.Fatalf("status = %v", got)
	}
}

func TestDeadLoopReadsAsStopped(t *testing.T) {
	r, dir := newRecorder(t, "127.0.0.1:1")
	r.state.PID = deadPID(t)
	r.Started(99)
	s, err := Read(dir)
	if err != nil || s.Phase != Stopped || s.AppPID != 0 {
		t.Fatalf("Read = %+v, %v; want a killed loop stopped", s, err)
	}
}

func TestSecondLoopIsRefusedWhileTheFirstLives(t *testing.T) {
	project := t.TempDir()
	first := newLoop(t, project)
	key := Key(first.Dir())
	var owned *OwnedError
	if _, err := NewRecorder(project, "127.0.0.1:2"); !errors.As(err, &owned) || owned.State.PID != os.Getpid() || owned.State.Addr != "127.0.0.1:1" {
		t.Fatalf("a second recorder over a live loop: %v", err)
	}
	if s, err := Read(first.Dir()); err != nil || s.Phase != Building || Key(first.Dir()) != key {
		t.Errorf("the refused loop changed the first's record: %+v, %v", s, err)
	}
	first.Close()
	newLoop(t, project)
}

func TestALoopThatDiedBlocksNoLaterOne(t *testing.T) {
	project := t.TempDir()
	r := newLoop(t, project)
	r.state.PID = os.Getppid()
	r.state.Start = procalive.Identify(os.Getppid()).Start + 1
	r.Started(99)
	if s, err := Read(r.Dir()); err != nil || r.state.Start > 1 && s.Phase != Stopped {
		t.Errorf("a later process with the loop's PID passes for it: %+v, %v", s, err)
	}
	r.lock.Close()
	newLoop(t, project)
}

func TestRecordBelongsToItsOwnProject(t *testing.T) {
	victim := newLoop(t, t.TempDir())
	for _, link := range []string{".gofastr", filepath.Join(".gofastr", "dev")} {
		project := t.TempDir()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(project, link)), 0o700); err != nil {
			t.Fatal(err)
		}
		target := victim.Dir()
		if link == ".gofastr" {
			target = filepath.Dir(target)
		}
		if err := os.Symlink(target, filepath.Join(project, link)); err != nil {
			t.Skip(err)
		}
		dir := Dir(project)
		if s, err := Read(dir); err == nil || Key(dir) != "" || MarkOutput(dir).file != nil {
			t.Errorf("SECURITY: [traversal] through a linked %s: %+v", link, s)
		}
		if _, err := RequestRestart(dir); err == nil {
			t.Errorf("SECURITY: [traversal] a restart was asked through a linked %s", link)
		}
	}
	if _, err := os.Stat(filepath.Join(victim.Dir(), restartFile)); err == nil {
		t.Error("SECURITY: [traversal] the other project's loop was asked to restart")
	}
}

func TestOutputCoversTheCurrentBuild(t *testing.T) {
	r, dir := newRecorder(t, "127.0.0.1:1")
	var terminal bytes.Buffer
	w := r.Tee(&terminal)
	fmt.Fprint(w, "first build\n")
	r.Phase(Building, "")
	fmt.Fprint(w, "late\n")
	w = r.Tee(&terminal)
	fmt.Fprint(w, "\x1b[31mone\x1b[0m\nTwo\nthree\n")
	if terminal.String() != "first build\nlate\n\x1b[31mone\x1b[0m\nTwo\nthree\n" {
		t.Errorf("the terminal got %q", terminal.String())
	}
	if got, cut := output(t, dir, Query{Lines: 10}); got != "=== gofastr dev: build 2 ===\none\nTwo\nthree" || cut {
		t.Errorf("current build = %q, truncated %v", got, cut)
	}
	if got, _ := output(t, dir, Query{Lines: 10, AllBuilds: true}); !strings.Contains(got, "first build") || strings.Contains(got, "late") {
		t.Errorf("all builds = %q", got)
	}
	if got, cut := output(t, dir, Query{Lines: 2}); got != "Two\nthree" || !cut {
		t.Errorf("last two lines = %q, truncated %v", got, cut)
	}
	if got, _ := output(t, dir, Query{Lines: 10, Contains: "tWo"}); got != "Two" {
		t.Errorf("filtered = %q", got)
	}
}

func TestOutputOfABuildStartsAfterAnUnfinishedLine(t *testing.T) {
	r, dir := newRecorder(t, "127.0.0.1:1")
	var terminal bytes.Buffer
	fmt.Fprint(r.Tee(&terminal), "old build says: ready")
	r.Phase(Building, "")
	fmt.Fprint(r.Tee(&terminal), "new build")
	if got, _ := output(t, dir, Query{Lines: 10}); got != buildMarker+"2 ===\nnew build" {
		t.Errorf("current build = %q", got)
	}
}

func TestOutputIsBounded(t *testing.T) {
	old := maxOutputFile
	maxOutputFile = 100 << 10
	defer func() { maxOutputFile = old }()
	r, dir := newRecorder(t, "127.0.0.1:1")
	w := r.Tee(&bytes.Buffer{})
	line := strings.Repeat("x", 1000) + "\n"
	for i := range 1000 {
		fmt.Fprintf(w, "%d %s", i, line)
	}
	for _, name := range []string{outputFile, olderFile} {
		fi, err := os.Stat(filepath.Join(dir, name))
		if err != nil || fi.Size() > int64(maxOutputFile) {
			t.Errorf("%s: %v, %v; want at most %d bytes", name, fi, err, maxOutputFile)
		}
	}
	var terminal bytes.Buffer
	fmt.Fprint(r.Tee(&terminal), strings.Repeat(line, 500)+"999 x\n")
	if fi, err := os.Stat(filepath.Join(dir, outputFile)); err != nil || fi.Size() > int64(maxOutputFile) || terminal.Len() < 500*len(line) {
		t.Errorf("one long write left %v, %v, and the terminal got %d bytes", fi, err, terminal.Len())
	}
	got, cut := output(t, dir, Query{Lines: maxOutputLines})
	if len(got) > maxOutputBytes || !cut || !strings.Contains(got, "\n999 x") {
		t.Errorf("answer of %d bytes, truncated %v, must hold the newest line within %d", len(got), cut, maxOutputBytes)
	}
}

func TestRecordIsPrivateAndIgnored(t *testing.T) {
	_, dir := newRecorder(t, "127.0.0.1:1")
	if data, err := os.ReadFile(filepath.Join(dir, ".gitignore")); err != nil || string(data) != "*\n" {
		t.Errorf(".gitignore = %q, %v", data, err)
	}
	if runtime.GOOS == "windows" {
		return
	}
	for name, want := range map[string]os.FileMode{".": 0o700, stateFile: 0o600, outputFile: 0o600} {
		if fi, err := os.Stat(filepath.Join(dir, name)); err != nil || fi.Mode().Perm() != want {
			t.Errorf("%s: %v, %v; want mode %o", name, fi.Mode(), err, want)
		}
	}
}

func TestRecordClosesADirectoryLeftOpen(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows keeps no such mode")
	}
	project := t.TempDir()
	if err := os.MkdirAll(Dir(project), 0o700); err != nil {
		t.Fatal(err)
	}
	// Chmod, since a umask would narrow what MkdirAll asks for.
	if err := os.Chmod(Dir(project), 0o777); err != nil {
		t.Fatal(err)
	}
	r := newLoop(t, project)
	if fi, err := os.Stat(r.Dir()); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("SECURITY: [record-exposure] mode %v, %v; want 0700", fi.Mode(), err)
	}
}

func TestRecordFollowsNoLinkOut(t *testing.T) {
	secret := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secret, []byte("private key"), 0o600); err != nil {
		t.Fatal(err)
	}
	project := t.TempDir()
	dir := Dir(project)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(dir, outputFile)); err != nil {
		t.Skip(err)
	}
	if got, err := Output(dir, Query{Lines: 10}); err == nil {
		t.Errorf("SECURITY: [traversal] dev_output read through a link: %v", got)
	}
	r, err := NewRecorder(project, "127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	r.Close()
	if data, _ := os.ReadFile(secret); string(data) != "private key" {
		t.Errorf("SECURITY: [traversal] the recorder wrote through a link: %q", data)
	}

	linked := t.TempDir()
	if err := os.Symlink(t.TempDir(), filepath.Join(linked, ".gofastr")); err != nil {
		t.Fatal(err)
	}
	if r, err := NewRecorder(linked, "127.0.0.1:1"); err == nil {
		r.Close()
		t.Error("SECURITY: [traversal] the recorder followed .gofastr out of the project")
	}
}

func TestNilRecorderRecordsNothing(t *testing.T) {
	var r *Recorder
	var out bytes.Buffer
	r.Phase(Building, "")
	r.Started(1)
	fmt.Fprint(r.Tee(&out), "x")
	r.Close()
	if r.Dir() != "" || out.String() != "x" {
		t.Errorf("nil recorder: dir %q, output %q", r.Dir(), out.String())
	}
}

func TestOutputToolRefusesWrongTypes(t *testing.T) {
	_, dir := newRecorder(t, "127.0.0.1:1")
	for _, tool := range Tools(dir) {
		if tool.Name != OutputTool {
			continue
		}
		for _, params := range []map[string]any{{"lines": "5"}, {"contains": 5.0}, {"all_builds": "yes"}} {
			if got, err := tool.Handler(t.Context(), params); err == nil {
				t.Errorf("dev_output %v = %v, want an error", params, got)
			}
		}
	}
}

func TestLostOutputIsReported(t *testing.T) {
	r, dir := newRecorder(t, "127.0.0.1:1")
	r.out.Close()
	var terminal bytes.Buffer
	if _, err := fmt.Fprint(r.Tee(&terminal), "x"); err != nil || terminal.String() != "x" {
		t.Errorf("a failed copy reached the app: %v, %q", err, terminal.String())
	}
	if got := Status(dir); got["output_error"] == nil {
		t.Errorf("status hides the gap in the output of an app that runs on: %v", got)
	}
}

// blockFile puts a directory that is not empty where a file of the record goes, so writing the file fails.
func blockFile(t *testing.T, path string) (unblock func()) {
	t.Helper()
	if err := errors.Join(os.RemoveAll(path), os.MkdirAll(filepath.Join(path, "x"), 0o700)); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := os.RemoveAll(path); err != nil {
			t.Fatal(err)
		}
	}
}

func TestOutputLostToARotationIsReported(t *testing.T) {
	r, dir := newRecorder(t, "127.0.0.1:1")
	r.out.Close()
	unblock := blockFile(t, filepath.Join(dir, outputFile))
	keep := blockFile(t, filepath.Join(dir, olderFile))
	r.size = maxOutputFile
	w := r.Tee(&bytes.Buffer{})
	fmt.Fprint(w, "lost\n")
	if got := Status(dir); got["output_error"] == nil {
		t.Errorf("status hides the failed rotation: %v", got)
	}
	unblock()
	keep()
	fmt.Fprint(w, "kept\n")
	if got, _ := output(t, dir, Query{Lines: 10}); got != "kept" {
		t.Errorf("after the rotation works again = %q", got)
	}
}

func TestFailedSaveIsTriedAgain(t *testing.T) {
	r, dir := newRecorder(t, "127.0.0.1:1")
	unblock := blockFile(t, filepath.Join(dir, stateFile))
	r.Phase(Exited, "exit status 2")
	if _, err := Read(dir); err == nil {
		t.Fatal("the state was saved over a directory")
	}
	unblock()
	fmt.Fprint(r.Tee(&bytes.Buffer{}), "x")
	if s, err := Read(dir); err != nil || s.Phase != Exited || s.Detail != "exit status 2" {
		t.Errorf("after the next write: %+v, %v", s, err)
	}
}

func TestOpenStatusHoldsNothingTheAppPrinted(t *testing.T) {
	r, dir := newRecorder(t, "127.0.0.1:1")
	fmt.Fprintln(r.Tee(&bytes.Buffer{}), "panic: s3cret")
	r.Phase(Exited, "exit status 2")
	if got := fmt.Sprint(Status(dir)); !strings.Contains(got, "s3cret") {
		t.Fatalf("status = %s", got)
	}
	if got := OpenStatus(dir); strings.Contains(fmt.Sprint(got), "s3cret") || got["phase"] != Exited || got["error"] != "exit status 2" {
		t.Errorf("SECURITY: [output-disclosure] open status = %v", got)
	}
}

func TestLocalAddr(t *testing.T) {
	for in, want := range map[string]string{
		":8080": "127.0.0.1:8080", "0.0.0.0:80": "127.0.0.1:80", "[::]:80": "127.0.0.1:80",
		"localhost:80": "localhost:80", "8080": "127.0.0.1:8080", "192.168.1.5:80": "192.168.1.5:80",
	} {
		if got := LocalAddr(in); got != want {
			t.Errorf("LocalAddr(%q) = %q, want %q", in, got, want)
		}
	}
}
