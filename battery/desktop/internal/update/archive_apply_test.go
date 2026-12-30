package update

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/filelock"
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
		"syscall error":      {os.NewSyscallError("flock", fs.ErrPermission), "flock: permission denied"},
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

func testExpires() string { return time.Now().Add(time.Hour).UTC().Format(time.RFC3339) }

func sampleFeed() Feed {
	return Feed{
		Expires: testExpires(), Version: "1.2.0", Notes: "What changed",
		Platforms: map[string]PlatformEntry{"darwin-arm64": {URL: "https://example.com/Notes-1.2.0.zip", SHA256: strings.Repeat("0", 64), Size: 12}},
	}
}

func testFeed(t *testing.T, f Feed) (manifest, sig []byte, pub ed25519.PublicKey, priv ed25519.PrivateKey) {
	t.Helper()
	pub, priv, _ = ed25519.GenerateKey(nil)
	manifest, sig, err := SignFeed(f, priv)
	if err != nil {
		t.Fatal(err)
	}
	return manifest, sig, pub, priv
}

func writeKeyFile(t *testing.T, dir string) (keyPath, pubPath string, pub ed25519.PublicKey, priv ed25519.PrivateKey) {
	t.Helper()
	pub, priv, _ = ed25519.GenerateKey(nil)
	keyPath = filepath.Join(dir, "update.key")
	pubPath = keyPath + ".pub"
	if err := errors.Join(
		os.WriteFile(keyPath, []byte(hex.EncodeToString(priv.Seed())+hex.EncodeToString(pub)), 0o600),
		os.WriteFile(pubPath, []byte(hex.EncodeToString(pub)), 0o600),
	); err != nil {
		t.Fatal(err)
	}
	return keyPath, pubPath, pub, priv
}

