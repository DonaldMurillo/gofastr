package update

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/fileperm/filepermtest"
	"github.com/DonaldMurillo/gofastr/internal/linuxbundle"
	"github.com/DonaldMurillo/gofastr/internal/linuxbundle/linuxbundletest"
	"github.com/DonaldMurillo/gofastr/internal/winversion"
	"github.com/DonaldMurillo/gofastr/internal/winversion/winversiontest"
)

type zipEntry = struct {
	content []byte
	mode    fs.FileMode
}
type zipEntries = map[string]zipEntry

func buildZip(t *testing.T, entries map[string]struct {
	content []byte
	mode    fs.FileMode
}) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, e := range entries {
		hdr := &zip.FileHeader{Name: name, Method: zip.Deflate}
		hdr.SetMode(e.mode)
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatal(err)
		}
		if e.content != nil {
			if _, err := w.Write(e.content); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func bundleZip(t *testing.T) []byte {
	t.Helper()
	return buildZip(t, zipEntries{
		"Notes.app/":                     {nil, 0o755 | fs.ModeDir},
		"Notes.app/Contents/":            {nil, 0o755 | fs.ModeDir},
		"Notes.app/Contents/MacOS/":      {nil, 0o755 | fs.ModeDir},
		"Notes.app/Contents/MacOS/Notes": {[]byte("#!binary\n"), 0o755},
		"Notes.app/Contents/Info.plist":  {testInfoPlist("dev.gofastr.notes", "1.2.0"), 0o644},
		"Notes.app/Contents/Resources/":  {nil, 0o755 | fs.ModeDir},
	})
}

func testInfoPlist(id, version string) []byte {
	return []byte(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>CFBundleName</key>
	<string>Notes</string>
	<key>CFBundleIdentifier</key>
	<string>` + id + `</string>
	<key>CFBundleShortVersionString</key>
	<string>` + version + `</string>
	<key>NSAppTransportSecurity</key>
	<dict>
		<key>CFBundleIdentifier</key>
		<string>nested.is.ignored</string>
	</dict>
	<key>NSHighResolutionCapable</key>
	<true/>
</dict>
</plist>
`)
}

func TestExtractZipWritesBundle(t *testing.T) {
	dest := t.TempDir()
	app, err := ExtractZip(bundleZip(t), dest, "Notes.app")
	if err != nil || app != filepath.Join(dest, "Notes.app") {
		t.Fatalf("app = %q, %v", app, err)
	}
	filepermtest.AssertMode(t, filepath.Join(app, "Contents", "MacOS", "Notes"), 0o755)
	plist := filepath.Join(app, "Contents", "Info.plist")
	filepermtest.AssertMode(t, plist, 0o644)
	if data, err := os.ReadFile(plist); err != nil || len(data) == 0 {
		t.Fatalf("plist = %q, %v", data, err)
	}
}

func TestExtractZipRefusesEscapeEntries(t *testing.T) {
	for _, evil := range []string{"../evil.txt", "Notes.app/../../evil.txt", "/etc/evil", "Notes.app/Contents/../../../../../../../../tmp/evil.txt", `..\evil.txt`, "C:/evil.txt"} {
		data := buildZip(t, zipEntries{"Notes.app/Contents/Info.plist": {[]byte("x"), 0o644}, evil: {[]byte("x"), 0o644}})
		if _, err := ExtractZip(data, t.TempDir(), "Notes.app"); !errors.Is(err, ErrBadArchive) {
			t.Errorf("entry %q: err = %v", evil, err)
		}
	}
}

func TestExtractZipRefusesWrongRoot(t *testing.T) {
	two := append(bundleZip(t), buildZip(t, zipEntries{"Extra.app/Contents/x": {[]byte("x"), 0o644}})...)
	for name, data := range map[string][]byte{
		"other":     buildZip(t, zipEntries{"Other.app/Contents/x": {[]byte("x"), 0o644}}),
		"two roots": two,
		"flat file": buildZip(t, zipEntries{"Notes.app": {[]byte("x"), 0o755}}),
		"not a zip": []byte("not a zip"),
	} {
		if _, err := ExtractZip(data, t.TempDir(), "Notes.app"); !errors.Is(err, ErrBadArchive) {
			t.Fatalf("%s: err = %v", name, err)
		}
	}
}

func TestExtractZipRefusesSymlinkEntry(t *testing.T) {
	data := buildZip(t, zipEntries{
		"Notes.app/Contents/":           {nil, 0o755 | fs.ModeDir},
		"Notes.app/Contents/Info.plist": {[]byte("x"), 0o644},
		"Notes.app/Contents/link":       {[]byte("../../../../etc/passwd"), fs.ModeSymlink | 0o777},
	})
	if _, err := ExtractZip(data, t.TempDir(), "Notes.app"); !errors.Is(err, ErrBadArchive) {
		t.Fatalf("err = %v, want ErrBadArchive", err)
	}
}

func TestExtractZipKeepsStagingInsideRoot(t *testing.T) {
	outside := t.TempDir()
	dest := filepath.Join(outside, "stage")
	if err := os.Mkdir(dest, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := ExtractZip(bundleZip(t), dest, "Notes.app"); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(outside); err != nil || len(entries) != 1 || entries[0].Name() != "stage" {
		t.Fatalf("outside dir = %v, %v", entries, err)
	}
}

func TestVerifyArchiveChecksSumAndSize(t *testing.T) {
	data := bundleZip(t)
	sum := sha256.Sum256(data)
	entry := PlatformEntry{URL: "https://example.com/Notes.zip", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data))}
	if err := VerifyArchive(data, entry); err != nil {
		t.Fatal(err)
	}
	tampered := bytes.Clone(data)
	tampered[len(tampered)-1] ^= 0xff
	if err := VerifyArchive(tampered, entry); !errors.Is(err, ErrBadArchive) {
		t.Fatalf("tampered = %v", err)
	}
	entry.Size++
	if err := VerifyArchive(data, entry); !errors.Is(err, ErrBadArchive) {
		t.Fatalf("size mismatch = %v", err)
	}
	entry.SHA256, entry.Size = "zz"+entry.SHA256[2:], int64(len(data))
	if err := VerifyArchive(data, entry); !errors.Is(err, ErrBadArchive) {
		t.Fatalf("bad hex = %v", err)
	}
}

func TestCleanEntryNameRefusesEscapes(t *testing.T) {
	for _, name := range []string{"Notes.app", "Notes.app/Contents/Info.plist", "Notes.app/Contents/MacOS/Notes"} {
		if got, good := cleanEntryName(name); !good || got != name {
			t.Errorf("cleanEntryName(%q) = %q, %v", name, got, good)
		}
	}
	for _, name := range []string{"..", "../evil", "Notes.app/../../evil", "/etc/passwd", "Notes.app/Contents/../../../../../../../../tmp/evil.txt", `..\\evil`, `\\.\\etc`, "C:/evil.txt", "c:/evil.txt", "."} {
		if _, good := cleanEntryName(name); good {
			t.Errorf("cleanEntryName(%q) accepted", name)
		}
	}
}

func TestExtractZipRefusesTooManyEntries(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	dir := &zip.FileHeader{Name: "Notes.app/", Method: zip.Store}
	dir.SetMode(fs.ModeDir | 0o755)
	if _, err := zw.CreateHeader(dir); err != nil {
		t.Fatal(err)
	}
	for i := range maxZipEntries {
		if _, err := zw.CreateHeader(&zip.FileHeader{Name: "Notes.app/" + strconv.Itoa(i), Method: zip.Store}); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	dest := t.TempDir()
	if _, err := ExtractZip(buf.Bytes(), dest, "Notes.app"); !errors.Is(err, ErrBadArchive) {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Lstat(filepath.Join(dest, "Notes.app")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("over-cap archive extracted: %v", err)
	}
}

func TestExtractZipRefusesEntryDeclaredTooLarge(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	dir := &zip.FileHeader{Name: "Notes.app/", Method: zip.Store}
	dir.SetMode(fs.ModeDir | 0o755)
	if _, err := zw.CreateHeader(dir); err != nil {
		t.Fatal(err)
	}
	body := []byte("tiny")
	hdr := &zip.FileHeader{Name: "Notes.app/bomb", Method: zip.Store, CRC32: crc32.ChecksumIEEE(body), CompressedSize64: uint64(len(body)), UncompressedSize64: maxEntrySize + 1}
	hdr.SetMode(0o644)
	w, err := zw.CreateRaw(hdr)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	dest := t.TempDir()
	if _, err := ExtractZip(buf.Bytes(), dest, "Notes.app"); !errors.Is(err, ErrBadArchive) {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Lstat(filepath.Join(dest, "Notes.app", "bomb")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("oversize entry opened: %v", err)
	}
}

func TestExtractZipNeedsTheNamedRootDirectory(t *testing.T) {
	for name, entries := range map[string]zipEntries{
		"no root directory entry":   {"Notes.app/Contents/x": {[]byte("x"), 0o644}},
		"a file under another root": {"Notes.app/": {nil, 0o755 | fs.ModeDir}, "Other.app/Contents/x": {[]byte("x"), 0o644}},
	} {
		if _, err := ExtractZip(buildZip(t, entries), t.TempDir(), "Notes.app"); !errors.Is(err, ErrBadArchive) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestExtractRootOnlyCreatesRoot(t *testing.T) {
	app, err := ExtractZip(buildZip(t, zipEntries{"Notes.app/": {nil, fs.ModeDir | 0o755}}), t.TempDir(), "Notes.app")
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(app); err != nil || !info.IsDir() {
		t.Fatalf("missing bundle: %v", err)
	}
}

func TestExtractDirectoriesRefusePublicWrites(t *testing.T) {
	if got := dirPerm(fs.ModeDir | 0o777); got&0o022 != 0 {
		t.Fatalf("directory retains public write mode: %o", got)
	}
}

type tarEntry struct {
	hdr  tar.Header
	body string
}

func tarGz(t *testing.T, entries ...tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		hdr := e.hdr
		if hdr.Typeflag == tar.TypeReg && hdr.Size == 0 {
			hdr.Size = int64(len(e.body))
		}
		if err := tw.WriteHeader(&hdr); err != nil {
			t.Fatal(err)
		}
		if hdr.Size > int64(len(e.body)) {
			_ = tw.Flush()
			break
		}
		if e.body != "" {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	_ = tw.Close()
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func reg(name string, mode int64, body string) tarEntry {
	return tarEntry{tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: mode}, body}
}

func TestExtractTarGzWritesOneRoot(t *testing.T) {
	dest := t.TempDir()
	root, err := ExtractTarGz(tarGz(t,
		reg("app-1.0.0/bin/app", 0o4777, "exe"),
		reg("app-1.0.0/README.txt", 0o666, "readme"),
		tarEntry{tar.Header{Name: "app-1.0.0/docs/", Typeflag: tar.TypeDir, Mode: 0o777}, ""},
	), dest)
	if err != nil || root != filepath.Join(dest, "app-1.0.0") {
		t.Fatalf("root = %q, %v", root, err)
	}
	for name, want := range map[string]os.FileMode{"bin/app": 0o755, "README.txt": 0o644, "docs": 0o755 | os.ModeDir} {
		st, err := os.Lstat(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS != "windows" {
			if got := st.Mode() & (os.ModePerm | os.ModeDir | os.ModeSetuid | os.ModeSetgid | os.ModeSticky); got != want {
				t.Errorf("%s mode = %v, want %v", name, got, want)
			}
		}
	}
}

func TestExtractTarGzRefusesUnsafeArchives(t *testing.T) {
	for name, data := range map[string][]byte{
		"a symlink":                   tarGz(t, reg("app/a", 0o644, "x"), tarEntry{tar.Header{Name: "app/link", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"}, ""}),
		"a hard link":                 tarGz(t, reg("app/a", 0o644, "x"), tarEntry{tar.Header{Name: "app/link", Typeflag: tar.TypeLink, Linkname: "app/a"}, ""}),
		"a FIFO":                      tarGz(t, tarEntry{tar.Header{Name: "app/fifo", Typeflag: tar.TypeFifo}, ""}),
		"a name that escapes":         tarGz(t, reg("app/../../escape", 0o644, "x")),
		"a name that leaves the root": tarGz(t, reg("app/a", 0o644, "x"), reg("app/../escape", 0o644, "x")),
		"a character device":          tarGz(t, tarEntry{tar.Header{Name: "app/dev", Typeflag: tar.TypeChar, Devmajor: 1, Devminor: 3}, ""}),
		"an absolute name":            tarGz(t, reg("/app/a", 0o644, "x")),
		"a backslash":                 tarGz(t, reg(`app\a`, 0o644, "x")),
		"two top-level names":         tarGz(t, reg("app/a", 0o644, "x"), reg("other/b", 0o644, "y")),
		"a repeated entry":            tarGz(t, reg("app/a", 0o644, "x"), reg("app/a", 0o644, "y")),
		"a file as the root":          tarGz(t, reg("app", 0o644, "x")),
		"an empty archive":            tarGz(t),
		"not gzip":                    []byte("plain bytes"),
		"an oversized entry":          tarGz(t, tarEntry{tar.Header{Name: "app/big", Typeflag: tar.TypeReg, Size: maxEntrySize + 1}, ""}),
	} {
		t.Run(name, func(t *testing.T) {
			dest := t.TempDir()
			if _, err := ExtractTarGz(data, dest); !errors.Is(err, ErrBadArchive) {
				t.Fatalf("ExtractTarGz = %v, want ErrBadArchive", err)
			}
			if _, err := os.Lstat(filepath.Join(filepath.Dir(dest), "escape")); err == nil {
				t.Fatal("entry written outside dest")
			}
		})
	}
}

func writeLinuxArchive(t *testing.T, dir string, spec linuxbundletest.Spec) string {
	t.Helper()
	p := filepath.Join(dir, "bundle.tar.gz")
	if err := os.WriteFile(p, linuxbundletest.TarGz(t, spec, linuxbundletest.Entries(spec)), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestWriteFeedChecksALinuxArchive(t *testing.T) {
	spec := linuxbundletest.Default("1.2.0")
	spec.Arch = "amd64"
	dir := t.TempDir()
	keyPath, _, _, _ := writeKeyFile(t, dir)
	archive, url := writeLinuxArchive(t, dir, spec), "https://example.com/notes.tar.gz"
	if err := WriteFeed(filepath.Join(dir, "ok"), keyPath, "1.2.0", "", "linux-amd64", archive, url, 0); err != nil {
		t.Fatalf("matching Linux archive refused: %v", err)
	}
	for name, tc := range map[string]struct{ ver, plat, arch string }{
		"another version":  {"1.3.0", "linux-amd64", archive},
		"another platform": {"1.2.0", "linux-arm64", archive},
		"a zip":            {"1.2.0", "linux-amd64", writeArchive(t, dir)},
	} {
		t.Run(name, func(t *testing.T) {
			err := WriteFeed(filepath.Join(dir, name), keyPath, tc.ver, "", tc.plat, tc.arch, url, 0)
			if err == nil || strings.Contains(err.Error(), dir) {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func lower[T any](t *testing.T, cap *T, v T) {
	old := *cap
	*cap = v
	t.Cleanup(func() { *cap = old })
}

func TestExtractTarGzHoldsItsCaps(t *testing.T) {
	t.Run("entries", func(t *testing.T) {
		lower(t, &maxTarEntries, 3)
		if _, err := ExtractTarGz(tarGz(t, reg("app/a", 0o644, "a"), reg("app/b", 0o644, "b"), reg("app/c", 0o644, "c")), t.TempDir()); err != nil {
			t.Fatal(err)
		}
		if _, err := ExtractTarGz(tarGz(t, reg("app/a", 0o644, "a"), reg("app/b", 0o644, "b"), reg("app/c", 0o644, "c"), reg("app/d", 0o644, "d")), t.TempDir()); !errors.Is(err, ErrBadArchive) || !strings.Contains(err.Error(), "too many entries") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("one entry", func(t *testing.T) {
		lower(t, &maxTarEntry, 4)
		dest := t.TempDir()
		if _, err := ExtractTarGz(tarGz(t, reg("app/big", 0o644, "12345")), dest); !errors.Is(err, ErrBadArchive) || !strings.Contains(err.Error(), "entry too large") {
			t.Fatalf("err = %v", err)
		}
		if _, err := os.Lstat(filepath.Join(dest, "app", "big")); err == nil {
			t.Fatal("oversized entry written")
		}
	})
	t.Run("total", func(t *testing.T) {
		lower(t, &maxTarTotal, 8)
		if _, err := ExtractTarGz(tarGz(t, reg("app/a", 0o644, "12345"), reg("app/b", 0o644, "12345")), t.TempDir()); !errors.Is(err, ErrBadArchive) || !strings.Contains(err.Error(), "expands too large") {
			t.Fatalf("err = %v", err)
		}
	})
}

func checkBadLinuxFeedArchive(t *testing.T, keyPath, root, name string, data []byte) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "bundle.tar.gz")
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	err := WriteFeed(filepath.Join(t.TempDir(), "feed"), keyPath, "1.2.0", "", "linux-amd64", p, "https://example.com/a.tar.gz", 0)
	if err == nil {
		t.Fatal("WriteFeed accepted bad Linux archive")
	}
	if name == "no manifest" && !strings.Contains(err.Error(), "has no "+root+"/manifest.json") {
		t.Fatalf("WriteFeed = %v", err)
	}
}

func TestWriteFeedRefusesABadLinuxArchive(t *testing.T) {
	spec := linuxbundletest.Default("1.2.0")
	spec.Arch = "amd64"
	dir := t.TempDir()
	keyPath, _, _, _ := writeKeyFile(t, dir)
	root := "dev.gofastr.notes-1.2.0-linux-amd64"
	var manifest string
	var noManifest, renamed []tarEntry
	for _, e := range linuxbundletest.Entries(spec) {
		renamed = append(renamed, reg("renamed-root/"+e.Name, e.Mode, string(e.Data)))
		if e.Name == "manifest.json" {
			manifest = string(e.Data)
			continue
		}
		noManifest = append(noManifest, reg(root+"/"+e.Name, e.Mode, string(e.Data)))
	}
	with := func(extra ...tarEntry) []tarEntry { return append(append([]tarEntry(nil), noManifest...), extra...) }
	if err := os.WriteFile(filepath.Join(dir, "ok.tar.gz"), tarGz(t, with(reg(root+"/manifest.json", 0o644, manifest))...), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteFeed(filepath.Join(dir, "ok"), keyPath, "1.2.0", "", "linux-amd64", filepath.Join(dir, "ok.tar.gz"), "https://example.com/a.tar.gz", 0); err != nil {
		t.Fatalf("control archive refused: %v", err)
	}
	for name, data := range map[string][]byte{
		"a root build does not write": tarGz(t, renamed...),
		"no manifest":                 tarGz(t, noManifest...),
		"two manifests":               tarGz(t, with(reg(root+"/manifest.json", 0o644, manifest), reg(root+"/manifest.json", 0o644, manifest))...),
		"an oversized manifest":       tarGz(t, with(reg(root+"/manifest.json", 0o644, strings.Repeat(" ", linuxbundle.MaxManifest+1)))...),
	} {
		t.Run(name, func(t *testing.T) { checkBadLinuxFeedArchive(t, keyPath, root, name, data) })
	}
}

func TestExtractTarGzCapsTheExpandedStream(t *testing.T) {
	lower(t, &maxTarStream, 64<<10)
	if _, err := ExtractTarGz(tarGz(t, reg("app/a", 0o644, "small")), t.TempDir()); err != nil {
		t.Fatal(err)
	}
	var entries []tarEntry
	for i := range 4 {
		e := reg("app/f"+strconv.Itoa(i), 0o644, "x")
		e.hdr.PAXRecords = map[string]string{"comment": strings.Repeat("p", 30<<10)}
		e.hdr.Format = tar.FormatPAX
		entries = append(entries, e)
	}
	if _, err := ExtractTarGz(tarGz(t, entries...), t.TempDir()); !errors.Is(err, ErrBadArchive) || !strings.Contains(err.Error(), "expands too large") {
		t.Fatalf("err = %v", err)
	}
}

func TestMoveTreeRenameAndCopy(t *testing.T) {
	src := t.TempDir()
	if err := errors.Join(os.MkdirAll(filepath.Join(src, "Notes.app", "Contents"), 0o755),
		os.WriteFile(filepath.Join(src, "Notes.app", "Contents", "Info.plist"), []byte("x"), 0o600)); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "Notes.app")
	if err := MoveTree(filepath.Join(src, "Notes.app"), dst); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dst, "Contents", "Info.plist")); err != nil {
		t.Fatalf("copied file missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(src, "Notes.app")); !os.IsNotExist(err) {
		t.Fatalf("source survived MoveTree: %v", err)
	}
}

func TestMoveTreeRefusesExistingDestination(t *testing.T) {
	src, dst := filepath.Join(t.TempDir(), "src"), filepath.Join(t.TempDir(), "dst")
	if err := errors.Join(os.WriteFile(src, []byte("new"), 0o600), os.WriteFile(dst, []byte("old"), 0o600)); err != nil {
		t.Fatal(err)
	}
	if err := MoveTree(src, dst); err == nil {
		t.Fatal("MoveTree replaced existing destination")
	}
	if got, _ := os.ReadFile(dst); string(got) != "old" {
		t.Fatalf("destination lost: %q", got)
	}
}

func TestMoveTreeCrossVolumeFallback(t *testing.T) {
	src := t.TempDir()
	file := filepath.Join(src, "Notes.app", "Contents", "MacOS", "Notes")
	if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o755), os.WriteFile(file, []byte("bin"), 0o755), os.Chmod(file, 0o755)); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "Notes.app")
	if err := copyTree(filepath.Join(src, "Notes.app"), dst); err != nil {
		t.Fatal(err)
	}
	filepermtest.AssertMode(t, filepath.Join(dst, "Contents", "MacOS", "Notes"), 0o755)
}

func TestExecRunnerReportsFailureWithoutLeakingPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix command test")
	}
	if err := (ExecRunner{}).Run("true"); err != nil {
		t.Fatalf("true failed: %v", err)
	}
	if err := (ExecRunner{}).Run("false"); err == nil {
		t.Fatal("false succeeded")
	}
	if err := (ExecRunner{}).Run("definitely-not-a-command-xyz"); err == nil {
		t.Fatal("missing command succeeded")
	}
}

func TestUnsupportedPlatformRefusesEverywhere(t *testing.T) {
	if (runtime.GOOS == "darwin" && (runtime.GOARCH == "arm64" || runtime.GOARCH == "amd64")) || runtime.GOOS == "windows" {
		t.Skip("native platform is default here")
	}
	p := DefaultPlatform(nil, nil)
	if _, _, ok := p.Bundle(); p.Version() != "" || p.Identifier() != "" || ok {
		t.Fatal("unsupported platform reported version/id/bundle")
	}
	if !errors.Is(p.VerifySignature("/x"), ErrUnsupportedApply) || !errors.Is(p.Relaunch("/x"), ErrUnsupportedApply) {
		t.Fatal("unsupported platform did not refuse apply")
	}
}

func TestLogDetailDropsPaths(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "Notes.app")
	_, statErr := os.Lstat(dir)
	renameErr := os.Rename(dir, dir+".old")
	var pe *fs.PathError
	if !errors.As(statErr, &pe) {
		t.Fatalf("want *fs.PathError, got %v", statErr)
	}
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"path error":         {statErr, pe.Op},
		"link error":         {renameErr, "rename"},
		"wrapped path error": {fmt.Errorf("desktop: create data dir %s: %w", dir, statErr), pe.Op},
		"MoveTree fixed":     {errMoveDestExists, errMoveDestExists.Error()},
		"other error":        {fmt.Errorf("must be absolute, got %q", dir), "not a file-system error"},
	} {
		t.Run(name, func(t *testing.T) {
			if tc.err == nil {
				t.Fatal("premise failed")
			}
			got := LogDetail(tc.err)
			if strings.Contains(got, dir) || strings.Contains(got, filepath.Dir(dir)) || strings.Contains(got, "Notes.app") || !strings.HasPrefix(got, tc.want) {
				t.Fatalf("LogDetail(%v) = %q, want prefix %q without path", tc.err, got, tc.want)
			}
		})
	}
}

func TestRelativeToArgsRewritesAbsolutePaths(t *testing.T) {
	app := filepath.Join(t.TempDir(), "update-123", "Notes.app")
	out := app + ": invalid signature (code or signature have been modified)\nIn subcomponent: " + filepath.Join(app, "Contents", "MacOS", "Notes") + "\n" + app + ": --verify failed\n"
	want := "Notes.app: invalid signature (code or signature have been modified)\nIn subcomponent: " + filepath.Join("Notes.app", "Contents", "MacOS", "Notes") + "\nNotes.app: --verify failed\n"
	if got := relativeToArgs(out, []string{"--verify", "--deep", "--strict", app}); strings.Contains(got, filepath.Dir(app)) || got != want {
		t.Fatalf("relativeToArgs =\n%s\nwant\n%s", got, want)
	}
}

func TestParseInfoPlistReadsIdentity(t *testing.T) {
	info, err := ParseInfoPlist(testInfoPlist("dev.gofastr.notes", "1.2.0"))
	if err != nil || info.Identifier != "dev.gofastr.notes" || info.ShortVersion != "1.2.0" {
		t.Fatalf("info = %+v, %v", info, err)
	}
}

func TestParseInfoPlistRefusesAmbiguity(t *testing.T) {
	good := string(testInfoPlist("dev.gofastr.notes", "1.2.0"))
	for name, body := range map[string]string{
		"binary":         "bplist00" + good,
		"missing id":     strings.Replace(good, "<key>CFBundleIdentifier</key>\n\t<string>dev.gofastr.notes</string>", "", 1),
		"missing ver":    strings.Replace(good, "<key>CFBundleShortVersionString</key>\n\t<string>1.2.0</string>", "", 1),
		"duplicate ver":  strings.Replace(good, "<key>NSHighResolutionCapable</key>", "<key>CFBundleShortVersionString</key><string>9.9.9</string><key>NSHighResolutionCapable</key>", 1),
		"non-string ver": strings.Replace(good, "<string>1.2.0</string>", "<integer>1</integer>", 1),
		"empty id":       strings.Replace(good, "<string>dev.gofastr.notes</string>", "<string></string>", 1),
		"array root":     strings.Replace(strings.Replace(good, "<dict>\n\t<key>CFBundleName", "<array><dict>\n\t<key>CFBundleName", 1), "</dict>\n</plist>", "</dict></array>\n</plist>", 1),
		"not xml":        "not a plist",
	} {
		if info, err := ParseInfoPlist([]byte(body)); !errors.Is(err, ErrBadBundleInfo) {
			t.Errorf("%s: info=%+v err=%v", name, info, err)
		}
	}
}

func TestReadBundleInfoFromExtractedApp(t *testing.T) {
	app, err := ExtractZip(bundleZip(t), t.TempDir(), "Notes.app")
	if err != nil {
		t.Fatal(err)
	}
	if info, err := ReadBundleInfo(app); err != nil || info.ShortVersion != "1.2.0" || info.Identifier != "dev.gofastr.notes" {
		t.Fatalf("info = %+v, %v", info, err)
	}
	if err := os.Remove(filepath.Join(app, "Contents", "Info.plist")); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadBundleInfo(app); !errors.Is(err, ErrBadBundleInfo) {
		t.Fatalf("missing plist read: %v", err)
	}
}

func TestReadBundleInfoStaysInsideBundle(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "Info.plist")
	app := filepath.Join(t.TempDir(), "Notes.app")
	if err := errors.Join(os.WriteFile(outside, testInfoPlist("dev.gofastr.notes", "1.2.0"), 0o600),
		os.MkdirAll(filepath.Join(app, "Contents"), 0o700),
		os.Symlink(outside, filepath.Join(app, "Contents", "Info.plist"))); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadBundleInfo(app); !errors.Is(err, ErrBadBundleInfo) {
		t.Fatalf("symlinked Info.plist read: %v", err)
	}
}

func TestWriteFeedRefusesVersionMismatch(t *testing.T) {
	dir := t.TempDir()
	keyPath, _, _, _ := writeKeyFile(t, dir)
	archive := writeArchive(t, dir)
	if err := WriteFeed(filepath.Join(dir, "out"), keyPath, "1.3.0", "", "darwin-arm64", archive, "https://e.com/a.zip", 0); err == nil || !strings.Contains(err.Error(), "CFBundleShortVersionString") {
		t.Fatalf("mismatch err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "out", "manifest.json")); !os.IsNotExist(err) {
		t.Fatal("refused feed wrote manifest.json")
	}
	noPlist := writeZipFile(t, filepath.Join(dir, "noplist.zip"), zipEntries{
		"Notes.app/": {nil, 0o755 | fs.ModeDir}, "Notes.app/Contents/": {nil, 0o755 | fs.ModeDir},
		"Notes.app/Contents/MacOS/": {nil, 0o755 | fs.ModeDir}, "Notes.app/Contents/MacOS/Notes": {[]byte("x"), 0o755},
	})
	if err := WriteFeed(filepath.Join(dir, "o2"), keyPath, "1.2.0", "", "darwin-arm64", noPlist, "https://e.com/a.zip", 0); !errors.Is(err, ErrBadBundleInfo) {
		t.Fatalf("no plist err = %v", err)
	}
}

func windowsBundle(t *testing.T, helper string) string {
	t.Helper()
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	info := winversion.Info{Name: "Notes", ID: "dev.gofastr.notes", Version: "1.2.0"}
	if helper != "" {
		folder := filepath.Join(dir, "Notes.resources")
		if err := os.Mkdir(folder, 0o700); err != nil {
			t.Fatal(err)
		}
		write("Notes.resources/helper.exe", helper)
		var err error
		if info.Resources, err = folderDigest(folder); err != nil {
			t.Fatal(err)
		}
	}
	write(WebView2LoaderName, "loader")
	write("Notes.exe", string(winversiontest.PE(0x20b, winversion.Render(info), 0)))
	return dir
}

func checkBundle(dir string) (BundleInfo, error) {
	if err := CheckWindowsBundle(dir, "Notes"); err != nil {
		return BundleInfo{}, err
	}
	return ReadWindowsBundleInfo(dir, "Notes")
}

func replaceWithFolder(name string) error { return errors.Join(os.Remove(name), os.Mkdir(name, 0o700)) }

func TestWindowsBundleHoldsTheFolderItsExecutableNames(t *testing.T) {
	for _, helper := range []string{"", "helper 1.2.0"} {
		if info, err := checkBundle(windowsBundle(t, helper)); err != nil || info.Identifier != "dev.gofastr.notes" || info.ShortVersion != "1.2.0" || (info.Resources != "") != (helper != "") {
			t.Errorf("helper %q: %+v, %v", helper, info, err)
		}
	}
	for name, change := range map[string]func(string) error{
		"a changed helper": func(d string) error {
			return os.WriteFile(filepath.Join(d, "Notes.resources", "helper.exe"), []byte("evil"), 0o600)
		},
		"a helper added":  func(d string) error { return os.WriteFile(filepath.Join(d, "Notes.resources", "evil.exe"), nil, 0o600) },
		"no folder":       func(d string) error { return os.RemoveAll(filepath.Join(d, "Notes.resources")) },
		"another file":    func(d string) error { return os.WriteFile(filepath.Join(d, "README.txt"), nil, 0o600) },
		"another folder":  func(d string) error { return os.Mkdir(filepath.Join(d, "Other.resources"), 0o700) },
		"no loader":       func(d string) error { return os.Remove(filepath.Join(d, WebView2LoaderName)) },
		"a loader folder": func(d string) error { return replaceWithFolder(filepath.Join(d, WebView2LoaderName)) },
	} {
		dir := windowsBundle(t, "helper 1.2.0")
		if err := change(dir); err != nil {
			t.Fatal(err)
		}
		if info, err := checkBundle(dir); !errors.Is(err, ErrBadArchive) {
			t.Errorf("%s: %+v, %v", name, info, err)
		}
	}
	undeclared := windowsBundle(t, "")
	if err := errors.Join(os.Mkdir(filepath.Join(undeclared, "Notes.resources"), 0o700),
		os.WriteFile(filepath.Join(undeclared, "Notes.resources", "evil.exe"), nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	if info, err := checkBundle(undeclared); !errors.Is(err, ErrBadArchive) {
		t.Errorf("undeclared folder: %+v, %v", info, err)
	}
}
