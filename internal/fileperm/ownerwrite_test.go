//go:build !windows

package fileperm

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/heldfiletest"
)

func TestWriteOwnerOnlyTightensExistingLooseFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(p, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteOwnerOnly(p, []byte("new")); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("mode after overwrite = %o, want 600", st.Mode().Perm())
	}
	got, _ := os.ReadFile(p)
	if string(got) != "new" {
		t.Fatalf("content = %q, want new", got)
	}
}

func TestWriteOwnerOnlyCreates0600(t *testing.T) {
	p := filepath.Join(t.TempDir(), "fresh")
	if err := WriteOwnerOnly(p, []byte("x")); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(p)
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("mode on create = %o, want 600", st.Mode().Perm())
	}
}

func TestSeedOwnerOnlyTightensAndKeepsContent(t *testing.T) {
	p := filepath.Join(t.TempDir(), "db")
	if err := os.WriteFile(p, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := SeedOwnerOnly(p); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(p)
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %o, want 600", st.Mode().Perm())
	}
	got, _ := os.ReadFile(p)
	if string(got) != "keep" {
		t.Fatalf("SeedOwnerOnly truncated the file: %q", got)
	}
}

func TestWriteOwnerOnlyReportsOpenFailure(t *testing.T) {
	p := filepath.Join(t.TempDir(), "missing-dir", "secret")
	if err := WriteOwnerOnly(p, []byte("x")); err == nil {
		t.Fatal("WriteOwnerOnly into a missing directory must fail")
	}
	if err := SeedOwnerOnly(p); err == nil {
		t.Fatal("SeedOwnerOnly into a missing directory must fail")
	}
}

func TestWriteOwnerOnlyRefusesDirectoryTarget(t *testing.T) {
	// A directory cannot be opened for writing: the failure must surface
	// from the open, never from a later write on a half-opened handle.
	dir := t.TempDir()
	if err := WriteOwnerOnly(dir, []byte("x")); err == nil {
		t.Fatal("WriteOwnerOnly on a directory must fail")
	}
}

func TestFillOwnerOnlyReportsHandleFailures(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f")
	closed, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	closed.Close()
	if err := fillOwnerOnly(closed, []byte("x")); err == nil {
		t.Fatal("chmod on a closed handle must fail")
	}
	if err := tightenAndClose(closed); err == nil {
		t.Fatal("tightenAndClose on a closed handle must fail")
	}
	// Chmod succeeds on a read-only handle (owner), the write cannot.
	ro, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := fillOwnerOnly(ro, []byte("x")); err == nil {
		t.Fatal("write on a read-only handle must fail")
	}
}

