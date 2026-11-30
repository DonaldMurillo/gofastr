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
		failed := err != nil && strings.Contains(string(out), "primitive demo forbids") &&
			strings.Contains(string(out), "Why: a test") && strings.Contains(string(out), "Instead: nothing")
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

func TestRunFailsWhenGoListNamesNoDependency(t *testing.T) {
	for _, out := range []string{"", "\n", " \n\n"} {
		if _, err := dependencies([]byte(out)); err == nil {
			t.Errorf("dependencies(%q) passed with no dependency named", out)
		}
	}
	deps, err := dependencies([]byte("fmt\nos/exec\n"))
	if err != nil || !deps["os/exec"] || !deps["fmt"] || len(deps) != 2 {
		t.Fatalf("dependencies = %v, %v", deps, err)
	}
}
