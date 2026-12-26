package queue

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/pgtest"
)

// A schema-qualified queue whose scheduler tables an earlier release named
// by cutting the whole schema.table+suffix string keeps using them after the
// upgrade, so its schedules still fire from the same rows.
func TestPG_SchedulerKeepsLegacySchemaQualifiedTables(t *testing.T) {
	db := pgtest.DB(t)
	schema := fmt.Sprintf("lgy%d", time.Now().UnixNano()%1_000_000_000)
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
	old.schedulerLegacy = true // the names an earlier release created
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
	if !upgraded.schedulerLegacy {
		t.Fatal("upgraded queue ignored the scheduler tables it already had")
	}
	if err := sched.RunOnce(context.Background(), base.Add(time.Minute+time.Microsecond)); err != nil {
		t.Fatalf("run: %v", err)
	}
	if jobs := pendingJobs(t, upgraded); len(jobs) != 1 {
		t.Fatalf("pending jobs = %d, want the schedule registered before the upgrade to fire once", len(jobs))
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
