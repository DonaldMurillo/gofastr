package desktopcmd

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/internal/fileperm/filepermtest"
)

func noErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func must[T any](v T, err error) func(*testing.T) T {
	return func(t *testing.T) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func writeFileMode(t *testing.T, path string, data []byte, mode os.FileMode) {
	t.Helper()
	noErr(t, os.MkdirAll(filepath.Dir(path), 0o700))
	noErr(t, os.WriteFile(path, data, mode))
}

func verbOutput(t *testing.T, fn func()) (string, int) {
	t.Helper()
	var code int
	out := clitest.CovT_capOutput(t, func() { code = clitest.CovT_capExit(t, fn) })
	return out, code
}

type fakeToolCall struct {
	name string
	args []string
}

func fakeRunTool(t *testing.T, fn func(name string, args []string) (string, error)) *[]fakeToolCall {
	t.Helper()
	calls := &[]fakeToolCall{}
	orig := runTool
	runTool = func(name string, args ...string) (string, error) {
		*calls = append(*calls, fakeToolCall{name, slices.Clone(args)})
		if fn != nil {
			return fn(name, args)
		}
		return "", nil
	}
	t.Cleanup(func() { runTool = orig })
	return calls
}

func assertCalls(t *testing.T, got, want []fakeToolCall) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("tool calls:\ngot  %v\nwant %v", got, want)
	}
	for i := range got {
		if got[i].name != want[i].name || !slices.Equal(got[i].args, want[i].args) {
			t.Fatalf("call %d:\ngot  %s %v\nwant %s %v", i, got[i].name, got[i].args, want[i].name, want[i].args)
		}
	}
}

func desktopFixtureApp(t *testing.T, dir string) {
	t.Helper()
	clitest.WriteFileAll(t, filepath.Join(dir, "go.mod"), "module deskfixture\n\ngo 1.21\n")
	clitest.WriteFileAll(t, filepath.Join(dir, "main.go"), "package main\n\nimport \"fmt\"\n\nfunc main() { fmt.Println(\"desktop fixture\") }\n")
}

func buildFixtureBundle(t *testing.T, name string, extra ...string) (string, int, string) {
	t.Helper()
	t.Setenv("GOARCH", "arm64")
	fixture := t.TempDir()
	desktopFixtureApp(t, fixture)
	t.Chdir(fixture)
	out := filepath.Join(fixture, "dist")
	id := "dev.gofastr." + strings.ToLower(strings.ReplaceAll(name, " ", ""))
	args := append([]string{"--id", id, "--name", name, "--pkg", ".", "-o", out}, extra...)
	captured, code := verbOutput(t, func() { runDesktopBuildForOS(args, "darwin") })
	return captured, code, out
}

func runFlags(t *testing.T, args []string) desktopRunFlags {
	t.Helper()
	return must(parseDesktopRunFlags(args))(t)
}

func buildFlags(t *testing.T, args []string) desktopBuildFlags {
	t.Helper()
	return must(parseDesktopBuildFlags(args))(t)
}

func typesFlags(t *testing.T, args []string) desktopTypesFlags {
	t.Helper()
	return must(parseDesktopTypesFlags(args))(t)
}

func refusedDesktopBuild(t *testing.T, targetOS, want string, flags ...string) {
	t.Helper()
	calls := fakeRunTool(t, nil)
	wd := t.TempDir()
	t.Chdir(wd)
	args := append([]string{"--id", "dev.gofastr.x", "--pkg", "./does/not/exist"}, flags...)
	out, code := verbOutput(t, func() { runDesktopBuildForOS(args, targetOS) })
	if code != 1 || !strings.Contains(out, want) {
		t.Fatalf("exit = %d, want 1 and %q:\n%s", code, want, out)
	}
	if len(*calls) != 0 {
		t.Fatalf("tools ran before refusal: %v", *calls)
	}
	if _, err := os.Stat(filepath.Join(wd, "dist")); err == nil {
		t.Fatal("dist/ created before refusal")
	}
}

