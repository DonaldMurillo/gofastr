//gofastr:test-reads /.githooks/pre-commit /.githooks/pre-push

package hookenv

import (
	"os"
	"strings"
	"testing"
)

// The hooks leave the slow checks to CI.
func TestHooksRunNoSuite(t *testing.T) {
	slow := []string{
		"go test", "go vet", "vettool", "cmd/affected", "test-all.sh",
		"coverage-floors.sh", "govulncheck", "go mod verify", "gofastr verify",
		"cmd/gofastr", "review3.py", "make ",
	}
	for _, name := range []string{"pre-commit", "pre-push"} {
		body, err := os.ReadFile("../../.githooks/" + name)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(body), "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "#") {
				continue
			}
			for _, s := range slow {
				if strings.Contains(line, s) {
					t.Errorf(".githooks/%s:%d runs %q, which tools.hookenv/slow-checks-belong-to-ci leaves out", name, i+1, s)
				}
			}
		}
	}
}
