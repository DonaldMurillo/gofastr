//go:build windows

package desktopcmd

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"unsafe"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
	"github.com/DonaldMurillo/gofastr/internal/winversion"
)

func TestSigntoolArgs(t *testing.T) {
	thumb := strings.Repeat("ab", 20)
	for _, tc := range []struct {
		cert, ts string
		want     []string
	}{
		{thumb, defaultTimestampURL, []string{"sign", "/fd", "sha256", "/sha1", thumb, "/tr", defaultTimestampURL, "/td", "sha256", `C:\out\Notes.exe`}},
		{"Acme Corp", "none", []string{"sign", "/fd", "sha256", "/n", "Acme Corp", `C:\out\Notes.exe`}},
		{thumb[:39], "none", []string{"sign", "/fd", "sha256", "/n", thumb[:39], `C:\out\Notes.exe`}},
	} {
		if got := signtoolArgs(`C:\out\Notes.exe`, tc.cert, tc.ts); !slices.Equal(got, tc.want) {
			t.Errorf("signtoolArgs(%q, %q) = %q, want %q", tc.cert, tc.ts, got, tc.want)
		}
	}
}

func TestSignWindowsExecutableRunsSigntool(t *testing.T) {
	origLook, origRun := lookSigntool, runTool
	t.Cleanup(func() { lookSigntool, runTool = origLook, origRun })
	lookSigntool = func() (string, error) { return `C:\sdk\signtool.exe`, nil }
	var ran []string
	runTool = func(name string, args ...string) (string, error) {
		ran = append([]string{name}, args...)
		return "", nil
	}
	noErr(t, signWindowsExecutable(`C:\out\Notes.exe`, "Acme", "http://ts.example"))
	want := []string{`C:\sdk\signtool.exe`, "sign", "/fd", "sha256", "/n", "Acme", "/tr", "http://ts.example", "/td", "sha256", `C:\out\Notes.exe`}
	if !slices.Equal(ran, want) {
		t.Fatalf("ran %q, want %q", ran, want)
	}
}

func TestCompareSDKPathsIsNumeric(t *testing.T) {
	paths := []string{
		`C:\Kits\10\bin\10.0.22621.0\x64\signtool.exe`,
		`C:\Kits\10\bin\10.0.9600.0\x64\signtool.exe`,
		`C:\Kits\10\bin\10.0.17763.0\x64\signtool.exe`,
	}
	slices.SortFunc(paths, compareSDKPaths)
	if !strings.Contains(paths[2], "22621") || !strings.Contains(paths[0], "9600") {
		t.Fatalf("sorted = %q", paths)
	}
}

func zipFakeWindowsBuild(t *testing.T) (out, zipPath string) {
	t.Helper()
	out = t.TempDir()
	data := must(os.ReadFile(must(os.Executable())(t)))(t)
	f := desktopBuildFlags{resources: resourceFolder(t, map[string]string{"bin/helper.txt": "helper 1.3.0"}), out: out}
	f.resourceFiles = must(listDesktopResources(f, "windows"))(t)
	digest := must(stageWindowsResources(f, filepath.Join(out, "Notes.resources")))(t)
	exe := filepath.Join(out, "Notes.exe")
	writeFileMode(t, exe, data, 0o700)
	writeFileMode(t, filepath.Join(out, "WebView2Loader.dll"), []byte("loader"), 0o600)
	noErr(t, writeWindowsVersionResource(exe, windowsDesktopVersion{Name: "Notes", ID: "dev.gofastr.notes", Version: "1.3.0", Resources: digest}))
	zipPath = filepath.Join(t.TempDir(), "Notes-1.3.0-windows-amd64.zip")
	noErr(t, zipWindowsBundle(out, "Notes", zipPath))
	return out, zipPath
}

func TestWindowsZipIsAFeedArchive(t *testing.T) {
	out, zipPath := zipFakeWindowsBuild(t)
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	noErr(t, err)
	key := filepath.Join(t.TempDir(), "release.key")
	writeFileMode(t, key, []byte(hex.EncodeToString(priv.Seed())), 0o600)
	feed := func(version, platform, archive string) (string, error) {
		dir := t.TempDir()
		return dir, desktop.SignUpdateFeed(dir, key, version, "", platform, archive, "https://example.com/Notes.zip", 0)
	}
	feedDir := must(feed("1.3.0", "windows-amd64", zipPath))(t)
	var manifest struct {
		Platforms map[string]json.RawMessage `json:"platforms"`
	}
	noErr(t, json.Unmarshal(must(os.ReadFile(filepath.Join(feedDir, "manifest.json")))(t), &manifest))
	if manifest.Platforms["windows-amd64"] == nil {
		t.Fatal("missing windows-amd64 platform")
	}
	if _, err := feed("1.4.0", "windows-amd64", zipPath); err == nil || !strings.Contains(err.Error(), "ProductVersion") {
		t.Fatalf("mislabelled archive: %v", err)
	}
	if _, err := feed("1.3.0", "darwin-arm64", zipPath); err == nil {
		t.Fatal("Windows archive signed as darwin bundle")
	}
	writeFileMode(t, filepath.Join(out, "Notes.resources", "bin", "helper.txt"), []byte("helper 1.2.0"), 0o600)
	mixed := filepath.Join(t.TempDir(), "mixed.zip")
	noErr(t, zipWindowsBundle(out, "Notes", mixed))
	if _, err := feed("1.3.0", "windows-amd64", mixed); err == nil || !strings.Contains(err.Error(), "resources folder") {
		t.Fatalf("tampered resources archive: %v", err)
	}
}

