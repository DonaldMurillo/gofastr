package fanout

import (
	"context"
	"database/sql"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/scrubtest"
	"github.com/lib/pq"
)

// An older build kept a configured "Msgs" fallback table case-kept. This
// build names msgs, so NewPostgres refuses, with or without
// WithoutEnsureTable, and prints the rename.
func TestPostgres_CaseKeptTableRefused(t *testing.T) {
	dsn := pgtest.FreshDatabaseDSN(t)
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`CREATE TABLE "Msgs" (id TEXT PRIMARY KEY)`); err != nil {
		t.Fatalf("create the older table: %v", err)
	}
	f, err := NewPostgres(dsn, db, WithTableName("Msgs"), WithoutEnsureTable())
	if err == nil {
		_ = f.Close()
	}
	if err == nil || !strings.Contains(err.Error(), `ALTER TABLE "Msgs" RENAME TO "msgs"`) {
		t.Fatalf("NewPostgres over \"Msgs\": err = %v, want the rename advice", err)
	}
}

// With both the older "App.Msgs" and this build's "app"."msgs" present,
// NewPostgres refuses and asks the operator to merge their rows.
func TestPostgres_QualifiedCaseKeptBothRefused(t *testing.T) {
	dsn := pgtest.FreshDatabaseDSN(t)
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	for _, stmt := range []string{
		`CREATE SCHEMA app`,
		`CREATE TABLE "app"."msgs" (id TEXT PRIMARY KEY)`,
		`CREATE TABLE "App.Msgs" (id TEXT PRIMARY KEY)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	f, err := NewPostgres(dsn, db, WithTableName("App.Msgs"))
	if err == nil {
		_ = f.Close()
	}
	want := `postgres holds both "App.Msgs", made by an older build that kept the configured name's case, and "app"."msgs"`
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("NewPostgres over both tables: err = %v, want the both-tables refusal", err)
	}
}

// Property: Close ends a fallback-row fetch the dispatcher is blocked in.
// The SELECT for a "t:<id>" pointer ran with no context, so a slow or
// locked table kept the dispatcher goroutine and a pool connection alive
// past Close, for as long as the database cared to wait.
func TestCloseCancelsFallbackFetch(t *testing.T) {
	dsn := pgtest.FreshDatabaseDSN(t)
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	f, err := NewPostgres(dsn, db)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	// A second pool holds the table lock and sends the pointer, so the
	// fanout's pool counts only the dispatcher's fetch.
	lockDB, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer lockDB.Close()
	tx, err := lockDB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`LOCK TABLE ` + f.qt() + ` IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	if _, err := lockDB.Exec(`SELECT pg_notify($1, 't:1')`, f.table); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for db.Stats().InUse == 0 {
		if time.Now().After(deadline) {
			t.Fatal("dispatcher never started the fallback fetch")
		}
		time.Sleep(5 * time.Millisecond)
	}

	closed := make(chan struct{})
	go func() { _ = f.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not return while the fallback fetch was blocked")
	}
	// Close waits for the dispatcher, which releases its connection before
	// it returns: no polling, the pool is idle the moment Close is done.
	if n := db.Stats().InUse; n != 0 {
		t.Fatalf("%d pool connection(s) still busy after Close: the dispatcher's fetch outlived it", n)
	}
}

// pgFanout provisions a fresh live-Postgres database (skipping when none is
// reachable) and returns a PostgresFanout over it plus the raw DB. The fanout
// creates the fallback table.
func pgFanout(t *testing.T, opts ...Option) (*PostgresFanout, *sql.DB) {
	t.Helper()
	dsn := pgtest.FreshDatabaseDSN(t)
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	f, err := NewPostgres(dsn, db, opts...)
	if err != nil {
		t.Fatalf("NewPostgres: %v", err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f, db
}

// recv collects payloads under a mutex and waits for N to arrive.
type recv struct {
	mu  sync.Mutex
	got []string
}

func (r *recv) add(p []byte) {
	r.mu.Lock()
	r.got = append(r.got, string(p))
	r.mu.Unlock()
}

func (r *recv) waitN(t *testing.T, want int, msg string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		r.mu.Lock()
		n := len(r.got)
		r.mu.Unlock()
		if n >= want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	t.Fatalf("%s: wanted %d, got %d", msg, want, len(r.got))
}

// TestPostgres_TableCreated: construction creates the fallback table.
func TestPostgres_TableCreated(t *testing.T) {
	_, db := pgFanout(t)
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM information_schema.tables WHERE table_name=$1`, "gofastr_fanout_msgs").Scan(&n); err != nil {
		t.Fatalf("query: %v", err)
	}
	if n != 1 {
		t.Fatalf("fallback table not created (count=%d)", n)
	}
}

