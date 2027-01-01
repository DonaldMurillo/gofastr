package outbox

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/core/backoff"
	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

const legacySpaceLayout = "2006-01-02 15:04:05.999999999-07:00"

var outboxDialects = []struct {
	name string
	open func(*testing.T, ...Option) (*sql.DB, *Outbox)
}{
	{"sqlite", openOutbox},
	{"postgres", pgOutbox},
}

func pgOutbox(t *testing.T, opts ...Option) (*sql.DB, *Outbox) {
	t.Helper()
	db := pgtest.DB(t)
	o, err := New(db, append([]Option{WithHandlerGrace(0)}, opts...)...)
	if err != nil {
		t.Fatalf("new outbox: %v", err)
	}
	if o.dialect != dialectPostgres {
		t.Fatalf("dialect = %v, want postgres", o.dialect)
	}
	return db, o
}

func appendCommittedData(t *testing.T, db *sql.DB, o *Outbox, typ string, data any) string {
	t.Helper()
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	id, err := o.Append(ctx, tx, typ, data)
	if err != nil {
		_ = tx.Rollback()
		t.Fatalf("append: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}
	return id
}

func appendCommitted(t *testing.T, db *sql.DB, o *Outbox, typ string) string {
	t.Helper()
	if !o.hasConsumers() {
		o.Consume("c", typ, noopHandler)
	}
	return appendCommittedData(t, db, o, typ, map[string]any{"k": 1})
}

func TestNew_TransientDialectProbeFailsClosed(t *testing.T) {
	sqltest.AssertTransientDialectProbeFailsClosed(t, func(_ context.Context, db *sql.DB) error {
		_, err := New(db)
		return err
	})
}

func TestSQLiteQualifiedTableBuilds(t *testing.T) {
	db := sqltest.OpenMemory(t)
	if _, err := New(db, WithTable("main.events")); err != nil {
		t.Fatalf("New with schema-qualified table: %v", err)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND sql IS NOT NULL AND tbl_name IN ('events', 'events_delivery')`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("serving indexes = %d, want 2", n)
	}
}

func TestSQLiteTypedEventRelay(t *testing.T) {
	db := sqltest.OpenMemory(t)
	o, err := New(db, WithHandlerGrace(0), WithPollInterval(time.Millisecond))
	if err != nil {
		t.Fatalf("new outbox: %v", err)
	}
	got := make(chan event.Event, 1)
	o.Consume("billing-projection", "invoice.paid", func(_ context.Context, e event.Event) error {
		got <- e
		return nil
	})
	id := appendCommittedData(t, db, o, "invoice.paid", map[string]any{"invoice_id": "inv-42", "amount": 1250})
	stop := o.StartRelay(context.Background())
	defer stop()

	select {
	case delivered := <-got:
		data, ok := delivered.Data.(map[string]any)
		if delivered.ID != id || delivered.Type != "invoice.paid" || !ok || data["invoice_id"] != "inv-42" {
			t.Fatalf("delivered = %+v, want id=%q type=invoice.paid invoice_id=inv-42", delivered, id)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for SQLite relay delivery")
	}
	waitForParent(t, o, id, "dispatched")
	if d := findDelivery(t, mustDeliveries(t, o, id), "billing-projection"); d.Status != "dispatched" {
		t.Fatalf("delivery status = %q, want dispatched", d.Status)
	}
}

func assertPGTablesExist(t *testing.T, db *sql.DB, tables ...string) {
	t.Helper()
	for _, want := range tables {
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM information_schema.tables WHERE table_schema = current_schema() AND table_name = $1`, want).Scan(&n); err != nil {
			t.Fatalf("query information_schema: %v", err)
		}
		if n != 1 {
			t.Errorf("table %q: count=%d, want 1", want, n)
		}
	}
}

func TestPostgres_DeliveryTableCreated(t *testing.T) {
	db, _ := pgOutbox(t)
	assertPGTablesExist(t, db, "event_outbox", "event_outbox_delivery")
}

func TestPostgres_LongDeliveryTableHasClaimIndex(t *testing.T) {
	resolved := strings.Repeat("e", query.MaxIdentBytes-1)
	db, o := pgOutbox(t, WithTable(resolved))
	if len(o.deliveryTable) != query.MaxIdentBytes {
		t.Fatalf("delivery name = %q, want %d bytes", o.deliveryTable, query.MaxIdentBytes)
	}
	want := query.FitIdent(o.deliveryTable + "_claim_idx")
	var def string
	if err := db.QueryRow(`SELECT indexdef FROM pg_indexes WHERE schemaname = current_schema() AND tablename = $1 AND indexname = $2`,
		o.deliveryTable, want).Scan(&def); err != nil {
		t.Fatalf("claim index %q on %q: %v", want, o.deliveryTable, err)
	}
	if !strings.HasSuffix(def, "(status, next_attempt_at)") {
		t.Errorf("claim index = %q, want status and next_attempt_at", def)
	}
}

func TestPostgres_MixedCaseTable(t *testing.T) {
	db, o := pgOutbox(t, WithTable("Events"), WithPollInterval(5*time.Millisecond))
	assertPGTablesExist(t, db, "events", "events_delivery")
	got := make(chan event.Event, 1)
	o.Consume("logger", "order.placed", func(_ context.Context, e event.Event) error {
		got <- e
		return nil
	})
	id := appendCommittedData(t, db, o, "order.placed", map[string]any{"total": 7})
	stop := o.StartRelay(context.Background())
	defer stop()
	select {
	case e := <-got:
		if e.ID != id {
			t.Fatalf("event id = %s, want %s", e.ID, id)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for delivery from Events outbox")
	}
	waitForParent(t, o, id, "dispatched")
}

func TestPostgres_CaseKeptTableRefused(t *testing.T) {
	for _, older := range []string{"Events", "Events_delivery"} {
		t.Run(older, func(t *testing.T) {
			db := pgtest.DB(t)
			if _, err := db.Exec(`CREATE TABLE "` + older + `" (id TEXT PRIMARY KEY)`); err != nil {
				t.Fatalf("create older table: %v", err)
			}
			_, err := New(db, WithTable("Events"), WithoutEnsureTable())
			want := `ALTER TABLE "` + older + `" RENAME TO "` + strings.ToLower(older) + `"`
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("New over %q: err = %v, want %s", older, err, want)
			}
		})
	}
}

func TestPostgres_DeliversAndDispatches(t *testing.T) {
	db, o := pgOutbox(t, WithPollInterval(5*time.Millisecond))
	got := make(chan event.Event, 1)
	o.Consume("logger", "order.placed", func(_ context.Context, e event.Event) error {
		got <- e
		return nil
	})
	id := appendCommittedData(t, db, o, "order.placed", map[string]any{"total": 7})
	stop := o.StartRelay(context.Background())
	defer stop()
	select {
	case e := <-got:
		if e.ID != id || e.Type != "order.placed" {
			t.Fatalf("event = %+v, want id=%s type=order.placed", e, id)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for postgres delivery")
	}
	waitForParent(t, o, id, "dispatched")
	if d := findDelivery(t, mustDeliveries(t, o, id), "logger"); d.Status != "dispatched" {
		t.Errorf("delivery = %q, want dispatched", d.Status)
	}
}

func TestPostgres_SiblingIsolation(t *testing.T) {
	db, o := pgOutbox(t, WithMaxAttempts(1000), WithPollInterval(5*time.Millisecond))
	o.backoffBase, o.backoffMax = 200*time.Millisecond, 500*time.Millisecond
	o.Consume("a", "t", func(context.Context, event.Event) error { return errors.New("nope") })
	o.Consume("b", "t", noopHandler)
	id := appendCommittedData(t, db, o, "t", nil)
	stop := o.StartRelay(context.Background())
	defer stop()

	waitForDelivery(t, o, id, "b", "dispatched")
	if da := findDelivery(t, mustDeliveries(t, o, id), "a"); da.Status != "pending" {
		t.Errorf("delivery a = %q, want pending", da.Status)
	}
	if r := findRow(t, mustList(t, o, "", 50), id); r.Status != "pending" {
		t.Errorf("parent = %q, want pending", r.Status)
	}
}

func TestPostgres_PoisonDeadLetters(t *testing.T) {
	db, o := pgOutbox(t, WithMaxAttempts(2), WithPollInterval(5*time.Millisecond))
	o.backoffBase, o.backoffMax = time.Millisecond, 5*time.Millisecond
	var calls atomic.Int32
	o.Consume("poison", "t", func(context.Context, event.Event) error {
		calls.Add(1)
		panic("boom")
	})
	o.Consume("ok", "t", noopHandler)
	id := appendCommittedData(t, db, o, "t", nil)
	stop := o.StartRelay(context.Background())
	defer stop()

	waitForDelivery(t, o, id, "poison", "dead")
	waitForDelivery(t, o, id, "ok", "dispatched")
	waitForParent(t, o, id, "dispatched")
}

func TestPostgres_ClaimDeliveryExclusivity(t *testing.T) {
	db, o := pgOutbox(t)
	ctx := context.Background()
	appendCommitted(t, db, o, "t")
	if _, err := o.expandDeliveries(ctx); err != nil {
		t.Fatalf("expand: %v", err)
	}
	claimOne(t, o, "claim1")
	if b2, err := o.claimDeliveries(ctx); err != nil || len(b2) != 0 {
		t.Fatalf("claim2: err=%v n=%d, want 0", err, len(b2))
	}
}

func TestPostgres_ClaimDeliveryLeaseExpiry(t *testing.T) {
	db, o := pgOutbox(t)
	ctx := context.Background()
	appendCommitted(t, db, o, "t")
	if _, err := o.expandDeliveries(ctx); err != nil {
		t.Fatalf("expand: %v", err)
	}
	b1 := claimOne(t, o, "claim1")
	if _, err := db.Exec(`UPDATE event_outbox_delivery SET claimed_until=$1 WHERE row_id=$2 AND consumer=$3`,
		time.Now().UTC().Add(-10*time.Minute), b1.RowID, b1.Consumer); err != nil {
		t.Fatalf("expire lease: %v", err)
	}
	claimOne(t, o, "claim2")
}

func TestPostgres_RetentionKeepsDeadLetterParent(t *testing.T) {
	db, o := pgOutbox(t, WithRetention(time.Hour))
	ctx := context.Background()
	past := o.now().UTC().Add(-2 * time.Hour)
	seedAged := func(status string, attempts int, lastErr string) string {
		id := appendCommittedData(t, db, o, "t", nil)
		if _, err := db.Exec(`UPDATE event_outbox SET status='dispatched', created_at=$1 WHERE id=$2`, past, id); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO event_outbox_delivery (row_id, consumer, status, attempts, last_error, created_at) VALUES ($1,'svc',$2,$3,$4,$5)`,
			id, status, attempts, lastErr, past); err != nil {
			t.Fatal(err)
		}
		return id
	}
	deadID := seedAged("dead", o.maxAttempts, "boom")
	doneID := seedAged("dispatched", 0, "")
	if err := o.purgeExpired(ctx); err != nil {
		t.Fatalf("purge: %v", err)
	}
	rows := mustList(t, o, "", 0)
	if findRowMaybe(rows, deadID) == nil || findRowMaybe(rows, doneID) != nil {
		t.Fatalf("retention purge wrong: deadFound=%v doneFound=%v", findRowMaybe(rows, deadID) != nil, findRowMaybe(rows, doneID) != nil)
	}
	if d := findDelivery(t, mustDeliveries(t, o, deadID), "svc"); d.Status != "dead" || d.LastError != "boom" || d.Attempts != o.maxAttempts {
		t.Errorf("dead delivery after purge = %+v", d)
	}
}

func querySchemaTables(t *testing.T, db *sql.DB, dialect string) []string {
	t.Helper()
	stmt := "SELECT name FROM sqlite_schema WHERE type = 'table' ORDER BY name"
	if dialect == "postgres" {
		stmt = "SELECT table_name FROM information_schema.tables WHERE table_schema = current_schema() ORDER BY table_name"
	}
	rows, err := db.Query(stmt)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return names
}

func checkLongOutboxTableDialect(t *testing.T, name string, open func(*testing.T, ...Option) (*sql.DB, *Outbox), prefix string, want []string) {
	db, first := open(t, WithTable(prefix+"x"))
	second, err := New(db, WithTable(prefix+"y"))
	if err != nil {
		t.Fatal(err)
	}
	if names := querySchemaTables(t, db, name); !slices.Equal(names, want) {
		t.Errorf("tables = %v, want %v", names, want)
	}
	for _, o := range []*Outbox{first, second} {
		id := appendCommitted(t, db, o, "event")
		if _, err := o.expandDeliveries(t.Context()); err != nil {
			t.Errorf("expand: %v", err)
		} else if ds := mustDeliveries(t, o, id); len(ds) != 1 || ds[0].Consumer != "c" {
			t.Errorf("delivery: %+v, want one delivery for c", ds)
		}
	}
	if _, err := New(db, WithTable(prefix+"zz"), WithoutEnsureTable()); err == nil {
		t.Error("New accepted a 64-byte table name")
	}
}

func TestLongOutboxTableParity(t *testing.T) {
	prefix := strings.Repeat("a", 62)
	want := []string{prefix + "x", prefix + "y", query.FitIdent(prefix + "x_delivery"), query.FitIdent(prefix + "y_delivery")}
	slices.Sort(want)
	for _, d := range outboxDialects {
		t.Run(d.name, func(t *testing.T) { checkLongOutboxTableDialect(t, d.name, d.open, prefix, want) })
	}
}

func seedBatchDeliveries(t *testing.T, db *sql.DB, o *Outbox, id string, count int) {
	t.Helper()
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for i := range count {
		if _, err := tx.ExecContext(t.Context(), `INSERT INTO event_outbox_delivery (row_id, consumer, created_at) VALUES ($1, $2, $3)`,
			id, fmt.Sprintf("consumer-%d", i), o.now().UTC()); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func checkLargeDeliveryClaimDialect(t *testing.T, open func(*testing.T, ...Option) (*sql.DB, *Outbox)) {
	const batch = 1200
	db, o := open(t, WithBatchSize(batch))
	id := appendCommitted(t, db, o, "event")
	seedBatchDeliveries(t, db, o, id, batch+1)
	for _, want := range []int{batch, 1, 0} {
		got, err := o.claimDeliveries(t.Context())
		if err != nil || len(got) != want {
			t.Fatalf("claim: got %d, %v; want %d", len(got), err, want)
		}
		for _, d := range got {
			if d.Attempts != 1 {
				t.Errorf("claim %q: attempts = %d, want 1", d.Consumer, d.Attempts)
			}
		}
	}
	var leased int
	if err := db.QueryRow(`SELECT count(*) FROM event_outbox_delivery WHERE attempts = 1 AND claimed_until IS NOT NULL`).Scan(&leased); err != nil || leased != batch+1 {
		t.Fatalf("persisted leases: got %d, %v; want %d", leased, err, batch+1)
	}
}

func TestLargeDeliveryClaimParity(t *testing.T) {
	for _, d := range outboxDialects {
		t.Run(d.name, func(t *testing.T) { checkLargeDeliveryClaimDialect(t, d.open) })
	}
}

func TestWideDeliveryAttemptBudgetParity(t *testing.T) {
	if strconv.IntSize < 64 {
		t.Skip("requires a 64-bit int")
	}
	wide := int64(1) << 31
	wideBudget := int(wide)
	for _, dialect := range outboxDialects {
		t.Run(dialect.name, func(t *testing.T) {
			db, o := dialect.open(t, WithMaxAttempts(wideBudget))
			now := time.Now().UTC()
			o.now = func() time.Time { return now }
			id := appendCommitted(t, db, o, "event")
			if _, err := o.expandDeliveries(t.Context()); err != nil {
				t.Fatal(err)
			}
			for _, want := range []int{1, 2} {
				d := claimOne(t, o, fmt.Sprintf("claim %d", want))
				if d.RowID != id || d.Attempts != want {
					t.Errorf("claim %d: got row %q attempts %d, want %q/%d", want, d.RowID, d.Attempts, id, want)
				}
				now = now.Add(o.lease + time.Second)
			}
		})
	}
}

func legacyLeaseOutbox(t *testing.T, claimedUntil time.Time) (*Outbox, chan struct{}) {
	t.Helper()
	db := sqltest.OpenMemory(t)
	o, err := New(db, WithHandlerGrace(0), WithPollInterval(5*time.Millisecond))
	if err != nil {
		t.Fatalf("new outbox: %v", err)
	}
	created := time.Now().UTC().Add(-time.Minute).Format(legacySpaceLayout)
	if _, err := db.Exec(`INSERT INTO event_outbox (id, type, payload, status, attempts, created_at) VALUES ('row1', 'evt', '{}', 'pending', 0, $1)`, created); err != nil {
		t.Fatalf("insert legacy event: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO event_outbox_delivery (row_id, consumer, status, attempts, created_at, claimed_until) VALUES ('row1', 'legacy-consumer', 'pending', 0, $1, $2)`,
		created, claimedUntil.UTC().Format(legacySpaceLayout)); err != nil {
		t.Fatalf("insert legacy delivery: %v", err)
	}
	called := make(chan struct{}, 1)
	o.Consume("legacy-consumer", "evt", func(context.Context, event.Event) error {
		called <- struct{}{}
		return nil
	})
	return o, called
}

func TestLegacyActiveLeaseNotReclaimed(t *testing.T) {
	o, called := legacyLeaseOutbox(t, time.Now().UTC().Add(time.Hour))
	stop := o.StartRelay(t.Context())
	defer stop()
	select {
	case <-called:
		t.Fatal("handler called while a future lease is active")
	case <-time.After(500 * time.Millisecond):
	}
}

func TestLegacyExpiredLeaseDelivers(t *testing.T) {
	o, called := legacyLeaseOutbox(t, time.Now().UTC().Add(-time.Hour))
	stop := o.StartRelay(t.Context())
	defer stop()
	select {
	case <-called:
	case <-time.After(5 * time.Second):
		t.Fatal("expired legacy lease was never redelivered")
	}
}

func TestNormalizeReadsStoredTextNotDriverParsedTime(t *testing.T) {
	db, o := openOutbox(t, WithPollInterval(time.Millisecond))
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `INSERT INTO event_outbox (id, type, payload, status, attempts, created_at) VALUES ('p1', 'evt', '{}', 'pending', 0, $1)`, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	var raw any
	if err := db.QueryRowContext(ctx, o.parentTimeSelect()+` WHERE id='p1'`).Scan(new(string), &raw, new(any), new(any), new(any)); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw.(string); !ok {
		t.Fatalf("normalizer reads created_at as %T, want string", raw)
	}
}

func TestNormalizeIsIdempotentOnModernc(t *testing.T) {
	db, o := openOutbox(t, WithPollInterval(time.Millisecond))
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `INSERT INTO event_outbox (id, type, payload, status, attempts, created_at) VALUES ('p1', 'evt', '{}', 'pending', 0, $1)`, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if err := o.normalizeLegacyTimestamps(ctx); err != nil {
		t.Fatalf("first normalize: %v", err)
	}
	var after1, after2 string
	if err := db.QueryRowContext(ctx, `SELECT CAST(created_at AS TEXT) FROM event_outbox WHERE id='p1'`).Scan(&after1); err != nil {
		t.Fatal(err)
	}
	if err := o.normalizeLegacyTimestamps(ctx); err != nil {
		t.Fatalf("second normalize: %v", err)
	}
	if err := db.QueryRowContext(ctx, `SELECT CAST(created_at AS TEXT) FROM event_outbox WHERE id='p1'`).Scan(&after2); err != nil {
		t.Fatal(err)
	}
	if after1 != after2 {
		t.Fatalf("normalization is not idempotent: %q then %q", after1, after2)
	}
}

func TestNormalizeKeepsDeliveryClaimedMeanwhile(t *testing.T) {
	db := sqltest.OpenMemory(t)
	o, err := New(db, WithHandlerGrace(0))
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	layout := o.probeBindLayout(ctx)
	other := time.RFC3339Nano
	if layout == other {
		other = legacySpaceLayout
	}
	stale := time.Now().Add(-time.Hour).UTC()
	if _, err := db.Exec(`INSERT INTO event_outbox_delivery (row_id, consumer, status, attempts, created_at, claimed_until) VALUES ('row1', 'c1', 'pending', 0, $1, $1)`, stale.Format(other)); err != nil {
		t.Fatal(err)
	}
	var read string
	if err := db.QueryRow(`SELECT CAST(claimed_until AS TEXT) FROM event_outbox_delivery`).Scan(&read); err != nil {
		t.Fatal(err)
	}
	fixes, err := query.SQLiteTimeFixes(layout, []query.StoredTime{{Col: "created_at", Raw: read}, {Col: "claimed_until", Raw: read}})
	if err != nil || len(fixes) != 2 {
		t.Fatalf("fixes = %v (%v), want 2", fixes, err)
	}
	fresh := time.Now().Add(time.Minute).UTC().Truncate(time.Microsecond)
	if _, err := db.Exec(`UPDATE event_outbox_delivery SET claimed_until=$1`, fresh); err != nil {
		t.Fatal(err)
	}
	if err := o.applyTimeFixes(ctx, o.qd(), []string{"row_id", "consumer"}, []any{"row1", "c1"}, fixes); err != nil {
		t.Fatal(err)
	}
	var claimed any
	var created string
	if err := db.QueryRow(`SELECT claimed_until, CAST(created_at AS TEXT) FROM event_outbox_delivery`).Scan(&claimed, &created); err != nil {
		t.Fatal(err)
	}
	if got, err := query.ParseDBTime(claimed); err != nil || !got.Equal(fresh) {
		t.Fatalf("claimed_until = %v (%v), want fresh lease %v", got, err, fresh)
	}
	if want := stale.Format(layout); created != want {
		t.Fatalf("created_at = %q, want %q", created, want)
	}
}

func assertCanonicalTime(t *testing.T, label, val string) {
	t.Helper()
	if strings.Contains(val, " ") {
		t.Fatalf("%s still legacy %q", label, val)
	}
	if _, err := time.Parse(time.RFC3339Nano, val); err != nil {
		t.Fatalf("%s %q is not RFC3339Nano: %v", label, val, err)
	}
}

func TestNormalize_RewritesLegacyParentAndDelivery(t *testing.T) {
	db, o := openOutbox(t, WithPollInterval(time.Millisecond))
	ctx := context.Background()
	futureLegacy := time.Now().UTC().Add(time.Hour).Format(legacySpaceLayout)
	pastLegacy := time.Now().UTC().Add(-time.Hour).Format(legacySpaceLayout)
	if _, err := db.ExecContext(ctx, `INSERT INTO event_outbox (id, type, payload, status, attempts, created_at) VALUES ('p1', 'evt', '{}', 'pending', 0, $1)`, pastLegacy); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO event_outbox_delivery (row_id, consumer, status, attempts, created_at, claimed_until) VALUES ('p1', 'c', 'pending', 0, $1, $2)`, pastLegacy, futureLegacy); err != nil {
		t.Fatal(err)
	}
	if err := o.normalizeLegacyTimestamps(ctx); err != nil {
		t.Fatalf("normalize: %v", err)
	}
	var parentCreated, claimed string
	if err := db.QueryRowContext(ctx, `SELECT created_at FROM event_outbox WHERE id='p1'`).Scan(&parentCreated); err != nil {
		t.Fatal(err)
	}
	assertCanonicalTime(t, "parent created_at", parentCreated)
	if err := db.QueryRowContext(ctx, `SELECT claimed_until FROM event_outbox_delivery WHERE row_id='p1' AND consumer='c'`).Scan(&claimed); err != nil {
		t.Fatal(err)
	}
	assertCanonicalTime(t, "delivery claimed_until", claimed)
	var leased int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM event_outbox_delivery WHERE row_id='p1' AND consumer='c' AND (claimed_until IS NULL OR claimed_until <= $1)`, time.Now().UTC()).Scan(&leased); err != nil {
		t.Fatal(err)
	}
	if leased != 0 {
		t.Fatalf("future lease still compares as expired: leased=%d claimed_until=%q", leased, claimed)
	}
}

func TestNormalize_Idempotent(t *testing.T) {
	db, o := openOutbox(t, WithPollInterval(time.Millisecond))
	ctx := context.Background()
	pastLegacy := time.Now().UTC().Add(-time.Hour).Format(legacySpaceLayout)
	if _, err := db.ExecContext(ctx, `INSERT INTO event_outbox (id, type, payload, status, attempts, created_at) VALUES ('p1', 'evt', '{}', 'pending', 0, $1)`, pastLegacy); err != nil {
		t.Fatal(err)
	}
	if err := o.normalizeLegacyTimestamps(ctx); err != nil {
		t.Fatal(err)
	}
	var after1, after2 string
	if err := db.QueryRowContext(ctx, `SELECT created_at FROM event_outbox WHERE id='p1'`).Scan(&after1); err != nil {
		t.Fatal(err)
	}
	if err := o.normalizeLegacyTimestamps(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT created_at FROM event_outbox WHERE id='p1'`).Scan(&after2); err != nil {
		t.Fatal(err)
	}
	if after1 != after2 {
		t.Fatalf("normalize not idempotent: first=%q second=%q", after1, after2)
	}
}

func TestNormalize_PreservesNulls(t *testing.T) {
	db, o := openOutbox(t, WithPollInterval(time.Millisecond))
	ctx := context.Background()
	pastLegacy := time.Now().UTC().Add(-time.Hour).Format(legacySpaceLayout)
	if _, err := db.ExecContext(ctx, `INSERT INTO event_outbox (id, type, payload, status, attempts, created_at) VALUES ('p1', 'evt', '{}', 'pending', 0, $1)`, pastLegacy); err != nil {
		t.Fatal(err)
	}
	if err := o.normalizeLegacyTimestamps(ctx); err != nil {
		t.Fatal(err)
	}
	var dispatched, nextAttempt, claimed sql.NullString
	if err := db.QueryRowContext(ctx, `SELECT dispatched_at, next_attempt_at, claimed_until FROM event_outbox WHERE id='p1'`).Scan(&dispatched, &nextAttempt, &claimed); err != nil {
		t.Fatal(err)
	}
	for name, v := range map[string]sql.NullString{"dispatched_at": dispatched, "next_attempt_at": nextAttempt, "claimed_until": claimed} {
		if v.Valid {
			t.Fatalf("%s must stay NULL, got %q", name, v.String)
		}
	}
}

func TestNormalize_NoOpOnCanonical(t *testing.T) {
	db, o := openOutbox(t, WithPollInterval(time.Millisecond))
	ctx := context.Background()
	appendCommittedData(t, db, o, "evt", map[string]any{"k": "v"})
	var before, after string
	if err := db.QueryRowContext(ctx, `SELECT created_at FROM event_outbox`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(before, " ") {
		t.Fatalf("relay wrote non-canonical created_at %q", before)
	}
	if err := o.normalizeLegacyTimestamps(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT created_at FROM event_outbox`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if before != after {
		t.Fatalf("normalize changed canonical value: before=%q after=%q", before, after)
	}
}

func TestLegacyTimeSetsDriverAwareIdempotency(t *testing.T) {
	ref := time.Date(2026, 7, 20, 23, 59, 59, 0, time.UTC)
	cases := []struct {
		layout, raw string
		want        int
	}{
		{time.RFC3339Nano, ref.Format(time.RFC3339Nano), 0},
		{time.RFC3339Nano, ref.Format(legacySpaceLayout), 1},
		{legacySpaceLayout, ref.Format(legacySpaceLayout), 0},
		{legacySpaceLayout, ref.Format(time.RFC3339Nano), 1},
	}
	for _, tc := range cases {
		fixes, err := query.SQLiteTimeFixes(tc.layout, []query.StoredTime{{Col: "claimed_until", Raw: tc.raw}})
		if err != nil || len(fixes) != tc.want {
			t.Fatalf("SQLiteTimeFixes(%q, %q) = %v (%v), want %d fixes", tc.layout, tc.raw, fixes, err, tc.want)
		}
	}
}

func TestProbeBindLayoutOnShippedDriver(t *testing.T) {
	db := sqltest.OpenMemory(t)
	o, err := New(db)
	if err != nil {
		t.Fatal(err)
	}
	if layout := o.probeBindLayout(t.Context()); layout != legacySpaceLayout {
		t.Fatalf("probed layout %q, want %q", layout, legacySpaceLayout)
	}
}

// openOutbox returns a fresh in-memory SQLite + Outbox pair. Cleanup is
// registered via t.Cleanup. SQLite with MaxOpenConns(1) serialises
// writers on the single in-memory page, the same setup battery/queue's
// tests use.
func openOutbox(t *testing.T, opts ...Option) (*sql.DB, *Outbox) {
	t.Helper()
	db := sqltest.OpenMemory(t)
	// Default to a zero handler grace so completion/abandonment/drop happen
	// promptly in unit tests; grace-specific tests pass their own
	// WithHandlerGrace after this to override.
	o, err := New(db, append([]Option{WithHandlerGrace(0)}, opts...)...)
	if err != nil {
		t.Fatalf("new outbox: %v", err)
	}
	return db, o
}

// mustList is a fail-fast List for tests that don't care about the error.
func mustList(t *testing.T, o *Outbox, status string, limit int) []Row {
	t.Helper()
	rows, err := o.List(context.Background(), status, limit)
	if err != nil {
		t.Fatalf("list(%q): %v", status, err)
	}
	return rows
}

// findRow returns the row with id from a List result, or fails.
func findRow(t *testing.T, rows []Row, id string) Row {
	t.Helper()
	for _, r := range rows {
		if r.ID == id {
			return r
		}
	}
	t.Fatalf("row %s not found in %d rows", id, len(rows))
	return Row{}
}

// mustDeliveries is a fail-fast ListDeliveries for tests.
func mustDeliveries(t *testing.T, o *Outbox, rowID string) []Delivery {
	t.Helper()
	ds, err := o.ListDeliveries(context.Background(), rowID)
	if err != nil {
		t.Fatalf("list deliveries %s: %v", rowID, err)
	}
	return ds
}

// findDelivery returns the delivery for consumer from a ListDeliveries
// result, or fails.
func findDelivery(t *testing.T, ds []Delivery, consumer string) Delivery {
	t.Helper()
	for _, d := range ds {
		if d.Consumer == consumer {
			return d
		}
	}
	t.Fatalf("delivery for consumer %q not found in %d deliveries", consumer, len(ds))
	return Delivery{}
}

// insertDelivery seeds a fresh delivery row directly (created_at = now), for
// tests that construct non-happy-path state without driving the relay.
// status defaults to pending when empty.
func insertDelivery(t *testing.T, db *sql.DB, o *Outbox, rowID, consumer, status string, attempts int, lastErr string) {
	t.Helper()
	insertDeliveryAged(t, db, o, rowID, consumer, status, attempts, lastErr, 0)
}

// insertDeliveryAged is insertDelivery with the delivery's created_at set
// `age` in the past, so tests can exercise the abandonment grace.
func insertDeliveryAged(t *testing.T, db *sql.DB, o *Outbox, rowID, consumer, status string, attempts int, lastErr string, age time.Duration) {
	t.Helper()
	if status == "" {
		status = "pending"
	}
	if _, err := db.Exec(fmt.Sprintf(
		`INSERT INTO %s (row_id, consumer, status, attempts, last_error, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		o.qd()), rowID, consumer, status, attempts, lastErr, o.now().UTC().Add(-age)); err != nil {
		t.Fatalf("insert delivery: %v", err)
	}
}

// ---------------------------------------------------------------------------
// Append: commit persists, rollback drops.
// ---------------------------------------------------------------------------

func TestAppend_CommitPersists(t *testing.T) {
	db, o := openOutbox(t)
	ctx := context.Background()

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	id, err := o.Append(ctx, tx, "user.created", map[string]any{"id": 42, "name": "ada"})
	if err != nil {
		t.Fatalf("append: %v", err)
	}
	if len(id) != 32 {
		t.Fatalf("id len = %d, want 32 (16-byte hex)", len(id))
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}

	rows := mustList(t, o, "pending", 0)
	if len(rows) != 1 {
		t.Fatalf("got %d pending rows, want 1", len(rows))
	}
	r := findRow(t, rows, id)
	if r.Type != "user.created" {
		t.Errorf("type = %q", r.Type)
	}
	if r.Status != "pending" {
		t.Errorf("status = %q", r.Status)
	}
	if r.Attempts != 0 {
		t.Errorf("attempts = %d, want 0", r.Attempts)
	}
	if r.DispatchedAt != nil {
		t.Error("DispatchedAt should be nil for a pending row")
	}
	if !strings.Contains(string(r.Payload), `"ada"`) {
		t.Errorf("payload = %s, want JSON containing name", r.Payload)
	}
	if !strings.Contains(string(r.Payload), `"id":42`) {
		t.Errorf("payload = %s, want JSON containing id", r.Payload)
	}
}

func TestAppend_RollbackDrops(t *testing.T) {
	db, o := openOutbox(t)
	ctx := context.Background()

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if _, err := o.Append(ctx, tx, "x", "data"); err != nil {
		t.Fatalf("append: %v", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatalf("rollback: %v", err)
	}

	if rows := mustList(t, o, "", 0); len(rows) != 0 {
		t.Fatalf("got %d rows after rollback, want 0", len(rows))
	}
}

func TestAppend_EmptyDataBecomesNull(t *testing.T) {
	db, o := openOutbox(t)
	ctx := context.Background()

	tx, _ := db.BeginTx(ctx, nil)
	id, _ := o.Append(ctx, tx, "e", nil)
	tx.Commit()

	r := findRow(t, mustList(t, o, "pending", 0), id)
	if string(r.Payload) != "null" {
		t.Errorf("payload = %q, want \"null\"", string(r.Payload))
	}
}

// ---------------------------------------------------------------------------
// New: invalid table name → error (no SQL executed with the bad name).
// ---------------------------------------------------------------------------

func TestNew_InvalidTable(t *testing.T) {
	db := sqltest.OpenMemory(t)
	_, err := New(db, WithTable("bad name; drop"))
	if err == nil {
		t.Fatal("expected error for invalid table name, got nil")
	}
}

func TestNew_CustomTable(t *testing.T) {
	db := sqltest.OpenMemory(t)
	if _, err := New(db, WithTable("my_outbox")); err != nil {
		t.Fatalf("New with custom table: %v", err)
	}
	// Parent + child delivery tables both exist.
	for _, want := range []string{"my_outbox", "my_outbox_delivery"} {
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?`, want).Scan(&n); err != nil {
			t.Fatalf("query master: %v", err)
		}
		if n != 1 {
			t.Errorf("table %q not created (count=%d)", want, n)
		}
	}
}

// WithoutEnsureTable must skip the boot CREATE TABLE, leaving construction
// clean but the table absent until the operator's own migration creates it.
func TestNew_WithoutEnsureTable(t *testing.T) {
	db := sqltest.OpenMemory(t)

	o, err := New(db, WithoutEnsureTable())
	if err != nil {
		t.Fatalf("New(WithoutEnsureTable): %v", err)
	}
	// Neither table must have been created.
	for _, want := range []string{"event_outbox", "event_outbox_delivery"} {
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?`, want).Scan(&n); err != nil {
			t.Fatalf("query master: %v", err)
		}
		if n != 0 {
			t.Fatalf("table %q created despite WithoutEnsureTable (count=%d)", want, n)
		}
	}
	// Append must then fail fast (no table) rather than silently swallow.
	tx, _ := db.BeginTx(context.Background(), nil)
	defer tx.Rollback()
	if _, err := o.Append(context.Background(), tx, "t", map[string]any{"k": "v"}); err == nil {
		t.Fatal("Append succeeded with no table; want a failure")
	}
}

// ---------------------------------------------------------------------------
// List: filters by status; empty status returns all.
// ---------------------------------------------------------------------------

func TestList_FilterByStatus(t *testing.T) {
	db, o := openOutbox(t)
	ctx := context.Background()

	var ids [3]string
	for i := range ids {
		tx, _ := db.BeginTx(ctx, nil)
		id, _ := o.Append(ctx, tx, "t", i)
		tx.Commit()
		ids[i] = id
	}
	exec(t, db, o, "UPDATE %s SET status='dispatched' WHERE id=?", ids[0])

	if n := len(mustList(t, o, "pending", 0)); n != 2 {
		t.Errorf("pending = %d, want 2", n)
	}
	if n := len(mustList(t, o, "dispatched", 0)); n != 1 {
		t.Errorf("dispatched = %d, want 1", n)
	}
	if n := len(mustList(t, o, "", 0)); n != 3 {
		t.Errorf("all = %d, want 3", n)
	}
}

// ---------------------------------------------------------------------------
// Replay (per-consumer): resets dead deliveries of a row + reopens parent.
// ---------------------------------------------------------------------------

func TestReplay_ResurrectsAllDeadDeliveries(t *testing.T) {
	db, o := openOutbox(t)
	ctx := context.Background()
	tx, _ := db.BeginTx(ctx, nil)
	id, _ := o.Append(ctx, tx, "t", nil)
	tx.Commit()
	// Two dead deliveries + one already-dispatched sibling.
	insertDelivery(t, db, o, id, "a", "dead", 5, "boom")
	insertDelivery(t, db, o, id, "b", "dead", 5, "boom2")
	insertDelivery(t, db, o, id, "c", "dispatched", 1, "")
	if _, err := db.Exec(fmt.Sprintf("UPDATE %s SET status='dispatched', dispatched_at=? WHERE id=?", o.qt()),
		time.Now().UTC(), id); err != nil {
		t.Fatalf("set dispatched: %v", err)
	}
	if err := o.Replay(ctx, id); err != nil {
		t.Fatalf("replay: %v", err)
	}
	ds := mustDeliveries(t, o, id)
	a := findDelivery(t, ds, "a")
	if a.Status != "pending" || a.Attempts != 0 || a.LastError != "" {
		t.Errorf("delivery a = %+v, want pending/0/empty", a)
	}
	b := findDelivery(t, ds, "b")
	if b.Status != "pending" {
		t.Errorf("delivery b status = %q, want pending", b.Status)
	}
	c := findDelivery(t, ds, "c")
	if c.Status != "dispatched" {
		t.Errorf("delivery c status = %q, want dispatched (untouched)", c.Status)
	}
	// Parent reopened to pending.
	r := findRow(t, mustList(t, o, "pending", 0), id)
	if r.Status != "pending" {
		t.Errorf("parent status = %q, want pending", r.Status)
	}
}

func TestReplay_NoDeadDeliveriesIsNoop(t *testing.T) {
	db, o := openOutbox(t)
	ctx := context.Background()

	tx, _ := db.BeginTx(ctx, nil)
	id, _ := o.Append(ctx, tx, "t", nil)
	tx.Commit()
	insertDelivery(t, db, o, id, "a", "dispatched", 1, "")
	exec(t, db, o, "UPDATE %s SET status='dispatched' WHERE id=?", id)

	if err := o.Replay(ctx, id); err != nil {
		t.Fatalf("replay: %v", err)
	}
	// Parent stays dispatched (no dead deliveries to resurrect).
	if n := len(mustList(t, o, "pending", 0)); n != 0 {
		t.Errorf("pending = %d, want 0 (replay no-op)", n)
	}
}

func TestReplayConsumer_ResurrectsOneDeadDelivery(t *testing.T) {
	db, o := openOutbox(t)
	ctx := context.Background()

	tx, _ := db.BeginTx(ctx, nil)
	id, _ := o.Append(ctx, tx, "t", nil)
	tx.Commit()
	insertDelivery(t, db, o, id, "a", "dead", 5, "boom")
	insertDelivery(t, db, o, id, "b", "dead", 5, "boom2")
	exec(t, db, o, "UPDATE %s SET status='dispatched' WHERE id=?", id)

	if err := o.ReplayConsumer(ctx, id, "a"); err != nil {
		t.Fatalf("replay consumer: %v", err)
	}
	ds := mustDeliveries(t, o, id)
	a := findDelivery(t, ds, "a")
	if a.Status != "pending" || a.Attempts != 0 {
		t.Errorf("delivery a = %+v, want pending/0", a)
	}
	b := findDelivery(t, ds, "b")
	if b.Status != "dead" {
		t.Errorf("delivery b status = %q, want dead (untouched)", b.Status)
	}
	r := findRow(t, mustList(t, o, "pending", 0), id)
	if r.Status != "pending" {
		t.Errorf("parent = %q, want pending (reopened)", r.Status)
	}
}

func TestReplayConsumer_UnknownIsNoop(t *testing.T) {
	db, o := openOutbox(t)
	tx, _ := db.BeginTx(context.Background(), nil)
	id, _ := o.Append(context.Background(), tx, "t", nil)
	tx.Commit()
	if err := o.ReplayConsumer(context.Background(), id, "ghost"); err != nil {
		t.Fatalf("replay unknown consumer: %v", err)
	}
	if n := len(mustDeliveries(t, o, id)); n != 0 {
		t.Errorf("deliveries = %d, want 0", n)
	}
}

// Replay resurrects an ABANDONED delivery (a removed-then-re-added consumer),
// not just dead ones.
func TestReplay_ResurrectsAbandoned(t *testing.T) {
	db, o := openOutbox(t)
	ctx := context.Background()
	tx, _ := db.BeginTx(ctx, nil)
	id, _ := o.Append(ctx, tx, "t", nil)
	tx.Commit()
	insertDelivery(t, db, o, id, "svc", "abandoned", 0, "no consumer handler within grace")
	exec(t, db, o, "UPDATE %s SET status='dispatched' WHERE id=?", id)

	if err := o.ReplayConsumer(ctx, id, "svc"); err != nil {
		t.Fatalf("replay consumer: %v", err)
	}
	if got := findDelivery(t, mustDeliveries(t, o, id), "svc").Status; got != "pending" {
		t.Errorf("abandoned delivery after replay = %q, want pending", got)
	}
	if got := findRow(t, mustList(t, o, "pending", 0), id).Status; got != "pending" {
		t.Errorf("parent after replay = %q, want pending (reopened)", got)
	}
}

// WithRetention: the relay purges fully-settled (dispatched) parents + their
// deliveries once older than the window; pending/dead rows are never purged.
func TestRetention_PurgesDispatchedOnly(t *testing.T) {
	db, o := openOutbox(t, WithRetention(time.Hour))
	ctx := context.Background()

	// An old dispatched parent (should purge) and an old pending one (must stay).
	old := o.now().UTC().Add(-2 * time.Hour)
	insertParent := func(id, status string) {
		t.Helper()
		if _, err := db.Exec(fmt.Sprintf(
			"INSERT INTO %s (id, type, payload, status, created_at) VALUES (?, 't', 'null', ?, ?)",
			o.qt()), id, status, old); err != nil {
			t.Fatalf("insert parent %s: %v", id, err)
		}
	}
	insertParent("done", "dispatched")
	insertDeliveryAged(t, db, o, "done", "c", "dispatched", 0, "", 2*time.Hour)
	insertParent("live", "pending")

	if err := o.purgeExpired(ctx); err != nil {
		t.Fatalf("purge: %v", err)
	}
	rows := mustList(t, o, "", 0)
	if findRowMaybe(rows, "done") != nil {
		t.Error("dispatched parent past retention was not purged")
	}
	if findRowMaybe(rows, "live") == nil {
		t.Error("pending parent was wrongly purged")
	}
	if n := len(mustDeliveries(t, o, "done")); n != 0 {
		t.Errorf("purged parent's deliveries remain: %d", n)
	}
}

// WithRetention must NOT purge a dispatched parent that still carries a
// dead or abandoned delivery: the dead-letter, its last_error, attempts,
// and the parent payload Replay needs, survives until the delivery is
// replayed to completion. Retention is not a dead-letter TTL. A fully-
// dispatched parent past the window is still purged (control), and the
// retained dead-letter remains actionable via ReplayConsumer.
func TestRetentionKeepsDeadLetterParent(t *testing.T) {
	db, o := openOutbox(t, WithRetention(time.Hour))
	ctx := context.Background()

	// The retention cutoff is now-1h. The package has no clock-advance
	// helper, so, like TestRetention_PurgesDispatchedOnly, we set
	// created_at directly to age rows past the window.
	past := o.now().UTC().Add(-2 * time.Hour)
	ageParent := func(id string) {
		t.Helper()
		if _, err := db.Exec(fmt.Sprintf(
			"UPDATE %s SET status='dispatched', created_at=? WHERE id=?", o.qt()),
			past, id); err != nil {
			t.Fatalf("age parent %s: %v", id, err)
		}
	}

	// (1) Dispatched parent carrying a DEAD delivery: purgeExpired must
	// NOT take it, the dead-letter and the parent payload Replay needs
	// all survive.
	tx, _ := db.BeginTx(ctx, nil)
	deadID, _ := o.Append(ctx, tx, "t", nil)
	tx.Commit()
	ageParent(deadID)
	insertDeliveryAged(t, db, o, deadID, "svc", "dead", o.maxAttempts, "boom", 2*time.Hour)

	// (2) Control: fully-dispatched parent past the window, purge takes it.
	tx, _ = db.BeginTx(ctx, nil)
	doneID, _ := o.Append(ctx, tx, "t", nil)
	tx.Commit()
	ageParent(doneID)
	insertDeliveryAged(t, db, o, doneID, "svc", "dispatched", 0, "", 2*time.Hour)

	if err := o.purgeExpired(ctx); err != nil {
		t.Fatalf("purge: %v", err)
	}

	rows := mustList(t, o, "", 0)
	if findRowMaybe(rows, deadID) == nil {
		t.Error("dispatched parent carrying a dead delivery was purged (dead-letter lost)")
	}
	if findRowMaybe(rows, doneID) != nil {
		t.Error("fully-dispatched parent past retention was not purged")
	}
	dDead := findDelivery(t, mustDeliveries(t, o, deadID), "svc")
	if dDead.Status != "dead" || dDead.LastError != "boom" || dDead.Attempts != o.maxAttempts {
		t.Errorf("dead delivery after purge = status=%q last_error=%q attempts=%d, want dead/boom/%d",
			dDead.Status, dDead.LastError, dDead.Attempts, o.maxAttempts)
	}

	// The retained dead-letter is still actionable: register the consumer,
	// replay the dead delivery, and run one relay cycle. The parent is
	// pending post-replay, so this pump's purge (which runs first) skips it;
	// the claim then delivers the resurrected delivery and settles it before
	// any re-purge could reclaim the now-fully-dispatched old row.
	o.Consume("svc", "t", noopHandler)
	if err := o.ReplayConsumer(ctx, deadID, "svc"); err != nil {
		t.Fatalf("replay: %v", err)
	}
	o.pump(ctx)
	if d := findDelivery(t, mustDeliveries(t, o, deadID), "svc"); d.Status != "dispatched" {
		t.Errorf("replayed dead delivery status = %q, want dispatched", d.Status)
	}
}

// findRowMaybe returns a pointer to the row with id, or nil.
func findRowMaybe(rows []Row, id string) *Row {
	for i := range rows {
		if rows[i].ID == id {
			return &rows[i]
		}
	}
	return nil
}

// exec runs a one-shot SQL statement against the outbox table from a test.
func exec(t *testing.T, db *sql.DB, o *Outbox, tmpl, id string) {
	t.Helper()
	if _, err := db.Exec(fmt.Sprintf(tmpl, o.qt()), id); err != nil {
		t.Fatalf("exec: %v", err)
	}
}

func claimOne(t *testing.T, o *Outbox, who string) claimedDelivery {
	t.Helper()
	got, err := o.claimDeliveries(context.Background())
	if err != nil || len(got) != 1 {
		t.Fatalf("%s claim: %v (len %d), want 1", who, err, len(got))
	}
	return got[0]
}

func storedLease(t *testing.T, db *sql.DB, o *Outbox, id string) *time.Time {
	t.Helper()
	var raw any
	if err := db.QueryRow(fmt.Sprintf(`SELECT claimed_until FROM %s WHERE row_id = $1 AND consumer = 'c'`, o.qd()), id).Scan(&raw); err != nil {
		t.Fatalf("read claimed_until: %v", err)
	}
	ts, err := outboxTimePtr(raw)
	if err != nil {
		t.Fatalf("decode claimed_until: %v", err)
	}
	return ts
}

func parentStatus(t *testing.T, db *sql.DB, o *Outbox, id string) string {
	t.Helper()
	var st string
	if err := db.QueryRow("SELECT status FROM "+o.qt()+" WHERE id = $1", id).Scan(&st); err != nil {
		t.Fatal(err)
	}
	return st
}

func runBusySettleArm(t *testing.T, arm, want string) {
	ctx := context.Background()
	db, err := sql.Open("sqlite3", "file:"+filepath.ToSlash(filepath.Join(t.TempDir(), "busy.db"))+"?_busy_timeout=1&_journal_mode=WAL")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(3)
	grace := time.Hour
	if arm == "abandoned" {
		grace = 0
	}
	o, err := New(db, WithHandlerGrace(grace))
	if err != nil {
		t.Fatal(err)
	}
	id := appendCommitted(t, db, o, "t")
	if _, err := o.expandDeliveries(ctx); err != nil {
		t.Fatal(err)
	}
	claim := claimOne(t, o, "worker")
	blocker, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Close()
	if _, err := blocker.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	unlocked := make(chan error, 1)
	time.AfterFunc(75*time.Millisecond, func() {
		_, err := blocker.ExecContext(ctx, "ROLLBACK")
		unlocked <- err
	})
	switch arm {
	case "dispatched":
		o.markDeliveryDispatched(ctx, claim)
	case "retry":
		o.markDeliveryFailure(ctx, claim, errors.New("retry"))
	case "dead":
		claim.Attempts = o.maxAttempts
		o.markDeliveryFailure(ctx, claim, errors.New("dead"))
	case "unhandled", "abandoned":
		o.requeueNoHandler(ctx, claim)
	case "release":
		o.releaseUnstarted(ctx, []claimedDelivery{claim})
	}
	if err := <-unlocked; err != nil {
		t.Fatal(err)
	}
	if lease := storedLease(t, db, o, id); lease != nil {
		t.Fatalf("settle left lease active: %v", lease)
	}
	if got := findDelivery(t, mustDeliveries(t, o, id), "c"); got.Status != want {
		t.Fatalf("status=%s, want %s", got.Status, want)
	}
}

func TestDeliverySettlesRetrySQLiteBusy(t *testing.T) {
	arms := []struct{ arm, want string }{
		{"dispatched", "dispatched"},
		{"retry", "pending"},
		{"dead", "dead"},
		{"unhandled", "pending"},
		{"abandoned", "abandoned"},
		{"release", "pending"},
	}
	for _, tc := range arms {
		t.Run(tc.arm, func(t *testing.T) { runBusySettleArm(t, tc.arm, tc.want) })
	}
}

func TestNonPositivePollIntervalKeepsDefault(t *testing.T) {
	for _, d := range []time.Duration{0, -time.Second} {
		_, o := openOutbox(t, WithPollInterval(d))
		if o.pollInterval != time.Second {
			t.Fatalf("WithPollInterval(%s): poll interval %s, want 1s", d, o.pollInterval)
		}
		o.StartRelay(context.Background())()
	}
}

func checkNonPositiveBatchAndAttempts(t *testing.T, open func(*testing.T, ...Option) (*sql.DB, *Outbox), n int) {
	db, o := open(t, WithBatchSize(n), WithMaxAttempts(n))
	if o.batchSize != 100 || o.maxAttempts != 10 {
		t.Errorf("batch %d, max attempts %d; want 100 and 10", o.batchSize, o.maxAttempts)
	}
	fail := true
	o.Consume("c", "t", func(context.Context, event.Event) error {
		if fail {
			fail = false
			return errors.New("transient")
		}
		return nil
	})
	id := appendCommitted(t, db, o, "t")
	ctx := context.Background()
	if got := o.pump(ctx); got != 1 {
		t.Fatalf("pump(%d) claimed %d, want 1", n, got)
	}
	if _, err := db.Exec("UPDATE " + o.qd() + " SET next_attempt_at = NULL"); err != nil {
		t.Fatal(err)
	}
	o.pump(ctx)
	if d := findDelivery(t, mustDeliveries(t, o, id), "c"); d.Status != "dispatched" {
		t.Fatalf("delivery %q after %d attempts (%s), want dispatched", d.Status, d.Attempts, d.LastError)
	}
}

func TestNonPositiveBatchAndAttemptsKeepDefaults(t *testing.T) {
	for _, dl := range outboxDialects {
		for _, n := range []int{0, -1} {
			t.Run(fmt.Sprintf("%s/%d", dl.name, n), func(t *testing.T) { checkNonPositiveBatchAndAttempts(t, dl.open, n) })
		}
	}
}

func checkLeaseCoversLongHandler(t *testing.T, open func(*testing.T, ...Option) (*sql.DB, *Outbox)) {
	db, o := open(t, WithHandlerTimeout(10*time.Minute))
	if min := o.handlerTimeout + o.settleTimeout; o.lease < min {
		t.Errorf("lease %s < budget %s", o.lease, min)
	}
	var mu sync.Mutex
	clock := time.Now().UTC().Truncate(time.Second)
	o.now = func() time.Time { mu.Lock(); defer mu.Unlock(); return clock }
	ctx := context.Background()
	var reclaimed []claimedDelivery
	runs := 0
	o.Consume("c", "t", func(context.Context, event.Event) error {
		runs++
		mu.Lock()
		clock = clock.Add(6 * time.Minute)
		mu.Unlock()
		var err error
		if reclaimed, err = o.claimDeliveries(ctx); err != nil {
			t.Errorf("concurrent claim: %v", err)
		}
		return nil
	})
	id := appendCommitted(t, db, o, "t")
	if n := o.pump(ctx); n != 1 {
		t.Fatalf("pump claimed %d, want 1", n)
	}
	if len(reclaimed) != 0 {
		t.Errorf("re-claimed %d deliveries mid-budget", len(reclaimed))
	}
	if d := findDelivery(t, mustDeliveries(t, o, id), "c"); d.Status != "dispatched" || d.Attempts != 1 || runs != 1 {
		t.Errorf("delivery %q attempts=%d runs=%d", d.Status, d.Attempts, runs)
	}
}

func TestLeaseCoversLongHandlerBudget(t *testing.T) {
	for _, dl := range outboxDialects {
		t.Run(dl.name, func(t *testing.T) { checkLeaseCoversLongHandler(t, dl.open) })
	}
}

func TestLeaseFloorSaturates(t *testing.T) {
	_, o := openOutbox(t, WithHandlerTimeout(time.Duration(1<<63-1)))
	if o.lease < o.handlerTimeout {
		t.Fatalf("lease %s < handler budget %s", o.lease, o.handlerTimeout)
	}
	if _, def := openOutbox(t); def.lease != 5*time.Minute {
		t.Fatalf("default lease = %s, want 5m", def.lease)
	}
}

func checkParentWaitsForLagging(t *testing.T, open func(*testing.T, ...Option) (*sql.DB, *Outbox)) {
	db, o := open(t)
	var bRuns atomic.Int32
	o.Consume("a", "t", noopHandler)
	o.Consume("b", "t", func(context.Context, event.Event) error {
		bRuns.Add(1)
		return nil
	})
	ctx := context.Background()
	id := appendCommitted(t, db, o, "t")
	if _, err := db.Exec("INSERT INTO "+o.qd()+" (row_id, consumer, status, attempts, created_at) VALUES ($1, 'a', 'pending', 0, $2)", id, o.now().UTC()); err != nil {
		t.Fatal(err)
	}
	o.processDelivery(ctx, claimOne(t, o, "a"))
	if err := o.sweepParents(ctx); err != nil {
		t.Fatal(err)
	}
	if st := parentStatus(t, db, o, id); st != "pending" {
		t.Fatalf("parent %q while b had none, want pending", st)
	}
	for range 3 {
		o.pump(ctx)
	}
	if bRuns.Load() != 1 || parentStatus(t, db, o, id) != "dispatched" {
		t.Fatalf("bRuns=%d parent=%q, want 1/dispatched", bRuns.Load(), parentStatus(t, db, o, id))
	}
}

func TestParentWaitsForLaggingConsumer(t *testing.T) {
	for _, dl := range outboxDialects {
		t.Run(dl.name, func(t *testing.T) { checkParentWaitsForLagging(t, dl.open) })
	}
}

func seedReplayRace(t *testing.T, db *sql.DB, o *Outbox) string {
	t.Helper()
	id := appendCommittedData(t, db, o, "t", nil)
	past := o.now().UTC().Add(-2 * time.Hour)
	if _, err := db.Exec("UPDATE "+o.qt()+" SET created_at=$1 WHERE id=$2", past, id); err != nil {
		t.Fatal(err)
	}
	for _, d := range []struct{ consumer, status string }{{"replayed", "dead"}, {"sibling", "pending"}} {
		if _, err := db.Exec("INSERT INTO "+o.qd()+" (row_id, consumer, status, attempts, last_error, created_at) VALUES ($1,$2,$3,1,'boom',$4)", id, d.consumer, d.status, past); err != nil {
			t.Fatal(err)
		}
	}
	return id
}

func assertPurgeKeepsChild(t *testing.T, o *Outbox, id string) {
	t.Helper()
	if err := o.purgeExpired(context.Background()); err != nil {
		t.Fatalf("purge: %v", err)
	}
	if findRowMaybe(mustList(t, o, "", 0), id) == nil {
		t.Fatal("retention purged parent of a pending delivery")
	}
	if d := findDelivery(t, mustDeliveries(t, o, id), "replayed"); d.Status != "pending" {
		t.Fatalf("replayed delivery = %q, want pending", d.Status)
	}
}

func TestPGReplayRaceKeepsLiveChild(t *testing.T) {
	db, o := pgOutbox(t, WithRetention(time.Hour))
	db.SetMaxOpenConns(4)
	id := seedReplayRace(t, db, o)
	ctx := context.Background()
	o.beforeReplayCommit = func() {
		o.beforeReplayCommit = nil
		if _, err := db.Exec(`UPDATE `+o.qd()+` SET status='dispatched' WHERE row_id=$1 AND consumer='sibling'`, id); err != nil {
			t.Errorf("settle sibling: %v", err)
		}
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		o.completeParent(cctx, id, "t")
	}
	if err := o.Replay(ctx, id); err != nil {
		t.Fatalf("replay: %v", err)
	}
	if got := findRow(t, mustList(t, o, "", 0), id).Status; got != "dispatched" {
		t.Fatalf("parent = %q after race, want dispatched", got)
	}
	assertPurgeKeepsChild(t, o, id)
}

func TestPurgeKeepsPendingChild(t *testing.T) {
	db, o := openOutbox(t, WithRetention(time.Hour))
	id := seedReplayRace(t, db, o)
	if _, err := db.Exec("UPDATE "+o.qt()+" SET status='dispatched' WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE "+o.qd()+" SET status='pending', attempts=0 WHERE row_id=$1 AND consumer='replayed'", id); err != nil {
		t.Fatal(err)
	}
	assertPurgeKeepsChild(t, o, id)
}

var replaySurfaces = []struct {
	name   string
	replay func(*Outbox, string) error
}{
	{"Replay", func(o *Outbox, id string) error { return o.Replay(context.Background(), id) }},
	{"ReplayConsumer", func(o *Outbox, id string) error { return o.ReplayConsumer(context.Background(), id, "svc") }},
}

func assertReplayRestartsGrace(t *testing.T, db *sql.DB, o *Outbox, replay func(*Outbox, string) error) {
	t.Helper()
	ctx := context.Background()
	id := appendCommittedData(t, db, o, "t", nil)
	past := o.now().UTC().Add(-2 * time.Hour)
	if _, err := db.Exec("UPDATE "+o.qt()+" SET status='dispatched', dispatched_at=$1, created_at=$1 WHERE id=$2", past, id); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO "+o.qd()+" (row_id, consumer, status, attempts, last_error, created_at) VALUES ($1,'svc','abandoned',1,'no consumer handler within grace',$2)", id, past); err != nil {
		t.Fatal(err)
	}
	if err := replay(o, id); err != nil {
		t.Fatalf("replay: %v", err)
	}
	if n := o.pump(ctx); n != 1 {
		t.Fatalf("pump claimed %d deliveries, want 1", n)
	}
	d := findDelivery(t, mustDeliveries(t, o, id), "svc")
	if d.Status != "pending" || d.NextAttemptAt == nil || d.Attempts != 0 {
		t.Fatalf("replayed delivery = %+v, want pending with scheduled retry and 0 attempts", d)
	}
}

func TestReplayRestartsHandlerGrace(t *testing.T) {
	for _, s := range replaySurfaces {
		t.Run(s.name, func(t *testing.T) {
			db, o := openOutbox(t, WithHandlerGrace(time.Hour))
			assertReplayRestartsGrace(t, db, o, s.replay)
		})
	}
}

func TestPGReplayRestartsHandlerGrace(t *testing.T) {
	for _, s := range replaySurfaces {
		t.Run(s.name, func(t *testing.T) {
			db, o := pgOutbox(t, WithHandlerGrace(time.Hour))
			assertReplayRestartsGrace(t, db, o, s.replay)
		})
	}
}

func TestReplayPositionalBindings(t *testing.T) {
	for _, s := range replaySurfaces {
		t.Run(s.name, func(t *testing.T) {
			db := sqltest.OpenPositional(t)
			o, err := New(db, WithHandlerGrace(time.Hour))
			if err != nil {
				t.Fatal(err)
			}
			assertReplayRestartsGrace(t, db, o, s.replay)
		})
	}
}

func scrapeOutboxMetrics(o *Outbox) string {
	var buf bytes.Buffer
	o.MetricsCollector()(&buf)
	return buf.String()
}

func TestOutbox_MetricsCollector(t *testing.T) {
	db, o := openOutbox(t)
	ctx := context.Background()
	o.Consume("orders", "order.placed", noopHandler)
	if _, err := o.Append(ctx, db, "order.placed", map[string]any{"id": 1}); err != nil {
		t.Fatalf("append: %v", err)
	}
	if _, err := o.expandDeliveries(ctx); err != nil {
		t.Fatalf("expand: %v", err)
	}
	insertDelivery(t, db, o, "row-bill", "billing", "dead", 99, "")
	pending, dead, err := o.DeliveryCounts(ctx)
	if err != nil || pending["orders"] != 1 || dead["billing"] != 1 {
		t.Fatalf("DeliveryCounts = pending=%v dead=%v err=%v", pending, dead, err)
	}
	out := scrapeOutboxMetrics(o)
	for _, want := range []string{
		"# TYPE outbox_pending gauge",
		`outbox_pending{consumer="orders"} 1`,
		"# TYPE outbox_dead_letter_deliveries gauge",
		`outbox_dead_letter_deliveries{consumer="billing"} 1`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("metrics output missing %q:\n%s", want, out)
		}
	}
}

func TestOutboxDeadLetterMetricIsAGauge(t *testing.T) {
	db, o := openOutbox(t)
	ctx := context.Background()
	insertDelivery(t, db, o, "row-1", "billing", "dead", 99, "")
	insertDelivery(t, db, o, "row-2", "billing", "dead", 99, "")
	out := scrapeOutboxMetrics(o)
	for _, want := range []string{"# TYPE outbox_dead_letter_deliveries gauge", `outbox_dead_letter_deliveries{consumer="billing"} 2`} {
		if !strings.Contains(out, want) {
			t.Fatalf("metrics output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "_total") || strings.Contains(out, " counter") {
		t.Fatalf("metric must be a gauge:\n%s", out)
	}
	if err := o.ReplayConsumer(ctx, "row-1", "billing"); err != nil {
		t.Fatal(err)
	}
	if out := scrapeOutboxMetrics(o); !strings.Contains(out, `outbox_dead_letter_deliveries{consumer="billing"} 1`) {
		t.Fatalf("after replay gauge should read 1:\n%s", out)
	}
}

func drainPump(o *Outbox, ctx context.Context, max int) {
	for range max {
		if o.pump(ctx) == 0 {
			break
		}
	}
}

func checkPumpShutdownRefundsUnstarted(t *testing.T, open func(*testing.T, ...Option) (*sql.DB, *Outbox)) {
	db, o := open(t, WithMaxAttempts(1))
	clock := time.Now().UTC().Truncate(time.Second)
	o.now = func() time.Time { return clock }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ran := map[string]int{}
	o.Consume("c", "t", func(_ context.Context, ev event.Event) error {
		ran[ev.ID]++
		cancel()
		return nil
	})
	ids := []string{appendCommitted(t, db, o, "t"), appendCommitted(t, db, o, "t"), appendCommitted(t, db, o, "t")}
	if n := o.pump(ctx); n != len(ids) {
		t.Fatalf("pump claimed %d, want %d", n, len(ids))
	}
	started := 0
	for _, id := range ids {
		if ran[id] > 0 {
			started++
		} else if d := findDelivery(t, mustDeliveries(t, o, id), "c"); d.Attempts != 0 || d.Status != "pending" {
			t.Errorf("unstarted %s: %q attempts=%d, want pending/0", id, d.Status, d.Attempts)
		}
	}
	if started != 1 {
		t.Fatalf("started=%d, want 1", started)
	}
	clock = clock.Add(o.lease + time.Second)
	if err := o.deadLetterExpiredExhaustedClaims(context.Background()); err != nil {
		t.Fatal(err)
	}
	drainPump(o, context.Background(), 2*len(ids))
	for _, id := range ids {
		if d := findDelivery(t, mustDeliveries(t, o, id), "c"); ran[id] != 1 || d.Status != "dispatched" || d.Attempts != 1 {
			t.Errorf("event %s: ran=%d status=%q attempts=%d", id, ran[id], d.Status, d.Attempts)
		}
	}
}

func TestPumpShutdownRefundsUnstarted(t *testing.T) {
	for _, dl := range outboxDialects {
		t.Run(dl.name, func(t *testing.T) { checkPumpShutdownRefundsUnstarted(t, dl.open) })
	}
}

func checkPumpShutdownRefundsInterrupted(t *testing.T, open func(*testing.T, ...Option) (*sql.DB, *Outbox)) {
	db, o := open(t, WithMaxAttempts(1))
	clock := time.Now().UTC().Truncate(time.Second)
	o.now = func() time.Time { return clock }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runs := 0
	o.Consume("c", "t", func(hctx context.Context, _ event.Event) error {
		runs++
		if runs == 1 {
			cancel()
			<-hctx.Done()
			return hctx.Err()
		}
		return nil
	})
	id := appendCommitted(t, db, o, "t")
	if n := o.pump(ctx); n != 1 {
		t.Fatalf("pump claimed %d, want 1", n)
	}
	if d := findDelivery(t, mustDeliveries(t, o, id), "c"); d.Status != "pending" || d.Attempts != 0 || d.NextAttemptAt != nil {
		t.Fatalf("after interrupted shutdown: %+v", d)
	}
	drainPump(o, context.Background(), 3)
	if d := findDelivery(t, mustDeliveries(t, o, id), "c"); runs != 2 || d.Status != "dispatched" || d.Attempts != 1 {
		t.Errorf("after restart: runs=%d status=%q attempts=%d", runs, d.Status, d.Attempts)
	}
}

func TestPumpShutdownRefundsInterruptedHandler(t *testing.T) {
	for _, dl := range outboxDialects {
		t.Run(dl.name, func(t *testing.T) { checkPumpShutdownRefundsInterrupted(t, dl.open) })
	}
}

func checkPumpReleasesClaims(t *testing.T, open func(*testing.T, ...Option) (*sql.DB, *Outbox)) {
	db, o := open(t, WithMaxAttempts(1), WithHandlerTimeout(30*time.Second))
	o.lease = time.Minute
	var mu sync.Mutex
	clock := time.Now().UTC().Truncate(time.Second)
	o.now = func() time.Time { mu.Lock(); defer mu.Unlock(); return clock }
	ctx := context.Background()
	ran := map[string]int{}
	calls := 0
	o.Consume("c", "t", func(_ context.Context, ev event.Event) error {
		mu.Lock()
		clock = clock.Add(25 * time.Second)
		ran[ev.ID]++
		calls++
		third := calls == 3
		mu.Unlock()
		if third {
			if err := o.deadLetterExpiredExhaustedClaims(ctx); err != nil {
				t.Errorf("sweep: %v", err)
			}
		}
		return nil
	})
	const n = 4
	ids := make([]string, n)
	for i := range ids {
		ids[i] = appendCommitted(t, db, o, "t")
	}
	drainPump(o, ctx, 2*n)
	for _, id := range ids {
		if d := findDelivery(t, mustDeliveries(t, o, id), "c"); ran[id] != 1 || d.Status != "dispatched" || d.Attempts != 1 {
			t.Errorf("event %s: ran=%d status=%q attempts=%d", id, ran[id], d.Status, d.Attempts)
		}
	}
}

func TestPumpReleasesClaimsItCannotRun(t *testing.T) {
	for _, dl := range outboxDialects {
		t.Run(dl.name, func(t *testing.T) { checkPumpReleasesClaims(t, dl.open) })
	}
}

func TestPumpShortLeaseStillDelivers(t *testing.T) {
	db, o := openOutbox(t)
	o.lease = 10 * time.Second
	ids := []string{appendCommitted(t, db, o, "t"), appendCommitted(t, db, o, "t")}
	drainPump(o, context.Background(), 4)
	for _, id := range ids {
		if d := findDelivery(t, mustDeliveries(t, o, id), "c"); d.Status != "dispatched" || d.Attempts != 1 {
			t.Errorf("event %s: status=%q attempts=%d, want dispatched/1", id, d.Status, d.Attempts)
		}
	}
}

func TestStaleReleaseKeepsNewClaim(t *testing.T) {
	for _, dl := range outboxDialects {
		t.Run(dl.name, func(t *testing.T) {
			db, o := dl.open(t)
			clock := time.Now().UTC().Truncate(time.Second)
			o.now = func() time.Time { return clock }
			ctx := context.Background()
			id := appendCommitted(t, db, o, "t")
			if _, err := o.expandDeliveries(ctx); err != nil {
				t.Fatal(err)
			}
			a := claimOne(t, o, "first")
			clock = clock.Add(o.lease + time.Second)
			b := claimOne(t, o, "re-claim")
			o.releaseUnstarted(ctx, []claimedDelivery{a})
			if d := findDelivery(t, mustDeliveries(t, o, id), "c"); d.Attempts != 2 {
				t.Fatalf("attempts = %d, want 2", d.Attempts)
			}
			o.markDeliveryDispatched(ctx, b)
			if d := findDelivery(t, mustDeliveries(t, o, id), "c"); d.Status != "dispatched" {
				t.Fatalf("status = %q, want dispatched", d.Status)
			}
		})
	}
}

func TestSlowHandlerStillSettles(t *testing.T) {
	db, o := openOutbox(t, WithHandlerTimeout(5*time.Second))
	o.settleTimeout = 50 * time.Millisecond
	o.Consume("c", "t", func(context.Context, event.Event) error {
		time.Sleep(200 * time.Millisecond)
		return nil
	})
	id := appendCommitted(t, db, o, "t")
	if n := o.pump(context.Background()); n != 1 {
		t.Fatalf("pump processed %d, want 1", n)
	}
	if d := findDelivery(t, mustDeliveries(t, o, id), "c"); d.Status != "dispatched" {
		t.Fatalf("status = %q (err %q), want dispatched", d.Status, d.LastError)
	}
}

type settleFenceArm struct {
	name   string
	grace  time.Duration
	settle func(*Outbox, claimedDelivery)
	want   string
	wait   func(*Outbox, claimedDelivery) time.Duration
	refund int
}

func checkStaleSettleArm(t *testing.T, open func(*testing.T, ...Option) (*sql.DB, *Outbox), arm settleFenceArm) {
	clock := time.Date(2026, 10, 27, 12, 0, 0, 123456789, time.UTC)
	db, o := open(t, WithHandlerGrace(arm.grace), WithMaxAttempts(5))
	o.now = func() time.Time { return clock }
	ctx := context.Background()
	id := appendCommitted(t, db, o, "t")
	if _, err := o.expandDeliveries(ctx); err != nil {
		t.Fatalf("expand: %v", err)
	}
	w1 := claimOne(t, o, "W1")
	clock = clock.Add(o.lease + time.Second)
	w2 := claimOne(t, o, "W2")
	arm.settle(o, w1)

	d := findDelivery(t, mustDeliveries(t, o, id), "c")
	if d.Status != "pending" || d.Attempts != w2.Attempts {
		t.Fatalf("stale settle changed row to %s/%d, want pending/%d", d.Status, d.Attempts, w2.Attempts)
	}
	if lease := storedLease(t, db, o, id); lease == nil || lease.Sub(w2.ClaimedUntil).Abs() > time.Microsecond {
		t.Fatalf("stale settle rewrote W2 lease: %v vs %v", lease, w2.ClaimedUntil)
	}
	clock = clock.Add(o.backoffMax + time.Second)
	if got, err := o.claimDeliveries(ctx); err != nil || len(got) != 0 {
		t.Fatalf("W3 claimed %d (err %v) while W2 holds lease", len(got), err)
	}
	arm.settle(o, w2)
	got := findDelivery(t, mustDeliveries(t, o, id), "c")
	if got.Status != arm.want || storedLease(t, db, o, id) != nil || got.Attempts != w2.Attempts-arm.refund {
		t.Fatalf("current settle left status=%q attempts=%d lease=%v", got.Status, got.Attempts, storedLease(t, db, o, id))
	}
	assertFenceNextAttempt(t, clock, o, w2, arm, got)
}

func assertFenceNextAttempt(t *testing.T, clock time.Time, o *Outbox, w2 claimedDelivery, arm settleFenceArm, got Delivery) {
	t.Helper()
	if arm.wait == nil {
		if got.NextAttemptAt != nil {
			t.Errorf("next_attempt_at = %v, want nil", got.NextAttemptAt)
		}
		return
	}
	want := clock.Add(arm.wait(o, w2))
	if got.NextAttemptAt == nil || got.NextAttemptAt.Sub(want).Abs() > time.Microsecond {
		t.Errorf("next_attempt_at = %v, want %v", got.NextAttemptAt, want)
	}
}

func TestStaleSettleKeepsNewLease(t *testing.T) {
	arms := []settleFenceArm{
		{"failure-requeue", time.Hour, func(o *Outbox, d claimedDelivery) {
			o.markDeliveryFailure(context.Background(), d, errors.New("late failure"))
		}, "pending", func(o *Outbox, d claimedDelivery) time.Duration {
			return backoff.Exponential(o.backoffBase, o.backoffMax, d.Attempts)
		}, 0},
		{"failure-dead", time.Hour, func(o *Outbox, d claimedDelivery) {
			d.Attempts = o.maxAttempts
			o.markDeliveryFailure(context.Background(), d, errors.New("late failure"))
		}, "dead", nil, 0},
		{"dispatched", time.Hour, func(o *Outbox, d claimedDelivery) {
			o.markDeliveryDispatched(context.Background(), d)
		}, "dispatched", nil, 0},
		{"nohandler-requeue", time.Hour, func(o *Outbox, d claimedDelivery) {
			o.requeueNoHandler(context.Background(), d)
		}, "pending", func(o *Outbox, _ claimedDelivery) time.Duration { return o.backoffMax }, 1},
		{"nohandler-abandon", 0, func(o *Outbox, d claimedDelivery) {
			o.requeueNoHandler(context.Background(), d)
		}, "abandoned", nil, 0},
	}
	for _, dl := range outboxDialects {
		for _, arm := range arms {
			t.Run(dl.name+"/"+arm.name, func(t *testing.T) { checkStaleSettleArm(t, dl.open, arm) })
		}
	}
}

func TestRelayStopIsConcurrentSafe(t *testing.T) {
	_, o := openOutbox(t)
	o.Consume("logger", "order.placed", func(context.Context, event.Event) error { return nil })
	for range 2048 {
		stop := o.StartRelay(t.Context())
		start := make(chan struct{})
		const callers = 32
		var ready, group sync.WaitGroup
		ready.Add(callers)
		for range callers {
			group.Go(func() {
				ready.Done()
				<-start
				stop()
			})
		}
		ready.Wait()
		close(start)
		group.Wait()
	}
}

func TestRelayPreservesJSONNumbersOutsideFloatRange(t *testing.T) {
	conn, o := openOutbox(t)
	want := []any{json.Number("1e400"), json.Number("-1e-400")}
	got := make(chan any, 1)
	o.Consume("logger", "order.placed", func(_ context.Context, ev event.Event) error {
		got <- ev.Data
		return nil
	})
	if _, err := o.Append(t.Context(), conn, "order.placed", want); err != nil {
		t.Fatal(err)
	}
	o.pump(t.Context())
	select {
	case payload := <-got:
		encoded, err := json.Marshal(payload)
		if err != nil || string(encoded) != `[1e400,-1e-400]` {
			t.Fatalf("consumer received %s (%v), want the original numbers", encoded, err)
		}
	default:
		t.Fatal("consumer did not receive the staged payload")
	}
}

func TestDeliveryErrorIsValidDatabaseTextBeforeTruncation(t *testing.T) {
	message := truncateError(errors.New("read\x00fault\xff"))
	if !utf8.ValidString(message) || message != "read�fault�" {
		t.Fatalf("stored error = %q, want valid text without a NUL", message)
	}
}

// waitForParent polls List until the parent row with id reaches want, or
// fails after a short deadline. The relay is asynchronous, so tests must
// poll rather than assert immediately.
func waitForParent(t *testing.T, o *Outbox, id, want string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		for _, r := range mustList(t, o, want, 50) {
			if r.ID == id {
				return
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("parent %s never reached status %q within deadline", id, want)
}

// waitForDelivery polls ListDeliveries until the (rowID, consumer)
// delivery reaches want, or fails after a short deadline.
func waitForDelivery(t *testing.T, o *Outbox, rowID, consumer, want string) Delivery {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		for _, d := range mustDeliveries(t, o, rowID) {
			if d.Consumer == consumer && d.Status == want {
				return d
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("delivery %s/%s never reached status %q within deadline", rowID, consumer, want)
	return Delivery{}
}

// ---------------------------------------------------------------------------
// Relay delivers to a declared consumer and marks parent + delivery
// dispatched. Event.ID/Type/Timestamp round-trip; Data is map[string]any
// with numbers as float64.
// ---------------------------------------------------------------------------

func TestRelay_DeliversAndDispatches(t *testing.T) {
	db, o := openOutbox(t)
	ctx := context.Background()

	got := make(chan event.Event, 1)
	o.Consume("logger", "order.placed", func(_ context.Context, e event.Event) error {
		got <- e
		return nil
	})

	tx, _ := db.BeginTx(ctx, nil)
	id, _ := o.Append(ctx, tx, "order.placed", map[string]any{"total": 99, "sku": "A1"})
	created := time.Now()
	tx.Commit()

	stop := o.StartRelay(ctx)
	defer stop()

	var e event.Event
	select {
	case e = <-got:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for relay delivery")
	}

	if e.ID != id {
		t.Errorf("Event.ID = %q, want %q", e.ID, id)
	}
	if e.Type != "order.placed" {
		t.Errorf("Event.Type = %q", e.Type)
	}
	data, ok := e.Data.(map[string]any)
	if !ok {
		t.Fatalf("Event.Data type = %T, want map[string]any", e.Data)
	}
	if data["sku"] != "A1" {
		t.Errorf("data[sku] = %v, want A1", data["sku"])
	}
	// JSON round-trips numbers as float64.
	f, ok := data["total"].(float64)
	if !ok || f != 99 {
		t.Errorf("data[total] = %v (%T), want float64 99", data["total"], data["total"])
	}
	// Timestamp comes from the row's created_at, not delivery time.
	if e.Timestamp.Before(created.Add(-time.Second)) || e.Timestamp.After(created.Add(time.Second)) {
		t.Errorf("Event.Timestamp = %v, want ~%v", e.Timestamp, created)
	}

	waitForParent(t, o, id, "dispatched")
	d := findDelivery(t, mustDeliveries(t, o, id), "logger")
	if d.Status != "dispatched" {
		t.Errorf("delivery status = %q, want dispatched", d.Status)
	}
	if d.DispatchedAt == nil {
		t.Error("delivery DispatchedAt nil, want set")
	}
}

// ---------------------------------------------------------------------------
// Failing consumer: the delivery's attempts increment with backoff,
// eventually dead. The parent still completes (dead != pending).
// ---------------------------------------------------------------------------

func TestRelay_FailingConsumer_GoesDead(t *testing.T) {
	db, o := openOutbox(t, WithMaxAttempts(3), WithPollInterval(5*time.Millisecond))
	o.backoffBase = time.Millisecond
	o.backoffMax = 5 * time.Millisecond
	ctx := context.Background()

	var calls atomic.Int32
	o.Consume("flaky", "flaky", func(_ context.Context, _ event.Event) error {
		calls.Add(1)
		return errors.New("handler unavailable")
	})

	tx, _ := db.BeginTx(ctx, nil)
	id, _ := o.Append(ctx, tx, "flaky", nil)
	tx.Commit()

	stop := o.StartRelay(ctx)
	defer stop()

	d := waitForDelivery(t, o, id, "flaky", "dead")
	if d.Attempts != 3 {
		t.Errorf("attempts = %d, want 3", d.Attempts)
	}
	if d.LastError == "" {
		t.Error("LastError empty, want the handler error")
	}
	if got := calls.Load(); got != 3 {
		t.Errorf("handler invoked %d times, want 3", got)
	}
	// A dead delivery leaves no pending → parent completes.
	waitForParent(t, o, id, "dispatched")
}

// A consumer that PANICS must be treated as a delivery failure (retry →
// dead), never silently marked dispatched. The relay recovers the panic
// into a delivery error so a lost event is retried and dead-lettered.
func TestRelay_PanickingConsumer_GoesDead(t *testing.T) {
	db, o := openOutbox(t, WithMaxAttempts(3), WithPollInterval(5*time.Millisecond))
	o.backoffBase = time.Millisecond
	o.backoffMax = 5 * time.Millisecond
	ctx := context.Background()

	var calls atomic.Int32
	o.Consume("boom", "boom", func(_ context.Context, _ event.Event) error {
		calls.Add(1)
		panic("consumer exploded")
	})

	tx, _ := db.BeginTx(ctx, nil)
	id, _ := o.Append(ctx, tx, "boom", nil)
	tx.Commit()

	stop := o.StartRelay(ctx)
	defer stop()

	d := waitForDelivery(t, o, id, "boom", "dead")
	if d.Attempts != 3 {
		t.Errorf("attempts = %d, want 3 (panic must be retried like an error)", d.Attempts)
	}
	if !strings.Contains(d.LastError, "panicked (string)") || strings.Contains(d.LastError, "consumer exploded") {
		t.Errorf("expected the panic type without its value, got %q", d.LastError)
	}
	if got := calls.Load(); got != 3 {
		t.Errorf("handler invoked %d times, want 3", got)
	}
	// The delivery must NOT have been marked dispatched at any point.
	if d := findDelivery(t, mustDeliveries(t, o, id), "boom"); d.Status != "dead" {
		t.Errorf("panicking-consumer delivery = %q, want dead", d.Status)
	}
}

// ---------------------------------------------------------------------------
// Nudge wakes the relay faster than the poll interval.
// ---------------------------------------------------------------------------

func TestRelay_NudgeFasterThanPoll(t *testing.T) {
	db, o := openOutbox(t, WithPollInterval(time.Hour)) // poll would take an hour
	ctx := context.Background()

	got := make(chan event.Event, 1)
	o.Consume("n", "n", func(_ context.Context, e event.Event) error {
		got <- e
		return nil
	})

	stop := o.StartRelay(ctx)
	defer stop()

	// Let the initial pump drain (it finds nothing), so only Nudge can
	// wake the relay.
	time.Sleep(50 * time.Millisecond)

	tx, _ := db.BeginTx(ctx, nil)
	o.Append(ctx, tx, "n", map[string]any{"i": 1})
	tx.Commit()
	o.Nudge()

	select {
	case <-got:
		// Delivered well before the 1h poll interval. Nudge worked.
	case <-time.After(3 * time.Second):
		t.Fatal("Nudge did not wake the relay within 3s (poll interval is 1h)")
	}
}

// ---------------------------------------------------------------------------
// Claim exclusivity at the delivery grain: two sequential claims don't
// double-claim a delivery. (SQLite serialises writers, so we assert
// sequential exclusivity rather than true parallelism.)
// ---------------------------------------------------------------------------

func TestClaim_DeliveryExclusivity(t *testing.T) {
	db, o := openOutbox(t)
	ctx := context.Background()

	o.Consume("c", "t", func(context.Context, event.Event) error { return nil })

	tx, _ := db.BeginTx(ctx, nil)
	o.Append(ctx, tx, "t", nil)
	tx.Commit()

	// Expand creates the pending delivery; then claim it.
	if _, err := o.expandDeliveries(ctx); err != nil {
		t.Fatalf("expand: %v", err)
	}
	batch1, err := o.claimDeliveries(ctx)
	if err != nil {
		t.Fatalf("claim1: %v", err)
	}
	if len(batch1) != 1 {
		t.Fatalf("claim1 got %d deliveries, want 1", len(batch1))
	}

	// The delivery is now leased, a second claim must not see it.
	batch2, err := o.claimDeliveries(ctx)
	if err != nil {
		t.Fatalf("claim2: %v", err)
	}
	if len(batch2) != 0 {
		t.Fatalf("claim2 got %d deliveries, want 0 (leased)", len(batch2))
	}
}

// ---------------------------------------------------------------------------
// Lease expiry at the delivery grain: a claimed-but-never-settled delivery
// becomes claimable again after claimed_until passes.
// ---------------------------------------------------------------------------

func TestClaim_DeliveryLeaseExpiry(t *testing.T) {
	db, o := openOutbox(t)
	ctx := context.Background()

	o.Consume("c", "t", func(context.Context, event.Event) error { return nil })

	tx, _ := db.BeginTx(ctx, nil)
	o.Append(ctx, tx, "t", nil)
	tx.Commit()

	if _, err := o.expandDeliveries(ctx); err != nil {
		t.Fatalf("expand: %v", err)
	}
	batch1, err := o.claimDeliveries(ctx)
	if err != nil || len(batch1) != 1 {
		t.Fatalf("claim1: err=%v deliveries=%d", err, len(batch1))
	}

	// Simulate an abandoned claim: push claimed_until into the past.
	past := time.Now().UTC().Add(-10 * time.Minute)
	if _, err := db.Exec(fmt.Sprintf("UPDATE %s SET claimed_until = ? WHERE row_id = ? AND consumer = ?", o.qd()),
		past, batch1[0].RowID, batch1[0].Consumer); err != nil {
		t.Fatalf("set past lease: %v", err)
	}

	// The expired lease makes the delivery claimable again.
	batch2, err := o.claimDeliveries(ctx)
	if err != nil {
		t.Fatalf("claim2: %v", err)
	}
	if len(batch2) != 1 {
		t.Fatalf("claim2 after lease expiry got %d deliveries, want 1", len(batch2))
	}
	if batch2[0].RowID != batch1[0].RowID || batch2[0].Consumer != batch1[0].Consumer {
		t.Fatalf("re-claimed different delivery %+v (want %+v)", batch2[0], batch1[0])
	}
}

// ---------------------------------------------------------------------------
// stop() returns promptly even while a backlog keeps every pump full,
// the loop must honour stop between pumps, not only when idle.
// ---------------------------------------------------------------------------

func TestRelay_StopDuringBacklog(t *testing.T) {
	db, o := openOutbox(t, WithBatchSize(1), WithPollInterval(time.Hour))
	ctx := context.Background()

	var delivered atomic.Int32
	o.Consume("slow", "slow", func(_ context.Context, _ event.Event) error {
		delivered.Add(1)
		time.Sleep(50 * time.Millisecond)
		return nil
	})

	for i := range 50 {
		tx, _ := db.BeginTx(ctx, nil)
		o.Append(ctx, tx, "slow", map[string]any{"i": i})
		tx.Commit()
	}

	stop := o.StartRelay(ctx)

	// Let the drain get going, then stop mid-backlog.
	deadline := time.Now().Add(3 * time.Second)
	for delivered.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	begin := time.Now()
	stop()
	elapsed := time.Since(begin)

	if elapsed > time.Second {
		t.Fatalf("stop() took %v mid-backlog, want prompt return", elapsed)
	}
	if got := delivered.Load(); got >= 40 {
		t.Fatalf("relay drained %d/50 rows before stopping — stop was ignored during backlog", got)
	}
}

func TestRelay_DrainsFullBatch(t *testing.T) {
	db, o := openOutbox(t, WithBatchSize(2))
	ctx := context.Background()

	var delivered atomic.Int32
	o.Consume("bulk", "bulk", func(_ context.Context, _ event.Event) error {
		delivered.Add(1)
		return nil
	})

	// Enqueue more rows than one batch, the relay must keep pumping.
	for i := range 5 {
		tx, _ := db.BeginTx(ctx, nil)
		o.Append(ctx, tx, "bulk", map[string]any{"i": i})
		tx.Commit()
	}

	stop := o.StartRelay(ctx)
	defer stop()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if delivered.Load() == 5 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := delivered.Load(); got != 5 {
		t.Fatalf("delivered %d events, want 5", got)
	}
}
