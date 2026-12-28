package themecmd

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/core/netguard"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	uitheme "github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/internal/heldfiletest"
)

func runThemeCap(t *testing.T, fn func()) (int, string) {
	t.Helper()
	var code int
	out := clitest.CovT_capOutput(t, func() { code = clitest.CovT_capExit(t, fn) })
	return code, out
}

func TestRunThemeInitRouting(t *testing.T) {
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	clitest.CovT_capStdout(t, func() { RunTheme([]string{"init"}) })
	if _, err := os.Stat(filepath.Join(dir, "theme", "theme.go")); err != nil {
		t.Fatalf("theme init via runTheme failed: %v", err)
	}
}

func TestRunThemeHelpSubcommand(t *testing.T) {
	if out := clitest.CovT_capStdout(t, func() { RunTheme([]string{"help"}) }); !strings.Contains(out, "Subcommands") {
		t.Fatalf("help subcommand: %s", out)
	}
}

func TestRunThemeUnknownExits(t *testing.T) {
	if code, _ := runThemeCap(t, func() { RunTheme([]string{"frob"}) }); code != 2 {
		t.Fatalf("want 2 got %d", code)
	}
}

func TestRunThemeInitWritesFile(t *testing.T) {
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	clitest.CovT_capStdout(t, func() { runThemeInit(nil) })
	if _, err := os.Stat(filepath.Join(dir, "theme", "theme.go")); err != nil {
		t.Fatalf("theme.go not written: %v", err)
	}
	if code, _ := runThemeCap(t, func() { runThemeInit(nil) }); code != 1 {
		t.Fatalf("expected exit on existing, got %d", code)
	}
	clitest.CovT_capStdout(t, func() { runThemeInit([]string{"--force"}) })
}

func TestRunThemeInitCustomOut(t *testing.T) {
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	clitest.CovT_capStdout(t, func() { runThemeInit([]string{"--out=custom/t.go"}) })
	if _, err := os.Stat(filepath.Join(dir, "custom", "t.go")); err != nil {
		t.Fatalf("custom out not written: %v", err)
	}
}

func TestRunThemeInitHelp(t *testing.T) {
	if out := clitest.CovT_capStdout(t, func() { runThemeInit([]string{"--help"}) }); !strings.Contains(out, "theme init") {
		t.Fatalf("help: %s", out)
	}
}

func TestRunThemeInitBadFlagExits(t *testing.T) {
	if code, _ := runThemeCap(t, func() { runThemeInit([]string{"--nope"}) }); code != 1 {
		t.Fatalf("want 1 got %d", code)
	}
}

func TestThemeInitForceReplacesWhole(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "theme.go")
	if err := os.WriteFile(dest, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := heldfiletest.Held(t, dest)
	clitest.CovT_capStdout(t, func() { RunTheme([]string{"init", "--out=" + dest, "--force"}) })
	if got := old(); got != "old" {
		t.Fatalf("the old handle reads %q: rewritten in place", got)
	}
	if got, _ := os.ReadFile(dest); !strings.Contains(string(got), "package") {
		t.Fatalf("theme not written: %q", got)
	}
}

func TestRunThemeInitScaffoldCompiles(t *testing.T) {
	dir := t.TempDir()
	clitest.WriteAddGoMod(t, dir, "example.com/themegen")
	clitest.CovT_chdir(t, dir)
	clitest.CovT_capStdout(t, func() { runThemeInit(nil) })
	clitest.BuildGenerated(t, dir)
}

func TestThemeInitTakesSpaceSeparatedOut(t *testing.T) {
	clitest.CovT_chdir(t, t.TempDir())
	if code, out := runThemeCap(t, func() { runThemeInit([]string{"--out", "custom/t.go", "-f"}) }); code != -1 {
		t.Fatalf("theme init --out custom/t.go exited %d:\n%s", code, out)
	}
	if _, err := os.Stat(filepath.Join("custom", "t.go")); err != nil {
		t.Fatalf("theme init --out custom/t.go wrote nothing: %v", err)
	}
}

