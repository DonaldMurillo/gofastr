package queue

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
)

// A schema-qualified queue whose scheduler tables an earlier release named
// by cutting the whole schema.table+suffix string keeps using them after the
// upgrade, so its schedules still fire from the same rows.
func TestPG_SchedulerKeepsLegacySchemaQualifiedTables(t *testing.T) {
	t.Run("old name kept the schema", func(t *testing.T) { assertSchedulerKeepsLegacyTables(t, "lgy%09d") })
	// 40 bytes of schema push the old cut to a hash fallback with no dot in it,
	// so the old release created its tables through the search path.
	t.Run("old name lost the schema", func(t *testing.T) { assertSchedulerKeepsLegacyTables(t, "lgy%037d") })
}

func assertSchedulerKeepsLegacyTables(t *testing.T, schemaFormat string) {
	t.Helper()
	db := pgtest.DB(t)
	schema := fmt.Sprintf(schemaFormat, time.Now().UnixNano()%1_000_000_000)
	if _, err := db.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = db.Exec("DROP SCHEMA " + schema + " CASCADE") })
	table := schema + "." + strings.Repeat("q", 45)
	cfg := DurableSchedulerConfig{OwnerID: "legacy", LeaseDuration: time.Minute}

	old, err := NewDBQueue(db, WithTable(table))
	if err != nil {
		t.Fatal(err)
	}
	if old.legacySchedulerName("_scheduler_schedules") == old.schedulerName("_scheduler_schedules") {
		t.Fatal("fixture does not reach a renamed scheduler table")
	}
	old.schedulerLegacy = allLegacySchedulerNames() // the names an earlier release created
	oldSched, err := NewDurableScheduler(old, cfg)
	if err != nil {
		t.Fatalf("old scheduler: %v", err)
	}
	base := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	if err := oldSched.Every("digest", time.Minute).Job("digest", nil).RegisterAt(base); err != nil {
		t.Fatalf("register: %v", err)
	}

	upgraded, err := NewDBQueue(db, WithTable(table))
	if err != nil {
		t.Fatal(err)
	}
	sched, err := NewDurableScheduler(upgraded, cfg)
	if err != nil {
		t.Fatalf("upgraded scheduler: %v", err)
	}
	if !upgraded.schedulerLegacy["_scheduler_schedules"] {
		t.Fatal("upgraded queue ignored the scheduler tables it already had")
	}
	if err := sched.RunOnce(context.Background(), base.Add(time.Minute+time.Microsecond)); err != nil {
		t.Fatalf("run: %v", err)
	}
	if jobs := pendingJobs(t, upgraded); len(jobs) != 1 {
		t.Fatalf("pending jobs = %d, want the schedule registered before the upgrade to fire once", len(jobs))
	}
}

func allLegacySchedulerNames() map[string]bool {
	m := map[string]bool{}
	for _, s := range schedulerSuffixes {
		m[s] = true
	}
	return m
}

// A schema-qualified queue short enough that its scheduler tables keep their
// names, but whose longer occurrence index names an earlier release cut from
// the whole schema.table+suffix string, keeps those indexes after the upgrade
// instead of building a second pair on the occurrence table.
func TestPG_SchedulerKeepsLegacyIndexNamesWhenTablesMatch(t *testing.T) {
	t.Run("old name kept the schema", func(t *testing.T) { assertSchedulerCopiesNoIndex(t, "lgy%09d") })
	t.Run("old name lost the schema", func(t *testing.T) { assertSchedulerCopiesNoIndex(t, "lgy%017d") })
}

func assertSchedulerCopiesNoIndex(t *testing.T, schemaFormat string) {
	t.Helper()
	db := pgtest.DB(t)
	schema := fmt.Sprintf(schemaFormat, time.Now().UnixNano()%1_000_000_000)
	if _, err := db.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = db.Exec("DROP SCHEMA " + schema + " CASCADE") })
	table := schema + ".jobs" + strings.Repeat("j", 16)
	cfg := DurableSchedulerConfig{OwnerID: "legacy", LeaseDuration: time.Minute}

	old, err := NewDBQueue(db, WithTable(table))
	if err != nil {
		t.Fatal(err)
	}
	if old.legacySchedulerName("_scheduler_occurrences") != old.schedulerName("_scheduler_occurrences") ||
		old.legacySchedulerName("_scheduler_occurrences_schedule_job_idx") == old.schedulerName("_scheduler_occurrences_schedule_job_idx") {
		t.Fatal("fixture must keep the occurrence table name and rename its index")
	}
	old.schedulerLegacy = allLegacySchedulerNames()
	if _, err := NewDurableScheduler(old, cfg); err != nil {
		t.Fatalf("old scheduler: %v", err)
	}
	occurrences := strings.TrimPrefix(old.schedulerName("_scheduler_occurrences"), schema+".")
	count := func() int {
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM pg_indexes WHERE schemaname = $1 AND tablename = $2`, schema, occurrences).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := count()

	upgraded, err := NewDBQueue(db, WithTable(table))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewDurableScheduler(upgraded, cfg); err != nil {
		t.Fatalf("upgraded scheduler: %v", err)
	}
	if after := count(); after != before {
		t.Fatalf("occurrence table indexes went from %d to %d after the upgrade, want no copies", before, after)
	}
}

// A schema-qualified queue whose indexes an earlier release named from the
// whole schema.table+suffix string keeps them after the upgrade instead of
// building a second copy of each.
func TestPG_QueueKeepsLegacySchemaQualifiedIndexes(t *testing.T) {
	db := pgtest.DB(t)
	schema := fmt.Sprintf("lgy%09d", time.Now().UnixNano()%1_000_000_000)
	if _, err := db.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = db.Exec("DROP SCHEMA " + schema + " CASCADE") })
	base := strings.Repeat("q", 45)
	table := schema + "." + base
	old, err := NewDBQueue(db, WithTable(table))
	if err != nil {
		t.Fatal(err)
	}
	countIndexes := func() int {
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM pg_indexes WHERE schemaname = $1 AND tablename = $2`, schema, base).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := countIndexes()
	for _, suffix := range []string{"_dequeue_idx", "_lane_idx", "_sequence_idx", "_unique_idx", "_sequence_claim_idx"} {
		cur, legacy := query.QuoteIndexName(old.indexName(suffix)), query.QuoteIndexName(legacyIndexName(table, suffix))
		if cur == legacy {
			t.Fatalf("fixture does not reach a renamed index for %s", suffix)
		}
		if _, err := db.Exec(fmt.Sprintf("ALTER INDEX %s.%s RENAME TO %s", query.QuoteFolded(schema), cur, legacy)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := NewDBQueue(db, WithTable(table)); err != nil {
		t.Fatal(err)
	}
	if after := countIndexes(); after != before {
		t.Fatalf("indexes on the queue table went from %d to %d after the upgrade, want no copies", before, after)
	}
}

// A queue with no schema, or one whose names fit, has one naming, so the
// legacy probe never applies.
func TestLegacySchedulerNameMatchesWhenUnqualified(t *testing.T) {
	for _, table := range []string{strings.Repeat("q", 45), strings.Repeat("q", 63), "s.short"} {
		q := &DBQueue{table: table, dialect: dialectPostgres}
		for _, suffix := range schedulerSuffixes {
			if got, legacy := q.schedulerName(suffix), q.legacySchedulerName(suffix); got != legacy {
				t.Errorf("table %q suffix %s: schedulerName %q != legacy %q", table, suffix, got, legacy)
			}
		}
	}
}
