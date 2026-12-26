package desktopcmd

import (
	"archive/zip"
	"bytes"
	"debug/macho"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

func TestMacBuildRefusedArchKeepsBundle(t *testing.T) {
	t.Setenv("GOARCH", "386")
	out, intact := previousBundle(t)
	output, code := verbOutput(t, func() {
		runDesktopBuildForOS([]string{"--id=dev.gofastr.notes", "--name=Notes", "--no-sign", "-o", out}, "darwin")
	})
	if code != 1 || !strings.Contains(output, "GOARCH=386") {
		t.Fatalf("architecture refusal exited %d: %s", code, output)
	}
	noErr(t, intact())
}

func TestMacBuildWithoutLipoKeepsBundle(t *testing.T) {
	t.Setenv("GOARCH", "")
	orig := lookTool
	lookTool = func(name string) (string, error) {
		if name == "lipo" {
			return "", errors.New("not found")
		}
		return orig(name)
	}
	t.Cleanup(func() { lookTool = orig })
	out, intact := previousBundle(t)
	output, code := verbOutput(t, func() {
		runDesktopBuildForOS([]string{"--id=dev.gofastr.notes", "--name=Notes", "--no-sign", "-o", out}, "darwin")
	})
	if code != 1 || !strings.Contains(output, "lipo") || !strings.Contains(output, "GOARCH=arm64") {
		t.Fatalf("missing-lipo refusal exited %d: %s", code, output)
	}
	noErr(t, intact())
}

func TestMacBuildDropsStaleBundleFiles(t *testing.T) {
	_, code, out := buildFixtureBundle(t, "Clean", "--no-sign")
	if code != -1 {
		t.Fatalf("initial build exited %d", code)
	}
	bundle := filepath.Join(out, "Clean.app")
	stale := []string{"Contents/_CodeSignature/CodeResources", "Contents/Resources/retired.txt"}
	for _, rel := range stale {
		writeFileMode(t, filepath.Join(bundle, rel), []byte("stale"), 0o600)
	}
	if _, code = verbOutput(t, func() {
		runDesktopBuildForOS([]string{"--id=dev.gofastr.clean", "--name=Clean", "--pkg=.", "--no-sign", "-o", out}, "darwin")
	}); code != -1 {
		t.Fatalf("rebuild exited %d", code)
	}
	for _, rel := range stale {
		if _, err := os.Stat(filepath.Join(bundle, rel)); !os.IsNotExist(err) {
			t.Errorf("stale bundle file %s survived: %v", rel, err)
		}
	}
}

func TestMacDesktopArchs(t *testing.T) {
	for _, tc := range []struct {
		env  string
		want []string
	}{
		{"", []string{"arm64", "amd64"}},
		{"arm64", []string{"arm64"}},
		{"amd64", []string{"amd64"}},
		{"386", nil},
		{"universal", nil},
	} {
		got, err := macDesktopArchs(tc.env)
		if !slices.Equal(got, tc.want) || (err != nil) != (tc.want == nil) {
			t.Errorf("GOARCH=%q: archs=%v err=%v, want %v", tc.env, got, err, tc.want)
		}
		if err != nil && !strings.Contains(err.Error(), "GOARCH="+tc.env) {
			t.Errorf("GOARCH=%q: error %q does not name refused arch", tc.env, err)
		}
	}
}

func TestMacBuildRefusesNonSemverVersion(t *testing.T) {
	for _, v := range []string{"1.0", "1.2.3+build", "01.2.3", "1.2.3-", "1.2.3-" + strings.Repeat("a", 59)} {
		t.Run(v, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "dist")
			captured, code := verbOutput(t, func() {
				runDesktopBuildForOS([]string{"--id", "dev.example.notes", "--version", v, "--pkg", "./does/not/exist", "-o", out}, "darwin")
			})
			if code != 1 || !strings.Contains(captured, "--version") {
				t.Fatalf("exit = %d:\n%s", code, captured)
			}
			if _, err := os.Stat(out); err == nil {
				t.Fatal("output dir created for invalid --version")
			}
		})
	}
}

