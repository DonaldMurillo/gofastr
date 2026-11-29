// Package teststorage opens temporary local storage for test fixtures.
package teststorage

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/core/upload"
)

// New opens a LocalStorage at dir and closes it at cleanup; call it after
// t.TempDir made dir.
func New(t testing.TB, dir string) *upload.LocalStorage {
	t.Helper()
	store := upload.NewLocalStorage(dir)
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close local storage: %v", err)
		}
	})
	return store
}
