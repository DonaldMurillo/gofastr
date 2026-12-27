//go:build darwin && (arm64 || amd64) && !desktop_e2e

package macos

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/DonaldMurillo/gofastr/battery/desktop/internal/update"
)

// At launch the updater looks its app up on the main thread before any run
// loop. Waiting for the main queue there held every window back ten seconds
// and left the replaced version on disk. The check runs from inside an .app.
func TestUpdaterFindsTheAppBeforeTheRunLoop(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binary, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	inApp := filepath.Join(t.TempDir(), "Notes.app", "Contents", "MacOS", "Notes")
	if err := os.MkdirAll(filepath.Dir(inApp), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(inApp, binary, 0o700); err != nil {
		t.Fatal(err)
	}
	nativeCheckIn(t, inApp, "GOFASTR_TEST_UPDATE_LOOKUP", "update lookup")
}

func updateLookupCheck() int {
	name, dir, ok := update.DefaultPlatform(nil, nil).Bundle()
	if !ok || name != "Notes.app" {
		fmt.Printf("the updater found %q in %q, %t; want Notes.app\n", name, dir, ok)
		return 1
	}
	return 0
}
