package stdlib

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// canonicalLayout is the on-disk timestamp layout GoFastr reads back. It is
// what mattn/go-sqlite3 wrote, so existing databases stay readable, and it is
// the first layout battery/auth's parseTimeFlex tries.
const canonicalLayout = "2006-01-02 15:04:05.999999999-07:00"

// TestTimeBindsInCanonicalLayout is the regression guard for a silent auth
// outage: modernc's default bind format is Go's String()
// ("... +0000 UTC"), which NOTHING in the repo parses. A session written
// with it read back as the zero time, so every session looked expired and
// login/register never stuck.
func TestTimeBindsInCanonicalLayout(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	ref := time.Date(2026, 7, 20, 23, 59, 59, 123456789, time.UTC)
	var stored string
	if err := db.QueryRow("SELECT CAST(? AS TEXT)", ref).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	got, err := time.Parse(canonicalLayout, stored)
	if err != nil {
		t.Fatalf("bound time %q does not parse as the canonical layout %q: %v",
			stored, canonicalLayout, err)
	}
	if !got.Equal(ref) {
		t.Fatalf("round-tripped time = %v, want %v", got, ref)
	}
}

// TestTimeRoundTripsThroughTextColumn exercises the exact shape that broke:
// a timestamp written into a TEXT column and read back as a string.
func TestTimeRoundTripsThroughTextColumn(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE sessions (token TEXT, expires_at TEXT)`); err != nil {
		t.Fatal(err)
	}
	future := time.Now().UTC().Add(time.Hour)
	if _, err := db.Exec(`INSERT INTO sessions VALUES (?, ?)`, "tok", future); err != nil {
		t.Fatal(err)
	}
	var raw string
	if err := db.QueryRow(`SELECT expires_at FROM sessions WHERE token = ?`, "tok").Scan(&raw); err != nil {
		t.Fatal(err)
	}
	got, err := time.Parse(canonicalLayout, raw)
	if err != nil {
		t.Fatalf("stored expires_at %q is unparseable: %v", raw, err)
	}
	if !got.After(time.Now().UTC()) {
		t.Fatalf("expires_at %v parsed to a past time — session would look expired", got)
	}
}

func TestWithCompatDefaultsRespectsExplicitSettings(t *testing.T) {
	const fk = "&_pragma=foreign_keys(1)"
	const tx = "&_txlock=immediate"
	const wal = "&_pragma=journal_mode(WAL)"
	cacheOpt := ""
	if includeCacheSizeDefault {
		cacheOpt = "&_pragma=cache_size(-32000)"
	}
	fileRest := "&_pragma=temp_store(MEMORY)" + cacheOpt
	fileAll := wal + fileRest
	cases := []struct{ in, want string }{
		{":memory:", ":memory:?_time_format=sqlite&_pragma=busy_timeout(5000)" + fk + tx},
		{"./blog.db", "./blog.db?_time_format=sqlite&_pragma=busy_timeout(5000)" + fk + tx + fileAll},
		{":memory:?cache=shared", ":memory:?cache=shared&_time_format=sqlite&_pragma=busy_timeout(5000)" + fk + tx},
		{"file::memory:?cache=shared", "file::memory:?cache=shared&_time_format=sqlite&_pragma=busy_timeout(5000)" + fk + tx},
		{"file:memdb1?mode=memory&cache=shared", "file:memdb1?mode=memory&cache=shared&_time_format=sqlite&_pragma=busy_timeout(5000)" + fk + tx},
		{"file:/tmp/ro.db?mode=ro", "file:/tmp/ro.db?mode=ro&_time_format=sqlite&_pragma=busy_timeout(5000)" + fk + tx},
		{"file:/tmp/imm.db?immutable=1", "file:/tmp/imm.db?immutable=1&_time_format=sqlite&_pragma=busy_timeout(5000)" + fk + tx},
		{"", "?_time_format=sqlite&_pragma=busy_timeout(5000)" + fk + tx},
		{"file:/tmp/x.db?_journal=WAL", "file:/tmp/x.db?_journal=WAL&_time_format=sqlite&_pragma=busy_timeout(5000)" + fk + tx + fileRest},
		// Explicit caller settings win.
		{"x.db?_time_format=datetime", "x.db?_time_format=datetime&_pragma=busy_timeout(5000)" + fk + tx + fileAll},
		{"x.db?_time_integer_format=unix", "x.db?_time_integer_format=unix&_pragma=busy_timeout(5000)" + fk + tx + fileAll},
		{"x.db?_pragma=busy_timeout(1)", "x.db?_pragma=busy_timeout(1)&_time_format=sqlite" + fk + tx + fileAll},
		{"x.db?_pragma=journal_mode(DELETE)&_pragma=synchronous(FULL)&_pragma=temp_store(FILE)&_pragma=cache_size(-2000)",
			"x.db?_pragma=journal_mode(DELETE)&_pragma=synchronous(FULL)&_pragma=temp_store(FILE)&_pragma=cache_size(-2000)&_time_format=sqlite&_pragma=busy_timeout(5000)" + fk + tx},
		{"x.db?_pragma=main.synchronous(FULL)",
			"x.db?_pragma=main.synchronous(FULL)&_time_format=sqlite&_pragma=busy_timeout(5000)" + fk + tx + wal + fileRest},
		{`x.db?_pragma="main"."journal_mode"(DELETE)&_pragma=[main].synchronous=FULL`,
			`x.db?_pragma="main"."journal_mode"(DELETE)&_pragma=[main].synchronous=FULL&_time_format=sqlite&_pragma=busy_timeout(5000)` + fk + tx + fileRest},
		{"x.db?_pragma=/**/journal_mode(DELETE)",
			"x.db?_pragma=/**/journal_mode(DELETE)&_time_format=sqlite&_pragma=busy_timeout(5000)" + fk + tx + fileRest},
		// An explicit foreign_keys choice is left alone in BOTH directions —
		// the opt-out is the upgrade path for an app holding dangling rows,
		// and re-adding the default beside it would silently override it.
		{"x.db?_pragma=foreign_keys(0)", "x.db?_pragma=foreign_keys(0)&_time_format=sqlite&_pragma=busy_timeout(5000)" + tx + fileAll},
		{"x.db?_pragma=foreign_keys(1)", "x.db?_pragma=foreign_keys(1)&_time_format=sqlite&_pragma=busy_timeout(5000)" + tx + fileAll},
		// An explicit begin mode wins, deferred included.
		{"x.db?_txlock=deferred", "x.db?_txlock=deferred&_time_format=sqlite&_pragma=busy_timeout(5000)" + fk + fileAll},
		// A query url.ParseQuery cannot decode. The driver will reject such a
		// DSN outright, so this is unobservable through a live connection —
		// but the fallback still must not append a default beside the opt-out
		// sitting right next to the malformed pair, or a later driver that
		// tolerated it would silently invert the caller's choice.
		{"x.db?_pragma=foreign_keys%280%29&%zz=1", "x.db?_pragma=foreign_keys%280%29&%zz=1&_time_format=sqlite&_pragma=busy_timeout(5000)" + tx + fileAll},
	}
	for _, c := range cases {
		if got := withCompatDefaults(c.in); got != c.want {
			t.Errorf("withCompatDefaults(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// TestBusyTimeoutDefaultsToMattnValue guards a concurrency regression from
// the driver swap. mattn/go-sqlite3 defaulted busy_timeout to 5000ms; modernc
// defaults to 0, so a second writer fails instantly with SQLITE_BUSY instead
// of waiting. Apps written against mattn assume the wait.
func TestBusyTimeoutDefaultsToMattnValue(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var got int
	if err := db.QueryRow("PRAGMA busy_timeout").Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != 5000 {
		t.Fatalf("busy_timeout = %d, want 5000 (mattn's default; 0 fails instantly under contention)", got)
	}
}

func TestBusyTimeoutRespectsExplicitSetting(t *testing.T) {
	for _, dsn := range []string{
		":memory:?_pragma=busy_timeout(250)",
		":memory:?_busy_timeout=250",
	} {
		db, err := sql.Open("sqlite3", dsn)
		if err != nil {
			t.Fatalf("%s: %v", dsn, err)
		}
		var got int
		if err := db.QueryRow("PRAGMA busy_timeout").Scan(&got); err != nil {
			t.Fatalf("%s: %v", dsn, err)
		}
		db.Close()
		if got != 250 {
			t.Errorf("%s: busy_timeout = %d, want the caller's 250", dsn, got)
		}
	}
}

// SQLite ignores FOREIGN KEY clauses unless the pragma is on, so before this
// default an app whose migrator wrote the constraints still accepted a
// relation column pointing at nothing. AutoMigrate emits exactly the DDL
// below, so this is the shape that was silently unenforced.
func TestForeignKeysAreEnforcedByDefault(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()

	var on int
	if err := db.QueryRow(`PRAGMA foreign_keys`).Scan(&on); err != nil {
		t.Fatalf("read pragma: %v", err)
	}
	if on != 1 {
		t.Fatalf("PRAGMA foreign_keys = %d, want 1", on)
	}

	mustExecDDL(t, db, `CREATE TABLE orders (id TEXT PRIMARY KEY)`)
	mustExecDDL(t, db, `CREATE TABLE items (id TEXT PRIMARY KEY, order_id TEXT, FOREIGN KEY (order_id) REFERENCES orders(id))`)
	mustExecDDL(t, db, `INSERT INTO orders (id) VALUES ('o1')`)

	// A real parent still resolves — the default must not break valid writes.
	mustExecDDL(t, db, `INSERT INTO items (id, order_id) VALUES ('i1','o1')`)

	// A NULL relation column is not a dangling reference.
	mustExecDDL(t, db, `INSERT INTO items (id, order_id) VALUES ('i2', NULL)`)

	if _, err := db.Exec(`INSERT INTO items (id, order_id) VALUES ('i3','no-such-order')`); err == nil {
		t.Error("an insert naming a nonexistent parent was accepted — foreign keys are not enforced")
	}
}

// The default is a behavior change for apps already holding dangling rows,
// so the escape hatch has to actually work.
func TestForeignKeysDSNOptOutWins(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:?_pragma=foreign_keys(0)")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()

	var on int
	if err := db.QueryRow(`PRAGMA foreign_keys`).Scan(&on); err != nil {
		t.Fatalf("read pragma: %v", err)
	}
	if on != 0 {
		t.Fatalf("PRAGMA foreign_keys = %d with an explicit opt-out, want 0", on)
	}
}

func mustExecDDL(t *testing.T, db *sql.DB, q string) {
	t.Helper()
	if _, err := db.Exec(q); err != nil {
		t.Fatalf("exec %q: %v", q, err)
	}
}

// The guard that decides "the caller already chose" is a substring test, so it
// has to match the spellings modernc actually honors and no others. A DSN
// naming `foreign_keys` in a form modernc ignores would suppress the default
// AND do nothing itself — the one outcome worse than either, because the DSN
// reads as opted-in while enforcement is off.
func TestForeignKeysUnknownSpellingStillGetsTheDefault(t *testing.T) {
	cases := []struct {
		dsn  string
		want int
		why  string
	}{
		{":memory:", 1, "no choice expressed — the default applies"},
		{":memory:?_pragma=foreign_keys(0)", 0, "the documented opt-out"},
		{":memory:?_pragma=foreign_keys(1)", 1, "explicitly on"},
		{":memory:?_foreign_keys=0", 0, "mattn spelling, honored by modernc"},
		// modernc ignores a bare `foreign_keys=` — it is neither a _pragma nor
		// the mattn parameter. Skipping the default for it left FKs off.
		{":memory:?foreign_keys=1", 1, "unknown spelling must not suppress the default"},
		{":memory:?_pragma=foreign_keys", 1, "valueless _pragma sets nothing"},
		// An empty shorthand is not a choice. modernc suppresses the
		// shorthand's own pragma when the value is empty, so reading the bare
		// KEY as an opt-out turned enforcement off for a DSN that merely
		// mentioned the parameter. Executed against the shipped driver before
		// the fix: both of these reported 0.
		{":memory:?_foreign_keys=", 1, "empty mattn shorthand selects nothing"},
		{":memory:?_fk=", 1, "empty _fk shorthand selects nothing"},
		{":memory:?_fk=0", 0, "a non-empty _fk IS a choice"},
	}
	for _, c := range cases {
		db, err := sql.Open("sqlite3", c.dsn)
		if err != nil {
			t.Fatalf("open %q: %v", c.dsn, err)
		}
		var on int
		if err := db.QueryRow(`PRAGMA foreign_keys`).Scan(&on); err != nil {
			db.Close()
			t.Fatalf("read pragma for %q: %v", c.dsn, err)
		}
		db.Close()
		if on != c.want {
			t.Errorf("%q → PRAGMA foreign_keys = %d, want %d (%s)", c.dsn, on, c.want, c.why)
		}
	}
}

// The driver URL-decodes query values and applies `_pragma` settings in sorted
// order, so `foreign_keys(1)` sorts after `foreign_keys(0)` and executes last.
// A substring guard that misses an encoded or differently-cased spelling
// therefore does worse than ignore it: the appended default OVERRIDES the
// caller's explicit opt-out. That is the same "the DSN says one thing and the
// connection does another" failure the guard was written to fix, inverted.
func TestForeignKeysOptOutSurvivesEncodingAndCase(t *testing.T) {
	cases := []struct {
		dsn  string
		want int
	}{
		{":memory:?_pragma=foreign_keys(0)", 0},
		{":memory:?_pragma=foreign_keys%280%29", 0},
		{":memory:?_pragma=FOREIGN_KEYS(0)", 0},
		{":memory:?_pragma=FOREIGN_KEYS%280%29", 0},
		{":memory:?_pragma=Foreign_Keys(0)", 0},
		{":memory:?_pragma=busy_timeout(1)&_pragma=foreign_keys(0)", 0},
		// SQLite's PRAGMA grammar is `name(v)`, `name = v`, and `name=v` with
		// arbitrary whitespace, and the driver runs all of them. Keying on one
		// spelling let the others through: the driver honoured the opt-out
		// while the guard said "no choice made", so the appended default was
		// applied and won on sort order.
		{":memory:?_pragma=foreign_keys (0)", 0},
		{":memory:?_pragma=foreign_keys (0 )", 0},
		{":memory:?_pragma=FOREIGN_KEYS (0)", 0},
		{":memory:?_pragma=foreign_keys%20(0)", 0},
		{":memory:?_pragma=foreign_keys = 0", 0},
		{":memory:?_pragma=foreign_keys=0", 0},
		{":memory:?_foreign_keys=0", 0},
		{":memory:?_fk=0", 0},
		// On is the default and stays on however it is spelled.
		{":memory:", 1},
		{":memory:?_pragma=foreign_keys(1)", 1},
		{":memory:?_pragma=FOREIGN_KEYS%281%29", 1},
		// A spelling the driver ignores must not suppress the default.
		{":memory:?foreign_keys=0", 1},
		{":memory:?_pragma=foreign_keys", 1},
	}
	for _, c := range cases {
		db, err := sql.Open("sqlite3", c.dsn)
		if err != nil {
			t.Fatalf("open %q: %v", c.dsn, err)
		}
		var on int
		err = db.QueryRow(`PRAGMA foreign_keys`).Scan(&on)
		db.Close()
		if err != nil {
			t.Fatalf("read pragma for %q: %v", c.dsn, err)
		}
		if on != c.want {
			t.Errorf("%q → PRAGMA foreign_keys = %d, want %d", c.dsn, on, c.want)
		}
	}
}

// A transaction that reads before it writes (the CRUD delete snapshots the
// row for the audit hook first) must not fail because another connection
// committed in between. Under SQLite's default DEFERRED begin the read takes
// a snapshot, the late write cannot upgrade past the other commit, and
// SQLite answers SQLITE_BUSY at once: busy_timeout never applies. Meridian's
// e2e saw it as a 500 on DELETE while its job queue wrote in the background.
func TestReadThenWriteTxWaitsForWriter(t *testing.T) {
	path := "file:" + t.TempDir() + "/tx.db"
	db, err := sql.Open("sqlite3", path+"?_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE t (id INTEGER PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	// A second handle that never waits for a lock: its write either goes
	// through at once or fails at once, so no timing decides the outcome.
	other, err := sql.Open("sqlite3", path+"?_pragma=busy_timeout(0)")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()

	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := tx.QueryRow(`SELECT count(*) FROM t`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	// The transaction holds the write lock from BEGIN, so the other write
	// is refused. Under a deferred begin it commits here, and tx's write
	// below then fails on its stale snapshot.
	if _, err := other.Exec(`INSERT INTO t (id) VALUES (1)`); err == nil {
		t.Fatal("another connection wrote while the transaction was open: BEGIN did not take the write lock")
	}
	if _, err := tx.Exec(`INSERT INTO t (id) VALUES (2)`); err != nil {
		t.Fatalf("write after read in a transaction: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := other.Exec(`INSERT INTO t (id) VALUES (1)`); err != nil {
		t.Fatalf("write after the transaction committed: %v", err)
	}
}

// A handle opened from another handle's Driver keeps the defaults:
// sql.DB.Driver must answer the compat driver, not modernc's bare one.
// core/tracing.OpenDB opens its traced handle this way, and through the
// bare driver a time.Time went to disk in Go's String format
// ("2026-11-13 01:51:04 +0000 UTC"), which nothing reads back.
func TestDriverOfAnOpenHandleKeepsTheDefaults(t *testing.T) {
	probe, err := sql.Open("sqlite3", "file:"+filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	d := probe.Driver()
	_ = probe.Close()
	dc, ok := d.(driver.DriverContext)
	if !ok {
		t.Fatalf("Driver() is %T, which opens no connector", d)
	}
	c, err := dc.OpenConnector("file:" + filepath.Join(t.TempDir(), "b.db"))
	if err != nil {
		t.Fatal(err)
	}
	db := sql.OpenDB(c)
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE t (at TEXT)`); err != nil {
		t.Fatal(err)
	}
	when := time.Date(2026, 11, 13, 1, 51, 4, 0, time.UTC)
	if _, err := db.Exec(`INSERT INTO t (at) VALUES (?)`, when); err != nil {
		t.Fatal(err)
	}
	var stored string
	if err := db.QueryRow(`SELECT at FROM t`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stored, "UTC") || !strings.HasPrefix(stored, "2026-11-13 01:51:04") {
		t.Fatalf("time stored as %q: the time format default was lost", stored)
	}
}

