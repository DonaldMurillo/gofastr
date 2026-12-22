package migrate

import (
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/lib/pq"

	"github.com/DonaldMurillo/gofastr/internal/pgtest"
)

// ensureOver runs EnsureDatabase on dsn against a server that lacks every
// database, and returns the admin DSN it opened and the CREATE it ran.
func ensureOver(t *testing.T, driver, dsn string) (admin, create string, err error) {
	t.Helper()
	db, mock, merr := sqlmock.New(sqlmock.MonitorPingsOption(true), sqlmock.QueryMatcherOption(
		sqlmock.QueryMatcherFunc(func(_, actual string) error {
			if strings.HasPrefix(actual, "CREATE") {
				create = actual
			}
			return nil
		})))
	if merr != nil {
		t.Fatal(merr)
	}
	mock.ExpectPing()
	mock.ExpectQuery("").WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
	mock.ExpectExec("").WillReturnResult(sqlmock.NewResult(0, 0))
	orig := sqlOpen
	sqlOpen = func(_, dsn string) (*sql.DB, error) { admin = dsn; return db, nil }
	defer func() { sqlOpen = orig }()
	_, err = EnsureDatabase(driver, dsn)
	return admin, create, err
}

// The keyword reader split on spaces and knew only "dbname=name", and the URL
// reader only the path, so --create-db refused addresses lib/pq connects to,
// or created a database other than the one it connects to.
func TestEnsureDatabaseReadsTheNameAsTheDriver(t *testing.T) {
	for _, dsn := range []string{
		"host=h user=u dbname='app'",
		"host=h user=u dbname = app",
		"dbname= app host=h user=u",
		`host=h user=u dbname=a\pp`,
		"host=h user=u dbname=old dbname=app",
		"host=h user=u dbname=old database=app",
		"host=h user=u password='a dbname=old b' dbname=app",
		`host=h user=u password='it\'s dbname=old' dbname=app`,
		"postgres://u:p@h?dbname=app",
		"postgres://u:p@h/?dbname=app&sslmode=disable",
		"postgres://u:p@h/old?dbname=zapp",
		"postgres://u:p@h/zapp?dbname=old",
		"postgres://u:p@h/zapp?database=app",
		"postgres://u:p@h/app?dbname=",
		"postgres://u:p@h/%61pp",
	} {
		want, err := pq.NewConfig(dsn)
		if err != nil {
			t.Fatalf("lib/pq refuses %q: %v", dsn, err)
		}
		admin, create, err := ensureOver(t, "postgres", dsn)
		if err != nil {
			t.Errorf("EnsureDatabase(%q): %v", dsn, err)
			continue
		}
		if create != `CREATE DATABASE "`+want.Database+`"` {
			t.Errorf("EnsureDatabase(%q) ran %q, and lib/pq connects to %q", dsn, create, want.Database)
		}
		got, err := pq.NewConfig(admin)
		if err != nil || got.Database != "postgres" || got.Host != want.Host || got.User != want.User || got.Password != want.Password || got.SSLMode != want.SSLMode {
			t.Errorf("admin DSN %q of %q = %+v, %v; want only the database changed", admin, dsn, got, err)
		}
	}
}

func TestEnsureDatabaseURLQueryWinsForPgx(t *testing.T) {
	if _, create, err := ensureOver(t, "pgx", "postgres://u@h/zapp?dbname=app"); err != nil || create != `CREATE DATABASE "app"` {
		t.Errorf("ran %q, %v; pgx connects to app", create, err)
	}
}

func TestEnsureDatabaseRefusesNamesInEveryForm(t *testing.T) {
	for _, dsn := range []string{
		`host=h dbname='app"; DROP DATABASE other; --'`,
		`host=h dbname=app\"x`,
		"host=h dbname='app",
		"host=h dbname=''",
		"host=h dbname",
		"postgres://h?dbname=app%22%3B+DROP+DATABASE+other",
		"postgres://h/app%22x",
	} {
		if _, create, err := ensureOver(t, "postgres", dsn); err == nil || create != "" {
			t.Errorf("EnsureDatabase(%q) ran %q, %v; want a refusal", dsn, create, err)
		}
	}
}

func TestPG_EnsureDatabaseReadsDBNameSelector(t *testing.T) {
	base := pgtest.BaseDSN(t)
	name := fmt.Sprintf("ensure_selector_%d", os.Getpid())
	bare, err := pgtest.RewriteDBName(base, "")
	if err != nil {
		t.Fatal(err)
	}
	sep := "?"
	if strings.Contains(bare, "?") {
		sep = "&"
	}
	target := bare + sep + "dbname=" + name
	admin, err := sql.Open("postgres", base)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	defer admin.Exec(`DROP DATABASE IF EXISTS ` + name + ` WITH (FORCE)`)
	if created, err := EnsureDatabase("postgres", target); err != nil || !created {
		t.Fatalf("created=%v err=%v, want it created", created, err)
	}
	db, err := sql.Open("postgres", target)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Ping(); err != nil {
		t.Fatalf("connect to the created database: %v", err)
	}
}

func TestEnsureDatabaseErrorHidesTheAddress(t *testing.T) {
	for _, dsn := range pgtest.UnreadableDSNs {
		if !strings.HasPrefix(dsn, "postgres://") {
			continue // read as keywords, whose errors never quote the DSN
		}
		_, err := EnsureDatabase("postgres", dsn)
		if err == nil {
			t.Fatalf("%s: no error", dsn)
		}
		pgtest.HidesUnreadableDSN(t, dsn, err.Error())
	}
}
