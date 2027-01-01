//gofastr:test-reads battery/desktop/

package desktopcmd

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"debug/elf"
	"debug/macho"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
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
		{"mic-usage on linux", "linux", []string{"--mic-usage=Record"}, "are macOS build flags"},
		{"camera-usage on windows", "windows", []string{"--camera-usage=Scan"}, "are macOS build flags"},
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

func TestDesktopBuildWritesUsageSentences(t *testing.T) {
	mic, camera := "Record voice notes & memos", "Scan <labels>"
	fakeRunTool(t, nil)
	captured, code, out := buildFixtureBundle(t, "Media", "--mic-usage", mic, "--camera-usage="+camera)
	if code != -1 || strings.Contains(captured, "--entitlements") {
		t.Fatalf("desktop build exited %d:\n%s", code, captured)
	}
	keys := parsePlistKeys(t, must(os.ReadFile(filepath.Join(out, "Media.app", "Contents", "Info.plist")))(t))
	if keys["NSMicrophoneUsageDescription"] != mic || keys["NSCameraUsageDescription"] != camera {
		t.Fatalf("usage sentences = %q, %q", keys["NSMicrophoneUsageDescription"], keys["NSCameraUsageDescription"])
	}
	if plist := renderTestPlist(""); strings.Contains(plist, "UsageDescription") {
		t.Fatalf("plist without the flags has a usage sentence:\n%s", plist)
	}
}

