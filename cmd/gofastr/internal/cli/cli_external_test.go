package cli_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/agentscmd"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/migratecmd"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/validatecmd"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
)

func TestOpenBrowserWithoutAnOpenerPrintsAHint(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	var out string
	errOut := clitest.CovT_capStderr(t, func() {
		out = clitest.CovT_capStdout(t, func() { cli.OpenBrowser("http://127.0.0.1:1/") })
	})
	if out != "" || !strings.Contains(errOut, "could not auto-open browser") {
		t.Fatalf("stdout %q, stderr %q: want the hint on stderr only", out, errOut)
	}
}

func TestOpenBrowserDoesNotWaitForTheOpener(t *testing.T) {
	opener := map[string]string{"linux": "xdg-open", "darwin": "open"}[runtime.GOOS]
	if opener == "" {
		t.Skip("no shell opener to fake on " + runtime.GOOS)
	}
	dir := t.TempDir()
	started := filepath.Join(dir, "started")
	script := "#!/bin/sh\nPATH=/usr/bin:/bin\n: > '" + started + "'\nsleep 4\n"
	if err := os.WriteFile(filepath.Join(dir, opener), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	begin := time.Now()
	errOut := clitest.CovT_capStderr(t, func() { cli.OpenBrowser("http://127.0.0.1:1/") })
	if took := time.Since(begin); took > 2*time.Second {
		t.Fatalf("OpenBrowser took %v: it waited for an opener that runs 4s", took)
	}
	if errOut != "" {
		t.Fatalf("a started opener printed %q on stderr", errOut)
	}
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(started); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("OpenBrowser never ran the opener")
		}
	}
}

func TestHelpFlagBoundaries(t *testing.T) {
	for _, fixture := range []struct {
		name     string
		args     []string
		wantHelp bool
		wantAny  bool
	}{
		{name: "empty"},
		{name: "long", args: []string{"query", "--help"}, wantHelp: true, wantAny: true},
		{name: "short", args: []string{"query", "-h"}, wantHelp: true, wantAny: true},
		{name: "before-end", args: []string{"--help", "--", "needle"}, wantHelp: true, wantAny: true},
		{name: "literal-long", args: []string{"query", "--", "--help"}, wantAny: true},
		{name: "literal-short", args: []string{"query", "--", "-h"}, wantAny: true},
		{name: "not-help", args: []string{"query", "--helpful"}},
		{name: "not-end", args: []string{"query", "--=value", "--help"}, wantHelp: true, wantAny: true},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			if got := cli.HasHelpFlagBeforeTerminator(fixture.args); got != fixture.wantHelp {
				t.Errorf("bounded help = %v, want %v", got, fixture.wantHelp)
			}
			if got := cli.HasHelpFlag(fixture.args); got != fixture.wantAny {
				t.Errorf("existing help scan = %v, want %v", got, fixture.wantAny)
			}
		})
	}
}

func TestFlagBeforeTerminator(t *testing.T) {
	for _, fixture := range []struct {
		args []string
		want bool
	}{
		{args: nil},
		{args: []string{"--json"}, want: true},
		{args: []string{"query", "--json", "--", "x"}, want: true},
		{args: []string{"query", "--", "--json"}},
		{args: []string{"query", "--json=true"}},
		{args: []string{"query", "--jsonish"}},
	} {
		if got := cli.HasFlagBeforeTerminator(fixture.args, "--json"); got != fixture.want {
			t.Errorf("HasFlagBeforeTerminator(%q, --json) = %v, want %v", fixture.args, got, fixture.want)
		}
	}
}

func runJSONSessionBody(t *testing.T, stderr *os.File) {
	t.Helper()
	stdout := os.Stdout
	end := cli.BeginJSON()
	defer end()
	nestedEnd := cli.BeginJSON()
	cli.Success("success")
	cli.Fail("failure")
	cli.Info("info")
	cli.Warn("warning")
	cli.Printf("printf\n")
	cli.Print("print\n")
	cli.Println("println")
	fmt.Print("raw output\n")
	nestedEnd()
	if os.Stdout != stderr {
		t.Fatal("nested end restored stdout before the outer session ended")
	}
	if err := cli.EmitJSON(map[string]string{"path": "a\x1b\x7f\u0085\u202e\u200b"}); err != nil {
		t.Fatal(err)
	}
	if err := cli.EmitRawJSON([]byte(`{"second":true}`)); err == nil {
		t.Fatal("accepted a second document")
	}
	end()
	end()
	if os.Stdout != stdout {
		t.Fatal("end did not restore stdout")
	}
}