func TestDesktopRunFlagParsing(t *testing.T) {
	f := runFlags(t, []string{"--dir", "/tmp/proj", "--pkg=./cmd/app", "--watch"})
	if f.dir != "/tmp/proj" || f.pkg != "./cmd/app" || !f.watch {
		t.Fatalf("flags = %+v", f)
	}
	def := runFlags(t, nil)
	if def.dir != "." || def.pkg != "." || def.watch {
		t.Fatalf("defaults = %+v", def)
	}
}

func TestDesktopFlagsRefuseTypos(t *testing.T) {
	for _, args := range [][]string{{"--dir", "--watch"}, {"--wach"}, {"proj"}} {
		if _, err := parseDesktopRunFlags(args); err == nil {
			t.Errorf("run %q accepted", args)
		}
	}
	for _, args := range [][]string{{"--id", "--no-sign"}, {"--id=a.b", "--sing=x"}, {"--notarize=false"}} {
		if _, err := parseDesktopBuildFlags(args); err == nil {
			t.Errorf("build %q accepted", args)
		}
	}
	if _, err := parseDesktopTypesFlags([]string{"--out", "--pkg", "x"}); err == nil {
		t.Error("types --out --pkg accepted")
	}
	if f := buildFlags(t, []string{"--format="}); !f.formatSet {
		t.Error("empty --format= no longer counts as set")
	}
}

func TestDesktopBuildIDValidation(t *testing.T) {
	for _, bad := range []string{"", "nodot", "has space", "a/b", strings.Repeat("x", 254)} {
		if err := validateDesktopID(bad); err == nil {
			t.Fatalf("id %q accepted", bad)
		}
	}
	for _, good := range []string{"dev.gofastr.notes", "a.b", "Dev.Notes-1"} {
		noErr(t, validateDesktopID(good))
	}
}

func TestDesktopBuildNameValidation(t *testing.T) {
	for _, bad := range []string{"", "a/b", "a\\b", "line\nbreak", strings.Repeat("n", 65)} {
		if err := validateDesktopName(bad); err == nil {
			t.Fatalf("name %q accepted", bad)
		}
	}
	noErr(t, validateDesktopName("Notes & Co"))
}

func TestDesktopBuildRejectsBadIDBeforeBuilding(t *testing.T) {
	t.Chdir(t.TempDir())
	out, code := verbOutput(t, func() {
		runDesktopBuild([]string{"--id", "no-dot", "--pkg", "./does/not/exist"})
	})
	if code != 1 || !strings.Contains(out, "reverse-DNS") {
		t.Fatalf("exit = %d, out:\n%s", code, out)
	}
	if _, err := os.Stat("dist"); err == nil {
		t.Fatal("dist/ created for invalid --id")
	}
}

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
		{"zip with an over-long version", "windows", []string{"--zip", "--version=1.0.0-" + strings.Repeat("a", 60)}, "to build an update archive with --zip"},
	} {
		t.Run(tc.name, func(t *testing.T) { refusedDesktopBuild(t, tc.targetOS, tc.want, tc.args...) })
	}
}

func TestDesktopBuildProducesBundleLayout(t *testing.T) {
	_, code, out := buildFixtureBundle(t, "Fixture Notes & Co", "--id", "dev.gofastr.fixture", "--version", "0.2.0")
	if code != -1 {
		t.Fatalf("desktop build exited %d", code)
	}
	appDir := filepath.Join(out, "Fixture Notes & Co.app")
	for _, rel := range []string{"Contents/Info.plist", "Contents/PkgInfo", "Contents/Resources/icon.icns"} {
		if _, err := os.Stat(filepath.Join(appDir, rel)); err != nil {
			t.Fatalf("bundle missing %s: %v", rel, err)
		}
	}
	filepermtest.AssertMode(t, filepath.Join(appDir, "Contents", "MacOS", "Fixture Notes & Co"), 0o755)
	if string(must(os.ReadFile(filepath.Join(appDir, "Contents", "PkgInfo")))(t)) != "APPL????" {
		t.Fatal("unexpected PkgInfo")
	}
	checkBundlePlistAndICNS(t, appDir)
}