func TestDesktopBuildNamesMissingMediaEntitlements(t *testing.T) {
	const mic, camera = "com.apple.security.device.audio-input", "com.apple.security.device.camera"
	for _, c := range []struct {
		name        string
		flags       desktopBuildFlags
		mic, camera bool
	}{
		{"both", desktopBuildFlags{micUsage: "a", cameraUsage: "b"}, true, true},
		{"microphone", desktopBuildFlags{micUsage: "a"}, true, false},
		{"own entitlements", desktopBuildFlags{micUsage: "a", cameraUsage: "b", entitlements: "e.plist"}, false, false},
		{"neither", desktopBuildFlags{}, false, false},
	} {
		out, _ := verbOutput(t, func() { warnMissingMediaEntitlements(c.flags) })
		if strings.Contains(out, mic) != c.mic || strings.Contains(out, camera) != c.camera {
			t.Errorf("%s: %q", c.name, out)
		}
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
	t.Setenv(desktop.DataDirEnv, t.TempDir())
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

func testLinuxPNG(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	noErr(t, png.Encode(&b, image.NewNRGBA(image.Rect(0, 0, 2, 2))))
	return b.Bytes()
}

func linuxArchiveFixture(t *testing.T) (desktopBuildFlags, string, []linuxArchiveEntry) {
	t.Helper()
	exe := filepath.Join(t.TempDir(), "app")
	writeFileMode(t, exe, []byte("#!/bin/sh\nprintf '%s\\000' \"$@\"\n"), 0o700)
	f := desktopBuildFlags{id: "dev.example.notes", version: "1.2.3", format: "tar.gz"}
	entries := must(linuxBundleEntries(f, ` Notes 100% "$HOME" & Co `, "amd64", exe, testLinuxPNG(t)))(t)
	return f, exe, entries
}

func decodeLinuxArchive(t *testing.T, data []byte) ([]*tar.Header, map[string][]byte) {
	t.Helper()
	gz := must(gzip.NewReader(bytes.NewReader(data)))(t)
	defer gz.Close()
	if gz.Name != "" || gz.Comment != "" || !gz.ModTime.IsZero() {
		t.Fatalf("gzip carries unstable metadata: %+v", gz.Header)
	}
	tr, headers, contents := tar.NewReader(gz), []*tar.Header{}, map[string][]byte{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return headers, contents
		}
		noErr(t, err)
		headers = append(headers, h)
		contents[h.Name] = must(io.ReadAll(tr))(t)
	}
}

func TestDesktopBuildRejectsUnsupportedFormat(t *testing.T) {
	for _, tc := range []struct{ target, format string }{{"linux", "rpm"}, {"linux", ""}, {"darwin", "tar.gz"}, {"windows", "tar.gz"}, {"darwin", "executable"}} {
		t.Run(tc.target+"/"+tc.format, func(t *testing.T) {
			output := filepath.Join(t.TempDir(), "not-created")
			text, code := verbOutput(t, func() {
				runDesktopBuildForOS([]string{"--id=dev.example.notes", "--pkg=./missing", "--format=" + tc.format, "-o=" + output}, tc.target)
			})
			if code != 1 || !strings.Contains(text, "--format") {
				t.Fatalf("unsupported format not refused: exit=%d output=%s", code, text)
			}
			if _, err := os.Stat(output); !os.IsNotExist(err) {
				t.Fatalf("output changed before format validation: %v", err)
			}
		})
	}
}

func TestLinuxArchiveDeterministic(t *testing.T) {
	f, exe, entries := linuxArchiveFixture(t)
	root := must(linuxBundleRoot(f, "Notes", "amd64"))(t)
	var first, second bytes.Buffer
	noErr(t, writeLinuxArchive(&first, root, entries))
	old := time.Now().Add(-24 * time.Hour)
	noErr(t, os.Chtimes(exe, old, old))
	slices.Reverse(entries)
	noErr(t, writeLinuxArchive(&second, root, entries))
	if !bytes.Equal(first.Bytes(), second.Bytes()) {
		t.Fatal("same payload differs by source timestamp or input order")
	}
	headers, contents := decodeLinuxArchive(t, first.Bytes())
	checkLinuxArchiveHeaders(t, root, headers)
	checkLinuxArchiveManifestAndDesktop(t, f, root, contents)
}

func checkLinuxArchiveHeaders(t *testing.T, root string, headers []*tar.Header) {
	t.Helper()
	want := []string{"README.txt", "bin/dev.example.notes", "dev.example.notes.desktop.in", "icon.png", "launch.sh", "manifest.json"}
	var got []string
	for _, h := range headers {
		rel := strings.TrimPrefix(h.Name, root+"/")
		got = append(got, rel)
		if h.Typeflag != tar.TypeReg || h.Uid != 0 || h.Gid != 0 || h.Uname != "" || h.Gname != "" || !h.ModTime.Equal(time.Unix(0, 0)) || !h.AccessTime.IsZero() || !h.ChangeTime.IsZero() {
			t.Errorf("non-deterministic metadata: %+v", h)
		}
		mode := int64(0o644)
		if rel == "launch.sh" || rel == "bin/dev.example.notes" {
			mode = 0o755
		}
		if h.Mode != mode {
			t.Errorf("%s mode %o, want %o", rel, h.Mode, mode)
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("archive payload %v, want %v", got, want)
	}
}

func checkLinuxArchiveManifestAndDesktop(t *testing.T, f desktopBuildFlags, root string, contents map[string][]byte) {
	t.Helper()
	var manifest linuxBundleManifest
	noErr(t, json.Unmarshal(contents[root+"/manifest.json"], &manifest))
	if manifest.SchemaVersion != 1 || manifest.Platform != "linux-amd64" || manifest.EntryPoint != "launch.sh" || manifest.ID != f.id || manifest.Version != f.version || len(manifest.Files) != 5 {
		t.Fatalf("manifest: %+v", manifest)
	}
	for _, entry := range manifest.Files {
		data, ok := contents[root+"/"+entry.Path]
		sum := sha256.Sum256(data)
		if !ok || entry.Size != int64(len(data)) || entry.SHA256 != hex.EncodeToString(sum[:]) {
			t.Errorf("manifest mismatch: %+v", entry)
		}
	}
	desktop := string(contents[root+"/dev.example.notes.desktop.in"])
	if !strings.Contains(desktop, `Name=\sNotes\s100%\s"$HOME"\s&\sCo\s`+"\n") || !strings.Contains(desktop, "Exec=\"@BUNDLE_ROOT@/launch.sh\"\n") {
		t.Fatalf("desktop escaping: %s", desktop)
	}
	for _, forbidden := range []string{"MimeType=", "DBusActivatable=", "%u", "%U"} {
		if strings.Contains(desktop, forbidden) {
			t.Errorf("template claims unsupported activation: %q", forbidden)
		}
	}
}

func TestLinuxArchiveRejectsPaths(t *testing.T) {
	for _, name := range []string{"../escape", "/absolute", "a/../../escape", "a\\b", "a//b", ".", "a/./b"} {
		var b bytes.Buffer
		if err := writeLinuxArchive(&b, "bundle", []linuxArchiveEntry{{Name: name, Mode: 0o644, Data: []byte("x")}}); err == nil || b.Len() != 0 {
			t.Errorf("unsafe entry %q: err=%v len=%d", name, err, b.Len())
		}
	}
	for _, root := range []string{"../escape", "/absolute", "a/b", "a\\b", "."} {
		if err := writeLinuxArchive(&bytes.Buffer{}, root, nil); err == nil {
			t.Errorf("unsafe root %q accepted", root)
		}
	}
	for _, entries := range [][]linuxArchiveEntry{{{Name: "file", Mode: 0o777}}, {{Name: "same", Mode: 0o644}, {Name: "same", Mode: 0o644}}} {
		if err := writeLinuxArchive(&bytes.Buffer{}, "bundle", entries); err == nil {
			t.Fatal("duplicate/mode accepted")
		}
	}
}

func TestLinuxArchiveRejectsSymlinkSource(t *testing.T) {
	_, exe, entries := linuxArchiveFixture(t)
	link := filepath.Join(filepath.Dir(exe), "link")
	if err := os.Symlink(exe, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	for i := range entries {
		if entries[i].Source != "" {
			entries[i].Source = link
		}
	}
	if err := writeLinuxArchive(&bytes.Buffer{}, "bundle", entries); err == nil {
		t.Fatal("symlink source archived")
	}
}

func TestLinuxArchiveMetadataValidation(t *testing.T) {
	f := desktopBuildFlags{id: "dev.example.notes", version: "1.2.3"}
	for _, version := range []string{"", "../../escape", "1\nExec=bad", "1/2", "-1", strings.Repeat("1", 65)} {
		bad := f
		bad.version = version
		if _, err := linuxBundleRoot(bad, "Notes", "amd64"); err == nil {
			t.Errorf("version %q accepted", version)
		}
	}
	for _, id := range []string{"../escape", "a/b", "a\\b", "...", strings.Repeat("a", 250) + ".b"} {
		bad := f
		bad.id = id
		if _, err := linuxBundleRoot(bad, "Notes", "amd64"); err == nil {
			t.Errorf("ID %q accepted", id)
		}
	}
	for _, name := range []string{"a/b", "a\\b", "line\nbreak", "bad\xff"} {
		if _, err := linuxBundleRoot(f, name, "amd64"); err == nil {
			t.Errorf("name %q accepted", name)
		}
	}
	if got := escapeDesktopEntryString(" a\\b\t\n\r "); got != `\sa\\b\t\n\r\s` {
		t.Fatalf("desktop string escaping %q", got)
	}
}

func TestLinuxArchiveLauncherQuotes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX launcher executes on Linux, not Windows")
	}
	_, _, entries := linuxArchiveFixture(t)
	root := filepath.Join(t.TempDir(), "space % '$HOME' `false` \\\n")
	for _, entry := range entries {
		var b bytes.Buffer
		must(copyLinuxArchiveEntry(&b, entry))(t)
		writeFileMode(t, filepath.Join(root, filepath.FromSlash(entry.Name)), b.Bytes(), os.FileMode(entry.Mode))
	}
	args := []string{"hello world", `$(exit 7); "$HOME" %u`, "line\nbreak", ""}
	want := []byte(strings.Join(args, "\x00") + "\x00")
	for _, invoke := range []string{filepath.Join(root, "launch.sh"), "./launch.sh", "launch.sh"} {
		cmd := exec.Command(invoke, args...)
		if invoke == "launch.sh" {
			cmd = exec.Command("/bin/sh", append([]string{"-c", `exec launch.sh "$@"`, "probe"}, args...)...)
			cmd.Env = append(os.Environ(), "PATH="+root+":"+os.Getenv("PATH"))
		}
		cmd.Dir = root
		if got := must(cmd.Output())(t); !bytes.Equal(got, want) {
			t.Fatalf("launcher %q arguments: got %q, want %q", invoke, got, want)
		}
	}
}

func TestLinuxArchiveIconValidation(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "icon.png")
	writeFileMode(t, file, []byte("not png"), 0o600)
	if _, err := linuxBundleIcon(file); err == nil {
		t.Fatal("non-PNG icon accepted")
	}
	data := testLinuxPNG(t)
	writeFileMode(t, file, data, 0o600)
	if !bytes.Equal(must(linuxBundleIcon(file))(t), data) {
		t.Fatal("valid PNG changed")
	}
	if _, err := linuxBundleIcon(dir); err == nil {
		t.Fatal("directory accepted as icon")
	}
	var wide bytes.Buffer
	noErr(t, png.Encode(&wide, image.NewGray(image.Rect(0, 0, 4097, 1))))
	writeFileMode(t, file, wide.Bytes(), 0o600)
	if _, err := linuxBundleIcon(file); err == nil || !strings.Contains(err.Error(), "4096") {
		t.Fatalf("4097-pixel icon: err = %v", err)
	}
	writeFileMode(t, file, make([]byte, 16<<20+1), 0o600)
	if _, err := linuxBundleIcon(file); err == nil || !strings.Contains(err.Error(), "16 MiB") {
		t.Fatalf("icon > 16 MiB: err = %v", err)
	}
}

func TestLinuxArchiveInvalidInputBeforeOutput(t *testing.T) {
	t.Setenv("GOARCH", "amd64")
	for _, tc := range []struct {
		name   string
		mutate func(*desktopBuildFlags)
	}{
		{"version", func(f *desktopBuildFlags) { f.version = "../../escape" }},
		{"icon", func(f *desktopBuildFlags) { f.icon = "missing.png" }},
		{"invalid scheme", func(f *desktopBuildFlags) { f.scheme = "Invalid Scheme" }},
		{"sign", func(f *desktopBuildFlags) { f.sign = "identity" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := desktopBuildFlags{format: "tar.gz", id: "dev.example.notes", version: "1.0", pkg: "./missing", out: filepath.Join(t.TempDir(), "not-created")}
			tc.mutate(&f)
			if err := buildLinuxDesktop(f, "Notes"); err == nil {
				t.Fatal("invalid input accepted")
			}
			if _, err := os.Stat(f.out); !os.IsNotExist(err) {
				t.Fatalf("invalid input mutated output: %v", err)
			}
		})
	}
}

