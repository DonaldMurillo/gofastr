package isolation

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/pgtest"
)

func TestDatabaseErrorHidesTheAddress(t *testing.T) {
	clearIsolationEnv(t)
	rt, err := Resolve(linkedWorktree(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, dsn := range pgtest.UnreadableDSNs[:len(pgtest.UnreadableDSNs)-1] {
		_, _, err := rt.Database("postgres", dsn)
		if err == nil {
			t.Fatalf("%s: no error", dsn)
		}
		pgtest.HidesUnreadableDSN(t, dsn, err.Error())
	}
	// Read as a URL, a keyword DSN with a colon in a value was refused, and
	// the error quoted all of it.
	for _, dsn := range []string{
		"host=h user=u password=hunter:2 dbname=app",
		"host=::1 user=u dbname=app",
		pgtest.UnreadableDSNs[len(pgtest.UnreadableDSNs)-1],
	} {
		if _, got, err := rt.Database("postgres", dsn); err != nil || got != dsn {
			t.Errorf("Database(%q) = %q, %v; want it unchanged", dsn, got, err)
		}
	}
}
