package testkit

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/pgtest"
)

func TestIsolatedDBErrorHidesTheAddress(t *testing.T) {
	for _, dsn := range pgtest.UnreadableDSNs[:len(pgtest.UnreadableDSNs)-1] {
		_, err := RewriteDBNameForTest(dsn, "carved")
		if err == nil {
			t.Fatalf("%s: no error", dsn)
		}
		pgtest.HidesUnreadableDSN(t, "rewriting "+dsn, err.Error())
	}
	_, _, err := provisionIsolatedDB(t, pgtest.UnreadableDSNs[0])
	if err == nil {
		t.Fatal("no error")
	}
	pgtest.HidesUnreadableDSN(t, "NewIsolatedDB", err.Error())
}

func TestRewriteDBNameNeverQuotesAnotherAddress(t *testing.T) {
	for _, dsn := range []string{
		"mysql://u:hunter2@h:bad/db",
		"mysql://u:hunter2#x@h/db",
		"host=h password=hunter2 dbname=bad%zz",
	} {
		_, err := RewriteDBNameForTest(dsn, "carved")
		if err == nil || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("rewriting %s = %v, want an error without the password", dsn, err)
		}
	}
}