func TestJSONSessionOwnsStdout(t *testing.T) {
	stderr, err := os.CreateTemp(t.TempDir(), "stderr-*")
	if err != nil {
		t.Fatal(err)
	}
	defer stderr.Close()
	previousStderr := os.Stderr
	os.Stderr = stderr
	defer func() { os.Stderr = previousStderr }()
	output := clitest.CovT_capStdout(t, func() { runJSONSessionBody(t, stderr) })
	var document map[string]string
	if err := json.Unmarshal([]byte(output), &document); err != nil || document["path"] != "a\x1b\x7f\u0085\u202e\u200b" {
		t.Fatalf("document = %q, error = %v", output, err)
	}
	if strings.ContainsAny(output, "\x1b\x7f\u0085\u202e\u200b") {
		t.Fatalf("terminal controls escaped the document: %q", output)
	}
	data, err := os.ReadFile(stderr.Name())
	if err != nil {
		t.Fatal(err)
	}
	for _, prose := range []string{"success", "failure", "info", "warning", "printf", "print", "println", "raw output"} {
		if !strings.Contains(string(data), prose) {
			t.Errorf("stderr is missing %q: %q", prose, data)
		}
	}
}

func TestJSONValidationBeforeWriting(t *testing.T) {
	output := clitest.CovT_capStdout(t, func() {
		defer cli.BeginJSON()()
		for _, invalid := range []string{"", "not JSON", "{} {}"} {
			if err := cli.EmitRawJSON([]byte(invalid)); err == nil {
				t.Errorf("accepted %q", invalid)
			}
		}
		if err := cli.EmitJSON(math.NaN()); err == nil {
			t.Fatal("accepted an unencodable value")
		}
		raw := []byte(" \n{\"ok\":true}\n \n")
		before := bytes.Clone(raw)
		if err := cli.EmitRawJSON(raw); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(raw, before) {
			t.Fatal("EmitRawJSON modified its input")
		}
	})
	if output != "{\"ok\":true}\n" {
		t.Fatalf("output = %q", output)
	}
}

func TestJSONSessionRestoresOnExit(t *testing.T) {
	clitest.CovT_capStdout(t, func() {
		stdout := os.Stdout
		code := clitest.CovT_capExit(t, func() {
			defer cli.BeginJSON()()
			cli.OsExit(1)
		})
		if code != 1 || os.Stdout != stdout {
			t.Fatalf("exit = %d, stdout restored = %v", code, os.Stdout == stdout)
		}
	})
}

func TestJSONWithoutSession(t *testing.T) {
	for _, value := range []any{nil, true, 3, "text", []int{1, 2}, map[string]int{"key": 1}} {
		output := clitest.CovT_capStdout(t, func() {
			if err := cli.EmitJSON(value); err != nil {
				t.Fatal(err)
			}
		})
		want, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		want = append(want, '\n')
		if !bytes.Equal([]byte(output), want) {
			t.Fatalf("output=%q, want %q", output, want)
		}
	}
}

func TestJSONWriterFailure(t *testing.T) {
	closed, err := os.CreateTemp(t.TempDir(), "closed-*")
	if err != nil {
		t.Fatal(err)
	}
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = closed
	defer func() { os.Stdout = stdout }()
	defer cli.BeginJSON()()
	if err := cli.EmitJSON(true); err == nil {
		t.Fatal("ignored a document write failure")
	}
	if err := cli.EmitJSON(false); err == nil || !strings.Contains(err.Error(), "already emitted") {
		t.Fatalf("second write = %v", err)
	}
}

func TestJSONEscapesSupplementaryControlsAndCarriageReturns(t *testing.T) {
	output := clitest.CovT_capStdout(t, func() {
		if err := cli.EmitRawJSON([]byte("{\"tag\":\"a\U000E0041b\",\r\"n\":1}")); err != nil {
			t.Fatal(err)
		}
	})
	if want := "{\"tag\":\"a\\udb40\\udc41b\", \"n\":1}\n"; output != want {
		t.Fatalf("output = %q, want the tag rune as a surrogate pair and the carriage return as a space", output)
	}
	var document map[string]any
	if err := json.Unmarshal([]byte(output), &document); err != nil || document["tag"] != "a\U000E0041b" {
		t.Fatalf("document = %v, error = %v", document, err)
	}
}

// payload is a directory name a cloned repo can carry: an OSC 52
// clipboard write, a screen clear, the 8-bit CSI spelling, a bidi
// override and a zero-width space. Every byte is legal in a Linux file
// name.
const payload = "evil\x1b]52;c;cHduZWQ=\x07\x1b[2J\u009b31m\u202edcba\u200b"

