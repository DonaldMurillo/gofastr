package importcheck

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestRunFailsOnABannedDependency(t *testing.T) {
	for deny, wantFail := range map[string]bool{"os/exec": true, "net/http": false} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestRunBanHarness$", "-test.count=1")
		cmd.Env = append(os.Environ(), "IMPORTCHECK_DENY="+deny)
		out, err := cmd.CombinedOutput()
		failed := err != nil && strings.Contains(string(out), "primitive demo forbids")
		if failed != wantFail {
			t.Errorf("ban on %s: failed = %v, want %v\n%s", deny, failed, wantFail, out)
		}
	}
}

func TestRunBanHarness(t *testing.T) {
	deny := os.Getenv("IMPORTCHECK_DENY")
	if deny == "" {
		t.Skip("run by TestRunFailsOnABannedDependency")
	}
	Run(t, Ban{Deny: deny, Primitive: "demo", Why: "a test", Instead: "nothing"})
}
