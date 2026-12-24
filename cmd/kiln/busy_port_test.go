package main

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/kiln/journal"
	"github.com/DonaldMurillo/gofastr/kiln/live"
)

// kilnCmd is kiln with args in an empty directory, killed with the test.
func kilnCmd(t *testing.T, bin string, args ...string) (*exec.Cmd, *strings.Builder) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	var stderr strings.Builder
	cmd := exec.CommandContext(ctx, bin, append(args, "--journal", ":memory:")...)
	cmd.Dir = t.TempDir()
	cmd.Env = append(os.Environ(), "HOME="+cmd.Dir, "USERPROFILE="+cmd.Dir)
	cmd.Stderr = &stderr
	return cmd, &stderr
}

func busyAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	return ln.Addr().String()
}

// A serve whose port was taken said "Kiln runtime ready", logged the bind
// error after it and ran on with no server.
func TestBusyPortEndsServe(t *testing.T) {
	cmd, stderr := kilnCmd(t, buildKiln(t), "serve", "--addr", busyAddr(t), "--agent", "none")
	err := cmd.Run()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Errorf("run ended with %v, want exit 1", err)
	}
	if out := stderr.String(); strings.Contains(out, "runtime ready") || !strings.Contains(out, "--addr") {
		t.Errorf("stderr should name --addr and not say runtime ready:\n%s", out)
	}
}

// Two editors that each run kiln mcp on the default address both work: the
// second goes on over stdio. An agent it started would get the address of
// the Kiln that holds the port, so it starts none.
func TestBusyPortKeepsStdio(t *testing.T) {
	bin := buildKiln(t)
	for _, mode := range []string{"mcp", "acp"} {
		t.Run(mode, func(t *testing.T) {
			cmd, stderr := kilnCmd(t, bin, mode, "--addr", busyAddr(t), "--agent", "some-agent -p")
			answer, err := askInitialize(t, cmd)
			if err != nil || !strings.Contains(answer, `"result"`) {
				t.Errorf("answered %q and ended with %v, want a result and a clean end", answer, err)
			}
			out := stderr.String()
			if strings.Contains(out, "runtime ready") || !strings.Contains(out, "http:      off") ||
				!strings.Contains(out, "--addr") || !strings.Contains(out, "some-agent -p not started") {
				t.Errorf("stderr should say HTTP is off, name --addr and start no agent:\n%s", out)
			}
		})
	}
}

// kiln mcp goes on without HTTP when the port is taken, so a mistyped address
// was a log line that an editor hides.
func TestAddrThatNamesNoPortIsAUsageError(t *testing.T) {
	bin := buildKiln(t)
	for _, addr := range []string{"8765", "localhost", "127.0.0.1:abc", "127.0.0.1:99999", "127.0.0.1:", ":", ""} {
		for _, mode := range []string{"mcp", "serve"} {
			cmd, stderr := kilnCmd(t, bin, mode, "--addr="+addr)
			err := cmd.Run()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 2 || !strings.Contains(stderr.String(), "-addr") {
				t.Errorf("%s --addr=%q ended with %v, want exit 2 and the flag named:\n%s", mode, addr, err, stderr)
			}
		}
	}
}

// askInitialize runs cmd, sends it one initialize and returns the answer and
// how cmd ended once its stdin closed.
func askInitialize(t *testing.T, cmd *exec.Cmd) (string, error) {
	t.Helper()
	stdin, inErr := cmd.StdinPipe()
	stdout, outErr := cmd.StdoutPipe()
	if err := errors.Join(inErr, outErr, cmd.Start()); err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(stdin, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1,"capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`+"\n")
	answer, _ := bufio.NewReader(stdout).ReadString('\n')
	stdin.Close()
	return answer, cmd.Wait()
}

// With --no-http nothing of this Kiln listens on --addr, so an agent sent
// there drives another Kiln or none.
func TestNoHTTPStartsNoAgent(t *testing.T) {
	cmd, stderr := kilnCmd(t, buildKiln(t), "mcp", "--no-http", "--agent", "some-agent -p")
	if err := cmd.Run(); err != nil {
		t.Fatalf("run ended with %v\n%s", err, stderr)
	}
	if out := stderr.String(); !strings.Contains(out, "some-agent -p not started") {
		t.Fatalf("stderr does not say the agent was left out:\n%s", out)
	}
}

// The address the banner and an agent get is the one that was bound.
func TestRunHTTPNamesTheBoundPort(t *testing.T) {
	l, err := live.New(journal.NewMemory(), func() *framework.App { return framework.NewApp() })
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	opts := runOptions{addr: "127.0.0.1:0"}
	if on, err := startHTTP(ctx, log.New(io.Discard, "", 0), &opts, l, false); err != nil || !on {
		t.Fatalf("startHTTP = %v, %v", on, err)
	}
	resp, err := http.Get("http://" + opts.addr + "/kiln/world")
	if err != nil {
		t.Fatalf("nothing answers at %s: %v", opts.addr, err)
	}
	resp.Body.Close()
}
