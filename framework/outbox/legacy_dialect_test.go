package outbox

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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
	wideBudget := int(int64(1) << 31)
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