func TestWindowsBuildKeepsARunningBuild(t *testing.T) {
	const child = "GOFASTR_TEST_RUNNING_BUILD"
	if os.Getenv(child) != "" {
		os.Stdout.WriteString("running")
		_, _ = io.Copy(io.Discard, os.Stdin)
		return
	}
	out := windowsStage(t, "1", "helper 1")
	exe := filepath.Join(out, "Notes.exe")
	writeFileMode(t, exe, must(os.ReadFile(must(os.Executable())(t)))(t), 0o700)
	cmd := exec.Command(exe, "-test.run=^TestWindowsBuildKeepsARunningBuild$")
	cmd.Env = append(os.Environ(), child+"=1")
	stdin, stdout := must(cmd.StdinPipe())(t), must(cmd.StdoutPipe())(t)
	noErr(t, cmd.Start())
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	must(io.ReadFull(stdout, make([]byte, len("running"))))(t)
	before := treeContents(t, out)
	if err := installWindowsDesktop(windowsStage(t, "2", "helper 2"), out, "Notes"); err == nil {
		t.Fatal("replaced a running executable")
	}
	if !maps.Equal(treeContents(t, out), before) {
		t.Error("refused build changed running build")
	}
	stdin.Close()
	_, _ = io.Copy(io.Discard, stdout)
	noErr(t, cmd.Wait())
	noErr(t, installWindowsDesktop(windowsStage(t, "2", "helper 2"), out, "Notes"))
	if string(must(os.ReadFile(exe))(t)) != "exe 2" {
		t.Fatal("new build not installed after old process quit")
	}
}

func TestWindowsVersionParts(t *testing.T) {
	if parts := must(windowsVersionParts("1.27.4.9"))(t); parts != [4]uint16{1, 27, 4, 9} {
		t.Fatalf("windowsVersionParts = %v", parts)
	}
	for _, version := range []string{"bad", "1.65536", "1.2.3.4.5", strings.Repeat("1", 257), "1.2.3-" + strings.Repeat("a", 251)} {
		if _, err := windowsVersionParts(version); err == nil {
			t.Errorf("windowsVersionParts(%q) succeeded", version)
		}
	}
}

func TestWindowsDesktopLinkerFlagsUseGUIAndEmbedScheme(t *testing.T) {
	flags := windowsDesktopLinkerFlags("gofastr-notes")
	for _, want := range []string{"-H windowsgui", "-X github.com/DonaldMurillo/gofastr/battery/desktop.builtDeepLinkScheme=gofastr-notes"} {
		if !strings.Contains(flags, want) {
			t.Errorf("linker flags %q missing %q", flags, want)
		}
	}
	if strings.Contains(windowsDesktopLinkerFlags(""), "builtDeepLinkScheme=") {
		t.Fatal("linker flags without scheme still embed one")
	}
}

func TestWindowsIconResourcesBuildGroupReferences(t *testing.T) {
	pngBytes, _ := loadIconSource("")
	resources := must(windowsIconResources(must(buildWindowsICO(pngBytes))(t)))(t)
	if len(resources) != 5 {
		t.Fatalf("icon resources = %d, want 5", len(resources))
	}
	for i, res := range resources[:4] {
		if res.Type != 3 || res.ID != uint16(i+1) || res.Language != 0 || len(res.Data) == 0 {
			t.Errorf("icon resource %d = %+v", i, res)
		}
	}
	group := resources[4]
	if group.Type != 14 || group.ID != 1 || group.Language != 0 || binary.LittleEndian.Uint16(group.Data[4:6]) != 4 {
		t.Fatalf("group icon resource = %+v", group)
	}
	for i := range 4 {
		entry := 6 + i*14
		if got := binary.LittleEndian.Uint16(group.Data[entry+12 : entry+14]); got != uint16(i+1) {
			t.Errorf("group frame %d points at %d, want %d", i, got, i+1)
		}
	}
	if _, err := windowsIconResources([]byte{0, 0, 1, 0, 1}); err == nil {
		t.Fatal("accepted truncated directory")
	}
}

