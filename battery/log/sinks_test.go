package log

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/deploy"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/internal/devmode"
	"github.com/DonaldMurillo/gofastr/internal/outputtest"
)

var (
	_ Sink      = (*jsonSink)(nil)
	_ io.Closer = (*jsonSink)(nil)
)

func TestFanoutWritesToEverySink(t *testing.T) {
	a, b := &memSink{}, &memSink{}
	slog.New(newFanoutHandler([]Sink{a, b}, &slog.HandlerOptions{Level: slog.LevelDebug})).Info("hello", "k", 1)
	mustIf(t, len(a.lines()) != 1 || len(b.lines()) != 1, "a=%d b=%d, want 1 each", len(a.lines()), len(b.lines()))
	var rec map[string]any
	mustNoErr(t, json.Unmarshal(a.lines()[0], &rec))
	mustIf(t, rec["msg"] != "hello" || rec["k"].(float64) != 1, "entry = %v", rec)
}

func TestFanoutRespectsLevel(t *testing.T) {
	a := &memSink{}
	l := slog.New(newFanoutHandler([]Sink{a}, &slog.HandlerOptions{Level: slog.LevelWarn}))
	l.Info("nope")
	l.Warn("yes")
	mustIf(t, len(a.lines()) != 1, "level filter got %d entries", len(a.lines()))
}

func TestFanoutWithAttrsAndGroups(t *testing.T) {
	a := &memSink{}
	slog.New(newFanoutHandler([]Sink{a}, &slog.HandlerOptions{Level: slog.LevelDebug})).With("service", "api").WithGroup("req").Info("hit", "path", "/x")
	var rec map[string]any
	mustNoErr(t, json.Unmarshal(a.lines()[0], &rec))
	req, ok := rec["req"].(map[string]any)
	mustIf(t, rec["service"] != "api" || !ok || req["path"] != "/x", "entry = %v", rec)
}

func TestFanoutEnabledChecksLevel(t *testing.T) {
	h := newFanoutHandler([]Sink{&memSink{}}, &slog.HandlerOptions{Level: slog.LevelError})
	mustIf(t, h.Enabled(context.Background(), slog.LevelInfo), "Info should be disabled at LevelError")
	mustIf(t, !h.Enabled(context.Background(), slog.LevelError), "Error should be enabled")
}

func TestFanoutStderrFallbackOnSinkError(t *testing.T) {
	l := slog.New(newFanoutHandler([]Sink{failingSink{err: errors.New("disk on fire")}}, nil))
	got := outputtest.Stderr(t, func() { l.Info("hello", "k", "v") })
	mustIf(t, !strings.Contains(got, "disk on fire") || !strings.Contains(got, "preview"), "stderr = %q", got)
}

func TestHandlerNestsGroupsLikeSlog(t *testing.T) {
	strip := slog.HandlerOptions{ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
		if len(groups) == 0 && a.Key == slog.TimeKey {
			return slog.Attr{}
		}
		return a
	}}
	for name, chain := range map[string]func(slog.Handler) *slog.Logger{
		"group then attr": func(h slog.Handler) *slog.Logger { return slog.New(h).WithGroup("req").With("user_id", 7) },
		"nested groups":   func(h slog.Handler) *slog.Logger { return slog.New(h).WithGroup("a").WithGroup("b") },
		"attr group attr group": func(h slog.Handler) *slog.Logger {
			return slog.New(h).With("svc", "api").WithGroup("req").With("id", 1).WithGroup("db")
		},
	} {
		var want bytes.Buffer
		chain(slog.NewJSONHandler(&want, &strip)).Info("hi", "k", "v")
		sink := &memSink{}
		chain(newFanoutHandler([]Sink{sink}, &strip)).Info("hi", "k", "v")
		lines := sink.lines()
		mustIf(t, len(lines) != 1, "%s: got %d entries", name, len(lines))
		mustLogIf(t, string(lines[0]) != strings.TrimRight(want.String(), "\n"), "%s:\n got  %s\n want %s", name, lines[0], want.String())
	}
}

func TestFileSinkAppendsLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.log")
	s, err := FileSink(path, FileOpts{})
	mustNoErr(t, err)
	for _, line := range []string{`{"a":1}`, `{"b":2}`, `{"c":3}`} {
		mustNoErr(t, s.Write([]byte(line)))
	}
	mustNoErr(t, s.Close())
	got, err := os.ReadFile(path)
	mustNoErr(t, err)
	mustIf(t, string(got) != "{\"a\":1}\n{\"b\":2}\n{\"c\":3}\n", "got %q", got)
}

func TestFileSinkRotatesOnSize(t *testing.T) {
	dir := t.TempDir()
	s, err := FileSink(filepath.Join(dir, "app.log"), FileOpts{MaxSize: 20, MaxBackups: 3})
	mustNoErr(t, err)
	for range 4 {
		mustNoErr(t, s.Write([]byte("xxxxxxxxxx")))
	}
	mustNoErr(t, s.Close())
	entries, err := os.ReadDir(dir)
	mustNoErr(t, err)
	hasBackup := false
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "app.log.") {
			hasBackup = true
		}
	}
	mustIf(t, !hasBackup, "expected rotated backup in %v", entries)
}

