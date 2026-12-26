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