func TestWriteWindowsVersionResource(t *testing.T) {
	target := filepath.Join(t.TempDir(), "version-resource-test.exe")
	writeFileMode(t, target, must(os.ReadFile(must(os.Executable())(t)))(t), 0o700)
	info := windowsDesktopVersion{Name: "Version Test", ID: "dev.gofastr.version-test", Version: "1.27.4"}
	noErr(t, writeWindowsVersionResource(target, info))
	iconPNG, _ := loadIconSource("")
	noErr(t, writeWindowsIconResource(target, must(buildWindowsICO(iconPNG))(t)))
	for query, want := range map[string]string{
		`\StringFileInfo\040904B0\ProductName`:      info.Name,
		`\StringFileInfo\040904B0\FileDescription`:  info.Name,
		`\StringFileInfo\040904B0\FileVersion`:      info.Version,
		`\StringFileInfo\040904B0\ProductVersion`:   info.Version,
		`\StringFileInfo\040904B0\OriginalFilename`: info.Name + ".exe",
		`\StringFileInfo\040904B0\Comments`:         "Application ID: " + info.ID,
		`\StringFileInfo\040904B0\GoFastrAppID`:     info.ID,
	} {
		if got := readWindowsVersionString(t, target, query); got != want {
			t.Errorf("version resource %s = %q, want %q", query, got, want)
		}
	}
	strs := must(winversion.ReadFile(target))(t)
	if strs[winversion.KeyProductVersion] != info.Version || strs[winversion.KeyAppID] != info.ID {
		t.Fatalf("winversion.ReadFile = %v", strs)
	}
}

func readWindowsVersionString(t *testing.T, path, query string) string {
	t.Helper()
	dll := syscall.NewLazyDLL("version.dll")
	sizeProc, infoProc, queryProc := dll.NewProc("GetFileVersionInfoSizeW"), dll.NewProc("GetFileVersionInfoW"), dll.NewProc("VerQueryValueW")
	for _, proc := range []*syscall.LazyProc{sizeProc, infoProc, queryProc} {
		noErr(t, proc.Find())
	}
	widePath := must(syscall.UTF16PtrFromString(path))(t)
	var handle uint32
	size, _, callErr := sizeProc.Call(uintptr(unsafe.Pointer(widePath)), uintptr(unsafe.Pointer(&handle)))
	runtime.KeepAlive(widePath)
	if size == 0 {
		t.Fatalf("GetFileVersionInfoSizeW: %v", windowsResourceCallError("GetFileVersionInfoSizeW", callErr))
	}
	buf := make([]byte, int(size))
	ok, _, callErr := infoProc.Call(uintptr(unsafe.Pointer(widePath)), 0, size, uintptr(unsafe.Pointer(&buf[0])))
	runtime.KeepAlive(widePath)
	runtime.KeepAlive(buf)
	if ok == 0 {
		t.Fatalf("GetFileVersionInfoW: %v", windowsResourceCallError("GetFileVersionInfoW", callErr))
	}
	return queryWindowsVersionBuffer(t, queryProc, buf, query)
}

func queryWindowsVersionBuffer(t *testing.T, queryProc *syscall.LazyProc, buf []byte, query string) string {
	t.Helper()
	wideQuery := must(syscall.UTF16PtrFromString(query))(t)
	var value uintptr
	var length uint32
	ok, _, callErr := queryProc.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(wideQuery)), uintptr(unsafe.Pointer(&value)), uintptr(unsafe.Pointer(&length)))
	runtime.KeepAlive(wideQuery)
	runtime.KeepAlive(buf)
	if ok == 0 || value == 0 || length == 0 {
		t.Fatalf("VerQueryValueW(%q): %v", query, windowsResourceCallError("VerQueryValueW", callErr))
	}
	base := uintptr(unsafe.Pointer(&buf[0]))
	if value < base || value-base > uintptr(len(buf)) || uintptr(len(buf))-(value-base) < uintptr(length)*2 {
		t.Fatalf("VerQueryValueW(%q) out of bounds", query)
	}
	return syscall.UTF16ToString(unsafe.Slice((*uint16)(unsafe.Pointer(&buf[value-base])), int(length)))
}

func TestWindowsVersionResourceErrorIsNamed(t *testing.T) {
	if err := writeWindowsVersionResource(filepath.Join(t.TempDir(), "missing.exe"), windowsDesktopVersion{
		Name: "Missing", ID: "dev.gofastr.missing", Version: "1.0.0",
	}); err == nil {
		t.Fatal("succeeded for missing executable")
	}
}
