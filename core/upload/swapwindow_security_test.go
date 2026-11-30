package upload

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/localstoragetest"
)

// The suite battery/storage and core/upload both run against the one LocalStorage,
// through this package's constructor; see internal/localstoragetest.
func localSuite() localstoragetest.Suite {
	return localstoragetest.Suite{
		NewStore: func(t testing.TB, base string) localstoragetest.Store {
			return newTestLocalStorage(t, base)
		},
		Tag:      "upload",
		RootNoun: "the storage root",
	}
}

// A symlink planted after a key resolves is refused by the pinned os.Root.
func TestLocalStorageRefusesMidResolvePlant(t *testing.T) { localSuite().RefusesMidResolvePlant(t) }

// Every operation resolves through upload.LocalStorage, the one implementation.
func TestLocalStorageRunsTheSharedStore(t *testing.T) { localSuite().RunsTheSharedStore(t) }

// Delete of a missing key or a directory key returns nil; the directory stays.
func TestLocalDeleteIsIdempotent(t *testing.T) { localSuite().DeleteIsIdempotent(t) }

// Objects stored under keys earlier releases wrote stay readable and removable.
func TestLegacyKeysStayReachable(t *testing.T) { localSuite().LegacyKeysStayReachable(t) }
