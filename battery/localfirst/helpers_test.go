package localfirst

import (
	"database/sql"
	"database/sql/driver"
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/DonaldMurillo/gofastr/sqlite/guard"
)

var building sync.Mutex

// inBuild has what is made until done called be of a browser build, whose
// environment this process does not have, or of a server's.
func inBuild(browser bool) (done func()) {
	building.Lock()
	if browser {
		os.Setenv("GOFASTR_WASM_HOST", "browser")
		os.Setenv("GOFASTR_SECRET", "a secret every browser of these tests keeps") // not-a-secret: for tests
	}
	return func() {
		os.Unsetenv("GOFASTR_WASM_HOST")
		os.Unsetenv("GOFASTR_SECRET")
		building.Unlock()
	}
}

// The SQLite of a browser build is guarded, and this makes the test's one the same.
func init() {
	conn, err := sql.Open("sqlite3", "")
	if err != nil {
		panic(err)
	}
	defer conn.Close()
	sql.Register("sqlite3-guarded", guard.Driver(conn.Driver().(driver.DriverContext)))
}

func testID(i int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", i) }

func pad(i, size int) string { return fmt.Sprintf("%06d", i) + strings.Repeat("x", size-6) }
