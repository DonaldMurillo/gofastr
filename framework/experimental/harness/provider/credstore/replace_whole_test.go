package credstore

import (
	"path/filepath"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/fileperm/filepermtest"
)

func TestStoreFileIsReplacedWhole(t *testing.T) {
	path := filepath.Join(t.TempDir(), "creds.enc")
	s, err := NewEncryptedFileStore(path, DeriveKey([]byte("p"), []byte("s")))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Put("zai", "default", "one"); err != nil {
		t.Fatal(err)
	}
	filepermtest.AssertReplacesWhole(t, path, func() error { return s.Put("zai", "default", "two") })
	filepermtest.AssertOwnerOnly(t, path, 0o600)
}
