// Package sqltest holds the SQL read helpers tests across the module share.
package sqltest

import (
	"database/sql"
	"testing"
)

// Column runs a one-column query and returns its rows as strings, in the
// order the query returns them, failing t on any error.
func Column(t testing.TB, db *sql.DB, query string, args ...any) []string {
	t.Helper()
	rows, err := db.Query(query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}