func TestFileSinkRespectsMaxBackups(t *testing.T) {
	dir := t.TempDir()
	s, err := FileSink(filepath.Join(dir, "app.log"), FileOpts{MaxSize: 10, MaxBackups: 2})
	mustNoErr(t, err)
	for range 20 {
		_ = s.Write([]byte("xxxxxxxxxx"))
	}
	mustNoErr(t, s.Close())
	entries, _ := os.ReadDir(dir)
	count := 0
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "app.log.") {
			count++
		}
	}
	mustIf(t, count > 2, "expected <=2 backups, got %d", count)
}

func TestDefaultFileSinkUsesXDG(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_STATE_HOME", dir)
	s, err := DefaultFileSink("myapp", FileOpts{})
	mustNoErr(t, err)
	mustNoErr(t, s.Write([]byte(`{"k":1}`)))
	mustNoErr(t, s.Close())
	_, err = os.Stat(filepath.Join(dir, "myapp", "server.log"))
	mustNoErr(t, err)
}

func TestFileSinkDefaultModeIs0o600(t *testing.T) {
	requirePOSIXFileModes(t)
	path := filepath.Join(t.TempDir(), "perm.log")
	s, err := FileSink(path, FileOpts{})
	mustNoErr(t, err)
	defer s.Close()
	info, err := os.Stat(path)
	mustNoErr(t, err)
	mustLogIf(t, info.Mode().Perm() != 0o600, "file mode = %o, want 0600", info.Mode().Perm())
}

func TestFileSinkRefusesSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.log")
	mustNoErr(t, os.WriteFile(target, []byte("attacker"), 0o600))
	link := filepath.Join(dir, "app.log")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	_, err := FileSink(link, FileOpts{})
	mustIf(t, err == nil, "FileSink opened symlinked log path")
}

func TestFileSinkWriteAfterClose(t *testing.T) {
	s, err := FileSink(filepath.Join(t.TempDir(), "app.log"), FileOpts{})
	mustNoErr(t, err)
	mustNoErr(t, s.Close())
	mustIf(t, s.Write([]byte(`{"a":1}`)) != ErrSinkClosed, "Write after Close did not return ErrSinkClosed")
	mustNoErr(t, s.Close())
}

func TestFileSinkFlushesAndRotatesBeforeWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.log")
	s, err := FileSink(path, FileOpts{MaxSize: 25, MaxBackups: 3})
	mustNoErr(t, err)
	defer s.Close()
	for i := range 4 {
		mustNoErr(t, s.Write([]byte("0123456789")))
		info, err := os.Stat(path)
		mustNoErr(t, err)
		want := int64(11 * (i%2 + 1))
		mustIf(t, info.Size() != want, "after write %d size=%d, want %d", i+1, info.Size(), want)
	}
}