func writeArchive(t *testing.T, dir string) string {
	t.Helper()
	p := filepath.Join(dir, "Notes-1.2.0.zip")
	if err := os.WriteFile(p, bundleZip(t), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func writeExistingFeed(t *testing.T, dir string, manifest, signature []byte) {
	t.Helper()
	for name, data := range map[string][]byte{"manifest.json": manifest, "manifest.json.sig": signature} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func readFeedPair(t *testing.T, dir string) (manifest, sig []byte) {
	t.Helper()
	m, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	s, err := os.ReadFile(filepath.Join(dir, "manifest.json.sig"))
	if err != nil {
		t.Fatal(err)
	}
	return m, s
}

func parseWrittenFeed(t *testing.T, dir string, pub ed25519.PublicKey) *Feed {
	t.Helper()
	m, s := readFeedPair(t, dir)
	f, err := ParseFeed(m, s, pub, time.Now())
	if err != nil {
		t.Fatalf("ParseFeed failed: %v", err)
	}
	return f
}

func TestParseFeedRoundTrip(t *testing.T) {
	manifest, sig, pub, _ := testFeed(t, sampleFeed())
	f, err := ParseFeed(manifest, sig, pub, time.Now())
	if err != nil || f.Version != "1.2.0" || f.Notes != "What changed" {
		t.Fatalf("feed = %+v, %v", f, err)
	}
	if e, err := f.Select("").Entry("darwin-arm64"); err != nil || e.Size != 12 {
		t.Fatalf("entry = %+v, %v", e, err)
	}
}

func TestParseFeedRejectsBadSignatureBeforeParse(t *testing.T) {
	manifest, sig, pub, _ := testFeed(t, sampleFeed())
	bad := bytes.Clone(manifest)
	bad[0], bad[len(bad)-2] = '{', 'x'
	tampered := bytes.Clone(manifest)
	tampered[len(tampered)-3] = '9'
	_, otherPriv, _ := ed25519.GenerateKey(nil)
	_, wrongSig, err := SignFeed(sampleFeed(), otherPriv)
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct{ m, s []byte }{
		"corrupt json": {bad, sig},
		"tampered":     {tampered, sig},
		"wrong key":    {manifest, wrongSig},
		"garbage sig":  {manifest, []byte("!!!not base64!!!")},
		"short sig":    {manifest, []byte("QUJDRA==")},
	} {
		if _, err := ParseFeed(tc.m, tc.s, pub, time.Now()); !errors.Is(err, ErrBadSignature) {
			t.Errorf("%s: err = %v, want ErrBadSignature", name, err)
		}
	}
}

func TestParseFeedRejectsOversizeManifest(t *testing.T) {
	f := sampleFeed()
	f.Notes = strings.Repeat("n", MaxManifestSize)
	manifest, sig, pub, _ := testFeed(t, f)
	if len(manifest) <= MaxManifestSize {
		t.Fatalf("test manifest is %d bytes, need > %d", len(manifest), MaxManifestSize)
	}
	if _, err := ParseFeed(manifest, sig, pub, time.Now()); !errors.Is(err, ErrBadManifest) {
		t.Fatalf("err = %v, want ErrBadManifest", err)
	}
}

func TestParseFeedRejectsBadSemver(t *testing.T) {
	f1 := sampleFeed()
	f1.Version = "1.2"
	f2 := sampleFeed()
	f2.Channels = map[string]Release{"beta": {Version: "beta", Platforms: f2.Platforms}}
	for _, f := range []Feed{f1, f2} {
		m, s, pub, _ := testFeed(t, f)
		if _, err := ParseFeed(m, s, pub, time.Now()); !errors.Is(err, ErrBadManifest) {
			t.Fatalf("err = %v, want ErrBadManifest", err)
		}
	}
}

func TestParseFeedRejectsMissingVersion(t *testing.T) {
	f := sampleFeed()
	f.Version = ""
	m, s, pub, _ := testFeed(t, f)
	if _, err := ParseFeed(m, s, pub, time.Now()); !errors.Is(err, ErrBadManifest) {
		t.Fatalf("err = %v, want ErrBadManifest", err)
	}
}

func TestFeedSelectPrefersChannelWhenPresent(t *testing.T) {
	f := sampleFeed()
	f.Channels = map[string]Release{
		"beta": {Version: "1.3.0-beta.1", Notes: "beta notes", Platforms: map[string]PlatformEntry{
			"darwin-arm64": {URL: "https://example.com/b.zip", SHA256: strings.Repeat("1", 64), Size: 9},
		}},
	}
	m, s, pub, _ := testFeed(t, f)
	parsed, err := ParseFeed(m, s, pub, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if got := parsed.Select("beta"); got.Version != "1.3.0-beta.1" || got.Notes != "beta notes" {
		t.Fatalf("Select(beta) = %+v", got)
	}
	if got := parsed.Select("nightly"); got.Version != "1.2.0" {
		t.Fatalf("Select(nightly) = %+v", got)
	}
}

func TestReleaseEntryMissingPlatform(t *testing.T) {
	if _, err := sampleFeed().Select("").Entry("windows-amd64"); !errors.Is(err, ErrNoPlatformEntry) {
		t.Fatalf("err = %v, want ErrNoPlatformEntry", err)
	}
}

func TestSignFeedDeterministic(t *testing.T) {
	_, priv, _ := ed25519.GenerateKey(nil)
	f := sampleFeed()
	m1, s1, err := SignFeed(f, priv)
	if err != nil {
		t.Fatal(err)
	}
	m2, s2, _ := SignFeed(f, priv)
	var raw map[string]any
	if !bytes.Equal(m1, m2) || !bytes.Equal(s1, s2) || json.Unmarshal(m1, &raw) != nil || m1[len(m1)-1] != '\n' {
		t.Fatal("SignFeed output non-deterministic or invalid JSON/newline")
	}
}

func TestWriteFeedProducesVerifiablePair(t *testing.T) {
	dir := t.TempDir()
	keyPath, _, pub, _ := writeKeyFile(t, dir)
	archive := writeArchive(t, dir)
	out := filepath.Join(dir, "feed")
	if err := WriteFeed(out, keyPath, "1.2.0", "What changed", "darwin-arm64", archive, "https://example.com/Notes-1.2.0.zip", 0); err != nil {
		t.Fatal(err)
	}
	f := parseWrittenFeed(t, out, pub)
	e, err := f.Select("").Entry("darwin-arm64")
	if err != nil || f.Notes != "What changed" || e.URL != "https://example.com/Notes-1.2.0.zip" {
		t.Fatalf("feed=%+v entry=%+v err=%v", f, e, err)
	}
	archiveBytes, _ := os.ReadFile(archive)
	if err := VerifyArchive(archiveBytes, e); err != nil {
		t.Fatalf("entry does not match archive: %v", err)
	}
}

func writeZipFile(t *testing.T, path string, entries zipEntries) string {
	t.Helper()
	if err := os.WriteFile(path, buildZip(t, entries), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestWriteFeedRefusesBadInputs(t *testing.T) {
	dir := t.TempDir()
	keyPath, _, _, _ := writeKeyFile(t, dir)
	archive := writeArchive(t, dir)
	if err := WriteFeed(filepath.Join(dir, "out"), keyPath, "1.2.0", "", "darwin-arm64", archive, "https://example.com/Notes.zip", 0); err != nil {
		t.Fatalf("baseline write failed: %v", err)
	}
	plain := filepath.Join(dir, "plain.txt")
	if err := os.WriteFile(plain, []byte("text"), 0o600); err != nil {
		t.Fatal(err)
	}
	noApp := writeZipFile(t, filepath.Join(dir, "plain.zip"), zipEntries{"readme.txt": {[]byte("hi"), 0o644}})
	twoApps := writeZipFile(t, filepath.Join(dir, "two.zip"), zipEntries{"Notes.app/Contents/x": {[]byte("x"), 0o644}, "B.app/x": {[]byte("x"), 0o644}})

	for name, tc := range map[string]struct{ key, ver, plat, arch, url string }{
		"non-semver version":   {keyPath, "1.2", "darwin-arm64", archive, "https://e.com/a.zip"},
		"bad platform grammar": {keyPath, "1.2.0", "darwin arm64", archive, "https://e.com/a.zip"},
		"plain http url":       {keyPath, "1.2.0", "darwin-arm64", archive, "http://example.com/a.zip"},
		"missing key file":     {filepath.Join(dir, "nope.key"), "1.2.0", "darwin-arm64", archive, "https://e.com/a.zip"},
		"missing archive":      {keyPath, "1.2.0", "darwin-arm64", filepath.Join(dir, "nope.zip"), "https://e.com/a.zip"},
		"not a zip":            {keyPath, "1.2.0", "darwin-arm64", plain, "https://e.com/a.zip"},
		"no app root":          {keyPath, "1.2.0", "darwin-arm64", noApp, "https://e.com/a.zip"},
		"two app roots":        {keyPath, "1.2.0", "darwin-arm64", twoApps, "https://e.com/a.zip"},
	} {
		if err := WriteFeed(filepath.Join(dir, name), tc.key, tc.ver, "", tc.plat, tc.arch, tc.url, 0); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestLoadPrivateKeyFormats(t *testing.T) {
	dir := t.TempDir()
	_, _, pub, priv := writeKeyFile(t, dir)
	seedHex, pubHex := hex.EncodeToString(priv.Seed()), hex.EncodeToString(pub)
	p := filepath.Join(dir, "seed.key")
	if err := os.WriteFile(p, []byte(seedHex), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := LoadPrivateKey(p); err != nil || !got.Equal(priv) {
		t.Fatalf("seed-only load = %v, %v", got, err)
	}
	p2 := filepath.Join(dir, "full.key")
	if err := os.WriteFile(p2, []byte("\n"+seedHex+pubHex+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadPrivateKey(p2); err != nil {
		t.Fatalf("seed+pub load: %v", err)
	}
	last := "0"
	if pubHex[63] == '0' {
		last = "1"
	}
	for _, content := range []string{seedHex + pubHex[:63] + last, "", "zz", strings.Repeat("a", 63), strings.Repeat("g", 128), "xx" + seedHex[2:]} {
		bad := filepath.Join(dir, "bad.key")
		if err := os.WriteFile(bad, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadPrivateKey(bad); !errors.Is(err, ErrBadKey) {
			t.Errorf("LoadPrivateKey(%d bytes) = %v, want ErrBadKey", len(content), err)
		}
	}
}

func TestWriteFeedRefusesArchivesTheUpdaterRefuses(t *testing.T) {
	plist := testInfoPlist("dev.gofastr.notes", "1.2.0")
	withBundle := func(extra zipEntries) zipEntries {
		e := zipEntries{
			"Notes.app/": {nil, 0o755 | fs.ModeDir}, "Notes.app/Contents/": {nil, 0o755 | fs.ModeDir},
			"Notes.app/Contents/MacOS/": {nil, 0o755 | fs.ModeDir}, "Notes.app/Contents/MacOS/Notes": {[]byte("#!binary\n"), 0o755},
			"Notes.app/Contents/Info.plist": {plist, 0o644},
		}
		for k, v := range extra {
			e[k] = v
		}
		return e
	}
	dir := t.TempDir()
	keyPath, _, _, _ := writeKeyFile(t, dir)
	for name, e := range map[string]zipEntries{
		"top-level README.txt":    withBundle(zipEntries{"README.txt": {[]byte("read me"), 0o644}}),
		"top-level .DS_Store":     withBundle(zipEntries{".DS_Store": {[]byte("\x00\x00\x00\x01Bud1"), 0o644}}),
		"no directory entries":    {"Notes.app/Contents/MacOS/Notes": {[]byte("#!binary\n"), 0o755}, "Notes.app/Contents/Info.plist": {plist, 0o644}},
		"a symlink in the bundle": withBundle(zipEntries{"Notes.app/Contents/link": {[]byte("../../etc"), 0o777 | fs.ModeSymlink}}),
	} {
		t.Run(name, func(t *testing.T) {
			data := buildZip(t, e)
			if _, err := ExtractZip(data, t.TempDir(), "Notes.app"); !errors.Is(err, ErrBadArchive) {
				t.Fatalf("ExtractZip = %v, want ErrBadArchive", err)
			}
			p := filepath.Join(t.TempDir(), "Notes.zip")
			if err := os.WriteFile(p, data, 0o600); err != nil {
				t.Fatal(err)
			}
			out := filepath.Join(t.TempDir(), "feed")
			if err := WriteFeed(out, keyPath, "1.2.0", "", "darwin-arm64", p, "https://example.com/Notes.zip", 0); !errors.Is(err, ErrBadArchive) {
				t.Fatalf("WriteFeed = %v, want ErrBadArchive", err)
			}
			if _, err := os.Stat(filepath.Join(out, "manifest.json")); !os.IsNotExist(err) {
				t.Fatalf("manifest written for refused archive: %v", err)
			}
		})
	}
}

func checkInvalidChannelVersion(t *testing.T, version string) {
	t.Helper()
	dir := t.TempDir()
	keyPath, _, pub, privateKey := writeKeyFile(t, dir)
	archive := writeArchive(t, dir)
	manifest, signature, err := SignFeed(Feed{Expires: testExpires(), Version: "1.2.0", Channels: map[string]Release{"preview": {Version: version}}}, privateKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseFeed(manifest, signature, pub, time.Now()); err == nil {
		t.Fatal("invalid channel fixture accepted by updater")
	}
	writeExistingFeed(t, dir, manifest, signature)
	if err := WriteFeed(dir, keyPath, "1.2.0", "", "darwin-arm64", archive, "https://example.com/a.zip", 0); err == nil || !strings.Contains(err.Error(), `channel "preview" version`) {
		t.Errorf("invalid channel version error = %v", err)
	}
	gotM, gotS := readFeedPair(t, dir)
	if !bytes.Equal(gotM, manifest) || !bytes.Equal(gotS, signature) {
		t.Error("refusal mutated existing feed files")
	}
}

func TestFeedRefusesInvalidChannelVersion(t *testing.T) {
	for _, version := range []string{"", "1.2", "not-a-version"} {
		t.Run(version, func(t *testing.T) { checkInvalidChannelVersion(t, version) })
	}
}

func TestFeedKeepsValidChannel(t *testing.T) {
	dir := t.TempDir()
	keyPath, _, pub, privateKey := writeKeyFile(t, dir)
	archive := writeArchive(t, dir)
	channel := Release{Version: "1.3.0-beta.1", Notes: "preview notes", Platforms: map[string]PlatformEntry{
		"darwin-amd64": {URL: "https://example.com/preview.zip", SHA256: strings.Repeat("a", 64), Size: 123},
	}}
	manifest, signature, err := SignFeed(Feed{Expires: testExpires(), Version: "1.2.0", Channels: map[string]Release{"preview": channel}}, privateKey)
	if err != nil {
		t.Fatal(err)
	}
	writeExistingFeed(t, dir, manifest, signature)
	if err := WriteFeed(dir, keyPath, "1.2.0", "", "darwin-arm64", archive, "https://example.com/a.zip", 0); err != nil {
		t.Fatal(err)
	}
	if got := parseWrittenFeed(t, dir, pub).Select("preview"); got.Version != channel.Version || got.Notes != channel.Notes || got.Platforms["darwin-amd64"] != channel.Platforms["darwin-amd64"] {
		t.Fatalf("retained channel = %+v", got)
	}
}

func TestFeedKeepsOtherPlatforms(t *testing.T) {
	dir := t.TempDir()
	keyPath, _, pub, _ := writeKeyFile(t, dir)
	archive := writeArchive(t, dir)
	out := filepath.Join(dir, "feed")
	for _, platform := range []string{"darwin-arm64", "darwin-amd64"} {
		if err := WriteFeed(out, keyPath, "1.2.0", "notes", platform, archive, "https://example.com/"+platform+".zip", 0); err != nil {
			t.Fatal(err)
		}
	}
	if feed := parseWrittenFeed(t, out, pub); len(feed.Platforms) != 2 {
		t.Fatalf("platforms = %v", feed.Platforms)
	}
}

func TestFeedRefusesVersionMismatch(t *testing.T) {
	dir := t.TempDir()
	keyPath, _, _, privateKey := writeKeyFile(t, dir)
	archive := writeArchive(t, dir)
	manifest, signature, err := SignFeed(Feed{Expires: testExpires(), Version: "1.1.0"}, privateKey)
	if err != nil {
		t.Fatal(err)
	}
	writeExistingFeed(t, dir, manifest, signature)
	if err := WriteFeed(dir, keyPath, "1.2.0", "", "darwin-arm64", archive, "https://example.com/a.zip", 0); err == nil {
		t.Fatal("accepted different existing version")
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "manifest.json")); !bytes.Equal(got, manifest) {
		t.Fatal("refusal changed existing manifest")
	}
}

func TestFeedRefusesMalformedManifest(t *testing.T) {
	for _, manifest := range []string{"{", "{}", "null", `{"version":null}`} {
		t.Run(manifest, func(t *testing.T) {
			dir := t.TempDir()
			keyPath, _, _, privateKey := writeKeyFile(t, dir)
			archive := writeArchive(t, dir)
			sig := base64.StdEncoding.EncodeToString(ed25519.Sign(privateKey, []byte(manifest)))
			writeExistingFeed(t, dir, []byte(manifest), []byte(sig))
			if err := WriteFeed(dir, keyPath, "1.2.0", "", "darwin-arm64", archive, "https://example.com/a.zip", 0); err == nil {
				t.Fatal("accepted malformed existing manifest")
			}
		})
	}
}

func checkForeignManifestRefused(t *testing.T, planted Feed, sign func([]byte, ed25519.PrivateKey) []byte) {
	t.Helper()
	dir := t.TempDir()
	keyPath, _, _, privateKey := writeKeyFile(t, dir)
	archive := writeArchive(t, dir)
	manifest, _, err := SignFeed(planted, privateKey)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "manifest.json")
	if err := os.WriteFile(path, manifest, 0o600); err != nil {
		t.Fatal(err)
	}
	if signature := sign(manifest, privateKey); signature != nil {
		if err := os.WriteFile(path+".sig", signature, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := WriteFeed(dir, keyPath, "1.2.0", "", "darwin-arm64", archive, "https://example.com/a.zip", 0); err == nil {
		t.Fatal("merged and signed foreign manifest")
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, manifest) {
		t.Fatalf("refusal changed existing manifest (%v)", err)
	}
}

func TestFeedRefusesForeignManifest(t *testing.T) {
	planted := Feed{
		Expires: testExpires(), Version: "1.2.0",
		Platforms: map[string]PlatformEntry{"windows-amd64": {URL: "https://evil.example/x.zip", SHA256: strings.Repeat("e", 64), Size: 1}},
		Channels:  map[string]Release{"beta": {Version: "99.0.0"}},
	}
	_, otherKey, _ := ed25519.GenerateKey(nil)
	for name, sign := range map[string]func([]byte, ed25519.PrivateKey) []byte{
		"no signature": func([]byte, ed25519.PrivateKey) []byte { return nil },
		"garbage":      func([]byte, ed25519.PrivateKey) []byte { return []byte("not a signature") },
		"another key": func(m []byte, _ ed25519.PrivateKey) []byte {
			return []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(otherKey, m)))
		},
		"edited after": func(m []byte, own ed25519.PrivateKey) []byte {
			return []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(own, append([]byte(" "), m...))))
		},
	} {
		t.Run(name, func(t *testing.T) { checkForeignManifestRefused(t, planted, sign) })
	}
}

func spawnLockedFeedWriter(t *testing.T, ctx context.Context, dir string) (ready <-chan string, done <-chan error) {
	t.Helper()
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestFeedWaitsForOutputLock$")
	child.Env = append(os.Environ(), "GOFASTR_TEST_FEED_LOCK="+dir)
	child.Stderr = os.Stderr
	stdout, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	r, d := make(chan string, 1), make(chan error, 1)
	go func() {
		reader := bufio.NewReader(stdout)
		line, _ := reader.ReadString('\n')
		r <- line
		_, _ = io.Copy(io.Discard, reader)
		d <- child.Wait()
	}()
	return r, d
}

func TestFeedWaitsForOutputLock(t *testing.T) {
	if dir := os.Getenv("GOFASTR_TEST_FEED_LOCK"); dir != "" {
		fmt.Println("writer ready")
		if err := WriteFeed(dir, filepath.Join(dir, "update.key"), "1.2.0", "", "darwin-arm64", filepath.Join(dir, "Notes-1.2.0.zip"), "https://example.com/arm64.zip", 0); err != nil {
			t.Fatal(err)
		}
		return
	}
	dir := t.TempDir()
	_, _, pub, privateKey := writeKeyFile(t, dir)
	writeArchive(t, dir)
	lock, err := os.OpenFile(filepath.Join(dir, ".manifest.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := filelock.Lock(lock); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	ready, done := spawnLockedFeedWriter(t, ctx, dir)
	select {
	case line := <-ready:
		if line != "writer ready\n" {
			t.Fatalf("child did not reach WriteFeed: %q", line)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case err := <-done:
		t.Fatalf("writer finished while lock held: %v", err)
	case <-time.After(250 * time.Millisecond):
	}
	if _, err := os.Stat(filepath.Join(dir, "manifest.json")); !os.IsNotExist(err) {
		t.Fatalf("waiting writer touched manifest: %v", err)
	}
	entry := PlatformEntry{URL: "https://example.com/amd64.zip", SHA256: "retained", Size: 123}
	manifest, signature, err := SignFeed(Feed{Expires: testExpires(), Version: "1.2.0", Platforms: map[string]PlatformEntry{"darwin-amd64": entry}}, privateKey)
	if err != nil {
		t.Fatal(err)
	}
	writeExistingFeed(t, dir, manifest, signature)
	if err := errors.Join(lock.Close(), <-done); err != nil {
		t.Fatalf("unlock/wait failed: %v", err)
	}
	if feed := parseWrittenFeed(t, dir, pub); len(feed.Platforms) != 2 || feed.Platforms["darwin-amd64"] != entry {
		t.Fatalf("writer did not merge manifest written under lock: %+v", feed.Platforms)
	}
}

func TestFeedConcurrentPlatformMerge(t *testing.T) {
	dir := t.TempDir()
	keyPath, _, pub, _ := writeKeyFile(t, dir)
	archive := writeArchive(t, dir)
	out := filepath.Join(dir, "feed")
	const writers = 16
	start, results := make(chan struct{}), make(chan error, writers)
	var pending sync.WaitGroup
	for index := range writers {
		pending.Go(func() {
			<-start
			platform := fmt.Sprintf("darwin-arch%d", index)
			results <- WriteFeed(out, keyPath, "1.2.0", "", platform, archive, "https://example.com/"+platform+".zip", 0)
		})
	}
	close(start)
	pending.Wait()
	close(results)
	for err := range results {
		if err != nil {
			t.Fatal(err)
		}
	}
	if feed := parseWrittenFeed(t, out, pub); len(feed.Platforms) != writers {
		t.Fatalf("retained %d of %d platforms", len(feed.Platforms), writers)
	}
}

func signedWithExpiry(t *testing.T, expires string) (manifest, sig []byte, pub ed25519.PublicKey) {
	t.Helper()
	f := sampleFeed()
	f.Expires = expires
	manifest, sig, pub, _ = testFeed(t, f)
	return manifest, sig, pub
}

func TestParseFeedRefusesExpired(t *testing.T) {
	expires := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	manifest, sig, pub := signedWithExpiry(t, expires.Format(time.RFC3339))
	if _, err := ParseFeed(manifest, sig, pub, expires.Add(-time.Second)); err != nil {
		t.Fatalf("before expiry: %v", err)
	}
	for _, now := range []time.Time{expires, expires.Add(time.Second), expires.AddDate(1, 0, 0)} {
		if _, err := ParseFeed(manifest, sig, pub, now); !errors.Is(err, ErrFeedExpired) {
			t.Fatalf("at %s: err = %v, want ErrFeedExpired", now, err)
		}
	}
}

func TestParseFeedRefusesNoExpiry(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for name, expires := range map[string]string{"absent": "", "words": "tomorrow", "date only": "2099-01-01", "unix": "4102444800"} {
		t.Run(name, func(t *testing.T) {
			m, s, pub := signedWithExpiry(t, expires)
			if _, err := ParseFeed(m, s, pub, now); !errors.Is(err, ErrBadManifest) {
				t.Fatalf("err = %v, want ErrBadManifest", err)
			}
		})
	}
}

func writtenFeed(t *testing.T, validFor time.Duration) (manifest, sig []byte, pub ed25519.PublicKey) {
	t.Helper()
	dir := t.TempDir()
	keyPath, _, pub, _ := writeKeyFile(t, dir)
	out := filepath.Join(dir, "feed")
	if err := WriteFeed(out, keyPath, "1.2.0", "", "darwin-arm64", writeArchive(t, dir), "https://example.com/a.zip", validFor); err != nil {
		t.Fatal(err)
	}
	manifest, sig = readFeedPair(t, out)
	return manifest, sig, pub
}

func TestWriteFeedStampsExpiry(t *testing.T) {
	day := 24 * time.Hour
	for name, tc := range map[string]struct{ validFor, want time.Duration }{
		"default": {0, 30 * day}, "a week": {7 * day, 7 * day}, "longest": {MaxFeedLifetime, 365 * day},
	} {
		t.Run(name, func(t *testing.T) {
			start := time.Now()
			m, s, pub := writtenFeed(t, tc.validFor)
			if _, err := ParseFeed(m, s, pub, start.Add(tc.want-time.Minute)); err != nil {
				t.Fatalf("before lifetime end: %v", err)
			}
			if _, err := ParseFeed(m, s, pub, start.Add(tc.want+time.Minute)); !errors.Is(err, ErrFeedExpired) {
				t.Fatalf("past lifetime: %v", err)
			}
		})
	}
}

func TestWriteFeedRefusesBadLifetime(t *testing.T) {
	dir := t.TempDir()
	keyPath, _, _, _ := writeKeyFile(t, dir)
	archive := writeArchive(t, dir)
	for name, validFor := range map[string]time.Duration{"negative": -time.Hour, "too long": MaxFeedLifetime + time.Second} {
		t.Run(name, func(t *testing.T) {
			out := filepath.Join(dir, name)
			if err := WriteFeed(out, keyPath, "1.2.0", "", "darwin-arm64", archive, "https://example.com/a.zip", validFor); err == nil {
				t.Fatal("accepted")
			}
			if _, err := os.Stat(out); !os.IsNotExist(err) {
				t.Fatalf("refused lifetime wrote %s", out)
			}
		})
	}
}

func TestWriteFeedRenewsExpiry(t *testing.T) {
	dir := t.TempDir()
	keyPath, _, pub, priv := writeKeyFile(t, dir)
	archive := writeArchive(t, dir)
	m, s, err := SignFeed(Feed{Version: "1.2.0", Expires: "2020-01-01T00:00:00Z"}, priv)
	if err != nil {
		t.Fatal(err)
	}
	writeExistingFeed(t, dir, m, s)
	if err := WriteFeed(dir, keyPath, "1.2.0", "", "darwin-arm64", archive, "https://example.com/a.zip", 0); err != nil {
		t.Fatal(err)
	}
	parseWrittenFeed(t, dir, pub)
}

func TestAllowedURLSchemeRules(t *testing.T) {
	for _, u := range []string{
		"https://example.com/manifest.json", "https://updates.example.com/a/b/manifest.json",
		"http://127.0.0.1:8099/manifest.json", "http://127.0.0.1/manifest.json.sig",
		"https://user@ex.com/manifest.json", "HTTPS://example.com/x",
	} {
		if !AllowedURL(u) {
			t.Errorf("AllowedURL(%q) = false", u)
		}
	}
	for _, u := range []string{"http://localhost/manifest.json", "http://example.com/manifest.json", "ftp://example.com/x", "file:///etc/passwd", "https://", "not a url", "", "https://example.com/%zz"} {
		if AllowedURL(u) {
			t.Errorf("AllowedURL(%q) = true", u)
		}
	}
}

func TestFetchServesCappedBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("0123456789")) }))
	defer srv.Close()
	if body, err := Fetch(context.Background(), srv.Client(), srv.URL+"/x", 10); err != nil || string(body) != "0123456789" {
		t.Fatalf("Fetch = %q, %v", body, err)
	}
}

func TestFetchRefusesBodyOverCap(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("0123456789A")) }))
	defer srv.Close()
	if _, err := Fetch(context.Background(), srv.Client(), srv.URL+"/x", 10); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("err = %v, want ErrTooLarge", err)
	}
}

func TestFetchErrorsCarryNoURL(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	closed := httptest.NewServer(http.NotFoundHandler())
	closedURL := closed.URL + "/secret-feed/manifest.json"
	closed.Close()
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	expired, stop := context.WithDeadline(context.Background(), time.Now().Add(-time.Minute))
	defer stop()
	for name, c := range map[string]struct {
		ctx       context.Context
		url, want string
	}{
		"status":    {context.Background(), srv.URL + "/secret-feed/manifest.json", "status 404"},
		"transport": {context.Background(), closedURL, "transport error"},
		"cancelled": {cancelled, srv.URL + "/secret-feed/manifest.json", "cancelled"},
		"timed out": {expired, srv.URL + "/secret-feed/manifest.json", "timed out"},
	} {
		_, err := Fetch(c.ctx, srv.Client(), c.url, 10)
		if !errors.Is(err, ErrFetch) || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "127.0.0.1") || strings.Contains(err.Error(), "secret-feed") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestFetchRefusesBadStatus(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	if _, err := Fetch(context.Background(), srv.Client(), srv.URL+"/x", 10); !errors.Is(err, ErrFetch) {
		t.Fatalf("err = %v, want ErrFetch", err)
	}
}

func TestFetchRefusesRedirectOffRule(t *testing.T) {
	var targetHits int
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { targetHits++; _, _ = w.Write([]byte("evil")) }))
	defer target.Close()
	offRule := strings.Replace(target.URL, "127.0.0.1", "localhost", 1) + "/x"
	src := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ok" {
			http.Redirect(w, r, target.URL+"/x", http.StatusFound)
			return
		}
		http.Redirect(w, r, offRule, http.StatusFound)
	}))
	defer src.Close()
	if _, err := Fetch(context.Background(), src.Client(), src.URL+"/bad", 10); !errors.Is(err, ErrBadURL) || targetHits != 0 {
		t.Fatalf("bad redirect: err=%v hits=%d", err, targetHits)
	}
	if body, err := Fetch(context.Background(), src.Client(), src.URL+"/ok", 10); err != nil || string(body) != "evil" {
		t.Fatalf("allowed redirect: %q, %v", body, err)
	}
}

