package native

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
	"github.com/DonaldMurillo/gofastr/battery/desktop/desktoptest"
)

// TestShellMatchesPlatform pins the selection contract: Shell() hands
// back a native shell on darwin/arm64 or amd64, windows/amd64, and linux/amd64 or arm64, and the
// unsupported shell naming GOOS/GOARCH elsewhere. SetTrayTitle remains
// unsupported on a native shell when the app has no configured tray.
func TestShellMatchesPlatform(t *testing.T) {
	s := Shell()
	err := s.SetTrayTitle("probe")
	de, ok := err.(*desktop.Error)
	if !ok || de.Code != desktop.CodeUnsupported {
		t.Fatalf("SetTrayTitle probe: %v, want an unsupported refusal", err)
	}
	hasNative := (runtime.GOOS == "darwin" && (runtime.GOARCH == "arm64" || runtime.GOARCH == "amd64")) ||
		(runtime.GOOS == "windows" && runtime.GOARCH == "amd64") ||
		(runtime.GOOS == "linux" && (runtime.GOARCH == "amd64" || runtime.GOARCH == "arm64"))
	namedPlatform := strings.Contains(de.Message, "GOOS="+runtime.GOOS)
	if hasNative == namedPlatform {
		t.Fatalf("GOOS=%s GOARCH=%s: Shell() answered %q; want a native shell on darwin/arm64 or amd64, windows/amd64, and linux/amd64 or arm64, and the unsupported one elsewhere",
			runtime.GOOS, runtime.GOARCH, de.Message)
	}
}

// TestNewFillsShellAndKeepsExplicit: a nil cfg.Shell gets Shell(); an
// explicit Shell (the test double) is passed through untouched.
func TestNewFillsShellAndKeepsExplicit(t *testing.T) {
	b := New(desktop.Config{ID: "dev.gofastr.native-test"})
	if b.Shell() == nil {
		t.Fatal("New left Shell nil")
	}
	nilErr := b.Shell().SetTrayTitle("probe")
	wantErr := Shell().SetTrayTitle("probe")
	if nilErr.Error() != wantErr.Error() {
		t.Fatalf("New's default shell (%v) is not Shell() (%v)", nilErr, wantErr)
	}

	fake := desktoptest.NewShell()
	b2 := New(desktop.Config{ID: "dev.gofastr.native-test", Shell: fake})
	if b2.Shell() != fake {
		t.Fatalf("New overrode an explicit Shell: %T", b2.Shell())
	}
}

// TestFileManagerChecksBeforeShowing: every platform's shell refuses a path it
// cannot show, and a cancelled call, before it asks the OS to open anything.
func TestFileManagerChecksBeforeShowing(t *testing.T) {
	probe := Shell().SetTrayTitle("probe").Error()
	if strings.Contains(probe, "GOOS=") {
		t.Skip("no native shell on " + runtime.GOOS)
	}
	fm := Shell().FileManager()
	dir := t.TempDir()
	file := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		show func(context.Context, string) error
		path string
		code string
	}{
		{fm.Reveal, "a.txt", desktop.CodeInvalidInput},
		{fm.Reveal, filepath.Join(dir, "none"), desktop.CodeNotFound},
		{fm.ShowFolder, file, desktop.CodeInvalidInput},
	} {
		var de *desktop.Error
		if err := tc.show(context.Background(), tc.path); !errors.As(err, &de) || de.Code != tc.code {
			t.Errorf("%s = %v, want %s", tc.path, err, tc.code)
		}
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, show := range []func(context.Context, string) error{fm.Reveal, fm.ShowFolder} {
		if err := show(cancelled, dir); !errors.Is(err, desktop.ErrCancelled) {
			t.Errorf("cancelled = %v, want ErrCancelled", err)
		}
	}
}
