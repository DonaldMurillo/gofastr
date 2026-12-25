package sqlite

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
	"github.com/DonaldMurillo/gofastr/internal/fileperm/filepermtest"
)

func makeKey() []byte { k := make([]byte, 32); _, _ = rand.Read(k); return k }

func seedWeakFile(t *testing.T, path, content string) {
	t.Helper()
	must(t, os.WriteFile(path, []byte(content), 0o644))
	must(t, os.Chmod(path, 0o644))
}

func seedClosedStore(t *testing.T, open func() (*Store, error), text string) ids.SessionID {
	t.Helper()
	s, err := open()
	must(t, err)
	sess := ids.NewSessionID()
	appendEvent(t, s, sess, 1, control.TextDelta{Text: text}, time.Now(), "")
	must(t, s.CloseEncrypted())
	return sess
}

func openAtRest(path string, key []byte) func() (*Store, error) {
	return func() (*Store, error) { return OpenEncrypted(path, EncryptionAtRest, key) }
}

func assertReopenedPayload(t *testing.T, open func() (*Store, error), sess ids.SessionID, want string) {
	t.Helper()
	s, err := open()
	must(t, err)
	defer s.CloseEncrypted()
	got, err := s.EventsSince(context.Background(), sess, 0, 0)
	if err != nil || len(got) != 1 || !strings.Contains(string(got[0].Payload), want) {
		t.Fatalf("EventsSince = %+v, %v (want %q)", got, err, want)
	}
}

func TestEncryptedRoundTrip(t *testing.T) {
	path, key := filepath.Join(t.TempDir(), "sessions.db"), makeKey()
	sess := seedClosedStore(t, openAtRest(path, key), "secret-payload")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Error("plaintext file still present")
	}
	if _, err := os.Stat(path + ".enc"); err != nil {
		t.Fatalf(".enc missing: %v", err)
	}
	assertReopenedPayload(t, openAtRest(path, key), sess, "secret-payload")
}

func TestEncryptedWrongKeyFails(t *testing.T) {
	path, key := filepath.Join(t.TempDir(), "sessions.db"), makeKey()
	seedClosedStore(t, openAtRest(path, key), "secret")
	if _, err := OpenEncrypted(path, EncryptionAtRest, makeKey()); err == nil {
		t.Fatal("expected decrypt failure with wrong key")
	}
}

func TestEncryptedRejectsBadKeyLength(t *testing.T) {
	if _, err := OpenEncrypted(filepath.Join(t.TempDir(), "x.db"), EncryptionAtRest, []byte("too-short")); err == nil {
		t.Fatal("expected error for short key")
	}
}

func TestEncryptionNoneBehavesLikeOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.db")
	sess := seedClosedStore(t, func() (*Store, error) { return OpenEncrypted(path, EncryptionNone, makeKey()) }, "plain-payload")
	if _, err := os.Stat(path + ".enc"); !os.IsNotExist(err) {
		t.Errorf("EncryptionNone wrote .enc (stat err %v)", err)
	}
	assertReopenedPayload(t, func() (*Store, error) { return Open(path) }, sess, "plain-payload")
}

func TestEncryptedFileIsOwnerOnly(t *testing.T) {
	path, key := filepath.Join(t.TempDir(), "sessions.db"), makeKey()
	seedClosedStore(t, openAtRest(path, key), "x")
	filepermtest.AssertOwnerOnly(t, path+".enc", 0o600)
}

func TestOpenWithKEKRoundTrip(t *testing.T) {
	dbPath, kek := filepath.Join(t.TempDir(), "sessions.db"), makeKey()
	open := func() (*Store, error) { return OpenWithKEK(dbPath, kek) }
	assertReopenedPayload(t, open, seedClosedStore(t, open, "kek-protected"), "kek-protected")
}

func TestRotateKEKDoesNotRewriteDB(t *testing.T) {
	dbPath, oldKEK, newKEK := filepath.Join(t.TempDir(), "sessions.db"), makeKey(), makeKey()
	sess := seedClosedStore(t, func() (*Store, error) { return OpenWithKEK(dbPath, oldKEK) }, "rotate")
	encStat, _ := os.Stat(dbPath + ".enc")
	mtime := encStat.ModTime()
	time.Sleep(50 * time.Millisecond)
	must(t, RotateKEK(dbPath, oldKEK, newKEK))
	if s2, _ := os.Stat(dbPath + ".enc"); !s2.ModTime().Equal(mtime) {
		t.Error(".enc touched during rotation")
	}
	if d2, _ := os.Stat(dbPath + ".dek"); d2.ModTime().Equal(mtime) {
		t.Error(".dek not updated during rotation")
	}
	if _, err := OpenWithKEK(dbPath, oldKEK); err == nil {
		t.Error("old KEK should fail")
	}
	assertReopenedPayload(t, func() (*Store, error) { return OpenWithKEK(dbPath, newKEK) }, sess, "rotate")
}