func TestDesktopBuildAdhocSigningArgv(t *testing.T) {
	if _, err := exec.LookPath("codesign"); err != nil {
		t.Skip("default ad-hoc path needs codesign on PATH")
	}
	calls := fakeRunTool(t, nil)
	_, code, out := buildFixtureBundle(t, "Adhoc")
	if code != -1 {
		t.Fatalf("desktop build exited %d", code)
	}
	assertCalls(t, *calls, []fakeToolCall{{"codesign", []string{"--force", "--deep", "--sign", "-", filepath.Join(out, "Adhoc.app")}}})
}

func TestDesktopBuildIdentitySigningArgv(t *testing.T) {
	identity := "Developer ID Application: Example Corp (ABCD12345)"
	calls := fakeRunTool(t, nil)
	_, code, out := buildFixtureBundle(t, "Ident", "--sign", identity)
	if code != -1 {
		t.Fatalf("desktop build exited %d", code)
	}
	assertCalls(t, *calls, []fakeToolCall{{"codesign", []string{"--force", "--deep", "--sign", identity, filepath.Join(out, "Ident.app")}}})
}

func TestDesktopBuildNotarizeRefusesAdhoc(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"no sign", []string{"--notarize"}},
		{"sign dash", []string{"--notarize", "--sign", "-"}},
		{"no-sign flag", []string{"--notarize", "--no-sign"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := fakeRunTool(t, nil)
			wd := t.TempDir()
			t.Chdir(wd)
			args := append([]string{"--id", "dev.gofastr.x", "--pkg", "./does/not/exist"}, tc.args...)
			out, code := verbOutput(t, func() { runDesktopBuild(args) })
			if code != 1 || !strings.Contains(out, "--notarize requires --sign") || len(*calls) != 0 {
				t.Fatalf("exit=%d calls=%v out=%s", code, *calls, out)
			}
			if _, err := os.Stat(filepath.Join(wd, "dist")); err == nil {
				t.Fatal("dist/ created before refusal")
			}
		})
	}
}

func TestDesktopBuildNotarizeFlagParsing(t *testing.T) {
	f := buildFlags(t, []string{"--id=dev.gofastr.x", "--notarize", "--notary-profile", "prod", "--entitlements", "ent.plist", "--sign", "Developer ID Application: Example"})
	if !f.notarize || f.notaryProfile != "prod" || f.entitlements != "ent.plist" {
		t.Fatalf("notarize flags = %+v", f)
	}
	f = buildFlags(t, []string{"--id=dev.gofastr.x", "--notarize", "--notary-profile=ci", "--entitlements=e.plist"})
	if f.notaryProfile != "ci" || f.entitlements != "e.plist" {
		t.Fatalf("inline notarize flags = %+v", f)
	}
	def := buildFlags(t, []string{"--id=dev.gofastr.x"})
	if def.notarize || def.notaryProfile != "gofastr" || def.entitlements != "" {
		t.Fatalf("defaults = %+v", def)
	}
}

func TestNotarizeFlagsRefusalIsNamedError(t *testing.T) {
	for _, bad := range [][]string{
		{"--id=dev.gofastr.x", "--notarize"},
		{"--id=dev.gofastr.x", "--notarize", "--sign", "-"},
		{"--id=dev.gofastr.x", "--notarize", "--no-sign"},
	} {
		if err := validateNotarizeFlags(buildFlags(t, bad)); !errors.Is(err, errNotarizeRequiresIdentity) {
			t.Fatalf("%v: got %v, want errNotarizeRequiresIdentity", bad, err)
		}
	}
	for _, good := range [][]string{
		{"--id=dev.gofastr.x", "--notarize", "--sign", "Developer ID Application: Example"},
		{"--id=dev.gofastr.x", "--sign", "anything"},
	} {
		noErr(t, validateNotarizeFlags(buildFlags(t, good)))
	}
}

func notarizeFakeBundle(t *testing.T, flagArgs ...string) (desktopBuildFlags, string, string) {
	t.Helper()
	dir := t.TempDir()
	appDir := writeFakeBundle(t, dir)
	f := buildFlags(t, flagArgs)
	f.out = dir
	return f, dir, appDir
}