func findBackupContaining(t *testing.T, dir, needle string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	mustNoErr(t, err)
	found := ""
	for _, e := range entries {
		suffix, ok := strings.CutPrefix(e.Name(), "app.log.")
		if !ok {
			continue
		}
		if n, err := strconv.Atoi(suffix); err != nil || strconv.Itoa(n) != suffix {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		mustNoErr(t, err)
		if strings.Contains(string(b), needle) {
			mustIf(t, found != "", "%s in both %s and %s", needle, found, e.Name())
			found = e.Name()
		}
	}
	return found
}

func TestRotationTreatsZeroPaddedBackupsAsForeign(t *testing.T) {
	dir := t.TempDir()
	foreign, one := filepath.Join(dir, "app.log.01"), filepath.Join(dir, "app.log.1")
	mustNoErr(t, os.WriteFile(foreign, []byte("foreign-tool-backup"), 0o600))
	mustNoErr(t, os.WriteFile(one, []byte("backup-one"), 0o600))

	s, err := FileSink(filepath.Join(dir, "app.log"), FileOpts{MaxSize: 20, MaxBackups: 5})
	mustNoErr(t, err)
	for range 4 {
		mustNoErr(t, s.Write([]byte("xxxxxxxxxx")))
	}
	mustNoErr(t, s.Close())
	got, err := os.ReadFile(foreign)
	mustNoErr(t, err)
	mustIf(t, string(got) != "foreign-tool-backup", "app.log.01 content = %q", got)
	mustIf(t, findBackupContaining(t, dir, "backup-one") == "", "backup-one vanished during rotation")
}

func TestJSONSinkWritesOneJSONObjectPerLine(t *testing.T) {
	var buf bytes.Buffer
	s := JSONSink(JSONOpts{Writer: &buf})
	entries := [][]byte{
		fanoutEntry(t, "app.start", "app", "myapp", "go", "go1.24.1"),
		fanoutEntry(t, "http.access", "method", "GET", "path", "/users/1", "status", 200),
		fanoutEntry(t, "http.panic", "panic", "nil pointer dereference", "status", 500),
	}
	for _, e := range entries {
		mustNoErr(t, s.Write(e))
	}
	lines := splitLines(t, buf.String())
	mustIf(t, len(lines) != len(entries), "got %d lines, want %d", len(lines), len(entries))
	for i, ln := range lines {
		var m map[string]any
		mustNoErr(t, json.Unmarshal([]byte(ln), &m))
		for _, key := range []string{"time", "level", "msg"} {
			_, ok := m[key]
			mustLogIf(t, !ok, "line %d missing %q", i, key)
		}
	}
}

func TestJSONSinkPassesEntriesThroughVerbatim(t *testing.T) {
	var buf bytes.Buffer
	s := JSONSink(JSONOpts{Writer: &buf})
	raw := fanoutEntry(t, "http.access", "method", "GET", "path", "/users/1")
	entry := make([]byte, len(raw), len(raw)+8)
	copy(entry, raw)
	mustNoErr(t, s.Write(entry))
	mustIf(t, buf.String() != string(raw)+"\n", "sink re-encoded entry")
	for i, b := range entry[len(entry):cap(entry)] {
		mustIf(t, b != 0, "Write mutated backing array at %d", i)
	}
}

func TestJSONSinkDefaultWriterIsStdout(t *testing.T) {
	s := JSONSink(JSONOpts{}).(*jsonSink)
	mustIf(t, s.w != os.Stdout, "nil Writer = %v, want os.Stdout", s.w)
}

func TestJSONSinkRespectsLevelsThroughFanout(t *testing.T) {
	var buf bytes.Buffer
	l := slog.New(newFanoutHandler([]Sink{JSONSink(JSONOpts{Writer: &buf})}, nil))
	l.Debug("debug.dropped", "detail", "x")
	l.Info("info.kept", "app", "myapp")
	l.Error("error.kept")

	lines := splitLines(t, buf.String())
	mustIf(t, len(lines) != 2, "got %d lines, want 2", len(lines))
	var levels []string
	for _, ln := range lines {
		var m map[string]any
		mustNoErr(t, json.Unmarshal([]byte(ln), &m))
		levels = append(levels, m["level"].(string))
	}
	mustIf(t, levels[0] != "INFO" || levels[1] != "ERROR", "levels = %v", levels)
}

func TestJSONSinkAttrsSurviveThroughFanout(t *testing.T) {
	var buf bytes.Buffer
	slog.New(newFanoutHandler([]Sink{JSONSink(JSONOpts{Writer: &buf})}, nil)).Info(
		"http.access", "method", "GET", "path", "/users/1", "status", 200, "dur_ms", 12.5)
	lines := splitLines(t, buf.String())
	mustIf(t, len(lines) != 1, "got %d lines, want 1", len(lines))
	var m map[string]any
	mustNoErr(t, json.Unmarshal([]byte(lines[0]), &m))
	for k, want := range map[string]any{"method": "GET", "path": "/users/1", "status": float64(200), "dur_ms": 12.5} {
		mustLogIf(t, m[k] != want, "attr %q = %v, want %v", k, m[k], want)
	}
}

func TestJSONSinkWriteAfterClose(t *testing.T) {
	var buf bytes.Buffer
	s := JSONSink(JSONOpts{Writer: &buf})
	mustNoErr(t, s.Close())
	mustIf(t, !errors.Is(s.Write(fanoutEntry(t, "app.stop")), ErrSinkClosed), "Write after Close want ErrSinkClosed")
	mustNoErr(t, s.Close())
	mustIf(t, buf.Len() != 0, "closed sink wrote %d bytes", buf.Len())
}

func TestJSONSinkDoesNotCloseOwnedWriter(t *testing.T) {
	w := &closeTrackingWriter{}
	mustNoErr(t, JSONSink(JSONOpts{Writer: w}).Close())
	mustIf(t, w.closed, "sink closed a writer it does not own")
}

func TestJSONSinkWriteErrorPropagates(t *testing.T) {
	boom := errors.New("boom")
	err := JSONSink(JSONOpts{Writer: errWriter{err: boom}}).Write(fanoutEntry(t, "app.start"))
	mustIf(t, !errors.Is(err, boom), "Write = %v, want %v", err, boom)
}

func TestJSONSinkConcurrentWritesDoNotInterleave(t *testing.T) {
	var buf bytes.Buffer
	s := JSONSink(JSONOpts{Writer: &buf})
	const goroutines, perGoroutine = 8, 25
	var wg sync.WaitGroup
	for g := range goroutines {
		wg.Go(func() {
			for i := range perGoroutine {
				var e bytes.Buffer
				slog.New(slog.NewJSONHandler(&e, nil)).Info("concurrent.entry", "g", g, "i", i)
				mustLogIf(t, s.Write(bytes.TrimRight(e.Bytes(), "\n")) != nil, "Write failed")
			}
		})
	}
	wg.Wait()
	lines := splitLines(t, buf.String())
	mustIf(t, len(lines) != goroutines*perGoroutine, "got %d lines", len(lines))
	seen := map[string]bool{}
	for i, ln := range lines {
		var m map[string]any
		mustNoErr(t, json.Unmarshal([]byte(ln), &m))
		key := fmt.Sprintf("%v|%v|%v", m["msg"], m["g"], m["i"])
		mustIf(t, seen[key], "duplicate entry %q at line %d", key, i)
		seen[key] = true
	}
}

func TestConsoleSinkColorizesByLevel(t *testing.T) {
	var buf bytes.Buffer
	s := sinkFor(&buf, true)
	for _, e := range []struct{ level, want string }{
		{`"DEBUG"`, "\x1b[90m"}, {`"INFO"`, "\x1b[34m"}, {`"WARN"`, "\x1b[33m"}, {`"ERROR"`, "\x1b[31m"},
	} {
		buf.Reset()
		mustNoErr(t, s.Write([]byte(`{"time":"2026-06-17T14:32:07.412Z","level":`+e.level+`,"msg":"x"}`)))
		mustIf(t, !strings.Contains(buf.String(), e.want), "level %s missing ANSI %q in %q", e.level, e.want, buf.String())
	}
}

func TestConsoleSinkNoColorIsPlainText(t *testing.T) {
	var buf bytes.Buffer
	mustNoErr(t, sinkFor(&buf, false).Write([]byte(`{"time":"2026-06-17T14:32:07.412Z","level":"INFO","msg":"app.start","app":"myapp"}`)))
	got := buf.String()
	mustIf(t, strings.Contains(got, "\x1b["), "no-color emitted ANSI: %q", got)
	for _, want := range []string{"14:32:07.412", "INFO", "app.start", "app=myapp"} {
		mustIf(t, !strings.Contains(got, want), "missing %q in %q", want, got)
	}
}

func TestConsoleSinkPreservesAttrOrder(t *testing.T) {
	var buf bytes.Buffer
	mustNoErr(t, sinkFor(&buf, false).Write([]byte(`{"time":"2026-06-17T14:32:07.412Z","level":"INFO","msg":"m","zebra":"1","alpha":"2","mango":"3"}`)))
	got := buf.String()
	iz, ia, im := strings.Index(got, "zebra"), strings.Index(got, "alpha"), strings.Index(got, "mango")
	mustIf(t, iz < 0 || ia < 0 || im < 0 || !(iz < ia && ia < im), "attr order wrong in %q", got)
}

func TestConsoleSinkQuotesValuesWithSpaces(t *testing.T) {
	var buf bytes.Buffer
	mustNoErr(t, sinkFor(&buf, false).Write([]byte(`{"time":"2026-06-17T14:32:07.412Z","level":"ERROR","msg":"http.panic","stack":"goroutine 1 [running]:\nmain.x"}`)))
	got := buf.String()
	mustIf(t, !strings.Contains(got, `stack="goroutine 1 [running]:\nmain.x"`) || strings.Count(got, "\n") != 1, "got %q", got)
}

func TestConsoleSinkBareSimpleValues(t *testing.T) {
	var buf bytes.Buffer
	mustNoErr(t, sinkFor(&buf, false).Write([]byte(`{"time":"2026-06-17T14:32:07.412Z","level":"INFO","msg":"m","status":200,"ok":true,"name":"alice"}`)))
	for _, want := range []string{"status=200", "ok=true", "name=alice"} {
		mustIf(t, !strings.Contains(buf.String(), want), "missing %q in %q", want, buf.String())
	}
}

func TestConsoleSinkMalformedJSONFallsBack(t *testing.T) {
	var buf bytes.Buffer
	mustNoErr(t, sinkFor(&buf, false).Write([]byte("not json at all")))
	mustIf(t, buf.String() != "not json at all\n", "got %q", buf.String())
}

func TestConsoleSinkWriteAfterClose(t *testing.T) {
	var buf bytes.Buffer
	s := sinkFor(&buf, false)
	mustNoErr(t, s.Close())
	mustIf(t, s.Write([]byte(`{"level":"INFO","msg":"x"}`)) != ErrSinkClosed, "Write after Close want ErrSinkClosed")
}

func TestConsoleSinkOneLinePerEntry(t *testing.T) {
	var buf bytes.Buffer
	s := sinkFor(&buf, false)
	for range 3 {
		mustNoErr(t, s.Write([]byte(`{"time":"2026-06-17T14:32:07.412Z","level":"INFO","msg":"m","i":0}`)))
	}
	mustIf(t, strings.Count(buf.String(), "\n") != 3, "newlines = %d, want 3", strings.Count(buf.String(), "\n"))
}

func TestShouldColorRespectsNoColorEnv(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	mustIf(t, shouldColor(os.Stderr), "shouldColor=true with NO_COLOR=1")
	t.Setenv("NO_COLOR", "")
	if shouldColor(os.Stderr) {
		if termIsTTY() {
			t.Skip("stderr is a TTY")
		}
		t.Fatal("shouldColor=true under non-TTY")
	}
}

func TestEscapersPinPreMergeOutputs(t *testing.T) {
	var (
		bs   = "\x5c"
		dq   = "\x22"
		fffd = string([]rune{0xfffd})
		c1   = string([]rune{0x80, 0x85, 0x9b, 0x9f})
		bidi = string([]rune{0x200e, 0x202e, 0x2066, 0x2069, 0x2060, 0xfeff})
		flag = "\U0001f3f4\U000e0067\U000e0062\U000e0077\U000e006c\U000e0073\U000e007f"
		mix  = "q=" + dq + "x" + dq + bs + "n" + bs + bs + " " + string([]rune{0x202e}) + " \x9b"
	)
	u := func(hex string) string { return bs + "u" + hex }
	escFlag := "\U0001f3f4" + u("e0067") + u("e0062") + u("e0077") + u("e006c") + u("e0073") + u("e007f")
	for _, tc := range []struct{ name, in, wantPlain, wantQuoted string }{
		{"plain", "hello", "hello", dq + "hello" + dq},
		{"spaces", "two words", "two words", dq + "two words" + dq},
		{"equals", "key=value", "key=value", dq + "key=value" + dq},
		{"quotes", "say " + dq + "hi" + dq, "say " + dq + "hi" + dq, dq + "say " + bs + dq + "hi" + bs + dq + dq},
		{"backslash", "a" + bs + "b", "a" + bs + "b", dq + "a" + bs + bs + "b" + dq},
		{"short escapes", "a b\x0ac\x0dd\x09e", "a b" + bs + "nc" + bs + "rd" + bs + "te", dq + "a b" + bs + "nc" + bs + "rd" + bs + "te" + dq},
		{"c0", "\x00\x01\x02\x1b\x1f", u("0000") + u("0001") + u("0002") + u("001b") + u("001f"), dq + u("0000") + u("0001") + u("0002") + u("001b") + u("001f") + dq},
		{"del", "\x7f", u("007f"), dq + u("007f") + dq},
		{"c1 controls", c1, u("0080") + u("0085") + u("009b") + u("009f"), dq + u("0080") + u("0085") + u("009b") + u("009f") + dq},
		{"bidi and zero width", bidi, u("200e") + u("202e") + u("2066") + u("2069") + u("2060") + u("feff"), dq + u("200e") + u("202e") + u("2066") + u("2069") + u("2060") + u("feff") + dq},
		{"invalid utf8", "bad\xff\xfe bytes\x80", "bad\xff\xfe bytes\x80", dq + "bad" + fffd + fffd + " bytes" + fffd + dq},
		{"subdivision flag", flag, flag, dq + escFlag + dq},
		{"subdivision flag and tab", flag + "\t", escFlag + bs + "t", dq + escFlag + bs + "t" + dq},
		{"mixed", mix, "q=" + dq + "x" + dq + bs + "n" + bs + bs + " " + u("202e") + " " + fffd, dq + "q=" + bs + dq + "x" + bs + dq + bs + bs + "n" + bs + bs + bs + bs + " " + u("202e") + " " + fffd + dq},
	} {
		mustLogIf(t, escapeUnsafe(tc.in) != tc.wantPlain, "%s: escapeUnsafe = %q, want %q", tc.name, escapeUnsafe(tc.in), tc.wantPlain)
		mustLogIf(t, quoteTerminalSafe(tc.in) != tc.wantQuoted, "%s: quoteTerminalSafe = %q, want %q", tc.name, quoteTerminalSafe(tc.in), tc.wantQuoted)
	}
}

func TestConsoleColorsThroughTheDevLoopsPipe(t *testing.T) {
	if termIsTTY() {
		t.Skip("stderr is a terminal here")
	}
	t.Setenv("NO_COLOR", "")
	t.Setenv("GOFASTR_ENV", "")
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv(devmode.TerminalEnv, "1")
	mustLogIf(t, !shouldColor(os.Stderr), "stderr should color under dev terminal hint")
	mustLogIf(t, shouldColor(os.Stdout), "hint is stderr only")
	t.Setenv("NO_COLOR", "1")
	mustLogIf(t, shouldColor(os.Stderr), "NO_COLOR must win over hint")
	t.Setenv("NO_COLOR", "")
	t.Setenv("GOFASTR_DEV", "")
	mustLogIf(t, shouldColor(os.Stderr), "hint applies only under gofastr dev")
}

func TestInitConsoleOnAttachesSink(t *testing.T) {
	_, p := newConsoleApp(t, Config{Sinks: []Sink{discardSink{}}, Console: ConsoleOn, DisableLifecycleEvents: true})
	mustIf(t, !hasConsoleSink(p), "ConsoleOn: no *consoleSink attached")
}

func TestInitConsoleOffSkipsSink(t *testing.T) {
	_, p := newConsoleApp(t, Config{Sinks: []Sink{discardSink{}}, Console: ConsoleOff, DisableLifecycleEvents: true})
	mustIf(t, hasConsoleSink(p), "ConsoleOff: *consoleSink attached")
}

func TestInitConsoleAutoRespectsNoColor(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	_, p := newConsoleApp(t, Config{Sinks: []Sink{discardSink{}}, DisableLifecycleEvents: true})
	mustIf(t, hasConsoleSink(p), "ConsoleAuto + NO_COLOR attached *consoleSink")
}

func TestConsoleSinkNeutralizesMsgKeyAndFallback(t *testing.T) {
	const csi, rlo = "\u009b", "\u202e"
	for name, entry := range map[string]string{
		"msg":       `{"time":"2026-06-17T14:32:07.412Z","level":"INFO","msg":"login ` + csi + `31m` + rlo + `x"}`,
		"key":       `{"time":"2026-06-17T14:32:07.412Z","level":"INFO","msg":"m","k` + csi + rlo + `":"v"}`,
		"time":      `{"time":"bad` + csi + rlo + `","level":"INFO","msg":"m"}`,
		"level":     `{"time":"2026-06-17T14:32:07.412Z","level":"IN` + csi + rlo + `","msg":"m"}`,
		"malformed": `not json ` + csi + rlo + "\x1b[2J",
	} {
		t.Run(name, func(t *testing.T) {
			var buf bytes.Buffer
			mustNoErr(t, sinkFor(&buf, false).Write([]byte(entry)))
			out := strings.TrimSuffix(buf.String(), "\n")
			mustLogIf(t, textsafe.ContainsUnsafe(out), "console line carries live unsafe rune: %q", out)
		})
	}
}

func TestConsoleSinkMsgReadsAsText(t *testing.T) {
	var buf bytes.Buffer
	mustNoErr(t, sinkFor(&buf, false).Write([]byte(`{"level":"INFO","msg":"said \"hi\""}`)))
	mustLogIf(t, !strings.Contains(buf.String(), `said "hi"`), "msg rendered as JSON text: %q", buf.String())
}

type nestedValuer string

func (v nestedValuer) LogValue() slog.Value { return slog.GroupValue(slog.String("inner", string(v))) }

func TestConsoleSinkEscapesNestedValues(t *testing.T) {
	const bad = "a\x00\x1b[31m\n\x7f\u0085\u009b2J\u200b\u202e\u2028\U000e0041z"
	for name, args := range map[string][]any{
		"group value":     {slog.Group("req", "ua", bad)},
		"group key":       {slog.Group("req", bad, "v")},
		"error in group":  {slog.Group("req", "err", errors.New(bad))},
		"valuer in group": {slog.Group("req", "who", nestedValuer(bad))},
		"slice":           {"tags", []string{"ok", bad}},
		"map value":       {"hdr", map[string]string{"k": bad}},
		"map key":         {"hdr", map[string]string{bad: "v"}},
	} {
		t.Run(name, func(t *testing.T) {
			line := consoleLine(t, args...)
			mustLogIf(t, textsafe.ContainsUnsafe(line), "unsafe rune in %q", line)
			mustLogIf(t, !strings.Contains(line, `\u009b`) || !strings.Contains(line, `\u202e`), "lost escaped runes: %q", line)
		})
	}
}

func TestConsoleSinkReplacesRawC1Bytes(t *testing.T) {
	mustLogIf(t, strings.Contains(consoleLine(t, "raw", json.RawMessage("[\"\x9b2J\"]")), "\x9b"), "json.RawMessage put raw C1 byte on console")
	var buf bytes.Buffer
	mustNoErr(t, sinkFor(&buf, false).Write([]byte("not json \x9b2J")))
	mustLogIf(t, strings.Contains(buf.String(), "\x9b"), "malformed entry put raw C1 byte on console")
}

func TestConsoleSinkKeepsNestedTextAsIs(t *testing.T) {
	const flag = "\U0001f3f4\U000e0067\U000e0062\U000e0077\U000e006c\U000e0073\U000e007f"
	line := consoleLine(t, slog.Group("g", "s", `say "hé" \ 日本 `+flag, "n", 7), "l", []any{1.5, true, nil})
	want := `g={"s":"say \"hé\" \\ 日本 ` + flag + `","n":7} l=[1.5,true,null]`
	mustLogIf(t, !strings.HasSuffix(line, want), "console line = %q, want suffix %q", line, want)
}

func TestConsoleMalformedEntryIsEscaped(t *testing.T) {
	var buf bytes.Buffer
	mustNoErr(t, sinkFor(&buf, false).Write([]byte("not json \x1b[2J\u202e")))
	mustIf(t, strings.ContainsAny(buf.String(), "\x1b\u202e"), "malformed entry reached terminal raw: %q", buf.String())
}

func TestRingSinkAppendsUnderCap(t *testing.T) {
	r := NewRingSink(3)
	for i := byte('A'); i <= byte('C'); i++ {
		mustNoErr(t, r.Write([]byte{i}))
	}
	got := r.Snapshot()
	mustIf(t, len(got) != 3, "len = %d, want 3", len(got))
	for i, want := range []byte{'A', 'B', 'C'} {
		mustLogIf(t, got[i][0] != want, "got[%d]=%q want %q", i, got[i], want)
	}
}

func TestRingSinkWrapsAtCap(t *testing.T) {
	r := NewRingSink(3)
	for i := byte('A'); i <= byte('E'); i++ {
		_ = r.Write([]byte{i})
	}
	got := r.Snapshot()
	mustIf(t, len(got) != 3, "len = %d, want 3", len(got))
	for i, want := range []byte{'C', 'D', 'E'} {
		mustLogIf(t, got[i][0] != want, "got[%d]=%q want %q", i, got[i], want)
	}
}

func TestRingSinkWriteAfterClose(t *testing.T) {
	r := NewRingSink(2)
	mustNoErr(t, r.Close())
	mustIf(t, r.Write([]byte("x")) != ErrSinkClosed, "Write after Close want ErrSinkClosed")
	mustNoErr(t, r.Close())
}

func TestRingSinkSnapshotDecoded(t *testing.T) {
	r := NewRingSink(4)
	for _, s := range []string{`{"msg":"a","level":"INFO"}`, `{"msg":"b","level":"ERROR"}`, `not json`, `{"msg":"c","level":"INFO"}`} {
		_ = r.Write([]byte(s))
	}
	got := r.SnapshotDecoded()
	mustIf(t, len(got) != 3, "len = %d, want 3", len(got))
	mustLogIf(t, got[0]["msg"] != "a" || got[2]["msg"] != "c", "out of order: %v", got)
}

func TestLogToolsKeepBigIntegers(t *testing.T) {
	_, p := newLogMCPApp(t)
	p.logger.Info("big.entry", "user_id", int64(9007199254740993))
	res, err := p.toolRecent(context.Background(), map[string]any{})
	mustNoErr(t, err)
	b, err := json.Marshal(res)
	mustNoErr(t, err)
	mustLogIf(t, !strings.Contains(string(b), `"user_id":9007199254740993`), "log_recent = %s", b)

	path := filepath.Join(t.TempDir(), "app.log")
	mustNoErr(t, os.WriteFile(path, []byte(`{"msg":"big.entry","user_id":9007199254740993,"status":200}`+"\n"), 0o600))
	entries, _, err := tailFile(t.Context(), path, 10, 1<<20, keepAll)
	mustIf(t, err != nil || len(entries) != 1, "tailFile = %v, %v", entries, err)
	b, _ = json.Marshal(entries[0])
	mustLogIf(t, !strings.Contains(string(b), `"user_id":9007199254740993`), "tailed entry = %s", b)
	mustLogIf(t, entries[0]["status"] != float64(200), "status = %T %v", entries[0]["status"], entries[0]["status"])
}

func TestDecodedEntryKeepsTheRecordsOwnFields(t *testing.T) {
	for _, addSource := range []bool{false, true} {
		ring := NewRingSink(4)
		logger := slog.New(slog.NewJSONHandler(sinkWriter{ring}, &slog.HandlerOptions{AddSource: addSource}))
		logger.Info("booked", "time", "tomorrow", "level", 3, "msg", map[string]any{"a": 1}, "source", "phone", "room", "b")
		logger.WithGroup("order").Warn("late", "time", "noon")
		got := ring.SnapshotDecoded()
		mustIf(t, len(got) != 2, "AddSource %v: %d entries, want 2", addSource, len(got))
		_, err := time.Parse(time.RFC3339, fmt.Sprint(got[0]["time"]))
		mustLogIf(t, err != nil || got[0]["level"] != "INFO" || got[0]["msg"] != "booked", "AddSource %v: %v", addSource, got[0])
		srcKey := "source"
		if addSource {
			srcKey = "attr.source"
		}
		bad := got[0]["attr.time"] != "tomorrow" || fmt.Sprint(got[0]["attr.level"]) != "3" || got[0]["attr.msg"] == nil || got[0][srcKey] != "phone" || got[0]["room"] != "b"
		mustLogIf(t, bad, "AddSource %v: attr lost: %v", addSource, got[0])
		_, renamed := got[1]["attr.time"]
		mustLogIf(t, renamed || got[1]["msg"] != "late", "AddSource %v: grouped attr renamed: %v", addSource, got[1])
	}
}

func TestDecodedEntryLosesNoAttribute(t *testing.T) {
	const line = `{"time":"T","level":"INFO","msg":"same","msg":"same","level":9007199254740993,"attr.time":"explicit","time":"mine"}`
	got := decodeLogEntry([]byte(line))
	want := map[string]string{"time": "T", "level": "INFO", "msg": "same", "attr.msg": "same", "attr.level": "9007199254740993", "attr.time": "explicit", "attr.attr.time": "mine"}
	for name, val := range want {
		mustLogIf(t, fmt.Sprint(got[name]) != val, "%s = %v, want %s", name, got[name], val)
	}
	mustLogIf(t, len(got) != len(want), "decoded %v", got)
	for _, bad := range []string{`{"msg":"a",}`, `{"msg":"a"} {}`, `{"time":"T","msg":"cut`, `null`, `[]`, `"msg"`} {
		mustLogIf(t, decodeLogEntry([]byte(bad)) != nil, "%s decoded non-nil", bad)
	}
	noMsg := decodeLogEntry([]byte(` { "time" : "T" , "time" : "mine" , "user" : 1 } `))
	mustLogIf(t, noMsg["time"] != "T" || noMsg["attr.time"] != "mine" || len(noMsg) != 3, "noMsg = %v", noMsg)
}

func TestRingSinkOnlyWithMCP(t *testing.T) {
	for _, mcp := range []bool{false, true} {
		p := New(Config{Sinks: []Sink{discardSink{}}, Console: ConsoleOff, EnableMCP: mcp})
		sinks, err := p.buildSinks(framework.NewApp(), p.cfg)
		mustNoErr(t, err)
		mustLogIf(t, (p.ring != nil) != mcp || len(sinks) != map[bool]int{false: 1, true: 2}[mcp], "EnableMCP=%v ring=%v sinks=%d", mcp, p.ring != nil, len(sinks))
	}
}

func TestReadLineCappedAppliesLimitAtEOF(t *testing.T) {
	for _, term := range []string{"", "\n"} {
		for _, size := range []int{5, 6} {
			line, over, err := readLineCapped(bufio.NewReader(strings.NewReader(strings.Repeat("x", size)+term)), 5)
			mustIf(t, err != nil && !errors.Is(err, io.EOF), "err = %v", err)
			mustLogIf(t, (line == nil) != (size > 5) || over != (size > 5), "size=%d term=%q line=%q over=%v", size, term, line, over)
		}
	}
}

func TestTailFileSkipsOverlongLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.log")
	content := `{"msg":"before"}` + "\n" + `{"msg":"huge","blob":"` + strings.Repeat("x", 2<<20) + `"}` + "\n" + `{"msg":"after1"}` + "\n" + `{"msg":"after2"}` + "\n"
	mustNoErr(t, os.WriteFile(path, []byte(content), 0o600))
	entries, _, err := tailFileWithWindow(t.Context(), path, 10, int64(len(content)), keepAll)
	mustNoErr(t, err)
	var msgs []string
	for _, e := range entries {
		m, _ := e["msg"].(string)
		msgs = append(msgs, m)
	}
	mustLogIf(t, strings.Join(msgs, ",") != "before,after1,after2", "entries = %q", strings.Join(msgs, ","))
}