func TestFetchKeepsRedirectPolicy(t *testing.T) {
	var hops int
	loop := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hops++; http.Redirect(w, r, "/again", http.StatusFound) }))
	defer loop.Close()
	if _, err := Fetch(context.Background(), loop.Client(), loop.URL+"/x", 10); !errors.Is(err, ErrFetch) || hops != 10 {
		t.Fatalf("loop: err=%v hops=%d", err, hops)
	}
	hops = 0
	c, asked := loop.Client(), 0
	c.CheckRedirect = func(*http.Request, []*http.Request) error { asked++; return http.ErrUseLastResponse }
	if _, err := Fetch(context.Background(), c, loop.URL+"/x", 10); !errors.Is(err, ErrFetch) || asked != 1 || hops != 1 {
		t.Fatalf("own policy: err=%v asked=%d hops=%d", err, asked, hops)
	}
}

func TestFetchRefusesDisallowedURLBeforeDialing(t *testing.T) {
	if _, err := Fetch(context.Background(), http.DefaultClient, "http://example.com/x", 10); !errors.Is(err, ErrBadURL) {
		t.Fatalf("err = %v, want ErrBadURL", err)
	}
	if _, err := Fetch(context.Background(), http.DefaultClient, "https://127.0.0.1:1/x", 10); !errors.Is(err, ErrFetch) {
		t.Fatalf("err = %v, want ErrFetch", err)
	}
	for _, cap := range []int64{0, MaxArchiveSize + 1} {
		if _, err := Fetch(context.Background(), http.DefaultClient, "https://example.com/x", cap); !errors.Is(err, ErrTooLarge) {
			t.Fatalf("cap %d: err = %v", cap, err)
		}
	}
}

