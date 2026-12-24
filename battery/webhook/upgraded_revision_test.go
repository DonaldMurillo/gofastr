package webhook

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/pgtest"
)

// A subscriber stored before the revision column existed is guarded like
// any other: a write of a copy read before a rotation is ErrConflict and
// the rotated secret stays, whichever release added the column and
// whether the row was there first or an old replica wrote it later.
func TestUpgradedSubscriberRefusesStaleWrite(t *testing.T) {
	stores := []struct {
		name, timestamp string
		db              func(*testing.T) *sql.DB
	}{
		{"sqlite", "DATETIME", scopeTestDB},
		{"postgres", "TIMESTAMPTZ", func(t *testing.T) *sql.DB { return pgtest.DB(t) }},
	}
	table := func(ts string) string {
		return `CREATE TABLE webhook_subscribers (id TEXT PRIMARY KEY, url TEXT NOT NULL, secret TEXT NOT NULL,
			events TEXT NOT NULL, active INTEGER NOT NULL, created ` + ts + ` NOT NULL)`
	}
	const row = `INSERT INTO webhook_subscribers (id, url, secret, events, active, created)
		VALUES ('old', 'https://example.com/h', 'old', '["*"]', 1, '2026-01-01 00:00:00')`
	const zeroDefaultRow = "written by an old replica to a zero default"
	const zeroDefault = `ALTER TABLE webhook_subscribers ADD COLUMN revision INTEGER NOT NULL DEFAULT 0`
	for _, st := range stores {
		for _, tc := range []struct {
			name          string
			before, after []string
		}{
			{"never upgraded", []string{table(st.timestamp), row}, nil},
			{"column added at zero", []string{table(st.timestamp), row, zeroDefault}, nil},
			{"written by an old replica", []string{table(st.timestamp)}, []string{row}},
			{zeroDefaultRow, []string{table(st.timestamp), zeroDefault}, []string{row}},
		} {
			t.Run(st.name+"/"+tc.name, func(t *testing.T) {
				db := st.db(t)
				execAll(t, db, tc.before)
				s := openPlaintext(t, db)
				execAll(t, db, tc.after)
				if st.name == "sqlite" && tc.name == zeroDefaultRow {
					s = openPlaintext(t, db) // SQLite cannot change a column's default: the next open moves the row.
				}
				checkStaleWriteKeepsRotation(t, s, "old")
			})
		}
	}
}

func openPlaintext(t *testing.T, db *sql.DB) *SQLStore {
	t.Helper()
	s, err := NewSQLStore(db, WithSQLAllowPlaintext())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func execAll(t *testing.T, db *sql.DB, stmts []string) {
	t.Helper()
	for _, q := range stmts {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

func checkStaleWriteKeepsRotation(t *testing.T, s Store, id string) {
	t.Helper()
	ctx := context.Background()
	m := New(s, Options{})
	stale, err := s.GetSubscriber(ctx, id)
	if err != nil || stale == nil {
		t.Fatalf("read = %+v, %v", stale, err)
	}
	if _, err := m.RotateSecret(ctx, id, "rotated", 0); err != nil {
		t.Fatal(err)
	}
	stale.Events = []string{"order.paid"}
	if _, err := m.Subscribe(ctx, *stale); !errors.Is(err, ErrConflict) {
		t.Errorf("Subscribe of a copy read before the rotation (revision %d) = %v, want ErrConflict", stale.Revision, err)
	}
	if got, err := s.GetSubscriber(ctx, id); err != nil || got.Secret != "rotated" {
		t.Errorf("after the stale write the secret is %q, %v; want the rotated one", got.Secret, err)
	}
}