func checkBundlePlistAndICNS(t *testing.T, appDir string) {
	t.Helper()
	plistBytes := must(os.ReadFile(filepath.Join(appDir, "Contents", "Info.plist")))(t)
	keys := parsePlistKeys(t, plistBytes)
	for k, want := range map[string]string{
		"CFBundleName": "Fixture Notes & Co", "CFBundleIdentifier": "dev.gofastr.fixture",
		"CFBundleExecutable": "Fixture Notes & Co", "CFBundlePackageType": "APPL",
		"CFBundleIconFile": "icon", "CFBundleShortVersionString": "0.2.0", "CFBundleVersion": "0.2.0",
		"LSMinimumSystemVersion": "12.0", "LSApplicationCategoryType": "public.app-category.productivity",
	} {
		if keys[k] != want {
			t.Errorf("plist %s = %q, want %q", k, keys[k], want)
		}
	}
	if !strings.Contains(string(plistBytes), "NSAllowsLocalNetworking") || !strings.Contains(string(plistBytes), "NSHighResolutionCapable") {
		t.Error("plist missing ATS / HiDPI keys")
	}
	entries := parseICNS(t, must(os.ReadFile(filepath.Join(appDir, "Contents", "Resources", "icon.icns")))(t))
	if len(entries) != len(icnsEntries) {
		t.Fatalf("icns entries = %d, want %d", len(entries), len(icnsEntries))
	}
	for _, e := range entries {
		if !bytes.HasPrefix(e.payload, []byte("\x89PNG\r\n\x1a\n")) {
			t.Errorf("entry %s payload is not a PNG", e.typ)
		}
	}
}

func parsePlistKeys(t *testing.T, b []byte) map[string]string {
	t.Helper()
	dec, out, depth, lastKey := xml.NewDecoder(bytes.NewReader(b)), map[string]string{}, 0, ""
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		depth, lastKey = stepPlistToken(t, dec, tok, out, depth, lastKey)
	}
	if len(out) == 0 {
		t.Fatal("no plist keys decoded")
	}
	return out
}

func stepPlistToken(t *testing.T, dec *xml.Decoder, tok xml.Token, out map[string]string, depth int, lastKey string) (int, string) {
	t.Helper()
	switch el := tok.(type) {
	case xml.StartElement:
		return stepPlistStart(t, dec, el, out, depth, lastKey)
	case xml.EndElement:
		if el.Name.Local == "dict" {
			depth--
		}
	}
	return depth, lastKey
}

func stepPlistStart(t *testing.T, dec *xml.Decoder, el xml.StartElement, out map[string]string, depth int, lastKey string) (int, string) {
	t.Helper()
	switch el.Name.Local {
	case "dict":
		return depth + 1, lastKey
	case "key":
		var s string
		noErr(t, dec.DecodeElement(&s, &el))
		if depth == 1 {
			return depth, s
		}
	case "string":
		var s string
		noErr(t, dec.DecodeElement(&s, &el))
		if depth == 1 && lastKey != "" {
			out[lastKey] = s
			return depth, ""
		}
	case "true", "false":
		if depth == 1 && lastKey != "" {
			out[lastKey] = el.Name.Local
			return depth, ""
		}
	}
	return depth, lastKey
}

type icnsEntryParsed struct {
	typ     string
	payload []byte
}

func parseICNS(t *testing.T, b []byte) []icnsEntryParsed {
	t.Helper()
	if string(b[:4]) != "icns" || int(binary.BigEndian.Uint32(b[4:8])) != len(b) {
		t.Fatalf("invalid icns header (%q, len=%d)", b[:4], len(b))
	}
	var entries []icnsEntryParsed
	for p := 8; p < len(b); {
		if p+8 > len(b) {
			t.Fatalf("truncated entry header at %d", p)
		}
		typ, length := string(b[p:p+4]), int(binary.BigEndian.Uint32(b[p+4:p+8]))
		if length < 8 || p+length > len(b) {
			t.Fatalf("entry %s bad length %d at %d", typ, length, p)
		}
		entries = append(entries, icnsEntryParsed{typ: typ, payload: b[p+8 : p+length]})
		p += length
	}
	return entries
}

