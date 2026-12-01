package upload_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/upload"
	"github.com/DonaldMurillo/gofastr/internal/teststorage"
)

// TestSanitize_StripsControlBytes verifies CR, LF, TAB, and other
// control bytes are removed from filenames. Logged filenames are a
// classic newline-injection surface.
func TestSanitize_StripsControlBytes(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"file\rname.jpg":   "filename.jpg",
		"file\nname.jpg":   "filename.jpg",
		"file\tname.jpg":   "filename.jpg",
		"file\x1bname.jpg": "filename.jpg",
		"safe.jpg":         "safe.jpg",
	}
	for in, want := range cases {
		if got := upload.SanitizeFilename(in); got != want {
			t.Errorf("SanitizeFilename(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestSanitize_NotHiddenAfterSanitize verifies that names made entirely
// of dots and spaces never produce a result that starts with a dot,
// leaving them as "." or "..." would still be a hidden file on POSIX.
func TestSanitize_NotHiddenAfterSanitize(t *testing.T) {
	t.Parallel()
	for _, in := range []string{". .", " . ", "...", " ... ", ".", "..", " ", "  "} {
		got := upload.SanitizeFilename(in)
		if got == "" {
			t.Errorf("SECURITY: [filename] SanitizeFilename(%q) = empty", in)
			continue
		}
		if strings.HasPrefix(got, ".") {
			t.Errorf("SECURITY: [filename] SanitizeFilename(%q) = %q (still hidden file)", in, got)
		}
	}
}

// TestLocalStorage_PartialWriteCleanup verifies that when Save fails
// mid-copy, the partial file is removed. Leaving it on disk would let
// later Get calls serve corrupt content.
func TestLocalStorage_PartialWriteCleanup(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := teststorage.New(t, dir)

	// Reader that errors after a chunk to force a torn write.
	r := io.MultiReader(
		bytes.NewReader(bytes.Repeat([]byte("a"), 1024)),
		&errReader{err: errors.New("disk full")},
	)
	err := s.Save(context.Background(), "torn/file.bin", r)
	if err == nil {
		t.Fatal("expected Save to fail")
	}
	if _, statErr := os.Stat(filepath.Join(dir, "torn", "file.bin")); !os.IsNotExist(statErr) {
		t.Errorf("SECURITY: [storage] partial file left on disk after torn write: %v", statErr)
	}
}

type errReader struct{ err error }

func (e *errReader) Read([]byte) (int, error) { return 0, e.err }

// TestLocalStorage_GetMissingScrubsPath verifies that a not-found Get
// returns ErrNotFound and does NOT include the absolute filesystem
// path in the error message.
func TestLocalStorage_GetMissingScrubsPath(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := teststorage.New(t, dir)

	_, err := s.Get(context.Background(), "does/not/exist.bin")
	if err == nil {
		t.Fatal("expected Get to fail")
	}
	if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("err is not os.ErrNotExist: %v", err)
	}
	if !errors.Is(err, upload.ErrNotFound) {
		t.Errorf("err is not upload.ErrNotFound: %v", err)
	}
	if strings.Contains(err.Error(), dir) {
		t.Errorf("SECURITY: [storage] error message leaks absolute path %q: %v", dir, err)
	}
}

// Pins the absolute-path leak in Delete/Exists errors, found by the
// 2026-09-04 red-probe round; fixed by routing both through resolve
// and scrubbing every wrap with ScrubPath.
// Property: an error returned by any LocalStorage method must not disclose the
// absolute filesystem path of the storage root or its contents. Save and
// open scrub every wrap; the same must hold for Delete and Exists, whose
// messages framework/erase_data.go and file.DeleteFileField embed verbatim
// into errors reported to operators and hosts.
// Surfaces: core/upload/local.go:Delete, core/upload/local.go:Exists.
func TestDeleteExistsLeakNoAbsPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX path semantics are required to force the failing syscall deterministically")
	}
	t.Parallel()

	base := t.TempDir()
	store := teststorage.New(t, base)
	ctx := context.Background()

	// A regular file where a key's directory should be fails Remove with
	// ENOTDIR for every uid; its PathError carries the path Delete must scrub.
	if err := os.WriteFile(filepath.Join(base, "notdir"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := store.Delete(ctx, "notdir/f.txt")
	if err == nil {
		t.Fatal("Delete under a non-directory component succeeded; test setup is wrong")
	}
	if strings.Contains(err.Error(), base) {
		t.Errorf("Delete error discloses the absolute storage path: %q", err)
	}

	// Surface 2: Exists failure must not carry the absolute path. A
	// regular file where a key's directory component should be fails
	// the resolution with ENOTDIR — deterministically, for root the
	// same as anyone: no permission bit is involved.
	_, err = store.Exists(ctx, "notdir/f.txt")
	if err == nil {
		t.Fatal("Exists unexpectedly succeeded under a non-directory component; test setup is wrong")
	}
	if strings.Contains(err.Error(), base) {
		t.Errorf("SECURITY: [upload-path-leak] Exists error discloses the absolute storage path: %q, unlike Save/open.", err.Error())
	}
}

// saveAndStatPerm saves a secret through a fresh LocalStorage rooted at a
// temp dir and returns the permission bits of rel (slash-separated,
// relative to the root), so each permission pin below asserts only its
// own mask and attack text.
func saveAndStatPerm(t *testing.T, key, rel string) os.FileMode {
	t.Helper()
	dir := t.TempDir()
	s := teststorage.New(t, dir)

	if err := s.Save(context.Background(), key, strings.NewReader("secret")); err != nil {
		t.Fatalf("Save: %v", err)
	}
	info, err := os.Stat(filepath.Join(dir, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	return info.Mode().Perm()
}

// TestLocalStorage_SaveRestrictsFilePermissions verifies uploaded files
// are not created world-readable. Multi-tenant hosts often share the
// same node; 0644 exposes user uploads to unrelated local users.
func TestLocalStorage_SaveRestrictsFilePermissions(t *testing.T) {
	requirePOSIXFileModes(t)
	t.Parallel()
	if perm := saveAndStatPerm(t, "tenant-a/private.txt", "tenant-a/private.txt"); perm&0o077 != 0 {
		t.Errorf("SECURITY: [storage] uploaded file permissions = %#o. Attack: local disclosure via world/group-readable upload files.", perm)
	}
}

// TestLocalStorage_SaveRestrictsDirectoryPermissions verifies upload
// subdirectories are not created world-readable/executable.
func TestLocalStorage_SaveRestrictsDirectoryPermissions(t *testing.T) {
	requirePOSIXFileModes(t)
	t.Parallel()
	if perm := saveAndStatPerm(t, "tenant-a/nested/private.txt", "tenant-a/nested"); perm&0o077 != 0 {
		t.Errorf("SECURITY: [storage] upload directory permissions = %#o. Attack: local enumeration of tenant upload trees.", perm)
	}
}