func TestCreateOwnerOnlyTightensAndTruncates(t *testing.T) {
	p := filepath.Join(t.TempDir(), "stream")
	if err := os.WriteFile(p, []byte("old secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := CreateOwnerOnly(p)
	if err != nil {
		t.Fatal(err)
	}
	st, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 || st.Size() != 0 {
		t.Fatalf("handle mode %o size %d before any write, want 600 and 0", st.Mode().Perm(), st.Size())
	}
	if _, err := f.WriteString("new"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(p); string(got) != "new" {
		t.Fatalf("content = %q, want new", got)
	}
	if _, err := CreateOwnerOnly(filepath.Join(t.TempDir(), "missing-dir", "x")); err == nil {
		t.Fatal("CreateOwnerOnly into a missing directory must fail")
	}
}

func TestRestrictedHandleReportsChmodFailure(t *testing.T) {
	closed, err := os.Create(filepath.Join(t.TempDir(), "f"))
	if err != nil {
		t.Fatal(err)
	}
	closed.Close()
	if f, err := restrictedHandle(closed); err == nil || f != nil {
		t.Fatalf("restrictedHandle on a closed handle = %v, %v; want nil and an error", f, err)
	}
}

// A truncate-then-write left an empty .env when the process died
// mid-write; ReplaceOwnerOnly renames a whole owner-only file over it.
func TestReplaceOwnerOnlyRenamesOver(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(path, []byte("OLD=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := heldfiletest.Held(t, path)
	if err := ReplaceOwnerOnly(path, []byte("NEW=1\n")); err != nil {
		t.Fatal(err)
	}
	if got := old(); got != "OLD=1\n" {
		t.Fatalf("the old handle reads %q: the file was rewritten in place", got)
	}
	if got, _ := os.ReadFile(path); string(got) != "NEW=1\n" {
		t.Fatalf("path reads %q", got)
	}
	if runtime.GOOS != "windows" {
		if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
			t.Fatalf("mode %v, want 0600", fi.Mode().Perm())
		}
	}
}

// An existing directory keeps its mode; only the components the call
// creates are owner-only (2026-10-27 L20, S43, B62).
func TestMkdirPrivateLeavesExistingDirs(t *testing.T) {
	shared := filepath.Join(t.TempDir(), "shared")
	if err := os.Mkdir(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	leaf := filepath.Join(shared, "a", "b")
	if err := MkdirPrivate(leaf); err != nil {
		t.Fatal(err)
	}
	if err := MkdirPrivate(shared); err != nil {
		t.Fatal(err)
	}
	for dir, want := range map[string]os.FileMode{shared: 0o755, filepath.Join(shared, "a"): 0o700, leaf: 0o700} {
		fi, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if got := fi.Mode().Perm(); got != want {
			t.Errorf("%s mode = %o, want %o", dir, got, want)
		}
	}
}

func TestMkdirPrivateReportsMkdirError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory write bits")
	}
	locked := filepath.Join(t.TempDir(), "locked")
	if err := os.Mkdir(locked, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	if err := MkdirPrivate(filepath.Join(locked, "x")); err == nil {
		t.Fatal("MkdirPrivate under a read-only directory succeeded")
	}
}

// A component another process creates between the probe and the Mkdir
// is theirs: it keeps its mode, and the walk carries on below it.
func TestMkdirPrivateLeavesARacedDir(t *testing.T) {
	root := t.TempDir()
	raced := filepath.Join(root, "raced")
	leaf := filepath.Join(raced, "leaf")
	mkdir = func(d string, perm os.FileMode) error {
		if d == raced {
			if err := os.Mkdir(d, 0o755); err != nil {
				return err
			}
			if err := os.Chmod(d, 0o755); err != nil {
				return err
			}
			return fs.ErrExist
		}
		return os.Mkdir(d, perm)
	}
	t.Cleanup(func() { mkdir = os.Mkdir })
	if err := MkdirPrivate(leaf); err != nil {
		t.Fatal(err)
	}
	for dir, want := range map[string]os.FileMode{raced: 0o755, leaf: 0o700} {
		fi, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if got := fi.Mode().Perm(); got != want {
			t.Errorf("%s mode = %o, want %o", dir, got, want)
		}
	}
}

func TestMkdirPrivateReportsChmodError(t *testing.T) {
	chmod = func(string, os.FileMode) error { return fs.ErrPermission }
	t.Cleanup(func() { chmod = os.Chmod })
	if err := MkdirPrivate(filepath.Join(t.TempDir(), "x")); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("MkdirPrivate = %v, want the chmod error", err)
	}
}

func TestMkdirPrivateRefusesAFile(t *testing.T) {
	f := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(f, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := MkdirPrivate(f); err == nil {
		t.Fatal("MkdirPrivate on a regular file succeeded")
	}
	if err := MkdirPrivate(filepath.Join(f, "sub")); err == nil {
		t.Fatal("MkdirPrivate under a regular file succeeded")
	}
}

// On Unix, Restrict and RestrictDirectoryTree are no-ops: they ignore their
// arguments and return nil. Restriction on Unix comes from the 0o600/0o700
// modes the call sites pass to open/mkdir/chmod, not from these functions.
//
// These tests pin that contract. A future change that made Restrict silently
// tighten *or* loosen a mode on Unix would break callers that rely on it never
// touching the mode, so both directions are covered.

// restrictEntry creates a path under dir that is either a file or a directory
// and then forces its permission bits to mode with an explicit Chmod, bypassing
// umask so the assertion is exact rather than "at least this strict".
func restrictEntry(t *testing.T, dir, name string, isDir bool, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if isDir {
		if err := os.Mkdir(path, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", path, err)
		}
	} else {
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatalf("chmod %s: %v", path, err)
	}
	return path
}

func TestRestrictPreservesMode(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		name  string
		isDir bool
		mode  os.FileMode
	}{
		{"ownerOnlyFile", false, 0o600},
		{"groupReadableFile", false, 0o644}, // must not be loosened *or* tightened
		{"ownerOnlyDir", true, 0o700},
		{"groupReadableDir", true, 0o755},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := restrictEntry(t, dir, tc.name, tc.isDir, tc.mode)
			if err := Restrict(path, tc.isDir); err != nil {
				t.Fatalf("Restrict(%q, %v) = %v, want nil", path, tc.isDir, err)
			}
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if got := info.Mode().Perm(); got != tc.mode {
				t.Fatalf("mode = %o, want %o (Restrict must not change mode on Unix)", got, tc.mode)
			}
		})
	}
}

// Restrict ignores its path argument entirely on Unix, so a missing path is
// neither stat'd nor rejected — it returns nil. (The Windows implementation
// would fail here when reading the ACL; that divergence is expected for a
// no-op.)
func TestRestrictMissingPathReturnsNil(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "does-not-exist")
	if err := Restrict(missing, false); err != nil {
		t.Fatalf("Restrict on missing path = %v, want nil", err)
	}
}