func TestDesktopBuildLinuxArchive(t *testing.T) {
	fixture := t.TempDir()
	desktopFixtureApp(t, fixture)
	t.Chdir(fixture)
	t.Setenv("GOARCH", "amd64")
	out := filepath.Join(fixture, "dist")
	if _, code := verbOutput(t, func() {
		runDesktopBuildForOS([]string{"--id=dev.example.archive", `--name=Quotes "$HOME" 100%`, "--version=1.2.3", "--format=tar.gz", "-o=" + out}, "linux")
	}); code != -1 {
		t.Fatalf("build exit %d", code)
	}
	root := "dev.example.archive-1.2.3-linux-amd64"
	headers, contents := decodeLinuxArchive(t, must(os.ReadFile(filepath.Join(out, root+".tar.gz")))(t))
	checkBuiltLinuxArchiveELF(t, contents[root+"/bin/dev.example.archive"])
	if len(must(os.ReadDir(out))(t)) != 1 {
		t.Fatal("staging artifacts remain")
	}
	for _, h := range headers {
		if path.Clean(h.Name) != h.Name || strings.Contains(h.Name, "$HOME") {
			t.Fatalf("unsafe archive name %q", h.Name)
		}
	}
	if runtime.GOOS == "linux" && runtime.GOARCH == "amd64" {
		runExtractedLinuxArchive(t, fixture, root, headers, contents)
	}
}

func checkBuiltLinuxArchiveELF(t *testing.T, raw []byte) {
	t.Helper()
	bin := must(elf.NewFile(bytes.NewReader(raw)))(t)
	defer bin.Close()
	if bin.Machine != elf.EM_X86_64 {
		t.Fatalf("machine %s", bin.Machine)
	}
	for _, p := range bin.Progs {
		if p.Type == elf.PT_INTERP {
			t.Fatal("fixture binary unexpectedly links a C runtime")
		}
	}
}

func runExtractedLinuxArchive(t *testing.T, fixture, root string, headers []*tar.Header, contents map[string][]byte) {
	t.Helper()
	extracted := filepath.Join(fixture, "unpacked ' $ %")
	for _, header := range headers {
		writeFileMode(t, filepath.Join(extracted, filepath.FromSlash(header.Name)), contents[header.Name], os.FileMode(header.Mode))
	}
	if got := string(must(exec.Command(filepath.Join(extracted, root, "launch.sh")).Output())(t)); got != "desktop fixture\n" {
		t.Fatalf("launcher output %q", got)
	}
}

