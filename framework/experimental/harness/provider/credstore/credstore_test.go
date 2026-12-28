package credstore

import (
	"bytes"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/fileperm/filepermtest"
)

var (
	testKey      = DeriveKey([]byte("test-passphrase"), []byte("test-salt-stable"))
	testWrongKey = DeriveKey([]byte("wrong-passphrase"), []byte("test-salt-stable"))
)

func openStore(t *testing.T, path string, key []byte) *EncryptedFileStore {
	t.Helper()
	s, err := NewEncryptedFileStore(path, key)
	if err != nil {
		t.Fatal(err)
	}
	return s
}
func newStore(t *testing.T) *EncryptedFileStore {
	return openStore(t, filepath.Join(t.TempDir(), "creds.enc"), testKey)
}
func seedLegacy(t *testing.T, s *EncryptedFileStore, entries map[string]string) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loaded, s.data.Entries = true, entries
	if err := s.saveLocked(); err != nil {
		t.Fatal(err)
	}
	s.loaded, s.data.Entries = false, nil
}
func assertGet(t *testing.T, s *EncryptedFileStore, prov, acct, want string) {
	t.Helper()
	if got, err := s.Get(prov, acct); err != nil || got != want {
		t.Fatalf("Get(%q,%q) = %q, %v; want %q", prov, acct, got, err, want)
	}
}
func assertListSet(t *testing.T, s *EncryptedFileStore, want ...Entry) {
	t.Helper()
	entries, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	seen := map[Entry]bool{}
	for _, e := range entries {
		seen[e] = true
	}
	if len(entries) != len(want) || len(seen) != len(want) {
		t.Fatalf("List() = %#v, want %#v", entries, want)
	}
	for _, w := range want {
		if !seen[w] {
			t.Fatalf("List() = %#v missing %#v", entries, w)
		}
	}
}