func TestThemeEditTakesSpaceSeparatedAddr(t *testing.T) {
	clitest.CovT_chdir(t, t.TempDir())
	code, out := runThemeCap(t, func() { runThemeEdit([]string{"--addr", "192.0.2.1:0", "--no-open"}) })
	if code != 1 || !strings.Contains(out, `refusing to bind the theme editor to "192.0.2.1:0"`) {
		t.Fatalf("theme edit --addr 192.0.2.1:0: exit %d, want non-loopback refusal:\n%s", code, out)
	}
}

func TestThemeEditRefusesMissingAddrValue(t *testing.T) {
	code, out := runThemeCap(t, func() { runThemeEdit([]string{"--addr", "--no-open"}) })
	if code != 1 || !strings.Contains(out, "--addr needs a value") {
		t.Fatalf("theme edit --addr --no-open: exit %d:\n%s", code, out)
	}
}

func TestThemeInitAdoptsDirPackage(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n\nfunc main() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(dir, "theme.go")
	clitest.CovT_capStdout(t, func() { runThemeInit([]string{"--out=" + dest}) })
	got, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), "\npackage main\n") {
		t.Fatalf("theme.go does not use package main:\n%.300s", got)
	}
}

func TestThemeInitDefaultIsPackageTheme(t *testing.T) {
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	clitest.CovT_capStdout(t, func() { runThemeInit(nil) })
	got, err := os.ReadFile(filepath.Join(dir, "theme", "theme.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), "\npackage theme\n") {
		t.Fatalf("default theme.go is not package theme:\n%.300s", got)
	}
}

func TestThemeStarterBoots(t *testing.T) {
	if testing.Short() {
		t.Skip("compiles and runs a temp Go module")
	}
	bootThemeModule(t, themeStarterSource("theme"))
}

func TestThemeStarterDocQuotesPrimary(t *testing.T) {
	t.Parallel()
	src := themeStarterSource("theme")
	want := uitheme.Default().Colors.Primary.Value
	if !strings.Contains(src, fmt.Sprintf("Primary.Value  → %q (literal)", want)) {
		t.Errorf("starter header does not quote primary %s:\n%s", want, src[:cli.Min(len(src), 900)])
	}
}

func TestThemeEditWritebackBoots(t *testing.T) {
	if testing.Short() {
		t.Skip("compiles and runs a temp Go module")
	}
	src, err := emitThemeGoSource(uitheme.Default(), "theme")
	if err != nil {
		t.Fatalf("emitThemeGoSource: %v", err)
	}
	bootThemeModule(t, string(src))
}

func bootThemeModule(t *testing.T, src string) {
	t.Helper()
	repoRoot, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	goVersion, err := clitest.RepoGoVersion(repoRoot)
	if err != nil {
		t.Fatalf("repoGoVersion: %v", err)
	}
	goMod := "module example.com/themeb\n\ngo " + goVersion + "\n\nrequire github.com/DonaldMurillo/gofastr v0.0.0\n\nreplace github.com/DonaldMurillo/gofastr => " + repoRoot + "\n"
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(goMod), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := clitest.CopyGoSum(repoRoot, dir); err != nil {
		t.Fatalf("copy go.sum: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "theme"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "theme", "theme.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	boot := `package theme

import "testing"

func TestThemeBoots(t *testing.T) {
	t.Parallel()
	if err := App.Validate(); err != nil {
		t.Fatalf("theme does not validate (a host would panic at boot): %v", err)
	}
	for _, tc := range []struct{ got, want, what string }{
		{App.Spacing.XXL.Name, "2xl", "Spacing.XXL"},
		{App.Spacing.XXXL.Name, "3xl", "Spacing.XXXL"},
		{App.Typography.XXL.Name, "2xl", "Typography.XXL"},
		{App.Typography.XXXL.Name, "3xl", "Typography.XXXL"},
		{App.Breakpoints.XXL.Name, "2xl", "Breakpoints.XXL"},
		{App.Colors.CodeSurface.Name, "code-surface", "Colors.CodeSurface"},
	} {
		if tc.got != tc.want {
			t.Errorf("%s: auto-derived Name %q, want %q", tc.what, tc.got, tc.want)
		}
	}
}
`
	if err := os.WriteFile(filepath.Join(dir, "theme", "boot_test.go"), []byte(boot), 0o644); err != nil {
		t.Fatal(err)
	}
	test := exec.Command("go", "test", "./...")
	test.Dir = dir
	if out, err := test.CombinedOutput(); err != nil {
		t.Fatalf("go test in temp module: %v\n%s", err, out)
	}
}

func TestThemeStarterDarkColorsMatchCanonical(t *testing.T) {
	t.Parallel()
	dark := uitheme.Default().DarkColors
	if len(dark) == 0 {
		t.Fatal("canonical theme has no DarkColors")
	}
	for name, value := range dark {
		if !regexp.MustCompile(fmt.Sprintf(`%q:\s*%q`, name, value)).MatchString(themeStarter) {
			t.Errorf("themeStarter DarkColors missing %q: %q", name, value)
		}
	}
	if strings.Count(themeStarter, `"#`) < len(dark) {
		t.Error("themeStarter lost its color literals")
	}
}

func TestThemeStarterIsTheAppsOwn(t *testing.T) {
	t.Parallel()
	if !strings.Contains(themeStarter, "\tName: \"app\",\n") {
		t.Error(`theme starter does not name the theme "app"`)
	}
	if strings.Contains(themeStarter, "Components:") {
		t.Error("theme starter declares component options; the framework defaults already apply")
	}
}

func TestBareThemePrintsUsageToStderrAndExitsTwo(t *testing.T) {
	var code int
	var errOut string
	out := clitest.CovT_capStdout(t, func() {
		errOut = clitest.CovT_capStderr(t, func() { code = clitest.CovT_capExit(t, func() { RunTheme(nil) }) })
	})
	if code != 2 || !strings.Contains(errOut, "Usage: gofastr theme") || strings.TrimSpace(out) != "" {
		t.Fatalf("bare theme: code=%d stdout=%q stderr=%q", code, out, errOut)
	}
}

func TestThemeEditBindAddrFailsClosed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, addr string }{
		{"empty", ""},
		{"whitespace only", "   "},
		{"no port", "127.0.0.1"},
		{"host only", "localhost"},
		{"explicit LAN", "192.168.1.10:8090"},
		{"explicit public", "203.0.113.7:8090"},
		{"non-loopback host", "example.com:8090"},
		{"garbage", "not-an-address"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := themeEditBindAddr(tc.addr); err == nil {
				t.Fatalf("themeEditBindAddr(%q) = %q, want refusal", tc.addr, got)
			}
		})
	}
}