func TestLinuxArchiveDestinationSymlink(t *testing.T) {
	t.Setenv("GOARCH", "amd64")
	f := desktopBuildFlags{format: "tar.gz", id: "dev.example.notes", version: "1.0", pkg: "./missing", out: t.TempDir()}
	target := filepath.Join(t.TempDir(), "unrelated")
	writeFileMode(t, target, []byte("unchanged"), 0o600)
	root := must(linuxBundleRoot(f, "Notes", "amd64"))(t)
	if err := os.Symlink(target, filepath.Join(f.out, root+".tar.gz")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := buildLinuxDesktop(f, "Notes"); err == nil || !strings.Contains(err.Error(), "non-regular") {
		t.Fatalf("symlink destination accepted: %v", err)
	}
	if string(must(os.ReadFile(target))(t)) != "unchanged" || len(must(os.ReadDir(f.out))(t)) != 1 {
		t.Fatal("symlink target changed or staging files remain")
	}
}

func TestLinuxArchiveBuildFailurePreservesRelease(t *testing.T) {
	t.Setenv("GOARCH", "amd64")
	f := desktopBuildFlags{format: "tar.gz", id: "dev.example.notes", version: "1.0", pkg: "./missing", out: t.TempDir()}
	dest := filepath.Join(f.out, must(linuxBundleRoot(f, "Notes", "amd64"))(t)+".tar.gz")
	writeFileMode(t, dest, []byte("previous release"), 0o600)
	if err := buildLinuxDesktop(f, "Notes"); err == nil {
		t.Fatal("missing source compiled")
	}
	if string(must(os.ReadFile(dest))(t)) != "previous release" || len(must(os.ReadDir(f.out))(t)) != 1 {
		t.Fatal("release changed or staging files remain")
	}
}

func TestLinuxUpdateVersionWarning(t *testing.T) {
	for _, v := range []string{"1.2", "1", "2026.11", "1.2.0.4"} {
		if w := linuxUpdateVersionWarning(v); !strings.Contains(w, "cannot be published to an update feed") {
			t.Errorf("version %q: warning %q", v, w)
		}
	}
	for _, v := range []string{"1.2.0", "0.1.0", "10.20.30"} {
		if w := linuxUpdateVersionWarning(v); w != "" {
			t.Errorf("version %q: unexpected warning %q", v, w)
		}
	}
}

func TestLinuxArchiveBuildWarnsOfAnUpdateVersion(t *testing.T) {
	for _, c := range []struct {
		version string
		warns   bool
	}{{"1.2", true}, {"1.2.0", false}} {
		t.Run(c.version, func(t *testing.T) {
			f := desktopBuildFlags{id: "dev.example.warn", version: c.version, pkg: "./testdata/no-such-package", out: t.TempDir(), format: "tar.gz"}
			out := clitest.CovT_capStdout(t, func() {
				if err := buildLinuxDesktopArchive(f, "Warn", runtime.GOARCH); err == nil {
					t.Fatal("missing package build succeeded")
				}
			})
			if strings.Contains(out, "cannot be published to an update feed") != c.warns {
				t.Fatalf("warned mismatch for %s:\n%s", c.version, out)
			}
		})
	}
}

func TestLinuxDesktopBuildRejectsUnsupportedOptions(t *testing.T) {
	t.Setenv("GOARCH", "amd64")
	for _, tc := range []struct {
		name  string
		flags desktopBuildFlags
		exe   string
		want  string
	}{
		{"sign", desktopBuildFlags{sign: "identity"}, "App", "macOS-only"},
		{"no-sign", desktopBuildFlags{noSign: true}, "App", "macOS-only"},
		{"notarize", desktopBuildFlags{notarize: true}, "App", "macOS-only"},
		{"entitlements", desktopBuildFlags{entitlements: "rights.plist"}, "App", "macOS-only"},
		{"invalid scheme", desktopBuildFlags{scheme: "Invalid Scheme"}, "App", "--scheme"},
		{"icon", desktopBuildFlags{icon: "icon.png"}, "App", "icon packaging"},
		{"dot", desktopBuildFlags{}, ".", "--name must name an executable"},
		{"parent", desktopBuildFlags{}, "..", "--name must name an executable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := buildLinuxDesktop(tc.flags, tc.exe); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
	t.Setenv("GOARCH", "386")
	if err := buildLinuxDesktop(desktopBuildFlags{}, "App"); err == nil || !strings.Contains(err.Error(), "amd64 and arm64") {
		t.Fatalf("unsupported arch: err = %v", err)
	}
}

func TestDesktopBuildProducesLinuxELF(t *testing.T) {
	fixture := t.TempDir()
	desktopFixtureApp(t, fixture)
	t.Chdir(fixture)
	for _, tc := range []struct {
		arch    string
		machine elf.Machine
	}{{"amd64", elf.EM_X86_64}, {"arm64", elf.EM_AARCH64}} {
		t.Run(tc.arch, func(t *testing.T) {
			t.Setenv("GOARCH", tc.arch)
			out := filepath.Join(fixture, "dist", tc.arch)
			if _, code := verbOutput(t, func() {
				runDesktopBuildForOS([]string{"--id=dev.gofastr.linux", "--name=Linux Fixture", "-o", out}, "linux")
			}); code != -1 {
				t.Fatalf("exit %d", code)
			}
			file := must(elf.Open(filepath.Join(out, "Linux Fixture")))(t)
			defer file.Close()
			if file.Machine != tc.machine {
				t.Fatalf("machine %s, want %s", file.Machine, tc.machine)
			}
			if _, err := os.Stat(filepath.Join(out, "Linux Fixture.app")); !os.IsNotExist(err) {
				t.Fatalf("unexpected macOS bundle: %v", err)
			}
		})
	}
}

func buildFixtureDeb(t *testing.T, out string, extra ...string) (string, int) {
	t.Helper()
	t.Setenv("GOARCH", "amd64")
	fixture := t.TempDir()
	desktopFixtureApp(t, fixture)
	t.Chdir(fixture)
	args := append([]string{"--id=dev.example.Tools", "--name=Tools", "--version=1.2.3", "--format=deb", "--maintainer=Ada Lovelace <ada@example.com>", "-o=" + out}, extra...)
	return verbOutput(t, func() { runDesktopBuildForOS(args, "linux") })
}

func TestDesktopBuildWritesADeb(t *testing.T) {
	resources := resourceFolder(t, map[string]string{"bin/helper": "#!/bin/sh\n", "data/a.txt": "a"})
	out := filepath.Join(t.TempDir(), "dist")
	if text, code := buildFixtureDeb(t, out, "--resources="+resources, "--scheme=tools"); code != -1 {
		t.Fatalf("exit %d: %s", code, text)
	}
	entries := must(os.ReadDir(out))(t)
	if len(entries) != 1 || entries[0].Name() != "dev.example.tools_1.2.3_amd64.deb" {
		t.Fatalf("output holds %v", entries)
	}
	dpkg, err := exec.LookPath("dpkg-deb")
	if err != nil {
		t.Skip("no dpkg-deb to read package back")
	}
	root := t.TempDir()
	if msg, err := exec.Command(dpkg, "--extract", filepath.Join(out, entries[0].Name()), root).CombinedOutput(); err != nil {
		t.Fatalf("dpkg-deb: %v\n%s", err, msg)
	}
	lib := filepath.Join(root, "usr", "lib", "dev.example.tools")
	for name, execBit := range map[string]bool{"bin/dev.example.Tools": true, "resources/bin/helper": true, "resources/data/a.txt": false} {
		st, err := os.Stat(filepath.Join(lib, filepath.FromSlash(name)))
		if err != nil || (st.Mode()&0o111 != 0) != execBit {
			t.Errorf("%s: %v, %v; want exec=%v", name, st, err, execBit)
		}
	}
	if !bytes.HasPrefix(must(os.ReadFile(filepath.Join(root, "usr", "bin", "dev.example.Tools")))(t), []byte("\x7fELF")) {
		t.Error("/usr/bin/dev.example.Tools does not lead to ELF")
	}
}

func TestDebBuildFailureKeepsTheLastPackage(t *testing.T) {
	out := t.TempDir()
	last := filepath.Join(out, "dev.example.tools_1.2.3_amd64.deb")
	writeFileMode(t, last, []byte("last"), 0o600)
	if text, code := buildFixtureDeb(t, out, "--pkg=./missing"); code != 1 {
		t.Fatalf("exit %d: %s", code, text)
	}
	if string(must(os.ReadFile(last))(t)) != "last" || len(must(os.ReadDir(out))(t)) != 1 {
		t.Fatal("failed deb build modified output folder")
	}
}

func TestMacBuildZipsWithoutNotarizing(t *testing.T) {
	calls := fakeRunTool(t, nil)
	text, code, dist := buildFixtureBundle(t, "Zipped", "--sign", "Dev", "--zip")
	if code != -1 || len(*calls) != 1 || !strings.Contains(text, "Privacy & Security") {
		t.Fatalf("exit=%d calls=%d out=%s", code, len(*calls), text)
	}
	zr := must(zip.OpenReader(filepath.Join(dist, "Zipped.zip")))(t)
	defer zr.Close()
	if st, err := fs.Stat(zr, "Zipped.app/Contents/MacOS/Zipped"); err != nil || st.Mode()&0o111 == 0 {
		t.Errorf("executable in archive: %v, %v", st, err)
	}
}

func TestLinuxDesktopLinkerFlags(t *testing.T) {
	if flags, err := linuxDesktopLinkerFlags(""); err != nil || flags != "-s -w" {
		t.Fatalf("default flags = %q, %v", flags, err)
	}
	for _, scheme := range []string{"a", "notes+test-v1.2", strings.Repeat("a", 32)} {
		want := "-s -w -X github.com/DonaldMurillo/gofastr/battery/desktop.builtDeepLinkScheme=" + scheme
		if flags, err := linuxDesktopLinkerFlags(scheme); err != nil || flags != want {
			t.Errorf("scheme %q: flags = %q, %v; want %q", scheme, flags, err, want)
		}
	}
}

func TestLinuxInvalidSchemeBeforeOutput(t *testing.T) {
	t.Setenv("GOARCH", "amd64")
	for _, scheme := range []string{"Notes", "1notes", "note_s", "notes -X main.other=x", "notes\x00", "notes://", strings.Repeat("a", 33)} {
		for _, builder := range []string{"executable", "archive", "direct archive", "entries"} {
			t.Run(builder+"/"+scheme, func(t *testing.T) { checkInvalidLinuxScheme(t, builder, scheme) })
		}
	}
}

func checkInvalidLinuxScheme(t *testing.T, builder, scheme string) {
	t.Helper()
	out := filepath.Join(t.TempDir(), "not-created")
	f := desktopBuildFlags{id: "dev.example.scheme", version: "1.0.0", pkg: "./missing", out: out, scheme: scheme}
	var err error
	switch builder {
	case "archive":
		f.format = "tar.gz"
		err = buildLinuxDesktop(f, "Notes")
	case "direct archive":
		err = buildLinuxDesktopArchive(f, "Notes", "amd64")
	case "entries":
		_, err = linuxBundleEntries(f, "Notes", "amd64", "./missing", nil)
	default:
		err = buildLinuxDesktop(f, "Notes")
	}
	if err == nil || !strings.Contains(err.Error(), "--scheme") {
		t.Fatalf("invalid scheme error = %v", err)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("invalid scheme changed output: %v", err)
	}
}

func TestLinuxArchiveEmbeddedSchemeMetadata(t *testing.T) {
	f, executable, _ := linuxArchiveFixture(t)
	for _, scheme := range []string{"", "notes+v1"} {
		t.Run(scheme, func(t *testing.T) { checkEmbeddedSchemeMetadata(t, f, executable, scheme) })
	}
}

func checkEmbeddedSchemeMetadata(t *testing.T, f desktopBuildFlags, executable, scheme string) {
	t.Helper()
	f.scheme = scheme
	contents := map[string][]byte{}
	for _, entry := range must(linuxBundleEntries(f, "Notes", "amd64", executable, testLinuxPNG(t)))(t) {
		contents[entry.Name] = entry.Data
	}
	var manifest linuxBundleManifest
	noErr(t, json.Unmarshal(contents["manifest.json"], &manifest))
	if manifest.EmbeddedScheme != scheme {
		t.Fatalf("embedded scheme = %q, want %q", manifest.EmbeddedScheme, scheme)
	}
	checkEmbeddedSchemeActivation(t, scheme, manifest, contents)
	entry := string(contents[f.id+".desktop.in"])
	for _, unsupported := range []string{"MimeType=", "DBusActivatable=", "%u", "%U", "x-scheme-handler/"} {
		if strings.Contains(entry, unsupported) {
			t.Errorf("inert template claims OS activation through %q", unsupported)
		}
	}
}

func checkEmbeddedSchemeActivation(t *testing.T, scheme string, manifest linuxBundleManifest, contents map[string][]byte) {
	t.Helper()
	if scheme == "" {
		if strings.Contains(string(contents["manifest.json"]), "embedded_scheme") || len(manifest.Runtime) != 4 {
			t.Fatal("default artifact opts into activation")
		}
		return
	}
	if len(manifest.Runtime) != 5 || !strings.Contains(manifest.Runtime[4], "local Unix D-Bus") {
		t.Fatalf("activation dependency missing: %q", manifest.Runtime)
	}
	readme := strings.ToLower(string(contents["README.txt"]))
	for _, want := range []string{scheme + "://route", "dbus_session_bus_address", "same session bus", "app stays open", "no browser/os protocol association"} {
		if !strings.Contains(readme, want) {
			t.Errorf("activation README omits %q", want)
		}
	}
}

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

const (
	machOObject  = 1
	machOProgram = 2
	machOLibrary = 6
)

func thinMachO(fileType uint32) string {
	b := make([]byte, 32)
	for i, v := range []uint32{0xfeedfacf, 0x0100000c, 0, fileType} {
		binary.LittleEndian.PutUint32(b[i*4:], v)
	}
	return string(b)
}

func fatMachO(slice string) string {
	b := make([]byte, 64, 64+len(slice))
	for i, v := range []uint32{0xcafebabe, 1, 0x0100000c, 0, 64, uint32(len(slice)), 6} {
		binary.BigEndian.PutUint32(b[i*4:], v)
	}
	return string(b) + slice
}

func minimalPE(signed bool) string {
	b := make([]byte, 64+24+240)
	copy(b, "MZ")
	binary.LittleEndian.PutUint32(b[0x3c:], 64)
	copy(b[64:], "PE\x00\x00")
	binary.LittleEndian.PutUint16(b[68:], 0x8664)
	binary.LittleEndian.PutUint16(b[84:], 240)
	opt := b[88:]
	binary.LittleEndian.PutUint16(opt, 0x20b)
	binary.LittleEndian.PutUint32(opt[108:], 16)
	if signed {
		binary.LittleEndian.PutUint32(opt[112+4*8:], 1024)
		binary.LittleEndian.PutUint32(opt[112+4*8+4:], 8)
	}
	return string(b)
}

func resourceFolder(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		mode := os.FileMode(0o600)
		if strings.HasPrefix(name, "bin/") {
			mode = 0o700
		}
		writeFileMode(t, filepath.Join(dir, filepath.FromSlash(name)), []byte(body), mode)
	}
	return dir
}

func TestDesktopResourcesRefusals(t *testing.T) {
	good, link := resourceFolder(t, map[string]string{"a": "1"}), resourceFolder(t, map[string]string{"a": "1"})
	if err := os.Symlink("a", filepath.Join(link, "b")); err != nil {
		t.Skipf("links need a privilege here: %v", err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	noErr(t, os.Symlink(good, alias))
	elsewhere := filepath.Join(t.TempDir(), "dist")
	for name, c := range map[string]struct{ os, format, dir, out, want string }{
		"a plain Linux executable":       {"linux", "", good, elsewhere, "--format=tar.gz"},
		"a missing folder":               {"windows", "", filepath.Join(good, "gone"), elsewhere, "--resources:"},
		"a file":                         {"darwin", "", filepath.Join(good, "a"), elsewhere, "--resources:"},
		"a link inside":                  {"windows", "", link, elsewhere, "only regular files"},
		"an empty folder":                {"darwin", "", t.TempDir(), elsewhere, "no files"},
		"output inside the folder":       {"linux", "tar.gz", good, filepath.Join(good, "dist"), "must not hold each other"},
		"output behind another name":     {"linux", "tar.gz", alias, filepath.Join(good, "dist"), "must not hold each other"},
		"the folder as output":           {"windows", "", good, good, "must not hold each other"},
		"the folder inside the output":   {"darwin", "", good, filepath.Dir(good), "must not hold each other"},
		"a bundle inside a macOS bundle": {"darwin", "", resourceFolder(t, map[string]string{"Tool.app/Contents/MacOS/Tool": ""}), elsewhere, "which this build cannot sign"},
	} {
		if _, err := listDesktopResources(desktopBuildFlags{resources: c.dir, out: c.out, format: c.format}, c.os); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v; want error with %q", name, err, c.want)
		}
		if _, err := os.Lstat(c.out); c.out == elsewhere && !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s: output folder appeared", name)
		}
	}
	if files, err := listDesktopResources(desktopBuildFlags{resources: alias, out: elsewhere, format: "tar.gz"}, "linux"); err != nil || len(files) != 1 {
		t.Errorf("linked folder: %v, %v", files, err)
	}
}

func TestMacBuildSignsItsResources(t *testing.T) {
	resources := resourceFolder(t, map[string]string{
		"bin/helper": thinMachO(machOProgram), "lib/a.dylib": fatMachO(thinMachO(machOLibrary)),
		"lib/crt0.o": thinMachO(machOObject), "lib/A.class": "\xca\xfe\xba\xbe\x00\x00\x00\x34 java", "bin/script.sh": "#!/bin/sh\n",
	})
	calls := fakeRunTool(t, nil)
	out, code, dist := buildFixtureBundle(t, "Tools", "--sign", "Dev", "--resources", resources)
	if code != -1 {
		t.Fatalf("exit %d: %s", code, out)
	}
	app := filepath.Join(dist, "Tools.app")
	folder := filepath.Join(app, "Contents", "Resources", "resources")
	assertCalls(t, *calls, []fakeToolCall{
		{"codesign", []string{"--force", "--sign", "Dev", filepath.Join(folder, "bin", "helper")}},
		{"codesign", []string{"--force", "--sign", "Dev", filepath.Join(folder, "lib", "a.dylib")}},
		{"codesign", []string{"--force", "--deep", "--sign", "Dev", app}},
	})
	for name, execBit := range map[string]bool{"bin/helper": true, "bin/script.sh": true, "lib/crt0.o": false} {
		st := must(os.Stat(filepath.Join(folder, filepath.FromSlash(name))))(t)
		if (st.Mode()&0o100 != 0) != execBit {
			t.Errorf("%s executable = %v, want %v", name, !execBit, execBit)
		}
	}
}

func TestMacBuildReportsAnUnsignableResource(t *testing.T) {
	resources := resourceFolder(t, map[string]string{"bin/helper": thinMachO(machOProgram)})
	calls := fakeRunTool(t, func(string, []string) (string, error) { return "no identity", errors.New("exit 1") })
	out, code, _ := buildFixtureBundle(t, "Tools", "--sign", "Dev", "--resources", resources)
	if code != -1 || len(*calls) != 1 || !strings.Contains(out, "helper: exit 1\nno identity") {
		t.Fatalf("exit %d after %d calls: %s", code, len(*calls), out)
	}
}

func TestNotarizeSignsResourcesUnderTheHardenedRuntime(t *testing.T) {
	resources := resourceFolder(t, map[string]string{"bin/helper": thinMachO(machOProgram)})
	entitlements := filepath.Join(t.TempDir(), "app.plist")
	writeFileMode(t, entitlements, []byte(generatedEntitlements), 0o600)
	calls := fakeRunTool(t, nil)
	out, code, dist := buildFixtureBundle(t, "Tools", "--sign", "Dev", "--notarize", "--entitlements", entitlements, "--resources", resources)
	if code != -1 {
		t.Fatalf("exit %d: %s", code, out)
	}
	helper := filepath.Join(dist, "Tools.app", "Contents", "Resources", "resources", "bin", "helper")
	assertCalls(t, (*calls)[:1], []fakeToolCall{
		{"codesign", []string{"--force", "--sign", "Dev", "--options", "runtime", "--timestamp", "--entitlements", entitlements, helper}},
	})
}

func TestUnsignedPEKeepsAPublishersSignature(t *testing.T) {
	dir := resourceFolder(t, map[string]string{"bin/ours.exe": minimalPE(false), "bin/theirs.EXE": minimalPE(true), "lib/ours.dll": minimalPE(false), "readme.txt": "MZ"})
	list := must(listDesktopResources(desktopBuildFlags{resources: dir, out: t.TempDir()}, "windows"))(t)
	got := must(unsignedPE(dir, list))(t)
	want := []string{filepath.Join(dir, "bin", "ours.exe"), filepath.Join(dir, "lib", "ours.dll")}
	if !slices.Equal(got, want) {
		t.Fatalf("unsignedPE = %q, want %q", got, want)
	}
	writeFileMode(t, want[0], []byte("not a program"), 0o600)
	if got, err := unsignedPE(dir, list); err == nil {
		t.Fatalf("unsignedPE = %q; want error for unsignable file", got)
	}
}

func windowsStage(t *testing.T, version, helper string) string {
	t.Helper()
	files := map[string]string{"Notes.exe": "exe " + version, "WebView2Loader.dll": "dll " + version}
	if helper != "" {
		files["Notes.resources/bin/helper.exe"] = helper
	}
	return resourceFolder(t, files)
}

func TestWindowsBuildReplacesItsResources(t *testing.T) {
	out := t.TempDir()
	helper := filepath.Join(out, "Notes.resources", "bin", "helper.exe")
	for _, c := range []struct{ version, helper string }{{"1", "helper 1"}, {"2", "helper 2"}, {"3", ""}} {
		noErr(t, installWindowsDesktop(windowsStage(t, c.version, c.helper), out, "Notes"))
		if exe := string(must(os.ReadFile(filepath.Join(out, "Notes.exe")))(t)); exe != "exe "+c.version {
			t.Fatalf("Notes.exe = %q, want version %s", exe, c.version)
		}
		if got, err := os.ReadFile(helper); string(got) != c.helper || (c.helper == "") != errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("version %s: helper = %q, %v; want %q", c.version, got, err, c.helper)
		}
	}
}

func TestWindowsBuildFailureKeepsTheEarlierBuild(t *testing.T) {
	for name, breakIt := range map[string]func(stage, out string) error{
		"no new executable": func(stage, _ string) error { return os.Remove(filepath.Join(stage, "Notes.exe")) },
		"old executable stays": func(_, out string) error {
			exe := filepath.Join(out, "Notes.exe")
			return errors.Join(os.Remove(exe), os.MkdirAll(filepath.Join(exe, "held"), 0o700))
		},
	} {
		for _, newHelper := range []string{"helper 2", ""} {
			t.Run(name+"/"+newHelper, func(t *testing.T) {
				stage, out := windowsStage(t, "2", newHelper), windowsStage(t, "1", "helper 1")
				noErr(t, breakIt(stage, out))
				before := treeContents(t, out)
				if err := installWindowsDesktop(stage, out, "Notes"); err == nil {
					t.Fatal("broken build installed")
				}
				if after := treeContents(t, out); !maps.Equal(after, before) {
					t.Errorf("after failure folder holds %q, want %q", after, before)
				}
			})
		}
	}
}

func treeContents(t *testing.T, dir string) map[string]string {
	t.Helper()
	contents := map[string]string{}
	noErr(t, filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			contents[path] = "folder"
			return err
		}
		data, err := os.ReadFile(path)
		contents[path] = string(data)
		return err
	}))
	return contents
}