func TestBuildWindowsICOEmitsFourPNGFrames(t *testing.T) {
	source := image.NewNRGBA(image.Rect(0, 0, 4, 3))
	for y := range source.Bounds().Dy() {
		for x := range source.Bounds().Dx() {
			source.SetNRGBA(x, y, color.NRGBA{R: uint8(x * 40), G: uint8(y * 60), A: 0xff})
		}
	}
	var pngBytes bytes.Buffer
	noErr(t, png.Encode(&pngBytes, source))
	ico := must(buildWindowsICO(pngBytes.Bytes()))(t)
	if len(ico) < 6 || binary.LittleEndian.Uint16(ico[0:2]) != 0 || binary.LittleEndian.Uint16(ico[2:4]) != 1 {
		t.Fatalf("ICO header = %x", ico[:cli.Min(len(ico), 6)])
	}
	count := int(binary.LittleEndian.Uint16(ico[4:6]))
	if count != 4 || len(ico) < 6+count*16 {
		t.Fatalf("ICO frame count = %d, length = %d", count, len(ico))
	}
	for i, wantSize := range []int{16, 32, 48, 256} {
		checkICOFrame(t, ico, count, i, wantSize)
	}
}

func checkICOFrame(t *testing.T, ico []byte, count, i, wantSize int) {
	t.Helper()
	entry := 6 + i*16
	w, h := int(ico[entry]), int(ico[entry+1])
	if wantSize == 256 {
		w, h = 256, 256
	}
	if w != wantSize || h != wantSize {
		t.Errorf("frame %d size = %dx%d, want %dx%d", i, w, h, wantSize, wantSize)
	}
	length, offset := int(binary.LittleEndian.Uint32(ico[entry+8:entry+12])), int(binary.LittleEndian.Uint32(ico[entry+12:entry+16]))
	if length <= 0 || offset < 6+count*16 || offset+length > len(ico) {
		t.Fatalf("frame %d invalid range %d:%d", i, offset, offset+length)
	}
	frame := must(png.Decode(bytes.NewReader(ico[offset : offset+length])))(t)
	if frame.Bounds().Dx() != wantSize || frame.Bounds().Dy() != wantSize {
		t.Errorf("frame %d PNG size = %v, want %dx%d", i, frame.Bounds(), wantSize, wantSize)
	}
}

func TestNonSquareIconIsCroppedNotStretched(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 300, 100))
	for y := range 100 {
		for x := range 300 {
			c := color.NRGBA{R: 255, A: 255}
			if x >= 100 && x < 200 {
				c = color.NRGBA{B: 255, A: 255}
			}
			src.Set(x, y, c)
		}
	}
	var in bytes.Buffer
	noErr(t, png.Encode(&in, src))
	checkCorner := func(t *testing.T, frame []byte) {
		t.Helper()
		img := must(png.Decode(bytes.NewReader(frame)))(t)
		if r, _, b, _ := img.At(0, 0).RGBA(); r > b {
			t.Fatal("non-square icon was stretched, not center-cropped")
		}
	}
	t.Run("ico", func(t *testing.T) {
		ico := must(buildWindowsICO(in.Bytes()))(t)
		size, offset := binary.LittleEndian.Uint32(ico[14:]), binary.LittleEndian.Uint32(ico[18:])
		checkCorner(t, ico[offset:offset+size])
	})
	t.Run("icns", func(t *testing.T) {
		icns := must(buildICNS(in.Bytes()))(t)
		size := binary.BigEndian.Uint32(icns[12:16])
		checkCorner(t, icns[16:8+size])
	})
}

func TestDesktopBuildDefaultsNameFromID(t *testing.T) {
	f := buildFlags(t, []string{"--id=dev.gofastr.desktop-notes"})
	if f.name != "" || f.out != "dist" || f.version != "0.1.0" || f.pkg != "." {
		t.Fatalf("build defaults = %+v", f)
	}
}

