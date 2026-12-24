package migratecmd

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
)

// DATABASE_URL='postgres://u:hunter2#x@h/db' gofastr migrate up printed
// parse "postgres://u:hunter2": invalid port ":hunter2" after host.
func TestMigrateHidesAnUnreadableAddress(t *testing.T) {
	covT_migrationsDir(t)
	clitest.WriteTestFile(t, "gofastr.yml", "app:\n  name: testapp\nentities:\n  - name: posts\n    fields:\n      - name: title\n        type: string\n")
	for _, args := range [][]string{{"up"}, {"up", "--create-db"}, {"down"}, {"status"}, {"force", "1"}, {"repair", "--from=gofastr.yml"}} {
		for _, dsn := range pgtest.UnreadableDSNs {
			if args[len(args)-1] == "--create-db" && !strings.HasPrefix(dsn, "postgres://") {
				continue // refused for naming no database, before anything is quoted
			}
			t.Setenv("DATABASE_URL", dsn)
			code, out := runMigrateOut(t, append(args, "--driver=postgres")...)
			what := strings.Join(args, " ") + " with " + dsn
			if code != 1 {
				t.Errorf("%s: exit %d, want 1", what, code)
			}
			pgtest.HidesUnreadableDSN(t, what, out)
		}
	}
}