func TestWindowsZipHoldsItsResources(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "Notes.zip")
	noErr(t, zipWindowsBundle(windowsStage(t, "1", "helper"), "Notes", dest))
	zr := must(zip.OpenReader(dest))(t)
	defer zr.Close()
	var names []string
	for _, f := range zr.File {
		names = append(names, f.Name)
	}
	if want := []string{"Notes/", "Notes/Notes.exe", "Notes/WebView2Loader.dll", "Notes/Notes.resources/bin/helper.exe"}; !slices.Equal(names, want) {
		t.Fatalf("entries = %q, want %q", names, want)
	}
}

func TestResourcesStampReachesTheApp(t *testing.T) {
	extra := must(extraLinkerFlags(desktopBuildFlags{resources: "packaging", ldflags: "-w"}))(t)
	if want := " -X " + builtResourcesVar + "=1 -w"; extra != want {
		t.Fatalf("extraLinkerFlags = %q, want %q", extra, want)
	}
}

func TestZipWindowsBundleRefusesAPathName(t *testing.T) {
	for _, name := range []string{"", ".", "..", "../Notes", "a/b", `a\b`, "C:Notes", "Notes/"} {
		if err := zipWindowsBundle(t.TempDir(), name, filepath.Join(t.TempDir(), "x.zip")); err == nil || !strings.Contains(err.Error(), "cannot name an archive directory") {
			t.Errorf("zipWindowsBundle(%q) = %v, want name refusal", name, err)
		}
	}
}