func TestThemeEditBindAddrAcceptsLoopbackForms(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ addr, wantHost string }{
		{"127.0.0.1:0", "127.0.0.1"},
		{"127.0.0.1:8090", "127.0.0.1"},
		{"localhost:8090", "localhost"},
		{"[::1]:8090", "::1"},
		{":8090", "127.0.0.1"},
		{"0.0.0.0:8090", "127.0.0.1"},
		{"[::]:8090", "127.0.0.1"},
	} {
		t.Run(tc.addr, func(t *testing.T) {
			got, err := themeEditBindAddr(tc.addr)
			if err != nil {
				t.Fatalf("themeEditBindAddr(%q) = %v", tc.addr, err)
			}
			host, _, err := net.SplitHostPort(got)
			if err != nil || host != tc.wantHost {
				t.Fatalf("themeEditBindAddr(%q) -> host %q (%v), want %q", tc.addr, host, err, tc.wantHost)
			}
		})
	}
}

func TestThemeEditBindAddrResolvesToALoopbackSocket(t *testing.T) {
	t.Parallel()
	for _, addr := range []string{":0", "0.0.0.0:0", "127.0.0.1:0"} {
		resolved, err := themeEditBindAddr(addr)
		if err != nil {
			t.Fatalf("themeEditBindAddr(%q): %v", addr, err)
		}
		ln, err := net.Listen("tcp", resolved)
		if err != nil {
			t.Fatalf("listen %q: %v", resolved, err)
		}
		bound := ln.Addr().String()
		_ = ln.Close()
		host, _, err := net.SplitHostPort(bound)
		if err != nil {
			t.Fatalf("bound %q not host:port: %v", bound, err)
		}
		if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() || strings.HasPrefix(bound, "[::]") || strings.HasPrefix(bound, "0.0.0.0") {
			t.Fatalf("themeEditBindAddr(%q) bound non-loopback %q", addr, bound)
		}
	}
}

