package importcheck

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/treetest"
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

// A developer's GOFLAGS tag may link what the default build leaves out.
func TestRunIgnoresTheTagsInGoflags(t *testing.T) {
	root := t.TempDir()
	treetest.Write(t, root, map[string]string{
		"go.mod":  "module example.com/tagged\n\ngo 1.22\n",
		"a.go":    "package tagged\n\nimport _ \"os/exec\"\n",
		"mine.go": "//go:build mine\n\npackage tagged\n\nimport _ \"net/http\"\n",
	})
	cmd := exec.Command(os.Args[0], "-test.run=^TestRunBanHarness$", "-test.count=1")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "IMPORTCHECK_DENY=net/http", "GOFLAGS=-tags=mine")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("a ban failed on a package only the tag links: %v\n%s", err, out)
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