func TestZipWindowsBundleKeepsTheOldArchiveOnFailure(t *testing.T) {
	out := t.TempDir()
	dest := filepath.Join(out, "Notes-1.0.0-windows-amd64.zip")
	writeFileMode(t, dest, []byte("previous archive"), 0o600)
	if err := zipWindowsBundle(out, "Notes", dest); err == nil {
		t.Fatal("zipped build with no executable")
	}
	if string(must(os.ReadFile(dest))(t)) != "previous archive" || len(must(os.ReadDir(out))(t)) != 1 {
		t.Fatal("failed zip modified dest or left temp files")
	}
}

func buildFeedArchive(t *testing.T, dir string) string {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, e := range map[string]struct {
		content []byte
		mode    fs.FileMode
	}{
		"Notes.app/":                     {nil, 0o755 | fs.ModeDir},
		"Notes.app/Contents/":            {nil, 0o755 | fs.ModeDir},
		"Notes.app/Contents/MacOS/":      {nil, 0o755 | fs.ModeDir},
		"Notes.app/Contents/MacOS/Notes": {[]byte("#!binary"), 0o755},
		"Notes.app/Contents/Info.plist": {renderInfoPlist(infoPlistValues{
			Name: "Notes", DisplayName: "Notes", Identifier: "dev.gofastr.notes",
			Executable: "Notes", ShortVersion: "1.2.0", Version: "1.2.0",
		}), 0o644},
	} {
		hdr := &zip.FileHeader{Name: name, Method: zip.Deflate}
		hdr.SetMode(e.mode)
		w := must(zw.CreateHeader(hdr))(t)
		if e.content != nil {
			must(w.Write(e.content))(t)
		}
	}
	noErr(t, zw.Close())
	p := filepath.Join(dir, "Notes-1.2.0.zip")
	writeFileMode(t, p, buf.Bytes(), 0o600)
	return p
}

