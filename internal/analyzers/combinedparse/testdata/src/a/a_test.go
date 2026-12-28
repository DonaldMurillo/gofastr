package a

import (
	"os/exec"
	"strings"
)

// A test may parse merged output: quiet.
func parseInTest() []string {
	out, _ := exec.Command("tool").CombinedOutput()
	return strings.Fields(string(out))
}
