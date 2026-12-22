package migrate

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/internal/dsnredact"
)

var (
	ensurePingAttempts = 10
	ensurePingDelay    = 250 * time.Millisecond
)

var sqlOpen = sql.Open

// EnsureDatabase creates the Postgres database dsn names when it is
// missing and reports whether it did; for any other target it does nothing.
func EnsureDatabase(driver, dsn string) (bool, error) {
	if !isPostgresTarget(driver, dsn) {
		return false, nil
	}
	dbName, adminDSN, err := postgresAdminDSN(driver, dsn)
	if err != nil {
		return false, fmt.Errorf("ensure database: %w", err)
	}
	admin, err := sqlOpen(driver, adminDSN)
	if err != nil {
		return false, fmt.Errorf("ensure database: open admin connection: %w", err)
	}
	defer admin.Close()

	ctx := context.Background()
	safeName, err := query.SafeIdent(dbName)
	if err != nil {
		return false, requireDatabase(ctx, admin, dbName, err)
	}
	return ensureDatabaseOn(ctx, admin, dbName, safeName)
}

func requireDatabase(ctx context.Context, admin *sql.DB, dbName string, nameErr error) error {
	nameErr = fmt.Errorf("ensure database: cannot create %q, an invalid database name: %w", dbName, nameErr)
	var noHost *net.DNSError
	if errors.As(admin.PingContext(ctx), &noHost) {
		return fmt.Errorf("%w (checking whether it exists: %w)", nameErr, noHost)
	}
	exists, err := findDatabase(ctx, admin, dbName)
	if err != nil || exists {
		return err
	}
	return nameErr
}

func findDatabase(ctx context.Context, admin *sql.DB, dbName string) (exists bool, err error) {
	if err := pingWithRetry(ctx, admin); err != nil {
		return false, fmt.Errorf("ensure database: connect to maintenance db: %w", err)
	}
	if err := admin.QueryRowContext(ctx,
		"SELECT EXISTS(SELECT 1 FROM pg_database WHERE datname = $1)", dbName).Scan(&exists); err != nil {
		return false, fmt.Errorf("ensure database: probe pg_database: %w", err)
	}
	return exists, nil
}

func ensureDatabaseOn(ctx context.Context, admin *sql.DB, dbName, safeName string) (bool, error) {
	exists, err := findDatabase(ctx, admin, dbName)
	if err != nil || exists {
		return false, err
	}
	//gofastr:allow(quoteident) the DSN connects to its database name with the case kept
	if _, err := admin.ExecContext(ctx, "CREATE DATABASE "+query.QuoteIdent(safeName)); err != nil {
		var state interface{ SQLState() string }
		if errors.As(err, &state) && state.SQLState() == "42P04" {
			return false, nil
		}
		if errors.As(err, &state) && state.SQLState() == "23505" {
			var nowExists bool
			if qerr := admin.QueryRowContext(ctx,
				"SELECT EXISTS(SELECT 1 FROM pg_database WHERE datname = $1)", dbName).Scan(&nowExists); qerr == nil && nowExists {
				return false, nil
			}
		}
		return false, fmt.Errorf("ensure database: create %q: %w", dbName, err)
	}
	return true, nil
}

func pingWithRetry(ctx context.Context, db *sql.DB) error {
	var err error
	for i := 0; i < ensurePingAttempts; i++ {
		if err = db.PingContext(ctx); err == nil {
			return nil
		}
		time.Sleep(ensurePingDelay)
	}
	return err
}

func isPostgresTarget(driver, dsn string) bool {
	switch driver {
	case "postgres", "pgx":
		return true
	}
	return strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://")
}

func postgresAdminDSN(driver, dsn string) (dbName, adminDSN string, err error) {
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		return postgresAdminURL(driver, dsn)
	}
	assignments, err := dsnredact.Assignments(dsn)
	if err != nil {
		return "", "", err
	}
	out := make([]string, len(assignments))
	var dbname, database string
	for i, a := range assignments {
		out[i] = a.Raw
		switch a.Key {
		case "dbname":
			dbname, out[i] = a.Value, "dbname=postgres"
		case "database":
			database, out[i] = a.Value, "dbname=postgres"
		}
	}
	if dbName = cmp.Or(database, dbname); dbName == "" {
		return "", "", fmt.Errorf("no dbname= in DSN")
	}
	return dbName, strings.Join(out, " "), nil
}

func postgresAdminURL(driver, dsn string) (dbName, adminDSN string, err error) {
	u, err := url.Parse(dsn)
	if err != nil {
		return "", "", dsnredact.Error(err)
	}
	params := u.Query()
	dbName = cmp.Or(params.Get("database"), urlDatabase(driver, strings.TrimPrefix(u.Path, "/"), params.Get("dbname")))
	if dbName == "" {
		return "", "", fmt.Errorf("no database name in DSN")
	}
	if params.Has("dbname") || params.Has("database") {
		params.Del("dbname")
		params.Del("database")
		u.RawQuery = params.Encode()
	}
	u.Path, u.RawPath = "/postgres", ""
	return dbName, u.String(), nil
}

func urlDatabase(driver, inPath, inQuery string) string {
	if inPath == "" || inQuery == "" || driver == "pgx" {
		return cmp.Or(inQuery, inPath)
	}
	quoted := strings.NewReplacer(`'`, `\'`, `\`, `\\`).Replace
	if quoted(inPath)+"'" > quoted(inQuery)+"'" {
		return inPath
	}
	return inQuery
}
