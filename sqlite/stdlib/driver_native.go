//go:build !js

package stdlib

import (
	"database/sql"
	"database/sql/driver"

	modernsqlite "modernc.org/sqlite"
)

// SQLiteDriver preserves the small public wrapper surface used by fault
// injection tests and downstream code that constructs the traditional driver.
//
// Note this is modernc's raw driver: a caller registering it directly gets
// modernc's default time bind format, not the canonical layout this package
// installs on the "sqlite3" name.
type SQLiteDriver = modernsqlite.Driver

const includeCacheSizeDefault = true

func openDriver() driver.Driver {
	// modernc keeps user-defined functions, collations, connection hooks,
	// and virtual-table registrations on its package-level registered Driver.
	// Reusing sql.Open("sqlite").Driver() aliases that initialized singleton;
	// registering a fresh zero-value Driver would silently drop those hooks.
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		panic("sqlite/stdlib: modernc sqlite driver is unavailable: " + err.Error())
	}
	defer func() { _ = db.Close() }()
	return db.Driver()
}