// RestrictDirectoryTree is a no-op on Unix: it returns nil and leaves the mode
// of the target directory and every intermediate directory between root and the
// target untouched.
func TestRestrictDirectoryTreePreservesModes(t *testing.T) {
	base := t.TempDir()
	leaf := filepath.Join(base, "a", "b", "c")
	if err := os.MkdirAll(leaf, 0o755); err != nil {
		t.Fatal(err)
	}
	// Pin distinct, non-default modes on each component so a future change
	// that walks and chmods them would be caught.
	components := []string{
		filepath.Join(base, "a"),
		filepath.Join(base, "a", "b"),
		leaf,
	}
	want := make(map[string]os.FileMode, len(components))
	for _, p := range components {
		if err := os.Chmod(p, 0o751); err != nil {
			t.Fatalf("chmod %s: %v", p, err)
		}
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		want[p] = info.Mode().Perm()
	}

	if err := RestrictDirectoryTree(leaf, base); err != nil {
		t.Fatalf("RestrictDirectoryTree = %v, want nil", err)
	}
	for p, w := range want {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != w {
			t.Fatalf("mode of %s = %o, want unchanged %o", p, got, w)
		}
	}
}

// When the target is not under root, the Unix implementation still returns nil:
// it is a pure no-op and never checks containment. This is a deliberate
// divergence from the Windows implementation, which returns an error in that
// case. Containment of the path under root is the caller's responsibility on
// Unix (and is enforced by the 0o600/0o700 modes applied at the call sites).
func TestRestrictDirectoryTreeOutsideBaseReturnsNil(t *testing.T) {
	base := t.TempDir()
	outside := t.TempDir() // a sibling temp dir, not under base
	if err := RestrictDirectoryTree(outside, base); err != nil {
		t.Fatalf("RestrictDirectoryTree(outside, base) = %v, want nil", err)
	}
}

// WriteNewOwnerOnly creates exclusively: an existing file, a live
// symlink and a dangling one are all refused, and nothing is written
// through them.
func TestWriteNewOwnerOnlyRefusesLinks(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	live := filepath.Join(dir, "live")
	dangling := filepath.Join(dir, "dangling")
	if err := os.Symlink(target, live); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "created-through-link"), dangling); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{target, live, dangling} {
		if err := WriteNewOwnerOnly(p, []byte("secret")); !os.IsExist(err) {
			t.Fatalf("%s: err = %v, want exist", filepath.Base(p), err)
		}
	}
	if got, _ := os.ReadFile(target); string(got) != "keep" {
		t.Fatalf("the link target was written: %q", got)
	}
	if _, err := os.Lstat(filepath.Join(dir, "created-through-link")); !os.IsNotExist(err) {
		t.Fatal("a dangling link's target was created")
	}
	fresh := filepath.Join(dir, "fresh")
	if err := WriteNewOwnerOnly(fresh, []byte("secret")); err != nil {
		t.Fatal(err)
	}
	st, err := os.Lstat(fresh)
	if err != nil || st.Mode() != 0o600 {
		t.Fatalf("fresh file mode = %v, %v; want 0600 regular", st.Mode(), err)
	}
}

