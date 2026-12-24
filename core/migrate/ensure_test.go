package migrate

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"

	"github.com/DonaldMurillo/gofastr/internal/pgtest"
)

func TestEnsureDatabase_SQLiteNoop(t *testing.T) {
	created, err := EnsureDatabase("sqlite3", "file:/tmp/whatever.db")
	if err != nil {
		t.Fatalf("EnsureDatabase(sqlite): %v", err)
	}
	if created {
		t.Fatal("SQLite EnsureDatabase should be a no-op (file is created on open)")
	}
}

func TestPostgresAdminDSN_URLForm(t *testing.T) {
	name, admin, err := postgresAdminDSN("postgres", "postgres://user:pass@localhost:5432/myapp?sslmode=disable")
	if err != nil {
		t.Fatalf("postgresAdminDSN: %v", err)
	}
	if name != "myapp" {
		t.Errorf("dbName = %q, want myapp", name)
	}
	if admin != "postgres://user:pass@localhost:5432/postgres?sslmode=disable" {
		t.Errorf("adminDSN = %q", admin)
	}
}

func TestPostgresAdminDSN_KeywordForm(t *testing.T) {
	name, admin, err := postgresAdminDSN("postgres", "host=localhost user=u password=p dbname=myapp sslmode=disable")
	if err != nil {
		t.Fatalf("postgresAdminDSN: %v", err)
	}
	if name != "myapp" {
		t.Errorf("dbName = %q, want myapp", name)
	}
	if want := "host=localhost user=u password=p dbname=postgres sslmode=disable"; admin != want {
		t.Errorf("adminDSN = %q, want %q", admin, want)
	}
}

func TestPostgresAdminDSN_NoDatabaseName(t *testing.T) {
	if _, _, err := postgresAdminDSN("postgres", "postgres://user@localhost:5432/"); err == nil {
		t.Error("expected an error for a URL DSN with no database name")
	}
	if _, _, err := postgresAdminDSN("postgres", "host=localhost user=u"); err == nil {
		t.Error("expected an error for a keyword DSN with no dbname=")
	}
}

func TestIsPostgresTarget(t *testing.T) {
	cases := []struct {
		driver, dsn string
		want        bool
	}{
		{"postgres", "anything", true},
		{"pgx", "anything", true},
		{"sqlite3", "postgres://x/y", true}, // scheme wins
		{"sqlite3", "file:app.db", false},
		{"", "postgresql://x/y", true},
	}
	for _, c := range cases {
		if got := isPostgresTarget(c.driver, c.dsn); got != c.want {
			t.Errorf("isPostgresTarget(%q,%q) = %v, want %v", c.driver, c.dsn, got, c.want)
		}
	}
}

// A name GoFastr would not create, like my-app, is fine when somebody else
// already created it: the refusal is about CREATE DATABASE alone.
func TestPG_EnsureDatabaseAcceptsExistingName(t *testing.T) {
	base := pgtest.BaseDSN(t)
	name := fmt.Sprintf("ensure-%d-app", os.Getpid())
	target, err := pgtest.RewriteDBName(base, name)
	if err != nil {
		t.Fatal(err)
	}
	if created, err := EnsureDatabase("postgres", target); err == nil || created {
		t.Fatalf("missing %s: created=%v err=%v, want a refusal", name, created, err)
	}

	admin, err := sql.Open("postgres", base)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	if _, err := admin.Exec(`CREATE DATABASE "` + name + `"`); err != nil {
		t.Fatalf("create %s: %v", name, err)
	}
	defer admin.Exec(`DROP DATABASE IF EXISTS "` + name + `" WITH (FORCE)`)
	if created, err := EnsureDatabase("postgres", target); err != nil || created {
		t.Fatalf("existing %s: created=%v err=%v, want false and no error", name, created, err)
	}
}

// A container that creates my-app itself is often still starting when the
// migration runs, so its first refused ping is not the answer.
func TestEnsureDatabaseWaitsForExistingName(t *testing.T) {
	shortPing(t)
	db, mock, _ := sqlmock.New(sqlmock.MonitorPingsOption(true))
	mock.ExpectPing().WillReturnError(errors.New("connection refused"))
	mock.ExpectPing()
	mock.ExpectQuery("pg_database").WithArgs("my-app").
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))
	orig := sqlOpen
	sqlOpen = func(driver, dsn string) (*sql.DB, error) { return db, nil }
	defer func() { sqlOpen = orig }()

	if created, err := EnsureDatabase("postgres", "postgres://h:1/my-app"); err != nil || created {
		t.Fatalf("created=%v err=%v, want false and no error", created, err)
	}
}
