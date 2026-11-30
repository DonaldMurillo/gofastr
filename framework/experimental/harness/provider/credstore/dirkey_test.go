package credstore

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestDirKeyPrefersTheMachineKeyAndRefusesNone(t *testing.T) {
	dir := t.TempDir()
	mk := bytes.Repeat([]byte{7}, 32)
	if key, err := DirKey(dir, mk, "pass"); err != nil || !bytes.Equal(key, mk) {
		t.Fatalf("DirKey with a machine key = %x, %v; want the machine key", key, err)
	}
	if _, err := DirKey(dir, mk[:31], ""); !errors.Is(err, ErrNoKey) {
		t.Fatalf("DirKey with neither key = %v; want ErrNoKey", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "salt")); !os.IsNotExist(err) {
		t.Fatalf("a salt was written without a passphrase (stat err %v)", err)
	}
	a, err := DirKey(filepath.Join(dir, "sub"), nil, "pass")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := DirKey(filepath.Join(dir, "sub"), nil, "pass")
	salt, _ := os.ReadFile(filepath.Join(dir, "sub", "salt"))
	if !bytes.Equal(a, b) || len(salt) != 32 || !bytes.Equal(a, DeriveKey([]byte("pass"), salt)) {
		t.Fatalf("the passphrase key is not DeriveKey over one kept 32-byte salt")
	}
}

func TestDirKeySaltIsOwnerOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX modes")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "salt"), []byte("short"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := DirKey(dir, nil, "pass"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, "salt"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 || info.Size() != 32 {
		t.Fatalf("salt mode %v size %d, want 0600 and 32 bytes", info.Mode().Perm(), info.Size())
	}
}
