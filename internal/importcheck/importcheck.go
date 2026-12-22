// Package importcheck is the body of the TestPrimitiveImports that
// cmd/primitives generates into each package under an imports rule.
package importcheck

import (
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"testing"
)

// Ban is one package the package under test must not link.
type Ban struct {
	Deny      string
	Primitive string
	Why       string
	Instead   string
}

// Run fails t for every banned package in the dependency closure of the
// package whose test called it.
func Run(t *testing.T, bans ...Ban) {
	t.Helper()
	// -tags= drops the tags GOFLAGS sets: a ban is about the default build.
	out, err := exec.Command("go", "list", "-tags=", "-deps", ".").Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			t.Fatalf("go list -deps: %v\n%s", err, exit.Stderr)
		}
		t.Fatalf("go list -deps: %v", err)
	}
	deps, err := dependencies(out)
	if err != nil {
		t.Fatal(err)
	}
	for _, ban := range bans {
		if deps[ban.Deny] {
			t.Error(ban.message())
		}
	}
}

func dependencies(out []byte) (map[string]bool, error) {
	deps := map[string]bool{}
	for line := range strings.SplitSeq(string(out), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			deps[line] = true
		}
	}
	if len(deps) == 0 {
		return nil, fmt.Errorf("go list -deps named no dependency: the check would pass on anything\n%s", out)
	}
	return deps, nil
}

func (ban Ban) message() string {
	return fmt.Sprintf("this package links %s, which primitive %s forbids.\nWhy: %s\nInstead: %s", ban.Deny, ban.Primitive, ban.Why, ban.Instead)
}
