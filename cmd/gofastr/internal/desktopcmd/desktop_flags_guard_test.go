package desktopcmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

// TestDesktopBuildRefusesMisplacedSigningFlags drives each refusal the
// Windows signing and archive flags added: every case must exit 1 with
// its own message before any tool runs or dist/ appears.
func TestDesktopBuildRefusesMisplacedSigningFlags(t *testing.T) {
	for _, tc := range []struct {
		name, targetOS string
		args           []string
		want           string
	}{
		{"timestamp-url on linux", "linux", []string{"--timestamp-url=http://ts.example"}, "--timestamp-url is a Windows build flag"},
		{"timestamp-url on darwin", "darwin", []string{"--timestamp-url=http://ts.example"}, "--timestamp-url is a Windows build flag"},
		{"zip on linux", "linux", []string{"--zip"}, "--zip is a macOS and Windows build flag"},
		{"deb on darwin", "darwin", []string{"--format=deb", "--maintainer=A <a@example.com>"}, "on Linux only"},
		{"maintainer on windows", "windows", []string{"--maintainer=A <a@example.com>"}, "go together"},
		{"deb without a maintainer", "linux", []string{"--format=deb"}, "go together"},
		{"maintainer without an address", "linux", []string{"--format=deb", "--maintainer=Ada"}, "must be a name and an address"},
		{"deb of an id no package can have", "linux", []string{"--format=deb", "--maintainer=A <a@example.com>", "--id=-dev.example"}, "must start with a letter or a digit"},
		{"notarize on windows", "windows", []string{"--notarize", "--sign=Acme"}, "Notarization is macOS-only"},
		{"entitlements on windows", "windows", []string{"--entitlements=e.plist"}, "Notarization is macOS-only"},
		{"timestamp-url without sign", "windows", []string{"--timestamp-url=http://ts.example"}, "--timestamp-url needs --sign"},
		{"zip with a two-part version", "windows", []string{"--zip", "--version=1.0"}, "to build an update archive with --zip"},
		{"zip with a four-part version", "windows", []string{"--zip", "--version=1.2.3.4"}, "to build an update archive with --zip"},
		// Valid semver, so only the 64-character cap refuses it.
		{"zip with an over-long version", "windows", []string{"--zip", "--version=1.0.0-" + strings.Repeat("a", 60)}, "to build an update archive with --zip"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			refusedDesktopBuild(t, tc.targetOS, tc.want, tc.args...)
		})
	}
}

// refusedDesktopBuild runs a build that must exit 1 naming want before any
// tool runs or the default output folder appears.
func refusedDesktopBuild(t *testing.T, targetOS, want string, flags ...string) {
	t.Helper()
	calls := fakeRunTool(t, nil)
	wd := t.TempDir()
	t.Chdir(wd)
	args := append([]string{"--id", "dev.gofastr.x", "--pkg", "./does/not/exist"}, flags...)
	var code int
	out := clitest.CovT_capOutput(t, func() {
		code = clitest.CovT_capExit(t, func() { runDesktopBuildForOS(args, targetOS) })
	})
	if code != 1 || !strings.Contains(out, want) {
		t.Fatalf("exit = %d, want 1 and %q:\n%s", code, want, out)
	}
	if len(*calls) != 0 {
		t.Fatalf("tools ran before the refusal: %v", *calls)
	}
	if _, err := os.Stat(filepath.Join(wd, "dist")); err == nil {
		t.Fatal("dist/ created before the refusal")
	}
}