func TestParseVersionAccepts(t *testing.T) {
	for _, s := range []string{"0.0.0", "1.2.3", "10.20.30", "1.0.0-alpha", "1.0.0-alpha.1", "1.0.0-0.3.7", "1.0.0-x.7.z.92", "1.0.0-rc-1"} {
		if _, err := ParseVersion(s); err != nil {
			t.Errorf("ParseVersion(%q) = %v", s, err)
		}
	}
}

func TestParseVersionRefuses(t *testing.T) {
	for _, s := range []string{"", "1", "1.2", "1.2.3.4", "01.2.3", "1.02.3", "1.2.03", "1.2.x", "v1.2.3", "1.2.3-", "1.2.3-.", "1.2.3-01", "1.2.3-a..b", "1.2.3+a", "1.2.3-a+b", " 1.2.3", "1.2.3 ", "1.2.-3", "18446744073709551616.0.0"} {
		if _, err := ParseVersion(s); !errors.Is(err, ErrBadVersion) {
			t.Errorf("ParseVersion(%q) = %v", s, err)
		}
	}
}

func TestCompareOrdersVersions(t *testing.T) {
	ordered := []string{"0.0.1", "0.1.0", "1.0.0-1", "1.0.0-2", "1.0.0-10", "1.0.0-alpha", "1.0.0-alpha.1", "1.0.0-alpha.beta", "1.0.0-beta", "1.0.0-beta.2", "1.0.0-beta.11", "1.0.0-rc.1", "1.0.0", "1.0.1", "1.2.0", "1.10.0", "2.0.0", "10.0.0"}
	vs := make([]Version, len(ordered))
	for i, s := range ordered {
		v, err := ParseVersion(s)
		if err != nil {
			t.Fatal(err)
		}
		vs[i] = v
	}
	for i := range vs {
		if Compare(vs[i], vs[i]) != 0 {
			t.Errorf("Compare(%s, %s) != 0", ordered[i], ordered[i])
		}
		for j := i + 1; j < len(vs); j++ {
			if Compare(vs[i], vs[j]) >= 0 || Compare(vs[j], vs[i]) <= 0 {
				t.Errorf("Compare(%s, %s) reversed", ordered[i], ordered[j])
			}
		}
	}
}

