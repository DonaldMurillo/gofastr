// Package reexectest re-execs the test binary for tests that pin
// process-level panic isolation, and triages the child's outcome.
package reexectest

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// RunChild re-execs the test binary running only testName with childEnv=1.
// A clean pass reports nothing; exit 10 or more fails t as a broken child
// contract; any other failure reports finding; a pass whose output holds a
// panic reports tag.
func RunChild(t *testing.T, testName, childEnv, tag, finding string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run", "^"+testName+"$", "-test.count=1")
	cmd.Env = append(os.Environ(), childEnv+"=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() >= 10 {
			t.Fatalf("child scenario contract broken (%s, exit %d):\n%s", testName, exitErr.ExitCode(), out)
		}
		t.Errorf("SECURITY: %s: %v\n--- child output ---\n%s", finding, err, out)
		return
	}
	if strings.Contains(string(out), "panic:") {
		t.Errorf("SECURITY: %s child survived but reported a panic:\n%s", tag, out)
	}
}