func TestDesktopTypesFlagParsing(t *testing.T) {
	f := typesFlags(t, []string{"--pkg", "./internal/testapps/desktop-notes", "--out=/tmp/x.d.ts"})
	if f.pkg != "./internal/testapps/desktop-notes" || f.out != "/tmp/x.d.ts" {
		t.Fatalf("flags = %+v", f)
	}
	def := typesFlags(t, nil)
	if def.pkg != "." || def.out != "desktop.d.ts" {
		t.Fatalf("defaults = %+v", def)
	}
}

func TestDesktopBuildSignFlagParsing(t *testing.T) {
	if f := buildFlags(t, []string{"--id=dev.gofastr.x", "--sign=Developer ID Application: Example"}); f.sign != "Developer ID Application: Example" || f.noSign {
		t.Fatalf("sign flags = %+v", f)
	}
	if f := buildFlags(t, []string{"--id=dev.gofastr.x", "--sign", "adhoc-test"}); f.sign != "adhoc-test" {
		t.Fatalf("space-separated --sign = %q", f.sign)
	}
	if f := buildFlags(t, []string{"--id=dev.gofastr.x", "--no-sign"}); !f.noSign || f.sign != "" {
		t.Fatalf("no-sign flags = %+v", f)
	}
	if f := buildFlags(t, []string{"--id=dev.gofastr.x"}); f.noSign || f.sign != "" {
		t.Fatalf("defaults = %+v", f)
	}
}

func TestDesktopBuildAdhocSignsBundle(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("codesign ad-hoc check is darwin-only")
	}
	if _, err := exec.LookPath("codesign"); err != nil {
		t.Skip("no codesign on this host")
	}
	_, code, out := buildFixtureBundle(t, "Signed")
	if code != -1 {
		t.Fatalf("desktop build exited %d", code)
	}
	verify := exec.Command("codesign", "-dv", filepath.Join(out, "Signed.app"))
	var stderr bytes.Buffer
	verify.Stderr = &stderr
	noErr(t, verify.Run())
	if !strings.Contains(stderr.String(), "Signature=adhoc") {
		t.Fatalf("bundle is not ad-hoc signed:\n%s", stderr.String())
	}
}

func renderTestPlist(scheme string) string {
	return string(renderInfoPlist(infoPlistValues{
		Name: "Notes", DisplayName: "Notes", Identifier: "dev.gofastr.notes",
		Executable: "Notes", ShortVersion: "0.1.0", Version: "0.1.0", Scheme: scheme,
	}))
}

func TestInfoPlistEmitsURLTypesForScheme(t *testing.T) {
	plist := renderTestPlist("notes")
	for _, want := range []string{"<key>CFBundleURLTypes</key>", "<key>CFBundleURLName</key>", "<string>dev.gofastr.notes</string>", "<key>CFBundleURLSchemes</key>", "<string>notes</string>"} {
		if !strings.Contains(plist, want) {
			t.Fatalf("plist missing %q:\n%s", want, plist)
		}
	}
}

func TestInfoPlistOmitsURLTypesWithoutScheme(t *testing.T) {
	if plist := renderTestPlist(""); strings.Contains(plist, "CFBundleURLTypes") {
		t.Fatalf("plist without scheme mentions CFBundleURLTypes:\n%s", plist)
	}
}

func TestInfoPlistSchemeIsXMLEscaped(t *testing.T) {
	plist := renderTestPlist("a<b&c")
	if strings.Contains(plist, "<string>a<b&c</string>") || !strings.Contains(plist, "<string>a&lt;b&amp;c</string>") {
		t.Fatalf("scheme escaping failed:\n%s", plist)
	}
}

func TestParseLaunchArgs(t *testing.T) {
	got := must(parseLaunchArgs("desktop  --profile=work"))(t)
	if !slices.Equal(got, []string{"desktop", "--profile=work"}) {
		t.Fatalf("parseLaunchArgs = %q", got)
	}
	for _, bad := range []string{" ", "desk\x00top", "a\x1bb", strings.Repeat("a ", 17), strings.Repeat("x", 257), "\xff"} {
		if _, err := parseLaunchArgs(bad); err == nil {
			t.Errorf("parseLaunchArgs(%q) accepted", bad)
		}
	}
}