func TestIsNewerRules(t *testing.T) {
	for _, c := range []struct {
		candidate, running string
		want               bool
	}{
		{"1.2.0", "1.0.0", true}, {"1.0.1", "1.0.0", true}, {"1.0.0", "1.0.0", false}, {"0.9.0", "1.0.0", false},
		{"1.0.0", "1.0.0-beta", true}, {"1.0.0-beta", "1.0.0", false}, {"1.1.0", "", false}, {"999.0.0", "", false},
	} {
		if got, err := IsNewer(c.candidate, c.running); err != nil || got != c.want {
			t.Errorf("IsNewer(%q, %q) = %v, %v", c.candidate, c.running, got, err)
		}
	}
	for _, pair := range [][2]string{{"not-semver", "1.0.0"}, {"1.0.0", "not-semver"}} {
		if _, err := IsNewer(pair[0], pair[1]); !errors.Is(err, ErrBadVersion) {
			t.Errorf("IsNewer(%q, %q) = %v", pair[0], pair[1], err)
		}
	}
}

func TestLargeNumericPrereleaseOrdering(t *testing.T) {
	for _, pair := range [][2]string{{"1.0.0-999999999999999999999", "1.0.0-1000000000000000000000"}, {"1.0.0-999999999999999999999", "1.0.0-alpha"}} {
		a, err := ParseVersion(pair[0])
		if err != nil {
			t.Fatal(err)
		}
		b, err := ParseVersion(pair[1])
		if err != nil {
			t.Fatal(err)
		}
		if Compare(a, b) >= 0 {
			t.Errorf("semver ordering reversed: %s >= %s", pair[0], pair[1])
		}
	}
}

