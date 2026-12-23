//gofastr:test-reads /scripts/dev-watch.sh

package devcmd

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/treetest"
)

// fakeGo stands in for go: it logs each build and "builds" a program
// that waits to be stopped.
const fakeGo = `#!/bin/sh
case $1 in
env) printf '%s\n' "$GOFLAGS" ;;
build)
	echo "$3" >> "$BUILDS"
	while [ "$1" != -o ]; do shift; done
	printf '#!/bin/sh\necho "$PORT" > "$BUILDS.port"\nexec sleep 60\n' > "$2"
	chmod +x "$2" ;;
esac
`

type devWatch struct {
	t           *testing.T
	root, build string
}

// startDevWatch runs a copy of scripts/dev-watch.sh over a tree of its own.
func startDevWatch(t *testing.T, goflags string, env ...string) devWatch {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("dev-watch.sh is a bash script for macOS and Linux")
	}
	script, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "scripts", "dev-watch.sh"))
	if err != nil {
		t.Fatal(err)
	}
	w := devWatch{t: t, root: t.TempDir(), build: filepath.Join(t.TempDir(), "builds")}
	name := "dev-watch-test-" + filepath.Base(filepath.Dir(w.root)) + filepath.Base(w.root)
	treetest.Write(t, w.root, map[string]string{
		"scripts/dev-watch.sh": string(script),
		"bin/go":               fakeGo,
		name + "/main.go":      "package main\n",
	})
	if err := os.Chmod(filepath.Join(w.root, "bin", "go"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.Remove("/tmp/" + name + "-live")
		_ = os.Remove("/tmp/" + name + "-live.log")
	})
	cmd := exec.Command("bash", filepath.Join(w.root, "scripts", "dev-watch.sh"))
	cmd.Env = append(os.Environ(), "PATH="+filepath.Join(w.root, "bin")+":"+os.Getenv("PATH"),
		"TARGET="+name, "GOFLAGS="+goflags, "BUILDS="+w.build)
	cmd.Env = append(cmd.Env, env...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		_ = cmd.Wait()
	})
	return w
}

// builds waits until the script ran n builds, and returns the -tags value of each.
func (w devWatch) builds(n int) []string { return w.lines(w.build, n) }

func (w devWatch) lines(file string, n int) []string {
	w.t.Helper()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		log, _ := os.ReadFile(file)
		if lines := strings.Fields(string(log)); len(lines) >= n {
			return lines
		}
		if time.Now().After(deadline) {
			w.t.Fatalf("%s has fewer than %d lines: %s", filepath.Base(file), n, log)
		}
	}
}

func TestDevWatchScriptKeepsTheTagsInGoflags(t *testing.T) {
	for goflags, want := range goflagsTags {
		t.Run(goflags, func(t *testing.T) {
			t.Parallel()
			if got := "-tags=" + startDevWatch(t, goflags).builds(1)[0]; got != want {
				t.Errorf("GOFLAGS=%s: %s, want %s", goflags, got, want)
			}
		})
	}
}

// The framework turns livereload and the dev MCP tools off on an address
// other than localhost, so only a PORT that names a host leaves it.
func TestDevWatchScriptListensOnLocalhost(t *testing.T) {
	for port, want := range map[string]string{"8391": "localhost:8391", "0.0.0.0:8391": "0.0.0.0:8391"} {
		w := startDevWatch(t, "", "PORT="+port)
		if got := w.lines(w.build+".port", 1)[0]; got != want {
			t.Errorf("PORT=%s: the app got %s, want %s", port, got, want)
		}
	}
}

// GNU and BSD stat take different flags. With the wrong ones the script
// reads the disk's free space, and restarts the app at any write to it.
func TestDevWatchScriptRebuildsOnlyForAWatchedFile(t *testing.T) {
	w := startDevWatch(t, "")
	w.builds(1)
	if err := os.WriteFile(filepath.Join(w.root, "unwatched"), make([]byte, 32<<20), 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2500 * time.Millisecond) // the script looks once a second
	if n := len(w.builds(1)); n != 1 {
		t.Fatalf("%d builds after a write to a file it does not watch, want 1", n)
	}
	main, err := filepath.Glob(filepath.Join(w.root, "*", "main.go"))
	if err != nil || len(main) != 1 {
		t.Fatalf("main.go: %v, %v", main, err)
	}
	saved := time.Now().Add(time.Minute)
	if err := os.Chtimes(main[0], saved, saved); err != nil {
		t.Fatal(err)
	}
	w.builds(2)
}