func TestTimeFormatDefaultIgnoresOtherParameters(t *testing.T) {
	for _, query := range []string{"other_time_format=x", "_time_format=", "other_time_integer_format=x"} {
		dsn := ":memory:?" + query
		db, err := sql.Open("sqlite3", dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		var stored string
		if err := db.QueryRow("SELECT CAST(? AS TEXT)", time.Unix(1, 2).UTC()).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		if _, err := time.Parse(canonicalLayout, stored); err != nil {
			t.Errorf("%s stored an incompatible time: %q", dsn, stored)
		}
	}
}

func TestTxLockDefaultIgnoresOtherParameters(t *testing.T) {
	for _, query := range []string{"other_txlock=exclusive", "_txlock="} {
		normalized := withCompatDefaults(":memory:?" + query)
		_, params, _ := strings.Cut(normalized, "?")
		values, err := url.ParseQuery(params)
		if err != nil || values.Get("_txlock") != "immediate" {
			t.Errorf("missing immediate transaction default in %q", normalized)
		}
	}
}

func TestBusyTimeoutSelectsActualSetting(t *testing.T) {
	for query, want := range map[string]int{
		"_timeout=250": 250, "_pragma=BUSY_TIMEOUT(250)": 250,
		"other=busy_timeout": 5000, "_pragma=busy_timeout": 5000,
	} {
		db, err := sql.Open("sqlite3", ":memory:?"+query)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		var got int
		if err := db.QueryRow("PRAGMA busy_timeout").Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("%s: busy_timeout = %d, want %d", query, got, want)
		}
	}
}

