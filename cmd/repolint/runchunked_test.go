package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// The recorder is this test binary started again, so on Windows the child
// is a native program, as gofmt and gocognit are: MSYS handles its stdin
// and its arguments differently from a shell script's. It writes one RUN
// line, each path it was given, then STDIN and the number of bytes it read
// from stdin, and exits as FAKE_EXITS says for its run number.
const (
	runChunkedRecorderEnv  = "GOFASTR_TEST_RUN_CHUNKED_RECORDER"
	runChunkedRecorderFlag = "-test.run=^TestRunChunkedRecorder$"
)

//gofastr:test-reads /scripts/run-chunked.sh
func TestRunChunkedRecorder(t *testing.T) {
	t.Parallel()
	if os.Getenv(runChunkedRecorderEnv) != "1" {
		t.Skip("started by runChunked as the command")
	}
	log, err := os.OpenFile(os.Getenv("FAKE_LOG"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		os.Exit(3)
	}
	fmt.Fprintln(log, "RUN")
	for _, arg := range os.Args[1:] {
		// The flag that selected this test is the command's own argument.
		if !strings.HasPrefix(arg, "-test.") {
			fmt.Fprintln(log, arg)
		}
	}
	read, _ := io.ReadAll(os.Stdin)
	fmt.Fprintf(log, "STDIN %d\n", len(read))
	count, _ := os.ReadFile(os.Getenv("FAKE_COUNT"))
	n, _ := strconv.Atoi(strings.TrimSpace(string(count)))
	n++
	if err := os.WriteFile(os.Getenv("FAKE_COUNT"), []byte(strconv.Itoa(n)), 0o644); err != nil {
		os.Exit(3)
	}
	status := 0
	for i, e := range strings.Fields(os.Getenv("FAKE_EXITS")) {
		if i == n-1 {
			status, _ = strconv.Atoi(e)
		}
	}
	if status == 143 {
		dieAsIfKilledByTerm()
	}
	_ = log.Close()
	os.Exit(status)
}

// runChunked feeds paths to scripts/run-chunked.sh with the recorder as the
// command and returns the status and what the recorder wrote.
func runChunked(t *testing.T, paths []string, exits string) (int, string) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "runs.log")
	argv := []string{filepath.Join("..", "..", "scripts", "run-chunked.sh"), self, runChunkedRecorderFlag}
	cmd := exec.Command(bashBinary(t), argv...)
	cmd.Env = append(os.Environ(),
		runChunkedRecorderEnv+"=1",
		"FAKE_LOG="+log,
		"FAKE_COUNT="+filepath.Join(dir, "count"),
		"FAKE_EXITS="+exits,
	)
	cmd.Stdin = strings.NewReader("")
	if len(paths) > 0 {
		cmd.Stdin = strings.NewReader(strings.Join(paths, "\n") + "\n")
	}
	// The recorder's own "PASS" line is not what is under test.
	cmd.Stdout = io.Discard
	status := 0
	if err := cmd.Run(); err != nil {
		exitErr, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatal(err)
		}
		status = exitErr.ExitCode()
	}
	written, err := os.ReadFile(log)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return status, string(written)
}

// runChunkedRuns splits what the recorder wrote into its runs of paths;
// every run must have read nothing from stdin.
func runChunkedRuns(t *testing.T, written string) [][]string {
	t.Helper()
	var runs [][]string
	for line := range strings.SplitSeq(written, "\n") {
		switch {
		case line == "":
		case line == "RUN":
			runs = append(runs, nil)
		case strings.HasPrefix(line, "STDIN "):
			if line != "STDIN 0" {
				t.Fatalf("a run read the path list from stdin:\n%s", written)
			}
		default:
			if len(runs) == 0 {
				t.Fatalf("a path before the first RUN line:\n%s", written)
			}
			runs[len(runs)-1] = append(runs[len(runs)-1], line)
		}
	}
	return runs
}

// The command line limit is 24,000 characters with the command and its
// fixed arguments, and a path longer than that goes alone.
const runChunkedLimit = 24000

