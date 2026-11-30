package linuxbundle_test

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/linuxbundle"
)

func TestSideNamesAreNeverAnAppID(t *testing.T) {
	const id = "dev.gofastr.notes"
	if !linuxbundle.ValidID(id) {
		t.Fatalf("%s is not a valid id", id)
	}
	for _, name := range []string{id + linuxbundle.SideSep + "old", id + linuxbundle.SideSep + "new", linuxbundle.LockName(id)} {
		if linuxbundle.ValidID(name) {
			t.Errorf("%s is a valid app id, so it could name another installation", name)
		}
	}
}