func TestForeignKeysRespectsQuotedPragma(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:?_pragma=%22foreign_keys%22(0)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var got int
	if err := db.QueryRow("PRAGMA foreign_keys").Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != 0 {
		t.Fatalf("foreign_keys = %d, want the explicit opt-out", got)
	}
}

func TestSingleQuotedPragmaSuppressesDefault(t *testing.T) {
	for _, pragma := range []string{"foreign_keys", "busy_timeout"} {
		t.Run(pragma, func(t *testing.T) {
			db, err := sql.Open("sqlite3", "file::memory:?_pragma=%27"+pragma+"%27(0)")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			var got int
			if err := db.QueryRow("PRAGMA " + pragma).Scan(&got); err != nil || got != 0 {
				t.Fatalf("PRAGMA %s = %d, %v; want zero", pragma, got, err)
			}
		})
	}
}

type recordingDriver struct{ dsns *[]string }

func (d recordingDriver) Open(dsn string) (driver.Conn, error) {
	*d.dsns = append(*d.dsns, dsn)
	return nil, driver.ErrBadConn
}

type refusingDriver struct{ recordingDriver }

func (refusingDriver) OpenConnector(string) (driver.Connector, error) {
	return nil, driver.ErrSkip
}

func TestCompatDriverGivesEveryDSNTheDefaults(t *testing.T) {
	const dsn = "file:app.db?_txlock=deferred"
	var seen []string
	inner := recordingDriver{&seen}
	d := compatDriver{inner: inner}
	if _, err := d.Open(dsn); err != driver.ErrBadConn {
		t.Fatalf("Open = %v, want the inner driver's answer", err)
	}
	c, err := d.OpenConnector(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Connect(t.Context()); err != driver.ErrBadConn {
		t.Fatalf("Connect = %v, want the inner driver's answer", err)
	}
	want := withCompatDefaults(dsn)
	if len(seen) != 2 || seen[0] != want || seen[1] != want || !strings.Contains(want, foreignKeysParam) || !strings.Contains(want, "_txlock=deferred") {
		t.Errorf("the inner driver was opened with %q, want %q twice", seen, want)
	}
	if c.Driver() != driver.Driver(d) || c.(compatConnector).Connector.Driver() != driver.Driver(inner) {
		t.Error("the connector names the bare driver, which loses the defaults on a second handle")
	}
	if c, err := (compatDriver{inner: refusingDriver{inner}}).OpenConnector(dsn); c != nil || err != driver.ErrSkip {
		t.Errorf("OpenConnector = %v, %v; want the inner driver's refusal", c, err)
	}
}

func readFileSQLitePragmas(t *testing.T, dsn string) (journal string, syncMode, tempStore, cacheSize int) {
	t.Helper()
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, scan := range []struct {
		q   string
		dst any
	}{
		{"PRAGMA journal_mode", &journal},
		{"PRAGMA synchronous", &syncMode},
		{"PRAGMA temp_store", &tempStore},
		{"PRAGMA cache_size", &cacheSize},
	} {
		if err := db.QueryRow(scan.q).Scan(scan.dst); err != nil {
			t.Fatal(err)
		}
	}
	return journal, syncMode, tempStore, cacheSize
}

func TestFileBackedDefaultsApplyAndRespectOverrides(t *testing.T) {
	wantCacheSize := -2000
	if includeCacheSizeDefault {
		wantCacheSize = -32000
	}
	path := filepath.Join(t.TempDir(), "defaults.db")
	journal, syncMode, tempStore, cacheSize := readFileSQLitePragmas(t, path)
	if !strings.EqualFold(journal, "wal") || syncMode != 1 || tempStore != 2 || cacheSize != wantCacheSize {
		t.Fatalf("file defaults = journal=%q sync=%d temp_store=%d cache_size=%d, want wal/1/2/%d",
			journal, syncMode, tempStore, cacheSize, wantCacheSize)
	}

	overridePath := filepath.Join(t.TempDir(), "override.db")
	overrideDSN := overridePath + "?_pragma=journal_mode(DELETE)&_pragma=synchronous(FULL)&_pragma=temp_store(FILE)&_pragma=cache_size(-2000)"
	journal, syncMode, tempStore, cacheSize = readFileSQLitePragmas(t, overrideDSN)
	if !strings.EqualFold(journal, "delete") || syncMode != 2 || tempStore != 1 || cacheSize != -2000 {
		t.Fatalf("overrides = journal=%q sync=%d temp_store=%d cache_size=%d, want delete/2/1/-2000",
			journal, syncMode, tempStore, cacheSize)
	}

	qualifiedPath := filepath.Join(t.TempDir(), "qualified.db")
	_, syncMode, _, _ = readFileSQLitePragmas(t, qualifiedPath+"?_pragma=main.synchronous(FULL)")
	if syncMode != 2 {
		t.Fatalf("schema-qualified main.synchronous(FULL) resulted in synchronous=%d, want 2 (FULL)", syncMode)
	}

	for _, tc := range []struct {
		name  string
		query string
	}{
		{"pragma-delete", "?_pragma=journal_mode(DELETE)"},
		{"conflicting-journal-mode", "?_pragma=journal_mode(WAL)&_journal_mode=DELETE"},
		{"comment-prefixed-delete", "?_pragma=/**/journal_mode(DELETE)"},
	} {
		p := filepath.Join(t.TempDir(), tc.name+".db")
		journal, syncMode, _, _ = readFileSQLitePragmas(t, p+tc.query)
		if !strings.EqualFold(journal, "delete") || syncMode != 2 {
			t.Fatalf("%s (%s): got journal=%q sync=%d, want delete/2 (FULL)", tc.name, tc.query, journal, syncMode)
		}
	}
}

func seedRollbackDB(t *testing.T, path string) {
	t.Helper()
	db, err := sql.Open("sqlite3", path+"?_pragma=journal_mode(DELETE)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE t (id INTEGER PRIMARY KEY); INSERT INTO t VALUES (1);`); err != nil {
		t.Fatal(err)
	}
}

func assertReadOnlyQuery(t *testing.T, dsn string) {
	t.Helper()
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var v int
	if err := db.QueryRow(`SELECT id FROM t`).Scan(&v); err != nil || v != 1 {
		t.Fatalf("read-only query %q = (%d, %v), want (1, nil)", dsn, v, err)
	}
}

func TestReadOnlyFileBackedSQLiteOpensCleanly(t *testing.T) {
	if !includeCacheSizeDefault {
		t.Skip("read-only chmod check applies to native filesystem builds")
	}
	// Case 1: 0444 file (direct path and file://localhost URI).
	roFile := filepath.Join(t.TempDir(), "readonly.db")
	seedRollbackDB(t, roFile)
	if err := os.Chmod(roFile, 0o444); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(roFile, 0o644)
	assertReadOnlyQuery(t, roFile)
	assertReadOnlyQuery(t, "file://localhost"+filepath.ToSlash(roFile))

	// Case 2: 0644 file inside a 0555 directory (mode bits say writable, SQLite says SQLITE_READONLY_DIRECTORY).
	roDir := filepath.Join(t.TempDir(), "rodir")
	if err := os.Mkdir(roDir, 0o755); err != nil {
		t.Fatal(err)
	}
	inRODir := filepath.Join(roDir, "db.sqlite")
	seedRollbackDB(t, inRODir)
	if err := os.Chmod(roDir, 0o555); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(roDir, 0o755)
	assertReadOnlyQuery(t, inRODir)

	// Case 3: direct compatDriver.Open path handles both read-only fallback and writable files.
	cd := compatDriver{inner: openDriver()}
	conn, err := cd.Open(inRODir)
	if err != nil {
		t.Fatalf("compatDriver.Open on read-only dir failed: %v", err)
	}
	_ = conn.Close()
	wconn, err := cd.Open(filepath.Join(t.TempDir(), "writable.db"))
	if err != nil {
		t.Fatalf("compatDriver.Open on writable file failed: %v", err)
	}
	_ = wconn.Close()
}

type stubJournalRows struct {
	val  driver.Value
	err  error
	done bool
}

func (r *stubJournalRows) Columns() []string { return []string{"journal_mode"} }
func (r *stubJournalRows) Close() error      { return nil }
func (r *stubJournalRows) Next(dest []driver.Value) error {
	if r.err != nil {
		return r.err
	}
	if r.done {
		return io.EOF
	}
	r.done = true
	dest[0] = r.val
	return nil
}

type stubCompatConn struct {
	mode     driver.Value
	queryErr error
	nextErr  error
	execErr  error
	execs    int
	closed   bool
}

func (c *stubCompatConn) Prepare(string) (driver.Stmt, error) { return nil, driver.ErrSkip }
func (c *stubCompatConn) Close() error                        { c.closed = true; return nil }
func (c *stubCompatConn) Begin() (driver.Tx, error)           { return nil, driver.ErrSkip }
func (c *stubCompatConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	if c.queryErr != nil {
		return nil, c.queryErr
	}
	return &stubJournalRows{val: c.mode, err: c.nextErr}, nil
}
func (c *stubCompatConn) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	c.execs++
	return nil, c.execErr
}

