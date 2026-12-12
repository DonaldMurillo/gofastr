package sqltest

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"regexp"
	"strconv"
	"testing"
)

// OpenPositional simulates SQLite drivers that bind numbered parameters
// by first appearance. Use with fixtures where every $N is a parameter.
func OpenPositional(t testing.TB) *sql.DB {
	t.Helper()
	connector, err := OpenMemory(t).Driver().(driver.DriverContext).OpenConnector(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db := sql.OpenDB(positionalConnector{connector})
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	return db
}

var slotPattern = regexp.MustCompile(`\$[0-9]+`)

type positionalConnector struct{ driver.Connector }
type positionalConn struct{ driver.Conn }

func (c positionalConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return positionalConn{conn}, nil
}

func (c positionalConn) Prepare(query string) (driver.Stmt, error) {
	slots := map[string]string{}
	return c.Conn.Prepare(slotPattern.ReplaceAllStringFunc(query, func(name string) string {
		if slots[name] == "" {
			slots[name] = "$" + strconv.Itoa(len(slots)+1)
		}
		return slots[name]
	}))
}