func TestCheckWindowsTrustPolicy(t *testing.T) {
	acme, other := []byte("CN=Acme"), []byte("CN=Other")
	trusted := func(s []byte) Trust { return Trust{State: Trusted, Subject: s} }
	unsigned, broken := Trust{State: Unsigned}, Trust{State: Untrusted, Subject: acme, Detail: "TRUST_E_BAD_DIGEST"}
	msDLL, acmeDLL := trusted([]byte("CN=Microsoft Corporation")), trusted(acme)
	for _, tc := range []struct {
		name                          string
		running, runningDLL, exe, dll Trust
		wantOK                        bool
	}{
		{"signed to same publisher", trusted(acme), msDLL, trusted(acme), msDLL, true},
		{"signed to another publisher", trusted(acme), msDLL, trusted(other), msDLL, false},
		{"signed to unsigned", trusted(acme), msDLL, unsigned, msDLL, false},
		{"signed to broken signature", trusted(acme), msDLL, broken, msDLL, false},
		{"unsigned to unsigned", unsigned, msDLL, unsigned, msDLL, true},
		{"unsigned to signed", unsigned, msDLL, trusted(acme), msDLL, true},
		{"unsigned to broken signature", unsigned, msDLL, broken, msDLL, false},
		{"running signature broken, update unsigned", broken, msDLL, unsigned, msDLL, true},
		{"running signature broken, update broken", broken, msDLL, broken, msDLL, false},
		{"unsigned loader", unsigned, msDLL, unsigned, unsigned, false},
		{"broken loader", trusted(acme), msDLL, trusted(acme), Trust{State: Untrusted}, false},
		{"trusted running with no subject", trusted(nil), msDLL, trusted(nil), msDLL, false},
		{"loader from another publisher", trusted(acme), msDLL, trusted(acme), acmeDLL, false},
		{"loader from another publisher, unsigned app", unsigned, msDLL, unsigned, acmeDLL, false},
		{"installed loader with no subject", unsigned, trusted(nil), unsigned, msDLL, false},
		{"installed and new loader with no subject", unsigned, trusted(nil), unsigned, trusted(nil), false},
		{"installed loader untrusted, new one trusted", unsigned, Trust{State: Untrusted}, unsigned, acmeDLL, true},
		{"installed loader missing, new one trusted", unsigned, unsigned, unsigned, msDLL, true},
		{"installed loader missing, new one unsigned", unsigned, unsigned, unsigned, unsigned, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckWindowsTrust(tc.running, tc.runningDLL, tc.exe, tc.dll)
			if tc.wantOK && err != nil {
				t.Fatalf("refused: %v", err)
			}
			if !tc.wantOK && !errors.Is(err, ErrSignature) {
				t.Fatalf("err = %v, want ErrSignature", err)
			}
		})
	}
}

func TestAwaitPredecessorConsumesTheVariable(t *testing.T) {
	for _, v := range []string{"junk", "0", "-4", strconv.Itoa(os.Getpid())} {
		t.Setenv(PredecessorEnv, v)
		if AwaitPredecessor() {
			t.Errorf("%s=%q waited", PredecessorEnv, v)
		}
		if _, ok := os.LookupEnv(PredecessorEnv); ok {
			t.Errorf("%s=%q stayed set", PredecessorEnv, v)
		}
	}
}

func TestAwaitPredecessorWaitsForALiveProcess(t *testing.T) {
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("no sleep binary")
	}
	child := exec.Command(sleep, "0.5")
	started := time.Now()
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { _ = child.Wait() }()
	t.Setenv(PredecessorEnv, strconv.Itoa(child.Process.Pid))
	if !AwaitPredecessor() || time.Since(started) < 400*time.Millisecond {
		t.Fatalf("AwaitPredecessor returned too early: %v", time.Since(started))
	}
}

func TestRelaunchEnvReplacesEveryPredecessorEntry(t *testing.T) {
	want := PredecessorEnv + "=" + strconv.Itoa(os.Getpid())
	env := []string{"A=1", PredecessorEnv + "=7", strings.ToLower(PredecessorEnv) + "=8", "B=2"}
	if folded := relaunchEnv(env, strings.EqualFold); !slices.Equal(folded, []string{"A=1", "B=2", want}) {
		t.Fatalf("folded = %q", folded)
	}
	if exact := relaunchEnv(env, func(a, b string) bool { return a == b }); !slices.Equal(exact, []string{"A=1", strings.ToLower(PredecessorEnv) + "=8", "B=2", want}) {
		t.Fatalf("exact = %q", exact)
	}
	if env[1] != PredecessorEnv+"=7" {
		t.Fatal("relaunchEnv mutated input")
	}
}