type bareCompatConn struct{ driver.Conn }

func TestNormalSyncRequiresActiveWAL(t *testing.T) {
	ctx := t.Context()
	// Failed WAL switch: SQLite stayed in rollback mode -> synchronous=NORMAL must NOT run.
	rb := &stubCompatConn{mode: []byte("delete")}
	if _, err := finishConn(ctx, rb, true); err != nil || rb.execs != 0 {
		t.Fatalf("rollback mode: err=%v execs=%d, want nil/0", err, rb.execs)
	}
	// Active WAL -> synchronous=NORMAL runs once.
	wal := &stubCompatConn{mode: []byte("wal")}
	if _, err := finishConn(ctx, wal, true); err != nil || wal.execs != 1 {
		t.Fatalf("wal mode: err=%v execs=%d, want nil/1", err, wal.execs)
	}
	// Empty PRAGMA rows and non-QueryerContext conns leave synchronous untouched.
	eofConn := &stubCompatConn{nextErr: io.EOF}
	if _, err := finishConn(ctx, eofConn, true); err != nil || eofConn.execs != 0 {
		t.Fatalf("eof rows: err=%v execs=%d, want nil/0", err, eofConn.execs)
	}
	if _, err := finishConn(ctx, bareCompatConn{}, true); err != nil {
		t.Fatalf("bare conn: %v", err)
	}
	// Query/Next/Exec errors close the connection and propagate.
	boom := errors.New("boom")
	for _, c := range []*stubCompatConn{
		{queryErr: boom},
		{nextErr: boom},
		{mode: "wal", execErr: boom},
	} {
		if _, err := finishConn(ctx, c, true); !errors.Is(err, boom) || !c.closed {
			t.Fatalf("error case: err=%v closed=%v, want boom/true", err, c.closed)
		}
	}
	// SQL comment edge cases in stripLeadingSQLComments.
	if got := stripLeadingSQLComments("-- note\njournal_mode(DELETE)"); got != "journal_mode(DELETE)" {
		t.Fatalf("line comment strip = %q", got)
	}
	if got := stripLeadingSQLComments("-- trailing"); got != "" {
		t.Fatalf("unterminated line comment strip = %q", got)
	}
	if got := stripLeadingSQLComments("/* unclosed"); got != "/* unclosed" {
		t.Fatalf("unclosed block comment strip = %q", got)
	}
}

func BenchmarkSQLiteFileWriteRead(b *testing.B) {
	path := filepath.Join(b.TempDir(), "bench.db")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		b.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE items (id INTEGER PRIMARY KEY AUTOINCREMENT, body TEXT NOT NULL)`); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := range b.N {
		if _, err := db.Exec(`INSERT INTO items (body) VALUES (?)`, "payload"); err != nil {
			b.Fatal(err)
		}
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM items WHERE id = ?`, i+1).Scan(&n); err != nil {
			b.Fatal(err)
		}
	}
}