// captureOutput runs fn with os.Stdout and os.Stderr each sent to a
// file, and returns what landed in both.
func captureOutput(t *testing.T, fn func()) string {
	t.Helper()
	oldOut, oldErr := os.Stdout, os.Stderr
	f, err := os.CreateTemp(t.TempDir(), "out-*")
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout, os.Stderr = f, f
	func() {
		defer func() { os.Stdout, os.Stderr = oldOut, oldErr }()
		clitest.CovT_capExit(t, fn)
	}()
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(f)
	_ = f.Close()
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// assertInert fails when out carries anything a terminal acts on rather
// than prints: C0 controls but tab and newline, DEL, C1, bidi and
// zero-width runes, and an invalid byte (a bare 0x9b is the 8-bit CSI).
func assertInert(t *testing.T, what, out string) {
	t.Helper()
	if !strings.Contains(out, "cHduZWQ=") {
		t.Fatalf("setup broken: %s printed no part of the payload, so the scrub was not exercised:\n%q", what, out)
	}
	for i, r := range out {
		if r == '\n' || r == '\t' {
			continue
		}
		if textsafe.IsUnsafe(r) {
			t.Errorf("SECURITY: [cli-terminal-escape] %s printed %U at byte %d live to the terminal:\n%q", what, r, i, out)
			return
		}
	}
	for i := 0; i < len(out); i++ {
		if out[i] == 0x9b {
			t.Errorf("SECURITY: [cli-terminal-escape] %s printed a bare 0x9b (8-bit CSI) at byte %d:\n%q", what, i, out)
			return
		}
	}
}

// Property: a repo-derived path or value that a subcommand prints through
// the shared helpers (cli.Info/Warn/Fail/Success) reaches the terminal
// inert. Owner decision (2026-11 bug bash): the helpers scrub every
// argument; their own styling, which comes from the helper and never from
// an argument, still works. Before it, each command scrubbed (or forgot
// to) on its own, and a cloned repo's directory name drove the
// terminal of whoever ran validate, migrate generate or agents sync
// on it.
func TestSubcommandsPrintRepoValuesInert(t *testing.T) {
	old := cli.StdoutIsTTY
	cli.StdoutIsTTY = false // no helper styling: every escape would be the payload's
	t.Cleanup(func() { cli.StdoutIsTTY = old })
	base := t.TempDir()
	evil := filepath.Join(base, payload)
	if err := os.Mkdir(evil, 0o755); err != nil {
		t.Skipf("file system refuses the payload name: %v", err)
	}
	clitest.CovT_chdir(t, base)

	t.Run("validate", func(t *testing.T) {
		// No gofastr.yml in it: the failure names the path.
		out := captureOutput(t, func() { validatecmd.RunValidate([]string{payload}) })
		assertInert(t, "gofastr validate", out)
	})
	t.Run("agents sync", func(t *testing.T) {
		// No AGENTS.md in it: the failure names the file.
		out := captureOutput(t, func() { agentscmd.RunAgents([]string{"sync", payload}) })
		assertInert(t, "gofastr agents sync", out)
	})
	t.Run("migrate generate", func(t *testing.T) {
		spec := filepath.Join(base, "gofastr.yml")
		if err := os.WriteFile(spec, []byte("app:\n  name: testapp\nentities:\n  - name: posts\n    table: posts\n    fields:\n      - name: title\n        type: string\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		out := captureOutput(t, func() {
			migratecmd.RunMigrate([]string{"generate", "create_posts", "--from=" + spec, "--migrations=" + filepath.Join(payload, "migrations"), "--snapshot=" + filepath.Join(payload, "snap.json")})
		})
		assertInert(t, "gofastr migrate generate", out)
	})
}

// Property: the scrubbing prints (Printf, Print, Println, Fprintf,
// Fprintln) reach the terminal inert whatever their arguments carry,
// including a bare 0x9b byte (the 8-bit CSI in a non-UTF-8 terminal),
// which ranges as U+FFFD and slipped past a rune-only check. The format
// string is the caller's and keeps its styling.
func TestScrubbingPrintsAreInert(t *testing.T) {
	old := cli.StdoutIsTTY
	cli.StdoutIsTTY = false
	t.Cleanup(func() { cli.StdoutIsTTY = old })
	arg := payload + "\x9b31m"
	for name, call := range map[string]func(){
		"Printf":   func() { cli.Printf("x %s %d\n", arg, 3) },
		"Print":    func() { cli.Print("x ", arg, 3, "\n") },
		"Println":  func() { cli.Println("x", arg, 3) },
		"Fprintf":  func() { cli.Fprintf(os.Stderr, "x %v\n", errors.New(arg)) },
		"Fprintln": func() { cli.Fprintln(os.Stderr, "x", arg) },
		// Alone, so no other unsafe rune sends the scrub down its
		// rewriting path.
		"Printf bare 0x9b": func() { cli.Printf("x %s cHduZWQ=\n", "a\x9b31m") },
	} {
		assertInert(t, name, captureOutput(t, call))
	}
	if got := textsafe.ScrubTerminal("a\x9bb\xffc"); got != "abc" {
		t.Errorf("textsafe.ScrubTerminal kept an invalid byte: %q", got)
	}
	cli.StdoutIsTTY = true
	if out := captureOutput(t, func() { cli.Printf(cli.Bold("%s")+"\n", "\x1b[31mred") }); out != "\x1b[1m[31mred\x1b[0m\n" {
		t.Errorf("Printf: want the format's styling kept and the argument's stripped, got %q", out)
	}
}

// The helpers' own styling is theirs, not an argument's: on a terminal
// the mark keeps its colour, and an argument carrying the same escape is
// printed without it.
func TestHelpersKeepTheirOwnStyling(t *testing.T) {
	old := cli.StdoutIsTTY
	cli.StdoutIsTTY = true
	t.Cleanup(func() { cli.StdoutIsTTY = old })
	for name, call := range map[string]func(){
		"Success": func() { cli.Success("%s", "\x1b[31mred\x1b[0m") },
		"Fail":    func() { cli.Fail("%v", "\x1b[31mred\x1b[0m") },
		"Info":    func() { cli.Info("%s", "\x1b[31mred\x1b[0m") },
		"Warn":    func() { cli.Warn("%s", "\x1b[31mred\x1b[0m") },
	} {
		out := captureOutput(t, call)
		if strings.Count(out, "\x1b") != 2 || !strings.Contains(out, "\x1b[0m [31mred[0m\n") {
			t.Errorf("%s: want the helper's mark styled and the argument's escapes stripped, got %q", name, out)
		}
	}
	if got := cli.InfoString("%s", "a\x1b]52;c;x\x07b"); strings.Count(got, "\x1b") != 2 || !strings.HasSuffix(got, "\x1b[0m a]52;c;xb") {
		t.Errorf("InfoString: %q", got)
	}
}

// Each argument keeps its verb, width and flags: %q still escapes (so it
// shows the ESC as \x1b rather than dropping it), %5s pads, %x encodes,
// a %*d width stays an int, and an error reads through %v. Newline and
// tab in an argument survive; a carriage return does not.
func TestHelperArgumentsKeepTheirVerbs(t *testing.T) {
	old := cli.StdoutIsTTY
	cli.StdoutIsTTY = false
	t.Cleanup(func() { cli.StdoutIsTTY = old })
	got := cli.InfoString("%q|%5s|%x|%*d|%v|%s", "a\x1bb", "z", "ab", 3, 7, os.ErrNotExist, "l1\n\tl2\rX")
	want := `  → "a\x1bb"|    z|6162|  7|file does not exist|l1` + "\n\tl2X"
	if got != want {
		t.Errorf("InfoString = %q\nwant         %q", got, want)
	}
}

// Fail is the CLI's error line, and errors belong on stderr
// (framework/docs/content/cli.md): `gofastr build 2>err.log` must catch
// the refusal, not the command's real stdout output.
func TestFailWritesToStderr(t *testing.T) {
	var errOut string
	out := clitest.CovT_capStdout(t, func() {
		errOut = clitest.CovT_capStderr(t, func() { cli.Fail("boom %d", 7) })
	})
	if strings.Contains(out, "boom") {
		t.Fatalf("Fail wrote to stdout:\n%s", out)
	}
	if !strings.Contains(errOut, "boom 7") {
		t.Fatalf("Fail's line missing on stderr:\n%s", errOut)
	}
}

// UsageFail is the one shared path for a command-line usage error: the
// ✗ line on stderr like Fail, then exit status 2, the status verify
// documents as "bad usage". --help output stays on stdout.
func TestUsageFailPrintsToStderrAndExitsTwo(t *testing.T) {
	var code int
	var errOut string
	clitest.CovT_capStdout(t, func() {
		errOut = clitest.CovT_capStderr(t, func() {
			code = clitest.CovT_capExit(t, func() { cli.UsageFail("unknown flag %s", "--zzz") })
		})
	})
	if code != 2 {
		t.Fatalf("UsageFail exited %d, want 2", code)
	}
	if !strings.Contains(errOut, "unknown flag --zzz") {
		t.Fatalf("UsageFail's line missing on stderr:\n%s", errOut)
	}
}
