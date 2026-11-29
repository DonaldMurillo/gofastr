package reexectest

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// Each child outcome reaches the parent as RunChild's doc says: a pass, a
// broken contract, an escaped panic, or a panic the child survived.
func TestRunChildTriage(t *testing.T) {
	if testing.Short() {
		t.Skip("re-execs the test binary twice per case")
	}
	for mode, want := range map[string]string{
		"survive":  "",
		"contract": "child scenario contract broken",
		"crash":    "SECURITY: the finding",
		"reported": "SECURITY: [tag] child survived but reported a panic",
	} {
		cmd := exec.Command(os.Args[0], "-test.run", "^TestRunChildHarness$", "-test.count=1")
		cmd.Env = append(os.Environ(), "REEXECTEST_HARNESS="+mode)
		out, err := cmd.CombinedOutput()
		if want == "" {
			if err != nil {
				t.Errorf("%s: the harness failed: %v\n%s", mode, err, out)
			}
			continue
		}
		if err == nil || !strings.Contains(string(out), want) {
			t.Errorf("%s: harness err = %v, want a failure saying %q:\n%s", mode, err, want, out)
		}
	}
}

func TestRunChildHarness(t *testing.T) {
	if os.Getenv("REEXECTEST_HARNESS") == "" {
		t.Skip("run by TestRunChildTriage")
	}
	RunChild(t, "TestRunChildScenario", "REEXECTEST_CHILD", "[tag]", "the finding")
}

func TestRunChildScenario(t *testing.T) {
	if os.Getenv("REEXECTEST_CHILD") == "" {
		t.Skip("run by TestRunChildHarness")
	}
	switch os.Getenv("REEXECTEST_HARNESS") {
	case "contract":
		os.Exit(11)
	case "crash":
		go func() { panic("boom") }()
		time.Sleep(5 * time.Second)
	case "reported":
		fmt.Println("panic: recovered boom")
	}
}