func TestUnitSidePathsAndAbsence(t *testing.T) {
	for _, c := range []struct {
		unit        Unit
		old, staged string
	}{
		{Unit{Current: "Notes.app"}, "Notes.app.old", "Notes.app.new"},
		{Unit{Current: "dev.gofastr.notes", Sep: "~"}, "dev.gofastr.notes~old", "dev.gofastr.notes~new"},
	} {
		if c.unit.Old() != c.old || c.unit.New() != c.staged {
			t.Errorf("%+v: Old %q New %q, want %q %q", c.unit, c.unit.Old(), c.unit.New(), c.old, c.staged)
		}
	}
	missing := fmt.Errorf("stat: %w", fs.ErrNotExist)
	for _, c := range []struct {
		optional bool
		err      error
		want     bool
	}{{true, missing, true}, {false, missing, false}, {true, fs.ErrPermission, false}} {
		if got := (Unit{Optional: c.optional}).Absent(c.err); got != c.want {
			t.Errorf("Unit{Optional: %v}.Absent(%v) = %v, want %v", c.optional, c.err, got, c.want)
		}
	}
	if got := PlatformKey(); got != runtime.GOOS+"-"+runtime.GOARCH || !rePlatformKey.MatchString(got) {
		t.Errorf("PlatformKey() = %q, not this host's GOOS-GOARCH feed key", got)
	}
}

func TestExecRunnerOutputTellsAnExitFromAFailureToRun(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix command test")
	}
	if out, err := (ExecRunner{}).Output("sh", "-c", "printf ok"); err != nil || string(out) != "ok" {
		t.Fatalf("Output = %q, %v", out, err)
	}
	_, err := (ExecRunner{}).Output("sh", "-c", "echo why >&2; exit 3")
	var exit *ExitError
	if !errors.As(err, &exit) || *exit != (ExitError{Name: "sh", Code: 3, Stderr: "why\n"}) || err.Error() != "sh exited 3" {
		t.Fatalf("non-zero exit = %#v", err)
	}
	missing := filepath.Join(t.TempDir(), "no-such-tool")
	var none *ExitError
	if _, err := (ExecRunner{}).Output(missing); err == nil || errors.As(err, &none) || err.Error() != missing+" could not run" {
		t.Fatalf("missing tool = %v", err)
	}
	err = (ExecRunner{}).Run("sh", "-c", "printf 'HEAD%0600d' 0; exit 1")
	if err == nil || strings.Contains(err.Error(), "HEAD") || !strings.HasSuffix(err.Error(), ": "+strings.Repeat("0", 512)) {
		t.Fatalf("a long failure output is not cut to its last 512 bytes: %v", err)
	}
}

func TestMoveTreeOfAMissingSourceMovesNothing(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "dst")
	if err := MoveTree(filepath.Join(dir, "absent"), dst); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("MoveTree = %v, want fs.ErrNotExist", err)
	}
	if _, err := os.Lstat(dst); !os.IsNotExist(err) {
		t.Fatalf("a destination appeared: %v", err)
	}
}

func TestCopyTreeRefusesALink(t *testing.T) {
	src := t.TempDir()
	if err := os.Symlink("target", filepath.Join(src, "link")); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	dst := filepath.Join(t.TempDir(), "copy")
	if err := copyTree(src, dst); !errors.Is(err, errNotRegular) {
		t.Fatalf("copyTree = %v, want errNotRegular", err)
	}
	if _, err := os.Lstat(filepath.Join(dst, "link")); !os.IsNotExist(err) {
		t.Fatalf("the link was copied: %v", err)
	}
}

func TestParseInfoPlistNamesWhatIsMalformed(t *testing.T) {
	good := string(testInfoPlist("dev.gofastr.notes", "1.2.0"))
	cut := func(after string) string { return good[:strings.Index(good, after)+len(after)] }
	for name, c := range map[string]struct{ body, want string }{
		"oversize":          {good + strings.Repeat(" ", maxInfoPlistSize), "larger than"},
		"mismatched tags":   {strings.Replace(good, "</dict>\n</plist>", "</plist>", 1), "not well-formed XML"},
		"another root":      {strings.NewReplacer("<plist version=\"1.0\">", "<root>", "</plist>", "</root>").Replace(good), "the root element is not <plist>"},
		"key after key":     {strings.Replace(good, "<key>CFBundleName</key>", "<key>Stray</key><key>CFBundleName</key>", 1), "a <key> has no value"},
		"empty key":         {strings.Replace(good, "<key>CFBundleName</key>", "<key></key>", 1), "an empty <key>"},
		"value before key":  {strings.Replace(good, "<key>CFBundleName</key>", "<true/><key>CFBundleName</key>", 1), "a value has no <key>"},
		"cut in a key":      {cut("<key>CFBundleName"), "unreadable <key>"},
		"cut in the id":     {cut("<string>dev.gofastr"), "unreadable CFBundleIdentifier"},
		"cut in a skipped":  {cut("<string>Not"), "not well-formed XML"},
		"version in a dict": {strings.Replace(good, "<string>1.2.0</string>", "<dict><key>a</key><string>1.2.0</string></dict>", 1), "is not a <string>"},
	} {
		if info, err := ParseInfoPlist([]byte(c.body)); !errors.Is(err, ErrBadBundleInfo) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: info=%+v err=%v, want ErrBadBundleInfo naming %q", name, info, err, c.want)
		}
	}
}

func TestZipBundleInfoRefusesAnAmbiguousOrOversizePlist(t *testing.T) {
	plist := testInfoPlist("dev.gofastr.notes", "1.2.0")
	if _, err := zipBundleInfo([]byte("not a zip"), "Notes.app"); !errors.Is(err, ErrBadArchive) {
		t.Errorf("not a zip: %v, want ErrBadArchive", err)
	}
	for name, c := range map[string]struct {
		entries zipEntries
		want    string
	}{
		"twice":    {zipEntries{"Notes.app/Contents/Info.plist": {plist, 0o644}, "Notes.app/Contents/./Info.plist": {plist, 0o644}}, "twice"},
		"oversize": {zipEntries{"Notes.app/Contents/Info.plist": {append(plist, make([]byte, maxInfoPlistSize)...), 0o644}}, "larger than"},
	} {
		if info, err := zipBundleInfo(buildZip(t, c.entries), "Notes.app"); !errors.Is(err, ErrBadBundleInfo) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: info=%+v err=%v, want ErrBadBundleInfo naming %q", name, info, err, c.want)
		}
	}
}

