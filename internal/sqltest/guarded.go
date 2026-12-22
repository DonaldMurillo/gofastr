//go:build !js

package sqltest

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"reflect"

	sqlite3 "modernc.org/sqlite/lib"

	"github.com/DonaldMurillo/gofastr/sqlite/guard"
)

// GuardedSQLite is the "sqlite3" driver behind the guard that only the one of a
// WebAssembly build has.
func GuardedSQLite() driver.Driver {
	db, err := sql.Open("sqlite3", "")
	if err != nil {
		panic(err)
	}
	defer db.Close()
	return guard.Driver(nativeDriver{db.Driver().(driver.DriverContext)})
}

type nativeDriver struct{ driver.DriverContext }

func (d nativeDriver) OpenConnector(dsn string) (driver.Connector, error) {
	c, err := d.DriverContext.OpenConnector(dsn)
	return nativeConnector{c}, err
}

type nativeConnector struct{ driver.Connector }

func (c nativeConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return nativeConn{conn.(withoutState)}, nil
}

type withoutState interface {
	driver.Conn
	driver.ConnBeginTx
	driver.ConnPrepareContext
	driver.ExecerContext
	driver.QueryerContext
	driver.Pinger
	driver.SessionResetter
	driver.Validator
}

type nativeConn struct{ withoutState }

// InTransaction asks SQLite, for which modernc.org/sqlite has no method.
func (c nativeConn) InTransaction() bool {
	conn := reflect.ValueOf(c.withoutState).Elem()
	field := func(name string) reflect.Value {
		f := conn.FieldByName(name)
		return reflect.NewAt(f.Type(), f.Addr().UnsafePointer()).Elem()
	}
	if field("db").IsZero() {
		return false
	}
	autocommit := reflect.ValueOf(sqlite3.Xsqlite3_get_autocommit).Call([]reflect.Value{field("tls"), field("db")})
	return autocommit[0].Int() == 0
}