func TestExportImportDEK(t *testing.T) {
	dir, kek, recipient := t.TempDir(), makeKey(), makeKey()
	dbPath, exportPath := filepath.Join(dir, "sessions.db"), filepath.Join(dir, "export.json")
	sess := seedClosedStore(t, func() (*Store, error) { return OpenWithKEK(dbPath, kek) }, "exported")
	must(t, ExportDEK(dbPath, kek, recipient, exportPath))
	newDB, newKEK := filepath.Join(t.TempDir(), "sessions.db"), makeKey()
	must(t, os.Rename(dbPath+".enc", newDB+".enc"))
	must(t, ImportDEK(newDB, exportPath, recipient, newKEK))
	assertReopenedPayload(t, func() (*Store, error) { return OpenWithKEK(newDB, newKEK) }, sess, "exported")
}

func TestDEKWritersRefuseAKeyThatCannotUnwrap(t *testing.T) {
	dir, kek, recipient := t.TempDir(), makeKey(), makeKey()
	dbPath, out := filepath.Join(dir, "sessions.db"), filepath.Join(dir, "export.dek")
	_, _, err := LoadOrCreateDEK(dbPath, kek)
	must(t, err)
	if err := RotateKEK(dbPath, kek, kek[:16]); err == nil {
		t.Error("RotateKEK accepted 16-byte KEK")
	}
	_, _, err = LoadOrCreateDEK(dbPath, kek)
	must(t, err)
	must(t, ExportDEK(dbPath, kek, recipient, out))
	if err := ImportDEK(filepath.Join(dir, "other.db"), out, recipient, kek[:16]); err == nil {
		t.Error("ImportDEK accepted 16-byte local KEK")
	}
}

func TestLoadOrCreateDEKCreatesOnlyWhenMissing(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "sessions.db")
	header := dbPath + ".dek"
	if err := os.Symlink(filepath.Base(header), header); err != nil {
		t.Skipf("symlink: %v", err)
	}
	if _, err := os.ReadFile(header); err == nil || errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("unexpected self-loop read err: %v", err)
	}
	if _, _, err := LoadOrCreateDEK(dbPath, makeKey()); err == nil {
		t.Fatal("LoadOrCreateDEK overwrote unreadable header")
	}
	if fi, err := os.Lstat(header); err != nil || fi.Mode()&fs.ModeSymlink == 0 {
		t.Fatalf("header replaced: %v, %v", fi, err)
	}
	_, _, err := LoadOrCreateDEK(filepath.Join(dir, "fresh.db"), makeKey())
	must(t, err)
}

func TestExportDEKRedOwnerOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission bits")
	}
	dir := t.TempDir()
	outPath := filepath.Join(dir, "exported.dek")
	seedWeakFile(t, outPath, "stale export\n")
	must(t, ExportDEK(filepath.Join(dir, "sessions.db"), makeKey(), makeKey(), outPath))
	if body, err := os.ReadFile(outPath); err != nil || !strings.Contains(string(body), "exported-for-recipient") {
		t.Fatalf("export body err=%v content=%q", err, body)
	}
	filepermtest.AssertOwnerOnly(t, outPath, 0o600)
}

func TestDecryptRedOwnerOnlyAtomic(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission bits")
	}
	path, key := filepath.Join(t.TempDir(), "sessions.db"), makeKey()
	seedClosedStore(t, openAtRest(path, key), "secret-payload")
	seedWeakFile(t, path, "stale plaintext\n")
	s2, err := OpenEncrypted(path, EncryptionAtRest, key)
	must(t, err)
	defer s2.CloseEncrypted()
	if body, err := os.ReadFile(path); err != nil || !bytes.HasPrefix(body, []byte("SQLite format 3")) {
		t.Fatalf("decrypted plaintext err=%v head=%q", err, body[:min(len(body), 32)])
	}
	filepermtest.AssertOwnerOnly(t, path, 0o600)
}
