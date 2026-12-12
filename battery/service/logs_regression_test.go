package service

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

type logErrorWriter struct{ err error }

func (w logErrorWriter) Write([]byte) (int, error) { return 0, w.err }

func TestTailFilePropagatesOutputError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "service.log")
	if err := os.WriteFile(path, []byte("service ready\n"), 0600); err != nil {
		t.Fatal(err)
	}
	want := errors.New("output unavailable")
	if err := tailFile(logErrorWriter{want}, path, 10, false); !errors.Is(err, want) {
		t.Fatalf("tailFile error = %v, want %v", err, want)
	}
}

func TestTailFilePreservesTrailingBlankLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "service.log")
	if err := os.WriteFile(path, []byte("service ready\n\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := tailFile(&out, path, 1, false); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != "\n" {
		t.Fatalf("last line = %q, want a blank line", got)
	}
}

func TestServiceLogsZeroLines(t *testing.T) {
	for _, goos := range []string{"darwin", "windows"} {
		b, _, out := testBattery(t, goos, Config{})
		inst, err := b.layoutFor(false)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(inst.logDir(), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(inst.logPath(), []byte("old\nnew\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		check := func(n, want string) {
			t.Helper()
			out.Reset()
			if err := b.Run(t.Context(), []string{"service", "logs", "-n", n}, nil); err != nil {
				t.Fatal(err)
			}
			if got := out.String(); got != want {
				t.Errorf("%s logs -n %s printed %q, want %q", goos, n, got, want)
			}
		}
		check("1", "new\n")
		check("0", "")
	}
}

func TestTrimLogReportsStatFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log")
	if err := os.Symlink(path, path); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}
	if err := trimLog(path); err == nil {
		t.Fatal("trimLog returned success for an unreadable path")
	}
}
