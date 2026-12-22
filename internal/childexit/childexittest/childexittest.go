package childexittest

import (
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/procalive"
)

func WantRunning(t testing.TB, output string) {
	t.Helper()
	pid, err := strconv.Atoi(strings.TrimSpace(output))
	if err != nil {
		t.Fatalf("the output so far is missing: %q", output)
	}
	left, err := os.FindProcess(pid)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = left.Kill() })
	if !procalive.Alive(pid) {
		t.Errorf("the program left running, pid %d, is gone", pid)
	}
}
