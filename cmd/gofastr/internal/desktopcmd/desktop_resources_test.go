package desktopcmd

import (
	"archive/zip"
	"encoding/binary"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// thinMachO is a Mach-O header of the given file type with no load commands.
func thinMachO(fileType uint32) string {
	b := make([]byte, 32)
	for i, v := range []uint32{0xfeedfacf, 0x0100000c, 0, fileType} { // 64-bit, arm64
		binary.LittleEndian.PutUint32(b[i*4:], v)
	}
	return string(b)
}

// fatMachO is a universal file holding one slice.
func fatMachO(slice string) string {
	b := make([]byte, 64, 64+len(slice))
	for i, v := range []uint32{0xcafebabe, 1, 0x0100000c, 0, 64, uint32(len(slice)), 6} {
		binary.BigEndian.PutUint32(b[i*4:], v)
	}
	return string(b) + slice
}

// minimalPE is a 64-bit Windows header, its security directory set when signed.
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

const (
	machOObject  = 1
	machOProgram = 2
	machOLibrary = 6
)

// resourceFolder writes files as a --resources folder; those under bin/ are executable.
func resourceFolder(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		path, mode := filepath.Join(dir, filepath.FromSlash(name)), os.FileMode(0o600)
		if strings.HasPrefix(name, "bin/") {
			mode = 0o700
		}
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte(body), mode)); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestDesktopResourcesRefusals(t *testing.T) {
	good := resourceFolder(t, map[string]string{"a": "1"})
	link := resourceFolder(t, map[string]string{"a": "1"})
	if err := os.Symlink("a", filepath.Join(link, "b")); err != nil {
		t.Skipf("links need a privilege here: %v", err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(good, alias); err != nil {
		t.Fatal(err)
	}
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
			t.Errorf("%s: %v; want an error with %q", name, err, c.want)
		}
		if _, err := os.Lstat(c.out); c.out == elsewhere && !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s: the output folder appeared", name)
		}
	}
	files, err := listDesktopResources(desktopBuildFlags{resources: alias, out: elsewhere, format: "tar.gz"}, "linux")
	if err != nil || len(files) != 1 {
		t.Errorf("a linked folder: %v, %v; want its one file", files, err)
	}
}

