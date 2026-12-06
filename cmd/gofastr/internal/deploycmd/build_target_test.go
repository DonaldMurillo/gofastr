package deploycmd

import (
	"context"
	"debug/buildinfo"
	"path/filepath"
	"testing"
)

// The real build cross-compiles for the server's CPU, and a GOARM left in
// the caller's environment never replaces the one the server needs.
func TestExecRunnerBuildsForTheTarget(t *testing.T) {
	if testing.Short() {
		t.Skip("cross-compiles a binary")
	}
	t.Setenv("GOARM", "5")
	for _, tc := range []struct {
		target    goTarget
		arch, arm string
	}{{"arm/v6", "arm", "6"}, {"arm64", "arm64", ""}} {
		target := tc.target
		out := filepath.Join(t.TempDir(), "app")
		if err := (execRunner{}).build(context.Background(), "./testdata/tinyapp", target, out); err != nil {
			t.Fatal(err)
		}
		info, err := buildinfo.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for _, s := range info.Settings {
			got[s.Key] = s.Value
		}
		if got["GOOS"] != "linux" || got["GOARCH"] != tc.arch || got["CGO_ENABLED"] != "0" {
			t.Errorf("%s: built %v", target, got)
		}
		if tc.arm != "" && got["GOARM"] != tc.arm {
			t.Errorf("%s: GOARM %q", target, got["GOARM"])
		}
	}
}