func TestThemeEditAddrIsConfinedToLoopback(t *testing.T) {
	for _, in := range []string{":8090", "0.0.0.0:8090", "[::]:8090"} {
		got := loopbackifyThemeAddr(in)
		host, _, err := net.SplitHostPort(got)
		if err != nil || !netguard.IsLoopbackAuthority(host) {
			t.Errorf("loopbackifyThemeAddr(%q) = %q (%v), want loopback", in, got, err)
		}
	}
	for _, same := range []string{"192.168.1.10:8090", "127.0.0.1:0"} {
		if got := loopbackifyThemeAddr(same); got != same {
			t.Errorf("loopbackifyThemeAddr(%q) = %q, want unchanged", same, got)
		}
	}
}

func TestThemeEditRefusesDanglingOutput(t *testing.T) {
	for _, name := range []string{"theme.go", "palette.go"} {
		t.Run(name, func(t *testing.T) {
			output := filepath.Join(t.TempDir(), name)
			if err := os.Symlink("missing.go", output); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
			code, message := runThemeCap(t, func() {
				runThemeEdit([]string{"--out=" + output, "--no-open", "--addr=no-port-here"})
			})
			if code != 1 || !strings.Contains(message, "already exists") || !strings.Contains(message, "--force") {
				t.Fatalf("exit %d, want overwrite refusal before binding:\n%s", code, message)
			}
		})
	}
}

func linkedThemeProject(t *testing.T) (proj, outside string) {
	t.Helper()
	base := t.TempDir()
	proj, outside = filepath.Join(base, "proj"), filepath.Join(base, "outside")
	for _, d := range []string{proj, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(proj, "theme")); err != nil {
		t.Fatal(err)
	}
	clitest.CovT_chdir(t, proj)
	return proj, outside
}

