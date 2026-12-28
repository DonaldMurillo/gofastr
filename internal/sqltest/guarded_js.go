//go:build js

package sqltest

import "database/sql/driver"

func guarded(d driver.DriverContext) driver.Driver { return d.(driver.Driver) }