func TestExtraLinkerFlags(t *testing.T) {
	extra := must(extraLinkerFlags(desktopBuildFlags{launchArgs: "desktop", ldflags: "-X main.version=1.2.3"}))(t)
	if !strings.Contains(extra, "-X "+builtLaunchArgsVar+"=") || !strings.HasSuffix(extra, " -X main.version=1.2.3") {
		t.Fatalf("extraLinkerFlags = %q", extra)
	}
	if _, err := extraLinkerFlags(desktopBuildFlags{ldflags: "-X a=b\n-H x"}); err == nil {
		t.Fatal("control byte in --ldflags accepted")
	}
	if extra, _ := extraLinkerFlags(desktopBuildFlags{}); extra != "" {
		t.Fatalf("no flags gave %q", extra)
	}
}

//gofastr:test-reads battery/desktop/
func TestLaunchArgsStampReachesBattery(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a binary")
	}
	extra := must(extraLinkerFlags(desktopBuildFlags{launchArgs: "desktop --profile=work", ldflags: "-s", scheme: "notes"}))(t)
	bin := clitest.TestExecutablePath(filepath.Join(t.TempDir(), "launchmain"))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	build := exec.CommandContext(ctx, "go", "build", "-ldflags", strings.TrimSpace(extra), "-o", bin, "./testdata/launchmain")
	build.Env = append(build.Environ(), "CGO_ENABLED=0")
	build.WaitDelay = 10 * time.Second
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{nil, `["desktop","--profile=work"]`},
		{[]string{"serve"}, `["serve"]`},
		{[]string{"notes://n/1"}, `["desktop","--profile=work","notes://n/1"]`},
	} {
		run := exec.CommandContext(ctx, bin, tc.args...)
		run.WaitDelay = 10 * time.Second
		if got := strings.TrimSpace(string(must(run.Output())(t))); got != tc.want {
			t.Fatalf("args %v = %s, want %s", tc.args, got, tc.want)
		}
	}
}

func TestFailedRunRemovesBuildDir(t *testing.T) {
	if os.Getenv("GOFASTR_TEST_FAILED_RUN") == "1" {
		runDesktopRun([]string{"--dir", os.Getenv("GOFASTR_TEST_PROJECT")})
		return
	}
	dir := t.TempDir()
	projectDir := filepath.Join(dir, "project")
	writeFileMode(t, filepath.Join(projectDir, "go.mod"), []byte("module test.invalid/broken\n\ngo 1.26\n"), 0o600)
	writeFileMode(t, filepath.Join(projectDir, "main.go"), []byte("package main\nfunc main( broken"), 0o600)
	child := exec.Command(os.Args[0], "-test.run=^TestFailedRunRemovesBuildDir$")
	child.Env = append(os.Environ(), "GOFASTR_TEST_FAILED_RUN=1", "GOFASTR_TEST_PROJECT="+projectDir, "TMPDIR="+dir, "TMP="+dir, "TEMP="+dir)
	output, err := child.CombinedOutput()
	if err == nil || !strings.Contains(string(output), "Build failed:") {
		t.Fatalf("expected build failure cleanup path: %v\n%s", err, output)
	}
	if leftovers := must(filepath.Glob(filepath.Join(dir, "gofastr-dev-server-*")))(t); len(leftovers) != 0 {
		t.Fatalf("failed run left build directories: %v", leftovers)
	}
}