func checkInitRefusesLinkOut(t *testing.T, linkRel string, isDir bool) {
	t.Helper()
	base := t.TempDir()
	proj, outside := filepath.Join(base, "proj"), filepath.Join(base, "outside")
	target := filepath.Join(outside, "victim")
	mkDir := outside
	if isDir {
		mkDir = target
	}
	for _, d := range []string{proj, mkDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(proj, filepath.FromSlash(linkRel))
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	clitest.CovT_chdir(t, proj)
	if code, _ := runThemeCap(t, func() { runThemeInit([]string{"--force"}) }); code != 1 {
		t.Errorf("theme init through %s exited %d, want 1", linkRel, code)
	}
	if isDir {
		if entries, _ := os.ReadDir(target); len(entries) > 0 {
			t.Errorf("theme init wrote %d entries outside the project", len(entries))
		}
		return
	}
	if _, err := os.Lstat(target); err == nil {
		t.Errorf("theme init created %s outside the project", target)
	}
}

func TestThemeInitRefusesALinkOutOfTheProject(t *testing.T) {
	for _, tc := range []struct {
		name, link string
		dir        bool
	}{
		{"linked theme dir", "theme", true},
		{"dangling theme.go", "theme/theme.go", false},
	} {
		t.Run(tc.name, func(t *testing.T) { checkInitRefusesLinkOut(t, tc.link, tc.dir) })
	}
}

func TestThemeInitRefusesALinkBehindAnAbsoluteOutInsideTheProject(t *testing.T) {
	proj, outside := linkedThemeProject(t)
	if code, _ := runThemeCap(t, func() {
		runThemeInit([]string{"--out=" + filepath.Join(proj, "theme", "theme.go")})
	}); code != 1 {
		t.Errorf("theme init --out=<abs inside> exited %d, want 1", code)
	}
	if entries, _ := os.ReadDir(outside); len(entries) > 0 {
		t.Errorf("theme init wrote %d entries outside the project", len(entries))
	}
}

func TestThemeEditWriteBackRefusesLinkedThemeDir(t *testing.T) {
	_, outside := linkedThemeProject(t)
	th := uitheme.Default()
	srv := &ThemeEditServer{Base: th, Working: th, OutPath: filepath.Join("theme", "theme.go")}
	if err := srv.writeBack(); err == nil {
		t.Error("writeBack through a linked theme/ returned no error")
	}
	if entries, _ := os.ReadDir(outside); len(entries) > 0 {
		t.Errorf("writeBack wrote %d entries outside the project", len(entries))
	}
}

func TestThemeEditRefusesLinkedThemeDirAtStartup(t *testing.T) {
	linkedThemeProject(t)
	code, out := runThemeCap(t, func() {
		runThemeEdit([]string{"--no-open", "--force", "--addr=no-port-here"})
	})
	if code != 1 || !strings.Contains(out, "symlink") {
		t.Errorf("theme edit over linked theme/ exited %d without refusing link:\n%s", code, out)
	}
}

const hostileDir = "t\x1b]52;c;cHduZWQ=\x07\x1b[2J\u009b31m\u202e"

func assertPrintedInert(t *testing.T, name, printed string) {
	t.Helper()
	if !strings.Contains(printed, "cHduZWQ=") {
		t.Fatalf("setup broken: %s printed no part of payload:\n%q", name, printed)
	}
	for i, r := range printed {
		if r != '\n' && r != '\t' && textsafe.IsUnsafe(r) {
			t.Errorf("SECURITY: [theme-output-escape] %s printed %U at byte %d live:\n%q", name, r, i, printed)
			return
		}
	}
}

func TestThemeCommandsPrintRepoPathsInert(t *testing.T) {
	old := cli.StdoutIsTTY
	cli.StdoutIsTTY = false
	t.Cleanup(func() { cli.StdoutIsTTY = old })
	base := t.TempDir()
	proj, outside := filepath.Join(base, "proj"), filepath.Join(base, "outside")
	for _, d := range []string{proj, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(proj, hostileDir)); err != nil {
		t.Skipf("file system refuses the payload name: %v", err)
	}
	clitest.CovT_chdir(t, proj)
	out := hostileDir + "/theme.go"
	for name, run := range map[string]func(){
		"theme edit":         func() { runThemeEdit([]string{"--no-open", "--addr=0.0.0.0:9", "--out=" + out}) },
		"theme init":         func() { runThemeInit([]string{"--out=" + out}) },
		"theme init --force": func() { runThemeInit([]string{"--force", "--out=" + out}) },
	} {
		code, printed := runThemeCap(t, run)
		if code != 1 {
			t.Errorf("%s exited %d, want 1:\n%q", name, code, printed)
		}
		assertPrintedInert(t, name, printed)
	}
	if entries, _ := os.ReadDir(outside); len(entries) > 0 {
		t.Errorf("a theme command wrote %d entries outside the project", len(entries))
	}
}

func mkTestSymlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
}