// TestPostgres_PublishSubscribeRoundTrip: a small inline message round-trips.
func TestPostgres_PublishSubscribeRoundTrip(t *testing.T) {
	f, _ := pgFanout(t)
	r := &recv{}
	cancel, err := f.Subscribe("topicA", r.add)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer cancel()

	if err := f.Publish(context.Background(), "topicA", []byte("hello-pg")); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	r.waitN(t, 1, "inline round-trip")
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.got[0] != "hello-pg" {
		t.Errorf("payload = %q, want hello-pg", r.got[0])
	}
}

func TestPostgresListenUsesCanonicalFallbackTableName(t *testing.T) {
	dsn := pgtest.FreshDatabaseDSN(t)
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(`CREATE SCHEMA app`); err != nil {
		t.Fatal(err)
	}
	publisher, err := NewPostgres(dsn, db, WithTableName("app.msgs"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = publisher.Close() })
	listener, err := NewPostgres(dsn, db, WithTableName("App.Msgs"), WithoutEnsureTable())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	r := &recv{}
	cancel, err := listener.Subscribe("posts", r.add)
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	const payload = "canonical channel"
	if err := publisher.Publish(context.Background(), "posts", []byte(payload)); err != nil {
		t.Fatal(err)
	}
	r.waitN(t, 1, "app.msgs must notify the listener configured as App.Msgs")
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.got[0] != payload {
		t.Errorf("payload = %q, want %q", r.got[0], payload)
	}
}

// TestPostgres_TopicIsolation: a message on topicB does not reach topicA.
func TestPostgres_TopicIsolation(t *testing.T) {
	f, _ := pgFanout(t)
	var aCount atomic.Int64
	f.Subscribe("isoA", func([]byte) { aCount.Add(1) })
	f.Subscribe("isoB", func([]byte) {})

	if err := f.Publish(context.Background(), "isoB", []byte("b-only")); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) && aCount.Load() == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	if aCount.Load() != 0 {
		t.Fatalf("topicA received a message published to topicB")
	}
}

// TestPostgres_BigPayloadFallsBackToTable: a >8KB payload round-trips via the
// table fallback path.
func TestPostgres_BigPayloadFallsBackToTable(t *testing.T) {
	f, _ := pgFanout(t)
	big := strings.Repeat("x", 9000) // over the ~7000 inline threshold
	r := &recv{}
	cancel, err := f.Subscribe("big", r.add)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer cancel()

	if err := f.Publish(context.Background(), "big", []byte(big)); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	r.waitN(t, 1, "big payload table fallback")
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.got[0]) != 9000 {
		t.Errorf("payload len = %d, want 9000", len(r.got[0]))
	}
}

// TestPostgres_CancelStopsDelivery: after cancel, no more deliveries.
func TestPostgres_CancelStopsDelivery(t *testing.T) {
	f, _ := pgFanout(t)
	var n atomic.Int64
	cancel, _ := f.Subscribe("cx", func([]byte) { n.Add(1) })
	cancel()

	if err := f.Publish(context.Background(), "cx", []byte("after")); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	deadline := time.Now().Add(400 * time.Millisecond)
	for time.Now().Before(deadline) && n.Load() == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	if n.Load() != 0 {
		t.Fatalf("received after cancel: %d", n.Load())
	}
}