func TestNotarizePipelineArgv(t *testing.T) {
	identity := "Developer ID Application: Example Corp (ABCD12345)"
	f, dir, appDir := notarizeFakeBundle(t, "--notarize", "--sign", identity)
	var plistPath, plistContent string
	calls := fakeRunTool(t, func(name string, args []string) (string, error) {
		if name == "codesign" {
			if i := slices.Index(args, "--entitlements"); i >= 0 && i+1 < len(args) {
				plistPath = args[i+1]
				plistContent = string(must(os.ReadFile(plistPath))(t))
			}
		}
		return "", nil
	})
	noErr(t, notarizeDesktopBundle(f, "Notes", appDir))
	zipPath := filepath.Join(dir, "Notes.zip")
	assertCalls(t, *calls, []fakeToolCall{
		{"codesign", []string{"--force", "--deep", "--sign", identity, "--options", "runtime", "--timestamp", "--entitlements", plistPath, appDir}},
		{"xcrun", []string{"notarytool", "submit", zipPath, "--keychain-profile", "gofastr", "--wait"}},
		{"xcrun", []string{"stapler", "staple", appDir}},
	})
	if !strings.Contains(plistContent, "<plist") || !strings.Contains(plistContent, "<dict/>") {
		t.Fatalf("generated entitlements = %q", plistContent)
	}
	if _, err := os.Stat(plistPath); !os.IsNotExist(err) {
		t.Fatalf("generated entitlements still on disk: %v", err)
	}
	r := must(zip.OpenReader(zipPath))(t)
	defer r.Close()
	if len(r.File) == 0 || r.File[0].Name != "Notes.app/" {
		t.Fatalf("stapled zip not rooted at bundle")
	}
}

func TestNotarizeProfileAndEntitlements(t *testing.T) {
	identity := "Developer ID Application: Example Corp (ABCD12345)"
	f, dir, appDir := notarizeFakeBundle(t, "--notarize", "--sign", identity, "--notary-profile", "team-profile")
	ent := filepath.Join(dir, "my-entitlements.plist")
	f.entitlements = ent
	writeFileMode(t, ent, []byte(`<plist version="1.0"><dict/></plist>`), 0o600)
	calls := fakeRunTool(t, nil)
	noErr(t, notarizeDesktopBundle(f, "Notes", appDir))
	zipPath := filepath.Join(dir, "Notes.zip")
	assertCalls(t, *calls, []fakeToolCall{
		{"codesign", []string{"--force", "--deep", "--sign", identity, "--options", "runtime", "--timestamp", "--entitlements", ent, appDir}},
		{"xcrun", []string{"notarytool", "submit", zipPath, "--keychain-profile", "team-profile", "--wait"}},
		{"xcrun", []string{"stapler", "staple", appDir}},
	})
	if _, err := os.Stat(ent); err != nil {
		t.Fatalf("caller-provided entitlements removed: %v", err)
	}
}

func checkNotarizeError(t *testing.T, fn func(string, []string) (string, error), wants ...string) (string, *[]fakeToolCall) {
	t.Helper()
	f, dir, appDir := notarizeFakeBundle(t, "--notarize", "--sign", "Developer ID Application: X")
	calls := fakeRunTool(t, fn)
	err := notarizeDesktopBundle(f, "Notes", appDir)
	if err == nil {
		t.Fatal("expected notarizeDesktopBundle failure")
	}
	for _, want := range wants {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error missing %q:\n%s", want, err)
		}
	}
	return dir, calls
}

func TestNotarizeSubmitFailureMessage(t *testing.T) {
	_, calls := checkNotarizeError(t, func(name string, args []string) (string, error) {
		if name == "xcrun" && args[0] == "notarytool" {
			return "id: abc-123\nstatus: Invalid\nmessage: binary is not signed with a valid Developer ID certificate", errors.New("exit status 69")
		}
		return "", nil
	}, "notarytool submit", "status: Invalid", "exit status 69")
	if len(*calls) != 2 {
		t.Fatalf("stapler ran after failed submission: %v", *calls)
	}
}

