package permission

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestArgvSummaryRoundTripsThroughQuietMode(t *testing.T) {
	base := t.TempDir()
	outside := t.TempDir()
	for _, d := range []string{"src", "my dir"} {
		if err := os.MkdirAll(filepath.Join(base, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		tool string
		args map[string]string
		want bool
	}{
		{"Read", map[string]string{"path": "src/a.go"}, true},
		{"Read", map[string]string{"path": filepath.Join(outside, "a")}, false},
		{"Ls", map[string]string{"path": "src"}, true},
		{"Ls", map[string]string{"path": outside}, false},
		{"Glob", map[string]string{"pattern": "*.go", "root": "src"}, true},
		{"Glob", map[string]string{"pattern": "*.go", "root": "my dir"}, true},
		{"Glob", map[string]string{"pattern": "it's *.go"}, true},
		{"Glob", map[string]string{"pattern": "*.go", "root": outside}, false},
		{"Grep", map[string]string{"pattern": "TODO", "path": "src", "glob": "*.go"}, true},
		{"Grep", map[string]string{"pattern": "a 'b'", "path": "my dir"}, true},
		{"Grep", map[string]string{"pattern": "TODO", "path": outside}, false},
		{"Grep", map[string]string{"pattern": "TODO", "glob": "../*"}, false},
	} {
		raw, _ := json.Marshal(tc.args)
		argv := ArgvSummary(tc.tool, raw)
		if got := quietModeAllows(base, tc.tool, argv); got != tc.want {
			t.Errorf("%s %s: summary %q parsed as inside = %v, want %v", tc.tool, raw, argv, got, tc.want)
		}
	}
}