// Every program and library in the folder is signed, with the bundle's own
// arguments, before the signature over the bundle.
func TestMacBuildSignsItsResources(t *testing.T) {
	resources := resourceFolder(t, map[string]string{
		"bin/helper":    thinMachO(machOProgram),
		"lib/a.dylib":   fatMachO(thinMachO(machOLibrary)),
		"lib/crt0.o":    thinMachO(machOObject),
		"lib/A.class":   "\xca\xfe\xba\xbe\x00\x00\x00\x34 java",
		"bin/script.sh": "#!/bin/sh\n",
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
	for name, exec := range map[string]bool{"bin/helper": true, "bin/script.sh": true, "lib/crt0.o": false} {
		st, err := os.Stat(filepath.Join(folder, filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		if got := st.Mode()&0o100 != 0; got != exec {
			t.Errorf("%s executable = %v, want %v", name, got, exec)
		}
	}
}

func TestMacBuildReportsAnUnsignableResource(t *testing.T) {
	resources := resourceFolder(t, map[string]string{"bin/helper": thinMachO(machOProgram)})
	calls := fakeRunTool(t, func(string, []string) (string, error) { return "no identity", errors.New("exit 1") })
	out, code, _ := buildFixtureBundle(t, "Tools", "--sign", "Dev", "--resources", resources)
	if code != -1 || len(*calls) != 1 || !strings.Contains(out, "helper: exit 1\nno identity") {
		t.Fatalf("exit %d after %d calls: %s; want the helper's failure and no signature over the bundle", code, len(*calls), out)
	}
}

func TestNotarizeSignsResourcesUnderTheHardenedRuntime(t *testing.T) {
	resources := resourceFolder(t, map[string]string{"bin/helper": thinMachO(machOProgram)})
	entitlements := filepath.Join(t.TempDir(), "app.plist")
	if err := os.WriteFile(entitlements, []byte(generatedEntitlements), 0o600); err != nil {
		t.Fatal(err)
	}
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
	files := map[string]string{"bin/ours.exe": minimalPE(false), "bin/theirs.EXE": minimalPE(true), "lib/ours.dll": minimalPE(false), "readme.txt": "MZ"}
	dir := resourceFolder(t, files)
	list, err := listDesktopResources(desktopBuildFlags{resources: dir, out: t.TempDir()}, "windows")
	if err != nil {
		t.Fatal(err)
	}
	got, err := unsignedPE(dir, list)
	want := []string{filepath.Join(dir, "bin", "ours.exe"), filepath.Join(dir, "lib", "ours.dll")}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("unsignedPE = %q, %v; want %q", got, err, want)
	}
	if err := os.WriteFile(want[0], []byte("not a program"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := unsignedPE(dir, list); err == nil {
		t.Fatalf("unsignedPE = %q; want an error for a file signtool cannot sign", got)
	}
}

// windowsStage is a staged Windows build of version, with a resources folder when helper is set.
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
		if err := installWindowsDesktop(windowsStage(t, c.version, c.helper), out, "Notes"); err != nil {
			t.Fatal(err)
		}
		exe, err := os.ReadFile(filepath.Join(out, "Notes.exe"))
		if err != nil || string(exe) != "exe "+c.version {
			t.Fatalf("Notes.exe = %q, %v; want version %s", exe, err, c.version)
		}
		if got, err := os.ReadFile(helper); string(got) != c.helper || (c.helper == "") != errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("version %s: helper = %q, %v; want %q", c.version, got, err, c.helper)
		}
	}
}

func TestWindowsBuildFailureKeepsTheEarlierBuild(t *testing.T) {
	for name, breakIt := range map[string]func(stage, out string) error{
		"no new executable": func(stage, _ string) error { return os.Remove(filepath.Join(stage, "Notes.exe")) },
		// Like a running program on Windows, it can be renamed and not deleted.
		"old executable stays": func(_, out string) error {
			exe := filepath.Join(out, "Notes.exe")
			return errors.Join(os.Remove(exe), os.MkdirAll(filepath.Join(exe, "held"), 0o700))
		},
	} {
		for _, newHelper := range []string{"helper 2", ""} {
			t.Run(name+"/"+newHelper, func(t *testing.T) {
				stage, out := windowsStage(t, "2", newHelper), windowsStage(t, "1", "helper 1")
				if err := breakIt(stage, out); err != nil {
					t.Fatal(err)
				}
				before := treeContents(t, out)
				if err := installWindowsDesktop(stage, out, "Notes"); err == nil {
					t.Fatal("the broken build installed")
				}
				if after := treeContents(t, out); !maps.Equal(after, before) {
					t.Errorf("after the failure the folder holds %q, want %q", after, before)
				}
			})
		}
	}
}

func treeContents(t *testing.T, dir string) map[string]string {
	t.Helper()
	contents := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			contents[path] = "folder"
			return err
		}
		data, err := os.ReadFile(path)
		contents[path] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return contents
}

func TestWindowsZipHoldsItsResources(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "Notes.zip")
	if err := zipWindowsBundle(windowsStage(t, "1", "helper"), "Notes", dest); err != nil {
		t.Fatal(err)
	}
	zr, err := zip.OpenReader(dest)
	if err != nil {
		t.Fatal(err)
	}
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
	extra, err := extraLinkerFlags(desktopBuildFlags{resources: "packaging", ldflags: "-w"})
	if want := " -X " + builtResourcesVar + "=1 -w"; err != nil || extra != want {
		t.Fatalf("extraLinkerFlags = %q, %v; want %q", extra, err, want)
	}
}
