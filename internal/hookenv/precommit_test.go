package hookenv

import (
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
)

// Stop the real hook at its first Go command. A success message or a
// commented-out build must not satisfy the check.
//
//gofastr:test-reads /.githooks/pre-commit
func TestPreCommitBuildSkipsVCSStamp(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the hooks run under sh")
	}
	const hook = "../../.githooks/pre-commit"
	body, err := os.ReadFile(hook)
	if err != nil {
		t.Fatal(err)
	}
	const probe = "go() { echo \"$*\"; exit 0; }\n"
	out, err := exec.Command("sh", "-c", probe+string(body), hook).CombinedOutput()
	if err != nil {
		t.Fatalf("pre-commit: %v\n%s", err, out)
	}
	if got := strings.TrimSpace(string(out)); got != "build -buildvcs=false ./..." {
		t.Fatalf("pre-commit ran go %s, want the full build without VCS stamping", got)
	}
}