func TestNotarizeStapleFailure(t *testing.T) {
	checkNotarizeError(t, func(name string, args []string) (string, error) {
		if name == "xcrun" && args[0] == "stapler" {
			return "The staple and validate action worked on the wrong app?", errors.New("exit status 65")
		}
		return "", nil
	}, "stapler staple", "exit status 65")
}

func TestNotarizeSignFailure(t *testing.T) {
	dir, _ := checkNotarizeError(t, func(name string, _ []string) (string, error) {
		if name == "codesign" {
			return "errSecInternalComponent", errors.New("exit status 1")
		}
		return "", nil
	}, "signing", "errSecInternalComponent")
	if _, err := os.Stat(filepath.Join(dir, "Notes.zip")); err == nil {
		t.Error("zip written despite signing failure")
	}
}

func TestNotarizeZipFailureNamesSymlink(t *testing.T) {
	f, _, appDir := notarizeFakeBundle(t, "--notarize", "--sign", "Developer ID Application: X")
	if err := os.Symlink(filepath.Join(appDir, "Contents", "Info.plist"), filepath.Join(appDir, "Contents", "MacOS", "lnk")); err != nil {
		t.Skipf("host cannot create symlinks: %v", err)
	}
	calls := fakeRunTool(t, nil)
	if err := notarizeDesktopBundle(f, "Notes", appDir); err == nil || !strings.Contains(err.Error(), "symlink") || len(*calls) != 1 {
		t.Fatalf("symlink refusal failed: err=%v calls=%v", err, *calls)
	}
}

func TestDesktopBuildNotarizeEndToEnd(t *testing.T) {
	identity := "Developer ID Application: Example Corp (ABCD12345)"
	var plist string
	calls := fakeRunTool(t, func(name string, args []string) (string, error) {
		if name == "codesign" {
			if i := slices.Index(args, "--entitlements"); i >= 0 && i+1 < len(args) {
				plist = args[i+1]
			}
		}
		return "", nil
	})
	_, code, out := buildFixtureBundle(t, "Notar", "--notarize", "--sign", identity)
	if code != -1 {
		t.Fatalf("desktop build exited %d", code)
	}
	appDir, zipPath := filepath.Join(out, "Notar.app"), filepath.Join(out, "Notar.zip")
	assertCalls(t, *calls, []fakeToolCall{
		{"codesign", []string{"--force", "--deep", "--sign", identity, "--options", "runtime", "--timestamp", "--entitlements", plist, appDir}},
		{"xcrun", []string{"notarytool", "submit", zipPath, "--keychain-profile", "gofastr", "--wait"}},
		{"xcrun", []string{"stapler", "staple", appDir}},
	})
	if _, err := os.Stat(zipPath); err != nil {
		t.Fatalf("no distributed zip: %v", err)
	}
}

func TestDesktopBuildNotarizeFailsBuild(t *testing.T) {
	fakeRunTool(t, func(name string, _ []string) (string, error) {
		if name == "xcrun" {
			return "status: Rejected", errors.New("exit status 69")
		}
		return "", nil
	})
	out, code, _ := buildFixtureBundle(t, "FailNot", "--notarize", "--sign", "Developer ID Application: Example Corp (ABCD12345)")
	if code != 1 || !strings.Contains(out, "status: Rejected") {
		t.Fatalf("exit=%d out=%s", code, out)
	}
}

func TestSigningFailureKeepsTheUnsignedBundle(t *testing.T) {
	fakeRunTool(t, func(string, []string) (string, error) { return "no identity found", errors.New("exit status 1") })
	output, code, out := buildFixtureBundle(t, "Unsigned", "--sign", "Example Corp")
	if code != -1 || !strings.Contains(output, "stays unsigned") || !strings.Contains(output, "no identity found") {
		t.Fatalf("exit=%d out=%s", code, output)
	}
	if _, err := os.Stat(filepath.Join(out, "Unsigned.app", "Contents", "MacOS", "Unsigned")); err != nil {
		t.Errorf("bundle gone after signing failure: %v", err)
	}
}