// TestPostgres_PurgeRemovesOldRows: rows older than the purge age are removed
// by an opportunistic purge triggered on a table-fallback publish.
func TestPostgres_PurgeRemovesOldRows(t *testing.T) {
	f, db := pgFanout(t)

	// Insert one row back-dated well past the purge age.
	old := time.Now().Add(-10 * time.Minute)
	if _, err := db.Exec(`INSERT INTO gofastr_fanout_msgs (payload, created_at) VALUES ($1, $2)`, "stale-old", old); err != nil {
		t.Fatalf("insert: %v", err)
	}

	count := func() int {
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM gofastr_fanout_msgs`).Scan(&n); err != nil {
			t.Fatalf("count: %v", err)
		}
		return n
	}
	if got := count(); got != 1 {
		t.Fatalf("after insert, count = %d, want 1", got)
	}

	// A big publish triggers the table path, which (a) inserts its own
	// fallback row and (b) opportunistically purges stale rows. After it,
	// the old back-dated row must be gone while the new fallback row stays.
	cancel, _ := f.Subscribe("purge", func([]byte) {})
	defer cancel()
	if err := f.Publish(context.Background(), "purge", []byte(strings.Repeat("y", 9000))); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	// Purge runs synchronously inside publishViaTable; allow a little room.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if count() == 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got := count(); got != 1 {
		t.Fatalf("after purge, count = %d, want 1 (old row not removed, new fallback expected)", got)
	}
	// The surviving row must be the fresh fallback, not the stale one.
	var payload string
	if err := db.QueryRow(`SELECT payload FROM gofastr_fanout_msgs`).Scan(&payload); err != nil {
		t.Fatalf("select survivor: %v", err)
	}
	if payload == "stale-old" {
		t.Fatalf("stale row survived purge; payload = %q", payload)
	}
}

// TestPostgres_WithoutEnsureTable: the option skips table creation.
func TestPostgres_WithoutEnsureTable(t *testing.T) {
	_, db := pgFanout(t, WithoutEnsureTable())
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM information_schema.tables WHERE table_name=$1`, "gofastr_fanout_msgs").Scan(&n); err != nil {
		t.Fatalf("query: %v", err)
	}
	if n != 0 {
		t.Fatalf("WithoutEnsureTable should have skipped creation (count=%d)", n)
	}
}

// TestPostgres_BadDSNTimeout: an unroutable DSN makes pq.Listener retry
// forever; WithListenTimeout must turn that into a prompt construction error
// instead of an indefinite hang (no live Postgres required).
func TestPostgres_BadDSNTimeout(t *testing.T) {
	// sql.Open does not connect; WithoutEnsureTable skips CREATE TABLE so the
	// only network touch is the LISTEN listener against an unroutable port.
	db, err := sql.Open("postgres", "user=postgres dbname=unused")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()

	start := time.Now()
	_, err = NewPostgres(
		"host=127.0.0.1 port=1 sslmode=disable user=postgres dbname=unused", // unroutable port
		db,
		WithoutEnsureTable(),
		WithListenTimeout(500*time.Millisecond),
	)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected an error for an unroutable DSN, got nil")
	}
	if !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("expected a timeout error, got: %v", err)
	}
	// Generous upper bound; the fix's purpose is to avoid hanging forever.
	if elapsed > 5*time.Second {
		t.Fatalf("NewPostgres hung %s before erroring; WithListenTimeout not honored", elapsed)
	}
}

// TestPostgres_TableNameIsolatesChannel: two fanouts with DIFFERENT table
// names on the SAME database must be fully isolated, each derives its
// NOTIFY/LISTEN channel from its table name, so A's large-payload table
// pointers ("t:<id>") are never resolved or re-delivered by B.
func TestPostgres_TableNameIsolatesChannel(t *testing.T) {
	dsn := pgtest.FreshDatabaseDSN(t)
	mk := func(table string) *PostgresFanout {
		db, err := sql.Open("postgres", dsn)
		if err != nil {
			t.Fatalf("open %s: %v", table, err)
		}
		t.Cleanup(func() { db.Close() })
		f, err := NewPostgres(dsn, db, WithTableName(table))
		if err != nil {
			t.Fatalf("NewPostgres %s: %v", table, err)
		}
		t.Cleanup(func() { _ = f.Close() })
		return f
	}
	fA := mk("fanout_a_msgs")
	fB := mk("fanout_b_msgs")

	var gotA, gotB atomic.Int64
	ca, _ := fA.Subscribe("topic", func([]byte) { gotA.Add(1) })
	defer ca()
	cb, _ := fB.Subscribe("topic", func([]byte) { gotB.Add(1) })
	defer cb()

	// Large payload forces the table-fallback path ("t:<id>" pointer).
	big := strings.Repeat("x", 9000)
	if err := fA.Publish(context.Background(), "topic", []byte(big)); err != nil {
		t.Fatalf("Publish A: %v", err)
	}

	// Positive control: A resolves its own pointer.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && gotA.Load() < 1 {
		time.Sleep(10 * time.Millisecond)
	}
	if gotA.Load() < 1 {
		t.Fatalf("A never received its own table-fallback message (got=%d)", gotA.Load())
	}
	// Negative: B, on a different channel, must not resolve A's pointer.
	time.Sleep(300 * time.Millisecond)
	if got := gotB.Load(); got != 0 {
		t.Fatalf("cross-talk: B delivered %d of A's table-fallback messages (NOTIFY channel must be isolated by table name)", got)
	}
}