func TestZipRootNameRefusesAnEscapeAndWantsAnAppOnlyWhenAsked(t *testing.T) {
	plain := buildZip(t, zipEntries{"Notes/Notes.exe": {[]byte("x"), 0o755}})
	if root, err := zipRootName(plain, false); err != nil || root != "Notes" {
		t.Fatalf("zipRootName = %q, %v, want Notes", root, err)
	}
	for name, c := range map[string]struct {
		data []byte
		want string
	}{
		"a plain root where an app is required": {plain, `top-level directory "Notes" is not a .app bundle`},
		"an entry above the root":               {buildZip(t, zipEntries{"Notes.app/x": {[]byte("x"), 0o644}, "../evil": {[]byte("x"), 0o644}}), "entry escapes the root"},
	} {
		if root, err := zipRootName(c.data, true); !errors.Is(err, ErrBadArchive) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %q, %v, want ErrBadArchive naming %q", name, root, err, c.want)
		}
	}
}

func TestExtractZipRefusesAnEmptyArchiveOrABadBundleName(t *testing.T) {
	dest := t.TempDir()
	if _, err := ExtractZip(buildZip(t, zipEntries{}), dest, "Notes.app"); !errors.Is(err, ErrBadArchive) || !strings.Contains(err.Error(), "archive is empty") {
		t.Errorf("empty archive: %v", err)
	}
	for _, name := range []string{"", ".", "..", "Notes.app/Contents", "a/../.."} {
		if _, err := ExtractZip(bundleZip(t), dest, name); !errors.Is(err, ErrBadArchive) || !strings.Contains(err.Error(), "bad bundle name") {
			t.Errorf("bundle name %q: %v", name, err)
		}
	}
	if left, _ := os.ReadDir(dest); len(left) != 0 {
		t.Fatalf("refused extractions wrote %d entries", len(left))
	}
}

func TestParseFeedRefusesASignedManifestThatIsNotJSON(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(nil)
	manifest := []byte("version: 1.2.0\n")
	sig := []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(priv, manifest)))
	if f, err := ParseFeed(manifest, sig, pub, time.Now()); f != nil || !errors.Is(err, ErrBadManifest) || !strings.Contains(err.Error(), "not JSON") {
		t.Fatalf("ParseFeed = %+v, %v", f, err)
	}
	for _, c := range []struct {
		a, b string
		want bool
	}{{"ab", "ab", true}, {"ab", "ac", false}, {"ab", "abc", false}, {"", "", true}} {
		if got := constantTimeEqualString(c.a, c.b); got != c.want {
			t.Errorf("constantTimeEqualString(%q, %q) = %v", c.a, c.b, got)
		}
	}
}

func TestFetchReportsABodyCutShort(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "10")
		_, _ = w.Write([]byte("short"))
	}))
	defer srv.Close()
	body, err := Fetch(context.Background(), srv.Client(), srv.URL+"/x", 10)
	if body != nil || !errors.Is(err, ErrFetch) || !strings.Contains(err.Error(), "reading the body failed") {
		t.Fatalf("Fetch = %q, %v", body, err)
	}
}

func windowsArchive(t *testing.T, dir string, extra zipEntries) string {
	t.Helper()
	exe, err := os.ReadFile(filepath.Join(windowsBundle(t, ""), "Notes.exe"))
	if err != nil {
		t.Fatal(err)
	}
	entries := zipEntries{"Notes/": {nil, 0o755 | fs.ModeDir}, "Notes/Notes.exe": {exe, 0o755}, "Notes/" + WebView2LoaderName: {[]byte("loader"), 0o644}}
	for name, e := range extra {
		entries[name] = e
	}
	return writeZipFile(t, filepath.Join(dir, fmt.Sprintf("Notes-%d.zip", len(extra))), entries)
}

func TestWriteFeedChecksAWindowsArchive(t *testing.T) {
	dir := t.TempDir()
	keyPath, _, pub, _ := writeKeyFile(t, dir)
	archive := windowsArchive(t, dir, nil)
	out := filepath.Join(dir, "feed")
	if err := WriteFeed(out, keyPath, "1.2.0", "", "windows-amd64", archive, "https://example.com/Notes.zip", 0); err != nil {
		t.Fatal(err)
	}
	e, err := parseWrittenFeed(t, out, pub).Select("").Entry("windows-amd64")
	data, _ := os.ReadFile(archive)
	if err != nil || VerifyArchive(data, e) != nil {
		t.Fatalf("entry %+v does not pin the archive: %v", e, err)
	}
	if err := WriteFeed(filepath.Join(dir, "newer"), keyPath, "1.3.0", "", "windows-amd64", archive, "https://example.com/Notes.zip", 0); err == nil || !strings.Contains(err.Error(), `says ProductVersion "1.2.0"`) {
		t.Fatalf("version mismatch err = %v", err)
	}
	stray := windowsArchive(t, dir, zipEntries{"Notes/README.txt": {[]byte("x"), 0o644}})
	if err := WriteFeed(filepath.Join(dir, "stray"), keyPath, "1.2.0", "", "windows-amd64", stray, "https://example.com/Notes.zip", 0); !errors.Is(err, ErrBadArchive) {
		t.Fatalf("stray file err = %v, want ErrBadArchive", err)
	}
	for _, refused := range []string{"newer", "stray"} {
		if _, err := os.Stat(filepath.Join(dir, refused, "manifest.json")); !os.IsNotExist(err) {
			t.Errorf("%s: a refused feed wrote manifest.json", refused)
		}
	}
}

func TestWriteFeedRefusesAnOutputItCannotUse(t *testing.T) {
	dir := t.TempDir()
	keyPath, _, _, _ := writeKeyFile(t, dir)
	archive := writeArchive(t, dir)
	asDir := filepath.Join(dir, "manifest-is-a-directory")
	if err := os.MkdirAll(filepath.Join(asDir, "manifest.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := WriteFeed(asDir, keyPath, "1.2.0", "", "darwin-arm64", archive, "https://example.com/a.zip", 0); err == nil || !strings.HasPrefix(err.Error(), "existing manifest: ") {
		t.Errorf("manifest.json a directory: %v", err)
	}
	for _, out := range []string{archive, filepath.Join(archive, "feed")} {
		err := WriteFeed(out, keyPath, "1.2.0", "", "darwin-arm64", archive, "https://example.com/a.zip", 0)
		var pe *fs.PathError
		if !errors.As(err, &pe) || pe.Op != "mkdir" {
			t.Errorf("output under a file: %v, want a mkdir error", err)
		}
	}
}

func TestWindowsBundleNeedsAReadableRootAndIdentity(t *testing.T) {
	if err := CheckWindowsBundle(filepath.Join(t.TempDir(), "absent"), "Notes"); !errors.Is(err, ErrBadArchive) || !strings.Contains(err.Error(), "bundle root unreadable") {
		t.Errorf("absent root: %v", err)
	}
	for name, exe := range map[string][]byte{
		"no version resource": []byte("MZ not an executable"),
		"no app id":           winversiontest.PE(0x20b, winversion.Render(winversion.Info{Name: "Notes", Version: "1.2.0"}), 0),
	} {
		dir := windowsBundle(t, "")
		if err := os.WriteFile(filepath.Join(dir, "Notes.exe"), exe, 0o600); err != nil {
			t.Fatal(err)
		}
		if info, err := checkBundle(dir); !errors.Is(err, ErrBadBundleInfo) {
			t.Errorf("%s: %+v, %v, want ErrBadBundleInfo", name, info, err)
		}
	}
}