//gofastr:test-reads /scripts/run-chunked.sh
func TestRunChunkedPassesEveryPathOnceWithinTheCommandLineLimit(t *testing.T) {
	t.Parallel()
	paths := make([]string, 0, 1500)
	for i := range 1500 {
		paths = append(paths, filepath.Join("internal", "pkg"+strconv.Itoa(i%97), strings.Repeat("d/", i%5)+"file"+strconv.Itoa(i)+".go"))
	}
	paths = append(paths, "with space/a b.go", "weird/[x]*?.go", strings.Repeat("l", runChunkedLimit+50))
	status, written := runChunked(t, paths, "")
	if status != 0 {
		t.Fatalf("status %d with a command that exits 0:\n%s", status, written)
	}
	runs := runChunkedRuns(t, written)
	if len(runs) < 2 {
		t.Fatalf("%d runs: the list did not split", len(runs))
	}
	// The command and its one flag come first on every command line.
	fixed := len(runChunkedRecorderFlag) + 1
	var got []string
	for i, run := range runs {
		size := fixed
		for _, p := range run {
			size += len(p) + 1
		}
		got = append(got, run...)
		if len(run) > 1 && size > runChunkedLimit {
			t.Errorf("run %d: %d paths take %d characters on the command line, over %d", i, len(run), size, runChunkedLimit)
		}
	}
	if last := runs[len(runs)-1]; len(last) != 1 || len(last[0]) != runChunkedLimit+50 {
		t.Errorf("the path longer than the limit shares its run with %d other paths", len(last)-1)
	}
	if strings.Join(got, "\n") != strings.Join(paths, "\n") {
		t.Fatalf("the paths changed on the way:\n%s", written)
	}
}

//gofastr:test-reads /scripts/run-chunked.sh
func TestRunChunkedReportsXargsStatuses(t *testing.T) {
	t.Parallel()
	long := make([]string, 900)
	for i := range long {
		long[i] = filepath.Join("internal", "pkg", strings.Repeat("x", 60)+strconv.Itoa(i)+".go")
	}
	one := []string{"a.go"}
	for _, c := range []struct {
		what, exits string
		paths       []string
		want        int
	}{
		{"every run exits 0", "", long, 0},
		{"a run exits 1", "1", one, 123},
		{"a run exits 2", "2", one, 123},
		{"a run exits 125", "125", one, 123},
		{"a run exits 126", "126", one, 126},
		{"a run cannot be found", "127", one, 127},
		{"a run is killed by a signal", "143", one, 143},
		{"a run exits 1 and a later one 139", "1 139", long, 139},
		{"a run exits 1 and a later one 0", "1 0", long, 123},
	} {
		status, written := runChunked(t, c.paths, c.exits)
		if status != c.want {
			t.Errorf("%s: status %d, want %d:\n%s", c.what, status, c.want, written)
		}
	}
}

//gofastr:test-reads /scripts/run-chunked.sh
func TestRunChunkedRunsNothingOnNoPath(t *testing.T) {
	t.Parallel()
	status, written := runChunked(t, nil, "")
	if status != 0 || written != "" {
		t.Fatalf("status %d and output %q with no path; the command ran", status, written)
	}
}

//gofastr:test-reads /scripts/run-chunked.sh
func TestRunChunkedReadsALastLineWithoutNewline(t *testing.T) {
	t.Parallel()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "runs.log")
	cmd := exec.Command(bashBinary(t), filepath.Join("..", "..", "scripts", "run-chunked.sh"), self, runChunkedRecorderFlag)
	cmd.Env = append(os.Environ(), runChunkedRecorderEnv+"=1", "FAKE_LOG="+log, "FAKE_COUNT="+filepath.Join(dir, "count"))
	cmd.Stdin = strings.NewReader("a.go\nb.go")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	written, _ := os.ReadFile(log)
	if got, want := string(written), "RUN\na.go\nb.go\nSTDIN 0\n"; got != want {
		t.Fatalf("the recorder wrote %q, want %q", got, want)
	}
}
