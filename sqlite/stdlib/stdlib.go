// Package stdlib registers modernc.org/sqlite — a pure-Go SQLite — under the
// conventional "sqlite3" database/sql driver name used by generated apps. In
// an app compiled to WebAssembly the name reaches the SQLite its host runs.
//
// Keeping this adapter in the GoFastr module means applications that import
// GoFastr do not need a transitive replace directive for mattn/go-sqlite3.
// They can therefore build on Windows with CGO_ENABLED=0.
//
// The driver is wrapped to restore the two mattn/go-sqlite3 defaults the
// framework was written against, the time bind layout and busy_timeout, and
// to turn on foreign keys and IMMEDIATE write transactions. See compat.go:
// each one is silent when wrong, and one is an auth outage.
package stdlib

import (
	"database/sql"
	"slices"
)

func init() {
	if slices.Contains(sql.Drivers(), "sqlite3") {
		return
	}
	sql.Register("sqlite3", compatDriver{inner: openDriver()})
}
