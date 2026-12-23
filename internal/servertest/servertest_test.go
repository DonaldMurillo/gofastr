package servertest

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func child(mode, stopped string) *exec.Cmd {
	cmd := exec.Command(os.Args[0], "-test.run", "^TestServer$", "-test.count=1")
	cmd.Env = append(os.Environ(), "SERVERTEST_MODE="+mode, "SERVERTEST_STOPPED="+stopped)
	return cmd
}

func TestStartReadsTheAddressAndInterrupts(t *testing.T) {
	stopped := filepath.Join(t.TempDir(), "stopped")
	t.Run("server", func(t *testing.T) {
		if base, err := Start(t, child("serve", stopped)); err != nil || base != "http://127.0.0.1:1" {
			t.Errorf("Start = %q, %v; want the first address the server printed", base, err)
		}
	})
	if _, err := os.Stat(stopped); err != nil && runtime.GOOS != "windows" {
		t.Errorf("the server was not stopped by an interrupt: %v", err)
	}
}

func TestStartReturnsWhatAServerThatEndsPrinted(t *testing.T) {
	base, err := Start(t, child("end", ""))
	if err == nil || !strings.Contains(err.Error(), "the port is taken") {
		t.Errorf("Start = %q, %v; want what the server printed", base, err)
	}
}

func TestServer(t *testing.T) {
	switch os.Getenv("SERVERTEST_MODE") {
	case "":
		t.Skip("run by the tests of Start")
	case "end":
		fmt.Fprintln(os.Stderr, "the port is taken")
	case "serve":
		interrupted := make(chan os.Signal, 1)
		signal.Notify(interrupted, os.Interrupt)
		fmt.Println("  ✓ Server running at http://127.0.0.1:1")
		fmt.Println("Server running at http://127.0.0.1:2")
		<-interrupted
		if err := os.WriteFile(os.Getenv("SERVERTEST_STOPPED"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
