//go:build !desktop_e2e

package desktop

import (
	"fmt"
	"os"
	"testing"
)

// TestMain keeps the apps these tests start out of the real user's config
// folder on Linux and Windows. It leaves DataDirEnv alone: desktoptest.Run
// gives each test its own folder only while that is unset. The desktop_e2e
// builds have a TestMain of their own.
func TestMain(m *testing.M) {
	os.Exit(func() int {
		dir, err := os.MkdirTemp("", "gofastr-desktop-test-")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		defer os.RemoveAll(dir)
		os.Setenv("XDG_CONFIG_HOME", dir)
		os.Setenv("AppData", dir)
		return m.Run()
	}())
}
