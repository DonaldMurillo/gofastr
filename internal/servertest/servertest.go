// Package servertest starts a server program under test and finds out where
// it listens.
package servertest

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// Start starts srv and returns the base URL it prints after "Server running
// at" once it has bound its port, or an error with what it printed when it
// ends first. The server is stopped when the test ends, by an interrupt
// where there is one, and a failed test logs what it printed.
func Start(t testing.TB, srv *exec.Cmd) (string, error) {
	t.Helper()
	out, in := io.Pipe()
	srv.Stdout, srv.Stderr = in, in
	srv.WaitDelay = 5 * time.Second
	if err := srv.Start(); err != nil {
		return "", err
	}
	go func() { _ = in.CloseWithError(srv.Wait()) }()

	var printed strings.Builder
	serving, ended := make(chan string, 1), make(chan struct{})
	go func() {
		defer close(ended)
		read(io.TeeReader(out, &printed), serving)
	}()
	t.Cleanup(func() {
		stop(srv.Process, ended)
		if t.Failed() {
			t.Logf("the server printed:\n%s", printed.String())
		}
	})

	select {
	case base := <-serving:
		return base, nil
	case <-ended:
		return "", fmt.Errorf("the server ended before it served:\n%s", printed.String())
	case <-time.After(time.Minute):
		return "", errors.New("the server printed no address within a minute")
	}
}

// read sends the first address out prints to serving and reads to its end.
func read(out io.Reader, serving chan<- string) {
	lines := bufio.NewReader(out)
	for {
		line, err := lines.ReadString('\n')
		if err != nil {
			return
		}
		if _, base, ok := strings.Cut(line, "Server running at "); ok {
			serving <- strings.TrimSpace(base)
			break
		}
	}
	_, _ = io.Copy(io.Discard, lines)
}

func stop(server *os.Process, ended <-chan struct{}) {
	if server.Signal(os.Interrupt) == nil {
		select {
		case <-ended:
		case <-time.After(10 * time.Second):
		}
	}
	_ = server.Kill()
	<-ended
}