func TestTailFileStopsWhenTheCallerIsGone(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for name, content := range map[string]string{
		"whole line":          `{"msg":"a"}` + "\n",
		"one unfinished line": strings.Repeat("x", 3<<20),
	} {
		path := filepath.Join(t.TempDir(), "server.log")
		mustNoErr(t, os.WriteFile(path, []byte(content), 0o600))
		_, _, err := tailFile(ctx, path, 1, 2<<20, keepAll)
		mustLogIf(t, !errors.Is(err, context.Canceled), "%s: err = %v", name, err)
	}
}

func TestTailFileNamesALongLineAtTheEnd(t *testing.T) {
	for name, tc := range map[string]struct {
		last string
		want bool
	}{
		"long and unfinished": {strings.Repeat("x", 2<<20), true},
		"long and finished":   {strings.Repeat("x", 2<<20) + "\n", true},
		"short, unfinished":   {`{"msg":"b"}`, false},
		"no last line":        {"", false},
	} {
		path := filepath.Join(t.TempDir(), "server.log")
		mustNoErr(t, os.WriteFile(path, []byte(`{"msg":"a"}`+"\n"+tc.last), 0o600))
		_, left, err := tailFile(t.Context(), path, 10, 4<<20, keepAll)
		mustLogIf(t, err != nil || left.overlong != tc.want, "%s: left=%+v err=%v", name, left, err)
	}
}

func TestTailWindowStartsAtCompleteLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log.jsonl")
	const first, last = "{\"id\":1}\n", "{\"id\":2}\n"
	mustNoErr(t, os.WriteFile(path, []byte(first+last), 0o600))
	got, _, err := tailFileWithWindow(t.Context(), path, 1, int64(len(last)), keepAll)
	mustIf(t, err != nil || len(got) != 1, "tail = %v, %v", got, err)
}

func TestReadLineCappedRejectsOverlongUnterminatedLine(t *testing.T) {
	line, _, err := readLineCapped(bufio.NewReader(strings.NewReader("12345")), 4)
	mustIf(t, line != nil || !errors.Is(err, io.EOF), "line=%q err=%v", line, err)
}

func TestDecodedLogsSkipNullEntries(t *testing.T) {
	const data = "null\n{\"id\":1}\n"
	path := filepath.Join(t.TempDir(), "log.jsonl")
	mustNoErr(t, os.WriteFile(path, []byte(data), 0o600))
	got, _, err := tailFile(t.Context(), path, 2, 1<<20, keepAll)
	mustLogIf(t, err != nil || len(got) != 1 || got[0] == nil, "tail = %v, %v", got, err)
	ring := NewRingSink(2)
	for _, line := range strings.Split(strings.TrimSpace(data), "\n") {
		mustNoErr(t, ring.Write([]byte(line)))
	}
	snap := ring.SnapshotDecoded()
	mustIf(t, len(snap) != 1 || snap[0] == nil, "snapshot = %v", snap)
}

