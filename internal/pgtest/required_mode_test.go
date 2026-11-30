package pgtest

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// With no DSN, the canary fails under PGTEST_REQUIRED or GitHub Actions and skips otherwise.
func TestMissingPostgresFailsOnlyWhenRequired(t *testing.T) {
	for _, tc := range []struct {
		required, actions string
		wantFail          bool
	}{
		{"1", "", true},
		{"", "true", true},
		{"", "", false},
		{" \t", "", false},
	} {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestPGHarnessRequired$", "-test.v")
		cmd.Env = append(os.Environ(), "TEST_POSTGRES_DSN=", "PGTEST_REQUIRED="+tc.required, "GITHUB_ACTIONS="+tc.actions)
		out, err := cmd.CombinedOutput()
		failed := err != nil && strings.Contains(string(out), "Postgres is required")
		if failed != tc.wantFail {
			t.Errorf("PGTEST_REQUIRED=%q GITHUB_ACTIONS=%q: failed = %v, want %v\n%s", tc.required, tc.actions, failed, tc.wantFail, out)
		}
	}
}