func makeKeyAndArchive(t *testing.T) (dir, key, archive string) {
	t.Helper()
	dir = t.TempDir()
	key = filepath.Join(dir, "update.key")
	if _, code := verbOutput(t, func() { runDesktopKeygen([]string{"-o", key}) }); code != -1 {
		t.Fatalf("keygen exited %d", code)
	}
	return dir, key, buildFeedArchive(t, dir)
}

func TestDesktopKeygenWritesPair(t *testing.T) {
	dir := t.TempDir()
	key := filepath.Join(dir, "update.key")
	if _, code := verbOutput(t, func() { runDesktopKeygen([]string{"-o", key}) }); code != -1 {
		t.Fatalf("keygen exited %d", code)
	}
	priv, pub := must(os.ReadFile(key))(t), must(os.ReadFile(key+".pub"))(t)
	if len(priv) != 128 || len(pub) != 64 {
		t.Fatalf("key lengths priv=%d pub=%d", len(priv), len(pub))
	}
	filepermtest.AssertOwnerOnly(t, key, 0o600)
	filepermtest.AssertOwnerOnly(t, key+".pub", 0o600)
	seed := must(hex.DecodeString(string(priv)[:64]))(t)
	if hex.EncodeToString(ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey)) != string(pub) {
		t.Fatal(".pub does not match private key's public half")
	}
}

func TestDesktopKeygenNeedsOutput(t *testing.T) {
	if _, code := verbOutput(t, func() { runDesktopKeygen(nil) }); code != 2 {
		t.Fatalf("keygen without -o exited %d, want 2", code)
	}
}

func TestDesktopKeygenRefusesOverwrite(t *testing.T) {
	key := filepath.Join(t.TempDir(), "update.key")
	writeFileMode(t, key, []byte("existing"), 0o600)
	if out, code := verbOutput(t, func() { runDesktopKeygen([]string{"-o", key}) }); code != 1 || !strings.Contains(out, "refuses to overwrite") {
		t.Fatalf("exit=%d out=%q", code, out)
	}
}

func TestDesktopKeygenFlagParsing(t *testing.T) {
	if f := parseDesktopKeygenFlags([]string{"-o", "/tmp/k"}); f.out != "/tmp/k" {
		t.Fatalf("out = %q", f.out)
	}
	if f := parseDesktopKeygenFlags([]string{"--out=/tmp/k2"}); f.out != "/tmp/k2" {
		t.Fatalf("out = %q", f.out)
	}
}

func TestDesktopKeygenRefusesSymlinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs privilege on Windows")
	}
	for _, tc := range []struct {
		name              string
		linkPub, dangling bool
	}{
		{"live pub link", true, false}, {"dangling pub link", true, true},
		{"live key link", false, false}, {"dangling key link", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) { checkKeygenSymlinkRefusal(t, tc.linkPub, tc.dangling) })
	}
}

func checkKeygenSymlinkRefusal(t *testing.T, linkPub, dangling bool) {
	t.Helper()
	dir := t.TempDir()
	key, target := filepath.Join(dir, "update.key"), filepath.Join(dir, "elsewhere")
	if !dangling {
		writeFileMode(t, target, []byte("keep"), 0o600)
	}
	link := key
	if linkPub {
		link = key + ".pub"
	}
	noErr(t, os.Symlink(target, link))
	if _, code := verbOutput(t, func() { runDesktopKeygen([]string{"-o", key}) }); code != 1 {
		t.Fatalf("keygen exited %d, want 1", code)
	}
	got, err := os.ReadFile(target)
	if (dangling && !os.IsNotExist(err)) || (!dangling && string(got) != "keep") {
		t.Fatalf("keygen touched symlink target: %q %v", got, err)
	}
	if linkPub {
		if _, err := os.Lstat(key); !os.IsNotExist(err) {
			t.Fatal("refused keygen left private key behind")
		}
	}
}

func TestKeygenHelpShortCircuitsLaterArguments(t *testing.T) {
	for _, help := range []string{"--help", "-h"} {
		for _, tail := range [][]string{{"--bogus"}, {"-o"}, {"unexpected"}} {
			path := filepath.Join(t.TempDir(), "update.key")
			args := append([]string{"-o", path, help}, tail...)
			if output, code := verbOutput(t, func() { runDesktopKeygen(args) }); code != 0 || !strings.Contains(output, "Usage: gofastr desktop") {
				t.Errorf("keygen %v exited %d: %s", args, code, output)
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Errorf("help created a private key: %v", err)
			}
		}
	}
}

func TestKeygenHelpPreservesEarlierFlagErrors(t *testing.T) {
	for _, args := range [][]string{{"--bogus", "--help"}, {"-o", "--help"}} {
		if _, code := verbOutput(t, func() { parseDesktopKeygenFlags(args) }); code != 2 {
			t.Errorf("keygen %v exited %d, want 2", args, code)
		}
	}
}

