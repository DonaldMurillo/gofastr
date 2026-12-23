package sqltest

import (
	"database/sql"
	"database/sql/driver"
)

// GuardedSQLite is the "sqlite3" driver behind sqlite/guard, which only the one
// of a WebAssembly build is by itself.
func GuardedSQLite() driver.Driver {
	db, err := sql.Open("sqlite3", "")
	if err != nil {
		panic(err)
	}
	defer db.Close()
	return guarded(db.Driver().(driver.DriverContext))
}