func TestNotarizedZipCarriesTheStaple(t *testing.T) {
	fakeRunTool(t, func(name string, args []string) (string, error) {
		if name == "xcrun" && args[0] == "stapler" {
			return "", os.WriteFile(filepath.Join(args[len(args)-1], "Contents", "ticket"), []byte("stapled"), 0o600)
		}
		return "", nil
	})
	output, code, out := buildFixtureBundle(t, "Stapled", "--notarize", "--sign", "Developer ID Application: Example Corp (ABCD12345)")
	if code != -1 {
		t.Fatalf("desktop build exited %d\n%s", code, output)
	}
	zr := must(zip.OpenReader(filepath.Join(out, "Stapled.zip")))(t)
	defer zr.Close()
	for _, f := range zr.File {
		if f.Name == "Stapled.app/Contents/ticket" {
			return
		}
	}
	t.Fatal("distributed zip was written before the staple")
}

func buildArchFixture(t *testing.T, goarch string, extra ...string) string {
	t.Helper()
	t.Setenv("GOARCH", goarch)
	fixture := t.TempDir()
	clitest.WriteFileAll(t, filepath.Join(fixture, "go.mod"), "module deskfixture\n\ngo 1.21\n")
	clitest.WriteFileAll(t, filepath.Join(fixture, "main.go"), "package main\n\nimport (\n\t\"fmt\"\n\t\"runtime\"\n)\n\nfunc main() { fmt.Println(\"slice \" + runtime.GOARCH) }\n")
	t.Chdir(fixture)
	out := filepath.Join(fixture, "dist")
	args := append([]string{"--id", "dev.gofastr.arch", "--name", "Arch", "--pkg", ".", "-o", out}, extra...)
	if captured, code := verbOutput(t, func() { runDesktopBuildForOS(args, "darwin") }); code != -1 {
		t.Fatalf("desktop build exited %d:\n%s", code, captured)
	}
	return filepath.Join(out, "Arch.app", "Contents", "MacOS", "Arch")
}

func TestMacBuildDefaultIsUniversal(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("merging slices needs lipo, a macOS tool")
	}
	if out, err := exec.Command("lipo", "-info", "/usr/bin/true").CombinedOutput(); err != nil {
		t.Skipf("no working lipo on this host: %v\n%s", err, out)
	}
	exe := buildArchFixture(t, "")
	fat := must(macho.OpenFat(exe))(t)
	var cpus []macho.Cpu
	for _, a := range fat.Arches {
		cpus = append(cpus, a.Cpu)
	}
	_ = fat.Close()
	slices.Sort(cpus)
	if !slices.Equal(cpus, []macho.Cpu{macho.CpuAmd64, macho.CpuArm64}) {
		t.Fatalf("slices = %v", cpus)
	}
	verifyUniversalBundle(t, exe)
}

func verifyUniversalBundle(t *testing.T, exe string) {
	t.Helper()
	bundle := filepath.Dir(filepath.Dir(filepath.Dir(exe)))
	for _, arch := range []string{"arm64", "x86_64"} {
		if out, err := exec.Command("codesign", "--verify", "--strict", "--arch", arch, bundle).CombinedOutput(); err != nil {
			t.Errorf("%s slice does not verify: %v\n%s", arch, err, out)
		}
	}
	for flag, want := range map[string]string{"-arm64": "slice arm64", "-x86_64": "slice amd64"} {
		if exec.Command("arch", flag, "/usr/bin/true").Run() != nil {
			continue
		}
		if out, err := exec.Command("arch", flag, exe).CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != want {
			t.Errorf("arch %s ran %q (%v), want %q", flag, strings.TrimSpace(string(out)), err, want)
		}
	}
}

func TestMacBuildGOARCHPicksOneSlice(t *testing.T) {
	for goarch, want := range map[string]macho.Cpu{"arm64": macho.CpuArm64, "amd64": macho.CpuAmd64} {
		t.Run(goarch, func(t *testing.T) {
			calls := fakeRunTool(t, nil)
			f := must(macho.Open(buildArchFixture(t, goarch, "--no-sign")))(t)
			defer f.Close()
			if f.Cpu != want || len(*calls) != 0 {
				t.Fatalf("cpu=%v want=%v calls=%v", f.Cpu, want, *calls)
			}
		})
	}
}

