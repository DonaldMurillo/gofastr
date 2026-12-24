package pgtest

import (
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/lib/pq"

	"github.com/DonaldMurillo/gofastr/internal/dsnredact"
)

// DSNWithSearchPath pins schema on every pool connection, preserving other
// startup settings in either PostgreSQL DSN form.
func DSNWithSearchPath(dsn, schema string) (string, error) {
	if schema == "" {
		return "", errors.New("empty schema name")
	}
	for _, r := range schema {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_') {
			return "", fmt.Errorf("schema %q is not [a-z0-9_]", schema)
		}
	}
	scoped, err := rewriteSearchPath(dsn, schema)
	if err != nil {
		return "", errors.New("could not parse PostgreSQL DSN")
	}
	if _, err := pq.NewConfig(scoped); err != nil {
		return "", errors.New("invalid PostgreSQL DSN settings")
	}
	return scoped, nil
}

func rewriteSearchPath(dsn, schema string) (string, error) {
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		if err != nil {
			return "", err
		}
		q, err := url.ParseQuery(u.RawQuery)
		if err != nil {
			return "", err
		}
		q.Set("search_path", schema)
		u.RawQuery = q.Encode()
		return u.String(), nil
	}
	assignments, err := dsnredact.Assignments(dsn)
	if err != nil {
		return "", err
	}
	if len(assignments) == 0 {
		return "", errors.New("empty DSN")
	}
	kept := make([]string, 0, len(assignments)+1)
	kept = append(kept, "search_path="+schema)
	for _, a := range assignments {
		if a.Key != "search_path" {
			kept = append(kept, a.Raw)
		}
	}
	return strings.Join(kept, " "), nil
}