func doWriteBack(t *testing.T, force bool) {
	t.Helper()
	srv := newTestServer(t)
	srv.OutPath = filepath.Join("theme", "theme.go")
	srv.force = force
	_ = srv.writeBack()
}

func checkInProjectThemeLink(t *testing.T, dir string) {
	t.Helper()
	inProj := filepath.Join(dir, "ui", "theme")
	if err := os.MkdirAll(inProj, 0o755); err != nil {
		t.Fatal(err)
	}
	mkTestSymlink(t, filepath.Join("ui", "theme"), filepath.Join(dir, "theme"))
	runThemeCap(t, func() { runThemeInit(nil) })
	dst := filepath.Join(inProj, "theme.go")
	if _, err := os.Stat(dst); err != nil {
		t.Fatalf("theme init did not write through in-project link: %v", err)
	}
	if err := os.Remove(dst); err != nil {
		t.Fatal(err)
	}
	doWriteBack(t, false)
	if _, err := os.Stat(dst); err != nil {
		t.Fatalf("theme edit did not write through in-project link: %v", err)
	}
}

func TestThemeWritesStayInsideTheProject(t *testing.T) {
	const precious = "precious user content\n"
	project := func(t *testing.T) string {
		t.Helper()
		dir := t.TempDir()
		clitest.CovT_chdir(t, dir)
		return dir
	}
	themeInit := func(t *testing.T, args ...string) {
		t.Helper()
		runThemeCap(t, func() { runThemeInit(args) })
	}
	checkDirEmpty := func(t *testing.T, d string) {
		t.Helper()
		if ents, _ := os.ReadDir(d); len(ents) != 0 {
			t.Errorf("SECURITY: [theme-symlink-escape] created files outside project: %v", ents)
		}
	}
	checkAbsent := func(t *testing.T, p string) {
		t.Helper()
		if _, err := os.Lstat(p); err == nil {
			t.Errorf("SECURITY: [theme-symlink-escape] %s created through dangling link", p)
		}
	}

	t.Run("init: theme/ linked out", func(t *testing.T) {
		dir, out := project(t), t.TempDir()
		mkTestSymlink(t, out, filepath.Join(dir, "theme"))
		themeInit(t)
		checkDirEmpty(t, out)
	})
	t.Run("init: theme.go dangling out", func(t *testing.T) {
		dir, target := project(t), filepath.Join(t.TempDir(), "created.go")
		mkTestSymlink(t, target, filepath.Join(dir, "theme", "theme.go"))
		themeInit(t)
		checkAbsent(t, target)
	})
	t.Run("init --force: theme.go linked out", func(t *testing.T) {
		dir, victim := project(t), filepath.Join(t.TempDir(), "victim.go")
		if err := os.WriteFile(victim, []byte(precious), 0o644); err != nil {
			t.Fatal(err)
		}
		mkTestSymlink(t, victim, filepath.Join(dir, "theme", "theme.go"))
		themeInit(t, "--force")
		if got, err := os.ReadFile(victim); err != nil || string(got) != precious {
			t.Errorf("SECURITY: [theme-symlink-escape] victim rewritten: %.60q, %v", got, err)
		}
	})
	t.Run("edit write: theme/ linked out", func(t *testing.T) {
		dir, out := project(t), t.TempDir()
		mkTestSymlink(t, out, filepath.Join(dir, "theme"))
		doWriteBack(t, true)
		checkDirEmpty(t, out)
	})
	t.Run("edit write: theme.go dangling out", func(t *testing.T) {
		dir, target := project(t), filepath.Join(t.TempDir(), "created.go")
		mkTestSymlink(t, target, filepath.Join(dir, "theme", "theme.go"))
		doWriteBack(t, true)
		checkAbsent(t, target)
	})
	t.Run("in-project theme/ link is followed", func(t *testing.T) {
		checkInProjectThemeLink(t, project(t))
	})
}
