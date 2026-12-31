//go:build !js

package stdlib

import (
	"database/sql"
	"database/sql/driver"
	"fmt"
	"sync/atomic"
	"testing"

	modernsqlite "modernc.org/sqlite"
)

var aliasTestFnRuns atomic.Int64

func TestSQLite3AliasUsesModerncRegisteredFunctions(t *testing.T) {
	name := fmt.Sprintf("gofastr_stdlib_alias_test_fn_%d", aliasTestFnRuns.Add(1))
	if err := modernsqlite.RegisterScalarFunction(name, 0,
		func(_ *modernsqlite.FunctionContext, _ []driver.Value) (driver.Value, error) {
			return int64(42), nil
		}); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var got int64
	if err := db.QueryRow("SELECT " + name + "()").Scan(&got); err != nil {
		t.Fatalf("registered function unavailable through sqlite3 alias: %v", err)
	}
	if got != 42 {
		t.Fatalf("registered function returned %d, want 42", got)
	}
}
