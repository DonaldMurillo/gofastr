package devstate

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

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
	r, err := NewRecorder(project, "127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	other := State{PID: os.Getppid(), Addr: "localhost:8080", Phase: Running}
	write := func() {
		data, _ := json.Marshal(other)
		if err := r.write(stateFile, data); err != nil {
			t.Fatal(err)
		}
	}
	write()
	var owned *OwnedError
	if _, err := NewRecorder(project, "127.0.0.1:2"); !errors.As(err, &owned) || owned.State.PID != other.PID {
		t.Fatalf("a second recorder over a live loop: %v", err)
	}
	other.PID = deadPID(t)
	write()
	next, err := NewRecorder(project, "127.0.0.1:2")
	if err != nil {
		t.Fatalf("a dead loop's record must not block the next: %v", err)
	}
	next.Close()
}

func TestOutputCoversTheCurrentBuild(t *testing.T) {
	r, dir := newRecorder(t, "127.0.0.1:1")
	var terminal bytes.Buffer
	w := r.Tee(&terminal)
	fmt.Fprint(w, "first build\n")
	r.Phase(Building, "")
	fmt.Fprint(w, "\x1b[31mone\x1b[0m\nTwo\nthree\n")
	if terminal.String() != "first build\n\x1b[31mone\x1b[0m\nTwo\nthree\n" {
		t.Errorf("the terminal got %q", terminal.String())
	}
	if got, cut := output(t, dir, Query{Lines: 10}); got != "=== gofastr dev: build 2 ===\none\nTwo\nthree" || cut {
		t.Errorf("current build = %q, truncated %v", got, cut)
	}
	if got, _ := output(t, dir, Query{Lines: 10, AllBuilds: true}); !strings.Contains(got, "first build") {
		t.Errorf("all builds = %q", got)
	}
	if got, cut := output(t, dir, Query{Lines: 2}); got != "Two\nthree" || !cut {
		t.Errorf("last two lines = %q, truncated %v", got, cut)
	}
	if got, _ := output(t, dir, Query{Lines: 10, Contains: "tWo"}); got != "Two" {
		t.Errorf("filtered = %q", got)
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
	r.Phase(Exited, "exit status 1")
	if got := Status(dir); got["output_error"] == nil {
		t.Errorf("status hides the gap in the output: %v", got)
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
