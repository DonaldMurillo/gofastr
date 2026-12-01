package file_test

import (
	"bytes"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/upload"
	"github.com/DonaldMurillo/gofastr/framework/file"
)

// A file field upload whose client filename ends in a dot or a space, or
// starts with a reserved device name, is stored on LocalStorage.
func TestProcessFileFieldStoresAwkwardNamesLocally(t *testing.T) {
	store := upload.NewLocalStorage(t.TempDir())
	t.Cleanup(func() { _ = store.Close() })
	for _, name := range []string{"report.", "notes .", "foo. ", "con.tar.gz", "aux.", "nul.txt"} {
		ff, err := file.ProcessFileField(t.Context(), store, bytes.NewReader([]byte("plain text")), name, "posts", "attachment")
		if err != nil {
			t.Errorf("ProcessFileField(%q): %v", name, err)
			continue
		}
		if ok, err := store.Exists(t.Context(), ff.StorageRef); err != nil || !ok {
			t.Errorf("ProcessFileField(%q): key %q not stored (exists %v, err %v)", name, ff.StorageRef, ok, err)
		}
	}
}
