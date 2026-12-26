package isolation

import (
	"net/url"
	"strings"
	"testing"

	"github.com/lib/pq"
)

func TestPostgresURLDatabaseMatchesLibPQ(t *testing.T) {
	cases := []string{
		"postgres://user:pass@localhost:5432/app",
		"postgres://user:pass@localhost:5432/?dbname=app",
		"postgres://user:pass@localhost:5432/other?database=app",
		"postgres://user:pass@localhost:5432/app?dbname=0",
		"postgres://user:pass@localhost:5432/0?dbname=app",
		"postgres://user:pass@localhost:5432/app?dbname=zebra",
		"postgres://user:pass@localhost:5432/zebra?dbname=app",
		"postgres://user:pass@localhost:5432/a_db?dbname=a'db",
		"postgres://user:pass@localhost:5432/a'db?dbname=a_db",
		"postgres://user:pass@localhost:5432/a\\b?dbname=a_b",
		"postgres://user:pass@localhost:5432/app?dbname=app",
		"postgres://user:pass@localhost:5432/app?dbname=other&database=winner",
	}
	for _, dsn := range cases {
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatalf("parse %q: %v", dsn, err)
		}
		got := postgresURLDatabase(strings.TrimPrefix(u.Path, "/"), u.Query())
		cfg, err := pq.NewConfig(dsn)
		if err != nil {
			t.Fatalf("pq.NewConfig(%q): %v", dsn, err)
		}
		if got != cfg.Database {
			t.Errorf("postgresURLDatabase(%q) = %q, want lib/pq %q", dsn, got, cfg.Database)
		}
	}
}
