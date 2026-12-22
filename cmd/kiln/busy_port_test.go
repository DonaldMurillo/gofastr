package main

import (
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

// startKiln runs kiln with args until it exits, and returns what it logged.
func startKiln(t *testing.T, bin, stdin string, args ...string) (string, error) {
	t.Helper()
	var stderr strings.Builder
	cmd := exec.Command(bin, append(args, "--journal", ":memory:")...)
	cmd.Dir = t.TempDir()
	cmd.Env = append(os.Environ(), "HOME="+cmd.Dir, "USERPROFILE="+cmd.Dir)
	cmd.Stdin, cmd.Stderr = strings.NewReader(stdin), &stderr
	err := runWithin(cmd, 20*time.Second)
	return stderr.String(), err
}

// A Kiln whose port was taken said "Kiln runtime ready", logged the bind
// error after it and ran on with no server, and an agent it started got the
// address of whatever else held the port.
func TestBusyPortEndsTheRun(t *testing.T) {
	bin := buildKiln(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	for _, mode := range []string{"serve", "mcp", "acp"} {
		t.Run(mode, func(t *testing.T) {
			out, err := startKiln(t, bin, "", mode, "--addr", ln.Addr().String(), "--agent", "none")
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 {
				t.Errorf("run ended with %v, want exit 1", err)
			}
			if strings.Contains(out, "runtime ready") || !strings.Contains(out, "--addr") {
				t.Errorf("stderr should name --addr and not say runtime ready:\n%s", out)
			}
		})
	}
}

// With --no-http nothing of this Kiln listens on --addr, so an agent sent
// there drives another Kiln or none.
func TestNoHTTPStartsNoAgent(t *testing.T) {
	out, err := startKiln(t, buildKiln(t), "", "mcp", "--no-http", "--agent", "some-agent -p")
	if err != nil {
		t.Fatalf("run ended with %v\n%s", err, out)
	}
	if !strings.Contains(out, "some-agent -p not started") {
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
	addr, err := runHTTP(ctx, log.New(io.Discard, "", 0), "127.0.0.1:0", l)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Get("http://" + addr + "/kiln/world")
	if err != nil {
		t.Fatalf("nothing answers at %s: %v", addr, err)
	}
	resp.Body.Close()
}