func TestDefaultFileSinkDeployShape(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	ephemeral := deploy.Shape{Replicas: 1, Disk: deploy.Ephemeral}
	shared := deploy.Shape{Replicas: 2, Disk: deploy.Shared}

	_, fileOnly := newConsoleApp(t, Config{Console: ConsoleOff})
	got := fileOnly.CheckDeployShape(ephemeral)
	mustIf(t, len(got) != 1 || got[0].Refuse, "fileOnly ephemeral: %+v", got)
	mustIf(t, len(fileOnly.CheckDeployShape(deploy.Shape{Replicas: 1, Disk: deploy.Persistent})) != 0, "fileOnly persistent")

	_, withConsole := newConsoleApp(t, Config{Console: ConsoleOn})
	mustIf(t, len(withConsole.CheckDeployShape(ephemeral)) != 0, "console on ephemeral")
	got = withConsole.CheckDeployShape(shared)
	mustIf(t, len(got) != 1 || got[0].Refuse, "shared disk: %+v", got)
	mustIf(t, len(withConsole.CheckDeployShape(deploy.Shape{Replicas: 2, Disk: deploy.Persistent})) != 0, "persistent replicas")

	_, ownSink := newConsoleApp(t, Config{Sinks: []Sink{discardSink{}}, Console: ConsoleOff})
	for _, shape := range []deploy.Shape{ephemeral, shared} {
		mustIf(t, len(ownSink.CheckDeployShape(shape)) != 0, "own sink on %v", shape)
	}
}
