//go:build js

package stdlib

import (
	"database/sql/driver"

	"github.com/DonaldMurillo/gofastr/sqlite/guard"
	"github.com/DonaldMurillo/gofastr/sqlite/internal/wasmdriver"
)

// SQLiteDriver is the driver of an app compiled to WebAssembly, without the
// defaults this package installs on the "sqlite3" name.
type SQLiteDriver = wasmdriver.Driver

const includeCacheSizeDefault = false

func openDriver() driver.Driver { return guard.Driver(&wasmdriver.Driver{}) }