func TestFailedTypesRemovesStaging(t *testing.T) {
	if os.Getenv("GOFASTR_TEST_FAILED_TYPES") == "1" {
		runDesktopTypes([]string{"--out", os.Getenv("GOFASTR_TEST_TYPES_OUT")})
		return
	}
	for _, tc := range []struct{ name, source, message string }{
		{"build", "package main\nfunc main( broken", "Build failed"},
		{"run", "package main\nimport \"os\"\nfunc main(){os.Exit(1)}", "App run failed"},
		{"decode", "package main\nimport \"fmt\"\nfunc main(){fmt.Print(\"not JSON\")}", "Manifest output is not JSON"},
		{"write", "package main\nimport \"fmt\"\nfunc main(){fmt.Print(\"{}\")}", "Write "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			projectDir := filepath.Join(dir, "project")
			writeFileMode(t, filepath.Join(projectDir, "go.mod"), []byte("module test.invalid/types\n\ngo 1.26\n"), 0o600)
			writeFileMode(t, filepath.Join(projectDir, "main.go"), []byte(tc.source), 0o600)
			child := exec.Command(os.Args[0], "-test.run=^TestFailedTypesRemovesStaging$")
			child.Dir = projectDir
			child.Env = append(os.Environ(), "GOFASTR_TEST_FAILED_TYPES=1", "GOFASTR_TEST_TYPES_OUT="+filepath.Join(dir, "missing", "desktop.d.ts"), "TMPDIR="+dir, "TMP="+dir, "TEMP="+dir)
			output, err := child.CombinedOutput()
			if err == nil || !strings.Contains(string(output), tc.message) {
				t.Fatalf("expected %s failure: %v\n%s", tc.name, err, output)
			}
			if leftovers := must(filepath.Glob(filepath.Join(dir, "gofastr-desktop-types-*")))(t); len(leftovers) != 0 {
				t.Fatalf("failed types left staging directories: %v", leftovers)
			}
		})
	}
}

func TestDesktopTypesAgainstExample(t *testing.T) {
	if testing.Short() {
		t.Skip("desktop types e2e: compiles internal/testapps/desktop-notes")
	}
	t.Chdir(must(filepath.Abs(filepath.Join("..", "..", "..", "..")))(t))
	out := filepath.Join(t.TempDir(), "desktop-notes.d.ts")
	if _, code := verbOutput(t, func() {
		runDesktopTypes([]string{"--pkg", "./internal/testapps/desktop-notes", "--out", out})
	}); code != -1 {
		t.Fatalf("desktop types exited %d", code)
	}
	dts := string(must(os.ReadFile(out))(t))
	for _, want := range []string{"systeminfo", "cpuCount", "clipboard", "writeText", "window", "declare global"} {
		if !strings.Contains(dts, want) {
			t.Errorf(".d.ts missing %q", want)
		}
	}
}

func TestWindowsVersionsUseCoreNumbers(t *testing.T) {
	for _, version := range []string{"1.2.3-rc.1.2", "1.2.3-rc.1", "1.2.3+build.123.456", "1.2.3-rc.1+build.42"} {
		if parts, err := windowsVersionParts(version); err != nil || parts != [4]uint16{1, 2, 3, 0} {
			t.Errorf("windowsVersionParts(%q) = %v, %v; want [1 2 3 0]", version, parts, err)
		}
	}
	for _, version := range []string{"1.2.3-", "1.2.3+", "1.2.3-01", "1.65536.3-rc.1", "1.2.3.4.5"} {
		if _, err := windowsVersionParts(version); err == nil {
			t.Errorf("invalid or overflowing version %q accepted", version)
		}
	}
}

func TestReleaseOutputNeedsValue(t *testing.T) {
	for _, args := range [][]string{{"-o"}, {"-o", "--help"}, {"--out", "--key=x"}} {
		for _, verb := range []string{"keygen", "feed"} {
			t.Run(verb+args[0], func(t *testing.T) {
				_, code := verbOutput(t, func() {
					if verb == "keygen" {
						parseDesktopKeygenFlags(args)
					} else {
						parseDesktopFeedFlags(args)
					}
				})
				if code != 2 {
					t.Errorf("%s %v exited %d, want refusal", verb, args, code)
				}
			})
		}
	}
}

func previousBundle(t *testing.T) (out string, intact func() error) {
	t.Helper()
	out = t.TempDir()
	sentinel := filepath.Join(out, "Notes.app", "Contents", "MacOS", "Notes")
	const successfulBuild = "previous successful build"
	writeFileMode(t, sentinel, []byte(successfulBuild), 0o600)
	return out, func() error {
		data, err := os.ReadFile(sentinel)
		if err != nil {
			return err
		}
		if string(data) != successfulBuild {
			return errors.New("the bundle executable was rewritten")
		}
		return nil
	}
}
