package testdb

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
)

func TestRedactRedAtInPasswordTotallyMasked(t *testing.T) {
	out := RedactDSN("postgres://admin:p@ss@db.example:5432/app")
	if strings.Contains(out, "ss@") || strings.Contains(out, "p@ss") {
		t.Errorf("SECURITY: [testdb-redact-atpassword] RedactDSN(\"postgres://admin:p@ss@db.example:5432/app\") = %q leaves password material past the mask: the cut must be at the last '@' before the path, not the first; this value is t.Logf'd on the first PG-backed test of every run", out)
	}

	// Control: a password without '@' is fully removed and the host
	// survives. (The pre-fix twin masked it as ":****@"; the canonical
	// dsnredact.Redact drops the password pair entirely, which is
	// strictly safer, so the control pins intent, not the old spelling.)
	if out := RedactDSN("postgres://admin:hunter2@db.example:5432/app"); !strings.Contains(out, "@db.example") || strings.Contains(out, "hunter2") || strings.Contains(out, ":****") {
		t.Errorf("control broken: plain-password URL redaction regressed: %q", out)
	}

	// CONTRACT-QUESTION sub-arm: key=value form. appspec.go::redactDSN drops the
	// password pair quote-aware; if the decided contract for THIS helper is instead
	// "key=value DSNs are developer input, out of scope" (cf. the sqlite/stdlib
	// compat decision), delete this arm — but then the doc comment must not claim
	// general DSN redaction.
	if out := RedactDSN("host=localhost password=hunter2 user=admin"); strings.Contains(out, "hunter2") {
		t.Errorf("SECURITY: [testdb-redact-atpassword] RedactDSN key=value arm returns the password verbatim: %q (CONTRACT-QUESTION — see file header)", out)
	}
}

// A schema name must be unique across PROCESSES, not just within one.
// While every test process spawned its own ephemeral Postgres container, a
// process-local counter was enough. Once all processes share one server,
// the CI service, or a local `make postgres-up`, `go test -p 2` puts two
// packages on the same database, both reach `t_<sametest>_1`, and the
// second fails with `schema ... already exists`. CI's coverage-floors step
// re-runs packages in the same job, so it is not even a race: the same
// name comes round again by construction. NewSchemaName answers that with
// the pid plus a per-call counter, and Postgres truncates identifiers past
// 63 bytes — a truncated name would drop the discriminator that makes it
// unique, reintroducing the collision. The longest realistic test name
// must still fit.
func TestNewSchemaNameFitsPostgresIdentifierLimit(t *testing.T) {
	name := NewSchemaName(t)
	if len(name) > 63 {
		t.Errorf("NewSchemaName() = %q (%d bytes), over Postgres's 63-byte identifier cap", name, len(name))
	}
	// The discriminator must survive truncation of the test-name portion,
	// both halves of it, checked independently.
	//
	// The first version of this assertion was `!HasSuffix(name, "_1") &&
	// !Contains(name, "_<pid>_")`, which never fired: the name always
	// contains the pid marker, so the second operand was always false and
	// `&&` short-circuited the whole branch to dead code. It also pinned the
	// literal "_1", which only describes the first call in a process. Caught
	// in review, which is the correct outcome but an uncomfortable one for an
	// assertion living in the file that exists to stop vacuous tests.
	if !strings.Contains(name, "_"+strconv.Itoa(os.Getpid())+"_") {
		t.Errorf("NewSchemaName() = %q dropped the pid marker after truncation", name)
	}
	last := strings.LastIndexByte(name, '_')
	if last < 0 {
		t.Fatalf("NewSchemaName() = %q has no counter component", name)
	}
	if _, err := strconv.ParseUint(name[last+1:], 10, 64); err != nil {
		t.Errorf("NewSchemaName() = %q does not end in a numeric counter (%v)", name, err)
	}
}

// Successive calls in one process differ, or a single test opening two
// databases collides with itself.
func TestNewSchemaNameIsUniquePerCall(t *testing.T) {
	seen := map[string]bool{}
	for range 100 {
		n := NewSchemaName(t)
		if seen[n] {
			t.Fatalf("NewSchemaName() repeated %q within one process", n)
		}
		seen[n] = true
	}
}

func TestOpenSQLiteIsOneConnectionWithForeignKeys(t *testing.T) {
	db := Open(t, migrate.DialectSQLite)
	var fk int
	if err := db.QueryRow("PRAGMA foreign_keys").Scan(&fk); err != nil || fk != 1 {
		t.Fatalf("PRAGMA foreign_keys = %d, %v; want 1", fk, err)
	}
	if got := db.Stats().MaxOpenConnections; got != 1 {
		t.Fatalf("MaxOpenConnections = %d, want 1 so every query sees one :memory: database", got)
	}
}

func TestNewSchemaNameFitsUnderALongTestName(t *testing.T) {
	t.Run(strings.Repeat("long_subtest_name_", 6), func(t *testing.T) {
		if name := NewSchemaName(t); len(name) > 63 || !strings.Contains(name, fmt.Sprintf("_%d_", os.Getpid())) {
			t.Fatalf("NewSchemaName() = %q (%d bytes), want at most 63 bytes keeping the pid", name, len(name))
		}
	})
}

func TestResolvePostgresWithoutDSNIsAnError(t *testing.T) {
	if os.Getenv(pgtest.DSNEnv) != "" {
		t.Skip("TEST_POSTGRES_DSN is set")
	}
	dsn, err := ResolvePostgresOnce()
	if dsn != "" || err != pgtest.ErrNoPostgres {
		t.Fatalf("ResolvePostgresOnce() = %q, %v; want empty dsn and the shared no-Postgres error", dsn, err)
	}
}

func TestOpenPostgresSkipsWithoutDSN(t *testing.T) {
	if os.Getenv(pgtest.DSNEnv) != "" {
		t.Skip("TEST_POSTGRES_DSN is set")
	}
	skipped := false
	t.Run("pg", func(t *testing.T) {
		defer func() { skipped = t.Skipped() }()
		Open(t, migrate.DialectPostgres)
	})
	if !skipped {
		t.Fatal("Open(Postgres) without a server must skip, not fail")
	}
}
