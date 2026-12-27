//gofastr:test-reads battery/desktop/

package native

import (
	"context"
	"debug/elf"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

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

// hasInterp builds ./testdata/staticmain for linux with CGO_ENABLED=0
// and the given tags, and reports whether the binary names a program
// interpreter (the glibc loader): a dynamic binary that will not start
// on Alpine or scratch.
func hasInterp(t *testing.T, tags string) bool {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "staticmain")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "build", "-tags", tags, "-o", bin, "./testdata/staticmain")
	cmd.Env = append(cmd.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+runtime.GOARCH)
	cmd.WaitDelay = 10 * time.Second
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build -tags %q: %v\n%s", tags, err, out)
	}
	f, err := elf.Open(bin)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, p := range f.Progs {
		if p.Type == elf.PT_INTERP {
			return true
		}
	}
	return false
}

// The builds compile the platform shells and their internal packages.
//

// #635: linking battery/desktop made a CGO_ENABLED=0 Linux binary
// dynamic. The gofastr_nodesktop tag keeps it static. The untagged
// build is checked too, so the test cannot pass by failing to see an
// interpreter at all.
func TestNoDesktopTagKeepsLinuxBuildStatic(t *testing.T) {
	if testing.Short() {
		t.Skip("builds two binaries")
	}
	if runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
		t.Skip("the Linux shell exists on amd64 and arm64 only")
	}
	if !hasInterp(t, "") {
		t.Fatal("the untagged build has no interpreter; the check would pass vacuously")
	}
	if hasInterp(t, "gofastr_nodesktop") {
		t.Fatal("a gofastr_nodesktop build is dynamically linked; it must be static")
	}
}
