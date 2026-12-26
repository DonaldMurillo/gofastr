package desktopcmd

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"debug/elf"
	"encoding/hex"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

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