func writeFakeBundle(t *testing.T, dir string) string {
	t.Helper()
	appDir := filepath.Join(dir, "Notes.app")
	writeFileMode(t, filepath.Join(appDir, "Contents", "MacOS", "Notes"), []byte("#!macho-bytes"), 0o755)
	writeFileMode(t, filepath.Join(appDir, "Contents", "Info.plist"), []byte("plist-bytes"), 0o644)
	writeFileMode(t, filepath.Join(appDir, "Contents", "Resources", "icon.icns"), []byte("icns-bytes"), 0o644)
	return appDir
}

func TestZipBundleRoundTripModes(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "Notes.zip")
	noErr(t, zipAppBundle(writeFakeBundle(t, dir), zipPath))
	r := must(zip.OpenReader(zipPath))(t)
	defer r.Close()
	want := []string{
		"Notes.app/", "Notes.app/Contents/", "Notes.app/Contents/Info.plist",
		"Notes.app/Contents/MacOS/", "Notes.app/Contents/MacOS/Notes",
		"Notes.app/Contents/Resources/", "Notes.app/Contents/Resources/icon.icns",
	}
	var names []string
	for _, f := range r.File {
		names = append(names, f.Name)
		checkZipBundleEntry(t, f)
	}
	if !slices.Equal(names, want) {
		t.Fatalf("entry names:\ngot  %v\nwant %v", names, want)
	}
}

func checkZipBundleEntry(t *testing.T, f *zip.File) {
	t.Helper()
	if f.ModifiedDate != 0 || f.ModifiedTime != 0 {
		t.Errorf("entry %s carries timestamp (%d/%d)", f.Name, f.ModifiedDate, f.ModifiedTime)
	}
	switch f.Name {
	case "Notes.app/Contents/MacOS/Notes":
		if f.Mode()&0o111 == 0 {
			t.Errorf("executable mode = %v", f.Mode())
		}
		rc := must(f.Open())(t)
		b := must(io.ReadAll(rc))(t)
		rc.Close()
		if string(b) != "#!macho-bytes" {
			t.Errorf("entry content = %q", b)
		}
	case "Notes.app/Contents/Info.plist", "Notes.app/Contents/Resources/icon.icns":
		if f.Mode()&0o111 != 0 {
			t.Errorf("entry %s mode = %v, want no exec bits", f.Name, f.Mode())
		}
	default:
		if !f.Mode().IsDir() {
			t.Errorf("entry %s is not a dir (%v)", f.Name, f.Mode())
		}
	}
}

func TestZipBundleRefusesSymlink(t *testing.T) {
	dir := t.TempDir()
	appDir := writeFakeBundle(t, dir)
	if err := os.Symlink(filepath.Join(appDir, "Contents", "Info.plist"), filepath.Join(appDir, "Contents", "MacOS", "lnk")); err != nil {
		t.Skipf("host cannot create symlinks: %v", err)
	}
	zipPath := filepath.Join(dir, "Notes.zip")
	if err := zipAppBundle(appDir, zipPath); err == nil || !strings.Contains(err.Error(), "symlink") || !strings.Contains(err.Error(), filepath.Join("MacOS", "lnk")) {
		t.Fatalf("unexpected symlink zip result: %v", err)
	}
	if _, err := os.Stat(zipPath); err == nil {
		t.Error("partial zip left behind after refusal")
	}
}

func TestZipBundleDeterministicBytes(t *testing.T) {
	dir := t.TempDir()
	appDir := writeFakeBundle(t, dir)
	a, b := filepath.Join(dir, "a.zip"), filepath.Join(dir, "b.zip")
	noErr(t, zipAppBundle(appDir, a))
	old := time.Now().Add(24 * time.Hour)
	noErr(t, os.Chtimes(filepath.Join(appDir, "Contents", "MacOS", "Notes"), old, old))
	noErr(t, zipAppBundle(appDir, b))
	if !bytes.Equal(must(os.ReadFile(a))(t), must(os.ReadFile(b))(t)) {
		t.Fatal("two zips of same tree differ")
	}
}