func TestDesktopFeedWritesVerifiedPair(t *testing.T) {
	dir, key, archive := makeKeyAndArchive(t)
	out := filepath.Join(dir, "feed")
	if _, code := verbOutput(t, func() {
		runDesktopFeed([]string{"--key", key, "--version", "1.2.0", "--notes", "What changed", "--platform", "darwin-arm64", "--archive", archive, "--url", "https://example.com/Notes-1.2.0.zip", "-o", out})
	}); code != -1 {
		t.Fatalf("feed exited %d", code)
	}
	manifest, sigFile := must(os.ReadFile(filepath.Join(out, "manifest.json")))(t), must(os.ReadFile(filepath.Join(out, "manifest.json.sig")))(t)
	pub := must(hex.DecodeString(string(must(os.ReadFile(key + ".pub"))(t))))(t)
	sig := must(base64.StdEncoding.DecodeString(string(sigFile)))(t)
	if len(sig) != ed25519.SignatureSize || !ed25519.Verify(ed25519.PublicKey(pub), manifest, sig) {
		t.Fatal("signature did not verify over manifest")
	}
	var m map[string]any
	noErr(t, json.Unmarshal(manifest, &m))
	entry := m["platforms"].(map[string]any)["darwin-arm64"].(map[string]any)
	archiveBytes := must(os.ReadFile(archive))(t)
	sum := sha256.Sum256(archiveBytes)
	if m["version"] != "1.2.0" || m["notes"] != "What changed" || entry["url"] != "https://example.com/Notes-1.2.0.zip" ||
		entry["size"].(float64) != float64(len(archiveBytes)) || entry["sha256"] != hex.EncodeToString(sum[:]) {
		t.Fatalf("manifest mismatch: %v", m)
	}
}

func TestDesktopFeedStampsExpiry(t *testing.T) {
	dir, key, archive := makeKeyAndArchive(t)
	for name, tc := range map[string]struct {
		flag []string
		days int
	}{"default": {nil, 30}, "one week": {[]string{"--valid-days", "7"}, 7}} {
		out := filepath.Join(dir, strings.ReplaceAll(name, " ", "-"))
		args := append([]string{"--key", key, "--version", "1.2.0", "--platform", "darwin-arm64", "--archive", archive, "--url", "https://example.com/Notes.zip", "-o", out}, tc.flag...)
		start := time.Now()
		printed, code := verbOutput(t, func() { runDesktopFeed(args) })
		if code != -1 {
			t.Fatalf("%s: feed exited %d: %s", name, code, printed)
		}
		var manifest struct {
			Expires time.Time `json:"expires"`
		}
		noErr(t, json.Unmarshal(must(os.ReadFile(filepath.Join(out, "manifest.json")))(t), &manifest))
		want := start.Add(time.Duration(tc.days) * 24 * time.Hour)
		if d := manifest.Expires.Sub(want); d < -time.Minute || d > time.Minute {
			t.Errorf("%s: expires %s, want about %s", name, manifest.Expires, want)
		}
		if !strings.Contains(printed, "expires in "+strconv.Itoa(tc.days)+" days") {
			t.Errorf("%s: output missing expiry notice: %s", name, printed)
		}
	}
}

func TestFeedLifetimeFlag(t *testing.T) {
	day := 24 * time.Hour
	for in, want := range map[string]time.Duration{"": 0, "1": day, "30": 30 * day, "365": 365 * day} {
		if got, err := feedLifetime(in); err != nil || got != want {
			t.Errorf("--valid-days %q = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"0", "-1", "366", "1.5", "30d", "nine", "99999999999999999999"} {
		if got, err := feedLifetime(in); err == nil {
			t.Errorf("--valid-days %q accepted as %v", in, got)
		}
	}
}

func TestDesktopFeedRefusesBadInputs(t *testing.T) {
	dir, key, archive := makeKeyAndArchive(t)
	out := filepath.Join(dir, "feed")
	base := []string{"--key", key, "--platform", "darwin-arm64", "--archive", archive, "--url", "https://example.com/Notes.zip", "-o", out}
	txt := filepath.Join(dir, "plain.txt")
	writeFileMode(t, txt, []byte("text"), 0o600)
	badZip := filepath.Join(dir, "noapp.zip")
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	_, _ = must(zw.Create("readme.txt"))(t).Write([]byte("hi"))
	noErr(t, zw.Close())
	writeFileMode(t, badZip, buf.Bytes(), 0o600)

	for name, args := range map[string][]string{
		"non-semver version": append(append([]string{}, base...), "--version", "1.2"),
		"bad platform":       {"--key", key, "--version", "1.2.0", "--platform", "darwin arm64", "--archive", archive, "--url", "https://e.com/a.zip", "-o", out},
		"plain http url":     append(append([]string{}, base...), "--version", "1.2.0", "--url", "http://example.com/Notes.zip"),
		"version mismatch":   append(append([]string{}, base...), "--version", "1.3.0"),
		"zero valid-days":    append(append([]string{}, base...), "--version", "1.2.0", "--valid-days", "0"),
		"long valid-days":    append(append([]string{}, base...), "--version", "1.2.0", "--valid-days", "366"),
		"non-zip archive":    {"--key", key, "--version", "1.2.0", "--platform", "darwin-arm64", "--archive", txt, "--url", "https://e.com/a.zip", "-o", out},
		"no app root":        {"--key", key, "--version", "1.2.0", "--platform", "darwin-arm64", "--archive", badZip, "--url", "https://e.com/a.zip", "-o", out},
	} {
		if _, code := verbOutput(t, func() { runDesktopFeed(args) }); code != 1 {
			t.Errorf("%s accepted (exit %d)", name, code)
		}
	}
	if s, code := verbOutput(t, func() { runDesktopFeed([]string{"--key", key}) }); code != 2 || !strings.Contains(s, "--version --platform --archive --url") {
		t.Fatalf("missing-flag feedback = %q, exit %d", s, code)
	}
	if s, code := verbOutput(t, func() { runDesktopFeed(nil) }); code != 2 || !strings.Contains(s, "feed is missing --key --version --platform --archive --url") {
		t.Fatalf("no-flag feedback = %q, exit %d", s, code)
	}
}

func TestDesktopExtraVerbRouting(t *testing.T) {
	if desktopExtraVerb(nil) || desktopExtraVerb([]string{"nope"}) {
		t.Fatal("empty or unknown verb claimed")
	}
	for _, verb := range []string{"keygen", "feed"} {
		if _, code := verbOutput(t, func() { desktopExtraVerb([]string{verb}) }); code != 2 {
			t.Fatalf("%s without flags exited %d, want 2", verb, code)
		}
	}
}

func TestDesktopFeedFlagParsing(t *testing.T) {
	f := parseDesktopFeedFlags([]string{"--key", "k", "--version", "1.2.0", "--notes", "n", "--platform", "darwin-arm64", "--archive", "a.zip", "--url", "https://e.com/a.zip", "-o", "/tmp/feed"})
	if f.key != "k" || f.version != "1.2.0" || f.notes != "n" || f.platform != "darwin-arm64" || f.archive != "a.zip" || f.url != "https://e.com/a.zip" || f.out != "/tmp/feed" {
		t.Fatalf("flags = %+v", f)
	}
	if def := parseDesktopFeedFlags([]string{"--key=k"}); def.out != "." {
		t.Fatalf("default out = %q, want .", def.out)
	}
}