func TestPutGet(t *testing.T) {
	s := newStore(t)
	if err := s.Put("openrouter", "default", "sk-12345"); err != nil {
		t.Fatal(err)
	}
	assertGet(t, s, "openrouter", "default", "sk-12345")
}
func TestGetMissing(t *testing.T) {
	if _, err := newStore(t).Get("nope", "default"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}
func TestRoundTripAcrossInstances(t *testing.T) {
	path := filepath.Join(t.TempDir(), "creds.enc")
	mustOK(t, openStore(t, path, testKey).Put("zai", "default", "z-secret"))
	assertGet(t, openStore(t, path, testKey), "zai", "default", "z-secret")
}
func TestWrongKeyFailsDecrypt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "creds.enc")
	_ = openStore(t, path, testKey).Put("zai", "default", "secret")
	if _, err := openStore(t, path, testWrongKey).Get("zai", "default"); err == nil {
		t.Fatal("wrong key decrypted")
	}
}
func TestDelete(t *testing.T) {
	s := newStore(t)
	_ = s.Put("zai", "default", "x")
	_ = s.Delete("zai", "default")
	if _, err := s.Get("zai", "default"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}
func TestList(t *testing.T) {
	s := newStore(t)
	_ = s.Put("openrouter", "default", "a")
	_ = s.Put("zai", "default", "b")
	assertListSet(t, s, Entry{"openrouter", "default"}, Entry{"zai", "default"})
}
func TestDelimiterComponentsDoNotCollide(t *testing.T) {
	s, first, second := newStore(t), Entry{"provider|account", "tail"}, Entry{"provider", "account|tail"}
	mustOK(t, s.Put(first.Provider, first.Account, "first-secret"))
	mustOK(t, s.Put(second.Provider, second.Account, "second-secret"))
	assertGet(t, s, first.Provider, first.Account, "first-secret")
	assertGet(t, s, second.Provider, second.Account, "second-secret")
	assertListSet(t, s, first, second)
	_ = s.Delete(first.Provider, first.Account)
	assertGet(t, s, second.Provider, second.Account, "second-secret")
}
func TestLegacyCredentialKeysRemainReadableAndMigrateOnWrite(t *testing.T) {
	s := newStore(t)
	seedLegacy(t, s, map[string]string{"openrouter|default": "legacy-secret"})
	assertGet(t, s, "openrouter", "default", "legacy-secret")
	mustOK(t, s.Put("openrouter", "default", "new-secret"))
	assertGet(t, s, "openrouter", "default", "new-secret")
	if _, exists := s.data.Entries["openrouter|default"]; exists {
		t.Fatal("legacy key remained")
	}
}
func TestAmbiguousLegacyKeyNeedsReentry(t *testing.T) {
	s := newStore(t)
	seedLegacy(t, s, map[string]string{"p|a|b": "legacy-secret"})
	for _, pair := range []Entry{{"p|a", "b"}, {"p", "a|b"}} {
		if _, err := s.Get(pair.Provider, pair.Account); !errors.Is(err, ErrAmbiguousLegacyKey) {
			t.Fatalf("Get(%+v) = %v", pair, err)
		}
	}
	assertListSet(t, s, Entry{"p|a", "b"}, Entry{"p", "a|b"})
	mustOK(t, s.Put("p|a", "b", "reentered"))
	assertGet(t, s, "p|a", "b", "reentered")
	if _, err := s.Get("p", "a|b"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other err = %v", err)
	}
	if _, exists := s.data.Entries["p|a|b"]; exists {
		t.Fatal("legacy key remained")
	}
}
func TestListShowsAmbiguousLegacyKeyWithV1Prefix(t *testing.T) {
	s := newStore(t)
	seedLegacy(t, s, map[string]string{"v1:x|a|b": "legacy-secret"})
	assertListSet(t, s, Entry{"v1:x|a", "b"}, Entry{"v1:x", "a|b"})
	if _, err := s.Get("v1:x|a", "b"); !errors.Is(err, ErrAmbiguousLegacyKey) {
		t.Fatalf("err = %v", err)
	}
}
func TestDeleteRemovesAmbiguousLegacyKey(t *testing.T) {
	s := newStore(t)
	seedLegacy(t, s, map[string]string{"p|a|b": "legacy-secret"})
	_ = s.Delete("p|a", "b")
	assertListSet(t, s)
}
func TestMachineKey(t *testing.T) {
	k1 := MachineKey("host-a", []byte("aux"))
	if !bytes.Equal(k1, MachineKey("host-a", []byte("aux"))) || bytes.Equal(k1, MachineKey("host-b", []byte("aux"))) {
		t.Error("MachineKey mismatch")
	}
}
func TestLoadFailureNotLatched(t *testing.T) {
	path := filepath.Join(t.TempDir(), "creds.enc")
	mustOK(t, openStore(t, path, testKey).Put("zai", "default", "secret"))
	bad := openStore(t, path, testWrongKey)
	if _, err := bad.Get("zai", "default"); err == nil {
		t.Fatal("first Get succeeded")
	}
	if _, err := bad.Get("zai", "default"); err == nil || !strings.Contains(err.Error(), "decrypt") {
		t.Errorf("second Get = %v", err)
	}
	if bad.Put("zai", "default", "hijack") == nil {
		t.Error("Put overwrote after failed load")
	}
	assertGet(t, openStore(t, path, testKey), "zai", "default", "secret")
}
func TestDirKeyPrefersTheMachineKeyAndRefusesNone(t *testing.T) {
	dir, mk := t.TempDir(), bytes.Repeat([]byte{7}, 32)
	if key, err := DirKey(dir, mk, "pass"); err != nil || !bytes.Equal(key, mk) {
		t.Fatalf("machine key = %x, %v", key, err)
	}
	if _, err := DirKey(dir, mk[:31], ""); !errors.Is(err, ErrNoKey) {
		t.Fatalf("empty = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "salt")); !os.IsNotExist(err) {
		t.Fatalf("salt written: %v", err)
	}
	sub := filepath.Join(dir, "sub")
	a, err := DirKey(sub, nil, "pass")
	b, _ := DirKey(sub, nil, "pass")
	salt, _ := os.ReadFile(filepath.Join(sub, "salt"))
	if err != nil || !bytes.Equal(a, b) || len(salt) != 32 || !bytes.Equal(a, DeriveKey([]byte("pass"), salt)) {
		t.Fatalf("DirKey mismatch err=%v", err)
	}
}
func TestDirKeySaltIsOwnerOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX modes")
	}
	dir := t.TempDir()
	mustOK(t, os.WriteFile(filepath.Join(dir, "salt"), []byte("short"), 0o644))
	if _, err := DirKey(dir, nil, "pass"); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(filepath.Join(dir, "salt")); err != nil || info.Mode().Perm() != 0o600 || info.Size() != 32 {
		t.Fatalf("salt stat = %v, %v", info, err)
	}
}
func TestStoreFileIsReplacedWhole(t *testing.T) {
	path := filepath.Join(t.TempDir(), "creds.enc")
	s := openStore(t, path, testKey)
	mustOK(t, s.Put("zai", "default", "one"))
	filepermtest.AssertReplacesWhole(t, path, func() error { return s.Put("zai", "default", "two") })
	filepermtest.AssertOwnerOnly(t, path, 0o600)
}
func TestSweepStoreFileIsOwnerOnlyCiphertext(t *testing.T) {
	path := filepath.Join(t.TempDir(), "creds.enc")
	if _, err := NewEncryptedFileStore(path, make([]byte, 31)); err == nil {
		t.Fatal("31-byte key accepted")
	}
	mustOK(t, openStore(t, path, testKey).Put("zai", "default", "plain-secret"))
	filepermtest.AssertOwnerOnly(t, path, 0o600)
	if raw, err := os.ReadFile(path); err != nil || strings.Contains(string(raw), "plain-secret") {
		t.Fatalf("plaintext leak: %v", err)
	}
	assertGet(t, openStore(t, path, testKey), "zai", "default", "plain-secret")
	if got, err := openStore(t, path, testWrongKey).Get("zai", "default"); err == nil {
		t.Fatalf("wrong key decrypted %q", got)
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".creds.enc.tmp-*")); len(left) > 0 {
		t.Fatalf("temp left: %v", left)
	}
}
func TestSweepKeyDerivationIsStable(t *testing.T) {
	if hex.EncodeToString(MachineKey("host-a", []byte("aux"))) != "b1439339fd4d73c280e309e67004cf301f2fed9e69fedd6ea380e65e441a26ab" ||
		hex.EncodeToString(DeriveKey([]byte("pass"), []byte("salt"))) != "bda23529b56a51a4289dd0fae622d6dcbd4c15316dd3f4b12846dbb57f7c9b1b" {
		t.Error("key derivation drifted")
	}
}

func mustOK(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