// TestPostgres_PublishRejectsInvalidUTF8: invalid UTF-8 in the payload or
// topic is rejected with a descriptive error instead of being silently
// corrupted by Postgres' U+FFFD substitution.
func TestPostgres_PublishRejectsInvalidUTF8(t *testing.T) {
	f, _ := pgFanout(t)

	badPayload := []byte("invalid utf8: \xff\xfe\xfd")
	if err := f.Publish(context.Background(), "topic", badPayload); err == nil {
		t.Fatal("expected error for invalid UTF-8 payload, got nil")
	}
	badTopic := "bad\xbftopic"
	if err := f.Publish(context.Background(), badTopic, []byte("ok")); err == nil {
		t.Fatal("expected error for invalid UTF-8 topic, got nil")
	}
}

// TestPostgres_SlowSubDoesNotStallOtherTopic: a blocking subscriber on topic X
// must not stall delivery to topic Y. A single LISTEN/NOTIFY dispatch goroutine
// serves every topic; before the per-subscriber queue, deliver ran callbacks
// inline, so one blocking callback froze the dispatcher and every other topic.
// Each subscriber now runs on its own bounded queue.
func TestPostgres_SlowSubDoesNotStallOtherTopic(t *testing.T) {
	f, _ := pgFanout(t)

	block := make(chan struct{})
	t.Cleanup(func() { close(block) }) // release the blocking subscriber on exit
	cancelX, _ := f.Subscribe("x", func([]byte) { <-block })
	defer cancelX()

	got := make(chan []byte, 1)
	cancelY, _ := f.Subscribe("y", func(p []byte) {
		select {
		case got <- p:
		default:
		}
	})
	defer cancelY()

	// Publish to X first; under the bug its inline blocking callback wedges the
	// single dispatch goroutine, so Y's NOTIFY is never read.
	if err := f.Publish(context.Background(), "x", []byte("block-me")); err != nil {
		t.Fatalf("Publish x: %v", err)
	}
	time.Sleep(150 * time.Millisecond) // let X's NOTIFY land and (under the bug) wedge dispatch
	if err := f.Publish(context.Background(), "y", []byte("marker")); err != nil {
		t.Fatalf("Publish y: %v", err)
	}
	select {
	case p := <-got:
		if string(p) != "marker" {
			t.Fatalf("got %q, want marker", p)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("topic Y stalled by topic X's blocking subscriber (dispatch not queue-isolated)")
	}
}

func TestPostgres_CloseStopsSubQueues(t *testing.T) {
	f, _ := pgFanout(t)
	// Subscribe many times, dropping the cancels. Close must stop the
	// per-subscriber queue goroutines anyway or they park forever.
	for range 40 {
		if _, err := f.Subscribe("leak", func([]byte) {}); err != nil {
			t.Fatalf("subscribe: %v", err)
		}
	}
	before := runtime.NumGoroutine()
	if err := f.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		runtime.GC()
		if runtime.NumGoroutine() <= before-35 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("subscriber-queue goroutines leaked past Close: %d before, %d after",
		before, runtime.NumGoroutine())
}

func TestPostgres_SubscribeAfterCloseErrors(t *testing.T) {
	f, _ := pgFanout(t)
	if err := f.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if _, err := f.Subscribe("t", func([]byte) {}); err == nil {
		t.Fatal("Subscribe after Close should error, not mint an unstoppable goroutine")
	}
}

func TestPostgres_LongTableNameRejected(t *testing.T) {
	// 74 chars: SafeIdent-legal, but past Postgres's 63-byte NAMEDATALEN,
	// CREATE TABLE would silently truncate while pg_notify errors on every
	// publish. Construction must reject it up front (before touching the DB,
	// so no live Postgres is needed here).
	long := strings.Repeat("a", 74)
	db, err := sql.Open("postgres", "postgres://unused/unused")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()
	if _, err := NewPostgres("postgres://unused/unused", db, WithTableName(long)); err == nil {
		t.Fatal("NewPostgres accepted a >63-byte table/channel name")
	}
}

func TestPostgres_SubscribeRejectsBadUTF8Topic(t *testing.T) {
	// Publish already rejects invalid-UTF-8 topics; an accepted subscriber on
	// such a topic could never be matched, reject symmetrically.
	p := &PostgresFanout{subs: map[string]map[uint64]*pgSub{}}
	if _, err := p.Subscribe("top\xffic", func([]byte) {}); err == nil {
		t.Fatal("Subscribe accepted an invalid-UTF-8 topic that Publish rejects")
	}
}

// A spilled payload expires on the purge clock whether or not anyone
// publishes another large message (S29): the dispatcher purges on its
// own ticker, so an erased user's oversized event does not wait for
// the next big publish.
func TestPurgeRunsWithoutPublish(t *testing.T) {
	_, db := pgFanout(t, func(p *PostgresFanout) { p.purgeEvery = 50 * time.Millisecond })
	if _, err := db.Exec(`INSERT INTO gofastr_fanout_msgs (payload, created_at) VALUES ($1, $2)`,
		"stale", time.Now().Add(-10*time.Minute)); err != nil {
		t.Fatalf("insert: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM gofastr_fanout_msgs`).Scan(&n); err != nil {
			t.Fatalf("count: %v", err)
		}
		if n == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("stale spill row still present after %s with no publish", 3*time.Second)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestPostgres_InlineMessageStaysOnItsTable(t *testing.T) {
	dsn := pgtest.FreshDatabaseDSN(t)
	mk := func(table string) *PostgresFanout {
		db, err := sql.Open("postgres", dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		f, err := NewPostgres(dsn, db, WithTableName(table))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = f.Close() })
		return f
	}
	fA, fB := mk("fanout_a_msgs"), mk("fanout_b_msgs")
	var gotA, gotB atomic.Int64
	ca, _ := fA.Subscribe("topic", func([]byte) { gotA.Add(1) })
	defer ca()
	cb, _ := fB.Subscribe("topic", func([]byte) { gotB.Add(1) })
	defer cb()
	if err := fA.Publish(context.Background(), "topic", []byte("small")); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && gotA.Load() < 1 {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond)
	if gotA.Load() != 1 || gotB.Load() != 0 {
		t.Fatalf("A got %d, B got %d; want 1 and 0", gotA.Load(), gotB.Load())
	}
}

func TestLongTableNameRefusedForItsLength(t *testing.T) {
	db, err := sql.Open("postgres", "postgres://unused/unused")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = NewPostgres("postgres://unused/unused", db, WithTableName(strings.Repeat("a", 64)))
	if err == nil || !strings.Contains(err.Error(), "63") {
		t.Fatalf("NewPostgres with a 64-byte table = %v, want the 63-byte identifier limit", err)
	}
}

func TestPurgeAgeSQLMatchesPurgeAge(t *testing.T) {
	if want := fmt.Sprintf("%d minutes", int(pgPurgeAge.Minutes())); pgPurgeAgeSQL != want {
		t.Fatalf("pgPurgeAgeSQL = %q, want %q to match pgPurgeAge", pgPurgeAgeSQL, want)
	}
}

// The listener opens dsn itself and logs why it cannot connect.
func TestListenerLogHidesAnUnreadableAddress(t *testing.T) {
	var sink scrubtest.Sink
	scrubtest.InstallDefault(t, &sink)
	for _, dsn := range pgtest.UnreadableDSNs {
		_, err := pq.NewConfig(dsn)
		if err == nil {
			t.Fatalf("%s: lib/pq reads it", dsn)
		}
		for _, event := range []pq.ListenerEventType{pq.ListenerEventConnectionAttemptFailed, pq.ListenerEventDisconnected} {
			sink.Reset()
			(&PostgresFanout{table: "t"}).onListenerEvent(event, err)
			pgtest.HidesUnreadableDSN(t, dsn, sink.Get("err"))
		}
	}
}