// A fill that fails removes the file the exclusive create made, so a
// failed keygen never leaves half a private key behind.
func TestCreateExclusiveRemovesOnFail(t *testing.T) {
	p := filepath.Join(t.TempDir(), "key")
	want := errors.New("disk full")
	err := createExclusive(p, []byte("secret"), func(f *os.File, _ []byte) error {
		f.Close()
		return want
	})
	if !errors.Is(err, want) {
		t.Fatalf("err = %v, want the fill error", err)
	}
	if _, err := os.Lstat(p); !os.IsNotExist(err) {
		t.Fatalf("the half-written file survived: %v", err)
	}
}

// PublishNewOwnerOnly refuses what WriteNewOwnerOnly refuses (an
// existing file, a live symlink, a dangling one), writes nothing
// through them, and leaves no temporary file behind either way.
func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestPublishNewOwnerOnlyRefusesLinks(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	live := filepath.Join(dir, "live")
	dangling := filepath.Join(dir, "dangling")
	if err := os.Symlink(target, live); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "created-through-link"), dangling); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{target, live, dangling} {
		if err := PublishNewOwnerOnly(p, []byte("secret")); !errors.Is(err, os.ErrExist) {
			t.Fatalf("%s: err = %v, want exist", filepath.Base(p), err)
		}
	}
	if got, _ := os.ReadFile(target); string(got) != "keep" {
		t.Fatalf("the link target was written: %q", got)
	}
	if _, err := os.Lstat(filepath.Join(dir, "created-through-link")); !os.IsNotExist(err) {
		t.Fatal("a dangling link's target was created")
	}
	fresh := filepath.Join(dir, "fresh")
	if err := PublishNewOwnerOnly(fresh, []byte("secret")); err != nil {
		t.Fatal(err)
	}
	st, err := os.Lstat(fresh)
	if err != nil || st.Mode() != 0o600 {
		t.Fatalf("fresh file mode = %v, %v; want 0600 regular", st.Mode(), err)
	}
	if got, _ := os.ReadFile(fresh); string(got) != "secret" {
		t.Fatalf("fresh file holds %q", got)
	}
	if names := dirNames(t, dir); len(names) != 4 {
		t.Fatalf("dir holds %v, want target, live, dangling and fresh only", names)
	}
}

// TightenOpenFile clears group and other bits through a read-only
// handle and leaves an owner-only mode as it is.
func TestTightenOpenFileThroughReadHandle(t *testing.T) {
	for from, want := range map[os.FileMode]os.FileMode{0o644: 0o600, 0o640: 0o600, 0o604: 0o600, 0o600: 0o600, 0o400: 0o400, 0o444: 0o400, 0o755: 0o700} {
		path := filepath.Join(t.TempDir(), "f")
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, from); err != nil {
			t.Fatal(err)
		}
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		err = TightenOpenFile(f)
		f.Close()
		if err != nil {
			t.Fatalf("%o: %v", from, err)
		}
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := st.Mode().Perm(); got != want {
			t.Errorf("TightenOpenFile on %o left %o, want %o", from, got, want)
		}
	}
}

// A publish whose fill fails returns that error, creates nothing at
// path and leaves no temporary file; one into a missing directory fails
// before writing anything; a fill on a closed handle reports it.
func TestPublishNewOwnerOnlyFailures(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "secret")
	want := errors.New("disk full")
	err := publishExclusive(p, []byte("secret"), func(f *os.File, _ []byte) error {
		f.Close()
		return want
	})
	if !errors.Is(err, want) {
		t.Fatalf("err = %v, want the fill error", err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("a failed publish left %d files behind", len(entries))
	}
	if err := PublishNewOwnerOnly(filepath.Join(dir, "missing", "secret"), []byte("x")); !os.IsNotExist(err) {
		t.Fatalf("publish into a missing directory: err = %v, want not-exist", err)
	}
	f, err := os.CreateTemp(dir, "closed")
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err := fillSynced(f, []byte("x")); err == nil {
		t.Fatal("fillSynced on a closed handle returned nil")
	}
	if err := TightenOpenFile(f); err == nil {
		t.Fatal("TightenOpenFile on a closed handle returned nil")
	}
}
